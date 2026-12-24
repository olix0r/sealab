// Package agent holds the tests of the files of the image of all harnesses. It has no code.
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

// The system prompt of sealab-claude without an inbox, which sealab-agy repeats
// word for word.
const systemPrompt = "You work in a task, a container with no network by default, of a sealab realm. " +
	"Before you do anything else, run `sealab skill`, and follow the guide that it prints: it says how to work here. " +
	"No person reads your questions: decide, act, and end with your answer."

// wantArgs is the command line of agy for a task, with the flags of the model
// and of the effort when they are not empty.
func wantArgs(model, effort, task string) []string {
	args := []string{"--agent", "sealab", "--disable-slash-commands", "--output-format", "stream-json", "--dangerously-skip-permissions"}
	if model != "" {
		args = append(args, "--model", model)
	}
	if effort != "" {
		args = append(args, "--effort", effort)
	}
	return append(args, `--print= `+task)
}

// standIn writes an agy that runs script, and returns the directory of the
// record and the directory that holds the stand-in.
func standIn(t *testing.T, script string) (rec, bin string) {
	t.Helper()
	rec, bin = t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "agy"), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	return rec, bin
}

// recorder is an agy that records what it sees.
const recorder = `for a; do printf '%s\n' "$a"; done > "$REC/args"
env > "$REC/env"
printf '%s\n' "$HOME" > "$REC/home"
stat -c %a "$HOME" > "$REC/homemode"
t="$HOME/.gemini/antigravity-cli/antigravity-oauth-token-unified"
cp "$t" "$REC/token"
stat -c %a "$t" > "$REC/tokenmode"
stat -c '%a %s' "$t-session" > "$REC/session"
ls "$HOME/.gemini/antigravity-cli" > "$REC/ls"
cp "$HOME/.gemini/config/agents/sealab.md" "$REC/agent"
if read -r line; then echo open > "$REC/stdin"; else echo end > "$REC/stdin"; fi
`

type result struct {
	status         int
	stdout, stderr string
}

// run runs a program of this directory with args under a made-up
// environment, with a standard input that holds a line.
func run(t *testing.T, bin, rec string, env []string, program string, args ...string) result {
	t.Helper()
	script, err := filepath.Abs(program)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", append([]string{script}, args...)...)
	cmd.Env = append([]string{"PATH=" + bin + ":/usr/bin:/bin", "REC=" + rec}, env...)
	cmd.Stdin = strings.NewReader("a line\n")
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	r := result{stdout: out.String(), stderr: errb.String()}
	err = cmd.Run()
	r.stdout, r.stderr = out.String(), errb.String()
	var xe *exec.ExitError
	if errors.As(err, &xe) {
		r.status = xe.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return r
}

func readFile(t *testing.T, dir, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func lines(s string) []string { return strings.Split(strings.TrimSuffix(s, "\n"), "\n") }

func TestTheProgramStartsAgyWithTheFlagsOfAHeadlessRun(t *testing.T) {
	for _, c := range []struct {
		name          string
		env           []string
		model, effort string
		task          string
	}{
		{"no model", nil, "", "", "a task"},
		{"empty model and effort", []string{"AGY_MODEL=", "AGY_EFFORT="}, "", "", "a task"},
		{"model and effort", []string{"AGY_MODEL=m-1", "AGY_EFFORT=high"}, "m-1", "high", "a task"},
		{"a task of a slash", nil, "", "", "/quit"},
		{"a task of dashes", nil, "", "", "--model=foo"},
		{"a task of one dash", nil, "", "", "-"},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec, bin := standIn(t, recorder)
			r := run(t, bin, rec, c.env, "sealab-agy", c.task)
			if r.status != 0 || r.stderr != "" || r.stdout != "" {
				t.Fatalf("status %d, stderr %q, stdout %q", r.status, r.stderr, r.stdout)
			}
			if got, want := lines(readFile(t, rec, "args")), wantArgs(c.model, c.effort, c.task); !slices.Equal(got, want) {
				t.Errorf("arguments:\n%q\nwant\n%q", got, want)
			}
			if got := readFile(t, rec, "stdin"); got != "end\n" {
				t.Errorf("standard input: %q, want its end", got)
			}
		})
	}
}

func TestTheProgramTakesExactlyOneNonemptyArgument(t *testing.T) {
	for _, c := range []struct {
		args   []string
		prefix string
	}{{nil, "usage: sealab-agy TASK"}, {[]string{"a", "b"}, "usage: sealab-agy TASK"}, {[]string{""}, "sealab-agy: "}} {
		args := c.args
		rec, bin := standIn(t, recorder)
		r := run(t, bin, rec, nil, "sealab-agy", args...)
		if _, err := os.Stat(filepath.Join(rec, "args")); r.status != 2 || strings.Count(r.stderr, "\n") != 1 || !strings.HasPrefix(r.stderr, c.prefix) || err == nil {
			t.Errorf("%q: status %d, stderr %q, agy ran %v", args, r.status, r.stderr, err == nil)
		}
	}
}

