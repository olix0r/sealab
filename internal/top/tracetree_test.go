package top

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

var noon = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

// sp is a span of Trace that starts ms milliseconds after noon and lasts
// dur milliseconds.
func sp(path, speaker, id, parent, name string, ms, dur int) readapi.Span {
	return readapi.Span{Speaker: speaker, Path: path, SpanID: id, ParentSpanID: parent, Name: name,
		Start: noon.Add(time.Duration(ms) * time.Millisecond).Format(time.RFC3339Nano), DurationNS: int64(dur) * int64(time.Millisecond)}
}

func sid(n int) string { return fmt.Sprintf("%016x", n) }

// driverTrace is a driver with two workers and their tools: the call of
// Spawn above the life of the driver, and below it a session with a turn
// that calls Spawn twice, each call above the life of a worker, and each
// worker with a session, a turn and two tools.
func driverTrace() []readapi.Span {
	d, w1, w2 := "/r/d", "/r/d/w1", "/r/d/w2"
	out := []readapi.Span{
		sp("/", "system", sid(1), "", "sealab.task/Spawn", 0, 200),
		sp(d, "system", sid(2), sid(1), otlp.TaskSpanName, 0, 2000),
		sp(d, "task", sid(3), sid(2), "session", 10, 1900),
		sp(d, "task", sid(4), sid(3), "turn", 20, 1800),
		sp(d, "system", sid(5), sid(4), "sealab.task/Spawn", 30, 10),
		sp(d, "system", sid(6), sid(4), "sealab.task/Spawn", 40, 10),
	}
	for i, w := range []string{w1, w2} {
		b := 10 * (i + 1)
		out = append(out,
			sp(w, "system", sid(b+100), sid(5+i), otlp.TaskSpanName, 50, 1000),
			sp(w, "task", sid(b+101), sid(b+100), "session", 60, 900),
			sp(w, "task", sid(b+102), sid(b+101), "turn", 70, 800),
			sp(w, "task", sid(b+103), sid(b+102), "tool", 80, 10),
			sp(w, "task", sid(b+104), sid(b+102), "tool", 90, 10),
		)
	}
	return out
}

func picture(ls []tline) []string {
	var out []string
	for _, l := range ls {
		out = append(out, fmt.Sprintf("%s%s %s +%d", strings.Repeat(" ", l.depth), l.s.name, l.s.key.path, l.hidden))
	}
	return out
}

