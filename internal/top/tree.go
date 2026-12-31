package top

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

// sums are the model calls of one line.
type sums struct {
	calls, input, output, cacheRead, cacheWrite int64
	// models holds the name of each model that the calls name. A sums that
	// is a copy shares the set of its source, so add never writes to a set
	// in place.
	models map[string]struct{}
}

func (s *sums) add(o sums) {
	for m := range o.models {
		if _, ok := s.models[m]; !ok {
			s.models = with(s.models, m)
		}
	}
	s.calls = plus(s.calls, o.calls)
	s.input = plus(s.input, o.input)
	s.output = plus(s.output, o.output)
	s.cacheRead = plus(s.cacheRead, o.cacheRead)
	s.cacheWrite = plus(s.cacheWrite, o.cacheWrite)
}

// with returns a new set that holds set and m.
func with(set map[string]struct{}, m string) map[string]struct{} {
	n := make(map[string]struct{}, len(set)+1)
	for k := range set {
		n[k] = struct{}{}
	}
	n[m] = struct{}{}
	return n
}

// tokens returns the whole input and the output.
func (s sums) tokens() int64 {
	return plus(plus(s.input, plus(s.cacheRead, s.cacheWrite)), s.output)
}

// plus returns the sum of two counts, or the greatest integer when the sum
// is above it. A sender chooses the counts of its rows, and a sum that wraps
// would show a realm that spent less than nothing. A count below 0 is no
// count, and adds nothing.
func plus(a, b int64) int64 {
	if b <= 0 {
		return a
	}
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

// use is what a line uses now: memory in bytes, processor in cores, and the
// processor time so far in microseconds. A task's line sums the figures of
// the task and of the tasks below it; a realm's line holds the figures that
// the list gives for the realm's slice, which count what is below it. A
// line has each figure only when the list gives it.
type use struct {
	mem                     uint64
	cpu                     float64
	usec                    uint64
	hasMem, hasCPU, hasUsec bool
}

func (u *use) add(o use) {
	if o.hasMem {
		u.mem, u.hasMem = u.mem+o.mem, true
	}
	if o.hasCPU {
		u.cpu, u.hasCPU = u.cpu+o.cpu, true
	}
	if o.hasUsec {
		u.usec, u.hasUsec = u.usec+o.usec, true
	}
}

// kind is what a line of the tree is.
type kind int

const (
	realmLine kind = iota
	taskLine
	// daemonLine is the line of a daemon: it is no task, so the view never
	// hides it as the line of a task that ended.
	daemonLine
	// removedLine sums the calls of every path that the lists no longer
	// hold.
	removedLine
	totalLine
	// topLine is the line of the realm that the tree starts at, in the place
	// of the total.
	topLine
)

// line is one line of the tree.
type line struct {
	kind               kind
	depth              int
	name, label, state string
	// id is the id of a realm's line, and empty for the other lines: a
	// task's line has its id as its name.
	id string
	// trace is the id of the trace of a task's line, as the lists give it, or
	// empty.
	trace string
	// failed says that a daemon's line is of a daemon that waits after a run
	// that failed.
	failed bool
	// stateText is the text of the cell of the state of a task or a daemon:
	// at most 6 cells. It is empty for a line of another kind.
	stateText string
	// opens is the line of the task that the keys of a daemon's line open,
	// or nil when the daemon has no task in the list.
	opens *line
	// one is the line of the one daemon or task of a realm, when the realm's
	// line stands for both (see joined), and else nil.
	one *line
	// task is the id of the live task of a daemon's line, whose use the
	// line shows, or empty: the task has no line of its own.
	task string
	// cron says that a daemon's line is of a daemon with a schedule.
	cron bool
	// network is the mark of the column NET: heldNetwork or heldTether for a
	// task or a daemon, and for a realm one of them or both. devices is the
	// words of the devices of a task or a daemon, and for a realm the first of
	// its words with the count of the others. image is the word of the image of
	// a task or a daemon. Each is empty when the lists say none.
	network, devices, image string
	// sandboxed says that the line is of a realm under sandbox, or of a task or
	// a daemon of one. No list says that a task's own start put it under
	// sandbox.
	sandboxed bool
	// detail is the line that the key i shows for the line, in words.
	detail string
	// path is the path of the line's spans, or empty when the
	// view knows none; noPath then says why.
	path, noPath string
	// counted says that Usage can count the line's calls: a line that it
	// cannot count shows none.
	counted bool
	// key names the line across two snapshots, so that the selection stays
	// on it.
	key  string
	sums sums
	use  use
}

// heldNetwork stands in the column NET for the network of a line and heldTether
// for its tethers, and sandboxMark stands in the column BOX for a line under
// sandbox.
const (
	heldNetwork = "⇄"
	heldTether  = "⇢"
	sandboxMark = "▣"
)

// node is a realm of the tree. Its sums count the calls below it, and its
// use is the realm's own figures from the list.
type node struct {
	name  string
	id    string
	key   string
	path  string
	below []*node
	tasks []*leaf
	// networks and devices are the words of what a realm holds.
	networks, devices []string
	tethered          bool
	sandboxed         bool
	sums              sums
	use               use
}

// leaf is a task of the tree. Its sums and its use are its own, without the
// tasks below it.
type leaf struct {
	id, label, state, path, trace, network, image string
	devices                                       []string
	daemon, failed, tethered, sandboxed           bool
	of                                            daemon
	sums                                          sums
	use                                           use
	// below are the tasks that this task ran with no realm named.
	below []*leaf
}

// The reasons of a line that has no path.
const (
	noPathKnown  = "the view knows no path of this line"
	noPathInTask = "the read service gives a task its own calls and spans alone"
)

// lines returns the tree of s: each realm with the realms and the tasks
// below it, each task with the tasks that it ran with no realm named, a line
// for the calls of the paths that are gone when there are any, and the
// total. cpu holds the processor of each realm and each task in cores, by its
// id. Each task that the list holds has a line, also one that ended and called
// no model: the view hides the ended tasks, and e shows them.
//
// At a task's socket, s.self is the task's id. The lists give the realms
// and the tasks that the task can see, and the read service gives a task
// its own path alone, as "/": a path below the task's realm is no path of
// the task's. So in a task, no line of the lists has a path or calls, and
// the first line is the task itself, at "/".
func (s *snapshot) lines(cpu map[string]float64) []line {
	return s.build(cpu, false)
}

// treeLines returns the lines of the tree of top. It differs from lines in one
// way: the live task of a daemon has no line of its own, and the line of the
// daemon holds its use. The lookups by task id read lines, which keeps that
// line.
func (s *snapshot) treeLines(cpu map[string]float64) []line {
	return s.build(cpu, true)
}

func (s *snapshot) build(cpu map[string]float64, merge bool) []line {
	// The path of a realm is the ids from the root, and its name is the
	// names from the root, so the two agree part by part.
	// The root is the caller's own realm: a task with no realm named is in it.
	root := &node{sandboxed: s.sandboxed}
	byName := map[string]*node{"": root}
	idOf := map[string]string{}
	names := make([]string, 0, len(s.realms))
	realmOf := map[string]realm{}
	for _, r := range s.realms {
		idOf[r.Name] = r.ID
		realmOf[r.Name] = r
		names = append(names, r.Name)
	}
	sort.Strings(names)
	pathOf := map[string]string{"": ""}
	byPath := map[string]*node{}
	for _, name := range names {
		parent, last := "", name
		if i := strings.LastIndex(name, "/"); i >= 0 {
			parent, last = name[:i], name[i+1:]
		}
		above, ok := byName[parent]
		if !ok {
			// The list holds no realm above this one: it stands at the top,
			// under its whole name.
			above, last, parent = root, name, ""
		}
		n := &node{name: last, id: idOf[name], key: "realm " + name, tethered: realmOf[name].Tethered, sandboxed: realmOf[name].Sandbox}
		for _, w := range realmOf[name].Networks {
			n.networks = append(n.networks, w.Network)
		}
		for _, w := range realmOf[name].Devices {
			n.devices = append(n.devices, w.Device)
		}
		n.use = useOf(realmOf[name].MemoryBytes, realmOf[name].CPUUsec, cpu, idOf[name])
		above.below = append(above.below, n)
		byName[name] = n
		abovePath, known := pathOf[parent]
		if !ok || !known {
			// The path of this realm has the ids of the realms above it,
			// and the list does not give one of them. A path that is made
			// up would take the usage and the stream of another path, so
			// the realm has neither, and neither has a realm below it.
			continue
		}
		pathOf[name] = abovePath + "/" + idOf[name]
		n.path = pathOf[name]
		byPath[n.path] = n
	}
	// A task's path is below its realm's, or below the path of the task
	// that ran it with no realm named.
	taskOf := map[string]task{}
	for _, t := range s.tasks {
		taskOf[t.ID] = t
	}
	leafOf := map[string]*leaf{}
	leaves := map[string]*leaf{}
	placing := map[string]bool{}
	var place func(t task) *leaf
	place = func(t task) *leaf {
		if l, ok := leafOf[t.ID]; ok {
			return l
		}
		l := &leaf{id: t.ID, label: t.Label, state: t.State, network: t.Network, image: t.Word, devices: t.Devices, tethered: t.Tethered, trace: strings.ToLower(t.TraceID), daemon: t.daemon, failed: t.failed, of: t.of}
		l.use = useOf(t.MemoryBytes, t.CPUUsec, cpu, t.ID)
		if n, ok := byName[t.Realm]; ok {
			l.sandboxed = n.sandboxed
		}
		leafOf[t.ID] = l
		placing[t.ID] = true
		defer delete(placing, t.ID)
		above, isBelow := taskOf[t.Below]
		// A list that names a task above which is not in it, or that goes
		// round, puts the task at its realm.
		if isBelow && !placing[above.ID] {
			up := place(above)
			up.below = append(up.below, l)
			if up.path != "" {
				l.path = up.path + "/" + t.ID
			}
		} else if n, ok := byName[t.Realm]; ok {
			n.tasks = append(n.tasks, l)
			if realmPath, known := pathOf[t.Realm]; known && t.Below == "" {
				l.path = realmPath + "/" + t.ID
			}
		}
		if l.path != "" {
			leaves[l.path] = l
		}
		return l
	}
	for _, t := range s.tasks {
		place(t)
	}
	self := &leaf{id: s.self, path: "/"}
	if s.self != "" {
		leaves = map[string]*leaf{"/": self}
	}
	// The calls of a path that the lists no longer hold count for the
	// deepest realm that they hold above it, and they are one line when
	// they hold none. At a task's socket, no realm has calls.
	var removed sums
	for _, r := range s.rows {
		u := sums{calls: r.Calls, input: r.InputTokens, output: r.OutputTokens, cacheRead: r.CacheReadTokens, cacheWrite: r.CacheWriteTokens}
		if r.Model != "" {
			u.models = map[string]struct{}{r.Model: {}}
		}
		if l, ok := leaves[r.Path]; ok {
			l.sums.add(u)
		} else if n := realmAbove(byPath, r.Path); n != nil && s.self == "" {
			n.sums.add(u)
		} else {
			removed.add(u)
		}
	}
	var sumLeaf func(l *leaf) sums
	sumLeaf = func(l *leaf) sums {
		s := l.sums
		for _, b := range l.below {
			s.add(sumLeaf(b))
		}
		return s
	}
	// useLeaf is the use of l with the tasks below it.
	var useLeaf func(l *leaf) use
	useLeaf = func(l *leaf) use {
		u := l.use
		for _, b := range l.below {
			u.add(useLeaf(b))
		}
		return u
	}
	var sum func(n *node)
	sum = func(n *node) {
		for _, l := range n.tasks {
			n.sums.add(sumLeaf(l))
		}
		for _, b := range n.below {
			sum(b)
			n.sums.add(b.sums)
		}
	}
	sum(root)

	var out []line
	// opens is the key of the task that each daemon's line opens.
	opens := map[string]string{}
	// live is the line of the live task that each daemon's line holds.
	live := map[string]line{}
	var walkTasks func(tasks []*leaf, depth int)
	walkTasks = func(tasks []*leaf, depth int) {
		// The tasks that spent the most tokens come first, the whole input
		// and the output, and then the ids in order.
		sort.SliceStable(tasks, func(i, j int) bool {
			if a, b := tasks[i].sums.tokens(), tasks[j].sums.tokens(); a != b {
				return a > b
			}
			return tasks[i].id < tasks[j].id
		})
		for _, l := range tasks {
			if l.daemon {
				d := line{kind: daemonLine, depth: depth, name: l.id, label: l.label, state: l.state, stateText: l.of.cell(s.at), sandboxed: l.sandboxed, detail: l.of.detail(s.at) + usesText(l, l), cron: l.of.Cron != "", network: l.netMark(), devices: strings.Join(l.devices, ","), image: l.image, failed: l.failed, path: l.path, key: "daemon " + l.id, sums: l.sums, use: useLeaf(l)}
				below := l.below
				if run := liveTask(l); merge && run != nil {
					// The live task shares the daemon's line: its use
					// stands there, and the tasks that it ran stand below
					// the line with the tasks of the daemon that ended.
					d.task, d.sums, d.use = run.id, run.sums, useLeaf(run)
					d.sums.add(l.sums)
					// The line says what the task of it has.
					d.network, d.detail = run.netMark(), l.of.detail(s.at)+usesText(l, run)+", task "+run.id
					below = nil
					for _, b := range l.below {
						if b != run {
							below = append(below, b)
						}
					}
					below = append(below, run.below...)
					live["daemon "+l.id] = line{kind: taskLine, name: run.id, label: run.label, state: run.state, stateText: stateCell(run.state), path: run.path, trace: run.trace, key: "task " + run.id, sums: run.sums, use: useLeaf(run)}
				} else if t := opened(l, taskOf); t != "" {
					opens["daemon "+l.id] = "task " + t
				}
				out = append(out, d)
				walkTasks(below, depth+1)
				continue
			}
			out = append(out, line{kind: taskLine, depth: depth, name: l.id, label: l.label, state: l.state, stateText: stateCell(l.state), detail: l.state + usesText(l, l), network: l.netMark(), devices: strings.Join(l.devices, ","), image: l.image, sandboxed: l.sandboxed, path: l.path, trace: l.trace, key: "task " + l.id, sums: l.sums, use: useLeaf(l)})
			walkTasks(l.below, depth+1)
		}
	}
	var walk func(n *node, depth int)
	walk = func(n *node, depth int) {
		for _, b := range n.below {
			network := ""
			if len(b.networks) > 0 {
				network = heldNetwork
			}
			if b.tethered {
				network += heldTether
			}
			out = append(out, line{kind: realmLine, depth: depth, name: b.name, id: b.id, network: network, devices: firstWord(b.devices), sandboxed: b.sandboxed, detail: heldText(b), path: b.path, key: b.key, sums: b.sums, use: b.use})
			walk(b, depth+1)
		}
		walkTasks(n.tasks, depth)
	}
	walk(root, 0)
	total := root.sums
	// The total of use sums the lines at the top: a realm's line already
	// counts what is below it.
	var totalUse use
	for _, l := range out {
		if l.depth == 0 {
			totalUse.add(l.use)
		}
	}
	scope := func(l *line) {
		l.counted, l.noPath = true, noPathKnown
		if s.self != "" {
			l.path, l.counted, l.noPath = "", false, noPathInTask
		}
	}
	for i := range out {
		scope(&out[i])
	}
	byKey := map[string]int{}
	for i, l := range out {
		byKey[l.key] = i
	}
	for i := range out {
		if t, ok := live[out[i].key]; ok {
			scope(&t)
			out[i].opens = &t
		} else if j, ok := byKey[opens[out[i].key]]; ok {
			t := out[j]
			out[i].opens = &t
		}
	}
	if s.self != "" {
		out = append([]line{{kind: taskLine, name: s.self, label: "this task", sandboxed: s.sandboxed, path: "/", key: "self", sums: self.sums, counted: true}}, out...)
		total = self.sums
	}
	if removed.calls != 0 {
		out = append(out, line{kind: removedLine, name: "removed", key: "removed", sums: removed, counted: true, noPath: noPathKnown})
		total.add(removed)
	}
	totalLine := line{kind: totalLine, name: "/", path: "/", key: "total", sums: total, use: totalUse, counted: true}
	if s.self != "" {
		// The task's "/" is the task's own line.
		totalLine.path, totalLine.noPath = "", noPathInTask
	}
	return append(out, totalLine)
}

// netMark is the mark of the column NET for a task or a daemon: heldNetwork
// when it has the word of a network, or else heldTether when it has tethers, or
// empty.
func (l *leaf) netMark() string {
	switch {
	case l.network != "":
		return heldNetwork
	case l.tethered:
		return heldTether
	}
	return ""
}

// usesText is the part of the detail of a task or a daemon that names its
// devices, and the network or the tethers of net, which is the task that runs
// for a daemon that has one.
func usesText(l, net *leaf) string {
	text := ""
	switch {
	case net.network != "":
		text = ", network " + net.network
	case net.tethered:
		text = ", tethers"
	}
	if len(l.devices) > 0 {
		text += ", devices " + strings.Join(l.devices, ", ")
	}
	return text
}

// firstWord is the text of the column DEV for the words of a realm's devices:
// the first, and "+N" for the N others. A long word is cut, so that the count
// stays. It is empty for no word.
func firstWord(words []string) string {
	if len(words) == 0 {
		return ""
	}
	more := ""
	if n := len(words) - 1; n > 0 {
		more = "+" + strconv.Itoa(n)
	}
	return bound(words[0], maxDevices-len(more)) + more
}

// heldText is the detail of a realm: the words of its networks, "tethers" when
// it holds one, and the words of its devices. It is empty for a realm with none.
func heldText(n *node) string {
	var parts []string
	if len(n.networks) > 0 {
		parts = append(parts, "networks "+strings.Join(n.networks, ", "))
	}
	if n.tethered {
		parts = append(parts, "tethers")
	}
	if len(n.devices) > 0 {
		parts = append(parts, "devices "+strings.Join(n.devices, ", "))
	}
	return strings.Join(parts, "; ")
}

// liveTask returns the task of the daemon d that the daemon names as live, or
// nil when the daemon names none or the list does not hold it.
func liveTask(d *leaf) *leaf {
	for _, b := range d.below {
		if (d.of.State == "running" || d.of.State == "starting") && b.id == d.of.Task {
			return b
		}
	}
	return nil
}

// opened returns the id of the task that the keys of the daemon d's line
// open: the task that the daemon names as live, or else the task of the daemon
// that started last, or empty when the list holds none.
func opened(d *leaf, taskOf map[string]task) string {
	best := ""
	for _, b := range d.below {
		if b.id == d.of.Task {
			return b.id
		}
		if t, u := taskOf[b.id], taskOf[best]; best == "" || t.StartedAt.After(u.StartedAt) || t.StartedAt.Equal(u.StartedAt) && b.id > best {
			best = b.id
		}
	}
	return best
}

// realmAbove returns the realm with the longest path that is a prefix of
// path at a "/", or the whole of it, or nil when there is none.
func realmAbove(byPath map[string]*node, path string) *node {
	for p := path; p != ""; {
		if n, ok := byPath[p]; ok {
			return n
		}
		i := strings.LastIndex(p, "/")
		if i < 0 {
			break
		}
		p = p[:i]
	}
	return nil
}

// useOf is the use of a line from the figures that the list gives and the
// rate of its time in cores, by id.
func useOf(mem, usec *uint64, cpu map[string]float64, id string) use {
	var u use
	if mem != nil {
		u.mem, u.hasMem = *mem, true
	}
	if usec != nil {
		u.usec, u.hasUsec = *usec, true
	}
	if c, ok := cpu[id]; ok {
		u.cpu, u.hasCPU = c, true
	}
	return u
}

// count writes a count of calls or of tokens: exact up to four digits, and
// then with three or four figures and k, M or B, for a billion.
func count(n int64) string {
	if n < 10000 {
		return strconv.FormatInt(n, 10)
	}
	f, unit := float64(n), ""
	for _, u := range []string{"k", "M", "B"} {
		f, unit = f/1000, u
		if f < 999.95 {
			break
		}
	}
	if f < 9.995 {
		return fmt.Sprintf("%.2f%s", f, unit)
	}
	return fmt.Sprintf("%.1f%s", f, unit)
}

// bytesOf writes a count of bytes in the greatest binary unit below it.
func bytesOf(n uint64) string {
	f, unit := float64(n), "B"
	for _, u := range []string{"KiB", "MiB", "GiB", "TiB"} {
		if f < 1024 {
			break
		}
		f, unit = f/1024, u
	}
	if unit == "B" {
		return fmt.Sprintf("%d B", n)
	}
	return fmt.Sprintf("%.1f %s", f, unit)
}
