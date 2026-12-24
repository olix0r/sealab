package agent

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// noInbox gives sealab-claude a path of the local address where nothing is, so
// that a test in a task with an inbox sees the flags of a task with none.
const noInbox = "SEALAB_INBOX_SOCKET=/nonexistent/inbox.sock"

// The other arguments of the harness: the system prompt is systemPrompt.
func claudeWantArgs(model, task string) []string {
	return []string{
		"-p",
		"--model", model,
		"--append-system-prompt", systemPrompt,
		"--dangerously-skip-permissions",
		"--disallowedTools", "AskUserQuestion,ScheduleWakeup,WebFetch,WebSearch",
		"--strict-mcp-config",
		"--output-format", "stream-json", "--verbose",
		"--no-session-persistence",
		"--", task,
	}
}

// claudeStandIn writes a claude that records its arguments, its environment and
// whether its standard input is at its end, and returns the directory of the
// record and the directory that holds the stand-in, for the PATH.
func claudeStandIn(t *testing.T) (rec, bin string) {
	t.Helper()
	return claudeStandInRunning(t, `for a; do printf '%s\n' "$a"; done > "$REC/args"
env > "$REC/env"
if read -r line; then echo open > "$REC/stdin"; else echo end > "$REC/stdin"; fi
`)
}

// claudeStandInRunning writes a claude that runs script, and returns the directory
// of the record and the directory that holds the stand-in.
func claudeStandInRunning(t *testing.T, script string) (rec, bin string) {
	t.Helper()
	rec, bin = t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	return rec, bin
}

// claudeStart runs sealab-claude with args under a made-up environment, with a
// standard input that holds a line, so that only /dev/null is at its end.
func claudeStart(t *testing.T, bin, rec string, env []string, args ...string) error {
	t.Helper()
	script, err := filepath.Abs("sealab-claude")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", append([]string{script}, args...)...)
	cmd.Env = append([]string{"PATH=" + bin + ":/usr/bin:/bin", "REC=" + rec, noInbox}, env...)
	cmd.Stdin = strings.NewReader("a line\n")
	return cmd.Run()
}

func TestTheProgramStartsTheHarnessWithTheFlagsOfAHeadlessRun(t *testing.T) {
	for _, c := range []struct {
		name  string
		env   []string
		model string
	}{
		{"default model", nil, "claude-sonnet-5-6"},
		{"empty model", []string{"ANTHROPIC_MODEL="}, "claude-sonnet-5-6"},
		{"model of the environment", []string{"ANTHROPIC_MODEL=m-1"}, "m-1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec, bin := claudeStandIn(t)
			env := append([]string{"CLAUDE_CODE_MAX_RETRIES=2", "ANTHROPIC_BASE_URL=http://elsewhere"}, c.env...)
			if err := claudeStart(t, bin, rec, env, "-a task that starts with a dash"); err != nil {
				t.Fatal(err)
			}
			args := strings.Split(strings.TrimSuffix(readFile(t, rec, "args"), "\n"), "\n")
			if want := claudeWantArgs(c.model, "-a task that starts with a dash"); !slices.Equal(args, want) {
				t.Errorf("arguments:\n%q\nwant\n%q", args, want)
			}
			if got := readFile(t, rec, "stdin"); got != "end\n" {
				t.Errorf("standard input: %q, want its end", got)
			}
			// The program sets no variable and removes none: of the
			// variables of the provider and of the harness, the stand-in
			// sees those that the test gave, and no other.
			var got []string
			for _, e := range strings.Split(readFile(t, rec, "env"), "\n") {
				if strings.HasPrefix(e, "ANTHROPIC_") || strings.HasPrefix(e, "CLAUDE_") {
					got = append(got, e)
				}
			}
			slices.Sort(got)
			want := slices.Clone(env)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("the harness's environment %q, want %q", got, want)
			}
		})
	}
}

