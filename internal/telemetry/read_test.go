//go:build cgo

package telemetry

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/service"
	"tangled.org/olix0r.net/sealab/internal/service/servicetest"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
)

// call is one model call, as a test gives it. input is the input that no
// cache held: the span states the whole input, with the cached tokens.
type call struct {
	model                                string
	at                                   time.Time
	input, output, cacheRead, cacheWrite int
}

var noon = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

// callTrace is the trace of the spans that send makes.
const callTrace = "40c5ebff1b66ee17db148a89e6965d4e"

// lastCallSpan numbers the spans that send makes, so that each is one span.
var lastCallSpan atomic.Int64

// factsSpan returns a span of the Linker's form, with the facts as pairs of
// key and value. The Linker writes a whole number as an intValue and each
// other value as a stringValue.
func factsSpan(id string, start time.Time, facts ...string) string {
	var attrs []string
	for i := 0; i < len(facts); i += 2 {
		value := `{"stringValue":"` + facts[i+1] + `"}`
		if _, err := strconv.ParseUint(facts[i+1], 10, 64); err == nil {
			value = `{"intValue":"` + facts[i+1] + `"}`
		}
		attrs = append(attrs, `{"key":"`+facts[i]+`","value":`+value+`}`)
	}
	return fmt.Sprintf(`{"traceId":%q,"spanId":%q,"name":"anthropic/Messages","kind":3,"startTimeUnixNano":"%d","endTimeUnixNano":"%d","attributes":[%s]}`,
		callTrace, id, start.UnixNano(), start.Add(time.Second).UnixNano(), strings.Join(attrs, ","))
}

// callSpan returns the Linker's span of a model call, with the facts that
// the service of the call stated.
func callSpan(id string, c call) string {
	facts := []string{
		"gen_ai.usage.input_tokens", strconv.Itoa(c.input + c.cacheRead + c.cacheWrite),
		"gen_ai.usage.output_tokens", strconv.Itoa(c.output),
		"gen_ai.usage.cache_read.input_tokens", strconv.Itoa(c.cacheRead),
		"gen_ai.usage.cache_write.input_tokens", strconv.Itoa(c.cacheWrite),
	}
	if c.model != "" {
		facts = append(facts, "gen_ai.response.model", c.model)
	}
	return factsSpan(id, c.at, facts...)
}

// send sends an export of traces as the system with the calls from scope,
// and fails the test when the service does not take it.
func send(t *testing.T, h http.Handler, scope string, calls ...call) {
	t.Helper()
	var spans []string
	for _, c := range calls {
		spans = append(spans, callSpan(spanID(int(lastCallSpan.Add(1))), c))
	}
	sendAs(t, h, scope, "Traces", tracesOf(spans...), true)
}

// usage calls Usage as scope and returns the answer.
func usage(t *testing.T, h http.Handler, scope, body string) UsageOutput {
	t.Helper()
	w := servicetest.Serve(h, scope, "POST", "/"+readName+"/Usage", body)
	if w.Code != http.StatusOK {
		t.Fatalf("Usage %s as %s: the answer is %d %s", body, scope, w.Code, w.Body)
	}
	var out UsageOutput
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("the answer of Usage is %s: %v", w.Body, err)
	}
	return out
}

// rowsOf returns the rows as one text, a row to a line: the path, the model
// and the count of the calls.
func rowsOf(out UsageOutput) string {
	var b strings.Builder
	for _, r := range out.Rows {
		fmt.Fprintf(&b, "%s %s %d\n", r.Path, r.Model, r.Calls)
	}
	return b.String()
}

