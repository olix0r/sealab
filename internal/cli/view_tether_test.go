//go:build cgo

package cli

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/telemetry"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/service"
)

const (
	// tetherCaller is the path of the caller whose socket the views use, and
	// tetherServer the path of the server's task, which is not below it.
	tetherCaller = "/x"
	tetherServer = "/srv/s1"
	tetherConn   = "00000000000000c1"
)

// tetherCallHost is the lists of rowsHost with the real telemetry service as its
// read service, which holds one call that the task w1 made by its tether: the
// Linker's record and span of the connection, and the span that a server of the
// package service sent of the call. reader is the path of the caller of the
// views, above the task: "" for the host. With relayed, it holds too the
// Linker's span of the same call by the relay.
func tetherCallHost(t *testing.T, reader string, relayed bool) *rowsHost {
	t.Helper()
	tel, err := telemetry.New(telemetry.Config{Name: "sealab.telemetry.write", ReadName: "sealab.telemetry.read", Dir: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tel.Close() })
	h := service.Handler(append(tel.Services(), tel.ReadServices()...)...)
	export := func(scope, path, body string, header ...string) int {
		r := httptest.NewRequest("POST", "http://sealab/sealab.telemetry.write/"+path, strings.NewReader(body))
		r.Header.Set(service.ScopeHeader, scope)
		r.Header.Set("Content-Type", "application/json")
		for i := 0; i+1 < len(header); i += 2 {
			r.Header.Set(header[i], header[i+1])
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}

	began := time.Now().Add(-time.Second)
	attrs := fmt.Sprintf(`[{"key":"sealab.service","value":{"stringValue":"bsky.read"}},{"key":"sealab.host_service","value":{"stringValue":"bsky.read"}},{"key":%q,"value":{"stringValue":%q}}]`, otlp.ServerPathAttr, tetherServer)
	record := fmt.Sprintf(`{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"eventName":%q,"traceId":%q,"spanId":%q,"timeUnixNano":"%d","attributes":%s}]}]}]}`,
		otlp.ConnectionStartedEvent, jsonTraceA, tetherConn, began.UnixNano(), attrs)
	if code := export(reader+"/r/w1", "Logs", record, service.SpeakerHeader, service.SpeakerSystem); code != 200 {
		t.Fatalf("the Linker's record: %d", code)
	}

	// The server: its spans go by its realm socket, with the trace of its task.
	sockets, err := os.MkdirTemp("", "s")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockets) })
	listen := func(name string) net.Listener {
		ln, err := net.Listen("unix", filepath.Join(sockets, name))
		if err != nil {
			t.Fatal(err)
		}
		return ln
	}
	realm := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.WriteHeader(export(tetherServer, "Traces", string(body), service.TraceHeader, "00-"+jsonTraceB+"-00000000000000f1-01"))
	})}
	go realm.Serve(listen("realm"))
	t.Cleanup(func() { realm.Close() })
	spans := service.NewSpanSender(filepath.Join(sockets, "realm"), slog.New(slog.DiscardHandler))
	server := &http.Server{Handler: service.Handler(service.Service{Name: "main.model", Description: "d", FirstLine: true, Endpoints: []service.Endpoint{
		{Name: "Ask", Description: "d", Call: service.Typed(func(context.Context, struct{}) (struct{}, error) { return struct{}{}, nil })},
	}})}
	ln := listen("call")
	go server.Serve(service.ReadFirstLine(server, time.Minute, spans)(ln))
	t.Cleanup(func() { server.Close() })
	conn, err := net.Dial("unix", filepath.Join(sockets, "call"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(conn, "sealab-call 1 /r/w1 main.model - 00-%s-%s-01\nPOST /Ask HTTP/1.1\r\nHost: x\r\nConnection: close\r\nContent-Length: 2\r\n%s: /r/w1\r\n\r\n{}", jsonTraceA, tetherConn, service.ScopeHeader)
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("the call: %v %v", resp, err)
	}
	io.Copy(io.Discard, resp.Body)
	spans.Close()

	span := fmt.Sprintf(`{"resourceSpans":[{"scopeSpans":[{"spans":[{"traceId":%q,"spanId":%q,"name":%q,"kind":2,"startTimeUnixNano":"%d","endTimeUnixNano":"%d","attributes":%s}]}]}]}`,
		jsonTraceA, tetherConn, otlp.ConnectionSpanName, began.UnixNano(), time.Now().Add(time.Second).UnixNano(), attrs)
	if code := export(reader+"/r/w1", "Traces", span, service.SpeakerHeader, service.SpeakerSystem); code != 200 {
		t.Fatalf("the Linker's span: %d", code)
	}

	if relayed {
		call := fmt.Sprintf(`{"resourceSpans":[{"scopeSpans":[{"spans":[{"traceId":%q,"spanId":"00000000000000d1","name":"bsky.read/Ask","kind":2,"startTimeUnixNano":"%d","endTimeUnixNano":"%d","attributes":[{"key":"sealab.service","value":{"stringValue":"bsky.read"}},{"key":"sealab.host_service","value":{"stringValue":"bsky.read"}},{"key":"sealab.endpoint","value":{"stringValue":"Ask"}},{"key":"http.response.status_code","value":{"intValue":"200"}},{"key":"sealab.bytes_up","value":{"intValue":"2"}},{"key":"sealab.bytes_down","value":{"intValue":"3"}}]}]}]}]}`,
			jsonTraceC, began.UnixNano(), began.Add(time.Second).UnixNano())
		if code := export(reader+"/r/w1", "Traces", call, service.SpeakerHeader, service.SpeakerSystem); code != 200 {
			t.Fatalf("the Linker's span of the relayed call: %d", code)
		}
	}

	host := newRowsHost(t)
	host.read = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set(service.ScopeHeader, cmp.Or(reader, "/"))
		h.ServeHTTP(w, r)
	})
	return host
}

