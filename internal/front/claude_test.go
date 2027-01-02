package front

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// claudeArgs is the argument list of Claude Code for a task with no inbox.
func claudeArgs(model, task string) []string {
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

func without(args []string, flag string) []string {
	return slices.DeleteFunc(slices.Clone(args), func(a string) bool { return a == flag })
}

func TestTheClaudeFrontStartsTheHarnessWithTheFlagsOfAHeadlessRun(t *testing.T) {
	for _, c := range []struct {
		env   []string
		model string
	}{
		{nil, "claude-sonnet-5-6"},
		{[]string{"ANTHROPIC_MODEL="}, "claude-sonnet-5-6"},
		{[]string{"ANTHROPIC_MODEL=m-1"}, "m-1"},
	} {
		f := standIn(t, recorder)
		env := append([]string{"CLAUDE_CODE_MAX_RETRIES=2", "ANTHROPIC_BASE_URL=http://elsewhere"}, c.env...)
		if r := f.run(t, "claude", env, "--", "-a task that starts with a dash"); r.status != 0 || r.stderr != "" {
			t.Fatalf("%q: status %d, stderr %q", c.env, r.status, r.stderr)
		}
		if got, want := f.args(t), claudeArgs(c.model, "-a task that starts with a dash"); !slices.Equal(got, want) {
			t.Errorf("arguments:\n%q\nwant\n%q", got, want)
		}
		if got := f.read(t, "stdin"); got != "end\n" {
			t.Errorf("standard input: %q, want its end", got)
		}
		var got []string
		for _, e := range f.env(t) {
			if strings.HasPrefix(e, "ANTHROPIC_") || strings.HasPrefix(e, "CLAUDE_") {
				got = append(got, e)
			}
		}
		slices.Sort(got)
		// The front adds each setting that is not there, but no socket,
		// because the address is another.
		want := slices.Clone(env)
		for k, v := range wantSettings(f, "claude", 0) {
			if (strings.HasPrefix(k, "ANTHROPIC_") || strings.HasPrefix(k, "CLAUDE_")) &&
				k != "ANTHROPIC_UNIX_SOCKET" && !slices.ContainsFunc(env, func(e string) bool { return strings.HasPrefix(e, k+"=") }) {
				want = append(want, k+"="+v)
			}
		}
		got = slices.DeleteFunc(got, func(e string) bool { return strings.HasPrefix(e, "CLAUDE_ENV_FILE=") })
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("the harness's environment %q, want %q", got, want)
		}
	}
}

// refused runs the front of name with env and a task, for each value of the
// variable, and holds each to one line that starts with the name and the
// variable, the status 2, and no harness.
func refused(t *testing.T, name, variable string, values []string, env ...string) {
	t.Helper()
	for _, v := range values {
		f := standIn(t, recorder)
		r := f.run(t, name, append(slices.Clone(env), variable+"="+v), "task")
		if r.status != 2 || f.ran() || strings.Count(r.stderr, "\n") != 1 || !strings.HasPrefix(r.stderr, name+": "+variable) {
			t.Errorf("%q: status %d, stderr %q, harness ran %v", v, r.status, r.stderr, f.ran())
		}
	}
}

func accepted(t *testing.T, name, variable string, values []string, env ...string) {
	t.Helper()
	for _, v := range values {
		f := standIn(t, recorder)
		r := f.run(t, name, append(slices.Clone(env), variable+"="+v), "task")
		if r.status != 0 || r.stderr != "" || !f.ran() || !slices.Contains(f.env(t), variable+"="+v) {
			t.Errorf("%q: status %d, stderr %q, harness ran %v", v, r.status, r.stderr, f.ran())
		}
	}
}

var noNumbers = []string{"", "-1", "x", "1.5", " 2", "2 ", "0x2", "1e3", "2\n3", "00", "04", "007", "100", "999999999999999999999", "+4"}

