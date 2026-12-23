package service

import (
	"flag"
	"io"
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
