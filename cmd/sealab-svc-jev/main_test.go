package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTheInstanceRefusesToStartWithAKeyFileThatOthersCanRead(t *testing.T) {
	const key = "tsk-madeup-key-0000"
	dir, err := os.MkdirTemp(t.TempDir(), "key")
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "main.key")
	if err := os.WriteFile(p, []byte(key+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	code := run([]string{"--name", "main.jev", "--key", p}, io.Discard, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "0644") || strings.Contains(stderr.String(), key) {
		t.Fatalf("exit %d, stderr %q; want 1 and a message that names the mode and not the key", code, stderr.String())
	}
}

// The program serves a name of its daemon alone, and takes no path of a socket.
func TestTheInstanceNeedsItsNameAndItsKey(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--name", "jev", "--key", "/nokey", "--socket", "/a.sock"}, "flag provided but not defined: -socket"},
		{[]string{"--name", "no name", "--key", "/nokey"}, "is not a service name"},
		{[]string{"--name", "jev"}, "it needs --name and --key"},
	} {
		var stderr strings.Builder
		if code := run(c.args, io.Discard, &stderr); code != 1 || !strings.Contains(stderr.String(), c.want) {
			t.Errorf("%q: exit %d, stderr %q; want 1 and %q", c.args, code, stderr.String(), c.want)
		}
	}
}
