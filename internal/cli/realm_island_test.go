package cli

import (
	"os"
	"slices"
	"strings"
	"testing"
)

const anthropicOut = "out tls to api.anthropic.com:443"

// tetherHost gives the root two allowances and makes the realm team with them.
func tetherHost(t *testing.T) *testHost {
	t.Helper()
	h := newTestHost(t)
	h.must(t, "realm", "bind", "--island", "/providers/anthropic="+anthropicOut, "--island", "/providers/eq=out a=b")
	h.must(t, "realm", "new", "team", "--image", "runs", "--bind", "sealab.realm", "--bind", "sealab.task", "--island", "/providers")
	return h
}

// A malformed --island is a wrong use and makes no realm.
func TestAMalformedIslandIsAWrongUse(t *testing.T) {
	h := tetherHost(t)
	for _, args := range [][]string{
		{"realm", "new", "x", "--island", "=/providers"},
		{"realm", "bind", "team", "--island", "/c="},
		{"realm", "new", "x", "--island", "/a=/providers", "--island", "/a=/providers"},
	} {
		if code, _, errb := h.sealab(args...); code != 2 || !strings.Contains(errb, "--island") {
			t.Errorf("%q: exit %d, %q", args, code, errb)
		}
	}
	if code, _, errb := h.sealab("realm", "show", "x"); code != 1 {
		t.Errorf("show x: exit %d, %q", code, errb)
	}
	if code, _, errb := h.sealab("realm", "bind", "team"); code != 2 || !strings.Contains(errb, "--island") {
		t.Errorf("bind with no option: exit %d, %q", code, errb)
	}
}

// realm show gives the island in a table: with GIVEN for a realm directly below
// the caller's, and with no GIVEN for the caller's own realm and for the root.
// A source is cut at the first "=" alone.
func TestRealmShowPrintsTheIsland(t *testing.T) {
	h := tetherHost(t)
	wantLines(t, "the maker", h.must(t, "realm", "show", "team"), `ISLAND +ALLOWANCE +GIVEN`,
		`/providers/anthropic +`+anthropicOut+` +/providers=/providers`, `/providers/eq +out a=b +/providers=/providers`)
	wantLines(t, "the host", h.must(t, "realm", "show"), `ISLAND +ALLOWANCE`, `/providers/eq +out a=b`)
	id := h.task(t, "team")
	code, out, errb := h.in(id, "realm", "show")
	if code != 0 {
		t.Fatalf("show in a task: exit %d, %s", code, errb)
	}
	wantLines(t, "in a task", out, `ISLAND +ALLOWANCE`, `/providers/anthropic +`+anthropicOut)
	if strings.Contains(out, "GIVEN") {
		t.Errorf("show in a task prints GIVEN:\n%s", out)
	}
	if code, out, errb = h.in(id, "realm", "show", "--json"); code != 0 || !strings.Contains(out, `"island":[{"name":"/providers/anthropic","allowance":"`+anthropicOut+`"}`) {
		t.Errorf("show --json in a task: exit %d, %s%s", code, out, errb)
	}
	if out := h.must(t, "realm", "show", "--json", "team"); !strings.Contains(out, `"given":"/providers=/providers"`) {
		t.Errorf("show --json of team: %s", out)
	}
}

// printedIsland is what --print writes of a realm that holds a prefix: the bind
// once, and not each path that it gives.
const printedIsland = `{
  "protocol": "sealab.olix0r.net/realm/v1",
  "realms": {
    "low": {
      "images": {
        "runs": "runs"
      },
      "island": {
        "/p": "/providers"
      }
    }
  }
}
`

