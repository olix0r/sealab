package linker

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// refusedAtBind fails the test when a is not the refusal of a local path that
// lands on a bind: invalid_argument, with a message that ends with want.
func refusedAtBind(t *testing.T, a answer, what, want string) {
	t.Helper()
	wantCodeOf(t, a, http.StatusBadRequest, "invalid_argument")
	if m := messageOf(a); !strings.HasSuffix(m, want) {
		t.Errorf("%s says %q, want the end %q", what, m, want)
	}
}

// onBindFixture has the realm o, whose tasks call the realm service, over o/r,
// which serves q, and o/r/x, which serves s. o holds /c=./r, /deep/set=./r/x
// and the daemon mine, o/r holds /f=./x, and o/k holds /c as /b.
func onBindFixture(t *testing.T) (*serveFixture, caller) {
	t.Helper()
	f := newServeFixture(t)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"o","bind":["sealab.realm","sealab.task"]}`)
	f.realms(t, "o/r", "o/r/x")
	f.daemonIn(t, "o", "mine", "mine")
	f.daemonIn(t, "o/r", "q", "q")
	f.daemonIn(t, "o/r/x", "s", "s")
	callOK(t, root, realmSvc+"/Bind", `{"realm":"o/r","bind":{"/f":"./x"}}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"o","bind":{"/c":"./r","/deep/set":"./r/x"}}`)
	newNamed(t, root, `{"name":"o/k","bind":{"/b":"/c"}}`)
	return f, f.taskIn(t, "o")
}

// A right side that is a local path whose way lands on a bind is refused at
// the bind, by New and by Bind, with the bind that it met and, when the bind
// leads to a server or a realm, the local path to write in its place.
func TestALocalPathThatLandsOnABindIsRefused(t *testing.T) {
	f, o := onBindFixture(t)
	root := rootCaller(f.l)
	for _, c := range []struct {
		c          caller
		path, body string
		want       string
	}{
		{o, "/Bind", `{"bind":{"/b":"./c"}}`, "./c meets the bind of /c, and a local path reads no bind: give ./r"},
		{o, "/Bind", `{"bind":{"b":"c/q"}}`, "./c/q meets the bind of /c, and a local path reads no bind: give ./r/q"},
		{o, "/New", `{"name":"j","bind":{"/z":"./c/q"}}`, "./c/q meets the bind of /c, and a local path reads no bind: give ./r/q"},
		{o, "/New", `{"name":"j","bind":{"/z":"./c/x/s"}}`, "give ./r/x/s"},
		{o, "/New", `{"name":"j","bind":{"/z":"./r/f"}}`, "./r/f meets the bind of /f of the realm r, and a local path reads no bind: give ./r/x"},
		{o, "/Bind", `{"bind":{"/e":"./r/f/s"}}`, "give ./r/x/s"},
		{o, "/Bind", `{"bind":{"/e":"./k/b/q"}}`, "./k/b/q meets the bind of /b of the realm k, and a local path reads no bind: give ./r/q"},
		// A set of binds is no server and no realm, and a bind that leads to
		// nothing names no other path.
		{o, "/Bind", `{"bind":{"/e":"./deep"}}`, "./deep meets the bind of /deep/set, and a local path reads no bind"},
		{o, "/Bind", `{"bind":{"/e":"./c/none"}}`, "./c/none meets the bind of /c, and a local path reads no bind"},
		{root, "/New", `{"name":"j","bind":{"/z":"./o/c/q"}}`, "./o/c/q meets the bind of /c of the realm o, and a local path reads no bind: give ./o/r/q"},
		{root, "/Bind", `{"bind":{"/rb":"./o/c"}}`, "give ./o/r"},
		{root, "/Bind", `{"realm":"o","bind":{"/b":"./c"}}`, "give ./r"},
	} {
		refusedAtBind(t, mustCall(t, c.c, "POST", realmSvc+c.path, c.body), c.body, c.want)
	}
	// The local path that the refusal names is taken.
	callOK(t, o, realmSvc+"/Bind", `{"bind":{"/b":"./r"}}`)
	callOK(t, o, realmSvc+"/New", `{"name":"j","bind":{"/z":"./r/q"}}`)
}

// A name that a daemon of the realm serves, and a realm directly below, are no
// bind: a path that reaches one is taken, whatever binds have the name.
func TestALocalPathToAServerOrARealmBesideABindOfItsNameIsTaken(t *testing.T) {
	f, o := onBindFixture(t)
	f.realms(t, "o/c")
	f.daemonIn(t, "o/c", "q", "q")
	for _, body := range []string{`{"bind":{"/b":"./c"}}`, `{"bind":{"/m":"./mine"}}`} {
		callOK(t, o, realmSvc+"/Bind", body)
	}
	reaches(t, o, "/b/q/Call", "o/c /q/Call")
	reaches(t, o, "/c/q/Call", "o/r /q/Call")
}

// A set that is a realm holds no bind of that realm: a path of a realm below
// through one leads nowhere, as it does for the realm that holds the set.
func TestARealmBelowReachesNoBindOfTheRealmOfASet(t *testing.T) {
	f, o := onBindFixture(t)
	root := rootCaller(f.l)
	callOK(t, o, realmSvc+"/Bind", `{"bind":{"/d":"./r"}}`)
	newNamed(t, root, `{"name":"o/k2","bind":["/d/f"]}`)
	newNamed(t, root, `{"name":"o/k3","bind":["/d/f/s"]}`)
	newNamed(t, root, `{"name":"o/k4","bind":["/d"]}`)
	reaches(t, o, "/d/f/s/Call", "not_found")
	// A bind that names the path leads to nothing; a set does not hold it.
	for realm, want := range map[string]string{"o/k2": "unavailable", "o/k3": "unavailable", "o/k4": "not_found"} {
		task := f.taskIn(t, realm)
		reaches(t, task, "/d/f/s/Call", want)
		if a := mustCall(t, task, "GET", "/d/f/s", ""); a.status == http.StatusOK {
			t.Errorf("%s: GET /d/f/s answers %s", realm, a.body)
		}
	}
}

// A longer bind of a realm below does not change which of a served name and a
// realm of one name a local path takes: the server takes the rest of the path,
// for the holder of the local path and for a realm below it. The server takes
// the same path whatever the left side of the bind below is.
func TestALongerBindBelowReachesTheServerThatItsMakerReaches(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "o", "o/r", "o/r/y")
	f.daemonIn(t, "o/r", "q", "q")
	f.daemonIn(t, "o/r/y", "s", "s")
	callOK(t, root, realmSvc+"/Bind", `{"realm":"o","bind":{"/b":"./r"}}`)
	newNamed(t, root, `{"name":"o/k","bind":{"/b/q":"/b/q","/v":"/b/q","/w/x/y":"/b/q","/u":"/b/y/s"}}`)
	// The daemon that serves r starts after the binds.
	f.daemonIn(t, "o", "r", "r")
	o, k := f.taskIn(t, "o"), f.taskIn(t, "o/k")
	for _, c := range []struct {
		c          caller
		path, want string
	}{
		{o, "/b/q/Call", "o /r/q/Call"},
		{o, "/b/q/Call/rest", "o /r/q/Call/rest"},
		{k, "/b/q/Call", "o /r/q/Call"},
		{k, "/v/Call", "o /r/q/Call"},
		{k, "/w/x/y/Call", "o /r/q/Call"},
		{k, "/v/Call/rest", "o /r/q/Call/rest"},
		{k, "/w/x/y/Call/rest", "o /r/q/Call/rest"},
		// The right side goes two parts below the server.
		{k, "/u/Call", "o /r/y/s/Call"},
	} {
		reaches(t, c.c, c.path, c.want)
	}
	want := mustCall(t, o, "GET", "/b/q", "").status
	for _, path := range []string{"/b/q", "/v", "/w/x/y", "/u"} {
		if a := mustCall(t, k, "GET", path, ""); a.status != want {
			t.Errorf("o/k: GET %s answers %d %s, want %d as o gets", path, a.status, a.body, want)
		}
	}
}

// The refusal of a local path names no path when a server takes the way of the
// bind that it met before the end, or when that bind is below a server: the
// path would be refused, or would lead to another server.
func TestARefusalNamesOnlyAPathThatLeadsWhereTheMetBindLeads(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"o","bind":["sealab.realm","sealab.task"]}`)
	f.realms(t, "o/r", "o/r/x", "o/z")
	f.daemonIn(t, "o", "mine", "mine")
	f.daemonIn(t, "o/r", "q", "q")
	f.daemonIn(t, "o/r/x", "s", "s")
	f.daemonIn(t, "o/z", "q", "q")
	lend(t, root, "o", map[string]string{"/set": "./r/x", "/set/y": "./z/q"})
	callOK(t, root, realmSvc+"/Bind", `{"realm":"o","bind":{"/srv":"./mine","/c":"./r"}}`)
	o := f.taskIn(t, "o")
	refused := func(path, met string) {
		t.Helper()
		to := "./" + path
		for _, x := range []struct {
			c          caller
			path, body string
		}{
			{o, "/Bind", `{"bind":{"/e":"` + to + `"}}`},
			{o, "/New", `{"name":"j","bind":{"/e":"` + to + `"}}`},
		} {
			refusedAtBind(t, mustCall(t, x.c, "POST", realmSvc+x.path, x.body), x.body, to+" meets the bind of /"+met+", and a local path reads no bind")
		}
	}
	// The daemon mine takes ./mine/Call, which no bind takes.
	refused("srv/Call", "srv")
	// The daemons r and x start: each takes a way that was a way of realms.
	f.daemonIn(t, "o", "r", "r")
	f.daemonIn(t, "o/r", "x", "x")
	// /c/q reaches the daemon r, and ./r/q the q of the realm r.
	refused("c/q", "c")
	// /set/y is below /set, which leads to a server now, so it leads nowhere.
	refused("set/y", "set/y")
}

