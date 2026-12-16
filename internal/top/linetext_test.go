package top

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/gdamore/tcell/v2"

	"sealab/internal/rex"
	"sealab/internal/telemetry/otlp"
	"sealab/internal/telemetry/readapi"
)

// jsonAttr is a string attribute of an export, with the value escaped.
func jsonAttr(k, v string) string {
	b, _ := json.Marshal(map[string]any{"key": k, "value": map[string]string{"stringValue": v}})
	return string(b)
}

// toolHost is a host whose driver has a session that an export names as a
// tool with the attributes given.
func toolHost(attrs ...string) *host {
	h := traceHost(driverTrace())
	h.byPath = map[string][]string{dPath: {exportLine(dPath, otlpSpan(traceID, sid(3), "session", attrs...))}}
	return h
}

// openDriver selects the driver of a trace that driverTrace gives and
// unfolds it.
func openDriver(t *testing.T, sim tcell.SimulationScreen) {
	t.Helper()
	wait(t, sim, "driver-earlyanswer")
	selected(t, sim, "driver-earlyanswer")
	key(sim, tcell.KeyRight, 0)
}

// A tool's line has the name of the tool, ": " and the first line of the
// command.
func TestAToolsLineHasItsNameAndTheFirstLineOfItsCommand(t *testing.T) {
	h := toolHost(jsonAttr(toolAttr, "Bash"), jsonAttr(commandAttr, "go vet ./...\nsecond line"))
	sim, _ := traceScreen(t, serveHost(t, h), 140, 30, "")
	openDriver(t, sim)
	wait(t, sim, "  Bash: go vet ./...")
	screenLacks(t, sim, "second line")
	screenLacks(t, sim, "session")
}

// A tool that ran no command has the path of its file, and one with neither
// has its name alone; a span with no tool name has the name of the span.
func TestAToolWithAFileOrWithNeitherOrWithNoNameHasWhatItHas(t *testing.T) {
	for _, c := range []struct {
		attrs []string
		want  string
		lack  string
	}{
		{[]string{jsonAttr(toolAttr, "Read"), jsonAttr(fileAttr, "/src/a.go\nSECOND")}, "  Read: /src/a.go", "SECOND"},
		{[]string{jsonAttr(toolAttr, "Read"), jsonAttr(commandAttr, ""), jsonAttr(fileAttr, "/src/a.go")}, "  Read: /src/a.go", ""},
		{[]string{jsonAttr(toolAttr, "Think")}, "  Think ", "Think:"},
		{[]string{jsonAttr(toolAttr, "Bash"), jsonAttr(commandAttr, "")}, "  Bash ", "Bash:"},
		{[]string{jsonAttr(commandAttr, "ls")}, "  session ", "ls"},
	} {
		sim, _ := traceScreen(t, serveHost(t, toolHost(c.attrs...)), 140, 30, "")
		openDriver(t, sim)
		wait(t, sim, c.want)
		if c.lack != "" {
			screenLacks(t, sim, c.lack)
		}
	}
}

// A command is its sender's text: a control character is a "?", a command
// of 10,000 characters is cut to its line, and a tag is text.
func TestACommandStaysOnItsLineWhateverItHolds(t *testing.T) {
	long := strings.Repeat("x", 10000)
	for command, want := range map[string]string{
		"echo \a\x1b[31mred": "Bash: echo ?",
		long:                 "Bash: xxxx",
		"[red]tag":           "Bash: [",
	} {
		sim, _ := traceScreen(t, serveHost(t, toolHost(jsonAttr(toolAttr, "Bash"), jsonAttr(commandAttr, command))), 140, 30, "")
		openDriver(t, sim)
		line := wait(t, sim, "  "+want)
		if got := utf8.RuneCountInString(line); got > 140 {
			t.Errorf("a line of %d characters on a screen of 140", got)
		}
		screenLacks(t, sim, "\x1b")
		if command == long {
			wait(t, sim, "xxx…")
		}
	}
}

// commandOf takes the first line of the command, then the file, and bounds
// it to maxCommand cells.
func TestCommandOfBoundsAndCleansWhatItTakes(t *testing.T) {
	for _, c := range []struct{ command, file, want string }{
		{"a\r\nb", "", "a"},
		{"", "f\nb", "f"},
		{"\nb", "f", "f"},
		{"  ", "", ""},
		{"a\tb", "", "a?b"},
		{strings.Repeat("é", 10000), "", strings.Repeat("é", maxCommand-1) + "…"},
	} {
		if got := commandOf(c.command, c.file); got != c.want {
			t.Errorf("commandOf(%q, %q) = %q, want %q", c.command, c.file, got, c.want)
		}
	}
}

// A line too narrow for its name drops the part of the name of the span up to
// its first dot, and then cuts the end. The command of a tool loses no part
// before the cut.
func TestANarrowLineDropsThePartOfTheNameBeforeItsDot(t *testing.T) {
	p := nameParts{indent: "  ", name: "claude_code.llm_request", more: "worker"}
	for width, want := range map[int]string{
		34: "  claude_code.llm_request worker",
		26: "  llm_request worker",
		12: "  llm_reque…",
	} {
		if got := p.fit(width); got != want {
			t.Errorf("fit(%d) = %q, want %q", width, got, want)
		}
	}
	tool := nameParts{more: "Bash", command: "go vet ./..."}
	if got := tool.fit(10); got != "Bash: go …" {
		t.Errorf("a tool at 10 cells is %q", got)
	}
}