// claudeRefused runs sealab-claude with args and env, and returns its exit status
// and its standard error. The stand-in harness records whether it ran.
func claudeRefused(t *testing.T, env []string, args ...string) (status int, stderr string, ran bool) {
	t.Helper()
	rec, bin := claudeStandIn(t)
	cmd := exec.Command("/bin/sh", "sealab-claude")
	cmd.Args = append([]string{"sh", "sealab-claude"}, args...)
	cmd.Env = append([]string{"PATH=" + bin + ":/usr/bin:/bin", "REC=" + rec, noInbox}, env...)
	var buf bytes.Buffer
	cmd.Stderr = &buf
	err := cmd.Run()
	var xe *exec.ExitError
	if errors.As(err, &xe) {
		status = xe.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	_, statErr := os.Stat(filepath.Join(rec, "args"))
	return status, buf.String(), statErr == nil
}

func TestTheClaudeProgramTakesExactlyOneArgument(t *testing.T) {
	for _, args := range [][]string{nil, {"a", "b"}} {
		status, stderr, ran := claudeRefused(t, nil, args...)
		if status != 2 || stderr != "usage: sealab-claude TASK\n" || ran {
			t.Errorf("%q: status %d, stderr %q, harness ran %v", args, status, stderr, ran)
		}
	}
}

// The retries are the harness's own variable, which the image sets. The
// program refuses a value that is no whole number from 0 to 99 with no leading
// zero, and does not start the harness.
func TestTheClaudeProgramRefusesARetryCountThatIsNoWholeNumber(t *testing.T) {
	for _, v := range []string{"", "-1", "x", "1.5", " 2", "2 ", "0x2", "1e3", "00", "04", "007", "100", "999999999999999999999", "+4"} {
		status, stderr, ran := claudeRefused(t, []string{"CLAUDE_CODE_MAX_RETRIES=" + v}, "task")
		if status != 2 || ran || strings.Count(stderr, "\n") != 1 || !strings.HasPrefix(stderr, "sealab-claude: CLAUDE_CODE_MAX_RETRIES") {
			t.Errorf("%q: status %d, stderr %q, harness ran %v", v, status, stderr, ran)
		}
	}
	for _, v := range []string{"0", "4", "12", "99"} {
		if status, stderr, ran := claudeRefused(t, []string{"CLAUDE_CODE_MAX_RETRIES=" + v}, "task"); status != 0 || stderr != "" || !ran {
			t.Errorf("%q: status %d, stderr %q, harness ran %v", v, status, stderr, ran)
		}
	}
}

// The system prompt holds only what an agent must know before it can read
// anything: that it is in a task, a container with no network by default, of a
// sealab realm, that "sealab skill" prints the guide to work there, and that no
// person reads its questions. Each other fact is in the guide. The prompt
// names no repository and no tool of one. TestTheProgramStartsTheHarness...
// holds systemPrompt to the argument that the program passes.
func TestThePromptIsShortAndNamesTheGuide(t *testing.T) {
	for _, s := range []string{
		"in a task",
		"sealab realm",
		"no network by default",
		"`sealab skill`",
		"No person reads your questions",
	} {
		if !strings.Contains(systemPrompt, s) {
			t.Errorf("the prompt does not say %q:\n%s", s, systemPrompt)
		}
	}
	if m := regexp.MustCompile(`\b(jj|git|Go|epoch|repository|sealab-work)\b|/tmp|--wait|sleep`).FindString(systemPrompt); m != "" {
		t.Errorf("the prompt says %q, which is the guide's to say:\n%s", m, systemPrompt)
	}
	if n := len(strings.Fields(systemPrompt)); n > 50 {
		t.Errorf("the prompt has %d words, more than 50", n)
	}
}

// An empty task is no task: the program refuses it with one line, and does not
// start the harness.
func TestTheProgramRefusesAnEmptyTask(t *testing.T) {
	status, stderr, ran := claudeRefused(t, nil, "")
	if status != 2 || ran || strings.Count(stderr, "\n") != 1 || !strings.HasPrefix(stderr, "sealab-claude: ") {
		t.Errorf("status %d, stderr %q, harness ran %v", status, stderr, ran)
	}
}

// claudeWithoutFlag returns args without the flag.
func claudeWithoutFlag(args []string, flag string) []string {
	return slices.DeleteFunc(slices.Clone(args), func(a string) bool { return a == flag })
}

// When CLAUDE_CONFIG_DIR is set and not empty, the harness keeps its session
// record there: the program makes the directory, writes nothing in it, and
// drops --no-session-persistence.
func TestAConfigDirectoryOfTheCallerKeepsTheSessionAndStaysEmpty(t *testing.T) {
	rec, bin := claudeStandIn(t)
	home := t.TempDir()
	dir := filepath.Join(t.TempDir(), "a", "claude")
	env := []string{"CLAUDE_CODE_MAX_RETRIES=2", "HOME=" + home, "CLAUDE_CONFIG_DIR=" + dir}
	if err := claudeStart(t, bin, rec, env, "task"); err != nil {
		t.Fatal(err)
	}
	args := strings.Split(strings.TrimSuffix(readFile(t, rec, "args"), "\n"), "\n")
	if want := claudeWithoutFlag(claudeWantArgs("claude-sonnet-5-6", "task"), "--no-session-persistence"); !slices.Equal(args, want) {
		t.Errorf("arguments:\n%q\nwant\n%q", args, want)
	}
	if !slices.Contains(strings.Split(readFile(t, rec, "env"), "\n"), "CLAUDE_CONFIG_DIR="+dir) {
		t.Errorf("the harness does not get CLAUDE_CONFIG_DIR=%s", dir)
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		t.Errorf("the directory %s: %v", dir, err)
	}
	if es, err := os.ReadDir(dir); err != nil || len(es) != 0 {
		t.Errorf("the entries of %s are %v, %v; want none", dir, es, err)
	}
}

// An entry at skills stays as it was: the program does not link over it.
func TestAConfigDirectoryWithSkillsKeepsThem(t *testing.T) {
	rec, bin := claudeStandIn(t)
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "skills", "mine"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	env := []string{"CLAUDE_CODE_MAX_RETRIES=2", "HOME=" + t.TempDir(), "CLAUDE_CONFIG_DIR=" + dir}
	if err := claudeStart(t, bin, rec, env, "task"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(filepath.Join(dir, "skills"))
	if err != nil || !info.IsDir() {
		t.Errorf("skills is no longer a directory: %v", err)
	}
	if es, err := os.ReadDir(filepath.Join(dir, "skills")); err != nil || len(es) != 1 || es[0].Name() != "mine" {
		t.Errorf("the entries of skills are %v, %v; want mine alone", es, err)
	}
}

// An empty CLAUDE_CONFIG_DIR is no directory: the harness receives --no-session-persistence.
func TestAnEmptyConfigDirectoryChangesNothing(t *testing.T) {
	rec, bin := claudeStandIn(t)
	env := []string{"CLAUDE_CODE_MAX_RETRIES=2", "HOME=" + t.TempDir(), "CLAUDE_CONFIG_DIR="}
	if err := claudeStart(t, bin, rec, env, "task"); err != nil {
		t.Fatal(err)
	}
	args := strings.Split(strings.TrimSuffix(readFile(t, rec, "args"), "\n"), "\n")
	if want := claudeWantArgs("claude-sonnet-5-6", "task"); !slices.Equal(args, want) {
		t.Errorf("arguments:\n%q\nwant\n%q", args, want)
	}
}

// A directory that the program cannot make ends the task with status 1.
func TestAConfigDirectoryThatCannotBeMadeEndsTheTask(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	status, stderr, ran := claudeRefused(t, []string{"CLAUDE_CODE_MAX_RETRIES=2", "CLAUDE_CONFIG_DIR=" + file + "/x"}, "task")
	if status != 1 || ran || stderr == "" {
		t.Errorf("status %d, stderr %q, harness ran %v", status, stderr, ran)
	}
}

// The program passes the caller's variable "persistence" on to the harness as
// it is, with a config directory of the caller and without.
func TestTheProgramLeavesAVariableNamedPersistenceAsTheCallerSetIt(t *testing.T) {
	for _, extra := range [][]string{nil, {"CLAUDE_CONFIG_DIR="}, {"CLAUDE_CONFIG_DIR=" + filepath.Join(t.TempDir(), "c")}} {
		rec, bin := claudeStandIn(t)
		env := append([]string{"CLAUDE_CODE_MAX_RETRIES=2", "HOME=" + t.TempDir(), "persistence=caller"}, extra...)
		if err := claudeStart(t, bin, rec, env, "task"); err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(strings.Split(readFile(t, rec, "env"), "\n"), "persistence=caller") {
			t.Errorf("%q: the harness does not get persistence=caller", extra)
		}
	}
}

// The harness gets the directory that the caller named, as the caller named it.
// A relative name that starts with a dash is a directory, and not an option of
// mkdir.
func TestAConfigDirectoryThatStartsWithADashIsMadeAndStaysEmpty(t *testing.T) {
	rec, bin := claudeStandIn(t)
	work, home := t.TempDir(), t.TempDir()
	script, err := filepath.Abs("sealab-claude")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", script, "task")
	cmd.Dir = work
	cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "REC=" + rec, "CLAUDE_CODE_MAX_RETRIES=2", "HOME=" + home, "CLAUDE_CONFIG_DIR=-traces", noInbox}
	cmd.Stdin = strings.NewReader("a line\n")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if es, err := os.ReadDir(filepath.Join(work, "-traces")); err != nil || len(es) != 0 {
		t.Errorf("the entries of -traces are %v, %v; want none", es, err)
	}
}

// A config directory that exists and takes no new entry starts the harness:
// the program writes nothing in it.
func TestAConfigDirectoryThatTakesNoEntryStartsTheHarness(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root writes to a directory of mode 0555")
	}
	rec, bin := claudeStandIn(t)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	env := []string{"CLAUDE_CODE_MAX_RETRIES=2", "HOME=" + t.TempDir(), "CLAUDE_CONFIG_DIR=" + dir}
	if err := claudeStart(t, bin, rec, env, "task"); err != nil {
		t.Fatal(err)
	}
	args := strings.Split(strings.TrimSuffix(readFile(t, rec, "args"), "\n"), "\n")
	if want := claudeWithoutFlag(claudeWantArgs("claude-sonnet-5-6", "task"), "--no-session-persistence"); !slices.Equal(args, want) {
		t.Errorf("arguments:\n%q\nwant\n%q", args, want)
	}
}

