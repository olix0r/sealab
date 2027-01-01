package cli

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// The commands of CHANGES.md, "sealab's tools look at new names of services",
// on a Linker with a telemetry service: the root's bind of /s/telemetry, and
// NEW=SOURCE beside OLD=SOURCE in a realm and in one below it.
func TestTheCommandsThatBindTheNewNames(t *testing.T) {
	dl := newDirLinker(t)
	run := func(args ...string) {
		t.Helper()
		if code, out, errb := runAt(dl.root, args...); code != 0 {
			t.Fatalf("%v: exit %d: %s%s", args, code, out, errb)
		}
	}
	run("realm", "new", "team", "--bind", "/telemetry/write", "--bind", "/telemetry/read")
	run("realm", "new", "team/sub", "--bind", "/telemetry/write")
	// A realm that holds a set binds the job from the intake in it.
	run("realm", "new", "old", "--bind", "/telemetry")
	run("realm", "new", "all", "--bind", "/sys")
	// A realm below the root needs no bind of the root for this one.
	run("realm", "new", "server", "--bind", "/s/telemetry=/sys/telemetry/write")
	run("realm", "bind", "--bind", "/s/telemetry=./sys/telemetry/write")
	if code, _, errb := runAt(dl.root, "realm", "bind", "--bind", "/s/telemetry=./sys/telemetry/write"); code != 1 || !strings.Contains(errb, "already_exists") {
		t.Errorf("a second bind of the root: exit %d: %s", code, errb)
	}
	run("realm", "bind", "team", "--bind", "/s/telemetry=/telemetry/write")
	run("realm", "bind", "old", "--bind", "/s/telemetry=/telemetry/write")
	run("realm", "bind", "all", "--bind", "/s/telemetry=/sys/telemetry/write")
	run("realm", "bind", "team", "--bind", "/sys/telemetry/read=/telemetry/read")
	run("realm", "bind", "team/sub", "--bind", "/s/telemetry=/telemetry/write")
	for realm, want := range map[string][]string{
		"team":     {"/s/telemetry", "/sys/telemetry/read", "/telemetry/read", "/telemetry/write"},
		"team/sub": {"/s/telemetry", "/telemetry/write"},
	} {
		code, out, errb := runAt(dl.root, "realm", "show", realm, "--json")
		var held []string
		for _, n := range []string{"/s/telemetry", "/sys/telemetry/read", "/telemetry/read", "/telemetry/write"} {
			if slices.Contains(boundIn(t, out), n) {
				held = append(held, n)
			}
		}
		if code != 0 || !slices.Equal(held, want) {
			t.Errorf("%s: exit %d %s: holds %v, want %v", realm, code, errb, held, want)
		}
	}
	if got := dl.list(t).names(); !slices.Contains(got, "/s/telemetry") {
		t.Errorf("the root lists %v", got)
	}
}

// boundIn returns the names of the services of a realm, from show --json.
func boundIn(t *testing.T, out string) (names []string) {
	t.Helper()
	var shown struct{ Services []struct{ Name string } }
	if err := json.Unmarshal([]byte(out), &shown); err != nil {
		t.Fatal(err)
	}
	for _, s := range shown.Services {
		names = append(names, s.Name)
	}
	return names
}
