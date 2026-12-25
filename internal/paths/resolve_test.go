package paths

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// The service of the host, from the design note of service paths. Today a realm of its own serves it under one
// flat name; a part of a path holds no dot, so that name is bsky here.
var today = world{
	"":              {binds: "/bsky=./svc/bsky/read/bsky"},
	"svc/bsky/read": {daemons: "bsky"},
	"a":             {binds: "/bsky"},
}

var model = world{
	"svc/bsky": {daemons: "read"},
	"set":      {binds: "/bsky=./svc/bsky"},
	"one":      {binds: "/bsky/read=./svc/bsky/read"},
}

// The note's guard. The root lends its two models under a path that no bind of
// its own takes: /model is a set of the root's binds.
var guard = world{
	"":               {binds: "/model/anthropic=./svc/ant/anthropic, /model/llama=./svc/llama/llama"},
	"svc/ant":        {daemons: "anthropic"},
	"svc/llama":      {daemons: "llama"},
	"foo":            {binds: "/model"},
	"foo/guard":      {binds: "/model/anthropic", daemons: "budget"},
	"foo/work":       {binds: "/model, /model/anthropic=./guard/budget"},
	"foo/work/below": {binds: "/model"},
	"foo/trusted":    {binds: "/model"},
}

var (
	stopped = guard.with("foo/guard", "/model/anthropic", "budget:stopped")
	removed = guard.with("foo/guard", "/model/anthropic", "")
	noGuard = guard.without("foo/guard")
)

// A lender of a set, and a realm that takes it whole, by one name, and under
// another path.
var sets = world{
	"":            {binds: "/model=./models, /x=./models/a"},
	"models":      {daemons: "a, b:stopped"},
	"models/deep": {daemons: "c"},
	"r":           {binds: "/model, /x, /one=/model/a, /gone=/model/z, /renamed=/model, /lost=/nothing"},
}

// r holds /model and the longer /model/x, and the lender's /model leads to a
// server now.
var (
	shutNow = world{
		"":  {binds: "/model=./o/d, /other=./o/e"},
		"o": {daemons: "d, e"},
		"r": {binds: "/model, /model/x=/other"},
	}
	shutStopped = shutNow.with("o", "", "d:stopped, e")
)

var own = world{
	"bot":       {binds: "own /inbox=./inbox, own /deep=./kid/d", daemons: "inbox"},
	"bot/kid":   {daemons: "d"},
	"bot/asker": {binds: "/in=/inbox, /mine=./me", daemons: ""},
}

// A root with servers that are no daemon: the services of the host's directory
// and of the Linker. The root binds one name to a served name below, and two
// paths below /model.
var host = world{
	"":    {outside: true, binds: "/bsky.read=./svc/bsky.read, /model/a=./svc/a"},
	"svc": {daemons: "bsky.read, a"},
	"r":   {binds: "/task=/sealab.task, /read=/bsky.read, /gone=/model/z, /model"},
	"r/s": {binds: "/task"},
}

// A daemon of o and a realm directly below o have one name.
var twin = world{
	"":    {binds: "/b=./o/r"},
	"o":   {daemons: "r"},
	"o/r": {daemons: "q"},
	"k":   {binds: "/b, /q=/b/q"},
}

// The root binds a path below the served name apple of peers, and there is no
// realm of that name.
var belowOwn = world{
	"":      {binds: "own /cider=./peers/apple/cider"},
	"peers": {daemons: "apple, pear:stopped"},
}

// The server /m/d is inside the set /m, and r binds a path below it.
var inSet = world{
	"":  {binds: "/m=./o, /other=./o/e"},
	"o": {daemons: "d, e"},
	"r": {binds: "/m, /m/d/x=/other"},
}

// The note's project: the root binds the services of atrt below its path, atrt
// takes each set below a shorter name, and atrt/bot takes one path.
var project = world{
	"":                 {binds: "/atrt/bsky/read=./svc/bsky/read/read, /atrt/bsky/account/simhorse=./svc/bsky/account/simhorse"},
	"svc/bsky/read":    {daemons: "read"},
	"svc/bsky/account": {daemons: "simhorse"},
	"atrt":             {binds: "/bsky=/atrt/bsky"},
	"atrt/bot":         {binds: "/bsky/account=/bsky/account/simhorse"},
}

