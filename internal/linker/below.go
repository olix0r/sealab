package linker

import (
	"log/slog"
	"maps"
	"slices"
	"strings"

	"tangled.org/olix0r.net/sealab/internal/paths"
	"tangled.org/olix0r.net/sealab/service"
)

// This file holds the rule that only a set takes a longer bind below it, what
// a source holds, and what a bind below a server is.

// serverAtLocked reports whether the path key of the realm of h leads to a
// server: a daemon, stopped or not, a task that serves, or a service of the
// host. A stopped daemon counts, so that a stop and a start of a daemon change
// no refusal. The caller holds l.mu.
func (l *Linker) serverAtLocked(h *heldSet, key string) bool {
	r := h.tree().route(key)
	if len(r.steps) == 0 && len(r.ids) > 0 {
		return false
	}
	s, ok := r.local()
	if !ok {
		if r.answer.Kind != paths.Outside {
			return false
		}
		// A set of the system's is no server.
		_, n := outside(r.answer.Rest)
		return n > 0
	}
	at := l.leadStepLocked(r, s)
	return at.kind == paths.Server || at.stopped
}

// leadStepLocked returns where the local path of the step s of the route r
// leads. A path that starts at a realm that is gone leads to nothing. The
// caller holds l.mu.
func (l *Linker) leadStepLocked(r route, s paths.Step) lead {
	id := r.sets[len(s.Realm)].id
	x := l.realms[id]
	if id != RootRealm && x == nil {
		return lead{kind: paths.Unavailable}
	}
	return l.leadLocked(x, s.Path.Parts(), len(s.Bind.Right.Parts()), r.named, false)
}

// serverAboveLocked returns a path above key, below a bind of bound, that
// leads to a server in the realm of h. bound holds the binds of that realm.
// For the root, a service of the host is such a path with no bind. The caller
// holds l.mu.
func (l *Linker) serverAboveLocked(h *heldSet, bound map[string]paths.Bind, key string) (string, bool) {
	parts := strings.Split(key, "/")
	held := false
	for n := 1; n < len(parts); n++ {
		above := strings.Join(parts[:n], "/")
		// A path that no bind holds leads to nothing.
		if _, ok := bound[above]; ok {
			held = true
		} else if n == 1 && h.id == RootRealm && l.hostHas(above) {
			return above, true
		}
		if held && l.serverAtLocked(h, above) {
			return above, true
		}
	}
	return "", false
}

// checkBelowLocked refuses a bind of bound, the binds that a change is to
// give the realm id below up, that is below a path that leads to a server.
// Only the binds that the change makes or moves are read: a set can gain a
// server below which a realm holds a longer bind, and such a bind answers
// unavailable and refuses no other change. old holds the binds before the
// change, or nil for a new realm. The caller holds l.mu.
func (l *Linker) checkBelowLocked(id string, up *heldSet, bound, old map[string]paths.Bind) error {
	moved := func(key string) bool {
		was, ok := old[key]
		return !ok || was.Right.String() != bound[key].Right.String()
	}
	var h, before *heldSet
	for _, key := range slices.Sorted(maps.Keys(bound)) {
		changed, longer := moved(key), false
		// A service of the host is above a path of the root with no bind.
		if first, _, more := strings.Cut(key, "/"); more && id == RootRealm {
			longer = l.hostHas(first)
		}
		for above := range bound {
			if above != key && under(key, above) {
				longer = true
				changed = changed || moved(above)
			}
		}
		if !longer {
			continue
		}
		if h == nil {
			h = l.proposedSet(bound, id, up)
			before = l.proposedSet(old, id, up)
		}
		above, ok := l.serverAboveLocked(h, bound, key)
		if ok && !changed {
			_, was := l.serverAboveLocked(before, old, key)
			ok = !was
		}
		if ok {
			what := "leads to a server"
			if server := l.serverNamedLocked(h, above); server != "" {
				what = "goes on below the server at " + server
			}
			return service.Errorf(service.InvalidArgument, "the bind of /%s is below /%s, which %s: only a set takes a longer bind below it", key, above, what)
		}
	}
	return nil
}

