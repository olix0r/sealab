package sealab

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	quoted = regexp.MustCompile(`'[^']*'|"[^"]*"`)
	span   = regexp.MustCompile("`([^`]*)`")
)

// commands are the lines of the blocks of a document and its code spans
// outside them. A line that "\" or "|" continues is one with the next.
func commands(text string) []string {
	var out []string
	var open bool
	var held string
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			open, held = !open, ""
			continue
		}
		if !open {
			for _, m := range span.FindAllStringSubmatch(line, -1) {
				out = append(out, m[1])
			}
			continue
		}
		line = held + strings.TrimSpace(line)
		held = ""
		if cont, ok := strings.CutSuffix(line, `\`); ok {
			held = cont
		} else if strings.HasSuffix(line, "|") {
			held = line + " "
		} else {
			out = append(out, line)
		}
	}
	return out
}

// "task run" sends its standard input to its task with -i alone, and without it
// "cat > FILE" in the task writes an empty file and succeeds. So a command that
// gives it a pipe or a redirection has -i.
func TestATaskRunThatGetsInputHasStdin(t *testing.T) {
	files, err := filepath.Glob("docs/reference/*.md")
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	for _, file := range append(files, "README.md") {
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range commands(string(text)) {
			bare := strings.ReplaceAll(quoted.ReplaceAllString(line, "''"), "||", "")
			before, after, run := strings.Cut(bare, " task run ")
			if !run || !strings.Contains(before, "|") && !strings.Contains(after, "<") {
				continue
			}
			flags, _, _ := strings.Cut(" "+after+" ", " -- ")
			if !strings.Contains(flags, " -i ") && !strings.Contains(flags, " --stdin ") {
				t.Errorf("%s: %q gives its task input without -i", file, line)
			}
		}
	}
}

// A reader pastes a block whole. So no block that checks whether the new Linker
// can start goes on to restart it: a refusal would not stop the paste.
func TestNoBlockRestartsAfterACheckThatItDoesNotHold(t *testing.T) {
	text, err := os.ReadFile("docs/reference/install.md")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for i, block := range strings.Split(string(text), "```") {
		if i%2 == 0 || !strings.Contains(block, "linker --check") {
			continue
		}
		found = true
		for _, line := range strings.Split(block, "\n") {
			if strings.Contains(line, " restart ") && !strings.Contains(line, "&&") {
				t.Errorf("the check and a restart are in one block:%s", block)
			}
		}
	}
	if !found {
		t.Error("no block has the check")
	}
}
