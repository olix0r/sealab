package top

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/uniseg"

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
	next := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
	h.tasks = `{"tasks":[{"id":"tttt0001","realm":"team","below":"dddd0001","state":"running"}],
	 "daemons":[{"id":"dddd0001","name":"live","realm":"team","state":"waiting","next_at":"` + next + `","last_state":"failed"},
	  {"id":"dddd0002","name":"calm","realm":"team","state":"waiting","next_at":"` + next + `","last_state":"exited"},
	  {"id":"dddd0003","name":"cut","realm":"team","state":"waiting","next_at":"` + next + `","last_state":"stopped"}]}`
	sim, _ := topScreen(t, serveHost(t, h), 140)
	wait(t, sim, "dddd0001   live", "1h")
	wait(t, sim, "tttt0001", "run")
	wantLook(t, sim, "dddd0001   live", "1h", red, 0, dim|rev)
	wantLook(t, sim, "dddd0002   calm", "1h", plain, 0, dim|rev)
	// A run that somebody stopped is no failure.
	wait(t, sim, "dddd0003   cut", "1h")
	wantLook(t, sim, "dddd0003   cut", "1h", plain, 0, dim|rev)
}

// The mark in the cell of the state of a daemon's line says that it is a
// daemon, the name keeps its place, and the filter finds the line by that word.
func TestADaemonLineSaysThatItIsADaemon(t *testing.T) {
	h := colorHost()
	h.tasks = `{"tasks":[],"daemons":[{"id":"dddd0001","name":"bot","realm":"team","state":"stopped"}]}`
	sim, _ := topScreen(t, serveHost(t, h), 140)
	wait(t, sim, "dddd0001   bot", "stop ↻")
	for _, l := range text(sim) {
		if strings.Contains(l, "↻ dddd0001") {
			t.Errorf("the mark stands before the name: %q", l)
		}
	}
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
		{"double click", func(sim tcell.SimulationScreen) { clickOn(t, sim, "dddd0001   bot") }, rex.View{Kind: rex.Task, ID: "tttt0002"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := rextest.New(t, "")
			socket := serveHost(t, daemonOpenHost())
			sim, _ := screen(t, socket, WithRex(stubRex(t, s, socket)))
			wait(t, sim, "dddd0001   bot", "↻")
			if strings.Contains(strings.Join(text(sim), "\n"), "tttt0002") {
				t.Fatal("the tasks that ended are shown")
			}
			clickOn(t, sim, "dddd0001   bot")
			c.key(sim)
			waitFor(t, "the call", func() bool { return len(s.Calls()) == 1 })
			if got, want := s.Calls()[0], openView(socket, "below", ownBlock, c.view); !reflect.DeepEqual(got, want) {
				t.Errorf("rex got\n%q\nwant\n%q", got, want)
			}
		})
	}
}

// The line of a daemon opens the task that the daemon names as live, and not
// the one that started last.
func TestTheOpenKeysOpenTheLiveTaskOfTheDaemon(t *testing.T) {
	h := teamHost()
	h.tasks = `{"tasks":[
	 {"id":"tttt0001","realm":"team","below":"dddd0001","state":"running","started_at":"2026-12-14T10:00:00Z"},
	 {"id":"tttt0002","realm":"team","below":"dddd0001","state":"exited","started_at":"2026-12-14T11:00:00Z"}],
	 "daemons":[{"id":"dddd0001","name":"bot","realm":"team","state":"running","task":"tttt0001"}]}`
	s := rextest.New(t, "")
	socket := serveHost(t, h)
	sim, _ := screen(t, socket, WithRex(stubRex(t, s, socket)))
	wait(t, sim, "dddd0001   bot")
	clickOn(t, sim, "dddd0001   bot")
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
	wait(t, sim, "dddd0002   idle", "↻")
	clickOn(t, sim, "dddd0002   idle")
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "this daemon has no task to open")
	if n := len(s.Calls()); n != 0 {
		t.Errorf("rex got %d calls", n)
	}
}

// The cell of a state is short: the word of a task or a daemon that runs, the
// time to the next start of a daemon that waits, and "never" for a schedule
// with no next time.
func TestTheStateCellIsShort(t *testing.T) {
	at := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	in := func(d time.Duration) time.Time { return at.Add(d) }
	three := 3
	for _, c := range []struct {
		d    daemon
		want string
	}{
		{daemon{State: "running"}, "run"},
		{daemon{State: "running", Cron: "0 3 1 * *"}, "run"},
		{daemon{State: "running", NextAt: in(time.Minute), LastState: "failed"}, "run"},
		{daemon{State: "waiting", NextAt: in(40 * time.Second)}, "40s"},
		{daemon{State: "waiting", NextAt: in(39*time.Second + time.Millisecond)}, "40s"},
		{daemon{State: "waiting", NextAt: in(-time.Second)}, "0s"},
		{daemon{State: "waiting", NextAt: in(90 * time.Second)}, "1m"},
		{daemon{State: "waiting", NextAt: in(5 * time.Hour)}, "5h"},
		{daemon{State: "waiting", NextAt: in(13*24*time.Hour + time.Hour), Cron: "0 3 1 * *"}, "13d"},
		{daemon{State: "waiting", NextAt: in(40 * time.Second), LastState: "failed", LastExitCode: &three}, "40s"},
		{daemon{State: "waiting"}, "never"},
		{daemon{State: "waiting", Cron: "0 3 1 * *"}, "never"},
		{daemon{State: "stopped"}, "stop"},
	} {
		if got := c.d.cell(at); got != c.want {
			t.Errorf("%+v: the cell is %q, want %q", c.d, got, c.want)
		}
	}
	for state, want := range map[string]string{
		"running": "run", "stopped": "stop", "exited": "exit", "failed": "fail", "lost": "lost",
		"starting": "star", "pending": "pend", "ok": "ok",
	} {
		if got := stateCell(state); got != want {
			t.Errorf("the cell of a task that is %q is %q, want %q", state, got, want)
		}
	}
	// The column is as wide at each read, and no cell is wider than 6.
	for _, left := range []time.Duration{59 * time.Second, 9 * time.Second, 0, 100 * 24 * time.Hour} {
		if w := uniseg.StringWidth(daemon{State: "waiting", NextAt: in(left)}.cell(at)); w > 6 {
			t.Errorf("the cell at %v is %d cells wide", left, w)
		}
	}
}

