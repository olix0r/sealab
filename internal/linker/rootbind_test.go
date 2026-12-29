package linker

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// rootFixture has the realm svc directly below the root, with a daemon that
// serves inbox and other, beside the realms of serveFixture. The realm a holds
// test.B, a service of the host.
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

func (f *rootFixture) host() *fakeHost { return f.l.host.(*fakeHost) }

// without takes the service name away from the host.
func (f *rootFixture) without(name string) {
	h := f.host()
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.s, name)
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
// name of a service of the host is refused too, up or down.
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
		{`{"bind":{"/sealab.task":"./svc/inbox"}}`, http.StatusConflict, "already_exists", "/sys/task, which the root holds for the system"},
		{`{"bind":{"/x":"./none/inbox"}}`, http.StatusNotFound, "not_found", "no realm none below"},
		{`{"bind":{"/x":"./svc/missing"}}`, http.StatusNotFound, "not_found", "no served name missing"},
		{`{"bind":{"/x":"./b/inbox"}}`, http.StatusNotFound, "not_found", "no realm b below"},
		{`{"bind":{"/held":"./svc/inbox"}}`, http.StatusConflict, "already_exists", "the host holds the name held"},
		{`{"bind":{"/fresh":"./svc/inbox","/test.B":"./svc/inbox"}}`, http.StatusConflict, "already_exists", "the host holds the name test.B"},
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

// The root lends the name as it lends a service of the host, under itself and
// under another name, and Show gives the root's name and its source.
func TestTheRootLendsANameThatItBound(t *testing.T) {
	f := newRootFixture(t)
	root := rootCaller(f.l)
	f.bind(t, f.server, "inbox", stating("inbox", proto))
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/bot":"./svc/inbox"}}`)
	newNamed(t, root, `{"name":"x","bind":["/bot","/sealab.realm"]}`)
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

// A service of the host moves into a realm and back: a realm that holds the
// name reaches the server and then the service again, with no Bind of that
// realm and in the same task.
func TestAServiceOfTheHostMovesIntoARealmAndBack(t *testing.T) {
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
	// Back, in either order: the service first, then the removal of the name.
	f.host().put("test.B", answering("test.B"))
	want("/inbox/Call")
	callOK(t, root, realmSvc+"/Bind", `{"exact":true,`+rootImages+`}`)
	want("/test.B/Call")
}

// The line and the span of a call into a name of the root name it as they name a
// service of the host, from the host and from a realm that holds it under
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
	asked := map[string]string{"Host": "bot", "Task": "mail", "Gone": "mail"}
	// The line of a call can come after its answer.
	of := func() (out []map[string]any) {
		for _, line := range logLines(t, f.log, "call") {
			if _, ok := asked[line["endpoint"].(string)]; ok {
				out = append(out, line)
			}
		}
		return out
	}
	waitFor(t, func() bool { return len(of()) >= len(asked) })
	lines := 0
	for _, line := range of() {
		if name, ok := asked[line["endpoint"].(string)]; ok {
			lines++
			if line["service"] != name || line["host_service"] != "bot" {
				t.Errorf("the line of a call is %v, want the service %s and the host_service bot", line, name)
			}
		}
	}
	if lines != len(asked) {
		t.Errorf("the log has %d lines of the calls, want %d", lines, len(asked))
	}
	for seen := 0; seen < len(asked); {
		for _, sp := range next(t, f.telemetry).spans {
			endpoint, _ := attrValue(sp, "sealab.endpoint")["stringValue"].(string)
			name, ok := asked[endpoint]
			if !ok {
				continue
			}
			seen++
			if attrValue(sp, "sealab.service")["stringValue"] != name || attrValue(sp, "sealab.host_service")["stringValue"] != "bot" || sp["name"] != "bot/"+endpoint {
				t.Errorf("the span of a call is %v, want the service %s, the host_service bot and the name bot/%s", sp, name, endpoint)
			}
		}
	}
}

