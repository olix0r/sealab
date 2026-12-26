package top

import (
	"slices"
	"strconv"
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

// The column NET holds the mark of a network for a task and a daemon with one,
// and is blank for one with none.
func TestTheTreeNamesTheNetworkOfALine(t *testing.T) {
	sim, _ := topScreen(t, serveHost(t, netHost()), 140)
	for name, want := range map[string]string{
		"tttt0001   on":   "⇄",
		"tttt0002   off":  "",
		"dddd0001   &bot": "⇄",
	} {
		wantNet(t, sim, name, want)
	}
}

// At each width of a terminal, each kind of line has its marks under the head
// NET, in the 3 cells of that head, with the column IMAGE and without it. A long
// word of a network takes no more.
func TestTheMarksStandUnderTheHeadNET(t *testing.T) {
	h := tetherHost()
	for _, add := range []struct {
		list *string
		at   string
		new  string
	}{
		{&h.realms, `{"realms":[`, `{"id":"rrrr0006","name":"solo"},{"id":"rrrr0007","name":"gear","devices":[{"device":"gpu","source":"nvidia.com/gpu=0"}]},`},
		{&h.tasks, `{"tasks":[`, `{"id":"tttt0010","realm":"gear","label":"long","state":"running","network":"abcdefghijklmnop","devices":["gpu"]},{"id":"tttt0011","realm":"gear","label":"none","state":"running"},`},
		{&h.tasks, `"daemons":[`, `{"id":"dddd0004","name":"only","realm":"solo","state":"waiting","tethered":true},{"id":"dddd0005","name":"idle","realm":"calm","state":"waiting"},`},
	} {
		*add.list = strings.Replace(*add.list, add.at, add.at+add.new, 1)
	}
	h.usage.Rows = append(h.usage.Rows, row("/rrrr9999/tttt9999", "big", 1, 1, 1, 1, 1, "2026-12-14T12:00:00Z"))
	// A pane of 66 cells has NET and no IMAGE.
	for _, width := range []int{66, 80, 120, 160} {
		sim := sized(t, serveHost(t, h), width, 40)
		// The columns are narrow, and all fit, until the screen holds what
		// widens them: a task, a daemon and the line removed of the usage.
		wait(t, sim, "tttt0010   long")
		wait(t, sim, "dddd0005   &idle")
		wait(t, sim, "removed")
		if head := wait(t, sim, "STATE", "NET"); strings.Contains(head, "IMAGE") != (width > 66) {
			t.Errorf("at %d cells the head is %q", width, head)
		}
		for name, want := range map[string]string{
			rootRow:              "",
			"removed":            "",
			"rrrr0001 models/":   "⇢",
			"rrrr0002 wired/":    "⇄",
			"rrrr0003 both/":     "⇄⇢",
			"rrrr0004 calm/":     "",
			"rrrr0007 gear/":     "",
			"rrrr0005 lab#lead":  "⇢",
			"rrrr0006 solo&only": "⇢",
			"tttt0001   tied":    "⇢",
			"tttt0002   named":   "⇄",
			"tttt0003   bare":    "",
			"tttt0004   netted":  "⇄",
			"tttt0010   long":    "⇄",
			"tttt0011   none":    "",
			"dddd0001   &waits":  "⇢",
			"dddd0002   &nets":   "⇄",
			"dddd0003   &runs":   "⇢",
			"dddd0005   &idle":   "",
		} {
			wantNet(t, sim, name, want)
		}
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
	// A line and the head are two reads of the screen. The columns are narrow
	// until the screen holds what widens them: a task and a daemon.
	wait(t, sim, "tttt0001   on")
	wait(t, sim, "dddd0001   &bot")
	for _, name := range []string{"rrrr0001 team/", "rrrr0002 calm/", rootRow} {
		glyph := ""
		if strings.Contains(name, "team") {
			glyph = "⇄"
		}
		line := wait(t, sim, name)
		_, rest, _ := strings.Cut(line, name)
		if got := strings.Fields(rest); len(got) < 2 || got[0] != "-" || strings.Contains(rest, "inet") {
			t.Errorf("the line of %s is %q", name, line)
		}
		head := wait(t, sim, "IMAGE", "NET")
		under := func(from, to string) string {
			cells := func(name string) int { return len([]rune(head[:strings.Index(head, name)])) }
			return strings.TrimSpace(string([]rune(line)[cells(from):cells(to)]))
		}
		if image := under("IMAGE", "NET"); image != "" {
			t.Errorf("the line of %s has %q under IMAGE", name, image)
		}
		if net := under("NET", "DEV"); !strings.HasPrefix(net, glyph) || strings.Contains(net, "⇄") != (glyph != "") {
			t.Errorf("the line of %s has %q under NET, want %q", name, net, glyph)
		}
	}
}

// wantCells waits until the line of name has the cells want right after its
// name: the state, the image and the network.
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

// wantNet waits until the 3 cells under the head NET on the line of name hold
// want and no other thing.
func wantNet(t *testing.T, sim tcell.SimulationScreen, name, want string) {
	t.Helper()
	waitFor(t, name+" with "+strconv.Quote(want)+" under NET", func() bool {
		at := -1
		for _, l := range text(sim) {
			if i := strings.Index(l, " NET "); at < 0 && i >= 0 && strings.Contains(l, "STATE") {
				at = len([]rune(l[:i])) + 1
			} else if at >= 0 && strings.Contains(l, name) {
				return strings.TrimSpace(string([]rune(l)[at:at+3])) == want
			}
		}
		return false
	})
}

// The key i names the networks of a realm, and the network of a task and of a
// daemon after its state.
func TestTheDetailNamesTheNetwork(t *testing.T) {
	for line, want := range map[string]string{
		"rrrr0001 team":   "networks db, inet",
		"tttt0001   on":   "running, network inet",
		"dddd0001   &bot": "stopped, network inet",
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
