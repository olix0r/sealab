package runner_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/connectclient"
	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// An attached task listens on a socket that podman's monitor inherits. Under
// podman's init it reads its input and gives its status, and it ends at once
// when its caller leaves, with the status of SIGTERM.
func TestPodmanInitRunsAnAttachedTask(t *testing.T) {
	runner.PodmanWithInit(t)
	h := newAttachedHostOf(t, runner.TestImage)
	var stdout, stderr strings.Builder
	code := h.sealab(strings.NewReader("hello\n"), &stdout, &stderr, "task", "run", "-i", "--realm", "attached", "base",
		"--", "sh", "-c", `tr '\0' ' ' </proc/1/cmdline; echo; read line; echo "out $line"; exit 3`)
	if out := stdout.String(); code != 3 || !strings.HasPrefix(out, "/run/podman-init -- ") || !strings.HasSuffix(out, "\nout hello\n") {
		t.Errorf("task run exits %d with %q and %q", code, out, stderr.String())
	}

	root := newClient(h.socket)
	run, err := connectclient.New(h.socket, "").Run(context.Background(), "/sys/task/Run",
		[]byte(`{"realm":"attached","label":"leaves","image":"base","args":["sh","-c","echo ready; exec sleep 300"]}`+"\n"))
	if err != nil {
		t.Fatal(err)
	}
	defer run.Close()
	for {
		kind, payload, err := run.Next()
		if err != nil {
			t.Fatal(err)
		}
		if kind == service.FrameOutput && string(payload) == "ready\n" {
			break
		}
	}
	began := time.Now()
	run.Close()
	end := root.waitEnd(t, "Wait", run.ID)
	if took := time.Since(began); took >= 5*time.Second || end.ExitCode == nil || *end.ExitCode != 143 {
		t.Errorf("the task ended %+v after %v, want status 143 in less than 5s", end, took)
	}
}
