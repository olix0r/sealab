package top

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"tangled.org/olix0r.net/sealab/internal/rex"
	"tangled.org/olix0r.net/sealab/internal/rex/rextest"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

// clockSec is the time of a call that starts ms after noon, as a line of the
// view of a service shows it.
func clockSec(ms int) string {
	at := noon.Add(time.Duration(ms) * time.Millisecond).Local()
	if at.Format("01-02") != time.Now().Format("01-02") {
		return at.Format("01-02 15:04:05")
	}
	return at.Format("15:04:05")
}

func strAttr2(key, value string) string {
	return `{"key":"` + key + `","value":{"stringValue":"` + value + `"}}`
}

func intAttr(key string, value int) string {
	return fmt.Sprintf(`{"key":%q,"value":{"intValue":"%d"}}`, key, value)
}

// hostCall adds the attribute sealab.host_service to a span of a call.
func hostCall(span, host string) string {
	return strings.Replace(span, `"attributes":[`, `"attributes":[`+strAttr2("sealab.host_service", host)+",", 1)
}

// callSpan is the Linker's span of a call into service, which starts ms after
// noon and lasts dur milliseconds.
func callSpan(trace, id, service, endpoint string, status, up, down, ms, dur int) string {
	start := noon.Add(time.Duration(ms) * time.Millisecond).UnixNano()
	end := start + int64(dur)*int64(time.Millisecond)
	return fmt.Sprintf(`{"traceId":%q,"spanId":%q,"name":"%s/%s","startTimeUnixNano":"%d","endTimeUnixNano":"%d","attributes":[%s]}`,
		trace, id, service, endpoint, start, end, strings.Join([]string{
			strAttr2("sealab.service", service), strAttr2("sealab.endpoint", endpoint),
			intAttr("http.response.status_code", status), intAttr("sealab.bytes_up", up), intAttr("sealab.bytes_down", down)}, ","))
}

// speakerLine is an export of the Linker's: the speaker of its resource is
// system.
func speakerLine(speaker, path string, spans ...string) string {
	return `{"export":{"resourceSpans":[{"resource":{"attributes":[` + strAttr2("sealab.speaker", speaker) + `]},"scopeSpans":[{"scope":{},"spans":[` + strings.Join(spans, ",") + `]}]}]},"path":"` + path + `","signal":"traces","at":"2026-12-14T12:00:00Z","cursor":"c"}`
}

const (
	callRealmPath = "/rrrr0001"
	callerTwoPath = "/rrrr0001/tttt0002"
)

// serviceRealm is the answer of Show for the realm team: a name that leads to
// a name of the root, and a name that the daemon web serves.
func serviceRealm(id string) (int, string) {
	return 200, `{"id":"` + id + `","name":"team","services":[
	 {"name":"bsky.read","protocol":"bsky/v1","to":"bsky.read"},
	 {"name":"notes","source":"daemon web"},
	 {"name":"other","protocol":"o/v1","to":"other"}]}`
}

// serviceHost is a host whose realm team holds the names of serviceRealm, with
// three calls into bsky.read and one into other, and a span of a task that
// says it is a call.
func serviceHost() *host {
	h := teamHost()
	h.realmShow = serviceRealm
	h.tasks = strings.Replace(fourTasks, "]}", `],"daemons":[{"id":"dddd0001","name":"web","realm":"team","state":"running","serve":["notes"],"task":"tttt0009"}]}`, 1)
	h.describe = map[string]string{"bsky.read": `{"service":"bsky.read","endpoints":[{"name":"Profile"},{"name":"Feed"}]}`}
	h.byPath = map[string][]string{callRealmPath: {
		speakerLine("system", leadPath,
			callSpan(traceA, sid(1), "bsky.read", "Profile", 200, 512, 2048, 0, 300),
			callSpan(traceB, sid(2), "other", "Skipped", 200, 1, 1, 30000, 10),
			callSpan(traceB, sid(3), "bsky.read", "Feed", 500, 10, 20, 60000, 1500)),
		speakerLine("task", leadPath, callSpan(traceB, sid(4), "bsky.read", "Secret", 200, 1, 1, 70000, 10)),
		speakerLine("system", callerTwoPath, callSpan(traceC, sid(5), "bsky.read", "Profile", 404, 0, 0, 120000, 5)),
	}}
	return h
}

func serviceScreen(t *testing.T, h *host, v rex.View, opts ...Option) tcell.SimulationScreen {
	t.Helper()
	sim, _ := sizedView(t, serveHost(t, h), v, 140, 30, opts...)
	return sim
}

