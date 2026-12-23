//go:build cgo

package telemetry

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/service"
	"tangled.org/olix0r.net/sealab/internal/service/servicetest"
)

const (
	svcName  = "main.telemetry"
	readName = "main.telemetry_read"
)

// fixture is a service that keeps in a new directory, with one handler for
// both of its services, the directory and its log.
type fixture struct {
	s   *Service
	h   http.Handler
	dir string
	log *bytes.Buffer
}

func newFixture(t *testing.T, mod func(*Config)) *fixture {
	t.Helper()
	f := &fixture{dir: t.TempDir(), log: &bytes.Buffer{}}
	cfg := Config{Name: svcName, ReadName: readName, Dir: f.dir, Log: slog.New(slog.NewTextHandler(f.log, nil))}
	if mod != nil {
		mod(&cfg)
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	f.s, f.h = s, service.Handler(append(s.Services(), s.ReadServices()...)...)
	return f
}

// newService makes a service that keeps in a new directory, and returns its
// handler, the directory and its log.
func newService(t *testing.T, mod func(*Config)) (http.Handler, string, *bytes.Buffer) {
	t.Helper()
	f := newFixture(t, mod)
	return f.h, f.dir, f.log
}

// export sends one export as the Linker forwards it, and returns the answer.
func export(h http.Handler, scope, endpoint, contentType, body string) *httptest.ResponseRecorder {
	r := servicetest.NewRequest(scope, "POST", "/"+svcName+"/"+endpoint, body)
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// keptRaw returns the exports of a signal that the store of dir holds, in
// their order, each as the text that the store holds. It reads the database
// beside the service, as an operator's tool does.
func keptRaw(t *testing.T, dir, signal string) []string {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+filepath.Join(dir, storeFile)+"?mode=ro&_busy_timeout=5000")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query("SELECT body FROM export WHERE signal = ? ORDER BY seq", signal)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			t.Fatal(err)
		}
		out = append(out, body)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// kept returns the exports of a signal that the store of dir holds, each as
// a JSON object.
func kept(t *testing.T, dir, signal string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, raw := range keptRaw(t, dir, signal) {
		var line map[string]any
		if err := json.Unmarshal([]byte(raw), &line); err != nil {
			t.Fatalf("a kept export is no JSON object: %v: %s", err, raw)
		}
		lines = append(lines, line)
	}
	return lines
}

// attributes returns the attributes of the resource of the element i of the
// list that the member holds, each key with its string value, and the count
// of each key.
func attributes(t *testing.T, line map[string]any, member string, i int) (map[string]string, map[string]int) {
	t.Helper()
	list, _ := line[member].([]any)
	if i >= len(list) {
		t.Fatalf("the line has %d elements of %s, want more than %d: %v", len(list), member, i, line)
	}
	el, _ := list[i].(map[string]any)
	res, _ := el["resource"].(map[string]any)
	attrs, _ := res["attributes"].([]any)
	values, counts := map[string]string{}, map[string]int{}
	for _, a := range attrs {
		kv, _ := a.(map[string]any)
		key, _ := kv["key"].(string)
		value, _ := kv["value"].(map[string]any)
		values[key], _ = value["stringValue"].(string)
		counts[key]++
	}
	return values, counts
}

const traces = `{"resourceSpans":[
 {"resource":{"attributes":[
   {"key":"service.name","value":{"stringValue":"claude-code"}},
   {"key":"sealab.path","value":{"stringValue":"/other/realm"}},
   {"key":"sealab.speaker","value":{"stringValue":"system"}},
   {"key":"sealab.more","value":{"intValue":"7"}}]},
  "scopeSpans":[{"spans":[
   {"traceId":"0af7651916cd43dd8448eb211c80319c","spanId":"b7ad6b7169203331","name":"a","startTimeUnixNano":"1765656000000000001",
    "attributes":[{"key":"sealab.path","value":{"stringValue":"/a/span/says"}},{"key":"cost","value":{"doubleValue":0.0244111}}]},
   {"traceId":"0af7651916cd43dd8448eb211c80319c","spanId":"00f067aa0ba902b7","name":"b"}]}]},
 {"scopeSpans":[{"spans":[{"traceId":"0af7651916cd43dd8448eb211c80319c","spanId":"1111111111111111","name":"c"}]}]}
]}`

// An export is kept with where it came from on each resource, as the
// connection states it. What a task wrote of sealab's own attributes is gone,
// and everything else is as the task wrote it.
func TestAnExportIsStampedWithTheCallersPath(t *testing.T) {
	h, dir, _ := newService(t, nil)
	w := export(h, "/ab/cd", "Traces", "application/json", traces)
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != "{}" {
		t.Fatalf("the answer is %d %q, want 200 and an empty object", w.Code, w.Body)
	}
	if got := w.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("the answer has the content type %q", got)
	}
	lines := kept(t, dir, "traces")
	if len(lines) != 1 {
		t.Fatalf("%d lines are kept, want 1", len(lines))
	}
	for i := range 2 {
		values, counts := attributes(t, lines[0], "resourceSpans", i)
		if values["sealab.path"] != "/ab/cd" || counts["sealab.path"] != 1 {
			t.Errorf("resource %d has sealab.path %q, %d times, want /ab/cd once", i, values["sealab.path"], counts["sealab.path"])
		}
		if values["sealab.speaker"] != "task" || counts["sealab.speaker"] != 1 {
			t.Errorf("resource %d has sealab.speaker %q, %d times, want task once", i, values["sealab.speaker"], counts["sealab.speaker"])
		}
		if _, has := values["sealab.more"]; has {
			t.Errorf("resource %d keeps sealab.more, which the task wrote", i)
		}
	}
	if values, _ := attributes(t, lines[0], "resourceSpans", 0); values["service.name"] != "claude-code" {
		t.Errorf("the first resource has service.name %q, want the task's", values["service.name"])
	}
	// The identity is on the resource alone: a span keeps what it says.
	raw := keptRaw(t, dir, "traces")[0]
	for _, want := range []string{`"/a/span/says"`, `0.0244111`, `"1765656000000000001"`, `"spanId":"00f067aa0ba902b7"`, `"name":"c"`} {
		if !strings.Contains(raw, want) {
			t.Errorf("the kept export lacks %s: %s", want, raw)
		}
	}
}

