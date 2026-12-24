package base

import (
	"testing"

	"tangled.org/olix0r.net/sealab/internal/find/findtest"
)

// call and stream reach a service of the system by its path when the path
// describes the protocol, and by today's name otherwise, from today's name or
// from the path. They ask GET of the path once, and read no GET /.
func TestThePythonClientFindsAServiceOfTheSystemByItsPathFirst(t *testing.T) {
	const program = `
import json, sealab
for name in ("sealab.task", "/sys/task", "sealab.realm", "sealab.volume", "sealab.telemetry.write", "sealab.telemetry.read"):
    sealab.call(name, "List", {})
    sealab.call(name, "List", {})
sealab.call("/model/anthropic", "Messages", {})
print(json.dumps({"ok": True}))
`
	for _, l := range findtest.Layouts {
		t.Run(l.Says, func(t *testing.T) {
			s := &findtest.Stand{Layout: l.Layout, Refuse: true}
			run(t, s.ServeHTTP, "", program)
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
			}
			if s.Count("POST /model/anthropic/Messages") != 1 || s.Count("GET /") != 0 {
				t.Errorf("saw %v", s.Seen())
			}
		})
	}
}

// serve gives a path below its name to the endpoint of the first part, and
// rest() gives the function what follows that part.
func TestServeGivesAPathBelowAnEndpointWithItsRest(t *testing.T) {
	s := serve(t, ``)
	for path, rest := range map[string]string{"/graph/Rest": "", "/graph/Rest/a": "a", "/graph/Rest/a/b.c": "a/b.c"} {
		status, _, body := s.do(t, "POST", path, `{}`)
		if status != 200 || decode(t, body)["rest"] != rest {
			t.Errorf("POST %s: %d %s, want the rest %q", path, status, body, rest)
		}
	}
	for _, path := range []string{"/graph/Rest/", "/graph/Rest//a", "/graph/Rest/../a", "/graph/Rest/.", "/graph/None/a"} {
		if status, _, body := s.do(t, "POST", path, `{}`); status != 404 {
			t.Errorf("POST %s: %d %s, want 404", path, status, body)
		}
	}
	if status, _, body := s.do(t, "GET", "/graph/Rest/a", ""); status != 400 {
		t.Errorf("GET below the name: %d %s", status, body)
	}
}
