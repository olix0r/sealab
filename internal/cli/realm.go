package cli

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"tangled.org/olix0r.net/sealab/internal/find"
	"tangled.org/olix0r.net/sealab/internal/linker"
	"tangled.org/olix0r.net/sealab/internal/paths"
	"tangled.org/olix0r.net/sealab/internal/printable"
	"tangled.org/olix0r.net/sealab/internal/runner"
)

// The verbs of realm call /sys/realm: New, List, Show, Bind and Remove.
// apply makes several calls, and writes with New, Bind, NewDaemon and
// /sys/volume/New alone, and with --replace with RemoveDaemon too: see
// realm_apply.go.

func realmVerbs() []*verb {
	nameHint := "the name is the argument NAME"
	bindHint := "a name to bind goes after --bind"
	limitHints := map[string]string{
		"memory-max": "the flag is --memory", "memory_max": "the flag is --memory",
		"tasks": "the flag is --processes", "processes-max": "the flag is --processes",
		"processes_max": "the flag is --processes",
	}
	// New and Bind take the same members.
	memberFlags := map[string]kind{"bind": multiFlag, "attr": multiFlag, "image": multiFlag, "network": multiFlag, "device": multiFlag, "tether": multiFlag, "volume": multiFlag, "env": multiFlag, "workdir": valueFlag, "memory": valueFlag, "processes": valueFlag, "cpus": valueFlag}
	bindFlags := maps.Clone(memberFlags)
	bindFlags["exact"] = boolFlag
	newHints := map[string]string{"name": nameHint, "label": nameHint, "services": bindHint, "service": bindHint, "binds": bindHint}
	maps.Copy(newHints, limitHints)
	return []*verb{
		{command{noun: "realm", verb: "new", flags: memberFlags, hints: newHints}, realmNewHelp, realmNew},
		{command{noun: "realm", verb: "list"}, realmListHelp, realmList},
		{command{noun: "realm", verb: "show"}, realmShowHelp, realmShow},
		{command{noun: "realm", verb: "explain"}, realmExplainHelp, realmExplain},
		{command{noun: "realm", verb: "bind",
			flags: bindFlags,
			hints: limitHints,
		}, realmBindHelp, realmBind},
		{command{noun: "realm", verb: "unbind",
			flags: map[string]kind{"bind": multiFlag, "image": multiFlag, "network": multiFlag, "device": multiFlag, "tether": multiFlag},
		}, realmUnbindHelp, realmUnbind},
		{command{noun: "realm", verb: "remove"}, realmRemoveHelp, realmRemove},
		{command{noun: "realm", verb: "apply",
			flags: map[string]kind{"print": boolFlag, "check": valueFlag, "replace": boolFlag},
			hints: map[string]string{"realm": "apply acts on the realm of its task: sealab task run --realm NAME IMAGE -- sealab realm apply"},
		}, realmApplyHelp, realmApply},
	}
}

// realmOut is an answer of New, Show and Bind.
type realmOut struct {
	ID           string            `json:"id,omitempty"`
	Name         string            `json:"name"`
	Task         string            `json:"task"`
	Services     []nameOut         `json:"services"`
	Attrs        map[string]string `json:"attrs,omitempty"`
	MemoryMax    uint64            `json:"memory_max,omitempty"`
	ProcessesMax uint64            `json:"processes_max,omitempty"`
	CPUMax       uint64            `json:"cpu_max,omitempty"`
	Daemons      []daemonOut       `json:"daemons,omitempty"`
	Tasks        []taskOut         `json:"tasks,omitempty"`
	Realms       []realmEntry      `json:"realms,omitempty"`
	Images       []imageOut        `json:"images,omitempty"`
	Networks     []networkOut      `json:"networks,omitempty"`
	Devices      []deviceOut       `json:"devices,omitempty"`
	Tethers      []tetherOut       `json:"tethers,omitempty"`
	Volumes      []volumeOut       `json:"volumes,omitempty"`
	Owned        []string          `json:"owned,omitempty"`
	Env          map[string]string `json:"env,omitempty"`
	Workdir      string            `json:"workdir,omitempty"`
	MemoryBytes  *uint64           `json:"memory_bytes,omitempty"`
	CPUUsec      *uint64           `json:"cpu_usec,omitempty"`
	Unbound      *unboundOut       `json:"unbound,omitempty"`
}

// unboundOut is what an answer of Bind with unbind says of what the removal
// does that the realm does not show.
type unboundOut struct {
	Daemons []struct {
		Daemon string `json:"daemon"`
		Realm  string `json:"realm"`
	} `json:"daemons,omitempty"`
	Uncovered []struct {
		Name string `json:"name"`
		To   string `json:"to"`
	} `json:"uncovered,omitempty"`
}

// imageOut is an image of a realm or of the root: its word, and the full name
// that the word leads to.
type imageOut struct {
	Image  string `json:"image"`
	Source string `json:"source"`
	Given  string `json:"given,omitempty"`
}

// networkOut is a network of a realm: its word, and the host's source that the
// word leads to.
type networkOut struct {
	Network string `json:"network"`
	Source  string `json:"source"`
	Given   string `json:"given,omitempty"`
}

// deviceOut is a device of a realm, as networkOut.
type deviceOut struct {
	Device string `json:"device"`
	Source string `json:"source"`
	Given  string `json:"given,omitempty"`
}

// tetherOut is a tether of a realm or of the root: its path, and its text.
type tetherOut struct {
	Name  string `json:"name"`
	Text  string `json:"text"`
	Given string `json:"given,omitempty"`
}

