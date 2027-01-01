package ui

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/datapointchris/tmux-tree-editor/plan"
	"github.com/datapointchris/tmux-tree-editor/tree"
)

// Colors are palette slots rather than hex, so they follow the terminal theme.
var (
	accent     = lipgloss.Color("6")
	faint      = lipgloss.NewStyle().Faint(true)
	title      = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("5"))
	header     = lipgloss.NewStyle().Bold(true).Faint(true)
	headerOn   = lipgloss.NewStyle().Bold(true).Foreground(accent).Underline(true)
	cursorOn   = lipgloss.NewStyle().Bold(true).Foreground(accent).Reverse(true)
	cursorOff  = lipgloss.NewStyle().Bold(true).Foreground(accent)
	program    = lipgloss.NewStyle().Foreground(lipgloss.Color("3"))
	keySt      = lipgloss.NewStyle().Bold(true).Foreground(accent)
	stagedSt   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("3"))
	killedSt   = lipgloss.NewStyle().Foreground(lipgloss.Color("1")).Strikethrough(true)
	cutSt      = lipgloss.NewStyle().Foreground(lipgloss.Color("3"))
	selectedSt = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("5"))
	newSt      = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	changeSt   = lipgloss.NewStyle().Foreground(lipgloss.Color("4"))
	rule       = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	reset      = "\x1b[0m"
)

// printable is text tmux holds, such as a name, a title or a directory, with
// nothing left in it that a terminal would act on. A plan step or a status
// message that quotes such text, or a tmux error, is drawn through it too.
// Any program in a pane can set its title and the command tmux reports, and
// a directory or window name can hold any byte, so drawn as given it could
// set the clipboard, retitle the terminal or overwrite the rows around it.
// ansi.Strip removes escape sequences but keeps the control bytes a terminal
// executes, such as BEL and CR, so every control rune goes as well. The tree
// and the plan keep the text as tmux gave it.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, ansi.Strip(s))
}

func fit(s string, w int) string {
	s = ansi.Truncate(s, w, "…")
	if n := ansi.StringWidth(s); n < w {
		s += strings.Repeat(" ", w-n)
	}
	return s
}

// block lays lines into a w by h box. Each line ends with a reset, so a color
// a captured pane leaves open stops at its column.
func block(lines []string, w, h int) string {
	out := make([]string, h)
	for i := range out {
		if i < len(lines) {
			out[i] = fit(lines[i], w) + reset
		} else {
			out[i] = strings.Repeat(" ", w)
		}
	}
	return strings.Join(out, "\n")
}

func (m *Model) widths() []int {
	if m.width >= 110 {
		usable := m.width - 3
		s, w, p := usable*14/100, usable*26/100, usable*24/100
		return []int{s, w, p, usable - s - w - p}
	}
	usable := m.width - 2
	s, w := usable*25/100, usable*40/100
	return []int{s, w, usable - s - w}
}

// columnHeader names a column by the plural of the kind it lists.
func (m *Model) columnHeader(col int) string {
	name := kinds[col] + "s"
	if col == m.col {
		return headerOn.Render(name)
	}
	return header.Render(name)
}

type mark struct {
	glyph string
	style lipgloss.Style
}

func (m *Model) markFor(id string) mark {
	switch {
	case m.killed[id]:
		return mark{"✗", killedSt}
	case m.isCut(id):
		return mark{"✂", cutSt}
	case m.selected[id]:
		return mark{"●", selectedSt}
	case tree.IsNew(id):
		return mark{"+", newSt}
	case m.moved[id]:
		return mark{"→", changeSt}
	case m.renamed[id]:
		return mark{"✎", changeSt}
	}
	return mark{" ", lipgloss.NewStyle()}
}

// row draws one entry: its mark in the mark's color, then its text. The
// selected entry of each column is drawn in the accent color, as a bar in
// the column the cursor is in.
func (m *Model) row(mk mark, text, note string, col, index, w int) string {
	glyph := mk.style.Render(mk.glyph) + " "
	if note != "" {
		note = "  " + note
	}
	if index == m.cur[col] {
		if col == m.col {
			return glyph + cursorOn.Render(fit(ansi.Strip(text)+note, w-2))
		}
		return glyph + cursorOff.Render(ansi.Strip(text)) + faint.Render(note)
	}
	if mk.glyph != " " {
		text = mk.style.Render(ansi.Strip(text))
	}
	return glyph + text + faint.Render(note)
}

func (m *Model) sessionsView(w, h int) string {
	lines := []string{m.columnHeader(sessionsCol)}
	for i, s := range m.want.Sessions {
		note := ""
		if m.sessionCloses(s.ID) {
			note = "closes"
		}
		lines = append(lines, m.row(m.markFor(s.ID), printable(s.Name), note, sessionsCol, i, w))
	}
	return block(lines, w, h)
}

