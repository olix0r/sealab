package top

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rivo/tview"

	"tangled.org/olix0r.net/sealab/internal/find/findtest"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

// The view calls the lists of realms and tasks, and finds the read service, at
// their paths alone. It asks GET of the path of the read service once in all
// its reads, and finds no read service at another name.
func TestTheViewFindsItsServicesAtTheirPathsAlone(t *testing.T) {
	for _, l := range findtest.Layouts {
		t.Run(l.Says, func(t *testing.T) {
			s := &findtest.Stand{Layout: l.Layout}
			c := newClient(standIn(t, s))
			reader := ""
			if l.Layout == findtest.Paths {
				reader = "/sys/telemetry/read"
			}
			for range 2 {
				snap, err := c.lists(context.Background(), time.Now())
				if err != nil {
					t.Fatalf("%v; saw %v", err, s.Seen())
				}
				if snap.reader != reader {
					t.Errorf("reader %q, want %q", snap.reader, reader)
				}
			}
			if s.Count("GET /sys/telemetry/read") != 1 || s.Count("POST /sys/realm/List") != 2 || s.Count("POST /sys/task/List") != 2 {
				t.Errorf("saw %v, want one GET /sys/telemetry/read, and each list twice at its path", s.Seen())
			}
		})
	}
}

// The head of a view and the view of a service call Show by the path of each
// service.
func TestTheViewCallsShowByThePath(t *testing.T) {
	s := &findtest.Stand{Layout: findtest.Paths}
	c := newClient(standIn(t, s))
	ctx := context.Background()
	rootSubject{}.read(ctx, c)
	(&realmSubject{id: "rrrr0001"}).read(ctx, c)
	(&taskSubject{id: "tttt0001"}).read(ctx, c)
	c.factsOf(ctx, &snapshot{}, "rrrr0001", "name")
	if s.Count("POST /sys/realm/Show") < 3 || s.Count("POST /sys/task/Show") == 0 {
		t.Errorf("saw %v", s.Seen())
	}
}

// A read of the path of the read service that fails costs the view its usage,
// and the message names the service by that path.
func TestTheViewNamesTheReadServiceByThePathThatItCouldNotRead(t *testing.T) {
	s := &findtest.Stand{Layout: findtest.Paths}
	down := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/sys/telemetry/read" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		s.ServeHTTP(w, r)
	})
	snap, err := newClient(standIn(t, down)).read(context.Background(), time.Now())
	if err != nil || !strings.HasPrefix(snap.noUsage, "no usage: no service /sys/telemetry/read of the protocol ") {
		t.Errorf("%v: %q; saw %v", err, snap.noUsage, s.Seen())
	}
}

// Each call of the read service, of the output of a task and of the
// description of a service goes to the path.
func TestTheViewCallsItsServicesByThePath(t *testing.T) {
	s := &findtest.Stand{Layout: findtest.Paths}
	c := newClient(standIn(t, s))
	ctx := context.Background()
	snap, err := c.lists(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	c.usage(ctx, snap.reader, readapi.UsageInput{})
	c.follow(ctx, snap.reader, "/", "", 0, true, func(followLine) {})
	d := newTraceData(ctx, tview.NewApplication(), c, "0123456789abcdef0123456789abcdef")
	d.readTrace(snap.reader, d.id, "", 1)
	newOutputView(ctx, tview.NewApplication(), c, "tttt0001", nil).copy(newPrinted("stdout", "output"), false)
	for _, call := range []string{"/sys/telemetry/read/Usage", "/sys/telemetry/read/Follow", "/sys/telemetry/read/Trace", "/sys/task/Output"} {
		if s.Count("POST "+call) != 1 {
			t.Errorf("saw %v, want one POST %s", s.Seen(), call)
		}
	}
	if d := c.describe(ctx, "/sys/task"); d.why != "" || !slices.Equal(d.endpoints, []string{"List"}) {
		t.Errorf("describe = %q, %q; saw %v", d.endpoints, d.why, s.Seen())
	}
}
