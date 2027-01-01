package service_test

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// runscSocket names the socket that TestAServerUnderRunscLeavesTheRefusalToTheLinker
// serves on, in the copy of the test binary that it starts under runsc.
const runscSocket = "SEALAB_TEST_RUNSC_SOCKET"

// With real podman and runsc: a server under gVisor refuses a connection, and
// the Linker, which this test stands in for, still answers the client on its own
// descriptor of it. Under the host's kernel a server that closes its descriptor
// first passes too, so the test needs runsc, and skips without it.
func TestAServerUnderRunscLeavesTheRefusalToTheLinker(t *testing.T) {
	if socket := os.Getenv(runscSocket); socket != "" {
		t.Fatal(service.ServeAt(context.Background(), socket, service.NewServer(http.NotFoundHandler()), "messages"))
	}
	runsc, err := exec.LookPath("runsc")
	if err != nil {
		t.Skip("runsc is missing: the server of the test runs under it")
	}
	podman, err := exec.LookPath("podman")
	if err != nil {
		t.Skip("podman is missing")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir, root := connectDir(t), t.TempDir()
	socket := filepath.Join(dir, "messages.sock")
	// The container has this host's programs and libraries, which the test
	// binary can need, and no image.
	args := []string{
		"--runtime=" + runsc, "--runtime-flag=ignore-cgroups", "--runtime-flag=host-uds=all",
		"run", "--rm", "--name=sealab-test-refusal-" + filepath.Base(dir), "--network=none",
		"--env=" + runscSocket + "=" + socket, "--volume=" + dir + ":" + dir, "--volume=" + self + ":/server:ro",
	}
	for _, path := range []string{"/nix/store", "/usr", "/lib", "/lib64"} {
		if _, err := os.Stat(path); err == nil {
			args = append(args, "--volume="+path+":"+path+":ro")
		}
	}
	args = append(args, "--rootfs", root, "/server", "-test.run=^"+t.Name()+"$")
	var log bytes.Buffer
	server := exec.Command(podman, args...)
	server.Stdout, server.Stderr = &log, &log
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- server.Wait() }()
	t.Cleanup(func() {
		exec.Command(podman, "rm", "--force", "--time=0", "sealab-test-refusal-"+filepath.Base(dir)).Run()
		server.Process.Kill()
		<-ended
	})
	for end := time.Now().Add(time.Minute); ; time.Sleep(100 * time.Millisecond) {
		if _, err := os.Stat(socket); err == nil {
			break
		}
		select {
		case err := <-ended:
			ended <- err
			t.Fatalf("the server under runsc ended: %v\n%s", err, log.Bytes())
		default:
		}
		if time.Now().After(end) {
			t.Fatal("the server under runsc does not listen")
		}
	}

	client, given := servicetest.Pair(t)
	// The Linker keeps a descriptor of its own of the connection.
	kept, err := syscall.Dup(given)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(kept), "linker")
	defer f.Close()
	linker, err := net.FileConn(f)
	if err != nil {
		t.Fatal(err)
	}
	defer linker.Close()
	d := servicetest.Delivery{Caller: "/a", Name: "other"}
	delivery := servicetest.Send(t, socket, d.Message(), given)
	refusal(t, servicetest.Reply(t, delivery))
	// A server that closed before its REFUSE has done so by now.
	const answer = "the answer of the Linker"
	if _, err := io.WriteString(linker, answer); err != nil {
		t.Fatalf("after REFUSE the Linker cannot write to the client: %v", err)
	}
	client.SetReadDeadline(time.Now().Add(5 * time.Second))
	got := make([]byte, len(answer))
	if _, err := io.ReadFull(client, got); err != nil || string(got) != answer {
		t.Errorf("the client reads %q and %v, want %q", got, err, answer)
	}
}
