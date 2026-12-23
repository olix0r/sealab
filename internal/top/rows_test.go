package top

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/rex"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

// readJSON reads the rows of the view and returns them as the command prints
// them, decoded.
func readJSON(t *testing.T, socket string, v rex.View) map[string]any {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	rows, err := ReadRows(ctx, socket, v, 0)
	if err != nil {
		t.Fatalf("ReadRows: %v", err)
	}
	return decoded(t, rows)
}

func decoded(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(string(b), "\n\x1b") {
		t.Fatalf("the object has a raw control character: %q", b)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("%q: %v", b, err)
	}
	return m
}

// spansOf returns the rows of an object.
func spansOf(t *testing.T, m map[string]any) []map[string]any {
	t.Helper()
	list, ok := m["spans"].([]any)
	if !ok {
		t.Fatalf("the object has no list spans: %v", m)
	}
	var out []map[string]any
	for _, r := range list {
		out = append(out, r.(map[string]any))
	}
	return out
}

// summary writes a row as the depth, the member that names it, and its count.
func summary(rows []map[string]any, name string) []string {
	var out []string
	for _, r := range rows {
		s, _ := r[name].(string)
		hidden, _ := r["hidden"].(float64)
		out = append(out, fmt.Sprintf("%d %s +%d", int(r["depth"].(float64)), s, int(hidden)))
	}
	return out
}

func codeOf(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return "?" + fmt.Sprint(err)
}

// The rows of the trace driverTrace are the lines of its first picture on a
// screen: the same spans, depths and counts. The first picture of a team
// calls no Follow.
func TestTheRowsOfATraceAreTheLinesOfItsFirstPicture(t *testing.T) {
	h := traceHost(driverTrace())
	socket := serveHost(t, h)
	m := readJSON(t, socket, rex.View{Kind: rex.Trace, ID: traceID})
	rows := spansOf(t, m)
	want := []string{"0 driver-earlyanswer +2", "1 worker +4", "1 reviewer +4"}
	if got := summary(rows, "label"); !reflect.DeepEqual(got, want) {
		t.Fatalf("the rows are %q, want %q", got, want)
	}
	if _, cut := m["cut"]; cut {
		t.Errorf("a whole trace has cut: %v", m)
	}
	if got := h.follows(); len(got) != 0 {
		t.Errorf("Follow was called for %q", got)
	}
	// The screen draws the same lines.
	sim, _ := traceScreen(t, serveHost(t, traceHost(driverTrace())), 140, 30, "")
	wait(t, sim, "driver-earlyanswer", "+2")
	wait(t, sim, "reviewer", "+4")
	var drawn []string
	re := regexp.MustCompile(`^team ( *)(\S+) .*\+(\d+) *$`)
	for _, l := range text(sim) {
		if m := re.FindStringSubmatch(strings.TrimRight(strings.TrimPrefix(l, "║"), " ║")); m != nil {
			n, _ := strconv.Atoi(m[3])
			drawn = append(drawn, fmt.Sprintf("%d %s +%d", len(m[1])/2, m[2], n))
		}
	}
	if !reflect.DeepEqual(drawn, want) {
		t.Errorf("the screen draws %q, the rows are %q", drawn, want)
	}
	// The members of a row.
	d := rows[0]
	for k, v := range map[string]any{"trace_id": traceID, "span_id": sid(2), "name": otlp.TaskSpanName, "task": "d", "label": "driver-earlyanswer", "realm": "team", "duration_ns": float64(2000 * time.Millisecond)} {
		if d[k] != v {
			t.Errorf("the first row has %s %v, want %v", k, d[k], v)
		}
	}
	for _, k := range []string{"start", "hidden"} {
		if _, ok := d[k]; !ok {
			t.Errorf("the first row has no %s: %v", k, d)
		}
	}
	for _, k := range []string{"open", "error", "tool", "command", "hidden_error"} {
		if _, ok := d[k]; ok {
			t.Errorf("the first row has %s: %v", k, d)
		}
	}
	// The realm is on each row of a task.
	if rows[1]["realm"] != "team" || rows[2]["realm"] != "team" {
		t.Errorf("a row of a task lacks its realm: %v %v", rows[1], rows[2])
	}
}

