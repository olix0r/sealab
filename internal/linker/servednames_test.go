package linker

import (
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/host"
)

// Nothing in this change makes a served name or an inward name: each test
// writes the record that holds one.

// putRecord sets the members of the record of id while no Linker runs.
func putRecord(t *testing.T, l *Linker, id string, set map[string]any) {
	t.Helper()
	rec := readRecordMap(t, l, id)
	for k, v := range set {
		rec[k] = v
	}
	writeRecordMap(t, l, id, rec)
}

// serveFixture has the realm a, the realm a/b below it, and a daemon srv in b.
type serveFixture struct {
	fr           *fakeRunner
	l            *Linker
	dir          string
	log          *lockedBuffer
	a, b, daemon string
	telemetry    chan sent
	// intake, when set before a restart, is the telemetry service of the
	// host in place of the stand-in that gives to telemetry.
	intake http.Handler
	// svc, when set before a restart, serves serviceA.
	svc http.Handler
	// more, when set, changes the Config after the members above.
	more func(*Config)
	// seenCalls is the number of calls that the Runner had when the Linker
	// last stopped, or when a test last set it.
	seenCalls int
}

func newServeFixture(t *testing.T) *serveFixture {
	t.Helper()
	f := &serveFixture{fr: newFakeRunner(), log: &lockedBuffer{}, telemetry: make(chan sent, 64)}
	l, dir := newTestLinker(t, f.fr, f.config)
	f.l, f.dir = l, dir
	root := rootCaller(l)
	f.a = newNamed(t, root, `{"name":"a","bind":["/`+serviceA+`","/test.B"]}`)
	f.b = newNamed(t, root, `{"name":"a/b"}`)
	f.daemon = callOK(t, root, taskSvc+"/NewDaemon", `{"name":"srv","realm":"a/b","image":"img","args":["run"]}`)["id"].(string)
	return f
}

