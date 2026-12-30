package linker

import (
	"maps"
	"slices"
	"strings"
)

// The model of names, for the property test of propnames_test.go. It keeps
// what the makers and the daemons gave, as the contract states it ("A realm's
// services", "A change of a realm", "A daemon", "A call into a served name"),
// and derives what a realm holds and where a call goes at each question. It
// reads nothing of the Linker's functions. It is no part of the program.

// nmHost is what the host holds, for the test: the services of the fixture and
// the system's service that a realm needs to bind inward.
var nmHost = []string{serviceA, "test.B", RealmService}

type nmDaemon struct {
	name, id string
	// realm is the path of the daemon's realm.
	realm   string
	serve   []string
	stopped bool
	// starting says that the Runner is making the daemon: the realm refuses
	// a second holder of its names, and holds none of them yet.
	starting bool
	// starts is the number of tasks that the Runner got from the daemon.
	starts int
	// bound holds the sockets that the test bound since the last start.
	bound map[string]bool
}

type nmRealm struct {
	path, id string
	services map[string]string // the maker's names, each with its source's name
	own      map[string]string // the inward names, each REALM/.../NAME or ""
	daemons  []*nmDaemon
	// task is the id of a task that the test runs in the realm, or "".
	task string
	// leaving is the number of daemons of the realm whose removal has begun
	// and whose task has not ended.
	leaving int
}

type nm struct{ realms map[string]*nmRealm }

func newNM() *nm { return &nm{realms: map[string]*nmRealm{}} }

func nmParent(path string) string {
	if i := strings.LastIndex(path, "/"); i >= 0 {
		return path[:i]
	}
	return ""
}

func nmPart(path string) string { return path[strings.LastIndex(path, "/")+1:] }

func (m *nm) up(r *nmRealm) *nmRealm { return m.realms[nmParent(r.path)] }

// below returns the realms directly below r.
func (m *nm) below(r *nmRealm) []*nmRealm {
	var out []*nmRealm
	for _, c := range m.realms {
		if nmParent(c.path) == r.path {
			out = append(out, c)
		}
	}
	return out
}

// subtree returns r and every realm below it.
func (m *nm) subtree(r *nmRealm) []*nmRealm {
	var out []*nmRealm
	for _, c := range m.realms {
		if c == r || strings.HasPrefix(c.path, r.path+"/") {
			out = append(out, c)
		}
	}
	return out
}

// servedBy returns the daemon of r that serves name, or nil. A daemon that is
// starting counts only when starting is set.
func (r *nmRealm) servedBy(name string, starting bool) *nmDaemon {
	for _, d := range r.daemons {
		if slices.Contains(d.serve, name) && (starting || !d.starting) {
			return d
		}
	}
	return nil
}

func (r *nmRealm) served(starting bool) []string {
	var out []string
	for _, d := range r.daemons {
		if starting || !d.starting {
			out = append(out, d.serve...)
		}
	}
	return out
}

// nmHeldWith returns the names that a realm with these records holds.
func nmHeldWith(services, own map[string]string, served []string) []string {
	set := map[string]bool{}
	for n := range services {
		set[n] = true
	}
	for n := range own {
		set[n] = true
	}
	for _, n := range served {
		set[n] = true
	}
	return slices.Sorted(maps.Keys(set))
}

// held returns the names that the tasks of r call, sorted.
func (r *nmRealm) held() []string { return nmHeldWith(r.services, r.own, r.served(false)) }

// sources returns the names that the source of the realm at path holds.
func (m *nm) sources(parent string) []string {
	if p := m.realms[parent]; p != nil {
		return p.held()
	}
	return nmHost
}

// heldBelow reports whether a realm directly below r takes the name from r.
func (m *nm) heldBelow(r *nmRealm, name string) bool {
	for _, c := range m.below(r) {
		if slices.Contains(slices.Collect(maps.Values(c.services)), name) {
			return true
		}
	}
	return false
}

// end returns the last realm of the path target, read in r, and the name that
// it ends at. The realm is nil when a realm of the path is not there.
func (m *nm) end(r *nmRealm, target string) (*nmRealm, string) {
	parts := strings.Split(target, "/")
	for _, part := range parts[:len(parts)-1] {
		var next *nmRealm
		for _, c := range m.below(r) {
			if nmPart(c.path) == part {
				next = c
			}
		}
		if r = next; r == nil {
			break
		}
	}
	return r, parts[len(parts)-1]
}

