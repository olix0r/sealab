package cli

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/runner"
)

const anthropicOut = "out tls to api.anthropic.com:443"

// tetherHost gives the root two tethers and makes the realm team with them.
func tetherHost(t *testing.T) *testHost {
	t.Helper()
	h := newTestHost(t)
	h.must(t, "realm", "bind", "--tether", "/providers/anthropic="+anthropicOut, "--tether", "/providers/eq=out a=b")
	h.must(t, "realm", "new", "team", "--image", "runs", "--bind", "sealab.realm", "--bind", "sealab.task", "--tether", "/providers")
	return h
}

// A malformed --tether is a wrong use and makes no realm.
func TestAMalformedTetherIsAWrongUse(t *testing.T) {
	h := tetherHost(t)
	for _, args := range [][]string{
		{"realm", "new", "x", "--tether", "=/providers"},
		{"realm", "bind", "team", "--tether", "/c="},
		{"realm", "new", "x", "--tether", "/a=/providers", "--tether", "/a=/providers"},
	} {
		if code, _, errb := h.sealab(args...); code != 2 || !strings.Contains(errb, "--tether") {
			t.Errorf("%q: exit %d, %q", args, code, errb)
		}
	}
	if code, _, errb := h.sealab("realm", "show", "x"); code != 1 {
		t.Errorf("show x: exit %d, %q", code, errb)
	}
	if code, _, errb := h.sealab("realm", "bind", "team"); code != 2 || !strings.Contains(errb, "--tether") {
		t.Errorf("bind with no option: exit %d, %q", code, errb)
	}
}

// realm show gives the tethers in a table: with GIVEN for a realm directly below
// the caller's, and with no GIVEN for the caller's own realm and for the root.
// A source is cut at the first "=" alone.
func TestRealmShowPrintsTheTethers(t *testing.T) {
	h := tetherHost(t)
	wantLines(t, "the maker", h.must(t, "realm", "show", "team"), `TETHER +TEXT +GIVEN`,
		`/providers/anthropic +`+anthropicOut+` +/providers=/providers`, `/providers/eq +out a=b +/providers=/providers`)
	wantLines(t, "the host", h.must(t, "realm", "show"), `TETHER +TEXT`, `/providers/eq +out a=b`)
	id := h.task(t, "team")
	code, out, errb := h.in(id, "realm", "show")
	if code != 0 {
		t.Fatalf("show in a task: exit %d, %s", code, errb)
	}
	wantLines(t, "in a task", out, `TETHER +TEXT`, `/providers/anthropic +`+anthropicOut)
	if strings.Contains(out, "GIVEN") {
		t.Errorf("show in a task prints GIVEN:\n%s", out)
	}
	if code, out, errb = h.in(id, "realm", "show", "--json"); code != 0 || !strings.Contains(out, `"tethers":[{"name":"/providers/anthropic","text":"`+anthropicOut+`"}`) {
		t.Errorf("show --json in a task: exit %d, %s%s", code, out, errb)
	}
	if out := h.must(t, "realm", "show", "--json", "team"); !strings.Contains(out, `"given":"/providers=/providers"`) {
		t.Errorf("show --json of team: %s", out)
	}
}

// printedTethers is what --print writes of a realm that holds a prefix: the bind
// once, and not each path that it gives.
const printedTethers = `{
  "protocol": "sealab.olix0r.net/realm/v1",
  "realms": {
    "low": {
      "images": {
        "runs": "runs"
      },
      "tethers": {
        "/p": "/providers"
      }
    }
  }
}
`

// apply --print writes the prefix of a tether, --check of that text finds no
// difference, and apply of it writes nothing.
func TestApplyWritesThePrefixOfATether(t *testing.T) {
	h := tetherHost(t)
	id := h.task(t, "team")
	if code, _, errb := h.in(id, "realm", "new", "low", "--image", "runs", "--tether", "/p=/providers"); code != 0 {
		t.Fatal(errb)
	}
	w := front(t, h, id, "")
	code, out, errb := applyAt(w.socket, "", "--print")
	if code != 0 || errb != "" || out != printedTethers {
		t.Fatalf("--print: exit %d, %q, stdout:\n%s", code, errb, out)
	}
	if code, out, errb := applyAt(w.socket, printedTethers, "--check", "-"); code != 0 || out != "" || errb != "" {
		t.Errorf("--check: exit %d, stdout %q, stderr %q", code, out, errb)
	}
	w.writes()
	w.wantApply(t, "the printed text", printedTethers, 0, "", "")
	if got := w.writes(); len(got) != 0 {
		t.Errorf("apply wrote: %v", got)
	}
	// Another source is a difference, and apply makes it.
	other := strings.Replace(printedTethers, `"/p": "/providers"`, `"/p": "/providers/eq"`, 1)
	const want = "tether low /p: differs: text \"/providers/eq\", realm \"/providers\"\n"
	if code, out, errb := applyAt(w.socket, other, "--check", "-"); code != 3 || out != want || errb != "" {
		t.Errorf("--check of another source: exit %d, stdout %q, stderr %q", code, out, errb)
	}
	w.wantApply(t, "another source", other, 0, "realm low: changed\n", "")
	if out := h.must(t, "realm", "show", "team/low"); !strings.Contains(out, "out a=b") {
		t.Errorf("low holds\n%s", out)
	}
}

