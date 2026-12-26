package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"tangled.org/olix0r.net/sealab/internal/find"
	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/internal/paths"
	"tangled.org/olix0r.net/sealab/internal/rex"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
	"tangled.org/olix0r.net/sealab/internal/top"
)

// The verbs of view fill the terminal with a view of one thing. A verb opens
// its view in a pane of Rex with --open, beside the pane that --near names.

func viewVerbs() []*verb {
	return []*verb{
		{command{noun: "view", verb: "task", flags: map[string]kind{"open": valueFlag, "near": valueFlag, "last": valueFlag}}, viewTaskHelp, viewTask},
		{command{noun: "view", verb: "realm", flags: map[string]kind{"open": valueFlag, "near": valueFlag, "last": valueFlag}}, viewRealmHelp, viewRealm},
		{command{noun: "view", verb: "trace", flags: map[string]kind{"open": valueFlag, "near": valueFlag, "last": valueFlag, "span": valueFlag}}, viewTraceHelp, viewTrace},
		{command{noun: "view", verb: "span", flags: map[string]kind{"open": valueFlag, "near": valueFlag}}, viewSpanHelp, viewSpan},
		{command{noun: "view", verb: "output", flags: map[string]kind{"open": valueFlag, "near": valueFlag}}, viewOutputHelp, viewOutput},
		{command{noun: "view", verb: "service", flags: map[string]kind{"open": valueFlag, "near": valueFlag, "last": valueFlag}}, viewServiceHelp, viewService},
		{command{noun: "view", verb: "usage", flags: map[string]kind{"open": valueFlag, "near": valueFlag, "task": valueFlag, "window": valueFlag}}, viewUsageHelp, viewUsage},
	}
}

const viewTaskHelp = `Watch one task in a terminal.

The command fills the terminal with the task's id, label, realm, image, state,
time, memory and processor time, the part detail below them, and below that the
tree of its spans, each line with its start time. The part detail has the
command that the task started with: one line, and open, each argument with its
number. It shows no variable of the start. The tree opens on the lines of the
task's turn and follows the newest line. Tab moves between the part and the
spans, and Right unfolds and Left folds in each; n and N select the next and
the previous sibling span, Enter opens the span in the view of a span, and o
opens its trace; Alt opens to the right and Ctrl in a new tab. Fewer than 24
rows show the task as one line, and the spans or, after Tab, the part. The
command ends with 0 at q, Ctrl-C, SIGINT, SIGTERM and SIGHUP. With --open, it
opens a new pane of Rex, prints the id of the pane alone, and ends with 0; it
needs REX_BLOCK, which a pane of Rex sets, and rex on the path, or fails with
unavailable. A task that does not exist is refused.

Examples:
  sealab view task helper
  sealab view task --open right --realm team helper
  sealab view task --json helper
  sealab view task --open tab --json helper
  sealab view task --open below --near PANE helper

Usage:
  sealab view task [options] TASK

Options:
  -r, --realm NAME  the ID or label must name a task run directly in NAME
  --open WHERE      open the view in a new pane at the right of this pane
                    (right), below it (below), or in a new tab (tab)
  --near PANE       with --open right or below, split the pane PANE and not
                    this one; PANE is an id as --open prints it, and a PANE
                    that is gone fails with the code not_found
  --json            print the rows of the view as {"spans":[...]}, with no
                    terminal and no Rex, as the trace view says; with
                    --open, print {"pane":"ID"}
  --last N          with --json, print the newest N rows and the rows above
                    them, and not the newest 200
  -h, --help        print this help

` + guideLine + "\n"

