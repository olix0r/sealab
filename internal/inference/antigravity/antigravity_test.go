package antigravity

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/inference"
	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// The login is made up: its tokens are not real, and no test reads a real
// login.
const (
	testToken   = "ya29.madeup-access-token-0000"
	testRefresh = "1//madeup-refresh-token-1"
	testEmail   = "someone@example.invalid"
)

// theTime is the clock of the tests.
var theTime = time.Unix(1_800_000_000, 0).UTC()

// expiring returns the text of a time that is d after theTime, as agy writes
// it.
func expiring(d time.Duration) string {
	return theTime.Add(d).Format("2006-01-02T15:04:05.000000000Z07:00")
}

// loginFile returns the content of the login file of agy with a token that
// ends after d from theTime, and members that the service does not read.
func loginFile(token string, d time.Duration) string {
	b, _ := json.MarshalIndent(map[string]any{
		"token": map[string]any{
			"access_token":  token,
			"token_type":    "Bearer",
			"refresh_token": testRefresh,
			"expiry":        expiring(d),
		},
		"auth_method":    "consumer",
		"id_token_email": testEmail,
	}, "", "  ")
	return string(b) + "\n"
}

type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// keyFile writes content to a new file of mode 0600 in a new directory of
// mode 0700, which the service needs.
func keyFile(t *testing.T, content string) string {
	t.Helper()
	dir, err := os.MkdirTemp(t.TempDir(), "key")
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "auth.json")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// replace writes content to a new file of mode 0600 beside the login file and
// renames it onto the login file, as agy does.
func replace(t *testing.T, keyPath, content string) {
	t.Helper()
	tmp := filepath.Join(filepath.Dir(keyPath), ".auth-XXXX")
	if err := os.WriteFile(tmp, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, keyPath); err != nil {
		t.Fatal(err)
	}
}

type instance struct {
	key    string
	socket string
	log    *logBuffer
	svc    *inference.Service
}

// testProvider is the provider with the clock theTime.
func testProvider() inference.Provider { return Provider(func() time.Time { return theTime }) }

// start starts a service with a login file of content.
func start(t *testing.T, upstream, content string) *instance {
	t.Helper()
	return startProvider(t, upstream, 0, testProvider(), content)
}

