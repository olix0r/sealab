package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTheInstanceRefusesToStartWithAKeyFileThatOthersCanRead(t *testing.T) {
	const key = "tml-madeup-key-0000"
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
	code := run([]string{"--name", "main.tinker", "--socket", sock, "--key", p}, io.Discard, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "0644") || strings.Contains(stderr.String(), key) {
		t.Fatalf("exit %d, stderr %q; want 1 and a message that names the mode and not the key", code, stderr.String())
	}
}

func TestTheHelpNamesTheBinaryTheKeyAndTheOrigin(t *testing.T) {
	var stdout, stderr strings.Builder
	if code := run([]string{"--help"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
	for _, want := range []string{"usage: sealab-svc-tinker", "-key", "-insecure-upstream", "https://tinker.thinkingmachines.dev", "main.tinker"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("the help lacks %q: %s", want, stdout.String())
		}
	}
}