var teamService = rex.View{Kind: rex.Service, ID: "bsky.read", Realm: "rrrr0001"}

// The upper part has the name, the protocol, the source and the endpoints of
// the description. The lower part has a line for each call into the name from
// the realm and below, the oldest first: the time, the caller by its label and
// else its id, the endpoint, the status, the duration and the bytes each way.
// A call of another name, and a span of a task, are none of them.
func TestTheViewOfAServiceShowsItsFactsAndItsCalls(t *testing.T) {
	h := serviceHost()
	sim := serviceScreen(t, h, teamService)
	wait(t, sim, "service   bsky.read")
	wait(t, sim, "protocol  bsky/v1")
	wait(t, sim, "realm     team")
	wait(t, sim, "source    bsky.read")
	wait(t, sim, "endpoints Profile, Feed")
	wait(t, sim, clockSec(0), "lead", "Profile", "200", "0.3s", "512 B", "2.0 KiB")
	wait(t, sim, clockSec(60000), "lead", "Feed", "500", "1.5s", "10 B", "20 B")
	wait(t, sim, clockSec(120000), "tttt0002", "Profile", "404", "5ms", "0 B", "0 B")
	if a, b, c := rowOf(t, sim, clockSec(0)), rowOf(t, sim, clockSec(60000)), rowOf(t, sim, clockSec(120000)); !(a < b && b < c) {
		t.Errorf("the calls are on rows %d, %d and %d: the newest is not last", a, b, c)
	}
	screenLacks(t, sim, "Skipped")
	screenLacks(t, sim, "Secret")
	wait(t, sim, "3 calls")
	if got := h.follows(); len(got) != 1 || got[0] != "/rrrr0001 traces" {
		t.Errorf("Follow was called for %q", got)
	}
	if got := h.lasts(); !reflect.DeepEqual(got, []int{maxExports}) {
		t.Errorf("Follow asked for last %v, want [%d]", got, maxExports)
	}
}

// served is a call that the server of a connection states, which starts ms
// after noon and lasts 700 milliseconds.
func served(path, span string, ms int) readapi.ServedCall {
	return readapi.ServedCall{Path: path, Service: "bsky.read", Endpoint: "Timeline", TraceID: traceA, SpanID: span,
		Start: noon.Add(time.Duration(ms) * time.Millisecond).Format(time.RFC3339Nano), DurationNS: int64(700 * time.Millisecond)}
}

// A call by a tether, which Calls gives, is a line with the columns of a
// relayed call, with "-" for the status and the bytes that the server states
// none of, and the connection is no line. A read that gives a call again adds none, and a
// call that comes later joins.
func TestTheViewOfAServiceShowsTheCallsThatServersState(t *testing.T) {
	h := serviceHost()
	connection := callSpan(traceA, sid(9), "bsky.read", "Tunnel", 200, 1, 1, 80000, 10)
	connection = strings.Replace(connection, `"name":"bsky.read/Tunnel"`, `"name":"sealab.connection"`, 1)
	h.byPath[callRealmPath] = append(h.byPath[callRealmPath], speakerLine("system", leadPath, connection))
	var mu sync.Mutex
	filled := served(leadPath, sid(19), 20000)
	filled.Endpoint, filled.Status, filled.BytesUp, filled.BytesDown = "Profile", 409, ptr(3<<10), ptr(0)
	calls := []readapi.ServedCall{filled, served(leadPath, sid(20), 30000)}
	var asked []readapi.CallsInput
	h.calls = func(in readapi.CallsInput) readapi.CallsOutput {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, in)
		return readapi.CallsOutput{Calls: slices.Clone(calls)}
	}
	sim := serviceScreen(t, h, teamService)
	wait(t, sim, clockSec(20000), "lead", "Profile", "409", "0.7s", "3.0 KiB", "0 B")
	wait(t, sim, clockSec(30000), "lead", "Timeline", "-", "0.7s", "-", "-")
	wait(t, sim, "5 calls")
	screenLacks(t, sim, "Tunnel")
	waitFor(t, "a second read of Calls", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(asked) > 1
	})
	mu.Lock()
	calls = append(calls, served(callerTwoPath, sid(21), 130000))
	mu.Unlock()
	wait(t, sim, clockSec(130000), "tttt0002", "Timeline")
	wait(t, sim, "6 calls")
	mu.Lock()
	defer mu.Unlock()
	if want := (readapi.CallsInput{Service: "bsky.read", Path: callRealmPath}); asked[0] != want {
		t.Errorf("Calls was asked %+v, want %+v", asked[0], want)
	}
}

