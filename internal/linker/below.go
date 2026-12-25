package linker

import (
	"log/slog"
	"maps"
	"slices"
	"strings"

	"tangled.org/olix0r.net/sealab/internal/paths"
	"tangled.org/olix0r.net/sealab/service"
)

// This file holds the rule that only a set takes a longer bind below it, and
// what a source holds.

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
			return service.Errorf(service.InvalidArgument, "the bind of /%s is below /%s, which leads to a server: only a set takes a longer bind below it", key, above)
		}
	}
	return nil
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
// of that name: a bind that it took is below a server, or its local path goes on
// below one. The description of the server on the way is no description of the
// name. The caller holds l.mu.
func (l *Linker) missesLocked(r route) bool {
	if _, _, _, hidden := l.hiddenLocked(r); hidden {
		return true
	}
	s, ok := r.local()
	return ok && len(l.leadStepLocked(r, s).rest) > 0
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
// holds by a bind of the path, by a bind of a path above it that leads to a
// set, or by one bind or more below it. The root holds each name of the host.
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
		if _, server := l.serverAboveLocked(h, bound, to); server {
			return false
		}
		r := h.tree().route(left)
		// A bind that is below a server leads nowhere, and so to no set.
		if _, _, _, hidden := l.hiddenLocked(r); hidden {
			return false
		}
		s, local := r.local()
		if !local {
			return r.answer.Kind == paths.Outside || l.listLocked(h, strings.Split(left, "/")).set
		}
		x := l.realms[r.sets[len(s.Realm)].id]
		at := l.leadLocked(x, s.Path.Parts(), len(s.Bind.Right.Parts()), r.named, false)
		return at.kind == paths.Server || at.stopped || at.set
	}
	return c == nil && l.rootHolds(to)
}

// rootHolds reports whether the root holds the given path to with no bind: a
// service of the host that is there now, a service of the system, or a set of
// the system's that holds one.
func (l *Linker) rootHolds(to string) bool {
	parts := strings.Split(to, "/")
	if _, n := outside(parts); n == len(parts) {
		return l.root.holdsName(to)
	}
	return len(parts) == 1 && slices.ContainsFunc(systemPaths, func(s struct{ key, name string }) bool {
		return under(s.key, to) && l.root.holdsName(s.key)
	})
}