// Usage gives the model calls of a path and of every path below it: one row
// for each path and model, with the sums of the tokens by kind and the times
// of the first and the last call.
func TestUsageSumsTheCallsOfAPathAndBelow(t *testing.T) {
	h, _, _ := newService(t, nil)
	send(t, h, "/ab/t1",
		call{"big", noon, 2, 70, 15000, 900},
		call{"big", noon.Add(time.Minute), 3, 30, 16000, 100},
		call{"small", noon.Add(2 * time.Minute), 1, 5, 0, 0})
	send(t, h, "/ab/cd/t2", call{"big", noon.Add(3 * time.Minute), 10, 10, 10, 10})
	send(t, h, "/zz/t3", call{"big", noon, 1, 1, 1, 1})
	out := usage(t, h, "/", `{}`)
	if got, want := rowsOf(out), "/ab/cd/t2 big 1\n/ab/t1 big 2\n/ab/t1 small 1\n/zz/t3 big 1\n"; got != want {
		t.Fatalf("the rows at the root are\n%swant\n%s", got, want)
	}
	r := out.Rows[1]
	if r.InputTokens != 5 || r.OutputTokens != 100 || r.CacheReadTokens != 31000 || r.CacheWriteTokens != 1000 {
		t.Errorf("the row of /ab/t1 and big has the tokens %d %d %d %d, want 5 100 31000 1000", r.InputTokens, r.OutputTokens, r.CacheReadTokens, r.CacheWriteTokens)
	}
	if r.First != "2026-12-14T12:00:00Z" || r.Last != "2026-12-14T12:01:00Z" {
		t.Errorf("the row of /ab/t1 and big is from %s to %s, want from 12:00 to 12:01", r.First, r.Last)
	}
	if got, want := rowsOf(usage(t, h, "/", `{"path":"/ab"}`)), "/ab/cd/t2 big 1\n/ab/t1 big 2\n/ab/t1 small 1\n"; got != want {
		t.Errorf("the rows of /ab are\n%swant\n%s", got, want)
	}
	if got := rowsOf(usage(t, h, "/", `{"path":"/a"}`)); got != "" {
		t.Errorf("the rows of /a are\n%swant none: /ab is not below /a", got)
	}
}

// A caller reads its own path and below, and nothing else. A path in its
// question and in the answer is below its own, so it learns no id above it.
func TestACallerReadsItsOwnPathAndBelowAlone(t *testing.T) {
	h, _, _ := newService(t, nil)
	send(t, h, "/ab/t1", call{"m", noon, 1, 1, 1, 1})
	send(t, h, "/ab/cd/t2", call{"m", noon, 1, 1, 1, 1})
	send(t, h, "/abc/t4", call{"m", noon, 1, 1, 1, 1})
	send(t, h, "/zz/t3", call{"m", noon, 1, 1, 1, 1})
	if got, want := rowsOf(usage(t, h, "/ab", `{}`)), "/cd/t2 m 1\n/t1 m 1\n"; got != want {
		t.Errorf("the rows of the caller /ab are\n%swant\n%s", got, want)
	}
	if got, want := rowsOf(usage(t, h, "/ab", `{"path":"/cd"}`)), "/cd/t2 m 1\n"; got != want {
		t.Errorf("the rows of /cd for the caller /ab are\n%swant\n%s", got, want)
	}
	// A task reads what it sent itself: its path is its own row, as "/".
	if got, want := rowsOf(usage(t, h, "/ab/t1", `{}`)), "/ m 1\n"; got != want {
		t.Errorf("the rows of the caller /ab/t1 are\n%swant\n%s", got, want)
	}
	// The path /zz of the caller /ab is /ab/zz, which sent nothing.
	if got := rowsOf(usage(t, h, "/ab", `{"path":"/zz"}`)); got != "" {
		t.Errorf("the rows of /zz for the caller /ab are\n%swant none", got)
	}
	for _, path := range []string{"..", "/..", "/ab/", "ab", "/AB", "/ab//cd"} {
		w := servicetest.Serve(h, "/ab", "POST", "/"+readName+"/Usage", `{"path":"`+path+`"}`)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), service.InvalidArgument) {
			t.Errorf("the path %q: the answer is %d %s, want 400 invalid_argument", path, w.Code, w.Body)
		}
	}
}

