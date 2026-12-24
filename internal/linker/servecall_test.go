package linker

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// Each test binds the socket of a server itself, where a task of a daemon
// would, and writes the record that serves the name, as servednames_test.go
// does.

// serverSeen is what a server got of one call.
type serverSeen struct {
	method, path, scope string
	header              http.Header
}

// serverStandIn is a server that a test binds: it records each call and
// answers with the handler.
type serverStandIn struct {
	mu      sync.Mutex
	seen    []serverSeen
	accepts atomic.Int64
}

func (s *serverStandIn) calls() []serverSeen {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]serverSeen(nil), s.seen...)
}

type countingAccept struct {
	net.Listener
	n *atomic.Int64
}

func (c countingAccept) Accept() (net.Conn, error) {
	conn, err := c.Listener.Accept()
	if err == nil {
		c.n.Add(1)
	}
	return conn, err
}

// serveDir makes the serve directory of the daemon's last task, as a start of
// the task does.
func (f *serveFixture) serveDir(t *testing.T, daemon string) string {
	t.Helper()
	f.daemonLive(t, daemon)
	dir := filepath.Join(f.dir, lastTaskOf(f.fr, daemon), "serve")
	if err := os.MkdirAll(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	return dir
}

// bind binds NAME.sock in the serve directory of the daemon's task, with mode 0666,
// and serves h on it. The server also answers GET /NAME with a description.
func (f *serveFixture) bind(t *testing.T, daemon, name string, h http.Handler) *serverStandIn {
	t.Helper()
	s := &serverStandIn{}
	path := filepath.Join(f.serveDir(t, daemon), name+".sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o666); err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.seen = append(s.seen, serverSeen{r.Method, r.URL.Path, r.Header.Get(service.ScopeHeader), r.Header.Clone()})
		s.mu.Unlock()
		h.ServeHTTP(w, r)
	})}
	go srv.Serve(countingAccept{ln, &s.accepts})
	t.Cleanup(func() { srv.Close() })
	return s
}

// answersOK answers each call with a body and the fact of a service.
var answersOK = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Trailer", service.FactsTrailer)
	io.WriteString(w, `{"ok":true}`)
	w.Header().Set(service.FactsTrailer, "gen_ai.usage.output_tokens=42")
})

// wired serves inbox with the daemon, lends it to a/b/c, and holds it as bot
// in a. It returns the ids of a task in a, in a/b and in a/b/c.
func (f *serveFixture) wired(t *testing.T) (inA, inB, inC string) {
	t.Helper()
	root := rootCaller(f.l)
	c := newNamed(t, root, `{"name":"a/b/c"}`)
	f.restart(t, map[string]map[string]any{
		f.daemon: {"serve": []string{"inbox"}},
		f.a:      {"own": map[string]string{"bot": "b/inbox"}},
		c:        {"services": map[string]string{"inbox": "inbox"}},
	})
	root = rootCaller(f.l)
	return spawnIn(t, root, `{"realm":"a","image":"img"}`), spawnIn(t, root, `{"realm":"a/b","image":"img"}`), spawnIn(t, root, `{"realm":"a/b/c","image":"img"}`)
}

// A call from a task of the realm that serves, from a realm below that is
// lent the name and by an inward name reaches the server with the served name
// in the path. No token reaches the server or the caller.
func TestACallReachesTheServerWithTheServedName(t *testing.T) {
	f := newServeFixture(t)
	inA, inB, inC := f.wired(t)
	s := f.bind(t, f.daemon, "inbox", answersOK)
	for _, c := range []struct{ task, name string }{{inB, "inbox"}, {inC, "inbox"}, {inA, "bot"}} {
		a := mustCall(t, socketCaller(socketOf(f.dir, c.task)), "POST", "/"+c.name+"/Call?x=1", `{}`)
		if a.status != http.StatusOK || string(a.body) != `{"ok":true}` {
			t.Fatalf("a call of %s answers %d %s", c.name, a.status, a.body)
		}
		leaks(t, "the answer of "+c.name, fmt.Sprint(a.header, string(a.body)))
	}
	got := s.calls()
	if len(got) != 3 {
		t.Fatalf("the server got %d calls, want 3", len(got))
	}
	for _, c := range got {
		if c.path != "/inbox/Call" {
			t.Errorf("the server got the path %q, want /inbox/Call", c.path)
		}
		leaks(t, "the call at the server", fmt.Sprint(c.path, c.header))
	}
	leaks(t, "the log", f.log.String())
}

