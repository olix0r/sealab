package bsky

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/service"
	"tangled.org/olix0r.net/sealab/internal/service/servicetest"
)

// fakeClock is a clock that a test moves.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock() *fakeClock { return &fakeClock{now: time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// lockedBuffer is a log that a service writes in goroutines of its own.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// waitingService serves the read service on the stand-in a for the AppView and
// for the image host, with a fake clock and a log.
func waitingService(t *testing.T, a *appview) (http.Handler, *fakeClock, *lockedBuffer) {
	t.Helper()
	u, err := ParseOrigin(a.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	clock, log := newClock(), &lockedBuffer{}
	h := service.Handler(New(Config{Name: "bsky.test", Origin: u, ImageOrigin: u, Clock: clock.Now, Log: slog.New(slog.NewTextHandler(log, nil))}))
	return h, clock, log
}

func answering(statuses *[]int, headers map[string]string) http.HandlerFunc {
	var mu sync.Mutex
	return func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		s := 200
		if len(*statuses) > 0 {
			s, *statuses = (*statuses)[0], (*statuses)[1:]
		}
		mu.Unlock()
		for k, v := range headers {
			w.Header().Set(k, v)
		}
		if w.Header().Get("Content-Type") == "" {
			w.Header().Set("Content-Type", "application/json")
		}
		w.WriteHeader(s)
		w.Write([]byte(`{}`))
	}
}

func callAs(h http.Handler, scope, endpoint, body string) *httptest.ResponseRecorder {
	return servicetest.Serve(h, scope, "POST", "/bsky.test/"+endpoint, body)
}

func TestAnAnswerOf429MakesTheServiceWaitForEveryEndpointAndEveryRealm(t *testing.T) {
	for _, c := range []struct {
		name    string
		status  int
		headers map[string]string
		seconds int
	}{
		{"429 with no header", 429, nil, 60},
		{"429 with seconds", 429, map[string]string{"Retry-After": "5"}, 5},
		{"429 with a date", 429, map[string]string{"Retry-After": newClock().Now().Add(30 * time.Second).UTC().Format(http.TimeFormat)}, 30},
		{"429 with text", 429, map[string]string{"Retry-After": "soon"}, 60},
		{"429 with a negative number", 429, map[string]string{"Retry-After": "-5"}, 60},
		{"429 with a number above 15 minutes", 429, map[string]string{"Retry-After": "99999"}, 900},
		{"429 with a date above 15 minutes", 429, map[string]string{"Retry-After": newClock().Now().Add(24 * time.Hour).UTC().Format(http.TimeFormat)}, 900},
		{"503 with seconds", 503, map[string]string{"Retry-After": "7"}, 7},
		{"503 with no header", 503, nil, 0},
		{"429 with zero seconds", 429, map[string]string{"Retry-After": "0"}, 0},
		{"429 with a date that has passed", 429, map[string]string{"Retry-After": newClock().Now().Add(-time.Hour).UTC().Format(http.TimeFormat)}, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			statuses := []int{c.status}
			a := newAppView(t, answering(&statuses, c.headers))
			h, clock, log := waitingService(t, a)
			first := callAs(h, "/a", "Profile", `{"actor":"x"}`)
			if first.Code != 503 || code(t, first) != service.Unavailable {
				t.Fatalf("the first call: %d %s", first.Code, first.Body.String())
			}
			if c.seconds == 0 {
				// A 503 with no Retry-After, and a Retry-After with no time left, are a failure of one call and no wait.
				if w := callAs(h, "/a", "Profile", `{"actor":"x"}`); w.Code != 200 || len(a.calls()) != 2 {
					t.Errorf("a 503 with no Retry-After made the service wait: %d, %d calls", w.Code, len(a.calls()))
				}
				if strings.Contains(log.String(), "wait") {
					t.Errorf("the log says that a wait begins: %s", log.String())
				}
				return
			}
			for _, w := range []struct{ scope, endpoint, body string }{
				{"/a", "Profile", `{"actor":"x"}`}, {"/b", "Thread", `{"uri":"at://x"}`}, {"/a", "Follows", `{"actor":"x"}`},
				{"/c/d", "Search", `{"q":"x"}`}, {"/", "Profiles", `{"actors":["x"]}`},
			} {
				got := callAs(h, w.scope, w.endpoint, w.body)
				var e service.Error
				service.Decode(got.Body.Bytes(), &e)
				if got.Code != 503 || e.Code != service.Unavailable || !strings.Contains(e.Message, "Bluesky asked the service to wait") || !strings.Contains(e.Message, strconv.Itoa(c.seconds)+" seconds") {
					t.Errorf("%s %s: %d %v, want a refusal that says %d seconds", w.scope, w.endpoint, got.Code, e, c.seconds)
				}
				wantFacts(t, w.endpoint, got, "error.type=upstream")
			}
			if n := len(a.calls()); n != 1 {
				t.Errorf("the AppView got %d calls, want the one that it refused", n)
			}
			lines := strings.Count(log.String(), "\n")
			if lines != 1 || !strings.Contains(log.String(), "wait") || !strings.Contains(log.String(), "seconds="+strconv.Itoa(c.seconds)) {
				t.Errorf("the log has %d lines: %s", lines, log.String())
			}
			if strings.Contains(log.String(), "did:") || strings.Contains(log.String(), "at://") {
				t.Errorf("the log names an account or a post: %s", log.String())
			}
			// "About" how many seconds more: the message follows the clock.
			clock.add(time.Duration(c.seconds-10) * time.Second)
			if c.seconds > 10 {
				got := callAs(h, "/a", "Profile", `{"actor":"x"}`)
				if !strings.Contains(got.Body.String(), "10 seconds") && !strings.Contains(got.Body.String(), "11 seconds") {
					t.Errorf("the message after the clock moved: %s", got.Body.String())
				}
			}
			clock.add(11 * time.Second)
			if w := callAs(h, "/a", "Profile", `{"actor":"x"}`); w.Code != 200 {
				t.Errorf("after the wait: %d %s", w.Code, w.Body.String())
			}
		})
	}
}