func (m *Model) windowsView(w, h int) string {
	lines := []string{m.columnHeader(windowsCol)}
	s := m.session()
	if s == nil {
		return block(lines, w, h)
	}
	for i, win := range s.Windows {
		name := printable(win.Name)
		if name == "" {
			name = "(names itself)"
		}
		note := ""
		switch n := len(win.Panes); {
		case m.windowCloses(win.ID):
			note = "closes"
		case n > 1:
			note = fmt.Sprintf("%d panes", n)
		}
		lines = append(lines, m.row(m.markFor(win.ID), name, note, windowsCol, i, w))
	}
	return block(lines, w, h)
}

func (m *Model) paneText(p tree.Pane) string {
	label := printable(m.want.Label(p))
	if tree.IsNew(p.ID) && label == "" {
		label = "(new pane)"
	}
	if prog := printable(p.Program()); prog != "" {
		return program.Render(prog) + "  " + label
	}
	return label
}

func (m *Model) panesView(w, h int) string {
	lines := []string{m.columnHeader(panesCol)}
	win := m.window()
	if win == nil {
		return block(lines, w, h)
	}
	for i, p := range win.Panes {
		note := ""
		if i > 0 && (m.moved[p.ID] || tree.IsNew(p.ID)) {
			note = "beside"
			if p.Stacked {
				note = "below"
			}
		}
		lines = append(lines, m.row(m.markFor(p.ID), m.paneText(p), note, panesCol, i, w))
	}
	return block(lines, w, h)
}

func (m *Model) previewView(w, h int) string {
	lines := []string{header.Render("preview")}
	if p := m.shown; p != nil {
		details := []string{}
		if prog := p.Program(); prog != "" {
			details = append(details, printable(prog))
		} else if p.Command != "" {
			details = append(details, printable(p.Command))
		}
		if p.Path != "" {
			details = append(details, printable(m.want.Short(p.Path)))
		}
		if p.Width > 0 {
			details = append(details, fmt.Sprintf("%d×%d", p.Width, p.Height))
		}
		lines = append(lines, faint.Render(strings.Join(details, " · ")), rule.Render(strings.Repeat("─", w)))
	}
	rows := strings.Split(m.preview, "\n")
	if room := h - len(lines); len(rows) > room {
		rows = rows[len(rows)-room:]
	}
	return block(append(lines, rows...), w, h)
}

func (m *Model) header() string {
	staged := faint.Render("nothing staged")
	if m.staged > 0 {
		staged = stagedSt.Render(fmt.Sprintf("%d staged", m.staged)) + faint.Render("  w or q shows the plan")
	}
	if n := len(m.selected); n > 0 {
		staged += "  " + selectedSt.Render(fmt.Sprintf("%d %ss selected", n, kinds[m.selKind]))
	}
	return fit(title.Render("tmux-tree-editor")+"  "+staged, m.width)
}

// keyHint colors the key of a hint such as "x cut".
func keyHint(hint string) string {
	key, rest, _ := strings.Cut(hint, " ")
	return keySt.Render(key) + " " + faint.Render(rest)
}

// keyHints renders the hints of table, each key colored, joined by sep.
func keyHints(table []action, sep string) string {
	shown := hints(table)
	for i, h := range shown {
		shown[i] = keyHint(h)
	}
	return strings.Join(shown, sep)
}

const footerSep = "  "

// hintLines packs the hints of table into lines no wider than w, each key
// colored. A line breaks only between hints, so no hint is cut in two and
// none is lost past the right edge.
func hintLines(table []action, w int) []string {
	var lines []string
	line, width := "", 0
	for _, h := range hints(table) {
		n := ansi.StringWidth(h)
		if width > 0 && width+len(footerSep)+n > w {
			lines = append(lines, line)
			line, width = "", 0
		}
		if width > 0 {
			line += footerSep
			width += len(footerSep)
		}
		line += keyHint(h)
		width += n
	}
	if line != "" {
		lines = append(lines, line)
	}
	return lines
}

// columnHeight is the height of the columns: the screen less the header, the
// footer's status line and as many lines as the footer's hints take.
func (m *Model) columnHeight() int {
	return max(m.height-2-len(hintLines(actions, m.width)), 1)
}

func (m *Model) footer() string {
	var top string
	switch m.mode {
	case renaming, creating:
		top = m.input.View()
	case quitting:
		top = fmt.Sprintf("discard %d staged changes and quit?  ", m.staged) + keyHints(quitKeys, "  ")
		if m.status != "" {
			top = printable(m.status) + "; " + top
		}
	case moving:
		top = "moving: " + strings.Join(hints(moveKeys), ", ")
	default:
		top = printable(m.status)
	}
	lines := []string{fit(top, m.width)}
	for _, l := range hintLines(actions, m.width) {
		lines = append(lines, fit(l, m.width))
	}
	return strings.Join(lines, "\n")
}

