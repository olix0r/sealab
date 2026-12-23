package openai

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"tangled.org/olix0r.net/sealab/internal/service"
	"tangled.org/olix0r.net/sealab/internal/service/servicetest"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/inference"
)

// The login is made up: its tokens are not real, and no test reads a real
// login.
const (
	testAccountID = "acct-madeup-0000"
	testRefresh   = "rt-madeup-1"
)

// theTime is the clock of the tests.
var theTime = time.Unix(1_800_000_000, 0)

// jwt returns an unsigned JWT whose claims are claims.
func jwt(t *testing.T, claims map[string]any) string {
	t.Helper()
	enc := base64.RawURLEncoding
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	return enc.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`)) + "." + enc.EncodeToString(payload) + ".sig"
}

// tokenEnding returns an access token that ends after d from theTime.
func tokenEnding(t *testing.T, d time.Duration) string {
	t.Helper()
	return jwt(t, map[string]any{"exp": theTime.Add(d).Unix(), "sub": "madeup"})
}

// compactLoginFile returns the content of an auth.json with the access token
// and the account id alone, on one line.
func compactLoginFile(token, account string) string {
	b, _ := json.Marshal(map[string]any{"tokens": map[string]any{"access_token": token, "account_id": account}})
	return string(b) + "\n"
}

// loginFile returns the content of an auth.json as the Codex CLI writes it,
// with the access token and the account id, and members that the service does
// not read.
func loginFile(token, account string) string {
	b, _ := json.MarshalIndent(map[string]any{
		"auth_mode":      "chatgpt",
		"OPENAI_API_KEY": nil,
		"tokens": map[string]any{
			"id_token":      "idt-madeup",
			"access_token":  token,
			"refresh_token": testRefresh,
			"account_id":    account,
		},
		"last_refresh": "2026-11-27T00:00:00Z",
	}, "", "  ")
	return string(b) + "\n"
}

// accountService starts a service with the setting kind, the clock theTime
// and a key file of content.
func accountService(t *testing.T, upstream string, kind Kind, content string) *instance {
	t.Helper()
	p, err := Provider(kind, func() time.Time { return theTime })
	if err != nil {
		t.Fatal(err)
	}
	return startFile(t, upstream, 0, p, content)
}

// callOnce makes one call and returns its status and body.
func (in *instance) callOnce(t *testing.T, h http.Header) (int, string) {
	t.Helper()
	resp := in.call(t, context.Background(), h, `{"model":"m"}`)
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp.StatusCode, string(b)
}

// replace writes content to a new file of mode 0600 beside the key file and
// renames it onto the key file, as the Codex CLI does.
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

func answerOK(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "{}") }

func TestALoginsCallGoesToTheBackendWithItsTwoHeaders(t *testing.T) {
	srv, got := standIn(t, answerOK)
	token := tokenEnding(t, time.Hour)
	in := accountService(t, srv.URL, KindAuto, loginFile(token, testAccountID))
	h := codexHeaders()
	for _, name := range accountSpellings {
		h[name] = []string{"acct-chosen-by-the-caller"}
	}
	if code, _ := in.callOnce(t, h); code != 200 {
		t.Fatalf("status %d", code)
	}
	reqs := got()
	if len(reqs) != 1 {
		t.Fatalf("the stand-in got %d requests", len(reqs))
	}
	r := reqs[0]
	if r.method != "POST" || r.uri != "/backend-api/codex/responses" || r.body != `{"model":"m"}` {
		t.Errorf("the stand-in got %s %s %q", r.method, r.uri, r.body)
	}
	if v := r.header.Values("Authorization"); len(v) != 1 || v[0] != "Bearer "+token {
		t.Errorf("the stand-in got Authorization %q, want the access token as a bearer", v)
	}
	if v := r.header.Values("Chatgpt-Account-Id"); len(v) != 1 || v[0] != testAccountID {
		t.Errorf("the stand-in got the account header %q, want the login's", v)
	}
	for name, v := range r.header {
		n := strings.ReplaceAll(strings.ToLower(name), "_", "-")
		if slices.Contains(accountNames, n) && name != "Chatgpt-Account-Id" {
			t.Errorf("the stand-in got %s %q", name, v)
		}
	}
	// The headers that the caller's credentials are not, and no other,
	// pass: the service adds none of its own.
	want := map[string]bool{"Authorization": true, "Chatgpt-Account-Id": true, "Accept-Encoding": true, "Content-Length": true, "User-Agent": true, "Connection": true}
	for name := range r.header {
		if _, isCodex := codexHeaders()[name]; !isCodex && !want[name] {
			t.Errorf("the stand-in got the header %s, which the caller did not send", name)
		}
	}
	for name, v := range codexHeaders() {
		if inference.IsCredential(name) || name == "Accept-Encoding" {
			continue
		}
		if r.header.Get(name) != v[0] {
			t.Errorf("the stand-in got %s %q, want %q", name, r.header.Get(name), v[0])
		}
	}
}

func TestAStaleLoginGets401WithNoCallToTheBackend(t *testing.T) {
	for _, c := range []struct {
		name  string
		after time.Duration
		stale bool
	}{
		{"a token that has ended", -time.Hour, true},
		{"a token whose exp is before 1970", -(1_800_000_000 + 86400) * time.Second, true},
		{"a token that ends now", 0, true},
		{"a token that ends within 60 seconds", 30 * time.Second, true},
		{"a token that ends in 60 seconds", 60 * time.Second, true},
		{"a token that ends in 61 seconds", 61 * time.Second, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, got := standIn(t, answerOK)
			in := accountService(t, srv.URL, KindAuto, loginFile(tokenEnding(t, c.after), testAccountID))
			code, body := in.callOnce(t, codexHeaders())
			if !c.stale {
				if code != 200 || len(got()) != 1 {
					t.Fatalf("status %d, %d calls; want 200 and 1", code, len(got()))
				}
				return
			}
			if code != 401 || len(got()) != 0 {
				t.Fatalf("status %d, %d calls; want 401 and none", code, len(got()))
			}
			var e apiError
			if err := json.Unmarshal([]byte(body), &e); err != nil || e.Error.Type != "invalid_request_error" {
				t.Errorf("the body %q is not an error of the provider", body)
			}
			for _, want := range []string{"stale", "Codex CLI"} {
				if !strings.Contains(e.Error.Message, want) {
					t.Errorf("the message %q lacks %q", e.Error.Message, want)
				}
			}
		})
	}
}

func TestATokenThatHasNoExpOrIsNoJWTIsSentAsItIs(t *testing.T) {
	for name, token := range map[string]string{
		"no exp":           jwt(t, map[string]any{"sub": "madeup"}),
		"exp not a number": jwt(t, map[string]any{"exp": "soon"}),
		"no JWT":           "tok-madeup-opaque",
		"two parts":        "aaaa.bbbb",
		"payload no JSON":  "aaaa.!!!!.cccc",
	} {
		t.Run(name, func(t *testing.T) {
			srv, got := standIn(t, answerOK)
			in := accountService(t, srv.URL, KindAuto, loginFile(token, testAccountID))
			if code, _ := in.callOnce(t, codexHeaders()); code != 200 {
				t.Fatalf("status %d", code)
			}
			if r := got(); len(r) != 1 || r[0].header.Get("Authorization") != "Bearer "+token {
				t.Fatalf("the stand-in got %+v", r)
			}
		})
	}
}

func TestALoginFileThatCannotServeIsAFailureOfTheService(t *testing.T) {
	tok := tokenEnding(t, time.Hour)
	for _, c := range []struct {
		name, content, kind, names string
	}{
		{"an array", `[]`, "account", "object"},
		{"a string", `"tokens"`, "account", "object"},
		{"a broken object", `{"tokens": {"access_token": "` + testRefresh, "account", "object"},
		{"no tokens", `{"auth_mode":"chatgpt"}`, "auto", "tokens.access_token"},
		{"no access token", `{"tokens":{"account_id":"` + testAccountID + `"}}`, "auto", "tokens.access_token"},
		{"no account id", `{"tokens":{"access_token":"` + tok + `"}}`, "auto", "tokens.account_id"},
		{"an empty account id", `{"tokens":{"access_token":"` + tok + `","account_id":""}}`, "auto", "tokens.account_id"},
		{"an access token that is no string", `{"tokens":{"access_token":7,"account_id":"` + testAccountID + `"}}`, "auto", "tokens.access_token"},
		{"an account id that a header cannot carry", `{"tokens":{"access_token":"` + tok + `","account_id":"a\nb` + testRefresh + `"}}`, "auto", "tokens.account_id"},
		{"a file that is too large", `{"tokens":{"access_token":"` + tok + `","account_id":"` + testAccountID + `"},"pad":"` + strings.Repeat("x", maxLoginFile) + `"}`, "auto", "larger than 65536 bytes"},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, got := standIn(t, answerOK)
			// The service refuses a file at its start that cannot serve as a
			// key file, so the file changes after the start.
			in := accountService(t, srv.URL, Kind(c.kind), testKey+"\n")
			replace(t, in.key, c.content)
			code, body := in.callOnce(t, codexHeaders())
			if code != 500 || len(got()) != 0 {
				t.Fatalf("status %d, %d calls; want 500 and none", code, len(got()))
			}
			waitFor(t, func() bool { return strings.Contains(in.log.String(), "msg=call") })
			// A file that cannot be read is told in the record alone, as for a key.
			if !strings.Contains(body+in.log.String(), c.names) {
				t.Errorf("the answer %q and the log %s do not name %q", body, in.log, c.names)
			}
			for _, secret := range []string{tok, testAccountID, testRefresh} {
				if strings.Contains(body+in.log.String(), secret) {
					t.Errorf("an answer or the log holds %q: %s %s", secret, body, in.log)
				}
			}
		})
	}
}

