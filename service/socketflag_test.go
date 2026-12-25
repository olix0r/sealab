package service

import (
	"flag"
	"io"
	"net"
	"os"
	"strings"
	"testing"
)

// A given --socket must be an absolute path, and an empty one is a fault of a
// unit. Without the flag the program serves only where a daemon's task has the
// serve directory.
func TestCheckSocketFlagTellsAUnitFromADaemonsTask(t *testing.T) {
	_, err := os.Stat(ServeDir)
	inTask := err == nil
	for _, c := range []struct {
		name string
		args []string
		want string
	}{
		{"jev", []string{"--socket", "/s/x.sock"}, ""},
		{"jev", []string{"--socket", ""}, "--socket needs an absolute path"},
		{"jev", []string{"--socket", "x.sock"}, "--socket needs an absolute path"},
		{"no name", nil, "is not a service name"},
		{"jev", nil, "without --socket"},
	} {
		fs := flag.NewFlagSet("x", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		socket := fs.String("socket", "", "")
		if err := fs.Parse(c.args); err != nil {
			t.Fatal(err)
		}
		if inTask && c.want == "without --socket" {
			c.want = ""
		}
		err := CheckSocketFlag(fs, c.name, *socket)
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s %q: %v, want %q", c.name, c.args, err, c.want)
		}
	}
}

// A task serves a label, and its program takes one as --name.
func TestATaskServesALabel(t *testing.T) {
	ln, err := ListenNamed(t.TempDir(), "apple-press")
	if err != nil {
		t.Fatal(err)
	}
	if got := ln.Addr().(*net.UnixAddr).Name; !strings.HasSuffix(got, "/apple-press.sock") {
		t.Errorf("the socket is %s", got)
	}
	ln.Close()
	fs := flag.NewFlagSet("x", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	if err := CheckSocketFlag(fs, "apple-press", ""); err != nil && strings.Contains(err.Error(), "service name") {
		t.Errorf("--name apple-press: %v", err)
	}
	// Each refusal states both forms.
	if _, err := ListenNamed(t.TempDir(), "a-"); err == nil || !strings.Contains(err.Error(), ServedNameForm) {
		t.Errorf("ListenNamed of a- answers %v", err)
	}
	if err := CheckSocketFlag(fs, "a-", ""); err == nil || !strings.Contains(err.Error(), ServedNameForm) {
		t.Errorf("--name a- answers %v", err)
	}
}
