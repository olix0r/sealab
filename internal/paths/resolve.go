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
	// Reason says why there is no server. It is for a log: it may name what is
	// above the realm that asked, which that realm does not see.
	Reason string
	// server is set when the path leads to a server: a daemon, serving or
	// stopped, or a server that is no daemon.
	server bool
}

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
	return walk(root, realm, p, true)
}

// serverAbove returns a path above left that the binds lead to a server or
// below one. A stopped daemon counts, so that a stop and a start of a daemon
// change no answer of Check. The path need not be a left side: a set may hold
// the server.
func serverAbove(root *Realm, realm []string, left Path) (Path, bool) {
	for n := 1; n < len(left.parts); n++ {
		above := Path{parts: left.parts[:n]}
		if _, a := walk(root, realm, above, false); a.server {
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
// refuseBelowServer set, a longer bind below a server answers unavailable.
func walk(root *Realm, realm []string, p Path, refuseBelowServer bool) ([]Step, Answer) {
	chain, ok := line(root, realm)
	if !ok {
		return nil, none("the tree has no realm %q", strings.Join(realm, "/"))
	}
	steps := make([]Step, 0, len(realm)+1)
	at, parts := len(realm), p.parts
	// named counts the parts of the path that the binds so far name. What is
	// missing among them is gone, and the path is unavailable. What is missing
	// below them is not in a set, and the path is not found.
	named := 0
	for local := p.local; !local; {
		b, ok := longest(chain[at].Binds, parts)
		if !ok {
			if chain[at].Outside && !slices.ContainsFunc(chain[at].Binds, func(b Bind) bool { return under(b.Left.parts, parts) }) {
				return steps, Answer{Kind: Outside, Realm: realm[:at:at], Rest: parts, server: true}
			}
			// The lender has the named path as a set when it has a bind below
			// it.
			if named > 0 && !slices.ContainsFunc(chain[at].Binds, func(b Bind) bool { return under(b.Left.parts, parts[:named]) }) {
				return steps, unavailable("the realm %q has no bind of %s", strings.Join(realm[:at], "/"), Path{parts: parts[:named]})
			}
			return steps, none("no bind of the realm %q holds %s", strings.Join(realm[:at], "/"), Path{parts: parts})
		}
		// A set can gain a server below which a realm holds a longer bind. The
		// path is then unavailable: the longer bind does not hide the server,
		// and the server does not take the path. A removal of that server's
		// daemon lets the longer bind answer again: the tree does not tell a
		// removed daemon from a removed set, and a removed set must not shut a
		// longer bind.
		if refuseBelowServer {
			if above, ok := serverAbove(root, realm[:at], b.Left); ok {
				return steps, unavailable("the realm %q binds %s below %s, which leads to a server and is no set", strings.Join(realm[:at], "/"), b.Left, above)
			}
		}
		// A given right side needs a realm above, and a bind of the maker. No
		// tree that passes Check has another, which could lead round.
		if !b.Right.local && (b.Own || at == 0) {
			return steps, unavailable("the bind of %s has a given right side and no realm above to lend it", b.Left)
		}
		named = len(b.Right.parts) + max(0, named-len(b.Left.parts))
		// The parts of a path never change, so a path with no rest shares
		// those of the right side.
		if rest := parts[len(b.Left.parts):]; len(rest) > 0 {
			parts = slices.Concat(b.Right.parts, rest)
		} else {
			parts = slices.Clip(b.Right.parts)
		}
		local = b.Right.local
		steps = append(steps, Step{Realm: realm[:at:at], Bind: b, Path: Path{local: local, parts: parts}})
		if !b.Own && at > 0 {
			at--
		}
	}
	r, where := chain[at], slices.Clone(realm[:at])
	for i, name := range parts {
		if d, ok := r.daemon(name); ok {
			if d.Stopped {
				a := unavailable("the daemon %s of the realm %q is stopped", name, strings.Join(where, "/"))
				a.server = true
				return steps, a
			}
			return steps, Answer{Kind: Server, Realm: where, Daemon: name, Rest: slices.Clone(parts[i+1:]), server: true}
		}
		if r = r.Realms[name]; r == nil {
			if i < named {
				return steps, unavailable("the realm %q has no daemon or realm %s", strings.Join(where, "/"), name)
			}
			return steps, none("the realm %q has no daemon or realm %s", strings.Join(where, "/"), name)
		}
		where = append(where, name)
	}
	return steps, none("%q is a set, and no server", strings.Join(where, "/"))
}

// longest returns the bind with the longest left side that parts is under.
func longest(binds []Bind, parts []string) (out Bind, ok bool) {
	// Every resolution scans the binds, so the scan copies only what it
	// takes.
	for i := range binds {
		if b := &binds[i]; under(parts, b.Left.parts) && len(b.Left.parts) > len(out.Left.parts) {
			out, ok = *b, true
		}
	}
	return out, ok
}