var cases = []struct {
	// says is the sentence of the design that the case holds.
	says              string
	in                world
	realm, path, want string
}{
	{"example, today: a realm serves the service and the root binds it", today, "a", "/bsky", "./svc/bsky/read/bsky"},
	{"example: the root sees ./svc/bsky/read with no bind", model, "", "./svc/bsky/read", "./svc/bsky/read"},
	{"example: --bind /bsky=./svc/bsky lends the set", model, "set", "/bsky/read", "./svc/bsky/read"},
	{"example: --bind /bsky/read lends one", model, "one", "/bsky/read", "./svc/bsky/read"},

	{"example: foo has the given service", guard, "foo", "/model/anthropic", "./svc/ant/anthropic"},
	{"example: foo has the given llama", guard, "foo", "/model/llama", "./svc/llama/llama"},
	{"example: foo/guard has the given service", guard, "foo/guard", "/model/anthropic", "./svc/ant/anthropic"},
	{"example: foo/guard has no llama", guard, "foo/guard", "/model/llama", "not_found"},
	{"example: foo/work has the daemon", guard, "foo/work", "/model/anthropic", "./foo/guard/budget"},
	{"example: foo/work has the given llama", guard, "foo/work", "/model/llama", "./svc/llama/llama"},
	{"example: foo/trusted has the given service", guard, "foo/trusted", "/model/anthropic", "./svc/ant/anthropic"},
	{"example: foo/trusted has the given llama", guard, "foo/trusted", "/model/llama", "./svc/llama/llama"},
	{"example: a realm below foo/work takes the daemon", guard, "foo/work/below", "/model/anthropic", "./foo/guard/budget"},
	{"example, point 8: the daemon is stopped", stopped, "foo/work", "/model/anthropic", "unavailable"},
	{"example, point 8: the daemon is removed", removed, "foo/work", "/model/anthropic", "unavailable"},
	{"example, point 8: the realm foo/guard is removed", noGuard, "foo/work", "/model/anthropic", "unavailable"},
	{"point 8: below, too, a bind names the daemon that is gone", removed, "foo/work/below", "/model/anthropic", "unavailable"},
	{"point 8: no other service takes the place of the one that is gone", stopped, "foo/work", "/model/anthropic/v1", "unavailable"},

	{"point 4: a bind maps a path with everything below it", sets, "r", "/model/deep/c", "./models/deep/c"},
	{"point 4: a name added below the source is lent", sets.with("models", "", "a, new"), "r", "/model/new", "./models/new"},
	{"point 5: the longest left side wins", guard, "foo/work", "/model/anthropic/v1/messages", "./foo/guard/budget v1/messages"},
	{"point 6: the right side takes the place of the left", sets, "r", "/renamed/a", "./models/a"},
	{"point 6: a given name on the right is resolved in the lender", sets, "r", "/one", "./models/a"},
	{"point 6: the rest of the path goes to the server", sets, "r", "/model/a/v1/x", "./models/a v1/x"},
	{"point 6: a local name reads no bind on its way down", sets.with("models/deep", "/e=./c", "c"), "r", "/model/deep/e", "not_found"},
	{"point 8: a stopped daemon", sets, "r", "/model/b", "unavailable"},
	{"point 8: a stopped daemon takes the paths below it", sets, "r", "/model/b/x", "unavailable"},
	{"point 8: a removed daemon that the right side names", sets.with("models", "", "b"), "r", "/x", "unavailable"},
	{"point 8: a removed realm that the right side names", sets.without("models"), "r", "/model/a", "unavailable"},
	{"point 8: no bind matches", sets, "r", "/none", "not_found"},
	{"point 8: below a lent set that does not hold it", sets, "r", "/model/z", "not_found"},
	{"point 8: a service that leaves a set", sets.with("models", "", "b"), "r", "/model/a", "not_found"},
	{"point 8: the same service under a bind that names it", sets.with("models", "", "b"), "r", "/one", "unavailable"},
	{"point 8: a bind names a path that the set does not hold", sets, "r", "/gone", "unavailable"},
	{"point 8: the lender has no bind of the path", sets, "r", "/lost", "unavailable"},
	{"point 8: the lender lost its one bind of the path", guard.with("foo", "", ""), "foo/guard", "/model/anthropic", "unavailable"},
	{"point 8: a set of binds does not hold it", guard, "foo", "/model/none", "not_found"},
	{"brief: a bound path alone that leads to a set", sets, "r", "/model", "not_found"},
	{"brief: a bound path alone that leads to a set of binds", guard, "foo", "/model", "not_found"},

	{"point 5: a longer bind below a server is unavailable", shutNow, "r", "/model/x", "unavailable"},
	{"point 5: the shorter bind reaches the server", shutNow, "r", "/model/x2", "./o/d x2"},
	{"point 5: a longer bind below a stopped daemon", shutStopped, "r", "/model/x", "unavailable"},
	{"point 5: the daemon there is removed, and the longer bind answers again", shutNow.with("o", "", "e"), "r", "/model/x", "./o/e"},

	{"root: a server that is no daemon serves a name", host, "r/s", "/task/Run", "outside sealab.task/Run"},
	{"root: the root's own call of such a name", host, "", "/sealab.task", "outside sealab.task"},
	{"root: a name that the root binds to a served name below", host, "r", "/read", "./svc/bsky.read"},
	{"root: a path that the root binds below is a set", host, "", "/model", "not_found"},
	{"root: a path that the root's set does not hold is served outside", host, "r", "/gone", "outside model/z"},
	{"a part with dots is one part", host, "", "/bsky", "outside bsky"},
	{"point 5: a longer bind below a server inside a set", inSet, "r", "/m/d/x", "unavailable"},
	{"point 5: the set's server answers", inSet, "r", "/m/d/y", "./o/d y"},
	{"point 5: a longer bind below a server that is no daemon", host.with("r", "/g=/git, /g/x=/sealab.task", ""), "r", "/g/x", "unavailable"},

	{"a project: atrt reaches a service of its set", project, "atrt", "/bsky/read", "./svc/bsky/read/read"},
	{"a project: atrt/bot reaches the one path that it takes", project, "atrt/bot", "/bsky/account", "./svc/bsky/account/simhorse"},
	{"a project: atrt/bot takes no other path of the project", project, "atrt/bot", "/bsky/read", "not_found"},

	{"own tasks: a task reaches its realm's daemon through a bind", own, "bot", "/inbox", "./bot/inbox"},
	{"own tasks: and a daemon of a realm below", own, "bot", "/deep/y", "./bot/kid/d y"},
	{"own tasks: a task calls no local name, and a realm below takes the given one", own, "bot/asker", "/in", "./bot/inbox"},
	{"point 3: a realm sees its local names with no bind", own, "bot", "./kid/d", "./bot/kid/d"},
	{"point 3: a local name that is not there", own, "bot", "./kid/none", "not_found"},
	{"point 3: a local name of a realm alone", own, "bot", "./kid", "not_found"},

	{"a local path goes on below a served name", belowOwn, "", "/cider/v1", "./peers/apple cider/v1"},
	{"a local path that goes on below a stopped daemon", belowOwn, "", "./peers/pear/x", "unavailable"},
	{"point 3: ./KID/REST is ./REST of the realm KID, beside a daemon of that name", twin, "", "./o/r/q", "./o/r/q"},
	{"point 3: ./NAME is the daemon, beside a realm of that name", twin, "", "./o/r", "./o/r"},
	{"point 6: the daemon that the right side ends at takes what a bind below adds", twin, "k", "/b/q", "./o/r q"},
	{"point 6: and takes it under a bind that names it", twin, "k", "/q", "./o/r q"},
}