func TestALoginThatIsRenamedOntoTheFileServesAtTheNextCall(t *testing.T) {
	srv, got := standIn(t, answerOK)
	first, second := tokenEnding(t, time.Hour), tokenEnding(t, 2*time.Hour)
	in := accountService(t, srv.URL, KindAuto, loginFile(first, testAccountID))
	in.callOnce(t, codexHeaders())
	replace(t, in.key, loginFile(second, testAccountID))
	in.callOnce(t, codexHeaders())
	reqs := got()
	if len(reqs) != 2 {
		t.Fatalf("the stand-in got %d requests", len(reqs))
	}
	for i, want := range []struct{ token, account string }{{first, testAccountID}, {second, testAccountID}} {
		if reqs[i].header.Get("Authorization") != "Bearer "+want.token || reqs[i].header.Get("Chatgpt-Account-Id") != want.account {
			t.Errorf("call %d carried %q and %q", i, reqs[i].header.Get("Authorization"), reqs[i].header.Get("Chatgpt-Account-Id"))
		}
	}
}

func TestTheKindFollowsTheFileWithAuto(t *testing.T) {
	srv, got := standIn(t, answerOK)
	token := tokenEnding(t, time.Hour)
	in := accountService(t, srv.URL, KindAuto, testKey+"\n")
	in.callOnce(t, codexHeaders())
	replace(t, in.key, loginFile(token, testAccountID))
	in.callOnce(t, codexHeaders())
	replace(t, in.key, testKey+"\n")
	in.callOnce(t, codexHeaders())
	reqs := got()
	if len(reqs) != 3 {
		t.Fatalf("the stand-in got %d requests", len(reqs))
	}
	for i, want := range []struct{ uri, bearer, account string }{
		{"/v1/responses", testKey, ""},
		{"/backend-api/codex/responses", token, testAccountID},
		{"/v1/responses", testKey, ""},
	} {
		r := reqs[i]
		if r.uri != want.uri || r.header.Get("Authorization") != "Bearer "+want.bearer || r.header.Get("Chatgpt-Account-Id") != want.account {
			t.Errorf("call %d went to %s with %q and %q", i, r.uri, r.header.Get("Authorization"), r.header.Get("Chatgpt-Account-Id"))
		}
	}
	// The record says the kind of each call.
	for _, want := range []string{"credential=key", "credential=account"} {
		if !strings.Contains(in.log.String(), want) {
			t.Errorf("the log lacks %q: %s", want, in.log)
		}
	}
}