// A service of the host that appears under a name of the root changes nothing,
// and the log says so once for each binding.
func TestTheRootsBindingHoldsAgainstALaterServiceOfTheHost(t *testing.T) {
	f := newRootFixture(t)
	root := rootCaller(f.l)
	f.bind(t, f.server, "inbox", answering("inbox"))
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/bot":"./svc/inbox"}}`)
	const line = "a service of the host has a name that the root binds"
	mustCall(t, root, "POST", "/bot/Call", `{}`)
	if n := strings.Count(f.log.String(), line); n != 0 {
		t.Errorf("the log has the line %d times with no such service", n)
	}
	f.host().put("bot", answering("bot"))
	for range 3 {
		if got := pathSeen(t, mustCall(t, root, "POST", "/bot/Call", `{}`)); got != "/inbox/Call" {
			t.Fatalf("the call saw the path %s", got)
		}
		if n := len(slices.DeleteFunc(readRoot(t, mustCall(t, root, "GET", "/", "")).names(), func(s string) bool { return s != "bot" })); n != 1 {
			t.Errorf("GET / lists bot %d times", n)
		}
	}
	if n := strings.Count(f.log.String(), line); n != 1 {
		t.Errorf("the log has the line %d times, want 1", n)
	}
	// With the binding gone and made again, a service that appears is news.
	callOK(t, root, realmSvc+"/Bind", `{"exact":true,`+rootImages+`}`)
	f.without("bot")
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/bot":"./svc/inbox"}}`)
	f.host().put("bot", answering("bot"))
	mustCall(t, root, "POST", "/bot/Call", `{}`)
	if n := strings.Count(f.log.String(), line); n != 2 {
		t.Errorf("the log has the line %d times after a second binding, want 2", n)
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

// The names that the root binds count with the names of the host toward the
// maxNames, and a Bind that cannot list the host's services changes nothing.
func TestTheNamesOfTheRootCountTowardTheBound(t *testing.T) {
	f := newRootFixture(t)
	root := rootCaller(f.l)
	bind := map[string]string{}
	for i := range maxNames - len(readRoot(t, mustCall(t, root, "GET", "/", "")).names()) {
		bind["/m"+string(rune('a'+i/26))+string(rune('a'+i%26))] = "./svc/inbox"
	}
	callOK(t, root, realmSvc+"/Bind", `{"bind":`+jsonOf(bind)+`}`)
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"bind":{"/more":"./svc/inbox"}}`), http.StatusBadRequest, "invalid_argument")
	if n := len(rootOwn(t, f.l)); n != len(bind) {
		t.Errorf("the record of the root holds %d names, want %d", n, len(bind))
	}
}

// A Bind of the root that cannot list the host's services is refused, and
// changes nothing. One that is recorded answers with no error, also when the
// host's volumes, its services or the protocols cannot be read then, and the
// log says which of them the answer lacks.
func TestARootBindAnswersAsItsRecordSays(t *testing.T) {
	f := newRootFixture(t)
	if err := f.l.Close(); err != nil {
		t.Fatal(err)
	}
	var noVolumes atomic.Bool
	// lists is the number of lists of the services that the host still gives.
	var lists atomic.Int64
	lists.Store(100)
	f.l = relink(t, f.fr, f.l, func(c *Config) {
		f.config(c)
		c.Services = unlistedHost{c.Services, &lists}
		c.Runner = unlistedVolumes{c.Runner, &noVolumes}
	})
	root := rootCaller(f.l)
	wantLacks := func(what string) {
		t.Helper()
		if len(logLines(t, f.log, "the answer of a change lacks the "+what)) != 1 {
			t.Errorf("no one line says that the answer lacks the %s: %s", what, f.log.String())
		}
	}
	lists.Store(0)
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"bind":{"/bot":"./svc/inbox"}}`), http.StatusServiceUnavailable, "unavailable")
	lists.Store(100)
	wantCodeOf(t, mustCall(t, root, "POST", "/bot/Call", `{}`), http.StatusNotFound, "not_found")
	noVolumes.Store(true)
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/bot":"./svc/inbox"}}`)
	noVolumes.Store(false)
	wantLacks("volumes, which could not be listed")
	// The Bind reads one list before its record, and the answer reads the next.
	lists.Store(1)
	if got := nameList(callOK(t, root, realmSvc+"/Bind", `{"bind":{"/adm":"./svc/other"}}`)); len(got) != 0 {
		t.Errorf("the answer gives the names %v, which it could not list", got)
	}
	if own := rootOwn(t, f.l); len(own) != 2 {
		t.Errorf("the record of the root holds %v", own)
	}
	wantLacks("names, which could not be listed")
	lists.Store(100)
	// No place for descriptions is free, so no protocol can be read.
	f.l.root.describeTimeout = 50 * time.Millisecond
	for range maxDescribing {
		f.l.root.describing <- struct{}{}
	}
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/usr":"./svc/other"}}`)
	wantLacks("protocols, which could not be read")
}

