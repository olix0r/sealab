package top

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"sealab/internal/rex"
)

// holdRealm is the answer of Show for a realm that holds six services, a
// volume, two images, a network, a device, two variables and a daemon.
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
	"networks":[{"network":"inet","source":"pasta"}],
	"devices":[{"device":"gpu","source":"nvidia.com/gpu=0"}],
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
		head  string
		names []string
		width int
		want  string
	}{
		{"services 4", names, 100, "services 4  anthropic, bsky.read, git, openai"},
		{"services 4", names, 45, "services 4  anthropic, bsky.read, git, openai"},
		{"services 4", names, 36, "services 4  anthropic, bsky.read, …"},
		{"services 4", names, 20, "services 4  …"},
		{"volumes 0", nil, 40, "volumes 0"},
	} {
		if got := foldedLine(c.head, c.names, c.width); got != c.want {
			t.Errorf("foldedLine(%q, %q, %d) = %q, want %q", c.head, c.names, c.width, got, c.want)
		}
	}
}

func TestTheUpperPartOfARealmFoldsEachSectionToOneLine(t *testing.T) {
	sim := holdScreen(t, holdRealm, 100, 30)
	wait(t, sim, "services  6  alpha.read, bravo, charlie, delta, echo, foxtrot")
	wait(t, sim, "volumes   1  data")
	wait(t, sim, "images    2  base, claude")
	wait(t, sim, "networks  1  inet")
	wait(t, sim, "devices   1  gpu")
	wait(t, sim, "variables 2  HOME_DIR, TOKEN")
	wait(t, sim, "daemons   1  web")
	// Folded, no section shows a member's line or a variable's value.
	for _, x := range []string{"/vol/data", "ubuntu", "p/v1", "s3cret-value", "/home/x", "web.api"} {
		screenLacks(t, sim, x)
	}
	// A narrow pane shows the names that fit, and ends with the cut.
	narrow := holdScreen(t, holdRealm, 40, 30)
	wait(t, narrow, "services  6  alpha.read, bravo, …")
}

func TestASmallPaneShowsNoSections(t *testing.T) {
	sim := holdScreen(t, holdRealm, 100, 20)
	wait(t, sim, "team")
	screenLacks(t, sim, "services  6")
}

