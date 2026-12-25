package linker

// The tests of a right side of a bind that goes on below a server. A server
// takes each path below its name, so a realm can bind such a path, name what
// it borrows, and lend less than a whole server.

import (
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

// belowFixture has the realm peers, whose daemon apple serves apple, and the
// root's bind /peers=./peers, so /peers/apple is a server.
type belowFixture struct {
	*serveFixture
	root   caller
	server *serverStandIn
}

// belowHandler answers GET with a description of the path below the name: see
// each case. A POST answers with the path that the server got and the query.
func belowHandler(w http.ResponseWriter, r *http.Request) {
	description := func(protocol string) {
		fmt.Fprintf(w, `{"service":"apple","protocol":"%s","description":"d","endpoints":[{"name":"press","description":"p"}]}`, protocol)
	}
	if r.Method != http.MethodGet {
		if r.URL.RawQuery != "" {
			io.WriteString(w, r.URL.Path+"?"+r.URL.RawQuery)
			return
		}
		io.WriteString(w, r.URL.Path)
		return
	}
	switch r.URL.Path {
	case "/apple":
		description("x.example/apple/v1")
	case "/apple/described":
		description("x.example/described/v1")
	case "/apple/my-app":
		description("x.example/myapp/v1")
	case "/apple/set":
		io.WriteString(w, `{"entries":[{"service":"leaf","protocol":"x.example/leaf/v1"}]}`)
	case "/apple/junk":
		io.WriteString(w, `junk`)
	default:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"code":"not_found","message":"no such path of apple"}`)
	}
}

func newBelowFixture(t *testing.T) *belowFixture {
	t.Helper()
	f := &belowFixture{serveFixture: newServeFixture(t)}
	f.root = rootCaller(f.l)
	f.realms(t, "peers")
	daemon := callOK(t, f.root, taskSvc+"/NewDaemon", `{"name":"apple","realm":"peers","image":"img","args":["run"],"serve":["apple"]}`)["id"].(string)
	f.server = f.bind(t, daemon, "apple", http.HandlerFunc(belowHandler))
	callOK(t, f.root, realmSvc+"/Bind", `{"bind":{"/peers":"./peers"}}`)
	return f
}

func (f *belowFixture) refused(t *testing.T, path, body, code, part string) {
	t.Helper()
	a := mustCall(t, f.root, "POST", realmSvc+path, body)
	var e struct{ Code, Message string }
	json.Unmarshal(a.body, &e)
	if a.status == http.StatusOK || e.Code != code || !strings.Contains(e.Message, part) {
		t.Errorf("%s %s answers %d %s, want %s with %q", path, body, a.status, a.body, code, part)
	}
}

// Point 1: the parts below the server are put before the rest of each call,
// with the server there, stopped or gone when the bind is made.
func TestARightSideGoesOnBelowAServer(t *testing.T) {
	f := newBelowFixture(t)
	newNamed(t, f.root, `{"name":"c","bind":{"/cider":"/peers/apple/cider"}}`)
	f.realms(t, "d")
	callOK(t, f.root, realmSvc+"/Bind", `{"realm":"d","bind":{"/cider":"/peers/apple/cider"}}`)
	for _, realm := range []string{"c", "d"} {
		reaches(t, f.taskIn(t, realm), "/cider/v1/press", "/apple/cider/v1/press")
		reaches(t, f.taskIn(t, realm), "/cider", "/apple/cider")
	}
	// The realm of a daemon takes the bind too.
	f.realms(t, "e")
	f.daemonIn(t, "e", "other", "other")
	callOK(t, f.root, realmSvc+"/Bind", `{"realm":"e","bind":{"/cider":"/peers/apple/cider"}}`)
	reaches(t, f.taskIn(t, "e"), "/cider/x", "/apple/cider/x")
	// The server is not asked at a bind, and each call of one that is away
	// answers unavailable.
	for _, state := range []string{"Stop", "Remove"} {
		callOK(t, f.root, taskSvc+"/"+state+"Daemon", `{"realm":"peers","daemon":"apple"}`)
		name := "away" + strings.ToLower(state)
		newNamed(t, f.root, `{"name":"`+name+`","bind":{"/cider":"/peers/apple/cider"}}`)
		newNamed(t, f.root, `{"name":"`+name+`b"}`)
		callOK(t, f.root, realmSvc+"/Bind", `{"realm":"`+name+`b","bind":{"/cider":"/peers/apple/cider"}}`)
		for _, realm := range []string{name, name + "b"} {
			reaches(t, f.taskIn(t, realm), "/cider/v1", "unavailable")
		}
	}
}

// Point 1 for a service of the host: its name takes each path below it too.
func TestARightSideGoesOnBelowAServiceOfTheHost(t *testing.T) {
	f := newBelowFixture(t)
	newNamed(t, f.root, `{"name":"h","bind":{"/x":"/test.A/v1"}}`)
	task := f.taskIn(t, "h")
	for below, want := range map[string]string{"/x": "/test.A/v1", "/x/m": "/test.A/v1/m"} {
		if got := pathSeen(t, mustCall(t, task, "POST", below, `{}`)); got != want {
			t.Errorf("POST %s reaches %s, want %s", below, got, want)
		}
	}
	wantExplained(t, f.root, `{"realm":"h","path":"/x/m"}`, `{"steps":[{"realm":"h","from":"/x","to":"/test.A/v1","path":"/test.A/v1/m"}],"end":"server","name":"test.A","rest":"v1/m"}`, "/test.A/v1")
}

// GET of such a name gives the entry that GET / gives, with the realm's own
// path, and no member server: no task serves it. An error of the service is
// its own answer.
func TestGetOfARightSideBelowAServiceOfTheHost(t *testing.T) {
	f := newBelowFixture(t)
	v1 := strings.Replace(description(serviceA), `,"description"`, `,"protocol":"x.example/v1api/v1","description"`, 1)
	f.l.host.(*fakeHost).put(serviceA, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/"+serviceA+"/v1" {
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"code":"not_found","message":"test.A has no such path"}`)
			return
		}
		io.WriteString(w, v1)
	}))
	newNamed(t, f.root, `{"name":"h","bind":{"/x":"/test.A/v1","/y":"/test.A/none"}}`)
	task := f.taskIn(t, "h")
	var listed struct{ Services []map[string]any }
	json.Unmarshal(mustCall(t, task, "GET", "/", "").body, &listed)
	entries := map[string]map[string]any{}
	for _, e := range listed.Services {
		entries[e["service"].(string)] = e
	}
	for _, name := range []string{"/x", "/y"} {
		if _, ok := entries[name]["server"]; ok {
			t.Errorf("GET / gives %s the member server: %v", name, entries[name])
		}
	}
	var one map[string]any
	a := mustCall(t, task, "GET", "/x", "")
	json.Unmarshal(a.body, &one)
	if a.status != http.StatusOK || one["service"] != "/x" || !reflect.DeepEqual(one, entries["/x"]) {
		t.Errorf("GET /x answers %d %s, and GET / gives %v", a.status, a.body, entries["/x"])
	}
	if a := mustCall(t, task, "GET", "/y", ""); a.status != http.StatusNotFound || !strings.Contains(string(a.body), "test.A has no such path") {
		t.Errorf("GET /y answers %d %s", a.status, a.body)
	}
	for _, s := range rawShow(t, f.root, "h") {
		if s["name"] == "/x" && (s["to"] != "/test.A/v1" || s["protocol"] != "x.example/v1api/v1" || s["server"] != nil) {
			t.Errorf("Show gives /x %v", s)
		}
	}
}

