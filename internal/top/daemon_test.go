package top

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"sealab/internal/rex"
	"sealab/internal/rex/rextest"
)

// A daemon is a line of its own, with the lines of the tasks that it started
// under it, and the path of those tasks has the daemon's id.
func TestADaemonIsALineWithItsTasksUnderIt(t *testing.T) {
	s := &snapshot{
		realms: []realm{{ID: "rrrr0001", Name: "team"}},
		tasks: []task{
			{ID: "tttt0001", Realm: "team", Below: "dddd0001", State: "running"},
			{ID: "dddd0001", Realm: "team", Label: "live", State: "running", daemon: true},
			{ID: "tttt0002", Realm: "team", State: "exited"},
		},
	}
	var got []string
	paths := map[string]string{}
	for _, l := range s.lines(nil) {
		got = append(got, strings.Repeat(" ", l.depth)+l.name)
		paths[l.name] = l.path
	}
	if want := "team| dddd0001|  tttt0001| tttt0002|TOTAL"; strings.Join(got, "|") != want {
		t.Fatalf("the lines are %q, want %q", strings.Join(got, "|"), want)
	}
	if paths["dddd0001"] != "/rrrr0001/dddd0001" || paths["tttt0001"] != "/rrrr0001/dddd0001/tttt0001" || paths["tttt0002"] != "/rrrr0001/tttt0002" {
		t.Fatalf("the paths are %v", paths)
	}
}

// The tree that hides the tasks that ended never hides a daemon, whatever
// its state, and keeps the daemon's line above a task of it that runs.
func TestAnEndedFilterNeverHidesADaemon(t *testing.T) {
	realm := line{kind: realmLine, name: "team", key: "realm team"}
	total := line{kind: totalLine, name: "TOTAL", key: "total"}
	daemon := func(state string) line {
		return line{kind: daemonLine, depth: 1, name: "live", state: state, key: "daemon live"}
	}
	for _, state := range []string{"running", "waiting", "stopped"} {
		if daemon(state).ended() {
			t.Errorf("a daemon in the state %q has ended", state)
		}
		lines := []line{realm, daemon(state), tl(2, "a", "exited"), total}
		if got := names(withoutEnded(lines, "")); got != "team live TOTAL" {
			t.Errorf("a daemon that is %s: the lines are %q, want the daemon without its ended task", state, got)
		}
	}
}

// A daemon that waits after a run that failed has the color of a failure, and
// one that waits after a run that ended in another way has none.
func TestADaemonThatWaitsAfterAFailureIsRed(t *testing.T) {
	h := colorHost()
	h.tasks = `{"tasks":[{"id":"tttt0001","realm":"team","below":"dddd0001","state":"running"}],
	 "daemons":[{"id":"dddd0001","name":"live","realm":"team","state":"waiting","last_state":"failed"},
	  {"id":"dddd0002","name":"calm","realm":"team","state":"waiting","last_state":"exited"},
	  {"id":"dddd0003","name":"cut","realm":"team","state":"waiting","last_state":"stopped"}]}`
	sim, _ := topScreen(t, serveHost(t, h), 140)
	wait(t, sim, "dddd0001 live", "waiting")
	wait(t, sim, "tttt0001", "running")
	wantLook(t, sim, "dddd0001 live", "waiting", red, 0, dim|rev)
	wantLook(t, sim, "dddd0002 calm", "waiting", plain, 0, dim|rev)
	// A run that somebody stopped is no failure.
	wait(t, sim, "dddd0003 cut", "waiting")
	wantLook(t, sim, "dddd0003 cut", "waiting", plain, 0, dim|rev)
}

// The name of a daemon's line says that it is a daemon, and the filter finds
// the line by that word.
func TestADaemonLineSaysThatItIsADaemon(t *testing.T) {
	h := colorHost()
	h.tasks = `{"tasks":[],"daemons":[{"id":"dddd0001","name":"bot","realm":"team","state":"stopped"}]}`
	sim, _ := topScreen(t, serveHost(t, h), 140)
	wait(t, sim, "dddd0001 bot (daemon)", "stopped")
	s := &snapshot{realms: []realm{{ID: "rrrr0001", Name: "team"}}, tasks: []task{
		{ID: "dddd0001", Realm: "team", Label: "bot", State: "stopped", daemon: true},
		{ID: "tttt0001", Realm: "team", Label: "lead", State: "running"},
	}}
	if got := names(filtered(s.lines(nil), "daemon")); got != "team dddd0001 TOTAL" {
		t.Errorf("the filter daemon keeps %q", got)
	}
}

