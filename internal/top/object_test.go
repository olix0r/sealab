package top

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"sealab/internal/rex"
)

// teamRealm is the answer of Show for the realm team.
func teamRealm(id string) (int, string) {
	return 200, `{"id":"` + id + `","name":"team","memory_max":2147483648,"processes_max":64,"cpu_max":2000,"memory_bytes":26214400,"cpu_usec":3000000}`
}

// The view of a realm shows its name, id, limits and usage, and the stream
// of its path: the spans of the realm and below it, with the task or the
// realm of each.
func TestTheViewOfARealmShowsTheRealmAndItsStream(t *testing.T) {
	h := teamHost()
	h.realmShow = teamRealm
	sim, _ := viewScreen(t, serveHost(t, h), rex.View{Kind: rex.Realm, ID: "rrrr0001"})
	wait(t, sim, "realm", "team")
	wait(t, sim, "id", "rrrr0001")
	wait(t, sim, "limits", "memory 2.0 GiB, processes 64, cpus 2")
	wait(t, sim, "usage", "memory 25.0 MiB, processor time 0:00:03")
	wait(t, sim, "stream of team ")
	waitFor(t, "a Follow of the realm's path", func() bool { return len(h.follows()) == 1 && h.follows()[0] == "/rrrr0001 traces" })
	h.feed <- exportLine("/rrrr0001/tttt0001", span("a call", 5, ""))
	wait(t, sim, "5ms", "a call", "lead")
	h.feed <- exportLine("/rrrr0001/rrrr0002/tttt0003", span("a deep call", 6, ""))
	wait(t, sim, "6ms", "a deep call", "worker")
	for _, l := range text(sim) {
		if strings.Contains(l, "realms and tasks") {
			t.Errorf("the view of a realm shows the tree: %q", l)
		}
	}
}

// The view of a realm reads the lists again, so a task that starts below the
// realm after the view shows by its label.
func TestATaskThatStartsAfterTheViewOfARealmShowsItsLabel(t *testing.T) {
	h := teamHost()
	h.realmShow = teamRealm
	sim, _ := viewScreen(t, serveHost(t, h), rex.View{Kind: rex.Realm, ID: "rrrr0001"})
	wait(t, sim, "stream of team ")
	h.feed <- exportLine("/rrrr0001/tttt0005", span("before", 1, ""))
	wait(t, sim, "before", "tttt0005")
	h.mu.Lock()
	h.tasks = `{"tasks":[{"id":"tttt0005","realm":"team","label":"newer","state":"running"}]}`
	lists := h.taskLists
	h.mu.Unlock()
	waitFor(t, "three reads of the lists", func() bool { h.mu.Lock(); defer h.mu.Unlock(); return h.taskLists >= lists+3 })
	h.feed <- exportLine("/rrrr0001/tttt0005", span("after", 2, ""))
	wait(t, sim, "after", "newer")
	wait(t, sim, "before", "tttt0005")
}

// A realm that is removed keeps what the view shows. The view says so, and
// reads Show of the realm no more.
func TestTheViewOfARemovedRealmKeepsWhatItShowsAndSaysSo(t *testing.T) {
	h := teamHost()
	var mu sync.Mutex
	gone, shows := false, 0
	h.realmShow = func(id string) (int, string) {
		mu.Lock()
		defer mu.Unlock()
		shows++
		if gone {
			return 404, `{"code":"not_found","message":"no realm"}`
		}
		return teamRealm(id)
	}
	sim, _ := viewScreen(t, serveHost(t, h), rex.View{Kind: rex.Realm, ID: "rrrr0001"})
	wait(t, sim, "limits", "memory 2.0 GiB")
	mu.Lock()
	gone = true
	mu.Unlock()
	wait(t, sim, "removed", "the realm is removed")
	wait(t, sim, "limits", "memory 2.0 GiB")
	mu.Lock()
	n := shows
	mu.Unlock()
	time.Sleep(5 * pollEvery)
	mu.Lock()
	defer mu.Unlock()
	if shows != n {
		t.Errorf("the view read Show %d more times after not_found", shows-n)
	}
}