// A server receives the path of its caller from the lowest realm that holds
// both the caller and the daemon: a realm, and never the daemon, for a task of
// the daemon itself. A task that a task ran has the id of that task before its
// own. A server in a/b receives no id of a or of b. What a client puts in the
// header, or names in Connection, changes nothing.
func TestAServerReceivesTheCallersPathFromTheRealmThatHoldsBoth(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	c := newNamed(t, root, `{"name":"a/b/c"}`)
	d := newNamed(t, root, `{"name":"a/d"}`)
	f.restart(t, map[string]map[string]any{
		f.daemon: {"serve": []string{"inbox"}},
		f.a:      {"services": map[string]string{TaskService: TaskService}, "own": map[string]string{"bot": "b/inbox"}},
		f.b:      {"services": map[string]string{TaskService: TaskService}},
		c:        {"services": map[string]string{"inbox": "inbox"}},
		d:        {"services": map[string]string{"post": "bot"}},
	})
	root = rootCaller(f.l)
	f.bind(t, f.daemon, "inbox", saysCaller)
	in := func(realm string) string { return spawnIn(t, root, `{"realm":"`+realm+`","image":"img"}`) }
	inA, inB, inC, inD := in("a"), in("a/b"), in("a/b/c"), in("a/d")
	under := func(task string) string { return spawnIn(t, socketCaller(socketOf(f.dir, task)), `{"image":"img"}`) }
	ofA, ofB := under(inA), under(inB)
	own, _ := f.l.servingTask(token(f.b, "inbox"))
	if own == "" {
		t.Fatal("the daemon has no task")
	}
	for _, x := range []struct{ what, task, name, want string }{
		{"the daemon's realm", inB, "inbox", "/" + inB},
		{"a realm below the daemon's", inC, "inbox", "/" + c + "/" + inC},
		{"the realm above the daemon's", inA, "bot", "/" + inA},
		{"a realm beside the daemon's", inD, "post", "/" + d + "/" + inD},
		{"the daemon itself", own, "inbox", "/" + f.daemon + "/" + own},
		{"a task of the daemon's realm", ofB, "inbox", "/" + inB + "/" + ofB},
		{"a task of the realm above the daemon's", ofA, "bot", "/" + inA + "/" + ofA},
	} {
		for _, forged := range []http.Header{
			{},
			{"Sealab-Realm": {"/"}},
			{"sealab-realm": {"/x", "/"}, "Connection": {"Sealab-Realm"}},
		} {
			req, err := http.NewRequest("POST", "http://sealab/"+x.name+"/Call", strings.NewReader(`{}`))
			if err != nil {
				t.Fatal(err)
			}
			req.Header = forged
			resp, err := unixClient(socketOf(f.dir, x.task)).Do(req)
			if err != nil {
				t.Fatal(err)
			}
			got, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if string(got) != x.want {
				t.Errorf("a call from a task of %s with the headers %v reaches the server as %s, want %s", x.what, forged, got, x.want)
			}
		}
	}
}

