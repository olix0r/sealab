package bsky

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"tangled.org/olix0r.net/sealab/internal/service"
	"tangled.org/olix0r.net/sealab/internal/service/servicetest"
)

// The DIDs of the tests are made up.
const (
	didA = "did:plc:aaaaaaaaaaaaaaaaaaaaaaaa"
	didB = "did:plc:bbbbbbbbbbbbbbbbbbbbbbbb"
)

// commit is a message of Jetstream with a change, in the form that the real
// server sends. A delete has no record and no cid.
func commit(seq int64, did, op, record string) string {
	p := fmt.Sprintf(`{"$type":"network.bsky.jetstream.subscribeEvents#commit","seq":%d,"did":%q,"time":"2026-12-16T22:21:31.162537Z","witnessedAt":"2026-12-16T22:21:31.2Z","rev":"3mabc","operation":%q,"collection":"app.bsky.actor.profile","rkey":"self"`, seq, did, op)
	if op != "delete" {
		p += `,"record":` + record + `,"cid":"bafyreiaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"`
	}
	return `{"$type":"message","payload":` + p + `}}`
}

// info is a message of Jetstream that has no seq: the notice of a cursor.
func info(name string) string {
	return `{"$type":"message","payload":{"$type":"network.bsky.jetstream.subscribeEvents#info","name":"` + name + `","message":"about the cursor"}}`
}

const tooSlow = `{"$type":"error","error":"ConsumerTooSlow","message":"the consumer is too slow"}`

// jetstream is a stand-in for Jetstream. It records the query of each
// connection, counts the connections that are open, and runs serve on each
// connection that it accepts.
type jetstream struct {
	srv   *httptest.Server
	mu    sync.Mutex
	query []url.Values
	open  atomic.Int32
	// ended is told of each connection that ends, and gets the error of the
	// stand-in's last read.
	ended chan error
	// noRead makes a stand-in that never reads, so it answers no ping.
	noRead bool
	// refuse, when it is not nil, answers a request of the handshake before
	// the stand-in accepts a WebSocket, and returns true when it did.
	refuse func(w http.ResponseWriter, r *http.Request) bool
}

// newJetstream starts the stand-in. serve gets each accepted connection and
// ends it by returning.
func newJetstream(t *testing.T, serve func(ctx context.Context, c *websocket.Conn, q url.Values)) *jetstream {
	t.Helper()
	j := &jetstream{ended: make(chan error, 64)}
	j.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		j.mu.Lock()
		j.query = append(j.query, r.URL.Query())
		j.mu.Unlock()
		if j.refuse != nil && j.refuse(w, r) {
			return
		}
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		j.open.Add(1)
		defer j.open.Add(-1)
		defer c.CloseNow()
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		// A reader in the background tells when the client goes, and answers
		// its pings.
		gone := make(chan error, 1)
		if j.noRead {
			gone <- nil
		} else {
			go func() {
				_, _, err := c.Read(ctx)
				gone <- err
				cancel()
			}()
		}
		serve(ctx, c, r.URL.Query())
		select {
		case j.ended <- <-gone:
		case <-time.After(5 * time.Second):
		}
	}))
	t.Cleanup(j.srv.Close)
	return j
}

// origin is the address of the stand-in as the service takes it.
func (j *jetstream) origin() *url.URL {
	u, _ := url.Parse("ws://" + strings.TrimPrefix(j.srv.URL, "http://"))
	return u
}

func (j *jetstream) queries() []url.Values {
	j.mu.Lock()
	defer j.mu.Unlock()
	return append([]url.Values(nil), j.query...)
}

// sends writes each message in turn, and then waits for the end of the call.
func sends(msgs ...string) func(context.Context, *websocket.Conn, url.Values) {
	return func(ctx context.Context, c *websocket.Conn, _ url.Values) {
		for _, m := range msgs {
			if c.Write(ctx, websocket.MessageText, []byte(m)) != nil {
				return
			}
		}
		<-ctx.Done()
	}
}

// fastTiming makes the waits of a stream short.
var fastTiming = timing{alive: 40 * time.Millisecond, idle: 80 * time.Millisecond, pong: 80 * time.Millisecond}

