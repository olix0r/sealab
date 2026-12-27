package front

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/proxy"
)

// codexArgs is the argument list of Codex for a task with a home of its own.
func codexArgs(f *fixture, model, retries, task string) []string {
	p := "model_providers.sealab."
	args := []string{
		"exec",
		"--dangerously-bypass-approvals-and-sandbox",
		"--ephemeral",
		"--skip-git-repo-check",
		"--ignore-user-config",
		"-m", model,
	}
	for _, kv := range [][2]string{
		{"check_for_update_on_startup", "false"},
		{"analytics.enabled", "false"},
		{"features.plugins", "false"},
		{"web_search", `"disabled"`},
		{"include_permissions_instructions", "false"},
		{"allow_login_shell", "false"},
		{"developer_instructions", `"` + systemPrompt + `"`},
		{"model_provider", `"sealab"`},
		{p + "name", `"sealab"`},
		{p + "base_url", `"http://` + f.tcp + `/v1"`},
		{p + "wire_api", `"responses"`},
		{p + "env_key", `"SEALAB_KEY"`},
		{p + "request_max_retries", "0"},
		{p + "stream_max_retries", retries},
	} {
		args = append(args, "-c", kv[0]+"="+kv[1])
	}
	return append(args, "--", task)
}

// codexStandIn also records the home and its mode.
func codexStandIn(t *testing.T) *fixture {
	t.Helper()
	return standIn(t, recorder+`printf '%s' "$CODEX_HOME" > "$REC/home"
stat -c %a "$CODEX_HOME" > "$REC/mode"
`)
}

// The address of the kind openai, which codex speaks to, is the proxy's.
func TestTheCodexFrontGivesCodexTheAddressOfItsKind(t *testing.T) {
	f := codexStandIn(t)
	f.run(t, "codex", goodEnv, "a task")
	k, _ := proxy.Lookup("openai")
	if k.Address != "127.0.0.1:11811" || !slices.Contains(f.args(t), `model_providers.sealab.base_url="http://`+f.tcp+`/v1"`) {
		t.Errorf("the address %s, arguments %q", k.Address, f.args(t))
	}
}

func TestTheCodexFrontStartsTheHarnessWithTheFlagsAndTheSettingsOfAHeadlessRun(t *testing.T) {
	for _, c := range []struct {
		env         []string
		model, task string
	}{
		{nil, "gpt-6.2-astra", "a task"},
		{[]string{"CODEX_MODEL="}, "gpt-6.2-astra", "a task"},
		{[]string{"CODEX_MODEL=m-1"}, "m-1", "a task"},
		{nil, "gpt-6.2-astra", "-a task that starts with a dash"},
		{nil, "gpt-6.2-astra", "line one\nline \"two\" and 'three' and $HOME and `four`\n\\five"},
	} {
		f := codexStandIn(t)
		env := append([]string{"CODEX_MAX_RETRIES=2", "SEALAB_KEY=sealab-placeholder-not-a-key"}, c.env...)
		cmd := f.command(t, "codex", env, "--", c.task)
		if r := finish(t, cmd); r.status != 0 || r.stderr != "" {
			t.Fatalf("status %d, stderr %q", r.status, r.stderr)
		}
		if got, want := f.args(t), codexArgs(f, c.model, "2", c.task); !slices.Equal(got, want) {
			t.Errorf("arguments:\n%q\nwant\n%q", got, want)
		}
		if got := f.read(t, "stdin"); got != "end\n" {
			t.Errorf("standard input: %q, want its end", got)
		}
		// The front is the harness, so that nothing stands between it and
		// the proxy.
		if got := strings.TrimSpace(f.read(t, "pid")); got != strconv.Itoa(cmd.Process.Pid) {
			t.Errorf("the harness is process %s, and the front %d", got, cmd.Process.Pid)
		}
		var got []string
		for _, e := range f.env(t) {
			if (strings.HasPrefix(e, "CODEX_") || strings.HasPrefix(e, "SEALAB_")) && !strings.HasPrefix(e, "CODEX_HOME=") {
				got = append(got, e)
			}
		}
		slices.Sort(got)
		slices.Sort(env)
		if !slices.Equal(got, env) {
			t.Errorf("the harness's environment %q, want %q", got, env)
		}
	}
}