func TestTheClaudeFrontRefusesARetryCountThatIsNoWholeNumber(t *testing.T) {
	refused(t, "claude", "CLAUDE_CODE_MAX_RETRIES", noNumbers)
	accepted(t, "claude", "CLAUDE_CODE_MAX_RETRIES", []string{"0", "4", "12", "99"})
	f := standIn(t, recorder)
	r := f.run(t, "claude", []string{"CLAUDE_CODE_MAX_RETRIES=x"}, "task")
	if want := "claude: CLAUDE_CODE_MAX_RETRIES must be a whole number from 0 to 99 with no leading zero\n"; r.stderr != want {
		t.Errorf("stderr %q, want %q", r.stderr, want)
	}
}

func TestTheClaudeFrontRefusesAnIdleTimeThatIsNoWholeNumber(t *testing.T) {
	refused(t, "claude", "SEALAB_INBOX_IDLE", []string{"-1", "x", "1.5", " 2", "2 ", "0x2", "1e3", "00", "04", "007", "3601", "4000", "10000", "99999999999999999999", "+4"})
	accepted(t, "claude", "SEALAB_INBOX_IDLE", []string{"", "0", "9", "10", "999", "1000", "2999", "3000", "3599", "3600"})
	f := standIn(t, recorder)
	r := f.run(t, "claude", []string{"SEALAB_INBOX_IDLE=x"}, "task")
	if want := "claude: SEALAB_INBOX_IDLE must be a whole number from 0 to 3600 with no leading zero\n"; r.stderr != want {
		t.Errorf("stderr %q, want %q", r.stderr, want)
	}
}

// With a nonempty CLAUDE_CONFIG_DIR the harness keeps its session record
// there: the front makes the directory, writes nothing in it, and drops
// --no-session-persistence. An entry that is there stays.
func TestTheClaudeFrontKeepsTheSessionInAConfigDirectoryOfTheCaller(t *testing.T) {
	kept := t.TempDir()
	if err := os.MkdirAll(filepath.Join(kept, "skills", "mine"), 0o755); err != nil {
		t.Fatal(err)
	}
	made := filepath.Join(t.TempDir(), "a", "claude")
	for dir, entries := range map[string]int{made: 0, kept: 1} {
		f := standIn(t, recorder)
		r := f.run(t, "claude", []string{"CLAUDE_CONFIG_DIR=" + dir, "persistence=caller"}, "task")
		if r.status != 0 {
			t.Fatalf("status %d, stderr %q", r.status, r.stderr)
		}
		if got, want := f.args(t), without(claudeArgs("claude-sonnet-5-6", "task"), "--no-session-persistence"); !slices.Equal(got, want) {
			t.Errorf("arguments:\n%q\nwant\n%q", got, want)
		}
		for _, want := range []string{"CLAUDE_CONFIG_DIR=" + dir, "persistence=caller"} {
			if !slices.Contains(f.env(t), want) {
				t.Errorf("the harness does not get %s", want)
			}
		}
		if es, err := os.ReadDir(dir); err != nil || len(es) != entries {
			t.Errorf("the entries of %s are %v, %v", dir, es, err)
		}
	}
}

func TestAnEmptyConfigDirectoryOfTheClaudeFrontChangesNothing(t *testing.T) {
	f := standIn(t, recorder)
	f.run(t, "claude", []string{"CLAUDE_CONFIG_DIR=", "persistence=caller"}, "task")
	if got, want := f.args(t), claudeArgs("claude-sonnet-5-6", "task"); !slices.Equal(got, want) {
		t.Errorf("arguments:\n%q\nwant\n%q", got, want)
	}
	if !slices.Contains(f.env(t), "persistence=caller") {
		t.Error("the harness does not get persistence=caller")
	}
}

func TestAConfigDirectoryThatTheClaudeFrontCannotMakeEndsTheTask(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	f := standIn(t, recorder)
	r := f.run(t, "claude", []string{"CLAUDE_CONFIG_DIR=" + file + "/x"}, "task")
	if r.status != 1 || f.ran() || !strings.HasPrefix(r.stderr, "claude: ") {
		t.Errorf("status %d, stderr %q, harness ran %v", r.status, r.stderr, f.ran())
	}
}