const viewRealmHelp = `Watch one realm, or the root, in a terminal.

It shows the realm's name, id, realms below, limits and usage, one folded line
for each section, and one line for each trace at or below its path, the newest
last. The sections are what the realm reaches, what it serves, its volumes,
images, networks, tethers, devices, attributes, variables by name alone and
daemons.
What it serves are the names that its daemons and tasks serve, each with who
holds it; the root has no such section. Tab moves between the sections and the
traces, and Right and Left unfold and fold. Enter on a set opens it, on a name
that the realm reaches or a task opens its view, and o on a task its trace; Alt
opens to the right, Ctrl in a tab. n and N select a sibling. A pane below 24
rows shows the sections; there t shows the traces, and Esc goes back. REALM is
a name or an id, as "sealab realm show" takes it. With no REALM, on the host's
socket, it shows the root, "/". At a task's socket it needs REALM. A view of a
removed realm keeps what it shows, and says so. The end, --open, --near and
--json are those of "sealab view task".

Examples:
  sealab view realm team
  sealab view realm --open below team
  sealab view realm --json team
  sealab view realm --open tab --json

Usage:
  sealab view realm [options] [REALM]

Options:
  -r, --realm NAME  the realm to show; the same as REALM
  --open WHERE      open the view in a new pane at the right of this pane
                    (right), below it (below), or in a new tab (tab)
  --near PANE       with --open right or below, split the pane PANE and not
                    this one; PANE is an id as --open prints it, and a PANE
                    that is gone fails with the code not_found
  --json            print one row for each trace, the newest 200 at most,
                    as {"spans":[...]}, with no terminal and no Rex, as
                    the trace view says; with --open, print {"pane":"ID"}
  --last N          with --json, print the newest N rows and the rows above
                    them, and not the newest 200
  -h, --help        print this help

` + guideLine + "\n"

const viewServiceHelp = `Watch the calls into one service, in a terminal.

It shows the service's name, protocol and source (the daemon or the task that
serves the name, or for a name that leads inward the ./REALM/.../NAME behind
it), the endpoints of its description, or the members of a set, and each realm
that has a path to its server. Tab moves between these and the calls, and Enter
on a realm opens its view, but at a task's socket not on /, the task's own
realm. Then comes a line for each call into the name from the realm and below,
the newest last, at most 200. Enter on a call opens its trace, o the task that
called, and d the task that serves the name, for a daemon its task that starts
or runs; Alt opens right, Ctrl in a tab. NAME is a name that the realm holds.
With no --realm, on the host's socket, it shows the calls into the host's
service NAME, or into the name NAME that the root binds, from every realm, at
"/". Calls of /sys/realm, /sys/volume or /telemetry/write make no span, so
their views show none. At a task's socket it needs --realm. The end, --open,
--near, --last and the refusals are those of "sealab view realm".

Examples:
  sealab view service bsky.read
  sealab view service --realm team --open below bsky.read
  sealab view service --realm team --json bsky.read

Usage:
  sealab view service [options] NAME

Options:
  -r, --realm NAME  the realm that holds NAME, by name or id
  --open WHERE      open the view in a new pane at the right of this pane
                    (right), below it (below), or in a new tab (tab)
  --near PANE       with --open right or below, split the pane PANE and not
                    this one; PANE is an id as --open prints it, and a PANE
                    that is gone fails with the code not_found
  --json            print the calls, the newest 200 at most, as
                    {"service":NAME,"calls":[...]}, with no terminal and no
                    Rex; a call has "start", "caller", "duration_ns",
                    "trace_id" and "span_id" and each of "task", "endpoint",
                    "status", "bytes_up", "bytes_down" and "error" that its
                    span states; "omitted" counts the older calls that it
                    leaves out; with --open, print {"pane":"ID"}; the texts
                    are data of others
  --last N          with --json, print the newest N calls, and not the newest
                    200
  -h, --help        print this help

` + guideLine + "\n"