// The first picture of a trace of a team has the tasks alone: the driver and
// its two workers, each folded with the count of what its fold hides. The
// calls that started the tasks show on no line, and no count holds them.
func TestTheFirstPictureOfATraceHasTheTasksAlone(t *testing.T) {
	tr := buildTree(driverTrace())
	got := picture(tr.lines(nil))
	want := []string{
		"sealab.task /r/d +2",
		" sealab.task /r/d/w1 +4",
		" sealab.task /r/d/w2 +4",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("the first picture is\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// Right on the driver shows its children, each folded; Left folds it again.
func TestAnUnfoldShowsTheChildrenEachFolded(t *testing.T) {
	tr := buildTree(driverTrace())
	d := spanKey{"", "/r/d", "system", sid(2)}
	got := picture(tr.lines(map[spanKey]bool{d: true}))
	want := []string{
		"sealab.task /r/d +0",
		" session /r/d +1",
		"  sealab.task /r/d/w1 +4",
		"  sealab.task /r/d/w2 +4",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("after an unfold\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if got := picture(tr.lines(map[spanKey]bool{d: false})); len(got) != 3 {
		t.Errorf("after a fold: %q", got)
	}
}

// A line that is above a task on the screen is the parent of that line.
func TestAFoldedLineHasItsNearestTasksBelowIt(t *testing.T) {
	ls := buildTree(driverTrace()).lines(nil)
	for i, want := range []int{-1, 0, 0} {
		if ls[i].up != want {
			t.Errorf("line %d has the line above it %d, want %d", i, ls[i].up, want)
		}
	}
}

// An error that a fold hides shows on the folded line.
func TestAnErrorThatAFoldHidesShowsOnTheFoldedLine(t *testing.T) {
	in := driverTrace()
	in[len(in)-1].Error = true
	ls := buildTree(in).lines(nil)
	for _, l := range ls {
		want := l.s.key.path == "/r/d/w2"
		if l.hiddenErr != want || l.s.err {
			t.Errorf("%s %s: hiddenErr %v, err %v", l.s.name, l.s.key.path, l.hiddenErr, l.s.err)
		}
	}
}

// A ring of two spans, and a span that is its own parent, end no loop, and
// each span shows once.
func TestARingAndASpanThatIsItsOwnParentShowOnce(t *testing.T) {
	in := []readapi.Span{
		sp("/p", "task", sid(1), sid(2), "a", 0, 10),
		sp("/p", "task", sid(2), sid(1), "b", 1, 10),
		sp("/p", "task", sid(3), sid(3), "self", 2, 10),
		sp("/p", "task", sid(4), sid(3), "child", 3, 10),
	}
	tr := buildTree(in)
	all := map[spanKey]bool{}
	for _, s := range tr.spans {
		all[s.key] = true
	}
	ls := tr.lines(all)
	if len(ls) != 4 {
		t.Fatalf("the lines are %q", picture(ls))
	}
	seen := map[spanKey]bool{}
	for _, l := range ls {
		if seen[l.s.key] {
			t.Errorf("%s shows twice", l.s.name)
		}
		seen[l.s.key] = true
	}
}

// One id in two paths is two spans, and a parent in the own path is the
// parent before one of another path.
func TestOneIdInTwoPathsIsTwoSpans(t *testing.T) {
	in := []readapi.Span{
		sp("/a", "task", sid(1), "", "a1", 0, 10),
		sp("/b", "task", sid(1), "", "b1", 1, 10),
		sp("/b", "task", sid(2), sid(1), "b2", 2, 10),
		sp("/c", "task", sid(3), sid(1), "c3", 3, 10),
	}
	tr := buildTree(in)
	parent := func(name string) string {
		for _, s := range tr.spans {
			if s.name == name {
				if s.parent == nil {
					return ""
				}
				return s.parent.name
			}
		}
		return "?"
	}
	for name, want := range map[string]string{"a1": "", "b1": "", "b2": "b1", "c3": "a1"} {
		if got := parent(name); got != want {
			t.Errorf("the parent of %s is %q, want %q", name, got, want)
		}
	}
}

// A span whose parent the trace does not hold stands below the life of its
// own task when the trace holds it, and else at the left edge.
func TestAnOrphanStandsBelowItsTask(t *testing.T) {
	in := []readapi.Span{
		sp("/r/t", "system", sid(1), "", otlp.TaskSpanName, 0, 100),
		sp("/r/t", "task", sid(2), sid(99), "orphan", 5, 10),
		sp("/r/u", "task", sid(3), sid(98), "alone", 6, 10),
	}
	tr := buildTree(in)
	byName := map[string]*tspan{}
	for _, s := range tr.spans {
		byName[s.name] = s
	}
	if p := byName["orphan"].parent; p == nil || p.name != otlp.TaskSpanName {
		t.Errorf("the orphan of a task has the parent %v", p)
	}
	if byName["alone"].parent != nil {
		t.Error("an orphan with no task has a parent")
	}
	if len(tr.roots) != 2 {
		t.Errorf("%d spans at the left edge, want 2", len(tr.roots))
	}
}

// An orphan below the life of its task does not make a ring when the life
// stands below the orphan.
func TestAnOrphanBelowALifeThatStandsBelowItMakesNoRing(t *testing.T) {
	in := []readapi.Span{
		sp("/r/t", "task", sid(1), sid(99), "orphan", 0, 100),
		sp("/r/t", "system", sid(2), sid(1), otlp.TaskSpanName, 1, 100),
	}
	tr := buildTree(in)
	if got := len(tr.lines(map[spanKey]bool{{"", "/r/t", "task", sid(1)}: true})); got != 2 {
		t.Errorf("%d lines, want 2", got)
	}
}

// Children are in the order of their starts.
func TestChildrenAreInTheOrderOfTheirStarts(t *testing.T) {
	in := []readapi.Span{
		sp("/p", "task", sid(1), "", "top", 0, 100),
		sp("/p", "task", sid(2), sid(1), "late", 50, 10),
		sp("/p", "task", sid(3), sid(1), "early", 5, 10),
	}
	var got []string
	for _, k := range buildTree(in).roots[0].kids {
		got = append(got, k.name)
	}
	if strings.Join(got, ",") != "early,late" {
		t.Errorf("the children are %v", got)
	}
}

// An ask of Run that started one task gives its line to the task, and a call that
// started two shows its own line. A call with an error of its own shows too,
// so that the error does not go. The count of a fold holds none of the calls
// that show on no line.
func TestACallThatStartedOneTaskShowsOnNoLine(t *testing.T) {
	call := func(id int, parent string, ms int) readapi.Span {
		return sp("/", "system", sid(id), parent, otlp.ConnectionSpanName, ms, 5)
	}
	life := func(id, parent int, path string) readapi.Span {
		return sp(path, "system", sid(id), sid(parent), otlp.TaskSpanName, 10, 100)
	}
	one := []readapi.Span{call(1, "", 0), life(2, 1, "/r/a")}
	if got := picture(buildTree(one).lines(nil)); strings.Join(got, "|") != "sealab.task /r/a +0" {
		t.Errorf("a call of one task: %q", got)
	}
	two := []readapi.Span{call(1, "", 0), life(2, 1, "/r/a"), life(3, 1, "/r/b")}
	if got := picture(buildTree(two).lines(nil)); strings.Join(got, "|") != "sealab.connection / +0| sealab.task /r/a +0| sealab.task /r/b +0" {
		t.Errorf("a call of two tasks: %q", got)
	}
	bad := call(1, "", 0)
	bad.Error = true
	if got := picture(buildTree([]readapi.Span{bad, life(2, 1, "/r/a")}).lines(nil)); strings.Join(got, "|") != "sealab.connection / +0| sealab.task /r/a +0" {
		t.Errorf("a call with an error: %q", got)
	}
	other := sp("/", "task", sid(1), "", otlp.ConnectionSpanName, 0, 5)
	if got := picture(buildTree([]readapi.Span{other, life(2, 1, "/r/a")}).lines(nil)); len(got) != 2 {
		t.Errorf("a span of a task that has the name of a call: %q", got)
	}
	// The count of a fold does not hold the call, and the task stands in the
	// place of the call that holds it.
	nest := []readapi.Span{call(1, "", 0), life(2, 1, "/r/a"), sp("/r/a", "task", sid(3), sid(2), "turn", 20, 10), call(4, sid(3), 25), life(5, 4, "/r/a/b")}
	got := picture(buildTree(nest).lines(nil))
	if strings.Join(got, "|") != "sealab.task /r/a +1| sealab.task /r/a/b +0" {
		t.Errorf("a call below a turn: %q", got)
	}
	// through gives the task of a call that has no line.
	tr := buildTree(one)
	if s := tr.roots[0].through(); s.key.path != "/r/a" {
		t.Errorf("through gives %q", s.key.path)
	}
}

// buildTree makes the tree of one trace that has no id.
func buildTree(in []readapi.Span) *tree { return buildForest([]tracePart{{spans: in}}) }