// Usage takes a window of time: since is the first instant in it, and until
// is the first one after it.
func TestUsageTakesAWindowOfTime(t *testing.T) {
	h, _, _ := newService(t, nil)
	for i := range 4 {
		send(t, h, "/ab/t1", call{"m", noon.Add(time.Duration(i) * time.Hour), 1, 1, 1, 1})
	}
	for body, want := range map[string]int64{
		`{"since":"2026-12-14T13:00:00Z"}`:                                3,
		`{"until":"2026-12-14T13:00:00Z"}`:                                1,
		`{"since":"2026-12-14T13:00:00Z","until":"2026-12-14T15:00:00Z"}`: 2,
		`{"since":"2026-12-14T15:00:00+02:00"}`:                           3,
		`{"since":"2027-01-01T00:00:00Z"}`:                                0,
	} {
		var calls int64
		for _, r := range usage(t, h, "/", body).Rows {
			calls += r.Calls
		}
		if calls != want {
			t.Errorf("Usage %s counts %d calls, want %d", body, calls, want)
		}
	}
	w := servicetest.Serve(h, "/", "POST", "/"+readName+"/Usage", `{"since":"yesterday"}`)
	if w.Code != http.StatusBadRequest {
		t.Errorf("a since that is no time: the answer is %d %s, want 400", w.Code, w.Body)
	}
}

// A model call stays in the sum when the service no longer keeps its export.
func TestACallStaysInTheSumWhenItsExportIsGone(t *testing.T) {
	h, dir, _ := newService(t, func(c *Config) { c.MaxBytes = 2000 })
	for i := range 20 {
		send(t, h, "/ab/t1", call{"m", noon.Add(time.Duration(i) * time.Second), 1, 2, 3, 4})
	}
	if got := len(keptRaw(t, dir, "traces")); got == 0 || got >= 20 {
		t.Fatalf("%d exports are kept, want some and fewer than 20", got)
	}
	out := usage(t, h, "/", `{}`)
	if len(out.Rows) != 1 || out.Rows[0].Calls != 20 || out.Rows[0].OutputTokens != 40 {
		t.Fatalf("the rows are %+v, want one row of 20 calls and 40 output tokens", out.Rows)
	}
}

// The service counts the span of the system that states a fact of a model
// call, and no other record. A span that comes twice is one call.
func TestOnlyASpanOfTheSystemWithTheFactsOfACallIsCounted(t *testing.T) {
	h, _, _ := newService(t, nil)
	good := callSpan(spanID(1), call{"m", noon, 3, 5, 10, 20})
	// The same span from the speaker task counts nothing.
	sendAs(t, h, "/ab/t1", "Traces", tracesOf(good), false)
	if out := usage(t, h, "/", `{}`); len(out.Rows) != 0 {
		t.Fatalf("a span of a task gives the rows %+v, want none", out.Rows)
	}
	// A record api_request of Claude Code counts nothing.
	record := `{"resourceLogs":[{"scopeLogs":[{"scope":{"name":"com.anthropic.claude_code.events"},"logRecords":[{"attributes":[` +
		`{"key":"event.name","value":{"stringValue":"api_request"}},{"key":"model","value":{"stringValue":"m"}},` +
		`{"key":"input_tokens","value":{"intValue":1}},{"key":"output_tokens","value":{"intValue":1}},{"key":"cost_usd","value":{"doubleValue":1}}]}]}]}]}`
	sendAs(t, h, "/ab/t1", "Logs", record, false)
	sendAs(t, h, "/ab/t1", "Logs", record, true)
	if out := usage(t, h, "/", `{}`); len(out.Rows) != 0 {
		t.Fatalf("a record api_request gives the rows %+v, want none", out.Rows)
	}
	// A span of the system with none of the facts of a call is no call.
	sendAs(t, h, "/ab/t1", "Traces", tracesOf(factsSpan(spanID(2), noon, "upstream.status_code", "200")), true)
	if out := usage(t, h, "/", `{}`); len(out.Rows) != 0 {
		t.Fatalf("a span with no fact of a call gives the rows %+v, want none", out.Rows)
	}
	// The span of the system is one call, also when it comes twice.
	sendAs(t, h, "/ab/t1", "Traces", tracesOf(good), true)
	sendAs(t, h, "/ab/t1", "Traces", tracesOf(good), true)
	out := usage(t, h, "/", `{}`)
	if len(out.Rows) != 1 || out.Rows[0].Calls != 1 {
		t.Fatalf("the rows are %+v, want one row of one call", out.Rows)
	}
	// The whole input is 33, of which the cache gave 10 and took 20.
	if r := out.Rows[0]; r.Model != "m" || r.InputTokens != 3 || r.OutputTokens != 5 || r.CacheReadTokens != 10 || r.CacheWriteTokens != 20 || r.UncountedCalls != 0 || r.First != "2026-12-14T12:00:00Z" {
		t.Fatalf("the row is %+v, want m with 3 5 10 20, no uncounted call, from 12:00", r)
	}
}

