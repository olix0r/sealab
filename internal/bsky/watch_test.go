package bsky

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"tangled.org/olix0r.net/sealab/internal/service"
	"tangled.org/olix0r.net/sealab/internal/service/servicetest"
)

// list is an upstream that a test changes. It counts the polls.
type list struct {
	mu     sync.Mutex
	digest string
	err    error
	polls  []time.Time
}

func (l *list) poll() (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.polls = append(l.polls, time.Now())
	return l.digest, l.err
}

func (l *list) set(digest string, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.digest, l.err = digest, err
}

// times returns when each poll came.
func (l *list) times() []time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.polls)
}

func (l *list) count() int { return len(l.times()) }

type waited struct {
	waitNotificationsAnswer
	err  error
	took time.Duration
}

func waitOn(ctx context.Context, w *watch, cursor string, d time.Duration) <-chan waited {
	got := make(chan waited, 1)
	start := time.Now()
	go func() {
		a, err := w.wait(ctx, cursor, d)
		got <- waited{a, err, time.Since(start)}
	}()
	return got
}

func TestAWaitAnswersWithinOnePollOfAChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := &list{digest: "a"}
		w := newWatch(l.poll)
		first := <-waitOn(t.Context(), w, "", time.Minute)
		if first.err != nil || !first.Changed || first.Cursor != "a" || first.took != 0 {
			t.Fatalf("the first call gave %+v", first)
		}
		got := waitOn(t.Context(), w, "a", time.Minute)
		time.Sleep(22 * time.Second)
		l.set("b", nil)
		if g := <-got; g.err != nil || !g.Changed || g.Cursor != "b" || g.took > 22*time.Second+pollEvery {
			t.Errorf("after the change the call gave %+v", g)
		}
		time.Sleep(pollEvery)
	})
}

func TestAWaitWithNoChangeAnswersWhenItsTimePassed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := &list{digest: "a"}
		if g := <-waitOn(t.Context(), newWatch(l.poll), "a", 12*time.Second); g.err != nil || g.Changed || g.Cursor != "a" || g.took != 12*time.Second {
			t.Errorf("the call gave %+v", g)
		}
		time.Sleep(pollEvery)
	})
}

// A cursor of an earlier process of the service still tells a change, because
// the service keeps nothing for a caller.
func TestAWaitTellsAChangeThatCameWhenNobodyWaited(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		if g := <-waitOn(t.Context(), newWatch((&list{digest: "b"}).poll), "a", time.Minute); g.err != nil || !g.Changed || g.Cursor != "b" || g.took != 0 {
			t.Errorf("the call gave %+v", g)
		}
		time.Sleep(pollEvery)
	})
}

func TestOnePollServesEveryWaiterAndNobodyWaitingMeansNoPoll(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := &list{digest: "a"}
		w := newWatch(l.poll)
		var calls []<-chan waited
		for range maxWaiters {
			calls = append(calls, waitOn(t.Context(), w, "a", time.Minute))
		}
		synctest.Wait()
		if g := <-waitOn(t.Context(), w, "a", time.Minute); !isUnavailable(g.err) || g.took != 0 {
			t.Errorf("one waiter too many got %+v", g)
		}
		for _, c := range calls {
			if g := <-c; g.err != nil || g.Changed {
				t.Errorf("a waiter got %+v", g)
			}
		}
		want := int(time.Minute/pollEvery) + 1
		if n := l.count(); n < want-1 || n > want {
			t.Errorf("%d waiters of a minute made %d polls, want about %d", maxWaiters, n, want)
		}
		before := l.count()
		time.Sleep(time.Hour)
		if n := l.count(); n != before {
			t.Errorf("with nobody waiting the service polled %d times", n-before)
		}
		<-waitOn(t.Context(), w, "a", time.Second) // and the next waiter starts the polls again
		if n := l.count(); n != before+1 {
			t.Errorf("a new waiter made %d polls, want 1", n-before)
		}
		time.Sleep(pollEvery)
	})
}

