package top

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"

	"tangled.org/olix0r.net/sealab/internal/rex"
)

// commandHost is a host whose Show of a task gives the arguments args, the
// variables env and no tether.
func commandHost(args []string, env map[string]string) *host {
	h := teamHost()
	h.show = func(id string) (int, string) {
		b, err := json.Marshal(map[string]any{"id": id, "label": "fetch", "realm": "team", "image": "localhost/base:dev", "word": "base", "network": "inet", "state": "running", "args": args, "env": env})
		if err != nil {
			panic(err)
		}
		return 200, string(b)
	}
	return h
}

// commandScreen runs the view of the task tttt0001 of the arguments args.
func commandScreen(t *testing.T, args []string, width, height int) tcell.SimulationScreen {
	t.Helper()
	sim, _ := sizedView(t, serveHost(t, commandHost(args, nil)), rex.View{Kind: rex.Task, ID: "tttt0001"}, width, height)
	wait(t, sim, "command ")
	return sim
}

// openCommand moves to the part detail, and opens its first section.
func openCommand(sim tcell.SimulationScreen) {
	key(sim, tcell.KeyTab, 0)
	key(sim, tcell.KeyRight, 0)
}

// rowsBetween are the rows of the screen inside the part detail, without its
// borders and the spaces at their end.
func rowsBetween(sim tcell.SimulationScreen) []string {
	var out []string
	in := false
	for _, l := range text(sim) {
		switch {
		case strings.Contains(l, " detail "):
			in = true
		case in && (strings.HasPrefix(l, "╚") || strings.HasPrefix(l, "└")):
			return out
		case in:
			out = append(out, strings.TrimRight(strings.Trim(l, "║│"), " "))
		}
	}
	return out
}

func wantPart(t *testing.T, sim tcell.SimulationScreen, want ...string) {
	t.Helper()
	var got []string
	defer func() {
		if t.Failed() {
			t.Logf("the part is %q", got)
		}
	}()
	waitFor(t, "the part\n"+strings.Join(want, "\n"), func() bool {
		got = rowsBetween(sim)
		return strings.Join(got, "\n") == strings.Join(want, "\n")
	})
}

var curl = []string{"curl", "-s", "-o", "/dev/null", "https://example.com/"}

// A task with no tether has the section command alone, folded to the arguments
// as task show prints them.
func TestTheViewOfATaskFoldsItsCommandToOneLine(t *testing.T) {
	sim := commandScreen(t, curl, 80, 30)
	wantPart(t, sim, "command 5  curl -s -o /dev/null https://example.com/")
	// A long line is cut to the pane.
	long := commandScreen(t, []string{"claude", "--print", strings.Repeat("word ", 40)}, 80, 30)
	wantPart(t, long, "command 3  claude --print 'word word word word word word word word word word…")
}

// A task with no arguments says that the image's own command runs.
func TestTheViewOfATaskWithNoArgumentsSaysSo(t *testing.T) {
	sim := commandScreen(t, nil, 80, 30)
	wantPart(t, sim, "command 0  the image's own")
}

// Open, each argument starts a line with its number. A line end inside an
// argument starts a line with "| ", and a line that the view wrapped has no
// mark, so no text of an argument reads as another argument.
func TestAnOpenCommandHasALineForEachArgument(t *testing.T) {
	sim := commandScreen(t, []string{"a b", "", `it's`, "\x1b[31mred[::b]\ttab", "one\n2  two\n| three"}, 80, 30)
	openCommand(sim)
	wantPart(t, sim,
		"command 5",
		"  1  a b",
		"  2",
		"  3  it's",
		"  4  ?[31mred[::b] tab",
		"  5  one",
		"     | 2  two",
		"     | | three",
	)
}

// A wrapped line of an argument has no mark, also one that would start with
// one.
func TestAWrappedLineOfAnArgumentNeverStartsWithTheMarkOfALineEnd(t *testing.T) {
	sim := commandScreen(t, []string{strings.Repeat("x", 31) + " | grep"}, 40, 30)
	openCommand(sim)
	wantPart(t, sim,
		"command 1",
		"  1  "+strings.Repeat("x", 31),
		"       | grep",
	)
}

