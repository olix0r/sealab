package main

import (
	"encoding/json"
	"os/exec"
	"slices"
	"testing"
)

// image is the image of the binary, which images/svc-bsky/Containerfile
// builds and the unit of each service of the host runs (see package host).
const image = "localhost/sealab-svc-bsky:dev"

// TestTheImageHoldsTheBinaryAndTheCertificates reads the image's configuration. It skips
// when podman or the image is missing, as the tests of package runner do for
// theirs: docs/reference/install.md, "Install", builds the image.
func TestTheImageHoldsTheBinaryAndTheCertificates(t *testing.T) {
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
	if !slices.Equal(c.Config.Entrypoint, []string{"/sealab-svc-bsky"}) || c.Config.Cmd != nil {
		t.Errorf("the entry point is %q and the command %q; the unit's Exec gives the flags alone", c.Config.Entrypoint, c.Config.Cmd)
	}
	if c.Config.User != "" {
		t.Errorf("the user is %q; the service must run as the host user, which owns the directory of its socket", c.Config.User)
	}
	if len(c.RootFS.Layers) != 2 {
		t.Errorf("the image has %d layers, want two on scratch: the certificate authorities and the binary", len(c.RootFS.Layers))
	}
}
