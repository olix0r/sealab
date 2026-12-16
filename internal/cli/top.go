package cli

import (
	"context"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/gdamore/tcell/v2"
	"golang.org/x/term"

	"sealab/internal/top"
)

const topViewHelp = `Watch realms, tasks and their telemetry in a terminal.

The command fills the terminal with the tree of realms and tasks, with the
state, processor, processor time, memory, model calls, tokens and model of each
line. It reads the host and changes nothing.
MODEL names the model of a line's calls, or counts the models when there
are more than one.
TOTAL, under the head, sums every line, hidden ones too, and stays in sight.
A realm's line shows the realm as a whole: its memory, its processor and its
processor time include every task and realm below it.
A realm's line keeps the calls of what ran below it after its removal.
In a task, it shows the realms and the tasks that the task can list, with no
calls, and the task itself on the first line under TOTAL with its own calls:
the read service gives a task its own path alone.

It needs a terminal on standard input and standard output; with no terminal
it fails. With no read service at the socket, the tree has no calls or
tokens.

Each line of a task, of a realm and TOTAL has a view with its spans: the line
of a task has the view of "sealab view task TASK", a line of a realm the view
of "sealab view realm REALM", and TOTAL the view of the host, "sealab view
realm" with no REALM. The line "removed", and each line that has no stream,
has none. The view opens in a new pane of Rex and, with no Rex, in place of
the tree, where Esc gives the tree back. Opening a line a second time gives
the focus to its pane.

Keys:
  Up, Down, the mouse  select a line
  Enter, o, a double click
                       open the view of the selected line
  /                    filter the tree by a part of a name
  e                    show or hide the tasks that ended
  Esc                  clear the filter
  q, Ctrl-C            quit

Usage:
  sealab top

Options:
  -h, --help  print this help

` + guideLine + "\n"

// runTop runs the view of the socket on the terminal.
func runTop(rest []string, stdin io.Reader, stdout, stderr io.Writer, getenv Getenv) int {
	switch {
	case len(rest) == 1 && (rest[0] == "-h" || rest[0] == "--help" || rest[0] == "-help"):
		io.WriteString(stdout, topViewHelp)
		return 0
	case len(rest) > 0:
		return report(usagef("\"sealab top\" takes no argument, and %q is one", rest[0]), false, usageOf(topViewHelp), stdout, stderr)
	}
	if !isTTY(stdin) || !isTTY(stdout) {
		return report(failf("unavailable", "sealab top needs a terminal on standard input and standard output"), false, "", stdout, stderr)
	}
	socket, err := socketPath(getenv)
	if err != nil {
		return report(err, false, "", stdout, stderr)
	}
	screen, err := newScreen()
	if err != nil {
		return report(failf("unavailable", "sealab top: the terminal: %v", err), false, "", stdout, stderr)
	}
	// Run takes a started screen: tview would start it, drop the error,
	// and panic on a screen that did not start, as with no /dev/tty.
	if err := screen.Init(); err != nil {
		return report(failf("unavailable", "sealab top: the terminal does not start: %v", err), false, "", stdout, stderr)
	}
	// SIGHUP, as of a terminal that closes, ends the view as SIGINT and
	// SIGTERM do: Run then restores the terminal and ends with no error,
	// so each gives the status 0.
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer cancel()
	// With no Rex, a line opens its view in place of the tree.
	var opts []top.Option
	if r, err := rexOf(socket, getenv); err == nil {
		opts = append(opts, top.WithRex(r))
	}
	return report(top.Run(ctx, socket, screen, opts...), false, "", stdout, stderr)
}

// newScreen makes the screen of the terminal; a test makes another.
var newScreen = tcell.NewScreen

// isTTY reports whether f is a file that is a terminal. isTerminal is not
// enough here: /dev/null is a character device, and the view needs a
// terminal to draw on.
func isTTY(f any) bool {
	file, ok := f.(*os.File)
	return ok && term.IsTerminal(int(file.Fd()))
}