// claudeRun starts sealab-claude with a stand-in harness that runs harness, and
// returns the command, with its standard output and standard error in the
// buffers.
func claudeRun(t *testing.T, harness string) (cmd *exec.Cmd, rec string, stdout, stderr *bytes.Buffer) {
	t.Helper()
	rec, bin := claudeStandInRunning(t, harness)
	script, err := filepath.Abs("sealab-claude")
	if err != nil {
		t.Fatal(err)
	}
	cmd = exec.Command("/bin/sh", script, "task")
	cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "REC=" + rec, "CLAUDE_CODE_MAX_RETRIES=2", "TMPDIR=" + t.TempDir(), noInbox}
	stdout, stderr = new(bytes.Buffer), new(bytes.Buffer)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	return cmd, rec, stdout, stderr
}

// The harness prints one event for each step on its standard output. The
// program writes one bounded line for each step to standard error, and the
// result alone, with one newline, to standard output.
func TestTheProgramWritesOneLineForEachStepAndTheResultAlone(t *testing.T) {
	long := strings.Repeat("x", 300)
	events := `{"type":"system","subtype":"init"}
{"type":"assistant","message":{"content":[{"type":"text","text":"I look."},{"type":"tool_use","name":"Bash","input":{"command":"ls\n  -l\t/tmp"}}]}}
not json at all
{"type":"assistant","message":{"content":[{"type":"text","text":"` + long + `"}]}}
{"type":"user","message":{"content":[{"type":"tool_result","content":"ignored"}]}}
{"type":"result","result":"the final message"}
`
	cmd, _, stdout, stderr := claudeRun(t, "cat <<'EOF'\n"+events+"EOF\n")
	if err := cmd.Run(); err != nil {
		t.Fatalf("%v: %s", err, stderr)
	}
	if got := stdout.String(); got != "the final message\n" {
		t.Errorf("standard output %q, want the result and one newline", got)
	}
	want := []string{"I look.", "Bash: ls -l /tmp", "not json at all", strings.Repeat("x", 200)}
	if got := strings.Split(strings.TrimSuffix(stderr.String(), "\n"), "\n"); !slices.Equal(got, want) {
		t.Errorf("standard error lines:\n%q\nwant\n%q", got, want)
	}
}