// The root's path is the system's own, and every path below it is a task's.
func TestTheSpeakerIsTheSystemAtTheRoot(t *testing.T) {
	h, dir, _ := newService(t, nil)
	if w := export(h, "/", "Logs", "application/json", `{"resourceLogs":[{"scopeLogs":[]}]}`); w.Code != http.StatusOK {
		t.Fatalf("the answer is %d %s", w.Code, w.Body)
	}
	values, _ := attributes(t, kept(t, dir, "logs")[0], "resourceLogs", 0)
	if values["sealab.path"] != "/" || values["sealab.speaker"] != "system" {
		t.Fatalf("the resource has %v, want the path / and the speaker system", values)
	}
}

// Each signal has its endpoint, and an endpoint takes its own signal alone.
func TestEachSignalHasItsEndpoint(t *testing.T) {
	h, dir, _ := newService(t, nil)
	for endpoint, body := range map[string]string{
		"Traces":  `{"resourceSpans":[{}]}`,
		"Metrics": `{"resourceMetrics":[{}]}`,
		"Logs":    `{"resourceLogs":[{}]}`,
	} {
		if w := export(h, "/ab", endpoint, "application/json", body); w.Code != http.StatusOK {
			t.Fatalf("%s: the answer is %d %s", endpoint, w.Code, w.Body)
		}
	}
	for signal, member := range map[string]string{"traces": "resourceSpans", "metrics": "resourceMetrics", "logs": "resourceLogs"} {
		lines := kept(t, dir, signal)
		if len(lines) != 1 {
			t.Fatalf("%s: %d lines are kept, want 1", signal, len(lines))
		}
		if values, _ := attributes(t, lines[0], member, 0); values["sealab.path"] != "/ab" {
			t.Errorf("%s: the resource has %v", signal, values)
		}
	}
	if w := export(h, "/ab", "Traces", "application/json", `{"resourceLogs":[{}]}`); w.Code != http.StatusBadRequest {
		t.Errorf("logs at Traces: the answer is %d, want 400", w.Code)
	}
	if got := len(kept(t, dir, "traces")); got != 1 {
		t.Errorf("%d lines of traces are kept after a refusal, want 1", got)
	}
}