const viewTraceHelp = `Watch one trace in a terminal, as a tree of its spans.

The command fills the terminal with the spans of the trace that the caller can
read, each below its parent: the name, the duration, a mark for an error, a bar
for the span's time in the trace's, and +N for the spans that its fold hides. A
task has its realm and its label, a tool its name and command, and a call that
started one task has no line. A trace opens folded, so a team shows its tasks
alone. Right unfolds the line, Left folds it. Below one parent, the spans of
one name and one outcome are one line with ×N, the longest and the total time,
and a span with one child is one line with that child while the chain goes on:
Right opens such a line. n and N select the next and the previous sibling.
Enter shows the span in the view of a span, o on a task opens that task; Alt
opens to the right, Ctrl in a tab. Esc folds the line, or selects the one above
and folds it. TRACE is the 32 hexadecimal digits of "sealab task show". --span
starts the view on the first span of that id. A trace with no span for the
caller fails with not_found.

Examples:
  sealab view trace 0af7651916cd43dd8448eb211c80319c
  sealab view trace --span b7ad6b7169203331 0af7651916cd43dd8448eb211c80319c
  sealab view trace --open below 0af7651916cd43dd8448eb211c80319c
  sealab view trace --json 0af7651916cd43dd8448eb211c80319c

Usage:
  sealab view trace [options] TRACE

Options:
  --span SPAN       start with the first span of this id selected: 16
                    hexadecimal digits
  -r, --realm NAME  a misuse: a trace has no realm
  --open WHERE      open the view in a new pane at the right of this pane
                    (right), below it (below), or in a new tab (tab)
  --near PANE       with --open right or below, split the pane PANE and not
                    this one; PANE is an id as --open prints it, and a PANE
                    that is gone fails with the code not_found
  --json            print the rows that the view shows when it opens as
                    {"spans":[...]}, with no terminal and no Rex; a row has
                    "depth" and each of these that is not empty, false or 0:
                    "trace_id", "span_id", "name", "start", "duration_ns",
                    "open", "error", for a task "task", "label" and "realm",
                    for a tool "tool" and "command", and "hidden" and
                    "hidden_error" for the spans that its fold hides; with
                    --span, the row of that span and the rows below it, each
                    folded; "omitted" counts the older rows that it
                    leaves out, and "cut":true says that the view holds a
                    part; with --open, print {"pane":"ID"}; the texts are
                    data of others
  --last N          with --json, print the newest N rows and the rows above
                    them, and not the newest 200
  -h, --help        print this help

` + guideLine + "\n"

const viewSpanHelp = `Watch one span in a terminal, with its detail.

The command fills the terminal with the detail of the span: what the read
service says of it, and the attributes and the events that the export of its
task holds. Left and Right show the span before and after it that has the same
parent, in the order of the tree of "sealab view trace", and o opens the trace
at the span; Alt opens to the right, Ctrl in a tab. Esc goes back to the view
before it, and with none it ends the command; q and Ctrl-C end it too. While the
span or its parent is open, the view reads the span again. TRACE and SPAN are 32
and 16 hexadecimal digits. When the trace holds more than one span of that id,
the view takes the first, as the option --span of "sealab view trace" does. A
trace that has no span of that id for the caller fails with not_found.

Examples:
  sealab view span 0af7651916cd43dd8448eb211c80319c b7ad6b7169203331
  sealab view span --open tab 0af7651916cd43dd8448eb211c80319c b7ad6b7169203331
  sealab view span --json 0af7651916cd43dd8448eb211c80319c b7ad6b7169203331

Usage:
  sealab view span [options] TRACE SPAN

Options:
  -r, --realm NAME  a misuse: a span has no realm
  --open WHERE      open the view in a new pane at the right of this pane
                    (right), below it (below), or in a new tab (tab)
  --near PANE       with --open right or below, split the pane PANE and not
                    this one; PANE is an id as --open prints it, and a PANE
                    that is gone fails with the code not_found
  --json            print the detail of the span as {"span":{...}}, with no
                    terminal and no Rex: the members of a row of the trace
                    view but "depth", "hidden" and "hidden_error", and
                    "path", "speaker", "parent_span_id", "kind", "status",
                    "status_message", "attributes" (an object of texts),
                    "events" and "links" when the span has them, cut as the
                    view cuts them;
                    "attributes_gone":true when the store no longer holds
                    the export; with --open, print {"pane":"ID"}
  -h, --help        print this help

` + guideLine + "\n"

