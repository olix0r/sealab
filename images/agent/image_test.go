package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/proxy"
)

// stage is a stage of a Containerfile: the name, the image or stage that it
// stands on, and its instructions.
type stage struct {
	name, from string
	body       []string
}

// stagesOf reads the stages of a Containerfile in order.
func stagesOf(t *testing.T, path string) []*stage {
	t.Helper()
	var out []*stage
	for _, in := range instructions(t, path) {
		if rest, ok := strings.CutPrefix(in, "FROM "); ok {
			f := strings.Fields(rest)
			s := &stage{from: f[0]}
			if len(f) == 3 && strings.EqualFold(f[1], "AS") {
				s.name = f[2]
			}
			out = append(out, s)
		} else if len(out) > 0 {
			out[len(out)-1].body = append(out[len(out)-1].body, in)
		}
	}
	return out
}

func stageNamed(t *testing.T, stages []*stage, name string) *stage {
	t.Helper()
	for _, s := range stages {
		if s.name == name {
			return s
		}
	}
	t.Fatalf("the Containerfile has no stage %s", name)
	return nil
}

// The tags are the last targets: each stands on the image agent and changes
// its entry point alone. The last stage of the file is the image agent again,
// so that a build with no --target makes it.
func TestTheTagsStandOnTheImageAndChangeTheEntryPointAlone(t *testing.T) {
	stages := stagesOf(t, "Containerfile")
	agent := stageNamed(t, stages, "agent")
	if want := `ENTRYPOINT ["/usr/local/bin/sealab-agent"]`; !contains(agent.body, want) {
		t.Errorf("the stage agent lacks %s", want)
	}
	for _, h := range []string{"claude", "codex", "agy"} {
		s := stageNamed(t, stages, h)
		want := `ENTRYPOINT ["/usr/local/bin/sealab-agent", "` + h + `"]`
		if s.from != "agent" || len(s.body) != 1 || s.body[0] != want {
			t.Errorf("the stage %s is FROM %s with %q, want FROM agent with %s alone", h, s.from, s.body, want)
		}
	}
	if last := stages[len(stages)-1]; last.from != "agent" || len(last.body) != 0 {
		t.Errorf("the last stage is FROM %s with %q, want FROM agent alone", last.from, last.body)
	}
}

func contains(list []string, s string) bool {
	for _, e := range list {
		if e == s {
			return true
		}
	}
	return false
}

// Each harness is in a stage that fetches it and in a COPY of its own, so that
// a new release changes one layer. The programs come after the harnesses.
func TestEachHarnessIsInAStageAndALayerOfItsOwn(t *testing.T) {
	stages := stagesOf(t, "Containerfile")
	agent := stageNamed(t, stages, "agent")
	for _, c := range []string{
		"claude-release", "codex-release", "agy-release",
	} {
		stageNamed(t, stages, c)
		n := 0
		for _, in := range agent.body {
			if in == "COPY --from="+c+" /out/ /" {
				n++
			}
		}
		if n != 1 {
			t.Errorf("the stage agent has %d COPY of %s, want 1", n, c)
		}
	}
	programs := "COPY --chmod=0755 sealab-agent sealab-claude sealab-claude-inbox sealab-codex sealab-agy sealab-agy-login /usr/local/bin/"
	at, last := -1, -1
	for i, in := range agent.body {
		if in == programs {
			at = i
		}
		if strings.HasPrefix(in, "COPY --from=claude-release") || strings.HasPrefix(in, "COPY --from=codex-release") || strings.HasPrefix(in, "COPY --from=agy-release") {
			last = i
		}
	}
	if at < 0 || at < last {
		t.Errorf("the programs are at %d, the last harness at %d; the programs must come after and be one COPY: %s", at, last, programs)
	}
}

// The release of agy is pinned by version, address and sha512, and the sum of
// Codex has no default.
func TestTheImagePinsTheReleaseOfAgyAndGivesCodexNoSum(t *testing.T) {
	data, err := os.ReadFile("Containerfile")
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{
		"ARG AGY_VERSION=1.6.1-5833254750781440",
		"https://storage.googleapis.com/antigravity-public/antigravity-cli/$AGY_VERSION/$platform/$archive",
		"linux-x64",
		"cli_linux_x64.tar.gz",
		"linux-arm",
		"cli_linux_arm64.tar.gz",
		"ARG AGY_SHA512_AMD64=30b9f46b8d3574f6b264ea4599d98ef026e32b46e0bcb1605221d8e2796968adf7ab5e5fafefde73719bca5fc3cc481fdc2716061d0463c76961533e3ebcf2c0",
		"ARG AGY_SHA512_ARM64=285b61051acd1d6ff45caf837e7ec8c967fd19ebaae3f9f497f1e1518d90c7eed0cff59a5d210d59f52488655868e405f4fef4cd3d9c9908cd7288edf75cd474",
		"sha512sum -c -",
		"/usr/local/bin/agy",
		"ARG CODEX_SHA256_AMD64\n",
		"ARG CODEX_SHA256_ARM64\n",
		"codex-package-$target.tar.zst",
		"ARG BASE=localhost/sealab-base-lower:dev",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("images/agent/Containerfile lacks %q", want)
		}
	}
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "ARG CODEX_SHA256") && strings.Contains(line, "=") {
			t.Errorf("%q gives a digest a default", line)
		}
	}
}

