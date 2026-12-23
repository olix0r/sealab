//go:build cgo

package label

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/decred/dcrd/dcrec/secp256k1/v4"

	"tangled.org/olix0r.net/sealab/internal/service"
)

// pub is the socket of the public side, and the client of Bluesky for it.
type pub struct {
	logs   func() string
	t      *testing.T
	socket string
	client *http.Client
	key    *secp256k1.PublicKey
}

// serve serves the public side of the rig's service on a socket of its own.
func (r *rig) serve() *pub {
	r.t.Helper()
	dir, err := os.MkdirTemp("", "lp")
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "p.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		r.t.Fatal(err)
	}
	srv := r.l.PublicServer()
	go srv.Serve(ln)
	r.t.Cleanup(func() { srv.Close() })
	p := &pub{logs: r.logs.String, t: r.t, socket: sock, key: publicKey(r.t, r.l.PublicKey())}
	p.client = &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		},
		DisableKeepAlives: true,
	}}
	return p
}

func (p *pub) get(path string) (int, []byte) {
	p.t.Helper()
	resp, err := p.client.Get("http://label" + path)
	if err != nil {
		p.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

// query reads queryLabels and checks each signature of the JSON as Bluesky
// does: the label in the canonical form of CBOR, without sig, hashed.
func (p *pub) query(params url.Values) (labels []seen, cursor string) {
	p.t.Helper()
	status, body := p.get(queryPath + "?" + params.Encode())
	if status != 200 {
		p.t.Fatalf("queryLabels %v: %d %s", params, status, body)
	}
	var out struct {
		Cursor string
		Labels []map[string]any
	}
	if err := json.Unmarshal(body, &out); err != nil {
		p.t.Fatal(err)
	}
	for _, j := range out.Labels {
		m := &orderedMap{}
		var s seen
		for k, v := range j {
			switch k {
			case "ver":
				m.keys, m.vals = append(m.keys, k), append(m.vals, uint64(v.(float64)))
			case "neg":
				s.Neg = v.(bool)
				m.keys, m.vals = append(m.keys, k), append(m.vals, v)
			case "sig":
				m.keys, m.vals = append(m.keys, k), append(m.vals, jsonBytes(p.t, v))
			default:
				m.keys, m.vals = append(m.keys, k), append(m.vals, v.(string))
			}
		}
		s.URI, s.Val, s.CTS = j["uri"].(string), j["val"].(string), j["cts"].(string)
		if _, ok := j["neg"]; ok {
			p.t.Errorf("a label that holds has neg: %v", j)
		}
		if j["src"] != didLabeler {
			p.t.Errorf("src is %v", j["src"])
		}
		checkSig(p.t, m, p.key)
		labels = append(labels, s)
	}
	return labels, out.Cursor
}

func (p *pub) dial(query string) *websocket.Conn {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "ws://label"+subscribePath+query, &websocket.DialOptions{HTTPClient: p.client})
	if err != nil {
		p.t.Fatal(err)
	}
	c.SetReadLimit(1 << 20)
	p.t.Cleanup(func() { c.CloseNow() })
	return c
}

// next reads one frame of the stream.
func (p *pub) next(c *websocket.Conn) frame {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	typ, msg, err := c.Read(ctx)
	if err != nil {
		p.t.Fatalf("the stream: %v\n%s", err, p.logs())
	}
	if typ != websocket.MessageBinary {
		p.t.Fatalf("a frame is one binary message, and this is %v", typ)
	}
	return readFrame(p.t, msg, p.key)
}

func (p *pub) seqs(c *websocket.Conn, n int) []uint64 {
	p.t.Helper()
	var out []uint64
	for i := 0; i < n; i++ {
		f := p.next(c)
		if f.Op != 1 || f.T != "#labels" || len(f.Labels) != 1 {
			p.t.Fatalf("frame %+v", f)
		}
		out = append(out, f.Seq)
	}
	return out
}

func TestThePublicSocketServesTwoPathsAndNoOtherAndChangesNothing(t *testing.T) {
	r := newRig(t)
	p := r.serve()
	r.change("Apply", subjectA, "spam")
	for _, path := range []string{"/", "/label", "/label/Apply", "/label/List", "/xrpc/", queryPath + "/", queryPath + "x", subscribePath + "/x",
		"/xrpc/com.atproto.sync.getRepo", "/xrpc/_health", "/../label/Apply", "//xrpc/com.atproto.label.queryLabels"} {
		if status, _ := p.get(path); status != 404 {
			t.Errorf("GET %s: status %d, want 404", path, status)
		}
	}
	for _, c := range []struct{ method, path string }{{"POST", "/label/Apply"}, {"POST", queryPath}, {"PUT", queryPath}, {"DELETE", queryPath}, {"POST", subscribePath}} {
		req, _ := http.NewRequest(c.method, "http://label"+c.path, strings.NewReader(pair(subjectB, "spam")))
		req.Header.Set(service.ScopeHeader, "/")
		resp, err := p.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 404 && resp.StatusCode != 405 {
			t.Errorf("%s %s: status %d", c.method, c.path, resp.StatusCode)
		}
	}
	if n := r.newest(); n != 1 {
		t.Errorf("the public side changed the log: %d entries", n)
	}
	// Without the upgrade, the stream's path is no stream.
	if status, _ := p.get(subscribePath); status < 400 || status >= 500 {
		t.Errorf("GET of subscribeLabels with no upgrade: status %d", status)
	}
	// No path of the public side is on the first socket.
	for _, path := range []string{queryPath, subscribePath} {
		if w := httpGet(r, path); w.Code != 404 {
			t.Errorf("the first socket serves %s: %d", path, w.Code)
		}
	}
}

func TestQueryLabelsGivesTheLabelsThatHoldWithTheirSignatures(t *testing.T) {
	r := newRig(t)
	p := r.serve()
	r.change("Apply", subjectA, "spam")
	r.change("Apply", subjectB, "spam")
	r.change("Apply", subjectC, "other")
	r.change("Remove", subjectB, "spam")
	all := func(v url.Values) []string {
		var out []string
		ls, _ := p.query(v)
		for _, l := range ls {
			out = append(out, l.URI+" "+l.Val)
		}
		return out
	}
	want := []string{subjectA + " spam", subjectC + " other"}
	if got := all(url.Values{"uriPatterns": {"*"}}); !slices.Equal(got, want) {
		t.Errorf("patterns *: %v, want %v", got, want)
	}
	if got := all(url.Values{}); !slices.Equal(got, want) {
		t.Errorf("no patterns: %v", got)
	}
	if got := all(url.Values{"uriPatterns": {subjectA}}); !slices.Equal(got, want[:1]) {
		t.Errorf("a whole text: %v", got)
	}
	if got := all(url.Values{"uriPatterns": {subjectA[:12] + "*"}}); !slices.Equal(got, want[:1]) {
		t.Errorf("a prefix: %v", got)
	}
	if got := all(url.Values{"uriPatterns": {subjectA, subjectC}}); !slices.Equal(got, want) {
		t.Errorf("two patterns: %v", got)
	}
	if got := all(url.Values{"uriPatterns": {subjectA[:12]}}); len(got) != 0 {
		t.Errorf("a prefix without the star matches: %v", got)
	}
	if got := all(url.Values{"uriPatterns": {"did:plc:a*c"}}); len(got) != 0 {
		t.Errorf("a star inside a text is no pattern: %v", got)
	}
	if got := all(url.Values{"sources": {didLabeler}}); !slices.Equal(got, want) {
		t.Errorf("our source: %v", got)
	}
	if got := all(url.Values{"sources": {"did:plc:zzzzzzzzzzzzzzzzzzzzzzzz"}}); len(got) != 0 {
		t.Errorf("another source: %v", got)
	}
	if got := all(url.Values{"sources": {"did:plc:zzzzzzzzzzzzzzzzzzzzzzzz", didLabeler}}); !slices.Equal(got, want) {
		t.Errorf("two sources: %v", got)
	}
	// Parts.
	ls, cursor := p.query(url.Values{"limit": {"1"}})
	if len(ls) != 1 || cursor == "" {
		t.Fatalf("limit 1: %v, cursor %q", ls, cursor)
	}
	ls2, cursor2 := p.query(url.Values{"limit": {"1"}, "cursor": {cursor}})
	if len(ls2) != 1 || ls2[0] == ls[0] || cursor2 != "" {
		t.Errorf("the second part: %v, cursor %q", ls2, cursor2)
	}
	for _, bad := range []string{"limit=0", "limit=251", "limit=x", "limit=-1", "cursor=x", "cursor=-1", "cursor=", "limit=1&limit=2"} {
		status, body := p.get(queryPath + "?" + bad)
		var e struct{ Error, Message string }
		json.Unmarshal(body, &e)
		if status != 400 || e.Error != "InvalidRequest" || e.Message == "" {
			t.Errorf("%s: %d %s", bad, status, body)
		}
	}
	if status, _ := p.get(queryPath + "?limit=250"); status != 200 {
		t.Errorf("limit 250: %d", status)
	}
}

func TestQueryLabelsRefusesMoreThan100URIPatterns(t *testing.T) {
	r := newRig(t)
	p := r.serve()
	patterns := func(n int) string {
		q := url.Values{}
		for i := 0; i < n; i++ {
			q.Add("uriPatterns", fmt.Sprintf("did:plc:%024d", i))
		}
		return q.Encode()
	}
	if status, body := p.get(queryPath + "?" + patterns(100)); status != 200 {
		t.Errorf("100 patterns: %d %s", status, body)
	}
	status, body := p.get(queryPath + "?" + patterns(101))
	var e struct{ Error, Message string }
	json.Unmarshal(body, &e)
	if status != 400 || e.Error != "InvalidRequest" || e.Message == "" {
		t.Errorf("101 patterns: %d %s", status, body)
	}
}

func TestQueryLabelsGives50LabelsWithNoLimitAndSigIsBase64WithNoPadding(t *testing.T) {
	r := newRig(t)
	p := r.serve()
	for i := 0; i < 51; i++ {
		r.change("Apply", fmt.Sprintf("did:plc:%022s%c%c", "aaaaaaaaaaaaaaaaaaaaaa", 'a'+i/26, 'a'+i%26), "spam")
	}
	ls, cursor := p.query(url.Values{})
	if len(ls) != 50 || cursor == "" {
		t.Errorf("%d labels, cursor %q, want 50 and a cursor", len(ls), cursor)
	}
	_, body := p.get(queryPath + "?limit=1")
	var out struct {
		Labels []struct {
			Sig struct {
				Bytes string `json:"$bytes"`
			}
		}
	}
	json.Unmarshal(body, &out)
	b := out.Labels[0].Sig.Bytes
	if _, err := base64.RawStdEncoding.DecodeString(b); err != nil || strings.Contains(b, "=") || len(b) != 86 {
		t.Errorf("sig is %q", b)
	}
}

func TestSubscribeLabelsSendsFromTheCursorAndThenWhatIsNew(t *testing.T) {
	r := newRig(t)
	p := r.serve()
	for _, v := range []string{"spam", "other"} {
		r.change("Apply", subjectA, v)
	}
	r.change("Remove", subjectA, "spam")
	// No cursor: only what comes from now on.
	none := p.dial("")
	// The whole log with 0, and what follows a number with it.
	zero := p.dial("?cursor=0")
	two := p.dial("?cursor=2")
	if got := p.seqs(zero, 3); !slices.Equal(got, []uint64{1, 2, 3}) {
		t.Errorf("cursor 0: %v", got)
	}
	if got := p.seqs(two, 1); !slices.Equal(got, []uint64{3}) {
		t.Errorf("cursor 2: %v", got)
	}
	r.change("Apply", subjectB, "spam")
	for name, c := range map[string]*websocket.Conn{"none": none, "0": zero, "2": two} {
		f := p.next(c)
		if f.Seq != 4 || len(f.Labels) != 1 || f.Labels[0] != (seen{subjectB, "spam", f.Labels[0].CTS, false}) {
			t.Errorf("cursor %s: %+v", name, f)
		}
	}
	// A removal has neg.
	r.change("Remove", subjectB, "spam")
	if f := p.next(none); f.Seq != 5 || !f.Labels[0].Neg {
		t.Errorf("the removal: %+v", f)
	}
	// The cursor is the newest number: nothing old.
	five := p.dial("?cursor=5")
	r.change("Apply", subjectC, "spam")
	if got := p.seqs(five, 1); got[0] != 6 {
		t.Errorf("cursor 5: %v", got)
	}
}

func TestACursorAboveTheNewestGetsOneErrorFrameAndTheStreamEnds(t *testing.T) {
	r := newRig(t)
	p := r.serve()
	r.change("Apply", subjectA, "spam")
	c := p.dial("?cursor=2")
	f := p.next(c)
	if f.Op != -1 || f.Error != "FutureCursor" || f.Msg == "" {
		t.Errorf("frame %+v", f)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, _, err := c.Read(ctx); websocket.CloseStatus(err) == -1 {
		t.Errorf("the stream goes on: %v", err)
	}
	// The newest number itself is no future.
	c = p.dial("?cursor=1")
	r.change("Apply", subjectB, "spam")
	if f := p.next(c); f.Seq != 2 {
		t.Errorf("frame %+v", f)
	}
	for _, bad := range []string{"?cursor=x", "?cursor=-1", "?cursor="} {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, resp, err := websocket.Dial(ctx, "ws://label"+subscribePath+bad, &websocket.DialOptions{HTTPClient: p.client})
		cancel()
		if err == nil || resp == nil || resp.StatusCode != 400 {
			t.Errorf("%s: %v %v", bad, err, resp)
		}
	}
}

func TestEachEntryGoesOnceAndInOrderAlsoWhileTheOldOnesAreSent(t *testing.T) {
	r := newRig(t)
	p := r.serve()
	for i := 0; i < 250; i++ {
		r.change(map[bool]string{true: "Apply", false: "Remove"}[i%2 == 0], subjectA, "spam")
	}
	c := p.dial("?cursor=0")
	// Entries come in while the 250 old ones are sent.
	go func() {
		for i := 0; i < 100; i++ {
			r.change(map[bool]string{true: "Apply", false: "Remove"}[i%2 == 0], subjectB, "other")
		}
	}()
	for i, got := range p.seqs(c, 350) {
		if got != uint64(i+1) {
			t.Fatalf("frame %d has the number %d", i, got)
		}
	}
}

// raw opens a stream by hand, so that a test sees the frames of the
// protocol and not those that a library answers.
func (p *pub) raw(query string) (net.Conn, *bufio.Reader) {
	p.t.Helper()
	c, err := net.Dial("unix", p.socket)
	if err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(func() { c.Close() })
	fmt.Fprintf(c, "GET %s%s HTTP/1.1\r\nHost: label\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n", subscribePath, query)
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		p.t.Fatal(err)
	}
	if resp.StatusCode != 101 {
		p.t.Fatalf("the handshake: %d", resp.StatusCode)
	}
	return c, br
}

// opcode reads the header of one frame from the server and skips its payload.
func opcode(c net.Conn, br *bufio.Reader, wait time.Duration) (byte, error) {
	c.SetReadDeadline(time.Now().Add(wait))
	h := make([]byte, 2)
	if _, err := io.ReadFull(br, h); err != nil {
		return 0, err
	}
	n := int64(h[1] & 0x7f)
	switch n {
	case 126:
		b := make([]byte, 2)
		if _, err := io.ReadFull(br, b); err != nil {
			return 0, err
		}
		n = int64(b[0])<<8 | int64(b[1])
	case 127:
		b := make([]byte, 8)
		if _, err := io.ReadFull(br, b); err != nil {
			return 0, err
		}
		n = 1 << 40
	}
	_, err := io.CopyN(io.Discard, br, n)
	return h[0] & 0xf, err
}

func TestTheStreamSendsPingsAndClosesAStreamThatDoesNotAnswerThem(t *testing.T) {
	r := newRig(t, func(c *Config) { c.PingEvery, c.WriteTimeout = 50*time.Millisecond, 150*time.Millisecond })
	p := r.serve()
	c, br := p.raw("")
	op, err := opcode(c, br, 5*time.Second)
	if err != nil || op != 0x9 {
		t.Fatalf("the first frame of an idle stream has the opcode %#x, %v; want a ping, 0x9", op, err)
	}
	// This client reads no more and sends no pong, so the service closes it.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := opcode(c, br, time.Second); err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			return // the end of the stream
		}
	}
	t.Error("the stream of a client that sends no pong stays open")
}

