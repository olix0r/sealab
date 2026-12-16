package linker

import (
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
)

// serveRealmLog serves h with NewServer, which writes the log of Go's own
// errors to log, on a new unix socket.
func serveRealmLog(t *testing.T, h http.Handler, log *slog.Logger) string {
	t.Helper()
	socket := filepath.Join(shortDir(t), "sealab.sock")
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(h, log)
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	return socket
}

// waitSettings waits for the server's SETTINGS frame and returns its values.
func (c *h2conn) waitSettings(t *testing.T) map[http2.SettingID]uint32 {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		c.mu.Lock()
		got := map[http2.SettingID]uint32{}
		for k, v := range c.settings {
			got[k] = v
		}
		c.mu.Unlock()
		if len(got) > 0 {
			return got
		}
	}
	t.Fatal("the server sent no SETTINGS frame")
	return nil
}

func TestTheServerSettingsBoundTheConcurrentStreamsAndOfferNoConnectProtocol(t *testing.T) {
	socket, _, _ := rawRealm(t)
	got := dialH2(t, socket, true).waitSettings(t)
	if got[http2.SettingMaxConcurrentStreams] != 100 {
		t.Errorf("MAX_CONCURRENT_STREAMS %d, want 100; settings %v", got[http2.SettingMaxConcurrentStreams], got)
	}
	if v, ok := got[http2.SettingEnableConnectProtocol]; ok {
		t.Errorf("ENABLE_CONNECT_PROTOCOL %d: the server offers extended CONNECT", v)
	}
}

func TestACallOverHTTP2ReachesTheService(t *testing.T) {
	socket, up, log := rawRealm(t)
	req, err := http.NewRequest("POST", "http://sealab/"+readService+"/List", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Sealab-Realm", "/forged")
	resp, err := clientH2(socket).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.ProtoMajor != 2 || resp.StatusCode != http.StatusCreated || string(body) != `{"runs":[]}` {
		t.Fatalf("answer %s %d %q, want HTTP/2 and the service's 201", resp.Proto, resp.StatusCode, body)
	}
	seen := up.requests()
	if len(seen) != 1 || seen[0].Path != "/"+readService+"/List" || seen[0].Body != "{}" {
		t.Fatalf("the service received %+v", seen)
	}
	if got := seen[0].Header.Values("Sealab-Realm"); len(got) != 1 || got[0] != demoPath.String() {
		t.Fatalf("the service saw Sealab-Realm %q, want only %q", got, demoPath.String())
	}
	if lines := waitForLines(t, log, 1); len(lines) != 1 || lines[0].Service != readService || lines[0].Status != http.StatusCreated {
		t.Fatalf("log lines %+v", lines)
	}
}

// An answer before the body's end ends one stream, and the connection takes a
// new call: a Connection: close would become a GOAWAY.
func TestAnEarlyAnswerOnHTTP2LeavesTheConnectionOpen(t *testing.T) {
	socket, _ := realmOver(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "early")
	}))
	c := dialH2(t, socket, true)
	first, err := c.open(h2req("POST", "/"+readService+"/List"), false)
	if err != nil {
		t.Fatal(err)
	}
	if s := c.wait(first, 2*time.Second); s.status != 200 || s.body.String() != "early" {
		t.Fatalf("the early answer: %d %q", s.status, s.body.String())
	}
	second, err := c.open(h2req("GET", "/"+readService+"/List"), true)
	if err != nil {
		t.Fatal(err)
	}
	if s := c.wait(second, 2*time.Second); s.status != 200 || s.body.String() != "early" {
		t.Fatalf("the next call: %d %q, state %s", s.status, s.body.String(), c.state())
	}
	if st := c.state(); st != "open" {
		t.Fatalf("the connection is %s, want open with no GOAWAY", st)
	}
}

func TestAConnectionErrorOnHTTP2GoesToTheLog(t *testing.T) {
	var buf syncBuffer
	socket := serveRealmLog(t, http.NotFoundHandler(), slog.New(slog.NewJSONHandler(&buf, nil)))
	c := dialH2(t, socket, true)
	c.waitSettings(t)
	// A PING on stream 1 is a connection error.
	ping := []byte{0, 0, 8, 6, 0, 0, 0, 0, 1, 1, 2, 3, 4, 5, 6, 7, 8}
	if err := c.write(func() error { _, err := c.conn.Write(ping); return err }); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		if strings.Contains(buf.String(), "server connection error") {
			if !strings.Contains(buf.String(), `"level":"WARN"`) {
				t.Fatalf("the line is not a warning: %s", buf.String())
			}
			return
		}
	}
	t.Fatalf("the log of NewServer holds %q, want the connection error", buf.String())
}

