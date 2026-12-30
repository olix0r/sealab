package linker

// The tests of a realm's own binds, of a local name and of a change that
// waits. Each names the point that it holds.

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// madeByRealm returns, for each bind in Show of the realm, whether it is the realm's
// own.
func madeByRealm(t *testing.T, c caller, realm string) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for _, e := range rawShow(t, c, realm) {
		own, _ := e["own"].(bool)
		out[e["name"].(string)] = own
	}
	return out
}

// refusedTaken fails the test unless the call of c answers already_exists.
func refusedTaken(t *testing.T, c caller, path, body string) {
	t.Helper()
	if a := mustCall(t, c, "POST", path, body); a.status != http.StatusConflict || !strings.Contains(string(a.body), "already_exists") {
		t.Errorf("%s %s answers %d %s, want already_exists", path, body, a.status, a.body)
	}
}

// bindTaken fails the test unless the Bind is taken.
func bindTaken(t *testing.T, c caller, body string) {
	t.Helper()
	if a := mustCall(t, c, "POST", realmSvc+"/Bind", body); a.status != http.StatusOK {
		t.Errorf("Bind %s answers %d %s, want 200", body, a.status, a.body)
	}
}

// Point 10: the left side of a bind that a realm makes for itself is no left
// side of another bind of the realm, not below one and not above one. A maker's
// bind that meets one is refused, and Show says who made each.
func TestPoint10ABindThatARealmMakesMeetsNoOtherBind(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "svc", "svc/bsky")
	f.daemonIn(t, "svc/bsky", "read", "read")
	newNamed(t, root, `{"name":"d","bind":{"/s":"./svc/bsky","/m/n":"/test.A","/sealab.realm":"/sealab.realm"}}`)
	f.realms(t, "d/bot")
	f.daemonIn(t, "d/bot", "inbox", "inbox")
	task := f.taskIn(t, "d")
	for _, left := range []string{"/s", "/s/x", "/m", "/m/n", "/m/n/o"} {
		refusedTaken(t, task, realmSvc+"/Bind", `{"bind":{"`+left+`":"./bot/inbox"}}`)
	}
	refusedTaken(t, task, realmSvc+"/Bind", `{"bind":{"/q":"./bot/inbox","/q/r":"./bot/inbox"}}`)
	bindTaken(t, task, `{"bind":{"/p/q":"./bot/inbox"}}`)
	for _, left := range []string{"/p", "/p/q", "/p/q/r"} {
		refusedTaken(t, task, realmSvc+"/Bind", `{"bind":{"`+left+`":"./bot/inbox"}}`)
		refusedTaken(t, root, realmSvc+"/Bind", `{"realm":"d","bind":{"`+left+`":"/test.A"}}`)
		refusedTaken(t, root, realmSvc+"/Bind", `{"realm":"d","bind":{"`+left+`":"./bot/inbox"}}`)
	}
	reaches(t, task, "/p/q/Call", "d/bot /inbox/Call")
	want := map[string]bool{"/s": false, "/m/n": false, "/sys/realm": false, "/p/q": true}
	if got := madeByRealm(t, root, "d"); jsonOf(got) != jsonOf(want) {
		t.Errorf("Show of d gives own %v, want %v", got, want)
	}
	var shown struct{ Services []map[string]any }
	json.Unmarshal(mustCall(t, task, "POST", realmSvc+"/Show", `{}`).body, &shown)
	for _, e := range shown.Services {
		if own, _ := e["own"].(bool); own != (e["name"] == "/p/q") {
			t.Errorf("Show of the caller's realm gives %v", e)
		}
	}
}

// Point 10a: a name that a daemon or a task serves is a bind of its realm, its
// own, and a maker's bind below it is refused.
func TestPoint10aAServedNameIsABindOfItsRealm(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "r")
	f.daemonIn(t, "r", "inbox", "inbox")
	spawnIn(t, root, servingBody("r", "mail"))
	if got, want := madeByRealm(t, root, "r"), map[string]bool{"/inbox": true, "/mail": true}; jsonOf(got) != jsonOf(want) {
		t.Errorf("Show of r gives own %v, want %v", got, want)
	}
	for _, left := range []string{"/inbox/x", "/mail/x"} {
		refusedTaken(t, root, realmSvc+"/Bind", `{"realm":"r","bind":{"`+left+`":"/test.A"}}`)
	}
}