// daemonOpenHost is a host with a daemon that has two ended tasks and none
// live: the one that started last is hidden, as an ended task is.
func daemonOpenHost() *host {
	h := teamHost()
	h.tasks = `{"tasks":[
	 {"id":"tttt0001","realm":"team","below":"dddd0001","state":"exited","started_at":"2026-12-14T10:00:00Z","trace_id":"` + strings.Repeat("a", 32) + `"},
	 {"id":"tttt0002","realm":"team","below":"dddd0001","state":"failed","started_at":"2026-12-14T11:00:00Z","trace_id":"` + strings.Repeat("b", 32) + `"}],
	 "daemons":[{"id":"dddd0001","name":"bot","realm":"team","state":"waiting"},
	  {"id":"dddd0002","name":"idle","realm":"team","state":"stopped"}]}`
	return h
}

// The keys that open a task open, on the line of a daemon, the task that the
// daemon names as live, and otherwise its task that started last, also when
// the ended tasks are hidden.
func TestTheOpenKeysOpenATaskOfTheDaemon(t *testing.T) {
	for _, c := range []struct {
		name string
		key  func(sim tcell.SimulationScreen)
		view rex.View
	}{
		{"enter", func(sim tcell.SimulationScreen) { key(sim, tcell.KeyEnter, 0) }, rex.View{Kind: rex.Task, ID: "tttt0002"}},
		{"t", func(sim tcell.SimulationScreen) { rune_(sim, 't') }, rex.View{Kind: rex.Trace, ID: strings.Repeat("b", 32)}},
		{"p", func(sim tcell.SimulationScreen) { rune_(sim, 'p') }, rex.View{Kind: rex.Output, ID: "tttt0002"}},
		{"u", func(sim tcell.SimulationScreen) { rune_(sim, 'u') }, rex.View{Kind: rex.UsageTask, ID: "tttt0002"}},
		{"double click", func(sim tcell.SimulationScreen) { clickOn(t, sim, "dddd0001 bot") }, rex.View{Kind: rex.Task, ID: "tttt0002"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := rextest.New(t, "")
			socket := serveHost(t, daemonOpenHost())
			sim, _ := screen(t, socket, WithRex(stubRex(t, s, socket)))
			wait(t, sim, "dddd0001 bot (daemon)")
			if strings.Contains(strings.Join(text(sim), "\n"), "tttt0002") {
				t.Fatal("the tasks that ended are shown")
			}
			clickOn(t, sim, "dddd0001 bot")
			c.key(sim)
			waitFor(t, "the call", func() bool { return len(s.Calls()) == 1 })
			if got, want := s.Calls()[0], openView(socket, "below", ownBlock, c.view); !reflect.DeepEqual(got, want) {
				t.Errorf("rex got\n%q\nwant\n%q", got, want)
			}
		})
	}
}

// The line of a daemon opens the task that the daemon names as live, and not
// the one that started last, with the line folded.
func TestTheOpenKeysOpenTheLiveTaskOfTheDaemon(t *testing.T) {
	h := teamHost()
	h.tasks = `{"tasks":[
	 {"id":"tttt0001","realm":"team","below":"dddd0001","state":"running","started_at":"2026-12-14T10:00:00Z"},
	 {"id":"tttt0002","realm":"team","below":"dddd0001","state":"exited","started_at":"2026-12-14T11:00:00Z"}],
	 "daemons":[{"id":"dddd0001","name":"bot","realm":"team","state":"running","task":"tttt0001"}]}`
	s := rextest.New(t, "")
	socket := serveHost(t, h)
	sim, _ := screen(t, socket, WithRex(stubRex(t, s, socket)))
	wait(t, sim, "dddd0001 bot")
	wait(t, sim, "tttt0001")
	clickOn(t, sim, "dddd0001 bot")
	key(sim, tcell.KeyLeft, 0)
	waitFor(t, "the fold", func() bool { return !strings.Contains(strings.Join(text(sim), "\n"), "tttt0001") })
	key(sim, tcell.KeyEnter, 0)
	waitFor(t, "the call", func() bool { return len(s.Calls()) == 1 })
	if got, want := s.Calls()[0], open(socket, "below", ownBlock, "tttt0001"); !reflect.DeepEqual(got, want) {
		t.Errorf("rex got\n%q\nwant\n%q", got, want)
	}
}

