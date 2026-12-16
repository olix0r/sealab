// Package codex holds the tests of the Codex image's files. It has no code.
package codex

import (
	"bytes"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"sealab/internal/proxy"
)

// The system prompt, word for word: the words of sealab-claude.
const systemPrompt = "You work in a task, a container with no network, of a sealab realm. " +
	"Before you do anything else, run `sealab skill`, and follow the guide that it prints: it says how to work here. " +
	"No person reads your questions: decide, act, and end with your answer."

// wantArgs is the argument list of the harness: the flags, the model, each
// setting as -c KEY=VALUE with VALUE in TOML, and the task after "--".
func wantArgs(t *testing.T, model, retries, task string) []string {
	t.Helper()
	k, _ := proxy.Lookup("openai")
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
		{"developer_instructions", `"` + systemPrompt + `"`},
		{"model_provider", `"sealab"`},
		{p + "name", `"sealab"`},
		{p + "base_url", `"http://` + k.Address + `/v1"`},
		{p + "wire_api", `"responses"`},
		{p + "env_key", `"SEALAB_KEY"`},
		{p + "request_max_retries", "0"},
		{p + "stream_max_retries", retries},
	} {
		args = append(args, "-c", kv[0]+"="+kv[1])
	}
	return append(args, "--", task)
}

// standIn writes a codex that records its arguments, each ended by a NUL, its
// environment, whether its standard input is at its end, and its home with the
// mode of the home. It returns the directory of the record and the directory
// that holds the stand-in, for the PATH.
func standIn(t *testing.T) (rec, bin string) {
	t.Helper()
	rec, bin = t.TempDir(), t.TempDir()
	script := `for a; do printf '%s\0' "$a"; done > "$REC/args"
env > "$REC/env"
printf '%s' "$CODEX_HOME" > "$REC/home"
stat -c %a "$CODEX_HOME" > "$REC/mode"
if read -r line; then echo open > "$REC/stdin"; else echo end > "$REC/stdin"; fi
`
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	// With CODEX_HOME unset or empty, the program makes its own home below
	// /var/tmp of the host, and nothing else removes it: the test does.
	t.Cleanup(func() {
		if data, err := os.ReadFile(filepath.Join(rec, "home")); err == nil && len(data) > 0 {
			os.RemoveAll(string(data))
		}
	})
	return rec, bin
}

// start runs sealab-codex with args under a made-up environment, with a
// standard input that holds a line, so that only /dev/null is at its end.
// TMPDIR is a directory of the test, which the home must not be below.
func start(t *testing.T, bin, rec, tmp string, env []string, args ...string) (status int, stderr string) {
	t.Helper()
	script, err := filepath.Abs("sealab-codex")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", append([]string{script}, args...)...)
	cmd.Env = append([]string{"PATH=" + bin + ":/usr/bin:/bin", "REC=" + rec, "TMPDIR=" + tmp}, env...)
	cmd.Stdin = strings.NewReader("a line\n")
	var buf bytes.Buffer
	cmd.Stderr = &buf
	err = cmd.Run()
	var xe *exec.ExitError
	if errors.As(err, &xe) {
		return xe.ExitCode(), buf.String()
	}
	if err != nil {
		t.Fatal(err)
	}
	return 0, buf.String()
}

func argsOf(t *testing.T, rec string) []string {
	t.Helper()
	return strings.Split(strings.TrimSuffix(readFile(t, rec, "args"), "\x00"), "\x00")
}

