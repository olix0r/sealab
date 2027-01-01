package linker

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// rootFixture has the realm svc directly below the root, with a daemon that
// serves inbox and other, beside the realms of serveFixture. The realm a holds
// test.B, a service of the system.
type rootFixture struct {
	*serveFixture
	svc, server string
}

func newRootFixture(t *testing.T) *rootFixture {
	t.Helper()
	f := &rootFixture{serveFixture: newServeFixture(t)}
	root := rootCaller(f.l)
	f.svc = newNamed(t, root, `{"name":"svc"}`)
	f.server = callOK(t, root, taskSvc+"/NewDaemon", `{"name":"srv","realm":"svc","image":"img","args":["run"],"serve":["inbox","other"]}`)["id"].(string)
	return f
}

func (f *rootFixture) host() *fakeHost { return hostIn(f.l) }

// without takes the service name away from the host.
func (f *rootFixture) without(name string) {
	f.host().put(name, nil)
}

// taskIn returns a caller that is a new task of the realm.
func (f *rootFixture) taskIn(t *testing.T, realm string) caller {
	t.Helper()
	return socketCaller(socketOf(f.dir, spawnIn(t, rootCaller(f.l), `{"realm":"`+realm+`","image":"img"}`)))
}

// rootImages is the member images of a Bind of the root that keeps the word
// that the realms of a rootFixture hold.
const rootImages = `"images":{"img":"localhost/img"}`

// rootOwn returns the names that the record of the root holds.
func rootOwn(t *testing.T, l *Linker) map[string]any {
	t.Helper()
	own, _ := readRecordMap(t, l, "root-realm")["own"].(map[string]any)
	return own
}

// The host binds a name that a daemon of a realm directly below serves, and
// lists, describes and calls it as a name of the host. A name that the root
// did not bind is not called from the host. A restart keeps the name.
func TestTheRootBindsAServedNameAndKeepsItAfterARestart(t *testing.T) {
	f := newRootFixture(t)
	root := rootCaller(f.l)
	f.bind(t, f.server, "inbox", stating("inbox", proto))
	wantCodeOf(t, mustCall(t, root, "POST", "/inbox/Call", `{}`), http.StatusNotFound, "not_found")
	shown := callOK(t, root, realmSvc+"/Bind", `{"bind":{"/bot":"./svc/inbox"}}`)
	if e := nameEntryOf(t, shown, "bot"); e["source"] != "svc/inbox" || e["protocol"] != proto {
		t.Errorf("the answer of Bind gives %v for bot", e)
	}
	check := func(t *testing.T) {
		t.Helper()
		root := rootCaller(f.l)
		if got := pathSeen(t, mustCall(t, root, "POST", "/bot/Call", `{}`)); got != "/inbox/Call" {
			t.Errorf("the server saw the path %s", got)
		}
		all := mustCall(t, root, "GET", "/", "")
		if strings.Contains(string(all.body), rootToken) {
			t.Errorf("GET / holds the token of a name: %s", all.body)
		}
		if e := readRoot(t, all).entry(t, "bot"); string(e["server"]) != "true" || e["error"] != nil {
			t.Errorf("GET / gives %s for bot", e)
		}
		if a := mustCall(t, root, "GET", "/bot", ""); a.status != http.StatusOK || !strings.Contains(string(a.body), `"service":"/bot"`) {
			t.Errorf("GET /bot answers %d %s", a.status, a.body)
		}
		wantCodeOf(t, mustCall(t, root, "POST", "/inbox/Call", `{}`), http.StatusNotFound, "not_found")
		if own := rootOwn(t, f.l); len(own) != 1 || own["bot"] != "svc/inbox" {
			t.Errorf("the record of the root holds %v", own)
		}
	}
	check(t)
	f.restart(t, nil)
	check(t)
	// The removal of the realm below leaves the name.
	callOK(t, rootCaller(f.l), realmSvc+"/Remove", `{"realm":"svc"}`)
	wantCodeOf(t, mustCall(t, rootCaller(f.l), "POST", "/bot/Call", `{}`), http.StatusServiceUnavailable, "unavailable")
}

