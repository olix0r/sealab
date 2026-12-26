package top

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"tangled.org/olix0r.net/sealab/internal/rex"
)

// factFeed is the Output of the stream tether of a host: each follow gives the
// facts so far and then each that send adds, until cut or end.
type factFeed struct {
	mu    sync.Mutex
	lines []string
	// changed is closed and made again at each change.
	changed chan struct{}
	// cuts counts the cuts, and over says that the task has ended: a follow
	// then ends whole. fail answers each call with an error.
	cuts, calls int
	over, fail  bool
	// bodies are the bodies of the calls.
	bodies []string
	// arrive, when set, runs when a call came and before its answer begins.
	arrive func(r *http.Request)
}

func newFactFeed(lines ...string) *factFeed {
	return &factFeed{lines: lines, changed: make(chan struct{})}
}

func (f *factFeed) change(g func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	g()
	close(f.changed)
	f.changed = make(chan struct{})
}

func (f *factFeed) send(lines ...string) { f.change(func() { f.lines = append(f.lines, lines...) }) }
func (f *factFeed) cut()                 { f.change(func() { f.cuts++ }) }
func (f *factFeed) end()                 { f.change(func() { f.over = true }) }

func (f *factFeed) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var in struct{ Follow bool }
	json.Unmarshal(body, &in)
	f.mu.Lock()
	f.calls++
	f.bodies = append(f.bodies, string(body))
	cuts, fail := f.cuts, f.fail
	f.mu.Unlock()
	if f.arrive != nil {
		f.arrive(r)
	}
	if fail {
		w.WriteHeader(500)
		io.WriteString(w, `{"code":"internal","message":"no journal"}`)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.WriteHeader(200)
	rc := http.NewResponseController(w)
	sent := 0
	for {
		f.mu.Lock()
		lines, changed, over, cut := f.lines[sent:], f.changed, f.over, f.cuts != cuts
		sent = len(f.lines)
		f.mu.Unlock()
		for _, l := range lines {
			io.WriteString(w, l+"\n")
		}
		rc.Flush()
		switch {
		case cut:
			panic(http.ErrAbortHandler)
		case over || !in.Follow:
			return
		}
		select {
		case <-changed:
		case <-r.Context().Done():
			return
		}
	}
}

// at is the time of a fact, in local time, as the view shows it.
func factTime(second int) string {
	return time.Date(2025, 12, 25, 20, 59, second, 0, time.UTC).Format(time.RFC3339Nano)
}

func shownTime(second int) string {
	return time.Date(2025, 12, 25, 20, 59, second, 0, time.UTC).Local().Format("15:04:05")
}

// fact is a line of the stream tether at the second, with the members more.
func fact(second int, ev, more string) string {
	return `{"t":"` + factTime(second) + `","ev":"` + ev + `",` + more + `}`
}

func refuseName(second int, name string) string {
	return fact(second, "refuse-name", `"name":"`+name+`","why":"no-allowance"`)
}

func refuseAddr(second int, addr string, port int) string {
	return fact(second, "refuse", fmt.Sprintf(`"dir":"out","proto":"tcp","addr":"%s","port":%d,"why":"no-allowance","by":"table"`, addr, port))
}

// tetheredHost is a host whose Show of a task gives two tethers, and whose
// Output of the stream tether is feed.
func tetheredHost(feed *factFeed) *host {
	h := teamHost()
	h.realmShow = func(id string) (int, string) {
		return 200, `{"id":"` + id + `","name":"team","tethers":[{"name":"/other","text":"out tls to other.example.com:443"}]}`
	}
	h.show = func(id string) (int, string) {
		return 200, `{"id":"` + id + `","label":"reach","realm":"team","image":"localhost/base:dev","word":"base","state":"running","memory_bytes":63963136,
		"args":["claude","--print","brief"],
		"tethers":[{"name":"/llm","text":"out tls to api.example.com:443"},{"name":"/web","text":"out tls to example.com:443"},{"name":"/zed","text":"out tls to example.com:443"}]}`
	}
	h.output = feed.ServeHTTP
	return h
}

func factScreen(t *testing.T, feed *factFeed, width, height int) tcell.SimulationScreen {
	t.Helper()
	sim, _ := sizedView(t, serveHost(t, tetheredHost(feed)), rex.View{Kind: rex.Task, ID: "tttt0001"}, width, height)
	return sim
}

