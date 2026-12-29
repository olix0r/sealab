// Package connectclient is the client of sealab.olix0r.net/connect/v1
// (docs/reference/connect.md): it asks the Linker for a name on the realm's
// socket, and speaks on the connection that the Linker hands to the server. It
// keeps the bounds and the time limits of sealab's clients, and the error form
// of package service.
//
// The switch SwitchEnv turns it on. Without it, a client of sealab sends each
// request to the Linker, which relays it.
package connectclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// SwitchEnv is the variable that turns this client on: its value is "1".
const SwitchEnv = "SEALAB_CONNECT"

// Enabled reports whether value, the value of SwitchEnv, turns this client on.
func Enabled(value string) bool { return value == "1" }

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

// Client asks on one realm socket, and keeps one connection to each service
// that it calls.
//
// It is an http.RoundTripper for a request in the form that the relay takes:
// http://sealab/SERVICE/ENDPOINT. It asks for SERVICE and sends /ENDPOINT on
// the connection. GET / is List of /sys/service, and GET of a path is its
// Describe. A refusal of the ask is the answer of the request, with the
// refusal's status and body.
//
// Over HTTP/2 a connection carries many calls. Over HTTP/1.1 it carries one,
// so a call beside a held call asks for one more connection.
type Client struct {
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

// held is what a Client keeps of one service: the transport of the wire that
// the first ask gave.
type held struct {
	mu        sync.Mutex
	transport *http.Transport
	// first is the connection of the first ask, until the transport takes it.
	first chan *Conn
}

// Close closes each connection that no call uses.
func (c *Client) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, h := range c.services {
		h.mu.Lock()
		h.close()
		h.mu.Unlock()
	}
	c.services = map[string]*held{}
}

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
}

// RoundTrip implements http.RoundTripper.
func (c *Client) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodGet {
		return c.discover(req)
	}
	i := strings.LastIndex(req.URL.Path, "/")
	return c.on(req, req.URL.Path[:max(i, 0)], req.URL.Path[i+1:])
}

// discover reads what a GET of the relay reads.
func (c *Client) discover(req *http.Request) (*http.Response, error) {
	path := req.URL.Path
	endpoint, body := "List", []byte("{}")
	if path != "/" {
		endpoint = "Describe"
		body, _ = json.Marshal(struct {
			Service string `json:"service"`
		}{path})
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
	case errors.As(err, &refused) && refused.Err.Code == service.NotFound && path != "/":
		// The realm holds no discovery: the service describes itself.
		direct := req.Clone(req.Context())
		return c.on(direct, path, "")
	case errors.As(err, &refused):
		return refused.response(req), nil
	case err != nil:
		return nil, err
	}
	return c.send(call, rt, servicePath, endpoint)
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
func (c *Client) send(req *http.Request, rt *http.Transport, path, endpoint string) (*http.Response, error) {
	out := req.Clone(req.Context())
	out.URL.Scheme, out.URL.Host = "http", "sealab"
	out.URL.Path, out.URL.RawPath, out.URL.Opaque = "/"+endpoint, "", ""
	out.Host = "sealab"
	resp, err := rt.RoundTrip(out)
	var refused *Refusal
	if errors.As(err, &refused) {
		// The transport asked for one more connection, and the Linker
		// refused it: the name is asked for anew by the next call.
		c.forget(path, rt)
		return refused.response(req), nil
	}
	if resp != nil {
		resp.Request = req
	}
	return resp, err
}

// forget drops what the client keeps of the service at path, when it still
// keeps rt for it.
func (c *Client) forget(path string, rt *http.Transport) {
	c.mu.Lock()
	h := c.services[path]
	c.mu.Unlock()
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.transport == rt {
		h.close()
		h.transport = nil
	}
}

// transport returns the transport of the service at path, and asks for it
// first when the client keeps none.
func (c *Client) transport(ctx context.Context, path string) (*http.Transport, error) {
	c.mu.Lock()
	h := c.services[path]
	if h == nil {
		h = &held{}
		c.services[path] = h
	}
	c.mu.Unlock()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.transport != nil {
		return h.transport, nil
	}
	conn, err := c.ask(ctx, path, nil)
	if err != nil {
		return nil, err
	}
	protocols := new(http.Protocols)
	switch conn.Wire {
	case WireH2C:
		protocols.SetUnencryptedHTTP2(true)
	case WireHTTP1:
		protocols.SetHTTP1(true)
	default:
		conn.Close()
		return nil, fmt.Errorf("the name %s gives %s, and not HTTP", path, conn.Wire)
	}
	first := make(chan *Conn, 1)
	first <- conn
	wire := conn.Wire
	h.first = first
	h.transport = &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			select {
			case conn := <-first:
				return conn, nil
			default:
			}
			conn, err := c.ask(ctx, path, nil)
			if err != nil {
				return nil, err
			}
			if conn.Wire != wire {
				conn.Close()
				return nil, &Refusal{http.StatusServiceUnavailable, &service.Error{Code: service.Unavailable,
					Message: "the server of " + path + " now speaks " + conn.Wire}}
			}
			return conn, nil
		},
		Protocols:          protocols,
		DisableCompression: true,
		// An HTTP/1.1 connection carries one call, and the calls that run at
		// once each keep theirs.
		MaxIdleConnsPerHost: 32,
	}
	return h.transport, nil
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

// With turns this client on for ctx: From then gives a client, with
// traceParent as the value of Traceparent of its asks.
func With(ctx context.Context, traceParent string) context.Context {
	return context.WithValue(ctx, clientsKey{}, &clients{traceParent: traceParent, bySocket: map[string]*Client{}})
}

// From returns the client of socket that ctx holds, or nil when ctx has none:
// the caller then takes the relay.
func From(ctx context.Context, socket string) *Client {
	all, ok := ctx.Value(clientsKey{}).(*clients)
	if !ok {
		return nil
	}
	all.mu.Lock()
	defer all.mu.Unlock()
	if all.bySocket[socket] == nil {
		all.bySocket[socket] = New(socket, all.traceParent)
	}
	return all.bySocket[socket]
}