// A Bind of the root has the refusals of a Bind of a realm's own task, and a
// name of a service of the system is refused too, up or down.
func TestARootBindRefusesWhatAnOwnBindRefuses(t *testing.T) {
	f := newRootFixture(t)
	root := rootCaller(f.l)
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/held":"./svc/other"}}`)
	for _, c := range []struct {
		body   string
		status int
		code   string
		want   string
	}{
		{`{}`, http.StatusBadRequest, "invalid_argument", "no name"},
		{`{"bind":{"/x":"./svc/inbox"},"cpu_max":1000}`, http.StatusBadRequest, "invalid_argument", "cpu_max"},
		{`{"bind":{"/x":"/inbox"}}`, http.StatusBadRequest, "invalid_argument", "REALM/.../NAME2"},
		{`{"bind":{"/sys/task":"./svc/inbox"}}`, http.StatusConflict, "already_exists", "/sys/task meets /sys, which the root holds for the system"},
		{`{"bind":{"/x":"./none/inbox"}}`, http.StatusNotFound, "not_found", "no realm none below"},
		{`{"bind":{"/x":"./svc/missing"}}`, http.StatusNotFound, "not_found", "no served name missing"},
		{`{"bind":{"/x":"./b/inbox"}}`, http.StatusNotFound, "not_found", "no realm b below"},
		{`{"bind":{"/held":"./svc/inbox"}}`, http.StatusConflict, "already_exists", "the host holds the name held"},
		{`{"bind":{"/fresh":"./svc/inbox","/sys/other":"./svc/inbox"}}`, http.StatusConflict, "already_exists", "/sys/other meets /sys, which the root holds for the system"},
	} {
		a := mustCall(t, root, "POST", realmSvc+"/Bind", c.body)
		wantCodeOf(t, a, c.status, c.code)
		if m := messageOf(a); !strings.Contains(m, c.want) {
			t.Errorf("%s: the message is %q, want %q", c.body, m, c.want)
		}
	}
	if own := rootOwn(t, f.l); len(own) != 1 {
		t.Errorf("the record of the root holds %v", own)
	}
	// The Linker's own form of the name is no name that a maker lends.
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/New", `{"name":"x","bind":{"/m":"@root:held"}}`), http.StatusBadRequest, "invalid_argument")
}

// The root lends the name as it lends a service of the system, under itself and
// under another name, and Show gives the root's name and its source.
func TestTheRootLendsANameThatItBound(t *testing.T) {
	f := newRootFixture(t)
	root := rootCaller(f.l)
	f.bind(t, f.server, "inbox", stating("inbox", proto))
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/bot":"./svc/inbox"}}`)
	newNamed(t, root, `{"name":"x","bind":["/bot","/sys/realm"]}`)
	newNamed(t, root, `{"name":"y","bind":{"/mail":"/bot"}}`)
	newNamed(t, root, `{"name":"x/z","bind":{"/deep":"/bot"}}`)
	for _, c := range []struct{ realm, name string }{{"x", "bot"}, {"y", "mail"}, {"x/z", "deep"}} {
		if got := pathSeen(t, mustCall(t, f.taskIn(t, c.realm), "POST", "/"+c.name+"/Call", `{}`)); got != "/inbox/Call" {
			t.Errorf("a call of %s saw the path %s", c.realm, got)
		}
		e := nameEntryOf(t, showOf(t, root, c.realm), c.name)
		if e["to"] != "bot" || e["source"] != "/svc/inbox" || e["protocol"] != proto {
			t.Errorf("Show of %s gives %v", c.realm, e)
		}
	}
	// A task names nothing above its realm.
	if e := nameEntryOf(t, showOf(t, f.taskIn(t, "x"), "z"), "deep"); e["to"] != "bot" || e["source"] != nil {
		t.Errorf("Show of z by a task of x gives %v", e)
	}
}

// A name of the root moves from one server to another: a realm that holds the
// name reaches each in turn, with no Bind of that realm and in the same task.
func TestANameOfTheRootMovesFromOneServerToAnother(t *testing.T) {
	f := newRootFixture(t)
	root := rootCaller(f.l)
	f.bind(t, f.server, "inbox", answering("inbox"))
	task := f.taskIn(t, "a")
	want := func(path string) {
		t.Helper()
		if got := pathSeen(t, mustCall(t, task, "POST", "/test.B/Call", `{}`)); got != path {
			t.Fatalf("the call saw the path %s, want %s", got, path)
		}
	}
	want("/test.B/Call")
	f.without("test.B")
	wantCodeOf(t, mustCall(t, task, "POST", "/test.B/Call", `{}`), http.StatusServiceUnavailable, "unavailable")
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/test.B":"./svc/inbox"}}`)
	want("/inbox/Call")
	if e := readRoot(t, mustCall(t, task, "GET", "/", "")).entry(t, "test.B"); e["error"] != nil {
		t.Errorf("GET / of the task gives %s", e)
	}
	callOK(t, root, realmSvc+"/Bind", `{"exact":true,`+rootImages+`}`)
	f.host().put("test.B", answering("test.B"))
	want("/test.B/Call")
}

