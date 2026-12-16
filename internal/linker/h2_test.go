package linker

// Helpers of the tests that speak HTTP/2 to a realm's socket: Go's own client
// on a unix socket, and a client that writes frames by hand.

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
)

// clientH2 is Go's client with HTTP/2 without TLS alone, on a unix socket.
func clientH2(socket string) *http.Client {
	p := new(http.Protocols)
	p.SetUnencryptedHTTP2(true)
	return &http.Client{Transport: &http.Transport{
		Protocols: p,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}}
}

// h2conn is a client of HTTP/2 that writes frames by hand.
type h2conn struct {
	t    *testing.T
	conn net.Conn
	fr   *http2.Framer
	wmu  sync.Mutex
	hbuf bytes.Buffer
	henc *hpack.Encoder
	next uint32

	// autoWindow grants back the window of each DATA frame that it reads.
	autoWindow bool

	mu       sync.Mutex
	streams  map[uint32]*h2stream
	settings map[http2.SettingID]uint32
	goaway   *http2.GoAwayFrame
	goawayAt time.Time
	readErr  error
	endAt    time.Time
	frames   map[string]int
	ended    chan struct{}
}

type h2stream struct {
	status  int
	header  http.Header
	body    bytes.Buffer
	n       int64
	end     bool
	reset   bool
	code    http2.ErrCode
	headAt  time.Time
	frames  []string
	done    chan struct{}
	doneOne sync.Once
}

func (s *h2stream) finish() { s.doneOne.Do(func() { close(s.done) }) }

// dialH2 sends the preface and an empty SETTINGS frame, and starts the reader
// when read is true.
func dialH2(t *testing.T, socket string, read bool, settings ...http2.Setting) *h2conn {
	t.Helper()
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	c := &h2conn{t: t, conn: conn, next: 1, autoWindow: true,
		streams: map[uint32]*h2stream{}, settings: map[http2.SettingID]uint32{},
		frames: map[string]int{}, ended: make(chan struct{})}
	c.henc = hpack.NewEncoder(&c.hbuf)
	if _, err := io.WriteString(conn, http2.ClientPreface); err != nil {
		t.Fatal(err)
	}
	c.fr = http2.NewFramer(conn, conn)
	c.fr.ReadMetaHeaders = hpack.NewDecoder(4096, nil)
	c.fr.MaxHeaderListSize = 1 << 20
	if err := c.fr.WriteSettings(settings...); err != nil {
		t.Fatal(err)
	}
	if read {
		go c.loop()
	}
	return c
}

func (c *h2conn) loop() {
	defer close(c.ended)
	for {
		f, err := c.fr.ReadFrame()
		if err != nil {
			c.mu.Lock()
			c.readErr = err
			c.endAt = time.Now()
			for _, s := range c.streams {
				s.finish()
			}
			c.mu.Unlock()
			return
		}
		c.mu.Lock()
		c.frames[f.Header().Type.String()]++
		c.mu.Unlock()
		switch f := f.(type) {
		case *http2.SettingsFrame:
			if !f.IsAck() {
				c.mu.Lock()
				f.ForeachSetting(func(s http2.Setting) error { c.settings[s.ID] = s.Val; return nil })
				c.mu.Unlock()
				c.write(func() error { return c.fr.WriteSettingsAck() })
			}
		case *http2.MetaHeadersFrame:
			s := c.stream(f.StreamID)
			c.mu.Lock()
			if s.status == 0 {
				fmt.Sscan(f.PseudoValue("status"), &s.status)
				s.header = http.Header{}
				for _, hf := range f.RegularFields() {
					s.header.Add(http.CanonicalHeaderKey(hf.Name), hf.Value)
				}
				s.headAt = time.Now()
			}
			s.frames = append(s.frames, "HEADERS")
			if f.StreamEnded() {
				s.end = true
				s.frames = append(s.frames, "END_STREAM")
			}
			c.mu.Unlock()
			if f.StreamEnded() {
				s.finish()
			}
		case *http2.DataFrame:
			s := c.stream(f.StreamID)
			n := len(f.Data())
			c.mu.Lock()
			if s.body.Len() < 64<<10 {
				s.body.Write(f.Data())
			}
			s.n += int64(n)
			if len(s.frames) == 0 || s.frames[len(s.frames)-1] != "DATA" {
				s.frames = append(s.frames, "DATA")
			}
			if f.StreamEnded() {
				s.end = true
				s.frames = append(s.frames, "END_STREAM")
			}
			c.mu.Unlock()
			if c.autoWindow && n > 0 {
				c.write(func() error {
					c.fr.WriteWindowUpdate(0, uint32(n))
					if !f.StreamEnded() {
						return c.fr.WriteWindowUpdate(f.StreamID, uint32(n))
					}
					return nil
				})
			}
			if f.StreamEnded() {
				s.finish()
			}
		case *http2.RSTStreamFrame:
			s := c.stream(f.StreamID)
			c.mu.Lock()
			s.reset, s.code = true, f.ErrCode
			s.frames = append(s.frames, "RST_STREAM "+f.ErrCode.String())
			c.mu.Unlock()
			s.finish()
		case *http2.GoAwayFrame:
			c.mu.Lock()
			c.goaway = &http2.GoAwayFrame{LastStreamID: f.LastStreamID, ErrCode: f.ErrCode}
			c.goawayAt = time.Now()
			c.mu.Unlock()
		}
	}
}

