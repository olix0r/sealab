package main

import (
	"io"
	"path/filepath"
	"strings"
	"testing"
)

func TestARelativeUpstreamAndAKeyAreRefused(t *testing.T) {
	for _, args := range [][]string{
		{"--name", "main.llama", "--socket", "/tmp/x/llama.sock", "--upstream", "upstream.sock"},
		{"--name", "main.llama", "--socket", "/tmp/x/llama.sock", "--key", "/tmp/key"},
		{"--name", "main.llama", "--socket", "/tmp/x/llama.sock", "--server", "llama-server"},
		{"--name", "main.llama", "--socket", "/tmp/x/llama.sock", "--", "--model", "m.gguf"},
		{"--name", "main.llama", "--socket", "x.sock"},
		{"--name", "main.llama"},
	} {
		var stderr strings.Builder
		if code := run(args, io.Discard, &stderr); code != 1 {
			t.Errorf("%q: exit %d, stderr %q; want 1", args, code, stderr.String())
		}
	}
}

func TestASocketFlagWithoutAServerOrAValueIsRefused(t *testing.T) {
	// The directory of the socket is missing: a service that accepts the
	// arguments ends at its bind, and does not serve.
	sock := filepath.Join(t.TempDir(), "missing", "llama.sock")
	for _, more := range [][]string{
		{"--server-socket-flag", "--unix-socket"},
		{"--server-socket-flag", "--host"},
		{"--server", "/missing/llama-server", "--server-socket-flag="},
	} {
		args := append([]string{"--name", "main.llama", "--socket", sock}, more...)
		var stderr strings.Builder
		want := "it needs --server and a value with --server-socket-flag"
		if code := run(args, io.Discard, &stderr); code != 1 || !strings.Contains(stderr.String(), want) {
			t.Errorf("%q: exit %d, stderr %q; want 1 and %q", args, code, stderr.String(), want)
		}
	}
}