// apply names each source of a tether that the caller's realm does not hold
// before the first call that writes: a path that the caller holds, or that has a
// path of the caller below it, is held, and a path below a held one is not.
func TestApplyNamesATetherThatTheCallerLacksBeforeItWrites(t *testing.T) {
	h := tetherHost(t)
	w := front(t, h, h.task(t, "team"), "")
	code, out, errb := w.apply(`{` + protocolOf + `,"volumes":["code"],"realms":{"low":{"tethers":{"/a":"/providers","/b":"/providers/eq","/c":"/providers/eq/x","/d":"/none"}}}}`)
	if code != 1 || out != "" {
		t.Errorf("apply: exit %d, stdout %q, stderr %q", code, out, errb)
	}
	for _, want := range []string{`realms.low.tethers["/c"]: the tether /providers/eq/x`, `realms.low.tethers["/d"]: the tether /none`} {
		if !strings.Contains(errb, want) {
			t.Errorf("apply does not name %q: %q", want, errb)
		}
	}
	for _, no := range []string{`tethers["/a"]`, `tethers["/b"]`} {
		if strings.Contains(errb, no) {
			t.Errorf("apply names %q, which the caller holds: %q", no, errb)
		}
	}
	if got := w.writes(); len(got) != 0 {
		t.Errorf("apply wrote: %v", got)
	}
}

// A text states no empty source of a tether.
func TestApplyRefusesAnEmptySourceOfATether(t *testing.T) {
	h := tetherHost(t)
	w := front(t, h, h.task(t, "team"), "")
	code, _, errb := w.apply(`{` + protocolOf + `,"realms":{"low":{"tethers":{"/a":""}}}}`)
	if code != 1 || !strings.Contains(errb, `tethers["/a"]: the source is empty`) {
		t.Errorf("apply: exit %d, %q", code, errb)
	}
}

// The helps of realm new and realm bind give --tether and say what SOURCE is,
// and which task runs in one.
func TestTheHelpsSayWhatATetherIs(t *testing.T) {
	for _, c := range []struct{ name, text, want string }{
		{"realm new", realmNewHelp, "--tether NAME[=SOURCE]"},
		{"realm new", realmNewHelp, "SOURCE of --tether is a path of the realm above, and a prefix gives each tether below it"},
		{"realm new", realmNewHelp, "sealab realm new team --tether /llm=/providers/anthropic"},
		{"realm new", realmNewHelp, "A task of the realm whose start gives no network has the realm's tethers."},
		{"realm bind", realmBindHelp, "--tether NAME[=SOURCE]"},
		{"realm bind", realmBindHelp, `For the root, SOURCE is the text of one tether: one rule or more, with ";" between two`},
		{"realm bind", realmBindHelp, "sealab-tether checks each new or changed text, so a host with no sealab-tether refuses it."},
		{"realm bind", realmBindHelp, "sealab realm bind --tether /llm='out tls to api.anthropic.com:443'"},
		{"realm bind", realmBindHelp, "A task of the realm whose start gives no network has the realm's tethers."},
		{"realm bind", realmBindHelp, "devices, attributes and tethers is taken at any time"},
		{"realm show", realmShowHelp, "environment, its tethers"},
		{"realm show", realmShowHelp, "its attributes and its tethers"},
		{"realm show", realmShowHelp, "with its words and their sources, its tethers,"},
		{"task run", taskRunHelp, "no network unless --network names one or its realm holds a tether"},
		{"task run", taskRunHelp, "reaches what the tethers lead to, and nothing else"},
		{"task run", taskRunHelp, "in place of the realm's tethers"},
	} {
		if !strings.Contains(unbroken(c.text), unbroken(c.want)) {
			t.Errorf("%s does not say %q", c.name, c.want)
		}
	}
}

// cloudflared is the text of a tether of three rules, as a shell gives it from
// more than one line.
const cloudflared = `
  out udp to region1.v2.argotunnel.com:7844;
  out udp to region2.v2.argotunnel.com:7844;
  out tls to 1.1.1.1:853;
`