// unlistedHost is a host whose services can be listed left times more.
type unlistedHost struct {
	HostServices
	left *atomic.Int64
}

func (h unlistedHost) Names() ([]string, error) {
	if h.left.Add(-1) < 0 {
		return nil, errors.New("no listing")
	}
	return h.HostServices.Names()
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

// The host is one caller of a name of the root, and each realm directly below
// is another: each has its own open calls.
func TestTheHostAndEachRealmBelowAreCallersOfANameOfTheRoot(t *testing.T) {
	f := newRootFixture(t)
	root := rootCaller(f.l)
	release := make(chan struct{})
	f.bind(t, f.server, "inbox", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			<-release
		}
		answering("inbox").ServeHTTP(w, r)
	}))
	f.without("test.B")
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/test.B":"./svc/inbox"}}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"a/b","bind":["/test.B"]}`)
	inA, inB := f.taskIn(t, "a"), f.taskIn(t, "a/b")
	// open counts the open calls into the name, from one caller.
	open := func(caller string) int {
		c := &f.l.serveCalls
		c.mu.Lock()
		defer c.mu.Unlock()
		if o := c.open[serveKey{f.svc, "inbox"}]; o != nil {
			return o.from[caller]
		}
		return 0
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	defer close(release)
	for _, c := range []struct {
		counted string
		callers []caller
	}{{"", []caller{root, root}}, {f.a, []caller{inA, inB}}} {
		for i := range maxServeCallsFrom {
			wg.Go(func() { c.callers[i%2]("POST", "/test.B/Call", `{}`) })
		}
		waitFor(t, func() bool { return open(c.counted) == maxServeCallsFrom })
		for _, who := range c.callers {
			wantCodeOf(t, mustCall(t, who, "POST", "/test.B/Call", `{}`), http.StatusServiceUnavailable, "unavailable")
		}
	}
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
		delete(c.Services.(*fakeHost).s, "test.B")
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
// stays as it is: a Bind of the root does not write over it. A realm that takes
// no word of the root restores, and one that takes a word is held.
func TestARecordOfTheRootThatDoesNotReadIsHeld(t *testing.T) {
	for name, data := range map[string]string{
		"no JSON":    `{`,
		"no target":  `{"id":"root-realm","own":{"bot":"inbox"}}`,
		"no server":  `{"id":"root-realm","own":{"bot":""}}`,
		"another id": `{"id":"abcdefgh","own":{"bot":"svc/inbox"}}`,
	} {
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
			wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"bind":{"/new":"./svc/inbox"}}`), http.StatusInternalServerError, "internal")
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
	const data = `{"id":"root-realm","own":{"/sealab.task":"svc/inbox"}}`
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
}

// A state directory of a Linker whose root had no record restores with each
// record as it was, and with no record of the root. An earlier Linker takes
// the root's record for no record, because its name is no id.
func TestARecordFromBeforeTheRootHadOneRestoresUnchanged(t *testing.T) {
	const id, below = "h2n6c4vr", "k3v9x2ma"
	records := map[string]string{
		id:    `{"id":"h2n6c4vr","parent":"root","name":"daftpunk","services":{"m":"/test.B","sealab.realm":"sealab.realm"},"own":{"bot":"nest/inbox"},"images":{"img":"localhost/img"},"memory_max":2147483648,"processes_max":512,"no_run":true}`,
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
	l, err := newLinkerAt(t, newFakeRunner(), shortDir(t), state, func(c *Config) { c.Services = namesTable() })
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
	if err != nil || len(entries) != len(records) {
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
// in another realm below the root, as a service of the host does, and "/" for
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
