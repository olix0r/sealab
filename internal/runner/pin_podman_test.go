package runner

import (
	"crypto/rand"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// With real podman: a removal of the operator's name of a bound image and a
// prune leave the image, and a task runs it by its id. KeepImages without the
// id takes the Runner's name away.
func TestABoundImageOutlivesAnUntagAndAPrune(t *testing.T) {
	e := testPodman(t)
	// The prune is of this test's image alone: the host's own images are not
	// the test's to remove.
	label := "sealab.test-pin=" + strings.ToLower(rand.Text())
	image := e.buildImage(t, "LABEL "+label)
	var got ImageConfig
	call(t, e.h, "/"+WriteService+"/CheckImage", `{"image":"`+image+`"}`, &got)
	bound := e.r.names.boundImage(got.ID)
	t.Cleanup(func() { exec.Command(e.podman, "rmi", "--force", got.ID).Run() })
	podman := func(args ...string) {
		t.Helper()
		if out, err := exec.Command(e.podman, args...).CombinedOutput(); err != nil {
			t.Fatalf("podman %q: %v: %s", args, err, out)
		}
	}
	podman("untag", got.ID, image)
	podman("image", "prune", "--force", "--filter", "label="+label)
	podman("image", "exists", got.ID)
	id := e.newRun(t)
	e.start(t, StartInput{ID: id, Image: image, Config: &got, Args: []string{"sleep", "60"}})
	e.waitState(t, id, StateRunning, 30*time.Second)
	e.stop(t, id)
	call(t, e.h, "/"+WriteService+"/KeepImages", `{"ids":[]}`, &struct{}{})
	if exec.Command(e.podman, "image", "exists", bound).Run() == nil {
		t.Errorf("podman still has the name %s", bound)
	}
}