// realm show and task show give one line for each rule of a tether, with the
// path and GIVEN on the first alone. --json gives one entry for each path, with
// the stored form.
func TestATetherOfSeveralRulesHasALineForEach(t *testing.T) {
	h := tetherHost(t)
	h.must(t, "realm", "bind", "--tether", "/net/cloudflared="+cloudflared)
	h.must(t, "realm", "new", "net", "--image", "runs", "--bind", "sealab.realm", "--bind", "sealab.task", "--tether", "/net")
	const one, two, dns = "out udp to region1.v2.argotunnel.com:7844", "out udp to region2.v2.argotunnel.com:7844", "out tls to 1.1.1.1:853"
	lines := []string{`/net/cloudflared +` + one + ` +/net=/net`, ` +` + two, ` +` + dns}
	wantLines(t, "the maker", h.must(t, "realm", "show", "net"), lines...)
	wantLines(t, "the host", h.must(t, "realm", "show"), `/net/cloudflared +`+one, ` +`+two, ` +`+dns)
	id := h.task(t, "net")
	wantLines(t, "task show", h.must(t, "task", "show", id), `TETHER +TEXT`, `/net/cloudflared +`+one, ` +`+two, ` +`+dns)
	want := `"text":"` + one + "; " + two + "; " + dns + `"`
	for _, args := range [][]string{{"realm", "show", "--json", "net"}, {"task", "show", "--json", id}} {
		if out := h.must(t, args...); strings.Count(out, `"name":"/net/cloudflared"`) != 1 || !strings.Contains(out, want) {
			t.Errorf("%q: %s", args, out)
		}
	}
}

// task show prints the tethers that the task started with under TETHER, as realm
// show does, and nothing of a tether for a task with none.
func TestTaskShowPrintsTheTethers(t *testing.T) {
	h := tetherHost(t)
	id := h.task(t, "team")
	wantLines(t, "task show", h.must(t, "task", "show", id), `TETHER +TEXT`,
		`/providers/anthropic +`+anthropicOut, `/providers/eq +out a=b`)
	if out := h.must(t, "task", "show", "--json", id); !strings.Contains(out, `"tethers":[{"name":"/providers/anthropic","text":"`+anthropicOut+`"}`) {
		t.Errorf("task show --json: %s", out)
	}
	h.must(t, "realm", "new", "plain", "--image", "runs")
	if out := h.must(t, "task", "show", h.task(t, "plain")); strings.Contains(out, "TETHER") {
		t.Errorf("task show of a task with no tether prints\n%s", out)
	}
}

// --check judges no source of a tether: the text of a tether in place of a
// path is a difference, and nothing more. An apply names it and writes nothing.
func TestCheckTellsATextOfATetherAsADifference(t *testing.T) {
	h := tetherHost(t)
	w := front(t, h, h.task(t, "team"), "")
	text := `{` + protocolOf + `,"realms":{"low":{"tethers":{"/a":"tls to x"}}}}`
	w.writes()
	code, out, errb := applyAt(w.socket, text, "--check", "-")
	if code != differsStatus || errb != "" || strings.Contains(out, "tether ") {
		t.Errorf("check: exit %d, stdout %q, stderr %q", code, out, errb)
	}
	code, _, errb = w.apply(text)
	if code != 1 || !strings.Contains(errb, `tethers["/a"]: the tether tls to x`) {
		t.Errorf("apply: exit %d, %q", code, errb)
	}
	if got := w.writes(); len(got) != 0 {
		t.Errorf("apply wrote: %v", got)
	}
}

// runExample runs each command of the first block below heading in the
// reference of realms on a new host. It returns the host and the output of each
// command, by its noun and verb.
func runExample(t *testing.T, heading string) (*testHost, map[string]string) {
	t.Helper()
	return runExampleOf(t, "realms.md", heading)
}

// runExampleOf is runExample for a file of the reference. It runs the
// commands of before first, which make what the example takes as there. A line
// of the block that ends in "\" is one with the next.
func runExampleOf(t *testing.T, file, heading string, before ...[]string) (*testHost, map[string]string) {
	t.Helper()
	doc, err := os.ReadFile("../../docs/reference/" + file)
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(doc), heading)
	_, rest, fenced := strings.Cut(rest, "```\n")
	block, _, closed := strings.Cut(rest, "```")
	if !ok || !fenced || !closed {
		t.Fatalf("the reference has no example below %q", heading)
	}
	h := newTestHost(t)
	exit := 0
	h.runner.plan["localhost/sealab-base:dev"] = memPlan{exit: &exit}
	h.runner.plan["localhost/sealab-work:dev"] = memPlan{exit: &exit}
	for _, args := range before {
		h.must(t, args...)
	}
	shown := map[string]string{}
	for line := range strings.Lines(strings.ReplaceAll(block, "\\\n", "")) {
		args := shellWords(t, strings.TrimSpace(line))
		if len(args) == 0 || args[0] != "bin/sealab" {
			t.Fatalf("the line %q is no command of sealab", line)
		}
		shown[args[1]+" "+args[2]] = h.must(t, args[1:]...)
	}
	return h, shown
}

