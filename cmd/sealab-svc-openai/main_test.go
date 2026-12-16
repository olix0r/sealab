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
	sock := filepath.Join(t.TempDir(), "inference.sock")
	code := run([]string{"--name", "main.openai", "--socket", sock, "--key", p}, io.Discard, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "0644") || strings.Contains(stderr.String(), key) {
		t.Fatalf("exit %d, stderr %q; want 1 and a message that names the mode and not the key", code, stderr.String())
	}
	if _, err := os.Stat(sock); err == nil {
		t.Fatal("the refused instance made its socket")
	}
}

func TestTheHelpNamesTheBinaryAndTheFlagsOfTheProvider(t *testing.T) {
	var stdout, stderr strings.Builder
	if code := run([]string{"--help"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
	for _, want := range []string{"usage: sealab-svc-openai", "-key", "-kind", "account", "-insecure-upstream", "https://api.openai.com", "main.openai"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("the help lacks %q: %s", want, stdout.String())
		}
	}
	if strings.Contains(stdout.String(), "sk-ant") || strings.Contains(stdout.String(), "token of claude") {
		t.Errorf("the help names a kind of another provider: %s", stdout.String())
	}
}

func TestTheKindOfAnotherProviderIsRefused(t *testing.T) {
	var stderr strings.Builder
	code := run([]string{"--name", "main.openai", "--socket", "/tmp/x.sock", "--key", "/nonexistent/key", "--kind", "token"}, io.Discard, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "--kind auto, --kind key or --kind account") {
		t.Fatalf("exit %d, stderr %q; want 1 and the kinds that the service takes", code, stderr.String())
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
	sock := filepath.Join(t.TempDir(), "inference.sock")
	code := run([]string{"--name", "main.openai", "--socket", sock, "--key", filepath.Join(dir, "key"), "--key", login}, io.Discard, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "0644") {
		t.Fatalf("exit %d, stderr %q; want 1 and the mode of the file of the last --key", code, stderr.String())
	}
}
