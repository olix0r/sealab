package top

import (
	"reflect"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"

	"tangled.org/olix0r.net/sealab/internal/rex"
	"tangled.org/olix0r.net/sealab/internal/rex/rextest"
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
	if want := "team| dddd0001|  tttt0001| tttt0002|/"; strings.Join(got, "|") != want {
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
	total := line{kind: totalLine, name: "/", key: "total"}
	daemon := func(state string) line {
		return line{kind: daemonLine, depth: 1, name: "live", state: state, key: "daemon live"}
	}
	for _, state := range []string{"running", "waiting", "stopped"} {
		if daemon(state).ended() {
			t.Errorf("a daemon in the state %q has ended", state)
		}
		lines := []line{realm, daemon(state), tl(2, "a", "exited"), total}
		if got := names(withoutEnded(lines, "")); got != "team live /" {
			t.Errorf("a daemon that is %s: the lines are %q, want the daemon without its ended task", state, got)
		}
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
		{"double click", func(sim tcell.SimulationScreen) { doubleClickWith(t, sim, "dddd0001   &bot", tcell.ModNone) }, rex.View{Kind: rex.Task, ID: "tttt0002"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := rextest.New(t, "")
			socket := serveHost(t, daemonOpenHost())
			sim, _ := screen(t, socket, WithRex(stubRex(t, s, socket)))
			wait(t, sim, "dddd0001   &bot")
			if strings.Contains(strings.Join(text(sim), "\n"), "tttt0002") {
				t.Fatal("the tasks that ended are shown")
			}
			clickOn(t, sim, "dddd0001   &bot")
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
	wait(t, sim, "dddd0001   &bot")
	clickOn(t, sim, "dddd0001   &bot")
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
	wait(t, sim, "dddd0002   &idle")
	clickOn(t, sim, "dddd0002   &idle")
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "this daemon has no task to open")
	if n := len(s.Calls()); n != 0 {
		t.Errorf("rex got %d calls", n)
	}
}
