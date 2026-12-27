package main

import (
	"io"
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
