package linker

import (
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
)

// The model of the realm tree, for the property test of tree_test.go. It
// keeps the records that the makers of the realms gave, as written, and
// nothing that derives from them: what a realm holds is a walk from the
// host down the records, in held. A Bind that would leave a realm below with
// a name, an image or a volume that leads nowhere is refused because the walk
// of the new records fails, not because a rule of the Linker is copied.
// The model reads the contract (docs/reference/realms.md, docs/reference/volumes.md,
// docs/reference/tasks.md) and the descriptions of the services. It is no part
// of the program.

// The caller of every call of the tree test is the host.

const (
	treeMaxDepth    = 16        // the greatest depth of a realm's task
	treeDefaultMem  = 2 << 30   // the memory limit of a realm directly below the host that names none
	treeDefaultProc = 512       // the limit of processes of such a realm
	treeMaxMem      = 1 << 50   // 1 PiB
	treeMaxCPU      = 1_000_000 // 1000 cores
	treeMinProc     = 64
	treeMinCPU      = 10
)

// codeSkip is the code of a step that the model does not give to the Linker.
const codeSkip = "skip"

var treeHostHolds = []string{RealmService, TaskService, VolumeService, FactsService, serviceA}

// pvolSpec is a volume of a record as its maker wrote it: SOURCE:NAME[:MODE],
// with the mode filled in.
type pvolSpec struct{ source, name, mode string }

// prec is the record of a realm: what its maker gave.
type prec struct {
	services map[string]string // each name with the name of its source that it leads to
	images   map[string]string // each word with the word of the realm above, or of the root
	volumes  []pvolSpec
	env      map[string]string
	workdir  string
	mem      uint64
	procs    uint64
	cpu      uint64
}

type ptask struct {
	realm  *prealm
	daemon *pdaemon // the daemon that started it, or nil
	id     string   // the Linker's id
	state  string   // running, exited or stopped
}

// A daemon shows the image that its word leads to in its realm now, which is
// the image that a start runs, or nothing when the realm no longer holds the
// word: see shownImage.
type pdaemon struct {
	name, word string
	env        map[string]string
	workdir    string
	stopped    bool
	starts     int
	tasks      []*ptask
}

type prealm struct {
	key     string
	handle  int
	rec     prec
	owned   []string // sorted
	daemons []*pdaemon
	tasks   []*ptask // the tasks that were spawned in it
	id      string   // the Linker's id
}

type pmodel struct {
	realms map[string]*prealm // the live realms by path
	made   int
	tasks  []*ptask // each spawned task, in order
	limits int      // the Limit calls that the Linker owes the Runner
}

func newPModel() *pmodel { return &pmodel{realms: map[string]*prealm{}} }

func depthOf(key string) int { return strings.Count(key, "/") + 1 }

func (m *pmodel) up(r *prealm) *prealm {
	i := strings.LastIndex(r.key, "/")
	if i < 0 {
		return nil
	}
	return m.realms[r.key[:i]]
}

// sorted returns the live realms, parents first, by path.
func (m *pmodel) sorted() []*prealm {
	return slices.SortedFunc(maps.Values(m.realms), func(a, b *prealm) int { return strings.Compare(a.key, b.key) })
}

// subtree returns r and the live realms below it.
func (m *pmodel) subtree(r *prealm) []*prealm {
	var out []*prealm
	for _, x := range m.sorted() {
		if x == r || strings.HasPrefix(x.key, r.key+"/") {
			out = append(out, x)
		}
	}
	return out
}

// pvol is a volume that a realm holds, resolved: the realm that owns the
// volume ("" for the host), the volume's name there, the part and the mode.
type pvol struct{ owner, name, part, mode string }

type pheld struct {
	services map[string]string // each name with the host's name that it leads to
	images   map[string]string // each word with its full name
	volumes  map[string]pvol   // by the realm's name for the volume
}

func (m *pmodel) heldOf(r *prealm) (pheld, string) {
	p := m.up(r)
	if p == nil {
		return resolveHeld(nil, nil, r.rec)
	}
	ph, code := m.heldOf(p)
	if code != "" {
		return pheld{}, code
	}
	return resolveHeld(p, &ph, r.rec)
}

