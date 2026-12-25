package paths

import (
	"fmt"
	"slices"
	"strings"
)

// Kind says what a path leads to.
type Kind int

const (
	// NotFound is the answer when no bind matches, or when a set does not
	// hold the path.
	NotFound Kind = iota
	// Unavailable is the answer when a bind matched and leads to nothing.
	Unavailable
	// Server is the answer when a daemon serves the path.
	Server
	// Outside is the answer when the path leads to a server that is no daemon,
	// if there is one: see Realm.Outside.
	Outside
)

// Answer is what a path leads to.
type Answer struct {
	Kind Kind
	// Realm, Daemon and Rest are set when Kind is Server: the names of the
	// server's realm from the root, the daemon, and the rest of the path for
	// it. When Kind is Outside, Realm is the realm that has the server, and
	// Rest is the whole path there.
	Realm  []string
	Daemon string
	Rest   []string
	// Stopped says that Kind is Unavailable because the path reaches a stopped
	// daemon. Rest is then what follows its name in the path.
	Stopped bool
	// Reason says why there is no server. It is for a log: it may name what is
	// above the realm that asked, which that realm does not see.
	Reason string
	// server is set when the path leads to a server: a daemon, serving or
	// stopped, or a server that is no daemon.
	server bool
}

// InSet reports whether the path, of an Outside answer, is below a set of the
// realm that the answer names, where no server serves it.
func (a Answer) InSet() bool { return a.Kind == Outside && !a.server }

// Step is one bind that the resolution took. Its slices, and those of an
// Answer, share memory with the tree and with the realm that was asked, and
// the reader does not change them.
type Step struct {
	// Realm is the realm that holds Bind, as its names from the root.
	Realm []string
	Bind  Bind
	// Path is the path after the step: a path of the lender.
	Path Path
}

// Resolve gives what the path p of the realm whose names from the root are
// realm leads to.
func Resolve(root *Realm, realm []string, p Path) Answer {
	_, a := Explain(root, realm, p)
	return a
}

// Explain is Resolve with each step that it takes.
func Explain(root *Realm, realm []string, p Path) ([]Step, Answer) {
	l, ok := NewLine(root, realm)
	if !ok {
		return nil, none("the tree has no realm %q", strings.Join(realm, "/"))
	}
	steps := make([]Step, 0, len(realm)+1)
	a := walk(l, p, true, func(s Step) bool {
		steps = append(steps, s)
		return true
	})
	return steps, a
}

// Line is the realms of a tree from the root down to one realm, for a caller
// that follows many paths of that realm.
type Line struct {
	realm []string
	chain []*Realm
}

// NewLine returns the Line of the realm whose names from the root are realm, or
// false when the tree does not have it.
func NewLine(root *Realm, realm []string) (Line, bool) {
	chain, ok := line(root, realm)
	return Line{realm: realm, chain: chain}, ok
}

// Follow gives to step each step that Explain takes for the path p of the
// realm, in order, until step returns false. It makes no list of them and finds
// no realm again, so a caller that resolves many paths does not pay for either.
func (l Line) Follow(p Path, step func(Step) bool) {
	walk(l, p, true, step)
}

// serverAbove returns a path above left that the binds lead to a server or
// below one. A stopped daemon counts, so that a stop and a start of a daemon
// change no answer of Check. The path need not be a left side: a set may hold
// the server.
func serverAbove(l Line, left Path) (Path, bool) {
	for n := 1; n < len(left.parts); n++ {
		above := Path{parts: left.parts[:n]}
		if a := walk(l, above, false, nil); a.server {
			return above, true
		}
	}
	return Path{}, false
}

func none(format string, args ...any) Answer {
	return Answer{Kind: NotFound, Reason: fmt.Sprintf(format, args...)}
}

func unavailable(format string, args ...any) Answer {
	return Answer{Kind: Unavailable, Reason: fmt.Sprintf(format, args...)}
}