const viewOutputHelp = `Watch what one task prints, in a terminal.

The command fills the terminal with the standard output of the task, which for
an agent is its report, wrapped to the width. Arrows, PageUp, PageDown, g and G
scroll. l shows the log of the task, its standard error, and l again the
output. The log of an agent that runs says what it does now. While the task
runs, the view adds what it prints. Colors and other escape sequences are left
out, and other control characters show as "?". The Runner keeps the first part
of a long output, and the view says when bytes are dropped. Esc goes back to
the view before it, and with none it ends the command, as q and Ctrl-C do.

"sealab task output TASK" prints the same bytes, unchanged, with no terminal.

Examples:
  sealab view output helper
  sealab view output --open below --realm team helper

Usage:
  sealab view output [options] TASK

Options:
  -r, --realm NAME  the ID or label must name a task run directly in NAME
  --open WHERE      open the view in a new pane at the right of this pane
                    (right), below it (below), or in a new tab (tab)
  --near PANE       with --open right or below, split the pane PANE and not
                    this one; PANE is an id as --open prints it, and a PANE
                    that is gone fails with the code not_found
  --json            with --open, print {"pane":"ID"}; a misuse without it
  -h, --help        print this help

` + guideLine + "\n"

const viewUsageHelp = `Watch what the model calls spent, by model and by time.

The command fills the terminal with one line for each model, the most output
first: its calls, its whole input, the part a cache gave, and its output.
With more than one model, TOTAL sums them. Below, the output by time: a bar
for each 5 minutes of the hour, each hour of the 24 hours, or each day of all,
the newest at the right. It counts REALM and all below it; with no REALM, on
the host's socket, the host, and at a task's socket the task's own calls, which
are all that the read service gives it. --task counts a task and all below it.
Left and Right change the window. A read that fails keeps the picture, and the
line of status says so. The end, --open, --near and the refusal of a realm or a
task that does not exist are those of "view realm" and "view task".

Examples:
  sealab view usage
  sealab view usage team
  sealab view usage --task helper --realm team --window 1h
  sealab view usage --open right team
  sealab view usage --json --window all

Usage:
  sealab view usage [options] [REALM]

Options:
  -r, --realm NAME  the realm to count, the same as REALM; with --task, the
                    realm that the TASK is run directly in
  --task TASK       count a task and all below it, in place of a realm; a
                    misuse with REALM
  --window WINDOW   where the view starts: 1h, 24h or all; when absent, 24h
  --open WHERE      open the view in a new pane at the right of this pane
                    (right), below it (below), or in a new tab (tab)
  --near PANE       with --open right or below, split the pane PANE and not
                    this one; PANE is an id as --open prints it, and a PANE
                    that is gone fails with the code not_found
  --json            print the first picture as one object,
                    {"usage":{"path":...,"since":...,"until":...,"rows":[...],
                    "bars":[...]}}, with no terminal and no Rex: a row has
                    "model" and the counts of Usage by their names, summed
                    over the paths; a bar has "start", "calls" and
                    "output_tokens", the oldest first; "since" is absent for
                    all, and "rows_after" is there when the store dropped
                    rows; with --open, print {"pane":"ID"}; the model names
                    are data of others
  -h, --help        print this help

` + guideLine + "\n"

// executable is the path of this program; a test gives another.
var executable = os.Executable

// rexOf returns the Rex of this process, which opens the program at the
// absolute path of the socket that this process reads. Each error of it has
// the code unavailable.
func rexOf(socket string, getenv Getenv) (*rex.Rex, error) {
	program, err := executable()
	if err != nil {
		return nil, failf("unavailable", "the path of this program is unknown: %v", err)
	}
	socket, err = filepath.Abs(socket)
	if err != nil {
		return nil, failf("unavailable", "the path of the socket is unknown: %v", err)
	}
	r, err := rex.Find(getenv, program, socket)
	if err != nil {
		return nil, failf("unavailable", "%v", err)
	}
	return r, nil
}