// Each case answers unavailable at once, and the server is not reached when
// one is bound.
func TestACallOfAServerThatNothingServesAnswersUnavailable(t *testing.T) {
	cases := []string{"no file", "mode 0755", "a link", "a link for the directory", "not live", "no daemon", "other name", "empty target"}
	for _, name := range cases {
		t.Run(name, func(t *testing.T) {
			f := newServeFixture(t)
			_, inB, _ := f.wired(t)
			var s *serverStandIn
			dir := f.serveDir(t, f.daemon)
			switch name {
			case "no file":
			case "mode 0755":
				s = f.bind(t, f.daemon, "inbox", answersOK)
				os.Chmod(filepath.Join(dir, "inbox.sock"), 0o755)
			case "a link":
				s = f.bind(t, f.daemon, "real", answersOK)
				os.Symlink(filepath.Join(dir, "real.sock"), filepath.Join(dir, "inbox.sock"))
			case "a link for the directory":
				s = f.bind(t, f.daemon, "inbox", answersOK)
				if err := os.Rename(dir, dir+".real"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(dir+".real", dir); err != nil {
					t.Fatal(err)
				}
			case "not live":
				s = f.bind(t, f.daemon, "inbox", answersOK)
				f.restart(t, map[string]map[string]any{f.daemon: {"stopped": true}})
				inB = spawnIn(t, rootCaller(f.l), `{"realm":"a/b","image":"img"}`)
			case "no daemon":
				s = f.bind(t, f.daemon, "inbox", answersOK)
				f.restart(t, map[string]map[string]any{f.daemon: {"serve": []string{}}})
				inB = spawnIn(t, rootCaller(f.l), `{"realm":"a/b","image":"img"}`)
			case "other name":
				s = f.bind(t, f.daemon, "inbox", answersOK)
				f.restart(t, map[string]map[string]any{f.daemon: {"serve": []string{"admin"}}})
				inB = spawnIn(t, rootCaller(f.l), `{"realm":"a/b","image":"img"}`)
			case "empty target":
				s = f.bind(t, f.daemon, "inbox", answersOK)
				f.restart(t, map[string]map[string]any{f.a: {"own": map[string]string{"bot": ""}}, f.daemon: {"serve": []string{"inbox"}}})
				inA := spawnIn(t, rootCaller(f.l), `{"realm":"a","image":"img"}`)
				a := mustCall(t, socketCaller(socketOf(f.dir, inA)), "POST", "/bot/Call", `{}`)
				wantCodeOf(t, a, http.StatusServiceUnavailable, "unavailable")
				return
			}
			from, path := inB, "/inbox/Call"
			if name == "no daemon" || name == "other name" {
				// The realm a/b no longer holds the name, so a holds it as
				// its inward name.
				from, path = spawnIn(t, rootCaller(f.l), `{"realm":"a","image":"img"}`), "/bot/Call"
			}
			a := mustCall(t, socketCaller(socketOf(f.dir, from)), "POST", path, `{}`)
			wantCodeOf(t, a, http.StatusServiceUnavailable, "unavailable")
			if name == "not live" || name == "no daemon" {
				wantMessage(t, a, goneServer)
			}
			leaks(t, "the answer", string(a.body))
			if s != nil && len(s.calls()) != 0 {
				t.Errorf("the server got %v", s.calls())
			}
		})
	}
}

// An inward name leads to an inward name of the realm directly below, and the
// call goes on down to the daemon.
func TestAnInwardNameLeadsOnThroughAnInwardNameBelow(t *testing.T) {
	f := newServeFixture(t)
	c := newNamed(t, rootCaller(f.l), `{"name":"a/b/c"}`)
	d := callOK(t, rootCaller(f.l), taskSvc+"/NewDaemon", `{"name":"srv","realm":"a/b/c","image":"img","args":["run"]}`)["id"].(string)
	f.restart(t, map[string]map[string]any{
		d:   {"serve": []string{"inbox"}},
		f.a: {"own": map[string]string{"bot": "b/again"}},
		f.b: {"own": map[string]string{"again": "c/inbox"}},
		c:   {},
	})
	s := f.bind(t, d, "inbox", answersOK)
	inA := spawnIn(t, rootCaller(f.l), `{"realm":"a","image":"img"}`)
	// a holds bot, which leads to the name again of a/b, and again leads on
	// to a live server in a/b/c.
	a := mustCall(t, socketCaller(socketOf(f.dir, inA)), "POST", "/bot/Call", `{}`)
	if a.status != http.StatusOK {
		t.Errorf("the call answers %d %s", a.status, a.body)
	}
	if got := s.calls(); len(got) != 1 || got[0].path != "/inbox/Call" {
		t.Errorf("the server got %v, want one call of /inbox/Call", got)
	}
}

// A call counts from before the dial until the call ends: two tasks of one
// realm share the bound, and the call above the bound answers unavailable with no
// dial. The count of another realm is apart.
func TestTheCallsFromOneRealmAreBounded(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	c := newNamed(t, root, `{"name":"a/b/c"}`)
	d := newNamed(t, root, `{"name":"a/b/d"}`)
	f.restart(t, map[string]map[string]any{
		f.daemon: {"serve": []string{"inbox"}},
		c:        {"services": map[string]string{"inbox": "inbox"}},
		d:        {"services": map[string]string{"inbox": "inbox"}},
	})
	root = rootCaller(f.l)
	release := make(chan struct{})
	s := f.bind(t, f.daemon, "inbox", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		io.WriteString(w, `{}`)
	}))
	one := socketCaller(socketOf(f.dir, spawnIn(t, root, `{"realm":"a/b/c","image":"img"}`)))
	two := socketCaller(socketOf(f.dir, spawnIn(t, root, `{"realm":"a/b/c","image":"img"}`)))
	other := socketCaller(socketOf(f.dir, spawnIn(t, root, `{"realm":"a/b/d","image":"img"}`)))
	var wg sync.WaitGroup
	for i := range maxServeCallsFrom {
		who := one
		if i%2 == 1 {
			who = two
		}
		wg.Go(func() { mustCall(t, who, "POST", "/inbox/Call", `{}`) })
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(s.calls()) < maxServeCallsFrom && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if n := len(s.calls()); n != maxServeCallsFrom {
		t.Fatalf("the server got %d calls, want %d", n, maxServeCallsFrom)
	}
	accepts := s.accepts.Load()
	wantCodeOf(t, mustCall(t, two, "POST", "/inbox/Call", `{}`), http.StatusServiceUnavailable, "unavailable")
	wantCodeOf(t, mustCall(t, one, "GET", "/inbox", ``), http.StatusServiceUnavailable, "unavailable")
	if s.accepts.Load() != accepts {
		t.Error("a call above the bound dialed")
	}
	// A call of another realm is under its own bound.
	go func() { mustCall(t, other, "POST", "/inbox/Call", `{}`) }()
	deadline = time.Now().Add(5 * time.Second)
	for len(s.calls()) <= maxServeCallsFrom && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if len(s.calls()) <= maxServeCallsFrom {
		t.Error("a call of another realm did not reach the server")
	}
	close(release)
	wg.Wait()
	// The calls ended, so the count is free again.
	if a := mustCall(t, one, "POST", "/inbox/Call", `{}`); a.status != http.StatusOK {
		t.Errorf("a call after the others ended answers %d %s", a.status, a.body)
	}
}

