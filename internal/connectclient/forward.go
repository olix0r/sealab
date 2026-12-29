package connectclient

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"tangled.org/olix0r.net/sealab/internal/hop"
	"tangled.org/olix0r.net/sealab/service"
)

// Forward is a handler that sends each request on rt, with its method, path,
// query and headers, and passes the answer as it arrives. It passes no trailer
// and no header of sealab's, and refuses a redirect. A call that gets no answer
// is unavailable. A writer with CallerLeft learns of a client that left before
// the answer.
//
// The caller removes the headers of sealab's from the request.
func Forward(rt http.RoundTripper) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		// The answer can begin before the body ends.
		rc.EnableFullDuplex()
		out := r.Clone(r.Context())
		out.RequestURI = ""
		// Close is the word of the client's hop. Passed on, it retires the
		// connection of HTTP/2 that other calls share.
		out.Close = false
		out.URL.Scheme, out.URL.Host = "http", "sealab"
		hop.Remove(out.Header)
		if _, ok := out.Header["User-Agent"]; !ok {
			out.Header.Set("User-Agent", "")
		}
		var body *gate
		if r.Body != nil && r.Body != http.NoBody && r.ContentLength != 0 {
			body = &gate{src: r.Body}
			out.Body = body
		} else {
			out.Body = nil
		}
		fail := func(message string) {
			if body != nil && !body.ended() && r.ProtoMajor == 1 {
				w.Header().Set("Connection", "close")
			}
			service.WriteError(w, service.Errorf(service.Unavailable, "%s", message))
		}
		// A read of the body that the answer left ends before the handler
		// returns: the server owns the body then.
		defer func() {
			if body != nil && !body.ended() && rc.SetReadDeadline(time.Unix(1, 0)) == nil {
				body.stop()
			}
		}()
		resp, err := rt.RoundTrip(out)
		if l, ok := w.(interface{ CallerLeft() }); ok && context.Cause(r.Context()) == context.Canceled {
			l.CallerLeft()
		}
		if err != nil {
			fail("the service cannot be reached")
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 300 && resp.StatusCode < 400 || resp.StatusCode == http.StatusSwitchingProtocols {
			fail("the service answered with a redirect or an upgrade")
			return
		}
		header := w.Header()
		for name, values := range resp.Header {
			if !strings.EqualFold(name, "Trailer") {
				header[name] = values
			}
		}
		hop.Remove(header)
		hop.RemoveOwn(header)
		if body != nil && !body.ended() && r.ProtoMajor == 1 {
			header.Set("Connection", "close")
		}
		w.WriteHeader(resp.StatusCode)
		err = rc.Flush()
		if err == nil || errors.Is(err, http.ErrNotSupported) {
			err = passOn(w, rc, resp.Body)
		}
		if err != nil {
			// The status is sent: cut the connection, so that the client
			// learns that the answer is incomplete.
			panic(http.ErrAbortHandler)
		}
	})
}

// passOn copies src to w, and flushes after each part.
func passOn(w io.Writer, rc *http.ResponseController, src io.Reader) error {
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return werr
			}
			if ferr := rc.Flush(); ferr != nil && !errors.Is(ferr, http.ErrNotSupported) {
				return ferr
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// gate is a client's body as a transport reads it: after stop, no read reaches
// it.
type gate struct {
	// reading is held through each read, and done guards the two flags.
	reading, done sync.Mutex
	src           io.Reader
	eof, stopped  bool
}

var errStopped = errors.New("the call ended")

func (g *gate) Read(p []byte) (int, error) {
	g.reading.Lock()
	defer g.reading.Unlock()
	g.done.Lock()
	stopped := g.stopped
	g.done.Unlock()
	if stopped {
		return 0, errStopped
	}
	n, err := g.src.Read(p)
	if err == io.EOF {
		g.done.Lock()
		g.eof = true
		g.done.Unlock()
	}
	return n, err
}

// Close does not close the client's body: the server owns it.
func (g *gate) Close() error { return nil }

func (g *gate) ended() bool {
	g.done.Lock()
	defer g.done.Unlock()
	return g.eof
}

// stop refuses each later read, and waits for the read that runs.
func (g *gate) stop() {
	g.done.Lock()
	g.stopped = true
	g.done.Unlock()
	g.reading.Lock()
	defer g.reading.Unlock()
}
