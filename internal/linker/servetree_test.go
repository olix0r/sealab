package linker

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// farLinker answers below the served name inbox as the Linker of another host
// does: a set at the name, a description and a set below it. Each path that it
// gives is its own, below /apple.
var farLinker = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodPost:
		io.WriteString(w, `{"ok":true}`)
	case r.URL.Path == "/inbox":
		io.WriteString(w, `{"entries":[{"service":"/apple/git","server":true,"protocol":"x.example/git/v1"},{"service":"/apple/tools","set":true}]}`)
	case r.URL.Path == "/inbox/git":
		io.WriteString(w, `{"service":"/apple/git","server":true,"protocol":"x.example/git/v1","description":"Git.","endpoints":[{"name":"Refs","description":"Gives the refs."}]}`)
	case r.URL.Path == "/inbox/tools":
		io.WriteString(w, `{"entries":[{"service":"/apple/tools/saw"}]}`)
	case r.URL.Path == "/inbox/git/Refs":
		writeError(w, http.StatusBadRequest, "invalid_argument", "this endpoint takes POST")
	default:
		writeError(w, http.StatusNotFound, "not_found", "not found")
	}
})

// farFixture has farLinker, or h, behind the name inbox. It returns the
// fixture, the stand-in, and the callers in a, which holds the name as bot, and
// in a/b, which holds it as inbox.
func farFixture(t *testing.T, h http.Handler) (f *serveFixture, s *serverStandIn, a, b caller) {
	t.Helper()
	f = newServeFixture(t)
	inA, inB, _ := f.wired(t)
	s = f.bind(t, f.daemon, "inbox", h)
	return f, s, socketCaller(socketOf(f.dir, inA)), socketCaller(socketOf(f.dir, inB))
}

func wantBody(t *testing.T, c caller, path, want string) {
	t.Helper()
	a := mustCall(t, c, "GET", path, "")
	if a.status != http.StatusOK || strings.TrimSpace(string(a.body)) != want {
		t.Errorf("GET %s answers %d %s\nwant 200 %s", path, a.status, a.body, want)
	}
}

// The set of a server is handed on with the paths of the caller, at the name
// and below it, and so is a description below it.
func TestAServerMayAnswerGETWithASet(t *testing.T) {
	_, s, a, b := farFixture(t, farLinker)
	wantBody(t, b, "/inbox", `{"entries":[{"service":"/inbox/git","protocol":"x.example/git/v1"},{"service":"/inbox/tools","set":true}]}`)
	wantBody(t, a, "/bot", `{"entries":[{"service":"/bot/git","protocol":"x.example/git/v1"},{"service":"/bot/tools","set":true}]}`)
	wantBody(t, a, "/bot/git", `{"service":"/bot/git","protocol":"x.example/git/v1","server":true,"description":"Git.","endpoints":[{"name":"Refs","description":"Gives the refs."}]}`)
	wantBody(t, a, "/bot/tools", `{"entries":[{"service":"/bot/tools/saw"}]}`)
	// An error of the server below its name stays its own.
	got := mustCall(t, a, "GET", "/bot/git/Refs", "")
	wantCodeOf(t, got, http.StatusBadRequest, "invalid_argument")
	wantCodeOf(t, mustCall(t, a, "GET", "/bot/nothing", ""), http.StatusNotFound, "not_found")
	// Each path that the answers give works.
	if got := mustCall(t, a, "POST", "/bot/git/Refs", "{}"); got.status != http.StatusOK {
		t.Errorf("POST /bot/git/Refs answers %d %s", got.status, got.body)
	}
	for _, c := range s.calls() {
		if c.path != "/inbox" && !strings.HasPrefix(c.path, "/inbox/") {
			t.Errorf("the server was asked %s", c.path)
		}
	}
}