// The view holds the newest 200 calls and follows: a call that comes joins at
// the bottom, with the selection.
func TestTheViewOfAServiceHoldsTheNewest200AndFollows(t *testing.T) {
	h := serviceHost()
	var spans []string
	for i := range 250 {
		spans = append(spans, callSpan(traceA, sid(i+1), "bsky.read", fmt.Sprintf("E%03d", i), 200, 1, 1, i*1000, 1))
	}
	h.byPath[callRealmPath] = []string{speakerLine("system", leadPath, spans...)}
	sim := serviceScreen(t, h, teamService)
	wait(t, sim, "newest 200 of 250 calls")
	selected(t, sim, "E249")
	h.feed <- speakerLine("system", leadPath, callSpan(traceA, sid(251), "bsky.read", "E250", 200, 1, 1, 250000, 1))
	wait(t, sim, "newest 200 of 251 calls")
	selected(t, sim, "E250")
	key(sim, tcell.KeyUp, 0)
	selected(t, sim, "E249")
	h.feed <- speakerLine("system", leadPath, callSpan(traceA, sid(252), "bsky.read", "E251", 200, 1, 1, 251000, 1))
	wait(t, sim, "E251")
	selected(t, sim, "E249")
}

// Enter opens the trace at the call's span, o the task that called, and d,
// for a name that a daemon serves, the running task of the daemon.
func TestEnterOAndDOpenTheTraceTheCallerAndTheDaemon(t *testing.T) {
	h := serviceHost()
	s := rextest.New(t, "")
	socket := serveHost(t, h)
	sim, _ := sizedView(t, socket, teamService, 140, 30, WithRex(stubRex(t, s, socket)))
	wait(t, sim, "tttt0002", "Profile", "404")
	selected(t, sim, "tttt0002")
	key(sim, tcell.KeyEnter, 0)
	waitFor(t, "the first call", func() bool { return len(s.Calls()) == 1 })
	rune_(sim, 'o')
	waitFor(t, "the second call", func() bool { return len(s.Calls()) == 2 })
	key(sim, tcell.KeyUp, 0)
	selected(t, sim, "1.5s")
	rune_(sim, 'o')
	waitFor(t, "the third call", func() bool { return len(s.Calls()) == 3 })
	want := [][]string{
		openView(socket, "below", ownBlock, rex.View{Kind: rex.Trace, ID: traceC, Span: sid(5)}),
		open(socket, "below", pane(1), "tttt0002"),
		open(socket, "below", pane(2), "tttt0001"),
	}
	if got := s.Calls(); !reflect.DeepEqual(got, want) {
		t.Errorf("rex got\n%q\nwant\n%q", got, want)
	}
	// This name leads to a name of the root: no daemon serves it.
	rune_(sim, 'd')
	wait(t, sim, "no daemon and no task of this realm serves bsky.read")
	if n := len(s.Calls()); n != 3 {
		t.Errorf("d opened a view: %d calls of rex", n)
	}
}

// A name that a daemon serves has the daemon as its source, no endpoints, and
// d opens the daemon's running task; a daemon with no task opens none.
func TestDOpensTheRunningTaskOfTheDaemonThatServesTheName(t *testing.T) {
	h := serviceHost()
	s := rextest.New(t, "")
	socket := serveHost(t, h)
	notes := rex.View{Kind: rex.Service, ID: "notes", Realm: "rrrr0001"}
	sim, _ := sizedView(t, socket, notes, 140, 30, WithRex(stubRex(t, s, socket)))
	wait(t, sim, "protocol  -")
	wait(t, sim, "source    daemon web")
	wait(t, sim, "endpoints -")
	rune_(sim, 'd')
	waitFor(t, "the call", func() bool { return len(s.Calls()) == 1 })
	if got, want := s.Calls()[0], open(socket, "below", ownBlock, "tttt0009"); !reflect.DeepEqual(got, want) {
		t.Errorf("rex got\n%q\nwant\n%q", got, want)
	}
	h.mu.Lock()
	h.tasks = strings.Replace(h.tasks, `,"task":"tttt0009"`, "", 1)
	h.mu.Unlock()
	wait(t, sim, "source    daemon web")
	waitFor(t, "the lists without the task", func() bool {
		rune_(sim, 'd')
		return strings.Contains(strings.Join(text(sim), "\n"), "the daemon web has no running task")
	})
}