// A call that states no input or no output is a call, and is in
// uncounted_calls. A count that is no whole number from 0 to 2^40 is not
// stated, and the input never falls below 0.
func TestACallWithNoCountIsUncounted(t *testing.T) {
	h, _, _ := newService(t, nil)
	const input, output, read = "gen_ai.usage.input_tokens", "gen_ai.usage.output_tokens", "gen_ai.usage.cache_read.input_tokens"
	for i, facts := range [][]string{
		{"gen_ai.response.model", "m", input, "7"},
		{"gen_ai.response.model", "m", output, "abc"},
		{"gen_ai.response.model", "m", input, "5", output, "1099511627777"},
		{"gen_ai.response.model", "m", input, "5", output, "2", read, "9"},
		{"gen_ai.response.model", "m", input, "5", output, "2"},
	} {
		sendAs(t, h, "/ab/t1", "Traces", tracesOf(factsSpan(spanID(i+1), noon.Add(time.Duration(i)*time.Second), facts...)), true)
	}
	out := usage(t, h, "/", `{}`)
	if len(out.Rows) != 1 {
		t.Fatalf("the rows are %+v, want one", out.Rows)
	}
	// Calls 1 to 3 state no input or no output. Call 4 has a read above its
	// input, so its input is 0. Call 5 is whole.
	if r := out.Rows[0]; r.Calls != 5 || r.UncountedCalls != 3 || r.InputTokens != 17 || r.OutputTokens != 4 || r.CacheReadTokens != 9 {
		t.Fatalf("the row is %+v, want 5 calls, 3 uncounted, 17 input, 4 output and 9 read", r)
	}
}

// follower reads the answer of one call of Follow, a line at a time.
type follower struct {
	t      *testing.T
	lines  chan map[string]any
	cancel context.CancelFunc
}

// follow calls Follow as scope on a server of h. The call ends with the test.
func follow(t *testing.T, h http.Handler, scope, body string) *follower {
	t.Helper()
	srv := httptest.NewServer(h)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); srv.Close() })
	req, err := http.NewRequestWithContext(ctx, "POST", srv.URL+"/"+readName+"/Follow", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(service.ScopeHeader, scope)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Follow %s as %s: the status is %d", body, scope, resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Type"); got != "application/x-ndjson" {
		t.Errorf("the answer of Follow has the content type %q", got)
	}
	f := &follower{t: t, lines: make(chan map[string]any, 64), cancel: cancel}
	go func() {
		defer resp.Body.Close()
		defer close(f.lines)
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(nil, 4<<20)
		for sc.Scan() {
			var line map[string]any
			if err := json.Unmarshal(sc.Bytes(), &line); err != nil {
				t.Errorf("a line of Follow is no JSON object: %s", sc.Bytes())
				return
			}
			f.lines <- line
		}
	}()
	return f
}

// next returns the next line that is no sign of life.
func (f *follower) next() map[string]any {
	f.t.Helper()
	for {
		select {
		case line, ok := <-f.lines:
			if !ok {
				f.t.Fatal("the answer of Follow ended")
			}
			if len(line) > 0 {
				return line
			}
		case <-time.After(5 * time.Second):
			f.t.Fatal("Follow gave no line in 5 seconds")
		}
	}
}

// none fails the test when a line that is no sign of life comes soon.
func (f *follower) none() {
	f.t.Helper()
	// One timer for the whole wait: a sign of life must not start it again.
	soon := time.After(150 * time.Millisecond)
	for {
		select {
		case line, ok := <-f.lines:
			if ok && len(line) > 0 {
				f.t.Fatalf("Follow gave a line that it must not: %v", line)
			}
			if !ok {
				return
			}
		case <-soon:
			return
		}
	}
}

// modelOf returns the model of the first model call of the export of a line.
func modelOf(t *testing.T, line map[string]any) string {
	t.Helper()
	raw, _ := json.Marshal(line["export"])
	const member = `"key":"gen_ai.response.model","value":{"stringValue":"`
	i := strings.Index(string(raw), member)
	if i < 0 {
		t.Fatalf("the line has no export with a model: %v", line)
	}
	rest := string(raw)[i+len(member):]
	return rest[:strings.Index(rest, `"`)]
}