// A bind that goes on below a server reads what is there with its own path, and
// never the path of the server's side.
func TestABindBelowAServedNameReadsWithItsOwnPath(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "o", "o/r", "o/r/y", "o/r/z")
	f.daemonIn(t, "o/r/y", "git", "git")
	f.daemonIn(t, "o/r/z", "saw", "saw")
	callOK(t, root, realmSvc+"/Bind", `{"realm":"o","bind":{"/b":"./r"}}`)
	newNamed(t, root, `{"name":"o/k","bind":{"/g":"/b/y/git","/s":"/b/z"}}`)
	// The daemon that serves r takes the place of the set.
	daemon := callOK(t, root, taskSvc+"/NewDaemon", `{"name":"r","realm":"o","image":"img","args":["run"],"serve":["r"]}`)["id"].(string)
	f.bind(t, daemon, "r", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/r/y/git":
			io.WriteString(w, `{"service":"/apple/y/git","server":true,"description":"Git.","endpoints":[]}`)
		case "/r/z":
			io.WriteString(w, `{"entries":[{"service":"/apple/z/saw"}]}`)
		default:
			writeError(w, http.StatusNotFound, "not_found", "not found")
		}
	}))
	c := f.taskIn(t, "o/k")
	wantBody(t, c, "/g", `{"service":"/g","server":true,"description":"Git.","endpoints":[]}`)
	wantBody(t, c, "/s", `{"entries":[{"service":"/s/saw"}]}`)
}

// The host reads a set of a server, and a description below it, by the path of
// the realm.
func TestTheHostReadsTheSetOfAServer(t *testing.T) {
	f, _, _, _ := farFixture(t, farLinker)
	root := rootCaller(f.l)
	wantBody(t, root, "/@"+f.a+":bot", `{"entries":[{"service":"/bot/git","protocol":"x.example/git/v1"},{"service":"/bot/tools","set":true}]}`)
	got := mustCall(t, root, "GET", "/@"+f.a+":bot/git", "")
	if got.status != http.StatusOK || !strings.Contains(string(got.body), `"service":"/bot/git"`) {
		t.Errorf("the host reads %d %s", got.status, got.body)
	}
}

// An answer of a server with both members, with neither, or with an entry that
// is none, is refused.
func TestAServersSetIsChecked(t *testing.T) {
	var body atomic.Value
	_, _, _, b := farFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, body.Load().(string))
	}))
	entries := func(n int) string {
		var out []string
		for i := range n {
			out = append(out, fmt.Sprintf(`{"service":"/apple/e%d"}`, i))
		}
		return `{"entries":[` + strings.Join(out, ",") + `]}`
	}
	body.Store(entries(256))
	got := mustCall(t, b, "GET", "/inbox", "")
	var out struct {
		Entries []map[string]any `json:"entries"`
	}
	if err := json.Unmarshal(got.body, &out); err != nil || got.status != http.StatusOK || len(out.Entries) != 256 {
		t.Errorf("256 entries: %d %v, %d entries", got.status, err, len(out.Entries))
	}
	for name, text := range map[string]string{
		"both members":              `{"service":"inbox","description":"x","endpoints":[],"entries":[]}`,
		"neither member":            `{"service":"inbox","description":"x"}`,
		"a null list":               `{"entries":null}`,
		"another member":            `{"entries":[],"about":"x"}`,
		"a member twice":            `{"entries":[],"entries":[]}`,
		"a member in another case":  `{"Entries":[]}`,
		"257 entries":               entries(257),
		"an entry with no name":     `{"entries":[{"set":true}]}`,
		"an empty label":            `{"entries":[{"service":"/apple/"}]}`,
		"a label that is no part":   `{"entries":[{"service":"/apple/a b"}]}`,
		"a label of control":        `{"entries":[{"service":"/apple/a\u001bb"}]}`,
		"a path that is deeper":     `{"entries":[{"service":"/apple/tools/saw"}]}`,
		"one name twice":            `{"entries":[{"service":"/apple/a"},{"service":"a"}]}`,
		"a member that is none":     `{"entries":[{"service":"a","description":"x"}]}`,
		"a protocol that is none":   `{"entries":[{"service":"a","protocol":"x y"}]}`,
		"a set that is no boolean":  `{"entries":[{"service":"a","set":"yes"}]}`,
		"an entry that is no thing": `{"entries":[null]}`,
		"no object":                 `[]`,
		"too large":                 `{"entries":[{"service":"a","error":{"code":"unavailable","message":"` + strings.Repeat("x", maxDescription) + `"}}]}`,
	} {
		body.Store(text)
		got := mustCall(t, b, "GET", "/inbox", "")
		if got.status != http.StatusServiceUnavailable {
			t.Errorf("%s: GET /inbox answers %d %.200s", name, got.status, got.body)
		}
	}
}

