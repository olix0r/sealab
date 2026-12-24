package paths

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// A world is a tree of realms as text, each realm under its name from the root,
// "" for the root itself. The binds of a realm are a list with commas: "L=R"
// lends R of the maker as L, "L" lends L under itself, and "own L=R" is a bind
// that the realm made. A daemon is its name, with ":stopped" when it is stopped.
// With outside, servers that are no daemon serve the realm's other given paths.
type world map[string]struct {
	binds, daemons string
	outside        bool
}

// with returns a copy of w with the realm name set.
func (w world) with(name, binds, daemons string) world {
	out := maps.Clone(w)
	n := out[name]
	n.binds, n.daemons = binds, daemons
	out[name] = n
	return out
}

// without returns a copy of w with no realm at name or below it.
func (w world) without(name string) world {
	out := maps.Clone(w)
	for n := range w {
		if n == name || strings.HasPrefix(n, name+"/") {
			delete(out, n)
		}
	}
	return out
}

func names(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, "/")
}

func list(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ", ")
}

func path(t testing.TB, s string) Path {
	t.Helper()
	p, err := Parse(s)
	if err != nil {
		t.Fatalf("Parse(%q): %v", s, err)
	}
	return p
}

func bind(t testing.TB, s string) Bind {
	t.Helper()
	s, own := strings.CutPrefix(s, "own ")
	left, right, two := strings.Cut(s, "=")
	if !two {
		right = left
	}
	return Bind{Left: path(t, left), Right: path(t, right), Own: own}
}

func (w world) tree(t testing.TB) *Realm {
	t.Helper()
	root := &Realm{}
	for _, name := range slices.Sorted(maps.Keys(w)) {
		r := root
		for _, part := range names(name) {
			if r.Realms == nil {
				r.Realms = map[string]*Realm{}
			}
			if r.Realms[part] == nil {
				r.Realms[part] = &Realm{}
			}
			r = r.Realms[part]
		}
		r.Outside = w[name].outside
		for _, b := range list(w[name].binds) {
			r.Binds = append(r.Binds, bind(t, b))
		}
		for _, d := range list(w[name].daemons) {
			n, stopped := strings.CutSuffix(d, ":stopped")
			r.Daemons = append(r.Daemons, Daemon{Name: n, Stopped: stopped})
		}
	}
	return root
}

// show writes an answer as the tables give it: "unavailable", "not_found",
// "outside" with the path after a space, or "./REALM/DAEMON" with the rest of
// the path after a space.
func show(a Answer) string {
	switch a.Kind {
	case Unavailable:
		return "unavailable"
	case NotFound:
		return "not_found"
	case Outside:
		return "outside " + strings.Join(a.Rest, "/")
	}
	s := "./" + strings.Join(append(slices.Clone(a.Realm), a.Daemon), "/")
	if len(a.Rest) > 0 {
		s += " " + strings.Join(a.Rest, "/")
	}
	return s
}
