package linker

// The tests of the rest of a path, the parts below the endpoint: a part of it
// need not have the form of a name. See docs/realm-contract.md, "Names".

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const commitID = "0123456789abcdef0123456789abcdef01234567"

// postRaw posts to the socket with target in the request line as it is, which
// no client of Go does: it escapes some bytes. It returns the answer's body, or
// its code.
func postRaw(t *testing.T, socket, target string) string {
	t.Helper()
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	io.WriteString(conn, "POST "+target+" HTTP/1.1\r\nHost: sealab\r\nContent-Length: 2\r\nConnection: close\r\n\r\n{}")
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("POST %q: %v", target, err)
	}
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == http.StatusOK {
		return string(body)
	}
	var e struct{ Code string }
	json.Unmarshal(body, &e)
	return e.Code
}

// restFixture has the daemon git in the realm svc, which answers with the
// request line's target as it got it, the realm d, which holds it under a longer
// left side and in a set, and the realm d/e, which holds what d holds.
// It returns the socket of a task of d/e.
func restFixture(t *testing.T) (*serveFixture, string) {
	t.Helper()
	f := newServeFixture(t)
	f.realms(t, "svc")
	d := callOK(t, rootCaller(f.l), taskSvc+"/NewDaemon", `{"name":"g","realm":"svc","image":"img","args":["run"],"serve":["git"]}`)["id"].(string)
	f.daemonLive(t, d)
	f.bind(t, d, "git", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, r.RequestURI)
	}))
	newNamed(t, rootCaller(f.l), `{"name":"d","bind":{"/a/b":"./svc/git","/set":"./svc","test.A":"test.A"}}`)
	newNamed(t, rootCaller(f.l), `{"name":"d/e","bind":{"/a/b":"/a/b","/set":"/set","test.A":"test.A"}}`)
	return f, socketOf(f.dir, spawnIn(t, rootCaller(f.l), `{"realm":"d/e","image":"img"}`))
}

// A part of the rest is any part that is not empty, "." or "..", with no "%",
// space or control character. The server gets its bytes as the caller sent
// them, and Explain gives the same server.
func TestARestNeedNotHaveTheFormOfAName(t *testing.T) {
	f, socket := restFixture(t)
	root := rootCaller(f.l)
	rests := []string{
		"100", commitID, "1/2/x", "a/1", "~", "_x", "-x", ".x", "...",
		// A "!" and a ":" end parts of the Linker's own words for a
		// path.
		"x!1", "1!9,9!x", "a:b@c",
		"é|{}\\^`\"<>", "\u00a0\u00c5\u00e0", "\xff", "a;b=c&d+e$f,g*h(i)'j'[k]#l",
	}
	for _, rest := range rests {
		for asked, at := range map[string]string{"/a/b/Call": "/git/Call", "/set/git/Call": "/git/Call"} {
			path := asked + "/" + rest
			if got, want := postRaw(t, socket, path), at+"/"+rest; got != want {
				t.Errorf("POST %q: the server got %q, want %q", path, got, want)
			}
		}
		if got, want := postRaw(t, socket, "/test.A/Call/"+rest+"?q=1"), "test.A"; !strings.Contains(got, want) {
			t.Errorf("POST /test.A/Call/%q answers %q", rest, got)
		}
		// JSON carries no byte that is not UTF-8.
		if rest == "\xff" {
			continue
		}
		for path, want := range map[string]string{
			"/a/b/Call/" + rest:     `"end":"server","name":"git","realm":"svc","daemon":"g","rest":`,
			"/set/git/Call/" + rest: `"end":"server","name":"git","realm":"svc","daemon":"g","rest":`,
			"/test.A/Call/" + rest:  `"end":"server","name":"test.A","rest":`,
		} {
			body, _ := json.Marshal(explainInput{Path: path, Realm: "d/e"})
			got, _ := explain(t, root, string(body))
			var w map[string]any
			quoted, _ := json.Marshal("Call/" + rest)
			if err := json.Unmarshal([]byte("{"+want+string(quoted)+"}"), &w); err != nil {
				t.Fatal(err)
			}
			var g map[string]any
			json.Unmarshal([]byte(got), &g)
			delete(g, "steps")
			if jsonOf(g) != jsonOf(w) {
				t.Errorf("Explain %q answers %s, want %s", path, got, jsonOf(w))
			}
		}
	}
}

