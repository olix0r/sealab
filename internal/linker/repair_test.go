package linker

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

// An own Bind with exact must not drop the last bind below a path that a realm
// below holds: that realm would not restore.
func TestAnOwnBindDropsNoLastBindBelowAPathThatARealmBelowHolds(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"o","bind":["/sys/realm","/sys/task"]}`)
	f.realms(t, "o/r")
	f.daemonIn(t, "o/r", "s", "s")
	o := f.taskIn(t, "o")
	callOK(t, o, realmSvc+"/Bind", `{"bind":{"/bsky/read":"./r/s"}}`)
	callOK(t, o, realmSvc+"/New", `{"name":"k","bind":["/bsky"]}`)
	a := mustCall(t, o, "POST", realmSvc+"/Bind", `{"exact":true}`)
	wantCodeOf(t, a, http.StatusBadRequest, "invalid_argument")
	if !strings.Contains(string(a.body), "a realm below holds the name bsky,") {
		t.Errorf("the refusal is %s", a.body)
	}
	f.restart(t, nil)
	if got := rawShow(t, rootCaller(f.l), "o/k"); len(got) != 1 {
		t.Errorf("o/k holds %v after a restart", got)
	}
}

// A service of the system is a server that no bind of the root holds, and the
// root takes no bind below it.
func TestTheRootTakesNoBindBelowAServiceOfTheHost(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "svc")
	f.daemonIn(t, "svc", "s", "s")
	newNamed(t, root, `{"name":"d","bind":["/test.A"]}`)
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"bind":{"/test.A/x":"./svc/s"}}`), http.StatusBadRequest, "invalid_argument")
	if got, _ := listedPaths(t, f.taskIn(t, "d"), "/", "services"); !slices.Equal(got, []string{"/test.A"}) {
		t.Errorf("GET / of d gives %v", got)
	}
}

// A server that the root lends by a local path has its protocol in Show, and
// the host reads its description.
func TestShowReadsAServerThatTheRootLendsByALocalPath(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "svc")
	f.daemonIn(t, "svc", "s", "s")
	id := newNamed(t, root, `{"name":"d","bind":{"/r":"./svc/s"}}`)
	newNamed(t, root, `{"name":"d/e","bind":{"/y":"/r"}}`)
	for realm, name := range map[string]string{"d": "/r", "d/e": "/y"} {
		if got := rawShow(t, root, realm); len(got) != 1 || got[0]["protocol"] != "x.example/s/v1" {
			t.Errorf("Show %s gives %v, want the protocol of %s", realm, got, name)
		}
	}
	a := mustCall(t, root, "GET", "/@"+id+":r", "")
	if a.status != http.StatusOK || !strings.Contains(string(a.body), `"x.example/s/v1"`) {
		t.Errorf("GET /@%s:r answers %d %s", id, a.status, a.body)
	}
}

// A New reads the longest bind of the source above a path, and no other.
func TestNewReadsTheLongestBindAboveAPath(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "svc", "svc/x", "svc/y")
	f.daemonIn(t, "svc/x", "s", "s")
	f.daemonIn(t, "svc/y", "s", "s")
	newNamed(t, root, `{"name":"d","bind":{"/m":"./svc/y","/m/x":"./svc/x"}}`)
	callOK(t, root, taskSvc+"/RemoveDaemon", `{"realm":"svc/y","daemon":"s"}`)
	callOK(t, root, realmSvc+"/Remove", `{"realm":"svc/y"}`)
	// The binds are in a map, whose order differs from one read to the next.
	for i := range 40 {
		a := mustCall(t, root, "POST", realmSvc+"/New", `{"name":"d/k`+strings.Repeat("k", i)+`","bind":{"/z":"/m/x/s"}}`)
		if a.status != http.StatusOK {
			t.Fatalf("New %d answers %d %s", i, a.status, a.body)
		}
	}
}