// A daemon with no task in the list opens nothing and says so.
func TestADaemonWithNoTaskOpensNothing(t *testing.T) {
	s := rextest.New(t, "")
	socket := serveHost(t, daemonOpenHost())
	sim, _ := screen(t, socket, WithRex(stubRex(t, s, socket)))
	wait(t, sim, "dddd0002 idle (daemon)")
	clickOn(t, sim, "dddd0002 idle")
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "this daemon has no task to open")
	if n := len(s.Calls()); n != 0 {
		t.Errorf("rex got %d calls", n)
	}
}

// A daemon that waits has in the cell of its state the time to its next
// start, and after a run that failed the exit status of that run.
func TestAWaitingDaemonSaysUntilWhen(t *testing.T) {
	at := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	in := func(d time.Duration) time.Time { return at.Add(d) }
	three, zero := 3, 0
	for _, c := range []struct {
		d    daemon
		want string
	}{
		{daemon{State: "waiting", NextAt: in(40 * time.Second)}, "waiting 40s"},
		{daemon{State: "waiting", NextAt: in(39*time.Second + time.Millisecond)}, "waiting 40s"},
		{daemon{State: "waiting", NextAt: in(-time.Second)}, "waiting 0s"},
		{daemon{State: "waiting", NextAt: in(90 * time.Second)}, "waiting 1m"},
		{daemon{State: "waiting", NextAt: in(5 * time.Hour)}, "waiting 5h"},
		{daemon{State: "waiting", NextAt: in(40 * time.Second), LastState: "exited", LastExitCode: &zero}, "waiting 40s"},
		{daemon{State: "waiting", NextAt: in(40 * time.Second), LastState: "failed", LastExitCode: &three}, "failed 3, next in 40s"},
		{daemon{State: "waiting", NextAt: in(40 * time.Second), LastState: "failed"}, "failed, next in 40s"},
		{daemon{State: "waiting"}, "waiting"},
		{daemon{State: "running", NextAt: in(time.Minute), LastState: "failed"}, "running"},
		{daemon{State: "stopped"}, "stopped"},
		{daemon{State: "waiting", NextAt: in(40 * time.Second), Cron: "0 3 1 * *"}, "waiting 40s (cron 0 3 1 * *)"},
		{daemon{State: "running", Cron: "0 3 1 * *"}, "running (cron 0 3 1 * *)"},
	} {
		if got := strings.TrimRight(c.d.status(at), " "); got != c.want {
			t.Errorf("%+v: the cell is %q, want %q", c.d, got, c.want)
		}
	}
	// The width of the cell is the same at each read.
	var width int
	for _, left := range []time.Duration{59 * time.Second, 9 * time.Second, 1 * time.Second, 0} {
		w := len(daemon{State: "waiting", NextAt: in(left)}.status(at))
		if width != 0 && w != width {
			t.Errorf("the cell at %v has the width %d, want %d", left, w, width)
		}
		width = w
	}
}

// The screen shows the state of a daemon that waits, in red after a run that
// failed.
func TestTheScreenShowsWhenADaemonStarts(t *testing.T) {
	h := colorHost()
	next := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	h.tasks = `{"tasks":[],"daemons":[
	 {"id":"dddd0001","name":"bad","realm":"team","state":"waiting","next_at":"` + next + `","last_state":"failed","last_exit_code":3},
	 {"id":"dddd0002","name":"calm","realm":"team","state":"waiting","next_at":"` + next + `"}]}`
	sim, _ := topScreen(t, serveHost(t, h), 140)
	wait(t, sim, "dddd0001 bad", "failed 3, next in 59m")
	wait(t, sim, "dddd0002 calm", "waiting 59m")
	wantLook(t, sim, "dddd0001 bad", "failed 3, next in 59m", red, 0, dim|rev)
}
