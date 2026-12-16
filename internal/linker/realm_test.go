package linker

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
)

const (
	readService  = "sealab.runner.Read"
	writeService = "sealab.runner.Write"
)

// seen is one request as a stand-in service received it.
type seen struct {
	Method, Host, Path, Query, Body string
	Header                          http.Header
}

// serveUnix serves h on a new unix socket and returns its path.
func serveUnix(t *testing.T, h http.Handler) string {
	t.Helper()
	socket := filepath.Join(shortDir(t), "s.sock")
	serveAt(t, socket, h)
	return socket
}

// serveAt serves h on a new unix socket at the given path.
func serveAt(t *testing.T, socket string, h http.Handler) {
	t.Helper()
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
}

// standIn serves on a unix socket and records what it receives. Both Runner
// services share its socket, as they do in the real Runner.
type standIn struct {
	socket string
	mu     sync.Mutex
	got    []seen
}

func newStandIn(t *testing.T) *standIn {
	t.Helper()
	s := &standIn{}
	s.socket = serveUnix(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.got = append(s.got, seen{r.Method, r.Host, r.URL.EscapedPath(), r.URL.RawQuery, string(body), r.Header.Clone()})
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-From-Service", "yes")
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, `{"runs":[]}`)
	}))
	return s
}

func (s *standIn) requests() []seen {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]seen(nil), s.got...)
}

// readOnlyRealm is the demo's realm: the table knows both Runner services, and
// the realm holds only the read service.
func readOnlyRealm(t *testing.T, log *slog.Logger) (*Realm, *standIn) {
	t.Helper()
	s := newStandIn(t)
	table := Services{
		readService:  Upstream(s.socket),
		writeService: Upstream(s.socket),
	}
	realm, err := NewRealm("demo", demoPath, table, []string{readService}, log)
	if err != nil {
		t.Fatal(err)
	}
	return realm, s
}

func do(h http.Handler, method, target, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://sealab"+target, strings.NewReader(body))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestRootListsOnlyTheServicesTheRealmHolds(t *testing.T) {
	realm, s := readOnlyRealm(t, nil)
	r := readRoot(t, mustCall(t, rootCallerOf(realm), "GET", "/", ""))
	if got := r.names(); !slices.Equal(got, []string{readService}) {
		t.Fatalf("services %v, want only %s", got, readService)
	}
	// The stand-in answers its description with 201, which is not a
	// description.
	r.wantUnavailable(t, readService)
	for _, g := range s.requests() {
		if g.Path != "/"+readService {
			t.Fatalf("the service received %+v for the root", g)
		}
	}
}