// A label alone is a name, each part of a path is a name, and no text of an
// entry holds a control character.
func TestAnEntryOfAServersSetIsHandedOnClean(t *testing.T) {
	_, _, _, b := farFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"entries":[{"service":"saw","set":false},{"service":"/apple/my-app"},{"service":"/apple/v1"},`+
			`{"service":"/apple/a-b-c"},{"service":"/apple/`+longPart+`"},`+
			`{"service":"/apple/down","error":{"code":"un\u001bavailable","message":"a\u001b[2J\u0085b\u202ec\nd"}}]}`)
	}))
	wantBody(t, b, "/inbox", `{"entries":[{"service":"/inbox/saw"},{"service":"/inbox/my-app"},{"service":"/inbox/v1"},`+
		`{"service":"/inbox/a-b-c"},{"service":"/inbox/`+longPart+`"},`+
		`{"service":"/inbox/down","error":{"code":"un?available","message":"a?[2J?b?c?d"}}]}`)
}

// A set below a server's name hands on its entries with their names too.
func TestAnEntryBelowASetOfAServerKeepsItsName(t *testing.T) {
	_, _, _, b := farFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"entries":[{"service":"/apple/tools/my-git"}]}`)
	}))
	wantBody(t, b, "/inbox/tools", `{"entries":[{"service":"/inbox/tools/my-git"}]}`)
}

// GET / gives a served name that answers a set one entry, and asks the server
// once, for the name alone.
func TestGETRootNamesASetOfAServerAndDoesNotWalkIt(t *testing.T) {
	_, s, _, b := farFixture(t, farLinker)
	got := mustCall(t, b, "GET", "/", "")
	var out struct {
		Services []json.RawMessage `json:"services"`
	}
	if err := json.Unmarshal(got.body, &out); err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, e := range out.Services {
		if strings.Contains(string(e), "/inbox") {
			found = append(found, string(e))
		}
	}
	if want := `{"service":"/inbox","server":true,"set":true}`; len(found) != 1 || found[0] != want {
		t.Errorf("GET / gives %q, want %s", found, want)
	}
	if calls := s.calls(); len(calls) != 1 || calls[0].path != "/inbox" {
		t.Errorf("the server was asked %v", calls)
	}
}

