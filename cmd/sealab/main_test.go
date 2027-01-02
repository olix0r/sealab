package main

import (
	"bufio"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"tangled.org/olix0r.net/sealab/internal/connectclient/connecttest"
	"tangled.org/olix0r.net/sealab/internal/front"
	"tangled.org/olix0r.net/sealab/internal/gitservice"
	"tangled.org/olix0r.net/sealab/internal/proxy"
	"tangled.org/olix0r.net/sealab/service"
)

// otherName is a name of the binary that main does not know.
const otherName = "sealab-other"

// TestMain runs main when the test binary runs under one of the binary's
// other names, as the binary sealab runs in an image under its links. A
// child that runs under a link starts only the program that the link names,
// and never the suite; the stand-in commands of these tests are programs of
// sh.
func TestMain(m *testing.M) {
	switch filepath.Base(os.Args[0]) {
	case gitservice.HelperName, proxy.Name, "claude", "codex", "agy", front.HookName:
		main()
	case otherName:
		main()
	case "blocked":
		// The arguments run with the stops of a terminal blocked, as podman's
		// init starts the program of a task.
		runtime.LockOSThread()
		var stops unix.Sigset_t
		for _, s := range []syscall.Signal{syscall.SIGTSTP, syscall.SIGTTIN, syscall.SIGTTOU} {
			stops.Val[(s-1)/64] |= 1 << ((s - 1) % 64)
		}
		if err := unix.PthreadSigmask(unix.SIG_BLOCK, &stops, nil); err != nil {
			panic(err)
		}
		panic(syscall.Exec(os.Args[1], os.Args[2:], os.Environ()))
	}
	os.Exit(m.Run())
}

// linked returns a link of the test binary under name.
func linked(t *testing.T, name string) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), name)
	if err := os.Symlink(self, link); err != nil {
		t.Fatal(err)
	}
	return link
}

func TestUnderTheHelpersNameTheBinaryIsTheHelper(t *testing.T) {
	cmd := exec.Command(linked(t, gitservice.HelperName), "origin", "git")
	cmd.Env = []string{"SEALAB_SOCKET=/nonexistent.sock"}
	out, _ := cmd.CombinedOutput()
	if cmd.ProcessState.ExitCode() != 2 || !strings.Contains(string(out), "GIT_DIR is not set") {
		t.Fatalf("the helper without GIT_DIR: exit %d, %q", cmd.ProcessState.ExitCode(), out)
	}
}

// With arguments that are no task a front is the vendor's program. The image of
// the agents holds that program in libexec and a host does not, so the test
// holds what a front does in either place: it runs that program, or it ends
// with 127. The environment has no PATH, so no other program is found.
func TestUnderAHarnessesNameTheBinaryIsItsFront(t *testing.T) {
	for _, name := range []string{"claude", "codex", "agy"} {
		env := []string{"HOME=" + t.TempDir()}
		cmd := exec.Command(linked(t, name), "--version")
		cmd.Env = env
		var stdout, stderr strings.Builder
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		cmd.Run()
		program := "/usr/local/libexec/sealab/" + name
		if _, err := os.Stat(program); err != nil {
			want := name + ": this image holds no " + name + ": install "
			if cmd.ProcessState.ExitCode() != 127 || !strings.HasPrefix(stderr.String(), want) {
				t.Errorf("%s: exit %d, %q", name, cmd.ProcessState.ExitCode(), stderr.String())
			}
			continue
		}
		direct := exec.Command(program, "--version")
		direct.Env = env
		want, err := direct.Output()
		if err != nil {
			t.Fatalf("%s: %v", program, err)
		}
		if cmd.ProcessState.ExitCode() != 0 || stdout.String() != string(want) {
			t.Errorf("%s: exit %d, %q, %q, want %q", name, cmd.ProcessState.ExitCode(), stdout.String(), stderr.String(), want)
		}
	}
}

// The hook of a subagent takes nothing, so this test reaches no inbox.
func TestUnderTheHooksNameTheBinaryIsTheCommandOfAHook(t *testing.T) {
	for _, c := range []struct {
		event, input, output string
		status               int
	}{
		{"Other", "", "usage: sealab-claude-inbox PostToolUse|Stop\n", 2},
		{"PostToolUse", `{"agent_id":"a"}`, "", 0},
	} {
		cmd := exec.Command(linked(t, front.HookName), c.event)
		cmd.Env = []string{}
		cmd.Stdin = strings.NewReader(c.input)
		out, _ := cmd.CombinedOutput()
		if cmd.ProcessState.ExitCode() != c.status || string(out) != c.output {
			t.Errorf("%s: exit %d, %q", c.event, cmd.ProcessState.ExitCode(), out)
		}
	}
}

