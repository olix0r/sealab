package sealab

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// ndjson answers with the lines, as a stream of lines.
func ndjson(lines ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		for _, l := range lines {
			io.WriteString(w, l+"\n")
			w.(http.Flusher).Flush()
		}
	}
}

// raw answers with the bytes as they are, on a connection that it closes, so
// that a test makes a cut answer.
func raw(bytes string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		c, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		io.WriteString(c, bytes)
		c.Close()
	}
}

func chunk(s string) string { return fmt.Sprintf("%x\r\n%s\r\n", len(s), s) }

const ndjsonHead = "HTTP/1.1 200 OK\r\nContent-Type: application/x-ndjson\r\nTransfer-Encoding: chunked\r\n\r\n"

// collect is a program that reads a stream into a list, and prints the lines
// that came and the error that ended the loop, if any.
const collect = `
import json, sealab
got, err = [], None
try:
    for line in sealab.stream("svc", "Changes", %s):
        got.append(line)
except sealab.Error as e:
    err = {"code": e.code, "message": e.message, "status": e.status}
print(json.dumps({"got": got, "err": err}))
`

func TestStreamGivesEachLineDecodedAndAnEmptyObjectLikeAnyOther(t *testing.T) {
	var path, ctype, body string
	got := run(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		path, ctype, body = r.Method+" "+r.URL.Path, r.Header.Get("Content-Type"), string(b)
		ndjson(`{"change":{"did":"x"},"cursor":"7"}`, `{}`, `{"error":{"code":"unavailable","message":"m"}}`, `{"gone":true}`)(w, r)
	}, "", fmt.Sprintf(collect, `{"cursor": "5"}`))
	if path != "POST /svc/Changes" || ctype != "application/json" || body != `{"cursor": "5"}` {
		t.Errorf("the request is %q %q %q", path, ctype, body)
	}
	lines, _ := got["got"].([]any)
	if len(lines) != 4 || got["err"] != nil {
		t.Fatalf("got %v", got)
	}
	if m, _ := lines[1].(map[string]any); len(m) != 0 {
		t.Errorf("the empty object came as %v", lines[1])
	}
	if m, _ := lines[2].(map[string]any); m["error"] == nil {
		t.Errorf("a line with an error member is a line like another, and it came as %v", lines[2])
	}
}

// The module gives a line as it arrives. A module that reads the answer whole
// first gives the first line after the server's pause.
func TestStreamGivesALineBeforeTheNextArrives(t *testing.T) {
	got := run(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		io.WriteString(w, `{"n":1}`+"\n")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
			io.WriteString(w, `{"n":2}`+"\n")
		}
	}, "", `
import json, sealab, time
t0 = time.monotonic()
for line in sealab.stream("svc", "E", {}):
    print(json.dumps({"n": line["n"], "after": time.monotonic() - t0}))
    break
`)
	if after, _ := got["after"].(float64); got["n"] != 1.0 || after > 1.5 {
		t.Errorf("the first line came as %v", got)
	}
}

func TestStreamRaisesAnErrorBeforeTheFirstLineAtTheFirstStep(t *testing.T) {
	got := run(t, answer(404, `{"code":"not_found","message":"no such thing"}`), "", `
import json, sealab
g = sealab.stream("svc", "E", {})
made = True
try:
    next(g)
    print(json.dumps({"made": made, "err": None}))
except sealab.Error as e:
    print(json.dumps({"made": made, "err": [e.code, e.message, e.status]}))
`)
	err, _ := got["err"].([]any)
	if got["made"] != true || len(err) != 3 || err[0] != "not_found" || err[1] != "no such thing" || err[2] != 404.0 {
		t.Errorf("got %v", got)
	}
	got = run(t, nil, "/nonexistent/s.sock", fmt.Sprintf(collect, `{}`))
	if e, _ := got["err"].(map[string]any); e["code"] != "unavailable" || e["status"] != nil {
		t.Errorf("no socket: %v", got)
	}
}

func TestStreamRaisesForAnAnswerThatIsNotWhole(t *testing.T) {
	for _, c := range []struct {
		name    string
		h       http.HandlerFunc
		lines   int
		message string
	}{
		{"another content type", answer(200, `{"a":1}`+"\n"), 0, "content type"},
		{"a line that is no JSON", ndjson(`{"a":1}`, `not json`), 1, "not JSON"},
		{"a line that is no object", ndjson(`{"a":1}`, `[1]`), 1, "not one JSON object"},
		{"an empty line", ndjson(`{"a":1}`, ``), 1, "not JSON"},
		{"a cut inside a line", raw(ndjsonHead + chunk(`{"a":1}`+"\n") + chunk(`{"b`)), 1, "cut"},
		{"a cut between two lines, with no last chunk", raw(ndjsonHead + chunk(`{"a":1}`+"\n")), 1, "cut"},
		{"a cut of a counted answer", raw("HTTP/1.1 200 OK\r\nContent-Type: application/x-ndjson\r\nContent-Length: 100\r\n\r\n" + `{"a":1}` + "\n"), 1, "cut"},
		{"a line that ends the answer with no newline", raw(ndjsonHead + chunk(`{"a":1}`+"\n"+`{"b":2}`) + "0\r\n\r\n"), 1, "cut"},
	} {
		got := run(t, c.h, "", fmt.Sprintf(collect, `{}`))
		lines, _ := got["got"].([]any)
		e, _ := got["err"].(map[string]any)
		msg, _ := e["message"].(string)
		if len(lines) != c.lines || e["code"] != "internal" || !strings.Contains(msg, c.message) {
			t.Errorf("%s: got %v", c.name, got)
		}
	}
}