// realmsTrace is a trace whose tasks run in the realm sealab/team, in two
// realms below it of which the lists hold neither, and in one whose realm
// above nothing names.
func realmsTrace() *host {
	spans := []readapi.Span{
		sp("/s/r/d", "system", sid(1), "", otlp.TaskSpanName, 0, 100),
		sp("/s/r/d", "task", sid(9), sid(1), "turn", 5, 80),
		sp("/s/r/w/w1", "system", sid(2), sid(1), otlp.TaskSpanName, 10, 100),
		sp("/s/r/w/w1/kid", "system", sid(3), sid(2), otlp.TaskSpanName, 15, 100),
		sp("/s/r/w/x/deep", "system", sid(4), sid(2), otlp.TaskSpanName, 17, 100),
		sp("/q/p/gone", "system", sid(5), "", otlp.TaskSpanName, 20, 100),
		sp("/s/r/d2", "system", sid(6), "", otlp.TaskSpanName, 30, 100),
	}
	for i, n := range map[int][2]string{2: {"worker", "work"}, 3: {"kid", "work"}, 4: {"deep", "sandbox"}, 5: {"removed-bot", "viewnear"}} {
		spans[i].Label, spans[i].RealmName = n[0], n[1]
	}
	h := traceHost(spans)
	h.realms = `{"realms":[{"id":"s","name":"sealab"},{"id":"r","name":"sealab/team"}]}`
	h.tasks = `{"tasks":[{"id":"d","realm":"sealab/team","label":"driver","state":"running"},{"id":"d2","realm":"sealab/team","label":"second","state":"running"}]}`
	return h
}

// The realm of a task stands in a column of its own before the task, on each
// line of a task, with its whole name. A removed realm has the names of the
// realms above it that something names, and "…" for the rest. A line that is
// no task's has no realm.
func TestEachTaskHasItsRealmInAColumn(t *testing.T) {
	sim, _ := traceScreen(t, serveHost(t, realmsTrace()), 140, 30, "")
	wait(t, sim, "║sealab/team              driver ")
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "║                           turn ")
	wait(t, sim, "║sealab/team/work           worker ")
	wait(t, sim, "║…/viewnear               removed-bot ")
	wait(t, sim, "║sealab/team              second ")
	clickOn(t, sim, "worker")
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "║sealab/team/work             kid ")
	wait(t, sim, "║sealab/team/work/sandbox     deep ")
	screenLacks(t, sim, "sealab.task ")
}

// A narrow pane shortens the realm to the last part of its name, and keeps the
// column: at 44 columns each task still says its realm. A pane too narrow for
// the names drops it.
func TestANarrowPaneShortensTheRealm(t *testing.T) {
	sim, _ := traceScreen(t, serveHost(t, realmsTrace()), 44, 18, "")
	wait(t, sim, "║…/team     driver ")
	wait(t, sim, "║…/work       worker ")
	wait(t, sim, "║…/viewnear removed-bot ")
	screenLacks(t, sim, "sealab/team")
	sim, _ = traceScreen(t, serveHost(t, realmsTrace()), 26, 18, "")
	wait(t, sim, "║removed-bot ")
}

// Each key of the line of status, with Escape, is in sight in 100 columns,
// and what went wrong comes before them.
func TestTheLineOfStatusHasTheKeysFirstAndShort(t *testing.T) {
	h := traceHost(driverTrace())
	sim, _ := sizedView(t, serveHost(t, h), rex.View{Kind: rex.Trace, ID: traceID}, 100, 30)
	wait(t, sim, "sealab view trace", "q quits", "Right", "Left", "Enter", "o opens", "Esc")
	h2 := traceHost(driverTrace())
	h2.failTrace = true
	sim, _ = sizedView(t, serveHost(t, h2), rex.View{Kind: rex.Trace, ID: traceID}, 100, 30)
	line := wait(t, sim, "the last read failed")
	if !strings.Contains(line, "sealab view trace  the last read failed") {
		t.Errorf("what went wrong does not come first: %q", line)
	}
}

func TestTheLineOfStatusOfASpanHasTheKeysIn100Columns(t *testing.T) {
	h := traceHost(driverTrace())
	sim, _ := sizedView(t, serveHost(t, h), rex.View{Kind: rex.Span, ID: traceID, Span: sid(4)}, 100, 30)
	wait(t, sim, "sealab view span", "q quits", "Left", "Right", "o opens", "Esc")
}

// A view of a trace at 44 columns and 18 rows keeps its lines and its status.
func TestATraceAt44ColumnsAnd18Rows(t *testing.T) {
	h := traceHost(driverTrace())
	sim, _ := traceScreen(t, serveHost(t, h), 44, 18, "")
	wait(t, sim, "driver", "2.0s")
	wait(t, sim, "sealab view trace", "q quits")
}

// The command of a tool yields its cells to the columns of the other lines:
// one long command leaves the bars and the counts of a wide pane in sight.
func TestALongCommandLeavesTheOtherColumnsTheirPlace(t *testing.T) {
	spans := driverTrace()
	spans[len(spans)-1].Error = true
	h := traceHost(spans)
	h.byPath = map[string][]string{dPath: {exportLine(dPath, otlpSpan(traceID, sid(3), "session", jsonAttr(toolAttr, "Bash"), jsonAttr(commandAttr, strings.Repeat("x", 500))))}}
	sim, _ := traceScreen(t, serveHost(t, h), 110, 30, "")
	openDriver(t, sim)
	line := wait(t, sim, "  Bash: xxxxxxxxxxxxxxxxxxxxxxxx")
	if !strings.Contains(line, "…") || !strings.Contains(line, "█") {
		t.Errorf("the line of the tool has no cut command or no bar: %q", line)
	}
	wait(t, sim, "(err)", "█", "+")
}