// kept returns the inward names that an exact Bind of r keeps.
func (m *nm) kept(r *nmRealm) map[string]string {
	out := map[string]string{}
	for name, target := range r.own {
		keep := m.heldBelow(r, name)
		if target == "" {
			keep = keep || r.servedBy(name, true) != nil
		} else {
			c, name2 := m.end(r, target)
			keep = keep || c != nil && c.servedBy(name2, true) != nil
		}
		if keep {
			out[name] = target
		}
	}
	return out
}

// nmEnd is where a call of a name goes.
type nmEnd struct {
	// class is none for a name that the realm does not hold, host for a
	// service of the system, unavailable for a server that is not there, and
	// server for a daemon that serves the name.
	class  string
	daemon *nmDaemon
	name   string
}

// resolve follows a name of r to its end.
func (m *nm) resolve(r *nmRealm, name string) nmEnd {
	if src, ok := r.services[name]; ok {
		if up := m.up(r); up != nil {
			return m.resolve(up, src)
		}
		return nmEnd{class: "host"}
	}
	if target, ok := r.own[name]; ok && target != "" {
		c, name2 := m.end(r, target)
		if c == nil {
			return nmEnd{class: "unavailable"}
		}
		return nmServer(c.servedBy(name2, false), name2)
	}
	if _, ok := r.own[name]; ok || r.servedBy(name, false) != nil {
		return nmServer(r.servedBy(name, false), name)
	}
	return nmEnd{class: "none"}
}

// callerPath is the path that a server in the realm at daemon receives for the
// task of r: the ids of the realms on the path of r that neither hold the
// daemon nor are its own realm, from the top one down, and the id of the task.
func (m *nm) callerPath(r *nmRealm, daemon string) string {
	out := "/" + r.task
	for ; r != nil && !strings.HasPrefix(daemon+"/", r.path+"/"); r = m.up(r) {
		out = "/" + r.id + out
	}
	return out
}

func nmServer(d *nmDaemon, name string) nmEnd {
	if d == nil || d.stopped {
		return nmEnd{class: "unavailable"}
	}
	return nmEnd{class: "server", daemon: d, name: name}
}

// hasTask reports whether a task of the test runs in r or below it.
func (m *nm) hasTask(r *nmRealm) bool {
	for _, c := range m.subtree(r) {
		if c.task != "" || c.leaving > 0 {
			return true
		}
	}
	return false
}

// running reports whether a task of a daemon in r or below it runs: of each
// daemon that is made and not stopped, as a step settles before its call.
func (m *nm) running(r *nmRealm) bool {
	for _, c := range m.subtree(r) {
		for _, d := range c.daemons {
			if !d.stopped && !d.starting {
				return true
			}
		}
	}
	return false
}

