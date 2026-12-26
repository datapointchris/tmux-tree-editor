package ui

import "testing"

func TestPrintableKeepsTheVisibleTextAndDropsEveryTerminalControl(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"osc clipboard ended by bel", "a\x1b]52;c;cHduZWQ=\x07b", "ab"},
		{"osc title ended by st", "a\x1b]0;title\x1b\\b", "ab"},
		{"csi clear and color", "a\x1b[2J\x1b[31mb", "ab"},
		{"c1 csi leaves its parameters as text", "a\u009b1Ab", "a1Ab"},
		{"raw c1 csi", "a\x9b1Ab", "ab"},
		{"charset escape", "a\x1b(Bb", "ab"},
		{"c0 bytes and del", "a\x07\r\x00\tb\x7f", "ab"},
		{"plain text", "~/src/infra ✎", "~/src/infra ✎"},
	} {
		if got := printable(c.in); got != c.want {
			t.Errorf("%s: printable(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}