// A given name on the right leads one realm up to the bind of its maker, its
// own local bind included, and then down.
func TestAGivenNameOnTheRightLeadsToTheLocalBindOfItsMaker(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "o", "o/r", "o/r/x")
	f.daemonIn(t, "o/r", "q", "q")
	f.daemonIn(t, "o/r/x", "s", "s")
	callOK(t, root, realmSvc+"/Bind", `{"realm":"o","bind":{"/c":"./r"}}`)
	newNamed(t, root, `{"name":"o/k","bind":{"/b":"/c"}}`)
	newNamed(t, root, `{"name":"o/k/j","bind":["/b/q"]}`)
	newNamed(t, root, `{"name":"o/k/i","bind":["/b/x/s"]}`)
	for _, c := range []struct{ realm, path, want string }{
		{"o/k", "/b/q/Call", "o/r /q/Call"},
		{"o/k", "/b/x/s/Call", "o/r/x /s/Call"},
		{"o/k/j", "/b/q/Call", "o/r /q/Call"},
		{"o/k/i", "/b/x/s/Call", "o/r/x /s/Call"},
	} {
		reaches(t, f.taskIn(t, c.realm), c.path, c.want)
	}
}

// A path whose way goes through a removed realm keeps its path, and no other
// service takes the place of the one that is gone.
func TestARestoreLeavesAPathThroughARemovedRealm(t *testing.T) {
	f := newServeFixture(t)
	f.realms(t, "o", "o/z", "o/y")
	f.daemonIn(t, "o/z", "t", "t")
	f.daemonIn(t, "o/y", "w", "w")
	o, y := realmIDOf(t, f.l, "o"), realmIDOf(t, f.l, "o/y")
	f.restart(t, map[string]map[string]any{
		// The record holds no realm o/r. o/y has no realm w below it.
		o: {"own": map[string]string{"a": "r/q", "r": "z/t", "b": "y/e"}},
		y: {"own": map[string]string{"e": "w/t"}},
	})
	task := f.taskIn(t, "o")
	reaches(t, task, "/a/Call", "unavailable")
	reaches(t, task, "/b/Call", "unavailable")
	reaches(t, task, "/r/Call", "o/z /t/Call")
	stopAll(t, rootCaller(f.l), "o")
	callOK(t, rootCaller(f.l), realmSvc+"/Bind", `{"realm":"o","bind":{"/m":"./z/t"}}`)
	own := rawRecord(t, f.l, o)["own"].(map[string]any)
	if own["/a"] != "./r/q" || own["/b"] != "./y/e" {
		t.Errorf("the record of o is %v", own)
	}
}