// resolveHeld gives what a realm with the record rec holds when its source is the
// realm p, which holds ph, or the host for a nil p. The order of the refusals
// is the Linker's: names, volumes and images.
func resolveHeld(p *prealm, ph *pheld, rec prec) (pheld, string) {
	out := pheld{services: map[string]string{}, images: map[string]string{}, volumes: map[string]pvol{}}
	for name, to := range rec.services {
		if p == nil {
			out.services[name] = to
		} else if lead, ok := ph.services[to]; ok {
			out.services[name] = lead
		} else {
			return pheld{}, codeNotFound
		}
	}
	for i, v := range rec.volumes {
		if !isWord(v.name) || slices.ContainsFunc(rec.volumes[:i], func(o pvolSpec) bool { return o.name == v.name }) {
			return pheld{}, codeInvalid
		}
		source, part, hasPart := strings.Cut(v.source, "/")
		if hasPart && !validPartPath(part) {
			return pheld{}, codeInvalid
		}
		got := pvol{name: source, part: part, mode: v.mode}
		if p != nil {
			if above, ok := ph.volumes[source]; ok {
				got = pvol{owner: above.owner, name: above.name, part: part, mode: min(above.mode, v.mode)}
				if part == "" {
					got.part = above.part
				} else if above.part != "" {
					got.part = above.part + "/" + part
				}
			} else if slices.Contains(p.owned, source) {
				got.owner = p.key
			} else {
				return pheld{}, codeNotFound
			}
		}
		out.volumes[v.name] = got
	}
	above := modelRoot
	if p != nil {
		above = ph.images
	}
	for w, from := range rec.images {
		if !isWord(w) || !isWord(from) {
			return pheld{}, codeInvalid
		}
		full, ok := above[from]
		if !ok {
			return pheld{}, codeNotFound
		}
		out.images[w] = full
	}
	return out, ""
}

// validPartPath reports whether s is a path below a volume: elements of
// letters, digits, ".", "_" or "-", joined by "/", none of them "." or "..".
func validPartPath(s string) bool {
	for _, e := range strings.Split(s, "/") {
		if e == "" || e == "." || e == ".." || !allOf(e, func(b byte) bool {
			return isAlnum(b) || b >= 'A' && b <= 'Z' || b == '.' || b == '_' || b == '-'
		}) {
			return false
		}
	}
	return true
}

func checkEnvM(env map[string]string) string {
	for k := range env {
		if k == "" || k[0] >= '0' && k[0] <= '9' || !allOf(k, func(b byte) bool { return isAlnum(b) || b >= 'A' && b <= 'Z' || b == '_' }) {
			return codeInvalid
		}
	}
	return ""
}

func checkWorkdirM(w string) string {
	if w == "" {
		return ""
	}
	if !strings.HasPrefix(w, "/") || path.Clean(w) != w {
		return codeInvalid
	}
	for _, p := range []string{"/tmp", "/var/tmp", "/run", "/dev"} {
		if strings.HasPrefix(w, p+"/") {
			return codeInvalid
		}
	}
	return ""
}

// checkNamesM is the check of the names of a call alone: a name of the system
// is bound under its own name, and no other name starts with sealab.
func checkNamesM(b map[string]string) string {
	for _, name := range slices.Sorted(maps.Keys(b)) {
		to := b[name]
		if reservedName(name) || reservedName(to) {
			if name != to || name != RealmService && name != TaskService && name != VolumeService && name != FactsService {
				return codeInvalid
			}
		}
	}
	return ""
}

func spawnsM(b map[string]string) bool {
	_, r := b[RealmService]
	_, t := b[TaskService]
	return r || t
}

func checkDepthM(depth int, spawns, daemon bool) string {
	tasks := depth + 1
	if daemon {
		tasks = depth + 2
	}
	if tasks > treeMaxDepth || tasks == treeMaxDepth && spawns {
		return codeInvalid
	}
	return ""
}

func checkVolumeServiceM(b map[string]string) string {
	_, v := b[VolumeService]
	_, r := b[RealmService]
	if v && !r {
		return codeInvalid
	}
	return ""
}