func TestTheProgramRefusesARetryCountThatIsNoWholeNumber(t *testing.T) {
	for _, v := range []string{"", "-1", "x", "1.5", " 2", "2 ", "0x2", "1e3", "00", "04", "100", "999999999999999999999", "+4"} {
		rec, bin := standIn(t, recorder)
		r := run(t, bin, rec, []string{"AGY_CLI_MODEL_API_MAX_RETRIES=" + v}, "sealab-agy", "task")
		_, err := os.Stat(filepath.Join(rec, "args"))
		if r.status != 2 || err == nil || strings.Count(r.stderr, "\n") != 1 || !strings.HasPrefix(r.stderr, "sealab-agy: AGY_CLI_MODEL_API_MAX_RETRIES") {
			t.Errorf("%q: status %d, stderr %q, agy ran %v", v, r.status, r.stderr, err == nil)
		}
	}
	for _, v := range []string{"0", "4", "12", "99"} {
		rec, bin := standIn(t, recorder)
		r := run(t, bin, rec, []string{"AGY_CLI_MODEL_API_MAX_RETRIES=" + v}, "sealab-agy", "task")
		if got := readFile(t, rec, "env"); r.status != 0 || !slices.Contains(lines(got), "AGY_CLI_MODEL_API_MAX_RETRIES="+v) {
			t.Errorf("%q: status %d, stderr %q", v, r.status, r.stderr)
		}
	}
}

// A new home is a directory below /var/tmp of mode 0700 that holds the login
// and the agent, and that the program removes at the end.
func TestTheHomeIsNewPrivateAndRemoved(t *testing.T) {
	rec, bin := standIn(t, recorder)
	r := run(t, bin, rec, []string{"HOME=/nonexistent", "AGY_HOME="}, "sealab-agy", "task")
	if r.status != 0 {
		t.Fatalf("status %d, stderr %q", r.status, r.stderr)
	}
	home := strings.TrimSpace(readFile(t, rec, "home"))
	if !strings.HasPrefix(home, "/var/tmp/") {
		t.Errorf("home %q is not below /var/tmp", home)
	}
	if got := strings.TrimSpace(readFile(t, rec, "homemode")); got != "700" {
		t.Errorf("home mode %s, want 700", got)
	}
	if _, err := os.Stat(home); err == nil {
		t.Errorf("home %s stays", home)
	}
	token := readFile(t, rec, "token")
	if mode := strings.TrimSpace(readFile(t, rec, "tokenmode")); mode != "600" {
		t.Errorf("login mode %s, want 600", mode)
	}
	jq := exec.Command("jq", "-e", `.token.access_token == "sealab-placeholder-not-a-key" and .token.token_type == "Bearer" and .auth_method == "consumer" and .unified == true and (.token.expiry | fromdateiso8601) > now + 86400*365`)
	jq.Stdin = strings.NewReader(token)
	if out, err := jq.CombinedOutput(); err != nil {
		t.Errorf("login %q: %v %s", token, err, out)
	}
	if got := strings.TrimSpace(readFile(t, rec, "session")); got != "600 0" {
		t.Errorf("session file (mode, size) %q, want an empty file of mode 600", got)
	}
	if got := readFile(t, rec, "ls"); got != "antigravity-oauth-token-unified\nantigravity-oauth-token-unified-session\n" {
		t.Errorf("the directory of agy holds %q", got)
	}
}

// With AGY_HOME the home stays, and is made when it is not there.
func TestAHomeOfTheCallerStays(t *testing.T) {
	home := filepath.Join(t.TempDir(), "a", "home")
	rec, bin := standIn(t, recorder)
	r := run(t, bin, rec, []string{"AGY_HOME=" + home}, "sealab-agy", "task")
	if r.status != 0 {
		t.Fatalf("status %d, stderr %q", r.status, r.stderr)
	}
	if got := strings.TrimSpace(readFile(t, rec, "home")); got != home {
		t.Errorf("HOME %q, want %q", got, home)
	}
	if _, err := os.Stat(filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token-unified")); err != nil {
		t.Error(err)
	}
	// A second run in the same home runs again.
	rec2, _ := standIn(t, recorder)
	if r := run(t, bin, rec2, []string{"AGY_HOME=" + home}, "sealab-agy", "task"); r.status != 0 {
		t.Errorf("second run: status %d, stderr %q", r.status, r.stderr)
	}
}

// The agent is the five tools and the prompt of sealab-claude without an inbox,
// word for word.
func TestTheAgentHoldsTheFiveToolsAndThePromptOfClaude(t *testing.T) {
	rec, bin := standIn(t, recorder)
	if r := run(t, bin, rec, nil, "sealab-agy", "task"); r.status != 0 {
		t.Fatalf("status %d, stderr %q", r.status, r.stderr)
	}
	agent := readFile(t, rec, "agent")
	for _, want := range []string{
		"\nname: sealab\n", "\nmainAgent: true\n", "\nsubagent: false\n",
		"\ntools: [read_file, edit_file, write_file, run_command, manage_task]\n",
	} {
		if !strings.Contains(agent, want) {
			t.Errorf("the agent lacks %q:\n%s", want, agent)
		}
	}
	if !strings.HasPrefix(agent, "---\n") {
		t.Errorf("the agent has no front matter:\n%s", agent)
	}
	_, body, ok := strings.Cut(strings.TrimPrefix(agent, "---\n"), "\n---\n")
	if !ok || strings.TrimSpace(body) != systemPrompt {
		t.Errorf("the agent's prompt %q, want %q", body, systemPrompt)
	}
	claude, err := os.ReadFile("sealab-claude")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^prompt='([^']*)'$`).FindSubmatch(claude)
	if m == nil || string(m[1]) != systemPrompt {
		t.Errorf("sealab-claude holds another prompt: %q", m)
	}
}

