package linker

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/service"
)

// spanOf is a span of a call of path, for a test of the sender alone.
func spanOf(path, endpoint string) callSpan {
	return callSpan{
		path: path, trace: service.TraceParent{TraceID: clientTrace, SpanID: clientSpan, Flags: "01"},
		service: serviceA, target: serviceA, endpoint: endpoint, status: http.StatusOK, began: time.Now(),
	}
}

// droppedCounts returns the count of each line of dropped spans in log.
func droppedCounts(t *testing.T, log *syncBuffer) []int {
	t.Helper()
	var counts []int
	for raw := range strings.SplitSeq(strings.TrimSpace(log.String()), "\n") {
		var line struct {
			Msg   string `json:"msg"`
			Count int    `json:"count"`
		}
		if raw == "" {
			continue
		}
		if err := json.Unmarshal([]byte(raw), &line); err != nil {
			t.Fatal(err)
		}
		if line.Msg == "spans dropped" {
			counts = append(counts, line.Count)
		}
	}
	return counts
}

// wantDropped waits until the lines of log count want dropped spans in all.
func wantDropped(t *testing.T, log *syncBuffer, want int) {
	t.Helper()
	sum := func() (n int) {
		for _, c := range droppedCounts(t, log) {
			n += c
		}
		return n
	}
	for deadline := time.Now().Add(5 * time.Second); sum() != want; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the lines count %v dropped spans, want %d in all: %s", droppedCounts(t, log), want, log.String())
		}
	}
}

// A call of a service of the host from the host's socket makes a span in the
// path of the root, with the attributes of the span of a realm's call. A Run
// or a Spawn from the root makes one too.
func TestACallOfAHostsServiceFromTheRootMakesASpan(t *testing.T) {
	got := make(chan sent, 16)
	l, _ := newTestLinker(t, newFakeRunner(), func(c *Config) {
		c.Services.(*fakeHost).put(host.TelemetryWriteName, telemetryStandIn(got, http.StatusOK))
	})
	if w := do(l.Root(), "POST", "/"+serviceA+"/Echo", `{}`); w.Code != http.StatusOK {
		t.Fatalf("the call answers %d", w.Code)
	}
	s := next(t, got)
	if s.path != "/" || s.speaker != "system" || !slices.Equal(s.names(), []string{serviceA + "/Echo"}) {
		t.Fatalf("the call gives the spans %v of %q for the speaker %q, want the one of Echo, of / for system", s.names(), s.path, s.speaker)
	}
	sp := s.spans[0]
	for key, want := range map[string]string{"sealab.service": serviceA, "sealab.host_service": serviceA, "sealab.endpoint": "Echo"} {
		if got := attrValue(sp, key)["stringValue"]; got != want {
			t.Errorf("%s is %v, want %s", key, got, want)
		}
	}
	if got := attrValue(sp, "http.response.status_code")["intValue"]; got != "200" {
		t.Errorf("the status is %v, want 200", got)
	}
	none(t, got)
	startTask(t, rootCaller(l), `["/`+serviceA+`"]`)
	if s := next(t, got); s.path != "/" || !slices.Equal(s.names(), []string{keyShown(TaskService) + "/Spawn"}) {
		t.Fatalf("the start of a task from the root gives the spans %v of %q, want the one of Spawn, of /", s.names(), s.path)
	}
}

// A call of the read service from the host's socket makes no span: `sealab
// top` polls it there, and its reads would fill the store that it reads. The
// Linker's own endpoints, which top polls too, make none.
func TestACallOfTheReaderOrOfTheLinkerFromTheRootMakesNoSpan(t *testing.T) {
	got := make(chan sent, 16)
	l, _ := newTestLinker(t, newFakeRunner(), func(c *Config) {
		h := c.Services.(*fakeHost)
		h.put(host.TelemetryWriteName, telemetryStandIn(got, http.StatusOK))
		h.put(host.TelemetryReadName, answering(host.TelemetryReadName))
	})
	for _, c := range []struct{ method, path string }{
		{"POST", "/" + host.TelemetryReadName + "/Usage"},
		{"POST", "/" + host.TelemetryReadName + "/Follow"},
		{"POST", "/" + RealmService + "/List"},
		{"POST", "/" + TaskService + "/List"},
		{"POST", "/" + VolumeService + "/List"},
		{"GET", "/"},
	} {
		do(l.Root(), c.method, c.path, `{}`)
	}
	none(t, got)
}