// A call from a path that the lists do not hold has no task to open.
func TestOOnACallOfAnUnknownTaskOpensNothing(t *testing.T) {
	h := serviceHost()
	h.byPath[callRealmPath] = []string{speakerLine("system", "/rrrr0001/zzzz0001", callSpan(traceA, sid(1), "bsky.read", "Profile", 200, 1, 1, 0, 1))}
	s := rextest.New(t, "")
	socket := serveHost(t, h)
	sim, _ := sizedView(t, socket, teamService, 140, 30, WithRex(stubRex(t, s, socket)))
	wait(t, sim, "zzzz0001", "Profile")
	rune_(sim, 'o')
	wait(t, sim, "the lists do not hold the task of this call: o opens no view")
	if n := len(s.Calls()); n != 0 {
		t.Errorf("o opened a view: %d calls of rex", n)
	}
}

// Enter on a service line of the view of a realm opens the view of that
// service, in a pane of Rex or in place of the realm; Esc comes back.
func TestEnterOnAServiceOfARealmOpensTheViewOfTheService(t *testing.T) {
	h := serviceHost()
	s := rextest.New(t, "")
	socket := serveHost(t, h)
	sim, _ := sizedView(t, socket, rex.View{Kind: rex.Realm, ID: "rrrr0001"}, 140, 30, WithRex(stubRex(t, s, socket)))
	wait(t, sim, "reaches   3  bsky.read, notes, other")
	key(sim, tcell.KeyTab, 0)
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "  bsky.read  bsky/v1  bsky.read")
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyEnter, 0)
	waitFor(t, "the call", func() bool { return len(s.Calls()) == 1 })
	if got, want := s.Calls()[0], openView(socket, "below", ownBlock, rex.View{Kind: rex.Service, ID: "notes", Realm: "rrrr0001"}); !reflect.DeepEqual(got, want) {
		t.Errorf("rex got\n%q\nwant\n%q", got, want)
	}

	// With no Rex the view takes the screen, and Esc gives the realm back.
	sim, _ = sizedView(t, socket, rex.View{Kind: rex.Realm, ID: "rrrr0001"}, 140, 30)
	wait(t, sim, "reaches   3")
	key(sim, tcell.KeyTab, 0)
	key(sim, tcell.KeyEnter, 0)
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "service   bsky.read")
	wait(t, sim, "tttt0002", "Profile", "404")
	wantBar(t, sim, 140, "q Quit  Esc Back  ⏎ Open  o Task  d Daemon", "3 calls")
	key(sim, tcell.KeyEscape, 0)
	wait(t, sim, "reaches   3")
}

// With no realm, the view of a name of the root is the view at the path
// "/": the calls from every realm.
func TestTheViewOfANameOfTheRootReadsThePathSlash(t *testing.T) {
	h := serviceHost()
	h.describe = map[string]string{h.read: `{"service":"` + h.read + `","protocol":"` + readapi.Protocol + `","endpoints":[{"name":"Trace"},{"name":"Follow"}]}`}
	h.byPath = map[string][]string{"/": {
		speakerLine("system", leadPath, hostCall(callSpan(traceA, sid(1), "claude", "Trace", 200, 10, 20, 0, 40), h.read)),
		speakerLine("system", "/rrrr0001/rrrr0002/tttt0003", hostCall(callSpan(traceB, sid(2), h.read, "Follow", 200, 10, 20, 60000, 40), h.read)),
		speakerLine("system", leadPath, callSpan(traceC, sid(3), h.read, "Served", 200, 1, 1, 90000, 1)),
	}}
	var mu sync.Mutex
	var asked []readapi.CallsInput
	h.calls = func(in readapi.CallsInput) readapi.CallsOutput {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, in)
		return readapi.CallsOutput{Calls: []readapi.ServedCall{served(leadPath, sid(20), 30000)}}
	}
	s := rextest.New(t, "")
	socket := serveHost(t, h)
	sim, _ := sizedView(t, socket, rex.View{Kind: rex.Service, ID: h.read}, 140, 30, WithRex(stubRex(t, s, socket)))
	wait(t, sim, "service   "+h.read)
	wait(t, sim, "protocol  "+readapi.Protocol)
	wait(t, sim, "endpoints Trace, Follow")
	screenLacks(t, sim, "source")
	wait(t, sim, clockSec(0), "lead", "Trace", "200")
	wait(t, sim, clockSec(60000), "worker", "Follow", "200")
	// A span of a call into a server has no sealab.host_service when the root
	// does not bind the name.
	screenLacks(t, sim, "Served")
	wait(t, sim, clockSec(30000), "lead", "Timeline")
	mu.Lock()
	if want := (readapi.CallsInput{Service: h.read, Path: "/"}); asked[0] != want {
		t.Errorf("Calls was asked %+v, want %+v", asked[0], want)
	}
	mu.Unlock()
	if got := h.follows(); len(got) != 1 || got[0] != "/ traces" {
		t.Errorf("Follow was called for %q", got)
	}
	rune_(sim, 'd')
	wait(t, sim, "d opens the task that serves a name that a realm holds")
	rune_(sim, 'o')
	waitFor(t, "the call", func() bool { return len(s.Calls()) == 1 })
	if got, want := s.Calls()[0], open(socket, "below", ownBlock, "tttt0003"); !reflect.DeepEqual(got, want) {
		t.Errorf("rex got\n%q\nwant\n%q", got, want)
	}
}

