package linker

import (
	"slices"
	"strconv"
	"strings"

	"tangled.org/olix0r.net/sealab/internal/paths"
)

// This file gives internal/paths what the Linker holds, as plain data, and
// reads its answers. The rule that says where a path leads is the package's.
//
// A bind of a realm has the key of its left side, the parts joined by "/". A
// bind that the maker of the realm made to a given path TO is /KEY=/TO, and
// one to a local path ./TO of the maker is /KEY=./TO. A name that the realm has
// from its own daemons and tasks is the bind /NAME=./NAME, and an inward bind
// is /KEY=./REALM/.../NAME, each a bind of the realm's own. A local path reads
// no bind. The root's inward
// binds are its binds, and the services of the host and of the Linker are its
// servers that are no daemon and no task.

// parsePath reads s, or gives no path for what is none.
func parsePath(s string) paths.Path {
	p, _ := paths.Parse(s)
	return p
}

// lentBind is the bind that the maker gave: the key of the left side and the
// value of the right. Its right side is no path when to is none.
func lentBind(name, to string) paths.Bind {
	b := paths.Bind{Left: parsePath("/" + name)}
	switch {
	case isLocal(to):
		b.Right = parsePath(to)
	case validKey(to):
		b.Right = parsePath("/" + to)
	}
	return b
}

// ownBind is a bind that a realm has from below: the inward bind with the
// target REALM/.../NAME, or with the empty target a name of its own daemons and
// tasks.
func ownBind(name, target string) paths.Bind {
	if target == "" {
		target = name
	}
	return paths.Bind{Left: parsePath("/" + name), Right: parsePath("./" + target), Own: true}
}

// lentNames returns each key of bound that the maker bound to a given path,
// with the key of that path.
func lentNames(bound map[string]paths.Bind) map[string]string {
	out := map[string]string{}
	for name, b := range bound {
		if !b.Right.Local() {
			out[name] = strings.Join(b.Right.Parts(), "/")
		}
	}
	return out
}

// upTree is the tree that the paths of one realm are resolved in on the way
// up: the realm and each realm above it, with their binds alone.
type upTree struct {
	root *paths.Realm
	// ids names each realm below the root, down to the realm, so the
	// resolution of a bind of the realm at depth d has d of them. A realm of
	// no Linker has one, under a root with no bind.
	ids []string
	// sets holds the held set of the root and of each realm below it, at the
	// index of its depth. A realm of no Linker has no root's here.
	sets []*heldSet
	// binds are the realm's own.
	binds map[string]paths.Bind
}

// tree builds the upTree of the realm of h. It takes no lock. It reads one
// version of each held set, all of which stood at one time: a Bind that
// stores a version meanwhile makes it read them again.
func (h *heldSet) tree() upTree {
	var t upTree
	for s := h; s != nil; s = s.up {
		t.sets = append(t.sets, s)
	}
	slices.Reverse(t.sets)
	versions := make([]*held, len(t.sets))
	for stood := false; !stood; {
		for i, s := range t.sets {
			versions[i] = s.load()
		}
		stood = true
		for i, s := range t.sets {
			stood = stood && s.load() == versions[i]
		}
	}
	t.binds = versions[len(versions)-1].bound
	t.root = &paths.Realm{Outside: true}
	at := t.root
	for i, v := range versions {
		id := t.sets[i].id
		switch {
		case id == RootRealm:
			at.ByLeft, at.Has = v.bound, t.sets[i].hostHas
			continue
		case i == 0:
			// A realm of no Linker: its names are those of its table.
			t.sets = append([]*heldSet{nil}, t.sets...)
		}
		next := &paths.Realm{ByLeft: v.bound}
		at.Realms = map[string]*paths.Realm{id: next}
		at = next
		t.ids = append(t.ids, id)
	}
	return t
}

// route is where one path of a realm leads on the way up, as internal/paths
// gives it.
type route struct {
	upTree
	// steps holds the bind that each realm gave, from the realm that asked
	// up, to the first bind with a local right side.
	steps  []paths.Step
	answer paths.Answer
	// named counts the parts of the path at the end of steps that the binds
	// name, and parts those of the path that was asked.
	named, parts int
}

