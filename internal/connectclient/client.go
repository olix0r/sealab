// Package connectclient is the client of sealab.olix0r.net/connect/v1
// (docs/reference/connect.md): it asks the Linker for a name on the realm's
// socket, and speaks on the connection that the Linker hands to the server. It
// keeps the bounds and the time limits of sealab's clients, and the error form
// of package service.
package connectclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// The bounds and the time limits of sealab's clients.
const (
	// MaxAnswer bounds an answer that a client reads whole.
	MaxAnswer = 16 << 20
	// MaxLargeAnswer bounds an answer that holds a whole listing: the views
	// of sealab top, and the refs of a repository of git.
	MaxLargeAnswer = 64 << 20
	// MaxErrorBody bounds what a client reads of an answer to learn its
	// error.
	MaxErrorBody = 64 << 10
	// CallTimeout bounds one call of a view of sealab top.
	CallTimeout = 10 * time.Second
)

// DecodeError returns the error that answer holds in the form that
// service.WriteError writes, or nil. The form has a code and a message, both
// text; an object with a code alone is another format's.
func DecodeError(answer []byte) *service.Error {
	var shape struct {
		Code    *string `json:"code"`
		Message *string `json:"message"`
	}
	if json.Unmarshal(answer, &shape) != nil || shape.Code == nil || shape.Message == nil || *shape.Code == "" {
		return nil
	}
	return &service.Error{Code: *shape.Code, Message: *shape.Message}
}

// servicePath is the name of the service of discovery.
const servicePath = "/sys/service"

type keepAbsentKey struct{}

// KeepAbsent returns ctx whose calls take the Client's last not_found of the
// ask of /sys/service as their own: they do not ask again. It is for the reads
// of one command or of one start, which take place at one time. A caller that
// runs on, such as a view, must see a later bind, so it calls without it.
func KeepAbsent(ctx context.Context) context.Context {
	return context.WithValue(ctx, keepAbsentKey{}, true)
}

// Client asks on one realm socket, and keeps its connections to each service
// that it calls.
//
// It is an http.RoundTripper for a request of the form
// http://sealab/SERVICE/ENDPOINT. It asks for SERVICE and sends /ENDPOINT on
// the connection. GET / is List of /sys/service, and GET of a path is its
// Describe. GET /@ID:PATH is Describe of PATH in the realm ID, which the host
// alone reads. A refusal of the ask is the answer of the request, with the
// refusal's status and body, and so is a redirect of a server, as
// unavailable.
//
// The client speaks HTTP/1.1, and HTTP/2 on a wire of h2c when HTTP2 asks for
// it. Over HTTP/2 a connection carries many calls, and the client asks for one
// more only when each that it holds is full or ended. Over HTTP/1.1 it carries
// one, so a call beside a held call asks for one more connection. Calls that
// find nothing held that can carry them share one ask, and each stops waiting
// at the end of its own context.
type Client struct {
	// HTTP2 asks for HTTP/2 where the wire is h2c. It is for a caller that
	// runs many calls at once on one name: each connection takes one of the
	// name's places. Set it before the first call.
	HTTP2 bool

	socket, traceParent string

	mu       sync.Mutex
	services map[string]*held
}

// New returns a client of the realm socket. traceParent is the value of
// Traceparent of each ask, or empty for none.
func New(socket, traceParent string) *Client {
	if _, ok := service.ParseTraceParent([]string{traceParent}); !ok {
		traceParent = ""
	}
	return &Client{socket: socket, traceParent: traceParent, services: map[string]*held{}}
}

// held is what a Client keeps of one service. Client.mu guards it.
type held struct {
	// conns are the connections of HTTP/2.
	conns []*http.ClientConn
	// transport is the pool of the connections of HTTP/1.1, or nil.
	transport *http.Transport
	// first is the connection of the ask that made transport, until the
	// transport takes it.
	first chan *Conn
	// asking is the ask under way, or nil.
	asking *asking
	// absent is the not_found of the last ask of /sys/service, for the calls
	// of KeepAbsent, or nil. No other failure says that the realm lacks it.
	absent error
}

// asking is an ask that calls wait for.
type asking struct {
	done   chan struct{}
	cancel context.CancelFunc
	// waiting counts the calls that wait: the last to leave ends the ask.
	waiting int
	// err is why the ask gave no connection. It is set before done closes.
	err error
}

var errClosed = errors.New("the client is closed")

// reserve returns what carries one more call, or nil when the client must ask.
func (h *held) reserve() http.RoundTripper {
	h.conns = slices.DeleteFunc(h.conns, func(cc *http.ClientConn) bool { return cc.Err() != nil })
	for _, cc := range h.conns {
		if cc.Reserve() == nil {
			return cc
		}
	}
	if h.transport != nil {
		return h.transport
	}
	return nil
}