// parseVolumesM reads SOURCE:NAME[:MODE].
func parseVolumesM(in []string) ([]pvolSpec, string) {
	var out []pvolSpec
	for _, s := range in {
		f := strings.Split(s, ":")
		if len(f) == 2 {
			f = append(f, "rw")
		}
		if len(f) != 3 || f[0] == "" || f[2] != "ro" && f[2] != "rw" {
			return nil, codeInvalid
		}
		out = append(out, pvolSpec{f[0], f[1], f[2]})
	}
	return out, ""
}

// checkSourcesM refuses a source that the host does not offer, for a realm
// directly below the host.
func checkSourcesM(top bool, vs []pvolSpec) string {
	for _, v := range vs {
		if source, _, _ := strings.Cut(v.source, "/"); top && source != "v0" && source != "v1" {
			return codeNotFound
		}
	}
	return ""
}

// checkLimitsM refuses limits, in the order of the Linker: processes, the
// greatest memory and CPU of the call, and the least CPU.
func checkLimitsM(procs, memIn, cpuIn, cpu uint64) string {
	switch {
	case procs != 0 && procs < treeMinProc:
		return codeInvalid
	case memIn > treeMaxMem || cpuIn > treeMaxCPU:
		return codeInvalid
	case cpu != 0 && cpu < treeMinCPU:
		return codeInvalid
	}
	return ""
}

// pargs is the body of a New or a Bind, as the call reads it.
type pargs struct {
	bind, images, env map[string]string
	volumes           []string
	workdir           string
	mem, procs, cpu   uint64
	exact             bool
}

func (o pop) args(top bool) pargs {
	return pargs{bind: o.Bind, images: o.Images, env: o.Env, volumes: o.Volumes, workdir: o.Workdir, mem: o.Mem, procs: o.Procs, cpu: o.CPU, exact: o.Exact}
}

// sourceHolds reports whether the realm p, or the host for nil, holds the name.
func (m *pmodel) sourceHolds(p *prealm, name string) bool {
	if p == nil {
		return slices.Contains(treeHostHolds, name)
	}
	_, ok := p.rec.services[name]
	return ok
}

// newRealm is sealab.realm/New of the host.
func (m *pmodel) newRealm(key string, a pargs) (*prealm, string) {
	var p *prealm
	if i := strings.LastIndex(key, "/"); i >= 0 {
		if p = m.realms[key[:i]]; p == nil {
			return nil, codeNotFound
		}
	}
	if c := checkEnvM(a.env); c != "" {
		return nil, c
	}
	if c := checkWorkdirM(a.workdir); c != "" {
		return nil, c
	}
	for _, to := range a.bind {
		if !m.sourceHolds(p, to) {
			return nil, codeNotFound
		}
	}
	for _, c := range []string{checkNamesM(a.bind), checkDepthM(depthOf(key), spawnsM(a.bind), false), checkVolumeServiceM(a.bind)} {
		if c != "" {
			return nil, c
		}
	}
	vols, c := parseVolumesM(a.volumes)
	if c == "" {
		c = checkSourcesM(p == nil, vols)
	}
	if c != "" {
		return nil, c
	}
	mem, procs := a.mem, a.procs
	if p == nil {
		if mem == 0 {
			mem = treeDefaultMem
		}
		if procs == 0 {
			procs = treeDefaultProc
		}
	}
	if c := checkLimitsM(procs, a.mem, a.cpu, a.cpu); c != "" {
		return nil, c
	}
	rec := prec{services: maps.Clone(a.bind), images: maps.Clone(a.images), volumes: vols, env: maps.Clone(a.env), workdir: a.workdir, mem: mem, procs: procs, cpu: a.cpu}
	var ph *pheld
	if p != nil {
		h, c := m.heldOf(p)
		if c != "" {
			return nil, c
		}
		ph = &h
	}
	if _, c := resolveHeld(p, ph, rec); c != "" {
		return nil, c
	}
	if m.realms[key] != nil {
		return nil, codeExists
	}
	r := &prealm{key: key, handle: m.made, rec: rec}
	m.made++
	m.realms[key] = r
	return r, ""
}

