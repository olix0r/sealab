package linker

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// callMaps waits until log holds n lines of a call, and returns each line
// with every attribute that it has.
func callMaps(t *testing.T, log *syncBuffer, n int) []map[string]any {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		var lines []map[string]any
		for raw := range strings.SplitSeq(strings.TrimSpace(log.String()), "\n") {
			if raw == "" {
				continue
			}
			var line map[string]any
			if err := json.Unmarshal([]byte(raw), &line); err != nil {
				t.Fatal(err)
			}
			if line["msg"] == "call" {
				lines = append(lines, line)
			}
		}
		if len(lines) >= n || time.Now().After(deadline) {
			if len(lines) != n {
				t.Fatalf("the log holds %d lines of a call, want %d: %v", len(lines), n, lines)
			}
			return lines
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// seeing returns a service that sends the header of each call to seen, reads
// the body, and answers with answer.
func seeing(seen chan<- http.Header, answer string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		// The Linker reads the description of a service that a realm binds.
		if r.Method == http.MethodPost {
			seen <- r.Header.Clone()
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, answer)
	})
}

func post(extra, body string) string {
	return "POST /" + readService + "/List HTTP/1.1\r\nHost: sealab\r\n" + extra + "Content-Length: " + strconv.Itoa(len(body)) + "\r\n\r\n" + body
}

const (
	clientTrace = "4bf92f3577b34da6a3ce929d0e0e4736"
	clientSpan  = "00f067aa0ba902b7"
)

// A call to a name below /sys is in the trace of its own trace context, below the
// client's span, and its line has a span of the Linker's own.
func TestACallCarriesTheClientsTraceAndItsLineSaysIt(t *testing.T) {
	const body, answer = `{"a":"bcdef"}`, `{"runs":[]}`
	socket, log := realmOver(t, seeing(make(chan http.Header, 1), answer))
	got := exchange(t, socket, post("traceparent: 00-"+clientTrace+"-"+clientSpan+"-00\r\n", body), 1, "POST")
	if len(got) != 1 || got[0].status != http.StatusOK {
		t.Fatalf("answers %v, want 200", statuses(got))
	}
	line := callMaps(t, log, 1)[0]
	if span, _ := line["span_id"].(string); len(span) != 16 || span == clientSpan {
		t.Fatalf("the line has the span %q, want one of the Linker's own", span)
	}
	for name, want := range map[string]any{
		"trace_id":       clientTrace,
		"parent_span_id": clientSpan,
		"bytes_up":       float64(len(body)),
		"bytes_down":     float64(len(answer)),
		"service":        sysTaskName,
		"endpoint":       "List",
		"status":         float64(http.StatusOK),
		"host_service":   TaskService,
	} {
		if line[name] != want {
			t.Errorf("the line has %s %v, want %v: %v", name, line[name], want, line)
		}
	}
	if d, ok := line["duration"].(float64); !ok || d <= 0 {
		t.Errorf("the line has the duration %v, want a time above 0: %v", line["duration"], line)
	}
	// demo/demo.sh reads the status and the service of the host as one
	// run of the line, so nothing stands between the two.
	if run := `"status":200,"host_service":"` + TaskService + `"`; !strings.Contains(log.String(), run) {
		t.Errorf("the line is %s, want the run %s", log.String(), run)
	}
}

// A call with no trace context, or with one that is not valid, is in the trace of
// the ask, below its span.
func TestACallWithNoValidTraceContextIsInTheTraceOfTheAsk(t *testing.T) {
	valid := "00-" + clientTrace + "-" + clientSpan + "-01"
	for name, extra := range map[string]string{
		"no context":         "",
		"a trace state only": "tracestate: vendor=x\r\n",
		"another version":    "traceparent: 01-" + clientTrace + "-" + clientSpan + "-01\r\ntracestate: vendor=x\r\n",
		"a trace of zeros":   "traceparent: 00-00000000000000000000000000000000-" + clientSpan + "-01\r\n",
		"two contexts":       "traceparent: " + valid + "\r\ntraceparent: " + valid + "\r\ntracestate: vendor=x\r\n",
		"junk":               "traceparent: junk\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			socket, log := realmOver(t, seeing(make(chan http.Header, 1), `{}`))
			got := exchange(t, socket, post(extra, `{}`), 1, "POST")
			if len(got) != 1 || got[0].status != http.StatusOK {
				t.Fatalf("answers %v, want 200", statuses(got))
			}
			line := callMaps(t, log, 1)[0]
			if p, _ := line["parent_span_id"].(string); len(p) != 16 || p == clientSpan || line["trace_id"] == clientTrace {
				t.Fatalf("the line is %v, want the trace of the ask below its span", line)
			}
		})
	}
}