func (m *Model) View() string {
	if m.width == 0 || m.height < 5 {
		return ""
	}
	switch m.mode {
	case reviewing:
		return m.reviewView()
	case helping:
		return m.helpView()
	}
	h := m.columnHeight()
	ws := m.widths()
	cols := []string{m.sessionsView(ws[0], h), m.windowsView(ws[1], h), m.panesView(ws[2], h)}
	if len(ws) == 4 {
		cols = append(cols, m.previewView(ws[3], h))
	}
	sep := rule.Render(strings.TrimSuffix(strings.Repeat("│\n", h), "\n"))
	parts := make([]string, 0, 2*len(cols))
	for i, c := range cols {
		if i > 0 {
			parts = append(parts, sep)
		}
		parts = append(parts, c)
	}
	return m.header() + "\n" + lipgloss.JoinHorizontal(lipgloss.Top, parts...) + "\n" + m.footer()
}

// kindStyle colors a plan step by its kind. A kind with no case here is drawn
// uncolored.
func kindStyle(kind plan.Kind) lipgloss.Style {
	switch kind {
	case plan.Kill:
		return killedSt.Strikethrough(false)
	case plan.Create:
		return newSt
	case plan.Move:
		return lipgloss.NewStyle().Foreground(accent)
	case plan.Rename:
		return changeSt
	case plan.Reorder:
		return lipgloss.NewStyle().Foreground(lipgloss.Color("5"))
	case plan.Mechanic:
		return faint
	}
	return lipgloss.NewStyle()
}

func (m *Model) reviewView() string {
	heading := "apply 1 change to tmux?"
	if shown := plan.Shown(m.steps); shown != 1 {
		heading = fmt.Sprintf("apply %d changes to tmux?", shown)
	}
	lines := []string{title.Render(heading), ""}
	n, mechanics := 0, 0
	for _, s := range m.steps {
		switch {
		case s.Shown:
			n++
			lines = append(lines, faint.Render(fmt.Sprintf("  %2d  ", n))+kindStyle(s.Kind).Render(printable(s.Say)))
		case s.Kind == plan.Mechanic:
			mechanics++
		}
	}
	switch {
	case mechanics == 1:
		lines = append(lines, "", faint.Render("  plus 1 placeholder, title or layout command around them"))
	case mechanics > 1:
		lines = append(lines, "", faint.Render(fmt.Sprintf("  plus %d placeholder, title and layout commands around them", mechanics)))
	}
	lines = append(lines, "", keyHints(m.reviewTable(), "   "))
	return block(lines, m.width, m.height)
}

// keyLabel names the keys of a row for the ? overlay. A key that is only
// whitespace, such as the space bar's " ", is named by another key of the row.
func keyLabel(a action) string {
	var shown []string
	for _, k := range a.keys {
		if strings.TrimSpace(k) != "" {
			shown = append(shown, k)
		}
	}
	return strings.Join(shown, " ")
}

// helpRows lists every key beside its description for the ? overlay. The key
// column is as wide as the widest label, and a description longer than the
// room left wraps under the description column rather than running past the
// screen.
func (m *Model) helpRows() []string {
	keyWidth := 0
	for _, a := range actions {
		keyWidth = max(keyWidth, ansi.StringWidth(keyLabel(a)))
	}
	hang := 2 + keyWidth + 2
	var rows []string
	for _, a := range actions {
		lead := "  " + keySt.Render(fmt.Sprintf("%-*s", keyWidth, keyLabel(a))) + "  "
		for i, row := range strings.Split(ansi.Wrap(a.help, max(m.width-hang, 10), ""), "\n") {
			if i > 0 {
				lead = strings.Repeat(" ", hang)
			}
			rows = append(rows, lead+row)
		}
	}
	return rows
}

// helpRoom is how many of the overlay's rows fit between its title and its
// closing hint, each with a blank line beside it.
func (m *Model) helpRoom() int { return max(m.height-4, 1) }

// scrollHelp moves the overlay's rows by delta, kept within what scrolling
// can show.
func (m *Model) scrollHelp(delta int) {
	m.helpTop = min(max(m.helpTop+delta, 0), max(len(m.helpRows())-m.helpRoom(), 0))
}

// helpView shows the overlay. A list taller than the screen scrolls under a
// title and a closing hint that stay put, so no row is cut off the bottom.
func (m *Model) helpView() string {
	rows, room := m.helpRows(), m.helpRoom()
	closing := "any key closes this"
	if len(rows) > room {
		top := min(m.helpTop, len(rows)-room)
		rows = rows[top : top+room]
		closing = "j/k scroll, any other key closes this"
	}
	lines := append([]string{title.Render("keys"), ""}, rows...)
	lines = append(lines, "", faint.Render(closing))
	return block(lines, m.width, m.height)
}
