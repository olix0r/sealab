package top

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"tangled.org/olix0r.net/sealab/internal/rex"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

// holdRealm is the answer of Show for a realm that holds six services, a
// volume, two images, a network, a tether, a device, an attribute, two variables
// and a daemon.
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
	"tethers":[{"name":"/llm","text":"out tls to api.example.com:443"}],
	"devices":[{"device":"gpu","source":"nvidia.com/gpu=0"}],
	"attrs":{"sealab.telemetry/facts":"enabled"},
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

// holdScreenBeforeSides is holdScreen with no read of the sides: a read of
// them fills the lines again, and would hide what the opening left wrong.
func holdScreenBeforeSides(t *testing.T, show func(string) (int, string), width, height int) tcell.SimulationScreen {
	t.Helper()
	h := teamHost()
	h.realmShow = show
	done := make(chan struct{})
	// The read of the sides starts with Show of the caller's own realm.
	h.before = func(_, path string, body []byte) {
		if path == "/sealab.realm/Show" && string(body) == "{}" {
			<-done
		}
	}
	socket := serveHost(t, h)
	t.Cleanup(func() { close(done) })
	sim, _ := sizedView(t, socket, rex.View{Kind: rex.Realm, ID: "rrrr0001"}, width, height)
	return sim
}

// readOnce makes each view that the test starts read once: a later read fills
// the lines again, and would hide what a key or the mouse left wrong.
func readOnce(t *testing.T) {
	old := pollEvery
	pollEvery = 10 * waitMost
	t.Cleanup(func() { pollEvery = old })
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
	wait(t, sim, "reaches    6  alpha.read, bravo, charlie, delta, echo, foxtrot")
	wait(t, sim, "volumes    1  data")
	wait(t, sim, "images     2  base, claude")
	wait(t, sim, "networks   1  inet")
	wait(t, sim, "tethers    1  /llm")
	wait(t, sim, "devices    1  gpu")
	wait(t, sim, "attributes 1  sealab.telemetry/facts")
	wait(t, sim, "variables  2  HOME_DIR, TOKEN")
	wait(t, sim, "daemons    1  web")
	// Folded, no section shows a member's line or a variable's value.
	for _, x := range []string{"/vol/data", "ubuntu", "p/v1", "s3cret-value", "/home/x", "web.api"} {
		screenLacks(t, sim, x)
	}
	// A narrow pane shows the names that fit, and ends with the cut.
	narrow := holdScreen(t, holdRealm, 40, 30)
	wait(t, narrow, "reaches    6  alpha.read, bravo, …")
}

// smallHolds are the keys of a small pane that shows what the realm holds.
const smallHolds = "q Quit  t Traces  ←→ Fold  ⏎ Open"

// teamTraceScreen runs the view of a realm that holds what holdRealm says and
// has one trace.
func teamTraceScreen(t *testing.T, width, height int) tcell.SimulationScreen {
	t.Helper()
	h := tracesHost(map[string][]readapi.Span{traceA: agentTrace(leadPath, 0, 1, true)})
	h.realmShow = holdRealm
	h.tasks = strings.Replace(fourTasks, `"id":"tttt0001"`, `"id":"tttt0001","trace_id":"`+traceA+`"`, 1)
	sim, _ := sizedView(t, serveHost(t, h), rex.View{Kind: rex.Realm, ID: "rrrr0001"}, width, height)
	return sim
}

// A small pane opens on what the realm holds, with the selection there, and
// says how many traces it does not show.
func TestASmallPaneShowsWhatTheRealmHolds(t *testing.T) {
	sim := teamTraceScreen(t, 100, 14)
	wait(t, sim, "reaches    6  alpha.read")
	wait(t, sim, "daemons    1  web")
	selected(t, sim, "reaches    6")
	wantBar(t, sim, 100, smallHolds, "1 trace")
	screenLacks(t, sim, " spans ")
	presses(sim, tcell.KeyDown, 2)
	selected(t, sim, "volumes    1")
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "  data  /vol/data  rw  data0")
}