func TestTheProgramStartsTheHarnessWithTheFlagsAndTheSettingsOfAHeadlessRun(t *testing.T) {
	for _, c := range []struct {
		name  string
		env   []string
		model string
		task  string
	}{
		{"default model", nil, "gpt-6.2-astra", "a task"},
		{"empty model", []string{"CODEX_MODEL="}, "gpt-6.2-astra", "a task"},
		{"model of the environment", []string{"CODEX_MODEL=m-1"}, "m-1", "a task"},
		{"a task that starts with a dash", nil, "gpt-6.2-astra", "-a task that starts with a dash"},
		{"a task of lines and quotes", nil, "gpt-6.2-astra", "line one\nline \"two\" and 'three' and $HOME and `four`\n\\five"},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec, bin := standIn(t)
			tmp := t.TempDir()
			env := append([]string{"CODEX_MAX_RETRIES=2", "SEALAB_KEY=sealab-placeholder-not-a-key"}, c.env...)
			if status, stderr := start(t, bin, rec, tmp, env, c.task); status != 0 || stderr != "" {
				t.Fatalf("status %d, stderr %q", status, stderr)
			}
			if got, want := argsOf(t, rec), wantArgs(t, c.model, "2", c.task); !slices.Equal(got, want) {
				t.Errorf("arguments:\n%q\nwant\n%q", got, want)
			}
			if got := readFile(t, rec, "stdin"); got != "end\n" {
				t.Errorf("standard input: %q, want its end", got)
			}
			// The program sets one variable, CODEX_HOME, and removes none:
			// the stand-in sees the variables that the test gave.
			got := map[string]bool{}
			for _, e := range strings.Split(readFile(t, rec, "env"), "\n") {
				if strings.HasPrefix(e, "CODEX_") || strings.HasPrefix(e, "SEALAB_") {
					got[strings.SplitN(e, "=", 2)[0]+"="+strings.SplitN(e, "=", 2)[1]] = true
				}
			}
			for _, e := range env {
				if !got[e] {
					t.Errorf("the harness's environment lacks %q", e)
				}
			}
			for e := range got {
				if !slices.Contains(env, e) && !strings.HasPrefix(e, "CODEX_HOME=") {
					t.Errorf("the harness's environment holds %q, which nobody gave", e)
				}
			}
		})
	}
}

// With CODEX_HOME unset or empty, the home is a new directory of mode 0700
// below /var/tmp, and not below the temporary directory, which the harness
// refuses for its helper programs. A second start gets another one, and
// nothing removes it.
func TestTheHomeIsANewPrivateDirectoryBelowVarTmpAndNotBelowTheTemporaryDirectory(t *testing.T) {
	if info, err := os.Stat("/var/tmp"); err != nil || !info.IsDir() {
		t.Skip("there is no /var/tmp")
	}
	var homes []string
	for range 2 {
		rec, bin := standIn(t)
		tmp := t.TempDir()
		if status, stderr := start(t, bin, rec, tmp, []string{"CODEX_MAX_RETRIES=4"}, "task"); status != 0 || stderr != "" {
			t.Fatalf("status %d, stderr %q", status, stderr)
		}
		home := readFile(t, rec, "home")
		if !strings.HasPrefix(home, "/var/tmp/") || strings.HasPrefix(home, tmp) || filepath.Dir(home) != "/var/tmp" {
			t.Errorf("the home %q is not a directory below /var/tmp", home)
		}
		if mode := strings.TrimSpace(readFile(t, rec, "mode")); mode != "700" {
			t.Errorf("the mode of the home is %s", mode)
		}
		if _, err := os.Stat(home); err != nil {
			t.Errorf("the home is gone after the harness ended: %v", err)
		}
		homes = append(homes, home)
	}
	if homes[0] == homes[1] {
		t.Errorf("two starts share the home %s", homes[0])
	}
}

// refused runs sealab-codex with args and env, and returns its exit status and
// its standard error. The stand-in harness records whether it ran.
func refused(t *testing.T, env []string, args ...string) (status int, stderr string, ran bool) {
	t.Helper()
	rec, bin := standIn(t)
	status, stderr = start(t, bin, rec, t.TempDir(), env, args...)
	if _, err := os.Stat(filepath.Join(rec, "args")); err == nil {
		ran = true
	}
	return status, stderr, ran
}

func TestTheProgramTakesExactlyOneArgument(t *testing.T) {
	for _, args := range [][]string{nil, {"a", "b"}, {"a", "b", "c"}} {
		status, stderr, ran := refused(t, []string{"CODEX_MAX_RETRIES=4"}, args...)
		if status != 2 || stderr != "usage: sealab-codex TASK\n" || ran {
			t.Errorf("%q: status %d, stderr %q, harness ran %v", args, status, stderr, ran)
		}
	}
}