func TestAStreamThatDoesNotReadHoldsBackNoOtherStreamAndNoCall(t *testing.T) {
	r := newRig(t, func(c *Config) { c.PingEvery, c.WriteTimeout = 200*time.Millisecond, 1500*time.Millisecond })
	p := r.serve()
	// The client reads no byte, and its buffer is small.
	slow, _ := p.raw("?cursor=0")
	slow.(*net.UnixConn).SetReadBuffer(1)
	good := p.dial("?cursor=0")
	// The reader keeps the frames, and the test checks them after. The service
	// waits WriteTimeout for a pong, and a ping comes after the frames that are
	// in the socket: a check of each signature before the next read can take
	// longer than that on a busy machine.
	type read struct {
		frames [][]byte
		err    error
	}
	got := make(chan read, 1)
	go func() {
		var all read
		for len(all.frames) < 300 && all.err == nil {
			var typ websocket.MessageType
			var msg []byte
			if typ, msg, all.err = good.Read(context.Background()); all.err == nil && typ != websocket.MessageBinary {
				all.err = fmt.Errorf("a frame is one binary message, and this is %v", typ)
			}
			all.frames = append(all.frames, msg)
		}
		got <- all
		// It goes on reading, so it answers the pings.
		for {
			if _, _, err := good.Read(context.Background()); err != nil {
				return
			}
		}
	}()
	start := time.Now()
	for i := 0; i < 300; i++ {
		r.change(map[bool]string{true: "Apply", false: "Remove"}[i%2 == 0], subjectA, "spam")
	}
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("300 calls took %v", d)
	}
	select {
	case all := <-got:
		if all.err != nil {
			t.Fatalf("the stream that reads, at frame %d: %v\n%s", len(all.frames), all.err, p.logs())
		}
		for i, msg := range all.frames {
			f := readFrame(t, msg, p.key)
			if f.Op != 1 || f.T != "#labels" || len(f.Labels) != 1 {
				t.Fatalf("frame %+v", f)
			}
			if f.Seq != uint64(i+1) {
				t.Fatalf("frame %d has the number %d", i, f.Seq)
			}
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the stream that reads got no whole log")
	}
	// The stream that does not read is closed.
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := opcode(slow, bufio.NewReader(slow), time.Second); err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() && time.Now().Before(deadline) {
				continue
			}
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				t.Fatal("the stream that does not read stays open")
			}
			return
		}
	}
}

