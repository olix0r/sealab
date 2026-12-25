package linker

// The tests of the form of the first part below a name. Below the name of a
// server it is a part of a path. Below a service of the host or of the system it
// is an endpoint name.

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// longPart is a part of a path of 63 bytes with hyphens.
var longPart = "a" + strings.Repeat("-b", 31)

// pathParts are parts of a path that are no endpoint name, and v1 and Cap,
// which are.
var pathParts = []string{"my-app", "v1", "a-b-c", longPart, "Cap"}

func TestAPartDirectlyBelowADaemonsNameIsAPartOfAPath(t *testing.T) {
	f := newBelowFixture(t)
	drainSpans(t, f)
	newNamed(t, f.root, `{"name":"c","bind":{"/s":"/peers"}}`)
	lent := f.taskIn(t, "c")
	for _, part := range pathParts {
		reaches(t, f.root, "/peers/apple/"+part, "/apple/"+part)
		reaches(t, f.root, "/peers/apple/"+part+"/Press", "/apple/"+part+"/Press")
		reaches(t, lent, "/s/apple/"+part+"/Press", "/apple/"+part+"/Press")
	}
	// GET asks the server, and its answer is the answer.
	if a := mustCall(t, f.root, "GET", "/peers/apple/my-app", ""); a.status != http.StatusOK || !strings.Contains(string(a.body), `"service":"/peers/apple/my-app"`) {
		t.Errorf("GET /peers/apple/my-app answers %d %s", a.status, a.body)
	}
	if a := mustCall(t, lent, "GET", "/s/apple/a-b-c", ""); a.status != http.StatusNotFound || !strings.Contains(string(a.body), "no such path of apple") {
		t.Errorf("GET /s/apple/a-b-c answers %d %s", a.status, a.body)
	}
}

func TestAPartDirectlyBelowATasksNameIsAPartOfAPath(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.daemonLive(t, f.daemon)
	task := spawnIn(t, root, servingBody("a", "foo"))
	s := f.serveTask(t, task, "foo")
	inA := socketCaller(socketOf(f.dir, spawnIn(t, root, `{"realm":"a","image":"img"}`)))
	for _, part := range pathParts {
		wantAnswer(t, mustCall(t, inA, "POST", "/foo/"+part+"/Call", `{}`), `{"ok":true}`)
	}
	var got []string
	for _, c := range s.calls() {
		got = append(got, c.path)
	}
	want := []string{"/foo/my-app/Call", "/foo/v1/Call", "/foo/a-b-c/Call", "/foo/" + longPart + "/Call", "/foo/Cap/Call"}
	if !slices.Equal(got, want) {
		t.Errorf("the server got %v, want %v", got, want)
	}
}

// The Linker refuses a part that is no part of a path, and does not call the
// server.
func TestAPartThatIsNoPartOfAPathDoesNotReachAServer(t *testing.T) {
	f := newBelowFixture(t)
	drainSpans(t, f)
	newNamed(t, f.root, `{"name":"c","bind":{"/s":"/peers"}}`)
	socket := socketOf(f.dir, spawnIn(t, f.root, `{"realm":"c","image":"img"}`))
	before := len(f.server.calls())
	for _, part := range []string{"", ".", "..", "a%2fb", "%2e%2e", "a%20b", "a\tb", "a\x01b", "1a", "_a", "-a", ".a"} {
		for _, tail := range []string{"", "/Press"} {
			path := "/s/apple/" + part + tail
			// A path that ends in an empty part is one "/" after the name.
			if got := postRaw(t, socket, path); got != "not_found" && got != "" {
				t.Errorf("POST %q answers %q, want not_found", path, got)
			}
		}
	}
	if after := f.server.calls()[before:]; len(after) != 0 {
		t.Errorf("the server got %v", after)
	}
}

// The first part below a service of the host or of the system is an endpoint
// name.
func TestAHyphenDirectlyBelowAServiceOfTheHostOrTheSystemIsRefused(t *testing.T) {
	f := newBelowFixture(t)
	drainSpans(t, f)
	var got []string
	f.l.host.(*fakeHost).put(serviceA, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.URL.Path)
		io.WriteString(w, r.URL.Path)
	}))
	for _, path := range []string{"/" + serviceA + "/my-app", "/" + serviceA + "/my-app/Press", "/sys/task/my-app", "/sys/realm/a-b-c"} {
		a := mustCall(t, f.root, "POST", path, `{}`)
		var e struct{ Code, Message string }
		json.Unmarshal(a.body, &e)
		if a.status != http.StatusNotFound || e.Message != "not found" {
			t.Errorf("POST %s answers %d %s, want the Linker's not_found", path, a.status, a.body)
		}
	}
	if len(got) != 0 {
		t.Errorf("the service of the host got %v", got)
	}
	for _, path := range []string{"/" + serviceA + "/my-app/1", "/sys/task/my-app/1"} {
		a := mustCall(t, f.root, "POST", realmSvc+"/Explain", `{"path":"`+path+`"}`)
		wantCodeOf(t, a, http.StatusBadRequest, "invalid_argument")
	}
}