// proxyEnv is the environment of a proxy in these tests: a realm socket that
// is not there, so that no kind is served.
func proxyEnv() []string {
	return []string{"PATH=/usr/bin:/bin", "SEALAB_SOCKET=/nonexistent.sock"}
}

func TestUnderTheProxysNameTheBinaryRunsTheCommandAndExitsWithItsStatus(t *testing.T) {
	cmd := exec.Command(linked(t, proxy.Name), "--", "sh", "-c", "echo $0 $1; exit 4", "one", "two")
	cmd.Env = proxyEnv()
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.Run()
	if stdout.String() != "one two\n" || cmd.ProcessState.ExitCode() != 4 {
		t.Errorf("stdout %q, status %d", stdout.String(), cmd.ProcessState.ExitCode())
	}
	if !strings.Contains(stderr.String(), "a kind is not served, because the proxy cannot read its path: cannot reach the realm socket /nonexistent.sock") {
		t.Errorf("stderr %q", stderr.String())
	}
}

// podman's init blocks the stops of a terminal in the program of a task, and a
// program inherits that: Ctrl-Z would do nothing to a job below the proxy.
// The shell reads its own mask: dash gives a program that it starts an empty one.
func TestACommandOfAProxyHasNoBlockedStop(t *testing.T) {
	cmd := exec.Command(linked(t, "blocked"), linked(t, proxy.Name), proxy.Name, "--", "sh", "-c",
		`echo $PPID; while read -r k v; do [ "$k" != SigBlk: ] || echo "$v"; done < /proc/$$/status`)
	cmd.Env = proxyEnv()
	out, err := cmd.Output()
	if want := fmt.Sprintf("%d\n0000000000000000\n", cmd.Process.Pid); err != nil || string(out) != want {
		t.Errorf("%v, %q, want %q", err, out, want)
	}
}

// "sealab proxy" has none blocked itself when it first asks the realm, whatever
// the name of the binary, and Go gives its command the mask that it started
// with. The realm then holds no such service, so the run makes none of the fixed
// addresses, which another program of the host can hold.
// The command is sh, because "sealab proxy" looks for its command before it asks
// the realm, and the sandbox of a Nix build has no other program on this PATH.
func TestSealabProxyHasNoBlockedStop(t *testing.T) {
	pid, mask := make(chan int, 1), make(chan string, 1)
	var once sync.Once
	realm := connecttest.New(t)
	realm.Realm(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { mask <- blockedOf(<-pid) })
		service.WriteError(w, service.Errorf(service.NotFound, "the stand-in holds no such name"))
	}))
	cmd := exec.Command(linked(t, "blocked"), linked(t, otherName), otherName, "proxy", "/s/messages", "--", "sh", "-c", ":")
	cmd.Env = []string{"PATH=/usr/bin:/bin", "SEALAB_SOCKET=" + realm.Socket}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid <- cmd.Process.Pid
	cmd.Wait()
	select {
	case got := <-mask:
		if got != "0000000000000000" {
			t.Errorf("sealab proxy has the signals %s blocked", got)
		}
	default:
		t.Error("sealab proxy did not ask the realm")
	}
}

// blockedOf returns the blocked signals of the first thread of pid. Go blocks
// every signal for a moment while it starts a thread, so a mask that is not
// empty is read again for a while.
func blockedOf(pid int) (mask string) {
	for range 100 {
		status, _ := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
		_, after, _ := strings.Cut(string(status), "SigBlk:\t")
		if mask, _, _ = strings.Cut(after, "\n"); mask == "0000000000000000" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	return mask
}

func TestTheProxyStaysTheParentOfItsCommand(t *testing.T) {
	cmd := exec.Command(linked(t, proxy.Name), "--", "sh", "-c", "echo $PPID $$")
	cmd.Env = proxyEnv()
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var parent, self int
	if _, err := fmt.Sscan(string(out), &parent, &self); err != nil {
		t.Fatal(err)
	}
	if parent != cmd.Process.Pid || self == cmd.Process.Pid {
		t.Errorf("the command's parent is %d and its pid %d; the proxy is %d", parent, self, cmd.Process.Pid)
	}
}

// A stop reaches a command that has the default action for SIGTERM, such as
// sleep, only through the proxy: the kernel sends the container's first
// process only the signals that it handles.
func TestAStopOfACommandThatSleepsEndsAtOnce(t *testing.T) {
	cmd := exec.Command(linked(t, proxy.Name), "--", "sh", "-c", "echo ready; exec sleep 600")
	cmd.Env = proxyEnv()
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	if line, err := bufio.NewReader(out).ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("%q, %v", line, err)
	}
	started := time.Now()
	cmd.Process.Signal(syscall.SIGTERM)
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the proxy did not end")
	}
	if d := time.Since(started); d > 2*time.Second {
		t.Errorf("the stop took %v", d)
	}
	if code := cmd.ProcessState.ExitCode(); code != 128+int(syscall.SIGTERM) {
		t.Errorf("exit status %d, want %d", code, 128+int(syscall.SIGTERM))
	}
}