// In a small pane t and Tab show the traces in the place of what the realm
// holds, and Esc and Tab give that back as it was. In the traces t opens one.
func TestInASmallPaneTShowsTheTracesAndEscGoesBack(t *testing.T) {
	sim := teamTraceScreen(t, 100, 14)
	wait(t, sim, "reaches    6")
	presses(sim, tcell.KeyDown, 2)
	selected(t, sim, "volumes    1")
	for _, c := range []struct {
		name      string
		out, back func()
	}{
		{"t and Esc", func() { rune_(sim, 't') }, func() { key(sim, tcell.KeyEscape, 0) }},
		{"Tab and Tab", func() { key(sim, tcell.KeyTab, 0) }, func() { key(sim, tcell.KeyTab, 0) }},
	} {
		c.out()
		wait(t, sim, " spans ")
		wait(t, sim, "team lead")
		wantBar(t, sim, 100, strings.Replace(realmKeysText, "q Quit  ", "q Quit  Esc Back  ", 1), "1 trace")
		screenLacks(t, sim, "reaches    6")
		c.back()
		wait(t, sim, "reaches    6")
		selected(t, sim, "volumes    1")
		wantBar(t, sim, 100, smallHolds, "1 trace")
	}
	rune_(sim, 't')
	wait(t, sim, "team lead")
	rune_(sim, 't')
	wait(t, sim, " trace "+traceA)
	key(sim, tcell.KeyEscape, 0)
	wait(t, sim, " spans ")
	key(sim, tcell.KeyEscape, 0)
	wait(t, sim, "reaches    6")
}

// The keys that act on a trace do nothing while a small pane hides the
// traces, and Esc in a view that nothing opened does nothing.
func TestASmallPaneThatHidesTheTracesActsOnNone(t *testing.T) {
	sim := teamTraceScreen(t, 100, 14)
	wantBar(t, sim, 100, smallHolds, "1 trace")
	// o and p open a view, which Esc closes: the screen is read before any Esc,
	// after a Down that shows that the pane took the key.
	for _, c := range []struct {
		r    rune
		next string
	}{{'o', "serves     0"}, {'p', "volumes    1"}} {
		rune_(sim, c.r)
		key(sim, tcell.KeyDown, 0)
		selected(t, sim, c.next)
		wantBar(t, sim, 100, smallHolds, "1 trace")
	}

	// n, N and Esc move or fold the selection of the tree: two traces, one of
	// them unfolded, show each of the three.
	traces, lines := jobs(1, false)
	traces[traceID] = driverTrace()
	h := realmHost(traces, append(lines, exportLine(dPath, otlpSpan(traceID, sid(2), otlp.TaskSpanName)))...)
	h.realmShow = rootShow
	sim = hostScreen(t, h, 140, 14)
	wait(t, sim, "2 traces")
	rune_(sim, 't')
	// The count holds a trace that has no line yet, and the line of job-0
	// comes above the driver's: a click before it can meet another line.
	wait(t, sim, "job-0")
	wait(t, sim, "driver-earlyanswer", "+12")
	clickOn(t, sim, "driver-earlyanswer")
	selected(t, sim, "driver-earlyanswer")
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "  worker", "+4")
	wait(t, sim, "  reviewer", "+4")
	before := text(sim)
	for _, c := range []struct {
		name  string
		press func()
	}{
		{"n", func() { rune_(sim, 'n') }},
		{"N", func() { rune_(sim, 'N') }},
		{"Esc", func() { key(sim, tcell.KeyEscape, 0) }},
	} {
		key(sim, tcell.KeyTab, 0)
		waitFor(t, "no traces", func() bool { return !strings.Contains(strings.Join(text(sim), "\n"), "driver-earlyanswer") })
		c.press()
		rune_(sim, 't')
		waitFor(t, "the traces as they were after "+c.name, func() bool { return reflect.DeepEqual(text(sim), before) })
		selected(t, sim, "driver-earlyanswer")
	}
}

// In a small pane of a view that another view opened, Esc in the traces gives
// back what the realm holds, and Esc there leaves the view.
func TestEscInASmallPaneLeavesAnOpenedViewFromWhatTheRealmHolds(t *testing.T) {
	h := teamHost()
	h.realmShow = holdRealm
	sim, _ := screen(t, serveHost(t, h))
	clickOn(t, sim, "tttt0001   lead")
	key(sim, tcell.KeyUp, 0)
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "reaches    6")
	sim.SetSize(140, 14)
	sim.PostEvent(tcell.NewEventResize(140, 14))
	opened := strings.Replace(smallHolds, "q Quit  ", "q Quit  Esc Back  ", 1)
	waitFor(t, "the keys of the small pane", func() bool { return strings.HasPrefix(lastRow(sim), opened) })
	rune_(sim, 't')
	waitFor(t, "the keys of the traces", func() bool { return strings.Contains(lastRow(sim), "nN Sibling") })
	key(sim, tcell.KeyEscape, 0)
	waitFor(t, "what the realm holds again", func() bool { return strings.HasPrefix(lastRow(sim), opened) })
	key(sim, tcell.KeyEscape, 0)
	wait(t, sim, "realms and tasks")
}

