package bsky

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"tangled.org/olix0r.net/sealab/internal/service"
	"tangled.org/olix0r.net/sealab/internal/service/servicetest"
)

const profileQuery = "network.bsky.jetstream.subscribeEvents"

func TestChangesIsDescribedAsAStream(t *testing.T) {
	d := servicetest.Check(t, handlerFor(t, "http://127.0.0.1:1"), "bsky.test")
	for _, e := range d.Endpoints {
		if e.Name == "Changes" {
			for _, want := range []string{"application/x-ndjson", "cursor", "gone", "Jetstream", "invalid_argument", "unavailable", "16", "4"} {
				if !strings.Contains(e.Description, want) {
					t.Errorf("the description of Changes lacks %q", want)
				}
			}
			return
		}
	}
	t.Error("the service has no Changes")
}

func TestChangesRefusesABadBodyAndDialsNothing(t *testing.T) {
	j := newJetstream(t, sends())
	sock := streamOf(t, j)
	for _, body := range []string{
		`{"cursor":""}`, `{"cursor":"0"}`, `{"cursor":"abc"}`, `{"cursor":"-5"}`, `{"cursor":"+5"}`, `{"cursor":" 5"}`, `{"cursor":"5.0"}`,
		`{"cursor":"1000000000000000"}`, `{"cursor":"99999999999999999999999"}`, `{"cursor":5}`, `{"cursor":null}`,
		`{"cursor":"5","extra":1}`, `[]`, `x`,
	} {
		status, e := errorOf(t, changes(t, sock, "/", body))
		if status != 400 || e.Code != service.InvalidArgument {
			t.Errorf("%s: %d %v", body, status, e)
		}
	}
	if n := len(j.queries()); n != 0 {
		t.Errorf("Jetstream got %d connections", n)
	}
}

func TestChangesAsksForProfilesAndPassesTheCursor(t *testing.T) {
	j := newJetstream(t, sends(commit(30, didA, "create", `{}`)))
	sock := streamOf(t, j)
	for _, c := range []struct{ body, cursor string }{
		{`{}`, ""}, {``, ""}, {`{"cursor":"28881193559"}`, "28881193559"}, {`{"cursor":"999999999999999"}`, "999999999999999"},
	} {
		n := len(j.queries())
		resp := changes(t, sock, "/", c.body)
		linesOf(t, resp).change()
		resp.Body.Close()
		q := j.queries()[n]
		if q.Get("kinds") != "commit" || q.Get("collections") != "app.bsky.actor.profile" || q.Get("cursor") != c.cursor || len(q) != map[bool]int{true: 2, false: 3}[c.cursor == ""] {
			t.Errorf("%q: Jetstream got the query %v, want kinds, collections and cursor %q alone", c.body, q, c.cursor)
		}
	}
}

func TestChangesGivesEachChangeWithTheCursorThatContinuesAfterIt(t *testing.T) {
	rec := `{"$type":"app.bsky.actor.profile","displayName":"A <b> & é","description":"x"}`
	j := newJetstream(t, sends(commit(41, didA, "create", rec), commit(42, didB, "update", `{"displayName":"B"}`), commit(43, didA, "delete", ``)))
	l := linesOf(t, changes(t, streamOf(t, j), "/", `{}`))
	a, b, c := l.change(), l.change(), l.change()
	if a.Change.DID != didA || a.Change.Operation != "create" || a.Change.Time != "2026-12-16T22:21:31.162537Z" || a.Cursor != "42" {
		t.Errorf("first: %+v", a)
	}
	if string(a.Change.Record) != rec {
		t.Errorf("the record is %s, want it as it came: %s", a.Change.Record, rec)
	}
	if b.Change.DID != didB || b.Change.Operation != "update" || b.Cursor != "43" {
		t.Errorf("second: %+v", b)
	}
	if c.Change.Operation != "delete" || c.Change.Record != nil || c.Cursor != "44" {
		t.Errorf("third: %+v", c)
	}
}