// Callers that come and go must not make the service poll faster.
func TestThePollsKeepTheirRateAcrossShortCalls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := &list{digest: "a"}
		w := newWatch(l.poll)
		for range 100 {
			ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
			<-waitOn(ctx, w, "a", time.Minute)
			cancel()
		}
		polls := l.times()
		for i := 1; i < len(polls); i++ {
			if d := polls[i].Sub(polls[i-1]); d < pollEvery {
				t.Fatalf("two polls were %v apart", d)
			}
		}
		if n := l.count(); n < 5 {
			t.Errorf("the service made %d polls in 30 seconds", n)
		}
		time.Sleep(pollEvery)
	})
}

func TestAPollThatFailsAnswersTheWaitersAndSlowsThePolls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := &list{digest: "a"}
		w := newWatch(l.poll)
		<-waitOn(t.Context(), w, "", time.Minute)
		l.set("", service.Errorf(service.Unavailable, "the server answered with the status 429"))
		one, two := waitOn(t.Context(), w, "a", time.Minute), waitOn(t.Context(), w, "a", time.Minute)
		for _, c := range []<-chan waited{one, two} {
			if g := <-c; !isUnavailable(g.err) || g.took > pollEvery {
				t.Errorf("a waiter got %+v", g)
			}
		}
		// A call that ends before the next poll must not say that nothing changed.
		if g := <-waitOn(t.Context(), w, "a", time.Second); !isUnavailable(g.err) || g.took != time.Second {
			t.Errorf("a call after the failure got %+v", g)
		}
		l.set("b", nil)
		if g := <-waitOn(t.Context(), w, "a", time.Minute); g.err != nil || !g.Changed || g.Cursor != "b" {
			t.Errorf("after the failure a call got %+v", g)
		}
		if polls := l.times(); polls[2].Sub(polls[1]) != pollAfterFailure {
			t.Errorf("the polls came at %v", polls)
		}
		time.Sleep(pollEvery)
	})
}

// What an old poll gave says nothing of now: neither its error nor its digest
// reaches a call that comes after a time with no waiter.
func TestAResultDoesNotOutliveTheWaiters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := &list{err: service.Errorf(service.Unavailable, "the server answered with the status 429")}
		var slow atomic.Int64
		w := newWatch(func() (string, error) {
			time.Sleep(time.Duration(slow.Load()))
			return l.poll()
		})
		if g := <-waitOn(t.Context(), w, "", time.Minute); !isUnavailable(g.err) {
			t.Fatalf("the first call got %+v", g)
		}
		time.Sleep(3 * time.Hour)
		l.set("a", nil)
		slow.Store(int64(20 * time.Second))
		if g := <-waitOn(t.Context(), w, "", 5*time.Second); g.err != nil || g.Changed || g.Cursor != "" {
			t.Errorf("before the end of the first new poll a call got %+v", g)
		}
		time.Sleep(3 * time.Hour)
		slow.Store(0)
		<-waitOn(t.Context(), w, "", time.Minute)
		time.Sleep(3 * time.Hour)
		l.set("b", nil)
		if g := <-waitOn(t.Context(), w, "", time.Minute); g.err != nil || g.Cursor != "b" {
			t.Errorf("a call with no cursor got %+v", g)
		}
		time.Sleep(pollEvery)
	})
}

func TestWaitNotificationsReadsTheFirstPageOfTheAccount(t *testing.T) {
	p := newPDS(t)
	var mu sync.Mutex
	page, query := `{"notifications":[{"uri":"at://b"},{"uri":"at://a"}]}`, ""
	p.other = func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		query = r.URL.Path + "?" + r.URL.RawQuery
		w.Write([]byte(page))
	}
	ask := func(cursor string) (a waitNotificationsAnswer) {
		t.Helper()
		// A handler of its own for each call polls at once.
		w := call(inboxHandler(newTestSession(t, p, nil)), "WaitNotifications", `{"cursor":"`+cursor+`","timeout_seconds":1}`)
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &a) != nil {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
		return a
	}
	set := func(s string) { mu.Lock(); page = s; mu.Unlock() }
	sent := func() string {
		mu.Lock()
		defer mu.Unlock()
		return query
	}
	first := ask("")
	if !first.Changed || first.Cursor == "" || strings.Contains(first.Cursor, "at://") || sent() != "/xrpc/app.bsky.notification.listNotifications?limit=50" {
		t.Fatalf("the first call gave %+v of %s", first, sent())
	}
	set(`{"cursor":"x","notifications":[{"uri":"at://a","isRead":true},{"uri":"at://b"}]}`)
	if a := ask(first.Cursor); a.Changed {
		t.Errorf("the same notifications in another order, one of them read, are a change: %+v", a)
	}
	set(`{"notifications":[{"uri":"at://a"},{"uri":"at://new"},{"uri":"at://b"}]}`)
	second := ask(first.Cursor)
	if !second.Changed || second.Cursor == first.Cursor {
		t.Errorf("a new notification below the first is no change: %+v", second)
	}
	set(`{"notifications":[]}`)
	if a := ask(""); !a.Changed || a.Cursor == "" {
		t.Errorf("an account with no notification gave %+v", a)
	}
}

