package main

import (
	"encoding/json"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// image is the image of the service, which images/svc-git/Containerfile
// builds.
const image = "localhost/sealab-svc-git:dev"

// TestTheImageHoldsTheServiceGitAndSSH reads the image's configuration and
// runs git and ssh in it, with no network. It skips when podman or the image
// is missing: docs/reference/install.md, "Install", builds the image.
func TestTheImageHoldsTheServiceGitAndSSH(t *testing.T) {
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
	}
	if err := json.Unmarshal(out, &got); err != nil || len(got) != 1 {
		t.Fatalf("podman image inspect: %v, %d images", err, len(got))
	}
	c := got[0].Config
	if !slices.Equal(c.Entrypoint, []string{"/usr/local/bin/sealab-svc-git"}) || c.Cmd != nil {
		t.Errorf("the entry point is %q and the command %q; the command of the daemon gives the flags alone", c.Entrypoint, c.Cmd)
	}
	if c.User != "" {
		t.Errorf("the user is %q; the service must run as the host user, which owns its directory and the key", c.User)
	}
	ver, err := exec.Command(podman, "run", "--rm", "--network", "none", "--entrypoint", "sh", image, "-c", "git --version && ssh -V 2>&1").Output()
	if err != nil || !strings.Contains(string(ver), "git version") || !strings.Contains(string(ver), "OpenSSH") {
		t.Errorf("git and ssh in the image: %v %q", err, ver)
	}
}
