package top

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/gdamore/tcell/v2"

	"sealab/internal/rex"
)

// holdRealm is the answer of Show for a realm that holds six services, a
// volume, two images, two variables and a daemon.
func holdRealm(id string) (int, string) {
	return 200, `{"id":"` + id + `","name":"team",
	"services":[
	 {"name":"alpha.read","protocol":"p/v1","source":"host"},
	 {"name":"bravo","protocol":"p/v1","to":"team/bravo"},
	 {"name":"charlie","source":"host"},
	 {"name":"delta","protocol":"p/v1","source":"host"},
	 {"name":"echo","protocol":"p/v1","source":"host"},
	 {"name":"foxtrot","protocol":"p/v1","source":"host"}],
	"volumes":[{"name":"data","path":"/vol/data","mode":"rw","source":"data0"}],
	"images":[{"image":"base","source":"docker.io/library/ubuntu:24.04"},{"image":"claude","source":"ghcr.io/x/claude"}],
	"env":{"TOKEN":"s3cret-value","HOME_DIR":"/home/x"},
	"daemons":[{"name":"web","state":"running","cron":"*/5 * * * *","serve":["web.api","web.ui"]}]}`
}

// holdScreen runs the view of the realm that holdRealm answers for.
func holdScreen(t *testing.T, show func(string) (int, string), width, height int) tcell.SimulationScreen {
	t.Helper()
	h := teamHost()
	h.realmShow = show
	sim, _ := sizedView(t, serveHost(t, h), rex.View{Kind: rex.Realm, ID: "rrrr0001"}, width, height)
	return sim
}

// isSelected says that the first cell of the first row that holds x is
// reversed.
func isSelected(sim tcell.SimulationScreen, x string) bool {
	for y, l := range text(sim) {
		if i := strings.Index(l, x); i >= 0 {
			cells, w, _ := sim.GetContents()
			lock := sim.(sync.Locker)
			lock.Lock()
			defer lock.Unlock()
			_, _, attr := cells[y*w+len([]rune(l[:i]))].Style.Decompose()
			return attr&tcell.AttrReverse != 0
		}
	}
	return false
}

// presses presses key n times.
func presses(sim tcell.SimulationScreen, k tcell.Key, n int) {
	for range n {
		key(sim, k, 0)
	}
}

func TestAFoldedSectionHasItsCountAndTheNamesThatFit(t *testing.T) {
	names := []string{"anthropic", "bsky.read", "git", "openai"}
	for _, c := range []struct {
		word  string
		names []string
		width int
		want  string
	}{
		{"services", names, 100, "services 4  anthropic, bsky.read, git, openai"},
		{"services", names, 45, "services 4  anthropic, bsky.read, git, openai"},
		{"services", names, 36, "services 4  anthropic, bsky.read, …"},
		{"services", names, 20, "services 4  …"},
		{"volumes", nil, 40, "volumes 0"},
	} {
		if got := foldedLine(c.word, c.names, c.width); got != c.want {
			t.Errorf("foldedLine(%q, %q, %d) = %q, want %q", c.word, c.names, c.width, got, c.want)
		}
	}
}

func TestTheUpperPartOfARealmFoldsEachSectionToOneLine(t *testing.T) {
	sim := holdScreen(t, holdRealm, 100, 30)
	wait(t, sim, "services 6  alpha.read, bravo, charlie, delta, echo, foxtrot")
	wait(t, sim, "volumes 1  data")
	wait(t, sim, "images 2  base, claude")
	wait(t, sim, "variables 2  HOME_DIR, TOKEN")
	wait(t, sim, "daemons 1  web")
	// Folded, no section shows a member's line or a variable's value.
	for _, x := range []string{"/vol/data", "ubuntu", "p/v1", "s3cret-value", "/home/x", "web.api"} {
		screenLacks(t, sim, x)
	}
	// A narrow pane shows the names that fit, and ends with the cut.
	narrow := holdScreen(t, holdRealm, 40, 30)
	wait(t, narrow, "services 6  alpha.read, bravo, …")
}

func TestASmallPaneShowsNoSections(t *testing.T) {
	sim := holdScreen(t, holdRealm, 100, 20)
	wait(t, sim, "team")
	screenLacks(t, sim, "services 6")
}

// Right on a section shows a line for each member, with the columns of the
// member, and a variable has its name alone.
func TestAnOpenSectionHasALineForEachMember(t *testing.T) {
	for _, c := range []struct {
		name  string
		downs int
		want  []string
	}{
		{"services", 0, []string{"alpha.read  p/v1  host", "bravo  p/v1  team/bravo", "charlie  -  host"}},
		{"volumes", 1, []string{"data  /vol/data  rw  data0"}},
		{"images", 2, []string{"base  docker.io/library/ubuntu:24.04", "claude  ghcr.io/x/claude"}},
		{"variables", 3, []string{"HOME_DIR", "TOKEN"}},
		{"daemons", 4, []string{"web  running  */5 * * * *  web.api, web.ui"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			sim := holdScreen(t, holdRealm, 100, 30)
			wait(t, sim, c.name)
			key(sim, tcell.KeyTab, 0)
			presses(sim, tcell.KeyDown, c.downs)
			key(sim, tcell.KeyRight, 0)
			for _, w := range c.want {
				wait(t, sim, "  "+w)
			}
			screenLacks(t, sim, "s3cret-value")
			screenLacks(t, sim, "/home/x")
		})
	}
}