func TestTheHomeOfTheCodexFrontIsNewPrivateAndBelowVarTmp(t *testing.T) {
	var homes []string
	for _, extra := range [][]string{nil, {"CODEX_HOME="}} {
		f := codexStandIn(t)
		if r := f.run(t, "codex", append([]string{"CODEX_MAX_RETRIES=4"}, extra...), "task"); r.status != 0 {
			t.Fatalf("status %d, stderr %q", r.status, r.stderr)
		}
		home := f.read(t, "home")
		if filepath.Dir(home) != "/var/tmp" || !strings.HasPrefix(filepath.Base(home), "sealab-codex.") {
			t.Errorf("the home %q is not a directory below /var/tmp", home)
		}
		if mode := strings.TrimSpace(f.read(t, "mode")); mode != "700" {
			t.Errorf("the mode of the home is %s", mode)
		}
		if _, err := os.Stat(home); err != nil {
			t.Errorf("the home is gone after the harness ended: %v", err)
		}
		if !slices.Contains(f.args(t), "--ephemeral") {
			t.Errorf("no --ephemeral in %q", f.args(t))
		}
		homes = append(homes, home)
	}
	if homes[0] == homes[1] {
		t.Errorf("two starts share the home %s", homes[0])
	}
}

func TestATestThatStartsTheCodexFrontLeavesNoHomeBehind(t *testing.T) {
	var home string
	t.Run("a start", func(t *testing.T) {
		f := standIn(t, recorder)
		f.run(t, "codex", goodEnv, "task")
		for _, e := range f.env(t) {
			if v, ok := strings.CutPrefix(e, "CODEX_HOME="); ok {
				home = v
			}
		}
		if _, err := os.Stat(home); err != nil || home == "" {
			t.Fatalf("the front made no home: %v", err)
		}
	})
	if _, err := os.Stat(home); err == nil && home != "" {
		os.RemoveAll(home)
		t.Errorf("the home %s is there after the test", home)
	}
}

func TestTheCodexFrontRefusesARetryCountThatIsNoWholeNumber(t *testing.T) {
	refused(t, "codex", "CODEX_MAX_RETRIES", noNumbers)
	accepted(t, "codex", "CODEX_MAX_RETRIES", []string{"0", "4", "12", "99"})
	f := codexStandIn(t)
	r := f.run(t, "codex", []string{"CODEX_MAX_RETRIES="}, "task")
	if want := "codex: CODEX_MAX_RETRIES must be a whole number from 0 to 99 with no leading zero\n"; r.status != 2 || r.stderr != want || f.ran() {
		t.Errorf("empty: status %d, stderr %q", r.status, r.stderr)
	}
}

func TestThePromptOfTheCodexFrontIsATomlBasicStringAsItStands(t *testing.T) {
	if prompt == "" || strings.ContainsFunc(prompt, func(r rune) bool { return r == '"' || r == '\\' || r < 0x20 || r == 0x7f }) {
		t.Errorf("the prompt %q is no TOML basic string", prompt)
	}
}

// `codex exec -- -` reads the prompt from standard input.
func TestTheCodexFrontRefusesATaskThatIsOneDash(t *testing.T) {
	f := codexStandIn(t)
	r := f.run(t, "codex", goodEnv, "--", "-")
	want := "codex: the task must not be empty, and must not be one dash, which codex reads as a prompt on standard input\n"
	if r.status != 2 || r.stderr != want || f.ran() {
		t.Errorf("status %d, stderr %q, harness ran %v", r.status, r.stderr, f.ran())
	}
	for _, task := range []string{"--", "- ", "-a", " "} {
		f := codexStandIn(t)
		if r := f.run(t, "codex", goodEnv, "--", task); r.status != 0 || r.stderr != "" || !f.ran() {
			t.Errorf("%q: status %d, stderr %q", task, r.status, r.stderr)
		}
	}
}

// The effort and the access program are arguments only when their variables are
// set and not empty, after the last fixed setting and before "--".
func TestTheCodexFrontGivesTheEffortAndTheAccessProgramOnlyWhenSet(t *testing.T) {
	access := func(p string) []string {
		return []string{"-c", "model_providers.sealab.capabilities.cyber_access_programs=true", "--cyber-access-program", p}
	}
	effort := func(e string) []string { return []string{"-c", `model_reasoning_effort="` + e + `"`} }
	for _, c := range []struct {
		env  []string
		more []string
	}{
		{nil, nil},
		{[]string{"CODEX_REASONING_EFFORT=", "CODEX_CYBER_ACCESS_PROGRAM="}, nil},
		{[]string{"CODEX_REASONING_EFFORT=a"}, effort("a")},
		{[]string{"CODEX_REASONING_EFFORT=abcdefghijklmnop"}, effort("abcdefghijklmnop")},
		{[]string{"CODEX_CYBER_ACCESS_PROGRAM=program2"}, access("program2")},
		{[]string{"CODEX_CYBER_ACCESS_PROGRAM=daybreak_blue", "CODEX_REASONING_EFFORT=low"}, append(effort("low"), access("daybreak_blue")...)},
	} {
		f := codexStandIn(t)
		env := append([]string{"CODEX_MAX_RETRIES=2", "effort=caller", "ephemeral=caller", "task=caller", "private=caller"}, c.env...)
		if r := f.run(t, "codex", env, "a task"); r.status != 0 || r.stderr != "" {
			t.Fatalf("%q: status %d, stderr %q", c.env, r.status, r.stderr)
		}
		want := codexArgs(f, "gpt-6.2-astra", "2", "a task")
		want = slices.Insert(want, len(want)-2, c.more...)
		if got := f.args(t); !slices.Equal(got, want) {
			t.Errorf("%q: arguments:\n%q\nwant\n%q", c.env, got, want)
		}
		for _, e := range env {
			if !slices.Contains(f.env(t), e) {
				t.Errorf("%q: the harness does not get %s", c.env, e)
			}
		}
	}
}

