// Package plan turns an edited tree into the tmux commands that make the
// server match it, and runs them.
//
// Three trees go in. base is what the editor loaded, live is a fresh read
// taken at apply time, and want is the edit. An item is killed only when it
// was in base and is missing from want, so anything created on the server
// while the editor was open is left alone. Every existing id in want must
// still be live, or the plan refuses rather than guessing.
//
// Steps run in a fixed order: renames, then creations, then moves, then
// reordering, then kills, then removal of the placeholders, then rebuilding
// the sessions that must move later in the creation order. tmux destroys a
// window with its last pane and a session with its last window, so a window
// or session about to lose everything it holds gets a placeholder first and
// loses it last. That also keeps break-pane off a window's last pane, where
// tmux would move the whole window rather than one pane out of it.
package plan

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/datapointchris/tmux-tree-editor/tree"
)

type Runner interface {
	Run(ctx context.Context, args ...string) (string, error)
}

// Kind is what a step does to the tree. It starts at 1, so a step built
// without a kind matches none of them.
type Kind int

const (
	Rename Kind = iota + 1
	Create
	Move
	Reorder
	Kill
	// Mechanic is a placeholder, title or layout command that another step needs.
	Mechanic
)

type Step struct {
	Kind Kind
	// ID is the tree id of the session, window or pane that the step acts on. A
	// reorder names the session or window it reorders within. A mechanic has none.
	ID string
	// Say is what the plan screen shows, and what an error names. It is text
	// for a person; code that sorts steps reads Kind.
	Say string
	// Args are tmux arguments. A "{+N}" or "{~N}" token, optionally followed by
	// ":" or ".", is a reference resolved before the step runs.
	Args []string
	// Bind names the references this step creates, one per field tmux prints
	// for its -P -F format.
	Bind []string
	// Guard is the target of a kill step. When tmux reports it can't find the
	// target, something already closed it, and the step is skipped rather than
	// failing. A guard still holding an unbound reference is skipped unrun.
	Guard string
	// Shown is false for steps nobody asked for: every mechanic, and a reorder
	// where the items that were already there keep their order.
	Shown bool
	// Do is a step that reads tmux while it runs, such as a reorder.
	Do func(ctx context.Context, r Runner, resolve func(string) string) error
}

const placeholderName = "tmux-tree-editor-placeholder"

// literal escapes a name, title or path for a tmux argument that tmux
// format-expands: -s, -n, -c, -T and the rename-session and rename-window
// names. tmux reads ## as one #, so text a program or a directory supplied
// stays text, and a #(...) in it never runs as a shell command.
func literal(s string) string { return strings.ReplaceAll(s, "#", "##") }

// ref wraps a tree id for use in Args: a placeholder id becomes a reference.
func ref(id string) string {
	if tree.IsNew(id) {
		return "{" + id + "}"
	}
	return id
}

// Shown counts the steps the user asked for.
func Shown(steps []Step) int {
	n := 0
	for _, s := range steps {
		if s.Shown {
			n++
		}
	}
	return n
}

type differ struct {
	base, live, want      tree.Tree
	lb, ll, lw            tree.Locations
	steps, cleanup, final []Step
	holders               int
}

func Diff(base, live, want tree.Tree) ([]Step, error) {
	want = want.Clone()
	want.Prune()
	d := &differ{base: base, live: live, want: want, lb: base.Locate(), ll: live.Locate(), lw: want.Locate()}
	if err := d.checkLive(); err != nil {
		return nil, err
	}
	d.renames()
	d.newSessions()
	d.holdSessions()
	d.holdWindows()
	d.windows()
	d.panes()
	d.order()
	d.kills()
	d.sessionOrder()
	return append(append(d.steps, d.cleanup...), d.final...), nil
}

func (d *differ) add(s Step) { d.steps = append(d.steps, s) }

func (d *differ) holder() string {
	d.holders++
	return fmt.Sprintf("{~%d}", d.holders)
}

func (d *differ) liveWindow(loc [2]int) tree.Window { return d.live.Sessions[loc[0]].Windows[loc[1]] }

func (d *differ) baseWindow(loc [2]int) tree.Window { return d.base.Sessions[loc[0]].Windows[loc[1]] }

func (d *differ) basePane(loc [3]int) tree.Pane {
	return d.base.Sessions[loc[0]].Windows[loc[1]].Panes[loc[2]]
}

func (d *differ) livePane(loc [3]int) tree.Pane {
	return d.live.Sessions[loc[0]].Windows[loc[1]].Panes[loc[2]]
}