// With the cursor of Usage, Follow gives each export that the sum does not
// hold, as it comes, whole and with the path and the signal that it has.
func TestFollowGivesEachExportAfterTheCursorOfUsage(t *testing.T) {
	h, _, _ := newService(t, nil)
	send(t, h, "/ab/t1", call{"first", noon, 1, 1, 1, 1})
	cursor := usage(t, h, "/", `{}`).Cursor
	send(t, h, "/ab/t1", call{"second", noon, 1, 1, 1, 1})
	f := follow(t, h, "/", `{"cursor":"`+cursor+`"}`)
	line := f.next()
	if modelOf(t, line) != "second" || line["path"] != "/ab/t1" || line["signal"] != "traces" {
		t.Fatalf("the first line is %v, want the second export, from /ab/t1, of traces", line)
	}
	raw, _ := json.Marshal(line["export"])
	if !strings.Contains(string(raw), `"sealab.path"`) || !strings.Contains(string(raw), `"gen_ai.usage.output_tokens"`) {
		t.Errorf("the export of the line is not the stamped export: %s", raw)
	}
	f.none()
	send(t, h, "/zz/t3", call{"third", noon, 1, 1, 1, 1})
	line = f.next()
	if modelOf(t, line) != "third" || line["path"] != "/zz/t3" {
		t.Fatalf("the line of an export that came later is %v", line)
	}
	// The cursor of a line continues after that line.
	again := follow(t, h, "/", `{"cursor":"`+line["cursor"].(string)+`"}`)
	again.none()
	// With no cursor, Follow starts with the oldest export that is kept.
	if got := modelOf(t, follow(t, h, "/", ``).next()); got != "first" {
		t.Errorf("with no cursor the first line is the export %q, want first", got)
	}
}

// Follow gives the signals and the path that the caller asks for, within the
// caller's own path.
func TestFollowGivesTheSignalsAndThePathAsked(t *testing.T) {
	h, _, _ := newService(t, nil)
	send(t, h, "/ab/t1", call{"one", noon, 1, 1, 1, 1})
	if w := export(h, "/ab/t1", "Logs", "application/json", `{"resourceLogs":[{}]}`); w.Code != http.StatusOK {
		t.Fatal(w.Body)
	}
	send(t, h, "/ab/cd/t2", call{"two", noon, 1, 1, 1, 1})
	send(t, h, "/zz/t3", call{"three", noon, 1, 1, 1, 1})
	f := follow(t, h, "/ab", `{"signals":["traces"]}`)
	first, second := f.next(), f.next()
	if modelOf(t, first) != "one" || first["path"] != "/t1" || modelOf(t, second) != "two" || second["path"] != "/cd/t2" {
		t.Fatalf("the caller /ab gets %v and %v, want the traces of /t1 and of /cd/t2", first, second)
	}
	f.none()
	g := follow(t, h, "/ab", `{"path":"/cd"}`)
	if line := g.next(); modelOf(t, line) != "two" {
		t.Fatalf("the path /cd gives %v, want the export of /cd/t2", line)
	}
	g.none()
	if line := follow(t, h, "/ab", `{"signals":["logs"]}`).next(); line["signal"] != "logs" {
		t.Fatalf("the signal logs gives %v", line)
	}
	for _, body := range []string{`{"signals":["spans"]}`, `{"cursor":"x"}`, `{"cursor":"-1"}`, `{"path":"ab"}`, `{"more":1}`, `[`} {
		w := servicetest.Serve(h, "/ab", "POST", "/"+readName+"/Follow", body)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), service.InvalidArgument) {
			t.Errorf("Follow %s: the answer is %d %s, want 400 invalid_argument", body, w.Code, w.Body)
		}
	}
}