func TestRootListsServicesInSortedOrder(t *testing.T) {
	table := Services{"b.B": http.NotFoundHandler(), "a.A": http.NotFoundHandler(), "c.C": http.NotFoundHandler()}
	realm, err := NewRealm("r", demoPath, table, []string{"c.C", "a.A", "b.B"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := readRoot(t, mustCall(t, rootCallerOf(realm), "GET", "/", ""))
	if got := r.names(); !slices.Equal(got, []string{"a.A", "b.B", "c.C"}) {
		t.Fatalf("services %v, want them sorted", got)
	}
}

func TestAHeldServiceReceivesTheRequestUnchanged(t *testing.T) {
	realm, s := readOnlyRealm(t, nil)
	r := httptest.NewRequest("POST", "http://sealab/"+readService+"/List?limit=3", strings.NewReader(`{"state":"running"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Client", "kept")
	w := httptest.NewRecorder()
	realm.ServeHTTP(w, r)

	if w.Code != http.StatusCreated || w.Body.String() != `{"runs":[]}` || w.Header().Get("X-From-Service") != "yes" {
		t.Fatalf("response %d %q %v, want the service's own answer", w.Code, w.Body.String(), w.Header())
	}
	got := s.requests()
	if len(got) != 1 {
		t.Fatalf("the service received %d requests, want 1", len(got))
	}
	g := got[0]
	if g.Method != "POST" || g.Path != "/"+readService+"/List" || g.Query != "limit=3" || g.Body != `{"state":"running"}` {
		t.Fatalf("the service received %+v", g)
	}
	if g.Header.Get("X-Client") != "kept" {
		t.Fatalf("the client's header did not arrive: %v", g.Header)
	}
	for name := range g.Header {
		if strings.HasPrefix(name, "X-Forwarded") || name == "Forwarded" {
			t.Fatalf("the Linker added %s; a service must not learn its caller", name)
		}
	}
}

// GET /<service> gives the entry that GET / gives: the service's
// description, checked. The stand-in answers 201, which is not a description.
func TestAServiceDescriptionIsCheckedAsGETRootChecksIt(t *testing.T) {
	realm, s := readOnlyRealm(t, nil)
	w := do(realm, "GET", "/"+readService, "")
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "status 201") {
		t.Fatalf("answer %d %s, want unavailable with the reason of GET /", w.Code, w.Body.String())
	}
	if got := s.requests(); len(got) != 1 || got[0].Method != "GET" || got[0].Path != "/"+readService {
		t.Fatalf("the service received %+v", got)
	}
	table := Services{serviceA: answering(serviceA)}
	ok, err := NewRealm("demo", demoPath, table, []string{serviceA}, nil)
	if err != nil {
		t.Fatal(err)
	}
	one := do(ok, "GET", "/"+serviceA, "")
	entry := readRoot(t, mustCall(t, rootCallerOf(ok), "GET", "/", "")).entry(t, serviceA)
	var a, b any
	json.Unmarshal(one.Body.Bytes(), &a)
	json.Unmarshal(must(json.Marshal(entry)), &b)
	if one.Code != http.StatusOK || one.Header().Get("Content-Type") != "application/json" || !reflect.DeepEqual(a, b) {
		t.Fatalf("GET /%s answered %d %s, want the entry of GET /, %s", serviceA, one.Code, one.Body.String(), must(json.Marshal(entry)))
	}
}

func TestAServiceNotHeldAnswersExactlyAsOneThatDoesNotExist(t *testing.T) {
	realm, s := readOnlyRealm(t, nil)
	for _, c := range []struct{ method, held, missing string }{
		{"POST", "/" + writeService + "/Start", "/no.such.Service/Start"},
		{"GET", "/" + writeService, "/no.such.Service"},
	} {
		a := do(realm, c.method, c.held, `{}`)
		b := do(realm, c.method, c.missing, `{}`)
		if a.Code != http.StatusNotFound {
			t.Fatalf("%s %s: status %d, want 404", c.method, c.held, a.Code)
		}
		if a.Code != b.Code || !bytes.Equal(a.Body.Bytes(), b.Body.Bytes()) {
			t.Fatalf("%s: answers differ: %d %q and %d %q", c.method, a.Code, a.Body.String(), b.Code, b.Body.String())
		}
		if len(a.Header()) != len(b.Header()) {
			t.Fatalf("%s: headers differ: %v and %v", c.method, a.Header(), b.Header())
		}
		for k, v := range a.Header() {
			if strings.Join(v, ",") != strings.Join(b.Header()[k], ",") {
				t.Fatalf("%s: header %s differs", c.method, k)
			}
		}
		var e struct{ Code, Message string }
		if err := json.Unmarshal(a.Body.Bytes(), &e); err != nil || e.Code != "not_found" || e.Message == "" {
			t.Fatalf("body %q is not a not_found error", a.Body.String())
		}
		if ct := a.Header().Get("Content-Type"); ct != "application/json" {
			t.Fatalf("content type %q", ct)
		}
	}
	if n := len(s.requests()); n != 0 {
		t.Fatalf("the service received %d requests for a service the realm does not hold", n)
	}
}

func TestAPathOfAnotherFormNeverReachesAService(t *testing.T) {
	realm, s := readOnlyRealm(t, nil)
	for _, path := range []string{
		"/" + readService + "/../" + writeService + "/Start",
		"/" + readService + "/%2e%2e/" + writeService + "/Start",
		"/" + readService + "/..%2f" + writeService + "%2fStart",
		"/" + readService + "/./List",
		"/" + readService + "//List",
		"//" + readService + "/List",
		"/" + readService + "/",
		"/" + readService + "/List/",
		"/" + readService + "/List/extra",
		"/" + readService + "/Li%73t",
		"/" + readService + "/List;x",
		"/" + readService + "/1List",
		"/sealab..runner.Read/List",
		"/.sealab.runner.Read/List",
		"/" + readService + "./List",
	} {
		w := do(realm, "POST", path, `{}`)
		if w.Code != http.StatusNotFound {
			t.Errorf("%s: status %d, want 404", path, w.Code)
		}
	}
	if got := s.requests(); len(got) != 0 {
		t.Fatalf("the service received %+v", got)
	}
}

// rulePaths has a path for each rule of "What the Linker does" that a path
// decides: the root, a path of another form, a service that the realm does not
// hold, a service that does not exist, and a held service with and without an
// endpoint.
var rulePaths = []string{
	"/",
	"/" + readService + "/../" + writeService + "/Start",
	"/" + writeService + "/Start",
	"/no.such.Service/Start",
	"/" + readService,
	"/" + readService + "/List",
}

func TestAnUpgradeIsRefusedOnEveryPath(t *testing.T) {
	realm, s := readOnlyRealm(t, nil)
	for _, path := range rulePaths {
		for _, method := range []string{"GET", "POST", "OPTIONS"} {
			for _, h := range []http.Header{
				{"Connection": {"Upgrade"}, "Upgrade": {"websocket"}},
				{"Upgrade": {"h2c"}},
				{"Upgrade": {""}},
				{"Connection": {"keep-alive, upgrade"}},
			} {
				r := httptest.NewRequest(method, "http://sealab"+path, strings.NewReader(`{}`))
				maps.Copy(r.Header, h)
				w := httptest.NewRecorder()
				realm.ServeHTTP(w, r)
				if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"invalid_argument"`) {
					t.Errorf("%s %s %v: answer %d %q, want 400 invalid_argument", method, path, h, w.Code, w.Body.String())
				}
			}
		}
	}
	if n := len(s.requests()); n != 0 {
		t.Fatalf("the service received %d requests", n)
	}
}

