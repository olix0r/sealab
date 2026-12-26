package top

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

// snap returns the snapshot of lists of realms and tasks, as the Linker
// gives them, and rows of Usage.
func snap(t *testing.T, realms, tasks string, rows ...readapi.UsageRow) *snapshot {
	t.Helper()
	s := &snapshot{reader: "sealab.telemetry.read", rows: rows}
	var r struct{ Realms []realm }
	var k struct{ Tasks []task }
	if err := json.Unmarshal([]byte(realms), &r); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(tasks), &k); err != nil {
		t.Fatal(err)
	}
	s.realms, s.tasks = r.Realms, k.Tasks
	return s
}

// shortLine writes a line as its indent, its name and its sums.
func shortLine(l line) string {
	u := "-"
	if l.use.hasMem {
		u = fmt.Sprint(l.use.mem)
	}
	if l.use.hasCPU {
		u += fmt.Sprintf("/%.2f", l.use.cpu)
	}
	if l.use.hasUsec {
		u += fmt.Sprintf("@%d", l.use.usec)
	}
	return fmt.Sprintf("%s%s %s %s %d %d %d %d %d %s", strings.Repeat(".", l.depth), l.name, dash(l.state), dash(l.path), l.sums.calls, l.sums.input, l.sums.output, l.sums.cacheRead, l.sums.cacheWrite, u)
}

func treeOf(lines []line) string {
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(shortLine(l) + "\n")
	}
	return b.String()
}

func wantTree(t *testing.T, got []line, want ...string) {
	t.Helper()
	if g, w := treeOf(got), strings.Join(want, "\n")+"\n"; g != w {
		t.Errorf("the tree is\n%swant\n%s", g, w)
	}
}

// The tree has the realms by name, each with the calls of its tasks and of
// the realms below it, and below each realm its tasks, the ended ones too.
// A task's line has its own calls. Memory, processor and
// time are the realm's own, as the list gives them for its slice, and not a
// sum of what is below; a realm for which the list gives none shows none.
// the line / sums the lines at the top.
func TestTheTreeSumsEachRealmWithWhatIsBelowIt(t *testing.T) {
	s := snap(t, meteredRealms, fourTasks,
		row("/rrrr0001/rrrr0002/tttt0003", "big", 6, 12, 294, 98255, 1155, "2026-12-14T12:00:18Z"),
		row("/rrrr0001/tttt0001", "big", 5, 10, 244, 81587, 1219, "2026-12-14T11:58:30Z"),
		row("/rrrr0001/tttt0001", "small", 1, 1, 6, 0, 0, "2026-12-14T11:00:00Z"),
		row("/rrrr0001/tttt0002", "big", 5, 10, 430, 76811, 4964, "2026-12-13T12:00:30Z"),
	)
	wantTree(t, s.lines(map[string]float64{"tttt0001": 0.25, "rrrr0001": 0.5}),
		"idle - /rrrr0003 0 0 0 0 0 -",
		".tttt0004 exited /rrrr0003/tttt0004 0 0 0 0 0 -",
		"team - /rrrr0001 17 33 974 256653 7338 26214400/0.50@3000000",
		".sub - /rrrr0001/rrrr0002 6 12 294 98255 1155 8388608@0",
		"..tttt0003 running /rrrr0001/rrrr0002/tttt0003 6 12 294 98255 1155 8388608",
		".tttt0001 running /rrrr0001/tttt0001 6 11 250 81587 1219 16777216/0.25@1000000",
		".tttt0002 exited /rrrr0001/tttt0002 5 10 430 76811 4964 -",
		"/ - / 17 33 974 256653 7338 26214400/0.50@3000000",
	)
}

// The calls of a path that the lists no longer hold count for the deepest
// realm that the lists hold above it. Only a path with no such realm is one
// line at the end. The total holds all of them.
func TestTheCallsOfRemovedPathsAreOneLine(t *testing.T) {
	s := snap(t, twoRealms, fourTasks,
		row("/rrrr0001/tttt0001", "big", 1, 1, 1, 1, 1, "2026-12-14T12:00:00Z"),
		row("/rrrr0001/tttt9999", "big", 2, 2, 2, 2, 2, "2026-12-14T12:00:00Z"),
		row("/rrrr9999/tttt8888", "big", 4, 4, 4, 4, 4, "2026-12-14T12:00:00Z"),
	)
	lines := s.lines(nil)
	if got := shortLine(lines[len(lines)-2]); got != "removed - - 4 4 4 4 4 -" {
		t.Errorf("the line of the removed paths is %q", got)
	}
	if got := shortLine(lines[len(lines)-1]); got != "/ - / 7 7 7 7 7 -" {
		t.Errorf("the total is %q", got)
	}
	if got := shortLine(lines[2]); got != "team - /rrrr0001 3 3 3 3 3 -" {
		t.Errorf("the line of the realm is %q", got)
	}
}