// When exports of the caller's path after the cursor are gone, Follow says so
// first. It says so for no other path's loss, and not without a cursor.
func TestFollowSaysThatExportsAreGone(t *testing.T) {
	h, dir, _ := newService(t, func(c *Config) { c.MaxBytes = 3000 })
	send(t, h, "/zz/t3", call{"keep", noon, 1, 1, 1, 1})
	early := usage(t, h, "/", `{}`).Cursor
	for range 20 {
		send(t, h, "/ab/t1", call{"m", noon, 1, 1, 1, 1})
	}
	if got := len(keptRaw(t, dir, "traces")); got >= 21 {
		t.Fatalf("%d exports are kept, want fewer than 21", got)
	}
	f := follow(t, h, "/", `{"cursor":"`+early+`"}`)
	if line := f.next(); line["gone"] != true || len(line) != 1 {
		t.Fatalf("the first line is %v, want gone alone", line)
	}
	if line := f.next(); line["export"] == nil || line["gone"] != nil {
		t.Fatalf("the second line is %v, want an export", line)
	}
	// With no cursor the reader asks for what is kept, and nothing is gone.
	if line := follow(t, h, "/", `{}`).next(); line["gone"] != nil {
		t.Errorf("with no cursor the first line is %v, want an export", line)
	}
	// The path /zz lost the export before the cursor alone.
	send(t, h, "/zz/t3", call{"new", noon, 1, 1, 1, 1})
	if line := follow(t, h, "/zz", `{"cursor":"`+early+`"}`).next(); line["gone"] != nil || modelOf(t, line) != "new" {
		t.Errorf("the caller /zz gets %v first, want its new export and no word of a loss", line)
	}
}

// A follow with nothing to give says at an interval that it lives.
func TestFollowSaysThatItLives(t *testing.T) {
	defer func(d time.Duration) { aliveEvery = d }(aliveEvery)
	aliveEvery = 20 * time.Millisecond
	h, _, _ := newService(t, nil)
	f := follow(t, h, "/", `{}`)
	select {
	case line := <-f.lines:
		if len(line) != 0 {
			t.Fatalf("the line is %v, want an empty object", line)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Follow gave no sign of life")
	}
}

// A sequence number is never used twice: a service that starts again counts
// on from its store, so a cursor of the service before holds.
func TestACursorHoldsAcrossAStart(t *testing.T) {
	dir := t.TempDir()
	start := func() (*Service, http.Handler) {
		s, err := New(Config{Name: svcName, ReadName: readName, Dir: dir})
		if err != nil {
			t.Fatal(err)
		}
		return s, service.Handler(append(s.Services(), s.ReadServices()...)...)
	}
	s, h := start()
	send(t, h, "/ab/t1", call{"before", noon, 1, 1, 1, 1})
	cursor := usage(t, h, "/", `{}`).Cursor
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, h = start()
	defer s.Close()
	if out := usage(t, h, "/", `{}`); out.Cursor != cursor || len(out.Rows) != 1 {
		t.Fatalf("after a start, Usage gives the cursor %q and %d rows, want %q and 1", out.Cursor, len(out.Rows), cursor)
	}
	send(t, h, "/ab/t1", call{"after", noon, 1, 1, 1, 1})
	if got := modelOf(t, follow(t, h, "/", `{"cursor":"`+cursor+`"}`).next()); got != "after" {
		t.Fatalf("the export after the cursor is %q, want after", got)
	}
}

// The store can hold a prompt and a tool's output, so its files are the
// service's alone.
func TestTheStoreIsTheServicesAlone(t *testing.T) {
	h, dir, _ := newService(t, nil)
	send(t, h, "/ab/t1", call{"m", noon, 1, 1, 1, 1})
	names, err := filepath.Glob(filepath.Join(dir, "*"))
	if err != nil || len(names) == 0 {
		t.Fatalf("the directory holds %v: %v", names, err)
	}
	for _, name := range names {
		info, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s has the mode %v, want no access for the group and for others", filepath.Base(name), info.Mode().Perm())
		}
	}
}

// A follow says once that exports are gone, also when nothing of its path is
// left to give after them.
func TestFollowSaysOnceThatExportsAreGone(t *testing.T) {
	defer func(d time.Duration) { aliveEvery = d }(aliveEvery)
	aliveEvery = 20 * time.Millisecond
	h, _, _ := newService(t, func(c *Config) { c.MaxBytes = 3000 })
	send(t, h, "/zz/t3", call{"old", noon, 1, 1, 1, 1})
	for range 20 {
		send(t, h, "/ab/t1", call{"m", noon, 1, 1, 1, 1})
	}
	f := follow(t, h, "/zz", `{"cursor":"0"}`)
	if line := f.next(); line["gone"] != true {
		t.Fatalf("the first line is %v, want gone", line)
	}
	f.none()
	send(t, h, "/zz/t3", call{"new", noon, 1, 1, 1, 1})
	if line := f.next(); line["gone"] != nil || modelOf(t, line) != "new" {
		t.Fatalf("the line after is %v, want the new export", line)
	}
}