// Point 2: a maker holds each path below a path that it holds, and no other.
func TestARealmLendsWhatItHoldsBelowAServer(t *testing.T) {
	f := newBelowFixture(t)
	newNamed(t, f.root, `{"name":"c","bind":{"/cider":"/peers/apple/a/b","/sys/realm":"/sys/realm"}}`)
	task := f.taskIn(t, "c")
	newNamed(t, task, `{"name":"k","bind":{"/y":"/cider/c"}}`)
	for _, to := range []string{"/peers/apple/a/d", "/peers/apple/a", "/peers/apple", "/peers/apple/a/b"} {
		a := mustCall(t, task, "POST", realmSvc+"/New", `{"name":"l","bind":{"/y":"`+to+`"}}`)
		wantCodeOf(t, a, http.StatusNotFound, "not_found")
	}
	// A path that the maker cannot spell is refused by the form of a path,
	// and the bound on the parts holds for the whole right side.
	for _, to := range []string{"/cider/.x", "/cider/" + strings.Repeat("p/", maxPathParts) + "p"} {
		a := mustCall(t, task, "POST", realmSvc+"/New", `{"name":"l","bind":{"/y":"`+to+`"}}`)
		wantCodeOf(t, a, http.StatusBadRequest, "invalid_argument")
	}
}

