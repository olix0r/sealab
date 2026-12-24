package paths

import (
	"fmt"
	"slices"
	"strings"
)

// Realm is a realm of a tree. The root of the tree has no maker.
type Realm struct {
	Binds []Bind
	// ByLeft, when it is not nil, maps the parts of the left side of each bind
	// of the realm, joined by "/", to the bind. A resolution then looks a path up there,
	// and does not read Binds. A bind there with no right side is no bind.
	// Check takes the binds to check from Binds, and resolves the paths above
	// them through ByLeft when it is not nil.
	ByLeft  map[string]Bind
	Daemons []Daemon
	// Realms are the realms directly below, by name.
	Realms map[string]*Realm
	// Outside says that servers that are no daemon serve given paths of the
	// realm: each path that no bind takes and that no bind is below. The tree
	// does not list those servers, so whoever reads the answer looks for one.
	// The root of a host has them: its services' directory, and the services
	// that are built in.
	//
	// A first part that a bind is below names a set, unless Has says that a
	// server has that name. No server serves a path in a set. Has may be nil,
	// for a realm where no server has a name.
	Outside bool
	Has     func(name string) bool
}

// Bind maps the given path Left of a realm, with everything below it, to the
// path Right of the lender. The lender of a bind that the maker made is the
// realm above, and the lender of a bind that the realm made for itself, with
// Own set, is the realm. The root has no realm above: it lends to itself.
type Bind struct {
	Left, Right Path
	Own         bool
}

// Daemon is a daemon of a realm. It serves unless it is stopped.
type Daemon struct {
	Name    string
	Stopped bool
}

// line returns the realms from the root to the realm name, or false when the
// tree does not have it.
func line(root *Realm, name []string) ([]*Realm, bool) {
	out := append(make([]*Realm, 0, len(name)+1), root)
	for _, part := range name {
		next := out[len(out)-1].Realms[part]
		if next == nil {
			return nil, false
		}
		out = append(out, next)
	}
	return out, true
}

func (r *Realm) daemon(name string) (Daemon, bool) {
	i := slices.IndexFunc(r.Daemons, func(d Daemon) bool { return d.Name == name })
	if i < 0 {
		return Daemon{}, false
	}
	return r.Daemons[i], true
}

// Check refuses the realm whose names from the root are realm when its binds
// or the names of its daemons break a rule. It reads the realms above as they
// are, and does not check them.
func Check(root *Realm, realm []string) error {
	chain, ok := line(root, realm)
	if !ok {
		return fmt.Errorf("the tree has no realm %q", strings.Join(realm, "/"))
	}
	r := chain[len(realm)]
	for i, d := range r.Daemons {
		if r.Realms[d.Name] != nil {
			return fmt.Errorf("the daemon %s has the name of a realm directly below", d.Name)
		}
		if slices.ContainsFunc(r.Daemons[:i], func(o Daemon) bool { return o.Name == d.Name }) {
			return fmt.Errorf("two daemons have the name %s", d.Name)
		}
	}
	for i, b := range r.Binds {
		switch {
		case b.Left.local || len(b.Left.parts) == 0:
			return fmt.Errorf("the left side %s of a bind is no given path", b.Left)
		case len(b.Right.parts) == 0:
			return fmt.Errorf("the bind of %s has no right side", b.Left)
		case b.Own && !b.Right.local:
			return fmt.Errorf("the bind of %s that the realm made for itself needs a local right side", b.Left)
		case len(realm) == 0 && !b.Right.local:
			return fmt.Errorf("the bind of %s of the root needs a local right side", b.Left)
		}
		for _, o := range r.Binds[:i] {
			if slices.Equal(b.Left.parts, o.Left.parts) {
				return fmt.Errorf("two binds have the left side %s", b.Left)
			}
			if (b.Own || o.Own) && (under(b.Left.parts, o.Left.parts) || under(o.Left.parts, b.Left.parts)) {
				return fmt.Errorf("the bind of %s meets the bind of %s, and one of them is the realm's own", b.Left, o.Left)
			}
		}
		// Only a set takes a longer left side below it. A server at a shorter
		// path takes this path as its rest, and would get it at the removal of
		// the bind.
		if above, ok := serverAbove(Line{realm: realm, chain: chain}, b.Left); ok {
			return fmt.Errorf("the bind of %s is below %s, which leads to a server", b.Left, above)
		}
	}
	return nil
}