// ReadService gives the rows of the first picture: the newest calls into the
// name, the oldest first, with the count of the older ones that it leaves out.
func TestReadServiceGivesTheCallsAsRows(t *testing.T) {
	h := serviceHost()
	socket := serveHost(t, h)
	rows, err := ReadService(context.Background(), socket, teamService, 0)
	if err != nil {
		t.Fatal(err)
	}
	up, down := int64(512), int64(2048)
	zero := int64(0)
	want := &ServiceRows{Service: "bsky.read", Calls: []CallRow{
		{Start: "2026-12-14T12:00:00Z", Caller: "lead", Task: "tttt0001", Endpoint: "Profile", Status: 200, DurationNS: 300e6, BytesUp: &up, BytesDown: &down, TraceID: traceA, SpanID: sid(1)},
		{Start: "2026-12-14T12:01:00Z", Caller: "lead", Task: "tttt0001", Endpoint: "Feed", Status: 500, DurationNS: 1500e6, BytesUp: ptr(10), BytesDown: ptr(20), TraceID: traceB, SpanID: sid(3)},
		{Start: "2026-12-14T12:02:00Z", Caller: "tttt0002", Task: "tttt0002", Endpoint: "Profile", Status: 404, DurationNS: 5e6, BytesUp: &zero, BytesDown: &zero, TraceID: traceC, SpanID: sid(5)},
	}}
	if !reflect.DeepEqual(rows, want) {
		got, _ := json.Marshal(rows)
		w, _ := json.Marshal(want)
		t.Errorf("rows\n%s\nwant\n%s", got, w)
	}
	rows, err = ReadService(context.Background(), socket, teamService, 2)
	if err != nil || len(rows.Calls) != 2 || rows.Omitted != 1 || rows.Calls[0].Endpoint != "Feed" {
		t.Errorf("with last 2: %+v, %v", rows, err)
	}
	if got := h.lasts(); got[0] != maxExports {
		t.Errorf("Follow asked for last %v", got)
	}
	if _, err := ReadService(context.Background(), socket, rex.View{Kind: rex.Service, ID: "nothere", Realm: "rrrr0001"}, 0); err == nil || !strings.HasPrefix(err.Error(), "not_found: ") {
		t.Errorf("a name that the realm lacks: %v", err)
	}
}

func ptr(n int64) *int64 { return &n }

// A call that a server states as failed is a row of an error.
func TestReadServiceGivesAFailedCallThatAServerStates(t *testing.T) {
	h := serviceHost()
	failed := served(leadPath, sid(20), 30000)
	failed.Error = true
	h.calls = func(readapi.CallsInput) readapi.CallsOutput {
		return readapi.CallsOutput{Calls: []readapi.ServedCall{failed}}
	}
	rows, err := ReadService(context.Background(), serveHost(t, h), teamService, 0)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(rows.Calls, func(c CallRow) bool { return c.SpanID == sid(20) })
	if i < 0 || !rows.Calls[i].Error {
		t.Errorf("the rows are %+v, want a failed row of the server's call", rows.Calls)
	}
}

// The rows of a name of the root hold the calls that servers state, with
// the status and the bytes that each states.
func TestReadNameOfTheRootGivesTheCallsThatServersState(t *testing.T) {
	h := serviceHost()
	stated := served(leadPath, sid(20), 30000)
	stated.Status, stated.BytesUp, stated.BytesDown = 200, ptr(0), ptr(7)
	h.calls = func(readapi.CallsInput) readapi.CallsOutput {
		return readapi.CallsOutput{Calls: []readapi.ServedCall{stated}}
	}
	rows, err := ReadService(context.Background(), serveHost(t, h), rex.View{Kind: rex.Service, ID: h.read}, 0)
	if err != nil || len(rows.Calls) != 1 {
		t.Fatalf("the rows are %+v, %v, want the server's call", rows, err)
	}
	if c := rows.Calls[0]; c.Status != 200 || c.BytesUp == nil || *c.BytesUp != 0 || c.BytesDown == nil || *c.BytesDown != 7 {
		t.Errorf("the row is %+v", c)
	}
}

