package top

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"tangled.org/olix0r.net/sealab/internal/rex"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

// The palette indexes of the roles, as the terminal numbers them.
const (
	red, green, yellow, blue, magenta, cyan = 1, 2, 3, 4, 5, 6
	plain                                   = -1
)

// look returns the color index of the foreground of the text x on the row
// that holds rowKey, with plain for the text color, and the attributes. It
// fails the test for a color that is no index of the palette, and says no
// when the screen changed between the two reads that find the text.
func look(t *testing.T, sim tcell.SimulationScreen, rowKey, x string) (int, tcell.AttrMask, bool) {
	t.Helper()
	texts, styles := styledRow(t, sim, rowKey)
	i := cellOf(texts, x)
	if i < 0 {
		return 0, 0, false
	}
	fg, bg, attr := styles[i].Decompose()
	if bg != tcell.ColorDefault {
		t.Errorf("%q has the background %v", x, bg)
	}
	switch {
	case fg == tcell.ColorDefault:
		return plain, attr, true
	case fg.IsRGB() || fg-tcell.ColorValid > 15:
		t.Errorf("%q has the color %v, which is no index of the palette", x, fg)
	}
	return int(fg - tcell.ColorValid), attr, true
}

// wantLook waits until the text x on the row of rowKey has the color and the
// attributes: attr is the mask that must be set, and none the one that must not.
func wantLook(t *testing.T, sim tcell.SimulationScreen, rowKey, x string, color int, attr, none tcell.AttrMask) {
	t.Helper()
	var gotColor int
	var gotAttr tcell.AttrMask
	ok := false
	for range 300 {
		var found bool
		gotColor, gotAttr, found = look(t, sim, rowKey, x)
		if ok = found && gotColor == color && gotAttr&attr == attr && gotAttr&none == 0; ok {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("%q on the row of %q has the color %d and the attributes %b: want %d with %b and without %b", x, rowKey, gotColor, gotAttr, color, attr, none)
}

const (
	dim  = tcell.AttrDim
	bold = tcell.AttrBold
	rev  = tcell.AttrReverse
)

// noColorOnScreen returns the first cell of the screen that has a color.
func noColorOnScreen(sim tcell.SimulationScreen) string {
	cells, w, h := sim.GetContents()
	lock := sim.(sync.Locker)
	lock.Lock()
	defer lock.Unlock()
	for y := range h {
		for x := range w {
			fg, bg, _ := cells[y*w+x].Style.Decompose()
			if fg != tcell.ColorDefault || bg != tcell.ColorDefault {
				return fmt.Sprintf("(%d,%d) %q has the colors %v on %v", x, y, cellText(cells[y*w+x]), fg, bg)
			}
		}
	}
	return ""
}

// anyColorIs returns the first cell of the screen whose foreground is the
// index, or "".
func anyColorIs(sim tcell.SimulationScreen, index int) string {
	cells, w, h := sim.GetContents()
	lock := sim.(sync.Locker)
	lock.Lock()
	defer lock.Unlock()
	for y := range h {
		for x := range w {
			if fg, _, _ := cells[y*w+x].Style.Decompose(); fg == tcell.PaletteColor(index) {
				return fmt.Sprintf("(%d,%d) %q", x, y, cellText(cells[y*w+x]))
			}
		}
	}
	return ""
}

// colorHost is teamHost with a task that runs, one that failed and one that
// exited, the two of them with calls of a model.
func colorHost() *host {
	h := teamHost()
	h.tasks = `{"tasks":[
	 {"id":"tttt0001","realm":"team","label":"lead","state":"running","memory_bytes":16777216,"cpu_usec":1000000},
	 {"id":"tttt0002","realm":"team","label":"broke","state":"failed"},
	 {"id":"tttt0003","realm":"team","label":"done","state":"exited"}]}`
	h.usage.Rows = append(h.usage.Rows, row("/rrrr0001/tttt0002", "big", 2, 1, 1, 1, 1, "2026-12-14T11:58:30Z"))
	return h
}

// Only theme.go names a color: another file of the package takes a style from
// a role.
func TestOnlyTheThemeNamesAColor(t *testing.T) {
	names := regexp.MustCompile(`tcell\.(Color|PaletteColor|StyleDefault|Attr|NewRGBColor|NewHexColor|GetColor)|\[(#[0-9a-fA-F]{3,6}|red|green|yellow|blue|white|black|orange|purple|gray|grey|aqua|fuchsia|lime|navy|olive|silver|teal|maroon)\]|tview\.(Styles|Theme)|\.(Foreground|Background)\(|Set(Text|Background|Title|Border)Color|\[::|\[-`)
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if f == "theme.go" || strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, l := range strings.Split(string(src), "\n") {
			if strings.HasPrefix(strings.TrimSpace(l), "//") {
				continue
			}
			if m := names.FindString(l); m != "" {
				t.Errorf("%s:%d names a color: %s", f, i+1, strings.TrimSpace(l))
			}
		}
	}
}

// The tree shows what runs in green, what failed in red, a realm in blue, a
// model in magenta, and the head, what ended well and the empty cells dim.
func TestTheTreeColorsEachRole(t *testing.T) {
	sim, _ := topScreen(t, serveHost(t, colorHost()), 140)
	wait(t, sim, "tttt0001   lead", "run")
	rune_(sim, 'e')
	wait(t, sim, "tttt0003   done", "exit")
	clickOn(t, sim, rootRow)
	wantLook(t, sim, "tttt0001   lead", "run", green, 0, dim|rev)
	wantLook(t, sim, "tttt0002   broke", "fail", red, 0, dim|rev)
	wantLook(t, sim, "tttt0002   broke", "tttt0002", red, 0, dim|rev)
	wantLook(t, sim, "tttt0003   done", "exit", plain, dim, rev)
	wantLook(t, sim, "tttt0003   done", "-", plain, dim, rev)
	wantLook(t, sim, "tttt0001   lead", "big", magenta, 0, dim|rev)
	wantLook(t, sim, "NAME", "NAME", plain, dim, rev)
	wantLook(t, sim, "team/  ", "team/", blue, 0, dim|rev)
	wantLook(t, sim, rootRow, "/", plain, rev, dim)
}

// The selected line is one style: no cell of it has a color, whatever its
// role, and each is reversed.
func TestTheSelectedLineIsOneStyle(t *testing.T) {
	sim, _ := topScreen(t, serveHost(t, colorHost()), 140)
	wait(t, sim, "tttt0001   lead")
	rune_(sim, 'e')
	wait(t, sim, "tttt0002   broke")
	clickOn(t, sim, "tttt0001   lead")
	selected(t, sim, "tttt0001   lead")
	for _, x := range []string{"tttt0001", "run", "big", "16.0 MiB"} {
		wantLook(t, sim, "tttt0001   lead", x, plain, rev, dim|bold)
	}
	clickOn(t, sim, "tttt0002   broke")
	for _, x := range []string{"tttt0002", "fail"} {
		wantLook(t, sim, "tttt0002   broke", x, plain, rev, dim|bold)
	}
	// The line that is no more selected has its colors again.
	wantLook(t, sim, "tttt0001   lead", "run", green, 0, dim|rev)
}

// An error in the line of status is red, a state that lasts and is no error
// is yellow, and a key is reversed.
func TestTheLineOfStatusColorsAnErrorAndAWarning(t *testing.T) {
	h := teamHost()
	h.read = ""
	sim, _ := topScreen(t, serveHost(t, h), 110)
	wait(t, sim, "no read service")
	wantLook(t, sim, "q Quit", "no read service", yellow, 0, rev|dim)
	wantLook(t, sim, "q Quit", "q", plain, rev, dim)

	f := teamHost()
	f.failList = true
	sim, _ = topScreen(t, serveHost(t, f), 110)
	wait(t, sim, "read failed: ")
	wantLook(t, sim, "read failed: ", "read failed: ", red, 0, rev|dim)
}

// openTask opens the view of the task tttt0001 of a host with a failed tool.
func openTask(t *testing.T, mono bool) tcell.SimulationScreen {
	t.Helper()
	spans := agentTrace(leadPath, 0, 1, true)
	for i := range spans {
		if spans[i].SpanID == sid(12) {
			spans[i].Error = true
		}
	}
	// A second tool comes last, so the failed one is not the selected line.
	spans = append(spans, sp(leadPath, "task", sid(99), sid(10), "claude_code.tool", 800, 50))
	h := tracesHost(map[string][]readapi.Span{traceA: spans})
	h.tasks = strings.Replace(fourTasks, `"id":"tttt0001"`, `"id":"tttt0001","trace_id":"`+traceA+`"`, 1)
	sim, _ := screen(t, serveHost(t, h))
	clickOn(t, sim, "tttt0001   lead")
	rune_(sim, 'o')
	wait(t, sim, "⏎ Span  Tab Detail")
	wait(t, sim, "claude_code.llm_request")
	// The last line of the head. The head moves the spans down as it fills,
	// and a click before that meets another line.
	wait(t, sim, "usage   memory")
	return sim
}

// A view of spans shows a task that runs in green, a call of a model in
// magenta, a call that failed in red with its mark, and the bar and the
// title in their own style.
func TestTheViewOfATaskColorsEachSpan(t *testing.T) {
	sim := openTask(t, false)
	wantLook(t, sim, "claude_code.llm_request", "claude_code.llm_request", magenta, 0, dim|rev)
	// The failed tool is red with its mark; the tool that did not fail is
	// cyan.
	wantLook(t, sim, "error", "error", red, 0, dim|rev)
	wantLook(t, sim, "error", "tool", red, 0, dim|rev)
	wantLook(t, sim, " spans ", "spans", plain, bold, dim)
}

// A text that a sender wrote chooses no color: a tag of tview and an escape
// sequence show as they are, in the style of their role.
func TestAnAttackerNameChoosesNoColor(t *testing.T) {
	names := []string{"[red]x", "\x1b[31my", "[red]\x1b[41mz"}
	var tasks strings.Builder
	tasks.WriteString(`{"tasks":[`)
	for i, n := range names {
		label, _ := json.Marshal(n)
		fmt.Fprintf(&tasks, `%s{"id":"tttt000%d","realm":"team","label":%s,"state":"running"}`, strings.Repeat(",", min(i, 1)), i+1, label)
	}
	tasks.WriteString(`]}`)
	h := teamHost()
	h.tasks = tasks.String()
	h.usage.Rows = nil
	sim, _ := topScreen(t, serveHost(t, h), 140)
	wait(t, sim, "tttt0003", "[red]")
	wait(t, sim, "tttt0001", "[red]x")
	wantLook(t, sim, "tttt0001", "[red]x", plain, 0, dim|rev)
	wantLook(t, sim, "tttt0003", "[red]", plain, 0, dim|rev)
	if got := anyColorIs(sim, red); got != "" {
		t.Errorf("a text of a sender made a cell red: %s", got)
	}

	// The same in the view of spans: a span's name and a realm's name.
	spans := agentTrace(leadPath, 0, 1, false)
	spans[2].Name = "[red]\x1b[41mturn"
	spans[3].Name = "[red]llm"
	tr := tracesHost(map[string][]readapi.Span{traceA: spans})
	tr.tasks = strings.Replace(fourTasks, `"id":"tttt0001"`, `"id":"tttt0001","trace_id":"`+traceA+`","label":"[red]lead"`, 1)
	sim, _ = screen(t, serveHost(t, tr))
	wait(t, sim, "tttt0001")
	clickOn(t, sim, "tttt0001")
	rune_(sim, 'o')
	wait(t, sim, "⏎ Span  Tab Detail")
	wait(t, sim, "[red]llm")
	if got := anyColorIs(sim, red); got != "" {
		t.Errorf("a name of a span made a cell red: %s", got)
	}
}

// In the view of the usage a model keeps its color in its row and in its
// share: the first model magenta, then cyan, blue, green and yellow, and the
// text color after the fifth. The bars of time keep the text color.
func TestTheUsageGivesEachModelOneColor(t *testing.T) {
	st := &store{}
	for i := range 6 {
		st.calls = append(st.calls, call{usageNoon.Add(-time.Duration(10+i) * time.Minute), "/rrrr0001/tttt0001", fmt.Sprintf("model-%d", i), 1, 100, int64(1000 * (6 - i)), 0, false})
	}
	sim, _ := usageScreen(t, usageHost(st), rex.View{Kind: rex.Usage, ID: "rrrr0001"}, 110, 30)
	wait(t, sim, "TOTAL")
	want := []int{magenta, cyan, blue, green, yellow, plain}
	for i, c := range want {
		name := fmt.Sprintf("model-%d", i)
		wantLook(t, sim, name, name, c, 0, dim|rev)
		// The bar of the share is the last cell of the row.
		texts, styles := styledRow(t, sim, name)
		// The last cell is the border.
		last := len(texts) - 2
		for texts[last] == " " {
			last--
		}
		if fg, _, _ := styles[last].Decompose(); fg != tcell.ColorDefault && int(fg-tcell.ColorValid) != c || fg == tcell.ColorDefault && c != plain {
			t.Errorf("the share of %s has the color %v, want %d", name, fg, c)
		}
	}
	wantLook(t, sim, "MODEL", "MODEL", plain, dim, rev)
	wantLook(t, sim, "TOTAL", "TOTAL", plain, bold, dim)
	wantLook(t, sim, " usage ", "usage", plain, bold, dim)
	for _, l := range text(sim) {
		if strings.Contains(l, "█") && !strings.Contains(l, "model-") && !strings.Contains(l, "%") {
			wantLook(t, sim, l, "█", plain, 0, dim|rev)
		}
	}
}

// With one model its color is magenta.
func TestTheUsageOfOneModelIsMagenta(t *testing.T) {
	st := &store{calls: []call{{usageNoon.Add(-10 * time.Minute), "/rrrr0001/tttt0001", "alone", 1, 100, 1000, 0, false}}}
	sim, _ := usageScreen(t, usageHost(st), rex.View{Kind: rex.Usage, ID: "rrrr0001"}, 110, 30)
	wait(t, sim, "alone")
	wantLook(t, sim, "alone", "alone", magenta, 0, dim|rev)
}

// The view of an output is the text color but for its title and its line of
// status.
func TestTheOutputIsTheTextColor(t *testing.T) {
	p := newPrinter("\x1b[31mred report\n[red]tag\n", "log\n")
	p.end = true
	sim, _ := viewScreen(t, serveHost(t, p.hostOf()), outputTarget)
	wait(t, sim, "red report")
	wait(t, sim, "[red]tag")
	wantLook(t, sim, "red report", "red report", plain, 0, dim|rev|bold)
	wantLook(t, sim, "[red]tag", "[red]tag", plain, 0, dim|rev|bold)
	wantLook(t, sim, " output ", "output", plain, bold, dim)
	if got := anyColorIs(sim, red); got != "" {
		t.Errorf("the output made a cell red: %s", got)
	}
}

// monochrome is a screen of a terminal with no colors, or with NO_COLOR set:
// tcell says 0 colors in both.
type monochrome struct{ tcell.SimulationScreen }

func (monochrome) Colors() int { return 0 }

// With fewer than 8 colors, or NO_COLOR, no cell has a color, and the head
// stays dim, the selected line reversed and the title bold.
func TestWithNoColorsTheViewsKeepTheirAttributes(t *testing.T) {
	for _, n := range []int{0, 2} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			sim := initialized(140, 30)
			ctx, cancel := context.WithCancel(context.Background())
			ended := make(chan struct{})
			go func() { Run(ctx, serveHost(t, colorHost()), fewColors{monochrome{sim}, n}); close(ended) }()
			t.Cleanup(func() { cancel(); <-ended })
			wait(t, sim, "tttt0001   lead", "run")
			rune_(sim, 'e')
			wait(t, sim, "tttt0003   done")
			clickOn(t, sim, "tttt0002   broke")
			selected(t, sim, "tttt0002   broke")
			waitFor(t, "no color", func() bool { return noColorOnScreen(sim) == "" })
			wantLook(t, sim, "NAME", "NAME", plain, dim, rev)
			wantLook(t, sim, "tttt0002   broke", "fail", plain, rev, dim)
			wantLook(t, sim, "tttt0003   done", "exit", plain, dim, rev)
			wantLook(t, sim, " realms and tasks ", "realms", plain, bold, dim)
			wantLook(t, sim, "q Quit", "q", plain, rev, dim)
		})
	}
}

