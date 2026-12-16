package main

import (
	"context"
	"encoding/json"
	"os/exec"
	"slices"
	"testing"
	"time"
)

// image is the image of the service and the llama.cpp server, which
// images/svc-llama/Containerfile builds and the unit of each service of the
// host runs (see package host).
const image = "localhost/sealab-svc-llama:dev"

// TestTheImageRunsTheServiceWithTheServer reads the image's configuration and
// runs the server in the image with no GPU. It skips when podman or the image
// is missing, as the tests of package runner do for theirs: docs/reference/install.md,
// "Install", builds the image.
func TestTheImageRunsTheServiceWithTheServer(t *testing.T) {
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
	c := got[0]
	want := []string{"/usr/local/bin/sealab-svc-llama", "--server", "/opt/llama/llama-server"}
	if !slices.Equal(c.Config.Entrypoint, want) || c.Config.Cmd != nil {
		t.Errorf("the entry point is %q and the command %q; the unit's Exec gives the service's flags and, after --, the server's arguments", c.Config.Entrypoint, c.Config.Cmd)
	}
	if c.Config.User != "" {
		t.Errorf("the user is %q; the instance must run as the host user, which owns the sockets", c.Config.User)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	run := exec.CommandContext(ctx, podman, "run", "--rm", "--network", "none", "--entrypoint", "/opt/llama/llama-server", image, "--version")
	if out, err := run.CombinedOutput(); err != nil {
		t.Errorf("llama-server --version in the image: %v\n%s; the server and each library that it loads at its start must be in the image", err, out)
	}
}