// walk follows the binds from the realm up, and then the names of the realms
// down. Each given right side goes one realm up, so it ends. With
// refuseBelowServer set, a longer bind below a server answers unavailable. A
// step that is not nil gets each step, and ends the walk with no answer when it
// returns false.
func walk(l Line, p Path, refuseBelowServer bool, step func(Step) bool) Answer {
	chain, realm := l.chain, l.realm
	at, parts := len(realm), p.parts
	// named counts the parts of the path that the binds so far name. What is
	// missing among them is gone, and the path is unavailable. What is missing
	// below them is not in a set, and the path is not found.
	named := 0
	// spelled counts the parts that the local right side of the last step
	// writes, or all of a local p. The count leaves out what a longer bind
	// below adds, so a realm below reaches the server that the holder of the
	// local path reaches.
	spelled := len(p.parts)
	for local := p.local; !local; {
		b, ok := chain[at].longest(parts)
		if !ok {
			if r := chain[at]; r.Outside && !r.holds(parts) {
				// A path in a set is no server. It is left to the reader only
				// when the binds name all of it.
				if inSet := r.inSet(parts); !inSet || len(parts) <= named {
					return Answer{Kind: Outside, Realm: realm[:at:at], Rest: parts, server: !inSet}
				}
			}
			// The lender has the named path as a set when it has a bind below
			// it.
			if named > 0 && !chain[at].holds(parts[:named]) {
				return unavailable("the realm %q has no bind of %s", strings.Join(realm[:at], "/"), Path{parts: parts[:named]})
			}
			return none("no bind of the realm %q holds %s", strings.Join(realm[:at], "/"), Path{parts: parts})
		}
		// A set can gain a server below which a realm holds a longer bind. The
		// path is then unavailable: the longer bind does not hide the server,
		// and the server does not take the path. A removal of that server's
		// daemon lets the longer bind answer again: the tree does not tell a
		// removed daemon from a removed set, and a removed set must not shut a
		// longer bind.
		if refuseBelowServer {
			if above, ok := serverAbove(Line{realm: realm[:at], chain: chain[:at+1]}, b.Left); ok {
				return unavailable("the realm %q binds %s below %s, which leads to a server and is no set", strings.Join(realm[:at], "/"), b.Left, above)
			}
		}
		// A given right side needs a realm above, and a bind of the maker. No
		// tree that passes Check has another, which could lead round.
		if !b.Right.local && (b.Own || at == 0) {
			return unavailable("the bind of %s has a given right side and no realm above to lend it", b.Left)
		}
		named = len(b.Right.parts) + max(0, named-len(b.Left.parts))
		spelled = len(b.Right.parts)
		// The parts of a path never change, so a path with no rest shares
		// those of the right side.
		if rest := parts[len(b.Left.parts):]; len(rest) > 0 {
			parts = slices.Concat(b.Right.parts, rest)
		} else {
			parts = slices.Clip(b.Right.parts)
		}
		local = b.Right.local
		if step != nil && !step(Step{Realm: realm[:at:at], Bind: b, Path: Path{local: local, parts: parts}}) {
			return Answer{}
		}
		if !b.Own && at > 0 {
			at--
		}
	}
	r, where := chain[at], slices.Clone(realm[:at])
	for i, name := range parts {
		// Before the last spelled part, a realm comes before a daemon of the
		// same name: ./KID/REST is ./REST of KID. From that part on, the daemon
		// comes first. A daemon takes the path, with the rest, also before the
		// last spelled part when no realm has its name: a local path can go on
		// below a server.
		if d, ok := r.daemon(name); ok && (i >= spelled-1 || r.Realms[name] == nil) {
			if d.Stopped {
				a := unavailable("the daemon %s of the realm %q is stopped", name, strings.Join(where, "/"))
				a.server, a.Stopped, a.Rest = true, true, slices.Clone(parts[i+1:])
				return a
			}
			return Answer{Kind: Server, Realm: where, Daemon: name, Rest: slices.Clone(parts[i+1:]), server: true}
		}
		if r = r.Realms[name]; r == nil {
			if i < named {
				return unavailable("the realm %q has no daemon or realm %s", strings.Join(where, "/"), name)
			}
			return none("the realm %q has no daemon or realm %s", strings.Join(where, "/"), name)
		}
		where = append(where, name)
	}
	return none("%q is a set, and no server", strings.Join(where, "/"))
}

// inSet reports whether parts are below a set of r: a bind is below their first
// part, and no server that is no daemon has its name.
func (r *Realm) inSet(parts []string) bool {
	return len(parts) > 1 && r.holds(parts[:1]) && (r.Has == nil || !r.Has(parts[0]))
}

// holds reports whether a bind of r has a left side at parts or below them.
func (r *Realm) holds(parts []string) bool {
	if r.ByLeft != nil {
		at := strings.Join(parts, "/")
		for left, b := range r.ByLeft {
			if len(b.Right.parts) > 0 && len(left) >= len(at) && left[:len(at)] == at && (len(left) == len(at) || left[len(at)] == '/') {
				return true
			}
		}
		return false
	}
	return slices.ContainsFunc(r.Binds, func(b Bind) bool { return under(b.Left.parts, parts) })
}

// longest returns the bind of r with the longest left side that parts is under.
func (r *Realm) longest(parts []string) (out Bind, ok bool) {
	if r.ByLeft != nil {
		// A call of an endpoint has more parts than any left side, so the
		// lookup cuts the joined path and joins it once.
		for at := strings.Join(parts, "/"); ; {
			if b, ok := r.ByLeft[at]; ok && len(b.Right.parts) > 0 {
				return b, true
			}
			i := strings.LastIndexByte(at, '/')
			if i < 0 {
				return Bind{}, false
			}
			at = at[:i]
		}
	}
	// Every resolution scans the binds, so the scan copies only what it
	// takes.
	for i := range r.Binds {
		if b := &r.Binds[i]; under(parts, b.Left.parts) && len(b.Left.parts) > len(out.Left.parts) {
			out, ok = *b, true
		}
	}
	return out, ok
}