func TestChangesFromTheCursorOfALineDoesNotRepeatTheChange(t *testing.T) {
	// Jetstream's cursor is inclusive: the event of that number comes again.
	j := newJetstream(t, func(ctx context.Context, c *websocket.Conn, q url.Values) {
		from := int64(1)
		if q.Get("cursor") != "" {
			from = mustInt(t, q.Get("cursor"))
		}
		for s := from; s < from+2; s++ {
			c.Write(ctx, websocket.MessageText, []byte(commit(s, didA, "update", `{}`)))
		}
		<-ctx.Done()
	})
	sock := streamOf(t, j)
	first := linesOf(t, changes(t, sock, "/", `{}`))
	a := first.change()
	second := linesOf(t, changes(t, sock, "/", `{"cursor":"`+a.Cursor+`"}`))
	b := second.change()
	if a.Cursor != "2" || b.Cursor != "3" {
		t.Errorf("the cursors are %q and %q, want 2 and 3", a.Cursor, b.Cursor)
	}
}

func TestChangesSaysGoneAndGoesOnFromTheOldestChange(t *testing.T) {
	for name, withNotice := range map[string]bool{"with the notice": true, "without it": false} {
		t.Run(name, func(t *testing.T) {
			j := newJetstream(t, func(ctx context.Context, c *websocket.Conn, q url.Values) {
				if withNotice {
					c.Write(ctx, websocket.MessageText, []byte(info("OutdatedCursor")))
				}
				c.Write(ctx, websocket.MessageText, []byte(commit(500, didA, "create", `{}`)))
				c.Write(ctx, websocket.MessageText, []byte(commit(501, didB, "create", `{}`)))
				<-ctx.Done()
			})
			j.refuse = func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Query().Get("cursor") != "7" {
					return false
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(400)
				w.Write([]byte(`{"error":"CursorTooOld","message":"the cursor is older than the oldest event"}`))
				return true
			}
			l := linesOf(t, changes(t, streamOf(t, j), "/", `{"cursor":"7"}`))
			m, _ := l.next()
			if string(m["gone"]) != "true" {
				t.Fatalf("the first line is %v, want gone", m)
			}
			if a, b := l.change(), l.change(); a.Cursor != "501" || b.Cursor != "502" {
				t.Errorf("the changes after gone have the cursors %q and %q", a.Cursor, b.Cursor)
			}
			qs := j.queries()
			if len(qs) != 2 || qs[1].Get("cursor") != "1000000000000000" {
				t.Errorf("the queries are %v: the second must ask from a time that is too old, so that Jetstream starts at its oldest change", qs)
			}
		})
	}
}

func TestChangesRefusesACursorAboveTheNewest(t *testing.T) {
	j := newJetstream(t, sends(info("FutureCursor"), commit(900, didA, "create", `{}`)))
	l := linesOf(t, changes(t, streamOf(t, j), "/", `{"cursor":"999999999999"}`))
	code, msg := l.errorLine()
	if code != service.InvalidArgument || !strings.Contains(msg, "cursor") {
		t.Errorf("the error is %s %q", code, msg)
	}
	l.ends()
}

func TestChangesSendsAnEmptyObjectWhenNothingComes(t *testing.T) {
	j := newJetstream(t, func(ctx context.Context, c *websocket.Conn, _ url.Values) {
		time.Sleep(200 * time.Millisecond)
		c.Write(ctx, websocket.MessageText, []byte(commit(1, didA, "create", `{}`)))
		<-ctx.Done()
	})
	l := linesOf(t, changes(t, streamOf(t, j), "/", `{}`))
	empty := 0
	for {
		m, ok := l.next()
		if !ok {
			t.Fatal("the answer ended")
		}
		if len(m) == 0 {
			empty++
			continue
		}
		if m["change"] == nil {
			t.Fatalf("a line %v", m)
		}
		break
	}
	if empty < 2 {
		t.Errorf("%d empty objects came in 200 ms with a period of %v", empty, fastTiming.alive)
	}
}

func TestChangesEndsWithAnErrorLineWhenTheConnectionBreaks(t *testing.T) {
	j := newJetstream(t, func(ctx context.Context, c *websocket.Conn, _ url.Values) {
		c.Write(ctx, websocket.MessageText, []byte(commit(1, didA, "create", `{}`)))
		time.Sleep(50 * time.Millisecond)
		c.CloseNow()
	})
	l := linesOf(t, changes(t, streamOf(t, j), "/", `{}`))
	l.change()
	code, _ := l.errorLine()
	if code != service.Unavailable {
		t.Errorf("the code is %s", code)
	}
	l.ends()
	if n := len(j.queries()); n != 1 {
		t.Errorf("the service connected %d times, and it must not connect again by itself", n)
	}
}