// The line and the span of an ask for a name of the root name it as they name a
// service of the system, from the host and from a realm that holds it under
// another name, and also when nothing serves it.
func TestTheSpanOfACallIntoANameOfTheRootNamesItAsAServiceOfTheHost(t *testing.T) {
	f := newRootFixture(t)
	root := rootCaller(f.l)
	f.bind(t, f.server, "inbox", answering("inbox"))
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/bot":"./svc/inbox"}}`)
	newNamed(t, root, `{"name":"y","bind":{"/mail":"/bot"}}`)
	task := f.taskIn(t, "y")
	mustCall(t, root, "POST", "/bot/Host", `{}`)
	mustCall(t, task, "POST", "/mail/Task", `{}`)
	callOK(t, root, realmSvc+"/Remove", `{"realm":"svc"}`)
	wantCodeOf(t, mustCall(t, task, "POST", "/mail/Gone", `{}`), http.StatusServiceUnavailable, "unavailable")
	// asked counts the asks by the name that the caller holds: one of the host, and
	// two of the task.
	asked := map[string]int{"bot": 1, "mail": 2}
	// The line of an ask can come after its answer.
	var lines []map[string]any
	waitFor(t, func() bool {
		lines = slices.DeleteFunc(logLines(t, f.log, "connection"), func(l map[string]any) bool { return asked[l["service"].(string)] == 0 })
		return len(lines) >= 3
	})
	got := map[string]int{}
	for _, line := range lines {
		got[line["service"].(string)]++
		if line["host_service"] != "bot" {
			t.Errorf("the line of an ask is %v, want the host_service bot", line)
		}
	}
	if !maps.Equal(got, asked) {
		t.Errorf("the log has the asks %v, want %v", got, asked)
	}
	clear(got)
	for !maps.Equal(got, asked) {
		for _, sp := range nextOfAny(t, f.telemetry).spans {
			name, _ := attrValue(sp, "sealab.service")["stringValue"].(string)
			if asked[name] == 0 {
				continue
			}
			got[name]++
			if attrValue(sp, "sealab.host_service")["stringValue"] != "bot" || sp["name"] != "sealab.connection" {
				t.Errorf("the span of an ask is %v, want the host_service bot", sp)
			}
		}
	}
}

// With exact, the root holds the names of the call alone. A name that the call
// gives as it is stays though nothing serves it, and one that a realm holds
// goes: the realm keeps its name.
func TestAnExactRootBindTakesNamesAway(t *testing.T) {
	f := newRootFixture(t)
	root := rootCaller(f.l)
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/one":"./svc/inbox","/two":"./svc/other"}}`)
	newNamed(t, root, `{"name":"x","bind":["/one","/two"]}`)
	callOK(t, root, taskSvc+"/RemoveDaemon", `{"daemon":"srv","realm":"svc"}`)
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/two":"./svc/other"},"exact":true,`+rootImages+`}`)
	if own := rootOwn(t, f.l); len(own) != 1 || own["two"] != "svc/other" {
		t.Errorf("the record of the root holds %v", own)
	}
	wantCodeOf(t, mustCall(t, root, "POST", "/one/Call", `{}`), http.StatusNotFound, "not_found")
	if got := nameList(showOf(t, root, "x")); !slices.Equal(got, []string{"one", "two"}) {
		t.Errorf("x holds %v", got)
	}
	wantCodeOf(t, mustCall(t, f.taskIn(t, "x"), "POST", "/one/Call", `{}`), http.StatusServiceUnavailable, "unavailable")
	// A new target needs a server, as a new name does.
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"bind":{"/two":"./svc/inbox"},"exact":true}`), http.StatusNotFound, "not_found")
	callOK(t, root, taskSvc+"/NewDaemon", `{"name":"again","realm":"svc","image":"img","args":["run"],"serve":["inbox"]}`)
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/two":"./svc/inbox"},"exact":true,`+rootImages+`}`)
	f.restart(t, nil)
	if own := rootOwn(t, f.l); len(own) != 1 || own["two"] != "svc/inbox" {
		t.Errorf("after a restart the record of the root holds %v", own)
	}
}

