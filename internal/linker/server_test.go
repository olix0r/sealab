package linker

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// rawRealm serves the demo realm on a real unix socket with NewServer. Its
// stand-in upstream serves both Runner services on one socket, and the realm
// holds only the read service.
func rawRealm(t *testing.T) (socket string, up *standIn, log *syncBuffer) {
	t.Helper()
	log = &syncBuffer{}
	realm, up := readOnlyRealm(t, slog.New(slog.NewJSONHandler(log, nil)))
	return serveRealm(t, realm), up, log
}

// serveRealm serves h with NewServer on a new unix socket and returns its path.
func serveRealm(t *testing.T, h http.Handler) string {
	t.Helper()
	socket := filepath.Join(shortDir(t), "sealab.sock")
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(h, nil)
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	return socket
}

// rawAnswer is one response as the client read it.
type rawAnswer struct {
	status int
	header http.Header
	body   string
}

// exchange writes raw to a new connection to socket and reads responses until
// the server closes the connection, until it has read want of them, or until
// two seconds pass. methods gives the method of each request in turn, which
// tells the reader whether a response has a body.
func exchange(t *testing.T, socket, raw string, want int, methods ...string) []rawAnswer {
	t.Helper()
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.WriteString(conn, raw); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	var got []rawAnswer
	for len(got) < want {
		method := "GET"
		if len(got) < len(methods) {
			method = methods[len(got)]
		}
		resp, err := http.ReadResponse(br, &http.Request{Method: method})
		if err != nil {
			var ne net.Error
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &ne) {
				break
			}
			t.Fatalf("a response does not parse: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode >= 100 && resp.StatusCode < 200 && resp.StatusCode != http.StatusSwitchingProtocols {
			// An informational response precedes the final one.
			continue
		}
		got = append(got, rawAnswer{resp.StatusCode, resp.Header, string(body)})
	}
	return got
}

func wantRawCode(t *testing.T, a rawAnswer, status int, code string) {
	t.Helper()
	var e struct{ Code, Message string }
	if err := json.Unmarshal([]byte(a.body), &e); err != nil || a.status != status || e.Code != code {
		t.Fatalf("answer %d %q, want %d %s", a.status, a.body, status, code)
	}
	if ct := a.header.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content type %q", ct)
	}
}

// logLine is the part of a log line that these tests read.
type logLine struct {
	Msg, Realm, Service, Endpoint string
	Status                        int
	Aborted                       bool
}

func callLines(t *testing.T, log *syncBuffer) []logLine {
	t.Helper()
	var lines []logLine
	for raw := range strings.SplitSeq(strings.TrimSpace(log.String()), "\n") {
		if raw == "" {
			continue
		}
		var l logLine
		if err := json.Unmarshal([]byte(raw), &l); err != nil {
			t.Fatal(err)
		}
		if l.Msg == "call" {
			lines = append(lines, l)
		}
	}
	return lines
}

// waitForLines waits until log holds n call lines. A log line can follow the
// response, so a test that reads a response must wait for its line.
func waitForLines(t *testing.T, log *syncBuffer, n int) []logLine {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		lines := callLines(t, log)
		if len(lines) >= n || time.Now().After(deadline) {
			return lines
		}
		time.Sleep(time.Millisecond)
	}
}

func wantNoUpstream(t *testing.T, up *standIn) {
	t.Helper()
	if got := up.requests(); len(got) != 0 {
		t.Fatalf("the upstream received %+v", got)
	}
}

func TestOptionsStarReachesTheRules(t *testing.T) {
	socket, up, log := rawRealm(t)
	got := exchange(t, socket, "OPTIONS * HTTP/1.1\r\nHost: sealab\r\n\r\n", 1, "OPTIONS")
	if len(got) != 1 {
		t.Fatalf("%d responses, want 1", len(got))
	}
	wantRawCode(t, got[0], http.StatusBadRequest, "invalid_argument")
	waitFor(t, func() bool { return len(logLines(t, log, "connection")) > 0 })
	lines := logLines(t, log, "connection")
	if len(lines) != 1 || lines[0]["status"] != float64(http.StatusBadRequest) || lines[0]["realm"] != "demo" {
		t.Fatalf("log lines %+v, want one line with status 400", lines)
	}
	wantNoUpstream(t, up)
}

func TestConnectIsRefused(t *testing.T) {
	socket, up, _ := rawRealm(t)
	for _, raw := range []string{
		"CONNECT " + writeService + ":80 HTTP/1.1\r\nHost: " + writeService + ":80\r\n\r\n",
		"CONNECT /" + readService + "/List HTTP/1.1\r\nHost: sealab\r\n\r\n",
		"CONNECT /" + writeService + "/Start HTTP/1.1\r\nHost: sealab\r\n\r\n",
	} {
		got := exchange(t, socket, raw, 1, "CONNECT")
		if len(got) != 1 {
			t.Fatalf("%q: %d responses, want 1", raw, len(got))
		}
		wantRawCode(t, got[0], http.StatusBadRequest, "invalid_argument")
	}
	wantNoUpstream(t, up)
}