// The retries are the program's own variable, which the image sets. The
// program refuses a value that is no whole number from 0 to 99 with no leading
// zero, and a variable that is not set, and does not start the harness.
func TestTheProgramRefusesARetryCountThatIsNoWholeNumber(t *testing.T) {
	check := func(env []string, label string) {
		status, stderr, ran := refused(t, env, "task")
		if status != 2 || ran || strings.Count(stderr, "\n") != 1 || !strings.HasPrefix(stderr, "sealab-codex: CODEX_MAX_RETRIES") {
			t.Errorf("%s: status %d, stderr %q, harness ran %v", label, status, stderr, ran)
		}
	}
	check(nil, "not set")
	for _, v := range []string{"", "-1", "x", "1.5", " 2", "2 ", "0x2", "1e3", "2\n3", "00", "04", "007", "100", "999999999999999999999", "+4"} {
		check([]string{"CODEX_MAX_RETRIES=" + v}, strconv.Quote(v))
	}
	for _, v := range []string{"0", "4", "12", "99"} {
		if status, stderr, ran := refused(t, []string{"CODEX_MAX_RETRIES=" + v}, "task"); status != 0 || stderr != "" || !ran {
			t.Errorf("%q: status %d, stderr %q, harness ran %v", v, status, stderr, ran)
		}
	}
}

// The system prompt is a TOML basic string as it stands: no quote, no
// backslash and no control character, so that the program builds the value
// with two quotes around it. A change of the prompt that breaks that fails
// here.
func TestThePromptIsATomlBasicStringAsItStands(t *testing.T) {
	rec, bin := standIn(t)
	if status, stderr := start(t, bin, rec, t.TempDir(), []string{"CODEX_MAX_RETRIES=4"}, "task"); status != 0 {
		t.Fatalf("status %d, stderr %q", status, stderr)
	}
	var value string
	for _, a := range argsOf(t, rec) {
		if v, ok := strings.CutPrefix(a, "developer_instructions="); ok {
			value = v
		}
	}
	if len(value) < 2 || value[0] != '"' || value[len(value)-1] != '"' {
		t.Fatalf("the value %q is no quoted string", value)
	}
	inner := value[1 : len(value)-1]
	for _, r := range inner {
		if r == '"' || r == '\\' || r < 0x20 || r == 0x7f {
			t.Errorf("the prompt holds %q, which a TOML basic string escapes", r)
		}
	}
	if inner != systemPrompt {
		t.Errorf("the prompt is %q", inner)
	}
}

// The prompt of sealab-codex and that of sealab-claude are the same words.
func TestThePromptIsThatOfSealabClaude(t *testing.T) {
	claude, err := os.ReadFile(filepath.Join("..", "claude", "sealab-claude"))
	if err != nil {
		t.Fatal(err)
	}
	codex, err := os.ReadFile("sealab-codex")
	if err != nil {
		t.Fatal(err)
	}
	a := regexp.MustCompile(`--append-system-prompt '([^']*)'`).FindSubmatch(claude)
	b := regexp.MustCompile(`(?m)^prompt='([^']*)'$`).FindSubmatch(codex)
	if a == nil || b == nil {
		t.Fatalf("a prompt is not found: %v, %v", a != nil, b != nil)
	}
	if !bytes.Equal(a[1], b[1]) || string(b[1]) != systemPrompt {
		t.Errorf("the prompts differ:\n%s\n%s", a[1], b[1])
	}
}