func startProvider(t *testing.T, upstream string, maxCalls int, provider inference.Provider, content string) *instance {
	t.Helper()
	key := keyFile(t, content)
	log := &logBuffer{}
	s, err := inference.New(inference.Config{
		Name:     "main.antigravity",
		KeyFile:  key,
		Provider: provider,
		Upstream: upstream,
		MaxCalls: maxCalls,
		Log:      slog.New(slog.NewTextHandler(log, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return &instance{key: key, socket: servicetest.Listen(t, service.Handler(s.Services()...)), log: log, svc: s}
}

// the six endpoints, with the path that the provider has for each, and the
// query that its call has.
var endpoints = []struct{ name, path, query string }{
	{"LoadCodeAssist", "/v1internal:loadCodeAssist", ""},
	{"FetchAvailableModels", "/v1internal:fetchAvailableModels", ""},
	{"FetchAdminControls", "/v1internal:fetchAdminControls", ""},
	{"FetchUserInfo", "/v1internal:fetchUserInfo", ""},
	{"StreamGenerateContent", "/v1internal:streamGenerateContent", "?alt=sse"},
	{"GenerateContent", "/v1internal:generateContent", ""},
}

func (in *instance) callURL(t *testing.T, ctx context.Context, url string, header http.Header, body string) *http.Response {
	t.Helper()
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", in.socket)
		},
		DisableKeepAlives:  true,
		DisableCompression: true,
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header[k] = v
	}
	req.Header.Set(service.ScopeHeader, "/ab/cd")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("the call: %v", err)
	}
	return resp
}

// call calls the endpoint name of the service, with its query.
func (in *instance) call(t *testing.T, name string, header http.Header, body string) *http.Response {
	t.Helper()
	for _, e := range endpoints {
		if e.name == name {
			return in.callURL(t, context.Background(), "http://sealab/main.antigravity/"+name+e.query, header, body)
		}
	}
	t.Fatalf("no endpoint %s", name)
	return nil
}

// callOnce makes one call of the model and returns its status and body.
func (in *instance) callOnce(t *testing.T, h http.Header) (int, string) {
	t.Helper()
	resp := in.call(t, "StreamGenerateContent", h, `{"model":"m"}`)
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp.StatusCode, string(b)
}

type seen struct {
	method, uri string
	header      http.Header
	body        string
}

// standIn is a stand-in of the provider that records each request.
func standIn(t *testing.T, answer http.HandlerFunc) (*httptest.Server, func() []seen) {
	t.Helper()
	var mu sync.Mutex
	var got []seen
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = append(got, seen{r.Method, r.RequestURI, r.Header.Clone(), string(b)})
		mu.Unlock()
		answer(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []seen {
		mu.Lock()
		defer mu.Unlock()
		return append([]seen(nil), got...)
	}
}

func answerOK(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "{}") }

// agyHeaders are the headers of the request that agy 1.5.31 sends, with the
// credentials of a caller added.
func agyHeaders() http.Header {
	h := http.Header{}
	for k, v := range map[string]string{
		"Authorization":                 "Bearer client-placeholder",
		"Content-Type":                  "application/json",
		"Accept-Encoding":               "gzip",
		"User-Agent":                    "antigravity/cli/1.5.31 (linux; amd64)",
		"X-Aicode-Account-Track":        "consumer",
		"X-Goog-Api-Key":                "client-key-xyz",
		"X-Api-Key":                     "client-key-xyz",
		"Cookie":                        "session=client-cookie-xyz",
		"X-Auth-Token":                  "client-other-xyz",
		"Proxy-Authorization":           "Basic client-proxy-xyz",
		"X-Goog-Iam-Authority-Selector": "client-selector-xyz",
	} {
		h.Set(k, v)
	}
	return h
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for i := 0; i < 500; i++ {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the condition did not hold within 5 seconds")
}

func waitLog(t *testing.T, in *instance) string {
	t.Helper()
	waitFor(t, func() bool { return strings.Contains(in.log.String(), "msg=call") })
	return in.log.String()
}

func TestEachEndpointGoesToItsOwnPathOfTheProvider(t *testing.T) {
	srv, got := standIn(t, answerOK)
	in := start(t, srv.URL, loginFile(testToken, time.Hour))
	for _, e := range endpoints {
		resp := in.call(t, e.name, agyHeaders(), `{"x":"`+e.name+`"}`)
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("%s: status %d", e.name, resp.StatusCode)
		}
	}
	reqs := got()
	if len(reqs) != len(endpoints) {
		t.Fatalf("the stand-in got %d requests, want %d", len(reqs), len(endpoints))
	}
	for i, e := range endpoints {
		r := reqs[i]
		if want := e.path + e.query; r.method != "POST" || r.uri != want || r.body != `{"x":"`+e.name+`"}` {
			t.Errorf("%s: the stand-in got %s %s %q, want POST %s", e.name, r.method, r.uri, r.body, want)
		}
	}
}

func TestOnlyTheStreamTakesAQueryAndOnlyAltSse(t *testing.T) {
	srv, got := standIn(t, answerOK)
	in := start(t, srv.URL, loginFile(testToken, time.Hour))
	for _, c := range []struct {
		endpoint, query string
		ok              bool
	}{
		{"StreamGenerateContent", "?alt=sse", true},
		{"StreamGenerateContent", "", false},
		{"StreamGenerateContent", "?", false},
		{"StreamGenerateContent", "?alt=json", false},
		{"StreamGenerateContent", "?alt=sse&key=k", false},
		{"StreamGenerateContent", "?key=k&alt=sse", false},
		{"StreamGenerateContent", "?alt=sse&alt=sse", false},
		{"StreamGenerateContent", "?access_token=t", false},
		{"StreamGenerateContent", "?alt=sse%00", false},
		{"LoadCodeAssist", "?alt=sse", false},
		{"LoadCodeAssist", "?key=k", false},
		{"LoadCodeAssist", "?", false},
		{"FetchAvailableModels", "?access_token=t", false},
		{"FetchAdminControls", "?x=1", false},
		{"FetchUserInfo", "?x=1", false},
		{"GenerateContent", "?alt=sse", false},
		{"GenerateContent", "?key=k", false},
		{"LoadCodeAssist", "", true},
		{"FetchAvailableModels", "", true},
		{"FetchAdminControls", "", true},
		{"FetchUserInfo", "", true},
		{"GenerateContent", "", true},
	} {
		before := len(got())
		resp := in.callURL(t, context.Background(), "http://sealab/main.antigravity/"+c.endpoint+c.query, agyHeaders(), "{}")
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		reached := len(got()) - before
		switch {
		case c.ok && (resp.StatusCode != 200 || reached != 1):
			t.Errorf("%s%s: status %d, %d calls; want 200 and 1", c.endpoint, c.query, resp.StatusCode, reached)
		case !c.ok && (resp.StatusCode != 400 || reached != 0):
			t.Errorf("%s%s: status %d, %d calls; want 400 and none", c.endpoint, c.query, resp.StatusCode, reached)
		case !c.ok && !strings.Contains(string(b), `"status":"INVALID_ARGUMENT"`):
			t.Errorf("%s%s: the body is %q", c.endpoint, c.query, b)
		}
	}
}

func TestTheCallersCredentialsAreRemovedAndTheTokenIsSet(t *testing.T) {
	srv, got := standIn(t, answerOK)
	in := start(t, srv.URL, loginFile(testToken, time.Hour))
	h := agyHeaders()
	// Each spelling that a server reads as the name of the header.
	spellings := []string{"X-Goog-User-Project", "x-goog-user-project", "X-GOOG-USER-PROJECT", "X_Goog_User_Project", "x_goog_user_project"}
	for _, name := range spellings {
		h[name] = []string{"project-chosen-by-the-caller"}
	}
	if code, _ := in.callOnce(t, h); code != 200 {
		t.Fatalf("status %d", code)
	}
	reqs := got()
	if len(reqs) != 1 {
		t.Fatalf("the stand-in got %d requests", len(reqs))
	}
	r := reqs[0]
	if v := r.header.Values("Authorization"); len(v) != 1 || v[0] != "Bearer "+testToken {
		t.Errorf("the stand-in got Authorization %q, want the login's token as a bearer", v)
	}
	for name, v := range r.header {
		if n := strings.ReplaceAll(strings.ToLower(name), "_", "-"); n == "x-goog-user-project" {
			t.Errorf("the stand-in got %s %q", name, v)
		}
		for _, value := range v {
			if strings.Contains(value, "client-") && name != "User-Agent" {
				t.Errorf("the stand-in got %s %q, which a caller sent as a credential", name, v)
			}
		}
	}
	// The headers that are no credential pass, and the service adds no
	// header of its own.
	want := map[string]bool{"Authorization": true, "Accept-Encoding": true, "Content-Length": true, "Connection": true}
	for name := range r.header {
		if _, sent := agyHeaders()[name]; !sent && !want[name] {
			t.Errorf("the stand-in got the header %s, which the caller did not send", name)
		}
	}
	for _, name := range []string{"Content-Type", "User-Agent", "X-Aicode-Account-Track"} {
		if r.header.Get(name) != agyHeaders().Get(name) {
			t.Errorf("the stand-in got %s %q, want %q", name, r.header.Get(name), agyHeaders().Get(name))
		}
	}
}

func TestNoHeaderOfAgyThatTheProviderNeedsIsACredential(t *testing.T) {
	for _, name := range []string{"Content-Type", "User-Agent", "X-Aicode-Account-Track", "Accept-Encoding"} {
		if inference.IsCredential(name) {
			t.Errorf("%s is a credential by the rule, and the provider needs it", name)
		}
	}
}

func TestAStaleLoginGets401WithNoCallToTheProvider(t *testing.T) {
	for _, c := range []struct {
		name  string
		after time.Duration
		stale bool
	}{
		{"a token that has ended", -time.Hour, true},
		{"a token that ends now", 0, true},
		{"a token that ends within 60 seconds", 30 * time.Second, true},
		{"a token that ends in 60 seconds", 60 * time.Second, true},
		{"a token that ends in 61 seconds", 61 * time.Second, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, got := standIn(t, answerOK)
			in := start(t, srv.URL, loginFile(testToken, c.after))
			code, body := in.callOnce(t, agyHeaders())
			if !c.stale {
				if code != 200 || len(got()) != 1 {
					t.Fatalf("status %d, %d calls; want 200 and 1", code, len(got()))
				}
				return
			}
			if code != 401 || len(got()) != 0 {
				t.Fatalf("status %d, %d calls; want 401 and none", code, len(got()))
			}
			var e struct {
				Error struct {
					Code            int
					Message, Status string
				}
			}
			if err := json.Unmarshal([]byte(body), &e); err != nil || e.Error.Code != 401 || e.Error.Status != "UNAUTHENTICATED" {
				t.Errorf("the body %q is not an error of the provider", body)
			}
			for _, want := range []string{"stale", "agy", "new login"} {
				if !strings.Contains(e.Error.Message, want) {
					t.Errorf("the message %q lacks %q", e.Error.Message, want)
				}
			}
			if strings.Contains(body+waitLog(t, in), testToken) {
				t.Error("an answer or the log holds the token")
			}
		})
	}
}