var brief = "You are a lone worker. Read `AGENTS.md` first; it binds your sentences, your comments and your commit messages.\n" +
	"Make a workspace on `main`, and make one commit above it.\n\n# A bound on the reads\n\n" +
	"One read asks for each name of each realm, and then for the paths below the sets. In a deep tree the count grows with the depth.\n" +
	strings.Repeat("Then a line of the brief.\n", 110) + "The end of the brief."

// A brief is one argument of 3 KB with line ends. The open section wraps it,
// scrolls to its end within its half of the pane, and wraps it again when the
// pane changes its width.
func TestAnOpenCommandWrapsABriefAndScrollsToItsEnd(t *testing.T) {
	if len(brief) < 3<<10 {
		t.Fatal("the brief is short")
	}
	sim := commandScreen(t, []string{"claude", "--print", brief}, 80, 40)
	openCommand(sim)
	wait(t, sim, "  3  You are a lone worker. Read `AGENTS.md` first; it binds your sentences,")
	wait(t, sim, "     your comments and your commit messages.")
	wait(t, sim, "     | One read asks for each name of each realm, and then for the paths")
	wait(t, sim, "       below the sets. In a deep tree the count grows with the depth.")
	screenLacks(t, sim, "The end of the brief.")
	key(sim, tcell.KeyEnd, 0)
	wait(t, sim, "     | The end of the brief.")
	screenLacks(t, sim, "lone worker")
	// The section takes half of the pane with its own line.
	if got := len(rowsBetween(sim)); got != 20 {
		t.Errorf("the part has %d rows, want 20", got)
	}
	sim.SetSize(140, 40)
	wait(t, sim, "     | The end of the brief.")
	key(sim, tcell.KeyHome, 0)
	wait(t, sim, "  3  You are a lone worker. Read `AGENTS.md` first; it binds your sentences, your comments and your commit messages.")
}

// The view shows at most 64 KiB of the arguments, and says how many bytes it
// leaves out.
func TestAnOpenCommandIsBounded(t *testing.T) {
	sim := commandScreen(t, []string{strings.Repeat("y", 65<<10)}, 80, 30)
	openCommand(sim)
	key(sim, tcell.KeyEnd, 0)
	wait(t, sim, "… 1024 bytes left out")
}

// The view shows no name and no value of env.
func TestTheViewOfATaskShowsNoVariable(t *testing.T) {
	h := commandHost([]string{"env"}, map[string]string{"SECRETNAME": "s3cret-value"})
	sim, _ := sizedView(t, serveHost(t, h), rex.View{Kind: rex.Task, ID: "tttt0001"}, 100, 30)
	wait(t, sim, "command 1  env")
	openCommand(sim)
	wait(t, sim, "  1  env")
	screenLacks(t, sim, "SECRETNAME")
	screenLacks(t, sim, "s3cret")
}

// Tab moves between the part and the spans, and a small pane shows one of
// them: the spans first.
func TestTabMovesBetweenTheDetailOfATaskAndItsSpans(t *testing.T) {
	const spans = "q Quit  ←→ Fold  ⏎ Span  Tab Detail  t Trace  p Output"
	const detail = "q Quit  ←→ Fold  Tab Spans  t Trace  p Output"
	for _, height := range []int{30, 23} {
		var sim tcell.SimulationScreen
		if height < smallRows {
			// The part does not show in a small pane until Tab.
			sim = smallCommand(t, curl)
		} else {
			sim = commandScreen(t, curl, 80, height)
		}
		waitFor(t, "the keys of the spans", func() bool { return strings.HasPrefix(lastRow(sim), spans) })
		key(sim, tcell.KeyTab, 0)
		waitFor(t, "the keys of the part", func() bool { return strings.HasPrefix(lastRow(sim), detail) })
		wait(t, sim, "command 5")
		key(sim, tcell.KeyTab, 0)
		waitFor(t, "the keys of the spans again", func() bool { return strings.HasPrefix(lastRow(sim), spans) })
	}
}

func smallCommand(t *testing.T, args []string) tcell.SimulationScreen {
	t.Helper()
	sim, _ := sizedView(t, serveHost(t, commandHost(args, nil)), rex.View{Kind: rex.Task, ID: "tttt0001"}, 80, 23)
	wait(t, sim, "tttt0001  fetch  running")
	screenLacks(t, sim, "command ")
	return sim
}