func TestChangesEndsWithAnErrorLineWhenJetstreamSendsAnError(t *testing.T) {
	j := newJetstream(t, sends(commit(1, didA, "create", `{}`), tooSlow, commit(2, didA, "create", `{}`)))
	l := linesOf(t, changes(t, streamOf(t, j), "/", `{}`))
	l.change()
	code, msg := l.errorLine()
	if code != service.Unavailable || !strings.Contains(msg, "ConsumerTooSlow") {
		t.Errorf("the error is %s %q", code, msg)
	}
	l.ends()
}

func TestChangesFailsBeforeTheFirstLineWithAStatus(t *testing.T) {
	notWS := func(w http.ResponseWriter, r *http.Request) bool { w.Write([]byte("hello")); return true }
	busy := func(w http.ResponseWriter, r *http.Request) bool { w.WriteHeader(503); return true }
	badRequest := func(w http.ResponseWriter, r *http.Request) bool {
		w.WriteHeader(400)
		w.Write([]byte(`{"error":"Other","message":"m"}`))
		return true
	}
	for name, refuse := range map[string]func(http.ResponseWriter, *http.Request) bool{"no upgrade": notWS, "503": busy, "400": badRequest} {
		j := newJetstream(t, sends())
		j.refuse = refuse
		status, e := errorOf(t, changes(t, streamOf(t, j), "/", `{}`))
		if status != 503 || e.Code != service.Unavailable {
			t.Errorf("%s: %d %v", name, status, e)
		}
	}
	closed := changesService(t, Config{StreamOrigin: &url.URL{Scheme: "ws", Host: closedAddr(t)}, timing: fastTiming})
	status, e := errorOf(t, changes(t, closed, "/", `{}`))
	if status != 503 || e.Code != service.Unavailable {
		t.Errorf("closed: %d %v", status, e)
	}
}

func TestChangesClosesTheConnectionWhenTheCallerGoes(t *testing.T) {
	j := newJetstream(t, sends())
	resp := changes(t, streamOf(t, j), "/", `{}`)
	for i := 0; j.open.Load() == 0; i++ {
		if i > 500 {
			t.Fatal("the service made no connection")
		}
		time.Sleep(10 * time.Millisecond)
	}
	resp.Body.Close()
	select {
	case <-j.ended:
	case <-time.After(time.Second):
		t.Fatal("the connection to Jetstream stays open one second after the caller went, and nothing came")
	}
}

func TestChangesBoundsAMessageAt2MiB(t *testing.T) {
	for _, c := range []struct {
		name string
		size int
		ok   bool
	}{{"exactly 2 MiB", 2 << 20, true}, {"one byte above", 2<<20 + 1, false}} {
		t.Run(c.name, func(t *testing.T) {
			msg := commit(9, didA, "create", `{"pad":""}`)
			pad := strings.Repeat("a", c.size-len(msg))
			msg = commit(9, didA, "create", `{"pad":"`+pad+`"}`)
			if len(msg) != c.size {
				t.Fatalf("the message has %d bytes, want %d", len(msg), c.size)
			}
			j := newJetstream(t, func(ctx context.Context, conn *websocket.Conn, _ url.Values) {
				conn.SetReadLimit(4 << 20)
				conn.Write(ctx, websocket.MessageText, []byte(msg))
				<-ctx.Done()
			})
			// A ping waits behind a message that is still on its way, so this
			// test gives the connection time that a loaded machine needs.
			sock := changesService(t, Config{StreamOrigin: j.origin(), timing: timing{alive: time.Minute, idle: 5 * time.Second, pong: 5 * time.Second}})
			l := linesOf(t, changes(t, sock, "/", `{}`))
			if c.ok {
				if got := l.change(); got.Cursor != "10" {
					t.Errorf("the cursor is %q", got.Cursor)
				}
				return
			}
			code, _ := l.errorLine()
			if code != service.Unavailable {
				t.Errorf("the code is %s", code)
			}
			l.ends()
		})
	}
}

