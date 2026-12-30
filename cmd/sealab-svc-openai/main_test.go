package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTheInstanceRefusesToStartWithAKeyFileThatOthersCanRead(t *testing.T) {
	const key = "sk-test-not-a-key"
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
	code := run([]string{"--name", "main.openai", "--key", p}, io.Discard, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "0644") || strings.Contains(stderr.String(), key) {
		t.Fatalf("exit %d, stderr %q; want 1 and a message that names the mode and not the key", code, stderr.String())
	}
}

// The unit gives --key first, and the operator who adds --key to its Exec line
// gives the second: the program must take the last.
func TestTheLastKeyFlagHolds(t *testing.T) {
	dir, err := os.MkdirTemp(t.TempDir(), "key")
	if err != nil {
		t.Fatal(err)
	}
	login := filepath.Join(dir, "auth.json")
	if err := os.WriteFile(login, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(login, 0o644); err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	code := run([]string{"--name", "main.openai", "--key", filepath.Join(dir, "key"), "--key", login}, io.Discard, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "0644") {
		t.Fatalf("exit %d, stderr %q; want 1 and the mode of the file of the last --key", code, stderr.String())
	}
}