func TestALoginThatCannotServeIsAFailureOfTheService(t *testing.T) {
	member := func(m map[string]any) string { b, _ := json.Marshal(m); return string(b) }
	tok := func(extra map[string]any) map[string]any {
		t := map[string]any{"access_token": testToken, "expiry": expiring(time.Hour)}
		for k, v := range extra {
			if v == nil {
				delete(t, k)
			} else {
				t[k] = v
			}
		}
		return t
	}
	for _, c := range []struct{ name, content, names string }{
		{"an array", `[]`, "object"},
		{"a string", `"token"`, "object"},
		{"a broken object", `{"token": {"access_token": "` + testRefresh, "object"},
		{"no auth method", member(map[string]any{"token": tok(nil)}), "auth_method"},
		{"another auth method", member(map[string]any{"auth_method": "workspace", "token": tok(nil)}), "auth_method"},
		{"an auth method that is no string", member(map[string]any{"auth_method": 7, "token": tok(nil)}), "auth_method"},
		{"a token that is no object", `{"auth_method":"consumer","token":"x"}`, "token.access_token"},
		{"no token", member(map[string]any{"auth_method": "consumer"}), "token.access_token"},
		{"no access token", member(map[string]any{"auth_method": "consumer", "token": tok(map[string]any{"access_token": nil})}), "token.access_token"},
		{"an empty access token", member(map[string]any{"auth_method": "consumer", "token": tok(map[string]any{"access_token": ""})}), "token.access_token"},
		{"an access token that is no string", member(map[string]any{"auth_method": "consumer", "token": tok(map[string]any{"access_token": 7})}), "token.access_token"},
		{"an access token that a header cannot carry", member(map[string]any{"auth_method": "consumer", "token": tok(map[string]any{"access_token": "a\nb" + testRefresh})}), "token.access_token"},
		{"no expiry", member(map[string]any{"auth_method": "consumer", "token": tok(map[string]any{"expiry": nil})}), "token.expiry"},
		{"an expiry that is no string", member(map[string]any{"auth_method": "consumer", "token": tok(map[string]any{"expiry": 1800000000})}), "token.expiry"},
		{"an expiry that is no time", member(map[string]any{"auth_method": "consumer", "token": tok(map[string]any{"expiry": "soon" + testRefresh})}), "token.expiry"},
		{"an expiry with no zone", member(map[string]any{"auth_method": "consumer", "token": tok(map[string]any{"expiry": "2026-12-17T16:14:00"})}), "token.expiry"},
		{"a file that is too large", member(map[string]any{"auth_method": "consumer", "token": tok(nil), "pad": strings.Repeat("x", maxLoginFile)}), "larger than 65536 bytes"},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, got := standIn(t, answerOK)
			// The service starts with a login that serves, and the file
			// changes after the start.
			in := start(t, srv.URL, loginFile(testToken, time.Hour))
			replace(t, in.key, c.content)
			code, body := in.callOnce(t, agyHeaders())
			if code != 500 || len(got()) != 0 {
				t.Fatalf("status %d, %d calls; want 500 and none", code, len(got()))
			}
			log := waitLog(t, in)
			if !strings.Contains(log, c.names) {
				t.Errorf("the log does not name %q: %s", c.names, log)
			}
			if !strings.Contains(body, `"status":"INTERNAL"`) {
				t.Errorf("the body is %q", body)
			}
			for _, secret := range []string{testToken, testRefresh, "workspace", "soon"} {
				if strings.Contains(body+log, secret) {
					t.Errorf("an answer or the log holds %q: %s %s", secret, body, log)
				}
			}
		})
	}
}