// Point 2 for a set: a source lends a path below a set that it holds, whether
// something is there or not.
func TestASourceLendsAPathBelowASetThatHoldsNothingThere(t *testing.T) {
	f := newBelowFixture(t)
	newNamed(t, f.root, `{"name":"c","bind":{"/s":"/peers"}}`)
	newNamed(t, f.root, `{"name":"c/d","bind":{"/x":"/s/none"}}`)
	reaches(t, f.taskIn(t, "c/d"), "/x/v1", "unavailable")
	wantExplained(t, f.root, `{"realm":"c/d","path":"/x"}`, `{"steps":[{"realm":"c/d","from":"/x","to":"/s/none","path":"/s/none"},{"realm":"c","from":"/s","to":"/peers","path":"/peers/none"},{"from":"/peers","to":"./peers","path":"./peers/none"}],"end":"unavailable"}`, "/s/none")
}

// Point 3: all below a name whose right side goes on below a server is the
// server's, so the name takes no longer bind.
func TestALongerBindBelowSuchANameIsRefused(t *testing.T) {
	f := newBelowFixture(t)
	newNamed(t, f.root, `{"name":"c","bind":{"/cider":"/peers/apple/cider","/pear":"/peers/apple/pear"}}`)
	body := `{"realm":"c","bind":{"/cider/x":"/peers/apple/x"}}`
	f.refused(t, "/Bind", body, "invalid_argument", "below the server at /peers/apple")
	f.refused(t, "/New", `{"name":"d","bind":{"/cider":"/peers/apple/cider","/cider/x":"/peers/apple/x"}}`, "invalid_argument", "below the server at /peers/apple")
	// A stopped daemon is a server too.
	callOK(t, f.root, taskSvc+"/StopDaemon", `{"realm":"peers","daemon":"apple"}`)
	f.refused(t, "/Bind", body, "invalid_argument", "below the server at /peers/apple")
}

// Point 4: a right side that ends at an endpoint calls that endpoint, and the
// server answers it as it answers the same path through the server's own name.
func TestARightSideThatEndsAtAnEndpoint(t *testing.T) {
	f := newBelowFixture(t)
	f.realms(t, "git")
	d := callOK(t, f.root, taskSvc+"/NewDaemon", `{"name":"sealab","realm":"git","image":"img","args":["run"],"serve":["sealab"]}`)["id"].(string)
	s := f.bind(t, d, "sealab", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Fetch takes no rest, and Read takes one.
		if rest, ok := strings.CutPrefix(r.URL.Path, "/sealab/Fetch"); ok && rest != "" {
			http.Error(w, `{"code":"not_found","message":"Fetch takes no rest"}`, http.StatusNotFound)
			return
		}
		io.WriteString(w, r.URL.Path)
	}))
	callOK(t, f.root, realmSvc+"/Bind", `{"bind":{"/git":"./git"}}`)
	newNamed(t, f.root, `{"name":"c","bind":{"/fetch":"/git/sealab/Fetch","/read":"/git/sealab/Read","/git":"/git"}}`)
	task := f.taskIn(t, "c")
	for _, c := range [][2]string{
		{"/fetch", "/git/sealab/Fetch"},
		{"/fetch/a/b", "/git/sealab/Fetch/a/b"},
		{"/read", "/git/sealab/Read"},
		{"/read/a/b", "/git/sealab/Read/a/b"},
	} {
		through := mustCall(t, task, "POST", c[1], `{}`)
		bound := mustCall(t, task, "POST", c[0], `{}`)
		if bound.status != through.status || string(bound.body) != string(through.body) {
			t.Errorf("POST %s answers %d %s, and POST %s answers %d %s", c[0], bound.status, bound.body, c[1], through.status, through.body)
		}
	}
	for _, call := range s.calls() {
		if !strings.HasPrefix(call.path, "/sealab/") {
			t.Errorf("the server got %s", call.path)
		}
	}
}