// Ctrl-C ends a view while the selection is in what the realm holds: in a
// small pane, and in a large one after Tab.
func TestCtrlCEndsTheViewFromWhatTheRealmHolds(t *testing.T) {
	for _, height := range []int{14, 30} {
		t.Run(fmt.Sprintf("%d rows", height), func(t *testing.T) {
			t.Parallel()
			h := teamHost()
			h.realmShow = holdRealm
			sim, done := sizedView(t, serveHost(t, h), rex.View{Kind: rex.Realm, ID: "rrrr0001"}, 100, height)
			wait(t, sim, "reaches    6")
			if height >= smallRows {
				key(sim, tcell.KeyTab, 0)
			}
			selected(t, sim, "reaches    6")
			key(sim, tcell.KeyCtrlC, 0)
			select {
			case err := <-done:
				if err != nil {
					t.Error(err)
				}
			case <-time.After(waitMost):
				t.Error("Ctrl-C did not end the view")
			}
		})
	}
}

// A click on a line of what the realm holds selects the line, and gives the
// part the focus: the next key acts on that line. A click below the last line
// selects nothing.
func TestAClickSelectsALineOfWhatTheRealmHolds(t *testing.T) {
	readOnce(t)
	for _, height := range []int{16, 30} {
		t.Run(fmt.Sprintf("%d rows", height), func(t *testing.T) {
			t.Parallel()
			sim := holdScreen(t, holdRealm, 100, height)
			wait(t, sim, "daemons    1")
			clickOn(t, sim, "images     2")
			selected(t, sim, "images     2")
			waitFor(t, "the keys of the part", func() bool { return strings.Contains(lastRow(sim), "←→ Fold") })
			key(sim, tcell.KeyRight, 0)
			wait(t, sim, "  claude  ghcr.io/x/claude")
			clickOn(t, sim, "  claude  ghcr")
			selected(t, sim, "claude  ghcr")
			// Down goes on from the member that the click selected.
			key(sim, tcell.KeyDown, 0)
			selected(t, sim, "networks   1")

			// The line below the last one is the border of a large pane, and an
			// empty line of a small one.
			y := rowOf(t, sim, "daemons    1") + 1
			clickAt(sim, 4, y)
			// The screen shows no change to wait for.
			time.Sleep(200 * time.Millisecond)
			if !isSelected(sim, "networks   1") {
				t.Errorf("a click below the last line moved the selection:\n%s", strings.Join(text(sim), "\n"))
			}
		})
	}
}

// A click on the border of the part selects nothing, also where the part has
// more lines than its rows, and neither does a double click there.
func TestAClickOnTheBorderOfWhatTheRealmHoldsSelectsNothing(t *testing.T) {
	readOnce(t)
	for _, c := range []struct {
		height int
		open   bool
	}{{8, false}, {14, true}} {
		t.Run(fmt.Sprintf("%d rows", c.height), func(t *testing.T) {
			t.Parallel()
			sim := holdScreen(t, holdRealm, 100, c.height)
			// The part takes the focus at its first click, and draws its
			// border for it.
			clickOn(t, sim, "reaches    6")
			wait(t, sim, "╔")
			if c.open {
				key(sim, tcell.KeyRight, 0)
				wait(t, sim, "  alpha.read  p/v1")
			}
			selected(t, sim, "reaches    6")
			screenLacks(t, sim, "devices    1")
			// The first read of the holders gives serves its count.
			wait(t, sim, "serves     0")
			before := text(sim)
			// The line of status is below the bottom border.
			bottom, side := c.height-2, rowOf(t, sim, "reaches    6")+1
			for _, at := range []struct {
				what   string
				x, y   int
				double bool
			}{
				{"a click on the bottom border", 4, bottom, false},
				{"a double click on the bottom border", 4, bottom, true},
				{"a click on the side border", 0, side, false},
			} {
				if at.double {
					tap(sim, at.x, at.y, tcell.ModNone)
					tap(sim, at.x, at.y, tcell.ModNone)
				} else {
					clickAt(sim, at.x, at.y)
				}
				// The screen shows no change to wait for.
				time.Sleep(200 * time.Millisecond)
				if got := text(sim); !slices.Equal(got, before) || !isSelected(sim, "reaches    6") {
					t.Fatalf("%s changed the part:\n%s", at.what, strings.Join(got, "\n"))
				}
			}
		})
	}
}