func readFile(t *testing.T, dir, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// The base address of the harness is the address of the kind, which the proxy
// serves in every task, and the build file holds the entry point, the ENV
// lines and nothing of Claude Code.
func TestTheCodexImageHoldsTheEntryPointTheSettingsAndNoClaude(t *testing.T) {
	data, err := os.ReadFile("Containerfile")
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	k, _ := proxy.Lookup("openai")
	for _, want := range []string{
		"ARG BASE=localhost/sealab-base-lower:dev",
		`ENTRYPOINT ["/usr/local/bin/sealab-proxy", "--require", "` + k.Name + `", "--", "/usr/local/bin/sealab-codex"]`,
		"COPY --chmod=0755 sealab-codex /usr/local/bin/sealab-codex",
		"codex-package-$target.tar.zst",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("images/codex/Containerfile lacks %q", want)
		}
	}
	// The digests are build arguments with no default.
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "ARG CODEX_SHA256") && strings.Contains(line, "=") {
			t.Errorf("%q gives a digest a default", line)
		}
	}
	env := map[string]string{}
	for _, line := range strings.Split(strings.ReplaceAll(text, "\\\n", " "), "\n") {
		if rest, ok := strings.CutPrefix(line, "ENV "); ok {
			for _, w := range strings.Fields(rest) {
				name, value, _ := strings.Cut(w, "=")
				env[name] = value
			}
		}
	}
	if want := map[string]string{"SEALAB_KEY": "sealab-placeholder-not-a-key", "CODEX_MAX_RETRIES": "4"}; !maps.Equal(env, want) {
		t.Errorf("the ENV lines are %v, want %v", env, want)
	}
	code := regexp.MustCompile(`(?m)^#.*$`).ReplaceAllString(text, "")
	if m := regexp.MustCompile(`(?i)claude|anthropic|skill`).FindString(code); m != "" {
		t.Errorf("the build file names %q outside its comments", m)
	}
	script, _ := os.ReadFile("sealab-codex")
	if !strings.Contains(string(script), `"http://`+k.Address+`/v1"`) {
		t.Errorf("sealab-codex does not give the harness the address %s of the kind", k.Address)
	}
}

// `codex exec -- -` reads the prompt from standard input, which is /dev/null,
// and an empty task is no task. The program refuses both with one line, and
// does not start the harness. A dash with more after it is a task.
func TestTheProgramRefusesATaskThatIsOneDashOrEmpty(t *testing.T) {
	for _, task := range []string{"", "-"} {
		status, stderr, ran := refused(t, []string{"CODEX_MAX_RETRIES=4"}, task)
		if status != 2 || ran || strings.Count(stderr, "\n") != 1 || !strings.HasPrefix(stderr, "sealab-codex: ") {
			t.Errorf("%q: status %d, stderr %q, harness ran %v", task, status, stderr, ran)
		}
	}
	for _, task := range []string{"--", "- ", "-a", " "} {
		if status, stderr, ran := refused(t, []string{"CODEX_MAX_RETRIES=4"}, task); status != 0 || stderr != "" || !ran {
			t.Errorf("%q: status %d, stderr %q, harness ran %v", task, status, stderr, ran)
		}
	}
}

// A test that starts the program removes the home that it made, which is
// below /var/tmp of the host.
func TestATestThatStartsTheProgramLeavesNoHomeBehind(t *testing.T) {
	if info, err := os.Stat("/var/tmp"); err != nil || !info.IsDir() {
		t.Skip("there is no /var/tmp")
	}
	var home string
	t.Run("a start", func(t *testing.T) {
		rec, bin := standIn(t)
		if status, stderr := start(t, bin, rec, t.TempDir(), []string{"CODEX_MAX_RETRIES=4"}, "task"); status != 0 {
			t.Fatalf("status %d, stderr %q", status, stderr)
		}
		home = readFile(t, rec, "home")
		if _, err := os.Stat(home); err != nil {
			t.Fatalf("the program made no home: %v", err)
		}
	})
	if _, err := os.Stat(home); err == nil {
		os.RemoveAll(home)
		t.Errorf("the home %s is there after the test", home)
	}
}

