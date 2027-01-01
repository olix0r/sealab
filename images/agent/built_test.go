package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/connectclient/connecttest"
	"tangled.org/olix0r.net/sealab/internal/proxy"
)

// standInRealm serves a realm socket in a new directory, for a realm that holds
// the service of each harness. It answers each model call with an error, and
// records the paths and the bodies of the calls.
func standInRealm(t *testing.T) (dir string, calls func() map[string]string) {
	t.Helper()
	var services []map[string]any
	described := map[string]map[string]any{}
	for _, k := range proxy.Kinds {
		described[k.DefaultService] = map[string]any{"service": k.DefaultService, "protocol": k.Protocol, "description": "x", "endpoints": []any{}}
		services = append(services, described[k.DefaultService])
	}
	var mu sync.Mutex
	got := map[string]string{}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/":
			json.NewEncoder(w).Encode(map[string]any{"about": "a realm", "realm": map[string]any{"name": "r", "task": "t1"}, "services": services})
		case r.Method == http.MethodGet && described[r.URL.Path] != nil:
			json.NewEncoder(w).Encode(described[r.URL.Path])
		case r.Method == http.MethodGet:
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"code":"not_found","message":"not found"}`)
		default:
			mu.Lock()
			got[r.URL.Path] += string(body)
			mu.Unlock()
			// agy asks for facts of its account before its first model call.
			if strings.HasPrefix(r.URL.Path, "/s/agy/") && !strings.HasSuffix(r.URL.Path, "/StreamGenerateContent") {
				if strings.HasSuffix(r.URL.Path, "/LoadCodeAssist") {
					io.WriteString(w, `{"currentTier":{"id":"free-tier"},"cloudaicompanionProject":"p"}`)
				} else if strings.HasSuffix(r.URL.Path, "/FetchAvailableModels") {
					io.WriteString(w, `{"defaultAgentModelId":"m","agentModelSorts":[{"displayName":"Recommended","groups":[{"modelIds":["m"]}]}],"models":{"m":{"displayName":"M","model":"MODEL_PLACEHOLDER_M7","maxTokens":100000,"maxOutputTokens":1000}}}`)
				} else {
					io.WriteString(w, `{}`)
				}
				return
			}
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"type":"error","error":{"type":"invalid_request_error","code":400,"status":"INVALID_ARGUMENT","message":"a stand-in"}}`)
		}
	})
	// The image's user is another than the test's, so the directory and the
	// socket are open. A socket keeps its server under its new name.
	l := connecttest.New(t)
	l.Realm(handler)
	dir = filepath.Dir(l.Socket)
	sock := filepath.Join(dir, "sealab.sock")
	if err := os.Rename(l.Socket, sock); err != nil {
		t.Fatal(err)
	}
	for path, mode := range map[string]os.FileMode{dir: 0o755, sock: 0o666} {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
	return dir, func() map[string]string {
		mu.Lock()
		defer mu.Unlock()
		out := map[string]string{}
		for k, v := range got {
			out[k] = v
		}
		return out
	}
}

