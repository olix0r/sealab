package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"
)

// servicesDir makes a directory of services that is short enough for a
// socket below it to bind, and opens it.
func servicesDir(t *testing.T) *Dir {
	t.Helper()
	base, err := os.MkdirTemp("", "hd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	p := filepath.Join(base, "services")
	if err := os.Mkdir(p, 0o755); err != nil {
		t.Fatal(err)
	}
	d, err := OpenDir(p)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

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

// reads dials name in d and returns what the service says.
func reads(t *testing.T, d *Dir, name string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := d.Dial(ctx, name)
	if err != nil {
		return "", err
	}
	defer c.Close()
	b, err := io.ReadAll(c)
	return string(b), err
}

func names(t *testing.T, d *Dir) []string {
	t.Helper()
	n, err := d.Names()
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestOpenDirTakesADirectoryAndSetsItsMode(t *testing.T) {
	d := servicesDir(t)
	if info, err := os.Stat(d.Path()); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("the directory of the services: %v, %v", info.Mode(), err)
	}
	base := t.TempDir()
	os.WriteFile(filepath.Join(base, "file"), nil, 0o600)
	os.Symlink(d.Path(), filepath.Join(base, "link"))
	for _, p := range []string{"relative", filepath.Join(base, "absent"), filepath.Join(base, "file"), filepath.Join(base, "link"), base + "/./x/..", d.Path() + "/"} {
		if _, err := OpenDir(p); err == nil {
			t.Errorf("OpenDir took %s", p)
		}
	}
}

// A service is a directory of its name with its socket in it. The Linker
// keeps nothing of the directory: what it holds now is what a listing and a
// call see.
func TestAServiceIsADirectoryWithItsSocket(t *testing.T) {
	d := servicesDir(t)
	if got := names(t, d); len(got) != 0 {
		t.Fatalf("an empty directory lists %v", got)
	}
	listen(t, filepath.Join(d.Path(), "main.anthropic", SocketName), "main")
	listen(t, filepath.Join(d.Path(), "team.other", SocketName), "team")
	if got := names(t, d); !slices.Equal(got, []string{"main.anthropic", "team.other"}) {
		t.Fatalf("the listing is %v", got)
	}
	if got, err := reads(t, d, "main.anthropic"); err != nil || got != "main" {
		t.Fatalf("a call of main.anthropic reached %q, %v", got, err)
	}
	if !d.Has("team.other") || d.Has("absent") {
		t.Fatal("Has does not say what the directory holds")
	}
}

// A directory with no socket is a service that is down: it is listed, and a
// call cannot reach it. A socket that comes reaches it at once, and one that
// goes is gone at once.
func TestAServiceComesGoesAndReturns(t *testing.T) {
	d := servicesDir(t)
	if err := os.Mkdir(filepath.Join(d.Path(), "a"), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := names(t, d); !slices.Equal(got, []string{"a"}) {
		t.Fatalf("a directory with no socket lists %v", got)
	}
	if _, err := reads(t, d, "a"); err == nil {
		t.Fatal("a call of a service with no socket passed")
	}
	sock := filepath.Join(d.Path(), "a", SocketName)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			io.WriteString(c, "first")
			c.Close()
		}
	}()
	if got, err := reads(t, d, "a"); err != nil || got != "first" {
		t.Fatalf("the service that came answered %q, %v", got, err)
	}
	ln.Close() // A listener of Go removes its socket.
	if _, err := reads(t, d, "a"); err == nil {
		t.Fatal("a call of a service whose socket went passed")
	}
	listen(t, sock, "second")
	if got, err := reads(t, d, "a"); err != nil || got != "second" {
		t.Fatalf("the service that returned answered %q, %v", got, err)
	}
	os.Remove(sock)
	os.Remove(filepath.Join(d.Path(), "a"))
	if got := names(t, d); len(got) != 0 || d.Has("a") {
		t.Fatalf("after its directory went the listing is %v", got)
	}
}

// Only a socket in a directory of a service's name is a service. Nothing
// else at either path is one, and no link is followed out of the directory,
// whether the link is the directory or the socket.
func TestWhatIsNoService(t *testing.T) {
	d := servicesDir(t)
	elsewhere, err := os.MkdirTemp("", "hx")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(elsewhere) })
	outside := listen(t, filepath.Join(elsewhere, "o", SocketName), "outside")
	at := func(parts ...string) string { return filepath.Join(append([]string{d.Path()}, parts...)...) }

	// A regular file, a FIFO, a directory and a link at the socket's path.
	os.Mkdir(at("file"), 0o700)
	os.WriteFile(at("file", SocketName), nil, 0o600)
	os.Mkdir(at("fifo"), 0o700)
	if err := syscall.Mkfifo(at("fifo", SocketName), 0o600); err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(at("dir", SocketName), 0o700)
	os.Mkdir(at("linked"), 0o700)
	os.Symlink(filepath.Join(elsewhere, "o", SocketName), at("linked", SocketName))
	// A link in place of the directory, and a file in its place.
	os.Symlink(filepath.Join(elsewhere, "o"), at("alias"))
	os.WriteFile(at("plain"), nil, 0o600)
	// Names that are no service's, each with a socket that answers.
	not := []string{"sealab.runner.Write", "Sealab.runner.Write", "sealab.linker.Realm", "sealab.runner.Read", "sealabx", "bad-name", ".hidden", "1a"}
	for _, n := range not {
		listen(t, filepath.Join(d.Path(), n, SocketName), n)
	}
	if got := names(t, d); len(got) != 0 {
		t.Fatalf("the listing is %v", got)
	}
	for _, n := range append([]string{"file", "fifo", "dir", "linked", "alias", "plain"}, not...) {
		if d.Has(n) {
			t.Errorf("Has(%q)", n)
		}
		done := make(chan error, 1)
		go func() { _, err := reads(t, d, n); done <- err }()
		select {
		case err := <-done:
			if err == nil {
				t.Errorf("a call of %q passed", n)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("a call of %q blocks", n)
		}
	}
	if *outside != 0 {
		t.Fatalf("a link led a call out of the directory %d times", *outside)
	}
}

