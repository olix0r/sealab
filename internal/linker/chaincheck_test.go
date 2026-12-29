package linker

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

// belowSetFixture has the realm o, which holds /b=./r, /d=./r and /e=./r/x,
// and r holds /f=./x. The realm o/r serves q, o/r/x serves s, and o/r/x/y
// serves t. The root holds /rb=./o/r.
func belowSetFixture(t *testing.T) (f *serveFixture, q string) {
	t.Helper()
	f = newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "o", "o/r", "o/r/x", "o/r/x/y")
	q = f.daemonIn(t, "o/r", "q", "q")
	f.daemonIn(t, "o/r/x", "s", "s")
	f.daemonIn(t, "o/r/x/y", "t", "t")
	callOK(t, root, realmSvc+"/Bind", `{"realm":"o/r","bind":{"/f":"./x"}}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"o","bind":{"/b":"./r","/d":"./r","/e":"./r/x"}}`)
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/rb":"./o/r"}}`)
	return f, q
}

// A bind lends everything below it, so a realm below may hold a server or a set
// below a set that a bind of a local path leads to: in one realm, or from the
// root.
func TestARealmBelowHoldsAPathBelowASetOfALocalPath(t *testing.T) {
	f, _ := belowSetFixture(t)
	root := rootCaller(f.l)
	for _, c := range []struct{ realm, held, server, want, set, entry string }{
		{"o/k1", "/b/q", "/b/q", "o/r /q/Call", "", ""},
		{"o/k2", "/b/x", "/b/x/s", "o/r/x /s/Call", "/b/x", "/b/x/s /b/x/y/"},
		{"o/k3", "/b/x/s", "/b/x/s", "o/r/x /s/Call", "", ""},
		{"o/k4", "/e/s", "/e/s", "o/r/x /s/Call", "", ""},
		{"o/k5", "/e/y", "/e/y/t", "o/r/x/y /t/Call", "/e/y", "/e/y/t"},
		{"h1", "/rb/q", "/rb/q", "o/r /q/Call", "", ""},
		{"h2", "/rb/x", "/rb/x/s", "o/r/x /s/Call", "/rb/x", "/rb/x/s /rb/x/y/"},
		{"h3", "/rb/x/s", "/rb/x/s", "o/r/x /s/Call", "", ""},
	} {
		newNamed(t, root, `{"name":"`+c.realm+`","bind":["`+c.held+`"]}`)
		task := f.taskIn(t, c.realm)
		reaches(t, task, c.server+"/Call", c.want)
		if a := mustCall(t, task, "GET", c.server, ""); a.status != http.StatusOK {
			t.Errorf("%s: GET %s answers %d %s", c.realm, c.server, a.status, a.body)
		}
		if c.set == "" {
			continue
		}
		if got, _ := listedPaths(t, task, c.set, "entries"); !slices.Equal(got, strings.Fields(c.entry)) {
			t.Errorf("%s: GET %s lists %v, want %s", c.realm, c.set, got, c.entry)
		}
	}
}

// A daemon that a longer bind of a realm below names, and that is removed,
// answers unavailable: the bind still names it.
func TestARemovedDaemonThatABindBelowNamesAnswersUnavailable(t *testing.T) {
	f, q := belowSetFixture(t)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"o/k","bind":["/b/q"]}`)
	task := f.taskIn(t, "o/k")
	callOK(t, root, taskSvc+"/RemoveDaemon", `{"realm":"o/r","daemon":"`+q+`"}`)
	reaches(t, task, "/b/q/Call", "unavailable")
}

// lend has the root lend each local path of binds, a path from the realm, and
// the maker of the realm bind each left side to it. The two binds of a realm
// that lie one below the other are a maker's: a realm's own binds do not.
func lend(t *testing.T, root caller, realm string, binds map[string]string) {
	t.Helper()
	given := map[string]string{}
	for left, to := range binds {
		given[left] = lentPath(t, root, realm+strings.TrimPrefix(to, "."))
	}
	callOK(t, root, realmSvc+"/Bind", `{"realm":"`+realm+`","bind":`+jsonOf(given)+`}`)
}

// lentPath has the root bind the local path ./from, and returns the given path
// of the root that leads to it.
func lentPath(t *testing.T, root caller, from string) string {
	t.Helper()
	to := "/lib/" + strings.ReplaceAll(from, "/", ".")
	if a := mustCall(t, root, "GET", to, ""); a.status == http.StatusNotFound {
		callOK(t, root, realmSvc+"/Bind", `{"bind":{"`+to+`":"./`+from+`"}}`)
	}
	return to
}

// bindCheckFixture has the realm o, whose daemon serves mine, over o/r, which
// serves q, and o/r/x, which serves s. The maker of o binds each of binds, one
// call for each. It returns a task of o.
func bindCheckFixture(t *testing.T, binds ...map[string]string) (*serveFixture, caller) {
	t.Helper()
	f := newServeFixture(t)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"o","bind":["/sealab.realm","/sealab.task"]}`)
	f.realms(t, "o/r", "o/r/x")
	// A change of o waits for its daemons, so the binds come first.
	for _, bind := range binds {
		lend(t, root, "o", bind)
	}
	f.daemonIn(t, "o", "mine", "mine")
	f.daemonIn(t, "o/r", "q", "q")
	f.daemonIn(t, "o/r/x", "s", "s")
	return f, f.taskIn(t, "o")
}