// bind is sealab.realm/Bind of the host.
func (m *pmodel) bind(key string, a pargs) (*prealm, string) {
	if len(a.bind) == 0 && len(a.images) == 0 && len(a.volumes) == 0 && len(a.env) == 0 && a.workdir == "" && a.mem == 0 && a.procs == 0 && a.cpu == 0 && !a.exact {
		return nil, codeInvalid
	}
	x := m.realms[key]
	if x == nil {
		return nil, codeNotFound
	}
	p := m.up(x)
	if c := checkEnvM(a.env); c != "" {
		return nil, c
	}
	if c := checkWorkdirM(a.workdir); c != "" {
		return nil, c
	}
	for _, to := range a.bind {
		if !m.sourceHolds(p, to) {
			return nil, codeNotFound
		}
	}
	if c := checkNamesM(a.bind); c != "" {
		return nil, c
	}
	vols, c := parseVolumesM(a.volumes)
	if c == "" {
		c = checkSourcesM(p == nil, vols)
	}
	if c != "" {
		return nil, c
	}
	old := x.rec
	rec := old
	if a.exact {
		rec = prec{services: maps.Clone(a.bind), images: maps.Clone(a.images), volumes: vols, env: maps.Clone(a.env), workdir: a.workdir, mem: a.mem, procs: a.procs, cpu: a.cpu}
		if p == nil {
			if rec.mem == 0 {
				rec.mem = treeDefaultMem
			}
			if rec.procs == 0 {
				rec.procs = treeDefaultProc
			}
		}
	} else {
		rec.services = mergeMaps(old.services, a.bind)
		rec.images = mergeMaps(old.images, a.images)
		rec.volumes = slices.Clone(old.volumes)
		for _, v := range vols {
			if i := slices.IndexFunc(rec.volumes, func(o pvolSpec) bool { return o.name == v.name }); i >= 0 {
				rec.volumes[i] = v
			} else {
				rec.volumes = append(rec.volumes, v)
			}
		}
		rec.env = mergeMaps(old.env, a.env)
		if a.workdir != "" {
			rec.workdir = a.workdir
		}
		if a.mem > 0 {
			rec.mem = a.mem
		}
		if a.procs > 0 {
			rec.procs = a.procs
		}
		if a.cpu > 0 {
			rec.cpu = a.cpu
		}
	}
	for _, c := range []string{checkEnvM(rec.env), checkWorkdirM(rec.workdir), checkNamesM(rec.services)} {
		if c != "" {
			return nil, c
		}
	}
	if len(x.daemons) > 0 {
		if c := checkDepthM(depthOf(key), spawnsM(rec.services), true); c != "" {
			return nil, c
		}
	} else if c := checkDepthM(depthOf(key), spawnsM(rec.services), false); c != "" {
		return nil, c
	}
	if c := checkVolumeServiceM(rec.services); c != "" {
		return nil, c
	}
	if c := checkLimitsM(rec.procs, a.mem, a.cpu, rec.cpu); c != "" {
		return nil, c
	}
	for _, v := range rec.volumes {
		if slices.Contains(x.owned, v.name) {
			return nil, codeExists
		}
	}
	var ph *pheld
	if p != nil {
		h, c := m.heldOf(p)
		if c != "" {
			return nil, c
		}
		ph = &h
	}
	next, c := resolveHeld(p, ph, rec)
	if c != "" {
		return nil, c
	}
	was, _ := m.heldOf(x)
	if !addsOnlyM(old, rec) || !subMap(was.images, next.images) {
		set := m.subtree(x)
		for _, d := range set {
			for _, dm := range d.daemons {
				if !dm.stopped {
					return nil, codeInvalid
				}
			}
			for _, t := range m.tasks {
				if t.realm == d && t.state == stateRunning {
					return nil, codeInvalid
				}
			}
		}
		x.rec = rec
		for _, d := range set[1:] {
			if _, c := m.heldOf(d); c != "" {
				x.rec = old
				return nil, codeInvalid
			}
		}
		x.rec = old
	}
	if rec.mem != old.mem || rec.procs != old.procs || rec.cpu != old.cpu {
		m.limits++
	}
	x.rec = rec
	return x, ""
}

func mergeMaps(a, b map[string]string) map[string]string {
	out := maps.Clone(a)
	if out == nil && len(b) > 0 {
		out = map[string]string{}
	}
	maps.Copy(out, b)
	return out
}

