package top

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"tangled.org/olix0r.net/sealab/internal/rex"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

// deepHost is a host with a task three realms deep.
func deepHost() *host {
	return &host{read: "sealab.telemetry.read", feed: make(chan string, 16),
		realms: `{"realms":[{"id":"xey9glpj","name":"a"},{"id":"4mtiqn31","name":"a/b"},{"id":"8q7syk2d","name":"a/b/c"}]}`,
		tasks:  `{"tasks":[{"id":"t5n1b8wq","realm":"a/b/c","label":"deep","state":"running","memory_bytes":6500000,"cpu_usec":1000000}]}`,
		usage: readapi.UsageOutput{Rows: []readapi.UsageRow{
			row("/xey9glpj/4mtiqn31/8q7syk2d/t5n1b8wq", "big", 5, 10, 244, 81587, 1219, "2026-12-14T11:58:30Z"),
		}}}
}

// sized runs the view of the socket on a screen of width by height.
func sized(t *testing.T, socket string, width, height int) tcell.SimulationScreen {
	t.Helper()
	sim := initialized(width, height)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, socket, sim) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return sim
}

// At 80 by 24 and at 200 by 50, the view of a realm three realms deep shows
// the line of its trace with the task by its label and the whole name of its
// realm, and the view of the task shows its own spans, each with its time.
func TestAtEightyColumnsATaskThreeRealmsDeepShowsItsSpans(t *testing.T) {
	const deep = "/xey9glpj/4mtiqn31/8q7syk2d/t5n1b8wq"
	for _, size := range [][2]int{{80, 24}, {200, 50}} {
		traces := map[string][]readapi.Span{traceA: {
			sp(deep, "system", sid(1), "", otlp.TaskSpanName, 0, 1500),
			sp(deep, "task", sid(2), sid(1), "a call of the model", 10, 1000),
			sp(deep, "task", sid(3), sid(1), "another call", 1100, 100),
		}}
		h := tracesHost(traces)
		h.realms, h.tasks, h.usage = deepHost().realms, strings.Replace(deepHost().tasks, `"id":"t5n1b8wq"`, `"id":"t5n1b8wq","trace_id":"`+traceA+`"`, 1), deepHost().usage
		h.realmShow = func(id string) (int, string) { return 200, `{"id":"` + id + `","name":"a"}` }
		sim, _ := sizedView(t, serveHost(t, h), rex.View{Kind: rex.Realm, ID: "xey9glpj"}, size[0], size[1])
		wait(t, sim, " spans ")
		if top, spans := rowOf(t, sim, "realm"), rowOf(t, sim, " spans "); spans <= top {
			t.Errorf("at %dx%d the spans are on row %d, the head on row %d", size[0], size[1], spans, top)
		}
		wait(t, sim, clockMin(0), "a/b/c deep ")
		sim, _ = sizedView(t, serveHost(t, h), rex.View{Kind: rex.Task, ID: "t5n1b8wq"}, size[0], size[1])
		line := wait(t, sim, clockOf(10), "a call of the model", "1.0s")
		if strings.Contains(line, "deep") {
			t.Errorf("at %dx%d a span of the selected task names a place: %q", size[0], size[1], line)
		}
		wait(t, sim, clockOf(1100), "another call")
	}
}

// A narrow tree keeps its columns in the order of treeStays, each whole,
// up to the first that does not fit.
func TestANarrowTreeKeepsItsColumnsInOrder(t *testing.T) {
	rows := [][]string{treeHead[:], {"t5n1b8wq", "deep", "running", "claude", "inet", "gpu", "12%", "0:00:01", "6.2 MiB", "5", "82.8k", "244", "big"}}
	// The widths of the columns, in the order that they stay.
	least := 8 + 1 + 7 + 1 + 7
	calls := least + 1 + 3 + 1 + 7 + 1 + 5
	model := calls + 1 + 3 + 1 + 5 + 1 + 5
	id := model + 1 + 8
	image := id + 1 + 6
	net := image + 1 + 4
	dev := net + 1 + 3
	for _, c := range []struct {
		width int
		want  string
	}{
		{dev, "ID NAME STATE IMAGE NET DEV CPU TIME MEM CALLS IN OUT MODEL"},
		{dev - 1, "ID NAME STATE IMAGE NET CPU TIME MEM CALLS IN OUT MODEL"},
		{net - 1, "ID NAME STATE IMAGE CPU TIME MEM CALLS IN OUT MODEL"},
		{image - 1, "ID NAME STATE CPU TIME MEM CALLS IN OUT MODEL"},
		{id - 1, "NAME STATE CPU TIME MEM CALLS IN OUT MODEL"},
		{model - 1, "NAME STATE CPU TIME MEM CALLS IN OUT"},
		{calls, "NAME STATE CPU TIME MEM CALLS"},
		{calls - 1, "NAME STATE CPU TIME MEM"},
		{least + 1 + 3, "NAME STATE CPU MEM"},
		{least, "NAME STATE MEM"},
	} {
		_, shown := fitColumns(rows, c.width)
		var got []string
		for j, s := range shown {
			if s {
				got = append(got, treeHead[j])
			}
		}
		if strings.Join(got, " ") != c.want {
			t.Errorf("at %d cells the tree shows %q, want %q", c.width, got, c.want)
		}
	}
}