// A path that the call leads to a server strands a realm below that holds a
// path of the set: the realm itself, its maker and the root are refused.
func TestABindMakesNoServerAboveAPathThatARealmBelowHoldsOfAMovedSet(t *testing.T) {
	f, o := bindCheckFixture(t)
	root := rootCaller(f.l)
	callOK(t, o, realmSvc+"/Bind", `{"bind":{"/b":"./r"}}`)
	newNamed(t, root, `{"name":"o/k","bind":["/b/x/s"]}`)
	const change = `"exact":true,"bind":{"/b":"./mine"}`
	refused := func(c caller, body string) {
		t.Helper()
		wantCodeOf(t, mustCall(t, c, "POST", realmSvc+"/Bind", body), http.StatusBadRequest, "invalid_argument")
	}
	refused(o, `{`+change+`}`)
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/b":"./o/r"}}`)
	newNamed(t, root, `{"name":"h","bind":["/b/x/s"]}`)
	refused(root, `{"exact":true,"images":{"img":"localhost/img"},"bind":{"/b":"./o/mine"}}`)
	stopAll(t, root, "o")
	a := mustCall(t, root, "POST", realmSvc+"/Bind", makerChange(`"/b":"./mine"`))
	wantCodeOf(t, a, http.StatusBadRequest, "invalid_argument")
	if !strings.Contains(string(a.body), "below /b, which leads to a server") {
		t.Errorf("the refusal is %s", a.body)
	}
}

// stopAll stops each task and each daemon of the realm and of the realms below
// it: a maker's change waits for them.
func stopAll(t *testing.T, root caller, realm string) {
	t.Helper()
	for _, d := range callOK(t, root, taskSvc+"/List", `{"realm":"`+realm+`"}`)["tasks"].([]any) {
		mustCall(t, root, "POST", taskSvc+"/Stop", `{"realm":"`+realm+`","task":"`+d.(map[string]any)["id"].(string)+`"}`)
	}
	for _, d := range callOK(t, root, taskSvc+"/ListDaemons", `{"realm":"`+realm+`"}`)["daemons"].([]any) {
		e := d.(map[string]any)
		callOK(t, root, taskSvc+"/StopDaemon", `{"realm":"`+e["realm"].(string)+`","daemon":"`+e["id"].(string)+`"}`)
	}
}

// makerChange is an exact Bind of the realm o by its maker, with the inward
// binds that inward gives.
func makerChange(inward string) string {
	return `{"realm":"o","exact":true,"images":{"img":"img"},"bind":{` + inward + `,"/sealab.realm":"/sealab.realm","/sealab.task":"/sealab.task"}}`
}

// A maker's Bind is refused too.
func TestAMakersBindIsRefusedBelowAServerThatItsCallLeadsTo(t *testing.T) {
	f, _ := bindCheckFixture(t, map[string]string{"/b": "./r"}, map[string]string{"/b/y": "./r/x"})
	root := rootCaller(f.l)
	mine, x := lentPath(t, root, "o/mine"), lentPath(t, root, "o/r/x")
	stopAll(t, root, "o")
	a := mustCall(t, root, "POST", realmSvc+"/Bind", makerChange(`"/b":"`+mine+`","/b/y":"`+x+`"`))
	wantCodeOf(t, a, http.StatusBadRequest, "invalid_argument")
	if !strings.Contains(string(a.body), "the bind of /b/y is below /b, which leads to a server") {
		t.Errorf("the refusal is %s", a.body)
	}
}

// A set that gained a server with no change of a bind refuses no other change:
// a longer bind below it was below no server when it was made.
func TestABindIsTakenBesideALongerBindBelowASetThatGainedAServer(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"o","bind":["/sealab.realm","/sealab.task"]}`)
	f.realms(t, "o/r", "o/r/z", "o/r/x")
	f.daemonIn(t, "o", "mine", "mine")
	f.daemonIn(t, "o/r/x", "s", "s")
	lend(t, root, "o", map[string]string{"/b": "./r/z", "/b/y": "./r/x"})
	o := f.taskIn(t, "o")
	callOK(t, root, realmSvc+"/Remove", `{"realm":"o/r/z"}`)
	f.daemonIn(t, "o/r", "z", "z")
	callOK(t, o, realmSvc+"/Bind", `{"bind":{"/other":"./mine"}}`)
}

// A path that the call leads to a set takes a longer bind.
func TestABindIsTakenBelowASetThatItsCallLeadsTo(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"o","bind":{"/sealab.realm":"/sealab.realm","/sealab.task":"/sealab.task","/b":"/test.A"}}`)
	f.realms(t, "o/r", "o/r/x")
	lend(t, root, "o", map[string]string{"/b": "./r", "/b/y": "./r/x"})
	f.daemonIn(t, "o/r/x", "s", "s")
	reaches(t, f.taskIn(t, "o"), "/b/y/s/Call", "o/r/x /s/Call")
}

// A set that is a realm holds no bind of that realm: no path goes through
// one.
func TestASetHoldsNoInwardBindOfItsRealm(t *testing.T) {
	f, _ := belowSetFixture(t)
	newNamed(t, rootCaller(f.l), `{"name":"o/k","bind":["/d"]}`)
	task := f.taskIn(t, "o/k")
	reaches(t, task, "/d/x/s/Call", "o/r/x /s/Call")
	reaches(t, task, "/d/f/s/Call", "not_found")
}