// envOf reads the ENV instructions of a Containerfile into the names and the
// values that they set.
func envOf(t *testing.T, path string) map[string]string {
	t.Helper()
	env := map[string]string{}
	for _, in := range instructions(t, path) {
		rest, ok := strings.CutPrefix(in, "ENV ")
		if !ok {
			continue
		}
		for _, w := range strings.Fields(rest) {
			name, value, ok := strings.Cut(w, "=")
			if !ok {
				t.Fatalf("the ENV word %q is no NAME=VALUE", w)
			}
			env[name] = value
		}
	}
	return env
}

// The image sets the three harnesses by name and value, and no other
// variable. The addresses are those of the kinds, which the proxy serves in
// every task; the harness of Codex gets its address from sealab-codex.
func TestTheImageSetsTheHarnessesByNameAndValue(t *testing.T) {
	anthropic, _ := proxy.Lookup("anthropic")
	antigravity, _ := proxy.Lookup("antigravity")
	want := map[string]string{
		// Claude Code.
		"ANTHROPIC_BASE_URL":                       "http://localhost",
		"ANTHROPIC_UNIX_SOCKET":                    proxy.DefaultDir + "/" + anthropic.Address,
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
		// Codex.
		"SEALAB_KEY":        "sealab-placeholder-not-a-key",
		"CODEX_MAX_RETRIES": "4",
		// The Antigravity CLI.
		"CLOUD_CODE_URL":                "http://" + antigravity.Address,
		"AGY_CLI_DISABLE_AUTO_UPDATE":   "true",
		"AGY_CLI_MODEL_API_MAX_RETRIES": "4",
		// The address of the spans of agy: the proxy serves it in a realm
		// with telemetry. The switch ANTIGRAVITY_OTEL_ENABLED is not set.
		"ANTIGRAVITY_OTEL_EXPORTER_OTLP_ENDPOINT": "http://" + proxy.OTLPAddress,
	}
	got := envOf(t, "Containerfile")
	for name, value := range want {
		if v, ok := got[name]; !ok || v != value {
			t.Errorf("ENV %s is %q (set %v), want %q", name, v, ok, value)
		}
	}
	for name := range got {
		if _, ok := want[name]; !ok {
			t.Errorf("ENV %s is not one of the harnesses' settings", name)
		}
	}
	if v, ok := got["ANTIGRAVITY_OTEL_ENABLED"]; ok {
		t.Errorf("ENV ANTIGRAVITY_OTEL_ENABLED is %q: a realm or a task turns it on", v)
	}
	codex, err := os.ReadFile("sealab-codex")
	if err != nil {
		t.Fatal(err)
	}
	openai, _ := proxy.Lookup("openai")
	if !strings.Contains(string(codex), `"http://`+openai.Address+`/v1"`) {
		t.Errorf("sealab-codex does not give the harness the address %s of the kind", openai.Address)
	}
}

// The image claude of Nix takes its programs from a list of its own, in
// agentScripts. It lacks none that Claude Code runs: the launcher, and each
// program of this directory for Claude Code.
func TestTheNixImageHoldsEachProgramOfClaudeCode(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "nix", "packages.nix"))
	if err != nil {
		t.Fatal(err)
	}
	_, list, ok := strings.Cut(string(data), "  agentScripts = ")
	list, _, end := strings.Cut(list, "\n  '';\n")
	if !ok || !end {
		t.Fatal("nix/packages.nix has no agentScripts")
	}
	programs, err := filepath.Glob("sealab-claude*")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range append(programs, "sealab-agent") {
		want := "install -D -m 0755 ${../images/agent/" + p + "} $out/bin/" + p + "\n"
		if !strings.Contains(list+"\n", want) {
			t.Errorf("agentScripts lacks: %s", want)
		}
	}
}

// The base image keeps the entry point of a command.
func TestTheBaseKeepsTheEntryPointOfACommand(t *testing.T) {
	base, err := os.ReadFile(filepath.Join("..", "base", "Containerfile"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(base), `ENTRYPOINT ["/usr/local/bin/sealab-proxy", "--"]`) {
		t.Errorf("images/base/Containerfile has not the entry point of a command")
	}
}