// Close closes each connection that no call uses, and ends each ask.
func (c *Client) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, h := range c.services {
		if h.asking != nil {
			h.asking.cancel()
			h.asking = nil
		}
		for _, cc := range h.conns {
			if cc.InFlight() == 0 {
				cc.Close()
			}
		}
		h.close()
	}
	c.services = map[string]*held{}
}

// close drops the pool of HTTP/1.1.
func (h *held) close() {
	if h.transport == nil {
		return
	}
	select {
	case conn := <-h.first:
		conn.Close()
	default:
	}
	h.transport.CloseIdleConnections()
	h.transport = nil
}

// RoundTrip implements http.RoundTripper.
func (c *Client) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodGet {
		return c.discover(req)
	}
	i := strings.LastIndex(req.URL.Path, "/")
	return c.on(req, req.URL.Path[:max(i, 0)], req.URL.Path[i+1:])
}

// discover reads the list or a description from /sys/service.
func (c *Client) discover(req *http.Request) (*http.Response, error) {
	path := req.URL.Path
	endpoint, body := "List", []byte("{}")
	if path != "/" {
		endpoint = "Describe"
		in := struct {
			Realm   string `json:"realm,omitempty"`
			Service string `json:"service"`
		}{Service: path}
		if ref, ok := strings.CutPrefix(path, "/@"); ok {
			id, below, _ := strings.Cut(ref, ":")
			in.Realm, in.Service = id, "/"+below
		}
		body, _ = json.Marshal(in)
	}
	call, err := http.NewRequestWithContext(req.Context(), http.MethodPost, "http://sealab/", strings.NewReader(string(body)))
	if err != nil {
		return nil, err
	}
	call.Header = req.Header.Clone()
	call.Header.Set("Content-Type", "application/json")
	rt, err := c.transport(req.Context(), servicePath)
	var refused *Refusal
	switch {
	case errors.As(err, &refused) && refused.Err.Code == service.NotFound && path != "/" && !strings.HasPrefix(path, "/@"):
		// The realm holds no discovery: the service describes itself.
		direct := req.Clone(req.Context())
		resp, err := c.on(direct, path, "")
		if err != nil || resp.StatusCode != http.StatusOK {
			return resp, err
		}
		return named(resp, path)
	case errors.As(err, &refused):
		return refused.response(req), nil
	case err != nil:
		return nil, err
	}
	return c.send(call, rt, servicePath, endpoint)
}

// maxDescription bounds a description that a service gives of itself, as the
// Linker bounds one.
const maxDescription = 256 << 10

// named returns resp, the description that a service gives of itself, with the
// path by which the realm holds the service in place of the service's own name,
// as Describe of /sys/service gives it. Each other byte stays.
func named(resp *http.Response, path string) (*http.Response, error) {
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxDescription+1))
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	if len(body) > maxDescription {
		return nil, fmt.Errorf("the description of %s has more than %d bytes", path, maxDescription)
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.Token()
	for dec.More() {
		key, _ := dec.Token()
		var value json.RawMessage
		if dec.Decode(&value) != nil {
			break
		}
		if key == "service" {
			end := int(dec.InputOffset())
			name, _ := json.Marshal(path)
			body = slices.Concat(body[:end-len(value)], name, body[end:])
			break
		}
	}
	resp.Body, resp.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	resp.Header.Del("Content-Length")
	return resp, nil
}

// on sends req to the endpoint of the service at path.
func (c *Client) on(req *http.Request, path, endpoint string) (*http.Response, error) {
	rt, err := c.transport(req.Context(), path)
	if err == nil {
		return c.send(req, rt, path, endpoint)
	}
	if req.Body != nil {
		req.Body.Close()
	}
	var refused *Refusal
	if errors.As(err, &refused) {
		return refused.response(req), nil
	}
	return nil, err
}

// send sends req as /endpoint on a connection of the service at path.
func (c *Client) send(req *http.Request, rt http.RoundTripper, path, endpoint string) (*http.Response, error) {
	out := req.Clone(req.Context())
	out.URL.Scheme, out.URL.Host = "http", "sealab"
	out.URL.Path, out.URL.RawPath, out.URL.Opaque = "/"+endpoint, "", ""
	out.Host = "sealab"
	resp, err := roundTrip(rt, out)
	var refused *Refusal
	if errors.As(err, &refused) {
		// The transport asked for one more connection, and the Linker
		// refused it: the name is asked for anew by the next call.
		c.forget(path, rt)
		return refused.response(req), nil
	}
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		// A caller that follows it sends its call to a service that the
		// server names.
		resp.Body.Close()
		refused = &Refusal{http.StatusServiceUnavailable, &service.Error{Code: service.Unavailable,
			Message: "the service " + path + " answered with a redirect, and the client follows none"}}
		return refused.response(req), nil
	}
	resp.Request = req
	return resp, nil
}