// With exact, a task takes an inward name of its own realm away, and no other
// kind of name. A name that a realm below holds is refused.
func TestAnExactOwnBindTakesInwardNamesAway(t *testing.T) {
	f := newOwnFixture(t)
	root := rootCaller(f.l)
	f.restart(t, map[string]map[string]any{f.a: {"own": map[string]string{"kept": ""}}})
	root = rootCaller(f.l)
	task := f.inA(t)
	callOK(t, task, realmSvc+"/Bind", `{"bind":{"/bot":"./b/inbox","/adm":"./b/other"}}`)
	if e := nameEntryOf(t, callOK(t, task, realmSvc+"/Show", `{}`), "bot"); e["source"] != "b/inbox" {
		t.Errorf("Show of the own realm gives %v for bot", e)
	}
	newNamed(t, root, `{"name":"a/c","bind":["/adm"]}`)
	a := bindOwn(t, task, `{"exact":true}`)
	wantCodeOf(t, a, http.StatusBadRequest, "invalid_argument")
	if m := messageOf(a); !strings.Contains(m, "adm") {
		t.Errorf("the message is %q", m)
	}
	callOK(t, task, realmSvc+"/Bind", `{"exact":true,"bind":{"/adm":"./b/other"}}`)
	if own := ownOf(t, f); len(own) != 2 || own["adm"] != "b/other" || own["kept"] != "" {
		t.Errorf("the record of a holds %v", own)
	}
	wantCodeOf(t, mustCall(t, task, "POST", "/bot/Call", `{}`), http.StatusNotFound, "not_found")
	if got := nameList(showOf(t, root, "a")); !slices.Contains(got, serviceA) || !slices.Contains(got, "kept") {
		t.Errorf("a holds %v", got)
	}
	wantCodeOf(t, bindOwn(t, task, `{"exact":true,"bind":{"/adm":"./b/other","/`+serviceA+`":"./b/inbox"}}`), http.StatusConflict, "already_exists")
}

// The names that the root binds count toward maxNames, and those that it holds for
// the system do not.
func TestTheNamesOfTheRootCountTowardTheBound(t *testing.T) {
	f := newRootFixture(t)
	root := rootCaller(f.l)
	bind := map[string]string{}
	for i := range maxNames {
		bind["/m"+string(rune('a'+i/26))+string(rune('a'+i%26))] = "./svc/inbox"
	}
	callOK(t, root, realmSvc+"/Bind", `{"bind":`+jsonOf(bind)+`}`)
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"bind":{"/more":"./svc/inbox"}}`), http.StatusBadRequest, "invalid_argument")
	if n := len(rootOwn(t, f.l)); n != len(bind) {
		t.Errorf("the record of the root holds %d names, want %d", n, len(bind))
	}
}

// A Bind of the root that is recorded answers with no error, also when the
// host's volumes or the protocols cannot be read then, and the log says which of
// them the answer lacks.
func TestARootBindAnswersAsItsRecordSays(t *testing.T) {
	f := newRootFixture(t)
	if err := f.l.Close(); err != nil {
		t.Fatal(err)
	}
	var noVolumes atomic.Bool
	f.l = relink(t, f.fr, f.l, func(c *Config) {
		f.config(c)
		c.Runner = unlistedVolumes{c.Runner, &noVolumes}
	})
	root := rootCaller(f.l)
	wantLacks := func(what string) {
		t.Helper()
		if len(logLines(t, f.log, "the answer of a change lacks the "+what)) != 1 {
			t.Errorf("no one line says that the answer lacks the %s: %s", what, f.log.String())
		}
	}
	noVolumes.Store(true)
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/bot":"./svc/inbox"}}`)
	noVolumes.Store(false)
	wantLacks("volumes, which could not be listed")
	if own := rootOwn(t, f.l); len(own) != 1 {
		t.Errorf("the record of the root holds %v", own)
	}
	// No place for descriptions is free, so no protocol can be read.
	f.l.root.describeTimeout = 50 * time.Millisecond
	for range maxDescribing {
		f.l.root.describing <- struct{}{}
	}
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/usr":"./svc/other"}}`)
	wantLacks("protocols, which could not be read")
}