// localDaemon makes a daemon in realm that serves name and binds no name, and a
// server for it.
func (f *serveFixture) localDaemon(t *testing.T, realm, label, name string) string {
	t.Helper()
	d := callOK(t, rootCaller(f.l), taskSvc+"/NewDaemon", `{"name":"`+label+`","realm":"`+realm+`","image":"img","args":["run"],"serve":["`+name+`"],"local":true}`)["id"].(string)
	f.daemonLive(t, d)
	f.bind(t, d, name, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Write([]byte(`{"service":"` + name + `","description":"d","endpoints":[]}`))
			return
		}
		w.Write([]byte(realm + " " + r.URL.Path))
	}))
	return d
}

// Point 10a: a daemon made local serves ./NAME. No given name is checked, the
// Linker makes no bind, and ShowDaemon says so.
func TestPoint10aALocalDaemonHasNoBind(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"r","bind":{"/inbox":"/test.A","/sealab.realm":"/sealab.realm"}}`)
	d := f.localDaemon(t, "r", "in", "inbox")
	if shown := callOK(t, root, taskSvc+"/ShowDaemon", `{"daemon":"`+d+`","realm":"r"}`); shown["local"] != true {
		t.Errorf("ShowDaemon gives %v, want local", shown)
	}
	task := f.taskIn(t, "r")
	reaches(t, task, "/inbox/Call", hostAnswer("test.A", "/Call"))
	newNamed(t, root, `{"name":"q","bind":{"/x":"./r/inbox"}}`)
	reaches(t, f.taskIn(t, "q"), "/x/Call", "r /inbox/Call")
	// The realm binds the local name for itself, under a given name of its
	// choice.
	bindTaken(t, task, `{"bind":{"/mine":"./inbox"}}`)
	reaches(t, task, "/mine/Call", "r /inbox/Call")
	if got, want := madeByRealm(t, root, "r"), map[string]bool{"/inbox": false, "/mine": true, "/sys/realm": false}; jsonOf(got) != jsonOf(want) {
		t.Errorf("Show of r gives own %v, want %v", got, want)
	}
}

// Point 10a: the check of a taken name reads what each daemon and each task of
// the realm serves, local or not.
func TestPoint10aALocalNameIsTakenOnce(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "r")
	f.localDaemon(t, "r", "in", "inbox")
	callOK(t, root, taskSvc+"/Spawn", `{"realm":"r","image":"img","serve":["mail"],"local":true}`)
	for _, name := range []string{"inbox", "mail"} {
		for _, local := range []string{"true", "false"} {
			refusedTaken(t, root, taskSvc+"/NewDaemon", `{"name":"two","realm":"r","image":"img","serve":["`+name+`"],"local":`+local+`}`)
			refusedTaken(t, root, taskSvc+"/Spawn", `{"realm":"r","image":"img","serve":["`+name+`"],"local":`+local+`}`)
		}
	}
}

// Point 10a: local goes with serve.
func TestPoint10aLocalGoesWithServe(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "r")
	for path, body := range map[string]string{
		"/NewDaemon": `{"name":"two","realm":"r","image":"img","local":true}`,
		"/Spawn":     `{"realm":"r","image":"img","local":true}`,
	} {
		if a := mustCall(t, root, "POST", taskSvc+path, body); a.status != http.StatusBadRequest || !strings.Contains(messageOf(a), "local goes with serve") {
			t.Errorf("%s %s answers %d %s", path, body, a.status, a.body)
		}
	}
}

// Point 10a: a local name makes no bind at the start of a task, at the removal
// of a daemon or at a restore, also where a realm below holds the given name of
// the same spelling.
func TestPoint10aALocalNameMakesNoBindAtARemovalOrARestore(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"r","bind":{"/inbox":"/test.A"}}`)
	newNamed(t, root, `{"name":"r/below","bind":["/inbox"]}`)
	f.realms(t, "q")
	d := f.localDaemon(t, "r", "in", "inbox")
	f.localDaemon(t, "q", "in", "inbox")
	task := callOK(t, root, taskSvc+"/Spawn", `{"realm":"q","image":"img","serve":["mail"],"local":true}`)["id"].(string)
	if got := madeByRealm(t, root, "q"); len(got) != 0 {
		t.Errorf("q holds %v, want nothing", got)
	}
	f.restart(t, nil)
	root = rootCaller(f.l)
	if got := madeByRealm(t, root, "q"); len(got) != 0 {
		t.Errorf("q holds %v after a restore, want nothing", got)
	}
	callOK(t, root, taskSvc+"/Stop", `{"task":"`+task+`"}`)
	callOK(t, root, taskSvc+"/RemoveDaemon", `{"daemon":"`+d+`","realm":"r"}`)
	f.restart(t, nil)
	root = rootCaller(f.l)
	for _, realm := range []string{"r", "r/below"} {
		if got, want := madeByRealm(t, root, realm), map[string]bool{"/inbox": false}; jsonOf(got) != jsonOf(want) {
			t.Errorf("%s holds %v, want %v", realm, got, want)
		}
	}
	if got := madeByRealm(t, root, "q"); len(got) != 0 {
		t.Errorf("q holds %v, want nothing", got)
	}
}

