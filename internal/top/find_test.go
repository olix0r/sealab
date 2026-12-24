package top

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/find/findtest"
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