// The exit status of the script is the harness's.
func TestTheProgramExitsWithTheStatusOfTheHarness(t *testing.T) {
	cmd, _, _, _ := claudeRun(t, "exit 3")
	err := cmd.Run()
	var xe *exec.ExitError
	if !errors.As(err, &xe) || xe.ExitCode() != 3 {
		t.Errorf("status of the program: %v, want 3", err)
	}
}

// A TERM to the script reaches the harness, and the script ends with the
// harness's status.
func TestATermToTheProgramReachesTheHarness(t *testing.T) {
	// The sleep holds no pipe of the script, so that the test ends with the
	// harness and not with the sleep.
	cmd, rec, _, _ := claudeRun(t, `trap 'echo term > "$REC/term"; kill $!; exit 9' TERM
echo up > "$REC/up"
sleep 30 >/dev/null 2>&1 & wait
`)
	cmd.Stdout, cmd.Stderr = nil, nil
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for i := 0; ; i++ {
		if _, err := os.Stat(filepath.Join(rec, "up")); err == nil {
			break
		}
		if i > 100 {
			cmd.Process.Kill()
			t.Fatal("the harness did not start")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		var xe *exec.ExitError
		if !errors.As(err, &xe) || xe.ExitCode() != 9 {
			t.Errorf("status of the program: %v, want 9", err)
		}
	case <-time.After(10 * time.Second):
		cmd.Process.Kill()
		t.Fatal("the program did not end after TERM")
	}
	if got := readFile(t, rec, "term"); got != "term\n" {
		t.Errorf("the harness recorded %q, want its TERM", got)
	}
}

// A tool input with no string gives the input as JSON, and a nested string
// counts. A control character that is no white space is one space, as a run.
// A cut counts characters, not bytes. A result event with no string result
// gives nothing on standard output.
func TestTheProgramBoundsEachLineAndWritesNoResultThatIsNoString(t *testing.T) {
	events := `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Read","input":{}},{"type":"tool_use","name":"X","input":{"a":{"b":["deep"]}}},{"type":"text","text":"a\u001bb\u0007\u0000c\u0085d"},{"type":"text","text":"` + strings.Repeat("é", 250) + `"}]}}
{"type":"result","is_error":true}
`
	cmd, _, stdout, stderr := claudeRun(t, "cat <<'EOF'\n"+events+"EOF\n")
	if err := cmd.Run(); err != nil {
		t.Fatalf("%v: %s", err, stderr)
	}
	if got := stdout.String(); got != "" {
		t.Errorf("standard output %q, want nothing", got)
	}
	want := []string{"Read: {}", "X: deep", "a b c d", strings.Repeat("é", 200)}
	if got := strings.Split(strings.TrimSuffix(stderr.String(), "\n"), "\n"); !slices.Equal(got, want) {
		t.Errorf("standard error lines:\n%q\nwant\n%q", got, want)
	}
}

// A directory of temporary files that the program cannot make ends the task
// with status 1, and the harness does not run.
func TestATemporaryDirectoryThatCannotBeMadeEndsTheTask(t *testing.T) {
	cmd, rec, _, _ := claudeRun(t, "echo ran > \"$REC/ran\"\n")
	cmd.Env = append(cmd.Env, "TMPDIR="+filepath.Join(t.TempDir(), "missing"))
	err := cmd.Run()
	var xe *exec.ExitError
	if !errors.As(err, &xe) || xe.ExitCode() != 1 {
		t.Errorf("status of the program: %v, want 1", err)
	}
	if _, err := os.Stat(filepath.Join(rec, "ran")); err == nil {
		t.Error("the harness ran")
	}
}