// The forms that no part of a path takes, and the parts that are no rest and
// have no form of a name, are refused, by the call and by Explain.
func TestARestThatIsRefused(t *testing.T) {
	f, socket := restFixture(t)
	root := rootCaller(f.l)
	refused := []string{}
	for _, at := range []string{"/a/b/Call", "/set/git/Call", "/test.A/Call"} {
		for _, below := range []string{"/", "//1", "/1/", "/.", "/..", "/1/../x", "/1/./x", "/a%41", "/%31", "/1%2f..", "/\u0085", "/1/\u009f"} {
			refused = append(refused, at+below)
		}
	}
	// The name and the endpoint.
	refused = append(refused,
		"/1a/b/Call", "/a/1b/Call", "/a/b/1Call", "/a/b/100", "/a/b/100/x", "/a/b/Ca|l/x", "/a/b/bad-endpoint/100",
		"/set/1git/Call", "/set/git/1Call", "/set/100", "/set/100/Call", "/set/git/é",
		"/test.A/100", "/1test.A/Call", "/none/100", "/none/Call/100")
	for _, path := range []string{"./svc/git/100", "./svc/git/Call/100"} {
		body, _ := json.Marshal(explainInput{Path: path})
		wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Explain", string(body)), http.StatusBadRequest, "invalid_argument")
	}
	for _, path := range refused {
		// A raw control character is one of C1: the server of Go refuses
		// those of C0 before the Linker reads the path.
		if got := postRaw(t, socket, path); got != "not_found" {
			t.Errorf("POST %q answers %q, want not_found", path, got)
		}
		body, _ := json.Marshal(explainInput{Path: path, Realm: "d/e"})
		a := mustCall(t, root, "POST", realmSvc+"/Explain", string(body))
		var out explainOutput
		json.Unmarshal(a.body, &out)
		// The call answers not_found. Explain answers that, or refuses
		// what is no path.
		if a.status == http.StatusOK && out.End != endNotFound || a.status != http.StatusOK && !strings.Contains(string(a.body), `"invalid_argument"`) {
			t.Errorf("Explain %q answers %d %s", path, a.status, a.body)
		}
	}
}

// A space reaches the Linker over HTTP/2 alone, and no request line holds it.
func TestARestHoldsNoSpace(t *testing.T) {
	realm, s := readOnlyRealm(t, nil)
	path := "/" + readService + "/List/x HTTP/1.1"
	r, _ := http.NewRequest("POST", "http://sealab/", strings.NewReader("{}"))
	r.URL = &url.URL{Path: path, RawPath: path}
	w := do2(realm, r)
	if w.Code != http.StatusNotFound || len(s.requests()) != 0 {
		t.Errorf("status %d, and the service received %+v", w.Code, s.requests())
	}
}

// A path with a rest that leads to no server answers as a path with a rest of
// letters does.
func TestARestOfAPathWithNoServer(t *testing.T) {
	f, socket := restFixture(t)
	root := rootCaller(f.l)
	callOK(t, root, taskSvc+"/StopDaemon", `{"realm":"svc","daemon":"g"}`)
	for path, want := range map[string]string{
		"/a/b/Call/x": "unavailable", "/a/b/Call/100": "unavailable", "/set/git/Call/100": "unavailable",
		"/a/b/100": "not_found", "/a/b/1Call/x": "not_found",
	} {
		if got := postRaw(t, socket, path); got != want {
			t.Errorf("POST %s answers %q, want %q", path, got, want)
		}
		body, _ := json.Marshal(explainInput{Path: path, Realm: "d/e"})
		if want != "unavailable" {
			wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Explain", string(body)), http.StatusBadRequest, "invalid_argument")
			continue
		}
		// The reason is the one of a rest of letters.
		got, why := explain(t, root, string(body))
		letters, _ := json.Marshal(explainInput{Path: strings.TrimSuffix(path, "/100") + "/x", Realm: "d/e"})
		if _, of := explain(t, root, string(letters)); !strings.Contains(got, `"end":"unavailable"`) || why == "" || of == "" {
			t.Errorf("Explain %s answers %s %q", path, got, why)
		}
	}
}

// A service of the host gets the bytes of a rest too.
func TestAServiceOfTheHostGetsTheBytesOfARest(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "s")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	s := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, r.RequestURI)
	})}
	go s.Serve(ln)
	defer s.Close()
	realm, err := NewRealm("demo", demoPath, Services{readService: Upstream(socket)}, []string{readService}, nil)
	if err != nil {
		t.Fatal(err)
	}
	path := "/" + readService + "/List/1/é|{x}"
	r := httptest.NewRequest("POST", "/", strings.NewReader("{}"))
	r.URL = &url.URL{Path: path, RawPath: path}
	if got := do2(realm, r).Body.String(); got != path {
		t.Errorf("the service got %q, want %q", got, path)
	}
}

// do2 serves r to h.
func do2(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}