func (d *differ) checkLive() error {
	for _, s := range d.want.Sessions {
		if _, ok := d.ll.Session[s.ID]; !ok && !tree.IsNew(s.ID) {
			return fmt.Errorf("session %q is gone since the editor loaded; press R to reload", s.Name)
		}
		for _, w := range s.Windows {
			if _, ok := d.ll.Window[w.ID]; !ok && !tree.IsNew(w.ID) {
				return fmt.Errorf("window %q is gone since the editor loaded; press R to reload", w.Name)
			}
			for _, p := range w.Panes {
				if _, ok := d.ll.Pane[p.ID]; !ok && !tree.IsNew(p.ID) {
					return fmt.Errorf("pane %s is gone since the editor loaded; press R to reload", p.ID)
				}
			}
		}
	}
	return nil
}

// renames runs only the names the edit changed from what was loaded. A name
// tmux or a program changed since loading, as automatic-rename and a shell's
// title do, is the server's and stays.
func (d *differ) renames() {
	for _, s := range d.want.Sessions {
		if tree.IsNew(s.ID) {
			continue
		}
		loaded := d.base.Sessions[d.lb.Session[s.ID]].Name
		if was := d.live.Sessions[d.ll.Session[s.ID]].Name; s.Name != loaded && s.Name != was {
			d.add(Step{Kind: Rename, ID: s.ID, Say: fmt.Sprintf("rename session %q to %q", was, s.Name), Args: []string{"rename-session", "-t", s.ID, literal(s.Name)}, Shown: true})
		}
		for _, w := range s.Windows {
			if tree.IsNew(w.ID) {
				continue
			}
			was := d.liveWindow(d.ll.Window[w.ID]).Name
			switch w.Name {
			case was, d.baseWindow(d.lb.Window[w.ID]).Name:
			case "":
				d.add(Step{Kind: Rename, ID: w.ID, Say: fmt.Sprintf("let window %q name itself", was), Args: []string{"set-window-option", "-t", w.ID, "automatic-rename", "on"}, Shown: true})
			default:
				d.add(Step{Kind: Rename, ID: w.ID, Say: fmt.Sprintf("rename window %q to %q", was, w.Name), Args: []string{"rename-window", "-t", w.ID, literal(w.Name)}, Shown: true})
			}
			for _, p := range w.Panes {
				if tree.IsNew(p.ID) {
					continue
				}
				if was := d.livePane(d.ll.Pane[p.ID]); p.Title != d.basePane(d.lb.Pane[p.ID]).Title && p.Title != was.Title {
					d.add(Step{Kind: Rename, ID: p.ID, Say: fmt.Sprintf("retitle pane %q to %q", d.live.Label(was), p.Title), Args: []string{"select-pane", "-t", p.ID, "-T", literal(p.Title)}, Shown: true})
					d.keepTitle(p.ID)
				}
			}
		}
	}
}

// keepTitle stops the program in a pane from overwriting the title the plan
// gave it, as shells and agents that set their own titles otherwise do at the
// next prompt.
func (d *differ) keepTitle(id string) {
	d.add(Step{Kind: Mechanic, Say: "keep the pane's title", Args: []string{"set-option", "-p", "-t", ref(id), "allow-set-title", "off"}})
}

// paneName is how a step names a pane: its label, then what it runs.
func (d *differ) paneName(p tree.Pane) string {
	name := fmt.Sprintf("%q", d.want.Label(p))
	if prog := p.Program(); prog != "" {
		name += " (" + prog + ")"
	}
	return name
}

func firstPath(s tree.Session) string {
	for _, w := range s.Windows {
		for _, p := range w.Panes {
			if p.Path != "" {
				return p.Path
			}
		}
	}
	return ""
}

func withPath(args []string, path string) []string {
	if path == "" {
		return args
	}
	return append(args, "-c", literal(path))
}

func (d *differ) newSessions() {
	for _, s := range d.want.Sessions {
		if !tree.IsNew(s.ID) {
			continue
		}
		h := d.holder()
		args := withPath([]string{"new-session", "-d", "-s", literal(s.Name), "-n", placeholderName}, firstPath(s))
		d.add(Step{Kind: Create, ID: s.ID, Say: fmt.Sprintf("create session %q", s.Name), Args: append(args, "-P", "-F", "#{session_id} #{window_id}"), Bind: []string{ref(s.ID), h}, Shown: true})
		d.cleanup = append(d.cleanup, Step{Kind: Mechanic, Say: "remove a placeholder window", Args: []string{"kill-window", "-t", h}, Guard: h})
	}
}

