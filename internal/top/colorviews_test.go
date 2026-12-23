package top

import (
	"fmt"
	"strings"
	"testing"

	"github.com/rivo/tview"

	"tangled.org/olix0r.net/sealab/internal/rex"
	"tangled.org/olix0r.net/sealab/internal/rex/rextest"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

// A call of rex that failed takes the line of status in red, as a failed read
// does: the text is the text of the failure, and the bar knows that it is one.
func TestAFailedCallOfRexTakesTheLineInRed(t *testing.T) {
	s := rextest.New(t, `echo 'Error: no server' >&2; exit 1`)
	socket := serveHost(t, teamHost())
	sim, _ := screen(t, socket, WithRex(stubRex(t, s, socket)))
	clickOn(t, sim, "tttt0001   lead")
	rune_(sim, 'o')
	wait(t, sim, "rex split failed: Error: no server")
	wantLook(t, sim, "rex split failed", "rex split failed: Error: no server", red, 0, rev|dim)
}

// An answer to a key that did nothing is no failure: it has the text color.
func TestAnAnswerToAKeyIsTheTextColor(t *testing.T) {
	sim, _ := traceScreen(t, serveHost(t, traceHost(threeTools())), 140, 30, "")
	wait(t, sim, "root-a")
	clickOn(t, sim, "root-a")
	selected(t, sim, "root-a")
	rune_(sim, 'o')
	wait(t, sim, "this line is no task")
	wantLook(t, sim, "this line is no task", "this line is no task", plain, 0, rev|dim)
	if got := anyColorIs(sim, red); got != "" {
		t.Errorf("an answer is red: %s", got)
	}
}

// A view of a trace colors a task that runs green, with its bar to the edge,
// and a task that ended well dim.
func TestTheViewOfATraceColorsWhatRunsAndWhatEnded(t *testing.T) {
	life := sp(w1Path, "system", sid(1), "", otlp.TaskSpanName, 0, 0)
	life.Open = true
	closed := sp(w2Path, "system", sid(2), "", otlp.TaskSpanName, 0, 100)
	sim, _ := traceScreen(t, serveHost(t, traceHost([]readapi.Span{life, closed})), 100, 30, "")
	wait(t, sim, "worker", "open")
	clickOn(t, sim, "reviewer")
	selected(t, sim, "reviewer")
	wantLook(t, sim, "worker", "worker", green, 0, dim|rev)
	wantLook(t, sim, "worker", "█", green, 0, dim|rev)
	clickOn(t, sim, "worker")
	selected(t, sim, "worker")
	wantLook(t, sim, "reviewer", "reviewer", plain, dim, rev)
}

// The realm of a line is blue, the count of the hidden spans is dim, and a
// span that the trace lacks is a yellow fact.
func TestTheViewOfATraceColorsTheRealmTheCountAndAMissedSpan(t *testing.T) {
	sim, _ := traceScreen(t, serveHost(t, traceHost(driverTrace())), 140, 30, sid(999))
	wait(t, sim, "no span "+sid(999))
	wait(t, sim, "driver-earlyanswer", "+2")
	clickOn(t, sim, "worker")
	selected(t, sim, "worker")
	wantLook(t, sim, "driver-earlyanswer", "+2", plain, dim, rev)
	wantLook(t, sim, "q Quit", "no span "+sid(999), yellow, 0, rev|dim)
}

// The view of a host colors the realm blue and says in yellow that Follow
// starts again.
func TestTheViewOfAHostColorsTheRealmAndAFollowThatStartsAgain(t *testing.T) {
	traces, lines := jobs(1, false)
	traces[traceID] = driverTrace()
	h := realmHost(traces, append(lines, exportLine(dPath, otlpSpan(traceID, sid(2), otlp.TaskSpanName)))...)
	sim := hostScreen(t, h, 140, 30)
	wait(t, sim, "team driver-earlyanswer", "+12")
	clickOn(t, sim, "job-0")
	selected(t, sim, "job-0")
	wantLook(t, sim, "driver-earlyanswer", "team", blue, 0, dim|rev)
	wantLook(t, sim, "driver-earlyanswer", "+12", plain, dim, rev)
	close(h.feed)
	wait(t, sim, "Follow starts again")
	wantLook(t, sim, "q Quit", "Follow starts again", yellow, 0, rev|dim)
}

// A call of a tool that did not fail is cyan.
func TestTheViewOfATaskColorsATool(t *testing.T) {
	sim := openTask(t, false)
	clickOn(t, sim, "session")
	selected(t, sim, "session")
	wantLook(t, sim, "50ms", "claude_code.tool", cyan, 0, dim|rev)
}

// The view of a span says in yellow that no read service answers.
func TestTheViewOfASpanColorsItsFacts(t *testing.T) {
	h := traceHost(threeTools())
	sim, _ := spanScreen(t, serveHost(t, h), 140, 30, sid(13))
	wait(t, sim, "2 of 3")
	wantLook(t, sim, "q Quit", "2 of 3 siblings", plain, 0, dim|rev)
	sim, _ = spanScreen(t, serveHost(t, traceHost(threeTools())), 140, 30, sid(999))
	wait(t, sim, "no span "+sid(999))
	wantLook(t, sim, "q Quit", "no span "+sid(999), yellow, 0, rev|dim)
	h = traceHost(threeTools())
	h.read = ""
	sim, _ = spanScreen(t, serveHost(t, h), 140, 30, sid(13))
	wait(t, sim, "no read service")
	wantLook(t, sim, "q Quit", "no read service", yellow, 0, rev|dim)
}

// The view of the usage says in yellow since when the counts are whole, and
// that no read service answers.
func TestTheUsageColorsItsFacts(t *testing.T) {
	st := threeModels()
	st.after = "2026-12-15T09:30:00Z"
	sim, _ := usageScreen(t, usageHost(st), rex.View{Kind: rex.Usage, ID: "rrrr0001"}, 110, 30)
	wait(t, sim, "whole since 09:30")
	wantLook(t, sim, "q Quit", "whole since 09:30", yellow, 0, rev|dim)
	h := usageHost(threeModels())
	h.read = ""
	sim, _ = usageScreen(t, h, rex.View{Kind: rex.Usage}, 110, 30)
	wait(t, sim, "no read service")
	wantLook(t, sim, "q Quit", "no read service", yellow, 0, rev|dim)
}

// The view of an output says in yellow that the Runner cut it and that the
// task is removed.
func TestTheOutputColorsItsFacts(t *testing.T) {
	p := newPrinter("one\n", "")
	p.end, p.dropped = true, 77
	sim, _ := viewScreen(t, serveHost(t, p.hostOf()), outputTarget)
	wait(t, sim, "cut by the Runner")
	wantLook(t, sim, "q Quit", "cut by the Runner", yellow, 0, rev|dim)
	p = newPrinter("one\n", "")
	sim, _ = viewScreen(t, serveHost(t, p.hostOf()), outputTarget)
	wait(t, sim, "║one")
	p.set(func() { p.gone = true; p.cut++ })
	wait(t, sim, "removed")
	wantLook(t, sim, "q Quit", "removed", yellow, 0, rev|dim)
}

// the line / in the tree is bold.
func TestTotalInTheTreeIsBold(t *testing.T) {
	sim, _ := topScreen(t, serveHost(t, colorHost()), 140)
	wait(t, sim, "tttt0001   lead")
	wantLook(t, sim, rootRow, "/", plain, bold, dim)
	if s := strings.Join(text(sim), "\n"); !strings.Contains(s, rootRow) {
		t.Fatal("no the line /")
	}
}

// Each state that lasts is a fact that a person should know, and a count is
// none: the line of status draws the first in yellow.
func TestAStateIsAWarningAndACountIsNot(t *testing.T) {
	cut := func() (string, string) { return "newest 200 of 300 traces", "200 traces" }
	whole := func() (string, string) { return "", "3 traces" }
	for _, c := range []struct {
		want string
		warn bool
		tv   *traceView
	}{
		{"removed", true, &traceView{lack: "removed"}},
		{"no read service", true, &traceView{traceData: &traceData{noReader: true}}},
		{"no path", true, &traceView{traceData: &traceData{noPath: "no path"}}},
		{"newest 200 of 300 traces", true, &traceView{kind: realmKind, realmFact: cut}},
		{fmt.Sprintf("first %d spans", maxTraceSpans), true, &traceView{traceData: &traceData{cut: true, read: true, count: 2}}},
		{"Follow starts again", true, &traceView{traceData: &traceData{followErr: "eof"}}},
		{"no span", true, &traceView{missed: "no span"}},
		{"3 traces", false, &traceView{kind: realmKind, realmFact: whole}},
		{"1 span", false, &traceView{traceData: &traceData{read: true, count: 1}}},
		{"2 spans", false, &traceView{traceData: &traceData{read: true, count: 2}}},
	} {
		if c.tv.traceData == nil {
			c.tv.traceData = &traceData{}
		}
		if fact, warn := c.tv.fact(); fact != c.want || warn != c.warn {
			t.Errorf("the fact is %q with the warning %v, want %q with %v", fact, warn, c.want, c.warn)
		}
	}
	v := newTestView(t)
	v.gone = true
	v.fillStatus()
	if v.status.fact != "removed" || !v.status.warn {
		t.Errorf("a removed realm in the tree: %q with the warning %v", v.status.fact, v.status.warn)
	}
	v.gone, v.filterOn = false, "worker"
	v.fillStatus()
	if v.status.warn {
		t.Error("a filter is a warning")
	}
}

// In each view that opens another, a failed call of rex is red, and the
// answer to a key after it is not.
func TestEachViewShowsAFailedCallInRedAndAnAnswerInTheTextColor(t *testing.T) {
	ctx, app := t.Context(), tview.NewApplication()
	tv := newTraceView(ctx, app, nil, nil, rex.View{Kind: rex.Trace, ID: traceID}, nil)
	sv := newSpanView(ctx, app, nil, nil, rex.View{Kind: rex.Span, ID: traceID, Span: sid(1)}, nil)
	uv := newUsageView(ctx, app, nil, rex.View{Kind: rex.Usage}, nil)
	v := newTestView(t)
	for name, c := range map[string]struct {
		view sayer
		bar  *statusBar
	}{"trace": {tv, tv.status}, "span": {sv, sv.status}, "usage": {uv, uv.status}, "tree": {v, v.status}} {
		c.view.fail("rex split failed")
		if c.bar.takes != "rex split failed" || !c.bar.failed {
			t.Errorf("%s: a failure shows %q with failed %v", name, c.bar.takes, c.bar.failed)
		}
		c.view.say("this key does nothing here")
		if c.bar.takes != "this key does nothing here" || c.bar.failed {
			t.Errorf("%s: an answer shows %q with failed %v", name, c.bar.takes, c.bar.failed)
		}
	}
}

// The times of the lines in the view of a host are dim.
func TestTheTimesOfTheSpansAreDim(t *testing.T) {
	traces, lines := jobs(2, false)
	sim := hostScreen(t, realmHost(traces, lines...), 140, 30)
	wait(t, sim, "job-0")
	wait(t, sim, "job-1")
	clickOn(t, sim, "job-1")
	selected(t, sim, "job-1")
	wantLook(t, sim, "job-0", clockMin(0), plain, dim, rev)
}

// In the view of the usage the head SHARE, a zero of a row, what the bars
// count and their times are dim.
func TestTheUsageDimsWhatIsToLookUp(t *testing.T) {
	sim, _ := usageScreen(t, usageHost(threeModels()), rex.View{Kind: rex.Usage, ID: "rrrr0001"}, 110, 30)
	wait(t, sim, "TOTAL")
	wait(t, sim, "OUT by")
	wantLook(t, sim, "MODEL", "SHARE", plain, dim, rev)
	wantLook(t, sim, "qwen.gguf", " 0% ", plain, dim, rev)
	wantLook(t, sim, "OUT by", "OUT by", plain, dim, rev)
	wantLook(t, sim, "║15 ", "15", plain, dim, rev)
}

// How a task ended is an ordinary fact of its output: the text color.
func TestHowATaskEndedIsTheTextColor(t *testing.T) {
	p := newPrinter("one\n", "")
	p.end = true
	sim, _ := viewScreen(t, serveHost(t, p.hostOf()), outputTarget)
	wait(t, sim, "exited")
	wantLook(t, sim, "q Quit", "exited", plain, 0, rev|dim|bold)
}