// The effort is a -c argument with a TOML basic string when
// CODEX_REASONING_EFFORT is set and not empty, and no argument when it is empty
// or not set.
func TestTheProgramGivesTheReasoningEffortOnlyWhenItIsSetAndNotEmpty(t *testing.T) {
	for _, c := range []struct {
		name string
		env  []string
		want string
	}{
		{"not set", nil, ""},
		{"empty", []string{"CODEX_REASONING_EFFORT="}, ""},
		{"low", []string{"CODEX_REASONING_EFFORT=low"}, "low"},
		{"high", []string{"CODEX_REASONING_EFFORT=high"}, "high"},
		{"one letter", []string{"CODEX_REASONING_EFFORT=a"}, "a"},
		{"16 letters", []string{"CODEX_REASONING_EFFORT=abcdefghijklmnop"}, "abcdefghijklmnop"},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec, bin := standIn(t)
			env := append([]string{"CODEX_MAX_RETRIES=2"}, c.env...)
			if status, stderr := start(t, bin, rec, t.TempDir(), env, "a task"); status != 0 || stderr != "" {
				t.Fatalf("status %d, stderr %q", status, stderr)
			}
			want := wantArgs(t, "gpt-6.2-astra", "2", "a task")
			if c.want != "" {
				// The setting comes after the last fixed setting, before "--".
				n := len(want) - 2
				want = slices.Concat(want[:n:n], []string{"-c", "model_reasoning_effort=" + strconv.Quote(c.want)}, want[n:])
			}
			got := argsOf(t, rec)
			if !slices.Equal(got, want) {
				t.Errorf("arguments:\n%q\nwant\n%q", got, want)
			}
			for _, a := range got {
				if v, ok := strings.CutPrefix(a, "model_reasoning_effort="); ok {
					if u, err := tomlBasicString(v); err != nil || u != c.want {
						t.Errorf("the value %q is no TOML basic string of %q: got %q, %v", v, c.want, u, err)
					}
				}
			}
		})
	}
}

// tomlBasicString decodes v as the one form of a TOML basic string that the
// program emits: a word of 1 to 16 small ASCII letters between quotes. It
// holds no escape; no TOML module is in the build.
func tomlBasicString(v string) (string, error) {
	if len(v) < 2 || v[0] != '"' || v[len(v)-1] != '"' {
		return "", errors.New("no quotes around the value")
	}
	body := v[1 : len(v)-1]
	if !regexp.MustCompile(`^[a-z]{1,16}$`).MatchString(body) {
		return "", errors.New("the body is no word of 1 to 16 small ASCII letters")
	}
	return body, nil
}

// The program passes the caller's variable "effort" on to the harness as it
// is: it keeps no variable of that name of its own.
func TestTheProgramLeavesAVariableNamedEffortAsTheCallerSetIt(t *testing.T) {
	for _, extra := range [][]string{nil, {"CODEX_REASONING_EFFORT=low"}, {"CODEX_REASONING_EFFORT="}} {
		rec, bin := standIn(t)
		env := append([]string{"CODEX_MAX_RETRIES=2", "effort=caller"}, extra...)
		if status, stderr := start(t, bin, rec, t.TempDir(), env, "a task"); status != 0 || stderr != "" {
			t.Fatalf("%q: status %d, stderr %q", extra, status, stderr)
		}
		if !slices.Contains(strings.Split(readFile(t, rec, "env"), "\n"), "effort=caller") {
			t.Errorf("%q: the harness does not get effort=caller", extra)
		}
	}
}

// The program passes the caller's variables "ephemeral", "task" and "private"
// on to the harness as they are, with the home of the caller and without: it
// keeps no variable of those names of its own.
func TestTheProgramLeavesAVariableNamedEphemeralAsTheCallerSetIt(t *testing.T) {
	for _, extra := range [][]string{nil, {"CODEX_HOME="}, {"CODEX_HOME=" + filepath.Join(t.TempDir(), "h")}} {
		rec, bin := standIn(t)
		env := append([]string{"CODEX_MAX_RETRIES=2", "ephemeral=caller", "task=from-maker", "private=from-maker"}, extra...)
		if status, stderr := start(t, bin, rec, t.TempDir(), env, "a task"); status != 0 || stderr != "" {
			t.Fatalf("%q: status %d, stderr %q", extra, status, stderr)
		}
		got := strings.Split(readFile(t, rec, "env"), "\n")
		for _, want := range []string{"ephemeral=caller", "task=from-maker", "private=from-maker"} {
			if !slices.Contains(got, want) {
				t.Errorf("%q: the harness does not get %s", extra, want)
			}
		}
	}
}