// holdSessions gives a placeholder window to a kept session whose own windows
// all move to other sessions, so it survives until windows arrive.
func (d *differ) holdSessions() {
	for _, s := range d.want.Sessions {
		if tree.IsNew(s.ID) {
			continue
		}
		leaving, staying := 0, 0
		for _, w := range d.live.Sessions[d.ll.Session[s.ID]].Windows {
			if loc, ok := d.lw.Window[w.ID]; ok && d.want.Sessions[loc[0]].ID != s.ID {
				leaving++
			} else {
				staying++
			}
		}
		if leaving > 0 && staying == 0 {
			h := d.holder()
			d.add(Step{Kind: Mechanic, Say: fmt.Sprintf("hold session %q open", s.Name), Args: []string{"new-window", "-d", "-t", s.ID + ":", "-n", placeholderName, "-P", "-F", "#{window_id}"}, Bind: []string{h}})
			d.cleanup = append(d.cleanup, Step{Kind: Mechanic, Say: "remove a placeholder window", Args: []string{"kill-window", "-t", h}, Guard: h})
		}
	}
}

// holdWindows gives a placeholder pane to any window whose panes all move out.
// A pane that will be killed still counts as staying, because kills run after
// every move.
func (d *differ) holdWindows() {
	for _, s := range d.live.Sessions {
		for _, w := range s.Windows {
			leaving, staying := 0, 0
			for _, p := range w.Panes {
				if loc, ok := d.lw.Pane[p.ID]; ok && d.want.Sessions[loc[0]].Windows[loc[1]].ID != w.ID {
					leaving++
				} else {
					staying++
				}
			}
			if leaving > 0 && staying == 0 {
				h := d.holder()
				d.add(Step{Kind: Mechanic, Say: fmt.Sprintf("hold window %q open", w.Name), Args: []string{"split-window", "-d", "-t", w.ID, "-P", "-F", "#{pane_id}"}, Bind: []string{h}})
				d.cleanup = append(d.cleanup, Step{Kind: Mechanic, Say: "remove a placeholder pane", Args: []string{"kill-pane", "-t", h}, Guard: h})
			}
		}
	}
}

func (d *differ) windows() {
	for _, s := range d.want.Sessions {
		target := ref(s.ID) + ":"
		for _, w := range s.Windows {
			switch {
			case tree.IsNew(w.ID):
				first := w.Panes[0]
				var args []string
				if tree.IsNew(first.ID) {
					args = []string{"new-window", "-d", "-t", target}
				} else {
					args = []string{"break-pane", "-d", "-s", first.ID, "-t", target}
				}
				if w.Name != "" {
					args = append(args, "-n", literal(w.Name))
				}
				if tree.IsNew(first.ID) {
					args = withPath(args, first.Path)
					d.add(Step{Kind: Create, ID: w.ID, Say: fmt.Sprintf("create window %q in session %q", w.Name, s.Name), Args: append(args, "-P", "-F", "#{window_id} #{pane_id}"), Bind: []string{ref(w.ID), ref(first.ID)}, Shown: true})
				} else {
					d.add(Step{Kind: Move, ID: first.ID, Say: fmt.Sprintf("move pane %s into a new window in session %q", d.paneName(first), s.Name), Args: append(args, "-P", "-F", "#{window_id}"), Bind: []string{ref(w.ID)}, Shown: true})
				}
			case d.live.Sessions[d.ll.Window[w.ID][0]].ID != s.ID:
				d.add(Step{Kind: Move, ID: w.ID, Say: fmt.Sprintf("move window %q to session %q", w.Name, s.Name), Args: []string{"move-window", "-d", "-s", w.ID, "-t", target}, Shown: true})
			}
		}
	}
}