func TestALoginThatIsRenamedOntoTheFileServesAtTheNextCall(t *testing.T) {
	srv, got := standIn(t, answerOK)
	in := start(t, srv.URL, loginFile(testToken, -time.Hour))
	if code, _ := in.callOnce(t, agyHeaders()); code != 401 {
		t.Fatalf("status %d, want 401", code)
	}
	replace(t, in.key, loginFile("ya29.madeup-renewed-0001", time.Hour))
	if code, _ := in.callOnce(t, agyHeaders()); code != 200 {
		t.Fatalf("status %d, want 200", code)
	}
	if r := got(); len(r) != 1 || r[0].header.Get("Authorization") != "Bearer ya29.madeup-renewed-0001" {
		t.Fatalf("the stand-in got %+v", r)
	}
}

func TestALoginOfAnotherAccountServesAtTheNextCall(t *testing.T) {
	srv, got := standIn(t, answerOK)
	in := start(t, srv.URL, loginFile(testToken, time.Hour))
	if code, _ := in.callOnce(t, agyHeaders()); code != 200 {
		t.Fatalf("status %d, want 200", code)
	}
	other := strings.ReplaceAll(loginFile("ya29.madeup-other-0002", time.Hour), testEmail, "another@example.invalid")
	replace(t, in.key, other)
	if code, _ := in.callOnce(t, agyHeaders()); code != 200 {
		t.Fatalf("status %d, want 200 for a login of another account", code)
	}
	// The service does not read the member id_token_email at all.
	replace(t, in.key, strings.ReplaceAll(other, `"id_token_email"`, `"id_token_email_gone"`))
	if code, _ := in.callOnce(t, agyHeaders()); code != 200 {
		t.Fatalf("status %d, want 200 for a login with no id_token_email", code)
	}
	if r := got(); len(r) != 3 || r[1].header.Get("Authorization") != "Bearer ya29.madeup-other-0002" {
		t.Fatalf("the stand-in got %d requests: %+v", len(r), r)
	}
}

