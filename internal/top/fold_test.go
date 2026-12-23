package top

import (
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"

	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

// foldHost has the realms team, team/sub and idle, and in team the task lead
// with two tasks that it ran: kid1, which runs, and kid2, which ended. Each of
// the three has calls of its own.
func foldHost() *host {
	return &host{read: "sealab.telemetry.read", realms: meteredRealms, feed: make(chan string, 16),
		tasks: `{"tasks":[
		 {"id":"tttt0001","realm":"team","label":"lead","state":"running"},
		 {"id":"tttt0005","realm":"team","below":"tttt0001","label":"kid1","state":"running"},
		 {"id":"tttt0006","realm":"team","below":"tttt0001","label":"kid2","state":"exited"},
		 {"id":"tttt0003","realm":"team/sub","label":"worker","state":"running"}]}`,
		usage: readapi.UsageOutput{Rows: []readapi.UsageRow{
			row("/rrrr0001/tttt0001", "big", 5, 7, 20, 0, 0, "2026-12-14T11:58:30Z"),
			row("/rrrr0001/tttt0001/tttt0005", "small", 3, 1, 2, 0, 0, "2026-12-14T11:58:30Z"),
			row("/rrrr0001/tttt0001/tttt0006", "small", 2, 1, 2, 0, 0, "2026-12-14T11:58:30Z"),
		}}}
}

// Left folds the line of a realm, and Right unfolds it. A folded line has +N
// after its name, which counts the lines that it hides; its numbers stay.
func TestLeftFoldsTheLineOfARealmAndRightUnfoldsIt(t *testing.T) {
	sim, _ := screen(t, serveHost(t, foldHost()))
	wait(t, sim, "tttt0001   lead")
	wait(t, sim, "tttt0005     kid1")
	splitSub(t, sim)
	// The second read of the lists gives the processor: the numbers stay
	// the same from there.
	team := wait(t, sim, "team/ ", "0%", "10 ")
	clickOn(t, sim, "team/ ")
	selected(t, sim, "team/ ")
	key(sim, tcell.KeyLeft, 0)
	waitFor(t, "the fold", func() bool { return !strings.Contains(strings.Join(text(sim), "\n"), "tttt0001") })
	screenLacks(t, sim, "worker")
	folded := wait(t, sim, "team/ +4")
	if got, want := strings.Fields(strings.SplitN(folded, "team/ +4", 2)[1]), strings.Fields(strings.SplitN(team, "team/", 2)[1]); strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("the numbers of the folded realm are %q, want %q", got, want)
	}
	// Right on a folded line unfolds it, and on an unfolded line it does nothing.
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "tttt0001   lead")
	wait(t, sim, "tttt0005     kid1")
	wait(t, sim, "tttt0003     worker")
	screenLacks(t, sim, " +")
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "tttt0001   lead")
	selected(t, sim, "team")
}

// The line of a task counts its own calls alone, and a folded one counts the
// calls, the tokens and the models of the tasks in its fold too, ended ones
// too. It has its own again when it unfolds, and the line / does not change.
func TestAFoldedTaskCountsTheTasksInItsFold(t *testing.T) {
	sim, _ := screen(t, serveHost(t, foldHost()))
	own := wait(t, sim, "tttt0001   lead", "big")
	if f := strings.Fields(own); !contains(f, "5") || contains(f, "10") {
		t.Fatalf("the line of lead is %q", own)
	}
	// The second read of the lists gives the processor: the line stays the
	// same from there.
	total := wait(t, sim, rootRow, "0%", "10")
	clickOn(t, sim, "tttt0001   lead")
	key(sim, tcell.KeyLeft, 0)
	folded := wait(t, sim, "tttt0001   lead +1", "2 models")
	if f := strings.Fields(folded); !contains(f, "10") || !contains(f, "9") || !contains(f, "24") {
		t.Errorf("the folded line counts %q, want 10 calls, 9 tokens in and 24 out", folded)
	}
	screenLacks(t, sim, "kid1")
	if got := wait(t, sim, rootRow); got != total {
		t.Errorf("the line / changed with the fold: %q, was %q", got, total)
	}
	key(sim, tcell.KeyRight, 0)
	again := wait(t, sim, "tttt0001   lead", "big")
	if strings.Contains(again, "+1") || !contains(strings.Fields(again), "5") {
		t.Errorf("the unfolded line is %q", again)
	}
}