func (t upTree) route(name string) route {
	p := t.path(name)
	steps, a := paths.Explain(t.root, t.ids, p)
	// A path that is local or that no bind takes names all of itself.
	named := 0
	for _, s := range steps {
		named = len(s.Bind.Right.Parts()) + max(0, named-len(s.Bind.Left.Parts()))
	}
	return route{upTree: t, steps: steps, answer: a, named: named, parts: len(p.Parts())}
}

// line returns the Line of the realm in the tree, which has each realm that ids
// names.
func (t upTree) line() paths.Line {
	l, _ := paths.NewLine(t.root, t.ids)
	return l
}

// path is the given path that the name of the realm is.
func (t upTree) path(name string) paths.Path {
	if p := t.binds[name].Left; len(p.Parts()) > 0 {
		return p
	}
	// The root holds names that no bind of its own takes.
	return parsePath("/" + name)
}

// lent returns the member to of the name of the realm for a caller whose base
// is at depth base, which is 0 for the host: the name that the base holds, as
// the bind of the realm directly below the base gives it. It is empty when
// that bind gives none, and when a realm at the base or above it, below the
// root, serves the name, holds it inward or lacks it.
//
// line is the Line of the realm in the tree. memo holds, by the id of a realm
// that lends and then by the name there, what one listing has found: it has one
// base, and trees of one time. After its first step, the walk of a name is the
// walk of the name in the realm above, so the realms below one lender walk that
// once.
func (t upTree) lent(line paths.Line, name string, base int, memo map[string]map[string]string) (to string) {
	// last is the depth of the realm of the last step, and local says that
	// its bind has a local right side.
	last, local := 0, false
	var known map[string]string
	var above string
	line.Follow(t.path(name), func(s paths.Step) bool {
		last, local = len(s.Realm), s.Path.Local()
		if local {
			if last > 0 && last <= base {
				to = ""
			}
			return false
		}
		if last == base+1 {
			to = strings.Join(s.Path.Parts(), "/")
		}
		if d := len(t.ids); last == d && d > base+1 {
			if known = memo[t.ids[d-2]]; known == nil {
				known = map[string]string{}
				memo[t.ids[d-2]] = known
			}
			above = strings.Join(s.Path.Parts(), "/")
			if found, ok := known[above]; ok {
				to, known = found, nil
				return false
			}
		}
		// The host reads no more. A base below the root must see where the
		// name ends.
		return last > base+1 || base > 0
	})
	// The walk ends one realm above the last step when that realm lacks the
	// bind: see local.
	if !local && last > 1 && last-1 <= base {
		to = ""
	}
	if known != nil {
		known[above] = to
	}
	return to
}

// kept counts the parts at the end of the asked path that no bind of the route
// takes. Each is a part that the caller wrote, and no part of a right side. The
// parts before them are the caller's too, down to the end of the longest left
// side that a bind of the route takes of them, through each lent set.
func (r route) kept() int { return keptThrough(r.steps, r.parts) }

// keptThrough counts the parts at the end of a path of n parts that none of
// steps takes.
func keptThrough(steps []paths.Step, n int) int {
	kept := n
	for _, s := range steps {
		kept = min(kept, n-len(s.Bind.Left.Parts()))
		n = len(s.Path.Parts())
	}
	return kept
}

// deepest returns the index of the last step that takes a part that the caller
// wrote. Where a right side of the route goes on below a server, it is the
// right side of that step that the caller's parts lead to.
func (r route) deepest() (at int) {
	for i := range r.steps {
		if keptThrough(r.steps[:i+1], r.parts) < keptThrough(r.steps[:at+1], r.parts) {
			at = i
		}
	}
	return at
}

// step returns the step that took the bind of the realm at depth, and false
// when the route has none there.
func (r route) step(depth int) (paths.Step, bool) {
	if i := len(r.ids) - depth; i >= 0 && i < len(r.steps) {
		return r.steps[i], true
	}
	return paths.Step{}, false
}