func event(s string) string { return s + "\n" }

// emitter is an agy that prints events and ends with status.
func emitter(events string, status int) string {
	return "cat <<'EOF'\n" + events + "EOF\nexit " + string(rune('0'+status)) + "\n"
}

func TestTheStreamsAreOneLineForEachStepAndTheFinalMessage(t *testing.T) {
	long := strings.Repeat("x", 300)
	events := `{"event":"step_update","step_update":{"step_index":1,"state":"ACTIVE","step_type":"agent_response","text_delta":"Hello"}}
{"event":"step_update","step_update":{"step_index":2,"state":"ACTIVE","step_type":"tool","tool_name":"run_command","tool_info":{"parameters":{"CommandLine":"ls\n  -l"}}}}
{"event":"step_update","step_update":{"step_index":1,"state":"ACTIVE","step_type":"agent_response","text_delta":", world"}}
{"event":"step_update","step_update":{"step_index":2,"state":"DONE","step_type":"tool","tool_name":"run_command","tool_info":{"parameters":{"CommandLine":"ls\n  -l"}}}}
{"event":"step_update","step_update":{"step_index":1,"state":"DONE","step_type":"agent_response","text_delta":"!\n\nok"}}
{"event":"step_update","step_update":{"step_index":3,"state":"ACTIVE","step_type":"tool","tool_name":"manage_task","tool_info":{"parameters":{"N":3}}}}
{"event":"step_update","step_update":{"step_index":4,"state":"DONE","step_type":"agent_response","text_delta":"` + long + `"}}
a line that is no JSON
{"event":"other"}
{"event":"result","result":{"status":"SUCCESS","response":"the final\nmessage"}}
`
	rec, bin := standIn(t, emitter(events, 0))
	r := run(t, bin, rec, nil, "sealab-agy", "task")
	wantErr := "run_command: ls -l\nHello, world! ok\nmanage_task: {\"N\":3}\n" + long[:200] + "\na line that is no JSON\n"
	if r.status != 0 || r.stderr != wantErr || r.stdout != "the final\nmessage\n" {
		t.Errorf("status %d\nstderr %q\nwant   %q\nstdout %q", r.status, r.stderr, wantErr, r.stdout)
	}
}

// A final message that ends with a newline gets no second one: standard output
// ends with exactly one newline.
func TestTheFinalMessageEndsWithOneNewline(t *testing.T) {
	for _, response := range []string{`done\n`, `done\n\n`, `done`} {
		events := `{"event":"result","result":{"status":"SUCCESS","response":"` + response + `"}}
`
		rec, bin := standIn(t, emitter(events, 0))
		r := run(t, bin, rec, nil, "sealab-agy", "task")
		if r.status != 0 || r.stdout != "done\n" {
			t.Errorf("response %q: status %d, stdout %q, want %q", response, r.status, r.stdout, "done\n")
		}
	}
}

func TestAnErrorResultGoesToStandardOutputWithTheStatusOfAgy(t *testing.T) {
	events := `{"event":"result","result":{"status":"ERROR","error":"the model call failed","response":""}}
`
	rec, bin := standIn(t, emitter(events, 3))
	r := run(t, bin, rec, nil, "sealab-agy", "task")
	if r.status != 3 || r.stdout != "the model call failed\n" || r.stderr != "" {
		t.Errorf("status %d, stdout %q, stderr %q", r.status, r.stdout, r.stderr)
	}
}

// A signal for the program reaches agy, and the program ends after agy, with
// its status, and removes the home.
func TestASignalReachesAgy(t *testing.T) {
	rec, bin := standIn(t, `trap 'echo term > "$REC/term"; exit 1' TERM
printf '%s\n' "$HOME" > "$REC/home"
echo up > "$REC/up"
while :; do sleep 0.05; done
`)
	script, err := filepath.Abs("sealab-agy")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", script, "task")
	cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "REC=" + rec}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100; i++ {
		if _, err := os.Stat(filepath.Join(rec, "up")); err == nil {
			break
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
		if !errors.As(err, &xe) || xe.ExitCode() != 1 {
			t.Errorf("end: %v, want status 1", err)
		}
	case <-time.After(10 * time.Second):
		cmd.Process.Kill()
		t.Fatal("the program does not end")
	}
	if got := readFile(t, rec, "term"); got != "term\n" {
		t.Errorf("agy saw %q", got)
	}
	if _, err := os.Stat(strings.TrimSpace(readFile(t, rec, "home"))); err == nil {
		t.Error("the home stays")
	}
}
