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
			flags: map[string]kind{"network": valueFlag, "device": multiFlag, "env": multiFlag, "workdir": valueFlag, "cron": valueFlag, "serve": multiFlag, "local": boolFlag},
			hints: map[string]string{"image": "IMAGE is an argument", "args": "the task's own arguments go after --", "arg": "the task's own arguments go after --", "label": "a daemon's name is the argument NAME"},
		}, daemonNewHelp, daemonNew},
		{command{noun: "daemon", verb: "list"}, daemonListHelp, daemonList},
		{command{noun: "daemon", verb: "show"}, daemonShowHelp, daemonShow},
		{command{noun: "daemon", verb: "stop"}, daemonStopHelp, daemonStop},
		{command{noun: "daemon", verb: "start"}, daemonStartHelp, daemonStart},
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
}

// stateCell is the state of a daemon as a cell: the state, and for a daemon
// that waits the time of its next start.
func (d *daemonOut) stateCell() string {
	if d.State == "waiting" && !d.NextAt.IsZero() {
		return "waiting until " + d.NextAt.UTC().Format(time.RFC3339)
	}
	return d.State
}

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

// daemonRef returns the NAME of a daemon, and the realm that --realm names:
// both are required, as a daemon is in a realm and a realm is always named.
func daemonRef(cmd *command, a *args) (string, error) {
	if err := cmd.noRest(a); err != nil {
		return "", err
	}
	switch {
	case len(a.pos) == 0:
		return "", usagef("\"sealab %s\" needs NAME", cmd.name())
	case len(a.pos) > 1:
		return "", usagef("\"sealab %s\" takes one NAME, and %q is a second", cmd.name(), a.pos[1])
	case a.realm == "":
		return "", usagef("\"sealab %s\" needs --realm: a daemon is in a realm", cmd.name())
	}
	return a.pos[0], nil
}

// noDaemon explains a not_found: the daemon is not in the realm, or the
// caller made no such realm.
func noDaemon(err error, name, realm string) error {
	if !isCode(err, "not_found") {
		return err
	}
	var ce *cliError
	if errors.As(err, &ce) {
		return err
	}
	return failf("not_found", "daemon %s not found in realm %s", name, realm)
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
	}{a.pos[0], a.realm, daemonMembers{a.pos[1], a.rest, a.vals["network"], a.multi["device"], env, a.vals["workdir"], a.multi["serve"], a.bools["local"], a.vals["cron"]}}
	var out daemonOut
	answer, err := c.call(taskService, "NewDaemon", in, &out)
	if err != nil {
		return err
	}
	return c.print(answer, func(w io.Writer) error { return printDaemon(w, &out) })
}

func daemonList(c *client, a *args) error {
	cmd := c.cmd
	if err := cmd.noRest(a); err != nil {
		return err
	}
	if len(a.pos) > 0 {
		return usagef("\"sealab daemon list\" takes no argument; one daemon is \"sealab daemon show NAME --realm REALM\"")
	}
	in := map[string]string{}
	if a.realm != "" {
		in["realm"] = a.realm
	}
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
			word := d.Word
			if word == "" {
				word = d.Image
			}
			rows = append(rows, []string{d.Name, d.ID, dash(d.Realm), word, dash(d.Network), dash(strings.Join(d.Devices, ", ")), d.stateCell(), strconv.Itoa(d.Starts), d.last(), dash(d.Cron), dash(served(d.Serve, d.Local))})
		}
		return table(w, columnsOf(w), []string{"DAEMON", "ID", "REALM", "IMAGE", "NETWORK", "DEVICES", "STATE", "STARTS", "LAST", "CRON", "SERVE"}, rows)
	})
}