func TestChangesReadsNoFurtherThanTheCallerReads(t *testing.T) {
	const size = 1 << 20
	pad := strings.Repeat("a", size-len(commit(1, didA, "create", `{"p":""}`)))
	var sent int
	var mu sync.Mutex
	j := newJetstream(t, func(ctx context.Context, c *websocket.Conn, _ url.Values) {
		for s := int64(1); s <= 200; s++ {
			if c.Write(ctx, websocket.MessageText, []byte(commit(s, didA, "update", `{"p":"`+pad+`"}`))) != nil {
				return
			}
			mu.Lock()
			sent++
			mu.Unlock()
		}
		<-ctx.Done()
	})
	resp := changes(t, streamOf(t, j), "/", `{}`)
	// The caller reads nothing. The stand-in's writes stop when every buffer
	// between it and the caller is full.
	last, still := -1, 0
	for still < 10 {
		time.Sleep(50 * time.Millisecond)
		mu.Lock()
		n := sent
		mu.Unlock()
		if n == last {
			still++
		} else {
			last, still = n, 0
		}
	}
	// The sockets hold some MiB. A service that read ahead into memory would
	// take all 200.
	if last < 1 {
		t.Error("Jetstream sent nothing: the service made no connection")
	}
	if last > 64 {
		t.Errorf("Jetstream sent %d messages of 1 MiB to a caller that read none", last)
	}
	resp.Body.Close()
}

func TestChangesEndsAConnectionThatAnswersNoPing(t *testing.T) {
	j := newJetstream(t, sends())
	j.noRead = true
	l := linesOf(t, changes(t, streamOf(t, j), "/", `{}`))
	code, msg := l.errorLine()
	if code != service.Unavailable || !strings.Contains(msg, "ping") {
		t.Errorf("the error is %s %q", code, msg)
	}
	l.ends()
}

func TestChangesKeepsAQuietConnectionThatAnswersItsPings(t *testing.T) {
	j := newJetstream(t, func(ctx context.Context, c *websocket.Conn, _ url.Values) {
		// Many periods of the ping and of the wait for a pong.
		time.Sleep(8 * (fastTiming.idle + fastTiming.pong))
		c.Write(ctx, websocket.MessageText, []byte(commit(1, didA, "create", `{}`)))
		<-ctx.Done()
	})
	linesOf(t, changes(t, streamOf(t, j), "/", `{}`)).change()
}

func TestChangesBoundsTheCallsAtOnce(t *testing.T) {
	j := newJetstream(t, sends())
	sock := streamOf(t, j)
	hold := func(scope string) *http.Response {
		resp := changes(t, sock, scope, `{}`)
		if resp.StatusCode != 200 {
			t.Fatalf("%s: a call within the bounds got %d", scope, resp.StatusCode)
		}
		return resp
	}
	var open []*http.Response
	for _, scope := range []string{"/a", "/b", "/c"} {
		for range 4 {
			open = append(open, hold(scope))
		}
	}
	// Four of one realm path: the fifth is refused, and the others are not.
	status, e := errorOf(t, changes(t, sock, "/a", `{}`))
	if status != 503 || e.Code != service.Unavailable || !strings.Contains(e.Message, "4 calls at once") {
		t.Errorf("the fifth call of one realm: %d %v", status, e)
	}
	open = append(open, hold("/d"))
	// An end frees a place.
	open[0].Body.Close()
	var again *http.Response
	for i := 0; ; i++ {
		again = changes(t, sock, "/a", `{}`)
		if again.StatusCode == 200 {
			break
		}
		again.Body.Close()
		if i > 200 {
			t.Fatal("a call of the realm stays refused after another ended")
		}
		time.Sleep(10 * time.Millisecond)
	}
	open = append(open, again)
	// 3 realms of 4, one of 1 and the one again: fill to 16.
	for range 2 {
		open = append(open, hold("/d"))
	}
	// 16 calls are open now: /d holds 4 with the next one.
	open = append(open, hold("/d"))
	status, e = errorOf(t, changes(t, sock, "/e", `{}`))
	if status != 503 || e.Code != service.Unavailable || !strings.Contains(e.Message, "16 calls at once") {
		t.Errorf("the 17th call: %d %v", status, e)
	}
	for _, r := range open {
		r.Body.Close()
	}
}