// volumeOut is a volume of a realm, or on the host a source that it offers.
type volumeOut struct {
	Name   string `json:"name,omitempty"`
	Path   string `json:"path,omitempty"`
	Mode   string `json:"mode,omitempty"`
	Source string `json:"source,omitempty"`
	Given  string `json:"given,omitempty"`
}

type nameOut struct {
	Name     string `json:"name"`
	Protocol string `json:"protocol,omitempty"`
	To       string `json:"to,omitempty"`
	Source   string `json:"source,omitempty"`
	Given    string `json:"given,omitempty"`
	// Server marks a name that a task serves, as GET / does. Show does not
	// give it.
	Server bool `json:"server,omitempty"`
}

// realmArg returns the realm that a verb of realm acts on: its argument NAME,
// or --realm. Both name the same realm when both are given.
func realmArg(c *command, a *args, required bool) (string, error) {
	if err := c.noRest(a); err != nil {
		return "", err
	}
	switch {
	case len(a.pos) > 1:
		return "", usagef("\"sealab %s\" takes one NAME, and %q is a second", c.name(), a.pos[1])
	case len(a.pos) == 1 && a.realm != "" && a.pos[0] != a.realm:
		return "", usagef("NAME is %q and --realm is %q; name one realm", a.pos[0], a.realm)
	case len(a.pos) == 1:
		return a.pos[0], nil
	case a.realm != "":
		return a.realm, nil
	case required:
		return "", usagef("\"sealab %s\" needs the NAME of a realm", c.name())
	}
	return "", nil
}