// With no realm the view is the view of the host: the stream of "/", and
// the memory and the processor time of the line TOTAL.
func TestTheViewOfTheHostShowsTotalAndTheStreamOfTheRoot(t *testing.T) {
	h := teamHost()
	sim, _ := viewScreen(t, serveHost(t, h), rex.View{Kind: rex.Host})
	wait(t, sim, "host")
	wait(t, sim, "usage", "memory 25.0 MiB, processor time 0:00:03")
	wait(t, sim, "stream of TOTAL")
	waitFor(t, "a Follow of the root", func() bool { return len(h.follows()) == 1 && h.follows()[0] == "/ traces" })
	h.feed <- exportLine("/rrrr0001/tttt0001", span("a call", 5, ""))
	wait(t, sim, "5ms", "a call", "lead")
}

// A view of fewer than 24 rows has its upper part as one line with no
// border, the id first, and shows at least 8 rows of its stream with the
// head. It gets the upper part back when the pane grows.
func TestASmallViewShowsItsStreamAndGrowsItsHead(t *testing.T) {
	h := teamHost()
	h.show = running
	sim, _ := sizedView(t, serveHost(t, h), rex.View{Kind: rex.Task, ID: "tttt0001"}, 140, 12)
	var spans []string
	for i := range 12 {
		spans = append(spans, span(fmt.Sprintf("call %02d", i), 1, ""))
	}
	waitFor(t, "a Follow", func() bool { return len(h.follows()) == 1 })
	h.feed <- exportLine("/rrrr0001/tttt0001", spans...)
	wait(t, sim, "call 11")
	wait(t, sim, "tttt0001", "lead", "running", "16.0 MiB", "0:00:02")
	if first := text(sim)[0]; !strings.HasPrefix(first, "tttt0001") {
		t.Errorf("the first row of a small view is %q, want the one line that starts with the id", first)
	}
	head := rowOf(t, sim, "TIME")
	n := 1
	for _, l := range text(sim)[head+1:] {
		if strings.Contains(l, "call ") {
			n++
		}
	}
	if n < 8 {
		t.Errorf("a view of 12 rows shows %d rows of its stream with the head, want at least 8:\n%s", n, strings.Join(text(sim), "\n"))
	}
	for _, l := range text(sim) {
		if strings.Contains(l, "image") {
			t.Errorf("a small view shows the full upper part: %q", l)
		}
	}
	sim.SetSize(140, 30)
	sim.PostEvent(tcell.NewEventResize(140, 30))
	wait(t, sim, "image", "base=docker.io/library/ubuntu:24.04")
	wait(t, sim, "realm", "team")
}

// A removal and a read that failed come first after the id, on the one line.
func TestASmallViewSaysARemovalAndAFailureFirst(t *testing.T) {
	h := teamHost()
	h.show = func(id string) (int, string) { return 500, `{"code":"internal","message":"no way"}` }
	sim, _ := sizedView(t, serveHost(t, h), rex.View{Kind: rex.Task, ID: "tttt0001"}, 140, 12)
	wait(t, sim, "tttt0001", "read failed: ")
	h.mu.Lock()
	h.show = func(id string) (int, string) { return 404, `{"code":"not_found","message":"no task"}` }
	h.mu.Unlock()
	wait(t, sim, "tttt0001", "removed")
}

// spans returns n lines of the stream that are spans, named from first.
func spans(first, n int) []spanLine {
	var out []spanLine
	for i := range n {
		attrs := []any{}
		for j := range 40 {
			attrs = append(attrs, map[string]any{"key": fmt.Sprintf("k%02d", j), "value": map[string]any{"stringValue": "v"}})
		}
		out = append(out, lineOf("/p", "", map[string]any{"name": fmt.Sprintf("span %d", first+i), "attributes": attrs}))
	}
	return out
}

// shownName returns the name of the span that the detail shows.
func shownName(p *streamPane) string {
	for _, l := range strings.Split(p.detail.GetText(false), "\n") {
		if name, ok := strings.CutPrefix(l, "name       "); ok {
			return name
		}
	}
	return ""
}

