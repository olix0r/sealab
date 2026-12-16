package cli

import (
	"context"
	"io"
	"os"
	"os/signal"
	"slices"
	"syscall"

	"github.com/gdamore/tcell/v2"
	"golang.org/x/term"

	"sealab/internal/rex"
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
and no --open it fails. With no read service at the socket, the tree has no calls or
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

Examples:
  sealab top
  sealab top --open right
  sealab top --open below --near PANE

Usage:
  sealab top [options]

Options:
  --open WHERE  open the view in a new pane at the right of this pane
                (right), below it (below), or in a new tab (tab), print the
                id of the pane alone, and end with 0; it needs no terminal,
                but REX_BLOCK and the program rex, as "sealab view task" does
  --near PANE   with --open right or below, split the pane PANE and not this
                one; PANE is an id as --open prints it, and a PANE that is
                gone fails with the code not_found
  --json        with --open, print {"pane":"ID"}; it needs --open
  -h, --help    print this help

` + guideLine + "\n"

// topCommand is "sealab top": a command with no verb, which takes the options
// of the verbs of view that place a view.
var topCommand = command{noun: "top", flags: map[string]kind{"open": valueFlag, "near": valueFlag}}

// runTop runs the view of the socket on the terminal, or with --open opens it
// in a pane of Rex.
func runTop(rest []string, stdin io.Reader, stdout, stderr io.Writer, getenv Getenv) int {
	asJSON := slices.Contains(beforeDashDash(rest), "--json")
	a, err := topCommand.parse(rest)
	if err != nil {
		return report(err, asJSON, usageOf(topViewHelp), stdout, stderr)
	}
	if a.help {
		io.WriteString(stdout, topViewHelp)
		return 0
	}
	// SIGHUP, as of a terminal that closes, ends the view as SIGINT and
	// SIGTERM do: Run then restores the terminal and ends with no error,
	// so each gives the status 0.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	c := &client{ctx: ctx, cmd: &topCommand, verb: topCommand.name(), json: a.json, stdin: stdin, stdout: stdout, stderr: stderr, getenv: getenv}
	return report(showTop(c, a), a.json, usageOf(topViewHelp), stdout, stderr)
}

// showTop checks the arguments of top, and shows its view.
func showTop(c *client, a *args) error {
	if err := c.cmd.noRest(a); err != nil {
		return err
	}
	switch {
	case len(a.pos) > 0:
		return usagef("\"sealab top\" takes no argument, and %q is one", a.pos[0])
	case a.realm != "":
		return usagef("\"sealab top\" takes no --realm")
	}
	p, err := viewWhere(c, a)
	if err != nil {
		return err
	}
	return showView(c, rex.View{Kind: rex.Top}, p)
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