func TestTheClaudeFrontMakesAConfigDirectoryThatStartsWithADash(t *testing.T) {
	f := standIn(t, recorder)
	cmd := f.command(t, "claude", []string{"CLAUDE_CONFIG_DIR=-traces"}, "task")
	cmd.Dir = t.TempDir()
	if r := finish(t, cmd); r.status != 0 {
		t.Fatalf("status %d, stderr %q", r.status, r.stderr)
	}
	if es, err := os.ReadDir(filepath.Join(cmd.Dir, "-traces")); err != nil || len(es) != 0 {
		t.Errorf("the entries of -traces are %v, %v; want none", es, err)
	}
}

func TestAConfigDirectoryThatTakesNoEntryStartsTheHarnessOfTheClaudeFront(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root writes to a directory of mode 0555")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	f := standIn(t, recorder)
	if r := f.run(t, "claude", []string{"CLAUDE_CONFIG_DIR=" + dir}, "task"); r.status != 0 || !f.ran() {
		t.Errorf("status %d, stderr %q", r.status, r.stderr)
	}
}

// printing is a stand-in that prints events and ends with status.
func printing(events string, status string) string {
	return "cat <<'EOF'\n" + events + "EOF\nexit " + status + "\n"
}

func TestTheClaudeFrontWritesOneLineForEachStepAndTheResultAlone(t *testing.T) {
	long := strings.Repeat("x", 300)
	events := `{"type":"system","subtype":"init"}
{"type":"assistant","message":{"content":[{"type":"text","text":"I look."},{"type":"tool_use","name":"Bash","input":{"command":"ls\n  -l\t/tmp","b":"later","a":"earlier in the alphabet"}}]}}
not json at all
{"type":"assistant","message":{"content":[{"type":"text","text":"` + long + `"}]}}
{"type":"user","message":{"content":[{"type":"tool_result","content":"ignored"}]}}
null
[1]

{"type":"result","result":"the final message"}
`
	r := standIn(t, printing(events, "0")).run(t, "claude", nil, "task")
	if r.status != 0 || r.stdout != "the final message\n" {
		t.Errorf("status %d, standard output %q", r.status, r.stdout)
	}
	want := "I look.\nBash: ls -l /tmp\nnot json at all\n" + long[:200] + "\nnull\n[1]\n\n"
	if r.stderr != want {
		t.Errorf("standard error:\n%q\nwant\n%q", r.stderr, want)
	}
}

// A tool input with no string gives the input as JSON, and a nested string
// counts, in the order of the text. A control character that is no white space
// is one space, as a run. A cut counts characters, not bytes. A result that is
// no string gives nothing on standard output.
func TestTheClaudeFrontBoundsEachLineAndWritesNoResultThatIsNoString(t *testing.T) {
	events := `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Read","input":{}},{"type":"tool_use","name":"X","input":{"z":{"b":[1,"deep"]},"a":"no"}},{"type":"tool_use","name":"N","input":{"n": [1, true, null]}},{"type":"text","text":"a\u001bb\u0007\u0000c\u0085d"},{"type":"text","text":"` + strings.Repeat("é", 250) + `"}]}}
{"type":"result","is_error":true}
`
	r := standIn(t, printing(events, "0")).run(t, "claude", nil, "task")
	if r.status != 0 || r.stdout != "" {
		t.Errorf("status %d, standard output %q", r.status, r.stdout)
	}
	want := "Read: {}\nX: deep\nN: {\"n\":[1,true,null]}\na b c d\n" + strings.Repeat("é", 200) + "\n"
	if r.stderr != want {
		t.Errorf("standard error:\n%q\nwant\n%q", r.stderr, want)
	}
}

// Each line goes to the log as its event comes, and not at the end.
func TestAFrontWritesEachStepAsItComes(t *testing.T) {
	f := standIn(t, `echo 'a step'
while [ ! -e "$REC/go" ]; do sleep 0.02; done
`)
	cmd := f.command(t, "claude", nil, "task")
	log, err := os.Create(filepath.Join(f.rec, "log"))
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	cmd.Stderr = log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for i := 0; f.read(t, "log") != "a step\n"; i++ {
		if i > 300 {
			cmd.Process.Kill()
			t.Fatalf("the log holds %q while the harness runs", f.read(t, "log"))
		}
		f.waitFor(t, cmd, "log")
		sleep()
	}
	os.WriteFile(filepath.Join(f.rec, "go"), nil, 0o600)
	await(t, cmd, func() (string, string) { return "", "" })
}
