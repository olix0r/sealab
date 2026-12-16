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
	wait(t, sim, "sealab.task driver-earlyanswer")
	selected(t, sim, "sealab.task driver-earlyanswer")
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

// A line too narrow for its name drops the realm first, then the part of the
// name of the span up to its first dot, and then cuts the end. The label of a
// task and the command of a tool lose no part before the cut.
func TestANarrowLineDropsTheRealmThenThePartOfTheNameBeforeItsDot(t *testing.T) {
	p := nameParts{indent: "  ", name: "claude_code.llm_request", more: "worker", realm: "team"}
	for width, want := range map[int]string{
		50: "  claude_code.llm_request worker team",
		34: "  claude_code.llm_request worker",
		26: "  llm_request worker",
		12: "  llm_reque…",
	} {
		if got := p.fit(width); got != want {
			t.Errorf("fit(%d) = %q, want %q", width, got, want)
		}
	}
	tool := nameParts{more: "Bash: go vet ./..."}
	if got := tool.fit(10); got != "Bash: go …" {
		t.Errorf("a tool at 10 cells is %q", got)
	}
}

// A task's line has the name of its realm: the whole name when the lists hold
// the realm, else the part that Trace gives. In a trace the line leaves it out
// where the line above it has the same realm.
func TestATasksLineHasItsRealmAndTheSameRealmShowsOnce(t *testing.T) {
	spans := []readapi.Span{
		sp("/s/r/d", "system", sid(1), "", otlp.TaskSpanName, 0, 100),
		sp("/s/r/d/w1", "system", sid(2), sid(1), otlp.TaskSpanName, 10, 100),
		sp("/q/gone", "system", sid(3), "", otlp.TaskSpanName, 20, 100),
		sp("/q/other", "system", sid(4), "", otlp.TaskSpanName, 30, 100),
	}
	spans[2].Label, spans[2].RealmName = "removed-bot", "viewnear"
	spans[3].Label, spans[3].RealmName = "other-bot", "viewnear"
	h := traceHost(spans)
	h.realms = `{"realms":[{"id":"s","name":"sealab"},{"id":"r","name":"sealab/team"}]}`
	h.tasks = `{"tasks":[{"id":"d","realm":"sealab/team","label":"driver","state":"running"},{"id":"w1","realm":"sealab/team","below":"d","label":"worker","state":"running"}]}`
	sim, _ := traceScreen(t, serveHost(t, h), 140, 30, "")
	wait(t, sim, "sealab.task driver sealab/team")
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "  sealab.task worker ")
	wait(t, sim, "sealab.task removed-bot viewnear")
	wait(t, sim, "sealab.task other-bot ")
	for _, l := range text(sim) {
		if strings.Contains(l, "worker") && strings.Contains(l, "sealab/team") || strings.Contains(l, "other-bot") && strings.Contains(l, "viewnear") {
			t.Errorf("a line repeats the realm of the line above it: %q", l)
		}
	}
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
	wait(t, sim, "sealab.task driver", "2.0s")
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