// A panic of an export does not end the Linker. A relay that fails after
// the status panics with http.ErrAbortHandler, and a fault panics with
// another value: the spans of each are dropped and counted, the fault has a
// line, and the next export goes.
func TestAnExportThatPanicsDoesNotEndTheLinker(t *testing.T) {
	old := spanReport
	spanReport = 0
	t.Cleanup(func() { spanReport = old })
	log := &syncBuffer{}
	got := make(chan sent, 16)
	var exports atomic.Int32
	taking := telemetryStandIn(got, http.StatusOK)
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) {
		c.Log = slog.New(slog.NewJSONHandler(log, nil))
		c.Services.(*fakeHost).put(host.TelemetryWriteName, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch exports.Add(1) {
			case 1:
				panic(http.ErrAbortHandler)
			case 2:
				panic("a fault of the relay")
			}
			taking.ServeHTTP(w, r)
		}))
	})
	wait := func(n int32) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); exports.Load() < n; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("the telemetry service got %d exports, want %d", exports.Load(), n)
			}
		}
	}
	// The start is two exports, the record of the task's start and the
	// span of the Spawn, and both panic.
	task := socketCaller(socketOf(dir, startTask(t, rootCaller(l), `["/`+serviceA+`"]`)))
	wait(2)
	for n := range int32(2) {
		if a := mustCall(t, task, "POST", "/"+serviceA+"/Echo", `{}`); a.status != http.StatusOK {
			t.Fatalf("the call answers %d %s", a.status, a.body)
		}
		wait(n + 3)
	}
	if s := next(t, got); !slices.Equal(s.names(), []string{serviceA + "/Echo"}) {
		t.Fatalf("after two exports that panicked, the service gets %v, want the span of the call", s.names())
	}
	wantDropped(t, log, 2)
	if text := log.String(); strings.Count(text, `"msg":"an export of spans panicked"`) != 1 || !strings.Contains(text, "a fault of the relay") || !strings.Contains(text, "spanSender).send") {
		t.Fatalf("the log has no one line of the fault with its value and its stack: %s", text)
	}
}

// An export states one path, so the spans of one batch go in one export for
// each path, in the order in which each path came.
func TestTheSpansOfEachPathGoInAnExportOfTheirOwn(t *testing.T) {
	got := make(chan sent, 16)
	entered, gate := make(chan struct{}, 16), make(chan struct{})
	taking := telemetryStandIn(got, http.StatusOK)
	table := testTable()
	table.put(host.TelemetryWriteName, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		<-gate
		taking.ServeHTTP(w, r)
	}))
	s := newSpanSender(table, slog.New(slog.DiscardHandler))
	t.Cleanup(s.close)
	// The first export waits in the service, and the next four spans wait
	// in the queue, so they are one batch.
	s.add(spanOf("/a", "First"))
	<-entered
	s.add(spanOf("/a", "One"))
	s.add(spanOf("/b", "Two"))
	s.add(spanOf("/a", "Three"))
	s.add(spanOf("/b", "Four"))
	close(gate)
	for i, want := range []struct {
		path  string
		names []string
	}{
		{"/a", []string{serviceA + "/First"}},
		{"/a", []string{serviceA + "/One", serviceA + "/Three"}},
		{"/b", []string{serviceA + "/Two", serviceA + "/Four"}},
	} {
		if e := next(t, got); e.path != want.path || !slices.Equal(e.names(), want.names) {
			t.Fatalf("export %d has the spans %v of %q, want %v of %q", i, e.names(), e.path, want.names, want.path)
		}
	}
}

// The line that counts the dropped spans comes at most once in its time,
// and the stop of the sender says the rest.
func TestTheLineOfDroppedSpansComesOnceInItsTimeAndAtTheStop(t *testing.T) {
	old := spanReport
	spanReport = time.Hour
	t.Cleanup(func() { spanReport = old })
	log := &syncBuffer{}
	got := make(chan sent, 16)
	table := testTable()
	table.put(host.TelemetryWriteName, telemetryStandIn(got, http.StatusServiceUnavailable))
	s := newSpanSender(table, slog.New(slog.NewJSONHandler(log, nil)))
	for i := range 3 {
		s.add(spanOf("/a", fmt.Sprint("Call", i)))
		next(t, got)
	}
	s.close()
	if counts := droppedCounts(t, log); !slices.Equal(counts, []int{1, 2}) {
		t.Fatalf("the lines count %v dropped spans, want 1 at the first and 2 at the stop", counts)
	}
}

// A stop of the sender loses the spans of the export that waits and the
// spans of the queue, and it counts each of them.
func TestTheSpansThatAStopLosesAreCounted(t *testing.T) {
	old := spanReport
	spanReport = time.Hour
	t.Cleanup(func() { spanReport = old })
	log := &syncBuffer{}
	entered := make(chan struct{}, 16)
	table := testTable()
	table.put(host.TelemetryWriteName, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		<-r.Context().Done()
	}))
	s := newSpanSender(table, slog.New(slog.NewJSONHandler(log, nil)))
	s.add(spanOf("/a", "First"))
	<-entered
	for i := range 5 {
		s.add(spanOf("/a", fmt.Sprint("Call", i)))
	}
	s.close()
	sum := 0
	for _, c := range droppedCounts(t, log) {
		sum += c
	}
	if sum != 6 {
		t.Fatalf("the lines count %v dropped spans, want 6 in all", droppedCounts(t, log))
	}
}