// A Bind that turns a set into a server is taken, above a realm below that holds
// a path of the set, whether the maker of the realm or the realm itself makes
// it. A set that gained a server with no change of a bind refuses no change.
func TestABindThatMakesAServerOfASetAboveAPathThatARealmBelowHoldsIsTaken(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "svc", "svc/x")
	f.daemonIn(t, "svc", "s", "s")
	const given = `"/m":"./svc","/q":"./svc/x","/sys/realm":"/sys/realm","/sys/task":"/sys/task"`
	newNamed(t, root, `{"name":"o","bind":{`+given+`,"/test.A":"/test.A"}}`)
	newNamed(t, root, `{"name":"o/k","bind":["/m/s","/q/s"]}`)
	f.realms(t, "o/r")
	f.daemonIn(t, "o/r", "s", "s")
	o := f.taskIn(t, "o")
	callOK(t, o, realmSvc+"/Bind", `{"bind":{"/n":"./r"}}`)
	callOK(t, o, realmSvc+"/New", `{"name":"j","bind":["/n/s"]}`)
	callOK(t, o, realmSvc+"/Bind", `{"bind":{"/n":"./r/s"},"exact":true}`)
	// A maker's change waits for the tasks and the daemons of the realm.
	for _, d := range callOK(t, root, taskSvc+"/List", `{"realm":"o"}`)["tasks"].([]any) {
		mustCall(t, root, "POST", taskSvc+"/Stop", `{"realm":"o","task":"`+d.(map[string]any)["id"].(string)+`"}`)
	}
	callOK(t, root, taskSvc+"/StopDaemon", `{"realm":"o/r","daemon":"s"}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"o","bind":{"/m":"./svc/s"}}`)
	// A daemon x takes the name of the realm x, so /q leads to a server now.
	callOK(t, root, realmSvc+"/Remove", `{"realm":"svc/x"}`)
	f.daemonIn(t, "svc", "x", "x")
	callOK(t, root, realmSvc+"/Bind", `{"realm":"o","bind":{`+given+`},"images":{"img":"img"},"exact":true}`)
}