// Go's server refuses these requests itself, before the rules. None reaches
// a service, and the Linker writes no line for any of them.
func TestGoRefusesSomeRequestsOnHTTP2ItselfAndNoneReachesAService(t *testing.T) {
	path := "/" + readService + "/List"
	for _, tc := range []struct {
		name   string
		fields []hpack.HeaderField
		status int
		reset  bool
	}{
		{"Connection", h2req("POST", path, "connection", "close"), 400, false},
		{"Keep-Alive", h2req("POST", path, "keep-alive", "1"), 400, false},
		{"Proxy-Connection", h2req("POST", path, "proxy-connection", "close"), 400, false},
		{"Transfer-Encoding", h2req("POST", path, "transfer-encoding", "chunked"), 400, false},
		{"Upgrade", h2req("POST", path, "upgrade", "h2c"), 400, false},
		{"TE gzip", h2req("POST", path, "te", "gzip"), 400, false},
		{"CONNECT with a path", h2req("CONNECT", path), 0, true},
		{"extended CONNECT", append(h2req("CONNECT", path), hpack.HeaderField{Name: ":protocol", Value: "websocket"}), 0, true},
		{"target that is no path", h2req("POST", "example.com"), 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			socket, up, log := rawRealm(t)
			c := dialH2(t, socket, true)
			id, err := c.open(tc.fields, true)
			if err != nil {
				t.Fatal(err)
			}
			s := c.wait(id, 2*time.Second)
			if tc.reset {
				if !s.reset {
					t.Fatalf("answer %d, reset %v, want a reset", s.status, s.reset)
				}
			} else if s.status != tc.status || !strings.HasPrefix(s.header.Get("Content-Type"), "text/plain") {
				t.Fatalf("answer %d %q, want Go's %d in text/plain", s.status, s.header.Get("Content-Type"), tc.status)
			}
			time.Sleep(50 * time.Millisecond)
			wantNoUpstream(t, up)
			if got := log.String(); got != "" {
				t.Fatalf("the Linker wrote %s", got)
			}
		})
	}
}

func TestTETrailersPassesOnHTTP2(t *testing.T) {
	socket, up, _ := rawRealm(t)
	c := dialH2(t, socket, true)
	id, err := c.open(h2req("POST", "/"+readService+"/List", "te", "trailers"), true)
	if err != nil {
		t.Fatal(err)
	}
	if s := c.wait(id, 2*time.Second); s.status != http.StatusCreated {
		t.Fatalf("status %d, want the service's 201", s.status)
	}
	if len(up.requests()) != 1 {
		t.Fatalf("the service received %+v", up.requests())
	}
}

// A name that the realm does not hold gets not_found on HTTP/2, and no path
// reaches the service that the realm lacks.
func TestTheRealmsRulesHoldOnHTTP2(t *testing.T) {
	for _, tc := range []struct{ method, path string }{
		{"POST", "/" + writeService + "/Stop"},
		{"POST", "/" + readService + "/../" + writeService + "/Stop"},
		{"POST", "/%73ealab.runner.Write/Stop"},
		{"POST", "//" + writeService + "/Stop"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			socket, up, _ := rawRealm(t)
			c := dialH2(t, socket, true)
			id, err := c.open(h2req(tc.method, tc.path), true)
			if err != nil {
				t.Fatal(err)
			}
			s := c.wait(id, 2*time.Second)
			if s.status != http.StatusNotFound || !strings.Contains(s.body.String(), "not_found") {
				t.Fatalf("answer %d %q, want not_found", s.status, s.body.String())
			}
			wantNoUpstream(t, up)
		})
	}
	t.Run("OPTIONS *", func(t *testing.T) {
		socket, up, _ := rawRealm(t)
		c := dialH2(t, socket, true)
		id, err := c.open(h2req("OPTIONS", "*"), true)
		if err != nil {
			t.Fatal(err)
		}
		if s := c.wait(id, 2*time.Second); !strings.Contains(s.body.String(), "invalid_argument") {
			t.Fatalf("answer %d %q, want invalid_argument", s.status, s.body.String())
		}
		wantNoUpstream(t, up)
	})
}
