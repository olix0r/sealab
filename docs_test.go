package sealab

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

var quoted = regexp.MustCompile(`'[^']*'`)

// "task run" without --detach sends its standard input to its task. A block
// that is pasted whole, or piped to a shell, is that input, so a command with
// no pipe or redirection takes the commands after it, and they never run. A
// console block is a transcript, which nobody pastes whole.
func TestAPastedBlockRunsEachCommand(t *testing.T) {
	for _, file := range []string{"README.md", "docs/reference/install.md"} {
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var open, console bool
		var taker string
		for _, line := range strings.Split(string(text), "\n") {
			if info, ok := strings.CutPrefix(strings.TrimSpace(line), "```"); ok {
				open, console, taker = !open, info == "console", ""
				continue
			}
			if !open || console || line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			if taker != "" {
				t.Errorf("%s: %q takes the lines after it; give it < /dev/null", file, taker)
				taker = ""
			}
			before, after, run := strings.Cut(quoted.ReplaceAllString(line, "''"), " task run ")
			if run && !strings.Contains(after, "--detach") && !strings.Contains(before, "|") && !strings.Contains(after, "<") {
				taker = line
			}
		}
	}
}
