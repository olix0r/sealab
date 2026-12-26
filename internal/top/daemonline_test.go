package top

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"

	"tangled.org/olix0r.net/sealab/internal/rex"
	"tangled.org/olix0r.net/sealab/internal/rex/rextest"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

// runningDaemon is a snapshot with the daemon dddd0001 whose task tttt0001
// runs, the task tttt0002 that tttt0001 ran, and the task tttt0003 that the
// daemon ran before and that ended.
func runningDaemon() *snapshot {
	mem := uint64(2048)
	return &snapshot{
		realms: []realm{{ID: "rrrr0001", Name: "team"}},
		tasks: []task{
			{ID: "dddd0001", Realm: "team", Label: "bot", State: "running", daemon: true, of: daemon{ID: "dddd0001", Name: "bot", State: "running", Task: "tttt0001"}},
			{ID: "tttt0001", Realm: "team", Below: "dddd0001", State: "running", MemoryBytes: &mem},
			{ID: "tttt0002", Realm: "team", Below: "tttt0001", State: "running"},
			{ID: "tttt0003", Realm: "team", Below: "dddd0001", State: "exited"},
		},
		rows: []readapi.UsageRow{
			{Path: "/rrrr0001/dddd0001/tttt0001", Model: "big", Calls: 5, InputTokens: 10},
			{Path: "/rrrr0001/dddd0001/tttt0001/tttt0002", Model: "small", Calls: 3, InputTokens: 4},
		},
	}
}

// A daemon whose task runs is one line, with the use of the task, and the
// tasks that the task ran stand one step below the daemon.
func TestARunningDaemonIsOneLineWithTheUseOfItsTask(t *testing.T) {
	var got []string
	byName := map[string]line{}
	for _, l := range runningDaemon().treeLines(nil) {
		got = append(got, strings.Repeat(" ", l.depth)+l.name)
		byName[l.name] = l
	}
	if want := "team| dddd0001|  tttt0002|  tttt0003|/"; strings.Join(got, "|") != want {
		t.Fatalf("the lines are %q, want %q", strings.Join(got, "|"), want)
	}
	d := byName["dddd0001"]
	if d.sums.calls != 5 || !d.use.hasMem || d.use.mem != 2048 {
		t.Errorf("the daemon's line has calls %d and use %+v, want the use of its task", d.sums.calls, d.use)
	}
	if d.opens == nil || d.opens.name != "tttt0001" {
		t.Errorf("the daemon's line opens %+v, want tttt0001", d.opens)
	}
}

// A daemon whose task starts is one line with it, as one whose task runs.
func TestAStartingDaemonIsOneLineWithItsTask(t *testing.T) {
	s := runningDaemon()
	s.tasks[0].State, s.tasks[0].of.State, s.tasks[1].State = "starting", "starting", "starting"
	var got []string
	var d line
	for _, l := range s.treeLines(nil) {
		got = append(got, strings.Repeat(" ", l.depth)+l.name)
		if l.name == "dddd0001" {
			d = l
		}
	}
	if want := "team| dddd0001|  tttt0002|  tttt0003|/"; strings.Join(got, "|") != want {
		t.Fatalf("the lines are %q, want %q", strings.Join(got, "|"), want)
	}
	if d.stateText != "star" || !strings.HasPrefix(d.detail, "starting") || !strings.HasSuffix(d.detail, ", task tttt0001") {
		t.Errorf("the daemon's line has the cell %q and the detail %q", d.stateText, d.detail)
	}
}

// The sums of a realm and of the line / count the task once, and the line of a
// folded daemon counts its task and the tasks below it.
func TestTheSumsOfARunningDaemonCountTheTaskOnce(t *testing.T) {
	lines := runningDaemon().treeLines(nil)
	for _, l := range lines {
		if (l.kind == realmLine || l.kind == totalLine) && l.sums.calls != 8 {
			t.Errorf("%s counts %d calls, want 8", l.name, l.sums.calls)
		}
	}
	v := &view{all: lines, folded: map[string]bool{"daemon dddd0001": true}}
	if got := v.foldedSums(lines[1]).calls; got != 8 {
		t.Errorf("the folded daemon counts %d calls, want 8", got)
	}
}

// The filter finds the line of a running daemon by the id of its task.
func TestTheFilterFindsARunningDaemonByTheIDOfItsTask(t *testing.T) {
	if got := names(filtered(runningDaemon().treeLines(nil), "tttt0001")); got != "team dddd0001 /" {
		t.Errorf("the filter keeps %q", got)
	}
}