// The service writes its attributes on each resource, so an export of many
// small resources grows as it is stamped. One that would grow above the
// bound of a kept export is refused, and nothing of it is kept.
func TestAnExportThatTheStampTakesAboveTheBoundIsRefused(t *testing.T) {
	h, dir, _ := newService(t, nil)
	body := `{"resourceLogs":[` + strings.Repeat(`{},`, 30000) + `{}]}`
	w := export(h, "/ab/t1", "Logs", "application/json", body)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "resources") {
		t.Fatalf("the answer is %d %s, want 400 that names the resources", w.Code, w.Body)
	}
	if got := len(keptRaw(t, dir, "traces")); got != 0 {
		t.Fatalf("%d exports are kept, want none", got)
	}
	// An export of fewer resources is kept.
	if w := export(h, "/ab/t1", "Logs", "application/json", `{"resourceLogs":[`+strings.Repeat(`{},`, 1000)+`{}]}`); w.Code != http.StatusOK {
		t.Fatalf("an export of 1001 resources: the answer is %d %s", w.Code, w.Body)
	}
}

// Trace gives the facts of a span of the system, and none for a span of a
// task, for the span of a task's life, and for a span with none.
func TestTraceGivesTheFactsOfASpanOfTheSystem(t *testing.T) {
	h, _, _ := newService(t, nil)
	facts := []string{"gen_ai.response.model", "m", "gen_ai.usage.output_tokens", "5", "upstream.status_code", "200", "user.prompt", "a secret?", "error.type", "timeout"}
	span := func(id int, name string) string {
		return strings.Replace(factsSpan(spanID(id), noon.Add(time.Duration(id)*time.Second), facts...), `"anthropic/Messages"`, `"`+name+`"`, 1)
	}
	sendAs(t, h, "/ab/t1", "Traces", tracesOf(span(1, "anthropic/Messages")), true)
	sendAs(t, h, "/ab/t1", "Traces", tracesOf(span(2, "a task's own")), false)
	sendAs(t, h, "/ab/t1", "Traces", tracesOf(span(3, otlp.TaskSpanName)), true)
	sendAs(t, h, "/ab/t1", "Traces", tracesOf(strings.Replace(factsSpan(spanID(4), noon.Add(4*time.Second)), `"anthropic/Messages"`, `"no facts"`, 1)), true)
	got := map[string]map[string]string{}
	for _, s := range traceOf(t, h, "/", `{"trace_id":"`+callTrace+`"}`).Spans {
		got[s.Speaker+" "+s.Name] = s.Facts
	}
	want := map[string]string{"gen_ai.response.model": "m", "gen_ai.usage.output_tokens": "5", "upstream.status_code": "200", "error.type": "timeout"}
	if g := got["system anthropic/Messages"]; !maps.Equal(g, want) {
		t.Errorf("the span of the system has the facts %v, want %v (an attribute whose value has a space or a ? is no fact)", g, want)
	}
	for _, name := range []string{"task a task's own", "system " + otlp.TaskSpanName, "system anthropic/Messages", "system no facts"} {
		if _, ok := got[name]; !ok {
			t.Fatalf("Trace gives the spans %v, want %q among them", got, name)
		}
	}
	if g := got["task a task's own"]; g != nil {
		t.Errorf("the span of a task has the facts %v, want none", g)
	}
	if g := got["system "+otlp.TaskSpanName]; g != nil {
		t.Errorf("the span of a task's life has the facts %v, want none", g)
	}
	if g := got["system no facts"]; g != nil {
		t.Errorf("a span with no fact has the facts %v, want none", g)
	}
	raw := servicetest.Serve(h, "/", "POST", "/"+readName+"/Trace", `{"trace_id":"`+callTrace+`"}`).Body.String()
	if strings.Count(raw, `"facts"`) != 1 {
		t.Errorf("the answer of Trace has %d members facts, want 1, of the span with facts alone: %s", strings.Count(raw, `"facts"`), raw)
	}
}
