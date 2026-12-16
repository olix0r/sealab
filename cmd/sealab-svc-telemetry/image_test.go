//go:build cgo

package main

import (
	"encoding/json"
	"os/exec"
	"slices"
	"testing"
)

// image is the image of the binary, which images/svc-telemetry/Containerfile
// builds and the unit of the service runs (see package host).
const image = "localhost/sealab-svc-telemetry:dev"

// TestTheImageHoldsTheOneBinary reads the image's configuration. It skips
// when podman or the image is missing, as the tests of package runner do for
// theirs: docs/reference/telemetry.md, "The telemetry service", builds the image.
func TestTheImageHoldsTheOneBinary(t *testing.T) {
	podman, err := exec.LookPath("podman")
	if err != nil {
		t.Skip("podman is missing")
	}
	if err := exec.Command(podman, "image", "exists", image).Run(); err != nil {
		t.Skipf("the image %s is missing", image)
	}
	out, err := exec.Command(podman, "image", "inspect", image).Output()
	if err != nil {
		t.Fatal(err)
	}
	var got []struct {
		Config struct {
			Entrypoint []string
			Cmd        []string
			User       string
		}
		RootFS struct{ Layers []string }
	}
	if err := json.Unmarshal(out, &got); err != nil || len(got) != 1 {
		t.Fatalf("podman image inspect: %v, %d images", err, len(got))
	}
	c := got[0]
	if !slices.Equal(c.Config.Entrypoint, []string{"/sealab-svc-telemetry"}) || c.Config.Cmd != nil {
		t.Errorf("the entry point is %q and the command %q; the unit's Exec gives the flags alone", c.Config.Entrypoint, c.Config.Cmd)
	}
	if c.Config.User != "" {
		t.Errorf("the user is %q; the service must run as the host user, which owns the directory of its store and of its sockets", c.Config.User)
	}
	if len(c.RootFS.Layers) != 1 {
		t.Errorf("the image has %d layers, want the one of the binary on scratch", len(c.RootFS.Layers))
	}
	// The image holds no library, so the binary must be static: it answers
	// its help with nothing else in the image.
	if out, err := exec.Command(podman, "run", "--rm", "--network", "none", "--read-only", "--cap-drop", "all", image, "--help").CombinedOutput(); err != nil {
		t.Errorf("the image does not run its binary: %v\n%s", err, out)
	}
}
