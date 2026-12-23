package bsky

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/service"
	"tangled.org/olix0r.net/sealab/internal/service/servicetest"
)

// factsOf reads the facts of an answer as "key=value" words.
func factsOf(t *testing.T, w *httptest.ResponseRecorder) []string {
	t.Helper()
	facts, err := service.ReadFacts(w.Result().Trailer)
	if err != nil {
		t.Fatalf("the facts of %d %q: %v", w.Code, w.Body.String(), err)
	}
	var got []string
	for _, f := range facts {
		got = append(got, f.Key+"="+f.Value)
	}
	return got
}

func wantFacts(t *testing.T, name string, w *httptest.ResponseRecorder, want ...string) {
	t.Helper()
	got := factsOf(t, w)
	if !slices.Equal(got, want) {
		t.Errorf("%s: facts %v, want %v", name, got, want)
	}
	for _, g := range got {
		if strings.Contains(g, "did:") || strings.Contains(g, "at:") || strings.Contains(g, "bsky") || strings.Contains(g, "example") {
			t.Errorf("%s: the fact %q names a person or a post", name, g)
		}
	}
}

func status(n int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(n)
		w.Write([]byte(`{"error":"X","message":"m"}`))
	}
}

const threadIn = `{"uri":"` + postA + `"}`

func TestThreadStatesTheStatusAndTheCause(t *testing.T) {
	cases := []struct {
		name string
		h    http.HandlerFunc
		body string
		want []string
	}{
		{"200", ok(`{"thread":{}}`), threadIn, []string{"upstream.status_code=200"}},
		{"400", status(400), threadIn, []string{"upstream.status_code=400"}},
		{"500", status(500), threadIn, []string{"upstream.status_code=500", "error.type=upstream"}},
		{"parentHeight 33", ok(`{}`), `{"uri":"` + postA + `","parentHeight":33}`, nil},
	}
	for _, c := range cases {
		a := newAppView(t, c.h)
		w := call(handlerFor(t, a.srv.URL), "Thread", c.body)
		wantFacts(t, c.name, w, c.want...)
	}
	w := call(handlerFor(t, "http://127.0.0.1:1"), "Thread", threadIn)
	wantFacts(t, "refused", w, "error.type=upstream")
	a := newAppView(t, short)
	wantFacts(t, "cut short", call(handlerFor(t, a.srv.URL), "Thread", threadIn), "upstream.status_code=200", "error.type=upstream")
}

// short declares more bytes than it writes, so the reader of the body fails.
func short(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", "100")
	w.Write([]byte("{"))
}

func TestImageStatesTheStatusAndTheCause(t *testing.T) {
	in := `{"did":"did:plc:abcdefghijklmnopqrstuvwx","cid":"bafkreiabcdefgh"}`
	for _, c := range []struct {
		name string
		n    int
		want []string
	}{
		{"404", 404, []string{"upstream.status_code=404"}},
		{"503", 503, []string{"upstream.status_code=503", "error.type=upstream"}},
	} {
		a := newAppView(t, status(c.n))
		wantFacts(t, c.name, call(handlerFor(t, a.srv.URL), "Image", in), c.want...)
	}
	wantFacts(t, "refused", call(handlerFor(t, "http://127.0.0.1:1"), "Image", in), "error.type=upstream")
	a := newAppView(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Content-Length", "100")
		w.Write([]byte("x"))
	})
	wantFacts(t, "cut short", call(handlerFor(t, a.srv.URL), "Image", in), "upstream.status_code=200", "error.type=upstream")
}

func accountServe(h http.Handler, endpoint, body string) *httptest.ResponseRecorder {
	return servicetest.Serve(h, "/simbot/bot", "POST", "/bsky.test/"+endpoint, body)
}

func TestLikeStatesTheStatusAndTheCause(t *testing.T) {
	t.Run("200", func(t *testing.T) {
		p := newPDS(t)
		var last []byte
		created(p, &last)
		h, _ := actHandler(newTestSession(t, p, nil), nil, 5, 5)
		wantFacts(t, "200", accountServe(h, "Like", likeIn), "upstream.status_code=200")
	})
	t.Run("bound", func(t *testing.T) {
		p := newPDS(t)
		h, _ := actHandler(newTestSession(t, p, nil), nil, 0, 0)
		wantFacts(t, "bound", accountServe(h, "Like", likeIn), "error.type=bound")
	})
	t.Run("sign-in refused, then the hold", func(t *testing.T) {
		p := newPDS(t)
		p.signInCode = 401
		h, _ := actHandler(newTestSession(t, p, nil), nil, 5, 5)
		wantFacts(t, "401", accountServe(h, "Like", likeIn), "upstream.status_code=401", "error.type=sign-in")
		wantFacts(t, "hold", accountServe(h, "Like", likeIn), "error.type=sign-in")
	})
	t.Run("500", func(t *testing.T) {
		p := newPDS(t)
		p.other = func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }
		h, _ := actHandler(newTestSession(t, p, nil), nil, 5, 5)
		wantFacts(t, "500", accountServe(h, "Like", likeIn), "upstream.status_code=500", "error.type=upstream")
	})
	t.Run("expired token, then 200", func(t *testing.T) {
		p := newPDS(t)
		var last []byte
		created(p, &last)
		h, _ := actHandler(newTestSession(t, p, nil), nil, 5, 5)
		accountServe(h, "Like", likeIn)
		p.expire()
		wantFacts(t, "retry", accountServe(h, "Like", likeIn), "upstream.status_code=200")
	})
}

func TestLikeStatesTheCauseOfASessionThatFails(t *testing.T) {
	likeWith := func(t *testing.T, c SessionConfig) *httptest.ResponseRecorder {
		h, _ := actHandler(NewSession(c), nil, 5, 5)
		return accountServe(h, "Like", likeIn)
	}
	config := func(t *testing.T, origin string) SessionConfig {
		u, err := ParseOrigin(origin)
		if err != nil {
			t.Fatal(err)
		}
		return SessionConfig{Origin: u, Account: "bot.example", KeyFile: keyFileOf(t, testPassword+"\n"), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	}
	t.Run("no key file", func(t *testing.T) {
		c := config(t, newPDS(t).srv.URL)
		c.KeyFile = filepath.Join(t.TempDir(), "missing")
		wantFacts(t, "key", likeWith(t, c), "error.type=sign-in")
	})
	t.Run("sign-in not answered", func(t *testing.T) {
		wantFacts(t, "refused", likeWith(t, config(t, "http://127.0.0.1:1")), "error.type=upstream")
	})
	t.Run("sign-in answer lacks a member", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"refreshJwt":"r","did":"d","handle":"h"}`))
		}))
		t.Cleanup(srv.Close)
		wantFacts(t, "member", likeWith(t, config(t, srv.URL)), "upstream.status_code=200", "error.type=sign-in")
	})
	t.Run("send fails after a sign-in", func(t *testing.T) {
		p := newPDS(t)
		p.other = func(w http.ResponseWriter, r *http.Request) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			conn.Close()
		}
		wantFacts(t, "hijack", likeWith(t, config(t, p.srv.URL)), "error.type=upstream")
	})
}

func TestNotificationsStatesTheStatus(t *testing.T) {
	p := newPDS(t)
	h := inboxHandler(newTestSession(t, p, nil))
	wantFacts(t, "200", accountServe(h, "Notifications", `{}`), "upstream.status_code=200")
}