func TestResolve(t *testing.T) {
	for _, c := range cases {
		t.Run(c.says, func(t *testing.T) {
			t.Logf("realm %q | binds %q | path %s | answer %s", c.realm, c.in[c.realm].binds, c.path, c.want)
			got := Resolve(c.in.tree(t), names(c.realm), path(t, c.path))
			if show(got) != c.want {
				t.Errorf("Resolve(%q, %s) = %s (%s), want %s", c.realm, c.path, show(got), got.Reason, c.want)
			}
			if got.Kind != Server && got.Kind != Outside && got.Reason == "" {
				t.Error("the answer gives no reason")
			}
		})
	}
}

// A call of a realm that the tree does not have, and binds that no check
// passes, have an answer: a given right side of a realm's own bind, and of a
// bind of the root, would lead round.
func TestResolveEndsOnATreeThatNoCheckPasses(t *testing.T) {
	for _, c := range []struct {
		in    world
		realm string
		want  string
	}{
		{world{"r": {binds: "own /a"}}, "r", "unavailable"},
		{world{"": {binds: "/a"}}, "", "unavailable"},
		{world{}, "r", "not_found"},
	} {
		if got := Resolve(c.in.tree(t), names(c.realm), path(t, "/a")); show(got) != c.want {
			t.Errorf("%v: Resolve = %s, want %s", c.in, show(got), c.want)
		}
	}
}

