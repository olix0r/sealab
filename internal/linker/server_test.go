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
	"slices"
	"strconv"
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

func wantOnlyHeld(t *testing.T, up *standIn) {
	t.Helper()
	for _, g := range up.requests() {
		if strings.Contains(g.Path, writeService) {
			t.Fatalf("the upstream parsed a request for %s: %+v", writeService, g)
		}
	}
}

func TestOptionsStarReachesTheRules(t *testing.T) {
	socket, up, log := rawRealm(t)
	got := exchange(t, socket, "OPTIONS * HTTP/1.1\r\nHost: sealab\r\n\r\n", 1, "OPTIONS")
	if len(got) != 1 {
		t.Fatalf("%d responses, want 1", len(got))
	}
	wantRawCode(t, got[0], http.StatusBadRequest, "invalid_argument")
	lines := waitForLines(t, log, 1)
	if len(lines) != 1 || lines[0].Status != http.StatusBadRequest || lines[0].Realm != "demo" {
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

func TestEachPipelinedRequestIsChecked(t *testing.T) {
	socket, up, log := rawRealm(t)
	raw := "POST /" + readService + "/List HTTP/1.1\r\nHost: sealab\r\nContent-Length: 2\r\n\r\n{}" +
		"POST /" + writeService + "/Start HTTP/1.1\r\nHost: sealab\r\nContent-Length: 2\r\n\r\n{}"
	got := exchange(t, socket, raw, 2, "POST", "POST")
	if len(got) != 2 {
		t.Fatalf("%d responses, want 2", len(got))
	}
	if got[0].status != http.StatusCreated {
		t.Fatalf("the first answer is %d %q, want the service's 201", got[0].status, got[0].body)
	}
	wantRawCode(t, got[1], http.StatusNotFound, "not_found")
	seen := up.requests()
	if len(seen) != 1 || seen[0].Path != "/"+readService+"/List" || seen[0].Body != "{}" {
		t.Fatalf("the upstream received %+v, want one request for %s/List", seen, readService)
	}
	if lines := waitForLines(t, log, 2); len(lines) != 2 || lines[1].Service != writeService || lines[1].Status != http.StatusNotFound {
		t.Fatalf("log lines %+v", lines)
	}
}

func TestAnAmbiguousBodyCannotSmuggleARequest(t *testing.T) {
	smuggled := "POST /" + writeService + "/Start HTTP/1.1\r\nHost: sealab\r\nContent-Length: 2\r\n\r\n{}"
	chunk := strconv.FormatInt(int64(len(smuggled)), 16) + "\r\n" + smuggled + "\r\n0\r\n\r\n"
	held := "POST /" + readService + "/List HTTP/1.1\r\nHost: sealab\r\n"
	for _, c := range []struct{ name, raw string }{
		// The client ends the body by Transfer-Encoding; a parser that
		// trusts Content-Length reads the next request as body, or the
		// reverse.
		{"CL.TE", held + "Content-Length: 5\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n\r\n" + smuggled},
		{"TE.CL", held + "Content-Length: 4\r\nTransfer-Encoding: chunked\r\n\r\n" + chunk},
		{"TE.TE obfuscated", held + "Content-Length: 4\r\nTransfer-Encoding: chunked\r\nTransfer-Encoding: x\r\n\r\n" + chunk},
		{"TE with a second coding", held + "Transfer-Encoding: gzip, chunked\r\n\r\n" + chunk},
		{"two Content-Lengths", held + "Content-Length: 2\r\nContent-Length: " + strconv.Itoa(2+len(smuggled)) + "\r\n\r\n{}" + smuggled},
		{"a body that holds a request", held + "Content-Length: " + strconv.Itoa(len(smuggled)) + "\r\n\r\n" + smuggled},
		{"a bare LF in the chunk size", held + "Transfer-Encoding: chunked\r\n\r\n0\n\r\n" + smuggled},
	} {
		t.Run(c.name, func(t *testing.T) {
			// Each exchange waits out its deadline for answers that do
			// not come.
			t.Parallel()
			socket, up, _ := rawRealm(t)
			got := exchange(t, socket, c.raw, 3, "POST", "POST", "POST")
			for _, a := range got {
				if a.status == http.StatusOK {
					t.Errorf("an answer is 200 %q; the upstream answers 201 and the Linker never answers a call 200", a.body)
				}
			}
			wantOnlyHeld(t, up)
			for _, g := range up.requests() {
				if g.Path != "/"+readService+"/List" {
					t.Fatalf("the upstream received %+v", g)
				}
			}
			t.Logf("answers %v; upstream %+v", statuses(got), up.requests())
		})
	}
}

func statuses(as []rawAnswer) []int {
	var s []int
	for _, a := range as {
		s = append(s, a.status)
	}
	return s
}

func TestABodyThatHoldsARequestArrivesAsABody(t *testing.T) {
	socket, up, _ := rawRealm(t)
	smuggled := "POST /" + writeService + "/Start HTTP/1.1\r\nHost: sealab\r\nContent-Length: 2\r\n\r\n{}"
	raw := "POST /" + readService + "/List HTTP/1.1\r\nHost: sealab\r\nContent-Length: " + strconv.Itoa(len(smuggled)) + "\r\n\r\n" + smuggled
	got := exchange(t, socket, raw, 2, "POST", "POST")
	if len(got) != 1 || got[0].status != http.StatusCreated {
		t.Fatalf("answers %+v, want one 201", got)
	}
	seen := up.requests()
	if len(seen) != 1 || seen[0].Body != smuggled {
		t.Fatalf("the upstream received %+v, want one request whose body is the second request", seen)
	}
}

func TestAChunkedCallArrivesAsOneRequest(t *testing.T) {
	socket, up, _ := rawRealm(t)
	raw := "POST /" + readService + "/List?x=1 HTTP/1.1\r\nHost: sealab\r\nTransfer-Encoding: chunked\r\nContent-Type: application/json\r\n\r\n" +
		"4\r\n{\"a\"\r\n3\r\n:1}\r\n0\r\n\r\n"
	got := exchange(t, socket, raw, 1, "POST")
	if len(got) != 1 || got[0].status != http.StatusCreated {
		t.Fatalf("answers %+v, want one 201", got)
	}
	seen := up.requests()
	if len(seen) != 1 {
		t.Fatalf("the upstream received %d requests, want 1", len(seen))
	}
	g := seen[0]
	if g.Method != "POST" || g.Path != "/"+readService+"/List" || g.Query != "x=1" || g.Body != `{"a":1}` || g.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("the upstream received %+v", g)
	}
}

func TestAnAbsoluteTargetIsTreatedAsItsPath(t *testing.T) {
	socket, up, _ := rawRealm(t)
	got := exchange(t, socket, "GET http://example.invalid/"+writeService+" HTTP/1.1\r\nHost: client.invalid\r\n\r\n", 1)
	if len(got) != 1 {
		t.Fatalf("%d responses, want 1", len(got))
	}
	wantRawCode(t, got[0], http.StatusNotFound, "not_found")
	got = exchange(t, socket, "POST http://example.invalid/"+writeService+"/Start HTTP/1.1\r\nHost: "+writeService+"\r\nContent-Length: 2\r\n\r\n{}", 1, "POST")
	if len(got) != 1 {
		t.Fatalf("%d responses, want 1", len(got))
	}
	wantRawCode(t, got[0], http.StatusNotFound, "not_found")
	wantNoUpstream(t, up)

	got = exchange(t, socket, "GET http://user:secret@example.invalid:8080/"+readService+"/List HTTP/1.1\r\nHost: client.invalid\r\n\r\n", 1)
	if len(got) != 1 || got[0].status != http.StatusCreated {
		t.Fatalf("answers %+v, want the service's 201", got)
	}
	seen := up.requests()
	if len(seen) != 1 {
		t.Fatalf("the upstream received %d requests, want 1", len(seen))
	}
	if g := seen[0]; g.Host != "sealab" || g.Path != "/"+readService+"/List" || g.Header.Get("Authorization") != "" {
		t.Fatalf("the upstream received %+v, want the fixed Host and the path alone", g)
	}
}

func TestTheClientsHostDoesNotReachTheService(t *testing.T) {
	socket, up, _ := rawRealm(t)
	got := exchange(t, socket, "POST /"+readService+"/List HTTP/1.1\r\nHost: "+writeService+"\r\nContent-Length: 2\r\n\r\n{}", 1, "POST")
	if len(got) != 1 || got[0].status != http.StatusCreated {
		t.Fatalf("answers %+v", got)
	}
	if seen := up.requests(); len(seen) != 1 || seen[0].Host != "sealab" {
		t.Fatalf("the upstream received %+v, want the Host sealab", seen)
	}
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

// realmOver makes the demo realm whose read service is h, served on its own
// socket.
func realmOver(t *testing.T, h http.Handler) (socket string, log *syncBuffer) {
	t.Helper()
	log = &syncBuffer{}
	table := Services{readService: Upstream(serveUnix(t, h))}
	realm, err := NewRealm("demo", demoPath, table, []string{readService}, slog.New(slog.NewJSONHandler(log, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return serveRealm(t, realm), log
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
	if l := lines[0]; l.Service != readService || l.Endpoint != "List" || l.Status != http.StatusOK || !l.Aborted {
		t.Fatalf("log line %+v, want %s/List, status 200, aborted", l, readService)
	}
}

func TestAnUpgradeFromTheServiceIsUnavailable(t *testing.T) {
	socket, log := realmOver(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Connection", "Upgrade")
		w.Header().Set("Upgrade", "tunnel")
		w.WriteHeader(http.StatusSwitchingProtocols)
	}))
	got := exchange(t, socket, "POST /"+readService+"/List HTTP/1.1\r\nHost: sealab\r\nContent-Length: 2\r\n\r\n{}", 1, "POST")
	if len(got) != 1 {
		t.Fatalf("%d responses, want 1", len(got))
	}
	wantRawCode(t, got[0], http.StatusServiceUnavailable, "unavailable")
	if lines := waitForLines(t, log, 1); len(lines) != 1 || lines[0].Status != http.StatusServiceUnavailable {
		t.Fatalf("log lines %+v", lines)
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

// A client's own Sealab-Realm header never reaches a service: the realm
// removes every copy, in any letter case, and sets exactly one, to its own
// path. This holds for a call, for GET /<service> and for the descriptions
// that GET / reads.
func TestTheServiceSeesOnlyTheRealmsOwnPath(t *testing.T) {
	socket, up, _ := rawRealm(t)
	for name, headers := range map[string]string{
		"none":          "",
		"the root":      "Sealab-Realm: /\r\n",
		"two":           "Sealab-Realm: /\r\nSealab-Realm: /other\r\n",
		"another case":  "sealab-realm: /\r\nSEALAB-REALM: /x\r\n",
		"a list":        "Sealab-Realm: /, /demo1234\r\n",
		"an empty one":  "Sealab-Realm:\r\n",
		"an underscore": "Sealab_Realm: /\r\n",
	} {
		for _, req := range []string{
			"POST /" + readService + "/List HTTP/1.1\r\nHost: sealab\r\n" + headers + "Content-Length: 2\r\n\r\n{}",
			"GET /" + readService + " HTTP/1.1\r\nHost: sealab\r\n" + headers + "\r\n",
			"GET / HTTP/1.1\r\nHost: sealab\r\n" + headers + "\r\n",
		} {
			before := len(up.requests())
			method, _, _ := strings.Cut(req, " ")
			if got := exchange(t, socket, req, 1, method); len(got) != 1 {
				t.Fatalf("%s: %d answers", name, len(got))
			}
			seen := up.requests()[before:]
			if len(seen) != 1 {
				t.Fatalf("%s, %q: the service received %d requests", name, req[:20], len(seen))
			}
			if got := seen[0].Header.Values("Sealab-Realm"); !slices.Equal(got, []string{demoPath.String()}) {
				t.Errorf("%s, %q: the service saw Sealab-Realm %q, want only %q", name, req[:20], got, demoPath.String())
			}
			for key := range seen[0].Header {
				if strings.EqualFold(key, "Sealab-Realm") && key != "Sealab-Realm" {
					t.Errorf("%s: the service saw the header %q", name, key)
				}
			}
			if name == "an underscore" && seen[0].Header.Get("Sealab_Realm") != "/" {
				// Go reads Sealab_Realm as another header, and so does
				// every service of this repository.
				t.Logf("Sealab_Realm reached the service as %q", seen[0].Header.Get("Sealab_Realm"))
			}
		}
	}
}