// Right on a section shows a line for each member, with the columns of the
// member, and a variable has its name alone.
func TestAnOpenSectionHasALineForEachMember(t *testing.T) {
	for _, c := range []struct {
		name  string
		downs int
		want  []string
	}{
		{"services", 0, []string{"alpha.read  p/v1  host", "bravo       p/v1  team/bravo", "charlie     -     host"}},
		{"volumes", 1, []string{"data  /vol/data  rw  data0"}},
		{"images", 2, []string{"base    docker.io/library/ubuntu:24.04", "claude  ghcr.io/x/claude"}},
		{"networks", 3, []string{"inet  pasta"}},
		{"devices", 4, []string{"gpu  nvidia.com/gpu=0"}},
		{"variables", 5, []string{"HOME_DIR", "TOKEN"}},
		{"daemons", 6, []string{"web  running  */5 * * * *  web.api, web.ui"}},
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

// The members of an open section stand in columns: each cell starts where the
// same cell of every other member of the section starts.
func TestTheMembersOfAnOpenSectionStandInColumns(t *testing.T) {
	sim := holdScreen(t, holdRealm, 100, 30)
	wait(t, sim, "services")
	key(sim, tcell.KeyTab, 0)
	key(sim, tcell.KeyRight, 0)
	at := map[string]int{}
	for _, row := range [][]string{{"alpha.read", "p/v1", "host"}, {"bravo", "p/v1", "team/bravo"}, {"charlie", "-", "host"}} {
		l := wait(t, sim, "  "+row[0]+" ")
		start := strings.Index(l, "  "+row[0]+" ") + 2
		for i, c := range row {
			x := start + strings.Index(l[start:], c)
			start = x + len(c)
			if i == 0 {
				continue
			}
			if first, ok := at[fmt.Sprint(i)]; ok && first != x {
				t.Errorf("the cell %d of %s starts at %d, and of the first member at %d:\n%s", i, row[0], x, first, l)
			} else if !ok {
				at[fmt.Sprint(i)] = x
			}
		}
	}
}

// A column is as wide as its widest cell in the whole section, measured as the
// screen shows it: a wide character takes two cells, a control character
// shows as "?", and a member with fewer cells ends early.
func TestAColumnIsAsWideAsItsWidestCellAsTheScreenShowsIt(t *testing.T) {
	s := newHoldSection("services", []holdRow{
		{"a", []string{"a", "p", "host"}, ""},
		{"日本", []string{"日本", "-", "host"}, ""},
		{"b\tc", []string{"b\tc", "p/v1", "x"}, ""},
		{"d", []string{"d"}, ""},
		{"e", []string{"e", "", "z"}, ""},
	})
	for i, want := range []string{
		"a     p     host",
		"日本  -     host",
		"b?c   p/v1  x",
		"d",
		"e           z",
	} {
		if got := s.line(i); got != want {
			t.Errorf("line(%d) = %q, want %q", i, got, want)
		}
	}
}

// The heads of the sections' lines pad each word by its width on the screen.
func TestTheHeadsOfTheSectionsStartTheirCountsInOneColumn(t *testing.T) {
	got := sectionHeads([]holdSection{{word: "ab"}, {word: "日本", rows: make([]holdRow, 12)}, {word: "abcde", rows: make([]holdRow, 3)}})
	if want := []string{"ab     0", "日本  12", "abcde  3"}; !slices.Equal(got, want) {
		t.Errorf("sectionHeads = %q, want %q", got, want)
	}
}

// A member below the pane widens its column, and the columns stay put while
// the section scrolls to it.
func TestTheColumnsOfAnOpenSectionStayPutWhileItScrolls(t *testing.T) {
	wide := func(id string) (int, string) {
		var b strings.Builder
		for i := range 39 {
			fmt.Fprintf(&b, `{"name":"svc-%02d","protocol":"p","source":"host"},`, i)
		}
		b.WriteString(`{"name":"svc-39-of-a-long-name","protocol":"p","source":"host"}`)
		return 200, `{"id":"` + id + `","name":"team","services":[` + b.String() + `]}`
	}
	sim := holdScreen(t, wide, 100, 30)
	wait(t, sim, "services  40")
	key(sim, tcell.KeyTab, 0)
	key(sim, tcell.KeyRight, 0)
	top := wait(t, sim, "  svc-00 ", "  p  host")
	presses(sim, tcell.KeyDown, 40)
	end := wait(t, sim, "  svc-39-of-a-long-name  p  host")
	if a, b := strings.Index(top, "  p  host"), strings.Index(end, "  p  host"); a != b {
		t.Errorf("the protocol of svc-00 starts at %d, and of svc-39 at %d:\n%s\n%s", a, b, top, end)
	}
}

// Enter opens a section as Right does, and one section is open at a time.
func TestOneSectionIsOpenAtATime(t *testing.T) {
	sim := holdScreen(t, holdRealm, 100, 30)
	wait(t, sim, "services  6")
	key(sim, tcell.KeyTab, 0)
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "  bravo       p/v1  team/bravo")
	presses(sim, tcell.KeyDown, 7)
	selected(t, sim, "volumes   1")
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "  data  /vol/data  rw  data0")
	wait(t, sim, "services  6  alpha.read, bravo")
	screenLacks(t, sim, "  bravo       p/v1")
}

// Left folds the open section and selects its line.
func TestLeftFoldsTheOpenSection(t *testing.T) {
	sim := holdScreen(t, holdRealm, 100, 30)
	wait(t, sim, "services  6")
	key(sim, tcell.KeyTab, 0)
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "  bravo       p/v1  team/bravo")
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyLeft, 0)
	wait(t, sim, "services  6  alpha.read, bravo")
	screenLacks(t, sim, "  bravo       p/v1")
	selected(t, sim, "services  6")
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
	wait(t, sim, "services  40")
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
	wait(t, sim, "volumes    0")
	key(sim, tcell.KeyHome, 0)
	wait(t, sim, "  svc-00  p  host")
	selected(t, sim, "services  40")
}

// Tab moves the selection between the sections and the traces: the keys of
// the bar and the reversed line follow it, and a Down moves one of the two.
func TestTabMovesTheSelectionBetweenTheSectionsAndTheTraces(t *testing.T) {
	sim := holdScreen(t, holdRealm, 110, 30)
	wait(t, sim, "services  6")
	if isSelected(sim, "services  6") {
		t.Errorf("the sections show a selection before Tab")
	}
	key(sim, tcell.KeyTab, 0)
	selected(t, sim, "services  6")
	wantTaken(t, sim, "q Quit  ←→ Fold  ⏎ Open")
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "volumes   1")
	key(sim, tcell.KeyTab, 0)
	waitFor(t, "no selection in the sections", func() bool { return !isSelected(sim, "volumes   1") })
	waitFor(t, "the keys of the tree", func() bool { return strings.HasPrefix(lastRow(sim), realmKeysText) })
}