func TestALoginThatCannotServeIsToldAtTheStartAndTheServiceStarts(t *testing.T) {
	for _, c := range []struct{ name, content, told string }{
		{"a login that serves", loginFile(testToken, time.Hour), ""},
		{"a stale token", loginFile(testToken, -time.Hour), "stale"},
		{"no member", `{}`, "auth_method"},
		{"no object", testToken + "\n", "object"},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, _ := standIn(t, answerOK)
			in := start(t, srv.URL, c.content)
			log := in.log.String()
			if c.told == "" {
				if strings.Contains(log, "cannot serve") {
					t.Errorf("the log says that the login cannot serve: %s", log)
				}
				return
			}
			if n := strings.Count(log, "cannot serve"); n != 1 || !strings.Contains(log, c.told) {
				t.Errorf("the log has %d lines that say that the login cannot serve, or lacks %q: %s", n, c.told, log)
			}
			if strings.Contains(log, testToken) {
				t.Errorf("the log holds the token: %s", log)
			}
		})
	}
}

// The error has Google's form, with the canonical status of its code.
func TestTheServicesOwnErrorHasTheFormatOfTheProvider(t *testing.T) {
	for _, c := range []struct {
		name   string
		status int
		code   string
		cause  func(t *testing.T) *http.Response
	}{
		{"a login file that is gone", 500, "INTERNAL", func(t *testing.T) *http.Response {
			srv, _ := standIn(t, answerOK)
			in := start(t, srv.URL, loginFile(testToken, time.Hour))
			if err := os.Remove(in.key); err != nil {
				t.Fatal(err)
			}
			return in.call(t, "LoadCodeAssist", agyHeaders(), "{}")
		}},
		{"a stale login", 401, "UNAUTHENTICATED", func(t *testing.T) *http.Response {
			srv, _ := standIn(t, answerOK)
			return start(t, srv.URL, loginFile(testToken, -time.Hour)).call(t, "FetchAdminControls", agyHeaders(), "{}")
		}},
		{"a call above --max-calls", 429, "RESOURCE_EXHAUSTED", func(t *testing.T) *http.Response {
			held := make(chan struct{})
			srv, _ := standIn(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, "data: {}\r\n\r\n")
				w.(http.Flusher).Flush()
				<-held
			})
			t.Cleanup(func() { close(held) })
			in := startProvider(t, srv.URL, 1, testProvider(), loginFile(testToken, time.Hour))
			first := in.call(t, "StreamGenerateContent", agyHeaders(), "{}")
			t.Cleanup(func() { first.Body.Close() })
			io.ReadFull(first.Body, make([]byte, 5))
			return in.call(t, "FetchAvailableModels", agyHeaders(), "{}")
		}},
		{"a provider that cannot be reached", 502, "UNAVAILABLE", func(t *testing.T) *http.Response {
			return start(t, "http://127.0.0.1:1", loginFile(testToken, time.Hour)).call(t, "LoadCodeAssist", agyHeaders(), "{}")
		}},
		{"an answer that is late to begin", 504, "DEADLINE_EXCEEDED", func(t *testing.T) *http.Response {
			srv, _ := standIn(t, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
			p := testProvider()
			p.HeadTimeout = 100 * time.Millisecond
			return startProvider(t, srv.URL, 0, p, loginFile(testToken, time.Hour)).call(t, "LoadCodeAssist", agyHeaders(), "{}")
		}},
		{"a call with a query", 400, "INVALID_ARGUMENT", func(t *testing.T) *http.Response {
			srv, _ := standIn(t, answerOK)
			return start(t, srv.URL, loginFile(testToken, time.Hour)).callURL(t, context.Background(), "http://sealab/main.antigravity/LoadCodeAssist?key=k", agyHeaders(), "{}")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			resp := c.cause(t)
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != c.status {
				t.Fatalf("the status is %d, want %d: %q", resp.StatusCode, c.status, b)
			}
			var top map[string]json.RawMessage
			if err := json.Unmarshal(b, &top); err != nil || len(top) != 1 || top["error"] == nil {
				t.Fatalf("the body is %q, want one member, error: %v", b, err)
			}
			var member struct {
				Code    int
				Message string
				Status  string
			}
			var raw map[string]json.RawMessage
			if json.Unmarshal(top["error"], &raw) != nil || len(raw) != 3 || json.Unmarshal(top["error"], &member) != nil {
				t.Fatalf("error is %q, want three members, code, message and status", top["error"])
			}
			if member.Code != c.status || member.Status != c.code || member.Message == "" {
				t.Errorf("error is %+v, want code %d and status %s", member, c.status, c.code)
			}
			if strings.Contains(string(b), testToken) {
				t.Fatalf("the error holds the token: %q", b)
			}
		})
	}
}

