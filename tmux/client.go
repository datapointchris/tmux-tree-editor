// Package tmux runs the tmux binary and reads a server into a tree.
//
// Every call goes through Run, which puts the socket flag on every command.
// Given a socket, it also strips $TMUX and $TMUX_PANE from the child's
// environment: tmux reads $TMUX to find the server a client is inside, so a
// command run from inside a session with the variable intact can reach the
// user's live server whatever other flags it carries.
package tmux

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/datapointchris/tmux-tree-editor/tree"
)

// ErrNoTmux is the error Run returns when no tmux binary is on PATH.
var ErrNoTmux = errors.New("no tmux binary on PATH")

// waitDelay is how long Run waits, once its context has killed tmux, for
// whatever still holds tmux's output pipes before closing them. The deadline
// has already passed by then, so it is short.
const waitDelay = 3 * time.Second

type Client struct {
	// Socket is the flag pair naming the server: {"-L", name}, {"-S", path},
	// or nil for the server the caller is attached to.
	Socket []string
}

func (c Client) Run(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "tmux", append(append([]string{}, c.Socket...), args...)...)
	// The context kills tmux alone. Output and the stderr buffer read through
	// pipes, and Wait blocks until every process holding their write ends has
	// exited, so without WaitDelay a descendant could hold the call past the
	// deadline.
	cmd.WaitDelay = waitDelay
	if len(c.Socket) > 0 {
		cmd.Env = withoutClientVars(os.Environ())
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	// The context is asked first: a killed tmux returns a signaled exit, which
	// would otherwise read as tmux refusing the command.
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return "", fmt.Errorf("tmux %s timed out: %w", args[0], ctx.Err())
	case ctx.Err() != nil:
		return "", fmt.Errorf("tmux %s: %w", args[0], ctx.Err())
	case errors.Is(err, exec.ErrWaitDelay):
		// tmux exited 0, and something it started still held a pipe when the
		// delay closed it. The output tmux wrote is whole.
		err = nil
	}
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return "", ErrNoTmux
		}
		// tmux's stderr says what went wrong. The arguments, a list-panes
		// format among them, and the exit status add nothing a reader can act on.
		reason := strings.TrimSpace(stderr.String())
		if reason == "" {
			reason = err.Error()
		}
		return "", fmt.Errorf("tmux %s: %s", args[0], reason)
	}
	return strings.TrimRight(string(out), "\n"), nil
}

func withoutClientVars(env []string) []string {
	out := env[:0:0]
	for _, kv := range env {
		if strings.HasPrefix(kv, "TMUX=") || strings.HasPrefix(kv, "TMUX_PANE=") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

const (
	paneFormat = "#{session_id}\t#{session_name}\t#{window_id}\t#{window_name}\t#{pane_id}\t#{pane_title}\t#{pane_current_command}\t#{pane_current_path}\t#{pane_width}\t#{pane_height}\t#{host_short}"
	fields     = 11
)

// Read lists every pane on the server: sessions in creation order, which is
// the order of their ids and of choose-tree's default, then windows by index,
// then panes by index. tmux itself lists sessions by name.
func (c Client) Read(ctx context.Context) (tree.Tree, error) {
	out, err := c.Run(ctx, "list-panes", "-a", "-F", paneFormat)
	if err != nil {
		return tree.Tree{}, err
	}
	var t tree.Tree
	if home, err := c.Run(ctx, "show-environment", "-g", "HOME"); err == nil {
		t.Home = strings.TrimPrefix(home, "HOME=")
	}
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			continue
		}
		f := strings.SplitN(line, "\t", fields)
		if len(f) != fields {
			return tree.Tree{}, fmt.Errorf("unreadable list-panes line: %q", line)
		}
		t.Host = f[10]
		width, _ := strconv.Atoi(f[8])
		height, _ := strconv.Atoi(f[9])
		if n := len(t.Sessions); n == 0 || t.Sessions[n-1].ID != f[0] {
			t.Sessions = append(t.Sessions, tree.Session{ID: f[0], Name: f[1]})
		}
		s := &t.Sessions[len(t.Sessions)-1]
		if n := len(s.Windows); n == 0 || s.Windows[n-1].ID != f[2] {
			s.Windows = append(s.Windows, tree.Window{ID: f[2], Name: f[3]})
		}
		w := &s.Windows[len(s.Windows)-1]
		w.Panes = append(w.Panes, tree.Pane{ID: f[4], Title: f[5], Command: f[6], Path: f[7], Width: width, Height: height})
	}
	sort.SliceStable(t.Sessions, func(i, j int) bool {
		return tree.SessionNumber(t.Sessions[i].ID) < tree.SessionNumber(t.Sessions[j].ID)
	})
	return t, nil
}

// Capture returns the last lines a pane shows, colors included, for the
// preview column. A pane tmux could not read is an error, never an empty
// screen.
func (c Client) Capture(ctx context.Context, paneID string, lines int) (string, error) {
	out, err := c.Run(ctx, "capture-pane", "-p", "-e", "-t", paneID)
	if err != nil {
		return "", err
	}
	rows := strings.Split(strings.TrimRight(out, "\n "), "\n")
	if len(rows) > lines {
		rows = rows[len(rows)-lines:]
	}
	return strings.Join(rows, "\n"), nil
}
