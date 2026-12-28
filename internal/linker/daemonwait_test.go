package linker

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/runner"
)

// otherServer is a Bind that leads the name x of realm a from serviceA, which
// firstServer gives it, to a second server of the host.
const (
	serviceB    = "test.B"
	firstServer = `{"realm":"a","bind":{"/x":"/` + serviceA + `"}}`
	otherServer = `{"realm":"a","bind":{"/x":"/` + serviceB + `"}}`
)

// newTwoServerTest is newDaemonTest on a host with serviceB beside serviceA.
func newTwoServerTest(t *testing.T) *daemonTest {
	return newDaemonTest(t, func(c *Config) {
		c.Services = hostOf(map[string]http.Handler{serviceA: answering(serviceA), serviceB: answering(serviceB)})
	})
}

// A Bind that changes what the realm of a daemon gives is taken while the
// daemon waits, and the realm then holds what the call gives.
func TestABindIsTakenWhileADaemonWaits(t *testing.T) {
	// afterItsTask makes a daemon whose task ended, so that it waits for the
	// next one.
	afterItsTask := func(d *daemonTest) {
		d.make("live", "")
		d.end(d.starts(1)[0], runner.StateExited, ptr(0))
		d.clk.waitWaits(d.t, 1)
		d.wantStates("live", daemonWaiting)
	}
	for _, c := range []struct {
		name  string
		bind  string // the Bind before the daemon is made, or ""
		wait  func(*daemonTest)
		call  string
		names string // the names of the realm after the call, with their targets
		image string // the source of the image img after the call
	}{
		{"a bind to another server", firstServer, afterItsTask, otherServer, "x=" + serviceB, "localhost/img"},
		{"an unbind of a bind", firstServer, waitingDaemon, `{"realm":"a","unbind":{"bind":["/x"]}}`, "", "localhost/img"},
		{"a new source for a word of the root", "", waitingDaemon, `{"images":{"img":"localhost/img2"}}`, "", "localhost/img2"},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := newTwoServerTest(t)
			if c.bind != "" {
				callOK(t, d.root, realmSvc+"/Bind", c.bind)
			}
			c.wait(d)
			callOK(t, d.root, realmSvc+"/Bind", c.call)
			var names []string
			for _, s := range showOf(t, d.root, "a")["services"].([]any) {
				s := s.(map[string]any)
				names = append(names, fmt.Sprintf("%s=%s", s["name"], s["to"]))
			}
			if got := strings.Join(names, " "); got != c.names {
				t.Errorf("the realm holds the names %q, want %q", got, c.names)
			}
			if got := showImages(t, d.root, "a"); len(got) != 1 || got[0].Source != c.image {
				t.Errorf("the realm holds the images %+v, want img from %s", got, c.image)
			}
			// The daemon goes on.
			n := len(d.fr.started())
			d.clk.advance(5 * time.Minute)
			d.starts(n + 1)
		})
	}
}

func TestABindToAnotherServerIsRefusedWhileTheTaskOfADaemonRuns(t *testing.T) {
	d := newTwoServerTest(t)
	callOK(t, d.root, realmSvc+"/Bind", firstServer)
	// The daemon that waits has the lesser id as often as not, so more than
	// one of them stands beside the one whose task runs.
	for _, name := range []string{"idle", "idle2", "idle3"} {
		d.make(name, cronEvery5)
	}
	d.make("live", "")
	d.starts(1)
	a := mustCall(t, d.root, "POST", realmSvc+"/Bind", otherServer)
	wantCodeOf(t, a, 400, "invalid_argument")
	if !strings.Contains(string(a.body), "daemon live") || strings.Contains(string(a.body), "idle") {
		t.Errorf("the refusal names another than the daemon whose task runs: %s", a.body)
	}
}

func TestAStartOfAStoppedCronDaemonWaitsForItsNextTime(t *testing.T) {
	d := newDaemonTest(t)
	d.make("live", cronEvery5)
	d.clk.waitWaits(t, 1)
	d.call("StopDaemon", "live")
	d.clk.advance(time.Hour)
	got := d.call("StartDaemon", "live")
	if got["state"] != daemonWaiting || got["next_at"] != "2030-01-02T04:05:00Z" {
		t.Fatalf("StartDaemon answered %v, want waiting until 04:05", got)
	}
	d.settle("live")
	if n := len(d.fr.started()); n != 0 {
		t.Fatalf("the start started %d tasks", n)
	}
	// The daemon is not stopped now, so a call with now changes nothing.
	callOK(t, d.root, taskSvc+"/StartDaemon", `{"daemon":"live","realm":"a","now":true}`)
	d.settle("live")
	if n := len(d.fr.started()); n != 0 {
		t.Fatalf("a start with now of a daemon that waits started %d tasks", n)
	}
	d.clk.advance(time.Minute)
	d.starts(1)
}

func TestAStartOfAStoppedDaemonSaysThatItsTaskStarts(t *testing.T) {
	for name, c := range map[string]struct{ make, start string }{
		"no schedule":          {"", ""},
		"no schedule with now": {"", `,"now":true`},
		"cron with now":        {cronEvery5, `,"now":true`},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDaemonTest(t)
			d.make("live", c.make)
			d.call("StopDaemon", "live")
			before := len(d.fr.started())
			got := callOK(t, d.root, taskSvc+"/StartDaemon", `{"daemon":"live","realm":"a"`+c.start+`}`)
			if got["state"] != daemonStarting || got["next_at"] != nil {
				t.Errorf("StartDaemon answered %v, want starting", got)
			}
			d.starts(before + 1)
		})
	}
}

// A failed start leaves a try after a wait. A start of the stopped daemon
// ends that try too.
func TestAStartOfACronDaemonWhoseStartFailedWaitsForItsNextTime(t *testing.T) {
	d := newDaemonTest(t)
	d.fr.onStart = func(runner.StartInput) error { return errors.New("no image") }
	d.make("live", cronEvery5)
	d.clk.waitWaits(t, 1)
	d.clk.advance(time.Minute)
	waitFor(t, func() bool { return d.show("live")["last_state"] == runner.StateFailed })
	d.call("StopDaemon", "live")
	d.clk.advance(time.Minute)
	got := d.call("StartDaemon", "live")
	if got["next_at"] != "2030-01-02T03:10:00Z" {
		t.Fatalf("StartDaemon answered %v, want waiting until 03:10", got)
	}
	d.settle("live")
	if n := len(d.fr.started()); n != 1 {
		t.Fatalf("%d starts, want the failed one alone", n)
	}
}

// waitingDaemon makes a daemon of d with a schedule, and returns when it waits
// for its first time.
func waitingDaemon(d *daemonTest) {
	d.t.Helper()
	d.make("live", cronEvery5)
	d.clk.waitWaits(d.t, 1)
	d.wantStates("live", daemonWaiting)
}