func (d *differ) panes() {
	for _, s := range d.want.Sessions {
		for _, w := range s.Windows {
			for i, p := range w.Panes {
				if tree.IsNew(w.ID) && i == 0 {
					if tree.IsNew(p.ID) && p.Title != "" {
						d.add(Step{Kind: Mechanic, Say: "title the new pane", Args: []string{"select-pane", "-t", ref(p.ID), "-T", literal(p.Title)}})
						d.keepTitle(p.ID)
					}
					continue
				}
				anchor := ref(w.ID)
				if i > 0 {
					anchor = ref(w.Panes[i-1].ID)
				}
				split := "-h"
				if p.Stacked {
					split = "-v"
				}
				switch {
				case tree.IsNew(p.ID):
					args := withPath([]string{"split-window", "-d", split, "-t", anchor}, p.Path)
					d.add(Step{Kind: Create, ID: p.ID, Say: fmt.Sprintf("create a pane in window %q", w.Name), Args: append(args, "-P", "-F", "#{pane_id}"), Bind: []string{ref(p.ID)}, Shown: true})
					if p.Title != "" {
						d.add(Step{Kind: Mechanic, Say: "title the new pane", Args: []string{"select-pane", "-t", ref(p.ID), "-T", literal(p.Title)}})
						d.keepTitle(p.ID)
					}
				case d.windowOfLivePane(p.ID) != w.ID:
					d.add(Step{Kind: Move, ID: p.ID, Say: fmt.Sprintf("move pane %s into window %q", d.paneName(p), w.Name), Args: []string{"join-pane", "-d", split, "-s", p.ID, "-t", anchor}, Shown: true})
				default:
					continue
				}
				d.add(Step{Kind: Mechanic, Say: "even the panes around it", Args: []string{"select-layout", "-E", "-t", ref(p.ID)}})
			}
		}
	}
}

func (d *differ) windowOfLivePane(id string) string {
	loc := d.ll.Pane[id]
	return d.live.Sessions[loc[0]].Windows[loc[1]].ID
}

// order adds a reorder step for each session and window whose wanted ids
// differ from its live ones. Where they match, nothing moved into, out of or
// within it, so the step would list it and swap nothing.
func (d *differ) order() {
	for _, s := range d.want.Sessions {
		ids := make([]string, len(s.Windows))
		for i, w := range s.Windows {
			ids[i] = ref(w.ID)
		}
		var live []string
		if !tree.IsNew(s.ID) {
			live = windowIDs(d.live.Sessions[d.ll.Session[s.ID]].Windows)
		}
		if !slices.Equal(ids, live) {
			say := ""
			if !tree.IsNew(s.ID) && d.reordered(ids, live) {
				say = fmt.Sprintf("reorder the windows of session %q", s.Name)
			}
			d.add(Step{Kind: Reorder, ID: s.ID, Say: say, Shown: say != "", Do: reorder("list-windows", "#{window_id}", "swap-window", ref(s.ID), ids)})
		}
		for _, w := range s.Windows {
			pids := make([]string, len(w.Panes))
			for i, p := range w.Panes {
				pids[i] = ref(p.ID)
			}
			var live []string
			if !tree.IsNew(w.ID) {
				live = paneIDs(d.liveWindow(d.ll.Window[w.ID]).Panes)
			}
			if slices.Equal(pids, live) {
				continue
			}
			say := ""
			if !tree.IsNew(w.ID) && d.reordered(pids, live) {
				say = fmt.Sprintf("reorder the panes of window %q", w.Name)
			}
			d.add(Step{Kind: Reorder, ID: w.ID, Say: say, Shown: say != "", Do: reorder("list-panes", "#{pane_id}", "swap-pane", ref(w.ID), pids)})
		}
	}
}

// sessionOrder rebuilds each session that would otherwise sit out of the
// order want gives it. Sessions are shown in creation order, the order of
// their ids, and tmux can neither swap nor renumber one, so the only way to
// move a session later is to recreate it. A new session's id comes after
// every live one, in the order newSessions creates them. Once one session is
// rebuilt, every session after it in want is rebuilt too, since a rebuilt
// session's id is higher than any it passed.
func (d *differ) sessionOrder() {
	next := 0
	for _, s := range d.live.Sessions {
		next = max(next, tree.SessionNumber(s.ID)+1)
	}
	highest, rebuilding, prev := -1, false, ""
	for _, s := range d.want.Sessions {
		n := tree.SessionNumber(s.ID)
		if tree.IsNew(s.ID) {
			n, next = next, next+1
		}
		if !rebuilding && n > highest {
			highest = n
		} else {
			rebuilding = true
			say := fmt.Sprintf("move session %q to the front", s.Name)
			if prev != "" {
				say = fmt.Sprintf("move session %q after %q", s.Name, prev)
			}
			d.final = append(d.final, Step{Kind: Move, ID: s.ID, Say: say, Shown: true, Do: rebuild(ref(s.ID), s.Name)})
		}
		prev = s.Name
	}
}