// An open span has no duration, and an error and the count of a hidden error
// show.
func TestAnOpenSpanHasNoDurationAndAnErrorShows(t *testing.T) {
	spans := driverTrace()
	spans[1].Open, spans[1].DurationNS = true, 0
	spans[len(spans)-1].Error = true
	rows := spansOf(t, readJSON(t, serveHost(t, traceHost(spans)), rex.View{Kind: rex.Trace, ID: traceID}))
	if _, ok := rows[0]["duration_ns"]; ok || rows[0]["open"] != true {
		t.Errorf("an open span is %v", rows[0])
	}
	if rows[2]["hidden_error"] != true {
		t.Errorf("the fold of a task with an error is %v", rows[2])
	}
}

// --span goes one level down: on the row of a task its folded children, and on
// the call that started a task the same rows as on the task.
func TestTheRowsBelowATaskAreItsChildrenEachFolded(t *testing.T) {
	h := traceHost(driverTrace())
	socket := serveHost(t, h)
	rows := spansOf(t, readJSON(t, socket, rex.View{Kind: rex.Trace, ID: traceID, Span: sid(110)}))
	if got, want := summary(rows, "name"), []string{"0 sealab.task +0", "1 session +3"}; !reflect.DeepEqual(got, want) {
		t.Errorf("below w1: %q, want %q", got, want)
	}
	if rows[0]["task"] != "w1" {
		t.Errorf("the row of the task is %v", rows[0])
	}
	// The call that started the driver has no line: its task has.
	rows = spansOf(t, readJSON(t, socket, rex.View{Kind: rex.Trace, ID: traceID, Span: sid(1)}))
	if got, want := summary(rows, "name"), []string{"0 sealab.task +0", "1 session +1", "2 sealab.task +4", "2 sealab.task +4"}; !reflect.DeepEqual(got, want) {
		t.Errorf("below the call of Spawn: %q, want %q", got, want)
	}
	// A session is a span of a task that is no task's life: one Follow for
	// each such task, and none for the call at the path "/".
	if got := h.follows(); !reflect.DeepEqual(got, []string{w1Path + " traces", dPath + " traces"}) {
		t.Errorf("Follow was called for %q", got)
	}
}

// On a turn with two tools of two names, of which one has a command, the rows
// are the tools with their names, and one Follow with once of the path of the
// task gave them.
func TestTheRowsBelowATurnHaveTheToolsAndOneFollowOfThePathWithOnce(t *testing.T) {
	spans := driverTrace()
	for i := range spans {
		if spans[i].SpanID == sid(114) {
			spans[i].Name = "think"
		}
	}
	h := traceHost(spans)
	h.byPath = map[string][]string{w1Path: {exportLine(w1Path,
		otlpSpan(traceID, sid(113), "tool", jsonAttr(toolAttr, "Bash"), jsonAttr(commandAttr, "go vet ./...\nsecond"+"\x1b[31m")),
		otlpSpan(traceID, sid(114), "tool", jsonAttr(toolAttr, "Think")))}}
	rows := spansOf(t, readJSON(t, serveHost(t, h), rex.View{Kind: rex.Trace, ID: traceID, Span: sid(112)}))
	if got, want := summary(rows, "name"), []string{"0 turn +0", "1 tool +0", "1 think +0"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("below the turn: %q, want %q", got, want)
	}
	if rows[1]["tool"] != "Bash" || rows[1]["command"] != "go vet ./..." {
		t.Errorf("the first tool is %v", rows[1])
	}
	if rows[2]["tool"] != "Think" || rows[2]["command"] != nil {
		t.Errorf("the second tool is %v", rows[2])
	}
	if got := h.follows(); !reflect.DeepEqual(got, []string{w1Path + " traces"}) {
		t.Errorf("Follow was called for %q", got)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.followed) != 1 || !strings.Contains(h.followed[0], `"once":true`) {
		t.Errorf("Follow was called as %q", h.followed)
	}
}

// A span that the trace does not hold is not_found.
func TestTheRowsBelowASpanThatTheTraceLacksAreNotFound(t *testing.T) {
	socket := serveHost(t, traceHost(driverTrace()))
	_, err := ReadRows(context.Background(), socket, rex.View{Kind: rex.Trace, ID: traceID, Span: sid(999)}, 0)
	if codeOf(err) != "not_found" {
		t.Errorf("the error is %v", err)
	}
}

