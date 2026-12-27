package top

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/gdamore/tcell/v2"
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