// waits fails the test unless the Bind is refused because a task or a daemon
// runs.
func waits(t *testing.T, c caller, body string) {
	t.Helper()
	a := mustCall(t, c, "POST", realmSvc+"/Bind", body)
	if m := messageOf(a); a.status != http.StatusBadRequest || !strings.Contains(m, "only a change that adds names, images, networks, devices or tethers") {
		t.Errorf("Bind %s answers %d %s, want the refusal of a change that waits", body, a.status, a.body)
	}
}

// Point 11: a bind whose left side is below or above another left side of the
// realm waits for each task and each daemon of the realm, and of each realm
// below that reaches the path. A bind that only adds a path does not wait.
func TestPoint11ABindThatChangesWhereAPathLeadsWaits(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "svc", "svc/bsky")
	f.daemonIn(t, "svc/bsky", "read", "read")
	// The root lends a set under /lib.
	bindTaken(t, root, `{"bind":{"/lib":"./svc/bsky"}}`)
	newNamed(t, root, `{"name":"d","bind":{"/s":"./svc/bsky","/t":"./svc/bsky","/a/b/c":"/test.A"}}`)
	newNamed(t, root, `{"name":"d/e","bind":{"/w":"/s"}}`)
	newNamed(t, root, `{"name":"d/e/deep","bind":{"/v":"/w"}}`)
	newNamed(t, root, `{"name":"d/f","bind":["/t","/a/b/c"]}`)
	stop := func(task string) { callOK(t, root, taskSvc+"/Stop", `{"task":"`+task+`"}`) }

	// d/f reaches no path below /s, and of /a/b only what the longer bind
	// takes. It reaches what is below /t.
	task := spawnIn(t, root, `{"realm":"d/f","image":"img"}`)
	bindTaken(t, root, `{"realm":"d","bind":{"/s/x":"/test.A"}}`)
	bindTaken(t, root, `{"realm":"d","bind":{"/a/b":"/lib"}}`)
	waits(t, root, `{"realm":"d","bind":{"/t/y":"/test.A"}}`)
	stop(task)

	for _, realm := range []string{"d", "d/e", "d/e/deep"} {
		task = spawnIn(t, root, `{"realm":"`+realm+`","image":"img"}`)
		waits(t, root, `{"realm":"d","bind":{"/s/y":"/test.A"}}`)
		stop(task)
	}
	task = spawnIn(t, root, `{"realm":"d","image":"img"}`)
	waits(t, root, `{"realm":"d","bind":{"/a":"/lib"}}`)
	waits(t, root, `{"realm":"d","bind":{"/n":"/test.A","/a":"/lib"}}`)
	// Two new paths, one below the other, change no name that led somewhere.
	bindTaken(t, root, `{"realm":"d","bind":{"/k":"/lib","/k/j":"/test.A"}}`)
	bindTaken(t, root, `{"realm":"d","bind":{"/n":"/test.A"}}`)
	stop(task)
	bindTaken(t, root, `{"realm":"d","bind":{"/s/y":"/test.A"}}`)

	f.daemonIn(t, "d/e", "srv", "srv")
	waits(t, root, `{"realm":"d","bind":{"/s/z":"/test.A"}}`)
}

// explain returns the answer of Explain, without the reason, which is returned
// apart.
func explain(t *testing.T, c caller, body string) (string, string) {
	t.Helper()
	a := mustCall(t, c, "POST", realmSvc+"/Explain", body)
	var out map[string]any
	if a.status != http.StatusOK || json.Unmarshal(a.body, &out) != nil {
		t.Errorf("Explain %s answers %d %s", body, a.status, a.body)
		return "", ""
	}
	reason, _ := out["reason"].(string)
	delete(out, "reason")
	// The step and the realm of a server of fakeHost are of the tests alone.
	if out["realm"] == "zztests" {
		steps := out["steps"].([]any)
		out["steps"] = steps[:len(steps)-1]
		delete(out, "realm")
	}
	return jsonOf(out), reason
}

