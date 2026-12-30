package sealab

import (
	"net/http"
	"slices"
	"strings"
	"testing"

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

// call and stream take a name or a path and call it as it is, with no
// description read first: the Linker reads today's name as the path.
func TestThePythonClientCallsAServiceAsItIsNamed(t *testing.T) {
	const program = `
import json, sealab
for name in ("/sys/task", "sealab.task", "/telemetry/read"):
    sealab.call(name, "List", {})
    # The stand-in answers no stream: the request is what the test holds.
    try:
        list(sealab.stream(name, "Follow", {}))
    except sealab.Error:
        pass
print(json.dumps({"ok": True}))
`
	s := &findtest.Stand{Layout: findtest.Paths}
	l := behind(t, s.ServeHTTP)
	run(t, nil, l.socket, program)
	var want []string
	for _, name := range []string{"/sys/task", "/sealab.task", "/telemetry/read"} {
		want = append(want, "POST "+name+"/List", "POST "+name+"/Follow")
	}
	if !slices.Equal(s.Seen(), want) {
		t.Errorf("saw %v, want %v", s.Seen(), want)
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