// A double click on a line of what the realm holds does what Enter does
// there. The second of two quick clicks on two lines selects its line and
// opens nothing.
func TestADoubleClickOpensASectionOfWhatTheRealmHolds(t *testing.T) {
	for _, height := range []int{14, 30} {
		t.Run(fmt.Sprintf("%d rows", height), func(t *testing.T) {
			t.Parallel()
			sim := holdScreen(t, holdRealm, 100, height)
			wait(t, sim, "daemons    1")
			volumes, images := rowOf(t, sim, "volumes    1"), rowOf(t, sim, "images     2")
			tap(sim, 4, volumes, tcell.ModNone)
			tap(sim, 4, images, tcell.ModNone)
			selected(t, sim, "images     2")
			time.Sleep(200 * time.Millisecond)
			screenLacks(t, sim, "ghcr.io/x/claude")
			screenLacks(t, sim, "/vol/data")
			doubleClickWith(t, sim, "images     2", tcell.ModNone)
			wait(t, sim, "  claude  ghcr.io/x/claude")
		})
	}
}

// A pane with fewer rows than the sections scrolls them to the selection.
func TestAPaneOfFewRowsScrollsTheSections(t *testing.T) {
	sim := holdScreen(t, holdRealm, 100, 9)
	wait(t, sim, "reaches    6")
	screenLacks(t, sim, "daemons    1")
	presses(sim, tcell.KeyDown, 9)
	wait(t, sim, "daemons    1  web")
	selected(t, sim, "daemons    1")
	presses(sim, tcell.KeyUp, 9)
	selected(t, sim, "reaches    6")
	key(sim, tcell.KeyRight, 0)
	presses(sim, tcell.KeyDown, 6)
	wait(t, sim, "  foxtrot")
	selected(t, sim, "foxtrot")
}

// A pane of few rows opens on the first lines, with the selected one.
func TestAPaneOfFewRowsOpensWithItsSelectionInSight(t *testing.T) {
	readOnce(t)
	sim := holdScreenBeforeSides(t, holdRealm, 100, 9)
	wait(t, sim, "networks   1")
	// The first screen, with no wait: the read of the sides ends at the bound
	// of its call, and fills the lines again.
	if !isSelected(sim, "reaches    6") {
		t.Fatalf("the selection is out of sight:\n%s", strings.Join(text(sim), "\n"))
	}
}

// A step of the wheel selects the next line, as Down does, and a click or a
// double click then acts on the line under the pointer.
func TestAClickAfterTheWheelActsOnTheLineUnderThePointer(t *testing.T) {
	readOnce(t)
	for _, double := range []bool{false, true} {
		t.Run(fmt.Sprintf("double %v", double), func(t *testing.T) {
			t.Parallel()
			sim := holdScreen(t, holdRealm, 100, 9)
			y := rowOf(t, sim, "networks   1")
			wheel(sim, tcell.WheelDown, y, 9)
			selected(t, sim, "daemons    1")
			wheel(sim, tcell.WheelUp, y, 1)
			selected(t, sim, "variables  2")
			if double {
				doubleClickWith(t, sim, "devices    1", tcell.ModNone)
				wait(t, sim, "  gpu  nvidia.com/gpu=0")
			} else {
				clickOn(t, sim, "devices    1")
			}
			selected(t, sim, "devices    1")
		})
	}
}

// While the traces have the focus, the wheel over what the realm holds keeps
// the selection in sight, so that the press of a click or of a double click,
// which gives the part the focus, moves no line.
func TestAClickAfterTheWheelOverThePartWithNoFocusActsOnTheLineUnderThePointer(t *testing.T) {
	readOnce(t)
	show := func(id string) (int, string) {
		status, body := manyServices(id)
		return status, strings.TrimSuffix(body, "}") + `,"images":[{"image":"base","source":"host"}]}`
	}
	for _, double := range []bool{false, true} {
		t.Run(fmt.Sprintf("double %v", double), func(t *testing.T) {
			t.Parallel()
			sim := holdScreen(t, show, 100, 24)
			wait(t, sim, "reaches    40")
			key(sim, tcell.KeyTab, 0)
			key(sim, tcell.KeyRight, 0)
			y := rowOf(t, sim, "  svc-00  p  host")
			screenLacks(t, sim, "daemons     0")
			key(sim, tcell.KeyTab, 0)
			waitFor(t, "no selection in the part", func() bool { return !isSelected(sim, "reaches    40") })
			// More steps than the part has lines.
			wheel(sim, tcell.WheelDown, y, 60)
			wait(t, sim, "daemons     0")
			// The screen shows no selection to wait for.
			time.Sleep(200 * time.Millisecond)
			if double {
				doubleClickWith(t, sim, "images      1", tcell.ModNone)
				wait(t, sim, "  base  host")
			} else {
				clickOn(t, sim, "images      1")
			}
			selected(t, sim, "images      1")
		})
	}
}

