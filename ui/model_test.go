package ui

import (
	"context"
	"errors"
	"maps"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/datapointchris/tmux-tree-editor/tree"
)

type fixedServer struct{ t tree.Tree }

func (f fixedServer) Read(context.Context) (tree.Tree, error)              { return f.t.Clone(), nil }
func (f fixedServer) Run(context.Context, ...string) (string, error)       { return "", nil }
func (f fixedServer) Capture(context.Context, string, int) (string, error) { return "", nil }

func press(m *Model, keys ...string) {
	for _, k := range keys {
		msg := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
		m.Update(msg)
	}
}

func TestSelectedWindowsPasteIntoANewSessionInPlaceOfItsDefaultWindow(t *testing.T) {
	server := fixedServer{tree.Tree{Sessions: []tree.Session{
		{ID: "$1", Name: "data", Windows: []tree.Window{{ID: "@1", Name: "pipeline", Panes: []tree.Pane{{ID: "%1"}}}}},
		{ID: "$2", Name: "infra", Windows: []tree.Window{
			{ID: "@2", Name: "cluster upgrade", Panes: []tree.Pane{{ID: "%2"}}},
			{ID: "@3", Name: "web patch", Panes: []tree.Pane{{ID: "%3"}}},
		}},
	}}}
	m, err := New(server, "")
	if err != nil {
		t.Fatal(err)
	}
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})

	press(m, "a", "scratch")
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	press(m, "j", "l", " ", " ", "x", "h", "k", "P")

	scratch := m.want.Sessions[1]
	if scratch.Name != "scratch" || len(scratch.Windows) != 2 || scratch.Windows[0].ID != "@2" || scratch.Windows[1].ID != "@3" {
		t.Fatalf("want both selected windows in scratch and no default window, got %+v", scratch)
	}
	if m.staged != 3 {
		t.Fatalf("want the session and two window moves staged, got %d", m.staged)
	}
}

// capturingServer counts captures and answers each with a text naming its pane.
type capturingServer struct {
	fixedServer
	captures *int
}

func (s capturingServer) Capture(_ context.Context, id string, _ int) (string, error) {
	*s.captures++
	return "screen of " + id, nil
}

// unreadableServer answers every capture with tmux's refusal.
type unreadableServer struct{ fixedServer }

func (unreadableServer) Capture(context.Context, string, int) (string, error) {
	return "", errors.New("tmux capture-pane: can't find pane: %1")
}

func TestAPaneTmuxCouldNotCaptureShowsWhyInsteadOfABlankScreen(t *testing.T) {
	server := unreadableServer{fixedServer{tree.Tree{Sessions: []tree.Session{
		{ID: "$1", Name: "data", Windows: []tree.Window{{ID: "@1", Name: "pipeline", Panes: []tree.Pane{{ID: "%1"}}}}},
	}}}}
	m, err := New(server, "")
	if err != nil {
		t.Fatal(err)
	}
	m.Update(m.Init()())
	if want := "could not capture this pane: tmux capture-pane: can't find pane: %1"; m.preview != want {
		t.Fatalf("want the preview to say why, got %q", m.preview)
	}
}

func TestThePreviewCapturesOnlyWhenTheShownPaneChanges(t *testing.T) {
	captures := 0
	server := capturingServer{fixedServer{tree.Tree{Sessions: []tree.Session{
		{ID: "$1", Name: "data", Windows: []tree.Window{{ID: "@1", Name: "pipeline", Panes: []tree.Pane{{ID: "%1"}}}}},
		{ID: "$2", Name: "infra", Windows: []tree.Window{{ID: "@2", Name: "cluster upgrade", Panes: []tree.Pane{{ID: "%2"}}}}},
	}}}, &captures}
	m, err := New(server, "")
	if err != nil {
		t.Fatal(err)
	}
	key := func(k string) tea.Cmd {
		_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)})
		return cmd
	}

	m.Update(m.Init()())
	if m.preview != "screen of %1" {
		t.Fatalf("want the first pane previewed on start, got %q", m.preview)
	}
	m.Update(key("j")())
	if m.preview != "screen of %2" {
		t.Fatalf("want the next session's pane previewed, got %q", m.preview)
	}
	if cmd := key("l"); cmd != nil {
		t.Fatal("moving to a column that shows the same pane captured it again")
	}
	if captures != 2 {
		t.Fatalf("want one capture per pane shown, got %d", captures)
	}
}

