package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTheServiceNeedsItsFlags(t *testing.T) {
	dir := t.TempDir()
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--name", "atrt"}, "--name and --state"},
		{[]string{"--state", dir}, "--name and --state"},
		{[]string{"--name", "atrt", "--state", dir, "more"}, "no argument"},
		{[]string{"--name", "a/b", "--state", dir}, "not a service name"},
		{[]string{"--name", "atrt", "--state", "d"}, "absolute --state"},
	} {
		var stderr strings.Builder
		if code := run(c.args, io.Discard, &stderr); code != 1 || !strings.Contains(stderr.String(), c.want) {
			t.Errorf("%v: exit %d, stderr %q", c.args, code, stderr.String())
		}
	}
}

func TestTheHelpNamesTheFlags(t *testing.T) {
	var stdout strings.Builder
	if code := run([]string{"--help"}, &stdout, io.Discard); code != 0 || !strings.Contains(stdout.String(), "usage: sealab-svc-items --name NAME --state DIR") || !strings.Contains(stdout.String(), "items.json") {
		t.Errorf("exit %d, %q", code, stdout.String())
	}
}

func TestAFileThatDoesNotParseEndsTheProgramWithOneLine(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "items.json")
	if err := os.WriteFile(path, []byte("MARKER\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	code := run([]string{"--name", "atrt", "--state", dir}, io.Discard, &stderr)
	if s := stderr.String(); code != 1 || strings.Count(s, "\n") != 1 || !strings.HasPrefix(s, "sealab-svc-items: ") || !strings.Contains(s, path) || strings.Contains(s, "MARKER") {
		t.Errorf("exit %d, stderr %q", code, s)
	}
	if now, _ := os.ReadFile(path); string(now) != "MARKER\n" {
		t.Errorf("the file changed: %q", now)
	}
}
