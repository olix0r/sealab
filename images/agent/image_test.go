package agent

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/front"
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

// The image has one entry point, that of the base image, and no tag: a task
// names the program that it runs. BASE gives the image that it stands on, which
// is that of the base image or that of the image for the work.
func TestTheImageStartsTheProxyAloneAndHasNoTag(t *testing.T) {
	const entry = `ENTRYPOINT ["/usr/local/bin/sealab-proxy", "--"]`
	stages := stagesOf(t, "Containerfile")
	var got []string
	for _, s := range stages {
		if slices.Contains([]string{"claude", "codex", "agy"}, s.name) {
			t.Errorf("the Containerfile has the stage %s", s.name)
		}
		for _, in := range s.body {
			if strings.HasPrefix(in, "ENTRYPOINT ") || strings.HasPrefix(in, "CMD ") {
				got = append(got, in)
			}
		}
	}
	last := stages[len(stages)-1]
	if !slices.Equal(got, []string{entry}) || !slices.Contains(last.body, entry) {
		t.Errorf("the entry points and commands are %q, want %s in the last stage alone", got, entry)
	}
	if last.from != "${BASE}" {
		t.Errorf("the last stage is FROM %s, want ${BASE}", last.from)
	}
}

// Each harness is in a stage that fetches it and in a COPY of its own, so that
// a new release changes one layer. The program of this directory comes after
// the harnesses.
func TestEachHarnessIsInAStageAndALayerOfItsOwn(t *testing.T) {
	stages := stagesOf(t, "Containerfile")
	agent := stages[len(stages)-1]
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
			t.Errorf("the last stage has %d COPY of %s, want 1", n, c)
		}
	}
	programs := "COPY --chmod=0755 sealab-agy-login /usr/local/bin/"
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
		"/usr/local/libexec/sealab/agy",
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

// The front sets the settings of each harness (internal/front), so that they
// are the same in an image of an owner. An ENV line here or in the image of Nix
// would be a second place that states them.
func TestNoImageOfTheAgentsSetsAVariableOfAHarness(t *testing.T) {
	if got := envOf(t, "Containerfile"); len(got) != 0 {
		t.Errorf("images/agent/Containerfile sets %q", got)
	}
	data, err := os.ReadFile(filepath.Join("..", "..", "nix", "packages.nix"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ANTHROPIC_BASE_URL=", "DISABLE_TELEMETRY=", "SEALAB_KEY=", "CODEX_MAX_RETRIES=", "CLOUD_CODE_URL=", "ANTIGRAVITY_OTEL_EXPORTER_OTLP_ENDPOINT="} {
		if strings.Contains(string(data), name) {
			t.Errorf("nix/packages.nix sets %s", name)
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

// The image of the agents of Nix takes its files from a list of its own, in
// nix/packages.nix. It holds what the front of Claude Code needs: the two names
// of the binary, and the program of the vendor at the path where the front
// starts it.
func TestTheNixImageHoldsTheNamesAndTheProgramOfClaudeCode(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "nix", "packages.nix"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"ln -s ${sealab}/bin/sealab $out/bin/claude\n",
		"ln -s ${sealab}/bin/sealab $out/bin/" + front.HookName + "\n",
		"install -D -m 0755 ${claude} usr/local/libexec/sealab/claude\n",
	} {
		if !strings.Contains(string(data), want) {
			t.Errorf("nix/packages.nix lacks: %s", want)
		}
	}
}