const rebuildName = "tmux-tree-editor-rebuild"

func lines(out string) []string {
	if out == "" {
		return nil
	}
	return strings.Split(out, "\n")
}

// rebuild recreates a session at the end of the creation order, as the
// status-line session switchers that order by id do it. A fresh session
// takes the old one's clients first, so none is detached when the old one
// closes, then its windows by id, in index order, then its name. The
// windows and their panes keep running; session options and environment
// set on the old session are not carried.
func rebuild(id, name string) func(context.Context, Runner, func(string) string) error {
	return func(ctx context.Context, r Runner, resolve func(string) string) error {
		old := resolve(id)
		current, err := r.Run(ctx, "display-message", "-p", "-t", old, "#{window_id}")
		if err != nil {
			return err
		}
		out, err := r.Run(ctx, "new-session", "-d", "-s", rebuildName, "-n", placeholderName, "-P", "-F", "#{session_id} #{window_id}")
		if err != nil {
			return err
		}
		fields := strings.Fields(out)
		if len(fields) != 2 {
			return fmt.Errorf("tmux printed %q, expected a session and a window id", out)
		}
		fresh, holder := fields[0], fields[1]
		clients, err := r.Run(ctx, "list-clients", "-t", old, "-F", "#{client_name}")
		if err != nil {
			return err
		}
		for _, c := range lines(clients) {
			if _, err := r.Run(ctx, "switch-client", "-c", c, "-t", fresh); err != nil {
				return err
			}
		}
		windows, err := r.Run(ctx, "list-windows", "-t", old, "-F", "#{window_id}")
		if err != nil {
			return err
		}
		for _, w := range lines(windows) {
			if _, err := r.Run(ctx, "move-window", "-d", "-s", w, "-t", fresh+":"); err != nil {
				return err
			}
		}
		for _, args := range [][]string{
			{"kill-window", "-t", holder},
			{"rename-session", "-t", fresh, literal(name)},
			{"select-window", "-t", current},
		} {
			if _, err := r.Run(ctx, args...); err != nil {
				return err
			}
		}
		return nil
	}
}

// reordered reports whether the ids that were already live here appear in a
// different relative order in want.
func (d *differ) reordered(want, live []string) bool {
	present := map[string]bool{}
	for _, id := range live {
		present[id] = true
	}
	var kept []string
	for _, id := range want {
		if present[id] {
			kept = append(kept, id)
		}
	}
	keptSet := map[string]bool{}
	for _, id := range kept {
		keptSet[id] = true
	}
	var was []string
	for _, id := range live {
		if keptSet[id] {
			was = append(was, id)
		}
	}
	return strings.Join(kept, " ") != strings.Join(was, " ")
}

func windowIDs(ws []tree.Window) []string {
	out := make([]string, len(ws))
	for i, w := range ws {
		out[i] = w.ID
	}
	return out
}

func paneIDs(ps []tree.Pane) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = p.ID
	}
	return out
}

// reorder puts the items it manages into the wanted order inside the slots
// they already occupy, swapping by id. Items it does not manage, such as a
// placeholder or a window opened elsewhere, keep their slots.
func reorder(list, format, swap, parent string, want []string) func(context.Context, Runner, func(string) string) error {
	return func(ctx context.Context, r Runner, resolve func(string) string) error {
		out, err := r.Run(ctx, list, "-t", resolve(parent), "-F", format)
		if err != nil {
			return err
		}
		current := strings.Split(out, "\n")
		managed := map[string]bool{}
		var desired []string
		for _, id := range want {
			id = resolve(id)
			managed[id] = true
			desired = append(desired, id)
		}
		var slots []int
		for i, id := range current {
			if managed[id] {
				slots = append(slots, i)
			}
		}
		var order []string
		for _, id := range desired {
			for _, c := range current {
				if c == id {
					order = append(order, id)
					break
				}
			}
		}
		for k, id := range order {
			at := current[slots[k]]
			if at == id {
				continue
			}
			if _, err := r.Run(ctx, swap, "-d", "-s", id, "-t", at); err != nil {
				return err
			}
			for i, c := range current {
				if c == id {
					current[i] = at
				}
			}
			current[slots[k]] = id
		}
		return nil
	}
}