// The calls into one served name are bounded at 256 in all, and each count
// goes when its call ends.
func TestTheCallsIntoOneServedNameAreBoundedAt256(t *testing.T) {
	if maxServeCalls != 256 || maxServeCallsFrom != 64 {
		t.Errorf("the bounds are %d and %d, and docs/realm-contract.md says 256 and 64", maxServeCalls, maxServeCallsFrom)
	}
	l := &Linker{}
	key := serveKey{"r", "inbox"}
	var releases []func()
	for i := range maxServeCalls {
		release, ok := l.takeServeCall(key, fmt.Sprint("caller", i/maxServeCallsFrom))
		if !ok {
			t.Fatalf("the call %d is refused", i)
		}
		releases = append(releases, release)
	}
	if _, ok := l.takeServeCall(key, "another"); ok {
		t.Error("the call above 256 is taken")
	}
	if _, ok := l.takeServeCall(serveKey{"r", "admin"}, "another"); !ok {
		t.Error("the count of another name is not apart")
	}
	releases[0]()
	releases[0]()
	if _, ok := l.takeServeCall(key, "another"); !ok {
		t.Error("the call after an end is refused")
	}
	if _, ok := l.takeServeCall(key, "another"); ok {
		t.Error("a release that ran twice freed two places")
	}
}

// The Linker reads no facts from a server whose realm lacks the attribute of facts, and
// the span of a call through no name of the root names no service of the host
// and holds no token.
func TestTheSpanOfACallIntoAServerHoldsNoFactsAndNoHostService(t *testing.T) {
	f := newServeFixture(t)
	_, inB, _ := f.wired(t)
	f.bind(t, f.daemon, "inbox", answersOK)
	mustCall(t, socketCaller(socketOf(f.dir, inB)), "POST", "/inbox/Call", `{}`)
	deadline := time.After(5 * time.Second)
	for {
		select {
		case s := <-f.telemetry:
			for _, sp := range s.spans {
				leaks(t, "a span", fmt.Sprint(sp))
				if attrValue(sp, "sealab.service")["stringValue"] != "inbox" {
					continue
				}
				if attrValue(sp, "sealab.host_service")["stringValue"] != nil && attrValue(sp, "sealab.host_service")["stringValue"] != "" {
					t.Errorf("the span names the host service %v", attrValue(sp, "sealab.host_service"))
				}
				if attrValue(sp, "gen_ai.usage.output_tokens") != nil {
					t.Errorf("the span holds a fact of the server: %v", sp)
				}
				if attrValue(sp, "sealab.facts_dropped") != nil {
					t.Errorf("the span says that facts were dropped: %v", sp)
				}
				return
			}
		case <-deadline:
			t.Fatal("no span of the call into the server")
		}
	}
}

// describes is a description that a server gives, with a protocol.
const describes = `{"service":"inbox","protocol":"x.example/inbox/v1","description":"A server.","endpoints":[{"name":"Call","description":"Calls."}]}`