// A read of Trace that fails makes the command fail with the service's code
// and no row, also when the other reads of the realm worked.
func TestAReadThatFailsForOneOfThreeTracesFailsTheCommand(t *testing.T) {
	traces, lines := jobs(3, false)
	h := realmHost(traces, lines...)
	h.failTraces = map[string]bool{fmt.Sprintf("%032x", 2): true}
	rows, err := ReadRows(context.Background(), serveHost(t, h), rex.View{Kind: rex.Host}, 0)
	if rows != nil || codeOf(err) != "unavailable" {
		t.Errorf("rows %v, error %v", rows, err)
	}
}

// A realm with three traces has one line for each, the oldest first, from one
// Follow with once and last 1,000 of the realm's path, and no other.
func TestTheRowsOfARealmAreOneLineForEachTrace(t *testing.T) {
	traces, lines := jobs(3, false)
	for _, spans := range traces {
		spans[0].Path = "/r/x"
	}
	h := realmHost(traces, lines...)
	h.byPath["/r"] = h.byPath["/"]
	rows := spansOf(t, readJSON(t, serveHost(t, h), rex.View{Kind: rex.Realm, ID: "r"}))
	if got, want := summary(rows, "name"), []string{"0 job-0 +0", "0 job-1 +0", "0 job-2 +0"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the rows are %q, want %q", got, want)
	}
	if got := h.follows(); !reflect.DeepEqual(got, []string{"/r traces"}) {
		t.Errorf("Follow was called for %q", got)
	}
	if got := h.lasts(); !reflect.DeepEqual(got, []int{1000}) {
		t.Errorf("last was %v", got)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !strings.Contains(h.followed[0], `"once":true`) {
		t.Errorf("Follow was called as %q", h.followed)
	}
}

// A realm with no trace has the object with an empty list.
func TestARealmWithNoTraceHasAnEmptyList(t *testing.T) {
	h := realmHost(map[string][]readapi.Span{})
	h.byPath["/r"] = nil
	m := readJSON(t, serveHost(t, h), rex.View{Kind: rex.Realm, ID: "r"})
	if b, _ := json.Marshal(m); string(b) != `{"spans":[]}` {
		t.Errorf("the object is %s", b)
	}
}

// The host has the traces of the path "/", and a trace of a team is one row
// with the count of all its spans, as on the screen, where a host with one
// trace opens it.
func TestTheRowsOfTheHostHaveATeamsTraceAsOneRow(t *testing.T) {
	traces := map[string][]readapi.Span{traceID: driverTrace(), traceA: {sp("/x", "task", sid(900), "", "job-0", -5000, 100)}}
	lines := []string{exportLine("/x", otlpSpan(traceA, sid(900), "job-0"))}
	h := realmHost(traces, append(lines, exportLine(dPath, otlpSpan(traceID, sid(2), otlp.TaskSpanName)))...)
	m := readJSON(t, serveHost(t, h), rex.View{Kind: rex.Host})
	rows := spansOf(t, m)
	if got, want := summary(rows, "name"), []string{"0 job-0 +0", "0 sealab.task +12"}; !reflect.DeepEqual(got, want) || rows[1]["label"] != "driver-earlyanswer" {
		t.Errorf("the rows are %v", rows)
	}
	if got := h.follows(); !reflect.DeepEqual(got, []string{"/ traces"}) {
		t.Errorf("Follow was called for %q", got)
	}
}

// A realm holds the newest 200 traces, and says so with cut.
func TestARealmOf201TracesHasTheNewest200AndCut(t *testing.T) {
	traces, lines := jobs(201, false)
	m := readJSON(t, serveHost(t, realmHost(traces, lines...)), rex.View{Kind: rex.Host})
	rows := spansOf(t, m)
	if len(rows) != 200 || m["cut"] != true || rows[0]["name"] != "job-1" || rows[199]["name"] != "job-200" {
		t.Errorf("%d rows, cut %v, first %v", len(rows), m["cut"], rows[0]["name"])
	}
}

// A task with two traces has the rows of both: the one that the lists name,
// and the one that an export of its path names. One Follow of its path reads
// both the traces and the attributes.
func TestTheRowsOfATaskHaveEachOfItsTraces(t *testing.T) {
	traces := map[string][]readapi.Span{traceA: agentTrace(leadPath, 0, 1, false), traceB: agentTrace(leadPath, 100, 1, false)}
	h := tracesHost(traces)
	h.tasks = strings.Replace(fourTasks, `"id":"tttt0001"`, `"id":"tttt0001","trace_id":"`+traceA+`"`, 1)
	h.byPath = map[string][]string{leadPath: {toolExport(leadPath, traceB, 112, "Bash", "make")}}
	rows := spansOf(t, readJSON(t, serveHost(t, h), rex.View{Kind: rex.Task, ID: "tttt0001"}))
	if got, want := summary(rows, "name"), []string{"0 session +3", "0 session +3"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the rows are %q, want %q", got, want)
	}
	if rows[0]["trace_id"] == rows[1]["trace_id"] || rows[0]["trace_id"] != traceB && rows[1]["trace_id"] != traceB {
		t.Errorf("the rows are of one trace, or lack the trace that the export named: %v", rows)
	}
	for _, r := range rows {
		if r["name"] == otlp.TaskSpanName {
			t.Errorf("the row of the task's own life shows: %v", r)
		}
	}
	if got := h.follows(); !reflect.DeepEqual(got, []string{leadPath + " traces"}) {
		t.Errorf("Follow was called for %q", got)
	}
}

// A name that holds a newline, an escape and a quote with a brace stays one
// value of one member.
func TestATextOfASenderCannotEndTheLineOrAddAMember(t *testing.T) {
	evil := "x\n\x1b[31m\"}],\"error\":true,\"y\":\"z"
	spans := driverTrace()
	spans[3].Name = evil
	h := traceHost(spans)
	h.byPath = map[string][]string{dPath: {exportLine(dPath, otlpSpan(traceID, sid(3), "session", jsonAttr(toolAttr, evil), jsonAttr(commandAttr, evil)))}}
	m := readJSON(t, serveHost(t, h), rex.View{Kind: rex.Trace, ID: traceID, Span: sid(2)})
	rows := spansOf(t, m)
	if len(m) != 1 || len(rows) != 4 {
		t.Fatalf("the object is %v", m)
	}
	if rows[1]["tool"] != oneLine(evil) {
		t.Errorf("the tool is %q", rows[1]["tool"])
	}
	if _, ok := rows[1]["error"]; ok {
		t.Errorf("a text added a member: %v", rows[1])
	}
}

// spanHost is a host whose driver has a session with an export that holds the
// parts of a span's detail.
func spanHost(export string) *host {
	h := traceHost(driverTrace())
	h.byPath = map[string][]string{dPath: {exportLine(dPath, export)}}
	return h
}

func readSpanJSON(t *testing.T, socket, trace, span string) map[string]any {
	t.Helper()
	got, err := ReadSpan(context.Background(), socket, trace, span)
	if err != nil {
		t.Fatalf("ReadSpan: %v", err)
	}
	m := decoded(t, got)
	if _, ok := m["span"].(map[string]any); !ok || len(m) != 1 {
		t.Fatalf("the object is %v", m)
	}
	return m["span"].(map[string]any)
}

// A span with attributes, events and links has each in the detail, and the
// members of a row but its depth and its counts.
func TestTheDetailOfASpanHasItsAttributesEventsAndLinks(t *testing.T) {
	export := `{"traceId":"` + traceID + `","spanId":"` + sid(3) + `","parentSpanId":"` + sid(2) + `","name":"session","kind":1,"startTimeUnixNano":"1797249600000000000","endTimeUnixNano":"1797249601000000000",` +
		`"status":{"code":2},"attributes":[` + jsonAttr("b.key", "two") + `,` + jsonAttr("a.key", "one") + `,{"key":"n","value":{"intValue":"7"}}],` +
		`"events":[{"timeUnixNano":"1797249600500000000","name":"ev","attributes":[` + jsonAttr("ek", "ev") + `]}],` +
		`"links":[{"traceId":"` + strings.Repeat("a", 32) + `","spanId":"` + sid(9) + `"}]}`
	span := readSpanJSON(t, serveHost(t, spanHost(export)), traceID, sid(3))
	attrs, _ := span["attributes"].(map[string]any)
	if !reflect.DeepEqual(attrs, map[string]any{"a.key": "one", "b.key": "two", "n": "7"}) {
		t.Errorf("the attributes are %v", span["attributes"])
	}
	for k, want := range map[string]any{"trace_id": traceID, "span_id": sid(3), "name": "session", "path": dPath, "speaker": "task", "parent_span_id": sid(2), "kind": "1", "status": "2"} {
		if span[k] != want {
			t.Errorf("%s is %v, want %v", k, span[k], want)
		}
	}
	events, _ := span["events"].([]any)
	links, _ := span["links"].([]any)
	if len(events) != 1 || len(links) != 1 {
		t.Fatalf("events %v, links %v", span["events"], span["links"])
	}
	if ev := events[0].(map[string]any); ev["name"] != "ev" || ev["attributes"].(map[string]any)["ek"] != "ev" || ev["time"] == nil {
		t.Errorf("the event is %v", ev)
	}
	if l := links[0].(map[string]any); l["trace_id"] != strings.Repeat("a", 32) || l["span_id"] != sid(9) {
		t.Errorf("the link is %v", l)
	}
	for _, k := range []string{"depth", "hidden", "hidden_error", "attributes_gone"} {
		if _, ok := span[k]; ok {
			t.Errorf("the span has %s", k)
		}
	}
}

// A value longer than the bound ends with "…", and a text that holds a
// newline, an escape and a quote with a brace is one value.
func TestTheDetailOfASpanBoundsAndKeepsTheTextsOfItsSender(t *testing.T) {
	evil := "line\n\x1b[31m\"}],\"error\":true"
	export := otlpSpan(traceID, sid(3), "session", jsonAttr("long", strings.Repeat("é", 5000)), jsonAttr("evil", evil))
	span := readSpanJSON(t, serveHost(t, spanHost(export)), traceID, sid(3))
	attrs := span["attributes"].(map[string]any)
	long := attrs["long"].(string)
	if !strings.HasSuffix(long, "…") || len(long) > maxText+len("…") || len(long) < maxText/2 {
		t.Errorf("the long value has %d bytes and ends with %q", len(long), long[max(0, len(long)-6):])
	}
	if got := attrs["evil"].(string); got != evil && got != strings.ReplaceAll(evil, "\x1b", "?") {
		t.Errorf("the value is %q", got)
	}
	if _, ok := span["error"]; ok || len(span) > 14 {
		t.Errorf("a text added a member: %v", span)
	}
}

// Before the store has an export, the attributes are the facts and who chose
// the trace; when the store holds none any more, the object says so.
func TestTheDetailOfASpanWithNoExportHasTheFactsAndSaysWhenTheExportIsGone(t *testing.T) {
	spans := driverTrace()
	// w2 ended, and d runs: its export may come.
	spans[11].Facts, spans[11].TraceBy = map[string]string{"k": "v"}, "linker"
	h := traceHost(spans)
	socket := serveHost(t, h)
	span := readSpanJSON(t, socket, traceID, sid(120))
	if !reflect.DeepEqual(span["attributes"], map[string]any{"k": "v", "sealab.trace_by": "linker"}) || span["attributes_gone"] != true {
		t.Errorf("an ended task's span with no export is %v", span)
	}
	if span["task"] != "w2" || span["label"] != "reviewer" || span["realm"] != "team" {
		t.Errorf("the life of a task is %v", span)
	}
	// A task that runs may still send its export.
	spans[2].Facts = map[string]string{"k": "v"}
	setSpans(h, spans)
	span = readSpanJSON(t, socket, traceID, sid(3))
	if _, gone := span["attributes_gone"]; gone {
		t.Errorf("a task that runs: %v", span)
	}
}

// A span that the trace lacks is not_found.
func TestTheDetailOfASpanThatTheTraceLacksIsNotFound(t *testing.T) {
	_, err := ReadSpan(context.Background(), serveHost(t, traceHost(driverTrace())), traceID, sid(999))
	if codeOf(err) != "not_found" {
		t.Errorf("the error is %v", err)
	}
}

// A trace of more than the bound of spans has the first part of its spans in
// the rows of a trace, and the object says cut.
func TestTheRowsOfATraceOverTheBoundHaveCut(t *testing.T) {
	var spans []readapi.Span
	for i := range maxTraceSpans + 1 {
		spans = append(spans, sp("/p", "task", sid(i+1), "", "span", i, 1))
	}
	m := readJSON(t, serveHost(t, traceHost(spans)), rex.View{Kind: rex.Trace, ID: traceID})
	if m["cut"] != true {
		t.Errorf("the object has no cut: %v", m["cut"])
	}
}

// A realm whose one trace is over the bound says cut: the count of the row
// is a part.
func TestTheRowsOfARealmWithATraceOverTheBoundHaveCut(t *testing.T) {
	var spans []readapi.Span
	for i := range maxTraceSpans + 1 {
		spans = append(spans, sp("/x", "task", sid(i+1), "", "span", i, 1))
	}
	h := realmHost(map[string][]readapi.Span{traceID: spans}, exportLine("/x", otlpSpan(traceID, sid(1), "span")))
	m := readJSON(t, serveHost(t, h), rex.View{Kind: rex.Host})
	if m["cut"] != true {
		t.Errorf("the object has no cut: %v", m["cut"])
	}
}

// A list of a span's detail holds 64 items, and the object says cut.
func TestTheDetailOfASpanWithMoreThanTheBoundOfItemsHasCut(t *testing.T) {
	var attrs, events, links []string
	for i := range maxItems + 1 {
		attrs = append(attrs, jsonAttr(fmt.Sprintf("k%03d", i), "v"))
		events = append(events, `{"name":"e"}`)
		links = append(links, `{"traceId":"`+strings.Repeat("a", 32)+`","spanId":"`+sid(9)+`"}`)
	}
	export := otlpSpan(traceID, sid(3), "session", attrs...)
	cases := map[string]string{
		"attributes": export,
		"events":     strings.TrimSuffix(export, "}") + `,"events":[` + strings.Join(events, ",") + `]}`,
		"links":      strings.TrimSuffix(export, "}") + `,"links":[` + strings.Join(links, ",") + `]}`,
	}
	for name, ex := range cases {
		span := readSpanJSON(t, serveHost(t, spanHost(ex)), traceID, sid(3))
		list := 0
		if name == "attributes" {
			list = len(span["attributes"].(map[string]any))
		} else {
			list = len(span[name].([]any))
		}
		if span["cut"] != true || list != maxItems {
			t.Errorf("%s: cut %v, %d items", name, span["cut"], list)
		}
	}
}

// A reader gives a label and a realm to the next command, so a row holds them
// whole, also where a line of the screen cuts them.
func TestARowHoldsALabelAndARealmThatALineCuts(t *testing.T) {
	life := sp("/r/d", "system", sid(1), "", otlp.TaskSpanName, 0, 100)
	life.Label = strings.Repeat("l", maxWhere+20)
	realm := strings.Repeat("r", maxWhere+20)
	h := traceHost([]readapi.Span{life})
	h.realms = `{"realms":[{"id":"r","name":"` + realm + `"}]}`
	h.tasks = `{"tasks":[]}`
	row := spansOf(t, readJSON(t, serveHost(t, h), rex.View{Kind: rex.Trace, ID: traceID}))[0]
	if row["label"] != life.Label || row["realm"] != realm {
		t.Errorf("the row has the label %v and the realm %v, want %q and %q", row["label"], row["realm"], life.Label, realm)
	}
}

// The rows are the newest of the picture, 200 of them when the caller names no
// number, and omitted counts the rows before them. The rows above the first of
// them stay, so that the depths make a tree.
func TestTheRowsAreTheNewestAndSayHowManyAreLeftOut(t *testing.T) {
	// A task with one turn, so the picture is the session, the turn, and 300
	// calls below it.
	spans := agentTrace(leadPath, 0, 1, false)[:3]
	for i := range 300 {
		spans = append(spans, sp(leadPath, "task", sid(1000+i), sid(10), fmt.Sprintf("call-%d", i), 30+i, 1))
	}
	h := tracesHost(map[string][]readapi.Span{traceA: spans})
	h.tasks = strings.Replace(fourTasks, `"id":"tttt0001"`, `"id":"tttt0001","trace_id":"`+traceA+`"`, 1)
	socket := serveHost(t, h)
	for _, c := range []struct {
		last, rows, omitted int
		first               string
	}{
		{0, 202, 100, "call-100"},
		{3, 5, 297, "call-297"},
		{300, 302, 0, "call-0"},
		{301, 302, 0, "call-0"},
		{5000, 302, 0, "call-0"},
	} {
		got, err := ReadRows(context.Background(), socket, rex.View{Kind: rex.Task, ID: "tttt0001"}, c.last)
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Spans) != c.rows || got.Omitted != c.omitted || got.Cut {
			t.Errorf("last %d gives %d rows, omitted %d, cut %v, want %d rows and omitted %d", c.last, len(got.Spans), got.Omitted, got.Cut, c.rows, c.omitted)
			continue
		}
		var names []string
		for _, r := range append(got.Spans[:3:3], got.Spans[len(got.Spans)-1]) {
			names = append(names, fmt.Sprintf("%d %s", r.Depth, r.Name))
		}
		if want := []string{"0 session", "1 turn", "2 " + c.first, "2 call-299"}; !reflect.DeepEqual(names, want) {
			t.Errorf("last %d gives the rows %q, want %q", c.last, names, want)
		}
	}
}