// fewColors is monochrome with n colors.
type fewColors struct {
	monochrome
	n int
}

func (f fewColors) Colors() int { return f.n }

// tty is a terminal that a test reads: what tcell writes goes to out.
type tty struct {
	mu   sync.Mutex
	out  bytes.Buffer
	in   chan struct{}
	once sync.Once
}

func (*tty) Start() error           { return nil }
func (t *tty) Stop() error          { t.once.Do(func() { close(t.in) }); return nil }
func (t *tty) Drain() error         { t.once.Do(func() { close(t.in) }); return nil }
func (*tty) NotifyResize(cb func()) {}
func (*tty) WindowSize() (tcell.WindowSize, error) {
	return tcell.WindowSize{Width: 80, Height: 10}, nil
}
func (t *tty) Read(p []byte) (int, error) { <-t.in; return 0, os.ErrClosed }
func (t *tty) Close() error               { t.once.Do(func() { close(t.in) }); return nil }
func (t *tty) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.out.Write(p)
}

// drawn returns what tcell writes to a terminal for the text "x" in style.
func drawn(t *testing.T, style tcell.Style) string {
	t.Helper()
	tt := &tty{in: make(chan struct{})}
	s, err := tcell.NewTerminfoScreenFromTty(tt)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Init(); err != nil {
		t.Fatal(err)
	}
	defer s.Fini()
	s.SetContent(0, 0, 'x', nil, style)
	s.Show()
	tt.mu.Lock()
	defer tt.mu.Unlock()
	return tt.out.String()
}