func TestOneStreamAboveTheBoundGets503AndAnEndedStreamFreesItsPlace(t *testing.T) {
	r := newRig(t, func(c *Config) { c.MaxStreams = 2 })
	p := r.serve()
	a, b := p.dial(""), p.dial("")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, resp, err := websocket.Dial(ctx, "ws://label"+subscribePath, &websocket.DialOptions{HTTPClient: p.client})
	if err == nil || resp == nil || resp.StatusCode != 503 {
		t.Fatalf("the third stream: %v %v", err, resp)
	}
	// A call of queryLabels is no stream.
	if status, _ := p.get(queryPath); status != 200 {
		t.Errorf("queryLabels at the bound: %d", status)
	}
	a.Close(websocket.StatusNormalClosure, "")
	var c *websocket.Conn
	for i := 0; i < 100 && c == nil; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		c, _, _ = websocket.Dial(ctx, "ws://label"+subscribePath, &websocket.DialOptions{HTTPClient: p.client})
		cancel()
		if c == nil {
			time.Sleep(20 * time.Millisecond)
		}
	}
	if c == nil {
		t.Fatal("the place of the ended stream is not free")
	}
	c.CloseNow()
	b.CloseNow()
	// The log says how many streams are open, and names no address.
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(r.logs.String(), "streams=0") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	logs := r.logs.String()
	for _, want := range []string{"msg=\"stream opened\" streams=1", "msg=\"stream opened\" streams=2", "msg=\"stream ended\"", "streams=0"} {
		if !strings.Contains(logs, want) {
			t.Errorf("the log lacks %s: %s", want, logs)
		}
	}
	if strings.Contains(logs, "remote") || strings.Contains(logs, "addr") || strings.Contains(logs, "@") {
		t.Errorf("the log names an address: %s", logs)
	}
}

