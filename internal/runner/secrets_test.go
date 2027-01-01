package runner

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

const secretsStart = `{"id":"cd34","image":"localhost/client:dev","secrets":true}`

// A task with secrets has the directory secrets of its own realm directory at
// /secrets, read-only, and podman gives it to the user of the image. One
// without has no such argument.
func TestStartWithSecretsMountsItsOwnSecretsDirectory(t *testing.T) {
	h, f, realms := newRunner(t, "ab12", "cd34", "ef56")
	f.add("/ab12", `sealab task "work-a"`, "active")
	own := filepath.Join(realms, "cd34", "secrets")
	if err := os.Mkdir(own, 0o500); err != nil {
		t.Fatal(err)
	}
	callAs(t, h, "/ab12", "/sealab.runner.Write/Start", secretsStart, &struct{}{})
	argv := f.started["sealab-realm-ab12-cd34.service"].Argv
	mount := "--volume=" + own + ":/secrets:ro,U"
	if i := slices.Index(argv, mount); i < 0 || i > slices.Index(argv, "--") {
		t.Fatalf("command %q has no %q before the image", argv, mount)
	}
	callAs(t, h, "/ab12", "/sealab.runner.Write/Start", `{"id":"ef56","image":"localhost/client:dev"}`, &struct{}{})
	for _, a := range f.started["sealab-realm-ab12-ef56.service"].Argv {
		if a == mount || filepath.Base(a) == "secrets:ro,U" {
			t.Errorf("a task with no secrets has %q", a)
		}
	}
}

// A secrets directory that is missing, a file or a link is refused, and so is a
// working directory in /secrets. Nothing starts.
func TestStartWithSecretsRefusesWhatItCannotMount(t *testing.T) {
	for _, kind := range []string{"missing", "file", "link", "workdir"} {
		h, f, realms := newRunner(t, "ab12", "cd34")
		f.add("/ab12", `sealab task "work-a"`, "active")
		p := filepath.Join(realms, "cd34", "secrets")
		start := secretsStart
		switch kind {
		case "file":
			os.WriteFile(p, nil, 0o600)
		case "link":
			os.Symlink(t.TempDir(), p)
		case "workdir":
			os.Mkdir(p, 0o500)
			start = `{"id":"cd34","image":"localhost/client:dev","secrets":true,"workdir":"/secrets/git"}`
		}
		w := callAs(t, h, "/ab12", "/sealab.runner.Write/Start", start, nil)
		wantCode(t, w, service.InvalidArgument)
		if len(f.started) != 0 {
			t.Errorf("%s: a unit started: %v", kind, f.started)
		}
	}
}

// The user of an image that is not root reads a file of /secrets, of mode 0400,
// and cannot write there.
func TestTheUserOfTheImageReadsItsSecrets(t *testing.T) {
	t.Parallel()
	if !unshared(t) {
		return
	}
	e := testPodman(t)
	if err := exec.Command(e.podman, "image", "exists", nonRootImage).Run(); err != nil {
		t.Skipf("the image %s is missing", nonRootImage)
	}
	parent, id := e.newRun(t), e.newRun(t)
	callAs(t, e.h, "/", "/"+WriteService+"/Make", `{"id":"`+parent+`"}`, &struct{}{})
	if err := os.Chmod(filepath.Join(e.realms, id), 0o711); err != nil {
		t.Fatal(err)
	}
	secrets := filepath.Join(e.realms, id, "secrets")
	if err := os.Mkdir(secrets, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secrets, "key"), []byte("made-up"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(secrets, 0o500); err != nil {
		t.Fatal(err)
	}
	// The files are the image user's after the start, so the removal of the
	// test's directory goes through podman's user namespace.
	t.Cleanup(func() { exec.Command(e.podman, "unshare", "rm", "-rf", secrets).Run() })
	script := `
import os, stat, sys
s = os.stat("/secrets/key")
if s.st_uid != os.getuid() or stat.S_IMODE(s.st_mode) != 0o400 or os.getuid() == 0:
    sys.exit(11)
if open("/secrets/key").read() != "made-up":
    sys.exit(12)
try:
    open("/secrets/new", "w")
    sys.exit(13)
except OSError:
    pass
sys.exit(42)`
	e.startIn(t, "/"+parent, StartInput{ID: id, Image: nonRootImage, Args: []string{"python3", "-c", script}, Secrets: true})
	run := e.waitState(t, id, "failed", 30*time.Second)
	if run.ExitCode == nil || *run.ExitCode != 42 {
		t.Fatalf("run %+v, want the exit code 42", run)
	}
	e.stop(t, id)
}
