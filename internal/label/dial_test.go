package label

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The names of the system's are no key service, but for the two of the
// telemetry service: the rule of a name of a service of the host.
func TestTheNameOfAKeyServiceIsANameOfAServiceOfTheHost(t *testing.T) {
	for name, want := range map[string]bool{
		"bsky.read": true, "a": true, strings.Repeat("a", 48): true,
		"sealab.telemetry.write": true, "sealab.telemetry.read": true,
		"": false, "a b": false, "a/b": false, "bsky.": false, strings.Repeat("a", 49): false,
		"sealab": false, "sealabx": false, "Sealab.realm": false, "sealab.task": false, "Sealab.telemetry.read": false,
	} {
		if got := validHostName(name); got != want {
			t.Errorf("validHostName(%q) is %v, want %v", name, got, want)
		}
	}
}

// listen serves a socket at path, which a connect reaches.
func listen(t *testing.T, path string) {
	t.Helper()
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
}

// The dial of the key service follows no link below the directory of the
// services: whoever owns a directory there must not lead it to another socket.
func TestTheDialOfTheKeyServiceFollowsNoLink(t *testing.T) {
	// A socket path is short, so the directory is not of t.TempDir.
	root, err := os.MkdirTemp("", "ld")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	services := filepath.Join(root, "s")
	for _, dir := range []string{"s", "s/up", "s/down", "s/link", "s/file", "other"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	listen(t, filepath.Join(services, "up", "service.sock"))
	other := filepath.Join(root, "other", "service.sock")
	listen(t, other)
	for link, to := range map[string]string{
		filepath.Join(services, "link", "service.sock"): other,
		filepath.Join(services, "dirlink"):              filepath.Dir(other),
		filepath.Join(root, "rootlink"):                 services,
	} {
		if err := os.Symlink(to, link); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(services, "file", "service.sock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := dialService(context.Background(), services, "up")
	if err != nil {
		t.Fatalf("a service that is up: %v", err)
	}
	c.Close()
	const absent, down = "the host has no service of this name", "the service has no socket"
	for _, x := range []struct{ dir, name, want string }{
		{services, "none", absent},
		{services, "down", down},
		{services, "link", absent},
		{services, "file", absent},
		{services, "dirlink", absent},
		{filepath.Join(root, "rootlink"), "up", "not a directory"},
	} {
		c, err := dialService(context.Background(), x.dir, x.name)
		if err == nil {
			c.Close()
		}
		if err == nil || !strings.Contains(err.Error(), x.want) {
			t.Errorf("%s in %s: the error is %v, want %q", x.name, x.dir, err, x.want)
		}
	}
}

// A service's program owns its directory. A link that it puts at its socket's
// path after the check does not move the connect.
func TestTheDialOfTheKeyServiceConnectsToTheSocketThatItChecked(t *testing.T) {
	root, err := os.MkdirTemp("", "ld")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	if err := os.Mkdir(filepath.Join(root, "up"), 0o700); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(root, "up", "service.sock")
	listen(t, sock)
	other := filepath.Join(root, "other.sock")
	ol, err := net.Listen("unix", other)
	if err != nil {
		t.Fatal(err)
	}
	defer ol.Close()
	afterCheck = func() {
		os.Rename(sock, sock+".old")
		os.Symlink(other, sock)
	}
	defer func() { afterCheck = nil }()
	c, err := dialService(context.Background(), root, "up")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	// The listener of the checked socket keeps its first path as its address.
	if got := c.RemoteAddr().String(); got != sock {
		t.Errorf("the connect went to %s, want the socket that was checked", got)
	}
}
