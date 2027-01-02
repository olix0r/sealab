package front

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/proxy"
)

// picked is a port that the system picked.
var picked = regexp.MustCompile(`127\.0\.0\.1:[0-9]+`)

// added are the variables that the harness got and the front did not, with
// each port of the system's written as PORT.
func (f *fixture) added(t *testing.T, given []string) map[string]string {
	t.Helper()
	got := map[string]string{}
	for _, e := range f.env(t) {
		k, v, _ := strings.Cut(e, "=")
		// The shell of the stand-in sets these three, and the front of agy HOME.
		if k != "PWD" && k != "SHLVL" && k != "_" && k != "HOME" && !slices.Contains(given, e) {
			got[k] = picked.ReplaceAllStringFunc(v, func(a string) string {
				// A fixed address stays as it is, and fails the test.
				if a == "127.0.0.1:11812" || a == proxy.OTLPAddress {
					return a
				}
				return "127.0.0.1:PORT"
			})
		}
	}
	return got
}

// wantSettings are the settings of each harness, by name and value, in an
// environment that has none. The addresses are the front's own; the socket has
// the front's process id, and the harness of Codex gets the address of its kind
// as a setting of its arguments.
func wantSettings(f *fixture, name string, pid int) map[string]string {
	const otlp = "http://127.0.0.1:PORT"
	switch name {
	case "claude":
		return map[string]string{
			"ANTHROPIC_BASE_URL":                       "http://localhost",
			"ANTHROPIC_UNIX_SOCKET":                    f.dir + "/anthropic-" + strconv.Itoa(pid) + ".sock",
			"OTEL_EXPORTER_OTLP_ENDPOINT":              otlp,
			"ANTHROPIC_API_KEY":                        "sealab-placeholder-not-a-key",
			"CLAUDE_CODE_MAX_RETRIES":                  "4",
			"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1",
			"DISABLE_TELEMETRY":                        "1",
			"DISABLE_ERROR_REPORTING":                  "1",
			"DISABLE_AUTOUPDATER":                      "1",
			"DISABLE_UPDATES":                          "1",
			"DISABLE_GROWTHBOOK":                       "1",
			"CLAUDE_CODE_DISABLE_FEATURE_FLAGS":        "1",
			"DISABLE_INSTALLATION_CHECKS":              "1",
			"CLAUDE_CODE_SKIP_FAST_MODE_ORG_CHECK":     "1",
			"DISABLE_COST_WARNINGS":                    "1",
		}
	case "codex":
		return map[string]string{"SEALAB_KEY": "sealab-placeholder-not-a-key", "CODEX_MAX_RETRIES": "4", "OTEL_EXPORTER_OTLP_ENDPOINT": otlp}
	}
	return map[string]string{
		"CLOUD_CODE_URL":                "http://127.0.0.1:PORT",
		"OTEL_EXPORTER_OTLP_ENDPOINT":   otlp,
		"AGY_CLI_DISABLE_AUTO_UPDATE":   "true",
		"AGY_CLI_MODEL_API_MAX_RETRIES": "4",
		// The switch ANTIGRAVITY_OTEL_ENABLED is not set: a realm or a task
		// turns it on.
		"ANTIGRAVITY_OTEL_EXPORTER_OTLP_ENDPOINT": otlp,
	}
}

// With no service of its kind, a front has no address of its own: it names the
// kind's fixed address, so that agy does not call Google, and gives Codex no
// setting.
func TestAFrontThatServesNoAddressNamesTheFixedOne(t *testing.T) {
	for name, want := range map[string]string{
		"claude": "ANTHROPIC_UNIX_SOCKET=DIR/anthropic.sock",
		"agy":    "CLOUD_CODE_URL=http://127.0.0.1:11812",
		"codex":  "",
	} {
		f := standIn(t, recorder)
		f.socket = filepath.Join(f.dir, "no.sock")
		if r := f.run(t, name, nil, "--version"); r.status != 0 || r.stderr != "" {
			t.Fatalf("%s: status %d, stderr %q", name, r.status, r.stderr)
		}
		if got := f.args(t); !slices.Equal(got, []string{"--version"}) {
			t.Errorf("%s: arguments %q", name, got)
		}
		if want = strings.Replace(want, "DIR", f.dir, 1); want != "" && !slices.Contains(f.env(t), want) {
			t.Errorf("%s: the program lacks %q: %q", name, want, f.env(t))
		}
	}
}

// The front sets the settings of its harness, with a task and with any other
// arguments.
func TestTheFrontSetsTheSettingsOfItsHarness(t *testing.T) {
	for _, name := range frontNames {
		for _, args := range [][]string{{"task"}, {"--version"}} {
			f := standIn(t, recorder)
			env := []string{"CODEX_HOME=" + t.TempDir()}
			cmd := f.command(t, name, env, args...)
			if r := finish(t, cmd); r.status != 0 || r.stderr != "" {
				t.Fatalf("%s %q: status %d, stderr %q", name, args, r.status, r.stderr)
			}
			got := f.added(t, cmd.Env)
			delete(got, "CLAUDE_ENV_FILE")
			if want := wantSettings(f, name, cmd.Process.Pid); !maps.Equal(got, want) {
				t.Errorf("%s %q: the front added %q, want %q", name, args, got, want)
			}
		}
	}
}

