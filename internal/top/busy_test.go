package top

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// export makes the export of one resource with the speaker and the spans,
// each span as name, start and end.
func export(speaker string, spans ...[3]any) json.RawMessage {
	var list []string
	for _, s := range spans {
		list = append(list, fmt.Sprintf(`{"name":%q,"startTimeUnixNano":"%d","endTimeUnixNano":"%d"}`, s[0], s[1].(time.Time).UnixNano(), s[2].(time.Time).UnixNano()))
	}
	return json.RawMessage(fmt.Sprintf(`{"resourceSpans":[{"resource":{"attributes":[{"key":"sealab.speaker","value":{"stringValue":%q}}]},"scopeSpans":[{"spans":[%s]}]}]}`, speaker, strings.Join(list, ",")))
}

// A call is a span that the Linker stated: the span of a task's life is no
// call, and the span of a task is none.
func TestACallIsASpanThatTheLinkerStated(t *testing.T) {
	now := time.Unix(1000, 0)
	from, to := now.Add(-time.Second), now
	for _, c := range []struct {
		name    string
		speaker string
		span    string
		want    int
	}{
		{"a call of the Linker", "system", "sealab.task.Run", 1},
		{"the life of a task", "system", "sealab.task", 0},
		{"an export of the telemetry service", "system", "sealab.telemetry.write/Traces", 0},
		{"a log export of the telemetry service", "system", "sealab.telemetry.write/Logs", 0},
		{"a call of another service", "system", "sealab.read/Trace", 1},
		{"a call of the read service", "system", "sealab.telemetry.read/Usage", 1},
		{"a call of the name of facts", "system", "sealab.telemetry.facts/Call", 1},
		{"a span of a task", "task", "chat", 0},
		{"no speaker", "", "chat", 0},
	} {
		got := callsIn(export(c.speaker, [3]any{c.span, from, to}))
		if len(got) != c.want {
			t.Errorf("%s: %d calls, want %d", c.name, len(got), c.want)
		}
	}
	if got := callsIn(json.RawMessage(`{"resourceSpans":`)); got != nil {
		t.Errorf("a bad export has calls: %v", got)
	}
	calls := callsIn(export("system", [3]any{"c", from, to}))
	if len(calls) != 1 || calls[0].start != from || calls[0].end != to {
		t.Errorf("the call is %+v, want %v to %v", calls, from, to)
	}
}

// The Linker is busy when the calls that ended in the last 2 s took 800 ms or
// more together, each for its part in those 2 s.
func TestTheLinkerIsBusyWhenItsCallsTook800msInTheLast2s(t *testing.T) {
	now := time.Unix(1000, 0)
	ms := func(n int) time.Duration { return time.Duration(n) * time.Millisecond }
	call := func(endAgo, took int) linkerCall {
		return linkerCall{now.Add(-ms(endAgo + took)), now.Add(-ms(endAgo))}
	}
	for _, c := range []struct {
		name  string
		calls []linkerCall
		want  bool
	}{
		{"one call of 799 ms", []linkerCall{call(0, 799)}, false},
		{"one call of 800 ms", []linkerCall{call(0, 800)}, true},
		{"two calls together", []linkerCall{call(10, 400), call(500, 400)}, true},
		{"two calls short", []linkerCall{call(10, 400), call(500, 399)}, false},
		{"a call of 5 s that ended 1.5 s ago counts 500 ms", []linkerCall{call(1500, 5000)}, false},
		{"a call of 5 s that ended 1 s ago counts 1 s", []linkerCall{call(1000, 5000)}, true},
		{"a call that ended before the 2 s", []linkerCall{call(2000, 5000)}, false},
		{"a call that ended 1.7 s ago, of 1 s, counts 300 ms", []linkerCall{call(1700, 1000)}, false},
	} {
		var b busy
		if got := b.observe(now, c.calls); got != c.want {
			t.Errorf("%s: busy %v, want %v", c.name, got, c.want)
		}
	}
	// The calls of two exports add, and an old call leaves.
	var b busy
	if b.observe(now, []linkerCall{{now.Add(-ms(500)), now}}) {
		t.Errorf("500 ms is busy")
	}
	if !b.observe(now.Add(ms(100)), []linkerCall{{now.Add(-ms(200)), now.Add(ms(100))}}) {
		t.Errorf("500 ms and 300 ms are not busy")
	}
	if b.observe(now.Add(ms(3000)), nil) {
		t.Errorf("calls that ended 3 s ago are busy")
	}
	if len(b.calls) != 0 {
		t.Errorf("the old calls stay: %v", b.calls)
	}
}