// A row of a realm that the lists no longer hold, below a realm that they
// hold, counts for that realm and for the realms above it. A row of a task
// that is gone counts for the deepest realm above it, and not for the
// removed line.
func TestARemovedPathCountsForTheRealmAboveIt(t *testing.T) {
	s := snap(t, twoRealms, fourTasks,
		row("/rrrr0001/rrrr0007/tttt0007", "big", 1, 1, 1, 1, 1, "2026-12-14T12:00:00Z"),
		row("/rrrr0001/rrrr0002/tttt9999", "big", 2, 2, 2, 2, 2, "2026-12-14T12:00:00Z"),
	)
	wantTree(t, s.lines(nil),
		"idle - /rrrr0003 0 0 0 0 0 -",
		".tttt0004 exited /rrrr0003/tttt0004 0 0 0 0 0 -",
		"team - /rrrr0001 3 3 3 3 3 -",
		".sub - /rrrr0001/rrrr0002 2 2 2 2 2 -",
		"..tttt0003 running /rrrr0001/rrrr0002/tttt0003 0 0 0 0 0 8388608",
		".tttt0001 running /rrrr0001/tttt0001 0 0 0 0 0 16777216@1000000",
		".tttt0002 exited /rrrr0001/tttt0002 0 0 0 0 0 -",
		"/ - / 3 3 3 3 3 -",
	)
}

// A task that a task started with no realm named has a path below that
// task. Its line is below that task's line, with its own sums, and the realm
// sums both.
func TestATaskThatATaskStartedIsBelowIt(t *testing.T) {
	tasks := `{"tasks":[
	 {"id":"tttt0006","realm":"team","below":"tttt0005","state":"running"},
	 {"id":"tttt0005","realm":"team","below":"tttt0001","label":"helper","state":"exited"},
	 {"id":"tttt0001","realm":"team","label":"lead","state":"running"}]}`
	s := snap(t, twoRealms, tasks,
		row("/rrrr0001/tttt0001", "big", 1, 1, 1, 1, 1, "2026-12-14T12:00:00Z"),
		row("/rrrr0001/tttt0001/tttt0005", "big", 2, 2, 2, 2, 2, "2026-12-14T12:00:00Z"),
		row("/rrrr0001/tttt0001/tttt0005/tttt0006", "big", 4, 4, 4, 4, 4, "2026-12-14T12:00:00Z"),
	)
	wantTree(t, s.lines(nil),
		"idle - /rrrr0003 0 0 0 0 0 -",
		"team - /rrrr0001 7 7 7 7 7 -",
		".sub - /rrrr0001/rrrr0002 0 0 0 0 0 -",
		".tttt0001 running /rrrr0001/tttt0001 1 1 1 1 1 -",
		"..tttt0005 exited /rrrr0001/tttt0001/tttt0005 2 2 2 2 2 -",
		"...tttt0006 running /rrrr0001/tttt0001/tttt0005/tttt0006 4 4 4 4 4 -",
		"/ - / 7 7 7 7 7 -",
	)
}