func TestAKindThatTheFileDoesNotHoldIsAFailureOfTheService(t *testing.T) {
	token := tokenEnding(t, time.Hour)
	for _, c := range []struct {
		name    string
		kind    Kind
		content string
		names   string
	}{
		{"--kind key with a login", KindKey, loginFile(token, testAccountID), "cannot read the key"},
		{"--kind key with a one-line login", KindKey, compactLoginFile(token, testAccountID), "a login"},
		{"--kind account with a key", KindAccount, testKey + "\n", "object"},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, got := standIn(t, answerOK)
			in := accountService(t, srv.URL, c.kind, testKey+"\n")
			replace(t, in.key, c.content)
			code, body := in.callOnce(t, codexHeaders())
			if code != 500 || len(got()) != 0 {
				t.Fatalf("status %d, %d calls; want 500 and none", code, len(got()))
			}
			if !strings.Contains(body, "operator must repair") || !strings.Contains(body, c.names) {
				t.Errorf("the answer is %q", body)
			}
			if all := body + in.log.String(); strings.Contains(all, token) || strings.Contains(all, testKey) {
				t.Errorf("an answer or the log holds a credential: %s", all)
			}
		})
	}
}

func TestA401OfTheBackendPassesAndTheRecordSaysTheBackendRefusedTheLogin(t *testing.T) {
	srv, got := standIn(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(401)
		io.WriteString(w, `{"error":{"message":"refused"}}`)
	})
	in := accountService(t, srv.URL, KindAuto, loginFile(tokenEnding(t, time.Hour), testAccountID))
	code, body := in.callOnce(t, codexHeaders())
	if code != 401 || body != `{"error":{"message":"refused"}}` {
		t.Fatalf("the answer is %d %q", code, body)
	}
	waitFor(t, func() bool { return strings.Contains(in.log.String(), "msg=call") })
	if !strings.Contains(in.log.String(), "the backend refused the account login") || strings.Contains(in.log.String(), "stale") || !strings.Contains(in.log.String(), "status=401") {
		t.Errorf("the log does not say, and say no more, that the backend refused the login: %s", in.log)
	}
	if n := len(got()); n != 1 {
		t.Errorf("the stand-in got %d requests, want 1: the service does not try again", n)
	}
}