// A service of the system answers a path that it lacks as the Linker does, so
// the check of its first part shows on badEndpoint alone.
func TestTheFirstPartBelowAServiceOfTheSystemIsAnEndpointName(t *testing.T) {
	for part, want := range map[string]bool{"Run": false, "my-app": true, "a.b": true} {
		for _, target := range []string{TaskService, RealmService, serviceA} {
			if got := badEndpoint([]string{"x", part}, found{used: 1, below: []string{part}, target: target}); got != want {
				t.Errorf("badEndpoint of %s below %s is %v, want %v", part, target, got, want)
			}
		}
	}
}

// A part that is no name can follow a part of a path below a server's name, as
// it can follow an endpoint name.
func TestExplainOfARestBelowAHyphen(t *testing.T) {
	f := newBelowFixture(t)
	const steps = `"steps":[{"from":"/peers","to":"./peers","path":"./peers/apple/my-app%[1]s"}],"end":"server","realm":"peers","daemon":"apple","name":"apple","rest":"my-app%[1]s"`
	for _, rest := range []string{"/Press", "/1"} {
		wantExplained(t, f.root, `{"path":"/peers/apple/my-app`+rest+`"}`, "{"+strings.ReplaceAll(steps, "%[1]s", rest)+"}", "")
	}
	wantCodeOf(t, mustCall(t, f.root, "POST", realmSvc+"/Explain", `{"path":"/peers/apple/1"}`), http.StatusBadRequest, "invalid_argument")
	// A local path of a server too.
	wantExplained(t, f.root, `{"path":"./peers/apple/my-app"}`, `{"steps":[],"end":"server","realm":"peers","daemon":"apple","name":"apple","rest":"my-app"}`, "")
	// A bind of the caller's own realm that leads above it.
	newNamed(t, f.root, `{"name":"c","bind":{"/cider":"/peers/apple","/sys/realm":"/sys/realm"}}`)
	wantExplained(t, f.taskIn(t, "c"), `{"path":"/cider/my-app/1"}`, `{"steps":[{"from":"/cider"}],"end":"above"}`, "")
}

// The line and the span of a call name the server as the service, and the part
// below its name as the endpoint.
func TestTheLineAndTheSpanOfACallBelowAHyphen(t *testing.T) {
	f := newBelowFixture(t)
	reaches(t, f.root, "/peers/apple/apple-press/Press", "/apple/apple-press/Press")
	var line map[string]any
	for _, text := range strings.Split(f.log.String(), "\n") {
		var l map[string]any
		if json.Unmarshal([]byte(text), &l) == nil && l["msg"] == "call" && l["service"] == "peers/apple" {
			line = l
		}
	}
	if line["endpoint"] != "apple-press" || line["status"] != float64(http.StatusOK) {
		t.Errorf("the line is %v", line)
	}
	deadline := time.After(3 * time.Second)
	for {
		select {
		case s := <-f.telemetry:
			for _, sp := range s.spans {
				if attrValue(sp, "sealab.service")["stringValue"] != "peers/apple" {
					continue
				}
				if got := attrValue(sp, "sealab.endpoint")["stringValue"]; got != "apple-press" || sp["name"] != "peers/apple-press" {
					t.Errorf("the span %v names the endpoint %v", sp["name"], got)
				}
				return
			}
		case <-deadline:
			t.Fatal("no span of peers/apple")
		}
	}
}

// The Linker cannot ask a server that is away, and answers unavailable.
func TestAHyphenBelowAServerThatIsAwayIsUnavailable(t *testing.T) {
	f := newBelowFixture(t)
	drainSpans(t, f)
	callOK(t, f.root, taskSvc+"/StopDaemon", `{"realm":"peers","daemon":"apple"}`)
	for _, part := range pathParts {
		reaches(t, f.root, "/peers/apple/"+part+"/Press", "unavailable")
		reaches(t, f.root, "/peers/apple/"+part, "unavailable")
	}
}

// The host reads a path below a server with a set, also one with a hyphen.
func TestTheHostReadsAHyphenBelowASetOfAServer(t *testing.T) {
	f, _, _, _ := farFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/inbox":
			io.WriteString(w, `{"entries":[{"service":"/apple/my-app"}]}`)
		case "/inbox/my-app":
			io.WriteString(w, `{"service":"my-app","description":"d","endpoints":[]}`)
		default:
			writeError(w, http.StatusNotFound, "not_found", "not found")
		}
	}))
	root := rootCaller(f.l)
	got := mustCall(t, root, "GET", "/@"+f.a+":bot/my-app", "")
	if got.status != http.StatusOK || !strings.Contains(string(got.body), `"service":"/bot/my-app"`) {
		t.Errorf("the host reads %d %s", got.status, got.body)
	}
}