func TestWaitNotificationsRefusesAndMapsTheFailures(t *testing.T) {
	p := newPDS(t)
	h := inboxHandler(newTestSession(t, p, nil))
	for _, body := range []string{`{}`, `{"timeout_seconds":0}`, `{"timeout_seconds":61}`, `{"timeout_seconds":1.5}`} {
		if w := call(h, "WaitNotifications", body); w.Code != 400 || code(t, w) != service.InvalidArgument {
			t.Errorf("%s: %d %s", body, w.Code, w.Body.String())
		}
	}
	if n := len(p.requests()); n != 0 {
		t.Errorf("the server got %d requests", n)
	}
	if w := call(inboxHandler(nil), "WaitNotifications", `{"timeout_seconds":1}`); w.Code != 503 {
		t.Errorf("with no session: %d %s", w.Code, w.Body.String())
	}
	for _, body := range []string{`{"x":1}`, `{"notifications":[{"uri":""}]}`, `{"notifications":[1]}`, `[]`} {
		p := newPDS(t)
		p.other = func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(body)) }
		if w := call(inboxHandler(newTestSession(t, p, nil)), "WaitNotifications", `{"timeout_seconds":1}`); w.Code != 500 || code(t, w) != service.Internal {
			t.Errorf("%s: %d %s", body, w.Code, w.Body.String())
		}
	}
	p = newPDS(t)
	p.other = func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(429) }
	wantFacts(t, "429", accountServe(inboxHandler(newTestSession(t, p, nil)), "WaitNotifications", `{"timeout_seconds":1}`), "upstream.status_code=429", "error.type=upstream")
}

// A stop of the service answers each waiter at once, and it is no error.
func TestAStopOfTheServiceAnswersAWaiter(t *testing.T) {
	p := newPDS(t)
	p.other = func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"notifications":[{"uri":"at://a"}]}`))
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	h := inboxHandler(newTestSession(t, p, nil))
	var calls atomic.Int32
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 2 {
			stop() // during the second call, which waits
		}
		h.ServeHTTP(w, r)
	})}
	sock := filepath.Join(t.TempDir(), "s")
	done := make(chan error, 1)
	go func() { done <- service.ServeUnix(ctx, sock, srv) }()
	c := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		for {
			conn, err := (&net.Dialer{}).DialContext(ctx, "unix", sock)
			if err == nil || ctx.Err() != nil {
				return conn, err
			}
			time.Sleep(10 * time.Millisecond)
		}
	}}}
	ask := func(cursor string) (a waitNotificationsAnswer) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
		defer cancel()
		r := servicetest.NewRequest("/", "POST", "/bsky.test/WaitNotifications", `{"cursor":"`+cursor+`","timeout_seconds":60}`).WithContext(ctx)
		r.RequestURI = ""
		resp, err := c.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if err := json.NewDecoder(resp.Body).Decode(&a); err != nil || resp.StatusCode != 200 {
			t.Fatalf("%d %v", resp.StatusCode, err)
		}
		return a
	}
	first := ask("")
	if !first.Changed || first.Cursor == "" {
		t.Fatalf("the first call gave %+v", first)
	}
	if a := ask(first.Cursor); a.Changed || a.Cursor != first.Cursor {
		t.Errorf("at the stop the waiter got %+v", a)
	}
	if err := <-done; err != nil {
		t.Errorf("ServeUnix: %v", err)
	}
}
