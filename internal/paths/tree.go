package paths

import (
	"slices"
)

// Realm is a realm of a tree. The root of the tree has no maker.
type Realm struct {
	Binds []Bind
	// ByLeft, when it is not nil, maps the parts of the left side of each bind
	// of the realm, joined by "/", to the bind. A resolution then looks a path up there,
	// and does not read Binds. A bind there with no right side is no bind.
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
