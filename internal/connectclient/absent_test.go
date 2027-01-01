package connectclient

import (
	"context"
	"io"
	"net/http"
	"slices"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/connectclient/connecttest"
	"tangled.org/olix0r.net/sealab/service"
)

// A call of KeepAbsent takes a not_found of the ask of /sys/service as its
// answer, and no other failure. A call without it asks, and so sees a later
// bind, which each later call then sees too.
func TestOnlyANotFoundOfDiscoveryIsKeptForACallThatKeepsIt(t *testing.T) {
	l := connecttest.New(t)
	c := newClient(t, l)
	get := func(ctx context.Context) int {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, "GET", "http://sealab/", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := c.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		// A body that is not read to its end can cost the connection, and the
		// next call then adds an ask to the count.
		if _, err := io.Copy(io.Discard, resp.Body); err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	kept, plain := KeepAbsent(t.Context()), t.Context()
	step := func(says string, ctx context.Context, status, asks int) {
		t.Helper()
		if got := get(ctx); got != status || len(l.Asks()) != asks {
			t.Errorf("%s: status %d after %d asks, want %d after %d", says, got, len(l.Asks()), status, asks)
		}
	}
	l.Refuse("/sys/service", service.Unavailable, "restarting")
	step("unavailable", kept, 503, 1)
	step("after unavailable", kept, 503, 2)
	l.Refuse("/sys/service", service.NotFound, "no name")
	step("not found", kept, 404, 3)
	step("kept", kept, 404, 3)
	step("a call that does not keep it", plain, 404, 4)
	// A later failure that is no not_found ends what was kept.
	l.Refuse("/sys/service", service.Unavailable, "restarting")
	step("a later unavailable", plain, 503, 5)
	step("after the later unavailable", kept, 503, 6)
	l.Refuse("/sys/service", service.NotFound, "no name")
	step("not found again", kept, 404, 7)
	l.Discovery(`{}`, nil)
	step("kept, after a bind that it has not seen", kept, 404, 7)
	step("the bind", plain, 200, 8)
	step("kept, after the bind", kept, 200, 8)
	if slices.ContainsFunc(l.Paths(), func(p string) bool { return p != "/sys/service" }) {
		t.Errorf("asks %q", l.Paths())
	}
}
