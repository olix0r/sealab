package service

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// formatService has an endpoint in the convention and one in another format,
// whose handler echoes the caller's scope, the headers it sees and the body.
func formatService(h http.Handler) Service {
	if h == nil {
		h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			scope, err := Scope(r.Context())
			if err != nil {
				WriteError(w, err)
				return
			}
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Set("X-Scope", scope.String())
			w.Header().Set("X-Header", strings.Join(slices.Sorted(maps.Keys(r.Header)), ","))
			// A stream goes one way at a time, so the whole body is read
			// before the answer. A stand-in may hold it; a service may not.
			body, err := io.ReadAll(r.Body)
			if err != nil {
				WriteError(w, err)
				return
			}
			w.Write(body)
		})
	}
	s := echoService()
	s.Endpoints = append(s.Endpoints, Endpoint{
		Name:        "Raw",
		Description: "Echoes the body. It carries plain bytes, in no format of sealab's.",
		Call:        Stream(h),
	})
	return s
}

func TestTheDescriptionListsAnEndpointWithoutSchemas(t *testing.T) {
	w := do(Handler(formatService(nil)), "GET", "/test.Echo", "")
	var d struct {
		Endpoints []map[string]json.RawMessage `json:"endpoints"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil || len(d.Endpoints) != 2 {
		t.Fatalf("description %s: %v", w.Body.String(), err)
	}
	raw := d.Endpoints[1]
	if got := slices.Sorted(maps.Keys(raw)); !slices.Equal(got, []string{"description", "name"}) {
		t.Fatalf("the endpoint without schemas has the members %v", got)
	}
	if string(raw["name"]) != `"Raw"` {
		t.Fatalf("the endpoint is %s", raw["name"])
	}
}

// The handler of an endpoint in another format learns its caller from Scope
// alone: the header that carried the scope does not reach it. It reads the
// body itself, of any size, and writes the answer itself.
func TestAStreamHandlerGetsTheScopeAndTheWholeBody(t *testing.T) {
	h := Handler(formatService(nil))
	body := strings.Repeat("x", 3<<20)
	r := httptest.NewRequest("POST", "http://sealab/test.Echo/Raw?q=1", strings.NewReader(body))
	r.Header.Set(ScopeHeader, "/ab/cd")
	r.Header.Set("X-Client", "kept")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK || w.Body.String() != body {
		t.Fatalf("answer %d of %d bytes, want 200 and the body of %d bytes", w.Code, w.Body.Len(), len(body))
	}
	if got := w.Header().Get("X-Scope"); got != "/ab/cd" {
		t.Errorf("Scope gave %q", got)
	}
	if got := w.Header().Get("X-Header"); got != "X-Client" {
		t.Errorf("the handler saw the headers %q, want X-Client alone", got)
	}
}

// Every rule of "What a service does" holds for an endpoint in another format,
// by the framework: the scope header, the method and the path.
func TestTheFrameworkKeepsTheRulesForAStreamEndpoint(t *testing.T) {
	ran := false
	h := Handler(formatService(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { ran = true })))
	for name, c := range map[string]struct {
		method, path, scope string
		status              int
		code                string
	}{
		"no scope":       {"POST", "/test.Echo/Raw", "", 400, InvalidArgument},
		"a bad scope":    {"POST", "/test.Echo/Raw", "/A", 400, InvalidArgument},
		"GET":            {"GET", "/test.Echo/Raw", "/", 400, InvalidArgument},
		"another case":   {"POST", "/test.Echo/raw", "/", 404, NotFound},
		"a slash after":  {"POST", "/test.Echo/Raw/", "/", 404, NotFound},
		"a dot segment":  {"POST", "/test.Echo/x/../Raw", "/", 404, NotFound},
		"a percent form": {"POST", "/test.Echo/R%61w", "/", 404, NotFound},
	} {
		r := httptest.NewRequest(c.method, "http://sealab/", strings.NewReader("x"))
		r.URL.RawPath, r.URL.Path = c.path, c.path
		if c.path == "/test.Echo/R%61w" {
			r.URL.Path = "/test.Echo/Raw"
		}
		if c.scope != "" {
			r.Header.Set(ScopeHeader, c.scope)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		wantError(t, w, c.status, c.code)
		if ran {
			t.Fatalf("%s: the handler ran", name)
		}
	}
}

// A handler of an endpoint in another format cannot redirect, cannot answer
// 101 and cannot take the connection: the client gets internal.
func TestAStreamHandlerCannotRedirectOrUpgrade(t *testing.T) {
	for name, f := range map[string]http.HandlerFunc{
		"302": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/test.Other/Call", http.StatusFound)
		},
		"307": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", "/test.Other/Call")
			w.WriteHeader(http.StatusTemporaryRedirect)
			io.WriteString(w, "moved")
		},
		"300 without a Location": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusMultipleChoices)
		},
		"101": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Connection", "Upgrade")
			w.Header().Set("Upgrade", "tunnel")
			w.WriteHeader(http.StatusSwitchingProtocols)
		},
		"hijack": func(w http.ResponseWriter, _ *http.Request) {
			if _, _, err := http.NewResponseController(w).Hijack(); err == nil {
				panic("the handler took the connection")
			}
			WriteError(w, Errorf(Internal, "no hijack"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			socket := listen(t, Handler(formatService(f)))
			resp := post(t, socket, "/test.Echo/Raw", nil)
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusInternalServerError || resp.Header.Get("Location") != "" {
				t.Fatalf("answer %d %v %q, want 500 internal", resp.StatusCode, resp.Header, body)
			}
			var e Error
			if json.Unmarshal(body, &e) != nil || e.Code != Internal {
				t.Fatalf("answer %q", body)
			}
		})
	}
}

// An answer is a stream: a client reads each part as the handler flushes it.
func TestAStreamHandlerFlushesEachPart(t *testing.T) {
	next := make(chan struct{})
	socket := listen(t, Handler(formatService(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: 1\n\n")
		if err := http.NewResponseController(w).Flush(); err != nil {
			panic(err)
		}
		<-next
		io.WriteString(w, "data: 2\n\n")
	}))))
	resp := post(t, socket, "/test.Echo/Raw", strings.NewReader("{}"))
	defer resp.Body.Close()
	br := bufio.NewReader(resp.Body)
	if line, err := br.ReadString('\n'); err != nil || line != "data: 1\n" {
		t.Fatalf("the first part is %q %v", line, err)
	}
	close(next)
	rest, _ := io.ReadAll(br)
	if string(rest) != "\ndata: 2\n\n" {
		t.Fatalf("the rest is %q", rest)
	}
}

func TestAStreamEndpointHasNoExamples(t *testing.T) {
	s := formatService(nil)
	s.Endpoints[1].Examples = []Example{{Input: `{}`, Output: `{}`}}
	defer func() {
		if recover() == nil {
			t.Fatal("Handler took an endpoint without schemas that has examples")
		}
	}()
	Handler(s)
}

// listen serves h on a new unix socket and returns its path.
func listen(t *testing.T, h http.Handler) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "sv")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return socket
}

// post sends a call in the root's scope to the service on socket.
func post(t *testing.T, socket, path string, body io.Reader) *http.Response {
	t.Helper()
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}}
	req, err := http.NewRequest("POST", "http://sealab"+path, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(ScopeHeader, "/")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// A stream goes one way at a time: once the handler has written the status
// of its answer, a read of the body fails at once.
func TestAStreamHandlerReadsNoBodyAfterItAnswers(t *testing.T) {
	var after error
	h := Handler(formatService(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "answer")
		_, after = r.Body.Read(make([]byte, 1))
	})))
	r := httptest.NewRequest("POST", "http://sealab/test.Echo/Raw", strings.NewReader("body"))
	r.Header.Set(ScopeHeader, "/")
	h.ServeHTTP(httptest.NewRecorder(), r)
	if after == nil {
		t.Fatal("the handler read the body after its answer began")
	}
}

// failingFlush is a ResponseWriter whose flush fails, as it does when the
// client has gone away.
type failingFlush struct{ *httptest.ResponseRecorder }

func (failingFlush) FlushError() error { return errors.New("the client went away") }

// A handler learns that a flush failed.
func TestAStreamHandlerLearnsOfAFailedFlush(t *testing.T) {
	flushed := errors.New("no flush")
	h := Handler(formatService(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "part")
		flushed = http.NewResponseController(w).Flush()
	})))
	r := httptest.NewRequest("POST", "http://sealab/test.Echo/Raw", strings.NewReader("{}"))
	r.Header.Set(ScopeHeader, "/")
	h.ServeHTTP(failingFlush{httptest.NewRecorder()}, r)
	if flushed == nil {
		t.Fatal("a failed flush reported no error to the handler")
	}
}

// A handler of an endpoint in another format can end a write that blocks, by a
// deadline in the past, as http.ResponseController sets it.
func TestAStreamHandlerCanEndABlockedWriteByADeadline(t *testing.T) {
	ended := make(chan error, 1)
	started := make(chan struct{})
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		go func() {
			<-started
			time.Sleep(50 * time.Millisecond)
			if err := rc.SetWriteDeadline(time.Now()); err != nil {
				ended <- err
			}
		}()
		chunk := make([]byte, 64<<10)
		close(started)
		for {
			if _, err := w.Write(chunk); err != nil {
				ended <- nil
				return
			}
			if err := rc.Flush(); err != nil {
				ended <- nil
				return
			}
		}
	})
	srv := httptest.NewServer(Handler(formatService(h)))
	defer srv.Close()
	req, _ := http.NewRequest("POST", srv.URL+"/test.Echo/Raw", strings.NewReader("{}"))
	req.Header.Set(ScopeHeader, "/")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	select {
	case err := <-ended:
		if err != nil {
			t.Fatalf("the deadline: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a write to a client that reads nothing blocks past the deadline")
	}
}

// A Switching call reads its body after its answer began, on HTTP/1.1 too.
func TestASwitchingHandlerReadsTheBodyAfterItAnswers(t *testing.T) {
	read := make(chan string, 1)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "answer")
		if err := http.NewResponseController(w).Flush(); err != nil {
			read <- err.Error()
			return
		}
		b, err := io.ReadAll(r.Body)
		if err != nil {
			read <- err.Error()
			return
		}
		read <- string(b)
	})
	s := formatService(nil)
	s.Endpoints = append(s.Endpoints, Endpoint{Name: "Both", Description: "Both ways.", Call: Switching(h)})
	srv := httptest.NewServer(Handler(s))
	defer srv.Close()
	pr, pw := io.Pipe()
	defer pw.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	context.AfterFunc(ctx, func() { pw.Close() })
	req, _ := http.NewRequestWithContext(ctx, "POST", srv.URL+"/test.Echo/Both", pr)
	req.Header.Set(ScopeHeader, "/")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	buf := make([]byte, 6)
	if _, err := io.ReadFull(resp.Body, buf); err != nil || string(buf) != "answer" {
		t.Fatalf("answer %q, %v", buf, err)
	}
	go func() {
		io.WriteString(pw, "late body")
		pw.Close()
	}()
	select {
	case got := <-read:
		if got != "late body" {
			t.Fatalf("the handler read %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the handler read nothing")
	}
}

// A Switching handler ends a read of the body that waits by a read deadline in
// the past, and a Stream handler's writer offers none.
func TestASwitchingHandlerCanEndAWaitingReadByADeadline(t *testing.T) {
	var streamErr error
	ended := make(chan error, 1)
	s := formatService(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		streamErr = http.NewResponseController(w).SetReadDeadline(time.Now())
	}))
	s.Endpoints = append(s.Endpoints, Endpoint{Name: "Both", Description: "Both ways.", Call: Switching(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		go func() {
			time.Sleep(50 * time.Millisecond)
			if err := rc.SetReadDeadline(time.Now()); err != nil {
				ended <- err
			}
		}()
		_, err := r.Body.Read(make([]byte, 1))
		ended <- err
	}))})
	srv := httptest.NewServer(Handler(s))
	defer srv.Close()
	pr, pw := io.Pipe()
	defer pw.Close()
	req, _ := http.NewRequest("POST", srv.URL+"/test.Echo/Both", pr)
	req.Header.Set(ScopeHeader, "/")
	go http.DefaultClient.Do(req)
	select {
	case err := <-ended:
		if err == nil || errors.Is(err, io.EOF) {
			t.Fatalf("the read ended with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a read of a body that waits blocks past the deadline")
	}
	r := httptest.NewRequest("POST", "http://sealab/test.Echo/Raw", strings.NewReader("x"))
	r.Header.Set(ScopeHeader, "/")
	Handler(s).ServeHTTP(httptest.NewRecorder(), r)
	if streamErr == nil {
		t.Error("a Stream writer offers SetReadDeadline")
	}
}