// A call of the path / does not count: the host's own programs make those.
func TestACallAtTheRootPathDoesNotCount(t *testing.T) {
	now := time.Now()
	line := func(path string) followLine {
		return followLine{Path: path, Export: export("system", [3]any{"c", now.Add(-3 * time.Second), now})}
	}
	var b busy
	if b.line(now, line("/")) {
		t.Errorf("a call of / makes the Linker busy")
	}
	if !b.line(now, line("/rrrr0001/tttt0001")) {
		t.Errorf("a call of a task does not")
	}
}

// The tree's Follow: one call of the signal traces, with last 1, at the
// path of its scope.
func TestTheTreeFollowsTheTracesOfItsScope(t *testing.T) {
	for _, c := range []struct {
		name string
		h    *host
		opts []Option
		want string
	}{
		{"the host", teamHost(), nil, "/ traces"},
		{"a realm", teamHost(), []Option{WithRealm("rrrr0002")}, "/rrrr0001/rrrr0002 traces"},
		{"a task", func() *host { h := teamHost(); h.self = "tttt0001"; return h }(), nil, "/ traces"},
	} {
		socket := serveHost(t, c.h)
		sim, _ := screen(t, socket, c.opts...)
		wait(t, sim, "NAME")
		waitFor(t, c.name+": a Follow", func() bool { return len(c.h.follows()) > 0 })
		if got := c.h.follows(); got[0] != c.want {
			t.Errorf("%s: the Follow is %q, want %q", c.name, got[0], c.want)
		}
		if got := c.h.lasts(); got[0] != 1 {
			t.Errorf("%s: last is %d, want 1", c.name, got[0])
		}
	}
}

// A Follow that fails changes nothing that the tree says, and starts again
// after a wait, from the cursor of its last line.
func TestAFollowThatEndsStartsAgainAndSaysNothing(t *testing.T) {
	old1, old2 := retryFirst, retryMost
	retryFirst, retryMost = 20*time.Millisecond, 40*time.Millisecond
	defer func() { retryFirst, retryMost = old1, old2 }()
	h := teamHost()
	h.first = `{"path":"/rrrr0001","cursor":"c1"}`
	h.feed = make(chan string)
	close(h.feed)
	socket := serveHost(t, h)
	sim, _ := screen(t, socket)
	wait(t, sim, rootRow)
	waitFor(t, "a second Follow", func() bool { return len(h.follows()) >= 3 })
	for _, l := range text(sim) {
		if strings.Contains(l, "Follow") || strings.Contains(l, "again") {
			t.Errorf("the tree says %q", l)
		}
	}
	if c := h.cursors(); c[0] != "" || c[1] != "c1" {
		t.Errorf("the cursors are %q, want an empty one and then c1", c)
	}
	if l := h.lasts(); l[0] != 1 || l[1] != 0 {
		t.Errorf("last is %v, want 1 and then 0", l)
	}
}

// With no read service the tree starts no Follow and says nothing new.
func TestWithNoReadServiceTheTreeStartsNoFollow(t *testing.T) {
	h := teamHost()
	h.read = ""
	socket := serveHost(t, h)
	sim, _ := screen(t, socket)
	wait(t, sim, rootRow)
	wait(t, sim, "no read service")
	time.Sleep(100 * time.Millisecond)
	if f := h.follows(); len(f) != 0 {
		t.Errorf("Follows: %q", f)
	}
}

// A call that the Linker states, in the feed of the Follow, makes the mark
// play, and the tree shows its pulse on the tether.
func TestACallOnTheFeedMakesTheMarkPlay(t *testing.T) {
	h := teamHost()
	h.feed = make(chan string, 4)
	socket := serveHost(t, h)
	sim, _ := screen(t, socket)
	wait(t, sim, rootRow)
	waitFor(t, "a Follow", func() bool { return len(h.follows()) > 0 })
	pulse := func() bool {
		for y := 1; y < 12; y++ {
			_, w, _ := sim.GetContents()
			if r, s := simCell(sim, w-1, y); r == '⢸' && s == styleOf(roleRunning).Bold(true) {
				return true
			}
		}
		return false
	}
	// A call at the root does not count; a call of a task does.
	now := time.Now()
	one := func(path string) string {
		b, _ := json.Marshal(followLine{Path: path, Export: export("system", [3]any{"c", now.Add(-time.Second), now})})
		return string(b)
	}
	h.feed <- one("/")
	time.Sleep(300 * time.Millisecond)
	if pulse() {
		t.Errorf("a call of / made the mark play")
	}
	h.feed <- one("/rrrr0001/tttt0001")
	waitFor(t, "a pulse on the tether", pulse)
}
