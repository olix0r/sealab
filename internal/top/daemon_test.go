package top

import (
	"strings"
	"testing"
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
