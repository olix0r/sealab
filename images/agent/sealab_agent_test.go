package agent

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/proxy"
)

// launch runs sealab-agent with args. The stand-in sealab-proxy records its
// arguments, each on a line, and ends with status 7.
func launch(t *testing.T, args ...string) (status int, stderr string, got []string) {
	t.Helper()
	rec, bin := t.TempDir(), t.TempDir()
	stand := "#!/bin/sh\nfor a; do printf '%s\\n' \"$a\"; done > \"$REC/args\"\nexit 7\n"
	if err := os.WriteFile(filepath.Join(bin, "sealab-proxy"), []byte(stand), 0o755); err != nil {
		t.Fatal(err)
	}
	script, err := filepath.Abs("sealab-agent")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", append([]string{script}, args...)...)
	cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "REC=" + rec}
	var buf bytes.Buffer
	cmd.Stderr = &buf
	err = cmd.Run()
	var xe *exec.ExitError
	if errors.As(err, &xe) {
		status = xe.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(rec, "args")); err == nil {
		got = strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	}
	return status, buf.String(), got
}

// The launcher replaces itself with the proxy, which requires the kind of the
// harness and runs the program of the harness with the task. It asks for the
// inbox for Claude Code alone: no program of another harness reads one, and a
// queue that nobody reads loses a sender's message. The status is the
// proxy's, and the task is one argument, also when it starts with a dash.
func TestTheLauncherRunsTheProxyWithTheKindOfTheHarness(t *testing.T) {
	for _, c := range []struct {
		harness, kind string
		flags         []string
	}{
		{"claude", "anthropic", []string{"--inbox"}},
		{"codex", "openai", nil},
		{"agy", "antigravity", nil},
	} {
		if _, ok := proxy.Lookup(c.kind); !ok {
			t.Errorf("the proxy has no kind %s", c.kind)
		}
		task := "-a task that starts with a dash"
		status, stderr, got := launch(t, c.harness, task)
		want := slices.Concat([]string{"--require", c.kind}, c.flags, []string{"--", "sealab-" + c.harness, task})
		if status != 7 || stderr != "" || !slices.Equal(got, want) {
			t.Errorf("%s: status %d, stderr %q, proxy arguments %q, want %q", c.harness, status, stderr, got, want)
		}
	}
}

func TestTheLauncherRefusesAHarnessThatItDoesNotKnow(t *testing.T) {
	for _, harness := range []string{"gemini", "", "Claude", "claude "} {
		status, stderr, got := launch(t, harness, "task")
		if status != 2 || strings.Count(stderr, "\n") != 1 || !strings.HasPrefix(stderr, "sealab-agent: ") || got != nil {
			t.Errorf("%q: status %d, stderr %q, proxy ran %v", harness, status, stderr, got != nil)
		}
	}
}

func TestTheLauncherTakesExactlyTwoArguments(t *testing.T) {
	for _, args := range [][]string{nil, {"claude"}, {"claude", "a", "b"}} {
		status, stderr, got := launch(t, args...)
		if status != 2 || stderr != "usage: sealab-agent HARNESS TASK\n" || got != nil {
			t.Errorf("%q: status %d, stderr %q, proxy ran %v", args, status, stderr, got != nil)
		}
	}
}