// An inward name REALM/NAME2 is served by a daemon of the realm REALM below:
// d opens that daemon's running task, and so does Ctrl-D, in a new tab.
func TestDOnAnInwardNameOpensTheDaemonOfTheRealmBelow(t *testing.T) {
	h := serviceHost()
	h.realmShow = func(id string) (int, string) {
		return 200, `{"id":"` + id + `","name":"team","services":[{"name":"deep","source":"below/api"}]}`
	}
	h.tasks = strings.Replace(fourTasks, "]}", `],"daemons":[
	 {"id":"dddd0002","name":"api","realm":"team/below","state":"running","serve":["api"],"task":"tttt0008"},
	 {"id":"dddd0003","name":"api","realm":"team","state":"running","serve":["api"],"task":"tttt0007"}]}`, 1)
	s := rextest.New(t, "")
	socket := serveHost(t, h)
	deep := rex.View{Kind: rex.Service, ID: "deep", Realm: "rrrr0001"}
	sim, _ := sizedView(t, socket, deep, 140, 30, WithRex(stubRex(t, s, socket)))
	wait(t, sim, "source    below/api")
	rune_(sim, 'd')
	waitFor(t, "the call", func() bool { return len(s.Calls()) == 1 })
	if got, want := s.Calls()[0], open(socket, "below", ownBlock, "tttt0008"); !reflect.DeepEqual(got, want) {
		t.Errorf("rex got\n%q\nwant\n%q", got, want)
	}
	key(sim, tcell.KeyCtrlD, 0)
	waitFor(t, "the second call", func() bool { return len(s.Calls()) == 2 })
	if got, want := s.Calls()[1], openWhere(socket, "tab", rex.View{Kind: rex.Task, ID: "tttt0008"}); !reflect.DeepEqual(got, want) {
		t.Errorf("rex got\n%q\nwant\n%q", got, want)
	}
}

// A path reads no bind: d opens no daemon for a path that ends at a name that
// the last realm holds inward, from a realm below it.
func TestDOnAPathToAnInwardNameOfTheLastRealmOpensNothing(t *testing.T) {
	h := serviceHost()
	h.realms = `{"realms":[{"id":"rrrr0001","name":"team"},{"id":"rrrr0002","name":"svc"},{"id":"rrrr0003","name":"svc/bsky"},{"id":"rrrr0004","name":"svc/bsky/read"}]}`
	h.realmShow = func(id string) (int, string) {
		switch id {
		case "svc":
			return 200, `{"id":"rrrr0002","name":"svc","services":[{"name":"bsky.read","source":"bsky/read"}]}`
		case "svc/bsky":
			return 200, `{"id":"rrrr0003","name":"svc/bsky","services":[{"name":"read","source":"read/api"}]}`
		}
		return 200, `{"id":"` + id + `","name":"team","services":[{"name":"bsky.read","to":"bsky.read","source":"/svc/bsky.read"}]}`
	}
	h.tasks = strings.Replace(fourTasks, "]}", `],"daemons":[
	 {"id":"dddd0002","name":"api","realm":"svc/bsky/read","state":"running","serve":["api"],"task":"tttt0008"},
	 {"id":"dddd0003","name":"api","realm":"svc/bsky","state":"running","serve":["api"],"task":"tttt0007"}]}`, 1)
	s := rextest.New(t, "")
	socket := serveHost(t, h)
	read := rex.View{Kind: rex.Service, ID: "bsky.read", Realm: "rrrr0001"}
	sim, _ := sizedView(t, socket, read, 140, 30, WithRex(stubRex(t, s, socket)))
	wait(t, sim, "source    /svc/bsky.read")
	waitFor(t, "the refusal", func() bool {
		rune_(sim, 'd')
		return strings.Contains(strings.Join(text(sim), "\n"), "no daemon and no task of this realm serves bsky.read")
	})
	if got := s.Calls(); len(got) != 0 {
		t.Errorf("rex got %q", got)
	}
}