// The line of a relay that aborts is still written, with the trace and the
// bytes that passed before the abort.
func TestTheLineOfARelayThatAbortsHasItsTraceAndItsBytes(t *testing.T) {
	const part = `{"runs":`
	socket, log := realmOver(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// The service promises a body that it does not send.
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			panic(err)
		}
		buf.WriteString("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n" + part)
		buf.Flush()
		conn.Close()
	}))
	exchange(t, socket, post("traceparent: 00-"+clientTrace+"-"+clientSpan+"-01\r\n", `{}`), 1, "POST")
	line := callMaps(t, log, 1)[0]
	if line["aborted"] != true || line["trace_id"] != clientTrace {
		t.Fatalf("the line is %v, want aborted and the client's trace", line)
	}
	if line["bytes_down"] != float64(len(part)) {
		t.Fatalf("the line has bytes_down %v, want %d", line["bytes_down"], len(part))
	}
	if _, ok := line["duration"].(float64); !ok {
		t.Fatalf("the line has no duration: %v", line)
	}
}

// spawnWith starts a task in the realm dev through the root, with the
// header lines of extra, and returns the environment that the Runner got.
func spawnWith(t *testing.T, l *Linker, fr *fakeRunner, extra http.Header, body string) map[string]string {
	t.Helper()
	r := httptest.NewRequest("POST", "http://sealab"+taskSvc+"/Spawn", strings.NewReader(body))
	for name, values := range extra {
		r.Header[name] = values
	}
	w := httptest.NewRecorder()
	rootHandler(l).ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("Spawn %s: answer %d %s", body, w.Code, w.Body)
	}
	return startedEnv(t, fr)
}

// A realm's environment that names the variable chooses the trace of its
// tasks, as a task's own does: the maker of the realm chose it. Each task's
// programs are below the span of that task's life.
func TestATaskIsBelowItsLifeInTheTraceOfItsRealmsEnvironment(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	const own = "00-33333333333333333333333333333333-4444444444444444-00"
	newNamed(t, rootCaller(l), `{"name":"dev","bind":["/sealab.task"],"env":{"TRACEPARENT":"`+own+`"}}`)
	env := spawnWith(t, l, fr, http.Header{"Traceparent": {"00-" + clientTrace + "-" + clientSpan + "-01"}}, `{"realm":"dev","image":"img"}`)
	starts := fr.started()
	_, parent, life := lifeIDs(t, l, starts[len(starts)-1].ID)
	if env[service.TraceEnv] != "00-33333333333333333333333333333333-"+life+"-00" || parent != "4444444444444444" {
		t.Fatalf("the task has %s %q and its life is below %s, want the trace of its realm's environment below the span %s of its life, which is below the maker's span", service.TraceEnv, env[service.TraceEnv], parent, life)
	}
}

// A client that names traceparent in Connection asks each hop to remove the
// header. The Linker reads the trace before it removes the header, so the
// call stays in the client's trace.
func TestATraceContextThatConnectionNamesStillNamesTheTrace(t *testing.T) {
	socket, log := realmOver(t, seeing(make(chan http.Header, 1), `{}`))
	got := exchange(t, socket, post("Connection: traceparent\r\ntraceparent: 00-"+clientTrace+"-"+clientSpan+"-01\r\n", `{}`), 1, "POST")
	if len(got) != 1 || got[0].status != http.StatusOK {
		t.Fatalf("answers %v, want 200", statuses(got))
	}
	line := callMaps(t, log, 1)[0]
	if line["trace_id"] != clientTrace || line["parent_span_id"] != clientSpan {
		t.Fatalf("the line is %v, want the client's trace and span", line)
	}
}

// bytes_up is the bytes of the body that the Linker read, and no length that
// the client stated: a service that answers before the body ends leaves the
// rest unread.
func TestTheLineOfAnAnswerBeforeTheBodysEndHasTheBytesThatWereRead(t *testing.T) {
	const part = "0123456789"
	socket, log := realmOver(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadFull(r.Body, make([]byte, len(part))); err != nil {
			panic(err)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{}`)
	}))
	raw := "POST /" + readService + "/List HTTP/1.1\r\nHost: sealab\r\nContent-Length: 100\r\n\r\n" + part
	got := exchange(t, socket, raw, 1, "POST")
	if len(got) != 1 || got[0].status != http.StatusOK {
		t.Fatalf("answers %v, want 200", statuses(got))
	}
	line := callMaps(t, log, 1)[0]
	if line["bytes_up"] != float64(len(part)) {
		t.Fatalf("the line has bytes_up %v, want %d: %v", line["bytes_up"], len(part), line)
	}
}
