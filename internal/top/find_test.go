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
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// The view calls the lists of realms and tasks, and finds the read service, by
// their paths first and by today's names second. It asks GET of each path once
// in all its reads. GET / lists the services for a person, and finds no service
// whose path answers.
func TestTheViewFindsItsServicesByTheirPathsFirst(t *testing.T) {
	for _, l := range findtest.Layouts {
		t.Run(l.Says, func(t *testing.T) {
			s := &findtest.Stand{Layout: l.Layout}
			c := newClient(servicetest.Listen(t, s))
			reader := s.Target("sealab.telemetry.read")
			if l.Layout != findtest.Paths {
				reader = "sealab.telemetry.read"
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
			for _, path := range []string{"/sys/realm", "/sys/task", "/telemetry/read"} {
				if s.Count("GET "+path) != 1 {
					t.Errorf("saw %v, want one GET %s", s.Seen(), path)
				}
			}
			for _, name := range []string{"sealab.realm", "sealab.task"} {
				if s.Count("POST "+s.Target(name)+"/List") != 2 {
					t.Errorf("saw %v, want %s/List twice", s.Seen(), s.Target(name))
				}
			}
		})
	}
}

// The head of a view and the view of a service call Show by the path of each
// service.
func TestTheViewCallsShowByThePath(t *testing.T) {
	s := &findtest.Stand{Layout: findtest.Paths}
	c := newClient(servicetest.Listen(t, s))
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
		if r.URL.Path == "/telemetry/read" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		s.ServeHTTP(w, r)
	})
	snap, err := newClient(servicetest.Listen(t, down)).read(context.Background(), time.Now())
	if err != nil || !strings.HasPrefix(snap.noUsage, "no usage: no service /telemetry/read of the protocol ") {
		t.Errorf("%v: %q; saw %v", err, snap.noUsage, s.Seen())
	}
}

// Each call of the read service, of the output of a task and of the
// description of a service goes to the path.
func TestTheViewCallsItsServicesByThePath(t *testing.T) {
	s := &findtest.Stand{Layout: findtest.Paths}
	c := newClient(servicetest.Listen(t, s))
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
	for _, call := range []string{"/telemetry/read/Usage", "/telemetry/read/Follow", "/telemetry/read/Trace", "/sys/task/Output"} {
		if s.Count("POST "+call) != 1 {
			t.Errorf("saw %v, want one POST %s", s.Seen(), call)
		}
	}
	names, err := c.endpointsOf(ctx, "/sys/task")
	if err != nil || !slices.Equal(names, []string{"List"}) {
		t.Errorf("endpointsOf = %q, %v; saw %v", names, err, s.Seen())
	}
}

// The message of an answer with too many parts names the read service by the
// form that the view found.
func TestTheMessageOfTooManyPartsNamesTheFormThatWasFound(t *testing.T) {
	old := maxParts
	maxParts = 1
	t.Cleanup(func() { maxParts = old })
	for reader, form := range map[string]string{
		"/telemetry/read":       "/telemetry/read",
		"sealab.telemetry.read": "/sealab.telemetry.read",
	} {
		s := &findtest.Stand{Answers: map[string]string{
			form + "/Usage": `{"more":"a"}`,
			form + "/Trace": `{"cursor":"a"}`,
		}}
		c := newClient(servicetest.Listen(t, s))
		ctx := context.Background()
		_, _, err := c.usage(ctx, reader, readapi.UsageInput{})
		if want := form + "/Usage has more than 1 parts"; err == nil || err.Error() != want {
			t.Errorf("usage: %v, want %q", err, want)
		}
		d := newTraceData(ctx, tview.NewApplication(), c, "0123456789abcdef0123456789abcdef")
		_, _, err = d.readTrace(reader, d.id, "", 1)
		if want := form + "/Trace has more than 1 parts"; err == nil || err.Error() != want {
			t.Errorf("readTrace: %v, want %q", err, want)
		}
	}
}
