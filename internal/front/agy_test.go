package front

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func agyArgs(model, effort, task string) []string {
	args := []string{"--agent", "sealab", "--disable-slash-commands", "--output-format", "stream-json", "--dangerously-skip-permissions"}
	if model != "" {
		args = append(args, "--model", model)
	}
	if effort != "" {
		args = append(args, "--effort", effort)
	}
	return append(args, `--print= `+task)
}

// agyRecorder also records the home of agy and what the front wrote in it.
const agyRecorder = recorder + `printf '%s\n' "$HOME" > "$REC/home"
stat -c %a "$HOME" > "$REC/homemode"
t="$HOME/.gemini/antigravity-cli/antigravity-oauth-token-unified"
cp "$t" "$REC/token"
stat -c %a "$t" > "$REC/tokenmode"
stat -c '%a %s' "$t-session" > "$REC/session"
ls "$HOME/.gemini/antigravity-cli" > "$REC/ls"
cp "$HOME/.gemini/config/agents/sealab.md" "$REC/agent"
`

func TestTheAgyFrontStartsAgyWithTheFlagsOfAHeadlessRun(t *testing.T) {
	for _, c := range []struct {
		env                 []string
		model, effort, task string
	}{
		{nil, "", "", "a task"},
		{[]string{"AGY_MODEL=", "AGY_EFFORT="}, "", "", "a task"},
		{[]string{"AGY_MODEL=m-1", "AGY_EFFORT=high"}, "m-1", "high", "a task"},
		{nil, "", "", "/quit"},
		{nil, "", "", "--model=foo"},
		{nil, "", "", "-"},
	} {
		f := standIn(t, agyRecorder)
		if r := f.run(t, "agy", c.env, "--", c.task); r.status != 0 || r.stderr != "" || r.stdout != "" {
			t.Fatalf("status %d, stderr %q, stdout %q", r.status, r.stderr, r.stdout)
		}
		if got, want := f.args(t), agyArgs(c.model, c.effort, c.task); !slices.Equal(got, want) {
			t.Errorf("arguments:\n%q\nwant\n%q", got, want)
		}
		if got := f.read(t, "stdin"); got != "end\n" {
			t.Errorf("standard input: %q, want its end", got)
		}
	}
}

func TestTheAgyFrontRefusesARetryCountThatIsNoWholeNumber(t *testing.T) {
	refused(t, "agy", "AGY_CLI_MODEL_API_MAX_RETRIES", noNumbers)
	accepted(t, "agy", "AGY_CLI_MODEL_API_MAX_RETRIES", []string{"0", "4", "12", "99"})
	r := standIn(t, recorder).run(t, "agy", []string{"AGY_CLI_MODEL_API_MAX_RETRIES=x"}, "task")
	if want := "agy: AGY_CLI_MODEL_API_MAX_RETRIES must be a whole number from 0 to 99 with no leading zero\n"; r.stderr != want {
		t.Errorf("stderr %q, want %q", r.stderr, want)
	}
}

func TestTheHomeOfTheAgyFrontIsNewPrivateAndRemoved(t *testing.T) {
	f := standIn(t, agyRecorder)
	if r := f.run(t, "agy", []string{"HOME=/nonexistent", "AGY_HOME="}, "task"); r.status != 0 {
		t.Fatalf("status %d, stderr %q", r.status, r.stderr)
	}
	home := strings.TrimSpace(f.read(t, "home"))
	if !strings.HasPrefix(home, "/var/tmp/sealab-agy.") {
		t.Errorf("home %q is not below /var/tmp", home)
	}
	if got := strings.TrimSpace(f.read(t, "homemode")); got != "700" {
		t.Errorf("home mode %s, want 700", got)
	}
	if _, err := os.Stat(home); err == nil {
		t.Errorf("home %s stays", home)
	}
	if mode := strings.TrimSpace(f.read(t, "tokenmode")); mode != "600" {
		t.Errorf("login mode %s, want 600", mode)
	}
	var login struct {
		Token struct {
			AccessToken string    `json:"access_token"`
			TokenType   string    `json:"token_type"`
			Expiry      time.Time `json:"expiry"`
		}
		AuthMethod string `json:"auth_method"`
		Unified    bool
	}
	if err := json.Unmarshal([]byte(f.read(t, "token")), &login); err != nil || login.Token.AccessToken != "sealab-placeholder-not-a-key" ||
		login.Token.TokenType != "Bearer" || login.AuthMethod != "consumer" || !login.Unified || time.Until(login.Token.Expiry) < 365*24*time.Hour {
		t.Errorf("login %q: %v", f.read(t, "token"), err)
	}
	if got := strings.TrimSpace(f.read(t, "session")); got != "600 0" {
		t.Errorf("session file (mode, size) %q", got)
	}
	if got := f.read(t, "ls"); got != "antigravity-oauth-token-unified\nantigravity-oauth-token-unified-session\n" {
		t.Errorf("the directory of agy holds %q", got)
	}
}