// The mark of a daemon is one cell wide, and it says whether the daemon has a
// schedule.
func TestTheMarkOfADaemon(t *testing.T) {
	for _, c := range []struct {
		d    daemon
		want string
	}{{daemon{}, "↻"}, {daemon{Cron: "0 3 1 * *"}, "◷"}} {
		got := markOf(c.d)
		if got != c.want || uniseg.StringWidth(got) != 1 {
			t.Errorf("the mark of %+v is %q (%d cells), want %q of one cell", c.d, got, uniseg.StringWidth(got), c.want)
		}
	}
}

// The screen shows a daemon with the time alone in the cell of its state, red
// after a run that failed, and no word of the daemon's state or schedule.
func TestTheScreenShowsWhenADaemonStarts(t *testing.T) {
	h := colorHost()
	next := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	h.tasks = `{"tasks":[],"daemons":[
	 {"id":"dddd0001","name":"bad","realm":"team","state":"waiting","next_at":"` + next + `","last_state":"failed","last_exit_code":3},
	 {"id":"dddd0002","name":"calm","realm":"team","state":"waiting","next_at":"` + next + `","cron":"0 3 1 * *"}]}`
	sim, _ := topScreen(t, serveHost(t, h), 140)
	wait(t, sim, "dddd0001   bad", "59m ↻")
	wait(t, sim, "dddd0002   calm", "59m ◷")
	wantLook(t, sim, "dddd0001   bad", "59m", red, 0, dim|rev)
	wantLook(t, sim, "dddd0002   calm", "59m", plain, 0, dim|rev)
	for _, l := range text(sim) {
		for _, word := range []string{"(daemon)", "(cron", "waiting", "next in"} {
			if strings.Contains(l, word) {
				t.Errorf("the line %q holds %q", l, word)
			}
		}
	}
}

// The key i says in words what the row does not: the state in full, the time
// of the next start, the schedule, and the last state and exit code.
func TestTheDetailOfADaemonWithASchedule(t *testing.T) {
	h := colorHost()
	next := time.Now().Add(13*24*time.Hour + time.Hour).UTC().Truncate(time.Second)
	h.tasks = `{"tasks":[],"daemons":[
	 {"id":"dddd0001","name":"bad","realm":"team","state":"waiting","next_at":"` + next.Format(time.RFC3339) + `","cron":"0 3 1 * *","last_state":"failed","last_exit_code":3}]}`
	sim, _ := topScreen(t, serveHost(t, h), 80)
	wait(t, sim, "dddd0001   bad", "◷")
	clickOn(t, sim, "dddd0001   bad")
	rune_(sim, 'i')
	wait(t, sim, "waiting, next 13d ("+next.Format("2006-01-02 15:04")+" UTC), cron 0 3 1 * *, last failed exit 3")
}

// The detail of a daemon states each part that it has, and none that it has not.
func TestTheDetailTextOfADaemon(t *testing.T) {
	at := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		d    daemon
		want string
	}{
		{daemon{State: "stopped"}, "stopped"},
		{daemon{State: "running", Cron: "0 3 1 * *"}, "running, cron 0 3 1 * *"},
		{daemon{State: "waiting"}, "waiting, no next start"},
		{daemon{State: "running", Serve: []string{"inbox", "admin"}}, "running, serve inbox, admin"},
	} {
		if got := c.d.detail(at); got != c.want {
			t.Errorf("%+v: the detail is %q, want %q", c.d, got, c.want)
		}
	}
}

// The key i on a task line says the state in full, and the cell says only
// `run`.
func TestTheDetailOfATask(t *testing.T) {
	sim, _ := topScreen(t, serveHost(t, colorHost()), 100)
	wait(t, sim, "tttt0001")
	clickOn(t, sim, "tttt0001")
	rune_(sim, 'i')
	wait(t, sim, "running")
}

// The key i on a realm line says that the line has no state.
func TestTheDetailOfARealm(t *testing.T) {
	sim, _ := topScreen(t, serveHost(t, colorHost()), 100)
	wait(t, sim, "team")
	clickOn(t, sim, "team")
	rune_(sim, 'i')
	wait(t, sim, "this line has no state")
}

// A daemon's mark stands after its state, so that the words of the states
// line up in the column.
func TestADaemonsMarkStandsAfterItsState(t *testing.T) {
	for _, c := range []struct {
		l    line
		want string
	}{
		{line{mark: "↻", state: "running", stateText: "run"}, "run ↻"},
		{line{mark: "◷", state: "running", stateText: "run"}, "run ◷"},
		{line{mark: "◷", state: "waiting", stateText: "13d"}, "13d ◷"},
		{line{mark: "◷", state: "waiting", stateText: "never"}, "never ◷"},
		{line{mark: "↻", state: "stopped", stateText: "stop"}, "stop ↻"},
		{line{state: "running", stateText: "run"}, "run"},
		{line{}, "-"},
	} {
		if got := stateOf(c.l); got != c.want {
			t.Errorf("%+v: the state is %q, want %q", c.l, got, c.want)
		}
	}
}