func (f *serveFixture) config(c *Config) {
	// Debug, so that a line that a server's failure writes at Debug is seen.
	c.Log = slog.New(slog.NewJSONHandler(f.log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	c.Services = namesTable()
	intake := f.intake
	if intake == nil {
		intake = telemetryStandIn(f.telemetry, http.StatusOK)
	}
	c.Services.(*fakeHost).put(host.TelemetryWriteName, intake)
	if f.svc != nil {
		c.Services.(*fakeHost).put(serviceA, f.svc)
	}
	if f.more != nil {
		f.more(c)
	}
}

// restart stops the Linker, applies set to the records, and starts a Linker
// on them.
func (f *serveFixture) restart(t *testing.T, set map[string]map[string]any) {
	t.Helper()
	if err := f.l.Close(); err != nil {
		t.Fatal(err)
	}
	f.seenCalls = len(f.fr.callLog())
	for id, m := range set {
		putRecord(t, f.l, id, m)
	}
	f.l = relink(t, f.fr, f.l, f.config)
}

// lastTaskOf returns the id of the last task that the Linker asked the Runner to
// start for the daemon, or "".
func lastTaskOf(fr *fakeRunner, daemon string) string {
	calls := fr.callLog()
	for i := len(calls) - 1; i >= 0; i-- {
		if w := strings.Fields(calls[i]); len(w) == 3 && w[0] == "Start" && strings.HasSuffix(w[1], daemon) {
			return w[2]
		}
	}
	return ""
}

// daemonLive waits until daemonStarted holds. The task's directory is there
// until the task ends, so a socket that a test binds after this stays.
func (f *serveFixture) daemonLive(t *testing.T, daemon string) {
	t.Helper()
	waitFor(t, func() bool { return f.daemonStarted(daemon) })
}

// daemonStarted reports whether the Runner has a Start of a task of the daemon,
// a start whose scope ends in the daemon's id, that is after seenCalls or whose
// task runs. A Linker that restarts keeps a task that runs, and makes no Start
// for it.
func (f *serveFixture) daemonStarted(daemon string) bool {
	running := f.fr.running()
	for i, c := range f.fr.callLog() {
		if w := strings.Fields(c); len(w) == 3 && w[0] == "Start" && strings.HasSuffix(w[1], daemon) {
			if i >= f.seenCalls || running[w[2]] {
				return true
			}
		}
	}
	return false
}

// leaks fails the test when text holds a token of the Linker's own.
func leaks(t *testing.T, what, text string) {
	t.Helper()
	if strings.Contains(text, "@") {
		t.Errorf("%s holds a token: %s", what, text)
	}
}

// A realm below that holds a name that a daemon of the realm above serves
// restores, and a call of the name answers unavailable.
func TestARealmHoldsANameThatADaemonOfTheRealmAboveServes(t *testing.T) {
	f := newServeFixture(t)
	// The daemon srv is in a/b, so the name is a/b's own, and a/b is the
	// realm above a realm c.
	root := rootCaller(f.l)
	c := newNamed(t, root, `{"name":"a/b/c"}`)
	f.restart(t, map[string]map[string]any{
		f.daemon: {"serve": []string{"inbox"}},
		c:        {"services": map[string]string{"inbox": "inbox"}},
	})
	root = rootCaller(f.l)
	if got := showOf(t, root, "a/b/c"); len(got["services"].([]any)) != 1 {
		t.Fatalf("Show of a/b/c gives %v, want the name inbox", got)
	}
	id := spawnIn(t, root, `{"realm":"a/b/c","image":"img"}`)
	task := socketCaller(socketOf(f.dir, id))
	for _, path := range []string{"/inbox/Call", "/inbox"} {
		method := "POST"
		if path == "/inbox" {
			method = "GET"
		}
		a := mustCall(t, task, method, path, `{}`)
		wantCodeOf(t, a, http.StatusServiceUnavailable, "unavailable")
		leaks(t, "the answer of "+path, string(a.body))
	}
	leaks(t, "the log", f.log.String())
	// The call has a span, and the Linker names no service of the host in it.
	deadline := time.After(300 * time.Millisecond)
	for done := false; !done; {
		select {
		case s := <-f.telemetry:
			for _, sp := range s.spans {
				leaks(t, "a span", fmt.Sprint(sp))
				if v := attrValue(sp, "sealab.host_service"); strings.HasPrefix(fmt.Sprint(sp["name"]), "inbox") && v != nil {
					t.Errorf("the span of the call of inbox names the host service %v", v)
				}
			}
		case <-deadline:
			done = true
		}
	}
}

// A realm's inward name restores when the realm below serves its target.
func TestARealmRestoresWithAnInwardName(t *testing.T) {
	f := newServeFixture(t)
	f.restart(t, map[string]map[string]any{
		f.daemon: {"serve": []string{"inbox"}},
		f.a:      {"own": map[string]string{"bot": "b/inbox"}},
	})
	root := rootCaller(f.l)
	got := showOf(t, root, "a")
	if names := nameList(got); !slices.Contains(names, "bot") {
		t.Fatalf("Show of a gives the names %v, want bot among them", names)
	}
	id := spawnIn(t, root, `{"realm":"a","image":"img"}`)
	a := mustCall(t, socketCaller(socketOf(f.dir, id)), "POST", "/bot/Call", `{}`)
	wantCodeOf(t, a, http.StatusServiceUnavailable, "unavailable")
	leaks(t, "the answer", string(a.body))
}

// nameList returns the names of the services of a Show.
func nameList(show map[string]any) []string {
	var out []string
	for _, s := range show["services"].([]any) {
		out = append(out, s.(map[string]any)["name"].(string))
	}
	return out
}

// An exact Bind that changes a limit keeps an inward name that a realm below
// holds and one that a daemon below serves, and drops one that nothing
// serves and no realm below holds.
func TestAnExactBindKeepsAnInwardNameThatSomethingServesOrHolds(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	cRealm := newNamed(t, root, `{"name":"a/c"}`)
	// StopDaemon returns when the task has ended. A restore of a record that
	// says stopped ends it later, and the Bind is refused while it runs.
	callOK(t, root, taskSvc+"/StopDaemon", `{"daemon":"srv","realm":"a/b"}`)
	f.restart(t, map[string]map[string]any{
		f.daemon: {"serve": []string{"inbox"}},
		f.a: {"own": map[string]string{
			"served": "b/inbox",
			"held":   "b/gone",
			"nobody": "b/other",
		}},
		cRealm: {"services": map[string]string{"held": "held"}},
	})
	root = rootCaller(f.l)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"a","exact":true,"cpu_max":1000,"images":{"img":"img"},"bind":["/`+serviceA+`"]}`)
	got := nameList(showOf(t, root, "a"))
	for name, want := range map[string]bool{"served": true, "held": true, "nobody": false} {
		if slices.Contains(got, name) != want {
			t.Errorf("after the exact Bind a holds %v: %s kept is %v, want %v", got, name, !want, want)
		}
	}
	if own, _ := readRecordMap(t, f.l, f.a)["own"].(map[string]any); len(own) != 2 {
		t.Errorf("the record of a holds the inward names %v, want two", own)
	}
}

// A Bind of a maker never replaces an inward name or a served name.
func TestABindDoesNotReplaceAnInwardOrAServedName(t *testing.T) {
	f := newServeFixture(t)
	f.restart(t, map[string]map[string]any{
		f.daemon: {"serve": []string{"inbox"}},
		f.a:      {"own": map[string]string{"bot": "b/inbox"}},
	})
	root := rootCaller(f.l)
	// inbox is a served name of a/b.
	for _, c := range []struct{ realm, name string }{{"a", "bot"}, {"a/b", "inbox"}} {
		for _, exact := range []string{"false", "true"} {
			body := `{"realm":"` + c.realm + `","exact":` + exact + `,"bind":{"/` + c.name + `":"/test.B"}}`
			wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", body), http.StatusConflict, "already_exists")
		}
	}
	if own, _ := readRecordMap(t, f.l, f.a)["own"].(map[string]any); own["bot"] != "b/inbox" {
		t.Errorf("the record of a holds %v", own)
	}
}

// The names that the maker bound, the inward names and the served names count
// together toward the bound, at a Bind and at a restore.
func TestThreeKindsOfNamesCountTogether(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	// 40 names of the maker, 20 inward, and the rest served.
	bound := map[string]string{}
	own := map[string]string{}
	var serve []string
	for i := 0; i < 40; i++ {
		bound[fmt.Sprintf("m%d", i)] = "test.B"
	}
	for i := 0; i < 20; i++ {
		own[fmt.Sprintf("o%d", i)] = fmt.Sprintf("b/o%d", i)
	}
	for i := 0; i < maxNames-60; i++ {
		serve = append(serve, fmt.Sprintf("s%d", i))
	}
	// a/b serves names, and a holds those of its own daemon: put the daemon
	// in a for the served names.
	d := callOK(t, root, taskSvc+"/NewDaemon", `{"name":"srv2","realm":"a","image":"img","args":["run"]}`)["id"].(string)
	f.restart(t, map[string]map[string]any{
		f.a: {"services": bound, "own": own},
		d:   {"serve": serve},
	})
	root = rootCaller(f.l)
	if got := nameList(showOf(t, root, "a")); len(got) != maxNames {
		t.Fatalf("a holds %d names, want %d", len(got), maxNames)
	}
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"a","bind":{"/one.more":"/test.B"}}`), http.StatusBadRequest, "invalid_argument")
	// A record with one name more than the bound is held.
	f.restart(t, map[string]map[string]any{d: {"serve": append(serve, "extra")}})
	if a := mustCall(t, rootCaller(f.l), "POST", realmSvc+"/Show", `{"realm":"a"}`); a.status != http.StatusNotFound {
		t.Errorf("Show of the realm with %d names answers %d %s, want not_found", maxNames+1, a.status, a.body)
	}
}