// GET / gives a served name with the description of the server, marked as the
// claim of a task, with the protocol that it states. The server is asked with the served name.
func TestGETRootDescribesAServerAsAClaim(t *testing.T) {
	f := newServeFixture(t)
	_, inB, inC := f.wired(t)
	c, err := f.l.realmNamed(nil, "a/b/c")
	if err != nil {
		t.Fatal(err)
	}
	s := f.bind(t, f.daemon, "inbox", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, describes)
	}))
	for _, task := range []string{inB, inC} {
		a := mustCall(t, socketCaller(socketOf(f.dir, task)), "GET", "/", "")
		leaks(t, "GET /", string(a.body))
		var out struct {
			Services []map[string]any `json:"services"`
		}
		if err := json.Unmarshal(a.body, &out); err != nil {
			t.Fatal(err)
		}
		var entry map[string]any
		for _, e := range out.Services {
			if e["service"] == "inbox" {
				entry = e
			}
		}
		if entry == nil || entry["server"] != true || entry["protocol"] != "x.example/inbox/v1" || entry["description"] != "A server." {
			t.Errorf("GET / gives the entry %v", entry)
		}
	}
	// The server learns the path of the task that reads its description, as at
	// a call.
	readers := map[string]bool{"/" + inB: false, "/" + c.id + "/" + inC: false}
	for _, c := range s.calls() {
		if _, ok := readers[c.scope]; !ok || c.method != "GET" || c.path != "/inbox" {
			t.Errorf("the server was asked %s %s as %s", c.method, c.path, c.scope)
		}
		readers[c.scope] = true
	}
	for path, asked := range readers {
		if !asked {
			t.Errorf("the server was not asked as %s", path)
		}
	}
	// The description of a service of the host has no server member.
	a := mustCall(t, socketCaller(socketOf(f.dir, spawnIn(t, rootCaller(f.l), `{"realm":"a","image":"img"}`))), "GET", "/", "")
	if strings.Contains(string(a.body), `"server"`) && strings.Contains(string(a.body), serviceA+`","server"`) {
		t.Errorf("a service of the host is marked as a server: %s", a.body)
	}
}

// GET /NAME gives the entry of a served name with its protocol and
// "server": true. A server whose protocol is no reference gives an entry with
// an error.
func TestGETNameOfAServerGivesItsProtocolAndRefusesABadOne(t *testing.T) {
	f := newServeFixture(t)
	_, inB, _ := f.wired(t)
	var bad atomic.Bool
	f.bind(t, f.daemon, "inbox", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if bad.Load() {
			io.WriteString(w, strings.Replace(describes, `x.example/inbox/v1`, `not a protocol`, 1))
			return
		}
		io.WriteString(w, describes)
	}))
	c := socketCaller(socketOf(f.dir, inB))
	a := mustCall(t, c, "GET", "/inbox", "")
	var entry map[string]any
	if err := json.Unmarshal(a.body, &entry); err != nil {
		t.Fatal(err)
	}
	if entry["server"] != true || entry["protocol"] != "x.example/inbox/v1" || entry["error"] != nil {
		t.Errorf("GET /inbox gives %s", a.body)
	}
	bad.Store(true)
	a = mustCall(t, c, "GET", "/inbox", "")
	wantCodeOf(t, a, http.StatusServiceUnavailable, "unavailable")
	if !strings.Contains(string(a.body), "protocol") {
		t.Errorf("GET /inbox gives %s, want an error about the protocol", a.body)
	}
}

// A server that does not answer within describeTimeout, and one that names
// another service in its description, each give an error entry.
func TestGETRootRefusesAServerThatDoesNotDescribeItsName(t *testing.T) {
	f := newServeFixture(t)
	_, inB, _ := f.wired(t)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	var wrong atomic.Bool
	f.bind(t, f.daemon, "inbox", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if wrong.Load() {
			io.WriteString(w, strings.Replace(describes, `"service":"inbox"`, `"service":"other"`, 1))
			return
		}
		<-release
	}))
	f.l.describeTimeout = 200 * time.Millisecond
	inB = spawnIn(t, rootCaller(f.l), `{"realm":"a/b","image":"img"}`)
	c := socketCaller(socketOf(f.dir, inB))
	start := time.Now()
	a := mustCall(t, c, "GET", "/inbox", "")
	if time.Since(start) > 3*time.Second {
		t.Errorf("the description took %v", time.Since(start))
	}
	wantCodeOf(t, a, http.StatusServiceUnavailable, "unavailable")
	leaks(t, "the answer", string(a.body))
	wrong.Store(true)
	a = mustCall(t, c, "GET", "/inbox", "")
	wantCodeOf(t, a, http.StatusServiceUnavailable, "unavailable")
	if !strings.Contains(string(a.body), "names another service") {
		t.Errorf("the answer is %s, want a description that names another service", a.body)
	}
}

// A served name with no daemon socket gives an error entry in GET /, logged at
// Debug and not at Warn.
func TestAMissingDescriptionOfAServedNameIsLoggedAtDebug(t *testing.T) {
	f := newServeFixture(t)
	_, inB, _ := f.wired(t)
	mustCall(t, socketCaller(socketOf(f.dir, inB)), "GET", "/", "")
	for _, line := range logLines(t, f.log, "no description") {
		if line["level"] != "DEBUG" {
			t.Errorf("the log holds %v for a served name", line)
		}
	}
}