func TestEveryCodeThatTheServiceOrTheProxySendsHasItsCanonicalStatus(t *testing.T) {
	for code, want := range map[int]string{
		400: "INVALID_ARGUMENT", 401: "UNAUTHENTICATED", 403: "PERMISSION_DENIED", 404: "NOT_FOUND",
		429: "RESOURCE_EXHAUSTED", 500: "INTERNAL", 502: "UNAVAILABLE", 503: "UNAVAILABLE", 504: "DEADLINE_EXCEEDED",
	} {
		if got := Status(code); got != want {
			t.Errorf("Status(%d) = %q, want %q", code, got, want)
		}
	}
}

const (
	// An event states the usage so far, and ends in CR LF CR LF.
	event1 = `data: {"response":{"candidates":[{"content":{"role":"model","parts":[{"text":"he"}]}}],"usageMetadata":{"promptTokenCount":100,"cachedContentTokenCount":40,"candidatesTokenCount":2},"modelVersion":"gemini-3.8-flash","responseId":"r1"}}` + "\r\n\r\n"
	event2 = `data: {"response":{"candidates":[{"content":{"role":"model","parts":[{"text":"llo"}]}}],"usageMetadata":{"promptTokenCount":100,"toolUsePromptTokenCount":30,"cachedContentTokenCount":40,"candidatesTokenCount":9,"thoughtsTokenCount":5},"modelVersion":"gemini-3.8-flash","responseId":"r1"}}` + "\r\n\r\n"
	// wantFacts: the input is 100 + 30, the output 9 + 5, and the cache read
	// is the part of the 100 that was cached.
	wantFacts = "gen_ai.response.model=gemini-3.8-flash,gen_ai.usage.input_tokens=130,gen_ai.usage.cache_read.input_tokens=40,gen_ai.usage.output_tokens=14"
)

var vocabulary = map[string]bool{
	"gen_ai.response.model":                 true,
	"gen_ai.usage.input_tokens":             true,
	"gen_ai.usage.cache_read.input_tokens":  true,
	"gen_ai.usage.cache_write.input_tokens": true,
	"gen_ai.usage.output_tokens":            true,
}

func answerWith(t *testing.T, ct, body string) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", ct)
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestTheStreamStatesItsCountInTheTrailerAndOnTheLine(t *testing.T) {
	srv := answerWith(t, "text/event-stream", event1+event2)
	in := start(t, srv.URL, loginFile(testToken, time.Hour))
	resp := in.call(t, "StreamGenerateContent", agyHeaders(), "{}")
	b, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || string(b) != event1+event2 {
		t.Fatalf("the body is %q, %v", b, err)
	}
	facts, err := service.ReadFacts(resp.Trailer)
	if err != nil {
		t.Fatal(err)
	}
	var parts []string
	for _, f := range facts {
		if !vocabulary[f.Key] {
			t.Errorf("the trailer holds the key %q", f.Key)
		}
		parts = append(parts, f.Key+"="+f.Value)
	}
	if got := strings.Join(parts, ","); got != wantFacts {
		t.Errorf("the trailer is %q, want %q", got, wantFacts)
	}
	log := waitLog(t, in)
	for _, f := range facts {
		if !strings.Contains(log, f.Key+"="+f.Value) {
			t.Errorf("the line lacks %s=%s: %s", f.Key, f.Value, log)
		}
	}
	if strings.Contains(log, "no_count") {
		t.Errorf("the line says why it has no count: %s", log)
	}
}