func nmSubset(a, b map[string]string) bool {
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

// planBind returns the code of a maker's Bind of r, and the change.
func (m *nm) planBind(r *nmRealm, bind map[string]string, exact bool) (string, func()) {
	if len(bind) == 0 && !exact {
		return "invalid_argument", nil
	}
	if r == nil {
		return "not_found", nil
	}
	src := m.sources(nmParent(r.path))
	up := map[string]string{}
	bind = maps.Clone(bind)
	for name, s := range bind {
		if strings.Contains(s, "/") {
			up[name] = s
			delete(bind, name)
		} else if !slices.Contains(src, s) {
			return "not_found", nil
		}
	}
	for name := range bind {
		if _, own := r.own[name]; own || r.servedBy(name, true) != nil {
			return "already_exists", nil
		}
	}
	services, own := maps.Clone(r.services), r.own
	if exact {
		services, own = maps.Clone(bind), m.kept(r)
	} else {
		maps.Copy(services, bind)
	}
	own = maps.Clone(own)
	if own == nil {
		own = map[string]string{}
	}
	// The first target, by name, that is no source answers.
	refused := ""
	for _, name := range slices.Sorted(maps.Keys(up)) {
		target := up[name]
		old := own[name]
		if exact && old != "" {
			delete(own, name)
		}
		_, inward := own[name]
		if _, bound := services[name]; bound || inward || r.servedBy(name, true) != nil {
			return "already_exists", nil
		}
		if refused == "" && r.own[name] != target && !m.takes(r, target) {
			refused = m.refusal(r, target)
		}
		own[name] = target
	}
	if refused != "" {
		return refused, nil
	}
	if !nmSubset(r.services, services) || !nmSubset(r.own, own) {
		if m.running(r) || m.hasTask(r) {
			return "invalid_argument", nil
		}
		after := nmHeldWith(services, own, r.served(false))
		for _, c := range m.below(r) {
			for _, s := range c.services {
				if !slices.Contains(after, s) {
					return "invalid_argument", nil
				}
			}
		}
	}
	return "ok", func() { r.services, r.own = services, own }
}

// takes reports whether target is a path to a name that its last realm, below
// r, serves.
func (m *nm) takes(r *nmRealm, target string) bool {
	c, name := m.end(r, target)
	return c != nil && c.servedBy(name, false) != nil
}

// refusal returns the code of a target that is no source: invalid_argument
// when its way lands on a bind of a realm, where no server and no realm of the
// name is, and else not_found.
func (m *nm) refusal(r *nmRealm, target string) string {
	parts := strings.Split(target, "/")
	for i, part := range parts {
		var next *nmRealm
		for _, c := range m.below(r) {
			if nmPart(c.path) == part {
				next = c
			}
		}
		switch {
		case next != nil && i < len(parts)-1:
		case r.servedBy(part, true) != nil:
			return "not_found"
		case next == nil:
			// A realm holds a service of the system under its path, so a part
			// that is the name of today lands on no bind.
			if _, bound := r.services[part]; bound && keyShown(part) == part || r.own[part] != "" {
				return "invalid_argument"
			}
			return "not_found"
		}
		r = next
	}
	return "not_found"
}

// planOwn returns the code of an inward Bind NAME=TARGET of a task of r.
func (m *nm) planOwn(r *nmRealm, name, target string) (string, func()) {
	if _, ok := r.services[RealmService]; !ok {
		return "not_found", nil
	}
	if _, bound := r.services[name]; bound {
		return "already_exists", nil
	}
	if _, inward := r.own[name]; inward || r.servedBy(name, true) != nil {
		return "already_exists", nil
	}
	if !m.takes(r, target) {
		return m.refusal(r, target), nil
	}
	return "ok", func() {
		own := maps.Clone(r.own)
		if own == nil {
			own = map[string]string{}
		}
		own[name] = target
		r.own = own
	}
}

// planNew returns the code of New of the realm at path.
func (m *nm) planNew(path string, bind map[string]string) (string, func(id string)) {
	if p := nmParent(path); p != "" && m.realms[p] == nil {
		return "not_found", nil
	}
	src := m.sources(nmParent(path))
	for _, s := range bind {
		if !slices.Contains(src, s) {
			return "not_found", nil
		}
	}
	if m.realms[path] != nil {
		return "already_exists", nil
	}
	return "ok", func(id string) {
		m.realms[path] = &nmRealm{path: path, id: id, services: maps.Clone(bind), own: map[string]string{}}
	}
}

// planDaemon returns the code of NewDaemon in r.
func (m *nm) planDaemon(r *nmRealm, name string, serve []string) string {
	for i, n := range serve {
		if slices.Contains(serve[:i], n) {
			return "invalid_argument"
		}
	}
	if r == nil {
		return "not_found"
	}
	for _, d := range r.daemons {
		if d.name == name {
			return "already_exists"
		}
	}
	for _, n := range serve {
		_, bound := r.services[n]
		if target, own := r.own[n]; bound || own && target != "" || r.servedBy(n, true) != nil {
			return "already_exists"
		}
	}
	return "ok"
}

// removeDaemon takes d out of r. A name that a realm below holds stays as an
// inward name with the empty target; an empty target that nothing holds goes.
func (m *nm) removeDaemon(r *nmRealm, d *nmDaemon) {
	own := maps.Clone(r.own)
	for _, n := range d.serve {
		held := m.heldBelow(r, n)
		if _, ok := own[n]; !ok && held {
			if own == nil {
				own = map[string]string{}
			}
			own[n] = ""
		} else if ok && own[n] == "" && !held {
			delete(own, n)
		}
	}
	r.own = own
	r.daemons = slices.DeleteFunc(r.daemons, func(x *nmDaemon) bool { return x == d })
}

func (m *nm) removeRealm(r *nmRealm) {
	for _, c := range m.subtree(r) {
		delete(m.realms, c.path)
	}
}