// The traces of a small pane hide what the realm holds, and Esc gives it back
// with its lines where they were.
func TestTheLinesStayWhereTheyWereBehindTheTraces(t *testing.T) {
	readOnce(t)
	sim := holdScreenBeforeSides(t, holdRealm, 100, 9)
	wait(t, sim, "networks   1")
	// The first screen, with no wait: the read of the sides ends at the bound
	// of its call, and fills the lines again.
	if !isSelected(sim, "reaches    6") {
		t.Fatalf("the selection is out of sight:\n%s", strings.Join(text(sim), "\n"))
	}
	presses(sim, tcell.KeyDown, 6)
	selected(t, sim, "devices    1")
	before := text(sim)
	rune_(sim, 't')
	waitFor(t, "the traces", func() bool { return strings.Contains(lastRow(sim), "Esc Back") })
	key(sim, tcell.KeyEscape, 0)
	waitFor(t, "the lines as they were", func() bool { return slices.Equal(text(sim), before) })
}

// A key before the first answer of Show finds no section to act on.
func TestAKeyBeforeTheFirstSectionsDoesNothing(t *testing.T) {
	h := newHoldView(func(string) { t.Error("a service opened") })
	for _, k := range []tcell.Key{tcell.KeyEnter, tcell.KeyRight, tcell.KeyLeft, tcell.KeyDown, tcell.KeyUp, tcell.KeyHome, tcell.KeyEnd} {
		// A key that the part does not take goes on to the keys of the tree.
		if !h.key(tcell.NewEventKey(k, 0, 0)) {
			t.Errorf("the part passed on the key %v", tcell.KeyNames[k])
		}
	}
	for _, ev := range []*tcell.EventKey{tcell.NewEventKey(tcell.KeyRune, 'q', 0), tcell.NewEventKey(tcell.KeyEscape, 0, 0), tcell.NewEventKey(tcell.KeyCtrlC, 0, 0)} {
		if h.key(ev) {
			t.Errorf("the part took the key %v of the view", ev.Name())
		}
	}
	h.set([]holdSection{newHoldSection(holdReaches, []holdRow{{name: "a", cells: []string{"a"}, service: "a"}})})
	if len(h.places()) != 1 || h.sel != (holdAt{0, -1}) {
		t.Errorf("the keys before the sections left the places %v and the selection %v", h.places(), h.sel)
	}
}

// Right on a section shows a line for each member, with the columns of the
// member, and a variable has its name alone.
func TestAnOpenSectionHasALineForEachMember(t *testing.T) {
	for _, c := range []struct {
		name  string
		downs int
		want  []string
	}{
		{"reaches", 0, []string{"alpha.read  p/v1  host", "bravo       p/v1  team/bravo", "charlie     -     host"}},
		{"volumes", 2, []string{"data  /vol/data  rw  data0"}},
		{"images", 3, []string{"base    docker.io/library/ubuntu:24.04", "claude  ghcr.io/x/claude"}},
		{"networks", 4, []string{"inet  pasta"}},
		{"tethers", 5, []string{"/llm  out tls to api.example.com:443"}},
		{"devices", 6, []string{"gpu  nvidia.com/gpu=0"}},
		{"attributes", 7, []string{"sealab.telemetry/facts  enabled"}},
		{"variables", 8, []string{"HOME_DIR", "TOKEN"}},
		{"daemons", 9, []string{"web  running  */5 * * * *  web.api, web.ui"}},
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
	wait(t, sim, "reaches")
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
		{name: "a", cells: []string{"a", "p", "host"}},
		{name: "日本", cells: []string{"日本", "-", "host"}},
		{name: "b\tc", cells: []string{"b\tc", "p/v1", "x"}},
		{name: "d", cells: []string{"d"}},
		{name: "e", cells: []string{"e", "", "z"}},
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
	wait(t, sim, "reaches    40")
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
	wait(t, sim, "reaches    6")
	key(sim, tcell.KeyTab, 0)
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "  bravo       p/v1  team/bravo")
	presses(sim, tcell.KeyDown, 8)
	selected(t, sim, "volumes    1")
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "  data  /vol/data  rw  data0")
	wait(t, sim, "reaches    6  alpha.read, bravo")
	screenLacks(t, sim, "  bravo       p/v1")
}