// subMap reports whether b holds each entry of a.
func subMap(a, b map[string]string) bool {
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

// addsOnlyM reports whether next differs from old only by names that old lacks
// and by its images, which the caller compares by what they lead to.
func addsOnlyM(old, next prec) bool {
	return subMap(old.services, next.services) &&
		len(old.volumes) == len(next.volumes) && !slices.ContainsFunc(old.volumes, func(v pvolSpec) bool { return !slices.Contains(next.volumes, v) }) &&
		maps.Equal(old.env, next.env) && old.workdir == next.workdir &&
		old.mem == next.mem && old.procs == next.procs && old.cpu == next.cpu
}

// removeRealm is sealab.realm/Remove of the host.
func (m *pmodel) removeRealm(key string) (removal, string) {
	r := m.realms[key]
	if r == nil {
		return removal{}, codeNotFound
	}
	var out removal
	for _, x := range m.subtree(r) {
		out.Realms++
		for _, t := range m.tasksIn(x) {
			if t.state == stateRunning {
				out.Stopped++
			} else {
				out.Removed++
			}
		}
		delete(m.realms, x.key)
	}
	return out, ""
}

// tasksIn lists the tasks that a realm holds: the tasks that were spawned in
// it and the tasks of its daemons.
func (m *pmodel) tasksIn(r *prealm) []*ptask {
	out := slices.Clone(r.tasks)
	for _, d := range r.daemons {
		out = append(out, d.tasks...)
	}
	return out
}

func (m *pmodel) spawn(key, word string) (*ptask, string) {
	if word == "" {
		return nil, codeInvalid
	}
	r := m.realms[key]
	if r == nil {
		return nil, codeNotFound
	}
	h, c := m.heldOf(r)
	if c != "" {
		panic("a realm that the model holds does not resolve: " + c)
	}
	if _, ok := h.images[word]; !ok {
		if !isWord(word) {
			return nil, codeInvalid
		}
		return nil, codeNotFound
	}
	t := &ptask{realm: r, state: stateRunning}
	r.tasks = append(r.tasks, t)
	m.tasks = append(m.tasks, t)
	return t, ""
}

// newVolume is sealab.volume/New of the host, with realm.
func (m *pmodel) newVolume(key, name string) string {
	r := m.realms[key]
	if r == nil {
		return codeNotFound
	}
	if slices.ContainsFunc(r.rec.volumes, func(v pvolSpec) bool { return v.name == name }) || slices.Contains(r.owned, name) {
		return codeExists
	}
	r.owned = append(r.owned, name)
	slices.Sort(r.owned)
	return ""
}

// removeVolume is sealab.volume/Remove of the host, with realm. A volume that
// a realm directly below holds, whole or in part, stays.
func (m *pmodel) removeVolume(key, name string) string {
	r := m.realms[key]
	if r == nil || !slices.Contains(r.owned, name) {
		return codeNotFound
	}
	for _, c := range m.realms {
		if m.up(c) != r {
			continue
		}
		for _, v := range c.rec.volumes {
			if source, _, _ := strings.Cut(v.source, "/"); source == name {
				return codeInvalid
			}
		}
	}
	r.owned = slices.DeleteFunc(r.owned, func(o string) bool { return o == name })
	return ""
}

func (m *pmodel) daemon(key, name string) (*prealm, *pdaemon) {
	r := m.realms[key]
	if r == nil {
		return nil, nil
	}
	for _, d := range r.daemons {
		if d.name == name {
			return r, d
		}
	}
	return r, nil
}

// start adds the task of a run of the daemon d.
func (m *pmodel) start(r *prealm, d *pdaemon) {
	t := &ptask{realm: r, daemon: d, state: stateRunning}
	d.tasks = append(d.tasks, t)
	d.starts++
}

func (m *pmodel) newDaemon(key, name, word string, env map[string]string, workdir string) (*pdaemon, string) {
	if !isWord(name) {
		return nil, codeInvalid
	}
	if word == "" {
		return nil, codeInvalid
	}
	for _, c := range []string{checkEnvM(env), checkWorkdirM(workdir)} {
		if c != "" {
			return nil, c
		}
	}
	r := m.realms[key]
	if r == nil {
		return nil, codeNotFound
	}
	if c := checkDepthM(depthOf(key), spawnsM(r.rec.services), true); c != "" {
		return nil, c
	}
	h, c := m.heldOf(r)
	if c != "" {
		panic("a realm that the model holds does not resolve: " + c)
	}
	_, ok := h.images[word]
	if !ok {
		if !isWord(word) {
			return nil, codeInvalid
		}
		return nil, codeNotFound
	}
	if _, d := m.daemon(key, name); d != nil {
		return nil, codeExists
	}
	d := &pdaemon{name: name, word: word, env: maps.Clone(env), workdir: workdir}
	r.daemons = append(r.daemons, d)
	m.start(r, d)
	return d, ""
}

func (m *pmodel) stopDaemon(key, name string) string {
	_, d := m.daemon(key, name)
	if d == nil {
		return codeNotFound
	}
	d.stopped = true
	for _, t := range d.tasks {
		if t.state == stateRunning {
			t.state = stateStopped
		}
	}
	return ""
}

func (m *pmodel) startDaemon(key, name string) (d *pdaemon, started bool, code string) {
	r, d := m.daemon(key, name)
	if d == nil {
		return nil, false, codeNotFound
	}
	if d.stopped {
		// Each task of a daemon runs the image that its realm leads its word
		// to now. A word that the realm no longer holds starts no task, and the
		// daemon tries again ("tasks.md"). The step does not call the Linker,
		// because the model cannot predict when a later start succeeds.
		if h, _ := m.heldOf(r); h.images[d.word] == "" {
			return d, false, codeSkip
		}
		d.stopped = false
		m.start(r, d)
		return d, true, ""
	}
	return d, false, ""
}

func (m *pmodel) removeDaemon(key, name string) (removal, string) {
	r, d := m.daemon(key, name)
	if d == nil {
		return removal{}, codeNotFound
	}
	var out removal
	for _, t := range d.tasks {
		if t.state == stateRunning {
			out.Stopped++
		} else {
			out.Removed++
		}
	}
	r.daemons = slices.DeleteFunc(r.daemons, func(o *pdaemon) bool { return o == d })
	return out, ""
}

// end ends the nth task that was spawned, with status 0, if it runs.
func (m *pmodel) end(n int) *ptask {
	if n < 1 || n > len(m.tasks) {
		return nil
	}
	t := m.tasks[n-1]
	if t.state != stateRunning || m.realms[t.realm.key] != t.realm {
		return nil
	}
	t.state = stateExited
	return t
}

// The views are what the driver compares.

type pview struct {
	Name     string
	Services []string // "name>to"
	Images   []string // "word>full name"
	Volumes  []string // "name>source mode path"
	Owned    []string
	Env      []string
	Workdir  string
	Limits   [3]uint64
	Daemons  []string
}

func (m *pmodel) daemonView(r *prealm, d *pdaemon) string {
	state := "running"
	if d.stopped {
		state = "stopped"
	}
	return fmt.Sprintf("%s %s %s %s starts=%d env=%v workdir=%q", d.name, d.word, m.shownImage(r, d), state, d.starts, sortedPairs(d.env), d.workdir)
}

func (m *pmodel) view(r *prealm) pview {
	h, _ := m.heldOf(r)
	v := pview{Name: r.key, Services: sortedPairs(h.services), Images: sortedPairs(h.images), Env: sortedPairs(r.rec.env), Workdir: r.rec.workdir,
		Limits: [3]uint64{r.rec.mem, r.rec.procs, r.rec.cpu}, Owned: slices.Clone(r.owned)}
	for _, s := range r.rec.volumes {
		v.Volumes = append(v.Volumes, fmt.Sprintf("%s>%s %s /vol/%s", s.name, s.source, h.volumes[s.name].mode, s.name))
	}
	slices.Sort(v.Volumes)
	for _, d := range r.daemons {
		v.Daemons = append(v.Daemons, m.daemonView(r, d))
	}
	slices.Sort(v.Daemons)
	return v
}

// counts is the number of tasks of r that run, and that ended, with those of
// its daemons.
func (m *pmodel) counts(r *prealm) (running, ended int) {
	for _, t := range m.tasksIn(r) {
		if t.state == stateRunning {
			running++
		} else {
			ended++
		}
	}
	return running, ended
}

// shownImage is the image that d's word leads to in r now, or "" when r no
// longer holds the word.
func (m *pmodel) shownImage(r *prealm, d *pdaemon) string {
	h, c := m.heldOf(r)
	if c != "" {
		panic("a realm that the model holds does not resolve: " + c)
	}
	return h.images[d.word]
}
