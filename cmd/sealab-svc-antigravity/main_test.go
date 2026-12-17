package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTheInstanceRefusesToStartWithALoginFileThatOthersCanRead(t *testing.T) {
	const token = "ya29.madeup-access-token-0000"
	dir, err := os.MkdirTemp(t.TempDir(), "key")
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "auth.json")
	if err := os.WriteFile(p, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	sock := filepath.Join(t.TempDir(), "inference.sock")
	code := run([]string{"--name", "main.antigravity", "--socket", sock, "--key", p}, io.Discard, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "0644") || strings.Contains(stderr.String(), token) {
		t.Fatalf("exit %d, stderr %q; want 1 and a message that names the mode and not the token", code, stderr.String())
	}
	if _, err := os.Stat(sock); err == nil {
		t.Fatal("the refused instance made its socket")
	}
}

func TestTheHelpNamesTheBinaryAndHasNoKindOfCredential(t *testing.T) {
	var stdout, stderr strings.Builder
	if code := run([]string{"--help"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
	for _, want := range []string{"usage: sealab-svc-antigravity", "-key", "-insecure-upstream", "https://daily-cloudcode-pa.googleapis.com", "main.antigravity"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("the help lacks %q: %s", want, stdout.String())
		}
	}
	if strings.Contains(stdout.String(), "-kind") {
		t.Errorf("the help has a flag --kind: %s", stdout.String())
	}
}

func TestTheFlagKindIsRefused(t *testing.T) {
	var stderr strings.Builder
	code := run([]string{"--name", "main.antigravity", "--socket", "/tmp/x.sock", "--key", "/nonexistent/key", "--kind", "key"}, io.Discard, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "kind") {
		t.Fatalf("exit %d, stderr %q; want 1 and a refusal of the flag", code, stderr.String())
	}
}