// serverNamedLocked returns the part of the right side of the bind of key, in
// the realm of h, that names the server below which the right side goes on. It
// is empty when the bind goes on below none, and when the right side does not
// spell the server. The caller holds l.mu.
func (l *Linker) serverNamedLocked(h *heldSet, key string) string {
	b, ok := h.load().bound[key]
	if !ok {
		return ""
	}
	r := h.tree().route(key)
	rest := l.restLocked(r)
	// A bind of a lender can take parts of the right side that are below the
	// server. The right side then does not spell the server.
	if len(r.steps) > 0 && len(rest) > keptThrough(r.steps[1:], len(b.Right.Parts())) {
		return ""
	}
	n := len(b.Right.Parts()) - len(rest)
	if n <= 0 || n == len(b.Right.Parts()) {
		return ""
	}
	server := strings.Join(b.Right.Parts()[:n], "/")
	if b.Right.Local() {
		return localPrefix + server
	}
	return "/" + server
}

// restLocked returns the parts of the path of r that follow the name of its
// server: a daemon, serving or stopped, a task that serves, or a service of the
// host or of the system. The caller holds l.mu.
func (l *Linker) restLocked(r route) []string {
	if s, ok := r.local(); ok {
		return l.leadStepLocked(r, s).rest
	}
	if r.answer.Kind == paths.Outside && len(r.answer.Rest) > 0 {
		if _, n := outside(r.answer.Rest); n > 0 {
			return r.answer.Rest[n:]
		}
	}
	return nil
}

// belowSystem reports whether the right side to, which the realm of h lends,
// leads below a service of the system of this Linker. A bind names a whole
// service of the system. It reads where the path leads, and not how it is
// spelled: the same spelling below a server is a path of that server. It takes
// no lock.
func belowSystem(h *heldSet, to string) bool {
	if isLocal(to) || noPath(to) {
		return false
	}
	r := h.tree().route(to)
	if r.answer.Kind != paths.Outside || len(r.answer.Rest) == 0 {
		return false
	}
	name, n := outside(r.answer.Rest)
	return n > 0 && len(r.answer.Rest) > n && todayKey(name) != name
}

// errBelowSystem refuses the bind of name to the right side to.
func errBelowSystem(name, to string) error {
	return service.Errorf(service.InvalidArgument, "the bind of /%s is to /%s, which is below a service of the system: a bind names a whole service of the system", name, to)
}

// proposedSet returns a held set of the binds bound for the realm id below up,
// to check a change that is not stored.
func (l *Linker) proposedSet(bound map[string]paths.Bind, id string, up *heldSet) *heldSet {
	h := newHeldSet(bound, heldWords{}).of(id, up)
	if id == RootRealm {
		h.hostHas = l.root.held.hostHas
	}
	return h
}

// hiddenBelow reports whether a bind that the path of r took is below a path
// that leads to a server, and logs why. A set can gain a server below which a
// realm holds a longer bind: the longer bind does not hide the server, and the
// server does not take the path.
func (l *Linker) hiddenBelow(r route) bool {
	// Each call asks, and a left side of one part is below no path: such a
	// route does not wait for l.mu.
	if !slices.ContainsFunc(r.steps, func(s paths.Step) bool { return len(s.Bind.Left.Parts()) > 1 }) {
		return false
	}
	l.mu.Lock()
	id, key, above, hidden := l.hiddenLocked(r)
	l.mu.Unlock()
	if hidden {
		l.log.Info("a longer bind is below a server, and answers unavailable",
			slog.String("realm", id), slog.String("reason", "the realm binds /"+key+" below /"+above+", which leads to a server and is no set"))
	}
	return hidden
}