// A name that leads to a name of the host that the root binds inward has both:
// its source is /REALM/NAME2, a path from the root.
func TestDOnANameThatTheRootBindsOpensTheDaemonOfTheRealmBelowTheRoot(t *testing.T) {
	h := serviceHost()
	h.realmShow = func(id string) (int, string) {
		return 200, `{"id":"` + id + `","name":"team","services":[{"name":"bsky.read","to":"bsky.read","source":"/atrt/read"}]}`
	}
	h.tasks = strings.Replace(fourTasks, "]}", `],"daemons":[
	 {"id":"dddd0002","name":"read","realm":"team/atrt","state":"running","serve":["read"],"task":"tttt0008"},
	 {"id":"dddd0003","name":"read","realm":"atrt","state":"running","serve":["read"],"task":"tttt0007"}]}`, 1)
	s := rextest.New(t, "")
	socket := serveHost(t, h)
	read := rex.View{Kind: rex.Service, ID: "bsky.read", Realm: "rrrr0001"}
	sim, _ := sizedView(t, socket, read, 140, 30, WithRex(stubRex(t, s, socket)))
	wait(t, sim, "source    /atrt/read")
	rune_(sim, 'd')
	waitFor(t, "the call", func() bool { return len(s.Calls()) == 1 })
	if got, want := s.Calls()[0], open(socket, "below", ownBlock, "tttt0007"); !reflect.DeepEqual(got, want) {
		t.Errorf("rex got\n%q\nwant\n%q", got, want)
	}
}

// The source of a name that a realm holds from above is a path from the root: d
// opens the daemon at its end, and not one of the same path below the realm.
func TestDOnANameHeldFromAboveOpensTheDaemonOfARealmAbove(t *testing.T) {
	for _, c := range []struct{ name, source, daemons, task string }{
		{"a name that the realm above serves", "/team/notes", `{"id":"dddd0001","name":"web","realm":"team","state":"running","serve":["notes"],"task":"tttt0009"}`, "tttt0009"},
		{"an inward name of the realm above", "/team/below/api", `{"id":"dddd0003","name":"api","realm":"team/sub/below","state":"running","serve":["api"],"task":"tttt0007"},{"id":"dddd0002","name":"api","realm":"team/below","state":"running","serve":["api"],"task":"tttt0008"}`, "tttt0008"},
		// At a task's socket the path starts at the task's own realm, whose
		// daemons have no realm in the lists.
		{"a name of the task's own realm", "/notes", `{"id":"dddd0001","name":"web","state":"running","serve":["notes"],"task":"tttt0009"}`, "tttt0009"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := serviceHost()
			h.realmShow = func(id string) (int, string) {
				return 200, `{"id":"` + id + `","name":"team/sub","services":[{"name":"notes","source":"` + c.source + `"}]}`
			}
			h.tasks = strings.Replace(fourTasks, "]}", `],"daemons":[`+c.daemons+`]}`, 1)
			s := rextest.New(t, "")
			socket := serveHost(t, h)
			notes := rex.View{Kind: rex.Service, ID: "notes", Realm: "rrrr0002"}
			sim, _ := sizedView(t, socket, notes, 140, 30, WithRex(stubRex(t, s, socket)))
			wait(t, sim, "source    "+c.source)
			rune_(sim, 'd')
			waitFor(t, "the call", func() bool { return len(s.Calls()) == 1 })
			if got, want := s.Calls()[0], open(socket, "below", ownBlock, c.task); !reflect.DeepEqual(got, want) {
				t.Errorf("rex got\n%q\nwant\n%q", got, want)
			}
		})
	}
}

// d opens the task that serves a name: of this realm, and of a realm below that
// an inward name leads to.
func TestDOpensTheTaskThatServesTheName(t *testing.T) {
	for what, show := range map[string]func(id string) (int, string){
		"of this realm": func(id string) (int, string) {
			return 200, `{"id":"` + id + `","name":"team","services":[{"name":"deep","source":"task tttt0008"}]}`
		},
		"below": func(id string) (int, string) {
			if id == "team/below" {
				return 200, `{"id":"` + id + `","name":"team/below","services":[{"name":"api","source":"task tttt0008"}]}`
			}
			return 200, `{"id":"` + id + `","name":"team","services":[{"name":"deep","source":"below/api"}]}`
		},
	} {
		t.Run(what, func(t *testing.T) {
			h := serviceHost()
			h.realmShow = show
			s := rextest.New(t, "")
			socket := serveHost(t, h)
			deep := rex.View{Kind: rex.Service, ID: "deep", Realm: "rrrr0001"}
			sim, _ := sizedView(t, socket, deep, 140, 30, WithRex(stubRex(t, s, socket)))
			wait(t, sim, "source    ")
			rune_(sim, 'd')
			waitFor(t, "the call", func() bool { return len(s.Calls()) == 1 })
			if got, want := s.Calls()[0], open(socket, "below", ownBlock, "tttt0008"); !reflect.DeepEqual(got, want) {
				t.Errorf("rex got\n%q\nwant\n%q", got, want)
			}
		})
	}
}