// local returns the step with a local right side, and false for a route with
// none. The Realm of the step is the realm that the local path starts at: the
// realm of a bind of its own, which serves the path or holds it inward, and
// for a bind that a maker made, the maker's.
//
// A realm above can lack a bind of a name: no check reads a realm that is
// being removed. The name is then a name of that realm that nothing serves,
// and the step is the one of its own bind. A path of more parts gets no such
// step: a local path there could lead to a server that no bind names.
func (r route) local() (paths.Step, bool) {
	n := len(r.steps)
	if n == 0 {
		return paths.Step{}, false
	}
	last := r.steps[n-1]
	if last.Path.Local() {
		if !last.Bind.Own && len(last.Realm) > 0 {
			last.Realm = last.Realm[:len(last.Realm)-1]
		}
		return last, true
	}
	if r.answer.Kind != paths.Unavailable || len(last.Path.Parts()) != 1 {
		return paths.Step{}, false
	}
	b := ownBind(last.Path.Parts()[0], "")
	return paths.Step{Realm: r.ids[:len(r.ids)-n], Bind: b, Path: b.Right}, true
}

// target returns what the path of the route reaches: the token of a local path
// from the realm that it starts at, or the name of the table of the server at
// the root, with what follows it. It is empty for a path that reaches neither.
func (r route) target() string {
	if s, ok := r.local(); ok {
		parts := s.Path.Parts()
		named := r.named
		if len(s.Path.Parts()) == 1 && named == 0 {
			named = 1
		}
		id := r.sets[len(s.Realm)].id
		out := token(id, strings.Join(parts, "/"))
		count := strconv.Itoa(named)
		if spelled := len(s.Bind.Right.Parts()); spelled != named {
			count += "," + strconv.Itoa(spelled)
		}
		switch {
		case id == RootRealm:
			// noteHidden reads the left side of the root's bind.
			out += "!" + count + "!" + strings.Join(s.Bind.Left.Parts(), "/")
		case count != strconv.Itoa(len(parts)):
			out += "!" + count
		}
		return out
	}
	// The binds name no more parts than a service of the system has: see
	// findNames.
	if r.answer.Kind == paths.Outside {
		if name, n := outside(r.answer.Rest); n > 0 && (r.named <= n || todayKey(name) == name) {
			return strings.Join(append([]string{name}, r.answer.Rest[n:]...), "/")
		}
	}
	return ""
}

// splitToken returns the parts of a token: the id of the realm that its local
// path starts at, the parts of the path, how many of them the local right side
// writes, and how many the binds name.
func splitToken(t string) (id string, parts []string, spelled, named int, ok bool) {
	id, rest, ok := strings.Cut(strings.TrimPrefix(t, "@"), ":")
	if !ok {
		return "", nil, 0, 0, false
	}
	path, count, _ := strings.Cut(rest, "!")
	parts = strings.Split(path, "/")
	named = len(parts)
	spelled = named
	if count, _, _ = strings.Cut(count, "!"); count != "" {
		of, right, differ := strings.Cut(count, ",")
		named, _ = strconv.Atoi(of)
		spelled = named
		if differ {
			spelled, _ = strconv.Atoi(right)
		}
	}
	return id, parts, spelled, named, true
}

// inwardTarget returns the target of the bind that s took, in the form of a
// record: REALM/.../NAME, or empty for a name of the realm's own daemons
// and tasks. own holds the inward names of the realm of the bind: they tell
// such a name from a bind to the realm below of the same name.
func inwardTarget(s paths.Step, own map[string]string) string {
	parts := s.Path.Parts()
	if s.Bind.Own && len(parts) == 1 && parts[0] == strings.Join(s.Bind.Left.Parts(), "/") && own[parts[0]] == "" {
		return ""
	}
	return strings.Join(parts, "/")
}

// lead is where a local path leads from a realm.
type lead struct {
	// kind is paths.Server for a path that leads to a daemon or a task that serves,
	// paths.Unavailable for one that leads to nothing, and paths.NotFound for
	// a path that a lent set does not hold.
	kind paths.Kind
	// realm is the realm of the server, served the name that it serves there,
	// daemon the live daemon or task, and rest what follows the name in the path. They
	// are set when kind is paths.Server, and realm also when set is.
	realm  *child
	served string
	daemon *child
	rest   []string
	// stopped says that a daemon serves the path and is stopped, and rest is
	// then what follows its name. set says that the path ends at a realm and at
	// no server. realm is that realm.
	stopped, set bool
}

// whole reports whether the path ends where a bind of it can lead: at a server
// or below one, or at a set.
func (a lead) whole() bool {
	return a.kind == paths.Server || a.stopped || a.set
}