// An exact Bind of a realm keeps an inward bind that leads to a realm, which is
// a set, whether or not a realm below holds it.
func TestAnExactBindKeepsAnInwardBindThatLeadsToARealm(t *testing.T) {
	f, _ := onBindFixture(t)
	root := rootCaller(f.l)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"o","bind":{"/x":"./r/x"}}`)
	stopAll(t, root, "o")
	callOK(t, root, realmSvc+"/Bind", `{"realm":"o","exact":true,"images":{"img":"img"}}`)
	got := bindsOf(t, root, "o")
	if !slices.Contains(got, "/x=./r/x") {
		t.Errorf("Show of o gives %v, want /x=./r/x", got)
	}
}

// An exact Bind of a realm that drops the path that a realm below holds is
// refused.
func TestAnExactBindThatDropsAPathThatARealmBelowHoldsIsRefused(t *testing.T) {
	f, o := onBindFixture(t)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"o/k4","bind":["/c/q"]}`)
	a := mustCall(t, o, "POST", realmSvc+"/Bind", `{"exact":true,"bind":{"/other":"./r"}}`)
	wantCodeOf(t, a, http.StatusBadRequest, "invalid_argument")
	reaches(t, f.taskIn(t, "o/k4"), "/c/q/Call", "o/r /q/Call")
}