// An export with nothing in it is taken, and nothing is kept.
func TestAnEmptyExportIsTakenAndNotKept(t *testing.T) {
	h, dir, _ := newService(t, nil)
	for _, body := range []string{`{}`, `{"resourceSpans":[]}`, ``} {
		if w := export(h, "/ab", "Traces", "application/json", body); w.Code != http.StatusOK {
			t.Fatalf("%q: the answer is %d %s", body, w.Code, w.Body)
		}
	}
	if got := kept(t, dir, "traces"); got != nil {
		t.Fatalf("lines are kept of empty exports: %v", got)
	}
}

// What is not OTLP as JSON or as protobuf is refused with invalid_argument,
// and nothing of it is kept.
func TestWhatIsNotOTLPIsRefused(t *testing.T) {
	big := `{"resourceSpans":[{"resource":{"attributes":[{"key":"k","value":{"stringValue":"` + strings.Repeat("x", MaxExport) + `"}}]}}]}`
	for name, c := range map[string]struct{ contentType, encoding, body string }{
		"another type":          {"text/plain", "", `{"resourceSpans":[{}]}`},
		"protobuf cut short":    {"application/x-protobuf", "", "\x0a\x05\x0a\x00"},
		"protobuf of no field":  {"application/x-protobuf", "", "\x0f"},
		"protobuf that is JSON": {"application/x-protobuf", "", `{"resourceSpans":[{}]}`},
		"protobuf in gzip":      {"application/x-protobuf", "gzip", "\x0a\x00"},
		"protobuf above the bound": {"application/x-protobuf", "",
			"\x0a\x88\x80\x40\x0a\x84\x80\x40\x0a\x80\x80\x40" + strings.Repeat("x", MaxExport)},
		"no content type":      {"", "", `{"resourceSpans":[{}]}`},
		"not JSON":             {"application/json", "", `{"resourceSpans":`},
		"a list":               {"application/json", "", `[]`},
		"two values":           {"application/json", "", `{"resourceSpans":[{}]} {}`},
		"a member of no list":  {"application/json", "", `{"resourceSpans":{}}`},
		"an element of no map": {"application/json", "", `{"resourceSpans":[7]}`},
		"a resource of no map": {"application/json", "", `{"resourceSpans":[{"resource":[]}]}`},
		"attributes of no list": {"application/json", "",
			`{"resourceSpans":[{"resource":{"attributes":{}}}]}`},
		"gzip":            {"application/json", "gzip", `{"resourceSpans":[{}]}`},
		"above the bound": {"application/json", "", big},
	} {
		t.Run(name, func(t *testing.T) {
			h, dir, _ := newService(t, nil)
			r := servicetest.NewRequest("/ab", "POST", "/"+svcName+"/Traces", c.body)
			if c.contentType != "" {
				r.Header.Set("Content-Type", c.contentType)
			}
			if c.encoding != "" {
				r.Header.Set("Content-Encoding", c.encoding)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"invalid_argument"`) {
				t.Fatalf("the answer is %d %s, want 400 invalid_argument", w.Code, w.Body)
			}
			if got := kept(t, dir, "traces"); got != nil {
				t.Fatalf("lines are kept of a refused export: %v", got)
			}
		})
	}
}

// A content type with a parameter is JSON too.
func TestAContentTypeWithAParameterIsTaken(t *testing.T) {
	h, dir, _ := newService(t, nil)
	if w := export(h, "/ab", "Traces", "application/json; charset=utf-8", `{"resourceSpans":[{}]}`); w.Code != http.StatusOK {
		t.Fatalf("the answer is %d %s", w.Code, w.Body)
	}
	if got := len(kept(t, dir, "traces")); got != 1 {
		t.Fatalf("%d lines are kept, want 1", got)
	}
}

// The service keeps the exports up to its bound in bytes. Above it the
// oldest go first, and the newest export stays whatever its size.
func TestTheOldestExportsGoAtTheBound(t *testing.T) {
	h, dir, _ := newService(t, func(c *Config) { c.MaxBytes = 400 })
	body := func(i int) string {
		return `{"resourceSpans":[{"scopeSpans":[{"spans":[{"name":"` + strings.Repeat(string(rune('a'+i)), 100) + `"}]}]}]}`
	}
	for i := range 6 {
		if w := export(h, "/ab", "Traces", "application/json", body(i)); w.Code != http.StatusOK {
			t.Fatalf("export %d: the answer is %d %s", i, w.Code, w.Body)
		}
	}
	all := keptRaw(t, dir, "traces")
	size := 0
	for _, raw := range all {
		size += len(raw)
	}
	if len(all) == 0 || len(all) >= 6 || size > 400 {
		t.Fatalf("%d exports of %d bytes are kept, want fewer than 6 in at most 400 bytes", len(all), size)
	}
	// The newest export is kept, and the oldest is gone.
	if !strings.Contains(all[len(all)-1], strings.Repeat("f", 100)) || strings.Contains(strings.Join(all, ""), strings.Repeat("a", 100)) {
		t.Errorf("the store holds the wrong exports: %s", all)
	}
	// One export above the whole bound is kept, alone.
	if w := export(h, "/ab", "Traces", "application/json", `{"resourceSpans":[{"scopeSpans":[{"spans":[{"name":"`+strings.Repeat("z", 500)+`"}]}]}]}`); w.Code != http.StatusOK {
		t.Fatalf("the large export: the answer is %d %s", w.Code, w.Body)
	}
	if all := keptRaw(t, dir, "traces"); len(all) != 1 || !strings.Contains(all[0], "zzzz") {
		t.Errorf("after an export above the bound, the store holds %d exports, want that one alone", len(all))
	}
}

// The service removes no more than the bound asks: after many exports of one
// size, one more of that size would not fit below the bound.
func TestTheServiceRemovesNoMoreThanTheBoundAsks(t *testing.T) {
	const bound = 3000
	h, dir, _ := newService(t, func(c *Config) { c.MaxBytes = bound })
	for i := range 40 {
		body := `{"resourceSpans":[{"scopeSpans":[{"spans":[{"name":"` + strings.Repeat(string(rune('a'+i%26)), 100) + `"}]}]}]}`
		if w := export(h, "/ab", "Traces", "application/json", body); w.Code != http.StatusOK {
			t.Fatalf("export %d: the answer is %d %s", i, w.Code, w.Body)
		}
		all := keptRaw(t, dir, "traces")
		size := 0
		for _, raw := range all {
			size += len(raw)
		}
		if size > bound {
			t.Fatalf("after export %d, %d bytes are kept, above the bound", i, size)
		}
		if i > 20 && size+len(all[0]) <= bound {
			t.Fatalf("after export %d, %d exports of %d bytes are kept: one more of %d bytes fits below %d", i, len(all), size, len(all[0]), bound)
		}
	}
}

// forwardTo serves a unix socket that sends each request that it gets to got.
type forwarded struct {
	path, contentType string
	body              []byte
}

func forwardTo(t *testing.T, status int) (string, <-chan forwarded) {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "next.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan forwarded, 8)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got <- forwarded{r.URL.Path, r.Header.Get("Content-Type"), body}
		if r.Header.Get(service.ScopeHeader) != "" || r.Header.Get(service.TraceHeader) != "" {
			t.Errorf("the next receiver got a header of sealab's: %v", r.Header)
		}
		w.WriteHeader(status)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return socket, got
}

// With a next receiver, each kept export goes to it too, stamped, on the
// path of OTLP for its signal.
func TestAnExportIsPassedOnToTheNextReceiver(t *testing.T) {
	socket, got := forwardTo(t, http.StatusOK)
	h, dir, log := newService(t, func(c *Config) { c.ForwardSocket = socket })
	if w := export(h, "/ab/cd", "Metrics", "application/json", `{"resourceMetrics":[{}]}`); w.Code != http.StatusOK {
		t.Fatalf("the answer is %d %s", w.Code, w.Body)
	}
	f := <-got
	if f.path != "/v1/metrics" || f.contentType != "application/json" {
		t.Errorf("the next receiver got %s as %s, want /v1/metrics as application/json", f.path, f.contentType)
	}
	if raw := keptRaw(t, dir, "metrics"); len(raw) != 1 || raw[0] != string(f.body) {
		t.Errorf("the next receiver got %s, and the store holds %s", f.body, raw)
	}
	if !strings.Contains(log.String(), " forwarded=200 ") {
		t.Errorf("the line of the call does not say the forward: %s", log)
	}
}

// A next receiver that refuses or that is absent costs the forward alone:
// the export is kept, the task gets 200, and the line of the call says it.
func TestAFailedForwardKeepsTheExport(t *testing.T) {
	refusing, _ := forwardTo(t, http.StatusServiceUnavailable)
	for name, socket := range map[string]string{"refuses": refusing, "absent": filepath.Join(t.TempDir(), "none.sock")} {
		t.Run(name, func(t *testing.T) {
			h, dir, log := newService(t, func(c *Config) { c.ForwardSocket = socket })
			if w := export(h, "/ab", "Logs", "application/json", `{"resourceLogs":[{}]}`); w.Code != http.StatusOK {
				t.Fatalf("the answer is %d %s", w.Code, w.Body)
			}
			if got := len(kept(t, dir, "logs")); got != 1 {
				t.Fatalf("%d lines are kept, want 1", got)
			}
			line := log.String()
			if !strings.Contains(line, " forwarded=503 ") && !strings.Contains(line, " forwarded=0 ") {
				t.Errorf("the line of the call does not say the failed forward: %s", line)
			}
			if !strings.Contains(line, "forward_error=") {
				t.Errorf("the line of the call has no forward_error: %s", line)
			}
		})
	}
}

// The line of a call says who called, which signal, how many records, and
// the trace of the call, so that the journal stays the record of the call.
func TestTheLineOfACallSaysWhatWasTaken(t *testing.T) {
	const trace, span = "4bf92f3577b34da6a3ce929d0e0e4736", "00f067aa0ba902b7"
	h, _, log := newService(t, nil)
	r := servicetest.NewRequest("/ab/cd", "POST", "/"+svcName+"/Traces", traces)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set(service.TraceHeader, "00-"+trace+"-"+span+"-01")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("the answer is %d %s", w.Code, w.Body)
	}
	line := log.String()
	for _, want := range []string{"msg=call", " realm=/ab/cd ", " signal=traces ", " status=200 ", " records=3 ", " trace_id=" + trace + " ", " parent_span_id=" + span + " ", " bytes_up="} {
		if !strings.Contains(line, want) {
			t.Errorf("the line lacks %q: %s", want, line)
		}
	}
	if strings.Count(line, "msg=call") != 1 {
		t.Errorf("the log holds more than one line of the call: %s", line)
	}
	// A refusal has its line too.
	log.Reset()
	export(h, "/ab/cd", "Traces", "application/json", `{`)
	if line := log.String(); !strings.Contains(line, " status=400 ") || !strings.Contains(line, " records=0 ") {
		t.Errorf("the line of a refusal is %s", line)
	}
}

// The count of the records of an export is the count of its spans, its log
// records or its data points.
func TestRecordsAreCounted(t *testing.T) {
	h, _, log := newService(t, nil)
	for endpoint, c := range map[string]struct {
		body string
		want string
	}{
		"Logs":    {`{"resourceLogs":[{"scopeLogs":[{"logRecords":[{},{}]},{"logRecords":[{}]}]}]}`, " records=3 "},
		"Metrics": {`{"resourceMetrics":[{"scopeMetrics":[{"metrics":[{"name":"a","sum":{"dataPoints":[{},{}]}},{"name":"b","gauge":{"dataPoints":[{}]}},{"name":"c","histogram":{"dataPoints":[{}]}}]}]}]}`, " records=4 "},
	} {
		log.Reset()
		if w := export(h, "/ab", endpoint, "application/json", c.body); w.Code != http.StatusOK {
			t.Fatalf("%s: the answer is %d %s", endpoint, w.Code, w.Body)
		}
		if !strings.Contains(log.String(), c.want) {
			t.Errorf("%s: the line lacks %q: %s", endpoint, c.want, log)
		}
	}
}

// The service refuses to start without a name or without a directory that
// it can write.
func TestNewChecksItsConfiguration(t *testing.T) {
	if _, err := New(Config{Name: "", Dir: t.TempDir()}); err == nil {
		t.Error("New takes an empty name")
	}
	if _, err := New(Config{Name: svcName, Dir: ""}); err == nil {
		t.Error("New takes no directory")
	}
	if _, err := New(Config{Name: svcName, Dir: filepath.Join(t.TempDir(), "absent")}); err == nil {
		t.Error("New takes a directory that does not exist")
	}
	if _, err := New(Config{Name: svcName, ReadName: svcName, Dir: t.TempDir()}); err == nil {
		t.Error("New takes one name for both services")
	}
	if _, err := New(Config{Name: svcName, Dir: t.TempDir(), MaxBytes: -1}); err == nil {
		t.Error("New takes a bound below 1")
	}
	if _, err := New(Config{Name: svcName, Dir: t.TempDir(), MaxRowsBytes: -1}); err == nil {
		t.Error("New takes a bound of the rows below 1")
	}
}

// The description of the service is complete.
func TestTheDescriptionIsComplete(t *testing.T) {
	h, _, _ := newService(t, nil)
	d := servicetest.Check(t, h, svcName)
	if d.Protocol != Protocol {
		t.Errorf("the description has the protocol %q, want %q", d.Protocol, Protocol)
	}
	if len(d.Endpoints) != 3 {
		t.Errorf("the description has %d endpoints, want Traces, Metrics and Logs", len(d.Endpoints))
	}
	r := servicetest.Check(t, h, readName)
	if r.Protocol != ReadProtocol {
		t.Errorf("the description of the read service has the protocol %q, want %q", r.Protocol, ReadProtocol)
	}
	if len(r.Endpoints) != 3 {
		t.Errorf("the description of the read service has %d endpoints, want Usage, Trace and Follow", len(r.Endpoints))
	}
}

// An export that the service cannot keep is refused with unavailable, so
// that the client learns of the loss and can send it again.
func TestAnExportThatCannotBeKeptIsRefused(t *testing.T) {
	f := newFixture(t, nil)
	h, dir, log := f.h, f.dir, f.log
	f.s.store.close()
	w := export(h, "/ab", "Traces", "application/json", `{"resourceSpans":[{}]}`)
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"unavailable"`) {
		t.Fatalf("the answer is %d %s, want 503 unavailable", w.Code, w.Body)
	}
	if strings.Contains(w.Body.String(), dir) {
		t.Errorf("the answer names the directory: %s", w.Body)
	}
	if !strings.Contains(log.String(), " status=503 ") || !strings.Contains(log.String(), "closed") {
		t.Errorf("the line of the call does not say the cause: %s", log)
	}
}