func (d *differ) kills() {
	killedSession := map[string]bool{}
	killedWindow := map[string]bool{}
	for _, s := range d.base.Sessions {
		loc, live := d.ll.Session[s.ID]
		if _, kept := d.lw.Session[s.ID]; kept || !live {
			continue
		}
		whole := true
		for _, w := range d.live.Sessions[loc].Windows {
			_, inBase := d.lb.Window[w.ID]
			_, moved := d.lw.Window[w.ID]
			if !inBase || moved || !d.allPanesFromBase(w) {
				whole = false
			}
		}
		if whole {
			killedSession[s.ID] = true
			d.add(Step{Kind: Kill, ID: s.ID, Say: fmt.Sprintf("kill session %q", s.Name), Args: []string{"kill-session", "-t", s.ID}, Guard: s.ID, Shown: true})
		}
	}
	for _, s := range d.base.Sessions {
		for _, w := range s.Windows {
			loc, live := d.ll.Window[w.ID]
			if _, kept := d.lw.Window[w.ID]; kept || !live || killedSession[d.live.Sessions[loc[0]].ID] {
				continue
			}
			// A window whose panes moved elsewhere closes when the last one
			// leaves; the panes it still holds, if any, are killed one by one.
			if lw := d.liveWindow(loc); d.allPanesFromBase(lw) && !d.anyPaneKept(lw) {
				killedWindow[w.ID] = true
				d.add(Step{Kind: Kill, ID: w.ID, Say: fmt.Sprintf("kill window %q", w.Name), Args: []string{"kill-window", "-t", w.ID}, Guard: w.ID, Shown: true})
			}
		}
	}
	for _, s := range d.base.Sessions {
		for _, w := range s.Windows {
			for _, p := range w.Panes {
				loc, live := d.ll.Pane[p.ID]
				if _, kept := d.lw.Pane[p.ID]; kept || !live {
					continue
				}
				owner := d.live.Sessions[loc[0]]
				if killedSession[owner.ID] || killedWindow[owner.Windows[loc[1]].ID] {
					continue
				}
				d.add(Step{Kind: Kill, ID: p.ID, Say: fmt.Sprintf("kill pane %s", d.paneName(d.livePane(loc))), Args: []string{"kill-pane", "-t", p.ID}, Guard: p.ID, Shown: true})
			}
		}
	}
}

func (d *differ) anyPaneKept(w tree.Window) bool {
	for _, p := range w.Panes {
		if _, ok := d.lw.Pane[p.ID]; ok {
			return true
		}
	}
	return false
}

// allPanesFromBase reports whether killing the whole window would kill only
// panes the editor loaded, never one opened elsewhere since.
func (d *differ) allPanesFromBase(w tree.Window) bool {
	for _, p := range w.Panes {
		if _, ok := d.lb.Pane[p.ID]; !ok {
			return false
		}
	}
	return true
}

// targetGone reports whether a step failed because tmux could not find its
// target. kill-session, kill-window and kill-pane resolve their target
// strictly and fail with "can't find session", "can't find window" or "can't
// find pane", unlike display-message, which falls back to another pane.
func targetGone(err error) bool {
	return strings.Contains(err.Error(), "can't find ")
}

// Apply runs the steps in order and stops at the first failure, returning how
// many ran.
func Apply(ctx context.Context, r Runner, steps []Step) (int, error) {
	refs := map[string]string{}
	resolve := func(arg string) string {
		if !strings.HasPrefix(arg, "{") {
			return arg
		}
		end := strings.Index(arg, "}")
		if end < 0 {
			return arg
		}
		if real, ok := refs[arg[:end+1]]; ok {
			return real + arg[end+1:]
		}
		return arg
	}
	for i, st := range steps {
		if st.Guard != "" && strings.HasPrefix(resolve(st.Guard), "{") {
			continue
		}
		if st.Do != nil {
			if err := st.Do(ctx, r, resolve); err != nil {
				return i, fmt.Errorf("%s: %w", st.Say, err)
			}
			continue
		}
		args := make([]string, len(st.Args))
		for k, a := range st.Args {
			args[k] = resolve(a)
		}
		out, err := r.Run(ctx, args...)
		if err != nil {
			if st.Guard != "" && targetGone(err) {
				continue
			}
			return i, fmt.Errorf("%s: %w", st.Say, err)
		}
		if len(st.Bind) > 0 {
			fields := strings.Fields(out)
			if len(fields) < len(st.Bind) {
				return i, fmt.Errorf("%s: tmux printed %q, expected %d ids", st.Say, out, len(st.Bind))
			}
			for k, name := range st.Bind {
				refs[name] = fields[k]
			}
		}
	}
	return len(steps), nil
}
