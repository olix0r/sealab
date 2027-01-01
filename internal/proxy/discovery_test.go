package proxy

import (
	"io"
	"net/http"
	"slices"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/connectclient/connecttest"
)

// In a realm that does not hold /sys/service, one start asks for it once,
// among the reads of the set, of the list, of the intake of telemetry, of each
// kind, and of the list again for the line of a required kind that is absent.
// The next start asks again.
func TestOneStartAsksForDiscoveryOnceInARealmWithoutIt(t *testing.T) {
	l := connecttest.New(t)
	l.Serve("/s/messages", "h2c", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"protocol":"anthropic.com/messages/v1"}`)
	}))
	for start := 1; start <= 2; start++ {
		r := newRun(t, l.Socket, `: > "$DIR/ran"`)
		r.c.otlpAddress = freeAddress(t)
		r.c.Require = []string{"openai"}
		if status, err := r.runBounded(t); status != 1 || err == nil {
			t.Fatalf("status %d, %v, want the line of the required kind", status, err)
		}
		paths := l.Paths()
		asks := len(slices.DeleteFunc(slices.Clone(paths), func(p string) bool { return p != "/sys/service" }))
		if asks != start {
			t.Errorf("after %d starts, %d asks for /sys/service: %q", start, asks, paths)
		}
		if !slices.Contains(paths, "/s/messages") || !slices.Contains(paths, "/s/responses") {
			t.Errorf("asks %q, want the path of each kind", paths)
		}
	}
}