// The root's table resolves no token: a realm made below the root cannot take
// a token as its source, and no call of it reaches a server.
func TestTheRootRefusesATokenAsASource(t *testing.T) {
	f := newServeFixture(t)
	f.wired(t)
	f.bind(t, f.daemon, "inbox", answersOK)
	root := rootCaller(f.l)
	a := mustCall(t, root, "POST", realmSvc+"/New", `{"name":"x","images":{"img":"localhost/img"},"bind":{"inbox":"@`+f.b+`:inbox"}}`)
	wantCodeOf(t, a, http.StatusNotFound, "not_found")
	leaks(t, "the answer", string(a.body))
}

// A name that a realm kept (its own entry has the empty target) reaches the
// server of a new daemon that serves the name again.
func TestAKeptNameReachesTheNewDaemonThatServesItAgain(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	old := callOK(t, root, taskSvc+"/NewDaemon", `{"name":"srv2","realm":"a","image":"img","args":["run"],"serve":["inbox"]}`)["id"].(string)
	c := newNamed(t, root, `{"name":"a/c"}`)
	f.restart(t, map[string]map[string]any{c: {"services": map[string]string{"inbox": "inbox"}}})
	root = rootCaller(f.l)
	callOK(t, root, taskSvc+"/RemoveDaemon", `{"daemon":"srv2","realm":"a"}`)
	if rec := readRecordMap(t, f.l, f.a); fmt.Sprint(rec["own"]) != "map[inbox:]" {
		t.Fatalf("the realm a holds %v after the remove of %s, want the kept name", rec["own"], old)
	}
	again := callOK(t, root, taskSvc+"/NewDaemon", `{"name":"again","realm":"a","image":"img","args":["run"],"serve":["inbox"]}`)["id"].(string)
	s := f.bind(t, again, "inbox", answersOK)
	inA := spawnIn(t, root, `{"realm":"a","image":"img"}`)
	inC := spawnIn(t, root, `{"realm":"a/c","image":"img"}`)
	for _, task := range []string{inA, inC} {
		a := mustCall(t, socketCaller(socketOf(f.dir, task)), "POST", "/inbox/Call", `{}`)
		if a.status != http.StatusOK {
			t.Errorf("a call answers %d %s, want 200", a.status, a.body)
		}
	}
	if n := len(s.calls()); n != 2 {
		t.Errorf("the server got %d calls, want 2", n)
	}
}

// All the realms below one realm that holds a name share one count.
func TestTheRealmsBelowOneRealmShareItsThirtyTwoCalls(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	c := newNamed(t, root, `{"name":"a/b/c"}`)
	x := newNamed(t, root, `{"name":"a/b/c/x"}`)
	y := newNamed(t, root, `{"name":"a/b/c/y"}`)
	f.restart(t, map[string]map[string]any{
		f.daemon: {"serve": []string{"inbox"}},
		c:        {"services": map[string]string{"inbox": "inbox"}},
		x:        {"services": map[string]string{"inbox": "inbox"}},
		y:        {"services": map[string]string{"inbox": "inbox"}},
	})
	root = rootCaller(f.l)
	release := make(chan struct{})
	s := f.bind(t, f.daemon, "inbox", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		io.WriteString(w, `{}`)
	}))
	inX := socketCaller(socketOf(f.dir, spawnIn(t, root, `{"realm":"a/b/c/x","image":"img"}`)))
	inY := socketCaller(socketOf(f.dir, spawnIn(t, root, `{"realm":"a/b/c/y","image":"img"}`)))
	var wg sync.WaitGroup
	for i := range maxServeCallsFrom {
		who := inX
		if i%2 == 1 {
			who = inY
		}
		wg.Go(func() { mustCall(t, who, "POST", "/inbox/Call", `{}`) })
	}
	waitFor(t, func() bool { return len(s.calls()) >= maxServeCallsFrom })
	wantCodeOf(t, mustCall(t, inX, "POST", "/inbox/Call", `{}`), http.StatusServiceUnavailable, "unavailable")
	wantCodeOf(t, mustCall(t, inY, "POST", "/inbox/Call", `{}`), http.StatusServiceUnavailable, "unavailable")
	close(release)
	wg.Wait()
}

