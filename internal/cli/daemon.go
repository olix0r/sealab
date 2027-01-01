package cli

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"tangled.org/olix0r.net/sealab/internal/printable"
)

// The verbs of daemon call /sys/task: NewDaemon, ListDaemons, ShowDaemon,
// StopDaemon, StartDaemon and RemoveDaemon.

func daemonVerbs() []*verb {
	return []*verb{
		{command{noun: "daemon", verb: "new",
			flags: map[string]kind{"network": valueFlag, "device": multiFlag, "env": multiFlag, "workdir": valueFlag, "cron": valueFlag, "serve": multiFlag, "local": boolFlag, "secret": multiFlag},
			hints: map[string]string{"image": "IMAGE is an argument", "args": "the task's own arguments go after --", "arg": "the task's own arguments go after --", "label": "a daemon's name is the argument NAME"},
		}, daemonNewHelp, daemonNew},
		{command{noun: "daemon", verb: "list"}, daemonListHelp, daemonList},
		{command{noun: "daemon", verb: "show"}, daemonShowHelp, daemonShow},
		{command{noun: "daemon", verb: "stop"}, daemonStopHelp, daemonStop},
		{command{noun: "daemon", verb: "start", flags: map[string]kind{"now": boolFlag}}, daemonStartHelp, daemonStart},
		{command{noun: "daemon", verb: "remove"}, daemonRemoveHelp, daemonRemove},
	}
}

