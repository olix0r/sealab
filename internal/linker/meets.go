package linker

import (
	"log/slog"
	"maps"
	"slices"
	"strings"

	"tangled.org/olix0r.net/sealab/service"
)

// This file refuses a local path that lands on a bind. A local path reads no
// bind, so a bind of such a path would lead to nothing, and its writer means
// where the bind that it met leads.

// notHeld returns the refusal of the right side to of a New or a Bind, which
// the source c, or the root for a nil c, does not hold.
func (l *Linker) notHeld(c *child, to string) error {
	if isLocal(to) {
		l.mu.Lock()
		defer l.mu.Unlock()
		if err := l.meetsBindLocked(c, strings.Split(strings.TrimPrefix(to, localPrefix), "/")); err != nil {
			return err
		}
	}
	return errNotHeld
}

// metLocked follows the local path of parts from the realm x, or from the root
// for a nil x. When the way lands on a bind where no server and no realm of
// that name is, it returns the realm at of that bind, the index i of the part
// that met it, and its key. above says that the bind takes the rest of the
// path, and not that it is below it. key is empty when the way meets no bind.
// The caller holds l.mu.
func (l *Linker) metLocked(x *child, parts []string) (at *child, i int, key string, above bool) {
	all := l.allLocked()
	at = x
	for i, part := range parts {
		next := below(all, at, part)
		switch {
		// Before the last part, the name is the realm's: see internal/paths.
		case next != nil && i < len(parts)-1:
		case len(servers(all, l.launching, at, part, true)) > 0:
			return nil, 0, "", false
		case next == nil:
			key, above = l.bindMetLocked(at, strings.Join(parts[i:], "/"))
			return at, i, key, above
		}
		at = next
	}
	return nil, 0, "", false
}

// bindMetLocked returns the key of the bind of the realm at that the path rest
// meets, or "" for none: the longest bind above rest, for which above is true,
// and else the first below it. The caller holds l.mu.
func (l *Linker) bindMetLocked(at *child, rest string) (key string, above bool) {
	bound := l.heldSetOf(at).load().bound
	longest, longer := "", ""
	for _, k := range slices.Sorted(maps.Keys(bound)) {
		// A name of the realm's daemons and tasks is no bind that a path can
		// be written for.
		if bound[k].Own && l.ownLocked(at)[k] == "" {
			continue
		}
		switch {
		case under(rest, k) && len(k) > len(longest):
			longest = k
		case under(k, rest) && longer == "":
			longer = k
		}
	}
	if longest != "" {
		return longest, true
	}
	return longer, false
}

// meetsBindLocked returns the refusal that names the bind that the local path
// of parts from x meets, or nil when it meets none. It gives the local path to
// write instead when localPathLocked has one. The caller holds l.mu.
func (l *Linker) meetsBindLocked(x *child, parts []string) error {
	at, i, met, above := l.metLocked(x, parts)
	if met == "" {
		return nil
	}
	of := ""
	if i > 0 {
		of = " of the realm " + strings.Join(parts[:i], "/")
	}
	hint := ""
	if above {
		if to, ok := l.localPathLocked(x, l.heldSetOf(at), strings.Join(parts[i:], "/")); ok {
			hint = ": give " + to
		}
	}
	return service.Errorf(service.InvalidArgument, "%s%s meets the bind of /%s%s, and a local path reads no bind%s", localPrefix, strings.Join(parts, "/"), met, of, hint)
}

// logMetLocked logs each bind of the root and of a realm whose local path lands
// on a bind, and so leads to nothing. The local path of a bind that a maker
// made is read from the maker. The caller holds l.mu.
func (l *Linker) logMetLocked() {
	for _, x := range append([]*child{nil}, l.realmsBelow(nil)...) {
		id := RootRealm
		if x != nil {
			id = x.id
		}
		bound := l.heldSetOf(x).load().bound
		for _, key := range slices.Sorted(maps.Keys(bound)) {
			b := bound[key]
			if !b.Right.Local() {
				continue
			}
			from := x
			if !b.Own && x != nil {
				from = x.parent
			}
			at, _, met, _ := l.metLocked(from, b.Right.Parts())
			if met == "" {
				continue
			}
			metRealm := RootRealm
			if at != nil {
				metRealm = at.id
			}
			l.log.Warn("a local path lands on a bind, and leads to nothing", slog.String("realm", id), slog.String("left", "/"+key), slog.String("met_realm", metRealm), slog.String("met", "/"+met))
		}
	}
}

// localPathLocked returns the local path from x that a bind takes and that
// leads where the path key of the realm of h leads, and false when there is
// none: the binds lead above x, or to no server and no realm, a bind on the way
// is below a server, or a server takes the way of the path before its end. The
// caller holds l.mu.
func (l *Linker) localPathLocked(x *child, h *heldSet, key string) (string, bool) {
	r := h.tree().route(key)
	s, ok := r.local()
	if !ok {
		return "", false
	}
	// A longer bind below a server leads nowhere.
	if _, _, _, hidden := l.hiddenLocked(r); hidden {
		return "", false
	}
	// The path that the refusal names spells each of its parts, so a realm
	// comes before a server of its name up to the last part. The bind that was
	// met spells fewer parts. From its last one on, a server comes first, and
	// the two paths part where there is one.
	//
	// The path starts at from, and x names it when it starts below x or goes
	// through x. from is nil for the root.
	from := l.realms[r.sets[len(s.Realm)].id]
	parts := s.Path.Parts()
	var down []string
	for c := from; c != x && c != nil; c = c.parent {
		down = append(down, c.part)
	}
	slices.Reverse(down)
	// through is from, then each realm that the path enters before its last
	// part.
	at, through := from, x == nil || from != nil && x.path.Contains(from.path)
	all := l.allLocked()
	for i, part := range parts[:len(parts)-1] {
		if i >= len(s.Bind.Right.Parts())-1 && len(servers(all, l.launching, at, part, true)) > 0 {
			return "", false
		}
		if at = below(all, at, part); at == nil {
			break
		}
		if at == x {
			parts, down, through = parts[i+1:], nil, true
		}
	}
	if !through {
		return "", false
	}
	parts = append(down, parts...)
	if !l.leadLocked(x, parts, len(parts), len(parts), false).whole() {
		return "", false
	}
	return localPrefix + strings.Join(parts, "/"), true
}