// The effort is a word of 1 to 16 small letters. The program refuses any other
// nonempty value with one line and the status 2, and does not start the harness.
func TestTheProgramRefusesAnEffortThatIsNoWordOfOneToSixteenSmallLetters(t *testing.T) {
	for _, v := range []string{"High", "HIGH", "hi gh", " low", "low ", "low\nhigh", "low\n", "1", "low1", "high-2", "x_y", "\"low\"", "lo\"w", "low\\", "$HOME", "`id`", "abcdefghijklmnopq", "é", "-", "*", "[a-z]"} {
		status, stderr, ran := refused(t, []string{"CODEX_MAX_RETRIES=4", "CODEX_REASONING_EFFORT=" + v}, "task")
		if status != 2 || ran || strings.Count(stderr, "\n") != 1 || !strings.HasPrefix(stderr, "sealab-codex: CODEX_REASONING_EFFORT") {
			t.Errorf("%q: status %d, stderr %q, harness ran %v", v, status, stderr, ran)
		}
	}
}

// withoutFlag returns args without the flag.
func withoutFlag(args []string, flag string) []string {
	return slices.DeleteFunc(slices.Clone(args), func(a string) bool { return a == flag })
}

// When CODEX_HOME is set and not empty, the program keeps it, makes it, and
// drops --ephemeral, so that the harness keeps its session record there.
func TestAHomeOfTheCallerIsKeptAndMadeAndTheSessionStays(t *testing.T) {
	rec, bin := standIn(t)
	home := filepath.Join(t.TempDir(), "a", "codex")
	env := []string{"CODEX_MAX_RETRIES=2", "CODEX_HOME=" + home}
	if status, stderr := start(t, bin, rec, t.TempDir(), env, "a task"); status != 0 || stderr != "" {
		t.Fatalf("status %d, stderr %q", status, stderr)
	}
	if got := readFile(t, rec, "home"); got != home {
		t.Errorf("the home is %q, want %q", got, home)
	}
	if info, err := os.Stat(home); err != nil || !info.IsDir() {
		t.Errorf("the home %s: %v", home, err)
	}
	if got, want := argsOf(t, rec), withoutFlag(wantArgs(t, "gpt-6.2-astra", "2", "a task"), "--ephemeral"); !slices.Equal(got, want) {
		t.Errorf("arguments:\n%q\nwant\n%q", got, want)
	}
}