// realmArgs returns the realms that realm show, bind and remove act on: each
// NAME once, in the order of the command. Of at most one NAME it returns what
// realmArg returns.
func realmArgs(c *command, a *args, required bool) ([]string, error) {
	var names []string
	for _, name := range a.pos {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	if len(names) <= 1 {
		one := *a
		one.pos = names
		name, err := realmArg(c, &one, required)
		return []string{name}, err
	}
	if err := c.noRest(a); err != nil {
		return nil, err
	}
	switch {
	case a.realm != "":
		return nil, usagef("--realm gives one realm, and there are %d NAMEs", len(names))
	// An empty realm in a call is the caller's own.
	case slices.Contains(names, ""):
		return nil, usagef("a NAME is empty")
	}
	return names, nil
}

// realmCall makes the call of a verb for one realm. It returns the answer as
// --json prints it, and what writes it as text.
type realmCall func(name string) (answer []byte, render func(io.Writer) error, err error)

// printRealms runs call for each realm of names, and goes on after a failure.
// In text mode it writes sep between two answers, and each failure on standard
// error with the realm's name. With --json it prints one object, with the
// answer or the error of each realm. It returns status 1 after a failure.
func (c *client) printRealms(names []string, sep string, call realmCall) error {
	type failure struct {
		Name  string   `json:"name"`
		Error apiError `json:"error"`
	}
	answers := []any{}
	failed, between := false, ""
	var lost error
	for _, name := range names {
		answer, render, err := call(name)
		switch {
		case err != nil:
			failed = true
			e := asCLIError(err)
			if c.json {
				answers = append(answers, failure{name, apiError{e.code, e.msg}})
				continue
			}
			report(failf(e.code, "realm %s: %s", name, e.msg), false, "", c.stdout, c.stderr)
		case c.json:
			answers = append(answers, json.RawMessage(answer))
		default:
			// A write that fails does not keep the next realm from its call.
			_, err := io.WriteString(c.stdout, between)
			between = sep
			if err == nil {
				err = render(c.out())
			}
			lost = cmp.Or(lost, c.write(err))
		}
	}
	if c.json {
		b, err := json.Marshal(map[string]any{"realms": answers})
		if err != nil {
			return err
		}
		lost = c.write(printRaw(c.stdout, b))
	}
	if lost == nil && failed {
		return &exitError{code: 1}
	}
	return lost
}

// binds reads the values of --bind or --tether, which flag names: NAME=SOURCE,
// or NAME for NAME=NAME.
func binds(flag string, values []string) (map[string]string, error) {
	out := map[string]string{}
	for _, v := range values {
		name, source, ok := strings.Cut(v, "=")
		if !ok {
			source = name
		}
		if name == "" || source == "" {
			return nil, usagef("--%s %q is not NAME or NAME=SOURCE", flag, v)
		}
		if _, dup := out[name]; dup {
			return nil, usagef("--%s gives the name %s twice", flag, name)
		}
		out[name] = source
	}
	return out, nil
}

// attrs reads the values of --attr: KEY=VALUE.
func attrs(values []string) (map[string]string, error) {
	out := map[string]string{}
	for _, v := range values {
		key, value, _ := strings.Cut(v, "=")
		if key == "" || value == "" {
			return nil, usagef("--attr %q is not KEY=VALUE", v)
		}
		if _, dup := out[key]; dup {
			return nil, usagef("--attr gives the key %s twice", key)
		}
		out[key] = value
	}
	return out, nil
}

// words reads the values of --image, --network or --device, which flag
// names: WORD=SOURCE, or WORD for WORD=WORD.
func words(flag string, values []string) (map[string]string, error) {
	out := map[string]string{}
	for _, v := range values {
		word, source, ok := strings.Cut(v, "=")
		if !ok {
			source = word
		}
		if word == "" || source == "" {
			return nil, usagef("--%s %q is not WORD or WORD=SOURCE", flag, v)
		}
		if _, dup := out[word]; dup {
			return nil, usagef("--%s gives the word %s twice", flag, word)
		}
		out[word] = source
	}
	return out, nil
}

var sizePattern = regexp.MustCompile(`^([0-9]+)([KkMmGgTt]?)$`)

// parseSize reads the value of --memory: a number of bytes, or a number and
// K, M, G or T, each 1024 times the one before.
func parseSize(v string) (uint64, error) {
	m := sizePattern.FindStringSubmatch(v)
	bad := usagef("--memory %q is not a size such as 512M or 2G", v)
	if m == nil {
		return 0, bad
	}
	n, err := strconv.ParseUint(m[1], 10, 64)
	if err != nil || n == 0 {
		return 0, bad
	}
	shift := map[string]uint{"": 0, "K": 10, "M": 20, "G": 30, "T": 40}[strings.ToUpper(m[2])]
	if n > (^uint64(0))>>shift {
		return 0, bad
	}
	return n << shift, nil
}

var cpusPattern = regexp.MustCompile(`^(\d+)(?:\.(\d{1,3}))?$`)

// parseCPUs reads the value of --cpus: a number of cores, with at most three
// digits after the point and at least 0.01, as thousandths of one core. The
// reading uses no float.
func parseCPUs(v string) (uint64, error) {
	m := cpusPattern.FindStringSubmatch(v)
	bad := usagef("--cpus %q is not a number of cores such as 4 or 0.5, at least 0.01", v)
	if m == nil {
		return 0, bad
	}
	whole, err := strconv.ParseUint(m[1], 10, 64)
	if err != nil || whole > math.MaxUint64/1000-1 {
		return 0, bad
	}
	frac, _ := strconv.ParseUint(m[2]+strings.Repeat("0", 3-len(m[2])), 10, 64)
	if n := whole*1000 + frac; n >= 10 {
		return n, nil
	}
	return 0, bad
}

// cpus writes thousandths of one core as the exact decimal: 500 is 0.5, 4000
// is 4.
func cpus(thousandths uint64) string {
	s := strconv.FormatUint(thousandths/1000, 10)
	if f := thousandths % 1000; f > 0 {
		s += "." + strings.TrimRight(fmt.Sprintf("%03d", f), "0")
	}
	return s
}

func realmNew(c *client, a *args) error {
	cmd := c.cmd
	if err := cmd.noRest(a); err != nil {
		return err
	}
	switch {
	case len(a.pos) == 0:
		return usagef("\"sealab realm new\" needs NAME")
	case len(a.pos) > 1 && strings.Contains(a.pos[1], "="):
		return usagef("%q is no argument of \"sealab realm new\"; use --bind NAME=SOURCE for a service or --image WORD=SOURCE for an image", a.pos[1])
	case len(a.pos) > 1:
		return usagef("\"sealab realm new\" takes one NAME, and %q is a second", a.pos[1])
	}
	name := a.pos[0]
	if a.realm != "" {
		name = a.realm + "/" + name
	}
	m, err := parseMembers(a)
	if err != nil {
		return err
	}
	in := struct {
		Name string `json:"name"`
		members
	}{name, m}
	var out realmOut
	answer, err := c.call(realmService, "New", in, &out)
	switch {
	case isCode(err, "already_exists"):
		return failf("already_exists", "realm %s already exists", name)
	case isCode(err, "not_found"):
		return c.whyNotFound(err, name, m.Bind)
	case err != nil:
		return saysPath(err, m.Bind)
	}
	return c.print(answer, func(w io.Writer) error { return printRealm(w, &out, false, nil) })
}

// members are the members of New and of Bind that say what a realm holds and
// how its tasks run, as the flags of both verbs and a realm's text give them.
type members struct {
	Bind         map[string]string `json:"bind,omitempty"`
	Attrs        map[string]string `json:"attrs,omitempty"`
	Images       map[string]string `json:"images,omitempty"`
	Networks     map[string]string `json:"networks,omitempty"`
	Devices      map[string]string `json:"devices,omitempty"`
	Tethers      map[string]string `json:"tethers,omitempty"`
	Volumes      []string          `json:"volumes,omitempty"`
	Env          map[string]string `json:"env,omitempty"`
	Workdir      string            `json:"workdir,omitempty"`
	MemoryMax    uint64            `json:"memory_max,omitempty"`
	ProcessesMax uint64            `json:"processes_max,omitempty"`
	CPUMax       uint64            `json:"cpu_max,omitempty"`
}

// empty reports whether no flag gave a member.
func (m members) empty() bool {
	return len(m.Bind) == 0 && len(m.Attrs) == 0 && len(m.Images) == 0 && len(m.Networks) == 0 && len(m.Devices) == 0 && len(m.Tethers) == 0 && len(m.Volumes) == 0 && len(m.Env) == 0 && m.Workdir == "" &&
		m.MemoryMax == 0 && m.ProcessesMax == 0 && m.CPUMax == 0
}

// parseMembers reads the flags of realm new and of realm bind.
func parseMembers(a *args) (members, error) {
	var m members
	var err error
	if m.Bind, err = binds("bind", a.multi["bind"]); err != nil {
		return m, err
	}
	if m.Attrs, err = attrs(a.multi["attr"]); err != nil {
		return m, err
	}
	if m.Images, err = words("image", a.multi["image"]); err != nil {
		return m, err
	}
	if m.Networks, err = words("network", a.multi["network"]); err != nil {
		return m, err
	}
	if m.Devices, err = words("device", a.multi["device"]); err != nil {
		return m, err
	}
	if m.Tethers, err = binds("tether", a.multi["tether"]); err != nil {
		return m, err
	}
	if m.Env, err = envs(a.multi["env"]); err != nil {
		return m, err
	}
	m.Volumes, m.Workdir = a.multi["volume"], a.vals["workdir"]
	if v, ok := a.vals["memory"]; ok {
		if m.MemoryMax, err = parseSize(v); err != nil {
			return m, err
		}
	}
	if v, ok := a.vals["processes"]; ok {
		if m.ProcessesMax, err = strconv.ParseUint(v, 10, 64); err != nil || m.ProcessesMax == 0 {
			return m, usagef("--processes %q is not a whole number above 0", v)
		}
	}
	if v, ok := a.vals["cpus"]; ok {
		if m.CPUMax, err = parseCPUs(v); err != nil {
			return m, err
		}
	}
	return m, nil
}

// saysPath adds to the Linker's refusal of a name of bound that is a path but
// for its first "/" the path to write.
func saysPath(err error, bound map[string]string) error {
	var e *apiError
	if !errors.As(err, &e) || e.Code != "invalid_argument" {
		return err
	}
	for _, n := range sortedKeys(bound) {
		if _, perr := paths.Parse("/" + n); perr == nil && strings.HasPrefix(e.Message, fmt.Sprintf("bind gives %q, which is not a service name:", n)) {
			e.Message += ". Write /" + n + "."
		}
	}
	return err
}

// parentOf returns PARENT of PARENT/NAME, or "".
func parentOf(name string) string {
	if i := strings.LastIndex(name, "/"); i >= 0 {
		return name[:i]
	}
	return ""
}

// whyNotFound says which part of a New or a Bind of the realm name was not
// found: the realm above it, or a source that it does not hold. A realm
// below another binds only what the realm above holds; any other binds what
// the caller holds.
func (c *client) whyNotFound(err error, name string, bound map[string]string) error {
	parent := parentOf(name)
	var held []string
	var attrs map[string]string
	// The root holds each attribute, and GET / of it gives none.
	root := false
	if parent != "" {
		var p realmOut
		if _, perr := c.call(realmService, "Show", map[string]string{"realm": parent}, &p); perr != nil {
			if isCode(perr, "not_found") {
				return failf("not_found", "realm %s not found", parent)
			}
			return err
		}
		for _, n := range p.Services {
			held = append(held, n.Name)
		}
		attrs = p.Attrs
	} else {
		r, rerr := c.here()
		if rerr != nil {
			return err
		}
		held = r.names()
		if r.Realm == nil {
			root = true
		} else {
			attrs = r.Realm.Attrs
		}
	}
	// A holder of the attribute holds the old name, which no listing gives.
	facts := root || attrs[linker.FactsAttr] != ""
	// A source at, below or above a path of the holder can be one that it
	// holds. A bind with no server yet is in no GET /, so Show gives the
	// caller's own binds.
	may := reach(held)
	var missing []string
	for _, n := range sortedKeys(bound) {
		// The Linker says what a local path lacks.
		if !strings.HasPrefix(bound[n], "./") && !may.holds(bound[n]) && !(facts && bound[n] == linker.OldFactsName) {
			missing = append(missing, bound[n])
		}
	}
	if len(missing) > 0 && parent == "" {
		var own realmOut
		if _, oerr := c.call(realmService, "Show", struct{}{}, &own); oerr == nil {
			for _, n := range own.Services {
				may = append(may, n.Name)
			}
			missing = slices.DeleteFunc(missing, may.holds)
		}
	}
	if len(missing) == 0 {
		return namesSources(err, held, bound)
	}
	list := "nothing"
	if len(held) > 0 {
		list = strings.Join(held, ", ")
	}
	if parent != "" {
		return failf("not_found", "%s holds no name %s; it holds %s", parent, missing[0], list)
	}
	r, _ := c.here()
	who := "the caller holds"
	if r != nil && r.Realm == nil {
		who = "the host holds"
	}
	return failf("not_found", "%s no name %s to bind; %s %s", who, strings.Join(missing, " or "), who, list)
}

// namesSources adds to the Linker's refusal of a source that is not held each
// source of bound that the holder of held lacks: one that is at, below and
// above no held name. The Linker names no source: see its errNotHeld.
func namesSources(err error, held []string, bound map[string]string) error {
	var e *apiError
	if !errors.As(err, &e) || e.Message != "the source holds no such name to bind" {
		return err
	}
	may := reach(held)
	var sources []string
	for _, n := range sortedKeys(bound) {
		if !strings.HasPrefix(bound[n], "./") && !may.holds(bound[n]) {
			sources = append(sources, find.URL(bound[n]))
		}
	}
	if len(sources) == 0 {
		return err
	}
	return failf("not_found", "%s: %s", e.Message, strings.Join(sources, " or "))
}

func sortedKeys(m map[string]string) []string {
	var k []string
	for n := range m {
		k = append(k, n)
	}
	slices.Sort(k)
	return k
}

// tetherTable writes to b a blank line and the tethers under TETHER, one line
// for each rule with the path on the first alone, and nothing for no tether.
func tetherTable(b *strings.Builder, columns int, tethers []tetherOut) {
	if len(tethers) == 0 {
		return
	}
	header := []string{"TETHER", "TEXT"}
	given := slices.ContainsFunc(tethers, func(i tetherOut) bool { return i.Given != "" })
	if given {
		header = append(header, "GIVEN")
	}
	var rows [][]string
	for _, i := range tethers {
		for n, rule := range runner.Rules(i.Text) {
			row := []string{i.Name, rule}
			if given {
				row = append(row, dash(i.Given))
			}
			if n > 0 {
				row = []string{"", rule}
			}
			rows = append(rows, row)
		}
	}
	b.WriteString("\n")
	table(b, columns, header, rows)
}

// printRealm prints a realm: its name, its limits, each name that it holds,
// its images, its networks, its devices, its tethers and, for a realm that Show
// gave, its tasks. own says that it is the realm that the caller is in: for the host, which
// has no task, that is the root, which has no limits. down marks the names whose
// service does not answer.
func printRealm(w io.Writer, r *realmOut, own bool, down map[string]string) error {
	var b strings.Builder
	columns := columnsOf(w)
	root := own && r.Task == ""
	switch {
	case root:
		b.WriteString("realm   the root\n")
	case own:
		fmt.Fprintf(&b, "realm   %s\n", dash(r.Name))
	default:
		fmt.Fprintf(&b, "realm   %s\n", r.Name)
	}
	if r.ID != "" {
		fmt.Fprintf(&b, "id      %s\n", r.ID)
	}
	if own && r.Task != "" {
		fmt.Fprintf(&b, "task    %s\n", r.Task)
	}
	memory, processes, cores := "-", "-", "-"
	if r.MemoryMax > 0 {
		memory = size(r.MemoryMax)
	}
	if r.ProcessesMax > 0 {
		processes = strconv.FormatUint(r.ProcessesMax, 10)
	}
	if r.CPUMax > 0 {
		cores = cpus(r.CPUMax)
	}
	if !root {
		fmt.Fprintf(&b, "limits  memory %s, processes %s, cpus %s\n", memory, processes, cores)
	}
	if line := usageLine(r.MemoryBytes, r.CPUUsec); line != "" {
		fmt.Fprintf(&b, "usage   %s\n", line)
	}
	if len(r.Tasks) > 0 {
		ended := 0
		for _, t := range r.Tasks {
			if t.ended() {
				ended++
			}
		}
		fmt.Fprintf(&b, "tasks   %d running, %d ended\n", len(r.Tasks)-ended, ended)
	}
	if len(r.Owned) > 0 {
		fmt.Fprintf(&b, "owns    %s\n", strings.Join(r.Owned, ", "))
	}
	if len(r.Attrs) > 0 {
		var attrs []string
		for _, key := range sortedKeys(r.Attrs) {
			attrs = append(attrs, key+"="+r.Attrs[key])
		}
		fmt.Fprintf(&b, "attrs   %s\n", strings.Join(attrs, ", "))
	}
	if r.Workdir != "" {
		fmt.Fprintf(&b, "workdir %s\n", printable.Word(r.Workdir))
	}
	b.WriteString("\n")
	header := []string{"SERVICE", "PROTOCOL"}
	// The host reads here what the root binds.
	sourced := !own || root
	if sourced {
		header = append(header, "SOURCE")
	}
	var rows [][]string
	for _, n := range r.Services {
		protocol := dash(n.Protocol)
		protocol = cmp.Or(down[n.Name], protocol)
		row := []string{n.Name, protocol}
		if sourced {
			row = append(row, dash(cmp.Or(n.Source, n.To)))
		}
		rows = append(rows, row)
	}
	table(&b, columns, header, rows)
	if len(r.Images) > 0 {
		var rows [][]string
		for _, i := range r.Images {
			rows = append(rows, []string{i.Image, i.Source})
		}
		b.WriteString("\n")
		table(&b, columns, []string{"IMAGE", "SOURCE"}, rows)
	}
	if len(r.Networks) > 0 {
		var rows [][]string
		for _, n := range r.Networks {
			rows = append(rows, []string{n.Network, n.Source})
		}
		b.WriteString("\n")
		table(&b, columns, []string{"NETWORK", "SOURCE"}, rows)
	}
	if len(r.Devices) > 0 {
		var rows [][]string
		for _, d := range r.Devices {
			rows = append(rows, []string{d.Device, d.Source})
		}
		b.WriteString("\n")
		table(&b, columns, []string{"DEVICE", "SOURCE"}, rows)
	}
	tetherTable(&b, columns, r.Tethers)
	if len(r.Volumes) > 0 {
		header := []string{"VOLUME", "PATH", "MODE"}
		if root {
			header = []string{"VOLUME"}
		} else if !own {
			header = append(header, "SOURCE")
		}
		var rows [][]string
		for _, v := range r.Volumes {
			row := []string{v.Name, v.Path, v.Mode}
			if root {
				// The host offers the source, and no task has it at a path.
				row = []string{v.Source}
			} else if !own {
				row = append(row, v.Source)
			}
			rows = append(rows, row)
		}
		b.WriteString("\n")
		table(&b, columns, header, rows)
	}
	if len(r.Env) > 0 {
		var rows [][]string
		for _, k := range sortedKeys(r.Env) {
			rows = append(rows, []string{k, printable.Word(r.Env[k])})
		}
		b.WriteString("\n")
		table(&b, columns, []string{"VARIABLE", "VALUE"}, rows)
	}
	if _, err := io.WriteString(w, b.String()); err != nil {
		return err
	}
	return nil
}

// printRealmTasks prints what Show gave below a realm: the realms below it
// that the caller made, when there are any, and its own tasks as a tree, with
// a row for each daemon before the tasks that it started. A task that ended
// has a row only when a task below it has not: a realm holds each ended task
// until it is removed, and printRealm counts them. A daemon always has a row.
// The table has the column NETWORK for a realm that holds a network, and DEVICES
// for one that holds a device.
func printRealmTasks(w io.Writer, r *realmOut) error {
	var b strings.Builder
	if len(r.Realms) > 0 {
		b.WriteString("\n")
		realmTable(&b, columnsOf(w), r.Realms)
	}
	b.WriteString("\n")
	// A task comes after the task that ran it.
	shown := map[string]bool{}
	for _, t := range slices.Backward(r.Tasks) {
		if shown[t.ID] || !t.ended() {
			shown[t.ID], shown[t.Below] = true, true
		}
	}
	depth := map[string]int{}
	var rows [][]string
	for _, t := range treeOf(r.Tasks, r.Daemons) {
		if !shown[t.ID] && !t.isDaemon {
			continue
		}
		d := 0
		if t.Below != "" {
			d = depth[t.Below] + 1
		}
		depth[t.ID] = d
		row := []string{strings.Repeat("  ", d) + t.ID, dash(t.Label), t.imageWord()}
		if len(r.Networks) > 0 {
			row = append(row, dash(t.Network))
		}
		if len(r.Devices) > 0 {
			row = append(row, dash(strings.Join(t.Devices, ", ")))
		}
		rows = append(rows, append(row, t.State, t.status()))
	}
	header := []string{"TASK", "LABEL", "IMAGE"}
	if len(r.Networks) > 0 {
		header = append(header, "NETWORK")
	}
	if len(r.Devices) > 0 {
		header = append(header, "DEVICES")
	}
	table(&b, columnsOf(w), append(header, "STATE", "STATUS"), rows)
	_, err := io.WriteString(w, b.String())
	return err
}

// realmTable writes a table of realms, as List gives them: each with what it
// holds and the number of its tasks that run and that ended.
func realmTable(w io.Writer, columns int, realms []realmEntry) {
	var rows [][]string
	for _, r := range realms {
		var held []string
		for _, n := range r.Services {
			held = append(held, n.Name)
		}
		rows = append(rows, []string{dash(r.Name), r.ID, dash(strings.Join(held, ", ")), strconv.Itoa(r.TasksRunning), strconv.Itoa(r.TasksEnded)})
	}
	table(w, columns, []string{"REALM", "ID", "HOLDS", "RUNNING", "ENDED"}, rows)
}

// realmEntry is an entry of the answer of List. realmList writes it again for
// --realm with --json, so a member that it lacks is lost there.
type realmEntry struct {
	ID           string       `json:"id"`
	Name         string       `json:"name"`
	Services     []nameOut    `json:"services"`
	Networks     []networkOut `json:"networks,omitempty"`
	Devices      []deviceOut  `json:"devices,omitempty"`
	TasksRunning int          `json:"tasks_running"`
	TasksEnded   int          `json:"tasks_ended"`
}

func realmList(c *client, a *args) error {
	cmd := c.cmd
	if err := cmd.noRest(a); err != nil {
		return err
	}
	if len(a.pos) > 0 {
		return usagef("\"sealab realm list\" takes no argument")
	}
	var out struct {
		Realms []realmEntry `json:"realms"`
	}
	answer, err := c.call(realmService, "List", struct{}{}, &out)
	if err != nil {
		return err
	}
	if a.realm != "" {
		// --realm keeps the realm and the realms below it.
		var kept []realmEntry
		for _, r := range out.Realms {
			if r.Name == a.realm || r.ID == a.realm || strings.HasPrefix(r.Name, a.realm+"/") {
				kept = append(kept, r)
			}
		}
		if len(kept) == 0 {
			return failf("not_found", "realm %s not found", a.realm)
		}
		out.Realms = kept
		answer, _ = json.Marshal(out)
	}
	if c.json {
		return c.write(printRaw(c.stdout, answer))
	}
	var b strings.Builder
	realmTable(&b, c.out().columns, out.Realms)
	return c.write(printRaw(c.stdout, []byte(b.String())))
}

func realmShow(c *client, a *args) error {
	names, err := realmArgs(c.cmd, a, false)
	if err != nil {
		return err
	}
	if len(names) > 1 {
		return c.printRealms(names, "\n", c.showRealm)
	}
	if names[0] == "" {
		return c.showOwn()
	}
	answer, render, err := c.showRealm(names[0])
	if err != nil {
		return err
	}
	return c.print(answer, render)
}

// notAnswering is the cell of show for a name whose description cannot be read.
const notAnswering = "does not answer"

// showRealm is the realmCall of show.
func (c *client) showRealm(name string) ([]byte, func(io.Writer) error, error) {
	var out realmOut
	answer, err := c.call(realmService, "Show", map[string]any{"realm": name, "usage": true}, &out)
	if err != nil {
		return nil, nil, err
	}
	return answer, func(w io.Writer) error {
		// A name whose service does not answer: the caller's own name that it
		// leads to has an error in the caller's GET /, or is gone from it.
		down := map[string]string{}
		if r, err := c.here(); err == nil {
			for _, n := range out.Services {
				// A name that leads to no service of the host was not tried.
				if n.To == "" {
					continue
				}
				switch e := r.entry(n.To); {
				case e != nil && e.Error != nil:
					down[n.Name] = notAnswering
				case e != nil || n.Protocol != "":
				case slices.ContainsFunc(r.names(), func(name string) bool { return isBelow(n.To, name) }):
					// A path below a set or a server is in no GET /. A path
					// that is wrongly spelled gives no description, and the
					// cell names it.
					own := ""
					if r.Realm == nil {
						own = "@" + out.ID + ":" + strings.TrimPrefix(n.Name, "/")
					}
					if d, err := c.describeRight(name, n.To, own); err != nil || d.Entries == nil && d.Endpoints == nil {
						down[n.Name] = "no description of " + find.URL(n.To)
					}
				default:
					down[n.Name] = notAnswering
				}
			}
		}
		if err := printRealm(w, &out, false, down); err != nil {
			return err
		}
		return printRealmTasks(w, &out)
	}, nil
}

// showOwn shows the realm that the caller is in, from GET /, which needs
// neither of the system's services. With --json it prints the object of
// /sys/realm/Show with no realm, and the command adds `server`, true, to the
// entry of each name that a task serves; Show does not give it. On the host it
// shows the root, as Show gives it: GET / does not say what a name of the root
// leads to.
func (c *client) showOwn() error {
	r, err := c.here()
	if err != nil {
		return err
	}
	down := map[string]string{}
	for _, s := range r.Services {
		if s.Error != nil {
			down[s.Service] = notAnswering
		}
	}
	if r.Realm == nil {
		var out realmOut
		answer, err := c.call(realmService, "Show", struct{}{}, &out)
		if err != nil {
			return err
		}
		return c.print(answer, func(w io.Writer) error { return printRealm(w, &out, true, down) })
	}
	out := realmOut{Name: r.Realm.Name, Task: r.Realm.Task, Attrs: r.Realm.Attrs, MemoryMax: r.Realm.MemoryMax, ProcessesMax: r.Realm.ProcessesMax, CPUMax: r.Realm.CPUMax, Services: []nameOut{}, Images: r.Images, Networks: r.Networks, Devices: r.Devices, Tethers: r.Tethers, Volumes: r.Volumes, Owned: r.Realm.Owned}
	for _, s := range r.Services {
		out.Services = append(out.Services, nameOut{Name: s.Service, Protocol: s.Protocol, Server: s.Server})
	}
	if c.json {
		b, _ := json.Marshal(out)
		return c.write(printRaw(c.stdout, b))
	}
	return c.write(printRealm(c.out(), &out, true, down))
}

func realmBind(c *client, a *args) error {
	names, err := realmArgs(c.cmd, a, false)
	if err != nil {
		return err
	}
	exact := a.bools["exact"]
	if exact && len(names) > 1 {
		return usagef("\"sealab realm bind --exact\" takes one NAME: it takes away what the options do not name")
	}
	m, err := parseMembers(a)
	if err != nil {
		return err
	}
	if m.empty() && !exact {
		return usagef("\"sealab realm bind\" needs at least one option: --bind, --attr, --image, --network, --device, --tether, --volume, --env, --workdir, --memory, --processes, --cpus or --exact")
	}
	bind := func(name string) ([]byte, func(io.Writer) error, error) {
		return c.bindRealm(name, m, exact)
	}
	if len(names) > 1 {
		return c.printRealms(names, "\n", bind)
	}
	answer, render, err := bind(names[0])
	if err != nil {
		return err
	}
	return c.print(answer, render)
}

// bindRealm is the realmCall of bind. It changes nothing of m, which the next
// realm takes too.
func (c *client) bindRealm(name string, m members, exact bool) ([]byte, func(io.Writer) error, error) {
	in := struct {
		Realm string `json:"realm,omitempty"`
		members
		Exact bool `json:"exact,omitempty"`
	}{name, m, exact}
	var out realmOut
	answer, err := c.call(realmService, "Bind", in, &out)
	switch {
	case isCode(err, "not_found") && name == "":
		// The caller's own realm: the message says which part was not found.
		return nil, nil, err
	case isCode(err, "not_found"):
		var shown realmOut
		if _, serr := c.call(realmService, "Show", map[string]string{"realm": name}, &shown); isCode(serr, "not_found") {
			return nil, nil, err
		}
		if shown.Name != "" {
			name = shown.Name
		}
		// A local path is an inward name, which the realm reads itself: err
		// names its missing part. REALM/NAME is one, with no "./".
		bound := maps.Clone(m.Bind)
		maps.DeleteFunc(bound, func(_, source string) bool {
			return strings.HasPrefix(source, "./") || !strings.HasPrefix(source, "/") && strings.Contains(source, "/")
		})
		return nil, nil, c.whyNotFound(err, name, bound)
	case err != nil:
		return nil, nil, saysPath(err, m.Bind)
	}
	return answer, func(w io.Writer) error { return printRealm(w, &out, name == "", nil) }, nil
}

// unbindBody is the member unbind of Bind.
type unbindBody struct {
	Bind     []string `json:"bind,omitempty"`
	Images   []string `json:"images,omitempty"`
	Networks []string `json:"networks,omitempty"`
	Devices  []string `json:"devices,omitempty"`
	Tethers  []string `json:"tethers,omitempty"`
}

func realmUnbind(c *client, a *args) error {
	names, err := realmArgs(c.cmd, a, false)
	if err != nil {
		return err
	}
	var keys unbindBody
	some := false
	for _, f := range []struct {
		flag string
		into *[]string
	}{{"bind", &keys.Bind}, {"image", &keys.Images}, {"network", &keys.Networks}, {"device", &keys.Devices}, {"tether", &keys.Tethers}} {
		for _, v := range a.multi[f.flag] {
			if v == "" {
				return usagef("--%s is empty: unbind takes a key", f.flag)
			}
			if strings.Contains(v, "=") {
				return usagef("--%s %q has a source: unbind takes a key alone", f.flag, v)
			}
			*f.into = append(*f.into, v)
			some = true
		}
	}
	if !some {
		return usagef("\"sealab realm unbind\" needs at least one option: --bind, --image, --network, --device or --tether")
	}
	unbind := func(name string) ([]byte, func(io.Writer) error, error) {
		return c.unbindRealm(name, keys)
	}
	if len(names) > 1 {
		return c.printRealms(names, "\n", unbind)
	}
	answer, render, err := unbind(names[0])
	if err != nil {
		return err
	}
	return c.print(answer, render)
}

// unbindRealm is the realmCall of unbind.
func (c *client) unbindRealm(name string, keys unbindBody) ([]byte, func(io.Writer) error, error) {
	in := struct {
		Realm  string     `json:"realm,omitempty"`
		Unbind unbindBody `json:"unbind"`
	}{name, keys}
	var out realmOut
	answer, err := c.call(realmService, "Bind", in, &out)
	var refused *apiError
	if errors.As(err, &refused) && strings.Contains(refused.Message, `unknown member "unbind"`) {
		return nil, nil, failf(refused.Code, "the system is older than this sealab and has no unbind: nothing changed")
	}
	if err != nil {
		return nil, nil, err
	}
	return answer, func(w io.Writer) error {
		if err := printRealm(w, &out, name == "", nil); err != nil {
			return err
		}
		return printUnbound(w, out.Unbound)
	}, nil
}

// printUnbound prints what a removal does that the realm does not show.
func printUnbound(w io.Writer, u *unboundOut) error {
	if u == nil {
		return nil
	}
	var b strings.Builder
	b.WriteString("\n")
	for _, p := range u.Uncovered {
		fmt.Fprintf(&b, "%s leads to %s now\n", p.Name, p.To)
	}
	for _, d := range u.Daemons {
		fmt.Fprintf(&b, "the next task of the daemon %s in %s has other tethers\n", d.Daemon, d.Realm)
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// removeOut is an answer of Remove.
type removeOut struct {
	TasksStopped int  `json:"tasks_stopped"`
	TasksRemoved int  `json:"tasks_removed"`
	Realms       int  `json:"realms"`
	Done         bool `json:"done"`
}

// removedLine returns what writes the line of a removal of the realm name.
func removedLine(name string, done bool) func(io.Writer) error {
	return func(w io.Writer) error {
		if done {
			// A removal that is done exits 0 though its line is lost.
			fmt.Fprintf(w, "realm %s removed\n", name)
			return nil
		}
		_, err := fmt.Fprintf(w, "realm %s removing\n", name)
		return err
	}
}

func (c *client) removeRealm(name string) ([]byte, removeOut, error) {
	var out removeOut
	answer, err := c.call(realmService, "Remove", map[string]string{"realm": name}, &out)
	return answer, out, err
}

func realmRemove(c *client, a *args) error {
	names, err := realmArgs(c.cmd, a, true)
	if err != nil {
		return err
	}
	if len(names) > 1 {
		return c.removeRealms(names)
	}
	answer, out, err := c.removeRealm(names[0])
	if err != nil {
		return err
	}
	return c.print(answer, removedLine(names[0], out.Done))
}

// removeRealms removes several realms, and none when the check of one fails. A
// removal takes the realms below its realm, so a realm below another of names
// has no call of its own.
func (c *client) removeRealms(names []string) error {
	// paths are the names that Show gives: each from the caller's realm down,
	// also for a realm that names gives by its id.
	paths, bad := map[string]string{}, map[string]error{}
	var badNames []string
	for _, name := range names {
		var shown realmOut
		if _, err := c.call(realmService, "Show", map[string]string{"realm": name}, &shown); err != nil {
			bad[name], badNames = err, append(badNames, name)
			continue
		}
		paths[name] = cmp.Or(shown.Name, name)
	}
	if len(bad) > 0 {
		// Text names the bad realms. --json has an element for each realm.
		listed := badNames
		if c.json {
			listed = names
		}
		return c.printRealms(listed, "", func(name string) ([]byte, func(io.Writer) error, error) {
			return nil, nil, cmp.Or(bad[name], failf("invalid_argument", "not removed: the check of another NAME failed"))
		})
	}
	type removal struct {
		answer []byte
		out    removeOut
		err    error
	}
	removals := map[string]removal{}
	return c.printRealms(names, "", func(name string) ([]byte, func(io.Writer) error, error) {
		// top is the first NAME of the highest realm that holds this one.
		top := ""
		for _, other := range names {
			covers := paths[name] == paths[other] || strings.HasPrefix(paths[name], paths[other]+"/")
			if covers && (top == "" || len(paths[other]) < len(paths[top])) {
				top = other
			}
		}
		r, made := removals[top]
		if !made {
			r.answer, r.out, r.err = c.removeRealm(top)
			removals[top] = r
		}
		var element any
		switch {
		case r.err != nil && name == top:
			return nil, nil, r.err
		case r.err != nil:
			e := asCLIError(r.err)
			return nil, nil, failf(e.code, "not removed with realm %s: %s", top, e.msg)
		case name == top:
			// The answer has no name.
			members := map[string]any{}
			if err := json.Unmarshal(r.answer, &members); err != nil {
				return nil, nil, err
			}
			members["name"] = name
			element = members
		default:
			element = struct {
				Name string `json:"name"`
				removeOut
			}{name, removeOut{Done: r.out.Done}}
		}
		b, err := json.Marshal(element)
		return b, removedLine(name, r.out.Done), err
	})
}