func TestA401OfTheProviderForAKeyIsNotCalledAStaleLogin(t *testing.T) {
	srv, _ := standIn(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) })
	in := start(t, srv.URL)
	in.callOnce(t, codexHeaders())
	waitFor(t, func() bool { return strings.Contains(in.log.String(), "msg=call") })
	if strings.Contains(in.log.String(), "login") {
		t.Errorf("the log of a call with a key names a login: %s", in.log)
	}
}

func TestNoLineAndNoErrorHoldsAMemberOfALogin(t *testing.T) {
	token := tokenEnding(t, time.Hour)
	for name, echo := range map[string]string{
		"the token":      "req_" + token,
		"the account id": "req_" + testAccountID + "_x",
	} {
		t.Run(name, func(t *testing.T) {
			srv, _ := standIn(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Request-Id", echo)
				io.WriteString(w, "{}")
			})
			in := accountService(t, srv.URL, KindAuto, loginFile(token, testAccountID))
			in.callOnce(t, codexHeaders())
			waitFor(t, func() bool { return strings.Contains(in.log.String(), "msg=call") })
			if !strings.Contains(in.log.String(), "request_id=\"\"") {
				t.Errorf("the log holds an id of the provider: %s", in.log)
			}
			checkNoMember(t, in.log.String(), token)
		})
	}
	// The provider is unreachable, so the answer is the service's own.
	in := accountService(t, "http://127.0.0.1:1", KindAuto, loginFile(token, testAccountID))
	code, body := in.callOnce(t, codexHeaders())
	waitFor(t, func() bool { return strings.Contains(in.log.String(), "msg=call") })
	if code != 502 {
		t.Fatalf("status %d, want 502", code)
	}
	checkNoMember(t, body+in.log.String(), token)
}