// Show gives each name as a path (point 8 of the forms), and a span names the
// service with no "/" first: the view that Enter opens finds the calls.
func TestEnterOnAPathOfARealmOpensTheViewWithItsCalls(t *testing.T) {
	h := serviceHost()
	h.realmShow = func(id string) (int, string) {
		status, body := serviceRealm(id)
		return status, strings.NewReplacer(`"name":"bsky`, `"name":"/bsky`, `"name":"notes`, `"name":"/notes`, `"name":"other`, `"name":"/other`, `"to":"`, `"to":"/`).Replace(body)
	}
	sim, _ := sizedView(t, serveHost(t, h), rex.View{Kind: rex.Realm, ID: "rrrr0001"}, 140, 30)
	wait(t, sim, "reaches   3")
	key(sim, tcell.KeyTab, 0)
	key(sim, tcell.KeyEnter, 0)
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "service   bsky.read")
	wait(t, sim, "tttt0002", "Profile", "404")
	wantBar(t, sim, 140, "q Quit  Esc Back  ⏎ Open  o Task  d Daemon", "3 calls")
}

// The view of a name that leads to the intake of telemetry says that the Linker
// makes no span of its calls. Where the name leads decides, and not its
// spelling: a realm can bind the job /s/telemetry to another server. A view that
// holds calls never says it. In a task, Explain stops above the task's realm,
// and only the path below /sys then says that the name leads to the intake.
func TestTheViewOfTheIntakeSaysWhyItShowsNoCalls(t *testing.T) {
	const (
		toIntake = `{"steps":[],"end":"server","realm":"sys/telemetry","name":"write"}`
		toOther  = `{"steps":[],"end":"server","realm":"team/collector","name":"intake"}`
		above    = `{"steps":[{"from":"/x"}],"end":"above"}`
		// A realm below the task's realm binds the name to the intake that
		// the task's realm holds.
		heldAbove = `{"steps":[{"from":"/s/telemetry","path":"/sys/telemetry/write"},{"from":"/sys/telemetry/write"}],"end":"above"}`
	)
	for _, c := range []struct {
		what, name, end string
		calls, says     bool
	}{
		{"the job", "s/telemetry", toIntake, false, true},
		{"the path below /sys", "sys/telemetry/write", toIntake, false, true},
		{"the Linker's own name", "telemetry/write", toIntake, false, true},
		{"the path below /sys in a task", "sys/telemetry/write", above, false, true},
		{"the job in a task", "s/telemetry", above, false, false},
		{"the job below a task that holds the intake", "s/telemetry", heldAbove, false, true},
		{"the job to another server", "s/telemetry", toOther, false, false},
		{"the job to another server with calls", "s/telemetry", toOther, true, false},
		{"the intake with calls", "s/telemetry", toIntake, true, false},
	} {
		t.Run(c.what, func(t *testing.T) {
			h := serviceHost()
			h.realmShow = func(id string) (int, string) {
				return 200, `{"id":"` + id + `","name":"team","services":[{"name":"` + c.name + `","protocol":"o/v1","to":"` + c.name + `"}]}`
			}
			h.explain = func(string, string) string { return c.end }
			if c.end == above || c.end == heldAbove {
				// The socket of a task, which lists the name.
				h.self, h.listed = "tttt0001", `,{"service":"/`+c.name+`"}`
				if c.end == heldAbove {
					h.listed += `,{"service":"/sys/telemetry/write"}`
				}
			}
			if c.calls {
				h.byPath = map[string][]string{callRealmPath: {
					speakerLine("system", leadPath, callSpan(traceA, sid(1), c.name, "Traces", 200, 1, 1, 0, 5)),
				}}
			}
			sim := serviceScreen(t, h, rex.View{Kind: rex.Service, ID: c.name, Realm: "rrrr0001"})
			// A line of the holders says that the view has the answers of Explain.
			wait(t, sim, "team", "/"+c.name)
			// The facts of the name, which the note waits for.
			wait(t, sim, "protocol  o/v1")
			if c.calls {
				wait(t, sim, clockSec(0), "lead", "Traces")
			}
			if c.says {
				wait(t, sim, "no calls", "the Linker makes no span of a call of "+c.name)
			} else {
				screenLacks(t, sim, "no calls")
			}
		})
	}
}