// place says where a view opens: in a pane that splits near, or the pane of
// the caller when near is empty, or in a tab, at where. Without open, the view
// fills the terminal.
type place struct {
	where, near string
	open        bool
	// rows says that the command prints the rows of the view as JSON: it has
	// --json and no --open, and needs no terminal. last is how many of the
	// newest rows it prints, or 0 for the number of top.ReadRows.
	rows bool
	last int
}

// viewWhere checks the options of a verb of view, and returns the place of
// --open. Without --open the view needs a terminal, but for the rows that
// --json gives where rows says that the command has them.
func viewWhere(c *client, a *args, rows bool) (place, error) {
	p := place{where: a.vals["open"]}
	_, p.open = a.vals["open"]
	p.rows = rows && a.json && !p.open
	near, hasNear := a.vals["near"]
	p.near = near
	last, hasLast := a.vals["last"]
	if hasLast {
		p.last, _ = strconv.Atoi(last)
	}
	switch {
	case hasLast && !p.rows:
		return place{}, usagef("--last needs --json, and no --open")
	case hasLast && p.last < 1:
		return place{}, usagef("--last takes a whole number above 0, and %q is none", last)
	case a.json && !p.open && !rows:
		return place{}, usagef("--json needs --open")
	case hasNear && !p.open:
		return place{}, usagef("--near needs --open")
	case p.open && !slices.Contains([]string{"right", "below", "tab"}, p.where):
		return place{}, usagef("--open takes right, below or tab, and %q is none", p.where)
	case hasNear && p.where == "tab":
		return place{}, usagef("--near takes --open right or below, and a tab splits no pane")
	case hasNear && !rex.IsPaneID(near):
		return place{}, usagef("--near takes a pane id, \"block:\" and a UUID, as --open prints it, and %q is none", near)
	case !p.open && !p.rows && (!isTTY(c.stdin) || !isTTY(c.stdout)):
		return place{}, failf("unavailable", "sealab %s needs a terminal on standard input and standard output", c.cmd.name())
	}
	return p, nil
}

// showView opens the view v in a pane of Rex at p, or with no --open shows it
// on the terminal, or with --json and no --open prints its rows.
func showView(c *client, v rex.View, p place) error {
	socket, err := c.socket()
	if err != nil {
		return err
	}
	if p.rows {
		return printRows(c, socket, v, p.last)
	}
	if p.open {
		r, err := rexOf(socket, c.getenv)
		if err != nil {
			return err
		}
		pane, err := r.Open(c.ctx, p.where, p.near, v)
		if errors.Is(err, rex.ErrGone) && p.near != "" {
			return failf("not_found", "the pane %s is gone", p.near)
		}
		if err != nil {
			return failf("unavailable", "%v", err)
		}
		if c.json {
			b, _ := json.Marshal(map[string]string{"pane": pane})
			_, err = fmt.Fprintf(c.stdout, "%s\n", b)
		} else {
			_, err = fmt.Fprintln(c.stdout, pane)
		}
		return err
	}
	screen, err := newScreen()
	if err != nil {
		return failf("unavailable", "sealab %s: the terminal: %v", c.cmd.name(), err)
	}
	if err := screen.Init(); err != nil {
		return failf("unavailable", "sealab %s: the terminal does not start: %v", c.cmd.name(), err)
	}
	// SIGHUP, as of a terminal that closes, ends the view as SIGINT and
	// SIGTERM do, with the status 0.
	ctx, cancel := signal.NotifyContext(c.ctx, syscall.SIGHUP)
	defer cancel()
	// A view that opens another opens it in a pane when Rex is here.
	var opts []top.Option
	if r, err := rexOf(socket, c.getenv); err == nil {
		opts = append(opts, top.WithRex(r))
	}
	if v.Kind == rex.Top {
		if v.ID != "" {
			opts = append(opts, top.WithRealm(v.ID))
		}
		return top.Run(ctx, socket, screen, opts...)
	}
	return top.RunView(ctx, socket, screen, v, opts...)
}