func TestTheHeadIsBoundedInSizeAndInTime(t *testing.T) {
	r := newRig(t, func(c *Config) { c.HeadTimeout = 150 * time.Millisecond })
	p := r.serve()
	req, _ := http.NewRequest("GET", "http://label"+queryPath, nil)
	req.Header.Set("X-Pad", strings.Repeat("a", 12000))
	resp, err := p.client.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("a head of 12000 bytes: %v %v", resp, err)
	}
	resp.Body.Close()
	req.Header.Set("X-Pad", strings.Repeat("a", 17000))
	resp, err = p.client.Do(req)
	if err != nil || resp.StatusCode != 431 {
		t.Errorf("a head of 17000 bytes: %v %v; want 431", resp, err)
	}
	// A head that does not end: the service closes the connection.
	c, err := net.Dial("unix", p.socket)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprint(c, "GET "+queryPath+" HTTP/1.1\r\nHost: label\r\n")
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadAll(c); err != nil {
		t.Errorf("the service holds a connection with a head that does not end: %v", err)
	}
}

// TestManyCallsAndStreamsAtOnceLeaveTheWholeLogInEachStream runs under -race:
// calls of Apply and Remove for few subjects, two streams that read from 0,
// and a stream that does not read.
func TestManyCallsAndStreamsAtOnceLeaveTheWholeLogInEachStream(t *testing.T) {
	r := newRig(t, func(c *Config) { c.PingEvery, c.WriteTimeout = time.Hour, 300*time.Millisecond })
	p := r.serve()
	subjects := []string{subjectA, subjectB, subjectC}
	r.change("Apply", subjectA, "spam")
	var logs [2][]uint64
	var streams sync.WaitGroup
	var total atomic.Int64
	total.Store(-1)
	for i := range logs {
		c := p.dial("?cursor=0")
		streams.Add(1)
		go func() {
			defer streams.Done()
			for {
				n := total.Load()
				if n >= 0 && int64(len(logs[i])) == n {
					return
				}
				f := p.next(c)
				logs[i] = append(logs[i], f.Seq)
			}
		}()
	}
	slow, _ := p.raw("?cursor=0")
	slow.(*net.UnixConn).SetReadBuffer(1)
	var calls sync.WaitGroup
	for g := 0; g < 8; g++ {
		calls.Add(1)
		go func() {
			defer calls.Done()
			for i := 0; i < 40; i++ {
				endpoint := []string{"Apply", "Remove"}[(g+i)%2]
				w := r.post("/", endpoint, pair(subjects[(g+i/2)%len(subjects)], []string{"spam", "other"}[i%2]))
				if w.Code != 200 {
					t.Errorf("%s: %d %s", endpoint, w.Code, w.Body)
				}
			}
		}()
	}
	calls.Wait()
	// The streams are blocked in a read: one more entry wakes the check, and
	// the target counts it.
	total.Store(r.newest() + 1)
	r.change("Apply", "did:plc:eeeeeeeeeeeeeeeeeeeeeeee", "spam")
	streams.Wait()
	for i, got := range logs {
		if int64(len(got)) != r.newest() {
			t.Errorf("stream %d has %d frames, the log %d entries", i, len(got), r.newest())
		}
		for j, seq := range got {
			if seq != uint64(j+1) {
				t.Fatalf("stream %d, frame %d has the number %d", i, j, seq)
			}
		}
	}
}