// The tasks of a/b/c/y hold each call into inbox that the realms below a/b/c
// share. A task of a/b/c/x, which is being removed, opens no other.
func TestCallerThatIsBeingRemovedSharesTheBoundOfCalls(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	c := newNamed(t, root, `{"name":"a/b/c"}`)
	hs := f.restartHooked(t, map[string]map[string]any{
		f.daemon: {"serve": []string{"inbox"}},
		c:        {"services": map[string]string{"inbox": "inbox"}},
	}, nil)
	root = rootCaller(f.l)
	x := newNamed(t, root, `{"name":"a/b/c/x","bind":["inbox"]}`)
	newNamed(t, root, `{"name":"a/b/c/y","bind":["inbox"]}`)
	release := make(chan struct{})
	arrived := make(chan struct{}, 2*maxServeCallsFrom)
	f.bind(t, f.daemon, "inbox", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			arrived <- struct{}{}
			<-release
		}
		io.WriteString(w, `{}`)
	}))
	inY := socketCaller(socketOf(f.dir, spawnIn(t, root, `{"realm":"a/b/c/y","image":"img"}`)))
	inX := socketCaller(socketOf(f.dir, spawnIn(t, root, `{"realm":"a/b/c/x","image":"img"}`)))
	var wg sync.WaitGroup
	defer wg.Wait()
	defer close(release)
	for range maxServeCallsFrom {
		wg.Go(func() { inY("POST", "/inbox/Call", `{}`) })
	}
	for range maxServeCallsFrom {
		<-arrived
	}
	wantCodeOf(t, mustCall(t, inY, "POST", "/inbox/Call", `{}`), http.StatusServiceUnavailable, "unavailable")
	wantCodeOf(t, mustCall(t, inX, "POST", "/inbox/Call", `{}`), http.StatusServiceUnavailable, "unavailable")
	var admitted bool
	var refused answer
	hs.at("realm removed", x, func() {
		got := make(chan answer, 1)
		wg.Go(func() {
			a, _ := inX("POST", "/inbox/Call", `{}`)
			got <- a
		})
		select {
		case <-arrived:
			admitted = true
		case refused = <-got:
		case <-time.After(10 * time.Second):
		}
	})
	callOK(t, root, realmSvc+"/Remove", `{"realm":"a/b/c/x"}`)
	if admitted {
		t.Errorf("a task of a/b/c/x opened a call into inbox above the bound of a/b/c while a/b/c/x was being removed")
	} else if refused.status != http.StatusServiceUnavailable {
		t.Errorf("the call from a/b/c/x answered %d %s", refused.status, refused.body)
	}
}

// Show gives the protocol that a server states for a served name, an inward
// name and a name lent from above, as GET / gives it.
func TestShowGivesTheProtocolOfAServedName(t *testing.T) {
	f := newServeFixture(t)
	f.wired(t)
	f.bind(t, f.daemon, "inbox", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, describes)
	}))
	root := rootCaller(f.l)
	for _, c := range []struct{ realm, name string }{{"a/b", "inbox"}, {"a/b/c", "inbox"}, {"a", "bot"}} {
		e := nameEntryOf(t, showOf(t, root, c.realm), c.name)
		if e["protocol"] != "x.example/inbox/v1" || e["to"] != nil {
			t.Errorf("Show of %s gives %v for %s, want the protocol of the server and no to", c.realm, e, c.name)
		}
	}
	a := mustCall(t, root, "POST", realmSvc+"/Show", `{"realm":"a/b/c"}`)
	leaks(t, "Show of a/b/c", string(a.body))
}

// The host reads the description of a served name, an inward name and a name
// lent from above by GET /@REALM:NAME, with the entry that GET / gives it. It
// calls no endpoint that way.
func TestTheHostReadsTheDescriptionOfAServedName(t *testing.T) {
	f := newServeFixture(t)
	_, inB, _ := f.wired(t)
	s := f.bind(t, f.daemon, "inbox", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, describes)
	}))
	root := rootCaller(f.l)
	for _, c := range []struct{ realm, name string }{{"a/b", "inbox"}, {"a/b/c", "inbox"}, {"a", "bot"}} {
		id := callOK(t, root, realmSvc+"/Show", `{"realm":"`+c.realm+`"}`)["id"].(string)
		a := mustCall(t, root, "GET", "/@"+id+":"+c.name, "")
		var entry map[string]any
		if err := json.Unmarshal(a.body, &entry); err != nil || a.status != http.StatusOK {
			t.Fatalf("GET of %s of %s answers %d %s", c.name, c.realm, a.status, a.body)
		}
		if entry["server"] != true || entry["protocol"] != "x.example/inbox/v1" || entry["service"] != c.name {
			t.Errorf("GET of %s of %s gives %s", c.name, c.realm, a.body)
		}
		leaks(t, "the description of "+c.name, string(a.body))
		before := len(s.calls())
		wantCodeOf(t, mustCall(t, root, "POST", "/@"+id+":"+c.name+"/Call", `{}`), http.StatusNotFound, "not_found")
		if len(s.calls()) != before {
			t.Errorf("a call of an endpoint of %s of %s reached the server", c.name, c.realm)
		}
	}
	for _, path := range []string{"/@nobody:inbox", "/@", "/@x", "/@a:b:c"} {
		wantCodeOf(t, mustCall(t, root, "GET", path, ""), http.StatusNotFound, "not_found")
	}
	for _, c := range s.calls() {
		if c.scope != "/" {
			t.Errorf("a read of the host reaches the server as %s, want /", c.scope)
		}
	}
	// A task reads no name by this path.
	id := callOK(t, root, realmSvc+"/Show", `{"realm":"a/b"}`)["id"].(string)
	wantCodeOf(t, mustCall(t, socketCaller(socketOf(f.dir, inB)), "GET", "/@"+id+":inbox", ""), http.StatusNotFound, "not_found")
}