func TestAHomeOfTheCallerOfTheAgyFrontStays(t *testing.T) {
	home := filepath.Join(t.TempDir(), "a", "home")
	f := standIn(t, agyRecorder)
	// A second run in the same home runs again.
	for range 2 {
		if r := f.run(t, "agy", []string{"AGY_HOME=" + home}, "task"); r.status != 0 {
			t.Fatalf("status %d, stderr %q", r.status, r.stderr)
		}
	}
	if got := strings.TrimSpace(f.read(t, "home")); got != home {
		t.Errorf("HOME %q, want %q", got, home)
	}
	if _, err := os.Stat(filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token-unified")); err != nil {
		t.Error(err)
	}
}

// A home that cannot be made or written ends the task with the status 1.
func TestAHomeThatTheAgyFrontCannotWriteEndsTheTask(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	blocked := t.TempDir()
	if err := os.WriteFile(filepath.Join(blocked, ".gemini"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, home := range []string{file + "/x", blocked} {
		f := standIn(t, recorder)
		r := f.run(t, "agy", []string{"AGY_HOME=" + home}, "task")
		if r.status != 1 || f.ran() || !strings.HasPrefix(r.stderr, "agy: ") {
			t.Errorf("%s: status %d, stderr %q, agy ran %v", home, r.status, r.stderr, f.ran())
		}
	}
}

func TestTheAgentOfTheAgyFrontHoldsTheFiveToolsAndThePrompt(t *testing.T) {
	f := standIn(t, agyRecorder)
	f.run(t, "agy", nil, "task")
	want := "---\nname: sealab\ndescription: The agent of a task in a sealab realm\nmainAgent: true\nsubagent: false\n" +
		"tools: [read_file, edit_file, write_file, run_command, manage_task]\n---\n" + systemPrompt + "\n"
	if got := f.read(t, "agent"); got != want {
		t.Errorf("the agent %q, want %q", got, want)
	}
}

func TestTheAgyFrontWritesOneLineForEachStepAndTheFinalMessage(t *testing.T) {
	long := strings.Repeat("x", 300)
	events := `{"event":"step_update","step_update":{"step_index":1,"state":"ACTIVE","step_type":"agent_response","text_delta":"Hello"}}
{"event":"step_update","step_update":{"step_index":2,"state":"ACTIVE","step_type":"tool","tool_name":"run_command","tool_info":{"parameters":{"CommandLine":"ls\n  -l"}}}}
{"event":"step_update","step_update":{"step_index":1,"state":"ACTIVE","step_type":"agent_response","text_delta":", world"}}
{"event":"step_update","step_update":{"step_index":2,"state":"DONE","step_type":"tool","tool_name":"run_command","tool_info":{"parameters":{"CommandLine":"ls\n  -l"}}}}
{"event":"step_update","step_update":{"step_index":1,"state":"DONE","step_type":"agent_response","text_delta":"!\n\nok"}}
{"event":"step_update","step_update":{"step_index":3,"state":"ACTIVE","step_type":"tool","tool_name":"manage_task","tool_info":{"parameters":{"N":3}}}}
{"event":"step_update","step_update":{"step_index":4,"state":"DONE","step_type":"agent_response","text_delta":"` + long + `"}}
{"event":"step_update","step_update":{"step_index":5,"state":"DONE","step_type":"agent_response"}}

a line that is no JSON
{"event":"other"}
{"event":"result","result":{"status":"SUCCESS","response":"the final\nmessage"}}
`
	r := standIn(t, printing(events, "0")).run(t, "agy", nil, "task")
	wantErr := "run_command: ls -l\nHello, world! ok\nmanage_task: {\"N\":3}\n" + long[:200] + "\na line that is no JSON\n"
	if r.status != 0 || r.stderr != wantErr || r.stdout != "the final\nmessage\n" {
		t.Errorf("status %d\nstderr %q\nwant   %q\nstdout %q", r.status, r.stderr, wantErr, r.stdout)
	}
}

func TestTheFinalMessageOfTheAgyFrontEndsWithOneNewline(t *testing.T) {
	for _, response := range []string{`done\n`, `done\n\n`, `done`} {
		events := `{"event":"result","result":{"status":"SUCCESS","response":"` + response + `"}}` + "\n"
		r := standIn(t, printing(events, "0")).run(t, "agy", nil, "task")
		if r.status != 0 || r.stdout != "done\n" {
			t.Errorf("response %q: status %d, stdout %q", response, r.status, r.stdout)
		}
	}
}

func TestAnErrorResultOfTheAgyFrontGoesToStandardOutputWithTheStatusOfAgy(t *testing.T) {
	events := `{"event":"result","result":{"status":"ERROR","error":"the model call failed","response":""}}` + "\n"
	r := standIn(t, printing(events, "3")).run(t, "agy", nil, "task")
	if r.status != 3 || r.stdout != "the model call failed\n" || r.stderr != "" {
		t.Errorf("status %d, stdout %q, stderr %q", r.status, r.stdout, r.stderr)
	}
}

func TestASignalForTheAgyFrontLeavesNoHome(t *testing.T) {
	f := standIn(t, trapping)
	if r := f.signalled(t, "agy", signals["TERM"]); r.status != 9 {
		t.Errorf("status %d", r.status)
	}
	if _, err := os.Stat(f.read(t, "home")); err == nil {
		t.Error("the home stays")
	}
}