func TestTheFirstCallThatAsksForTheWaitStatesTheStatusAndTheCause(t *testing.T) {
	statuses := []int{429}
	a := newAppView(t, answering(&statuses, nil))
	h, _, _ := waitingService(t, a)
	w := callAs(h, "/", "Profile", `{"actor":"x"}`)
	wantFacts(t, "429", w, "upstream.status_code=429", "error.type=upstream")
	if !strings.Contains(w.Body.String(), "Bluesky asked the service to wait") {
		t.Errorf("the message of the first call: %s", w.Body.String())
	}
}

func TestTheImageHostHasItsOwnWait(t *testing.T) {
	appStatuses, imgStatuses := []int{}, []int{429}
	app := newAppView(t, answering(&appStatuses, nil))
	img := newAppView(t, answering(&imgStatuses, map[string]string{"Content-Type": "image/jpeg"}))
	ao, _ := ParseOrigin(app.srv.URL)
	imo, _ := ParseOrigin(img.srv.URL)
	clock, log := newClock(), &lockedBuffer{}
	h := service.Handler(New(Config{Name: "bsky.test", Origin: ao, ImageOrigin: imo, Clock: clock.Now, Log: slog.New(slog.NewTextHandler(log, nil))}))
	in := `{"did":"did:plc:aaaaaaaaaaaaaaaaaaaaaaaa","cid":"bafkreiabcdefgh"}`
	if w := callAs(h, "/", "Image", in); w.Code != 503 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if w := callAs(h, "/", "Image", in); !strings.Contains(w.Body.String(), "Bluesky asked the service to wait") || len(img.calls()) != 1 {
		t.Errorf("the second call of Image: %s, %d calls", w.Body.String(), len(img.calls()))
	}
	if w := callAs(h, "/", "Profile", `{"actor":"x"}`); w.Code != 200 {
		t.Errorf("the wait of the image host holds the AppView: %d %s", w.Code, w.Body.String())
	}
	// And the other way round: a wait of the AppView does not hold the image host.
	appStatuses = append(appStatuses, 429)
	if w := callAs(h, "/", "Profile", `{"actor":"x"}`); w.Code != 503 {
		t.Fatalf("%d", w.Code)
	}
	clock.add(61 * time.Second)
	imgStatuses = append(imgStatuses, 429)
	before := len(img.calls())
	callAs(h, "/", "Profile", `{"actor":"x"}`)
	if w := callAs(h, "/", "Image", in); len(img.calls()) != before+1 || !strings.Contains(w.Body.String(), "Bluesky asked") {
		t.Errorf("the image host got %d calls after %d: %s", len(img.calls()), before, w.Body.String())
	}
}

func TestAWaitIsNotShortenedByAnEarlierEnd(t *testing.T) {
	statuses := []int{429}
	a := newAppView(t, answering(&statuses, map[string]string{"Retry-After": "100"}))
	h, clock, log := waitingService(t, a)
	callAs(h, "/", "Profile", `{"actor":"x"}`)
	clock.add(40 * time.Second)
	got := callAs(h, "/", "Profile", `{"actor":"x"}`)
	if !strings.Contains(got.Body.String(), "60 seconds") {
		t.Errorf("the message 40 seconds into a wait of 100: %s", got.Body.String())
	}
	if strings.Count(log.String(), "\n") != 1 {
		t.Errorf("a refused call logged: %s", log.String())
	}
}