// A read of the host counts under the bounds of calls into a served name, as
// any GET does: the host is one caller.
func TestAReadOfTheHostCountsUnderTheBounds(t *testing.T) {
	f := newServeFixture(t)
	f.wired(t)
	s := f.bind(t, f.daemon, "inbox", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, describes)
	}))
	root := rootCaller(f.l)
	id := callOK(t, root, realmSvc+"/Show", `{"realm":"a/b"}`)["id"].(string)
	var releases []func()
	for range maxServeCallsFrom {
		release, ok := f.l.takeServeCall(serveKey{id, "inbox"}, "")
		if !ok {
			t.Fatal("a call of the host is refused below the bound")
		}
		releases = append(releases, release)
	}
	accepts := s.accepts.Load()
	wantCodeOf(t, mustCall(t, root, "GET", "/@"+id+":inbox", ""), http.StatusServiceUnavailable, "unavailable")
	if s.accepts.Load() != accepts {
		t.Error("a read above the bound dialed")
	}
	releases[0]()
	if a := mustCall(t, root, "GET", "/@"+id+":inbox", ""); a.status != http.StatusOK {
		t.Errorf("a read after an end answers %d %s", a.status, a.body)
	}
}

// A server that is live and has bound no socket gives the host an answer with
// the name that the realm holds, and with no token, in the answer and in the
// log.
func TestAReadOfTheHostNamesNoTokenWhenNoSocketIsBound(t *testing.T) {
	f := newServeFixture(t)
	f.wired(t)
	f.daemonLive(t, f.daemon)
	root := rootCaller(f.l)
	for _, c := range []struct{ realm, name string }{{"a/b", "inbox"}, {"a", "bot"}} {
		id := callOK(t, root, realmSvc+"/Show", `{"realm":"`+c.realm+`"}`)["id"].(string)
		a := mustCall(t, root, "GET", "/@"+id+":"+c.name, "")
		wantCodeOf(t, a, http.StatusServiceUnavailable, "unavailable")
		if want := "the program that serves " + c.name + " does not answer"; !strings.Contains(string(a.body), want) {
			t.Errorf("GET of %s of %s gives %s, want %q", c.name, c.realm, a.body, want)
		}
		leaks(t, "the answer for "+c.name, string(a.body))
	}
	leaks(t, "the log", f.log.String())
}

// A task that holds sealab.realm reads the protocol of a served name in its
// own realm and in a realm below, and no token reaches it.
func TestAShowOfATaskGivesTheProtocolOfAServedName(t *testing.T) {
	f := newServeFixture(t)
	f.wired(t)
	f.bind(t, f.daemon, "inbox", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, describes)
	}))
	root := rootCaller(f.l)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"a","bind":["`+RealmService+`"]}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"a/b","bind":["`+RealmService+`"]}`)
	inA := spawnIn(t, root, `{"realm":"a","image":"img"}`)
	inB := spawnIn(t, root, `{"realm":"a/b","image":"img"}`)
	for _, c := range []struct{ task, show, name string }{{inA, `{}`, "bot"}, {inA, `{"realm":"b"}`, "inbox"}, {inB, `{}`, "inbox"}, {inB, `{"realm":"c"}`, "inbox"}} {
		a := mustCall(t, socketCaller(socketOf(f.dir, c.task)), "POST", realmSvc+"/Show", c.show)
		if a.status != http.StatusOK {
			t.Fatalf("Show %s answers %d %s", c.show, a.status, a.body)
		}
		var out map[string]any
		json.Unmarshal(a.body, &out)
		e := nameEntryOf(t, out, c.name)
		if e["protocol"] != "x.example/inbox/v1" {
			t.Errorf("a task's Show %s gives %v for %s, want the protocol of the server", c.show, e, c.name)
		}
		leaks(t, "Show "+c.show, string(a.body))
	}
}