// reviewFixture has o/r, which serves q, and o/r/x, which serves s. o/r holds
// /f=./x. A task of o calls the realm service.
func reviewFixture(t *testing.T) (*serveFixture, caller) {
	t.Helper()
	f := newServeFixture(t)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"o","bind":["sealab.realm","sealab.task"]}`)
	f.realms(t, "o/r", "o/r/x")
	f.daemonIn(t, "o/r", "q", "q")
	f.daemonIn(t, "o/r/x", "s", "s")
	callOK(t, root, realmSvc+"/Bind", `{"realm":"o/r","bind":{"/f":"./x"}}`)
	return f, f.taskIn(t, "o")
}

// A realm of the name of a bind is the step of a local path, for the holder of
// the path and for each realm below it: a longer bind, a Bind and the root
// reach what the holder reaches.
func TestARealmBesideABindIsReachedByEveryHolderOfAPath(t *testing.T) {
	f, o := reviewFixture(t)
	root := rootCaller(f.l)
	callOK(t, o, realmSvc+"/Bind", `{"bind":{"/c":"./r"}}`)
	// The realm comes first: with no realm c, /b=./c is refused.
	f.realms(t, "o/c", "o/c/x")
	f.daemonIn(t, "o/c", "q", "q")
	f.daemonIn(t, "o/c/x", "s", "s")
	callOK(t, o, realmSvc+"/Bind", `{"bind":{"/b":"./c"}}`)
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/rb":"./o/c"}}`)
	newNamed(t, root, `{"name":"o/k","bind":["/b/q"]}`)
	newNamed(t, root, `{"name":"o/k2","bind":["/b"]}`)
	newNamed(t, root, `{"name":"o/k3","bind":["/c/q"]}`)
	newNamed(t, root, `{"name":"o/k4"}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"o/k4","bind":{"/b/q":"/b/q","/m":"/b/x/s"}}`)
	newNamed(t, root, `{"name":"h","bind":["/rb/q"]}`)
	for _, c := range []struct{ realm, path, want string }{
		{"o", "/b/q", "o/c /q/Call"},
		{"o/k", "/b/q", "o/c /q/Call"},
		{"o/k2", "/b/q", "o/c /q/Call"},
		{"o/k3", "/c/q", "o/r /q/Call"},
		{"o/k4", "/b/q", "o/c /q/Call"},
		{"o/k4", "/m", "o/c/x /s/Call"},
		{"h", "/rb/q", "o/c /q/Call"},
	} {
		task := f.taskIn(t, c.realm)
		reaches(t, task, c.path+"/Call", c.want)
		if a := mustCall(t, task, "GET", c.path, ""); a.status != http.StatusOK {
			t.Errorf("%s: GET %s answers %d %s", c.realm, c.path, a.status, a.body)
		}
	}
}

// New and Bind give one answer for a path through two binds: the first is
// refused, so the second is no step of any path.
func TestNewAndBindRefuseAPathThroughBindsAlike(t *testing.T) {
	f, o := reviewFixture(t)
	root := rootCaller(f.l)
	callOK(t, o, realmSvc+"/Bind", `{"bind":{"/c":"./r","/d":"./r"}}`)
	refusedAtBind(t, mustCall(t, o, "POST", realmSvc+"/Bind", `{"bind":{"/b":"./c"}}`), "/b", "give ./r")
	for _, path := range []string{"./c/q", "./b/q", "./b/x", "./b/x/s"} {
		code, status := "invalid_argument", http.StatusBadRequest
		// No bind of b is there, so a path of b meets nothing.
		if strings.HasPrefix(path, "./b") {
			code, status = "not_found", http.StatusNotFound
		}
		for _, x := range []struct {
			c          caller
			path, body string
		}{
			{o, "/New", `{"name":"j","bind":{"/z":"` + path + `"}}`},
			{o, "/Bind", `{"bind":{"/w":"` + path + `"}}`},
			{root, "/New", `{"name":"j","bind":{"/z":"./o/` + path[2:] + `"}}`},
			{root, "/Bind", `{"bind":{"/w":"./o/` + path[2:] + `"}}`},
		} {
			wantCodeOf(t, mustCall(t, x.c, "POST", realmSvc+x.path, x.body), status, code)
		}
	}
}