var brief3 = []string{
	fact(46, "open", `"dir":"out","proto":"tls","addr":"192.0.2.1","port":443,"name":"example.com","allowance":"out tls to example.com:443"`),
	fact(46, "close", `"dir":"out","proto":"tls","addr":"192.0.2.1","port":443,"name":"example.com","up":1925,"down":6486,"ms":41`),
	fact(46, "resolve", `"name":"example.com","type":"A","addrs":["192.0.2.1"],"allowance":"out tls to example.com:443"`),
	refuseAddr(46, "198.51.100.1", 22),
	refuseAddr(46, "192.0.2.1", 80),
	refuseName(47, "example.org"),
	refuseName(58, "example.org"),
}

// The view reads the facts of a task with tethers, and opens refused when
// there is a refusal. A line is one place: the newest first, with its time, its
// count of facts and why.
func TestTheViewOfATaskListsWhatWasRefused(t *testing.T) {
	feed := newFactFeed(brief3...)
	sim := factScreen(t, feed, 80, 30)
	wantPart(t, sim,
		"command 3  claude --print brief",
		"refused 3",
		"  "+shownTime(58)+"  2×  example.org          no tether",
		"  "+shownTime(46)+"  1×  192.0.2.1:80 tcp     no tether  example.com",
		"  "+shownTime(46)+"  1×  198.51.100.1:22 tcp  no tether",
		"opened  1  example.com:443",
		"tethers 3  /llm, /web, /zed",
	)
	feed.mu.Lock()
	body := feed.bodies[0]
	feed.mu.Unlock()
	for _, want := range []string{`"stream":"tether"`, `"lines":1000`, `"follow":true`, `"task":"tttt0001"`} {
		if !strings.Contains(body, want) {
			t.Errorf("Output had %s, want %s", body, want)
		}
	}
}

// A folded line of refused has the count and the places that fit. opened has
// the path of the tether by a rule of its text, the first by name, and the
// sums of its closes.
func TestAnOpenedPlaceHasItsTetherAndItsBytes(t *testing.T) {
	sim := factScreen(t, newFactFeed(brief3...), 100, 30)
	wait(t, sim, "refused 3")
	key(sim, tcell.KeyTab, 0)
	presses(sim, tcell.KeyDown, 5)
	key(sim, tcell.KeyRight, 0)
	wantPart(t, sim,
		"command 3  claude --print brief",
		"refused 3  example.org, 192.0.2.1:80, 198.51.100.1:22",
		"opened  1",
		"  "+shownTime(46)+"  1×  example.com:443 tls  /web  up 1.9 KiB  down 6.3 KiB",
		"tethers 3  /llm, /web, /zed",
	)
	key(sim, tcell.KeyDown, 0)
}

// A line of opened finds its tether by one rule of the text: a fact names one
// rule, here the second.
func TestAnOpenedPlaceHasTheTetherOfASecondRule(t *testing.T) {
	h := tetheredHost(newFactFeed(brief3...))
	h.show = func(id string) (int, string) {
		return 200, `{"id":"` + id + `","label":"reach","realm":"team","image":"localhost/base:dev","word":"base","state":"running",
		"args":["claude","--print","brief"],
		"tethers":[{"name":"/llm","text":"out tls to api.example.com:443"},{"name":"/web","text":"out tls to other.example.com:443; out tls to example.com:443"}]}`
	}
	sim, _ := sizedView(t, serveHost(t, h), rex.View{Kind: rex.Task, ID: "tttt0001"}, 100, 30)
	wait(t, sim, "refused 3")
	key(sim, tcell.KeyTab, 0)
	presses(sim, tcell.KeyDown, 5)
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "  "+shownTime(46)+"  1×  example.com:443 tls  /web  up 1.9 KiB  down 6.3 KiB")
}

// A view of a task with no refusal opens tethers, and one with a task with no
// tether reads no facts.
func TestAViewWithNoRefusalOpensTheTethers(t *testing.T) {
	sim := factScreen(t, newFactFeed(), 80, 30)
	wantPart(t, sim,
		"command 3  claude --print brief",
		"refused 0",
		"opened  0",
		"tethers 3",
		"  /llm  out tls to api.example.com:443",
		"  /web  out tls to example.com:443",
		"  /zed  out tls to example.com:443",
	)
	// The tethers are those of the start, and not those of the realm.
	screenLacks(t, sim, "/other")
}