// A set of the Linker's own says that a server below it answers with a set.
func TestASetNamesTheSetOfAServerBelowIt(t *testing.T) {
	f, _, _, _ := farFixture(t, farLinker)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"a/b/d","bind":{"/p/q":"/inbox"}}`)
	wantBody(t, f.taskIn(t, "a/b/d"), "/p", `{"entries":[{"service":"/p/q","set":true}]}`)
}

// A "#" in a path below a server reaches it as a byte of the path, and not as
// the start of a fragment.
func TestGETBelowAServedNameKeepsEachByteOfThePath(t *testing.T) {
	f, s, _, _ := farFixture(t, farLinker)
	socket := socketOf(f.dir, spawnIn(t, rootCaller(f.l), `{"realm":"a/b","image":"img"}`))
	exchange(t, socket, "GET /inbox/git/a#b HTTP/1.1\r\nHost: sealab\r\nConnection: close\r\n\r\n", 1)
	calls := s.calls()
	if len(calls) != 1 || calls[0].path != "/inbox/git/a#b" {
		t.Errorf("the server was asked %v", calls)
	}
}

// A server that never answers costs GET /, GET of the name and GET below it the
// bound of a description. No call into it stays open after the bound, and one
// realm holds at most its places of them at once.
func TestASlowSetOfAServerIsBounded(t *testing.T) {
	var open atomic.Int32
	f, _, _, _ := farFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		open.Add(1)
		defer open.Add(-1)
		<-r.Context().Done()
	}))
	f.l.describeTimeout = time.Second
	b := socketCaller(socketOf(f.dir, spawnIn(t, rootCaller(f.l), `{"realm":"a/b","image":"img"}`)))
	for path, status := range map[string]int{"/": http.StatusOK, "/inbox": http.StatusServiceUnavailable, "/inbox/git": http.StatusServiceUnavailable} {
		start := time.Now()
		got := mustCall(t, b, "GET", path, "")
		if took := time.Since(start); got.status != status || took > 3*time.Second {
			t.Errorf("GET %s answers %d after %v: %s", path, got.status, took, got.body)
		}
		waitFor(t, func() bool { return open.Load() == 0 })
	}
	var calls sync.WaitGroup
	for range 3 * maxDescribing {
		calls.Go(func() { mustCall(t, b, "GET", "/inbox/git", "") })
	}
	time.Sleep(500 * time.Millisecond)
	if n := open.Load(); n != maxDescribing {
		t.Errorf("%d calls are open into the server, want the %d places of one realm", n, maxDescribing)
	}
	calls.Wait()
	waitFor(t, func() bool { return open.Load() == 0 })
}

// An error of a server below its name keeps its end-to-end headers, for a task
// and for the host.
func TestAnErrorBelowAServedNameKeepsItsHeaders(t *testing.T) {
	f, _, _, b := farFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/inbox" {
			io.WriteString(w, `{"entries":[{"service":"e"}]}`)
			return
		}
		w.Header().Set("Retry-After", "7")
		w.Header().Set("X-Q", "of the server")
		writeError(w, http.StatusTooManyRequests, "exhausted", "later")
	}))
	for name, ask := range map[string]struct {
		c    caller
		path string
	}{
		"a task":   {b, "/inbox/e"},
		"the host": {rootCaller(f.l), "/@" + f.a + ":bot/e"},
	} {
		got := mustCall(t, ask.c, "GET", ask.path, "")
		wantCodeOf(t, got, http.StatusTooManyRequests, "exhausted")
		if h := got.header; h.Get("Retry-After") != "7" || h.Get("X-Q") != "of the server" {
			t.Errorf("%s: GET %s has the headers %v", name, ask.path, h)
		}
	}
}

// GET below a served name is the Linker's own request: the query and the
// headers of the caller's request do not reach the server.
func TestGETBelowAServedNameIsARequestOfTheLinker(t *testing.T) {
	var query atomic.Value
	f, s, _, _ := farFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query.Store(r.URL.RawQuery)
		farLinker(w, r)
	}))
	socket := socketOf(f.dir, spawnIn(t, rootCaller(f.l), `{"realm":"a/b","image":"img"}`))
	exchange(t, socket, "GET /inbox/git?q=1 HTTP/1.1\r\nHost: sealab\r\nX-Caller: c\r\nConnection: close\r\n\r\n", 1)
	calls := s.calls()
	if len(calls) != 1 || calls[0].header.Get("X-Caller") != "" || query.Load() != "" {
		t.Errorf("the server was asked %v with the query %q", calls, query.Load())
	}
}

// writeError answers as a server of a test does, with any status and code.
func writeError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	fmt.Fprintf(w, `{"code":%q,"message":%q}`+"\n", code, message)
}
