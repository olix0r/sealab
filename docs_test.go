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

// An agent that must say what its realm holds asks /sys/service, so each example
// of such a question makes a realm that holds it.
func TestARealmWhoseAgentIsAskedWhatItHoldsHasTheServiceOfThat(t *testing.T) {
	asked := regexp.MustCompile("task run (?:--detach )?--realm ([a-z-]+) (?:--label [a-z]+ )?agent -- [a-z]+ (?:\\\\\n *)?'(?:What can you reach|List what this realm holds)")
	files, err := filepath.Glob("docs/reference/*.md")
	if err != nil {
		t.Fatal(err)
	}
	examples := 0
	for _, file := range append(files, "README.md", "site/install.md") {
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range asked.FindAllStringSubmatchIndex(string(text), -1) {
			examples++
			realm := string(text[m[2]:m[3]])
			// The nearest text before the question that makes the realm: a command
			// with the lines that it goes on in, or an entry of the module of Nix.
			made := regexp.MustCompile("realm new "+realm+" (?:[^\\n`\\\\]|\\\\\n)*|realms\\."+realm+" = \\{[^}]*").FindAllString(string(text[:m[0]]), -1)
			if len(made) == 0 || !strings.Contains(made[len(made)-1], "/sys/service") {
				t.Errorf("%s: the agent in %s is asked what it holds, and the realm lacks /sys/service: %q", file, realm, made)
			}
		}
	}
	if examples < 9 {
		t.Errorf("the documents have %d such examples, want 9 at the least", examples)
	}
}

// A task that lists what its realm holds asks /sys/service, so each realm that
// these texts make for such a task holds it.
func TestEachRealmWhoseTaskListsItsServicesHasTheServiceOfThat(t *testing.T) {
	listed := regexp.MustCompile("task run [^\n`]*--realm ([a-z-]+) [^\n`]*-- (?:sealab )?(?:service list|realm show)")
	files, err := filepath.Glob("docs/reference/*.md")
	if err != nil {
		t.Fatal(err)
	}
	examples := 0
	for _, file := range append(files, "README.md", "site/install.md", "nix/profile-test.nix", "internal/cli/install.go") {
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		// install.go writes each line of its text with \n.
		lines := strings.ReplaceAll(string(text), `\n`, "\n")
		for _, m := range listed.FindAllStringSubmatchIndex(lines, -1) {
			examples++
			realm := lines[m[2]:m[3]]
			made := regexp.MustCompile("realm new "+realm+" [^\n`\"]*").FindAllString(lines[:m[0]], -1)
			if len(made) == 0 || !strings.Contains(made[len(made)-1], "/sys/service") {
				t.Errorf("%s: a task of %s lists what it holds, and the realm lacks /sys/service: %q", file, realm, made)
			}
		}
	}
	if examples < 4 {
		t.Errorf("the texts have %d such tasks, want 4 at the least", examples)
	}
}

// The operator copies the commands that make the tethers of dependencies from
// any of these texts, so each gives a tether the same rules.
func TestEveryTetherOfDependenciesHasTheSameRules(t *testing.T) {
	want := map[string]string{
		"/deps/go":     "out tls to proxy.golang.org:443; out tls to sum.golang.org:443",
		"/deps/crates": "out tls to index.crates.io:443; out tls to static.crates.io:443",
	}
	made := regexp.MustCompile(`--tether (/deps/[a-z]+)='([^']*)'`)
	for _, file := range []string{"CHANGES.md", "docs/reference/agents.md", "docs/reference/building.md"} {
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		found := map[string]bool{}
		for _, m := range made.FindAllStringSubmatch(string(text), -1) {
			found[m[1]] = true
			if rules, ok := want[m[1]]; ok && m[2] != rules {
				t.Errorf("%s gives %s the rules %q", file, m[1], m[2])
			}
		}
		for name := range want {
			if !found[name] {
				t.Errorf("%s does not make %s", file, name)
			}
		}
	}
}