// The help of sealab top and the document of the views give the columns that a
// narrow terminal drops in the order of treeStays, from its end.
func TestTheHelpAndTheDocumentGiveTheOrderOfTheColumns(t *testing.T) {
	var drops []string
	for i := len(treeStays) - 1; i > 0; i-- {
		drops = append(drops, treeHead[treeStays[i]])
	}
	n := len(drops) - 1
	want := "drops " + drops[0] + " first, then " + strings.Join(drops[1:n], ", ") + " and " + drops[n] + ", and " + treeHead[treeStays[0]] + " stays."
	for _, file := range []string{"../cli/top.go", "../../docs/reference/views.md"} {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(strings.Join(strings.Fields(string(b)), " "), want) {
			t.Errorf("%s does not say %q", file, want)
		}
	}
}

// busyHost is a host with one realm and twelve running tasks, each with one
// row of Usage.
func busyHost() *host { return busyHostOf(12) }

// busyHostOf is a host with one realm, team, and n tasks in it.
func busyHostOf(n int) *host {
	var tasks []string
	var rows []readapi.UsageRow
	for i := 1; i <= n; i++ {
		id := fmt.Sprintf("tttt%04d", i)
		tasks = append(tasks, `{"id":"`+id+`","realm":"team","state":"running"}`)
		rows = append(rows, row("/rrrr0001/"+id, "big", 1, 1, 1, 1, 1, "2026-12-14T12:00:00Z"))
	}
	return &host{read: "sealab.telemetry.read", feed: make(chan string, 16),
		realms: `{"realms":[{"id":"rrrr0001","name":"team"}]}`,
		tasks:  `{"tasks":[` + strings.Join(tasks, ",") + `]}`,
		usage:  readapi.UsageOutput{Rows: rows}}
}

// the line / is on the row under the head while the tree scrolls: at the start,
// on each line that Down reaches, and after End and PgDn.
func TestTotalStaysUnderTheHeadWhenTheTreeScrolls(t *testing.T) {
	sim := sized(t, serveHost(t, busyHost()), 80, 24)
	stays := func(when string) {
		t.Helper()
		waitFor(t, "the line / under the head "+when, func() bool {
			l := text(sim)[2]
			return inOrder(l, []string{rootRow, "12"})
		})
		if l := text(sim)[1]; !inOrder(l, []string{"NAME", "STATE"}) {
			t.Errorf("the head is not on its row %s: %q", when, l)
		}
	}
	selected(t, sim, "team")
	stays("at the start")
	for i := 1; i <= 12; i++ {
		key(sim, tcell.KeyDown, 0)
		selected(t, sim, fmt.Sprintf("tttt%04d", i))
		stays(fmt.Sprintf("at task %d", i))
	}
	key(sim, tcell.KeyUp, 0)
	key(sim, tcell.KeyEnd, 0)
	selected(t, sim, "tttt0012")
	stays("after End")
	key(sim, tcell.KeyPgUp, 0)
	key(sim, tcell.KeyPgDn, 0)
	selected(t, sim, "tttt0012")
	stays("after PgDn")
}

// Up from the first line selects the line /.
func TestUpFromTheFirstLineSelectsTotal(t *testing.T) {
	h := teamHost()
	sim, _ := screen(t, serveHost(t, h))
	wait(t, sim, "idle")
	key(sim, tcell.KeyUp, 0)
	selected(t, sim, rootRow)
}

// A click on the line /, which sits in a fixed row, selects it.
func TestAClickOnTotalSelectsIt(t *testing.T) {
	h := teamHost()
	sim, _ := screen(t, serveHost(t, h))
	wait(t, sim, "idle")
	y := rowOf(t, sim, rootRow)
	sim.InjectMouse(4, y, tcell.Button1, tcell.ModNone)
	sim.InjectMouse(4, y, tcell.ButtonNone, tcell.ModNone)
	selected(t, sim, rootRow)
}

// A new line below the rows that the pane holds does not scroll the tree:
// the selected realm stays under the line / and selected.
func TestANewLineDoesNotScrollTheTree(t *testing.T) {
	// Without A1, the bad draw lasts until the next poll: the long wait
	// holds it on the screen while the test reads it.
	// The restore runs after Run ends, because it is registered before sized, and the view read pollEvery when Run made it.
	old := pollEvery
	pollEvery = 400 * time.Millisecond
	t.Cleanup(func() { pollEvery = old })
	h := busyHostOf(6)
	sim := sized(t, serveHost(t, h), 80, 24)
	selected(t, sim, "team")
	waitFor(t, "the line / with 6 tasks", func() bool { return inOrder(text(sim)[2], []string{rootRow, "6"}) })
	more := busyHostOf(7)
	h.mu.Lock()
	h.tasks, h.usage = more.tasks, more.usage
	h.mu.Unlock()
	waitFor(t, "the line / with 7 tasks", func() bool { return inOrder(text(sim)[2], []string{rootRow, "7"}) })
	if l := text(sim)[3]; !inOrder(l, []string{"team"}) {
		t.Errorf("the row under the line / is not the realm: %q", l)
	}
	selected(t, sim, "team")
}

// g and Home show the first line under the line /, and the line / is selected.
func TestGAndHomeShowTheFirstLineUnderTotal(t *testing.T) {
	for _, press := range []func(tcell.SimulationScreen){
		func(sim tcell.SimulationScreen) { key(sim, tcell.KeyRune, 'g') },
		func(sim tcell.SimulationScreen) { key(sim, tcell.KeyHome, 0) },
	} {
		sim := sized(t, serveHost(t, busyHost()), 80, 24)
		selected(t, sim, "team")
		for i := 1; i <= 12; i++ {
			key(sim, tcell.KeyDown, 0)
			selected(t, sim, fmt.Sprintf("tttt%04d", i))
		}
		press(sim)
		selected(t, sim, rootRow)
		waitFor(t, "team under the line /", func() bool { return inOrder(text(sim)[3], []string{"team"}) })
	}
}