// daemonMembers are the members of NewDaemon that say what a daemon runs.
type daemonMembers struct {
	Image   string            `json:"image"`
	Args    []string          `json:"args,omitempty"`
	Network string            `json:"network,omitempty"`
	Devices []string          `json:"devices,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Workdir string            `json:"workdir,omitempty"`
	Serve   []string          `json:"serve,omitempty"`
	Local   bool              `json:"local,omitempty"`
	Cron    string            `json:"cron,omitempty"`
	Secrets []string          `json:"secrets,omitempty"`
}

// daemonOut is a daemon as /sys/task answers it.
type daemonOut struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	Realm        string            `json:"realm"`
	Image        string            `json:"image"`
	Word         string            `json:"word"`
	Network      string            `json:"network"`
	Devices      []string          `json:"devices"`
	Args         []string          `json:"args"`
	Env          map[string]string `json:"env"`
	Workdir      string            `json:"workdir"`
	Serve        []string          `json:"serve"`
	Local        bool              `json:"local"`
	Cron         string            `json:"cron"`
	State        string            `json:"state"`
	NextAt       time.Time         `json:"next_at"`
	Task         string            `json:"task"`
	Starts       int               `json:"starts"`
	LastState    string            `json:"last_state"`
	LastExitCode *int              `json:"last_exit_code"`
	LastEndedAt  time.Time         `json:"last_ended_at"`
	MemoryBytes  *uint64           `json:"memory_bytes"`
	CPUUsec      *uint64           `json:"cpu_usec"`
	Secrets      []string          `json:"secrets"`
}

// stateCell is the state of a daemon as a cell: the state, and for a daemon
// that waits the time of its next start.
func (d *daemonOut) stateCell() string {
	if d.State == "waiting" && !d.NextAt.IsZero() {
		return "waiting until " + d.NextAt.UTC().Format(time.RFC3339)
	}
	return d.State
}

// busy reports whether a task of the daemon starts or runs, so that the daemon
// refuses a change of its realm.
func (d *daemonOut) busy() bool { return d.State == "starting" || d.State == "running" }

// served are the names that a daemon or a task serves as show writes them: a
// local name as ./NAME.
func served(serve []string, local bool) string {
	names := slices.Clone(serve)
	if local {
		for i := range names {
			names[i] = "./" + names[i]
		}
	}
	return strings.Join(names, ", ")
}

// last is the end of the last run as a cell: its state and its exit status, or
// "-" before the first run ends.
func (d *daemonOut) last() string {
	if d.LastState == "" {
		return "-"
	}
	if d.LastExitCode == nil {
		return d.LastState
	}
	return d.LastState + " " + strconv.Itoa(*d.LastExitCode)
}

// row is the daemon as a row of a tree of tasks: the cells of a task's row
// with the state of the daemon, and the exit status of its last run.
func (d *daemonOut) row() taskOut {
	t := taskOut{ID: d.ID, Label: d.Name, Realm: d.Realm, Image: d.Image, Word: d.Word, Network: d.Network, Devices: d.Devices, State: d.State, ExitCode: d.LastExitCode, isDaemon: true}
	t.note = fmt.Sprintf("%s, %s", plural(d.Starts, "start"), d.stateCell())
	if d.Cron != "" {
		t.note += ", cron " + d.Cron
	}
	if d.LastState != "" {
		t.note += ", last run " + d.last()
	}
	return t
}

// plural writes a count and its noun, with an "s" for a count other than 1.
func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return strconv.Itoa(n) + " " + noun + "s"
}

// treeOf puts each daemon before the tasks that it started, and after the tasks
// that no daemon started, so that a tree reads each task after the task or the
// daemon above it. The tasks keep their order.
func treeOf(tasks []taskOut, daemons []daemonOut) []taskOut {
	if len(daemons) == 0 {
		return tasks
	}
	byID := map[string]*taskOut{}
	for i := range tasks {
		byID[tasks[i].ID] = &tasks[i]
	}
	isDaemon := map[string]bool{}
	for _, d := range daemons {
		isDaemon[d.ID] = true
	}
	// daemonOf is the daemon that started t, or one of the tasks above it.
	daemonOf := func(t *taskOut) string {
		for range len(tasks) + 1 {
			if isDaemon[t.Below] {
				return t.Below
			}
			if t = byID[t.Below]; t == nil {
				break
			}
		}
		return ""
	}
	var out []taskOut
	for i := range tasks {
		if daemonOf(&tasks[i]) == "" {
			out = append(out, tasks[i])
		}
	}
	for i := range daemons {
		out = append(out, daemons[i].row())
		for j := range tasks {
			if daemonOf(&tasks[j]) == daemons[i].ID {
				out = append(out, tasks[j])
			}
		}
	}
	return out
}

// callDaemon calls endpoint for the daemon NAME in the realm that --realm names,
// with in as the other members of the body, and decodes the answer in out. Both
// names are required, as a daemon is in a realm and a realm is always named. It
// explains a not_found: the daemon is not in the realm, or the caller made no
// such realm.
func callDaemon(c *client, a *args, endpoint string, in map[string]any, out any) (name string, answer []byte, err error) {
	if err := c.cmd.oneArg(a, "NAME"); err != nil {
		return "", nil, err
	}
	if a.realm == "" {
		return "", nil, usagef("\"sealab %s\" needs --realm: a daemon is in a realm", c.cmd.name())
	}
	name = a.pos[0]
	in["daemon"], in["realm"] = name, a.realm
	answer, err = c.call(taskService, endpoint, in, out)
	var ce *cliError
	if isCode(err, "not_found") && !errors.As(err, &ce) {
		err = failf("not_found", "daemon %s not found in realm %s", name, a.realm)
	}
	return name, answer, err
}

func daemonNew(c *client, a *args) error {
	switch {
	case len(a.pos) == 0:
		return usagef("\"sealab daemon new\" needs NAME and IMAGE")
	case len(a.pos) == 1:
		return usagef("\"sealab daemon new\" needs IMAGE after NAME")
	case len(a.pos) > 2:
		return usagef("%q comes after IMAGE; the task's own arguments go after --", a.pos[2])
	case a.realm == "":
		return usagef("\"sealab daemon new\" needs --realm: a daemon is in a realm")
	case len(a.multi["serve"]) > 0 && a.vals["cron"] != "":
		return usagef("\"sealab daemon new\" takes --serve or --cron, not both: a daemon with a schedule answers nearly never")
	}
	if a.bools["local"] && len(a.multi["serve"]) == 0 {
		return usagef("--local goes with --serve")
	}
	env, err := envs(a.multi["env"])
	if err != nil {
		return err
	}
	in := struct {
		Name  string `json:"name"`
		Realm string `json:"realm"`
		daemonMembers
	}{a.pos[0], a.realm, daemonMembers{a.pos[1], a.rest, a.vals["network"], a.multi["device"], env, a.vals["workdir"], a.multi["serve"], a.bools["local"], a.vals["cron"], a.multi["secret"]}}
	var out daemonOut
	answer, err := c.call(taskService, "NewDaemon", in, &out)
	if err != nil {
		return err
	}
	return c.print(answer, func(w io.Writer) error { return printDaemon(w, &out) })
}

func daemonList(c *client, a *args) error {
	if err := c.cmd.noArgs(a, "; one daemon is \"sealab daemon show NAME --realm REALM\""); err != nil {
		return err
	}
	in := a.ofRealm()
	var out struct {
		Daemons []daemonOut `json:"daemons"`
	}
	answer, err := c.call(taskService, "ListDaemons", in, &out)
	if err != nil {
		return err
	}
	return c.print(answer, func(w io.Writer) error {
		var rows [][]string
		for i := range out.Daemons {
			d := &out.Daemons[i]
			row := d.row()
			rows = append(rows, []string{d.Name, d.ID, dash(d.Realm), row.imageWord(), dash(d.Network), dash(strings.Join(d.Devices, ", ")), d.stateCell(), strconv.Itoa(d.Starts), d.last(), dash(d.Cron), dash(served(d.Serve, d.Local))})
		}
		return table(w, columnsOf(w), []string{"DAEMON", "ID", "REALM", "IMAGE", "NETWORK", "DEVICES", "STATE", "STARTS", "LAST", "CRON", "SERVE"}, rows)
	})
}

// printDaemon prints a daemon as show does.
func printDaemon(w io.Writer, d *daemonOut) error {
	var b strings.Builder
	fmt.Fprintf(&b, "daemon  %s\n", d.Name)
	fmt.Fprintf(&b, "id      %s\n", d.ID)
	field(&b, "realm", d.Realm)
	row := d.row()
	fmt.Fprintf(&b, "image   %s\n", row.imageCell())
	field(&b, "network", d.Network)
	field(&b, "devices", strings.Join(d.Devices, ", "))
	field(&b, "command", commandOf(d.Args))
	field(&b, "workdir", wordOf(d.Workdir))
	for _, k := range slices.Sorted(maps.Keys(d.Env)) {
		fmt.Fprintf(&b, "env     %s=%s\n", k, printable.Word(d.Env[k]))
	}
	field(&b, "serve", served(d.Serve, d.Local))
	for _, s := range d.Secrets {
		field(&b, "secret", printable.Word(s))
	}
	if d.Cron != "" {
		fmt.Fprintf(&b, "cron    %s  (UTC)\n", d.Cron)
	}
	fmt.Fprintf(&b, "state   %s\n", d.stateCell())
	field(&b, "task", d.Task)
	fmt.Fprintf(&b, "starts  %d\n", d.Starts)
	if d.LastState != "" {
		fmt.Fprintf(&b, "last    %s at %s\n", d.last(), d.LastEndedAt.UTC().Format(time.RFC3339))
	}
	field(&b, "usage", usageLine(d.MemoryBytes, d.CPUUsec))
	_, err := io.WriteString(w, b.String())
	return err
}

func daemonShow(c *client, a *args) error {
	var out daemonOut
	_, answer, err := callDaemon(c, a, "ShowDaemon", map[string]any{"usage": true}, &out)
	if err != nil {
		return err
	}
	return c.print(answer, func(w io.Writer) error { return printDaemon(w, &out) })
}

func daemonStop(c *client, a *args) error {
	return endDaemon(c, a, "StopDaemon", "stopped", "stopping")
}

func daemonStart(c *client, a *args) error {
	var out daemonOut
	in := map[string]any{}
	if a.bools["now"] {
		in["now"] = true
	}
	name, answer, err := callDaemon(c, a, "StartDaemon", in, &out)
	if err != nil {
		return err
	}
	return c.print(answer, func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "daemon %s %s\n", name, out.stateCell())
		return err
	})
}

func daemonRemove(c *client, a *args) error {
	return endDaemon(c, a, "RemoveDaemon", "removed", "removing")
}

// endDaemon calls endpoint, and says done when every stop has landed, and doing
// when one has not.
func endDaemon(c *client, a *args, endpoint, done, doing string) error {
	var out struct {
		Done bool `json:"done"`
	}
	name, answer, err := callDaemon(c, a, endpoint, map[string]any{}, &out)
	if err != nil {
		return err
	}
	return c.print(answer, func(w io.Writer) error {
		state := done
		if !out.Done {
			state = doing
		}
		_, err := fmt.Fprintf(w, "daemon %s %s\n", name, state)
		return err
	})
}