func TestTheHTTP2PrefaceGetsSettingsAndReachesNoUpstream(t *testing.T) {
	socket, up, _ := rawRealm(t)
	// The server answers the preface in frames, and no service sees it.
	dialH2(t, socket, true).waitSettings(t)
	// The h2c upgrade is an upgrade, which rule 1 refuses.
	got := exchange(t, socket, "GET /"+readService+" HTTP/1.1\r\nHost: sealab\r\nConnection: Upgrade, HTTP2-Settings\r\nUpgrade: h2c\r\nHTTP2-Settings: AAMAAABkAARAAAAAAAIAAAAA\r\n\r\n", 1)
	if len(got) != 1 {
		t.Fatalf("%d responses, want 1", len(got))
	}
	wantRawCode(t, got[0], http.StatusBadRequest, "invalid_argument")
	wantNoUpstream(t, up)
}

func statuses(as []rawAnswer) []int {
	var s []int
	for _, a := range as {
		s = append(s, a.status)
	}
	return s
}

func TestAnOversizedHeaderIsRefused(t *testing.T) {
	socket, up, _ := rawRealm(t)
	raw := "GET /" + readService + " HTTP/1.1\r\nHost: sealab\r\nX-Big: " + strings.Repeat("a", 128<<10) + "\r\n\r\n"
	got := exchange(t, socket, raw, 1)
	if len(got) != 1 || got[0].status != http.StatusRequestHeaderFieldsTooLarge {
		t.Fatalf("answers %v, want 431", statuses(got))
	}
	wantNoUpstream(t, up)
}

// realmOver serves relayed over h, behind Upstream, on a socket.
func realmOver(t *testing.T, h http.Handler) (socket string, log *syncBuffer) {
	t.Helper()
	log = &syncBuffer{}
	return serveRealm(t, relayed(t, Upstream(serveUnix(t, h)), slog.New(slog.NewJSONHandler(log, nil)))), log
}

func TestTheLogRecordsTheFinalStatusAfterAnInformationalResponse(t *testing.T) {
	socket, log := realmOver(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Link", "</x>; rel=preload")
		w.WriteHeader(http.StatusEarlyHints)
		w.Header().Del("Link")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		io.WriteString(w, `{"code":"already_exists","message":"x"}`)
	}))
	got := exchange(t, socket, "POST /"+readService+"/List HTTP/1.1\r\nHost: sealab\r\nContent-Length: 2\r\n\r\n{}", 1, "POST")
	if len(got) != 1 || got[0].status != http.StatusConflict {
		t.Fatalf("answers %v, want 409", statuses(got))
	}
	lines := waitForLines(t, log, 1)
	if len(lines) != 1 || lines[0].Status != http.StatusConflict {
		t.Fatalf("log lines %+v, want one with status 409", lines)
	}
}

func TestTheLogRecordsARelayThatAborts(t *testing.T) {
	socket, log := realmOver(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// The service promises a body that it does not send.
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			panic(err)
		}
		buf.WriteString("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n{\"runs\":")
		buf.Flush()
		conn.Close()
	}))
	exchange(t, socket, "POST /"+readService+"/List HTTP/1.1\r\nHost: sealab\r\nContent-Length: 2\r\n\r\n{}", 1, "POST")
	lines := waitForLines(t, log, 1)
	if len(lines) != 1 {
		t.Fatalf("log lines %+v, want one", lines)
	}
	if l := lines[0]; l.Service != sysTaskName || l.Endpoint != "List" || l.Status != http.StatusOK || !l.Aborted {
		t.Fatalf("log line %+v, want %s/List, status 200, aborted", l, sysTaskName)
	}
}

func TestNewServerSpeaksHTTP1AndHTTP2AndDoesNotBoundAResponse(t *testing.T) {
	srv := NewServer(http.NotFoundHandler(), nil)
	if p := srv.Protocols; p == nil || !p.HTTP1() || p.HTTP2() || !p.UnencryptedHTTP2() {
		t.Fatalf("protocols %v, want HTTP/1 and HTTP/2 without TLS", p)
	}
	if srv.HTTP2 == nil || srv.HTTP2.MaxConcurrentStreams != 100 {
		t.Fatalf("HTTP2 %+v, want 100 concurrent streams", srv.HTTP2)
	}
	if !srv.DisableGeneralOptionsHandler {
		t.Fatal("the server answers OPTIONS * itself")
	}
	if srv.MaxHeaderBytes <= 0 || srv.ReadHeaderTimeout <= 0 || srv.IdleTimeout <= 0 {
		t.Fatalf("the header and idle bounds are %d %v %v", srv.MaxHeaderBytes, srv.ReadHeaderTimeout, srv.IdleTimeout)
	}
	if srv.WriteTimeout != 0 {
		t.Fatalf("WriteTimeout is %v; it would cut off a long response", srv.WriteTimeout)
	}
}