func TestStreamEndsWithNoExceptionAtTheEndOfAWholeAnswer(t *testing.T) {
	for name, h := range map[string]http.HandlerFunc{
		"chunked": ndjson(`{"a":1}`, `{"b":2}`),
		"counted": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
			w.Header().Set("Content-Length", "16")
			io.WriteString(w, `{"a":1}`+"\n"+`{"b":2}`+"\n")
		},
		"empty": ndjson(),
	} {
		got := run(t, h, "", fmt.Sprintf(collect, `{}`))
		lines, _ := got["got"].([]any)
		if got["err"] != nil || len(lines) != map[string]int{"chunked": 2, "counted": 2, "empty": 0}[name] {
			t.Errorf("%s: got %v", name, got)
		}
	}
}

func TestStreamBoundsALineAt2MiB(t *testing.T) {
	const max = 2 << 20
	for _, c := range []struct {
		size int
		ok   bool
	}{{max, true}, {max + 1, false}} {
		pad := strings.Repeat("a", c.size-len(`{"p":""}`))
		got := run(t, ndjson(`{"p":"`+pad+`"}`, `{"n":2}`), "", fmt.Sprintf(collect, `{}`))
		lines, _ := got["got"].([]any)
		e, _ := got["err"].(map[string]any)
		msg, _ := e["message"].(string)
		if c.ok && (got["err"] != nil || len(lines) != 2) {
			t.Errorf("a line of exactly 2 MiB: got an error %v", e)
		}
		if !c.ok && (len(lines) != 0 || e["code"] != "internal" || !strings.Contains(msg, "2 MiB")) {
			t.Errorf("a line of 2 MiB and one byte: got %.200v", got)
		}
	}
}

// leaves is a program that leaves the loop in one way, and then waits, so that
// a connection that stays open stays open for the wait.
const leaves = `
import json, sealab, time
%s
time.sleep(1.5)
print(json.dumps({}))
`

func TestStreamClosesTheConnectionWhenTheCallerLeavesTheLoop(t *testing.T) {
	for name, program := range map[string]string{
		"break": `
for line in sealab.stream("svc", "E", {}):
    break`,
		"close": `
g = sealab.stream("svc", "E", {})
next(g)
g.close()`,
		"an exception": `
try:
    for line in sealab.stream("svc", "E", {}):
        raise ValueError("stop")
except ValueError as e:
    kept = e`,
		"the end of a loop of a function": `
def f():
    for line in sealab.stream("svc", "E", {}):
        return line
f()`,
	} {
		var mu sync.Mutex
		var sent, closed time.Time
		run(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/x-ndjson")
			io.WriteString(w, `{"n":1}`+"\n")
			w.(http.Flusher).Flush()
			mu.Lock()
			sent = time.Now()
			mu.Unlock()
			<-r.Context().Done()
			mu.Lock()
			closed = time.Now()
			mu.Unlock()
		}, "", fmt.Sprintf(leaves, program))
		mu.Lock()
		if closed.IsZero() || closed.Sub(sent) > time.Second {
			t.Errorf("%s: the connection closed %v after the first line, and the program waited 1.5 s", name, closed.Sub(sent))
		}
		mu.Unlock()
	}
}

func TestStreamReadsNoFurtherAheadThanItMust(t *testing.T) {
	var mu sync.Mutex
	var sent int
	line := `{"p":"` + strings.Repeat("a", 1<<10) + `"}` + "\n"
	run(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		for i := 0; i < 64<<10; i++ {
			if _, err := io.WriteString(w, line); err != nil {
				return
			}
			mu.Lock()
			sent += len(line)
			mu.Unlock()
		}
	}, "", fmt.Sprintf(leaves, `
for line in sealab.stream("svc", "E", {}):
    break
`))
	mu.Lock()
	defer mu.Unlock()
	// The sockets hold some hundreds of KiB. A module that read the answer
	// whole would take the 64 MiB.
	if sent > 8<<20 {
		t.Errorf("the server wrote %d bytes to a program that read one line", sent)
	}
}

func TestStreamCarriesTheTraceContextOfTheUnit(t *testing.T) {
	var mu sync.Mutex
	var headers []string
	got := run(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		headers = append(headers, r.Header.Get("Traceparent"))
		mu.Unlock()
		ndjson(`{}`)(w, r)
	}, "", `
import json, sealab
sealab._export = lambda *a: None
with sealab.span("work") as u:
    list(sealab.stream("svc", "E", {}))
    print(json.dumps({"tp": u.traceparent}))
`)
	mu.Lock()
	defer mu.Unlock()
	if tp, _ := got["tp"].(string); len(headers) != 1 || headers[0] == "" || headers[0] != tp {
		t.Errorf("the call has the trace header %q, want the unit's %v", headers, got["tp"])
	}
}
