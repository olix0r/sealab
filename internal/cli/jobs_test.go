package cli

import (
	"encoding/json"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The commands of CHANGES.md, "sealab's tools look at new names of services",
// and of docs/reference/install.md, "The names below /s", on a Linker with a
// telemetry service: the root's bind of /s/telemetry, NEW=SOURCE beside OLD in
// a realm directly below the root, with SOURCE as the member given of Show
// says, --bind NEW in the realms below it, and the old names beside new ones
// before a step back.
func TestTheCommandsThatBindTheNewNames(t *testing.T) {
	dl := newDirLinker(t)
	run := func(args ...string) string {
		t.Helper()
		code, out, errb := runAt(dl.root, args...)
		if code != 0 {
			t.Fatalf("%v: exit %d: %s%s", args, code, out, errb)
		}
		return out
	}
	refused := func(why string, args ...string) {
		t.Helper()
		if code, out, errb := runAt(dl.root, args...); code != 1 || !strings.Contains(errb, why) {
			t.Errorf("%v: exit %d: %s%s, want the refusal %s", args, code, out, errb, why)
		}
	}
	// The root's server of git is a name that a daemon of a realm serves.
	run("realm", "bind", "--image", "runs=localhost/runs:latest")
	run("realm", "new", "svc", "--image", "runs")
	run("realm", "new", "svc/git", "--image", "runs")
	run("daemon", "new", "git", "--realm", "svc/git", "--serve", "git", "runs")
	run("realm", "bind", "--bind", "/git/sealab=./svc/git/git")

	// Without the root's bind, no realm directly below the root takes the short form.
	refused("not_found", "realm", "new", "early", "--bind", "/s/telemetry")
	// A realm below the root needs no bind of the root for the long form.
	run("realm", "new", "server", "--bind", "/s/telemetry=/sys/telemetry/write")
	// A realm whose maker holds the name takes the short form.
	run("realm", "new", "server/sub", "--bind", "/s/telemetry")

	run("realm", "new", "team", "--bind", "/telemetry/write", "--bind", "/telemetry/read")
	run("realm", "new", "team/sub", "--bind", "/telemetry/write")
	run("realm", "new", "sealab", "--bind", "/git=/git/sealab")
	run("realm", "new", "sealab/ci", "--bind", "/git")
	// A realm that holds a set binds the job from the server in it.
	run("realm", "new", "old", "--bind", "/telemetry")
	run("realm", "new", "all", "--bind", "/sys")
	run("realm", "new", "sets", "--bind", "/git")
	// A realm below that holds the service at another path than the new name.
	run("realm", "new", "proj", "--bind", "/search=/git/sealab")
	run("realm", "new", "proj/sub", "--bind", "/git=/search")

	// The root's job, which Show then lists, and a realm takes by its name. A
	// bind with no realm takes a local path alone.
	refused("invalid_argument", "realm", "bind", "--bind", "/s/telemetry=/sys/telemetry/write")
	run("realm", "bind", "--bind", "/s/telemetry=./sys/telemetry/write")
	if !slices.Contains(boundIn(t, run("realm", "show", "--json")), "/s/telemetry") {
		t.Errorf("Show of the root lists no /s/telemetry")
	}
	run("realm", "new", "taker", "--bind", "/s/telemetry")

	// The source of the bind is the member given. The column SOURCE is the end
	// of the path, which the Linker refuses as a source.
	given := givenIn(t, run("realm", "show", "sealab", "--json"), "/git")
	if given != "/git/sealab" {
		t.Fatalf("the member given of /git is %q", given)
	}
	column := ""
	for _, line := range strings.Split(run("realm", "show", "sealab"), "\n") {
		if f := strings.Fields(line); len(f) > 1 && f[0] == "/git" {
			column = f[len(f)-1]
		}
	}
	if column != "/svc/git/git" {
		t.Fatalf("the column SOURCE of /git is %q", column)
	}
	refused("not_found", "realm", "bind", "sealab", "--bind", "/s/git="+column)
	run("realm", "bind", "sealab", "--bind", "/s/git="+given)
	run("realm", "bind", "sealab/ci", "--bind", "/s/git")
	run("realm", "bind", "sets", "--bind", "/s/git=/git/sealab")
	run("realm", "bind", "proj", "--bind", "/s/git="+givenIn(t, run("realm", "show", "proj", "--json"), "/search"))
	run("realm", "bind", "proj/sub", "--bind", "/s/git=/search")

	run("realm", "bind", "team", "--bind", "/s/telemetry="+givenIn(t, run("realm", "show", "team", "--json"), "/telemetry/write"))
	run("realm", "bind", "team", "--bind", "/sys/telemetry/read="+givenIn(t, run("realm", "show", "team", "--json"), "/telemetry/read"))
	run("realm", "bind", "team/sub", "--bind", "/s/telemetry")
	run("realm", "bind", "old", "--bind", "/s/telemetry=/telemetry/write")
	run("realm", "bind", "old", "--bind", "/sys/telemetry/read=/telemetry/read")
	run("realm", "bind", "all", "--bind", "/s/telemetry=/sys/telemetry/write")

	// Before a step back, a realm with the new names alone gets the old ones.
	run("realm", "bind", "taker", "--bind", "/telemetry/write=/s/telemetry")
	run("realm", "new", "fresh", "--bind", "/s/git=/git/sealab")
	run("realm", "bind", "fresh", "--bind", "/git=/git/sealab")

	for realm, want := range map[string][]string{
		"old":       {"/s/telemetry", "/sys/telemetry/read", "/telemetry"},
		"team":      {"/s/telemetry", "/sys/telemetry/read", "/telemetry/read", "/telemetry/write"},
		"team/sub":  {"/s/telemetry", "/telemetry/write"},
		"taker":     {"/s/telemetry", "/telemetry/write"},
		"sealab":    {"/git", "/s/git"},
		"sealab/ci": {"/git", "/s/git"},
		"sets":      {"/git", "/s/git"},
		"proj/sub":  {"/git", "/s/git"},
		"fresh":     {"/git", "/s/git"},
	} {
		held := boundIn(t, run("realm", "show", realm, "--json"))
		slices.Sort(held)
		if !slices.Equal(held, want) {
			t.Errorf("%s holds %v, want %v", realm, held, want)
		}
	}
}

// The step that binds the names below /s is the same in "sealab skill upgrade"
// and in docs/reference/install.md, and each of its lines does what the step
// says: the root holds the name, a realm takes it by that name, and Explain ends
// at its server.
func TestTheStepThatBindsTheNamesBelowS(t *testing.T) {
	block := func(what, text, heading string) []string {
		t.Helper()
		_, rest, ok := strings.Cut(text, "\n"+heading+"\n")
		_, rest, fenced := strings.Cut(rest, "```\n")
		lines, _, closed := strings.Cut(rest, "```")
		if !ok || !fenced || !closed {
			t.Fatalf("%s has no commands below %q", what, heading)
		}
		return strings.Split(strings.TrimSpace(lines), "\n")
	}
	topic, _ := guideTopic("upgrade")
	doc, err := os.ReadFile("../../docs/reference/install.md")
	if err != nil {
		t.Fatal(err)
	}
	steps := block("sealab skill upgrade", topic, "## The names below /s")
	if in := block("install.md", string(doc), "### The names below /s"); !slices.Equal(in, steps) {
		t.Errorf("install.md gives %q, and sealab skill upgrade %q", in, steps)
	}

	dl := newDirLinker(t)
	run := func(args ...string) string {
		t.Helper()
		code, out, errb := runAt(dl.root, args...)
		if code != 0 {
			t.Fatalf("%v: exit %d: %s%s", args, code, out, errb)
		}
		return out
	}
	// The model's service of "An agent with a model".
	run("realm", "bind", "--image", "runs=localhost/runs:latest")
	run("realm", "new", "anthropic", "--image", "runs")
	run("daemon", "new", "anthropic", "--realm", "anthropic", "--serve", "anthropic", "runs")
	var names []string
	for _, line := range steps {
		args := strings.Fields(line)
		run(args[1:]...)
		name, _, _ := strings.Cut(args[len(args)-1], "=")
		names = append(names, name)
	}
	if want := []string{"/s/telemetry", "/s/messages"}; !slices.Equal(names, want) {
		t.Fatalf("the step binds %q, want %q", names, want)
	}
	if code, _, errb := runAt(dl.root, strings.Fields(steps[0])[1:]...); code != 1 || !strings.Contains(errb, "already_exists") {
		t.Errorf("a second run of %q: exit %d: %s", steps[0], code, errb)
	}
	for i, name := range names {
		run("realm", "new", "takes"+strconv.Itoa(i), "--bind", name)
	}
	for name, server := range map[string]string{"/s/telemetry": "write", "/s/messages": "anthropic"} {
		var end struct{ End, Name string }
		if err := json.Unmarshal([]byte(run("realm", "explain", name, "--json")), &end); err != nil || end.End != "server" || end.Name != server {
			t.Errorf("explain %s ends at %+v %v, want the server %s", name, end, err, server)
		}
	}
}

// givenIn returns the member given of the service name, from show --json.
func givenIn(t *testing.T, out, name string) string {
	t.Helper()
	var shown struct {
		Services []struct{ Name, Given string }
	}
	if err := json.Unmarshal([]byte(out), &shown); err != nil {
		t.Fatal(err)
	}
	for _, s := range shown.Services {
		if s.Name == name {
			return s.Given
		}
	}
	return ""
}

// The commands of docs/reference/building.md, "Setup" of the gate: the realm
// ci takes the item list under /s/items, and gives it to ci/gate by that name.
func TestTheRealmsOfTheGateTakeTheItemList(t *testing.T) {
	dl := newDirLinker(t)
	run := func(args ...string) {
		t.Helper()
		if code, out, errb := runAt(dl.root, args...); code != 0 {
			t.Fatalf("%v: exit %d: %s%s", args, code, out, errb)
		}
	}
	run("realm", "bind", "--bind", "/items/atrt=./sys/version")
	run("realm", "new", "ci", "--bind", "/s/items=/items/atrt")
	if code, _, errb := runAt(dl.root, "realm", "new", "ci/gate", "--bind", "/s/items=/items/atrt"); code != 1 || !strings.Contains(errb, "not_found") {
		t.Errorf("ci/gate with the source of ci: exit %d: %s", code, errb)
	}
	run("realm", "new", "ci/gate", "--bind", "/s/items")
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