// printRows prints the first picture of the view v, its newest last rows, as
// one JSON object and a newline. A read that fails prints no part of it.
func printRows(c *client, socket string, v rex.View, last int) error {
	var out any
	var err error
	switch v.Kind {
	case rex.Span:
		out, err = top.ReadSpan(c.ctx, socket, v.ID, v.Span)
	case rex.Usage, rex.UsageTask:
		out, err = top.ReadUsage(c.ctx, socket, v)
	case rex.Service:
		out, err = top.ReadService(c.ctx, socket, v, last)
	default:
		out, err = top.ReadRows(c.ctx, socket, v, last)
	}
	if err != nil {
		var e *top.Error
		if errors.As(err, &e) {
			return failf(e.Code, "%s", e.Message)
		}
		return failf("unavailable", "%v", err)
	}
	b, err := json.Marshal(out)
	if err != nil {
		return failf("internal", "the rows are no JSON: %v", err)
	}
	_, err = fmt.Fprintf(c.stdout, "%s\n", b)
	return err
}

// viewTask shows the view of a task, or with --open opens it in a pane of Rex.
func viewTask(c *client, a *args) error { return viewOfTask(c, a, rex.Task, true) }

// viewOutput shows the view of what a task prints, or with --open opens it in
// a pane of Rex. It has no rows: "task output" gives the bytes to a program.
func viewOutput(c *client, a *args) error { return viewOfTask(c, a, rex.Output, false) }

// viewOfTask shows the view of the kind, which is about one task. rows says
// that the view has rows for --json.
func viewOfTask(c *client, a *args, kind string, rows bool) error {
	_, body, err := taskRef(c.cmd, a)
	if err != nil {
		return err
	}
	p, err := viewWhere(c, a, rows)
	if err != nil {
		return err
	}
	id, err := taskID(c, body)
	if err != nil {
		return err
	}
	return showView(c, rex.View{Kind: kind, ID: id}, p)
}

// taskID finds the task that body names first, so that a wrong TASK opens no
// pane, and returns its id.
func taskID(c *client, body map[string]string) (string, error) {
	in := map[string]any{"usage": true}
	for k, v := range body {
		in[k] = v
	}
	var t taskOut
	if _, err := c.call(taskService, "Show", in, &t); err != nil {
		return "", c.noTask(err, body)
	}
	return t.ID, nil
}

// viewUsage shows the view of the usage of a realm, of the host or, with
// --task, of a task, or with --open opens it in a pane of Rex.
func viewUsage(c *client, a *args) error {
	window := a.vals["window"]
	if _, ok := a.vals["window"]; ok && !slices.Contains([]string{"1h", "24h", "all"}, window) {
		return usagef("--window takes 1h, 24h or all, and %q is none", window)
	}
	task, hasTask := a.vals["task"]
	var name string
	switch {
	case hasTask && len(a.pos) > 0:
		return usagef("--task takes no REALM, and %q is one: --realm names the realm of the TASK", a.pos[0])
	case hasTask:
		if err := c.cmd.noRest(a); err != nil {
			return err
		}
	default:
		var err error
		if name, err = realmArg(c.cmd, a, false); err != nil {
			return err
		}
	}
	p, err := viewWhere(c, a, true)
	if err != nil {
		return err
	}
	v := rex.View{Kind: rex.Usage, Window: window}
	switch {
	case hasTask:
		body := map[string]string{"task": task}
		if a.realm != "" {
			body["realm"] = a.realm
		}
		if v.ID, err = taskID(c, body); err != nil {
			return err
		}
		v.Kind = rex.UsageTask
	case name != "":
		if v.ID, err = realmID(c, name); err != nil {
			return err
		}
	}
	return showView(c, v, p)
}