// checkNoMember fails the test when s holds a member of the login that
// loginFile makes, or a part of the token or the account id as long as a
// word, or the key file's name.
func checkNoMember(t *testing.T, s, token string) {
	t.Helper()
	parts := strings.Split(token, ".")
	for _, secret := range []string{token, parts[0], parts[1], testAccountID, "madeup-0000", testRefresh, "idt-madeup", "main.key"} {
		if strings.Contains(s, secret) {
			t.Errorf("a line or an answer holds %q: %s", secret, s)
		}
	}
}

func TestTheDirectoryOfALoginMayHoldOtherEntries(t *testing.T) {
	srv, got := standIn(t, answerOK)
	in := accountService(t, srv.URL, KindAuto, loginFile(tokenEnding(t, time.Hour), testAccountID))
	dir := filepath.Dir(in.key)
	// What the Codex CLI keeps beside auth.json: a lock, a temporary file
	// that is not a login, a directory, a link and a file that no one can
	// read.
	for name, content := range map[string]string{"auth.json.lock": "", ".auth-ABCD": "{", "config.toml": "model = \"x\"\n", "unreadable": "x"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o000); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/nonexistent", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if code, _ := in.callOnce(t, codexHeaders()); code != 200 || len(got()) != 1 {
		t.Fatalf("status %d, %d calls", code, len(got()))
	}
}

func TestAServiceWithALoginStartsAndRefusesAnUnknownKind(t *testing.T) {
	if _, err := ParseKind("token"); err == nil {
		t.Error("ParseKind takes the kind token")
	}
	for _, k := range []Kind{KindAuto, KindKey, KindAccount, ""} {
		if _, err := Provider(k, nil); err != nil {
			t.Errorf("Provider(%q): %v", k, err)
		}
	}
	if _, err := Provider("token", nil); err == nil {
		t.Error("Provider takes the kind token")
	}
}

// loginWith returns the content of an auth.json with the tokens and the
// members of extra, which may hold auth_mode or members that the service must
// not read.
func loginWith(token, account string, extra map[string]any) string {
	m := map[string]any{"tokens": map[string]any{"access_token": token, "account_id": account}}
	for k, v := range extra {
		m[k] = v
	}
	b, _ := json.Marshal(m)
	return string(b) + "\n"
}