// A listing reads a bounded number of entries. Above the bound it lists no
// service and says why, and a call by name still reaches its service.
func TestAListingReadsABoundedNumberOfEntries(t *testing.T) {
	d := servicesDir(t)
	listen(t, filepath.Join(d.Path(), "a", SocketName), "a")
	for i := 1; i < MaxEntries; i++ {
		os.WriteFile(filepath.Join(d.Path(), fmt.Sprintf("f%d", i)), nil, 0o600)
	}
	if got := names(t, d); !slices.Equal(got, []string{"a"}) {
		t.Fatalf("at the bound the listing is %v", got)
	}
	os.WriteFile(filepath.Join(d.Path(), "one-more"), nil, 0o600)
	got, err := d.Names()
	if !errors.Is(err, ErrTooMany) || len(got) != 0 {
		t.Fatalf("above the bound: %v, %v", got, err)
	}
	if got, err := reads(t, d, "a"); err != nil || got != "a" {
		t.Fatalf("above the bound a call answered %q, %v", got, err)
	}
}

// A program owns its own directory, and can swap what is at its socket's path
// between the probe and the connect of a Dial: a link to another socket, such
// as the Runner's, or a socket of its own. The connect reaches the socket
// that the probe opened, wherever it is then.
func TestASwapBetweenTheProbeAndTheConnectDoesNotRedirectTheConnect(t *testing.T) {
	for _, swap := range []string{"link", "socket"} {
		t.Run(swap, func(t *testing.T) {
			d := servicesDir(t)
			sock := filepath.Join(d.Path(), "a", SocketName)
			listen(t, sock, "opened")
			elsewhere, err := os.MkdirTemp("", "dpx-fixb")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.RemoveAll(elsewhere) })
			other := filepath.Join(elsewhere, "other.sock")
			listen(t, other, "other")
			swapped := false
			afterProbe = func(name string) {
				if name != "a" {
					return
				}
				swapped = true
				if err := os.Rename(sock, filepath.Join(d.Path(), "a", "moved.sock")); err != nil {
					t.Fatal(err)
				}
				if swap == "link" {
					if err := os.Symlink(other, sock); err != nil {
						t.Fatal(err)
					}
				} else {
					listen(t, sock, "other")
				}
			}
			t.Cleanup(func() { afterProbe = nil })
			got, err := reads(t, d, "a")
			if !swapped {
				t.Fatal("the hook did not run between the probe and the connect")
			}
			if err != nil || got != "opened" {
				t.Fatalf("the connect reached %q, %v, want the socket that the probe opened", got, err)
			}
			// A connect by the path would have reached the other socket.
			c, err := net.Dial("unix", sock)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if b, _ := io.ReadAll(c); string(b) != "other" {
				t.Fatalf("the path leads to %q after the swap", b)
			}
		})
	}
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

// DialPacket and DialPacketBelow connect to a SOCK_SEQPACKET socket, which a
// delivery of connect/v1 takes, and refuse a stream socket.
func TestTheDialsOfADeliveryTakeASeqpacketSocket(t *testing.T) {
	root := t.TempDir()
	d, err := OpenDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for name, network := range map[string]string{"packet": "unixpacket", "stream": "unix"} {
		if err := os.Mkdir(filepath.Join(root, name), 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(root, name, SocketName)
		ln, err := net.Listen(network, path)
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		if err := os.Chmod(path, 0o666); err != nil {
			t.Fatal(err)
		}
		for how, dial := range map[string]func() (net.Conn, error){
			"DialPacket":      func() (net.Conn, error) { return d.DialPacket(context.Background(), name) },
			"DialPacketBelow": func() (net.Conn, error) { return DialPacketBelow(context.Background(), root, name, SocketName) },
		} {
			c, err := dial()
			if network == "unix" {
				if err == nil {
					t.Errorf("%s of a stream socket connects", how)
					c.Close()
				}
				continue
			}
			if err != nil {
				t.Errorf("%s: %v", how, err)
				continue
			}
			if got := c.RemoteAddr().Network(); got != "unixpacket" {
				t.Errorf("%s gives a connection of %s", how, got)
			}
			c.Close()
		}
	}
}