// apply --print writes the prefix of an island, --check of that text finds no
// difference, and apply of it writes nothing.
func TestApplyWritesThePrefixOfAnIsland(t *testing.T) {
	h := tetherHost(t)
	id := h.task(t, "team")
	if code, _, errb := h.in(id, "realm", "new", "low", "--image", "runs", "--island", "/p=/providers"); code != 0 {
		t.Fatal(errb)
	}
	w := front(t, h, id, "")
	code, out, errb := applyAt(w.socket, "", "--print")
	if code != 0 || errb != "" || out != printedIsland {
		t.Fatalf("--print: exit %d, %q, stdout:\n%s", code, errb, out)
	}
	if code, out, errb := applyAt(w.socket, printedIsland, "--check", "-"); code != 0 || out != "" || errb != "" {
		t.Errorf("--check: exit %d, stdout %q, stderr %q", code, out, errb)
	}
	w.writes()
	w.wantApply(t, "the printed text", printedIsland, 0, "", "")
	if got := w.writes(); len(got) != 0 {
		t.Errorf("apply wrote: %v", got)
	}
	// Another source is a difference, and apply makes it.
	other := strings.Replace(printedIsland, `"/p": "/providers"`, `"/p": "/providers/eq"`, 1)
	const want = "island low /p: differs: text \"/providers/eq\", realm \"/providers\"\n"
	if code, out, errb := applyAt(w.socket, other, "--check", "-"); code != 3 || out != want || errb != "" {
		t.Errorf("--check of another source: exit %d, stdout %q, stderr %q", code, out, errb)
	}
	w.wantApply(t, "another source", other, 0, "realm low: changed\n", "")
	if out := h.must(t, "realm", "show", "team/low"); !strings.Contains(out, "out a=b") {
		t.Errorf("low holds\n%s", out)
	}
}

// apply names each source of an island that the caller's realm does not hold
// before the first call that writes: a path that the caller holds, or that has a
// path of the caller below it, is held, and a path below a held one is not.
func TestApplyNamesAnAllowanceThatTheCallerLacksBeforeItWrites(t *testing.T) {
	h := tetherHost(t)
	w := front(t, h, h.task(t, "team"), "")
	code, out, errb := w.apply(`{` + protocolOf + `,"volumes":["code"],"realms":{"low":{"island":{"/a":"/providers","/b":"/providers/eq","/c":"/providers/eq/x","/d":"/none"}}}}`)
	if code != 1 || out != "" {
		t.Errorf("apply: exit %d, stdout %q, stderr %q", code, out, errb)
	}
	for _, want := range []string{`realms.low.island["/c"]: the allowance /providers/eq/x`, `realms.low.island["/d"]: the allowance /none`} {
		if !strings.Contains(errb, want) {
			t.Errorf("apply does not name %q: %q", want, errb)
		}
	}
	for _, no := range []string{`island["/a"]`, `island["/b"]`} {
		if strings.Contains(errb, no) {
			t.Errorf("apply names %q, which the caller holds: %q", no, errb)
		}
	}
	if got := w.writes(); len(got) != 0 {
		t.Errorf("apply wrote: %v", got)
	}
}

// A text states no empty source of an island.
func TestApplyRefusesAnEmptySourceOfAnIsland(t *testing.T) {
	h := tetherHost(t)
	w := front(t, h, h.task(t, "team"), "")
	code, _, errb := w.apply(`{` + protocolOf + `,"realms":{"low":{"island":{"/a":""}}}}`)
	if code != 1 || !strings.Contains(errb, `island["/a"]: the source is empty`) {
		t.Errorf("apply: exit %d, %q", code, errb)
	}
}

// The helps of realm new and realm bind give --island and say what SOURCE is,
// and which task runs in one.
func TestTheHelpsSayWhatAnIslandIs(t *testing.T) {
	for _, c := range []struct{ name, text, want string }{
		{"realm new", realmNewHelp, "--island NAME[=SOURCE]"},
		{"realm new", realmNewHelp, "SOURCE of --island is a path of the realm above, and a prefix gives each allowance below it"},
		{"realm new", realmNewHelp, "sealab realm new team --island /llm=/providers/anthropic"},
		{"realm new", realmNewHelp, "A task of the realm whose start gives no network runs in the island."},
		{"realm bind", realmBindHelp, "--island NAME[=SOURCE]"},
		{"realm bind", realmBindHelp, "For the root, SOURCE is the text of one allowance"},
		{"realm bind", realmBindHelp, "rasta checks each new or changed text, so a host with no rasta refuses it."},
		{"realm bind", realmBindHelp, `A text that starts with "in " ends in " from host" for now.`},
		{"realm bind", realmBindHelp, "sealab realm bind --island /llm='out tls to api.anthropic.com:443'"},
		{"realm bind", realmBindHelp, "A task of the realm whose start gives no network runs in the island."},
		{"realm bind", realmBindHelp, "devices, attributes and allowances is taken at any time"},
		{"realm show", realmShowHelp, "environment, its island"},
		{"realm show", realmShowHelp, "its attributes and its island"},
		{"realm show", realmShowHelp, "with its words and their sources, its island,"},
		{"task run", taskRunHelp, "no network unless --network names one or its realm holds an island"},
		{"task run", taskRunHelp, "reaches what the island's allowances give, and nothing else"},
		{"task run", taskRunHelp, "in place of the realm's island"},
	} {
		if !strings.Contains(unbroken(c.text), unbroken(c.want)) {
			t.Errorf("%s does not say %q", c.name, c.want)
		}
	}
}