func TestExplain(t *testing.T) {
	for _, c := range []struct {
		says              string
		in                world
		realm, path, want string
		steps             []string
	}{
		{"a path that reaches a server", guard, "foo/guard", "/model/anthropic/v1", "./svc/ant/anthropic v1", []string{
			"foo/guard: /model/anthropic=/model/anthropic -> /model/anthropic/v1",
			"foo: /model=/model -> /model/anthropic/v1",
			": /model/anthropic=./svc/ant/anthropic -> ./svc/ant/anthropic/v1",
		}},
		{"a stopped daemon", stopped, "foo/work", "/model/anthropic", "unavailable", []string{
			"foo/work: /model/anthropic=./guard/budget -> ./guard/budget",
		}},
		// A longer bind below a server answers before walk takes it.
		{"a longer bind below a server", shutNow, "r", "/model/x", "unavailable", nil},
		{"a longer bind below a server above the realm that asks", shutNow.with("r/s", "/model", ""), "r/s", "/model/x", "unavailable", []string{
			"r/s: /model=/model -> /model/x",
		}},
		{"a name that a set does not hold", sets, "r", "/model/z", "not_found", []string{
			"r: /model=/model -> /model/z",
			": /model=./models -> ./models/z",
		}},
	} {
		t.Run(c.says, func(t *testing.T) {
			steps, got := Explain(c.in.tree(t), names(c.realm), path(t, c.path))
			var lines []string
			for _, s := range steps {
				lines = append(lines, fmt.Sprintf("%s: %s=%s -> %s", strings.Join(s.Realm, "/"), s.Bind.Left, s.Bind.Right, s.Path))
			}
			if !slices.Equal(lines, c.steps) {
				t.Errorf("steps are\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(c.steps, "\n"))
			}
			if show(got) != c.want {
				t.Errorf("the answer is %s, want %s", show(got), c.want)
			}
		})
	}
}

func TestParse(t *testing.T) {
	// A part is a name of a realm, of a daemon or of a service, whatever its
	// length. A dot has no meaning: no part is split at one.
	long := strings.Repeat("a", 64)
	for _, s := range []string{"/a", "/a/b-2", "./a", "./a/b", "/a.b", "./a/b.c_D", "/A", "/" + long} {
		p, err := Parse(s)
		if err != nil || p.String() != s || p.Local() != strings.HasPrefix(s, "./") {
			t.Errorf("Parse(%q) = %q, local %t, %v", s, p, p.Local(), err)
		}
	}
	for _, s := range []string{"", "/", "./", ".", "a", "a/b", "//a", "/a/", "/a//b", "./a/", "/.", "/..", "./..", "/.a", "/1", "/-a", "/_a", "/a b", "/a@b", "/a:b", "/a=b"} {
		if p, err := Parse(s); err == nil {
			t.Errorf("Parse(%q) = %q, want an error", s, p)
		}
	}
}

// A bind of ByLeft with no right side is no bind.
func TestABindOfByLeftWithNoRightSideIsNoBind(t *testing.T) {
	root := &Realm{Outside: true, ByLeft: map[string]Bind{"a": {Left: path(t, "/a")}}}
	if got := Resolve(root, nil, path(t, "/a")); show(got) != "outside a" {
		t.Errorf("Resolve = %s", show(got))
	}
}