// Left folds the open section and selects its line.
func TestLeftFoldsTheOpenSection(t *testing.T) {
	sim := holdScreen(t, holdRealm, 100, 30)
	wait(t, sim, "reaches    6")
	key(sim, tcell.KeyTab, 0)
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "  bravo       p/v1  team/bravo")
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyLeft, 0)
	wait(t, sim, "reaches    6  alpha.read, bravo")
	screenLacks(t, sim, "  bravo       p/v1")
	selected(t, sim, "reaches    6")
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
	wait(t, sim, "reaches    40")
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
	wait(t, sim, "volumes     0")
	key(sim, tcell.KeyHome, 0)
	wait(t, sim, "  svc-00  p  host")
	selected(t, sim, "reaches    40")
}

// Tab moves the selection between the sections and the traces: the keys of
// the bar and the reversed line follow it, and a Down moves one of the two.
func TestTabMovesTheSelectionBetweenTheSectionsAndTheTraces(t *testing.T) {
	sim := holdScreen(t, holdRealm, 110, 30)
	wait(t, sim, "reaches    6")
	if isSelected(sim, "reaches    6") {
		t.Errorf("the sections show a selection before Tab")
	}
	key(sim, tcell.KeyTab, 0)
	selected(t, sim, "reaches    6")
	wantTaken(t, sim, "q Quit  ←→ Fold  ⏎ Open")
	presses(sim, tcell.KeyDown, 2)
	selected(t, sim, "volumes    1")
	key(sim, tcell.KeyTab, 0)
	waitFor(t, "no selection in the sections", func() bool { return !isSelected(sim, "volumes    1") })
	waitFor(t, "the keys of the tree", func() bool { return strings.HasPrefix(lastRow(sim), realmKeysText) })
}

// A pane that shrinks shows what the realm holds, whichever part had the
// focus, and one that grows again shows both parts.
func TestAPaneThatShrinksShowsWhatTheRealmHolds(t *testing.T) {
	for _, tab := range []bool{false, true} {
		sim := teamTraceScreen(t, 100, 30)
		wait(t, sim, "reaches    6")
		wait(t, sim, "team lead")
		if tab {
			key(sim, tcell.KeyTab, 0)
			selected(t, sim, "reaches    6")
		}
		resize := func(rows int) {
			sim.SetSize(100, rows)
			sim.PostEvent(tcell.NewEventResize(100, rows))
		}
		resize(14)
		wantBar(t, sim, 100, smallHolds, "1 trace")
		selected(t, sim, "reaches    6")
		screenLacks(t, sim, " spans ")
		resize(30)
		wait(t, sim, "reaches    6")
		wait(t, sim, "team lead")
		// The focus is where it was: no key moved it.
		if got := isSelected(sim, "reaches    6"); got != tab {
			t.Errorf("after Tab %v, the sections of the grown pane have the selection: %v", tab, got)
		}
		resize(14)
		wantBar(t, sim, 100, smallHolds, "1 trace")
		rune_(sim, 't')
		wait(t, sim, "team lead")
		resize(30)
		wait(t, sim, "reaches    6")
		waitFor(t, "the keys of the traces with no Esc", func() bool { return strings.HasPrefix(lastRow(sim), realmKeysText) })
	}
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
	"devices":[{"device":"gpu","source":"nvidia.com/gpu=0"}],
	"attrs":{"sealab.telemetry/facts":"enabled"}}`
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
	wait(t, sim, "reaches    2  alpha.read, sealab.realm")
	wait(t, sim, "volumes    1  main.gomod")
	wait(t, sim, "images     1  base")
	wait(t, sim, "networks   1  inet")
	wait(t, sim, "devices    1  gpu")
	wait(t, sim, "attributes 1  sealab.telemetry/facts")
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
	wait(t, sim, "reaches    2")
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
