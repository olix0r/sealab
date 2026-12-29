package linker

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/paths"
)

// The answer to a call is the answer of paths.Resolve over the same tree, for
// each name of each realm: a tree of three levels with served names, names of
// the host and a name of the system. A realm resolves its names by no other
// rule.
func TestACallAnswersAsPathsResolvesTheSameTree(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	c := newNamed(t, root, `{"name":"a/b/c"}`)
	deep := callOK(t, root, taskSvc+"/NewDaemon", `{"name":"out","realm":"a/b/c","image":"img","args":["run"]}`)["id"].(string)
	f.restart(t, map[string]map[string]any{
		f.daemon: {"serve": []string{"inbox"}},
		deep:     {"serve": []string{"out.box"}},
		f.a: {
			"services": map[string]string{serviceA: serviceA, "test.B": "test.B", RealmService: RealmService},
			"own":      map[string]string{"bot": "b/inbox", "far": "b/c/out.box"},
		},
		f.b: {"services": map[string]string{"mail": "bot", "test.B": serviceA, RealmService: RealmService}},
		c:   {"services": map[string]string{"mail": "mail", "in": "inbox", "test.A": "test.B", RealmService: RealmService}},
	})
	root = rootCaller(f.l)
	for name, daemon := range map[string]string{"inbox": f.daemon, "out.box": deep} {
		f.bind(t, daemon, name, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, "served "+name)
		}))
	}
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/top":"./a/b/inbox"}}`)
	newNamed(t, root, `{"name":"d","bind":{"/top":"/top","/gone":"/test.B"}}`)

	bind := func(left, right string) paths.Bind {
		b := paths.Bind{Left: parsePath(left), Right: parsePath(right)}
		b.Own = b.Right.Local()
		return b
	}
	tree := &paths.Realm{
		Outside: true,
		Binds:   []paths.Bind{bind("/top", "./a/b/inbox")},
		Realms: map[string]*paths.Realm{
			"d": {Binds: []paths.Bind{bind("/top", "/top"), bind("/gone", "/test.B")}},
			"a": {
				Binds: []paths.Bind{
					bind("/test.A", "/test.A"), bind("/test.B", "/test.B"), bind("/sealab.realm", "/sealab.realm"),
					bind("/bot", "./b/inbox"), bind("/far", "./b/c/out.box"),
				},
				Realms: map[string]*paths.Realm{"b": {
					Binds: []paths.Bind{
						bind("/mail", "/bot"), bind("/test.B", "/test.A"), bind("/sealab.realm", "/sealab.realm"),
						bind("/inbox", "./inbox"),
					},
					Daemons: []paths.Daemon{{Name: "inbox"}},
					Realms: map[string]*paths.Realm{"c": {
						Binds: []paths.Bind{
							bind("/mail", "/mail"), bind("/in", "/inbox"), bind("/test.A", "/test.B"), bind("/sealab.realm", "/sealab.realm"),
							bind("/out.box", "./out.box"),
						},
						Daemons: []paths.Daemon{{Name: "out.box"}},
					}},
				}},
			},
		},
	}
	// The host loses test.B, so a name that leads there is held and
	// unavailable.
	f.l.host.(*fakeHost).put("test.B", nil)
	// of is the answer that the package gives, as a call of a realm would
	// show it. The root holds no name of a server that is not there.
	of := func(a paths.Answer, isRoot bool) string {
		switch a.Kind {
		case paths.Server:
			return "served " + a.Daemon
		case paths.Unavailable:
			return "unavailable"
		case paths.Outside:
			switch name := a.Rest[0]; name {
			case RealmService:
				return "system"
			case serviceA:
				return "host " + name
			case "test.B":
				if !isRoot {
					return "unavailable"
				}
			}
		}
		return "not_found"
	}
	shown := func(call caller, name string) string {
		method := "/Call"
		if name == RealmService {
			method = "/List"
		}
		a := mustCall(t, call, "POST", "/"+name+method, `{}`)
		switch {
		case a.status == http.StatusNotFound:
			return "not_found"
		case a.status == http.StatusServiceUnavailable:
			return "unavailable"
		case strings.HasPrefix(string(a.body), "served "):
			return string(a.body)
		case name == RealmService || strings.Contains(string(a.body), `"realms"`):
			return "system"
		}
		return "host " + strings.Split(pathSeen(t, a), "/")[1]
	}
	for _, realm := range []string{"", "a", "a/b", "a/b/c", "d"} {
		call, at := root, []string(nil)
		if realm != "" {
			id := spawnIn(t, root, `{"realm":"`+realm+`","image":"img"}`)
			call, at = socketCaller(socketOf(f.dir, id)), strings.Split(realm, "/")
		}
		for _, name := range []string{serviceA, "test.B", RealmService, "top", "bot", "far", "mail", "inbox", "in", "out.box", "gone", "none"} {
			want := of(paths.Resolve(tree, at, parsePath("/"+name)), realm == "")
			if got := shown(call, name); got != want {
				t.Errorf("the call of %s by %q answers %q, and paths.Resolve gives %q", name, realm, got, want)
			}
		}
	}
}