// A line names the models of its calls: one name, or a count of them. A name
// with a "/" shows its last part, a row with no model names none, a realm
// names those of the tasks below it, and a task names its own alone.
func TestALineNamesTheModelsOfItsCalls(t *testing.T) {
	tasks := `{"tasks":[
	 {"id":"tttt0001","realm":"team","state":"running"},
	 {"id":"tttt0002","realm":"team","state":"running"},
	 {"id":"tttt0003","realm":"team","state":"running"},
	 {"id":"tttt0004","realm":"team","state":"running"},
	 {"id":"tttt0005","realm":"team","state":"running"},
	 {"id":"tttt0006","realm":"team","below":"tttt0005","state":"running"},
	 {"id":"tttt0008","realm":"team","state":"running"},
	 {"id":"tttt0009","realm":"team","state":"running"}]}`
	const at = "2026-12-14T12:00:00Z"
	s := snap(t, `{"realms":[{"id":"rrrr0001","name":"team"}]}`, tasks,
		row("/rrrr0001/tttt0008", "/srv/a/m.gguf", 1, 1, 1, 1, 1, at),
		row("/rrrr0001/tttt0008", "/srv/b/m.gguf", 1, 1, 1, 1, 1, at),
		row("/rrrr0001/tttt0009", "/a/b/", 1, 1, 1, 1, 1, at),
		row("/rrrr0001/tttt0001", "big", 1, 1, 1, 1, 1, at),
		row("/rrrr0001/tttt0001", "small", 1, 1, 1, 1, 1, at),
		row("/rrrr0001/tttt0002", "big", 1, 1, 1, 1, 1, at),
		row("/rrrr0001/tttt0003", "/srv/models/m.gguf", 1, 1, 1, 1, 1, at),
		row("/rrrr0001/tttt0004", "", 1, 1, 1, 1, 1, at),
		row("/rrrr0001/tttt0005", "", 1, 1, 1, 1, 1, at),
		row("/rrrr0001/tttt0005", "big", 1, 1, 1, 1, 1, at),
		row("/rrrr0001/tttt0005/tttt0006", "small", 1, 1, 1, 1, 1, at),
		row("/rrrr0009/tttt0007", "/a/b/", 1, 1, 1, 1, 1, at),
		row("/rrrr0009/tttt0007", "/a/c/", 1, 1, 1, 1, 1, at),
	)
	got := map[string]string{}
	for _, l := range s.lines(nil) {
		got[l.name] = modelsOf(l.sums)
	}
	for name, want := range map[string]string{
		"tttt0001": "2 models",
		"tttt0002": "big",
		"tttt0003": "m.gguf",
		"tttt0004": "-",
		"tttt0005": "big",
		"tttt0006": "small",
		"tttt0008": "2 models",
		"tttt0009": "/a/b/",
		"team":     "6 models",
		"removed":  "2 models",
		"/":        "7 models",
	} {
		if got[name] != want {
			t.Errorf("the models of %s are %q, want %q", name, got[name], want)
		}
	}
}

// A task's line sums its own memory, processor and time with those of the
// tasks below it; the realm's line does not sum them, and shows what the list
// gives for the realm, or nothing. the line / sums the lines at the top.
func TestATasksLineSumsTheTasksBelowItAndARealmsDoesNot(t *testing.T) {
	tasks := `{"tasks":[
	 {"id":"tttt0001","realm":"team","label":"lead","state":"running","memory_bytes":100,"cpu_usec":10},
	 {"id":"tttt0005","realm":"team","below":"tttt0001","state":"running","memory_bytes":20,"cpu_usec":5},
	 {"id":"tttt0007","realm":"","state":"running","memory_bytes":1,"cpu_usec":2}]}`
	s := snap(t, `{"realms":[{"id":"rrrr0001","name":"team"}]}`, tasks)
	wantTree(t, s.lines(map[string]float64{"tttt0001": 0.5, "tttt0005": 0.25, "tttt0007": 1}),
		"team - /rrrr0001 0 0 0 0 0 -",
		".tttt0001 running /rrrr0001/tttt0001 0 0 0 0 0 120/0.75@15",
		"..tttt0005 running /rrrr0001/tttt0001/tttt0005 0 0 0 0 0 20/0.25@5",
		"tttt0007 running /tttt0007 0 0 0 0 0 1/1.00@2",
		"/ - / 0 0 0 0 0 1/1.00@2",
	)
}

// A realm whose realm above is not in the list has no path that the view
// knows, so it takes no usage and has no spans: its calls are those of a
// removed path.
func TestARealmWithNoRealmAboveInTheListTakesNoUsage(t *testing.T) {
	s := snap(t, `{"realms":[{"id":"rrrr0009","name":"lost/sub"}]}`, `{"tasks":[{"id":"tttt0009","realm":"lost/sub","state":"running"}]}`,
		row("/rrrr0009/tttt0009", "big", 1, 1, 1, 1, 1, "2026-12-14T12:00:00Z"),
		row("/rrrr0008/rrrr0009/tttt0009", "big", 2, 2, 2, 2, 2, "2026-12-14T12:00:00Z"),
	)
	wantTree(t, s.lines(nil),
		"lost/sub - - 0 0 0 0 0 -",
		".tttt0009 running - 0 0 0 0 0 -",
		"removed - - 3 3 3 3 3 -",
		"/ - / 3 3 3 3 3 -",
	)
}

