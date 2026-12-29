package linker

import (
	"encoding/json"
	"io"
	"log/slog"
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

// standIn is the server of a name of the host, and records what it receives.
type standIn struct {
	mu  sync.Mutex
	got []seen
}

func newStandIn(t *testing.T) *standIn {
	t.Helper()
	return &standIn{}
}

func (s *standIn) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	s.got = append(s.got, seen{r.Method, r.Host, r.URL.EscapedPath(), r.URL.RawQuery, string(body), r.Header.Clone()})
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-From-Service", "yes")
	w.WriteHeader(http.StatusCreated)
	io.WriteString(w, `{"runs":[]}`)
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
	table := map[string]http.Handler{
		serviceA:     s,
		writeService: s,
	}
	realm, err := tableRealm("demo", demoPath, table, []string{serviceA}, log)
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
	if got := r.names(); !slices.Equal(got, []string{serviceA}) {
		t.Fatalf("services %v, want only %s", got, serviceA)
	}
	// The stand-in answers its description with 201, which is not a
	// description.
	r.wantUnavailable(t, serviceA)
	for _, g := range s.requests() {
		if g.Path != "/"+serviceA {
			t.Fatalf("the service received %+v for the root", g)
		}
	}
}

func TestRootListsServicesInSortedOrder(t *testing.T) {
	table := map[string]http.Handler{"b.B": http.NotFoundHandler(), "a.A": http.NotFoundHandler(), "c.C": http.NotFoundHandler()}
	realm, err := tableRealm("r", demoPath, table, []string{"c.C", "a.A", "b.B"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := readRoot(t, mustCall(t, rootCallerOf(realm), "GET", "/", ""))
	if got := r.names(); !slices.Equal(got, []string{"a.A", "b.B", "c.C"}) {
		t.Fatalf("services %v, want them sorted", got)
	}
}

// Describe gives the entry that List gives: the service's description, checked. The stand-in answers 201, which is not a description.
func TestADescriptionOfDescribeIsCheckedAsListChecksIt(t *testing.T) {
	realm, s := readOnlyRealm(t, nil)
	a := mustCall(t, rootCallerOf(realm), "GET", "/"+serviceA, "")
	if a.status != http.StatusServiceUnavailable || !strings.Contains(string(a.body), "status 201") {
		t.Fatalf("answer %d %s, want unavailable with the reason of List", a.status, a.body)
	}
	if got := s.requests(); len(got) != 1 || got[0].Method != "GET" || got[0].Path != "/"+serviceA {
		t.Fatalf("the service received %+v", got)
	}
	table := map[string]http.Handler{serviceA: answering(serviceA)}
	ok, err := tableRealm("demo", demoPath, table, []string{serviceA}, nil)
	if err != nil {
		t.Fatal(err)
	}
	one := mustCall(t, rootCallerOf(ok), "GET", "/"+serviceA, "")
	entry := readRoot(t, mustCall(t, rootCallerOf(ok), "GET", "/", "")).entry(t, serviceA)
	var x, y any
	json.Unmarshal(bareService(t, one.body), &x)
	json.Unmarshal(must(json.Marshal(entry)), &y)
	if one.status != http.StatusOK || one.header.Get("Content-Type") != "application/json" || !reflect.DeepEqual(x, y) {
		t.Fatalf("GET /%s answered %d %s, want the entry of GET /, %s", serviceA, one.status, one.body, must(json.Marshal(entry)))
	}
}

func TestAServiceNotHeldAnswersExactlyAsOneThatDoesNotExist(t *testing.T) {
	realm, s := readOnlyRealm(t, nil)
	socket := serveRealm(t, realm)
	refused := func(path string) string {
		a := sendAsk(t, socket, askHead(path))
		b, err := io.ReadAll(a.br)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	// The two names have one length, which the answer states.
	held, missing := refused("/"+writeService), refused("/"+strings.Repeat("x", len(writeService)))
	if !strings.HasPrefix(held, "HTTP/1.1 404 ") || !strings.Contains(held, `"code":"not_found"`) {
		t.Fatalf("the answer is %q, want not_found", held)
	}
	if held = strings.ReplaceAll(held, writeService, strings.Repeat("x", len(writeService))); held != missing {
		t.Fatalf("the answers differ: %q and %q", held, missing)
	}
	if n := len(s.requests()); n != 0 {
		t.Fatalf("the service received %d requests for a service the realm does not hold", n)
	}
}

func TestAPathOfAnotherFormNeverReachesAService(t *testing.T) {
	realm, s := readOnlyRealm(t, nil)
	socket := serveRealm(t, realm)
	for _, path := range []string{
		"/" + readService + "/../" + writeService + "/Start",
		"/" + readService + "/%2e%2e/" + writeService + "/Start",
		"/" + readService + "/..%2f" + writeService + "%2fStart",
		"/" + readService + "/./List",
		"/" + readService + "//List",
		"//" + readService + "/List",
		"/" + readService + "/",
		"/" + readService + "/List/",
		"/" + readService + "/Li%73t",
		"/" + readService + "/List;x",
		"/" + readService + "/1List",
		"/sealab..runner.Read/List",
		"/.sealab.runner.Read/List",
		"/" + readService + "./List",
	} {
		if status, code, _ := sendAsk(t, socket, askHead(path)).refusal(t); status != http.StatusBadRequest && status != http.StatusNotFound {
			t.Errorf("%s: %d %s, want a refusal", path, status, code)
		}
	}
	if got := s.requests(); len(got) != 0 {
		t.Fatalf("the service received %+v", got)
	}
}

// A realm keeps a name whose service is gone, as after the operator removed
// it: the name answers unavailable, and not not_found.
func TestAHeldNameThatTheTableLacksIsUnavailable(t *testing.T) {
	realm, err := tableRealm("demo", demoPath, map[string]http.Handler{}, []string{readService}, nil)
	if err != nil {
		t.Fatal(err)
	}
	socket := serveRealm(t, realm)
	sendAsk(t, socket, askHead("/"+readService)).wantRefusal(t, http.StatusServiceUnavailable, "unavailable")
	sendAsk(t, socket, askHead("/other.Service")).wantRefusal(t, http.StatusNotFound, "not_found")
}

// demoPath is the realm path of the realms that these tests make with
// NewRealm.
var demoPath = mustPath("/demo1234")