func TestTheCodexFrontRefusesAnEffortThatIsNoWordOfOneToSixteenSmallLetters(t *testing.T) {
	bad := []string{"High", "HIGH", "hi gh", " low", "low ", "low\nhigh", "low\n", "1", "low1", "high-2", "x_y", "\"low\"", "lo\"w", "low\\", "$HOME", "`id`", "abcdefghijklmnopq", "é", "-", "*", "[a-z]"}
	refused(t, "codex", "CODEX_REASONING_EFFORT", bad, "CODEX_MAX_RETRIES=4")
	f := codexStandIn(t)
	r := f.run(t, "codex", append(slices.Clone(goodEnv), "CODEX_REASONING_EFFORT=1"), "task")
	if want := "codex: CODEX_REASONING_EFFORT must be one word of 1 to 16 small letters, or empty\n"; r.stderr != want {
		t.Errorf("stderr %q, want %q", r.stderr, want)
	}
}

func TestTheCodexFrontRefusesAnAccessProgramThatIsNoWordOfSmallLettersDigitsAndUnderscores(t *testing.T) {
	bad := []string{"Daybreak_blue", "daybreak-blue", "daybreak blue", " x", "x\n", "-x", "\"x\"", "$HOME", "é", "x;y", "[a-z]", "*"}
	refused(t, "codex", "CODEX_CYBER_ACCESS_PROGRAM", bad, "CODEX_MAX_RETRIES=4")
	f := codexStandIn(t)
	r := f.run(t, "codex", append(slices.Clone(goodEnv), "CODEX_CYBER_ACCESS_PROGRAM=X"), "task")
	if want := "codex: CODEX_CYBER_ACCESS_PROGRAM must hold only small letters, digits and underscores, or be empty\n"; r.stderr != want {
		t.Errorf("stderr %q, want %q", r.stderr, want)
	}
}

// A home of the caller is made or reused as it is, and the session stays there.
func TestTheCodexFrontKeepsAHomeOfTheCallerAndItsSession(t *testing.T) {
	made := filepath.Join(t.TempDir(), "a", "codex")
	used := t.TempDir()
	if err := os.WriteFile(filepath.Join(used, "marker"), []byte("first"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, home := range []string{made, used} {
		f := codexStandIn(t)
		if r := f.run(t, "codex", []string{"CODEX_MAX_RETRIES=2", "CODEX_HOME=" + home}, "a task"); r.status != 0 || r.stderr != "" {
			t.Fatalf("status %d, stderr %q", r.status, r.stderr)
		}
		if got := f.read(t, "home"); got != home {
			t.Errorf("the home is %q, want %q", got, home)
		}
		if got, want := f.args(t), without(codexArgs(f, "gpt-6.2-astra", "2", "a task"), "--ephemeral"); !slices.Equal(got, want) {
			t.Errorf("arguments:\n%q\nwant\n%q", got, want)
		}
	}
	if data, err := os.ReadFile(filepath.Join(used, "marker")); err != nil || string(data) != "first" {
		t.Errorf("the marker is %q, %v", data, err)
	}
}

func TestAHomeThatTheCodexFrontCannotMakeEndsTheTask(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	f := codexStandIn(t)
	r := f.run(t, "codex", []string{"CODEX_MAX_RETRIES=2", "CODEX_HOME=" + file + "/x"}, "task")
	if r.status != 1 || f.ran() || !strings.HasPrefix(r.stderr, "codex: ") {
		t.Errorf("status %d, stderr %q, harness ran %v", r.status, r.stderr, f.ran())
	}
}