// A home that holds a record is reused as it is: the program keeps what is
// there, passes the same home, and gives no --ephemeral.
func TestAHomeThatHoldsARecordIsReusedAndItsRecordStays(t *testing.T) {
	rec, bin := standIn(t)
	home := t.TempDir()
	marker := filepath.Join(home, "marker")
	if err := os.WriteFile(marker, []byte("first"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := []string{"CODEX_MAX_RETRIES=2", "CODEX_HOME=" + home}
	if status, stderr := start(t, bin, rec, t.TempDir(), env, "a task"); status != 0 || stderr != "" {
		t.Fatalf("status %d, stderr %q", status, stderr)
	}
	if got := readFile(t, rec, "home"); got != home {
		t.Errorf("the home is %q, want %q", got, home)
	}
	if got := readFile(t, home, "marker"); got != "first" {
		t.Errorf("the marker is %q, want %q", got, "first")
	}
	if got, want := argsOf(t, rec), withoutFlag(wantArgs(t, "gpt-6.2-astra", "2", "a task"), "--ephemeral"); !slices.Equal(got, want) {
		t.Errorf("arguments:\n%q\nwant\n%q", got, want)
	}
}

// An empty CODEX_HOME is no home: the program makes its own below /var/tmp and
// the harness gets --ephemeral.
func TestAnEmptyHomeIsTheHomeOfToday(t *testing.T) {
	if info, err := os.Stat("/var/tmp"); err != nil || !info.IsDir() {
		t.Skip("there is no /var/tmp")
	}
	rec, bin := standIn(t)
	env := []string{"CODEX_MAX_RETRIES=2", "CODEX_HOME="}
	if status, stderr := start(t, bin, rec, t.TempDir(), env, "a task"); status != 0 || stderr != "" {
		t.Fatalf("status %d, stderr %q", status, stderr)
	}
	if home := readFile(t, rec, "home"); filepath.Dir(home) != "/var/tmp" {
		t.Errorf("the home %q is not below /var/tmp", home)
	}
	if got, want := argsOf(t, rec), wantArgs(t, "gpt-6.2-astra", "2", "a task"); !slices.Equal(got, want) {
		t.Errorf("arguments:\n%q\nwant\n%q", got, want)
	}
}

// A home that the program cannot make ends the task with status 1.
func TestAHomeThatCannotBeMadeEndsTheTask(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	status, stderr, ran := refused(t, []string{"CODEX_MAX_RETRIES=2", "CODEX_HOME=" + file + "/x"}, "task")
	if status != 1 || ran || stderr == "" {
		t.Errorf("status %d, stderr %q, harness ran %v", status, stderr, ran)
	}
}

func TestTheProgramAsksForAnAccessProgramOnlyWhenTheVariableIsSetAndNotEmpty(t *testing.T) {
	for _, c := range []struct {
		name string
		env  []string
		want string
	}{
		{"not set", nil, ""},
		{"empty", []string{"CODEX_CYBER_ACCESS_PROGRAM="}, ""},
		{"daybreak_blue", []string{"CODEX_CYBER_ACCESS_PROGRAM=daybreak_blue"}, "daybreak_blue"},
		{"a digit", []string{"CODEX_CYBER_ACCESS_PROGRAM=program2"}, "program2"},
		{"after the effort", []string{"CODEX_REASONING_EFFORT=low", "CODEX_CYBER_ACCESS_PROGRAM=daybreak_blue"}, "daybreak_blue"},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec, bin := standIn(t)
			env := append([]string{"CODEX_MAX_RETRIES=2"}, c.env...)
			if status, stderr := start(t, bin, rec, t.TempDir(), env, "a task"); status != 0 || stderr != "" {
				t.Fatalf("status %d, stderr %q", status, stderr)
			}
			want := wantArgs(t, "gpt-6.2-astra", "2", "a task")
			n := len(want) - 2
			if slices.Contains(c.env, "CODEX_REASONING_EFFORT=low") {
				want = slices.Concat(want[:n:n], []string{"-c", `model_reasoning_effort="low"`}, want[n:])
				n += 2
			}
			if c.want != "" {
				want = slices.Concat(want[:n:n], []string{
					"-c", "model_providers.sealab.capabilities.cyber_access_programs=true",
					"--cyber-access-program", c.want,
				}, want[n:])
			}
			if got := argsOf(t, rec); !slices.Equal(got, want) {
				t.Errorf("arguments:\n%q\nwant\n%q", got, want)
			}
		})
	}
}

func TestTheProgramRefusesAnAccessProgramThatIsNoWordOfSmallLettersDigitsAndUnderscores(t *testing.T) {
	for _, v := range []string{"Daybreak_blue", "daybreak-blue", "daybreak blue", " x", "x\n", "-x", "\"x\"", "$HOME", "é", "x;y", "[a-z]", "*"} {
		status, stderr, ran := refused(t, []string{"CODEX_MAX_RETRIES=4", "CODEX_CYBER_ACCESS_PROGRAM=" + v}, "task")
		if status != 2 || ran || strings.Count(stderr, "\n") != 1 || !strings.HasPrefix(stderr, "sealab-codex: CODEX_CYBER_ACCESS_PROGRAM") {
			t.Errorf("%q: status %d, stderr %q, harness ran %v", v, status, stderr, ran)
		}
	}
}