func TestAViewOfATaskWithNoTetherReadsNoFacts(t *testing.T) {
	h := commandHost(curl, nil)
	h.output = func(w http.ResponseWriter, r *http.Request) { t.Error("Output was called") }
	sim, _ := sizedView(t, serveHost(t, h), rex.View{Kind: rex.Task, ID: "tttt0001"}, 80, 30)
	wait(t, sim, "command 5")
	time.Sleep(200 * time.Millisecond)
	wantPart(t, sim, "command 5  curl -s -o /dev/null https://example.com/")
}

// A refusal that comes while the view is open shows with no key, and once a
// person moved in the part a new line opens nothing.
func TestARefusalThatComesShowsWithNoKey(t *testing.T) {
	feed := newFactFeed()
	sim := factScreen(t, feed, 80, 30)
	wait(t, sim, "refused 0")
	feed.send(refuseName(58, "example.org"))
	wait(t, sim, "refused 1")
	wait(t, sim, "example.org  no tether")

	moved := newFactFeed()
	sim = factScreen(t, moved, 80, 30)
	wait(t, sim, "refused 0")
	key(sim, tcell.KeyTab, 0)
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "refused 0")
	moved.send(refuseName(58, "example.org"))
	wait(t, sim, "refused 1  example.org")
	wait(t, sim, "/llm  out tls")
}

// While the person has the selection in a section, its lines do not move.
func TestTheLinesStayWhileTheSelectionIsInTheSection(t *testing.T) {
	feed := newFactFeed(refuseName(46, "a.example.org"))
	sim := factScreen(t, feed, 80, 30)
	wait(t, sim, "a.example.org")
	key(sim, tcell.KeyTab, 0)
	presses(sim, tcell.KeyDown, 2)
	selected(t, sim, "a.example.org")
	feed.send(refuseName(58, "b.example.org"))
	nextRow(t, sim, "a.example.org", "b.example.org")
	selected(t, sim, "a.example.org")
	presses(sim, tcell.KeyUp, 2)
	nextRow(t, sim, "b.example.org", "a.example.org")
}

// A follow that is cut starts again, and counts no fact twice. When the task
// has ended, one more read gives the last facts, and the sections stay.
func TestACutFollowOfTheFactsCountsNothingTwice(t *testing.T) {
	old := retryFirst
	retryFirst = 10 * time.Millisecond
	t.Cleanup(func() { retryFirst = old })
	feed := newFactFeed(refuseName(46, "example.org"))
	sim := factScreen(t, feed, 80, 30)
	wait(t, sim, "1×  example.org")
	feed.cut()
	waitFor(t, "a second follow", func() bool { feed.mu.Lock(); defer feed.mu.Unlock(); return feed.calls >= 2 })
	feed.send(refuseName(47, "example.org"))
	wait(t, sim, "2×  example.org")
	feed.end()
	waitFor(t, "a read with no follow", func() bool {
		feed.mu.Lock()
		defer feed.mu.Unlock()
		return strings.Contains(feed.bodies[len(feed.bodies)-1], `"follow":false`)
	})
	wait(t, sim, "2×  example.org")
	screenLacks(t, sim, "3×")
}

// A read that fails says so, keeps the sections, and their counts end with +.
func TestAReadOfTheFactsThatFailsSaysSo(t *testing.T) {
	old := retryFirst
	retryFirst = 10 * time.Millisecond
	t.Cleanup(func() { retryFirst = old })
	feed := newFactFeed(refuseName(46, "example.org"))
	sim := factScreen(t, feed, 100, 30)
	wait(t, sim, "refused 1")
	feed.mu.Lock()
	feed.fail = true
	feed.mu.Unlock()
	feed.cut()
	wait(t, sim, "read failed: the facts of the tethers: ")
	wait(t, sim, "refused 1+")
	wait(t, sim, "opened  0+")
	wait(t, sim, "example.org")
}