// A realm that is being removed can bind a name that a realm above holds no
// longer, since no check reads such a realm. The name is then a name of that
// realm that nothing serves, and not a service of the host.
func TestANameThatARealmAboveDroppedIsANameOfThatRealm(t *testing.T) {
	root := newHeldSet(nil, heldWords{}).of(RootRealm, nil)
	a := newHeldSet(nil, heldWords{}).of("a", root)
	b := newHeldSet(map[string]paths.Bind{"x": lentBind("x", "y")}, heldWords{}).of("b", a)
	c := newHeldSet(map[string]paths.Bind{"z": lentBind("z", "x")}, heldWords{}).of("c", b)
	for _, x := range []struct {
		h    *heldSet
		name string
	}{{b, "x"}, {c, "z"}} {
		if got, want := x.h.tree().route(x.name).target(), token("a", "y"); got != want {
			t.Errorf("%s leads to %q, want %q", x.name, got, want)
		}
	}
}

// A call goes down to the daemon that paths.Resolve names, and a Bind takes an
// inward name whose source paths.Resolve finds. The Linker finds neither by a
// second way: with another answer of the package, it does what that answer
// says.
func TestTheWayDownIsTheAnswerOfPaths(t *testing.T) {
	f := newServeFixture(t)
	second := callOK(t, rootCaller(f.l), taskSvc+"/NewDaemon", `{"name":"second","realm":"a/b","image":"img","args":["run"]}`)["id"].(string)
	above := callOK(t, rootCaller(f.l), taskSvc+"/NewDaemon", `{"name":"above","realm":"a","image":"img","args":["run"]}`)["id"].(string)
	f.restart(t, map[string]map[string]any{
		f.daemon: {"serve": []string{"inbox"}},
		second:   {"serve": []string{"other"}},
		above:    {"serve": []string{"inbox"}},
		f.a: {
			"services": map[string]string{serviceA: serviceA},
			"own":      map[string]string{"bot": "b/inbox"},
		},
	})
	for _, d := range []struct{ daemon, name, body string }{
		{f.daemon, "inbox", "served inbox"},
		{second, "other", "served other"},
		{above, "inbox", "served above"},
	} {
		f.bind(t, d.daemon, d.name, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, d.body)
		}))
	}
	root := rootCaller(f.l)
	call := socketCaller(socketOf(f.dir, spawnIn(t, root, `{"realm":"a","image":"img"}`)))
	answers := func(change func(*paths.Answer)) {
		f.l.mu.Lock()
		defer f.l.mu.Unlock()
		f.l.resolve = func(tree *paths.Realm, realm []string, p paths.Path) paths.Answer {
			a := paths.Resolve(tree, realm, p)
			change(&a)
			return a
		}
	}
	bot := func() (int, string) {
		a := mustCall(t, call, "POST", "/bot/Call", `{}`)
		return a.status, string(a.body)
	}

	if status, body := bot(); status != http.StatusOK || body != "served inbox" {
		t.Fatalf("the call of bot answers %d %q", status, body)
	}
	answers(func(a *paths.Answer) { a.Daemon = "other" })
	if status, body := bot(); status != http.StatusOK || body != "served other" {
		t.Errorf("paths.Resolve names the daemon other, and the call answers %d %q", status, body)
	}
	// No realm in the answer is the realm that asks, which is a.
	answers(func(a *paths.Answer) { a.Realm = nil })
	if status, body := bot(); status != http.StatusOK || body != "served above" {
		t.Errorf("paths.Resolve names the realm a, and the call answers %d %q", status, body)
	}
	answers(func(a *paths.Answer) { *a = paths.Answer{Kind: paths.NotFound} })
	if status, body := bot(); status != http.StatusServiceUnavailable {
		t.Errorf("paths.Resolve names no daemon, and the call answers %d %q", status, body)
	}
	if a := mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"a","bind":{"/more":"./b/other"}}`); a.status != http.StatusNotFound {
		t.Errorf("paths.Resolve finds no source, and Bind answers %d %s", a.status, a.body)
	}
}

// The member to of a listing is the name that the base holds, which the bind of
// the realm directly below the base gives. It is empty for a name that a realm
// at the base or above it, below the root, serves, holds inward or lacks.
func TestLentIsTheNameThatTheBaseHolds(t *testing.T) {
	root := newHeldSet(nil, heldWords{}).of(RootRealm, nil)
	a := newHeldSet(map[string]paths.Bind{"y": lentBind("y", "y"), "k": lentBind("k", "k")}, heldWords{}).of("a", root)
	b := newHeldSet(map[string]paths.Bind{"x": lentBind("x", "y"), "o": ownBind("o", ""), "r2": lentBind("r2", "gone")}, heldWords{}).of("b", a)
	c := newHeldSet(map[string]paths.Bind{"z": lentBind("z", "x"), "w": lentBind("w", "o"), "q": lentBind("q", "gone"), "r": lentBind("r", "r2")}, heldWords{}).of("c", b)
	d := newHeldSet(map[string]paths.Bind{"z": lentBind("z", "o"), "again": lentBind("again", "x")}, heldWords{}).of("d", b)
	// e lends the name x as b does, from another source.
	e := newHeldSet(map[string]paths.Bind{"x": lentBind("x", "k")}, heldWords{}).of("e", a)
	g := newHeldSet(map[string]paths.Bind{"z": lentBind("z", "x")}, heldWords{}).of("g", e)
	// A listing has one memo for its base, across names and realms.
	memos := [3]map[string]map[string]string{{}, {}, {}}
	for _, x := range []struct {
		h    *heldSet
		name string
		want [3]string
	}{
		{c, "z", [3]string{"y", "y", "x"}},
		// b serves it, c holds it from b.
		{c, "w", [3]string{"", "", ""}},
		// b lacks it.
		{c, "q", [3]string{"", "", ""}},
		// a lacks it.
		{c, "r", [3]string{"", "", ""}},
		// d holds what c holds, under other names, and the other way round.
		{d, "z", [3]string{"", "", ""}},
		{d, "again", [3]string{"y", "y", "x"}},
		// g holds x as c does, from e and not from b.
		{g, "z", [3]string{"k", "k", "x"}},
	} {
		tree := x.h.tree()
		for base, want := range x.want {
			if got := tree.lent(tree.line(), x.name, base, memos[base]); got != want {
				t.Errorf("lent(%q, %d) of %s = %q, want %q", x.name, base, x.h.id, got, want)
			}
		}
	}
}

// A listing gives each name the to that it had under Linker.mu, though it
// resolves the to later.
func TestAListingResolvesTheNamesThatStoodUnderTheLock(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"d","bind":["/test.A","/test.B"]}`)
	f.l.mu.Lock()
	entries, setTos := f.l.realmEntriesLocked(nil, nil)
	f.l.mu.Unlock()
	callOK(t, root, realmSvc+"/Bind", `{"realm":"d","bind":{"/test.A":"/test.B"}}`)
	setTos()
	for _, e := range entries {
		if err := bareEntries(e.Services); err != nil {
			t.Fatal(err)
		}
	}
	i := slices.IndexFunc(entries, func(e realmEntry) bool { return e.Name == "d" })
	if i < 0 {
		t.Fatalf("no entry of d in %v", entries)
	}
	if got, want := entries[i].Services, []nameEntry{{Name: serviceA, To: serviceA}, {Name: "test.B", To: "test.B"}}; !slices.Equal(got, want) {
		t.Errorf("the entry of d is %v, want %v: the Bind came after the lock", got, want)
	}
}