// The answer of generateContent is one object, and the reader takes it at its
// end, with no event before it.
func TestAPlainAnswerStatesItsCountInTheTrailerAndOnTheLine(t *testing.T) {
	const body = `{"response":{"candidates":[],"usageMetadata":{"promptTokenCount":100,"toolUsePromptTokenCount":30,"cachedContentTokenCount":40,"candidatesTokenCount":9,"thoughtsTokenCount":5},"modelVersion":"gemini-3.8-flash"}}`
	in := start(t, answerWith(t, "application/json", body).URL, loginFile(testToken, time.Hour))
	resp := in.call(t, "GenerateContent", agyHeaders(), "{}")
	b, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || string(b) != body {
		t.Fatalf("status %d, the body is %q, %v", resp.StatusCode, b, err)
	}
	facts, err := service.ReadFacts(resp.Trailer)
	if err != nil {
		t.Fatal(err)
	}
	var parts []string
	for _, f := range facts {
		parts = append(parts, f.Key+"="+f.Value)
	}
	if got := strings.Join(parts, ","); got != wantFacts {
		t.Errorf("the trailer is %q, want %q", got, wantFacts)
	}
	log := waitLog(t, in)
	for _, part := range strings.Split(wantFacts, ",") {
		if !strings.Contains(log, part) {
			t.Errorf("the line lacks %s: %s", part, log)
		}
	}
}

func TestTheOtherFourCallsStateNoCountAndTheLineSaysWhy(t *testing.T) {
	// The answers hold a usage, which is no count of a model call.
	srv := answerWith(t, "application/json", `{"response":{"usageMetadata":{"promptTokenCount":1},"modelVersion":"m"}}`)
	in := start(t, srv.URL, loginFile(testToken, time.Hour))
	for _, name := range []string{"LoadCodeAssist", "FetchAvailableModels", "FetchAdminControls", "FetchUserInfo"} {
		resp := in.call(t, name, agyHeaders(), "{}")
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if facts, err := service.ReadFacts(resp.Trailer); err != nil || len(facts) != 0 {
			t.Errorf("%s: the trailer holds %v, %v", name, facts, err)
		}
	}
	waitFor(t, func() bool { return strings.Count(in.log.String(), "msg=call") == 4 })
	log := in.log.String()
	if n := strings.Count(log, `no_count="the answer has no count in a form that the service knows"`); n != 4 || strings.Contains(log, "gen_ai") {
		t.Errorf("%d lines have the fixed text, or a line states a count: %s", n, log)
	}
}

func TestNoLineAndNoErrorHoldsTheTokenOrTheEmailOrAnIdOfTheProvider(t *testing.T) {
	for name, echo := range map[string]string{
		"the token":         "req_" + testToken,
		"a part of it":      "req_" + testToken[:14],
		"the refresh token": testRefresh,
		"the email":         testEmail,
		"an ordinary id":    "req_ordinary",
	} {
		t.Run(name, func(t *testing.T) {
			srv, _ := standIn(t, func(w http.ResponseWriter, r *http.Request) {
				for _, h := range []string{"X-Request-Id", "X-Goog-Request-Id", "Request-Id"} {
					w.Header().Set(h, echo)
				}
				io.WriteString(w, "{}")
			})
			in := start(t, srv.URL, loginFile(testToken, time.Hour))
			in.callOnce(t, agyHeaders())
			log := waitLog(t, in)
			if !strings.Contains(log, `request_id=""`) || strings.Contains(log, echo) {
				t.Errorf("the log holds an id of the provider: %s", log)
			}
			checkNoMember(t, log)
		})
	}
	// The provider is unreachable, so the answer is the service's own.
	in := start(t, "http://127.0.0.1:1", loginFile(testToken, time.Hour))
	code, body := in.callOnce(t, agyHeaders())
	log := waitLog(t, in)
	if code != 502 {
		t.Fatalf("status %d, want 502", code)
	}
	checkNoMember(t, body+log)
}

// checkNoMember fails the test when s holds a member of the login that
// loginFile makes, or the name of the login file.
func checkNoMember(t *testing.T, s string) {
	t.Helper()
	for _, secret := range []string{testToken, testToken[:14], testRefresh, testEmail, "example.invalid", "auth.json"} {
		if strings.Contains(s, secret) {
			t.Errorf("a line or an answer holds %q: %s", secret, s)
		}
	}
}