// unlistedVolumes is a Runner that cannot list the host's volumes while off is
// set.
type unlistedVolumes struct {
	RunnerClient
	off *atomic.Bool
}

func (r unlistedVolumes) Volumes(ctx context.Context) ([]string, map[string]string, error) {
	if r.off.Load() {
		return nil, nil, errors.New("no list of volumes")
	}
	return r.RunnerClient.Volumes(ctx)
}

// While the restore goes on, a name of the root answers unavailable, on the
// host's socket and in a realm that holds it, and a Bind of the root too.
func TestANameOfTheRootIsUnavailableBeforeTheRestoreIsWhole(t *testing.T) {
	f := newRootFixture(t)
	root := rootCaller(f.l)
	f.without("test.B")
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/test.B":"./svc/inbox"}}`)
	id := spawnIn(t, root, `{"realm":"a","image":"img"}`)
	if err := f.l.Close(); err != nil {
		t.Fatal(err)
	}
	asked := 0
	f.l = relink(t, f.fr, f.l, func(c *Config) {
		f.config(c)
		delete(c.system.(*fakeHost).s, "test.B")
		c.restored = func(l *Linker, restored string) {
			asked++
			root := rootCaller(l)
			wantCodeOf(t, mustCall(t, root, "POST", "/test.B/Call", `{}`), http.StatusServiceUnavailable, "unavailable")
			wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"exact":true}`), http.StatusServiceUnavailable, "unavailable")
			if restored == id {
				wantCodeOf(t, mustCall(t, socketCaller(socketOf(f.dir, id)), "POST", "/test.B/Call", `{}`), http.StatusServiceUnavailable, "unavailable")
			}
		}
	})
	if asked == 0 {
		t.Fatal("no realm was restored")
	}
	if own := rootOwn(t, f.l); len(own) != 1 {
		t.Errorf("the record of the root holds %v", own)
	}
}

// A record of the root that does not read binds no name and holds no word, and
// stays as it is: a Bind of the root that leaves it as bad does not write over
// it. One that parses refuses the Bind as the root with no name refuses it,
// because the realm of the source is held. A realm that takes no word of the
// root restores, and one that takes a word is held.
func TestARecordOfTheRootThatDoesNotReadIsHeld(t *testing.T) {
	type refusal struct {
		status int
		code   string
	}
	internal, noRealm := refusal{http.StatusInternalServerError, "internal"}, refusal{http.StatusNotFound, "not_found"}
	for name, c := range map[string]struct {
		data string
		want refusal
	}{
		"no JSON":    {`{`, internal},
		"no target":  {`{"id":"root-realm","own":{"bot":"inbox"}}`, noRealm},
		"no server":  {`{"id":"root-realm","own":{"bot":""}}`, noRealm},
		"another id": {`{"id":"abcdefgh","own":{"bot":"svc/inbox"}}`, internal},
	} {
		data := c.data
		t.Run(name, func(t *testing.T) {
			f := newRootFixture(t)
			callOK(t, rootCaller(f.l), realmSvc+"/New", `{"name":"bare"}`)
			path := recordFile(f.l, "root-realm")
			if err := f.l.Close(); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
			f.l = relink(t, f.fr, f.l, f.config)
			root := rootCaller(f.l)
			showOf(t, root, "bare")
			wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Show", `{"realm":"svc"}`), http.StatusNotFound, "not_found")
			wantCodeOf(t, mustCall(t, root, "POST", "/bot/Call", `{}`), http.StatusNotFound, "not_found")
			wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"bind":{"/new":"./svc/inbox"}}`), c.want.status, c.want.code)
			if got, err := os.ReadFile(path); err != nil || string(got) != data {
				t.Errorf("the record is %s, %v", got, err)
			}
			if !strings.Contains(f.log.String(), "held: the record of the root") {
				t.Error("the log does not say that the record is held")
			}
		})
	}
}