// The tasks of a realm come in the order of their tokens, the whole input
// and the output, the greatest first, and then of their ids.
func TestTheTasksOfARealmAreInTheOrderOfTheirTokens(t *testing.T) {
	tasks := `{"tasks":[
	 {"id":"tttt0001","realm":"team","state":"running"},
	 {"id":"tttt0002","realm":"team","state":"running"},
	 {"id":"tttt0003","realm":"team","state":"running"},
	 {"id":"tttt0004","realm":"team","state":"running"}]}`
	s := snap(t, `{"realms":[{"id":"rrrr0001","name":"team"}]}`, tasks,
		row("/rrrr0001/tttt0002", "big", 1, 1, 1, 1, 1, "2026-12-14T12:00:00Z"),
		row("/rrrr0001/tttt0003", "big", 1, 1, 1, 500, 1, "2026-12-14T12:00:00Z"),
		row("/rrrr0001/tttt0004", "big", 1, 1, 1, 0, 0, "2026-12-14T12:00:00Z"),
	)
	var order []string
	for _, l := range s.lines(nil) {
		order = append(order, l.name)
	}
	if got := strings.Join(order, " "); got != "team tttt0003 tttt0002 tttt0004 tttt0001 /" {
		t.Errorf("the order is %s", got)
	}
}

// A count of tokens above 9999 is short, and one below it is exact; a sum
// that passes the greatest integer stays at it.
func TestACountIsShortAboveFourDigitsAndASumDoesNotWrap(t *testing.T) {
	for n, want := range map[int64]string{0: "0", 9999: "9999", 10000: "10.0k", 98255: "98.3k", 256653: "256.7k", 1500000: "1.50M",
		999949999: "999.9M", 999950000: "1.00B", 1000000000: "1.00B", 1500000000: "1.50B", 12345678901: "12.3B"} {
		if got := count(n); got != want {
			t.Errorf("count(%d) is %q, want %q", n, got, want)
		}
	}
	if got := plus(1<<62, 1<<62); got != 1<<63-1 {
		t.Errorf("a sum above the greatest integer is %d", got)
	}
	if got := plus(5, -3); got != 5 {
		t.Errorf("a count below 0 adds %d", got-5)
	}
	for n, want := range map[uint64]string{512: "512 B", 16 << 20: "16.0 MiB", 3 << 29: "1.5 GiB"} {
		if got := bytesOf(n); got != want {
			t.Errorf("bytesOf(%d) is %q, want %q", n, got, want)
		}
	}
}

// The filter keeps the lines that match, the lines above them, and the
// lines of the removed paths and of the total.
func TestTheFilterKeepsTheLinesAboveAMatch(t *testing.T) {
	s := snap(t, twoRealms, fourTasks, row("/rrrr9999/x", "big", 1, 1, 1, 1, 1, "2026-12-14T12:00:00Z"))
	var names []string
	for _, l := range filtered(s.lines(nil), "WORKER") {
		names = append(names, l.name)
	}
	if got := strings.Join(names, " "); got != "team sub tttt0003 removed /" {
		t.Errorf("the filter keeps %s", got)
	}
}

// An ended task that called no model has a line, so that e shows it and the
// filter finds it.
func TestAnEndedTaskThatCalledNoModelHasALine(t *testing.T) {
	s := snap(t, `{"realms":[{"id":"rrrr0001","name":"team"}]}`,
		`{"tasks":[{"id":"tttt0001","realm":"team","state":"failed"},{"id":"tttt0002","realm":"team","state":"stopped"}]}`)
	if got, want := treeOf(s.lines(nil)), "team"; !strings.Contains(got, "tttt0001 failed") || !strings.Contains(got, "tttt0002 stopped") {
		t.Errorf("the tree lacks an ended task, want a line for each of %s:\n%s", want, got)
	}
}