func (c *h2conn) stream(id uint32) *h2stream {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.streams[id]
	if s == nil {
		s = &h2stream{done: make(chan struct{})}
		c.streams[id] = s
	}
	return s
}

func (c *h2conn) write(f func() error) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	return f()
}

// open sends HEADERS with fields on a new stream and returns its id.
func (c *h2conn) open(fields []hpack.HeaderField, end bool) (uint32, error) {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	id := c.next
	c.next += 2
	c.hbuf.Reset()
	for _, f := range fields {
		c.henc.WriteField(f)
	}
	c.stream(id)
	return id, c.fr.WriteHeaders(http2.HeadersFrameParam{StreamID: id, BlockFragment: c.hbuf.Bytes(), EndStream: end, EndHeaders: true})
}

func (c *h2conn) data(id uint32, p []byte, end bool) error {
	return c.write(func() error { return c.fr.WriteData(id, end, p) })
}

func (c *h2conn) ping() error {
	return c.write(func() error { return c.fr.WritePing(false, [8]byte{1}) })
}

// wait waits for the stream to end, be reset, or for the connection to end.
func (c *h2conn) wait(id uint32, d time.Duration) h2stream {
	s := c.stream(id)
	select {
	case <-s.done:
	case <-time.After(d):
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return h2stream{status: s.status, header: s.header.Clone(), body: *bytes.NewBuffer(bytes.Clone(s.body.Bytes())),
		n: s.n, end: s.end, reset: s.reset, code: s.code, frames: cloneStrings(s.frames), headAt: s.headAt}
}

func cloneStrings(s []string) []string { return append([]string(nil), s...) }

// state says how the connection stands: open, or how it ended.
func (c *h2conn) state() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var parts []string
	if c.goaway != nil {
		parts = append(parts, fmt.Sprintf("GOAWAY %v last %d", c.goaway.ErrCode, c.goaway.LastStreamID))
	}
	if c.readErr != nil {
		parts = append(parts, "ended: "+c.readErr.Error())
	} else {
		parts = append(parts, "open")
	}
	return strings.Join(parts, ", ")
}

func h2req(method, path string, extra ...string) []hpack.HeaderField {
	f := []hpack.HeaderField{{Name: ":method", Value: method}, {Name: ":scheme", Value: "http"}, {Name: ":authority", Value: "sealab"}, {Name: ":path", Value: path}}
	for i := 0; i+1 < len(extra); i += 2 {
		f = append(f, hpack.HeaderField{Name: extra[i], Value: extra[i+1]})
	}
	return f
}

func fields(kv ...string) []hpack.HeaderField {
	var f []hpack.HeaderField
	for i := 0; i+1 < len(kv); i += 2 {
		f = append(f, hpack.HeaderField{Name: kv[i], Value: kv[i+1]})
	}
	return f
}