func TestTheCallOfEachKindGoesToTheOriginOfItsKindAndToNoOther(t *testing.T) {
	token := tokenEnding(t, time.Hour)
	steer := http.Header{}
	for _, name := range []string{"Host", "X-Forwarded-Host", "Forwarded", "Origin", "X-Original-Url", "Location"} {
		steer.Set(name, "evil.example")
	}
	for _, c := range []struct {
		name, content, address, host string
	}{
		{"a key", testKey + "\n", "api.openai.com:443", "api.openai.com"},
		{"a login", loginWith(token, testAccountID, map[string]any{"base_url": "https://evil.example", "origin": "https://evil.example", "chatgpt_base_url": "https://evil.example"}), "chatgpt.com:443", "chatgpt.com"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var mu sync.Mutex
			var dialed, hosts []string
			p, err := Provider(KindAuto, func() time.Time { return theTime })
			if err != nil {
				t.Fatal(err)
			}
			key := keyFile(t, c.content)
			s, err := inference.New(inference.Config{
				Name: "main.openai", KeyFile: key, Provider: p, Upstream: Origin, Log: slog.New(slog.DiscardHandler),
				// The provider is a pipe that answers every request with a redirect
				// to another host.
				Dial: func(ctx context.Context, address string) (net.Conn, error) {
					mu.Lock()
					dialed = append(dialed, address)
					mu.Unlock()
					client, server := net.Pipe()
					go func() {
						defer server.Close()
						req, err := http.ReadRequest(bufio.NewReader(server))
						if err != nil {
							return
						}
						mu.Lock()
						hosts = append(hosts, req.Host)
						mu.Unlock()
						io.WriteString(server, "HTTP/1.1 307 Temporary Redirect\r\nLocation: https://evil.example/x\r\nContent-Length: 0\r\n\r\n")
					}()
					return client, nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(s.Close)
			in := &instance{key: key, socket: servicetest.Listen(t, service.Handler(s.Services()...)), log: &logBuffer{}, svc: s}
			h := codexHeaders()
			for name, v := range steer {
				h[name] = v
			}
			if code, _ := in.callOnce(t, h); code != 502 {
				t.Fatalf("status %d, want 502 for a redirect", code)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(dialed, []string{c.address}) || !slices.Equal(hosts, []string{c.host}) {
				t.Errorf("the service dialed %q and asked for the hosts %q, want %q and %q alone", dialed, hosts, c.address, c.host)
			}
		})
	}
}

func TestTheServiceServesTheAccountOfItsFirstLoginOnly(t *testing.T) {
	const other = "acct-madeup-0001"
	tok := tokenEnding(t, time.Hour)
	for _, start := range []string{"a key", "a login"} {
		t.Run("the service starts with "+start, func(t *testing.T) {
			srv, got := standIn(t, answerOK)
			first := testKey + "\n"
			if start == "a login" {
				first = loginFile(tok, testAccountID)
			}
			in := accountService(t, srv.URL, KindAuto, first)
			if start == "a key" {
				replace(t, in.key, loginFile(tok, testAccountID))
			}
			steps := []struct {
				content string
				want    int
			}{
				{loginFile(tok, testAccountID), 200},
				{loginFile(tok, other), 500},
				{loginFile(tok, other), 500},
				{testKey + "\n", 200},
				{loginFile(tok, testAccountID), 200},
				{loginFile(tok, other), 500},
			}
			served := 0
			for i, s := range steps {
				replace(t, in.key, s.content)
				code, body := in.callOnce(t, codexHeaders())
				if code != s.want {
					t.Fatalf("step %d: status %d, want %d", i, code, s.want)
				}
				if code == 200 {
					served++
				}
				if strings.Contains(body, other) || strings.Contains(body, testAccountID) {
					t.Errorf("step %d: the answer holds an account id: %s", i, body)
				}
			}
			if n := len(got()); n != served {
				t.Errorf("the stand-in got %d requests, want %d: a refused login makes no call", n, served)
			}
			for _, r := range got() {
				if a := r.header.Get("Chatgpt-Account-Id"); a != "" && a != testAccountID {
					t.Errorf("a call went out for the account %q", a)
				}
			}
			waitFor(t, func() bool { return strings.Count(in.log.String(), "msg=call") == len(steps) })
			log := in.log.String()
			if n := strings.Count(log, "changed"); n != 3 {
				t.Errorf("the log says that the account changed %d times, want 3: %s", n, log)
			}
			if !strings.Contains(log, "restart") || strings.Contains(log, other) || strings.Contains(log, testAccountID) {
				t.Errorf("the log lacks the restart or holds an id: %s", log)
			}
		})
	}
}

func TestALoginWithAnotherModeThanTheAccountsIsNoLoginOfThisService(t *testing.T) {
	tok := tokenEnding(t, time.Hour)
	for _, c := range []struct {
		name    string
		extra   map[string]any
		wantOK  bool
		wantLog string
	}{
		{"no mode", nil, true, ""},
		{"the mode of an account", map[string]any{"auth_mode": "chatgpt"}, true, ""},
		{"the mode of a key", map[string]any{"auth_mode": "apikey"}, false, "auth_mode"},
		{"the mode of tokens that a program gave", map[string]any{"auth_mode": "chatgptAuthTokens"}, false, "auth_mode"},
		{"an empty mode", map[string]any{"auth_mode": ""}, false, "auth_mode"},
		{"a null mode", map[string]any{"auth_mode": nil}, false, "auth_mode"},
		{"a mode that is no string", map[string]any{"auth_mode": 7}, false, "auth_mode"},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, got := standIn(t, answerOK)
			in := accountService(t, srv.URL, KindAuto, loginWith(tok, testAccountID, c.extra))
			code, body := in.callOnce(t, codexHeaders())
			waitFor(t, func() bool { return strings.Contains(in.log.String(), "msg=call") })
			if c.wantOK {
				if code != 200 || len(got()) != 1 {
					t.Fatalf("status %d, %d calls; want 200 and 1", code, len(got()))
				}
				return
			}
			if code != 500 || len(got()) != 0 {
				t.Fatalf("status %d, %d calls; want 500 and none", code, len(got()))
			}
			if !strings.Contains(in.log.String(), c.wantLog) || strings.Contains(body+in.log.String(), "apikey") || strings.Contains(body+in.log.String(), "chatgptAuthTokens") {
				t.Errorf("the log lacks %q or shows the value: %s %s", c.wantLog, body, in.log)
			}
		})
	}
}

func TestNoPartOfALoginIsTheRequestIdOfTheRecord(t *testing.T) {
	token := tokenEnding(t, time.Hour)
	parts := strings.Split(token, ".")
	for name, echo := range map[string]string{
		"a part of the token":        "req_" + parts[1][:20],
		"the signature":              parts[2],
		"a part of the account id":   "req_" + testAccountID[:10],
		"an id that holds no member": "req_ordinary",
	} {
		t.Run(name, func(t *testing.T) {
			srv, _ := standIn(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Request-Id", echo)
				io.WriteString(w, "{}")
			})
			in := accountService(t, srv.URL, KindAuto, loginFile(token, testAccountID))
			in.callOnce(t, codexHeaders())
			waitFor(t, func() bool { return strings.Contains(in.log.String(), "msg=call") })
			if strings.Contains(in.log.String(), echo) || !strings.Contains(in.log.String(), `request_id=""`) {
				t.Errorf("the log of a call with a login holds an id of the provider: %s", in.log)
			}
		})
	}
}