// On a folded line, and on one with nothing to fold, Left selects the line
// above it in the tree. the line / and a line at the left edge have none.
func TestLeftOnAFoldedLineOrALeafSelectsTheLineAbove(t *testing.T) {
	sim, _ := screen(t, serveHost(t, foldHost()))
	wait(t, sim, "tttt0005     kid1")
	clickOn(t, sim, "tttt0005     kid1")
	selected(t, sim, "tttt0005     kid1")
	key(sim, tcell.KeyLeft, 0)
	selected(t, sim, "tttt0001   lead")
	key(sim, tcell.KeyLeft, 0)
	wait(t, sim, "tttt0001   lead +1")
	key(sim, tcell.KeyLeft, 0)
	selected(t, sim, "team")
	key(sim, tcell.KeyLeft, 0)
	wait(t, sim, "team/ +")
	key(sim, tcell.KeyLeft, 0)
	selected(t, sim, "team/ +")
	// the line / does not fold, and has nothing above it in the tree.
	clickOn(t, sim, rootRow)
	key(sim, tcell.KeyLeft, 0)
	key(sim, tcell.KeyRight, 0)
	selected(t, sim, rootRow)
	screenLacks(t, sim, "  / +")
}

// A fold stays when tasks start and end below it, and when the lines move.
func TestAFoldStaysWhileTheTasksBelowItChange(t *testing.T) {
	h := foldHost()
	sim, _ := screen(t, serveHost(t, h))
	clickOn(t, sim, "tttt0001   lead")
	key(sim, tcell.KeyLeft, 0)
	wait(t, sim, "tttt0001   lead +1")
	h.mu.Lock()
	h.tasks = strings.Replace(h.tasks, `{"id":"tttt0003"`, `{"id":"tttt0007","realm":"team","below":"tttt0001","label":"kid3","state":"running"},{"id":"tttt0003"`, 1)
	h.mu.Unlock()
	wait(t, sim, "tttt0001   lead +2")
	screenLacks(t, sim, "kid3")
	h.mu.Lock()
	h.tasks = strings.Replace(h.tasks, `"label":"kid1","state":"running"`, `"label":"kid1","state":"exited"`, 1)
	h.mu.Unlock()
	wait(t, sim, "tttt0001   lead +1")
	screenLacks(t, sim, "kid1")
}

// When the selected line goes into a fold, the line of the fold is selected.
func TestASelectionInsideAFoldMovesToTheFold(t *testing.T) {
	v := newTestView(t)
	snap := &snapshot{realms: []realm{{ID: "rrrr0001", Name: "team"}}, tasks: []task{
		{ID: "tttt0001", Realm: "team", State: "running"},
		{ID: "tttt0005", Realm: "team", Below: "tttt0001", State: "exited"},
		{ID: "tttt0006", Realm: "team", State: "running"}}}
	v.all = snap.lines(nil)
	v.selected = "task tttt0005"
	v.folded = map[string]bool{"task tttt0001": true}
	v.fillTree()
	if v.selected != "task tttt0001" {
		t.Errorf("the selection is %q, want the line of the fold", v.selected)
	}
}

// A line that the filter finds shows below a fold, and with no filter the
// folds are as they were. Esc clears the filter and folds nothing.
func TestAFilterShowsALineBelowAFold(t *testing.T) {
	sim, _ := screen(t, serveHost(t, foldHost()))
	clickOn(t, sim, "tttt0001   lead")
	key(sim, tcell.KeyLeft, 0)
	wait(t, sim, "tttt0001   lead +1")
	key(sim, tcell.KeyRune, '/')
	for _, r := range "kid1" {
		key(sim, tcell.KeyRune, r)
	}
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "tttt0005     kid1")
	screenLacks(t, sim, "+1")
	key(sim, tcell.KeyEscape, 0)
	wait(t, sim, "tttt0001   lead +1")
	screenLacks(t, sim, "kid1")
	key(sim, tcell.KeyEscape, 0)
	wait(t, sim, "tttt0001   lead +1")
}