func TestChangesStatesTheCauseOfAFailureAndNoAccount(t *testing.T) {
	statedBy := func(resp *http.Response) map[string]string {
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		facts, err := service.ReadFacts(resp.Trailer)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, f := range facts {
			got[f.Key] = f.Value
			if strings.Contains(f.Value, "did:") || strings.Contains(f.Value, "plc") {
				t.Errorf("the fact %s=%s names an account", f.Key, f.Value)
			}
		}
		return got
	}
	broken := newJetstream(t, sends(commit(1, didA, "create", `{}`), tooSlow))
	if got := statedBy(changes(t, streamOf(t, broken), "/", `{}`)); got["error.type"] != "upstream" {
		t.Errorf("an error line states %v, want error.type=upstream", got)
	}
	busy := newJetstream(t, sends())
	busy.refuse = func(w http.ResponseWriter, r *http.Request) bool { w.WriteHeader(503); return true }
	if got := statedBy(changes(t, streamOf(t, busy), "/", `{}`)); got["error.type"] != "upstream" || got["upstream.status_code"] != "503" {
		t.Errorf("a failed handshake states %v", got)
	}
	ok := newJetstream(t, sends())
	resp := changes(t, streamOf(t, ok), "/", `{}`)
	go func() { time.Sleep(100 * time.Millisecond); resp.Body.Close() }()
	if got := statedBy(resp); got["error.type"] != "" {
		t.Errorf("a whole call states %v", got)
	}
	// The bound states bound.
	full := newJetstream(t, sends())
	sock := streamOf(t, full)
	var open []*http.Response
	for range maxStreamsPerRealm {
		open = append(open, changes(t, sock, "/a", `{}`))
	}
	if got := statedBy(changes(t, sock, "/a", `{}`)); got["error.type"] != "bound" {
		t.Errorf("the bound states %v", got)
	}
	for _, r := range open {
		r.Body.Close()
	}
}

func mustInt(t *testing.T, s string) int64 {
	t.Helper()
	var n int64
	for _, c := range s {
		n = n*10 + int64(c-'0')
	}
	return n
}

func TestParseStreamOriginTakesWsAndWss(t *testing.T) {
	for _, s := range []string{DefaultStreamOrigin, "ws://127.0.0.1:8080"} {
		if _, err := ParseStreamOrigin(s); err != nil {
			t.Errorf("%q: %v", s, err)
		}
	}
	for _, s := range []string{"", "http://h", "https://h", "wss://h/p", "wss://h/", "wss://h?q=1", "wss://u@h", "wss://h#f", "h", "wss://"} {
		if _, err := ParseStreamOrigin(s); err == nil {
			t.Errorf("%q passes", s)
		}
	}
}

func TestChangesEndsWithAnErrorLineWhenTheServiceStops(t *testing.T) {
	j := newJetstream(t, sends())
	dir, err := os.MkdirTemp("", "st")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s.sock")
	u, err := ParseOrigin("http://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	h := service.Handler(New(Config{Name: "bsky.test", Origin: u, ImageOrigin: u, StreamOrigin: j.origin(), timing: fastTiming}))
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	served := make(chan error, 1)
	go func() { served <- service.ServeUnix(ctx, socket, &http.Server{Handler: h}) }()
	for i := 0; ; i++ {
		if _, err := os.Stat(socket); err == nil {
			break
		}
		if i > 500 {
			t.Fatal("the service made no socket")
		}
		time.Sleep(10 * time.Millisecond)
	}
	l := linesOf(t, changes(t, socket, "/", `{}`))
	for i := 0; j.open.Load() == 0; i++ {
		if i > 500 {
			t.Fatal("the service made no connection")
		}
		time.Sleep(10 * time.Millisecond)
	}
	stop()
	code, msg := l.errorLine()
	if code != service.Unavailable || !strings.Contains(msg, "cursor") {
		t.Errorf("the error is %s %q", code, msg)
	}
	l.ends()
	select {
	case err := <-served:
		if err != nil {
			t.Errorf("ServeUnix: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the service still serves 2 seconds after its stop, and its one call is a stream")
	}
}