// Each command of the example of tethers in the reference runs, and its task
// has the tethers that the example says. The stand-in for the Runner runs no
// program of a task, so what the task reaches is not checked here.
func TestTheExampleOfTethersRuns(t *testing.T) {
	h, shown := runExample(t, "### Tethers from the root to a task")
	wantLines(t, "task show", shown["task show"], `TETHER +TEXT`, `/web +out tcp to example.com:80`)
	want := []string{"out tcp to example.com:80"}
	if got := h.runner.starts; len(got) != 1 || !slices.Equal(got[0].Tethers, want) || got[0].Network != "" {
		t.Errorf("the starts are %+v", got)
	}
}

// Each command of the example of an "in" tether runs, and the task of its
// daemon starts with the tether. The stand-in for the Runner runs no program,
// so no connection is made here.
func TestTheExampleOfAnInboundTetherRuns(t *testing.T) {
	h, _ := runExample(t, "### A daemon that serves a port to a prefix")
	want := []string{"in tcp 8080 from 192.168.1.0/24"}
	starts := func() []runner.StartInput {
		h.runner.mu.Lock()
		defer h.runner.mu.Unlock()
		return slices.Clone(h.runner.starts)
	}
	// The daemon's task starts after daemon new answers.
	for deadline := time.Now().Add(10 * time.Second); len(starts()) == 0 && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if got := starts(); len(got) != 1 || !slices.Equal(got[0].Tethers, want) || got[0].Network != "" {
		t.Errorf("the starts are %+v", got)
	}
	// The command that the reference gives after the block.
	h.must(t, "realm", "remove", "served")
}

// Each command of the example of a tether of three rules in the reference runs,
// and its task starts with the three.
func TestTheExampleOfATetherOfThreeRulesRuns(t *testing.T) {
	h, shown := runExample(t, "### A tether of more rules than one")
	wantLines(t, "task show", shown["task show"], `TETHER +TEXT`, `/net/cloudflared +out udp to region1.v2.argotunnel.com:7844`,
		` +out udp to region2.v2.argotunnel.com:7844`, ` +out tls to 1.1.1.1:853`)
	want := []string{"out tls to 1.1.1.1:853", "out udp to region1.v2.argotunnel.com:7844", "out udp to region2.v2.argotunnel.com:7844"}
	if got := h.runner.starts; len(got) != 1 || !slices.Equal(got[0].Tethers, want) {
		t.Errorf("the starts are %+v", got)
	}
}

// Each command of the first tether of the install runs, and its task has the
// tether and no network.
func TestTheFirstTetherOfTheInstallRuns(t *testing.T) {
	h, _ := runExampleOf(t, "install.md", "#### The first tether")
	want := []string{"out tcp to example.com:80"}
	if got := h.runner.starts; len(got) != 1 || !slices.Equal(got[0].Tethers, want) || got[0].Network != "" {
		t.Errorf("the starts are %+v", got)
	}
}

// The example of a tether for Go's modules runs, and a task of its realm has
// the two rules, the variables that lead go to the proxy and to the checksum
// database, and a module cache in a volume that it writes. No program of the
// task runs, so what go reaches and writes is not checked here.
func TestTheExampleOfATetherForGoModulesRuns(t *testing.T) {
	h, _ := runExampleOf(t, "agents.md", "## Go modules for a realm",
		[]string{"realm", "bind", "--image", "work=localhost/sealab-work:dev"},
		[]string{"volume", "new", "main.src"})
	h.must(t, "task", "run", "--realm", "dev", "work", "--", "go", "build", "./...")
	starts := h.runner.starts
	if len(starts) != 1 {
		t.Fatalf("the starts are %+v", starts)
	}
	got := starts[0]
	want := []string{"out tls to proxy.golang.org:443", "out tls to sum.golang.org:443"}
	if !slices.Equal(got.Tethers, want) || got.Network != "" {
		t.Errorf("the task has the tethers %q and the network %q", got.Tethers, got.Network)
	}
	for name, value := range map[string]string{"GOPROXY": "https://proxy.golang.org", "GOSUMDB": "sum.golang.org", "GOTOOLCHAIN": "local", "GOPATH": "/tmp/go"} {
		if got.Env[name] != value {
			t.Errorf("%s is %q, want %q", name, got.Env[name], value)
		}
	}
	cache := got.Env["GOMODCACHE"]
	if !slices.ContainsFunc(got.Volumes, func(v runner.Volume) bool { return v.Path == cache && v.Mode != "ro" }) {
		t.Errorf("GOMODCACHE %q is no volume that the task writes: %+v", cache, got.Volumes)
	}
}