// roundTrip sends req on rt. A server that stops, or that ends an idle
// connection, can close a kept connection of HTTP/1.1 at the moment when a call
// takes it. When no byte of the call went out, the server did not see it, so
// roundTrip sends it again, on another connection. http.Transport does that for
// the methods without an effect alone. A call whose body cannot be read again
// (no GetBody) keeps its error.
func roundTrip(rt http.RoundTripper, req *http.Request) (*http.Response, error) {
	for {
		var kept *answered
		out := req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
			GotConn: func(info httptrace.GotConnInfo) {
				kept = nil
				if a, ok := info.Conn.(*answered); ok && info.Reused {
					a.begin()
					kept = a
				}
			},
		}))
		resp, err := rt.RoundTrip(out)
		if err == nil || kept == nil || req.Context().Err() != nil || !kept.unsent() {
			return resp, err
		}
		if req.Body != nil && req.Body != http.NoBody {
			if req.GetBody == nil {
				return nil, err
			}
			body, bodyErr := req.GetBody()
			if bodyErr != nil {
				return nil, err
			}
			req = req.Clone(req.Context())
			req.Body = body
		}
	}
}

// forget drops what the client keeps of the service at path, when it still
// keeps rt for it.
func (c *Client) forget(path string, rt http.RoundTripper) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if h := c.services[path]; h != nil && h.transport != nil && http.RoundTripper(h.transport) == rt {
		h.close()
	}
}

// transport returns what carries one call to the service at path, and asks for
// the service first when the client keeps nothing that can.
func (c *Client) transport(ctx context.Context, path string) (http.RoundTripper, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for {
		h := c.services[path]
		if h == nil {
			h = &held{}
			c.services[path] = h
		}
		if rt := h.reserve(); rt != nil {
			return rt, nil
		}
		if h.absent != nil && ctx.Value(keepAbsentKey{}) != nil {
			return nil, h.absent
		}
		a := h.asking
		if a == nil {
			a = c.start(ctx, path, h)
		}
		a.waiting++
		c.mu.Unlock()
		select {
		case <-a.done:
		case <-ctx.Done():
		}
		c.mu.Lock()
		a.waiting--
		if err := ctx.Err(); err != nil {
			if a.waiting == 0 && h.asking == a {
				a.cancel()
				h.asking = nil
			}
			return nil, err
		}
		if a.err != nil {
			return nil, a.err
		}
	}
}

// start asks for the service at path, for every call that waits for h. The ask
// keeps the values of ctx and not its end: the call that started it can leave
// while others wait. The caller holds c.mu.
func (c *Client) start(ctx context.Context, path string, h *held) *asking {
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	a := &asking{done: make(chan struct{}), cancel: cancel}
	h.asking = a
	go func() {
		defer cancel()
		conn, err := c.ask(ctx, path, nil)
		var cc *http.ClientConn
		var pool *http.Transport
		var first chan *Conn
		switch {
		case err != nil:
		case conn.Wire == WireH2C && c.HTTP2:
			cc, err = clientConn(ctx, conn)
		// Each server of h2c takes HTTP/1.1 too.
		case conn.Wire == WireH2C, conn.Wire == WireHTTP1:
			first = make(chan *Conn, 1)
			first <- conn
			pool = c.pool(path, first)
		default:
			conn.Close()
			err = fmt.Errorf("the name %s gives %s, and not HTTP", path, conn.Wire)
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		defer close(a.done)
		if h.asking != a {
			// No call waits, or the client closed.
			if err == nil {
				conn.Close()
			}
			a.err = errClosed
			return
		}
		h.asking = nil
		h.absent = nil
		var refused *Refusal
		if path == servicePath && errors.As(err, &refused) && refused.Err.Code == service.NotFound {
			h.absent = err
		}
		switch {
		case cc != nil:
			h.conns = append(h.conns, cc)
		case pool != nil:
			h.transport, h.first = pool, first
		}
		a.err = err
	}()
	return a
}

// streamWindow bounds what an HTTP/2 connection holds of one answer that its
// caller has not read.
const streamWindow = 32 << 10

// clientConn speaks HTTP/2 by prior knowledge on conn.
func clientConn(ctx context.Context, conn *Conn) (*http.ClientConn, error) {
	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	t := &http.Transport{
		DialContext:        func(context.Context, string, string) (net.Conn, error) { return conn, nil },
		Protocols:          protocols,
		DisableCompression: true,
		HTTP2:              &http.HTTP2Config{MaxReceiveBufferPerStream: streamWindow},
	}
	cc, err := t.NewClientConn(ctx, "http", "sealab:80")
	if err != nil {
		conn.Close()
	}
	return cc, err
}

// idleTimeout is how long the client keeps a connection of HTTP/1.1 that has no
// call. It is below the bound of a server of package service, two minutes, so
// that the client closes first and no call meets the server's close.
const idleTimeout = 90 * time.Second

// pool returns the transport of the HTTP/1.1 connections of the service at
// path. It takes the connection of first, and then asks for each more.
func (c *Client) pool(path string, first chan *Conn) *http.Transport {
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	return &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			select {
			case conn := <-first:
				return &answered{Conn: conn}, nil
			default:
			}
			conn, err := c.ask(ctx, path, nil)
			if err != nil {
				return nil, err
			}
			if conn.Wire == WireFrames || conn.Wire == WireH2C && c.HTTP2 {
				conn.Close()
				return nil, &Refusal{http.StatusServiceUnavailable, &service.Error{Code: service.Unavailable,
					Message: "the server of " + path + " now speaks " + conn.Wire}}
			}
			return &answered{Conn: conn}, nil
		},
		Protocols:          protocols,
		DisableCompression: true,
		// An HTTP/1.1 connection carries one call, and the calls that run at
		// once each keep theirs. 32 is the bound on the connections to an
		// address of sealab proxy, and so on the calls that it passes on at
		// once for a kind without HTTP2.
		MaxIdleConnsPerHost: 32,
		IdleConnTimeout:     idleTimeout,
	}
}

