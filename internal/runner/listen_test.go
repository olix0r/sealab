package runner

import (
	"context"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"
)

// keepsStdin is a manager that keeps a copy of the standard input of each unit,
// as systemd does.
type keepsStdin struct {
	*fakeManager
	stdin *os.File
}

func (k *keepsStdin) Start(ctx context.Context, unit, slice, desc string, cmd Command) error {
	if cmd.Stdin != nil {
		var err error
		if k.stdin, err = dupFile(cmd.Stdin); err != nil {
			return err
		}
	}
	return k.fakeManager.Start(ctx, unit, slice, desc, cmd)
}

// A start with listen binds the task's socket in its realm directory before the
// unit starts, and gives the unit the listening socket as descriptor 3 of
// podman, which preserve-fds passes to its monitor.
func TestAStartWithListenGivesTheUnitTheTasksSocket(t *testing.T) {
	r, h, f, _ := outputRunner(t, 0)
	realms := r.Realms
	os.Mkdir(filepath.Join(realms, "cd34"), 0o700)
	k := &keepsStdin{fakeManager: f}
	r.Manager = k
	var out struct{ ID string }
	call(t, h, "/sealab.runner.Write/Start", `{"id":"cd34","image":"localhost/client:dev","listen":true}`, &out)
	if out.ID != "cd34" {
		t.Fatalf("id %q", out.ID)
	}
	path := filepath.Join(realms, "cd34", "task.sock")
	if info, err := os.Lstat(path); err != nil || info.Mode().Type() != os.ModeSocket || info.Mode().Perm() != 0o600 {
		t.Fatalf("the task's socket %v, %v", info, err)
	}
	if k.stdin == nil {
		t.Fatal("the unit has no standard input")
	}
	defer k.stdin.Close()
	ln, err := net.FileListener(k.stdin)
	if err != nil {
		t.Fatalf("the standard input is no listening socket: %v", err)
	}
	defer ln.Close()
	if network := ln.Addr().Network(); network != "unixpacket" {
		t.Errorf("the socket is %s", network)
	}
	go func() {
		c, err := net.Dial("unixpacket", path)
		if err == nil {
			defer c.Close()
			c.Write([]byte("x"))
			time.Sleep(time.Second)
		}
	}()
	ln.(*net.UnixListener).SetDeadline(time.Now().Add(5 * time.Second))
	conn, err := ln.Accept()
	if err != nil {
		t.Fatalf("no connection at the socket: %v", err)
	}
	conn.Close()
	cmd := f.started["sealab-realm-cd34.service"]
	if !slices.Contains(cmd.Env, "SEALAB_TETHER_LISTEN=3") || !Attached(strings.Join(cmd.Env, " ")) {
		t.Errorf("the unit's variables %q", cmd.Env)
	}
	if !slices.Contains(cmd.Argv, "--preserve-fds=1") {
		t.Errorf("podman does not pass the descriptor: %q", cmd.Argv)
	}
	// The line of the unit moves its standard input to descriptor 3.
	dir := t.TempDir()
	seen := filepath.Join(dir, "seen")
	podman := filepath.Join(dir, "podman")
	os.WriteFile(podman, []byte("#!/bin/sh\n{ cat <&3; echo /; cat; } >"+seen+"\n"), 0o755)
	argv := slices.Clone(cmd.Argv)
	argv[slices.Index(argv, "/usr/bin/podman")] = podman
	stdin := filepath.Join(dir, "stdin")
	os.WriteFile(stdin, []byte("listener"), 0o600)
	runWith(t, argv, stdin, cmd.Env)
	if got, _ := os.ReadFile(seen); string(got) != "listener/\n" {
		t.Errorf("podman has %q at descriptor 3 and then at standard input", got)
	}
}

func runWith(t *testing.T, argv []string, stdin string, env []string) {
	t.Helper()
	f, err := os.Open(stdin)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdin, cmd.Env = f, append(os.Environ(), env...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%q: %v: %s", argv, err, out)
	}
}

// The script of a task with parts holds its parts on descriptors from 3 up, and
// podman still has the listening socket at 3: the redirection is podman's alone.
func TestThePartScriptOfAListeningTaskGivesPodmanTheSocket(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	part := filepath.Join(dir, "part")
	os.Mkdir(part, 0o755)
	seen := filepath.Join(dir, "seen")
	podman := filepath.Join(dir, "podman")
	os.WriteFile(podman, []byte("#!/bin/sh\n{ cat <&3; echo /; printf '%s ' \"$@\"; echo; readlink /proc/$PPID/fd/3; } >"+seen+"\n"), 0o755)
	stdin := filepath.Join(dir, "stdin")
	os.WriteFile(stdin, []byte("listener"), 0o600)
	runWith(t, []string{"/bin/sh", "-c", seatListenPartsScript, "sh", "/conmon", podman, "1", part, "dst=/vol/a"}, stdin, nil)
	got, _ := os.ReadFile(seen)
	lines := strings.Split(string(got), "\n")
	if len(lines) < 3 || lines[0] != "listener/" || !strings.Contains(lines[1], "src=/proc/") || lines[2] != part {
		t.Errorf("podman sees %q", got)
	}
}

// listen does not come with a caller, and a start that fails leaves no socket.
func TestAStartWithListenThatFails(t *testing.T) {
	r, h, f, _ := outputRunner(t, 0)
	realms := r.Realms
	os.Mkdir(filepath.Join(realms, "cd34"), 0o700)
	wantCode(t, call(t, h, "/sealab.runner.Write/Start", `{"id":"cd34","image":"localhost/client:dev","listen":true,"caller":"/run/c"}`, nil), "invalid_argument")
	r.Manager = &startFails{f}
	call(t, h, "/sealab.runner.Write/Start", `{"id":"cd34","image":"localhost/client:dev","listen":true}`, nil)
	if _, err := os.Lstat(filepath.Join(realms, "cd34", "task.sock")); !os.IsNotExist(err) {
		t.Errorf("the socket of a failed start stays: %v", err)
	}
}

// The unit of a task that listens gets the listening socket as its standard
// input, as systemd takes it.
func TestTheUnitOfAListeningTaskAsSystemdGetsIt(t *testing.T) {
	bus, r := tetherStart(t)
	in := tetherInput
	in.Listen = true
	if w := startWithTethers(t, r, in); w.Code != http.StatusOK {
		t.Fatalf("Start answered %d %s", w.Code, w.Body)
	}
	task := bus.callOf(t, "sealab-realm-ab12.service")
	fd, ok := prop(task.props, "StandardInputFileDescriptor").(dbus.UnixFD)
	if !ok {
		t.Fatal("the unit has no standard input")
	}
	if listens, err := unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_ACCEPTCONN); err != nil || listens != 1 {
		t.Errorf("the unit's standard input does not listen: %d, %v", listens, err)
	}
}