// tcell sends a color of the palette as its index, also where the terminal
// says COLORTERM=truecolor, so that the theme of the terminal decides; and
// with NO_COLOR it says that it has no colors.
func TestTcellSendsAPaletteColorAsItsIndex(t *testing.T) {
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("COLORTERM", "truecolor")
	t.Setenv("NO_COLOR", "")
	for index, want := range map[int]string{red: "\x1b[31m", green: "\x1b[32m", yellow: "\x1b[33m", blue: "\x1b[34m", magenta: "\x1b[35m", cyan: "\x1b[36m"} {
		got := drawn(t, tcell.StyleDefault.Foreground(tcell.PaletteColor(index)))
		if !strings.Contains(got, want) || strings.Contains(got, "38;") {
			t.Errorf("the color %d is sent as %q, want %q and no RGB", index, got, want)
		}
	}
	t.Setenv("NO_COLOR", "1")
	tt := &tty{in: make(chan struct{})}
	s, err := tcell.NewTerminfoScreenFromTty(tt)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Init(); err != nil {
		t.Fatal(err)
	}
	defer s.Fini()
	if n := s.Colors(); n != 0 {
		t.Errorf("with NO_COLOR the screen has %d colors, want 0", n)
	}
}

// Red says that a line failed only where its word shows: a pane too narrow for
// the state, or for the mark of an error, leaves the line in the text color.
func TestAColorNeverStandsAlone(t *testing.T) {
	sim, _ := topScreen(t, serveHost(t, colorHost()), 12)
	wait(t, sim, "lead")
	rune_(sim, 'e')
	waitFor(t, "the three tasks", func() bool {
		all := strings.Join(text(sim), "\n")
		return strings.Contains(all, "lead") && strings.Contains(all, "broke") && strings.Contains(all, "done")
	})
	for _, l := range text(sim) {
		if strings.Contains(l, "failed") {
			t.Fatalf("the pane shows the state: %q", l)
		}
	}
	if got := anyColorIs(sim, red); got != "" {
		t.Errorf("a task is red with no state: %s", got)
	}

	spans := agentTrace(leadPath, 0, 1, true)
	for i := range spans {
		if spans[i].SpanID == sid(12) {
			spans[i].Error = true
		}
	}
	spans = append(spans, sp(leadPath, "task", sid(99), sid(10), "claude_code.tool", 800, 50))
	h := tracesHost(map[string][]readapi.Span{traceA: spans})
	h.tasks = strings.Replace(fourTasks, `"id":"tttt0001"`, `"id":"tttt0001","trace_id":"`+traceA+`"`, 1)
	sim, _ = sizedView(t, serveHost(t, h), rex.View{Kind: rex.Task, ID: "tttt0001"}, 36, 20)
	wait(t, sim, "llm_request")
	for _, l := range text(sim) {
		if strings.Contains(l, "error") {
			t.Fatalf("the pane shows the mark: %q", l)
		}
	}
	waitFor(t, "a line with no mark", func() bool { return anyColorIs(sim, red) == "" })
	if got := anyColorIs(sim, red); got != "" {
		t.Errorf("a line is red with no mark: %s", got)
	}
}