// answered is a connection of HTTP/1.1 on which a write does not fail after
// the server closed it. http.Transport gives up a call at a failed write, also
// when the server's answer waits to be read: the read says how the call ends.
// The first write of a call on a kept connection is the exception: the server
// has nothing to answer yet, so its failure shows that the call did not go out.
type answered struct {
	net.Conn

	mu sync.Mutex
	// kept says that a call took the connection after another call, and that
	// no byte of it went out yet.
	kept bool
	// dead says that no more may go out: the call goes on another connection.
	dead bool
}

// begin notes that a call takes the kept connection.
func (a *answered) begin() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.kept = true
}

// unsent says whether no byte of the call that began went out, and if so, lets
// none go out later.
func (a *answered) unsent() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.dead = a.dead || a.kept
	return a.kept
}

func (a *answered) Write(p []byte) (int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.dead {
		return 0, net.ErrClosed
	}
	n, err := a.Conn.Write(p)
	if n > 0 {
		a.kept = false
	}
	if !a.kept && (errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET)) {
		return len(p), nil
	}
	return n, err
}

// Refusal is the answer to an ask that does not switch: the status, and the
// error of its body.
type Refusal struct {
	Status int
	Err    *service.Error
}

func (r *Refusal) Error() string { return r.Err.Error() }

func (r *Refusal) Unwrap() error { return r.Err }

// response is the refusal as the answer of req.
func (r *Refusal) response(req *http.Request) *http.Response {
	_, body := service.EncodeError(r.Err)
	body = append(body, '\n')
	return &http.Response{
		StatusCode: r.Status, Status: strconv.Itoa(r.Status) + " " + http.StatusText(r.Status),
		Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header:        http.Header{"Content-Type": {"application/json"}, "Content-Length": {strconv.Itoa(len(body))}},
		Body:          readCloser(body),
		ContentLength: int64(len(body)),
		Request:       req,
	}
}

type clientsKey struct{}

// clients are the clients of one run of a command, one for each socket.
type clients struct {
	traceParent string
	mu          sync.Mutex
	bySocket    map[string]*Client
}

// untraced holds the clients of each context that With did not make.
var untraced = &clients{bySocket: map[string]*Client{}}

// With returns ctx with clients of its own, whose asks have traceParent as the
// value of Traceparent.
func With(ctx context.Context, traceParent string) context.Context {
	return context.WithValue(ctx, clientsKey{}, &clients{traceParent: traceParent, bySocket: map[string]*Client{}})
}

// CloseAll closes each client of ctx, which With made.
func CloseAll(ctx context.Context) {
	all, ok := ctx.Value(clientsKey{}).(*clients)
	if !ok {
		return
	}
	all.mu.Lock()
	defer all.mu.Unlock()
	for _, c := range all.bySocket {
		c.Close()
	}
}

// From returns the client of socket that ctx holds. For a ctx that With did not
// make, it returns a shared client, whose asks have no Traceparent.
func From(ctx context.Context, socket string) *Client {
	all, ok := ctx.Value(clientsKey{}).(*clients)
	if !ok {
		all = untraced
	}
	all.mu.Lock()
	defer all.mu.Unlock()
	if all.bySocket[socket] == nil {
		all.bySocket[socket] = New(socket, all.traceParent)
	}
	return all.bySocket[socket]
}
