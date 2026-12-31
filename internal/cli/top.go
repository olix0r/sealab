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

	"tangled.org/olix0r.net/sealab/internal/connectclient"
	"tangled.org/olix0r.net/sealab/internal/find"
	"tangled.org/olix0r.net/sealab/internal/rex"
)

const topViewHelp = `Watch realms, tasks and their telemetry in a terminal.

The command fills the terminal with the tree of realms and tasks, with the
id, name, state, image, sandbox mark, network, devices, processor,
processor time, memory, model calls, tokens and model of each line.
ID is the id of a realm, a task or a daemon, and is empty for /.
NAME holds the indentation of the tree and the name alone: the name of a
realm and "/", the label of a task, or "&" and the name of a daemon. A task
with no label has an empty NAME. A narrow terminal drops DEV first, then IMAGE,
NET, BOX, ID, MODEL, IN, OUT, CALLS, TIME, CPU, MEM and STATE, and NAME stays.
It reads the host and changes nothing.
The mark in the corner blinks while a task runs, and plays for a busy Linker.
The colors are those of the terminal's theme; NO_COLOR turns them off.
STATE is short: run, stop, exit, fail, lost, or the first 4 letters of another
state. For a daemon that waits it is the time to its next start, as 45s, 12m,
3h or 13d, in the color of a failure after a run that failed, and never when
it has no next time.
BOX is ▣ on the line of each realm under sandbox, and of each task and daemon
of such a realm, also in a realm below it, and else empty. No list says that
a task's own start put it under sandbox, so such a task in a plain realm has
an empty BOX.
NET marks the network of a line: ⇄ for a network and ⇢ for tethers, and
⇄⇢ on the line of a realm that holds both. A blank NET of a task or a daemon
means neither. The view does not know the network of the task that it runs in,
so NET is blank there too. DEV holds the words of the devices of a task or a
daemon, and IMAGE the word of its image in its realm. For a realm, DEV is the
word of its device, or the first word and +N when it holds N more, as kvm+1,
and IMAGE is blank. A realm that shares its line with its one task or daemon
shows the image, the network and the devices of that task or daemon.
A daemon whose task starts or runs has one line, with the use of that task,
and the tasks that the task ran stand below it. The key i gives the state of a
daemon in words, the names that it serves, and the networks, the tethers and
the devices of a line.
MODEL names the model of a line's calls, or counts the models when there
are more than one.
The line /, under the head, sums every line, hidden ones too, and stays in sight.
A realm's line shows the realm as a whole: its memory, its processor and its
processor time include every task and realm below it.
A realm's line keeps the calls of what ran below it after its removal.
The line "removed" sums the calls of removed paths with no listed realm above
them.
In a task, it shows the realms and the tasks that the task can list, with no
calls, and the task itself on the first line under / with its own calls:
the read service gives a task its own path alone.

With REALM, a name or an id as "sealab realm show" takes it, the tree starts
at that realm: the line of the realm stands in the place of /, always in
sight, with the sums of what is below it, and below it is what is below the
realm. The line "removed" is not there. A realm that does not exist is refused
before the screen starts. When the realm is removed, the view keeps its last
picture and says so. The line of the realm does not fold.

Without --open, it needs a terminal on standard input and standard output, and
with no terminal it fails. With no read service at the socket, the tree has no
calls or tokens.

Each line of a task, of a realm and / has a view with its spans: the line
of a task has the view of "sealab view task TASK", a line of a realm the view
of "sealab view realm REALM", and / the view of the root, "sealab view
realm" with no REALM. The line "removed", and each line that has no spans,
has none. The view opens in a new pane of Rex and, with no Rex, in place of
the tree, where Esc gives the tree back. Opening a line a second time with no
modifier gives the focus to its pane. Alt opens a view to the right, and Ctrl
in a new tab.

Keys:
  Up, Down, a click, the wheel
                       select a line
  Left, Right          fold and unfold a realm or a task with lines below it;
                       a realm with one task or daemon is one line,
                       REALM#LABEL or REALM&NAME, which Right splits and
                       Left joins
  Enter, o, a double click
                       open the view of the selected line
  t                    open the trace of the selected task
  p                    open the output of the selected task
  u                    open the usage of the selected realm, task or /
  i                    say the state of the selected line in the line of status
  /                    filter the tree by a part of an id, a name, a label or a
                       state, by the word daemon or cron, and a daemon whose
                       task starts or runs by the id of that task
  e                    show or hide the tasks that ended
  Esc                  clear the filter
  q, Ctrl-C            quit

Examples:
  sealab top
  sealab top --open right
  sealab top --open below --near PANE
  sealab top team

Usage:
  sealab top [options] [REALM]

Options:
  -r, --realm NAME  start at the realm NAME; the same as REALM
  --open WHERE      open the view in a new pane at the right of this pane
                    (right), below it (below), or in a new tab (tab), print
                    the id of the pane alone, and end with 0; it needs no
                    terminal, but REX_BLOCK and the program rex, as "sealab
                    view task" does
  --near PANE       with --open right or below, split the pane PANE and not
                    this one; PANE is an id as --open prints it, and a PANE
                    that is gone fails with the code not_found
  --json            with --open, print {"pane":"ID"}; it needs --open
` + helpOption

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
	// As in runNoun: a closed standard output is a status and not a signal,
	// and each call carries the trace context.
	signal.Ignore(syscall.SIGPIPE)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	c := &client{ctx: find.With(withTraceParent(ctx, getenv)), cmd: &topCommand, json: a.json, stdin: stdin, stdout: stdout, stderr: stderr, getenv: getenv}
	defer connectclient.CloseAll(c.ctx)
	return report(showTop(c, a), a.json, usageOf(topViewHelp), stdout, stderr)
}

// showTop checks the arguments of top, and shows its view. With a REALM the
// view starts at that realm, which Show finds first, so that a wrong REALM
// opens no pane and no screen.
func showTop(c *client, a *args) error {
	name, err := realmArg(c.cmd, a, false)
	if err != nil {
		return err
	}
	p, err := viewWhere(c, a, false)
	if err != nil {
		return err
	}
	v := rex.View{Kind: rex.Top}
	if name != "" {
		if v.ID, err = realmID(c, name); err != nil {
			return err
		}
	}
	return showView(c, v, p)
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
