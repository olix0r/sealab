package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/service"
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
	sock := filepath.Join(t.TempDir(), "inference.sock")
	code := run([]string{"--name", "main.jev", "--socket", sock, "--key", p}, io.Discard, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "0644") || strings.Contains(stderr.String(), key) {
		t.Fatalf("exit %d, stderr %q; want 1 and a message that names the mode and not the key", code, stderr.String())
	}
}

// Without --socket the program serves as a task of a daemon that serves a name,
// and an empty --socket is a fault of a unit.
func TestTheInstanceNeedsASocketOrAServeDirectory(t *testing.T) {
	if _, err := os.Stat(service.ServeDir); err == nil {
		t.Skip("this is a task that serves a name, so the program would serve without --socket")
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--name", "jev", "--key", "/nokey"}, "without --socket"},
		{[]string{"--name", "jev", "--key", "/nokey", "--socket", ""}, "--socket needs an absolute path"},
		{[]string{"--name", "jev", "--key", "/nokey", "--socket", "a.sock"}, "--socket needs an absolute path"},
		{[]string{"--name", "no name", "--key", "/nokey"}, "is not a service name"},
		{[]string{"--name", "jev"}, "it needs --name and --key"},
	} {
		var stderr strings.Builder
		if code := run(c.args, io.Discard, &stderr); code != 1 || !strings.Contains(stderr.String(), c.want) {
			t.Errorf("%q: exit %d, stderr %q; want 1 and %q", c.args, code, stderr.String(), c.want)
		}
	}
}

func TestTheHelpNamesTheBinaryTheKeyAndTheOrigin(t *testing.T) {
	var stdout, stderr strings.Builder
	if code := run([]string{"--help"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
	for _, want := range []string{"usage: sealab-svc-jev", "-key", "-insecure-upstream", "https://api.typesafe.ai", "main.jev"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("the help lacks %q: %s", want, stdout.String())
		}
	}
}
