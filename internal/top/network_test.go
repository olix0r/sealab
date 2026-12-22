package top

import (
	"slices"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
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

// The column NET holds the word of the network of a task and of a daemon, the
// words of the networks that a realm holds, and "-" for a line with none.
func TestTheTreeNamesTheNetworkOfALine(t *testing.T) {
	sim, _ := topScreen(t, serveHost(t, netHost()), 140)
	for name, want := range map[string][]string{
		"tttt0001   on":  {"run", "task", "inet"},
		"tttt0002   off": {"run", "task", "-"},
		"dddd0001   bot": {"stop", "daemon", "inet"},
		"rrrr0001 team":  {"-", "-", "db,inet"},
		"rrrr0002 calm":  {"-", "-", "-"},
		"TOTAL":          {"-", "-", "-"},
	} {
		wantCells(t, sim, name, want...)
	}
}

// wantCells waits until the line of name has the cells want right after its
// name: the state, the kind and the network.
func wantCells(t *testing.T, sim tcell.SimulationScreen, name string, want ...string) {
	t.Helper()
	waitFor(t, name+" with the cells "+strings.Join(want, " "), func() bool {
		for _, l := range text(sim) {
			if _, rest, ok := strings.Cut(l, name); ok {
				got := strings.Fields(rest)
				return len(got) >= len(want) && slices.Equal(got[:len(want)], want)
			}
		}
		return false
	})
}

// A realm with many networks does not push the other columns away.
func TestTheColumnOfTheNetworkIsBounded(t *testing.T) {
	h := netHost()
	h.realms = `{"realms":[{"id":"rrrr0001","name":"team","networks":[{"network":"abcdefgh"},{"network":"ijklmnop"},{"network":"qrstuvwx"}]}]}`
	sim, _ := topScreen(t, serveHost(t, h), 140)
	wantCells(t, sim, "rrrr0001 team", "-", "-", "abcdefgh,ij…")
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

// The line of the realm that the tree starts at names the networks of the realm.
func TestTheTopLineOfARealmNamesItsNetworks(t *testing.T) {
	l := line{kind: topLine, name: "team", network: "db,inet"}
	if got := l.kindOf() + " " + l.networkOf(); got != "- db,inet" {
		t.Errorf("the cells are %q", got)
	}
}