// Point 5: a name of the system's is read in the first part of the caller's
// path alone, so a part of a right side and a part of a rest reach the server
// as their bytes, also across two binds below one server.
func TestNoPartOfARightSideOrARestIsReadAsAName(t *testing.T) {
	f := newBelowFixture(t)
	newNamed(t, f.root, `{"name":"c","bind":{"/x":"/peers/apple/sealab.task"}}`)
	reaches(t, f.taskIn(t, "c"), "/x", "/apple/sealab.task")
	newNamed(t, f.root, `{"name":"c/d","bind":{"/y":"/x/sealab.realm"}}`)
	reaches(t, f.taskIn(t, "c"), "/x/sealab.task/Run", "/apple/sealab.task/sealab.task/Run")
	reaches(t, f.taskIn(t, "c/d"), "/y/sealab.task", "/apple/sealab.task/sealab.realm/sealab.task")
}

// Point 6: an own bind goes on below a served name too, and the root has own
// binds alone.
func TestAnOwnBindGoesOnBelowAServedName(t *testing.T) {
	f := newBelowFixture(t)
	callOK(t, f.root, realmSvc+"/Bind", `{"bind":{"/cider":"./peers/apple/cider"}}`)
	reaches(t, f.root, "/cider/v1", "/apple/cider/v1")
	newNamed(t, f.root, `{"name":"c","bind":{"/y":"./peers/apple/cider"}}`)
	reaches(t, f.taskIn(t, "c"), "/y", "/apple/cider")
	newNamed(t, f.root, `{"name":"d","bind":{"/z":"/cider/v1"}}`)
	reaches(t, f.taskIn(t, "d"), "/z/w", "/apple/cider/v1/w")
	// A stopped daemon takes the bind, and no daemon and no realm does not.
	callOK(t, f.root, taskSvc+"/StopDaemon", `{"realm":"peers","daemon":"apple"}`)
	callOK(t, f.root, realmSvc+"/Bind", `{"bind":{"/pear":"./peers/apple/pear"}}`)
	reaches(t, f.root, "/pear", "unavailable")
	f.refused(t, "/Bind", `{"bind":{"/fig":"./peers/fig/pear"}}`, "not_found", "no realm fig")
}

