package top

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"tangled.org/olix0r.net/sealab/internal/rex/rextest"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

func strAttr(k, v string) string {
	return `{"key":"` + k + `","value":{"stringValue":"` + v + `"}}`
}

// otlpSpan is a span of an export with the trace and the span ids that the
// test gives.
func otlpSpan(trace, id, name string, attrs ...string) string {
	return `{"traceId":"` + trace + `","spanId":"` + id + `","name":"` + name + `","startTimeUnixNano":"1797249600000000000","endTimeUnixNano":"1797249601000000000","attributes":[` + strings.Join(attrs, ",") + `]}`
}

// The attributes come from Follow of the task's path: a tool's name shows
// after the span's name, and the detail holds the attributes.
func TestTheAttributesComeFromFollowOfTheTasksPath(t *testing.T) {
	h := traceHost(driverTrace())
	h.byPath = map[string][]string{dPath: {exportLine(dPath, otlpSpan(traceID, sid(3), "session", strAttr(toolAttr, "Bash"), strAttr("x.y", "hello")))}}
	sim, _ := traceScreen(t, serveHost(t, h), 140, 30, "")
	wait(t, sim, "driver-earlyanswer")
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "  Bash")
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "Bash")
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "x.y = hello")
	wait(t, sim, "span session", "1 of 1")
	// The tree and the view of the span each follow the path of the task.
	if got := h.follows(); !onlyPath(got, dPath) {
		t.Errorf("Follow was called for %q", got)
	}
}

// onlyPath says that each call of Follow was for the path of the task, and
// that there was one.
func onlyPath(calls []string, path string) bool {
	for _, c := range calls {
		if c != path+" traces" {
			return false
		}
	}
	return len(calls) > 0
}

// A Follow of a task that ended ends at the first line that says that the
// call lives, and the span that the export does not hold says that the store
// no longer holds its attributes. The Follow starts no more.
func TestAFollowOfAnEndedTaskEndsAndAMissingSpanSaysSo(t *testing.T) {
	h := traceHost(driverTrace())
	h.byPath = map[string][]string{w2Path: {exportLine(w2Path, otlpSpan(traceID, sid(20+101), "session", strAttr("x.y", "kept"))), `{}`}}
	sim, _ := traceScreen(t, serveHost(t, h), 140, 30, "")
	wait(t, sim, "reviewer")
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "reviewer")
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "the store no longer holds the attributes of this span")
	time.Sleep(500 * time.Millisecond)
	if got := h.follows(); !reflect.DeepEqual(got, []string{w2Path + " traces"}) {
		t.Errorf("Follow was called for %q", got)
	}
}

// At most 8 calls of Follow run at once: the others wait.
func TestAtMostEightFollowsRunAtOnce(t *testing.T) {
	var spans []readapi.Span
	tasks := `{"tasks":[`
	for i := range 10 {
		id := "t" + string(rune('0'+i))
		if i > 0 {
			tasks += ","
		}
		tasks += `{"id":"` + id + `","realm":"team","state":"running"}`
		spans = append(spans,
			sp("/r/"+id, "system", sid(i*10+1), "", otlp.TaskSpanName, i, 100),
			sp("/r/"+id, "task", sid(i*10+2), sid(i*10+1), "session", i, 10))
	}
	h := traceHost(spans)
	h.tasks = tasks + `]}`
	sim, _ := traceScreen(t, serveHost(t, h), 140, 30, "")
	wait(t, sim, " t9 ")
	for range 10 {
		key(sim, tcell.KeyRight, 0)
		key(sim, tcell.KeyDown, 0)
		key(sim, tcell.KeyDown, 0)
	}
	waitFor(t, "eight calls", func() bool { return len(h.follows()) == 8 })
	time.Sleep(300 * time.Millisecond)
	if got := len(h.follows()); got != 8 {
		t.Errorf("%d calls of Follow run at once, want 8", got)
	}
}

// o on the line of a task in a trace opens the view of that task in a new
// pane; on another line it opens nothing and the status says why.
func TestOOnATaskInATraceOpensTheTask(t *testing.T) {
	h := traceHost(driverTrace())
	s := rextest.New(t, "")
	socket := serveHost(t, h)
	sim, _ := traceScreen(t, socket, 140, 30, "", WithRex(stubRex(t, s, socket)))
	wait(t, sim, "driver-earlyanswer")
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "  session")
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "session")
	rune_(sim, 'o')
	wait(t, sim, "this line is no task")
	key(sim, tcell.KeyUp, 0)
	selected(t, sim, "driver-earlyanswer")
	rune_(sim, 'o')
	waitFor(t, "the call", func() bool { return len(s.Calls()) == 1 })
	if got, want := s.Calls()[0], open(socket, "below", ownBlock, "d"); !reflect.DeepEqual(got, want) {
		t.Errorf("rex got\n%q\nwant\n%q", got, want)
	}
	if n := len(s.Calls()); n != 1 {
		t.Errorf("rex got %d calls", n)
	}
}

// A task that the lists no longer hold has the attributes of its spans from
// Follow of its path, and the Follow of it ends when it has them.
func TestARemovedTasksAttributesComeFromFollow(t *testing.T) {
	h := traceHost(driverTrace())
	h.tasks = `{"tasks":[{"id":"d","realm":"team","label":"driver-earlyanswer","state":"running"}]}`
	h.byPath = map[string][]string{w2Path: {exportLine(w2Path, otlpSpan(traceID, sid(20+101), "session", strAttr("x.y", "kept")))}}
	sim, _ := traceScreen(t, serveHost(t, h), 140, 30, "")
	wait(t, sim, "team driver-earlyanswer")
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "w2")
	key(sim, tcell.KeyRight, 0)
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "session")
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "x.y = kept")
	if got := h.follows(); !onlyPath(got, w2Path) {
		t.Errorf("Follow was called for %q", got)
	}
}