// A Bind that only adds a path waits for a task that reaches the path, when it
// makes a server of a set above a path that a realm below holds. With no task it
// is taken, and the path then goes on below that server.
func TestAnAddedBindThatMakesAServerAboveAPathOfARealmBelowWaitsForItsTasks(t *testing.T) {
	for _, c := range []struct{ name, held, daemon, bind, path, then string }{
		{"a local right side", "/m/x/s", "svc/x", `"/m/x":"./r/s"`, "/m/x/s/Call", "o/r /s/s/Call"},
		{"a service of the system", "/m/a/b/t", "svc/a/b", `"/m/a":"/test.A"`, "/m/a/b/t/Call", `{"service":"test.A","path":"/test.A/b/t/Call"}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newServeFixture(t)
			root := rootCaller(f.l)
			f.realms(t, "svc", "svc/x", "svc/a", "svc/a/b")
			f.daemonIn(t, c.daemon, "d", c.held[strings.LastIndexByte(c.held, '/')+1:])
			newNamed(t, root, `{"name":"o","bind":{"/m":"./svc","/test.A":"/test.A"}}`)
			newNamed(t, root, `{"name":"o/k","bind":["`+c.held+`"]}`)
			f.realms(t, "o/r")
			f.daemonIn(t, "o/r", "s", "s")
			k := f.taskIn(t, "o/k")
			wantCodeOf(t, mustCall(t, k, "POST", c.path, `{}`), http.StatusOK, "")
			// A local path of a maker's Bind is a bind of the realm's own, which
			// takes no place below another: the root lends the path instead.
			bind := c.bind
			if local, ok := strings.CutPrefix(bind, `"/m/x":"./`); ok {
				bind = `"/m/x":"` + lentPath(t, root, "o/"+strings.TrimSuffix(local, `"`)) + `"`
			}
			a := mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"o","bind":{`+bind+`}}`)
			wantCodeOf(t, a, http.StatusBadRequest, "invalid_argument")
			if !strings.Contains(string(a.body), "is taken while a task runs") {
				t.Errorf("the refusal is %s", a.body)
			}
			wantCodeOf(t, mustCall(t, k, "POST", c.path, `{}`), http.StatusOK, "")
			stopAll(t, root, "o/k")
			callOK(t, root, realmSvc+"/Bind", `{"realm":"o","bind":{`+bind+`}}`)
			reaches(t, f.taskIn(t, "o/k"), c.path, c.then)
		})
	}
}

// The host reads a path of a realm that is a set as a set, and the description
// of a server below it.
func TestTheHostReadsASetOfARealm(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "svc")
	f.daemonIn(t, "svc", "s", "s")
	id := newNamed(t, root, `{"name":"d","bind":{"/set":"./svc","/m/a":"./svc/s","/h/t":"/test.A"}}`)
	for path, want := range map[string]string{
		"set":   `{"entries":[{"service":"/set/s",`,
		"m":     `{"entries":[{"service":"/m/a",`,
		"h":     `{"entries":[{"service":"/h/t",`,
		"set/s": `"service":"/set/s"`,
	} {
		a := mustCall(t, root, "GET", "/@"+id+":"+path, "")
		if a.status != http.StatusOK || !strings.Contains(string(a.body), want) {
			t.Errorf("GET /@%s:%s answers %d %s, want %s", id, path, a.status, a.body, want)
		}
		leaks(t, "the answer for "+path, string(a.body))
	}
	// A name that leads to a service of the system, a path below a server and a
	// path that the realm lacks have no answer.
	for _, path := range []string{"h/t", "set/s/Call", "set/none", "none", "m/a/Call"} {
		wantCodeOf(t, mustCall(t, root, "GET", "/@"+id+":"+path, ""), http.StatusNotFound, "not_found")
	}
}

// A task takes an inward bind of a name that a daemon of its own realm serves,
// and of a realm below it, which is a set. A refusal of such a path names the
// realm.
func TestAnInwardBindOfTheRealmItself(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"o","bind":["/sys/realm","/sys/task"]}`)
	f.realms(t, "o/r", "o/r/x")
	f.daemonIn(t, "o", "d", "mine")
	f.daemonIn(t, "o/r/x", "s", "s")
	o := f.taskIn(t, "o")
	callOK(t, o, realmSvc+"/Bind", `{"bind":{"/a":"./mine","/b":"./r","/c":"./r/x"}}`)
	for _, path := range []string{"/a/Call", "/b/x/s/Call", "/c/s/Call"} {
		wantCodeOf(t, mustCall(t, o, "POST", path, `{}`), http.StatusOK, "")
	}
	a := mustCall(t, o, "POST", realmSvc+"/Bind", `{"bind":{"/a3":"./a3"}}`)
	wantCodeOf(t, a, http.StatusNotFound, "not_found")
	if !strings.Contains(string(a.body), "the realm holds no served name a3:") {
		t.Errorf("the refusal is %s", a.body)
	}
}

// A refusal of an exact Bind names the path that a realm below holds.
func TestARefusalOfABindNamesThePathItself(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"o","bind":["/sys/realm","/sys/task"]}`)
	f.realms(t, "o/r", "o/r/x")
	f.daemonIn(t, "o/r/x", "s", "s")
	o := f.taskIn(t, "o")
	callOK(t, o, realmSvc+"/Bind", `{"bind":{"/n":"./r"}}`)
	callOK(t, o, realmSvc+"/New", `{"name":"j","bind":["/n/x/s"]}`)
	a := mustCall(t, o, "POST", realmSvc+"/Bind", `{"bind":{"/n/x":"./r/x"},"exact":true}`)
	wantCodeOf(t, a, http.StatusBadRequest, "invalid_argument")
	if !strings.Contains(string(a.body), "a realm below holds /n/x/s, and a call cannot take away the name n above it") {
		t.Errorf("the refusal is %s", a.body)
	}
}