// Point 7: a bind names a whole service of the system, in each form and under
// each name that leads there. Where a path leads decides, and not its form.
func TestARightSideBelowAServiceOfTheSystemIsRefused(t *testing.T) {
	f := newBelowFixture(t)
	newNamed(t, f.root, `{"name":"c","bind":{"/t":"/sys/task","/sys/task":"/sys/task","/s":"/sys","/telemetry/write":"/telemetry/write"}}`)
	f.refused(t, "/New", `{"name":"d","bind":{"/x":"/sys/task/Run"}}`, "invalid_argument", "a whole service of the system")
	f.refused(t, "/New", `{"name":"d","bind":{"/x":"/sealab.task/Run"}}`, "invalid_argument", "a whole service of the system")
	for _, to := range []string{"/sys/realm/a", "/sys/volume/a", "/telemetry/write/a", "/telemetry/read/a"} {
		f.refused(t, "/New", `{"name":"d","bind":{"/x":"`+to+`"}}`, "invalid_argument", "a whole service of the system")
	}
	newNamed(t, f.root, `{"name":"c/m"}`)
	for _, to := range []string{"/t/Run", "/sys/task/Run", "/s/task/Run", "/telemetry/write/a"} {
		f.refused(t, "/New", `{"name":"c/d","bind":{"/x":"`+to+`"}}`, "invalid_argument", "a whole service of the system")
		f.refused(t, "/Bind", `{"realm":"c/m","bind":{"/x":"`+to+`"}}`, "invalid_argument", "a whole service of the system")
	}
	// A change above that leads a bind of a realm below there is refused.
	newNamed(t, f.root, `{"name":"e","bind":{"/a":"/peers"}}`)
	newNamed(t, f.root, `{"name":"e/k","bind":{"/x":"/a/task/Run"}}`)
	f.refused(t, "/Bind", `{"realm":"e","bind":{"/a":"/sys"}}`, "invalid_argument", "would lose")
	// The same spelling below a server is a bind below that server.
	newNamed(t, f.root, `{"name":"g","bind":{"/sys/task":"/peers/apple/sys/task"}}`)
	reaches(t, f.taskIn(t, "g"), "/sys/task/Run", "/apple/sys/task/Run")
}

// Point 8: GET of such a name asks the server for the path that the name leads
// to, and never gives the description of the server above.
func TestGetOfANameBelowAServerAsksThatPath(t *testing.T) {
	f := newBelowFixture(t)
	newNamed(t, f.root, `{"name":"c","bind":{"/described":"/peers/apple/described","/set":"/peers/apple/set","/junk":"/peers/apple/junk","/nothing":"/peers/apple/nothing"}}`)
	task := f.taskIn(t, "c")
	const noDescription = "the name leads below a server that gives no description of that path"
	entries := map[string]map[string]any{}
	var answered struct{ Services []map[string]any }
	json.Unmarshal(mustCall(t, task, "GET", "/", "").body, &answered)
	for _, e := range answered.Services {
		entries[e["service"].(string)] = e
	}
	if got := entries["/described"]; got == nil || got["protocol"] != "x.example/described/v1" {
		t.Errorf("GET / gives /described %v", got)
	}
	if got := entries["/set"]; got == nil || got["set"] != true || got["protocol"] != nil {
		t.Errorf("GET / gives /set %v", got)
	}
	body := string(mustCall(t, task, "GET", "/", "").body)
	if strings.Contains(body, "x.example/apple/v1") || strings.Count(body, noDescription) != 2 {
		t.Errorf("GET / holds the protocol of the server above, or not two errors: %s", body)
	}
	if a := mustCall(t, task, "GET", "/described", ""); !strings.Contains(string(a.body), `"service":"/described"`) {
		t.Errorf("GET /described answers %d %s", a.status, a.body)
	}
	if a := mustCall(t, task, "GET", "/set", ""); !strings.Contains(string(a.body), `"service":"/set/leaf"`) {
		t.Errorf("GET /set answers %d %s", a.status, a.body)
	}
	// The answer of the server with a status of 400 or more is the answer.
	if a := mustCall(t, task, "GET", "/nothing", ""); a.status != http.StatusNotFound || !strings.Contains(string(a.body), "no such path of apple") {
		t.Errorf("GET /nothing answers %d %s", a.status, a.body)
	}
	a := mustCall(t, task, "GET", "/junk", "")
	wantCodeOf(t, a, http.StatusServiceUnavailable, "unavailable")
	if !strings.Contains(string(a.body), noDescription) {
		t.Errorf("GET /junk answers %s", a.body)
	}
	for _, call := range f.server.calls() {
		if call.path == "/apple" {
			t.Errorf("the Linker asked the server above for its own description")
		}
	}
}

