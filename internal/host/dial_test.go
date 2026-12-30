package host

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// listen serves a socket at path that writes its name to each connection, and
// counts the connections.
func listen(t *testing.T, path, says string) *int {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	n := new(int)
	done := make(chan struct{})
	t.Cleanup(func() { ln.Close(); <-done })
	go func() {
		defer close(done)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			*n++
			io.WriteString(c, says)
			c.Close()
		}
	}()
	return n
}

// serveTree makes root/realms/id/serve with a world-writable socket
// root/realms/id/serve/a.sock that says "opened", and returns root and the
// path of the socket.
func serveTree(t *testing.T) (root, sock string) {
	t.Helper()
	root, err := os.MkdirTemp("", "d")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	sock = filepath.Join(root, "realms", "id", "serve", "a.sock")
	listen(t, sock, "opened")
	if err := os.Chmod(sock, 0o666); err != nil {
		t.Fatal(err)
	}
	return root, sock
}

func dialBelow(t *testing.T, root string, parts ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := DialBelow(ctx, root, parts...)
	if err != nil {
		return "", err
	}
	defer c.Close()
	b, err := io.ReadAll(c)
	return string(b), err
}

func TestDialBelowConnectsToASocketOfMode0666(t *testing.T) {
	root, _ := serveTree(t)
	got, err := dialBelow(t, root, "realms", "id", "serve", "a.sock")
	if err != nil || got != "opened" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestDialBelowRefusesWhatIsNoSocketOfMode0666(t *testing.T) {
	parts := []string{"realms", "id", "serve", "a.sock"}
	for _, mode := range []os.FileMode{0o755, 0o600, 0o777, 0o660} {
		t.Run(fmt.Sprintf("mode %o", mode), func(t *testing.T) {
			root, sock := serveTree(t)
			if err := os.Chmod(sock, mode); err != nil {
				t.Fatal(err)
			}
			if got, err := dialBelow(t, root, parts...); err == nil {
				t.Fatalf("connected, read %q", got)
			}
		})
	}
	others := map[string]func(t *testing.T, root, sock string){
		"link": func(t *testing.T, root, sock string) {
			if err := os.Rename(sock, sock+".moved"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(sock+".moved", sock); err != nil {
				t.Fatal(err)
			}
		},
		"fifo": func(t *testing.T, root, sock string) {
			os.Remove(sock)
			if err := syscall.Mkfifo(sock, 0o666); err != nil {
				t.Fatal(err)
			}
			os.Chmod(sock, 0o666)
		},
		"directory": func(t *testing.T, root, sock string) {
			os.Remove(sock)
			if err := os.Mkdir(sock, 0o777); err != nil {
				t.Fatal(err)
			}
			os.Chmod(sock, 0o666)
		},
		"file": func(t *testing.T, root, sock string) {
			os.Remove(sock)
			if err := os.WriteFile(sock, nil, 0o666); err != nil {
				t.Fatal(err)
			}
			os.Chmod(sock, 0o666)
		},
		"absent": func(t *testing.T, root, sock string) { os.Remove(sock) },
	}
	for name, make := range others {
		t.Run(name, func(t *testing.T) {
			root, sock := serveTree(t)
			make(t, root, sock)
			if got, err := dialBelow(t, root, parts...); err == nil {
				t.Fatalf("connected, read %q", got)
			}
		})
	}
}

func TestDialBelowRefusesALinkOrAFileAtAnyOtherPart(t *testing.T) {
	parts := []string{"realms", "id", "serve", "a.sock"}
	for i := range 3 {
		path := "/" + filepath.Join(parts[:i+1]...)
		for _, kind := range []string{"link", "file"} {
			t.Run(fmt.Sprintf("%s at %s", kind, parts[i]), func(t *testing.T) {
				root, _ := serveTree(t)
				at := root + path
				if kind == "link" {
					if err := os.Rename(at, at+".moved"); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(at+".moved", at); err != nil {
						t.Fatal(err)
					}
				} else {
					if err := os.RemoveAll(at); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(at, nil, 0o666); err != nil {
						t.Fatal(err)
					}
				}
				if got, err := dialBelow(t, root, parts...); err == nil {
					t.Fatalf("connected, read %q", got)
				}
			})
		}
	}
}

func TestDialBelowRefusesALinkAtTheRoot(t *testing.T) {
	root, _ := serveTree(t)
	link := root + ".link"
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(link) })
	if got, err := dialBelow(t, link, "realms", "id", "serve", "a.sock"); err == nil {
		t.Fatalf("connected, read %q", got)
	}
}

func TestDialBelowRefusesAPartThatLeavesTheDirectory(t *testing.T) {
	root, _ := serveTree(t)
	for _, p := range []string{"", "..", "a/b"} {
		if _, err := dialBelow(t, root, "realms", p, "serve", "a.sock"); err == nil {
			t.Fatalf("part %q was taken", p)
		}
	}
	if _, err := dialBelow(t, root); err == nil {
		t.Fatal("no part was taken")
	}
}

func TestASwapBetweenTheCheckAndTheConnectOfDialBelowDoesNotRedirectTheConnect(t *testing.T) {
	root, sock := serveTree(t)
	elsewhere, err := os.MkdirTemp("", "e")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(elsewhere) })
	other := filepath.Join(elsewhere, "other.sock")
	listen(t, other, "other")
	swapped := false
	afterWalk = func() {
		swapped = true
		if err := os.Rename(sock, sock+".moved"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(other, sock); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { afterWalk = nil })
	got, err := dialBelow(t, root, "realms", "id", "serve", "a.sock")
	if !swapped {
		t.Fatal("the hook did not run between the check and the connect")
	}
	if err != nil || got != "opened" {
		t.Fatalf("the connect reached %q, %v, want the socket that the check opened", got, err)
	}
}

// DialPacketBelow connects to a SOCK_SEQPACKET socket, which a delivery of
// connect/v1 takes, and refuses a stream socket.
func TestTheDialOfADeliveryTakesASeqpacketSocket(t *testing.T) {
	root := t.TempDir()
	for _, network := range []string{"unixpacket", "unix"} {
		path := filepath.Join(root, network)
		ln, err := net.Listen(network, path)
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		if err := os.Chmod(path, 0o666); err != nil {
			t.Fatal(err)
		}
		c, err := DialPacketBelow(context.Background(), root, network)
		if (err == nil) != (network == "unixpacket") {
			t.Errorf("the dial of a socket of %s gives the error %v", network, err)
		}
		if err == nil {
			c.Close()
		}
	}
}
