package runner

import (
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/service"
)

const serveStart = `{"id":"cd34","image":"localhost/client:dev","serve":true}`

// serveRealms makes the serve directory of the parent ab12 and of the task cd34.
func serveRealms(t *testing.T, realms string) {
	t.Helper()
	for _, id := range []string{"ab12", "cd34"} {
		if err := os.Mkdir(filepath.Join(realms, id, "serve"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

// A task with serve has the serve directory of its parent's realm directory,
// read-write, at /run/sealab/serve, next to its own read-only /run/sealab.
// One without serve has no such argument: its arguments are the same as ever.
func TestStartWithServeMountsTheParentsServeDirectoryReadWrite(t *testing.T) {
	h, f, realms := newRunner(t, "ab12", "cd34")
	f.add("/ab12", `sealab task "work-a"`, "active")
	serveRealms(t, realms)
	callAs(t, h, "/ab12", "/sealab.runner.Write/Start", serveStart, &struct{}{})
	argv := f.started["sealab-realm-ab12-cd34.service"].Argv
	own := "--volume=" + filepath.Join(realms, "cd34") + ":/run/sealab:ro"
	serve := "--volume=" + filepath.Join(realms, "ab12", "serve") + ":/run/sealab/serve:rw"
	i, j := slices.Index(argv, own), slices.Index(argv, serve)
	if i < 0 || j < i || j > slices.Index(argv, "--") {
		t.Fatalf("command %q has no %q after %q and before the image", argv, serve, own)
	}
}

func TestStartWithoutServeAddsNoMount(t *testing.T) {
	for _, body := range []string{`{"id":"cd34","image":"localhost/client:dev"}`, `{"id":"cd34","image":"localhost/client:dev","serve":false}`} {
		h, f, realms := newRunner(t, "ab12", "cd34")
		f.add("/ab12", `sealab task "work-a"`, "active")
		callAs(t, h, "/ab12", "/sealab.runner.Write/Start", body, &struct{}{})
		argv := f.started["sealab-realm-ab12-cd34.service"].Argv
		for _, a := range argv {
			if strings.Contains(a, "serve") {
				t.Fatalf("%s: command %q has %q", body, argv, a)
			}
		}
		if !slices.Contains(argv, "--volume="+filepath.Join(realms, "cd34")+":/run/sealab:ro") {
			t.Fatalf("%s: command %q has no mount of the realm directory", body, argv)
		}
	}
}

// The mount of serve stands next to the mounts of volumes, also those with a
// part, which the script of the start rewrites.
func TestStartWithServeAndAPartKeepsBothMounts(t *testing.T) {
	h, f, realms := newRunner(t, "ab12", "cd34")
	f.add("/ab12", `sealab task "work-a"`, "active")
	serveRealms(t, realms)
	f.asked = `[{"Name": "sealab-vol-src", "Mountpoint": "/host/volumes/sealab-vol-src/_data", "Labels": {"sealab.volume": "team.src"}}]`
	f.dirs["/host/volumes/sealab-vol-src/_data"] = true
	f.dirs["/host/volumes/sealab-vol-src/_data/ws"] = true
	callAs(t, h, "/ab12", "/sealab.runner.Write/Start", `{"id":"cd34","image":"localhost/client:dev","serve":true,"volumes":[{"name":"team.src","path":"/vol/src","part":"ws"}]}`, &struct{}{})
	argv := f.started["sealab-realm-ab12-cd34.service"].Argv
	if !slices.Contains(argv, "--volume="+filepath.Join(realms, "ab12", "serve")+":/run/sealab/serve:rw") || !slices.Contains(argv, "unshare") {
		t.Fatalf("command %q lacks the mount of serve or the script of parts", argv)
	}
}

// A serve directory that is missing, a file or a link, at either place, is
// refused, and nothing starts.
func TestStartWithServeRefusesWhatIsNoDirectoryAtEitherPlace(t *testing.T) {
	for _, place := range []string{"ab12", "cd34"} {
		for _, kind := range []string{"missing", "file", "link"} {
			h, f, realms := newRunner(t, "ab12", "cd34")
			f.add("/ab12", `sealab task "work-a"`, "active")
			serveRealms(t, realms)
			p := filepath.Join(realms, place, "serve")
			os.Remove(p)
			switch kind {
			case "file":
				os.WriteFile(p, nil, 0o600)
			case "link":
				os.Symlink(t.TempDir(), p)
			}
			w := callAs(t, h, "/ab12", "/sealab.runner.Write/Start", serveStart, nil)
			wantCode(t, w, service.InvalidArgument)
			if len(f.started) != 0 {
				t.Errorf("%s of %s: a unit started: %v", kind, place, f.started)
			}
		}
	}
}

func TestStartWithServeAtTheRootIsRefused(t *testing.T) {
	h, f, realms := newRunner(t, "cd34")
	// Both places that a missing check would look at hold a serve directory.
	for _, d := range []string{filepath.Join(realms, "cd34", "serve"), filepath.Join(realms, "serve")} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	wantCode(t, call(t, h, "/sealab.runner.Write/Start", serveStart, nil), service.InvalidArgument)
	if len(f.started) != 0 {
		t.Errorf("a unit started: %v", f.started)
	}
}

// A task of uid 1000 binds a socket at /run/sealab/serve, opens it to every
// user, and a client on the host reaches it by the host's path of the parent's
// serve directory. The task's own /run/sealab stays read-only.
func TestAServeDirectoryHoldsASocketThatTheHostReaches(t *testing.T) {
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
	// The Linker makes each realm directory with mode 0711. With newRun's
	// 0700, uid 1000 cannot traverse /run/sealab to reach /run/sealab/serve.
	if err := os.Chmod(filepath.Join(e.realms, id), 0o711); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(e.realms, parent, "serve"), filepath.Join(e.realms, id, "serve")} {
		if err := os.Mkdir(p, 0o777); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, 0o777); err != nil {
			t.Fatal(err)
		}
	}
	script := `
import os, socket, sys
s = socket.socket(socket.AF_UNIX)
s.bind("/run/sealab/serve/x.sock")
os.chmod("/run/sealab/serve/x.sock", 0o666)
s.listen(1)
try:
    open("/run/sealab/y", "w")
    sys.exit(12)
except OSError:
    pass
print("ready", flush=True)
c, _ = s.accept()
c.sendall(b"hello")
sys.exit(42)`
	e.startIn(t, "/"+parent, StartInput{ID: id, Image: nonRootImage, Args: []string{"python3", "-c", script}, Serve: true})
	sock := filepath.Join(e.realms, parent, "serve", "x.sock")
	var conn net.Conn
	var err error
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if conn, err = net.Dial("unix", sock); err == nil {
			break
		}
	}
	if err != nil {
		t.Fatalf("the host cannot connect to %s: %v", sock, err)
	}
	defer conn.Close()
	got, _ := io.ReadAll(conn)
	if string(got) != "hello" {
		t.Errorf("the client read %q, want hello", got)
	}
	run := e.waitState(t, id, "failed", 30*time.Second)
	if run.ExitCode == nil || *run.ExitCode != 42 {
		t.Fatalf("run %+v, want the exit code 42", run)
	}
	e.stop(t, id)
}