// Point 9: Show gives the right side as SOURCE and the protocol of the path.
func TestShowOfANameBelowAServer(t *testing.T) {
	f := newBelowFixture(t)
	newNamed(t, f.root, `{"name":"c","bind":{"/described":"/peers/apple/described","/nothing":"/peers/apple/nothing"}}`)
	got := map[string]map[string]any{}
	for _, s := range rawShow(t, f.root, "c") {
		got[s["name"].(string)] = s
	}
	if s := got["/described"]; s["to"] != "/peers/apple/described" || s["protocol"] != "x.example/described/v1" {
		t.Errorf("Show gives /described %v", s)
	}
	if s := got["/nothing"]; s["to"] != "/peers/apple/nothing" || s["protocol"] != nil {
		t.Errorf("Show gives /nothing %v", s)
	}
}

// Point 10: Explain names the server, with the parts before the rest in rest,
// and says of a wrong spelling that the server gives no description of it.
func TestExplainOfAPathBelowAServer(t *testing.T) {
	f := newBelowFixture(t)
	newNamed(t, f.root, `{"name":"c","bind":{"/described":"/peers/apple/described","/cidr":"/peers/apple/cidr","/sys/realm":"/sys/realm"}}`)
	const steps = `"steps":[{"realm":"c","from":"/%[1]s","to":"/peers/apple/%[1]s","path":"/peers/apple/%[1]s%[2]s"},{"from":"/peers","to":"./peers","path":"./peers/apple/%[1]s%[2]s"}],"end":"server","realm":"peers","daemon":"apple","name":"apple","rest":"%[1]s%[2]s"`
	wantExplained(t, f.root, `{"realm":"c","path":"/described/v1"}`, "{"+fmt.Sprintf(steps, "described", "/v1")+"}", "")
	wantExplained(t, f.root, `{"realm":"c","path":"/cidr"}`, "{"+fmt.Sprintf(steps, "cidr", "")+"}", "/peers/apple/cidr")
	// The caller's own bind leads above it, with the path or below it.
	task := f.taskIn(t, "c")
	for _, path := range []string{"/described", "/described/v1"} {
		wantExplained(t, task, `{"path":"`+path+`"}`, `{"steps":[{"from":"/described"}],"end":"above"}`, "")
	}
}

// wantCallLines waits for a line "call" of each service that want names, and
// fails unless each such line names the endpoint that want gives for it.
func wantCallLines(t *testing.T, log *lockedBuffer, want map[string]string) {
	t.Helper()
	// The line of a call can come after its answer.
	of := func() map[string]any {
		endpoints := map[string]any{}
		for _, l := range logLines(t, log, "call") {
			name, _ := l["service"].(string)
			if _, ok := want[name]; ok {
				endpoints[name] = l["endpoint"]
			}
		}
		return endpoints
	}
	waitFor(t, func() bool { return len(of()) == len(want) })
	for name, endpoint := range of() {
		if endpoint != want[name] {
			t.Errorf("the line of %s names the endpoint %v, want %q", name, endpoint, want[name])
		}
	}
}

// Point 11: the line and the span of a call name the path that the caller
// called, and no part of the right side.
func TestTheLineAndTheSpanNameTheCalledPath(t *testing.T) {
	f := newBelowFixture(t)
	newNamed(t, f.root, `{"name":"c","bind":{"/cider":"/peers/apple/cider","/fetch":"/peers/apple/cider/Fetch"}}`)
	task := f.taskIn(t, "c")
	reaches(t, task, "/cider/v1/press", "/apple/cider/v1/press")
	reaches(t, task, "/fetch", "/apple/cider/Fetch")
	want := map[string]string{"cider": "v1", "fetch": ""}
	wantCallLines(t, f.log, want)
	seen := map[string]bool{}
	deadline := time.After(3 * time.Second)
	for len(seen) < 2 {
		select {
		case s := <-f.telemetry:
			for _, sp := range s.spans {
				name, _ := attrValue(sp, "sealab.service")["stringValue"].(string)
				if endpoint, ok := want[name]; ok {
					seen[name] = true
					if got, _ := attrValue(sp, "sealab.endpoint")["stringValue"].(string); got != endpoint {
						t.Errorf("the span of %s names the endpoint %v, want %q", name, got, endpoint)
					}
				}
			}
		case <-deadline:
			t.Fatalf("spans of %v, want of cider and of fetch", seen)
		}
	}
}