// A call that a task made by its tether is one call of view service, with the
// columns of a relayed call, filled: on the host, and in a realm. The connection
// is no call, and no answer to a realm names the server's path.
func TestViewServiceShowsACallByTheTether(t *testing.T) {
	type call struct {
		Caller, Task, Endpoint string
		Status                 int
		DurationNS             int64  `json:"duration_ns"`
		BytesUp                *int64 `json:"bytes_up"`
		BytesDown              *int64 `json:"bytes_down"`
		TraceID                string `json:"trace_id"`
		SpanID                 string `json:"span_id"`
	}
	view := func(t *testing.T, h *rowsHost, args ...string) (string, []call) {
		t.Helper()
		code, out, errb := h.run(append([]string{"view", "service", "--json"}, args...)...)
		var got struct{ Calls []call }
		if err := json.Unmarshal([]byte(out), &got); err != nil || code != 0 || errb != "" {
			t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errb)
		}
		return out, got.Calls
	}
	filled := func(t *testing.T, c call, out string) {
		t.Helper()
		if c.Endpoint != "Ask" || c.Status != 200 || c.DurationNS <= 0 || c.BytesUp == nil || *c.BytesUp != 2 || c.BytesDown == nil || *c.BytesDown != 3 {
			t.Errorf("the call is %s", out)
		}
	}
	t.Run("in a realm", func(t *testing.T) {
		out, calls := view(t, tetherCallHost(t, tetherCaller, false), "--realm", "team", "bsky.read")
		if len(calls) != 1 || calls[0].Caller != "worker" || calls[0].Task != "w1" || calls[0].TraceID != jsonTraceA {
			t.Fatalf("view service gives %s, want one call", out)
		}
		filled(t, calls[0], out)
		if strings.Contains(out, "srv") || strings.Contains(out, "s1") {
			t.Errorf("view service names the server's path: %s", out)
		}
	})
	t.Run("on the host, beside a relayed call", func(t *testing.T) {
		out, calls := view(t, tetherCallHost(t, "", true), "bsky.read")
		if len(calls) != 2 {
			t.Fatalf("view service gives %s, want the two calls", out)
		}
		for _, c := range calls {
			filled(t, c, out)
		}
	})
}

// The trace of the call holds the connection's span and the server's span,
// which stands below it at the caller's path, and names no path of the server.
func TestViewTraceShowsACallByTheTether(t *testing.T) {
	h := tetherCallHost(t, tetherCaller, false)
	code, out, errb := h.run("view", "trace", "--json", "--span", tetherConn, jsonTraceA)
	if code != 0 || errb != "" || !strings.Contains(out, otlp.ConnectionSpanName) || !strings.Contains(out, `"name":"main.model/Ask"`) {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errb)
	}
	var server string
	var all struct {
		Spans []struct {
			Name   string
			SpanID string `json:"span_id"`
		}
	}
	json.Unmarshal([]byte(out), &all)
	for _, s := range all.Spans {
		if s.Name == "main.model/Ask" {
			server = s.SpanID
		}
	}
	code, span, errb := h.run("view", "span", "--json", jsonTraceA, server)
	if code != 0 || errb != "" || !strings.Contains(span, `"speaker":"server"`) || !strings.Contains(span, `"path":"/r/w1"`) || strings.Contains(span, "attributes_gone") {
		t.Errorf("view span: exit %d, stdout %q, stderr %q", code, span, errb)
	}
	for _, text := range []string{out, span} {
		if strings.Contains(text, "srv") {
			t.Errorf("a view names the server's path: %s", text)
		}
	}
}