// changesService serves the read service whose stream goes to j, on a unix
// socket, and returns the socket. A test sets the fields of c that it needs.
func changesService(t *testing.T, c Config) string {
	t.Helper()
	u, err := ParseOrigin("http://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	if c.Origin == nil {
		c.Origin = u
	}
	if c.ImageOrigin == nil {
		c.ImageOrigin = u
	}
	c.Name = "bsky.test"
	return servicetest.Listen(t, service.Handler(New(c)))
}

// streamOf serves the stand-in's service with the fast timing.
func streamOf(t *testing.T, j *jetstream) string {
	return changesService(t, Config{StreamOrigin: j.origin(), timing: fastTiming})
}

// changes calls Changes as the caller of the realm scope with body.
func changes(t *testing.T, socket, scope, body string) *http.Response {
	t.Helper()
	return servicetest.Post(t, socket, scope, "/bsky.test/Changes", strings.NewReader(body))
}

// reader reads the lines of an answer, with a bound of time on each.
type lineReader struct {
	t  *testing.T
	r  *bufio.Reader
	br io.Closer
	// raw is the last line that next gave.
	raw string
}

func linesOf(t *testing.T, resp *http.Response) *lineReader {
	t.Helper()
	t.Cleanup(func() { resp.Body.Close() })
	return &lineReader{t: t, r: bufio.NewReaderSize(resp.Body, 1<<16), br: resp.Body}
}

// next returns the next line as an object, and false at the end of the
// answer. It fails the test when no line comes within 10 seconds.
func (l *lineReader) next() (map[string]json.RawMessage, bool) {
	l.t.Helper()
	type got struct {
		line string
		err  error
	}
	c := make(chan got, 1)
	go func() {
		s, err := l.r.ReadString('\n')
		c <- got{s, err}
	}()
	select {
	case g := <-c:
		if g.err != nil {
			if g.err != io.EOF || g.line != "" {
				l.t.Fatalf("the answer is cut: %q %v", g.line, g.err)
			}
			return nil, false
		}
		l.raw = g.line
		var m map[string]json.RawMessage
		if err := json.Unmarshal([]byte(g.line), &m); err != nil {
			l.t.Fatalf("the line %q is no object: %v", g.line, err)
		}
		return m, true
	case <-time.After(10 * time.Second):
		l.br.Close()
		l.t.Fatal("no line came within 10 seconds")
		return nil, false
	}
}

// change reads a line that holds a change.
type changeLine struct {
	Change struct {
		DID       string          `json:"did"`
		Operation string          `json:"operation"`
		Time      string          `json:"time"`
		Record    json.RawMessage `json:"record"`
	} `json:"change"`
	Cursor string `json:"cursor"`
}

func (l *lineReader) change() changeLine {
	l.t.Helper()
	for {
		m, ok := l.next()
		if !ok {
			l.t.Fatal("the answer ended, and a change was due")
		}
		if len(m) == 0 {
			continue
		}
		var c changeLine
		if err := json.Unmarshal([]byte(l.raw), &c); err != nil || m["change"] == nil {
			l.t.Fatalf("the line %s is no change", l.raw)
		}
		return c
	}
}

// errorLine reads lines until one holds an error, and returns its code and
// message. It fails the test when the answer ends or when a change comes first.
func (l *lineReader) errorLine() (string, string) {
	l.t.Helper()
	for {
		m, ok := l.next()
		if !ok {
			l.t.Fatal("the answer ended before an error line")
		}
		if len(m) == 0 {
			continue
		}
		if m["error"] == nil {
			l.t.Fatalf("a line %v came where an error was due", m)
		}
		var e struct{ Code, Message string }
		if err := json.Unmarshal(m["error"], &e); err != nil {
			l.t.Fatal(err)
		}
		return e.Code, e.Message
	}
}

// ends fails the test unless the answer ends now, with no further line but
// empty objects.
func (l *lineReader) ends() {
	l.t.Helper()
	for {
		m, ok := l.next()
		if !ok {
			return
		}
		if len(m) != 0 {
			l.t.Fatalf("a line %v came after the end was due", m)
		}
	}
}

func errorOf(t *testing.T, resp *http.Response) (int, service.Error) {
	t.Helper()
	defer resp.Body.Close()
	var e service.Error
	b, _ := io.ReadAll(resp.Body)
	if err := service.Decode(b, &e); err != nil {
		t.Fatalf("the answer %d %q is no error: %v", resp.StatusCode, b, err)
	}
	return resp.StatusCode, e
}

func seqText(n int64) string { return strconv.FormatInt(n, 10) }