// Enter opens a section as Right does, and one section is open at a time.
func TestOneSectionIsOpenAtATime(t *testing.T) {
	sim := holdScreen(t, holdRealm, 100, 30)
	wait(t, sim, "services 6")
	key(sim, tcell.KeyTab, 0)
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "  bravo  p/v1  team/bravo")
	presses(sim, tcell.KeyDown, 7)
	selected(t, sim, "volumes 1")
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "  data  /vol/data  rw  data0")
	wait(t, sim, "services 6  alpha.read, bravo")
	screenLacks(t, sim, "  bravo  p/v1")
}

// Left folds the open section and selects its line.
func TestLeftFoldsTheOpenSection(t *testing.T) {
	sim := holdScreen(t, holdRealm, 100, 30)
	wait(t, sim, "services 6")
	key(sim, tcell.KeyTab, 0)
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "  bravo  p/v1  team/bravo")
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyLeft, 0)
	wait(t, sim, "services 6  alpha.read, bravo")
	screenLacks(t, sim, "  bravo  p/v1")
	selected(t, sim, "services 6")
}

func manyServices(id string) (int, string) {
	var b strings.Builder
	for i := range 40 {
		fmt.Fprintf(&b, `{"name":"svc-%02d","protocol":"p","source":"host"},`, i)
	}
	return 200, `{"id":"` + id + `","name":"team","services":[` + strings.TrimSuffix(b.String(), ",") + `]}`
}

// An open section takes half of the rows with its own line, and scrolls.
func TestAnOpenSectionTakesHalfTheRowsAndScrolls(t *testing.T) {
	members := func(sim tcell.SimulationScreen) (n int) {
		for _, l := range text(sim) {
			if strings.Contains(l, "  svc-") && strings.Contains(l, "  p  host") {
				n++
			}
		}
		return n
	}
	sim := holdScreen(t, manyServices, 100, 30)
	wait(t, sim, "services 40")
	key(sim, tcell.KeyTab, 0)
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "  svc-00  p  host")
	if n := members(sim); n != 14 {
		t.Errorf("the open section shows %d members at 30 rows, want 14", n)
	}
	wait(t, sim, "  svc-13  p  host")
	screenLacks(t, sim, "  svc-14  p  host")
	presses(sim, tcell.KeyDown, 21)
	wait(t, sim, "  svc-20  p  host")
	selected(t, sim, "svc-20")
	screenLacks(t, sim, "  svc-00  p  host")
	if n := members(sim); n != 14 {
		t.Errorf("the scrolled section shows %d members, want 14", n)
	}
	// The sections below it keep their lines.
	wait(t, sim, "volumes 0")
	key(sim, tcell.KeyHome, 0)
	wait(t, sim, "  svc-00  p  host")
	selected(t, sim, "services 40")
}

// Tab moves the selection between the sections and the traces: the keys of
// the bar and the reversed line follow it, and a Down moves one of the two.
func TestTabMovesTheSelectionBetweenTheSectionsAndTheTraces(t *testing.T) {
	sim := holdScreen(t, holdRealm, 110, 30)
	wait(t, sim, "services 6")
	if isSelected(sim, "services 6") {
		t.Errorf("the sections show a selection before Tab")
	}
	key(sim, tcell.KeyTab, 0)
	selected(t, sim, "services 6")
	wantTaken(t, sim, "q Quit  ←→ Fold  ⏎ Open")
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "volumes 1")
	key(sim, tcell.KeyTab, 0)
	waitFor(t, "no selection in the sections", func() bool { return !isSelected(sim, "volumes 1") })
	waitFor(t, "the keys of the tree", func() bool { return strings.HasPrefix(lastRow(sim), realmKeysText) })
}

// A pane that shrinks below the rows for the sections while they hold the
// focus gives the focus to the traces at the next key, and Tab then moves it
// back when the pane grows.
func TestAShrinkingPaneTakesTheFocusFromTheSections(t *testing.T) {
	sim := holdScreen(t, holdRealm, 100, 30)
	wait(t, sim, "services 6")
	key(sim, tcell.KeyTab, 0)
	selected(t, sim, "services 6")
	sim.SetSize(100, 20)
	sim.PostEvent(tcell.NewEventResize(100, 20))
	waitFor(t, "the small pane", func() bool { return !strings.Contains(strings.Join(text(sim), "\n"), "services 6") })
	key(sim, tcell.KeyDown, 0)
	sim.SetSize(100, 30)
	sim.PostEvent(tcell.NewEventResize(100, 30))
	wait(t, sim, "services 6")
	if isSelected(sim, "services 6") {
		t.Errorf("the sections kept the focus through the shrink")
	}
	key(sim, tcell.KeyTab, 0)
	selected(t, sim, "services 6")
}