// printDaemon prints a daemon as show does.
func printDaemon(w io.Writer, d *daemonOut) error {
	var b strings.Builder
	fmt.Fprintf(&b, "daemon  %s\n", d.Name)
	fmt.Fprintf(&b, "id      %s\n", d.ID)
	if d.Realm != "" {
		fmt.Fprintf(&b, "realm   %s\n", d.Realm)
	}
	image := d.Image
	if d.Word != "" {
		image = d.Word + "=" + d.Image
	}
	fmt.Fprintf(&b, "image   %s\n", image)
	if d.Network != "" {
		fmt.Fprintf(&b, "network %s\n", d.Network)
	}
	if len(d.Devices) > 0 {
		fmt.Fprintf(&b, "devices %s\n", strings.Join(d.Devices, ", "))
	}
	if len(d.Args) > 0 {
		line, cut := printable.CommandLine(d.Args)
		fmt.Fprintf(&b, "command %s", line)
		if cut > 0 {
			fmt.Fprintf(&b, "  # %d bytes cut; --json gives the whole", cut)
		}
		b.WriteString("\n")
	}
	if d.Workdir != "" {
		fmt.Fprintf(&b, "workdir %s\n", printable.Word(d.Workdir))
	}
	for _, k := range slices.Sorted(maps.Keys(d.Env)) {
		fmt.Fprintf(&b, "env     %s=%s\n", k, printable.Word(d.Env[k]))
	}
	if len(d.Serve) > 0 {
		fmt.Fprintf(&b, "serve   %s\n", served(d.Serve, d.Local))
	}
	if d.Cron != "" {
		fmt.Fprintf(&b, "cron    %s  (UTC)\n", d.Cron)
	}
	fmt.Fprintf(&b, "state   %s\n", d.stateCell())
	if d.Task != "" {
		fmt.Fprintf(&b, "task    %s\n", d.Task)
	}
	fmt.Fprintf(&b, "starts  %d\n", d.Starts)
	if d.LastState != "" {
		fmt.Fprintf(&b, "last    %s at %s\n", d.last(), d.LastEndedAt.UTC().Format(time.RFC3339))
	}
	if line := usageLine(d.MemoryBytes, d.CPUUsec); line != "" {
		fmt.Fprintf(&b, "usage   %s\n", line)
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func daemonShow(c *client, a *args) error {
	name, err := daemonRef(c.cmd, a)
	if err != nil {
		return err
	}
	var out daemonOut
	answer, err := c.call(taskService, "ShowDaemon", map[string]any{"daemon": name, "realm": a.realm, "usage": true}, &out)
	if err != nil {
		return noDaemon(err, name, a.realm)
	}
	return c.print(answer, func(w io.Writer) error { return printDaemon(w, &out) })
}

func daemonStop(c *client, a *args) error {
	name, err := daemonRef(c.cmd, a)
	if err != nil {
		return err
	}
	var out struct {
		Done bool `json:"done"`
	}
	answer, err := c.call(taskService, "StopDaemon", map[string]string{"daemon": name, "realm": a.realm}, &out)
	if err != nil {
		return noDaemon(err, name, a.realm)
	}
	return c.print(answer, func(w io.Writer) error {
		state := "stopped"
		if !out.Done {
			state = "stopping"
		}
		_, err := fmt.Fprintf(w, "daemon %s %s\n", name, state)
		return err
	})
}

func daemonStart(c *client, a *args) error {
	name, err := daemonRef(c.cmd, a)
	if err != nil {
		return err
	}
	var out daemonOut
	answer, err := c.call(taskService, "StartDaemon", map[string]string{"daemon": name, "realm": a.realm}, &out)
	if err != nil {
		return noDaemon(err, name, a.realm)
	}
	return c.print(answer, func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "daemon %s %s\n", name, out.State)
		return err
	})
}

func daemonRemove(c *client, a *args) error {
	name, err := daemonRef(c.cmd, a)
	if err != nil {
		return err
	}
	var out struct {
		Done bool `json:"done"`
	}
	answer, err := c.call(taskService, "RemoveDaemon", map[string]string{"daemon": name, "realm": a.realm}, &out)
	if err != nil {
		return noDaemon(err, name, a.realm)
	}
	return c.print(answer, func(w io.Writer) error {
		state := "removed"
		if !out.Done {
			state = "removing"
		}
		_, err := fmt.Fprintf(w, "daemon %s %s\n", name, state)
		return err
	})
}
