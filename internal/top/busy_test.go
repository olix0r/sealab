package top

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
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

// The span of a connection is no work of the Linker: it lasts as long as the
// connection, whose bytes the Linker never reads.
func TestTheSpanOfAConnectionIsNoCallOfTheLinker(t *testing.T) {
	got := callsIn(export("system", [3]any{otlp.ConnectionSpanName, noon, noon.Add(time.Minute)}, [3]any{"model/Ask", noon, noon.Add(time.Second)}))
	if len(got) != 1 || got[0].end.Sub(got[0].start) != time.Second {
		t.Errorf("callsIn gives %v, want the call alone", got)
	}
}