// An exact Bind that would move a bind onto another bind of the realm is
// refused, and what the realm and a realm below reach stays.
func TestAnExactBindMovesNoBindOntoABind(t *testing.T) {
	f, o := reviewFixture(t)
	root := rootCaller(f.l)
	callOK(t, o, realmSvc+"/Bind", `{"bind":{"/c":"./r","/b":"./r"}}`)
	newNamed(t, root, `{"name":"o/k","bind":["/b/q"]}`)
	k := f.taskIn(t, "o/k")
	refusedAtBind(t, mustCall(t, o, "POST", realmSvc+"/Bind", `{"exact":true,"bind":{"/b":"./c"}}`), "the exact Bind", "give ./r")
	for _, c := range []caller{o, k} {
		reaches(t, c, "/b/q/Call", "o/r /q/Call")
	}
	callOK(t, root, realmSvc+"/New", `{"name":"o/j","bind":["/b/q"]}`)
}

// The refusal of a served name covers a name that a bind of the realm is below,
// whoever made the bind: docs/reference/tasks.md says so.
func TestANameThatABindOfTheRealmIsBelowIsNotServed(t *testing.T) {
	f, o := onBindFixture(t)
	callOK(t, o, realmSvc+"/Bind", `{"bind":{"/z/y":"./r"}}`)
	a := mustCall(t, rootCaller(f.l), "POST", taskSvc+"/NewDaemon", `{"name":"z","realm":"o","image":"img","args":["run"],"serve":["z"]}`)
	wantCodeOf(t, a, http.StatusConflict, "already_exists")
}

// A local path goes down by names at each call. After the removal of a realm on
// the way, a daemon of its name takes the path, with the parts that follow as
// the rest, as it takes a local path that goes on below its name.
func TestAPathThroughARemovedRealmReachesADaemonOfItsName(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "o", "o/r")
	f.daemonIn(t, "o/r", "q", "q")
	callOK(t, root, realmSvc+"/Bind", `{"realm":"o","bind":{"/b":"./r/q"}}`)
	newNamed(t, root, `{"name":"o/k","bind":{"/v":"/b"}}`)
	newNamed(t, root, `{"name":"o/j","bind":{"/v":"./r/q"}}`)
	f.daemonIn(t, "o", "r", "r")
	holders := []struct {
		c    caller
		path string
	}{{f.taskIn(t, "o"), "/b"}, {f.taskIn(t, "o/k"), "/v"}, {f.taskIn(t, "o/j"), "/v"}}
	for _, h := range holders {
		reaches(t, h.c, h.path+"/Call", "o/r /q/Call")
	}
	callOK(t, root, realmSvc+"/Remove", `{"realm":"o/r"}`)
	for _, h := range holders {
		reaches(t, h.c, h.path+"/Call", "o /r/q/Call")
		reaches(t, h.c, h.path, "o /r/q")
	}
}

// A restored path whose way names a realm that the records do not hold reaches
// the daemon of that name, with the parts that follow as the rest.
func TestARestoredPathThroughNoRealmReachesTheDaemonOfItsName(t *testing.T) {
	f := newServeFixture(t)
	f.realms(t, "o")
	f.daemonIn(t, "o", "q", "q")
	o := realmIDOf(t, f.l, "o")
	f.restart(t, map[string]map[string]any{o: {"own": map[string]string{"b": "q/q/q", "a": "q/t"}}})
	task := f.taskIn(t, "o")
	reaches(t, task, "/b/Call", "o /q/q/q/Call")
	reaches(t, task, "/a/Call", "o /q/t/Call")
	reaches(t, task, "/q/Call", "o /q/Call")
}

