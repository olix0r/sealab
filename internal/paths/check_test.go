package paths

import (
	"strings"
	"testing"
)

var checks = []struct {
	says  string
	in    world
	realm string
	// want is a part of the error, or empty for a realm that passes.
	want string
}{
	{"the guard: a longer left side below a set of binds", guard, "foo/work", ""},
	{"point 4: a local and a given right side", model.with("r", "/a=./k, /b=/c", ""), "r", ""},
	{"point 4: the left side is a given name", model.with("r", "./a=./k", ""), "r", "left side"},
	{"the root's binds have local right sides alone", world{"": {binds: "/a=/b"}}, "", "root"},
	{"brief: no two binds with one left side", model.with("r", "/a=./k, /a=./l", ""), "r", "two binds"},
	{"point 5: a longer left side below a set", sets.with("r", "/model, /model/a=/x", ""), "r", ""},
	{"point 5: a bind below a bind that leads to a server", sets.with("r", "/x, /x/y=/model", ""), "r", "leads to a server"},
	{"point 5: in either order", sets.with("r", "/x/y=/model, /x", ""), "r", "leads to a server"},
	{"point 5: the server is stopped", sets.with("r", "/s=/model/b, /s/y=/model", ""), "r", "leads to a server"},
	{"point 5: its removal would give a server of the set that path", sets.with("r", "/model, /model/a/v1=/x", ""), "r", "leads to a server"},
	{"point 5: below a server that is no daemon", host.with("r", "/g=/git, /g/x=/sealab.task", ""), "r", "leads to a server"},
	{"point 5: one name of a set from another source", sets.with("r", "/model, /model/a=/x", ""), "r", ""},
	{"point 5: below a bind that leads to nothing", sets.with("r", "/lost=/nothing, /lost/y=/model", ""), "r", ""},
	{"own tasks: a local right side", own, "bot", ""},
	{"own tasks: a given right side", own.with("bot", "own /a=/b", ""), "bot", "local right side"},
	{"own tasks: no left side of another bind", own.with("bot", "/a=./k, own /a=./l", ""), "bot", "two binds"},
	{"own tasks: not below a maker's bind, a set included", own.with("bot", "/a=./k, own /a/b=./l", ""), "bot", "meets"},
	{"own tasks: not above a maker's bind", own.with("bot", "/a/b=./k, own /a=./l", ""), "bot", "meets"},
	{"own tasks: not below an own bind", own.with("bot", "own /a=./k, own /a/b=./l", ""), "bot", "meets"},
	{"own tasks: not above an own bind", own.with("bot", "own /a/b=./k, own /a=./l", ""), "bot", "meets"},
	{"own tasks: a maker's bind that meets an own bind, below", own.with("bot", "own /a=./k, /a/b=./l", ""), "bot", "meets"},
	{"own tasks: a maker's bind that meets an own bind, above", own.with("bot", "own /a/b=./k, /a=./l", ""), "bot", "meets"},
	{"own tasks: two paths beside each other", own.with("bot", "own /a/b=./k, /a/c=./l", ""), "bot", ""},
	{"point 3: no daemon has the name of a realm directly below", own.with("bot", "", "kid"), "bot", "realm directly below"},
	{"point 3: no two daemons have one name", own.with("bot", "", "d, d:stopped"), "bot", "two daemons"},
	{"a realm that the tree does not have", own, "nobody", "no realm"},
}

func TestCheck(t *testing.T) {
	for _, c := range checks {
		t.Run(c.says, func(t *testing.T) {
			err := Check(c.in.tree(t), names(c.realm))
			switch {
			case c.want == "" && err != nil:
				t.Errorf("Check(%q) = %v, want no error", c.realm, err)
			case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
				t.Errorf("Check(%q) = %v, want an error with %q", c.realm, err, c.want)
			}
		})
	}
}

// A tree is plain data, so a bind can lack a side.
func TestCheckRefusesABindWithNoPath(t *testing.T) {
	for _, b := range []Bind{{Right: path(t, "./a")}, {Left: path(t, "/a")}} {
		if err := Check(&Realm{Binds: []Bind{b}}, nil); err == nil {
			t.Errorf("Check passes the bind of %q to %q", b.Left.parts, b.Right.parts)
		}
	}
}

// The check passes each realm of the examples, with a daemon there, stopped and
// removed.
func TestCheckPassesTheExamples(t *testing.T) {
	for _, w := range []world{today, model, guard, stopped, removed, noGuard, own} {
		root := w.tree(t)
		for _, name := range realmsOf(root, nil) {
			if err := Check(root, name); err != nil {
				t.Errorf("Check(%q) = %v", strings.Join(name, "/"), err)
			}
		}
	}
}