func TestACommandHasTheStandardInputOfTheRun(t *testing.T) {
	cmd := exec.Command(linked(t, proxy.Name), "--", "sh", "-c", "cat; echo to-stderr >&2")
	cmd.Env = proxyEnv()
	cmd.Stdin = strings.NewReader("from the run\n")
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if stdout.String() != "from the run\n" || !strings.HasSuffix(stderr.String(), "to-stderr\n") {
		t.Errorf("stdout %q, stderr %q", stdout.String(), stderr.String())
	}
}

// TestTheImagesHoldTheHelperAndTheProxyBesideSealab runs the two names in the
// base image and in the images built on it. It skips when podman or an image
// is missing: docs/reference/install.md, "Install", builds them. It needs the images of this
// build: an image of an earlier build lacks the names and fails the test.
func TestTheImagesHoldTheHelperAndTheProxyBesideSealab(t *testing.T) {
	podman, err := exec.LookPath("podman")
	if err != nil {
		t.Skip("podman is missing")
	}
	for _, image := range []string{"localhost/sealab-base:dev", "localhost/sealab-agent:dev", "localhost/sealab-work:dev", "localhost/sealab-work-agent:dev"} {
		t.Run(image, func(t *testing.T) {
			if exec.Command(podman, "image", "exists", image).Run() != nil {
				t.Skipf("the image %s is missing", image)
			}
			out, _ := exec.Command(podman, "run", "--rm", "--network", "none", "-e", "SEALAB_SOCKET=/nonexistent.sock", "--entrypoint", "sh", image, "-c",
				"readlink /usr/local/bin/"+gitservice.HelperName+"; readlink /usr/local/bin/"+proxy.Name+"; "+gitservice.HelperName+" origin git").CombinedOutput()
			if !strings.HasPrefix(string(out), "sealab\nsealab\n") || !strings.Contains(string(out), "GIT_DIR is not set") {
				t.Errorf("%s: %q", image, out)
			}
		})
	}
}

// TestTheImagesHoldPythonWithItsHTTPClientAndUnittest runs python3 in the base
// image and in the images built on it, and imports http.client, unittest and
// json. The package python3-minimal lacks the first two. It skips when podman
// or an image is missing: docs/reference/install.md, "Install", builds them.
func TestTheImagesHoldPythonWithItsHTTPClientAndUnittest(t *testing.T) {
	podman, err := exec.LookPath("podman")
	if err != nil {
		t.Skip("podman is missing")
	}
	for _, image := range []string{"localhost/sealab-base:dev", "localhost/sealab-agent:dev", "localhost/sealab-work:dev", "localhost/sealab-work-agent:dev"} {
		t.Run(image, func(t *testing.T) {
			if exec.Command(podman, "image", "exists", image).Run() != nil {
				t.Skipf("the image %s is missing", image)
			}
			out, err := exec.Command(podman, "run", "--rm", "--network", "none", "--entrypoint", "python3", image,
				"-c", "import http.client, unittest, json").CombinedOutput()
			if err != nil {
				t.Errorf("%s: %v: %q", image, err, out)
			}
		})
	}
}

// TestTheBaseImageHoldsTheModuleSealab imports the module sealab in the base
// image. It skips when podman or the image is missing: docs/reference/install.md, "Install",
// builds it.
func TestTheBaseImageHoldsTheModuleSealab(t *testing.T) {
	podman, err := exec.LookPath("podman")
	if err != nil {
		t.Skip("podman is missing")
	}
	const image = "localhost/sealab-base:dev"
	if exec.Command(podman, "image", "exists", image).Run() != nil {
		t.Skipf("the image %s is missing", image)
	}
	out, err := exec.Command(podman, "run", "--rm", "--network", "none", "--entrypoint", "python3", image,
		"-c", "import sealab").CombinedOutput()
	if err != nil {
		t.Errorf("%s: %v: %q", image, err, out)
	}
}
