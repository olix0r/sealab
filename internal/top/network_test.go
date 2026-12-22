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

// The column NET holds the word of the network of a task and of a daemon, and
// "-" for one with none.
func TestTheTreeNamesTheNetworkOfALine(t *testing.T) {
	sim, _ := topScreen(t, serveHost(t, netHost()), 140)
	for name, want := range map[string][]string{
		"tttt0001   on":  {"run", "-", "task", "inet"},
		"tttt0002   off": {"run", "-", "task", "-"},
		"dddd0001   bot": {"stop", "-", "daemon", "inet"},
	} {
		wantCells(t, sim, name, want...)
	}
}

// The cell of IMAGE is blank for a line of a realm, and that of NET too when the
// realm holds no network: it has the glyph of a network when the realm holds
// one. Both are blank for the line /, and for the task that the view runs in.
func TestALineThatRunsNoImageHasABlankNetworkAndImage(t *testing.T) {
	for _, l := range []line{{kind: realmLine}, {kind: topLine}, {kind: totalLine}, {kind: removedLine}, {kind: taskLine, key: "self"}} {
		if net, image := l.networkOf(), l.imageOf(); net != "" || image != "" {
			t.Errorf("the line %+v has the network %q and the image %q", l, net, image)
		}
	}
	sim, _ := topScreen(t, serveHost(t, netHost()), 140)
	for _, name := range []string{"rrrr0001 team", "rrrr0002 calm", rootRow} {
		glyph := ""
		if strings.Contains(name, "team") {
			glyph = "⇄"
		}
		line := wait(t, sim, name)
		_, rest, _ := strings.Cut(line, name)
		if got := strings.Fields(rest); len(got) < 3 || got[0] != "-" || got[1] != "realm" || strings.Contains(rest, "inet") {
			t.Errorf("the line of %s is %q", name, line)
		}
		head := wait(t, sim, "IMAGE", "KIND", "NET")
		under := func(from, to string) string {
			cells := func(name string) int { return len([]rune(head[:strings.Index(head, name)])) }
			return strings.TrimSpace(string([]rune(line)[cells(from):cells(to)]))
		}
		if image, kind := under("IMAGE", "KIND"), under("KIND", "NET"); image != "" || kind != "realm" {
			t.Errorf("the line of %s has %q under IMAGE and %q under KIND", name, image, kind)
		}
		if net := under("NET", "DEV"); !strings.HasPrefix(net, glyph) || strings.Contains(net, "⇄") != (glyph != "") {
			t.Errorf("the line of %s has %q under NET, want %q", name, net, glyph)
		}
	}
}

// wantCells waits until the line of name has the cells want right after its
// name: the state, the image, the kind and the network.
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

// A long word of a network does not push the other columns away.
func TestTheColumnOfTheNetworkIsBounded(t *testing.T) {
	h := netHost()
	h.tasks = `{"tasks":[{"id":"tttt0001","realm":"team","label":"on","state":"running","network":"abcdefghijklmnop"},{"id":"tttt0002","realm":"team","label":"off","state":"running"}]}`
	sim, _ := topScreen(t, serveHost(t, h), 140)
	wantCells(t, sim, "tttt0001   on", "run", "-", "task", "abcdefghijk…")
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