// A record of the root that binds a path of the system's fails the start, and
// stays as it is: the path would lead a realm that holds it from the root to
// the wrong service.
func TestARecordOfTheRootThatBindsAPathOfTheSystemsFailsTheStart(t *testing.T) {
	for says, data := range map[string]string{
		"the path":           `{"id":"root-realm","own":{"/sys/task":"svc/inbox"}}`,
		"a name from before": `{"id":"root-realm","own":{"/sealab.task":"svc/inbox"}}`,
	} {
		t.Run(says, func(t *testing.T) {
			f := newRootFixture(t)
			path := recordFile(f.l, "root-realm")
			if err := f.l.Close(); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := newLinkerAt(t, f.fr, f.l.dir, f.l.state, f.config); err == nil || !strings.Contains(err.Error(), "/sys/task") {
				t.Errorf("the start gives %v, want an error that names /sys/task", err)
			}
			if got, err := os.ReadFile(path); err != nil || string(got) != data {
				t.Errorf("the record is %s, %v", got, err)
			}
		})
	}
}

// A state directory of a Linker whose root had no record restores with each
// record as it was, and with no record of the root. An earlier Linker takes
// the root's record for no record, because its name is no id.
func TestARecordFromBeforeTheRootHadOneRestoresUnchanged(t *testing.T) {
	const id, below = "h2n6c4vr", "k3v9x2ma"
	records := map[string]string{
		id:    `{"id":"h2n6c4vr","parent":"root","name":"daftpunk","services":{"m":"/test.B","/sys/realm":"/sys/realm"},"own":{"bot":"nest/inbox"},"images":{"img":"localhost/img"},"memory_max":2147483648,"processes_max":512,"no_run":true}`,
		below: `{"id":"k3v9x2ma","parent":"h2n6c4vr","name":"nest","services":{"up":"m"},"no_run":true}`,
	}
	state := filepath.Join(shortDir(t), "state")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	for id, data := range records {
		if err := os.WriteFile(filepath.Join(state, id+".json"), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	l, err := newLinkerAt(t, newFakeRunner(), shortDir(t), state, func(c *Config) { c.system = namesTable() })
	if err != nil {
		t.Fatal(err)
	}
	root := rootCaller(l)
	if e := nameEntryOf(t, showOf(t, root, "daftpunk/nest"), "up"); e["to"] != "test.B" || e["source"] != nil {
		t.Errorf("Show of the realm below gives %v", e)
	}
	if e := nameEntryOf(t, showOf(t, root, "daftpunk"), "bot"); e["source"] != "nest/inbox" {
		t.Errorf("Show of the realm gives %v", e)
	}
	entries, err := os.ReadDir(state)
	// The root has a record now: it holds the checks of the images that the
	// records of the realms name.
	if err != nil || len(entries) != len(records)+1 {
		t.Errorf("the state directory holds %v, %v", entries, err)
	}
	for id, data := range records {
		if got, err := os.ReadFile(recordFile(l, id)); err != nil || string(got) != data {
			t.Errorf("the record of %s is %s, %v", id, got, err)
		}
	}
	if validID("root-realm") {
		t.Error("the name of the root's record has the form of an id")
	}
}

// A server that a name of the root leads to receives the whole path of a caller
// in another realm below the root, as a service of the system does, and "/" for
// the host.
func TestAServerBehindANameOfTheRootReceivesTheWholePathOfItsCaller(t *testing.T) {
	f := newRootFixture(t)
	root := rootCaller(f.l)
	f.bind(t, f.server, "inbox", saysCaller)
	f.without("test.B")
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/test.B":"./svc/inbox"}}`)
	c := newNamed(t, root, `{"name":"a/c","bind":{"/moved":"/test.B"}}`)
	inA := spawnIn(t, root, `{"realm":"a","image":"img"}`)
	inC := spawnIn(t, root, `{"realm":"a/c","image":"img"}`)
	for _, x := range []struct {
		who        caller
		name, want string
	}{
		{root, "test.B", "/"},
		{socketCaller(socketOf(f.dir, inA)), "test.B", "/" + f.a + "/" + inA},
		{socketCaller(socketOf(f.dir, inC)), "moved", "/" + f.a + "/" + c + "/" + inC},
	} {
		if got := string(mustCall(t, x.who, "POST", "/"+x.name+"/Call", `{}`).body); got != x.want {
			t.Errorf("a call of %s reaches the server from %s, want %s", x.name, got, x.want)
		}
	}
}