// task show prints the island that the task started with under ISLAND, as realm
// show does, and nothing of an island for a task with none.
func TestTaskShowPrintsTheIsland(t *testing.T) {
	h := tetherHost(t)
	id := h.task(t, "team")
	wantLines(t, "task show", h.must(t, "task", "show", id), `ISLAND +ALLOWANCE`,
		`/providers/anthropic +`+anthropicOut, `/providers/eq +out a=b`)
	if out := h.must(t, "task", "show", "--json", id); !strings.Contains(out, `"island":[{"name":"/providers/anthropic","allowance":"`+anthropicOut+`"}`) {
		t.Errorf("task show --json: %s", out)
	}
	h.must(t, "realm", "new", "plain", "--image", "runs")
	if out := h.must(t, "task", "show", h.task(t, "plain")); strings.Contains(out, "ISLAND") {
		t.Errorf("task show of a task in no island prints\n%s", out)
	}
}

// --check judges no source of an island: a text of an allowance in place of a
// path is a difference, and nothing more. An apply names it and writes nothing.
func TestCheckTellsATextOfAnAllowanceAsADifference(t *testing.T) {
	h := tetherHost(t)
	w := front(t, h, h.task(t, "team"), "")
	text := `{` + protocolOf + `,"realms":{"low":{"island":{"/a":"tls to x"}}}}`
	w.writes()
	code, out, errb := applyAt(w.socket, text, "--check", "-")
	if code != differsStatus || errb != "" || strings.Contains(out, "allowance") {
		t.Errorf("check: exit %d, stdout %q, stderr %q", code, out, errb)
	}
	code, _, errb = w.apply(text)
	if code != 1 || !strings.Contains(errb, `island["/a"]: the allowance tls to x`) {
		t.Errorf("apply: exit %d, %q", code, errb)
	}
	if got := w.writes(); len(got) != 0 {
		t.Errorf("apply wrote: %v", got)
	}
}

// Each command of the example of an island in the reference runs, and its task
// has the island that the example says. The stand-in for the Runner runs no
// program of a task, so what the task reaches is not checked here.
func TestTheExampleOfAnIslandRuns(t *testing.T) {
	doc, err := os.ReadFile("../../docs/reference/realms.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(doc), "### An island from the root to a task")
	_, rest, fenced := strings.Cut(rest, "```\n")
	block, _, closed := strings.Cut(rest, "```")
	if !ok || !fenced || !closed {
		t.Fatal("the reference has no example of an island")
	}
	h := newTestHost(t)
	exit := 0
	h.runner.plan["localhost/sealab-base:dev"] = memPlan{exit: &exit}
	shown := ""
	for line := range strings.Lines(block) {
		args := shellWords(t, strings.TrimSpace(line))
		if len(args) == 0 || args[0] != "bin/sealab" {
			t.Fatalf("the line %q is no command of sealab", line)
		}
		out := h.must(t, args[1:]...)
		if args[1] == "task" && args[2] == "show" {
			shown = out
		}
	}
	wantLines(t, "task show", shown, `ISLAND +ALLOWANCE`, `/web +out tcp to example.com:80`)
	want := []string{"out tcp to example.com:80"}
	if got := h.runner.starts; len(got) != 1 || !slices.Equal(got[0].Tethers, want) || got[0].Network != "" {
		t.Errorf("the starts are %+v", got)
	}
}
