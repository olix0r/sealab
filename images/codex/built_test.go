package codex

import (
	"encoding/json"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// image is the image that images/codex/Containerfile builds.
const image = "localhost/sealab-codex:dev"

// TestTheBuiltImageRunsCodexWithItsHostProgram runs the image's own programs.
// The default model runs each tool call through codex-code-mode-host, which
// the release ships beside codex, so codex must be the file of that layout.
// It skips when podman or the image is missing, as the tests of the other
// images do: docs/reference/install.md, "Install", builds the image.
func TestTheBuiltImageRunsCodexWithItsHostProgram(t *testing.T) {
	podman, err := exec.LookPath("podman")
	if err != nil {
		t.Skip("podman is missing")
	}
	if err := exec.Command(podman, "image", "exists", image).Run(); err != nil {
		t.Skipf("the image %s is missing", image)
	}
	run := func(argv ...string) string {
		t.Helper()
		out, err := exec.Command(podman, append([]string{"run", "--rm", "--network=none", "--entrypoint", argv[0], image}, argv[1:]...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("%v in the image: %v\n%s", argv, err, out)
		}
		return string(out)
	}
	// An image of another build can hold codex and no proxy, or another entry
	// point.
	out, err := exec.Command(podman, "image", "inspect", "--format", "{{json .Config.Entrypoint}}", image).Output()
	if err != nil {
		t.Fatalf("podman image inspect: %v", err)
	}
	var entry []string
	if err := json.Unmarshal(out, &entry); err != nil || !slices.Equal(entry, []string{"/usr/local/bin/sealab-proxy", "--require", "openai", "--", "/usr/local/bin/sealab-codex"}) {
		t.Errorf("the entry point of the image: %s", out)
	}
	for _, program := range []string{"sealab-proxy", "sealab-codex"} {
		run("test", "-x", "/usr/local/bin/"+program)
	}
	if got := run("codex", "--version"); !strings.HasPrefix(got, "codex-cli ") {
		t.Errorf("codex --version: %q", got)
	}
	dir := strings.TrimSpace(run("sh", "-c", `dirname "$(readlink -f "$(command -v codex)")"`))
	if got := run("sh", "-c", `test -x "$1/codex-code-mode-host" && echo beside`, "sh", dir); strings.TrimSpace(got) != "beside" {
		t.Errorf("codex-code-mode-host is not beside codex in %s: %q", dir, got)
	}
	if got := run("sh", "-c", `command -v claude || echo none`); strings.TrimSpace(got) != "none" {
		t.Errorf("the image holds claude: %q", got)
	}
}