// The facts that are left out, the lines that the view cannot read and the
// facts that it has not read show in a last line, and the counts end with +.
func TestNoRefusalGoesMissingInSilence(t *testing.T) {
	for name, c := range map[string]struct {
		lines []string
		want  []string
	}{
		"refusals left out": {[]string{fact(46, "refuse", `"why":"left-out","count":7`)}, []string{"refused 0+", "7 refusals left out"}},
		"openings left out": {[]string{fact(46, "left-out", `"dir":"in","proto":"udp","count":3`)}, []string{"opened  0+", "3 openings left out"}},
		"an unknown of":     {[]string{fact(46, "left-out", `"of":"close","count":3`)}, []string{"refused 0+", "opened  0+", "1 lines not read"}},
		"no JSON":           {[]string{"sealab-tether: hello", fact(46, "surprise", `"x":1`)}, []string{"refused 0+", "opened  0+", "2 lines not read"}},
		"a long line":       {[]string{strings.Repeat("x", 3<<20)}, []string{"1 lines not read"}},
	} {
		t.Run(name, func(t *testing.T) {
			sim := factScreen(t, newFactFeed(c.lines...), 80, 30)
			wait(t, sim, "refused ")
			key(sim, tcell.KeyTab, 0)
			key(sim, tcell.KeyDown, 0)
			if name == "openings left out" {
				key(sim, tcell.KeyDown, 0)
			}
			key(sim, tcell.KeyRight, 0)
			for _, w := range c.want {
				wait(t, sim, w)
			}
		})
	}
}

// The lookups that sealab-tether left out are no refusal and no opening, and no line
// that the view cannot read. The refusal after them says that they are read.
func TestTheLookupsLeftOutAreNotShown(t *testing.T) {
	sim := factScreen(t, newFactFeed(
		fact(46, "open", `"dir":"out","proto":"tls","addr":"192.0.2.1","port":443,"name":"example.com"`),
		fact(46, "left-out", `"of":"resolve","count":365`),
		refuseName(47, "example.org"),
	), 80, 30)
	wait(t, sim, "1×  example.org")
	key(sim, tcell.KeyTab, 0)
	presses(sim, tcell.KeyDown, 3)
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "1×  example.com:443")
	wantPart(t, sim,
		"command 3  claude --print brief",
		"refused 1  example.org",
		"opened  1",
		"  "+shownTime(46)+"  1×  example.com:443 tls  -  up 0 B  down 0 B",
		"tethers 3  /llm, /web, /zed",
	)
	screenLacks(t, sim, "left out")
	screenLacks(t, sim, "not read")
}

// 1,000 lines at the start can have older ones before them.
func TestAThousandLinesAtTheStartSaysThatOlderFactsAreNotRead(t *testing.T) {
	var lines []string
	for i := range 1000 {
		lines = append(lines, refuseName(i%60, "example.org"))
	}
	sim := factScreen(t, newFactFeed(lines...), 80, 30)
	wait(t, sim, "refused 1+")
	wait(t, sim, "older facts not read")
	wait(t, sim, "1000×  example.org")
	fewer := factScreen(t, newFactFeed(lines[:999]...), 80, 30)
	wait(t, fewer, "999×  example.org")
	screenLacks(t, fewer, "older facts")
}

// A section holds at most 256 places: the oldest go.
func TestASectionHoldsAtMost256Places(t *testing.T) {
	var lines []string
	for i := range 257 {
		lines = append(lines, refuseName(i%60, fmt.Sprintf("h%03d.example.org", i)))
	}
	sim := factScreen(t, newFactFeed(lines...), 80, 30)
	wait(t, sim, "refused 256+")
	key(sim, tcell.KeyTab, 0)
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyEnd, 0)
	presses(sim, tcell.KeyUp, 2)
	wait(t, sim, "1 places left out")
	screenLacks(t, sim, "h000.example.org")
}

// An address of one name has that name, and one of two names has none. An
// address of IPv6 is in brackets, and a fact that came in has "in".
func TestAnAddressHasTheNameThatItAloneResolvedTo(t *testing.T) {
	resolve := func(name, addr string) string {
		return fact(40, "resolve", `"name":"`+name+`","type":"A","addrs":["`+addr+`"],"allowance":"x"`)
	}
	sim := factScreen(t, newFactFeed(
		resolve("one.example.com", "192.0.2.1"),
		resolve("two.example.com", "192.0.2.2"),
		resolve("three.example.com", "192.0.2.2"),
		refuseAddr(46, "192.0.2.1", 80),
		refuseAddr(47, "192.0.2.2", 80),
		refuseAddr(48, "2001:db8::1", 443),
		fact(49, "refuse", `"dir":"in","proto":"udp","addr":"192.0.2.3","why":"not-asked-for"`),
	), 100, 30)
	wait(t, sim, "192.0.2.1:80 tcp       no tether      one.example.com")
	wait(t, sim, "[2001:db8::1]:443 tcp")
	wait(t, sim, "in 192.0.2.3 udp       not asked for")
	for _, l := range text(sim) {
		if strings.Contains(l, "192.0.2.2:80") && strings.Contains(l, "example.com") {
			t.Errorf("an address of two names has one: %q", l)
		}
	}
}