func paneIDs(w tree.Window) []string {
	var ids []string
	for _, p := range w.Panes {
		ids = append(ids, p.ID)
	}
	return ids
}

func TestPasteMovesWindowsAndPanesBetweenColumns(t *testing.T) {
	server := fixedServer{tree.Tree{Sessions: []tree.Session{
		{ID: "$1", Name: "data", Windows: []tree.Window{{ID: "@1", Name: "pipeline", Panes: []tree.Pane{{ID: "%1"}}}}},
		{ID: "$2", Name: "infra", Windows: []tree.Window{
			{ID: "@2", Name: "cluster upgrade", Panes: []tree.Pane{{ID: "%2"}}},
			{ID: "@3", Name: "web patch", Panes: []tree.Pane{{ID: "%3"}}},
		}},
	}}}
	m, err := New(server, "")
	if err != nil {
		t.Fatal(err)
	}
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})

	press(m, "j", "l", "j", "x", "h", "k", "P")

	if m.staged != 1 {
		t.Fatalf("want one staged move, got %d", m.staged)
	}
	got := m.want.Sessions[0].Windows
	if len(got) != 2 || got[1].ID != "@3" {
		t.Fatalf("want web patch appended to data, got %+v", got)
	}
	press(m, "u")
	if m.staged != 0 {
		t.Fatalf("undo should leave nothing staged, got %d", m.staged)
	}

	// cluster upgrade, pasted in pipeline's panes column, joins pipeline.
	press(m, "j", "l", "x", "h", "k", "l", "l", "P")
	data, infra := m.want.Sessions[0], m.want.Sessions[1]
	if got := paneIDs(data.Windows[0]); len(got) != 2 || got[1] != "%2" || len(infra.Windows) != 1 {
		t.Fatalf("want cluster upgrade's pane inside pipeline and the window gone, got %v and %+v", got, infra.Windows)
	}

	// That pane, pasted in the windows column, becomes a window of its own.
	press(m, "x", "h", "P")
	data = m.want.Sessions[0]
	if len(data.Windows) != 2 || !tree.IsNew(data.Windows[1].ID) || data.Windows[1].Panes[0].ID != "%2" {
		t.Fatalf("want the pane in a new window after pipeline, got %+v", data.Windows)
	}
	if m.staged != 1 {
		t.Fatalf("want one staged move of the pane into a new window, got %d", m.staged)
	}
}

func TestMWalksARowThatEnterDropsAndEscPutsBack(t *testing.T) {
	session := func(id string) tree.Session {
		return tree.Session{ID: id, Name: id, Windows: []tree.Window{{ID: "@" + id, Name: id, Panes: []tree.Pane{{ID: "%" + id}}}}}
	}
	m, err := New(fixedServer{tree.Tree{Sessions: []tree.Session{session("$1"), session("$2"), session("$3")}}}, "")
	if err != nil {
		t.Fatal(err)
	}
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	m.col = sessionsCol

	press(m, "M", "j", "j")
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.want.Sessions[0].ID != "$1" || m.cur[0] != 0 || m.mode != browsing {
		t.Fatalf("esc should put the row back: first is %s, cursor on %d", m.want.Sessions[0].ID, m.cur[0])
	}
	press(m, "M", "j")
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.want.Sessions[1].ID != "$1" || m.cur[0] != 1 || m.mode != browsing {
		t.Fatalf("enter should drop the row a place down: second is %s, cursor on %d", m.want.Sessions[1].ID, m.cur[0])
	}
}

func TestRowsAreMarkedWithWhatThePlanDoesToThem(t *testing.T) {
	session := func(id string) tree.Session {
		return tree.Session{ID: id, Name: id, Windows: []tree.Window{{ID: "@" + id, Name: id, Panes: []tree.Pane{{ID: "%" + id}}}}}
	}
	m, err := New(fixedServer{tree.Tree{Sessions: []tree.Session{session("$1"), session("$2"), session("$3")}}}, "")
	if err != nil {
		t.Fatal(err)
	}

	// tmux creates a session last, so the two below the new one are rebuilt.
	press(m, "a", "scratch")
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if want := map[string]bool{"$2": true, "$3": true}; !maps.Equal(m.moved, want) {
		t.Fatalf("want the sessions that the plan rebuilds marked as moved, got %v", m.moved)
	}

	press(m, "k", "l", "l", "D")
	if !m.windowCloses("@$1") || !m.sessionCloses("$1") || m.sessionCloses("$2") {
		t.Fatal("killing a session's only pane should close its window and that session, and no other")
	}
}
