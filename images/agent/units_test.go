package agent

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/host"
)

// unitLines reads a unit file into its lines, with the comments and the blank
// lines left out.
func unitLines(t *testing.T, name string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "units", name))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			out = append(out, line)
		}
	}
	return out
}

// The unit runs the renewal once and exits. Its container has the entry point
// of the program, the root user of the container for the secret's directory, a
// read-only root, no capability, and podman's default network, because the
// program speaks to Google itself: the unit sets no CLOUD_CODE_URL.
func TestTheLoginUnitRunsTheRenewalOnceInAClosedContainer(t *testing.T) {
	lines := unitLines(t, "sealab-agy-login.container")
	for _, want := range []string{
		"Image=localhost/sealab-agent:dev",
		"Entrypoint=/usr/local/bin/sealab-agy-login",
		"Exec=--renew",
		"User=0",
		"Volume=%h/.config/sealab/secrets/antigravity:/run/sealab/secret",
		"ReadOnly=true",
		"Tmpfs=/tmp",
		"Tmpfs=/var/tmp",
		"DropCapability=all",
		"NoNewPrivileges=true",
		"Pull=never",
		"Type=oneshot",
	} {
		if !slices.Contains(lines, want) {
			t.Errorf("sealab-agy-login.container lacks %q", want)
		}
	}
	for _, line := range lines {
		if strings.HasPrefix(line, "Network=") || strings.Contains(line, "CLOUD_CODE_URL") {
			t.Errorf("sealab-agy-login.container has %q: the network is podman's default, and the program speaks to Google itself", line)
		}
		if strings.HasPrefix(line, "Volume=%h/") && strings.HasSuffix(line, ":ro") {
			t.Errorf("%q mounts the secret's directory read-only", line)
		}
	}
}

// The unit mounts the host's bundle of certificate authorities, read-only,
// over the image's own, so that it follows the host's updates.
func TestTheLoginUnitMountsTheHostsBundleOfCertificateAuthorities(t *testing.T) {
	want := "Volume=" + host.CAFile + ":" + host.CAFile + ":ro"
	if lines := unitLines(t, "sealab-agy-login.container"); !slices.Contains(lines, want) {
		t.Errorf("sealab-agy-login.container lacks %q", want)
	}
}

// The timer starts the unit every 2 minutes, to the second, so that the margin
// of 230 seconds in sealab-agy-login holds.
func TestTheLoginTimerStartsTheUnitEveryTwoMinutes(t *testing.T) {
	lines := unitLines(t, "sealab-agy-login.timer")
	for _, want := range []string{"OnBootSec=2min", "OnUnitActiveSec=2min", "AccuracySec=1s", "WantedBy=timers.target"} {
		if !slices.Contains(lines, want) {
			t.Errorf("sealab-agy-login.timer lacks %q", want)
		}
	}
	script, err := os.ReadFile(filepath.Join("..", "sealab", "sealab-agy-login"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(script), "-gt 230") {
		t.Errorf("sealab-agy-login has no margin of 230 seconds")
	}
}