// A name of a fact is the text of a task: it has no control character, no
// escape sequence and no tag that the screen reads.
func TestANameOfAFactIsBounded(t *testing.T) {
	sim := factScreen(t, newFactFeed(refuseName(46, `a\u0007\u001b[31m[::b][red]x.example.org`)), 120, 30)
	wait(t, sim, "a??[31m[::b][red]x.example.org")
}

// A small pane has the count of the refusals in its one line, in red, and
// nothing when there is none. Tab shows the part.
func TestASmallPaneSaysHowManyPlacesWereRefused(t *testing.T) {
	sim := factScreen(t, newFactFeed(brief3...), 80, 23)
	wait(t, sim, "tttt0001  reach  running  3 refused")
	wantLook(t, sim, "tttt0001", "3 refused", red, 0, dim|rev)
	screenLacks(t, sim, "command ")
	key(sim, tcell.KeyTab, 0)
	wait(t, sim, "refused 3")

	none := factScreen(t, newFactFeed(), 80, 23)
	wait(t, none, "tttt0001  reach  running  -")
	time.Sleep(200 * time.Millisecond)
	screenLacks(t, none, " refused")
}

// The word refused has no color, and its count, its places and its lines are
// red when the count is above 0. NO_COLOR shows no color.
func TestARefusalIsRed(t *testing.T) {
	sim := factScreen(t, newFactFeed(brief3...), 80, 30)
	wait(t, sim, "refused 3")
	wantLook(t, sim, "refused 3", "refused", plain, 0, dim|rev)
	wantLook(t, sim, "refused 3", "3", red, 0, dim|rev)
	wantLook(t, sim, "example.org", "example.org", red, 0, dim|rev)
	wantLook(t, sim, "opened", "example.com", plain, 0, dim|rev)
	key(sim, tcell.KeyTab, 0)
	presses(sim, tcell.KeyDown, 1)
	key(sim, tcell.KeyLeft, 0)
	// The selected line has one style.
	wantLook(t, sim, "refused 3", "example.org", plain, rev, dim)
	key(sim, tcell.KeyDown, 0)
	wantLook(t, sim, "refused 3", "example.org", red, 0, dim|rev)

	mono := initialized(80, 30)
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	socket := serveHost(t, tetheredHost(newFactFeed(brief3...)))
	go func() {
		RunView(ctx, socket, fewColors{monochrome{mono}, 0}, rex.View{Kind: rex.Task, ID: "tttt0001"})
		close(ended)
	}()
	t.Cleanup(func() { cancel(); <-ended })
	wait(t, mono, "refused 3")
	wait(t, mono, "example.org")
	waitFor(t, "no color", func() bool { return noColorOnScreen(mono) == "" })
}

// At a task's socket the view of a task that it started shows the same.
func TestTheViewOfATaskAtATasksSocketShowsTheFacts(t *testing.T) {
	h := tetheredHost(newFactFeed(brief3...))
	h.self = "selfself"
	sim, _ := sizedView(t, serveHost(t, h), rex.View{Kind: rex.Task, ID: "tttt0001"}, 80, 30)
	wait(t, sim, "refused 3")
	wait(t, sim, "example.org")
}

// A folded section lists its places alone, and no last line of it. Why is a
// refusal's alone: an open with that reason is still an opening.
func TestAFoldedSectionListsItsPlacesAlone(t *testing.T) {
	sim := factScreen(t, newFactFeed(
		fact(46, "open", `"dir":"out","proto":"tls","addr":"192.0.2.1","port":443,"name":"example.com","why":"left-out"`),
		fact(46, "left-out", `"count":3`),
		refuseName(47, "example.org"),
	), 80, 30)
	wantPart(t, sim,
		"command  3  claude --print brief",
		"refused  1",
		"  "+shownTime(47)+"  1×  example.org  no tether",
		"opened  1+  example.com:443",
		"tethers  3  /llm, /web, /zed",
	)
}