// A pane that shrinks below the rows for the sections while they hold the
// focus gives the focus to the traces at the next key, and Tab then moves it
// back when the pane grows.
func TestAShrinkingPaneTakesTheFocusFromTheSections(t *testing.T) {
	sim := holdScreen(t, holdRealm, 100, 30)
	wait(t, sim, "services  6")
	key(sim, tcell.KeyTab, 0)
	selected(t, sim, "services  6")
	sim.SetSize(100, 20)
	sim.PostEvent(tcell.NewEventResize(100, 20))
	// SetSize blanks the screen, so an absent line alone does not say that the
	// small pane is drawn.
	waitFor(t, "the small pane", func() bool {
		lines := text(sim)
		return strings.Contains(lines[len(lines)-1], "q Quit") && !strings.Contains(strings.Join(lines, "\n"), "services  6")
	})
	key(sim, tcell.KeyDown, 0)
	// SetSize acts at once and the key waits its turn, and nothing on the
	// screen says that the key was taken.
	time.Sleep(100 * time.Millisecond)
	sim.SetSize(100, 30)
	sim.PostEvent(tcell.NewEventResize(100, 30))
	wait(t, sim, "services  6")
	if isSelected(sim, "services  6") {
		t.Errorf("the sections kept the focus through the shrink")
	}
	key(sim, tcell.KeyTab, 0)
	selected(t, sim, "services  6")
}

// rootShow is the answer of Show with no realm on the host: the root has no
// id, no name, no limit, no variable and no daemon, and a volume of the host
// has its source alone.
func rootShow(id string) (int, string) {
	if id != "" {
		return holdRealm(id)
	}
	return 200, `{"services":[
	 {"name":"alpha.read","protocol":"p/v1","source":"team/alpha.read"},
	 {"name":"sealab.realm","protocol":"r/v1"}],
	"volumes":[{"source":"main.gomod"}],
	"images":[{"image":"base","source":"localhost/base:dev"}],
	"networks":[{"network":"inet","source":"pasta"}],
	"devices":[{"device":"gpu","source":"nvidia.com/gpu=0"}]}`
}

// The view of the root is the view of a realm: the path "/", the realms
// directly below it, the memory of the host's realms, and what the root holds.
func TestTheViewOfTheRootShowsWhatTheRootHolds(t *testing.T) {
	h := teamHost()
	h.realmShow = rootShow
	sim := hostScreen(t, h, 100, 30)
	wait(t, sim, "realm   /")
	below := wait(t, sim, "below   ")
	if !strings.Contains(below, "team") || strings.Contains(below, "team/") {
		t.Errorf("the realms directly below the root: %q", below)
	}
	wait(t, sim, "usage   ")
	wait(t, sim, "services 2  alpha.read, sealab.realm")
	wait(t, sim, "volumes  1  main.gomod")
	wait(t, sim, "images   1  base")
	wait(t, sim, "networks 1  inet")
	wait(t, sim, "devices  1  gpu")
	// The root can hold no variable and no daemon.
	for _, x := range []string{"variables", "daemons", "every realm and task", " host "} {
		screenLacks(t, sim, x)
	}
	key(sim, tcell.KeyTab, 0)
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "  alpha.read    p/v1  team/alpha.read")
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "  main.gomod")
	screenLacks(t, sim, "main.gomod  -")
}

// Enter on a service of the root opens the view of the name at the root: the
// command has no --realm.
func TestEnterOnAServiceOfTheRootOpensItsView(t *testing.T) {
	h := teamHost()
	h.realmShow = rootShow
	sim, s, socket := withRex(t, h, rex.View{Kind: rex.Host})
	wait(t, sim, "services 2")
	key(sim, tcell.KeyTab, 0)
	key(sim, tcell.KeyRight, 0)
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyEnter, 0)
	callsAre(t, s, openView(socket, "below", ownBlock, rex.View{Kind: rex.Service, ID: "alpha.read"}))
}

// A Show that fails takes away neither the usage nor the traces, which come
// from the lists, and the view says the failure.
func TestTheViewOfTheRootKeepsItsUsageWhenShowFails(t *testing.T) {
	h := teamHost()
	h.realmShow = func(string) (int, string) { return 503, `{"code":"unavailable","message":"no names now"}` }
	sim := hostScreen(t, h, 100, 30)
	wait(t, sim, "realm   /")
	wait(t, sim, "usage   ")
	wait(t, sim, "failed  the last read failed", "no names now")
}