// hiddenLocked returns the first bind that the path of r took that is below a
// path that leads to a server: the id of its realm, its left side and that
// path. The caller holds l.mu.
func (l *Linker) hiddenLocked(r route) (id, key, above string, hidden bool) {
	for _, s := range r.steps {
		h := r.sets[len(s.Realm)]
		if h == nil {
			continue
		}
		key = strings.Join(s.Bind.Left.Parts(), "/")
		if above, hidden = l.serverAboveLocked(h, h.load().bound, key); hidden {
			return h.id, key, above, true
		}
	}
	return "", "", "", false
}

// missesLocked reports whether the route of a name of a realm reaches no server
// of that name: a bind that it took is below a server, or its path goes on
// below one. The description of the server on the way is no description of the
// name. The caller holds l.mu.
func (l *Linker) missesLocked(r route) bool {
	if _, _, _, hidden := l.hiddenLocked(r); hidden {
		return true
	}
	return len(l.restLocked(r)) > 0
}

// holdsLocal reports whether the local path of the right side to leads from
// the realm c, or from the root for a nil c, to a server or to a set.
func (l *Linker) holdsLocal(c *child, to string) bool {
	parts := strings.Split(strings.TrimPrefix(to, localPrefix), "/")
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.leadLocked(c, parts, len(parts), len(parts), false).whole()
}

// holds reports whether the source c, or the root for a nil c, holds the right
// side to of a bind: a local path that leads from it, or a given path that it
// holds by a bind of the path, by a bind of a path above it, whether that leads
// to a set or to a server, or by one bind or more below it. The source holds
// each path below a path that it holds, whether something is there or not. The
// root holds each name of the host, and each path below one.
func (l *Linker) holds(c *child, to string) bool {
	if to == OldFactsName {
		return lendsAttrs(heldOf(c), map[string]string{FactsAttr: enabled})
	}
	if isLocal(to) {
		return l.holdsLocal(c, to)
	}
	h := l.heldSetOf(c)
	bound := h.load().bound
	if _, ok := bound[to]; ok {
		return true
	}
	for left := range bound {
		if under(left, to) {
			return true
		}
	}
	// left is the longest bind above the path: the one that it takes.
	left := ""
	for key := range bound {
		if under(to, key) && len(key) > len(left) {
			left = key
		}
	}
	if left != "" {
		l.mu.Lock()
		defer l.mu.Unlock()
		// A bind that is below a server leads nowhere, and so lends nothing.
		_, _, _, hidden := l.hiddenLocked(h.tree().route(left))
		return !hidden
	}
	return c == nil && l.rootHolds(to)
}

// rootHolds reports whether the root holds the given path to with no bind: a
// path at or below a service of the host that is there now, or a service of the
// system, or a set of the system's that holds one.
func (l *Linker) rootHolds(to string) bool {
	parts := strings.Split(to, "/")
	if _, n := outside(parts); n > 0 {
		return l.root.holdsName(strings.Join(parts[:n], "/"))
	}
	return len(parts) == 1 && slices.ContainsFunc(systemPaths, func(s struct{ key, name string }) bool {
		return under(s.key, to) && l.root.holdsName(s.key)
	})
}

// boundBelowLocked returns the route of the parts of name, a path of tree, that
// binds name (see route.kept), and reports whether a right side on the way goes
// on below a server, and not below a bind that is below a server: see
// hiddenLocked. The caller holds l.mu.
func (l *Linker) boundBelowLocked(tree upTree, name string) (route, bool) {
	r := tree.route(name)
	if len(r.steps) == 0 {
		return route{}, false
	}
	parts := strings.Split(name, "/")
	whole := tree.route(strings.Join(parts[:len(parts)-r.kept()], "/"))
	if _, _, _, hidden := l.hiddenLocked(whole); hidden {
		return route{}, false
	}
	return whole, l.missesLocked(whole)
}
