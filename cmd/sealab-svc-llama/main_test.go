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

func TestTheHelpNamesTheUpstreamAndNoKey(t *testing.T) {
	var stdout, stderr strings.Builder
	if code := run([]string{"--help"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
	for _, want := range []string{"usage: sealab-svc-llama", "-upstream", "upstream.sock", "-server", "-max-calls-per-realm"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("the help lacks %q: %s", want, stdout.String())
		}
	}
	for _, not := range []string{"-key", "insecure-upstream"} {
		if strings.Contains(stdout.String(), not) {
			t.Errorf("the help names %q: %s", not, stdout.String())
		}
	}
}