// The one line of a small pane reads tags, for the color of the refusals. A
// label of a task is no tag there, and none in a large pane.
func TestALabelIsNoTagInTheUpperPartOfATask(t *testing.T) {
	for _, height := range []int{23, 30} {
		h := tetheredHost(newFactFeed())
		h.show = func(id string) (int, string) {
			return 200, `{"id":"` + id + `","label":"[red]x","state":"running"}`
		}
		sim, _ := sizedView(t, serveHost(t, h), rex.View{Kind: rex.Task, ID: "tttt0001"}, 80, height)
		wait(t, sim, "[red]x")
		wantLook(t, sim, "[red]x", "x", plain, 0, rev)
	}
}

// The Runner reads the end of a log before its answer begins. A fact written
// after the view asked and before that read is one of those 1,000 lines.
func TestAFactWrittenWhileTheCallIsAnsweredCountsForTheThousand(t *testing.T) {
	var lines []string
	for i := range 999 {
		lines = append(lines, refuseName(i%60, "example.org"))
	}
	feed := newFactFeed(lines...)
	feed.arrive = func(*http.Request) {
		now := time.Now().UTC().Format(time.RFC3339Nano)
		feed.send(`{"t":"` + now + `","ev":"refuse-name","name":"example.org","why":"no-allowance"}`)
	}
	sim := factScreen(t, feed, 80, 30)
	wait(t, sim, "1000×  example.org")
	wait(t, sim, "refused 1+")
	wait(t, sim, "older facts not read")
}

// An answer of nearly 1 MiB can lack older facts, with fewer than 1,000 lines.
func TestNearlyAMiBAtTheStartSaysThatOlderFactsAreNotRead(t *testing.T) {
	var lines []string
	for range 300 {
		lines = append(lines, fact(46, "refuse-name", `"name":"example.org","why":"no-allowance","pad":"`+strings.Repeat("x", 3400)+`"`))
	}
	sim := factScreen(t, newFactFeed(lines...), 80, 30)
	wait(t, sim, "300×  example.org")
	wait(t, sim, "refused 1+")
	wait(t, sim, "older facts not read")
	fewer := factScreen(t, newFactFeed(lines[:270]...), 80, 30)
	wait(t, fewer, "270×  example.org")
	screenLacks(t, fewer, "older facts")
}

// A line of opened has the sums of its close facts, and counts the closes when
// they are more than the opens: a read can lack an open.
func TestTheClosesOfAPlaceAreCountedAndSummed(t *testing.T) {
	closed := func(up, down int) string {
		return fact(46, "close", fmt.Sprintf(`"dir":"out","proto":"tls","addr":"192.0.2.1","port":443,"name":"example.com","up":%d,"down":%d`, up, down))
	}
	sim := factScreen(t, newFactFeed(closed(1000, 2000), closed(1048, 5000)), 100, 30)
	wait(t, sim, "opened  1")
	key(sim, tcell.KeyTab, 0)
	presses(sim, tcell.KeyDown, 2)
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "2×  example.com:443 tls  -  up 2.0 KiB  down 6.8 KiB")
}

// A task that the host lost has no facts, and the counts end with +: the host
// says so in Show, or Output does not know the task.
func TestTheCountsOfALostTaskEndWithAPlus(t *testing.T) {
	for name, set := range map[string]func(h *host){
		"lost in Show": func(h *host) {
			show := h.show
			h.show = func(id string) (int, string) {
				code, body := show(id)
				return code, strings.Replace(body, `"state":"running"`, `"state":"ended","reason":"lost"`, 1)
			}
		},
		"not found in Output": func(h *host) {
			h.output = func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(404)
				io.WriteString(w, `{"code":"not_found","message":"no task"}`)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := tetheredHost(newFactFeed())
			set(h)
			sim, _ := sizedView(t, serveHost(t, h), rex.View{Kind: rex.Task, ID: "tttt0001"}, 80, 30)
			wait(t, sim, "refused 0+")
			wait(t, sim, "opened  0+")
		})
	}
}

// Before the first answer the view has no count.
func TestASectionHasNoCountBeforeTheFirstAnswer(t *testing.T) {
	feed := newFactFeed()
	feed.arrive = func(r *http.Request) { <-r.Context().Done() }
	sim := factScreen(t, feed, 80, 30)
	wait(t, sim, "refused …")
	wait(t, sim, "opened  …")
}