// viewRealm shows the view of a realm, or with no REALM on the host's socket
// the view of the root, or with --open opens it in a pane of Rex.
func viewRealm(c *client, a *args) error {
	name, err := realmArg(c.cmd, a, false)
	if err != nil {
		return err
	}
	p, err := viewWhere(c, a, true)
	if err != nil {
		return err
	}
	v := rex.View{Kind: rex.Host}
	if name != "" {
		id, err := realmID(c, name)
		if err != nil {
			return err
		}
		v = rex.View{Kind: rex.Realm, ID: id}
	} else if host, err := c.onHost(); err != nil {
		return err
	} else if !host {
		return usagef("\"sealab view realm\" needs REALM at a task's socket")
	}
	return showView(c, v, p)
}

// viewService shows the view of a service, or with --open opens it in a pane
// of Rex. With --realm it is the view of a name that the realm holds, and with
// no --realm on the host's socket the view of a service of the host.
func viewService(c *client, a *args) error {
	if err := c.cmd.noRest(a); err != nil {
		return err
	}
	switch {
	case len(a.pos) == 0:
		return usagef("\"sealab %s\" needs NAME", c.cmd.name())
	case len(a.pos) > 1:
		return usagef("\"sealab %s\" takes one NAME, and %q is a second", c.cmd.name(), a.pos[1])
	}
	if _, err := paths.Parse(find.URL(a.pos[0])); err != nil {
		return usagef("NAME is a path, such as /model/anthropic, and %q is not", a.pos[0])
	}
	p, err := viewWhere(c, a, true)
	if err != nil {
		return err
	}
	// The view is of the name as its holder has it: a path as it is given,
	// and a name of today as its path, but where the holder has the name as
	// a path of its own. The spans of the Linker name a path with no "/"
	// first.
	v := rex.View{Kind: rex.Service}
	held := func(names []string) bool {
		holds := func(name string) bool {
			return slices.ContainsFunc(names, func(n string) bool { return find.URL(n) == name })
		}
		name := readName(find.URL(a.pos[0]), holds)
		v.ID = strings.TrimPrefix(name, "/")
		return holds(name)
	}
	if a.realm == "" {
		root, err := c.here()
		switch {
		case err != nil:
			return err
		case root.Realm != nil:
			return usagef("\"sealab view service\" needs --realm at a task's socket")
		case !held(root.names()):
			return failf("not_found", "the host holds no service %s; it holds %s", v.ID, orNothing(root.names()))
		}
		return showView(c, v, p)
	}
	var r realmOut
	if _, err := c.call(realmService, "Show", map[string]string{"realm": a.realm}, &r); err != nil {
		return err
	}
	v.Realm = r.ID
	var names []string
	for _, n := range r.Services {
		names = append(names, n.Name)
	}
	if !held(names) {
		return failf("not_found", "the realm %s holds no name %s; it holds %s", a.realm, v.ID, orNothing(names))
	}
	return showView(c, v, p)
}

// realmID finds the realm first, so that a wrong REALM opens no pane, and
// returns the id that a pane runs.
func realmID(c *client, name string) (string, error) {
	var r realmOut
	if _, err := c.call(realmService, "Show", map[string]any{"realm": name}, &r); err != nil {
		return "", err
	}
	return r.ID, nil
}

