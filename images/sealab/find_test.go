package sealab

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/find/findtest"
)

// behind starts a linker for a realm that holds no /sys/service, with h as the
// server of each other name: h sees the path of the ask before that of the
// request, and GET of the path of the ask for GET / on the connection.
func behind(t *testing.T, h http.HandlerFunc) *linker {
	return startLinker(t, &linker{
		refuse: func(path string) (int, string) {
			if path == "/sys/service" {
				return 404, `{"code":"not_found","message":"no such name"}`
			}
			return 0, ""
		},
		handler: func(w http.ResponseWriter, r *http.Request) {
			r.URL.Path = r.Context().Value(askKey{}).(*numbered).path + strings.TrimSuffix(r.URL.Path, "/")
			h(w, r)
		},
	})
}

// call and stream reach a service of the system by its path when the path
// describes the protocol, and by today's name otherwise, from today's name or
// from the path. They look for each path once.
func TestThePythonClientFindsAServiceOfTheSystemByItsPathFirst(t *testing.T) {
	const program = `
import json, sealab
for name in ("sealab.task", "/sys/task", "sealab.realm", "sealab.volume", "sealab.telemetry.write", "sealab.telemetry.read"):
    sealab.call(name, "List", {})
    sealab.call(name, "List", {})
    # The stand-in answers no stream: the request is what the test holds.
    try:
        list(sealab.stream(name, "Follow", {}))
    except sealab.Error:
        pass
sealab.call("/model/anthropic", "Messages", {})
print(json.dumps({"ok": True}))
`
	for _, l := range findtest.Layouts {
		t.Run(l.Says, func(t *testing.T) {
			s := &findtest.Stand{Layout: l.Layout}
			l := behind(t, s.ServeHTTP)
			run(t, nil, l.socket, program)
			looked := 0
			asks, _ := l.paths()
			for _, a := range asks {
				if a == "GET /sys/service" {
					looked++
				}
			}
			if looked != 5 {
				t.Errorf("asks %q, want one of /sys/service for each of the 5 services", asks)
			}
			for _, v := range []struct{ name, path string }{
				{"sealab.task", "/sys/task"},
				{"sealab.realm", "/sys/realm"},
				{"sealab.volume", "/sys/volume"},
				{"sealab.telemetry.write", "/telemetry/write"},
				{"sealab.telemetry.read", "/telemetry/read"},
			} {
				calls := 2
				if v.path == "/sys/task" {
					calls = 4
				}
				if s.Count("GET "+v.path) != 1 || s.Count("POST "+s.Target(v.name)+"/List") != calls {
					t.Errorf("saw %v, want one GET %s and %d calls of %s", s.Seen(), v.path, calls, s.Target(v.name))
				}
				if s.Count("POST "+s.Target(v.name)+"/Follow") != calls/2 {
					t.Errorf("saw %v, want %d streams of %s", s.Seen(), calls/2, s.Target(v.name))
				}
			}
			if s.Count("POST /model/anthropic/Messages") != 1 {
				t.Errorf("saw %v", s.Seen())
			}
		})
	}
}

// serve gives a path below its name to the endpoint of the first part, and
// rest() gives the function what follows that part.
func TestServeGivesAPathBelowAnEndpointWithItsRest(t *testing.T) {
	s := serve(t, ``)
	for path, rest := range map[string]string{"/Rest": "", "/Rest/a": "a", "/Rest/a/b.c": "a/b.c"} {
		status, _, body := s.do(t, "POST", path, `{}`)
		if status != 200 || decode(t, body)["rest"] != rest {
			t.Errorf("POST %s: %d %s, want the rest %q", path, status, body, rest)
		}
	}
	for _, path := range []string{"/Rest/", "/Rest//a", "/Rest/../a", "/Rest/.", "/None/a"} {
		if status, _, body := s.do(t, "POST", path, `{}`); status != 404 {
			t.Errorf("POST %s: %d %s, want 404", path, status, body)
		}
	}
	if status, _, body := s.do(t, "GET", "/Rest/a", ""); status != 400 {
		t.Errorf("GET below the name: %d %s", status, body)
	}
}

// An endpoint that does not say that it takes a rest answers not_found for a
// path below it (point 6 of the forms), for each method.
func TestServeAnswersNotFoundBelowAnEndpointThatTakesNoRest(t *testing.T) {
	s := serve(t, ``)
	for _, method := range []string{"POST", "GET", "PUT"} {
		if status, _, body := s.do(t, method, "/Cluster/a", `{}`); status != 404 {
			t.Errorf("%s below Cluster: %d %s, want 404", method, status, body)
		}
	}
}

// A read of the description of the path that gives an error other than
// not_found is the error of the call, which then does not go to today's name.
func TestThePythonClientRaisesAnErrorOfTheReadOfAPath(t *testing.T) {
	s := &findtest.Stand{Layout: findtest.Names}
	l := behind(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/sys/task" {
			w.WriteHeader(http.StatusServiceUnavailable)
			io.WriteString(w, `{"code":"unavailable","message":"down"}`)
			return
		}
		s.ServeHTTP(w, r)
	})
	got := run(t, nil, l.socket, `
import json, sealab
try:
    sealab.call("sealab.task", "List", {})
    print(json.dumps({"code": None}))
except sealab.Error as e:
    print(json.dumps({"code": e.code}))
`)
	if got["code"] != "unavailable" || len(s.Seen()) != 0 {
		t.Errorf("got %v and saw %v, want unavailable and no call", got, s.Seen())
	}
}

// A lookup of one service does not wait for the lookup of another that hangs.
func TestThePythonClientFindsAServiceWhileAnotherLookupHangs(t *testing.T) {
	asked, released := make(chan struct{}), make(chan struct{})
	var waited atomic.Bool
	s := &findtest.Stand{Layout: findtest.Paths}
	l := behind(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sys/task":
			close(asked)
			select {
			case <-released:
			case <-time.After(5 * time.Second):
				waited.Store(true)
			}
		case "/probe/Asked":
			<-asked
		case "/sys/realm/List":
			close(released)
		}
		s.ServeHTTP(w, r)
	})
	got := run(t, nil, l.socket, `
import json, threading, sealab
t = threading.Thread(target=sealab.call, args=("sealab.task", "List", {}))
t.start()
# A name of no service of the system is called with no lookup. Its answer comes
# when the lookup of the task service is under way.
sealab.call("probe", "Asked", {})
sealab.call("sealab.realm", "List", {})
t.join()
print(json.dumps({"ok": True}))
`)
	if got["ok"] != true || waited.Load() {
		t.Errorf("got %v: the lookup of the realm service waited for that of the task service; saw %v", got, s.Seen())
	}
}