// Run makes a span as Spawn does, in the path of its caller, when the call
// ends.
func TestRunMakesASpanInThePathOfItsCaller(t *testing.T) {
	got := make(chan sent, 16)
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, func(c *Config) {
		c.Services.(*fakeHost).put(host.TelemetryWriteName, telemetryStandIn(got, http.StatusOK))
	})
	id := startTask(t, rootCaller(l), spawning)
	next(t, got)
	resp := runCall(t, socketOf(dir, id), strings.NewReader(runBody))
	child := resp.Header.Get(TaskHeader)
	if resp.StatusCode != http.StatusOK || child == "" {
		t.Fatalf("answer %d, headers %v", resp.StatusCode, resp.Header)
	}
	w := fr.pipe(t, child)
	none(t, got)
	endRun(fr, child, "exited", ptr(0))
	endFrames(t, fr, child, w)
	io.Copy(io.Discard, resp.Body)
	s := next(t, got)
	if want := "/" + realmOfTask(t, l, id) + "/" + id; s.path != want || !slices.Equal(s.names(), []string{keyShown(TaskService) + "/Run"}) {
		t.Fatalf("the export has the spans %v of %q, want the one of Run, of %q", s.names(), s.path, want)
	}
}

// A call that is cut after its status has the status of an error in its
// span, whatever status the service gave.
func TestTheSpanOfACallThatIsCutSaysSo(t *testing.T) {
	got := make(chan sent, 16)
	log := &syncBuffer{}
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) {
		c.Log = slog.New(slog.NewJSONHandler(log, nil))
		c.Services.(*fakeHost).put(host.TelemetryWriteName, telemetryStandIn(got, http.StatusOK))
		c.Services.(*fakeHost).put("test.Cuts", Upstream(serveUnix(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			// The service promises a body that it does not send.
			conn, buf, err := http.NewResponseController(w).Hijack()
			if err != nil {
				panic(err)
			}
			buf.WriteString("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n{")
			buf.Flush()
			conn.Close()
		}))))
	})
	id := startTask(t, rootCaller(l), `["/test.Cuts"]`)
	next(t, got)
	exchange(t, socketOf(dir, id), "POST /test.Cuts/Call HTTP/1.1\r\nHost: sealab\r\nContent-Length: 2\r\n\r\n{}", 1, "POST")
	s := next(t, got)
	if !slices.Equal(s.names(), []string{"test.Cuts/Call"}) {
		t.Fatalf("the spans are %v, want the one of the call", s.names())
	}
	status, _ := s.spans[0]["status"].(map[string]any)
	if status["code"] != float64(2) || attr(s.spans[0], "http.response.status_code") != "200" {
		t.Fatalf("the span of a call that was cut is %v, want the status of an error with the 200 of the service", s.spans[0])
	}
	// The line of the call names the host's service too.
	var line map[string]any
	for _, l := range callMaps(t, log, 3) {
		if l["endpoint"] == "Call" {
			line = l
		}
	}
	if line["aborted"] != true || line["host_service"] != "test.Cuts" {
		t.Fatalf("the line of the call is %v, want aborted, with the host's service", line)
	}
}

// A directory of the telemetry service that no program serves holds no
// call: the Linker makes the spans, finds no socket, and counts them.
func TestATelemetryDirectoryThatNoProgramServesHoldsNoCall(t *testing.T) {
	old := spanReport
	spanReport = 0
	t.Cleanup(func() { spanReport = old })
	services := filepath.Join(shortDir(t), "s")
	if err := os.MkdirAll(filepath.Join(services, host.TelemetryWriteName), 0o700); err != nil {
		t.Fatal(err)
	}
	const name = "team.a"
	serveSocket(t, filepath.Join(services, name, host.SocketName), answering(name))
	d, err := host.OpenDir(services)
	if err != nil {
		t.Fatal(err)
	}
	log := &syncBuffer{}
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) {
		c.Services = HostDir(d, nil)
		c.Log = slog.New(slog.NewJSONHandler(log, nil))
	})
	task := socketCaller(socketOf(dir, startTask(t, rootCaller(l), `["/`+name+`"]`)))
	began := time.Now()
	if a := mustCall(t, task, "POST", "/"+name+"/Echo", `{}`); a.status != http.StatusOK {
		t.Fatalf("the call answers %d %s", a.status, a.body)
	}
	if took := time.Since(began); took > 2*time.Second {
		t.Fatalf("the call took %v", took)
	}
	// The record of the task's start, the span of the Spawn and the span
	// of the call: wantDropped waits for the whole sum.
	wantDropped(t, log, 3)
}