func TestAMethodOtherThanGETAndPOSTIsRefusedOnEveryPath(t *testing.T) {
	realm, s := readOnlyRealm(t, nil)
	for _, method := range []string{"OPTIONS", "HEAD", "PUT", "DELETE", "PATCH", "CONNECT", "TRACE", "PRI", "get", "Post", "LIST"} {
		var first *httptest.ResponseRecorder
		for _, path := range rulePaths {
			w := do(realm, method, path, `{}`)
			if w.Code != http.StatusBadRequest {
				t.Errorf("%s %s: status %d, want 400", method, path, w.Code)
				continue
			}
			if method != "HEAD" && !strings.Contains(w.Body.String(), `"invalid_argument"`) {
				t.Errorf("%s %s: body %q, want invalid_argument", method, path, w.Body.String())
			}
			// The answer does not depend on which services exist.
			if first == nil {
				first = w
			} else if !bytes.Equal(first.Body.Bytes(), w.Body.Bytes()) || !reflect.DeepEqual(first.Header(), w.Header()) {
				t.Errorf("%s %s: the answer differs from the answer for %s", method, path, rulePaths[0])
			}
		}
	}
	if got := s.requests(); len(got) != 0 {
		t.Fatalf("the service received %+v", got)
	}
}

func TestPOSTToTheRootIsNotFound(t *testing.T) {
	realm, _ := readOnlyRealm(t, nil)
	if w := do(realm, "POST", "/", `{}`); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), `"not_found"`) {
		t.Fatalf("answer %d %q, want 404 not_found", w.Code, w.Body.String())
	}
}

func TestTheServiceSeesAFixedHost(t *testing.T) {
	realm, s := readOnlyRealm(t, nil)
	for _, host := range []string{"client.invalid", "sealab.runner.Write", "localhost:80"} {
		r := httptest.NewRequest("POST", "http://"+host+"/"+readService+"/List", strings.NewReader(`{}`))
		w := httptest.NewRecorder()
		realm.ServeHTTP(w, r)
		if w.Code != http.StatusCreated {
			t.Fatalf("Host %s: status %d", host, w.Code)
		}
	}
	for _, g := range s.requests() {
		if g.Host != "sealab" {
			t.Errorf("the service saw the Host %q, want sealab", g.Host)
		}
	}
}

func TestAServiceThatCannotBeReachedIsUnavailable(t *testing.T) {
	table := Services{readService: Upstream(filepath.Join(shortDir(t), "absent.sock"))}
	realm, err := NewRealm("demo", demoPath, table, []string{readService}, nil)
	if err != nil {
		t.Fatal(err)
	}
	w := do(realm, "POST", "/"+readService+"/List", `{}`)
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"unavailable"`) {
		t.Fatalf("answer %d %q, want 503 unavailable", w.Code, w.Body.String())
	}
}

// A realm keeps a name whose service is gone, as after the operator removed
// it: the name answers unavailable, and not not_found.
func TestAHeldNameThatTheTableLacksIsUnavailable(t *testing.T) {
	realm, err := NewRealm("demo", demoPath, Services{}, []string{readService}, nil)
	if err != nil {
		t.Fatal(err)
	}
	w := do(realm, "POST", "/"+readService+"/List", `{}`)
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"unavailable"`) {
		t.Fatalf("answer %d %q, want 503 unavailable", w.Code, w.Body.String())
	}
	if w := do(realm, "POST", "/other.Service/List", `{}`); w.Code != http.StatusNotFound {
		t.Fatalf("a name that the realm does not hold answered %d", w.Code)
	}
}

func TestEachRequestWritesOneLogLine(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	realm, _ := readOnlyRealm(t, log)
	do(realm, "POST", "/"+readService+"/List", `{}`)
	do(realm, "POST", "/"+writeService+"/Start", `{}`)

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("%d log lines, want 2: %s", len(lines), buf.String())
	}
	type line struct {
		Realm, Service, Endpoint string
		Status                   int
	}
	want := []line{
		{"demo", readService, "List", http.StatusCreated},
		{"demo", writeService, "Start", http.StatusNotFound},
	}
	for i, raw := range lines {
		var got line
		if err := json.Unmarshal([]byte(raw), &got); err != nil {
			t.Fatal(err)
		}
		if got != want[i] {
			t.Errorf("line %d: %+v, want %+v", i, got, want[i])
		}
	}
}

// TestOverARealSocket checks the whole path as a client in a container sees it.
func TestOverARealSocket(t *testing.T) {
	realm, _ := readOnlyRealm(t, nil)
	socket := filepath.Join(shortDir(t), "sealab.sock")
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: realm}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })

	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}}
	for path, want := range map[string]int{
		"/" + readService + "/List":   http.StatusCreated,
		"/" + writeService + "/Start": http.StatusNotFound,
	} {
		resp, err := client.Post("http://sealab"+path, "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s: status %d, want %d", path, resp.StatusCode, want)
		}
	}
}

// demoPath is the realm path of the realms that these tests make with
// NewRealm.
var demoPath = mustPath("/demo1234")