// A variable of the task, the realm or the image wins, also an empty one.
func TestAVariableThatIsThereWinsOverTheSettingOfTheFront(t *testing.T) {
	for _, name := range frontNames {
		f := standIn(t, recorder)
		var env []string
		for k := range wantSettings(f, name, 0) {
			env = append(env, k+"=7")
		}
		slices.Sort(env)
		cmd := f.command(t, name, env, "--version")
		if r := finish(t, cmd); r.status != 0 {
			t.Fatalf("%s: status %d, stderr %q", name, r.status, r.stderr)
		}
		got := f.added(t, cmd.Env)
		delete(got, "CLAUDE_ENV_FILE")
		if len(got) != 0 {
			t.Errorf("%s: the front added %q to an environment that holds each setting", name, got)
		}
		for _, e := range env {
			if !slices.Contains(f.env(t), e) {
				t.Errorf("%s: the harness lacks %q", name, e)
			}
		}
	}
}

// The socket and the address of Claude Code are one address: the harness with
// another address speaks to no socket of the proxy. An address that is that of
// the front keeps the socket.
func TestAnotherAddressOfClaudeCodeGetsNoSocketOfTheProxy(t *testing.T) {
	for address, socket := range map[string]bool{"http://elsewhere": false, "": false, "http://localhost": true} {
		f := standIn(t, recorder)
		f.run(t, "claude", []string{"ANTHROPIC_BASE_URL=" + address}, "--version")
		got := slices.ContainsFunc(f.env(t), func(e string) bool { return strings.HasPrefix(e, "ANTHROPIC_UNIX_SOCKET=") })
		if got != socket {
			t.Errorf("with the address %q the harness has a socket: %v, want %v", address, got, socket)
		}
	}
}

// Claude Code refuses root with --dangerously-skip-permissions, but in a
// sandbox.
func TestTheClaudeFrontSaysThatARootTaskIsASandbox(t *testing.T) {
	for uid, want := range map[string]bool{"0": true, "1000": false} {
		f := standIn(t, recorder)
		f.run(t, "claude", []string{"FRONT_UID=" + uid}, "task")
		if got := slices.Contains(f.env(t), "IS_SANDBOX=1"); got != want {
			t.Errorf("uid %s: IS_SANDBOX=1 is there: %v, want %v", uid, got, want)
		}
	}
}

// A login shell sets PATH anew. The file that CLAUDE_ENV_FILE names puts the
// PATH of the front before that of the shell.
func TestTheClaudeFrontKeepsItsPathInALoginShell(t *testing.T) {
	odd := filepath.Join(t.TempDir(), `a "b' $c`)
	if err := os.MkdirAll(odd, 0o755); err != nil {
		t.Fatal(err)
	}
	path := odd + ":/usr/bin:/bin"
	const script = `env > "$REC/env"
: > "$REC/args"
PATH=/reset
. "$CLAUDE_ENV_FILE"
printf '%s' "$PATH" > "$REC/path"
`
	for _, args := range [][]string{{"task"}, {"--version"}} {
		f := standIn(t, script)
		if r := f.run(t, "claude", []string{"PATH=" + path}, args...); r.status != 0 || r.stderr != "" {
			t.Fatalf("%q: status %d, stderr %q", args, r.status, r.stderr)
		}
		if got, want := f.read(t, "path"), path+":/reset"; got != want {
			t.Errorf("%q: the shell's PATH is %q, want %q", args, got, want)
		}
	}
}

// A front that names no file of its own also writes none.
func TestTheClaudeFrontWritesNoFileForAnEnvFileOfTheCaller(t *testing.T) {
	for named, want := range map[string]int{"CLAUDE_ENV_FILE=/mine": 0, "": 1} {
		f := standIn(t, recorder)
		var env []string
		if named != "" {
			env = []string{named}
		}
		f.run(t, "claude", env, "--version")
		files, err := filepath.Glob(filepath.Join(f.dir, "path-*.sh"))
		if err != nil {
			t.Fatal(err)
		}
		if len(files) != want {
			t.Errorf("%q: the front wrote %q, want %d files", named, files, want)
		}
	}
}

func TestAnEnvFileOfTheCallerStaysAndTheOtherHarnessesGetNone(t *testing.T) {
	f := standIn(t, recorder)
	f.run(t, "claude", []string{"CLAUDE_ENV_FILE=/mine"}, "task")
	if !slices.Contains(f.env(t), "CLAUDE_ENV_FILE=/mine") {
		t.Errorf("the harness lacks the caller's file: %q", f.env(t))
	}
	for _, name := range []string{"codex", "agy"} {
		f := standIn(t, recorder)
		f.run(t, name, nil, "task")
		for _, e := range f.env(t) {
			if strings.HasPrefix(e, "CLAUDE_ENV_FILE=") || strings.HasPrefix(e, "BASH_ENV=") {
				t.Errorf("%s got %q", name, e)
			}
		}
	}
}
