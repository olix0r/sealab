package linker

import (
	"errors"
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

func TestABindToAnotherServerIsTakenWhileADaemonWaits(t *testing.T) {
	d := newTwoServerTest(t)
	callOK(t, d.root, realmSvc+"/Bind", firstServer)
	d.make("live", "")
	d.end(d.starts(1)[0], runner.StateExited, ptr(0))
	d.clk.waitWaits(t, 1)
	d.wantStates("live", daemonWaiting)
	callOK(t, d.root, realmSvc+"/Bind", otherServer)
	// The daemon goes on.
	d.clk.advance(time.Minute)
	d.starts(2)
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

func TestAnUnbindOfABindIsTakenWhileADaemonWaits(t *testing.T) {
	d := newDaemonTest(t)
	callOK(t, d.root, realmSvc+"/Bind", firstServer)
	waitingDaemon(d)
	unbound(t, d.root, "a", `{"bind":["/x"]}`)
}

func TestANewSourceForAWordOfTheRootIsTakenWhileADaemonWaits(t *testing.T) {
	d := newDaemonTest(t)
	waitingDaemon(d)
	callOK(t, d.root, realmSvc+"/Bind", `{"images":{"img":"localhost/img2"}}`)
}