// wantExplained fails the test unless Explain answers want, apart from the
// reason, which holds the reason given.
func wantExplained(t *testing.T, c caller, body, want, reason string) {
	t.Helper()
	got, why := explain(t, c, body)
	var w map[string]any
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatal(err)
	}
	if got != jsonOf(w) {
		t.Errorf("Explain %s answers %s, want %s", body, got, want)
	}
	if reason == "" && why != "" || !strings.Contains(why, reason) {
		t.Errorf("Explain %s gives the reason %q, want %q", body, why, reason)
	}
}

// Point 12: Explain gives each step from a path to its server, as far as the
// caller's own names go, and names no realm above the caller.
func TestPoint12ExplainGivesEachStep(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "svc", "svc/bsky")
	read := f.daemonIn(t, "svc/bsky", "read", "read")
	newNamed(t, root, `{"name":"d","bind":{"/m":"./svc/bsky","/h":"/test.A","/sealab.realm":"/sealab.realm"}}`)
	f.realms(t, "d/bot")
	f.daemonIn(t, "d/bot", "inbox", "inbox")
	newNamed(t, root, `{"name":"d/e","bind":["/m","/sealab.realm"]}`)
	task := f.taskIn(t, "d")
	bindTaken(t, task, `{"bind":{"/in":"./bot/inbox"}}`)

	wantExplained(t, task, `{"path":"/in/Call/x"}`, `{"steps":[{"from":"/in","to":"./bot/inbox","path":"./bot/inbox/Call/x"}],"end":"server","realm":"bot","daemon":"inbox","name":"inbox","rest":"Call/x"}`, "")
	wantExplained(t, task, `{"path":"/m/read"}`, `{"steps":[{"from":"/m"}],"end":"above"}`, "")
	wantExplained(t, task, `{"realm":"e","path":"/m/read"}`, `{"steps":[{"realm":"e","from":"/m","to":"/m","path":"/m/read"},{"from":"/m"}],"end":"above"}`, "")
	wantExplained(t, task, `{"path":"./bot/inbox"}`, `{"steps":[],"end":"server","realm":"bot","daemon":"inbox","name":"inbox"}`, "")
	wantExplained(t, task, `{"path":"./bot"}`, `{"steps":[],"end":"set"}`, "")
	wantExplained(t, task, `{"path":"./none"}`, `{"steps":[],"end":"unavailable"}`, "no daemon or realm")
	wantExplained(t, task, `{"path":"/none/x"}`, `{"steps":[],"end":"not_found"}`, "no bind")
	wantExplained(t, root, `{"realm":"d/e","path":"/m/read"}`, `{"steps":[{"realm":"d/e","from":"/m","to":"/m","path":"/m/read"},{"realm":"d","from":"/m","to":"./svc/bsky","path":"./svc/bsky/read"}],"end":"server","realm":"svc/bsky","daemon":"read","name":"read"}`, "")
	wantExplained(t, root, `{"path":"/test.A/Call"}`, `{"steps":[],"end":"server","name":"test.A","rest":"Call"}`, "")
	wantExplained(t, root, `{"realm":"d","path":"/h"}`, `{"steps":[{"realm":"d","from":"/h","to":"/test.A","path":"/test.A"}],"end":"server","name":"test.A"}`, "")
	for _, body := range []string{`{"path":"/m/read"}`, `{"realm":"e","path":"/m/read"}`} {
		if a := mustCall(t, task, "POST", realmSvc+"/Explain", body); strings.Contains(string(a.body), "svc") {
			t.Errorf("Explain %s names what is above the caller: %s", body, a.body)
		}
	}
	callOK(t, root, taskSvc+"/StopDaemon", `{"daemon":"`+read+`","realm":"svc/bsky"}`)
	wantExplained(t, root, `{"realm":"d","path":"/m/read"}`, `{"steps":[{"realm":"d","from":"/m","to":"./svc/bsky","path":"./svc/bsky/read"}],"end":"unavailable"}`, "stopped")

	wantCodeOf(t, mustCall(t, f.taskIn(t, "d/e"), "POST", realmSvc+"/Explain", `{"realm":"d","path":"/in"}`), http.StatusNotFound, "not_found")
	wantCodeOf(t, mustCall(t, task, "POST", realmSvc+"/Explain", `{"path":"in"}`), http.StatusBadRequest, "invalid_argument")
}