// The view of a span keeps the attributes of a span to the bound of the
// detail of a stream, 32 KiB, and not less.
func TestTheDetailOfASpanOfATraceKeepsTheStreamsBound(t *testing.T) {
	var attrs []string
	for i := range 6 {
		attrs = append(attrs, strAttr("k"+strconv.Itoa(i), strings.Repeat("x", 3000)+strconv.Itoa(i)))
	}
	h := traceHost(driverTrace())
	h.byPath = map[string][]string{dPath: {exportLine(dPath, otlpSpan(traceID, sid(3), "session", attrs...))}}
	sim, _ := traceScreen(t, serveHost(t, h), 140, 30, "")
	wait(t, sim, "driver-earlyanswer")
	key(sim, tcell.KeyRight, 0)
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "session")
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "k0 = ")
	tail := func() bool {
		for _, l := range text(sim) {
			if strings.Contains(l, "k5") {
				return true
			}
		}
		return false
	}
	for range 40 {
		if tail() {
			return
		}
		key(sim, tcell.KeyPgDn, 0)
		time.Sleep(20 * time.Millisecond)
	}
	t.Errorf("the detail lacks the sixth attribute, 18 KB in")
}

// A Trace that fails keeps the tree and says so in the line of status.
func TestAFailedReadOfTheTraceKeepsTheTree(t *testing.T) {
	life := sp(w1Path, "system", sid(1), "", otlp.TaskSpanName, 0, 0)
	life.Open = true
	h := traceHost([]readapi.Span{life})
	sim, _ := traceScreen(t, serveHost(t, h), 140, 30, "")
	wait(t, sim, "worker")
	h.mu.Lock()
	h.failTrace = true
	h.mu.Unlock()
	wait(t, sim, "read failed: ")
	wait(t, sim, "worker")
}

// A Follow of a task that runs goes on, and starts again after a cut from the
// cursor of its last line.
func TestAFollowOfARunningTaskStartsAgainAfterACut(t *testing.T) {
	h := traceHost(driverTrace())
	h.byPath = map[string][]string{w1Path: {exportLine(w1Path, otlpSpan(traceID, sid(10+101), "session", strAttr("x.y", "kept")))}}
	close(h.feed)
	sim, _ := traceScreen(t, serveHost(t, h), 140, 30, "")
	wait(t, sim, "worker")
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyRight, 0)
	waitFor(t, "a second Follow from the cursor", func() bool {
		c := h.cursors()
		return len(c) >= 2 && c[0] == "" && c[1] == "c"
	})
}

// A server's span, which Trace gives at the path of the caller, has its export
// under the server's path: the view does not say that the store lost the
// attributes of one of an ended task, and its line has the color of a call.
func TestAServersSpanOfAnEndedTaskIsNoLostSpan(t *testing.T) {
	spans := driverTrace()
	server := -1
	for i, s := range spans {
		if s.Path == w2Path && s.SpanID == sid(20+101) {
			spans[i].Speaker, spans[i].Name, server = "server", "model/Ask", i
		}
	}
	if server < 0 {
		t.Fatal("the trace has no span to make the server's")
	}
	h := traceHost(spans)
	h.byPath = map[string][]string{w2Path: {exportLine(w2Path), `{}`}}
	sim, _ := traceScreen(t, serveHost(t, h), 140, 30, sid(20+101))
	wait(t, sim, "model/Ask")
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "speaker", "server")
	time.Sleep(500 * time.Millisecond)
	screenLacks(t, sim, "no longer holds")
	tv := &traceView{traceData: &traceData{}}
	if r, ok := tv.roleOf(tline{s: &tspan{key: spanKey{speaker: "server"}, name: "model/Ask"}}); !ok || r != roleTool {
		t.Errorf("the line of a server's span has the role %v, %t", r, ok)
	}
}

// Follow of a path gives also the spans of the servers of its connections, and
// a server chooses their ids. The view takes nothing from them: not the tool of
// a span with the ids of one of the task's own.
func TestTheViewTakesNoAttributesOfAServersSpan(t *testing.T) {
	var l followLine
	if err := json.Unmarshal([]byte(`{"path":"`+dPath+`","export":{"resourceSpans":[`+
		`{"resource":{},"scopeSpans":[{"spans":[`+otlpSpan(traceID, sid(3), "session", strAttr(toolAttr, "Bash"))+`]}]},`+
		`{"resource":{"attributes":[`+strAttr("sealab.speaker", "server")+`]},"scopeSpans":[{"spans":[`+otlpSpan(traceID, sid(3), "Messages", strAttr(toolAttr, "Forged"))+`]}]}]}}`), &l); err != nil {
		t.Fatal(err)
	}
	infos, traces := attrsOf(l, func(string) bool { return true }, false)
	want := spanKey{traceID, dPath, "task", sid(3)}
	if len(infos) != 1 || infos[want].tool != "Bash" || len(traces) != 1 {
		t.Errorf("attrsOf gives %+v and the traces %q, want the span of the task alone", infos, traces)
	}
}
