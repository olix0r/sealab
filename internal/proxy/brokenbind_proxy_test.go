package proxy

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/find/findtest"
)

// The Linker answers unavailable to the read of a path whose bind is broken. The
// realm holds the name, so the line says neither that it holds none nor how to
// bind one. A required kind ends the run, and any other kind gets the line and
// the command runs.
func TestAKindWhoseBindIsBrokenIsSaidUnavailableWithNoBindCommand(t *testing.T) {
	const path = "/s/messages"
	s := &findtest.Stand{Layout: findtest.Names}
	broken := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/s":
			io.WriteString(w, `{"entries":[]}`)
		case path:
			w.WriteHeader(http.StatusServiceUnavailable)
			io.WriteString(w, `{"code":"unavailable","message":"no task serves this name now"}`)
		default:
			s.ServeHTTP(w, r)
		}
	})
	for says, required := range map[string]bool{"required": true, "not required": false} {
		t.Run(says, func(t *testing.T) {
			r := newRun(t, standIn(t, broken), `: > "$DIR/ran"`)
			r.c.otlpAddress = freeAddress(t)
			if required {
				r.c.Require = []string{"anthropic"}
			}
			status, err := r.runBounded(t)
			var line string
			if required {
				if status != 1 || err == nil || r.ran() {
					t.Fatalf("status %d, %v, ran %v", status, err, r.ran())
				}
				line = err.Error()
			} else {
				if status != 0 || err != nil || !r.ran() {
					t.Fatalf("status %d, %v, ran %v", status, err, r.ran())
				}
				line = r.errput()
			}
			want := "cannot describe this realm's name " + path + " now"
			if !strings.Contains(line, want) || !strings.Contains(line, "no task serves this name now") || strings.Contains(line, "holds no name") || strings.Contains(line, "--bind") {
				t.Errorf("the line is %q, want %q, the Linker's message and no bind command", line, want)
			}
		})
	}
}
