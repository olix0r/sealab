package runner

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// These tests start real containers under gVisor's runsc. The host must have
// runsc on its PATH, beside what testPodman needs, and without it each test
// skips.

// testSandbox is testPodman with a Runner that has the path of runsc.
func testSandbox(t *testing.T) *podmanEnv {
	t.Helper()
	runsc, err := exec.LookPath("runsc")
	if err != nil {
		t.Skip("runsc is missing: a task under sandbox runs under it")
	}
	if runsc, err = filepath.Abs(runsc); err != nil {
		t.Fatal(err)
	}
	e := testPodman(t)
	e.r.Runsc = runsc
	return e
}

// With real podman and runsc: a task under sandbox prints, reads the release
// of gVisor's kernel and not the host's, and ends with its own status.
func TestCoreATaskUnderSandboxPrintsAndEndsWithItsOwnStatus(t *testing.T) {
	e := testSandbox(t)
	ev, out := e.runForOutput(t, StartInput{Image: testImage, Sandbox: true, Args: []string{"sh", "-c", "uname -r; exit 3"}})
	if ev.State != StateFailed || ev.ExitCode == nil || *ev.ExitCode != 3 || out != "4.19.0-gvisor\n" {
		t.Errorf("the task ended %+v and printed %q, want failed with status 3 and the release of gVisor", ev, out)
	}
}

// With real podman and runsc: a task under sandbox has the image sealab at
// /run/sealab-bin, read-only, and its proxy starts the command. The image
// sealab is the one that SEALAB_TEST_SEALAB_IMAGE names, built from this tree.
func TestATaskUnderSandboxHasTheImageSealabReadOnly(t *testing.T) {
	sealab := os.Getenv("SEALAB_TEST_SEALAB_IMAGE")
	if sealab == "" {
		t.Skip("SEALAB_TEST_SEALAB_IMAGE names no image of this build")
	}
	e := testSandbox(t)
	e.r.SealabImage = sealab
	if err := e.r.FindSealabImage(context.Background()); err != nil {
		t.Fatal(err)
	}
	const script = `command -v sealab; [ -s /run/sealab-bin/sealab-proxy ] && echo proxy; [ -s /run/sealab-bin/python/sealab.py ] && echo module
(echo x >/run/sealab-bin/new) 2>/dev/null || echo read-only`
	ev, out := e.runForOutput(t, StartInput{Image: testImage, Sandbox: true, Args: []string{"sh", "-c", script}})
	if want := "/run/sealab-bin/sealab\nproxy\nmodule\nread-only\n"; ev.ExitCode == nil || *ev.ExitCode != 0 || out != want {
		t.Errorf("the task ended %+v and printed %q, want %q", ev, out, want)
	}
	// The release of the unit took the mount of the image away.
	if got := e.podmanOut(t, "unshare", e.podman, "image", "mount", "--format=json"); strings.Contains(got, e.r.sealabID) {
		t.Errorf("the image sealab is still mounted after the task: %q", got)
	}
}

// loopbackProbe listens on 127.0.0.1 and on ::1, connects to each, and prints
// a line for each. Its last line says whether the task has an interface beside
// lo, and names each interface when it has none.
const loopbackProbe = `use Socket qw(AF_INET AF_INET6 SOCK_STREAM inet_pton pack_sockaddr_in pack_sockaddr_in6 sockaddr_family);
for (["127.0.0.1", pack_sockaddr_in(0, inet_pton(AF_INET, "127.0.0.1"))], ["::1", pack_sockaddr_in6(0, inet_pton(AF_INET6, "::1"))]) {
	my ($name, $at) = @$_;
	my ($server, $client);
	socket($server, sockaddr_family($at), SOCK_STREAM, 0) && bind($server, $at) && listen($server, 1)
		&& socket($client, sockaddr_family($at), SOCK_STREAM, 0) && connect($client, getsockname($server))
		? print("$name connected\n") : print("$name: $!\n");
}
open(my $dev, "<", "/proc/net/dev") or die "/proc/net/dev: $!\n";
my @names = sort map { /^\s*([^:\s]+):/ ? $1 : () } <$dev>;
print((grep { $_ ne "lo" } @names) ? "more than lo\n" : "interfaces: @names\n");`

// With real podman and runsc: a task under sandbox listens on 127.0.0.1 and
// ::1 and connects to them. With neither a tether nor a network word it has lo
// alone. With one of them it keeps the interface of its network too, which the
// flag network=none of runsc takes away. The row of the tether needs
// SEALAB_TEST_TETHER, as each test here does.
func TestATaskUnderSandboxHasALoopback(t *testing.T) {
	const connected = "127.0.0.1 connected\n::1 connected\n"
	for name, c := range map[string]struct {
		network string
		tethers []string
		want    string
	}{
		"neither":        {want: connected + "interfaces: lo\n"},
		"a network word": {network: "pasta", want: connected + "more than lo\n"},
		"a tether":       {tethers: []string{quietTether}, want: connected + "more than lo\n"},
	} {
		t.Run(name, func(t *testing.T) {
			e := testSandbox(t)
			ev, out := e.runForOutput(t, StartInput{Image: testImage, Sandbox: true, Network: c.network, Tethers: c.tethers, Args: []string{"perl", "-e", loopbackProbe}})
			if ev.ExitCode == nil || *ev.ExitCode != 0 || out != c.want {
				t.Errorf("the task ended %+v and printed %q, want %q", ev, out, c.want)
			}
		})
	}
}

// With real podman and runsc: a task under sandbox connects to the socket of
// its realm directory, which a process of the host holds.
func TestCoreATaskUnderSandboxConnectsToItsSocket(t *testing.T) {
	e := testSandbox(t)
	cursor := e.cursor(t)
	id := e.newRun(t)
	ln, err := net.Listen("unix", filepath.Join(e.realms, id, "sealab.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Write([]byte("from the host\n"))
			c.Close()
		}
	}()
	const script = `use IO::Socket::UNIX; my $s = IO::Socket::UNIX->new(Peer => "/run/sealab/sealab.sock") or die "connect: $!\n"; print scalar <$s>;`
	e.start(t, StartInput{ID: id, Image: testImage, Sandbox: true, ProcessesMax: MinSandboxProcesses, Args: []string{"perl", "-e", script}})
	ev, _ := e.waitEnd(t, cursor, id)
	out := string(e.outputOf(t, id))
	if ev.ExitCode == nil || *ev.ExitCode != 0 || out != "from the host\n" {
		t.Errorf("the task ended %+v and printed %q; its log: %s", ev, out, e.streamOf(t, id, StreamStderr))
	}
	e.stop(t, id)
}