// Point 10a: a local daemon that a restore holds keeps its name, makes no bind
// of it, and stays reached by the local path, which answers unavailable.
func TestPoint10aAHeldLocalDaemonKeepsItsNameAndMakesNoBind(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "r")
	held := f.localDaemon(t, "r", "in", "inbox")
	newNamed(t, root, `{"name":"q","bind":{"/x":"./r/inbox"}}`)
	f.restart(t, map[string]map[string]any{held: {"cron": "bad cron"}})
	root = rootCaller(f.l)
	// A second name of the realm sets what the realm holds again.
	f.daemonIn(t, "r", "other", "other")
	if got, want := madeByRealm(t, root, "r"), map[string]bool{"/other": true}; jsonOf(got) != jsonOf(want) {
		t.Errorf("r holds %v, want %v", got, want)
	}
	reaches(t, f.taskIn(t, "q"), "/x/Call", "unavailable")
	refusedTaken(t, root, taskSvc+"/NewDaemon", `{"name":"two","realm":"r","image":"img","serve":["inbox"],"local":true}`)
}

// Point 12: Explain says that a bind below a server leads nowhere, and why.
func TestPoint12ExplainStopsAtABindThatIsBelowAServer(t *testing.T) {
	f, _ := hiddenFixture(t, func(caller) {})
	root := rootCaller(f.l)
	wantExplained(t, root, `{"realm":"o","path":"/b/y"}`, `{"steps":[{"realm":"o","from":"/b/y","to":"/lib/o.z","path":"/lib/o.z"}],"end":"unavailable"}`, "the bind of /b/y is below /b, which leads to a server")
}

// Point 12: a left side names a bind in one realm alone. Explain gives each
// step up to the bind that is below a server, past a bind of a realm below with
// the same left side.
func TestPoint12ExplainStopsInTheRealmOfTheBindThatIsBelowAServer(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "o", "o/s", "o/x")
	f.daemonIn(t, "o/x", "m", "m")
	newNamed(t, root, `{"name":"p","bind":{"/a":"./o/s","/a/b":"./o/x/m"}}`)
	newNamed(t, root, `{"name":"p/k","bind":["/a/b"]}`)
	f.daemonIn(t, "o", "s", "s")
	wantExplained(t, root, `{"realm":"p/k","path":"/a/b"}`, `{"steps":[{"realm":"p/k","from":"/a/b","to":"/a/b","path":"/a/b"},{"realm":"p","from":"/a/b","to":"./o/x/m","path":"./o/x/m"}],"end":"unavailable"}`, "the bind of /a/b is below /a, which leads to a server")
}

// Point 12: a server that is a task is named by its id.
func TestPoint12ExplainNamesATaskThatServes(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "r")
	task := spawnIn(t, root, servingBody("r", "mail"))
	wantExplained(t, root, `{"realm":"r","path":"/mail"}`, `{"steps":[{"realm":"r","from":"/mail","to":"./mail","path":"./mail"}],"end":"server","realm":"r","task":"`+task+`","name":"mail"}`, "")
}

// Point 12: Explain answers for a name of the root as a call does: a bind of
// one that is gone leads to nothing. It gives the step from the root to sys, and
// a server of sys, which is no daemon and no task.
func TestPoint12ExplainGoesIntoSys(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	d := newNamed(t, root, `{"name":"d","bind":["/sealab.realm"]}`)
	// The root lost the name team.gone after d was bound to it.
	f.restart(t, map[string]map[string]any{d: {"services": map[string]string{"/g": "/team.gone", "/sealab.realm": "/sealab.realm"}}})
	root = rootCaller(f.l)
	wantExplained(t, root, `{"realm":"d","path":"/g"}`, `{"steps":[{"realm":"d","from":"/g","to":"/team.gone","path":"/team.gone"}],"end":"unavailable"}`, "no daemon or realm")
	wantExplained(t, root, `{"realm":"d","path":"/sealab.realm/Show"}`, `{"steps":[{"realm":"d","from":"/sys/realm","to":"/sys/realm","path":"/sys/realm/Show"},{"from":"/sys","to":"./sys","path":"./sys/realm/Show"}],"end":"server","realm":"sys","name":"realm","rest":"Show"}`, "")
	wantExplained(t, root, `{"path":"/telemetry/write"}`, `{"steps":[{"from":"/telemetry","to":"./sys/telemetry","path":"./sys/telemetry/write"}],"end":"server","realm":"sys/telemetry","name":"write"}`, "")
	wantExplained(t, root, `{"path":"./sys/task"}`, `{"steps":[],"end":"server","realm":"sys","name":"task"}`, "")
	wantExplained(t, root, `{"path":"/team.gone"}`, `{"steps":[],"end":"not_found"}`, "no bind")
}