// A daemon that waits is one line, and its ended tasks stand below it.
func TestAWaitingDaemonKeepsItsLine(t *testing.T) {
	s := runningDaemon()
	s.tasks[0].of = daemon{ID: "dddd0001", State: "waiting"}
	s.tasks = s.tasks[:2]
	var got []string
	for _, l := range s.lines(nil) {
		got = append(got, strings.Repeat(" ", l.depth)+l.name)
	}
	if want := "team| dddd0001|  tttt0001|/"; strings.Join(got, "|") != want {
		t.Errorf("the lines are %q, want %q", strings.Join(got, "|"), want)
	}
}

// The keys of the one line open the running task, and i says its id.
func TestTheKeysOfARunningDaemonOpenItsTask(t *testing.T) {
	h := teamHost()
	h.tasks = `{"tasks":[
	 {"id":"tttt0001","realm":"team","below":"dddd0001","state":"running","network":"inet","started_at":"2026-12-14T10:00:00Z","trace_id":"` + strings.Repeat("a", 32) + `"}],
	 "daemons":[{"id":"dddd0001","name":"bot","realm":"team","state":"running","task":"tttt0001","network":"inet"}]}`
	s := rextest.New(t, "")
	socket := serveHost(t, h)
	sim, _ := screen(t, socket, WithRex(stubRex(t, s, socket)))
	wantCells(t, sim, "dddd0001   &bot", "run", "-", "inet")
	for _, l := range text(sim) {
		if strings.Contains(l, "tttt0001") && !strings.Contains(l, "dddd0001") {
			t.Fatalf("the task has a line of its own: %q", l)
		}
	}
	clickOn(t, sim, "dddd0001   &bot")
	rune_(sim, 'i')
	wait(t, sim, "running", "task tttt0001")
	key(sim, tcell.KeyEnter, 0)
	rune_(sim, 't')
	waitFor(t, "the calls", func() bool { return len(s.Calls()) == 2 })
	if got, want := s.Calls()[0], openView(socket, "below", ownBlock, rex.View{Kind: rex.Task, ID: "tttt0001"}); !reflect.DeepEqual(got, want) {
		t.Errorf("Enter: rex got\n%q\nwant\n%q", got, want)
	}
	if got := s.Calls()[1]; got[len(got)-1] != strings.Repeat("a", 32) || got[len(got)-2] != "trace" {
		t.Errorf("t: rex got\n%q", got)
	}
}

// The lookups by task id read lines, which keeps the running task of a daemon
// as a line of its own.
func TestTheLookupsFindTheRunningTaskOfADaemon(t *testing.T) {
	snap := runningDaemon()
	snap.tasks[1].TraceID = strings.Repeat("a", 32)
	if path, _, err := (&traceView{traceData: &traceData{}}).taskPlan("tttt0001", snap); path != "/rrrr0001/dddd0001/tttt0001" || err != nil {
		t.Errorf("taskPlan = %q, %v", path, err)
	}
	if _, e := snap.usageTargetOf(rex.View{Kind: rex.UsageTask, ID: "tttt0001"}); e != nil {
		t.Errorf("usageTargetOf: %v", e)
	}
	if got := runningTraces(snap, "/rrrr0001"); len(got) != 1 {
		t.Errorf("runningTraces = %q, want the trace of tttt0001", got)
	}
}

// A daemon that runs is work, though its task has no line of its own, and the
// name of a task below it holds the daemon's. A daemon that waits is none.
func TestADaemonThatRunsIsWorkOfTheMark(t *testing.T) {
	s := runningDaemon()
	s.tasks = s.tasks[:2]
	s.tasks[1].State = "running"
	v := newTestView(t)
	v.update(s, nil)
	if !v.running() {
		t.Errorf("a daemon whose task runs did not make the tree run")
	}
	if got := v.work(); !slices.Equal(got, []string{"team/task bot"}) {
		t.Errorf("the work is %q, want the daemon", got)
	}
	s = runningDaemon()
	s.tasks = s.tasks[:3]
	s.tasks[2].Label = "sub"
	v.update(s, nil)
	if got := v.work(); !slices.Equal(got, []string{"team/task bot", "team/task bot/task sub"}) {
		t.Errorf("the work is %q, want the daemon and the task below it", got)
	}
	s = runningDaemon()
	s.tasks = s.tasks[:1]
	s.tasks[0].State, s.tasks[0].of.State, s.tasks[0].of.Task = "waiting", "waiting", ""
	v.update(s, nil)
	if v.running() || len(v.work()) != 0 {
		t.Errorf("a daemon that waits is work: running %v, work %q", v.running(), v.work())
	}
}