// In the detail the left arrow shows the span before, which came earlier,
// and the right arrow the span after it; each passes a line that is no span,
// does nothing at the first and the last span, and starts at the top.
func TestTheArrowsGoFromSpanToSpan(t *testing.T) {
	p := newTestPane(t)
	p.add(spans(1, 2)...)
	p.add(note("older exports are gone"))
	p.add(spans(3, 1)...)
	p.fillStream()
	p.openRow(4)
	if got := shownName(p); got != "span 3" {
		t.Fatalf("the detail of row 4 shows %q", got)
	}
	if got, want := p.detail.GetTitle(), " span 3 of 3: Left and Right go to the next, Esc goes back "; got != want {
		t.Errorf("the title is %q, want %q", got, want)
	}
	p.detail.ScrollTo(20, 0)
	for _, want := range []string{"span 2", "span 1", "span 1"} {
		p.step(-1)
		if got := shownName(p); got != want {
			t.Errorf("Left shows %q, want %q", got, want)
		}
	}
	if r, _ := p.detail.GetScrollOffset(); r != 0 {
		t.Errorf("a new detail starts at row %d, want the top", r)
	}
	for _, want := range []string{"span 2", "span 3", "span 3"} {
		p.step(1)
		if got := shownName(p); got != want {
			t.Errorf("Right shows %q, want %q", got, want)
		}
	}
	if got, want := p.detail.GetTitle(), " span 3 of 3: Left and Right go to the next, Esc goes back "; got != want {
		t.Errorf("the title is %q, want %q", got, want)
	}
}

// While a detail shows, spans come and the old ones leave the head. The
// detail stays on its span. When its span has left, Left does nothing and
// Right shows the first span. Esc selects the span that the detail showed
// last, when it is still there.
func TestTheDetailStaysOnItsSpanWhileTheStreamMoves(t *testing.T) {
	p := newTestPane(t)
	p.add(spans(0, 3)...)
	p.fillStream()
	p.openRow(2)
	p.add(spans(3, 2)...)
	p.fillStream()
	if got, want := p.detail.GetTitle(), " span 2 of 5: Left and Right go to the next, Esc goes back "; got != want {
		t.Errorf("the title is %q, want %q", got, want)
	}
	p.step(1)
	p.step(1)
	p.step(1)
	if got := shownName(p); got != "span 4" {
		t.Errorf("Right from span 1 three times shows %q, want span 4", got)
	}
	if !p.closeDetail() {
		t.Fatal("Esc does not leave the detail")
	}
	if row, _ := p.stream.GetSelection(); nameAt(p, row) != "span 4" {
		t.Errorf("Esc selects %q, want span 4", nameAt(p, row))
	}
	// The span of the detail leaves the head of the stream.
	p.openRow(1)
	p.add(spans(5, maxStream)...)
	p.fillStream()
	if !strings.Contains(p.detail.GetTitle(), "left the stream") {
		t.Errorf("the title is %q after the span left", p.detail.GetTitle())
	}
	p.step(-1)
	if got := shownName(p); got != "span 0" {
		t.Errorf("Left shows %q after the span left, want it to stay on span 0", got)
	}
	p.step(1)
	if got := shownName(p); got != "span 5" {
		t.Errorf("Right shows %q after the span left, want the first span, span 5", got)
	}
}

// A double click on a span shows its detail, and the keys Left and Right of
// the view go from span to span. The second of two quick clicks on two
// spans selects its span and opens nothing.
func TestADoubleClickOnASpanShowsItsDetail(t *testing.T) {
	h := teamHost()
	sim, _ := viewScreen(t, serveHost(t, h), rex.View{Kind: rex.Host})
	wait(t, sim, "stream of TOTAL")
	h.feed <- exportLine("/rrrr0003/tttt0004", span("first", 1, ""), span("second", 2, ""), span("third", 3, ""))
	wait(t, sim, "third")
	clickOn(t, sim, "first")
	clickOn(t, sim, "second")
	time.Sleep(300 * time.Millisecond)
	for _, l := range text(sim) {
		if strings.Contains(l, "trace ") {
			t.Fatalf("two quick clicks on two spans opened a detail: %q", l)
		}
	}
	time.Sleep(600 * time.Millisecond)
	clickOn(t, sim, "second")
	clickOn(t, sim, "second")
	wait(t, sim, "name", "second")
	wait(t, sim, "span 2 of 3")
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "name", "third")
	wait(t, sim, "span 3 of 3")
	key(sim, tcell.KeyLeft, 0)
	key(sim, tcell.KeyLeft, 0)
	wait(t, sim, "name", "first")
	wait(t, sim, "span 1 of 3")
	key(sim, tcell.KeyEscape, 0)
	wait(t, sim, "stream of TOTAL")
}