// viewTrace shows the view of a trace, or with --open opens it in a pane of
// Rex.
func viewTrace(c *client, a *args) error {
	if err := c.cmd.noRest(a); err != nil {
		return err
	}
	switch {
	case len(a.pos) == 0:
		return usagef("\"sealab %s\" needs TRACE", c.cmd.name())
	case len(a.pos) > 1:
		return usagef("\"sealab %s\" takes one TRACE, and %q is a second", c.cmd.name(), a.pos[1])
	case a.realm != "":
		return usagef("\"sealab %s\" takes no --realm: a trace has no realm", c.cmd.name())
	case !rex.IsTraceID(a.pos[0]):
		return usagef("TRACE is 32 hexadecimal digits, not all zeros, as \"sealab task show\" prints it, and %q is not", a.pos[0])
	}
	v := rex.View{Kind: rex.Trace, ID: strings.ToLower(a.pos[0])}
	if span, ok := a.vals["span"]; ok {
		if !rex.IsSpanID(span) {
			return usagef("--span takes 16 hexadecimal digits, not all zeros, and %q is not", span)
		}
		v.Span = strings.ToLower(span)
	}
	p, err := viewWhere(c, a, true)
	if err != nil {
		return err
	}
	// The read service finds a span first, so that a trace that the caller
	// cannot read opens no pane and no screen.
	reader, err := readerOf(c)
	if err != nil {
		return err
	}
	var out readapi.TraceOutput
	if _, err := c.call(reader, "Trace", readapi.TraceInput{TraceID: v.ID}, &out); err != nil {
		return err
	}
	if len(out.Spans) == 0 {
		return failf("not_found", "the caller can read no span of the trace %s", v.ID)
	}
	return showView(c, v, p)
}

// readerOf returns the read service at the socket: its path, or else the
// system's name host.TelemetryReadName, when the service answers and states
// the protocol. No other name leads to it, as a server can state the protocol
// too.
func readerOf(c *client) (string, error) {
	name, err := c.system(host.TelemetryReadName)
	if err != nil || name != host.TelemetryReadName {
		return name, err
	}
	root, err := c.here()
	if err != nil {
		return "", err
	}
	for _, s := range root.Services {
		if samePath(s.Service, host.TelemetryReadName) && s.Protocol == readapi.Protocol && s.Error == nil {
			return host.TelemetryReadName, nil
		}
	}
	return "", failf("unavailable", "no service %s of the protocol %s answers at the socket", host.TelemetryReadName, readapi.Protocol)
}

// maxTraceParts is the most parts of Trace that viewSpan reads.
const maxTraceParts = 1000

// viewSpan shows the view of a span, or with --open opens it in a pane of Rex.
func viewSpan(c *client, a *args) error {
	if err := c.cmd.noRest(a); err != nil {
		return err
	}
	switch {
	case len(a.pos) < 2:
		return usagef("\"sealab %s\" needs TRACE and SPAN", c.cmd.name())
	case len(a.pos) > 2:
		return usagef("\"sealab %s\" takes TRACE and SPAN, and %q is a third", c.cmd.name(), a.pos[2])
	case a.realm != "":
		return usagef("\"sealab %s\" takes no --realm: a span has no realm", c.cmd.name())
	case !rex.IsTraceID(a.pos[0]):
		return usagef("TRACE is 32 hexadecimal digits, not all zeros, as \"sealab task show\" prints it, and %q is not", a.pos[0])
	case !rex.IsSpanID(a.pos[1]):
		return usagef("SPAN is 16 hexadecimal digits, not all zeros, and %q is not", a.pos[1])
	}
	v := rex.View{Kind: rex.Span, ID: strings.ToLower(a.pos[0]), Span: strings.ToLower(a.pos[1])}
	p, err := viewWhere(c, a, true)
	if err != nil {
		return err
	}
	reader, err := readerOf(c)
	if err != nil {
		return err
	}
	// The view holds the first spans of a trace, up to the bound of the view
	// of a trace: a span past it cannot show.
	seen := 0
	in := readapi.TraceInput{TraceID: v.ID}
	for part := 0; part < maxTraceParts; part++ {
		var out readapi.TraceOutput
		if _, err := c.call(reader, "Trace", in, &out); err != nil {
			return err
		}
		for _, s := range out.Spans {
			if seen++; seen > top.MaxTraceSpans {
				break
			}
			if strings.EqualFold(s.SpanID, v.Span) {
				return showView(c, v, p)
			}
		}
		if out.Cursor == "" || seen >= top.MaxTraceSpans {
			break
		}
		in.Cursor = out.Cursor
	}
	return failf("not_found", "the caller can read no span %s in the trace %s", v.Span, v.ID)
}
