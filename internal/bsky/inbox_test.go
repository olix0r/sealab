package bsky

import (
	"bytes"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/internal/service"
	"tangled.org/olix0r.net/sealab/internal/service/servicetest"
)

func inboxHandler(s *Session) http.Handler {
	return service.Handler(NewAccount(AccountConfig{Name: "bsky.test", Session: s}))
}

func TestTheAccountDescriptionIsComplete(t *testing.T) {
	p := newPDS(t)
	d := servicetest.Check(t, inboxHandler(newTestSession(t, p, nil)), "bsky.test")
	if d.Protocol != AccountProtocol || !host.ValidProtocol(d.Protocol) {
		t.Errorf("the protocol is %q, want %q", d.Protocol, AccountProtocol)
	}
	var names []string
	for _, e := range d.Endpoints {
		names = append(names, e.Name)
	}
	if strings.Join(names, " ") != "Account Notifications WaitNotifications Feed Like Reply Post Follow Unfollow Labeler StarterPack" {
		t.Errorf("the endpoints are %v", names)
	}
	if n := len(p.requests()); n != 0 {
		t.Errorf("the description made %d requests", n)
	}
}

func TestAccountAnswersTheDIDAndTheHandle(t *testing.T) {
	p := newPDS(t)
	w := call(inboxHandler(newTestSession(t, p, nil)), "Account", `{}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"did":"did:plc:bot"`) || !strings.Contains(w.Body.String(), `"handle":"bot.example"`) {
		t.Errorf("%d %s", w.Code, w.Body.String())
	}
}

func TestAccountWithNoSessionIsUnavailable(t *testing.T) {
	w := call(inboxHandler(nil), "Account", `{}`)
	if w.Code != 503 || code(t, w) != service.Unavailable {
		t.Errorf("%d %s", w.Code, w.Body.String())
	}
}

func TestNotificationsSendItsPathAndItsParameters(t *testing.T) {
	p := newPDS(t)
	var path, rawQuery, method string
	p.other = func(w http.ResponseWriter, r *http.Request) {
		path, rawQuery, method = r.URL.Path, r.URL.RawQuery, r.Method
		w.Write([]byte("{\n \"notifications\": [], \"n\": 2.50}"))
	}
	h := inboxHandler(newTestSession(t, p, nil))
	for body, want := range map[string]string{`{"limit":5,"cursor":"c 1"}`: "cursor=c+1&limit=5", `{}`: ""} {
		w := call(h, "Notifications", body)
		if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"notifications":[],"n":2.50}` {
			t.Fatalf("%s: %d %s", body, w.Code, w.Body.String())
		}
		if method != "GET" || path != "/xrpc/app.bsky.notification.listNotifications" || rawQuery != want {
			t.Errorf("%s: sent %s %s?%s", body, method, path, rawQuery)
		}
	}
}

func TestNotificationsWithALimitOutOfRangeMakeNoCall(t *testing.T) {
	p := newPDS(t)
	h := inboxHandler(newTestSession(t, p, nil))
	for _, body := range []string{`{"limit":0}`, `{"limit":101}`} {
		if w := call(h, "Notifications", body); w.Code != 400 || code(t, w) != service.InvalidArgument {
			t.Errorf("%s: %d %s", body, w.Code, w.Body.String())
		}
	}
	if n := len(p.requests()); n != 0 {
		t.Errorf("the server got %d requests", n)
	}
}

func TestNotificationsMapTheFailuresAsReadDoes(t *testing.T) {
	for _, c := range []struct {
		name   string
		status int
		body   string
		code   string
		http   int
	}{
		{"400", 400, `{"error":"InvalidRequest","message":"bad cursor"}`, service.NotFound, 404},
		{"500", 500, ``, service.Unavailable, 503},
		{"array", 200, `[]`, service.Internal, 500},
		{"large", 200, `{"x":"` + strings.Repeat("a", maxAnswer) + `"}`, service.Internal, 500},
	} {
		p := newPDS(t)
		p.other = func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(c.status); w.Write([]byte(c.body)) }
		w := call(inboxHandler(newTestSession(t, p, nil)), "Notifications", `{}`)
		if w.Code != c.http || code(t, w) != c.code {
			t.Errorf("%s: %d %.200s", c.name, w.Code, w.Body.String())
		}
		if c.status == 400 && (!strings.Contains(w.Body.String(), "InvalidRequest") || !strings.Contains(w.Body.String(), "the server refused")) {
			t.Errorf("the 400 does not quote the server: %s", w.Body.String())
		}
	}
}

// TestNoSecretReachesALogOrAnAnswer runs the whole life of a session: a
// sign-in, calls, an expiry with a refused refresh and a second sign-in, and
// a refused sign-in. Neither the log nor an answer holds the password or a
// token.
func TestNoSecretReachesALogOrAnAnswer(t *testing.T) {
	p := newPDS(t)
	var logs bytes.Buffer
	s := newTestSession(t, p, slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	h := inboxHandler(s)
	var answers []string
	record := func(endpoint, body string) {
		answers = append(answers, call(h, endpoint, body).Body.String())
	}
	record("Account", `{}`)
	record("Notifications", `{}`)
	p.expire()
	p.refreshOK = false
	record("Notifications", `{}`)
	// A refused sign-in, after the hold.
	p.expire()
	p.mu.Lock()
	p.signInCode = 401
	p.mu.Unlock()
	record("Notifications", `{}`)
	s.failedAt = s.failedAt.Add(-time.Hour)
	record("Notifications", `{}`)
	if p.signIns != 2 || p.refreshes < 1 {
		t.Fatalf("the test did not run its life: %d sign-ins, %d refreshes", p.signIns, p.refreshes)
	}
	secrets := []string{testPassword}
	for _, tok := range []string{"access-s1", "refresh-s1", "access-s2", "refresh-s2"} {
		secrets = append(secrets, tok)
	}
	all := logs.String() + strings.Join(answers, "\n")
	for _, secret := range secrets {
		if strings.Contains(all, secret) {
			t.Errorf("the log or an answer holds %q", secret)
		}
	}
	if !strings.Contains(logs.String(), "did:plc:bot") {
		t.Errorf("the log does not name the sign-in: %s", logs.String())
	}
}