// TestAStopWithoutAWarningLosesNothingAndAStreamGoesOnFromItsCursor stops the
// service between two calls, as a kill does, and starts it on the same state.
func TestAStopWithoutAWarningLosesNothingAndAStreamGoesOnFromItsCursor(t *testing.T) {
	r := newRig(t, func(c *Config) { c.MaxPerHour = 4 })
	p := r.serve()
	c := p.dial("?cursor=0")
	r.change("Apply", subjectA, "spam")
	r.change("Apply", subjectB, "spam")
	r.change("Apply", subjectC, "spam")
	if got := p.seqs(c, 3); !slices.Equal(got, []uint64{1, 2, 3}) {
		t.Fatalf("before the stop: %v", got)
	}
	// The stop: the sockets go, and nothing closes the log.
	p.t.Helper()
	r.crash()
	p2 := r.serve()
	if r.newest() != 3 {
		t.Fatalf("the newest number after the stop is %d", r.newest())
	}
	c2 := p2.dial("?cursor=3")
	r.change("Apply", "did:plc:eeeeeeeeeeeeeeeeeeeeeeee", "spam")
	if got := p2.seqs(c2, 1); got[0] != 4 {
		t.Errorf("the stream goes on with %v, want 4", got)
	}
	// The bounds hold: four changes in the hour were made.
	wantError(t, r.post("/", "Apply", pair("did:plc:ffffffffffffffffffffffff", "spam")), 503, "unavailable", "4 changes in an hour")
	if ls, _ := p2.query(url.Values{}); len(ls) != 4 {
		t.Errorf("%d labels hold after the stop, want 4", len(ls))
	}
}