// below returns the realm directly below x, or below the root for a nil x,
// that has the name part and is not being removed, or nil.
func below(all []*child, x *child, part string) *child {
	i := slices.IndexFunc(all, func(d *child) bool {
		return d.isRealm() && d.parent == x && !d.closing && d.part == part
	})
	if i < 0 {
		return nil
	}
	return all[i]
}

// servers returns the daemon that the tree has for name in the realm x: a live
// one when a daemon or a task serves the name there, and else a stopped one for
// a stopped daemon. With starting, a daemon that is starting counts. A daemon
// or a task that a restore held is stopped. The caller holds l.mu.
func servers(all []*child, launching map[*child]bool, x *child, name string, starting bool) []paths.Daemon {
	found, live := false, false
	for _, d := range all {
		switch {
		case d.parent != x:
		case d.isDaemon():
			if !d.closing && (starting || !launching[d]) && slices.Contains(d.rec.Serve, name) {
				found, live = true, live || !d.rec.Stopped
			}
		case slices.Contains(d.serves(), name):
			found, live = true, true
		}
	}
	if x != nil && (slices.Contains(x.heldServe, name) || slices.Contains(x.heldLocal, name)) {
		found = true
	}
	if !found {
		return nil
	}
	return []paths.Daemon{{Name: name, Stopped: !live}}
}

// downTree returns the tree of a local path from the realm x: x as the root,
// and each realm that the path goes through below it, with no bind but the
// one that asks, which spells the first spelled parts. Each realm of the tree
// has the server, if any, of the part of the path that follows it. The caller
// holds l.mu.
func (l *Linker) downTree(all []*child, x *child, parts []string, spelled int, starting bool) *paths.Realm {
	root := &paths.Realm{Binds: []paths.Bind{{
		Left: parsePath("/at"), Right: parsePath("./" + strings.Join(parts[:spelled], "/")), Own: true,
	}}}
	at := root
	for _, part := range parts {
		at.Daemons = servers(all, l.launching, x, part, starting)
		if x = below(all, x, part); x == nil {
			break
		}
		next := &paths.Realm{}
		at.Realms = map[string]*paths.Realm{part: next}
		at = next
	}
	return root
}

// leadLocked returns where the path of parts leads from the realm x, or from
// the root for a nil x. spelled counts the parts that the local right side
// writes, and named those that the binds name, a longer bind below included.
// With starting, a daemon that is starting counts. The caller holds l.mu.
func (l *Linker) leadLocked(x *child, parts []string, spelled, named int, starting bool) lead {
	all := l.allLocked()
	query := parsePath("/at/" + strings.Join(parts[spelled:], "/"))
	if spelled == len(parts) {
		query = parsePath("/at")
	}
	a := l.resolve(l.downTree(all, x, parts, spelled, starting), nil, query)
	if a.Kind != paths.Server {
		out := lead{kind: a.Kind, stopped: a.Stopped, rest: a.Rest}
		last, found := l.walkLocked(x, parts)
		if found == len(parts) && a.Kind == paths.NotFound {
			out.set, out.realm = true, last
		}
		// A set holds or lacks only what is below it.
		if found < named && a.Kind == paths.NotFound {
			out.kind = paths.Unavailable
		}
		return out
	}
	realm, found := l.walkLocked(x, a.Realm)
	if found < len(a.Realm) {
		return lead{kind: paths.Unavailable}
	}
	daemon := l.servingLocked(realm, a.Daemon)
	if daemon == nil {
		stopped := starting && len(servers(all, l.launching, realm, a.Daemon, true)) > 0
		return lead{kind: paths.Unavailable, stopped: stopped, rest: a.Rest}
	}
	return lead{kind: paths.Server, realm: realm, served: a.Daemon, daemon: daemon, rest: a.Rest}
}

// ownLocked returns the inward names of the realm x, or of the root for a nil
// x. The caller holds l.mu.
func (l *Linker) ownLocked(x *child) map[string]string {
	if x == nil {
		return l.rootRec.Own
	}
	return x.rec.Own
}

// heldSetOf returns the held set that lends to a realm directly below c, or
// below the root for a nil c.
func (l *Linker) heldSetOf(c *child) *heldSet {
	if c == nil {
		return l.root.held
	}
	return c.held
}
