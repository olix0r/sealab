package linker

import (
	"slices"
	"strings"

	"tangled.org/olix0r.net/sealab/internal/paths"
)

// This file gives internal/paths what the Linker holds, as plain data, and
// reads its answers. The rule that says where a name leads is the package's.
//
// A name of a realm is the given path /NAME. A name that the maker of the
// realm bound to the name TO is the bind /NAME=/TO. A name that the realm has
// from its own daemons is the bind /NAME=./NAME, and an inward name is the
// bind /NAME=./REALM/.../NAME2, each a bind of the realm's own. The root's
// inward names are its binds, and the services of the host and of the Linker
// are its servers that are no daemon.

// parsePath reads s, or gives no path for what is none.
func parsePath(s string) paths.Path {
	p, _ := paths.Parse(s)
	return p
}

// lentBind is the bind of the name that the maker bound to the name to of the
// source. Its right side is no path when to is no name.
func lentBind(name, to string) paths.Bind {
	b := paths.Bind{Left: parsePath("/" + name)}
	if validService(to) {
		b.Right = parsePath("/" + to)
	}
	return b
}

// ownBind is the bind of a name that a realm has from below: the inward name
// with the target REALM/.../NAME2, or with the empty target a name of its own
// daemons.
func ownBind(name, target string) paths.Bind {
	if target == "" {
		target = name
	}
	return paths.Bind{Left: parsePath("/" + name), Right: parsePath("./" + target), Own: true}
}

// lentNames returns each name of bound that the maker bound, with the name of
// the source that it is bound to.
func lentNames(bound map[string]paths.Bind) map[string]string {
	out := map[string]string{}
	for name, b := range bound {
		if !b.Right.Local() {
			out[name] = strings.Join(b.Right.Parts(), "/")
		}
	}
	return out
}

// upTree is the tree that the names of one realm are resolved in on the way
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
			at.ByLeft = v.bound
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

// route is where one name of a realm leads on the way up, as internal/paths
// gives it.
type route struct {
	upTree
	// steps holds the bind that each realm gave, from the realm that asked
	// up, to the first bind with a local right side.
	steps  []paths.Step
	answer paths.Answer
}

func (t upTree) route(name string) route {
	steps, a := paths.Explain(t.root, t.ids, t.path(name))
	return route{upTree: t, steps: steps, answer: a}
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
			above = s.Path.Parts()[0]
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

// step returns the step that took the bind of the realm at depth, and false
// when the route has none there.
func (r route) step(depth int) (paths.Step, bool) {
	if i := len(r.ids) - depth; i >= 0 && i < len(r.steps) {
		return r.steps[i], true
	}
	return paths.Step{}, false
}

// local returns the step with a local right side, which is at the realm that
// serves the name or holds it inward, and false for a route with none.
//
// A realm above can lack a bind of the name: no check reads a realm that is
// being removed. The name is then a name of that realm that nothing serves,
// and the step is the one of its own bind.
func (r route) local() (paths.Step, bool) {
	n := len(r.steps)
	if n == 0 {
		return paths.Step{}, false
	}
	last := r.steps[n-1]
	if last.Path.Local() {
		return last, true
	}
	if r.answer.Kind == paths.Outside {
		return paths.Step{}, false
	}
	b := ownBind(last.Path.Parts()[0], "")
	return paths.Step{Realm: r.ids[:len(r.ids)-n], Bind: b, Path: b.Right}, true
}

// target returns what the name of the route reaches: the token of the realm
// that serves it or holds it inward, or the name of the service of the host.
// It is empty for a name whose own bind has no right side.
func (r route) target() string {
	if s, ok := r.local(); ok {
		return token(r.sets[len(s.Realm)].id, s.Bind.Left.Parts()[0])
	}
	if r.answer.Kind == paths.Outside {
		return strings.Join(r.answer.Rest, "/")
	}
	return ""
}

// inwardTarget returns the target of the inward name whose bind s took, in the
// form of a record: REALM/.../NAME, or empty for a name of the realm's own
// daemons.
func inwardTarget(s paths.Step) string {
	if parts := s.Path.Parts(); len(parts) > 1 {
		return strings.Join(parts, "/")
	}
	return ""
}

// downTree returns the tree of the bind b of one realm: that realm as the
// root, and each realm that the right side names below it, with no bind. The
// last of them has a daemon of each name in offered, which holds the names that
// a right side can end at. No other has a daemon: a realm's name and a served
// name may be one word, and the right side names a realm with each part but its
// last.
func downTree(b paths.Bind, offered []string) *paths.Realm {
	root := &paths.Realm{Binds: []paths.Bind{b}}
	parts := b.Right.Parts()
	at := root
	for _, part := range parts[:len(parts)-1] {
		next := &paths.Realm{}
		at.Realms = map[string]*paths.Realm{part: next}
		at = next
	}
	for _, name := range offered {
		at.Daemons = append(at.Daemons, paths.Daemon{Name: name})
	}
	return root
}

// daemonLocked returns the server that the name leads to, a live daemon or
// task, which the realm x, or the root for a nil x, serves or holds inward, with
// the realm of the server and the name that it serves there. The server is nil
// when nothing serves the name now. The caller holds l.mu.
//
// The package says where the right side of a name's bind ends. A local path of
// the package ends at a daemon, so each name that a daemon or a task of the last
// realm serves, or that the realm holds inward, is a daemon of the tree. A right
// side that ends at an inward name leads on from there, so this asks the package
// again, from that realm.
// Each turn goes down at least one realm.
func (l *Linker) daemonLocked(x *child, name string) (realm *child, served string, daemon *child) {
	for {
		b := ownBind(name, l.ownLocked(x)[name])
		parts := b.Right.Parts()
		if len(parts) == 0 {
			return nil, "", nil
		}
		realms := parts[:len(parts)-1]
		last, found := l.walkLocked(x, realms)
		if found < len(realms) {
			return nil, "", nil
		}
		var serving []string
		for _, d := range l.allLocked() {
			if d.parent == last {
				serving = append(serving, d.serves()...)
			}
		}
		a := l.resolve(downTree(b, offered(serving, l.ownLocked(last))), nil, b.Left)
		if a.Kind != paths.Server {
			return nil, "", nil
		}
		if realm, found = l.walkLocked(x, a.Realm); found < len(a.Realm) {
			return nil, "", nil
		}
		if l.ownLocked(realm)[a.Daemon] == "" {
			return realm, a.Daemon, l.servingLocked(realm, a.Daemon)
		}
		x, name = realm, a.Daemon
	}
}

// offered returns served, the names that the daemons and tasks of a realm serve,
// with each name of own that the realm holds inward. A name of own with the
// empty target is not inward: it is a name that the realm serves or that
// nothing serves.
func offered(served []string, own map[string]string) []string {
	for name, target := range own {
		if target != "" {
			served = append(served, name)
		}
	}
	return served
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