func TestAnErrorOfTheProviderPassesWithItsStatusAndItsBody(t *testing.T) {
	const body = `{"error":{"code":429,"message":"quota","status":"RESOURCE_EXHAUSTED"}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(429)
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	in := start(t, srv.URL, loginFile(testToken, time.Hour))
	resp := in.call(t, "StreamGenerateContent", agyHeaders(), "{}")
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 429 || string(b) != body || resp.Header.Get("Retry-After") != "7" {
		t.Errorf("status %d, retry-after %q, body %q", resp.StatusCode, resp.Header.Get("Retry-After"), b)
	}
}

func TestTheDescriptionStatesTheProtocolAndTheSixEndpoints(t *testing.T) {
	in := start(t, "http://127.0.0.1:1", loginFile(testToken, time.Hour))
	d := servicetest.Check(t, service.Handler(in.svc.Services()...), "main.antigravity")
	if d.Protocol != "google.com/antigravity/v1" || len(d.Endpoints) != 6 {
		t.Fatalf("the description is %+v", d)
	}
	var names []string
	text := d.Description
	for _, e := range d.Endpoints {
		names = append(names, e.Name)
		text += e.Description
	}
	for i, e := range endpoints {
		if names[i] != e.name {
			t.Errorf("the endpoints are %v, want the names of %v in order", names, endpoints)
			break
		}
	}
	for _, e := range d.Endpoints {
		if e.Name != "FetchUserInfo" {
			continue
		}
		for _, want := range []string{"14 of 48", "0 of 48", "Eligibility check failed", "facts of the account", "Nobody has seen"} {
			if !strings.Contains(e.Description, want) {
				t.Errorf("the description of FetchUserInfo lacks %q", want)
			}
		}
	}
	for _, e := range d.Endpoints {
		if e.Name != "GenerateContent" {
			continue
		}
		for _, want := range []string{"generate_image", "one JSON object and no stream", "response.usageMetadata", "response.modelVersion"} {
			if !strings.Contains(e.Description, want) {
				t.Errorf("the description of GenerateContent lacks %q", want)
			}
		}
	}
	if want := "from the answers of StreamGenerateContent and GenerateContent"; !strings.Contains(d.Description, want) {
		t.Errorf("the description of the service lacks %q", want)
	}
	// Who calls by hand reads why the provider refuses.
	for _, want := range []string{"403", "agy did not make", "GOOGLE_TOS_NOT_SUPPORTED_BY_CLIENT"} {
		if !strings.Contains(d.Description, want) {
			t.Errorf("the description of the service lacks %q", want)
		}
	}
	for _, want := range []string{"alt=sse", "takes no query", "401", "stale", "sealab's own error form"} {
		if !strings.Contains(text, want) {
			t.Errorf("the description lacks %q", want)
		}
	}
	for _, bad := range []string{testToken, "daily-cloudcode-pa", "/v1internal"} {
		if strings.Contains(text, bad) {
			t.Errorf("the description holds %q", bad)
		}
	}
}

func TestTheProviderIsTheOneOriginAndHasTheLoginAsItsOnlyCredential(t *testing.T) {
	p := testProvider()
	if Origin != "https://daily-cloudcode-pa.googleapis.com" || p.Origin != Origin || p.Account == nil || p.Account.Origin != Origin {
		t.Errorf("the origins are %q, %q and %+v", Origin, p.Origin, p.Account)
	}
	if p.SetCredential != nil || p.Account.MaxFile != 64<<10 {
		t.Errorf("the provider has a rule of a key, or the bound of the file is %d", p.Account.MaxFile)
	}
	for _, e := range p.Endpoints {
		if e.AccountPath != "" {
			t.Errorf("the endpoint %s has an account path of its own", e.Name)
		}
	}
	var paths []string
	for _, e := range p.Endpoints {
		paths = append(paths, e.Path)
	}
	want := []string{"/v1internal:loadCodeAssist", "/v1internal:fetchAvailableModels", "/v1internal:fetchAdminControls", "/v1internal:fetchUserInfo", "/v1internal:streamGenerateContent", "/v1internal:generateContent"}
	if !slices.Equal(paths, want) {
		t.Errorf("the paths are %v, want %v", paths, want)
	}
}

func TestAServiceAtAnotherUpstreamWarnsAndSendsToIt(t *testing.T) {
	srv, got := standIn(t, answerOK)
	in := start(t, srv.URL, loginFile(testToken, time.Hour))
	in.callOnce(t, agyHeaders())
	if len(got()) != 1 || !strings.Contains(in.log.String(), "insecure upstream") {
		t.Errorf("%d calls, log %s", len(got()), in.log)
	}
}