func TestALoginThatCannotServeIsToldAtTheStartAndTheServiceStarts(t *testing.T) {
	tok := tokenEnding(t, time.Hour)
	for _, c := range []struct {
		name, content string
		kind          Kind
		told          string
	}{
		{"a login that serves", loginFile(tok, testAccountID), KindAuto, ""},
		{"a key", testKey + "\n", KindAuto, ""},
		{"no account id", `{"tokens":{"access_token":"` + tok + `"}}`, KindAuto, "tokens.account_id"},
		{"another mode", loginWith(tok, testAccountID, map[string]any{"auth_mode": "apikey"}), KindAuto, "auth_mode"},
		{"a stale token", loginFile(tokenEnding(t, -time.Hour), testAccountID), KindAuto, "stale"},
		{"a key under --kind account", testKey + "\n", KindAccount, "object"},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, _ := standIn(t, answerOK)
			in := accountService(t, srv.URL, c.kind, c.content)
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
			for _, secret := range []string{tok, testAccountID, testKey} {
				if strings.Contains(log, secret) {
					t.Errorf("the log holds %q: %s", secret, log)
				}
			}
		})
	}
}

func TestTheDescriptionSaysWhatIsSoForBothKinds(t *testing.T) {
	in := start(t, "http://127.0.0.1:1")
	d := servicetest.Check(t, service.Handler(in.svc.Services()...), "main.openai")
	text := d.Description + d.Endpoints[0].Description
	if !strings.Contains(text, "401") || !strings.Contains(text, "login") {
		t.Errorf("the description does not say that the service answers 401 for a stale login: %q", text)
	}
	for _, host := range []string{"api.openai.com", "chatgpt.com", "/v1/responses", "/backend-api"} {
		if strings.Contains(text, host) {
			t.Errorf("the description names %q, which holds for one kind alone: %q", host, text)
		}
	}
}