// A bind below a server has an entry with an error in GET / and in GET of a
// set, and no protocol in Show. A bind whose path goes on below a server has
// the description that the server gives of that path.
func TestAPathThatReachesNoServerHasNoDescription(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"o","bind":["sealab.realm","sealab.task"]}`)
	f.realms(t, "o/r", "o/r/y")
	f.daemonIn(t, "o/r", "q", "q")
	f.daemonIn(t, "o/r/y", "s", "s")
	lend(t, root, "o", map[string]string{"/b": "./r", "/b/z": "./r/y/s", "/b/a": "./r/y", "/b/a/z": "./r/y/s", "/s": "./r/y/s"})
	newNamed(t, root, `{"name":"o/k","bind":{"/v":"/b/q","/z":"/b/z","/sealab.realm":"/sealab.realm"}}`)
	// The bind /b/z of o/j leads to a path that stays good in o.
	newNamed(t, root, `{"name":"o/j","bind":{"/b":"/b","/b/z":"/s"}}`)
	o, k, j := f.taskIn(t, "o"), f.taskIn(t, "o/k"), f.taskIn(t, "o/j")
	shown := func(c caller, realm, path string) string {
		t.Helper()
		body := `{}`
		if realm != "" {
			body = `{"realm":"` + realm + `"}`
		}
		var out struct{ Services []nameEntry }
		a := mustCall(t, c, "POST", realmSvc+"/Show", body)
		if a.status != http.StatusOK || json.Unmarshal(a.body, &out) != nil {
			t.Fatalf("Show %s answers %d %s", realm, a.status, a.body)
		}
		i := slices.IndexFunc(out.Services, func(e nameEntry) bool { return e.Name == path })
		if i < 0 {
			t.Fatalf("Show %s lacks %s: %s", realm, path, a.body)
		}
		return out.Services[i].Protocol
	}
	shows := []struct {
		c           caller
		realm, path string
	}{
		{root, "o", "/b/z"}, {o, "", "/b/z"},
		{root, "o/k", "/z"}, {o, "k", "/z"}, {k, "", "/z"},
		{root, "o/k", "/v"}, {o, "k", "/v"}, {k, "", "/v"},
		{root, "o/j", "/b/z"}, {o, "j", "/b/z"},
	}
	for _, s := range shows {
		if p := shown(s.c, s.realm, s.path); p == "" {
			t.Errorf("before the daemon r: Show %q gives no protocol of %s", s.realm, s.path)
		}
	}
	// The daemon makes /b a server of o.
	f.daemonIn(t, "o", "r", "r")
	for _, s := range shows {
		// /v goes on below the server, which describes that path. Each other
		// bind is below the server.
		if p := shown(s.c, s.realm, s.path); (p != "") != (s.path == "/v") {
			t.Errorf("Show %q gives the protocol %q of %s", s.realm, p, s.path)
		}
	}
	for _, x := range []struct {
		c          caller
		path, call string
	}{
		{o, "/b/z", "unavailable"},
		{k, "/z", "unavailable"},
		// The server takes the call, and its endpoint takes no rest.
		{k, "/v", "o /r/q/Read"},
		{j, "/b/z", "unavailable"},
	} {
		reaches(t, x.c, x.path+"/Read", x.call)
		if x.path != "/v" {
			entryHasError(t, x.c, "/", "services", x.path)
		}
	}
	// /b/a is a bind below the server /b: it is no set, though it leads to a
	// realm.
	wantCodeOf(t, mustCall(t, o, "GET", "/b/a", ""), http.StatusServiceUnavailable, "unavailable")
	for _, path := range []string{"/b/a", "/b/a/z"} {
		entryHasError(t, o, "/", "services", path)
	}
}

// entryHasError fails the test unless the list member of GET of from has an
// entry of path with an error and no protocol.
func entryHasError(t *testing.T, c caller, from, member, path string) {
	t.Helper()
	a := mustCall(t, c, "GET", from, "")
	var out map[string]json.RawMessage
	var entries []struct {
		Service, Protocol string
		Error             *struct{ Code string }
	}
	if json.Unmarshal(a.body, &out) != nil || json.Unmarshal(out[member], &entries) != nil {
		t.Fatalf("GET %s answers %d %s", from, a.status, a.body)
	}
	for _, e := range entries {
		if e.Service == path {
			if e.Error == nil || e.Protocol != "" {
				t.Errorf("GET %s gives %s with no error: %s", from, path, a.body)
			}
			return
		}
	}
	t.Errorf("GET %s lacks %s: %s", from, path, a.body)
}