// Point 12: a record with such a bind restores, as does one that reached the
// state through a set that gained a server.
func TestSuchARecordRestores(t *testing.T) {
	f := newBelowFixture(t)
	newNamed(t, f.root, `{"name":"c","bind":{"/cider":"/peers/apple/cider","/sys/realm":"/sys/realm"}}`)
	callOK(t, f.root, realmSvc+"/Bind", `{"bind":{"/cider":"./peers/apple/cider"}}`)
	// The set of o gains the server s above the path of g/y.
	f.realms(t, "o", "o/r")
	callOK(t, f.root, realmSvc+"/Bind", `{"realm":"o","bind":{"/s":"./r"}}`)
	newNamed(t, f.root, `{"name":"o/g","bind":{"/y":"/s/t/y"}}`)
	f.daemonIn(t, "o/r", "t", "t")
	callOK(t, f.root, realmSvc+"/Bind", `{"realm":"o","bind":{"/b":"./r"}}`)
	// The daemon's task and its server live through the restart.
	f.restart(t, nil)
	f.root = rootCaller(f.l)
	for _, realm := range []string{"c", "o/g"} {
		callOK(t, f.root, realmSvc+"/Show", `{"realm":"`+realm+`"}`)
	}
	reaches(t, f.taskIn(t, "c"), "/cider/v1", "/apple/cider/v1")
	reaches(t, f.root, "/cider", "/apple/cider")
}

// A query string passes a bind below a server as the caller wrote it.
func TestAQueryPassesABindBelowAServer(t *testing.T) {
	f := newBelowFixture(t)
	newNamed(t, f.root, `{"name":"c","bind":{"/cider":"/peers/apple/cider"}}`)
	reaches(t, f.taskIn(t, "c"), "/cider/v1?q=../x&z=%2e", "/apple/cider/v1?q=../x&z=%2e")
}

// Three realms in a line, each of which lends less, reach their own paths and
// no other, whatever the caller writes.
func TestEachRealmOfALineReachesItsOwnPathsAlone(t *testing.T) {
	f := newBelowFixture(t)
	newNamed(t, f.root, `{"name":"m","bind":{"/cider":"/peers/apple/cider","/sys/realm":"/sys/realm"}}`)
	newNamed(t, f.root, `{"name":"m/n","bind":{"/juice":"/cider/juice","/sys/realm":"/sys/realm"}}`)
	newNamed(t, f.root, `{"name":"m/n/o","bind":{"/sip":"/juice/sip"}}`)
	prefixes := map[string]string{"m": "/apple/cider", "m/n": "/apple/cider/juice", "m/n/o": "/apple/cider/juice/sip"}
	names := map[string]string{"m": "cider", "m/n": "juice", "m/n/o": "sip"}
	words := []string{"cider", "juice", "sip", "apple", "peers", "v1", "x", ".", "..", "", "%", "%2e%2e", "a%2fb"}
	r := rand.New(rand.NewPCG(1, 2))
	// The calls make more spans than the receiver holds, and Close sends what
	// waits.
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	go func() {
		for {
			select {
			case <-f.telemetry:
			case <-done:
				return
			}
		}
	}()
	for realm, prefix := range prefixes {
		socket := socketOf(f.dir, spawnIn(t, f.root, `{"realm":"`+realm+`","image":"img"}`))
		before := len(f.server.calls())
		for range 200 {
			parts := []string{names[realm]}
			if r.IntN(5) == 0 {
				parts = nil
			}
			for range r.IntN(5) {
				parts = append(parts, words[r.IntN(len(words))])
			}
			postRaw(t, socket, "/"+strings.Join(parts, "/"))
		}
		calls := f.server.calls()[before:]
		if len(calls) == 0 {
			t.Fatalf("%s: no call reached the server", realm)
		}
		for _, c := range calls {
			if c.path != prefix && !strings.HasPrefix(c.path, prefix+"/") {
				t.Errorf("%s reaches %s, outside %s", realm, c.path, prefix)
			}
		}
	}
}