// TestTheBuiltImageRunsACommandAndEachAgent runs the programs of the image that
// SEALAB_TEST_AGENT_IMAGE names, built from this tree by
// images/agent/Containerfile, each with the arguments that a task gives after
// "--", under the image's entry point, on a read-only root and with no network.
// It skips without the variable, so that it judges no image of an earlier
// build, and without podman.
func TestTheBuiltImageRunsACommandAndEachAgent(t *testing.T) {
	image := os.Getenv("SEALAB_TEST_AGENT_IMAGE")
	if image == "" {
		t.Skip("SEALAB_TEST_AGENT_IMAGE names no image of this build")
	}
	podman, err := exec.LookPath("podman")
	if err != nil {
		t.Skip("podman is missing")
	}
	if err := exec.Command(podman, "image", "exists", image).Run(); err != nil {
		t.Fatalf("the image %s is missing", image)
	}
	out, err := exec.Command(podman, "image", "inspect", "--format", "{{json .Config.Entrypoint}}", image).Output()
	if err != nil {
		t.Fatalf("podman image inspect: %v", err)
	}
	var entry []string
	if err := json.Unmarshal(out, &entry); err != nil || !slices.Equal(entry, []string{"/usr/local/bin/sealab-proxy", "--"}) {
		t.Errorf("the entry point of the image: %s", out)
	}
	// run runs a task of the image with options of podman and the arguments
	// after the image, and returns its standard output and what it wrote.
	run := func(options []string, args ...string) (stdout, both string, err error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		argv := append([]string{"run", "--rm", "--network=none", "--read-only", "--tmpfs", "/tmp", "--tmpfs", "/var/tmp"}, options...)
		cmd := exec.CommandContext(ctx, podman, append(append(argv, image), args...)...)
		var o, e strings.Builder
		cmd.Stdout, cmd.Stderr = &o, &e
		err = cmd.Run()
		return o.String(), o.String() + e.String(), err
	}
	must := func(args ...string) string {
		t.Helper()
		stdout, both, err := run(nil, args...)
		if err != nil {
			t.Fatalf("%q in the image: %v\n%s", args, err, both)
		}
		return stdout
	}

	// A plain command.
	if got := must("sh", "-c", "echo plain"); got != "plain\n" {
		t.Errorf("a plain command printed %q", got)
	}
	// Each name is the binary sealab, and each vendor's program is off the path.
	for _, name := range []string{"claude", "codex", "agy", "sealab-claude-inbox"} {
		if got := must("sh", "-c", `readlink -f "$(command -v "$1")"`, "sh", name); got != "/usr/local/bin/sealab\n" {
			t.Errorf("%s on the path is %q", name, got)
		}
	}
	// With arguments that are no task, a name is the vendor's program.
	if got := must("claude", "--version"); !strings.Contains(got, "(Claude Code)") {
		t.Errorf("claude --version: %q", got)
	}
	if got := must("codex", "--version"); !strings.HasPrefix(got, "codex-cli ") {
		t.Errorf("codex --version: %q", got)
	}
	if got := must("agy", "--version"); strings.TrimSpace(got) == "" {
		t.Error("agy --version printed nothing")
	}
	// The default model of Codex runs each tool call through
	// codex-code-mode-host, which codex finds beside itself.
	must("sh", "-c", `test -x "$(dirname "$(readlink -f /usr/local/libexec/sealab/codex)")/codex-code-mode-host"`)

	// Claude Code lists the skill of the image when HOME and CLAUDE_CONFIG_DIR
	// name other directories.
	{
		dir, calls := standInRealm(t)
		_, both, err := run([]string{"--security-opt", "label=disable", "-v", dir + ":/run/sealab",
			"-e", "CLAUDE_CODE_MAX_RETRIES=0", "-e", "HOME=/tmp/home", "-e", "CLAUDE_CONFIG_DIR=/tmp/config"}, "claude", "Say a word.")
		if !strings.Contains(calls()["/s/messages/Messages"], "learn what the realm holds") {
			t.Errorf("claude lists no skill sealab; the task ended with %v:\n%s", err, both)
		}
	}
	// Each agent starts with the task, and its harness calls its model.
	const task = "Say the word sealabtask."
	for name, served := range map[string]string{"claude": "messages", "codex": "responses", "agy": "agy"} {
		dir, calls := standInRealm(t)
		_, both, err := run([]string{"--security-opt", "label=disable", "-v", dir + ":/run/sealab",
			"-e", "CLAUDE_CODE_MAX_RETRIES=0", "-e", "CODEX_MAX_RETRIES=0", "-e", "AGY_CLI_MODEL_API_MAX_RETRIES=0"}, name, task)
		found := false
		for path, body := range calls() {
			found = found || strings.HasPrefix(path, "/s/"+served+"/") && strings.Contains(body, "sealabtask")
		}
		if !found {
			t.Errorf("%s: no call of the name %s holds the task; the task ended with %v:\n%s", name, served, err, both)
		}
	}
}

// The stand-in takes a model call of the proxy of this tree. The test of the
// built image needs podman, and this one does not.
func TestTheStandInOfTheRealmTakesAModelCall(t *testing.T) {
	curl, err := exec.LookPath("curl")
	if err != nil {
		t.Skip("curl is missing")
	}
	dir, calls := standInRealm(t)
	addresses, err := os.MkdirTemp("", "px")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(addresses) })
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	status, err := proxy.Run(ctx, proxy.Config{
		Socket: filepath.Join(dir, "sealab.sock"),
		Dir:    addresses,
		Path:   curl,
		Args: []string{"curl", "-sS", "--max-time", "30", "--unix-socket", filepath.Join(addresses, "anthropic.sock"),
			"-d", `{"messages":"sealabtask"}`, "-H", "Content-Type: application/json", "http://sealab/v1/messages"},
	})
	if err != nil || status != 0 {
		t.Fatalf("the proxy ran with status %d: %v", status, err)
	}
	if got := calls(); !strings.Contains(got["/s/messages/Messages"], "sealabtask") {
		t.Errorf("the stand-in recorded %q", got)
	}
}
