package main

import (
	"io"
	"strings"
	"testing"
)

func TestARelativeUpstreamAndAKeyAreRefused(t *testing.T) {
	for _, args := range [][]string{
		{"--name", "main.llama", "--upstream", "upstream.sock"},
		{"--name", "main.llama", "--key", "/tmp/key"},
		{"--name", "main.llama", "--server", "llama-server"},
		{"--name", "main.llama", "--", "--model", "m.gguf"},
		{"--upstream", "/tmp/x/upstream.sock"},
		{"--upstream", "/tmp/x/upstream.sock"},
	} {
		var stderr strings.Builder
		if code := run(args, io.Discard, &stderr); code != 1 {
			t.Errorf("%q: exit %d, stderr %q; want 1", args, code, stderr.String())
		}
	}
}

func TestASocketFlagWithoutAServerOrAValueIsRefused(t *testing.T) {
	for _, more := range [][]string{
		{"--server-socket-flag", "--unix-socket"},
		{"--server-socket-flag", "--host"},
		{"--server", "/missing/llama-server", "--server-socket-flag="},
	} {
		args := append([]string{"--name", "main.llama"}, more...)
		var stderr strings.Builder
		want := "it needs --server and a value with --server-socket-flag"
		if code := run(args, io.Discard, &stderr); code != 1 || !strings.Contains(stderr.String(), want) {
			t.Errorf("%q: exit %d, stderr %q; want 1 and %q", args, code, stderr.String(), want)
		}
	}
}
