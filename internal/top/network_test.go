package top

import (
	"strings"
	"testing"
)

// netHost is a host with a realm that holds a network, and in it a task and a
// daemon on the network and a task on none, and a realm that holds none.
func netHost() *host {
	h := colorHost()
	h.realms = `{"realms":[{"id":"rrrr0001","name":"team","networks":[{"network":"db","source":"backend"},{"network":"inet","source":"pasta"}]},{"id":"rrrr0002","name":"calm"}]}`
	h.tasks = `{"tasks":[{"id":"tttt0001","realm":"team","label":"on","state":"running","network":"inet"},{"id":"tttt0002","realm":"team","label":"off","state":"running"}],
	 "daemons":[{"id":"dddd0001","name":"bot","realm":"team","state":"stopped","network":"inet"}]}`
	return h
}

// The mark of a network stands after the state of each line that has one, and
// after a daemon's own mark, and on no other line.
func TestTheTreeMarksWhatHasANetwork(t *testing.T) {
	sim, _ := topScreen(t, serveHost(t, netHost()), 140)
	wait(t, sim, "tttt0001   on", "run ⇄")
	wait(t, sim, "dddd0001   bot", "stop ↻⇄")
	wait(t, sim, "rrrr0001 team", "- ⇄")
	for _, name := range []string{"tttt0002   off", "rrrr0002 calm"} {
		wait(t, sim, name)
		for _, l := range text(sim) {
			if strings.Contains(l, name) && strings.Contains(l, "⇄") {
				t.Errorf("a line with no network has the mark: %q", l)
			}
		}
	}
	// A column of the longest state holds both marks.
	if got := cell(stateOf(line{mark: "◷⇄", stateText: "never"}), maxTreeState); got != "never ◷⇄" {
		t.Errorf("the cell is %q", got)
	}
}

// The key i names the networks of a realm, and the network of a task and of a
// daemon after its state.
func TestTheDetailNamesTheNetwork(t *testing.T) {
	for line, want := range map[string]string{
		"rrrr0001 team":  "networks db, inet",
		"tttt0001   on":  "running, network inet",
		"dddd0001   bot": "stopped, network inet",
	} {
		sim, _ := topScreen(t, serveHost(t, netHost()), 140)
		wait(t, sim, line)
		clickOn(t, sim, line)
		rune_(sim, 'i')
		wait(t, sim, want)
	}
}

// The view of a task names its network, and that of a task with none has no
// such row.
func TestTheViewOfATaskNamesItsNetwork(t *testing.T) {
	for network, want := range map[string]int{"inet": 1, "": 0} {
		rows := 0
		for _, r := range (&taskShow{Image: "i", State: "running", Network: network}).head("tttt0001").rows {
			if r[0] == "network" && r[1] == "inet" {
				rows++
			}
		}
		if rows != want {
			t.Errorf("network %q: %d rows, want %d", network, rows, want)
		}
	}
}
