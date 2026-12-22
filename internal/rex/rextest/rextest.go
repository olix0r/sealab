// Package rextest is a stand-in for the program rex, for tests. It never
// reaches a real Rex.
package rextest

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Stub is a directory that holds a program named rex.
type Stub struct {
	// Dir is the directory to put on the path.
	Dir string
	t   testing.TB
}

// script records each call, under its name only when it is whole, because a
// test reads the calls while they come. It then runs the file behave of the
// directory, as it was before the record, when there is one: a test that sees
// the call may replace the file for the next one. The default answers a call of split or run with
// an object that holds a new pane, and any other call with nothing.
const script = `#!/bin/sh
d=%q
n=$(cat "$d/count" 2>/dev/null || echo 0)
n=$((n+1))
echo $n > "$d/count"
[ ! -f "$d/behave" ] || cp "$d/behave" "$d/behave.$n"
for a in "$@"; do printf '%%s\0' "$a"; done > "$d/part.$n"
mv "$d/part.$n" "$d/call.$n"
if [ -f "$d/behave.$n" ]; then . "$d/behave.$n"; fi
case "$1" in
split|run) printf '{"block_ids":["block:00000000-0000-0000-0000-%%012d"],"other":1}\n' $n ;;
esac
`

// New makes a stub in a directory of the test. behave is shell that runs
// at each call, with the arguments of the call and its number n, before the
// default answer; it may print and exit.
func New(t testing.TB, behave string) *Stub {
	t.Helper()
	s := &Stub{Dir: t.TempDir(), t: t}
	if err := os.WriteFile(filepath.Join(s.Dir, "rex"), []byte(fmt.Sprintf(script, s.Dir)), 0o755); err != nil {
		t.Fatal(err)
	}
	s.Behave(behave)
	return s
}

// Behave replaces the shell that runs at each call that Calls does not give yet.
func (s *Stub) Behave(behave string) {
	s.t.Helper()
	if err := os.WriteFile(filepath.Join(s.Dir, "behave"), []byte(behave), 0o644); err != nil {
		s.t.Fatal(err)
	}
}

// Calls returns the arguments of each call, whole, in order.
func (s *Stub) Calls() [][]string {
	var out [][]string
	for n := 1; ; n++ {
		b, err := os.ReadFile(filepath.Join(s.Dir, fmt.Sprintf("call.%d", n)))
		if err != nil {
			return out
		}
		out = append(out, strings.Split(strings.TrimSuffix(string(b), "\x00"), "\x00"))
	}
}

// Getenv gives the environment of a pane of Rex: the pane block, and the
// stub's directory as the path.
func (s *Stub) Getenv(block string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		switch k {
		case "REX_BLOCK":
			return block, block != ""
		case "PATH":
			return s.Dir, true
		}
		return "", false
	}
}