// Show and GET / list an inward name and a served name with no destination,
// and no protocol where no server answers, and none gives the token of the
// Linker.
func TestShowAndGETListAnInwardAndAServedNameWithNoToken(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	cRealm := newNamed(t, root, `{"name":"a/b/c"}`)
	f.restart(t, map[string]map[string]any{
		f.daemon: {"serve": []string{"inbox"}},
		f.b:      {"own": map[string]string{"bot": "srv/x"}},
		cRealm:   {"services": map[string]string{"inbox": "inbox", "bot": "bot"}},
	})
	root = rootCaller(f.l)
	for _, ref := range []string{"a/b", "a/b/c"} {
		got := showOf(t, root, ref)
		names := nameList(got)
		for _, want := range []string{"inbox", "bot"} {
			if !slices.Contains(names, want) {
				t.Errorf("Show of %s gives the names %v, want %s", ref, names, want)
			}
		}
		for _, s := range got["services"].([]any) {
			e := s.(map[string]any)
			if e["to"] != nil || e["protocol"] != nil {
				t.Errorf("Show of %s gives %v, want no to and no protocol", ref, e)
			}
		}
		raw := mustCall(t, root, "POST", realmSvc+"/Show", `{"realm":"`+ref+`"}`)
		leaks(t, "Show of "+ref, string(raw.body))
	}
	// The realm lists its names to its own task.
	id := spawnIn(t, root, `{"realm":"a/b/c","image":"img"}`)
	task := socketCaller(socketOf(f.dir, id))
	own := mustCall(t, task, "POST", realmSvc+"/Show", `{}`)
	leaks(t, "Show of the caller's realm", string(own.body))
	// A task that does not answer is no fault of the host's.
	for _, line := range logLines(t, f.log, "no description") {
		if line["level"] != "DEBUG" {
			t.Errorf("Show logged %v", line)
		}
	}
	index := mustCall(t, task, "GET", "/", "")
	leaks(t, "GET /", string(index.body))
	if !strings.Contains(string(index.body), `"service":"/inbox"`) {
		t.Errorf("GET / does not list inbox: %s", index.body)
	}
	leaks(t, "the log", f.log.String())
}

// daemonStarted takes a Start of before a restart for the task that runs
// through the restart, and for no task that has ended.
func TestDaemonStartedTakesAnEarlierStartOnlyOfATaskThatRuns(t *testing.T) {
	f := newServeFixture(t)
	f.daemonLive(t, f.daemon)
	f.restart(t, nil)
	f.daemonLive(t, f.daemon)
	callOK(t, rootCaller(f.l), taskSvc+"/StopDaemon", `{"daemon":"srv","realm":"a/b"}`)
	if f.daemonStarted(f.daemon) {
		t.Error("a task that ended after the restart counts as started")
	}
	f.restart(t, nil)
	if f.daemonStarted(f.daemon) {
		t.Error("a task that ended before the restart counts as started")
	}
}

// taskOf starts a task in realm, and returns the caller of its socket.
func (f *serveFixture) taskOf(t *testing.T, realm string) caller {
	t.Helper()
	return socketCaller(socketOf(f.dir, spawnIn(t, rootCaller(f.l), `{"realm":"`+realm+`","image":"img"}`)))
}
