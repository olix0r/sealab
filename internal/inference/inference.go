// Package inference is the part of the inference service that does not depend
// on the provider: a pass-through of each endpoint of a provider's API, at one origin for each
// kind of credential, which removes every credential of a call and sets the
// credential of its service when the service holds one. docs/epochs/2026-11-20-cornelius.md, "Decisions", "The
// inference service", gives its rules.
//
// A service of the host is one process with one service name, one socket and one key
// file, or no key file when its provider has no rule of a credential. This package holds the relay, the bounds on calls at once, the reader of the count of tokens, the record
// of a call and the use of the key file, which package service reads. A Provider holds what is the
// provider's own: its origin, its endpoints, its rule for the header of a
// credential, its error format and the texts of the description. Packages
// anthropic, openai, antigravity, jev, tinker and llama hold the providers.
//
// The service puts the credential in none of its own log lines, errors or
// descriptions. It passes the provider's body and most of its headers as they
// come, and so trusts the provider not to send a credential back. It leaves
// a request id that holds a run of 8 bytes or more of a credential that the
// call sent upstream (see requestID) out of its log line, and for a call
// with an account login it takes no request id from the provider at all.
package inference

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/textproto"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"tangled.org/olix0r.net/sealab/internal/hop"
	"tangled.org/olix0r.net/sealab/service"
)

// The bounds of time to reach the provider. The bounds of time of an answer
// are the provider's: see Provider.
const (
	dialTimeout = 10 * time.Second
	tlsTimeout  = 10 * time.Second
)

// The bounds on calls at once. A call above a bound gets 429 at once, before
// the service opens the key file or dials the provider. Each call holds a
// connection to the provider, goroutines and buffers of some tens of KiB, for as
// long as its answer lasts.
const (
	DefaultMaxCalls         = 64
	DefaultMaxCallsPerRealm = 16
)

const (
	// partSize is the most of an answer that the service holds at once.
	// The transport's buffers add a few KiB, far below the 1 MiB of
	// docs/realm-contract.md, "What a service does".
	partSize = 32 << 10
	// maxAnswerHead bounds the head of the provider's answer.
	maxAnswerHead = 256 << 10
	// maxRequestID bounds the request id in a log line.
	maxRequestID = 128
	// max1xx bounds the 1xx answers that the service reads and drops
	// before the final answer, as the Linker bounds them.
	max1xx = 5
)

// Provider is what a service knows of the provider whose API it passes on.
// A provider has one endpoint or more, and one origin and one credential for
// each kind of credential.
type Provider struct {
	// Origin is the provider's own address. A service with another
	// Upstream sends its credential there, and logs a warning at its start.
	Origin string
	// Protocol is what a service speaks to its clients, which its
	// description states.
	Protocol string
	// Description is the text of the service's description, and Endpoints are
	// its endpoints. No text holds a credential, and none names a host or a
	// path that holds for one kind of credential alone.
	Description string
	Endpoints   []Endpoint
	// RequestID is the header of the provider's answer that names the call
	// for the provider. For a call with a key, when Service.relay passes the
	// answer, the record holds one of three values: its value; "?" when
	// requestID leaves it out for what it holds; and nothing when the
	// provider gave none, also when its Connection header names this header,
	// because Service.relay removes the headers of one hop before it reads
	// the id. A redirect that Service.relay answers with 502 has none.
	RequestID string
	// HeadTimeout bounds the wait for the head of an answer after the body
	// has gone, and Stillness the time within an answer with no byte. Both
	// must stay below the Linker's 15 minutes of stillness, so that the
	// client gets the service's own answer and not a closed connection.
	HeadTimeout time.Duration
	Stillness   time.Duration
	// Account is a second kind of credential, which a file can hold in place
	// of a key. It is nil for a provider that has one kind.
	Account *Account
	// SetCredential sets key in header, the header of a call from which the
	// service has removed every credential. It returns a Refusal when the
	// provider's rule cannot send key; the call then goes to no provider.
	// It is nil for a provider that has no key: one whose service holds no
	// key file, and one whose only credential is its Account.
	SetCredential func(header http.Header, key []byte) *Refusal
	// Exchange is the rule of a provider whose credential is not the key
	// itself but what the provider gives for the key. It does what
	// SetCredential does, and may call the provider with do, which sends
	// a request to the route of the call. endpoint is the Name of the
	// call's Endpoint, for a provider that wants another credential on some
	// calls. rejected is the header that the provider refused on the
	// previous try of this call, and nil on the first. A provider has
	// Exchange or SetCredential, not both.
	Exchange func(ctx context.Context, do Do, endpoint string, header http.Header, key []byte, rejected http.Header) *Refusal
	// Stale reports whether an answer says that the credential that
	// Exchange set has run out. The service then calls Exchange again with
	// the header that the provider refused, and sends the call once more, if
	// it still holds the whole body: see maxReplay. A nil Stale never
	// sends a call again.
	Stale func(status int, header http.Header) bool
	// WriteError answers with an error of the service's own in the
	// provider's format: it adds its headers to w.Header(), which holds only
	// the service's, writes f.Status and the body, and returns the number of
	// bytes of the body that it wrote.
	WriteError func(w http.ResponseWriter, f Failure) int64
}

// Endpoint is one endpoint of a provider, which the service passes on as one
// endpoint of its own.
type Endpoint struct {
	// Name is the name of the service's endpoint, and Description is the
	// text of its description.
	Name, Description string
	// Path is the provider's path of the endpoint. A call goes to this path
	// with the query of the call, unless the endpoint has a Part: then the
	// value of the Part replaces the "{}" in Path, and the call goes with no
	// query. An endpoint with a Local makes no call. AccountPath is the path
	// of a call with an Account, and Path when it is empty.
	Path, AccountPath string
	// Query says whether the endpoint takes the query of a call, as it comes
	// after "?". A call with a query that it refuses gets 400, and goes to no
	// provider: a provider can read a credential from a query. A nil Query
	// takes any query. A query of "" is no query, and "?" alone is a query that
	// Query refuses.
	Query func(raw string) bool
	// Method is the method of the provider's call. It is POST when empty.
	Method string
	// Part is the name of the one query parameter of the call whose value
	// replaces the "{}" in Path. The value holds letters, digits and "-", "_",
	// ":" and ".", begins with a letter or a digit, and has at most maxPart
	// bytes. A call with another query, with this parameter twice or with none
	// gets 400, and the provider's call has no query. An endpoint with a Part
	// has no Query, and its Path has one "{}".
	Part string
	// Local, when it is not nil, is the whole answer of this endpoint: the
	// body of a 200 answer of JSON. The service makes no call to the provider.
	Local func() []byte
	// Count is the form in which the provider states the count of tokens in
	// the answer of this endpoint. With the zero value the service states no
	// count, and the line of the call says so.
	Count CountForm
}

// NoQuery is the Query of an endpoint that takes no query.
func NoQuery(raw string) bool { return raw == "" }

// Account is a kind of credential that is a login of a person's account, which
// the file holds in a form of its own and which goes to an origin of its own.
// The service reads the file at each call, as for a key, and the kind of the
// file at that call decides which rule serves the call.
type Account struct {
	// Origin is the address that a call with this kind goes to. A service
	// with another Upstream sends the call there instead.
	Origin string
	// MaxFile bounds the file of this kind, in bytes. It must be at least
	// the bound of a key.
	MaxFile int
	// Holds reports whether the content of the file is of this kind and not
	// a key. It is always true for a provider that has no key.
	Holds func(data []byte) bool
	// SetCredential sets the credential that data holds in header, as
	// Provider.SetCredential does for a key. It returns the id of the
	// account that the credential is for, which no line may hold. The
	// service serves the account of the first credential that it sets with
	// success, and refuses a credential of another account.
	SetCredential func(header http.Header, data []byte) (string, *Refusal)
}

// A Refusal is the provider's rule refusing the credential of a call. Record
// goes to the record and Message to the caller. Neither holds a byte of the
// credential: a person can paste a log line where others read it. Status is
// the status of the answer, and 500 when it is zero.
type Refusal struct {
	Record, Message string
	Status          int
	// Answer, when it is not nil, is the provider's own answer, which the call
	// gets in place of an error of the service's own. It holds no credential.
	Answer *Reply
}

// Reply is an answer of the provider that the service holds whole.
type Reply struct {
	Status int
	Header http.Header
	Body   []byte
}

// Do sends a request to the provider on the route of the call, with the
// provider's origin, and returns the answer whole. Its body is at most
// maxReply bytes, and a longer one is an error. The request needs a method, a
// path, a header and a body: Do sets the rest.
type Do func(req *http.Request) (*Reply, error)

// A Failure is an error answer of the service's own.
type Failure struct {
	Status  int
	Message string
	Retry   Retry
}

// Retry says whether another try of the same call can succeed.
type Retry int

const (
	// RetryUnsaid says nothing: the failure is in the caller's call.
	RetryUnsaid Retry = iota
	// RetryLater: another try can succeed without the operator.
	RetryLater
	// RetryNever: another try cannot succeed until the operator acts.
	RetryNever
)

const (
	// maxPart bounds the value of Endpoint.Part.
	maxPart = 256
	// maxReply bounds a Reply.
	maxReply = 64 << 10
	// maxReplay bounds the body that the service keeps to send a call again.
	// A call with a longer body is not sent again, and gets the answer that
	// says the credential is stale.
	maxReplay = 8 << 20
)

// Config is the configuration of one service.
type Config struct {
	// Name is the service name, such as main.anthropic.
	Name string
	// KeyFile is the path of the file that holds the credential. An empty
	// KeyFile means that the service holds no key: it reads no file, sets no
	// credential, and still removes every credential of a call. A provider
	// with a SetCredential, an Exchange or an Account needs a KeyFile, and
	// one with none of them needs none.
	KeyFile string
	// Provider is the provider whose API the service passes on.
	Provider Provider
	// Upstream is the provider's address: a scheme, a host and perhaps a
	// port, with no path. When it is not Provider.Origin, as for a stand-in,
	// every call of every kind goes to this host and to no other. When it is
	// Provider.Origin, a call with a key goes to it, and a call with a login
	// goes to Provider.Account.Origin. The path of a call is Endpoint.Path
	// for a key and Endpoint.AccountPath for a login, in both cases.
	Upstream string
	// MaxCalls bounds the calls at once of the service, and
	// MaxCallsPerRealm those of one caller's realm path. Zero means the
	// default.
	MaxCalls         int
	MaxCallsPerRealm int
	Log              *slog.Logger
	// Dial replaces the dial and the TLS handshake of every route, for a
	// test and for a provider that the service reaches on a unix socket.
	// Its address is the host and port that the route dials, which no
	// header, no member of the key file and no redirect changes.
	Dial func(ctx context.Context, address string) (net.Conn, error)
	// Moved makes the service read the first line of a connection: see
	// service.ReadFirstLine. For a call of such a connection, package service
	// also sends a span with the facts of the call, through the telemetry
	// service of its realm: the Linker reads no trailer there, and the caller
	// does. A service with an endpoint that states a count says first_line,
	// and so gets such connections, only when its realm holds that service at
	// the start.
	Moved bool
	// SpanSocket is the realm socket through which the spans go, and
	// service.RealmSocket when empty.
	SpanSocket string
}

// Service is one service of the host.
type Service struct {
	name     string
	keyFile  string
	provider Provider
	origin   *url.URL
	// account is the way of the calls that carry an Account, or nil.
	account   *route
	log       *slog.Logger
	transport *http.Transport
	stillness time.Duration

	maxCalls, maxCallsPerRealm int
	moved                      bool
	// spans sends the spans of the calls, and is nil unless moved.
	spans *service.SpanSender
	// firstLine says first_line in the description: see Config.Moved.
	firstLine bool
	// mu guards the counts of the calls in progress and accountID.
	mu      sync.Mutex
	calls   int
	byRealm map[string]int
	// accountID is the account of the first Account credential that the
	// service set with success, or empty before it. The service serves that
	// account only: a credential for another account can send a call on a
	// route that is not the one for it.
	accountID string
}

// route is a way to an origin.
type route struct {
	origin    *url.URL
	transport *http.Transport
}

// New checks c and makes the service. It refuses a name that
// service.ValidServedName does not take, a provider that lacks a part, an address that is not an
// origin, and a key file that cannot serve, such as one that the group or
// others can read. It takes an empty KeyFile only with a provider that has no
// SetCredential, no Exchange and no Account, and such a provider only with an
// empty KeyFile. Its error never holds the content of the key file.
func New(c Config) (*Service, error) {
	if !service.ValidServedName(c.Name) {
		return nil, fmt.Errorf("%q is not a service name: %s", c.Name, service.ServedNameForm)
	}
	p := c.Provider
	if _, err := parseOrigin(p.Origin); err != nil || len(p.Endpoints) == 0 || p.RequestID == "" ||
		p.HeadTimeout <= 0 || p.Stillness <= 0 || p.WriteError == nil {
		return nil, errors.New("the provider lacks its origin, its endpoint, its header of a request id, a bound of time or its error format")
	}
	names := map[string]bool{}
	for _, e := range p.Endpoints {
		if e.Name == "" || names[e.Name] || !strings.HasPrefix(e.Path, "/") || e.AccountPath != "" && !strings.HasPrefix(e.AccountPath, "/") {
			return nil, errors.New("an endpoint of the provider lacks its name or its path, or has the name of another")
		}
		if e.Part != "" && (e.Query != nil || strings.Count(e.Path, "{}") != 1) || e.Part == "" && strings.Contains(e.Path, "{}") {
			return nil, errors.New("an endpoint has a Part if and only if its path has one {}, and then it has no Query")
		}
		names[e.Name] = true
	}
	if p.Exchange != nil && p.SetCredential != nil || p.Stale != nil && p.Exchange == nil {
		return nil, errors.New("a provider has an Exchange or a SetCredential, not both, and a Stale only with an Exchange")
	}
	if noKey := c.KeyFile == ""; noKey != (p.SetCredential == nil && p.Account == nil && p.Exchange == nil) {
		return nil, errors.New("a service has a key file if and only if its provider has a rule of a credential or an account")
	}
	origin, err := parseOrigin(c.Upstream)
	if err != nil {
		return nil, err
	}
	c.MaxCalls = cmp.Or(c.MaxCalls, DefaultMaxCalls)
	c.MaxCallsPerRealm = cmp.Or(c.MaxCallsPerRealm, DefaultMaxCallsPerRealm)
	if c.MaxCalls < 0 || c.MaxCallsPerRealm < 0 {
		return nil, errors.New("a bound on calls at once must be at least 1")
	}
	if a := p.Account; a != nil {
		if _, err := parseOrigin(a.Origin); err != nil || a.MaxFile < service.MaxKey || a.Holds == nil || a.SetCredential == nil {
			return nil, errors.New("the provider's account lacks its origin, a bound of its file, its test of the file or its rule of a credential")
		}
	}
	s := &Service{
		name:             c.Name,
		keyFile:          c.KeyFile,
		provider:         p,
		origin:           origin,
		log:              c.Log,
		transport:        newTransport(origin, p.HeadTimeout, c.Dial),
		stillness:        p.Stillness,
		maxCalls:         c.MaxCalls,
		maxCallsPerRealm: c.MaxCallsPerRealm,
		byRealm:          map[string]int{},
		moved:            c.Moved,
	}
	data, account, err := s.load()
	if err != nil {
		return nil, err
	}
	if account {
		// The file's place and mode serve, and its members may not yet. The
		// service starts all the same: a new file can come by a rename.
		if refused := s.setLogin(http.Header{}, data); refused != nil {
			s.log.Warn("the login cannot serve at the start; the service reads the file again at each call", slog.String("reason", refused.Record))
		}
	}
	if a := p.Account; a != nil {
		// A stand-in takes every kind of call. Otherwise each kind has its
		// own origin, and the service dials that host and no other.
		s.account = &route{origin: origin, transport: s.transport}
		if origin.String() == p.Origin {
			if s.account.origin, err = parseOrigin(a.Origin); err != nil {
				return nil, err
			}
			s.account.transport = newTransport(s.account.origin, p.HeadTimeout, c.Dial)
		}
	}
	if origin.String() != p.Origin {
		s.log.Warn("insecure upstream: this service sends every call, with its credential, to an origin that is not the provider's", slog.String("address", origin.String()))
	}
	// After every check, so that a service that New refuses has no sender.
	if c.Moved {
		s.spans = service.NewSpanSender(c.SpanSocket, c.Log)
		// The Linker counts a relayed call by its trailer, and a handed one by
		// its span alone.
		states := slices.ContainsFunc(p.Endpoints, func(e Endpoint) bool { return e.Count != 0 })
		if s.firstLine = !states || s.spans.Reaches(); !s.firstLine {
			c.Log.Warn("the service finds no /telemetry/write at a realm socket: it stays on the relay")
		}
	}
	return s, nil
}

// parseOrigin reads the provider's address. It takes http for a stand-in.
func parseOrigin(s string) (*url.URL, error) {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" || u.Hostname() == "" ||
		u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" {
		return nil, fmt.Errorf("the address %q is not a scheme, http or https, and a host with perhaps a port, without a path", s)
	}
	return &url.URL{Scheme: u.Scheme, Host: u.Host}, nil
}

// newTransport makes the one way to the provider. It dials the host of origin
// whatever address it is asked for, uses no proxy of the environment, speaks
// HTTP/1.1, asks for no compressed answer and decodes none, and follows no
// redirect, because a transport never does and the service calls the
// transport itself.
//
// It keeps no connection: each call dials one, and the connection closes at
// the end of the call. A kept connection is idle between two calls, and Go's
// transport logs the bytes that arrive on an idle connection with the
// standard logger, which writes to the process's standard error and so to the
// journal. See providerConn for the other half of that rule.
//
// A non-nil dial, which is Config.Dial, replaces both dials and the handshake.
func newTransport(origin *url.URL, headTimeout time.Duration, dial func(context.Context, string) (net.Conn, error)) *http.Transport {
	port := origin.Port()
	if port == "" {
		port = map[string]string{"https": "443", "http": "80"}[origin.Scheme]
	}
	target := net.JoinHostPort(origin.Hostname(), port)
	dialer := &net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}
	tlsConfig := &tls.Config{ServerName: origin.Hostname(), MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"}}
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	t := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			c, err := dialer.DialContext(ctx, "tcp", target)
			if err != nil {
				return nil, err
			}
			return newProviderConn(c), nil
		},
		// The service makes the TLS connection itself, so that
		// providerConn wraps the connection that carries HTTP.
		DialTLSContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			c, err := dialer.DialContext(ctx, "tcp", target)
			if err != nil {
				return nil, err
			}
			tc := tls.Client(c, tlsConfig)
			hctx, cancel := context.WithTimeout(ctx, tlsTimeout)
			defer cancel()
			if err := tc.HandshakeContext(hctx); err != nil {
				c.Close()
				return nil, err
			}
			return newProviderConn(tc), nil
		},
		DisableKeepAlives:      true,
		DisableCompression:     true,
		Protocols:              protocols,
		ResponseHeaderTimeout:  headTimeout,
		MaxResponseHeaderBytes: maxAnswerHead,
	}
	if dial != nil {
		fake := func(ctx context.Context, _, _ string) (net.Conn, error) {
			c, err := dial(ctx, target)
			if err != nil {
				return nil, err
			}
			return newProviderConn(c), nil
		}
		t.DialContext, t.DialTLSContext = fake, fake
	}
	return t
}

// providerConn is the connection of one call to the provider.
//
// A read waits until the request begins to go out. Go's transport reads a
// connection from the moment it dials it, and it logs what arrives while it
// expects no answer. It expects one from before it writes the request until
// the answer ends, and with no kept connection the connection then closes.
// So no byte of the provider reaches that log.
//
// It records the head of the answer, so that relay can read which headers
// the provider's Connection header names: http.ReadResponse deletes a
// Connection header that holds "close". Only one goroutine at a time reads
// the connection: the transport's, until RoundTrip returns the head, and then
// the one that reads the body.
type providerConn struct {
	net.Conn
	head          *hop.Recorder
	wrote, closed chan struct{}
	wroteOnce     sync.Once
	closeOnce     sync.Once
}

func newProviderConn(c net.Conn) *providerConn {
	return &providerConn{
		Conn: c,
		// The bound leaves room for the part of the body that arrives
		// with the head.
		head:   hop.NewRecorder(c, maxAnswerHead+4<<10),
		wrote:  make(chan struct{}),
		closed: make(chan struct{}),
	}
}

func (p *providerConn) Read(b []byte) (int, error) {
	select {
	case <-p.wrote:
	case <-p.closed:
		return 0, net.ErrClosed
	}
	return p.head.Read(b)
}

func (p *providerConn) Write(b []byte) (int, error) {
	p.wroteOnce.Do(func() { close(p.wrote) })
	return p.Conn.Write(b)
}

func (p *providerConn) Close() error {
	p.closeOnce.Do(func() { close(p.closed) })
	return p.Conn.Close()
}

// Close sends the spans that wait, within the sender's bound, and closes the
// idle connections to the provider. The transport keeps none, so the second is
// a safeguard.
func (s *Service) Close() {
	if s.spans != nil {
		s.spans.Close()
	}
	s.transport.CloseIdleConnections()
	if s.account != nil {
		s.account.transport.CloseIdleConnections()
	}
}

// load reads the key file. It returns the credential that the file holds, and
// whether the file holds an Account: then the credential is the whole content
// of the file, and otherwise it is a key. A service with no key file reads
// none and returns no credential.
func (s *Service) load() ([]byte, bool, error) {
	if s.keyFile == "" {
		return nil, false, nil
	}
	limit := service.MaxKey
	if a := s.provider.Account; a != nil {
		limit = a.MaxFile
	}
	data, err := service.ReadKeyFile(s.keyFile, limit)
	if err != nil {
		return nil, false, err
	}
	if a := s.provider.Account; a != nil && a.Holds(data) {
		return data, true, nil
	}
	key, err := service.ParseKey(data)
	return key, false, err
}

// setLogin sets the login that data holds in header, by the provider's rule,
// and refuses a login for another account than the first that the service set.
func (s *Service) setLogin(header http.Header, data []byte) *Refusal {
	id, refused := s.provider.Account.SetCredential(header, data)
	if refused != nil {
		return refused
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.accountID == "" {
		s.accountID = id
	}
	if s.accountID != id {
		return &Refusal{
			Record:  "the account of the login changed since the first login that the service read; a restart takes the new account",
			Message: "the login of this service is for another account than the one that it serves; the operator must restart the service to take the new account",
		}
	}
	return nil
}

// Services returns the one service that this Service serves.
func (s *Service) Services() []service.Service {
	var endpoints []service.Endpoint
	for _, e := range s.provider.Endpoints {
		endpoints = append(endpoints, service.Endpoint{
			Name:        e.Name,
			Description: e.Description,
			Call:        service.Stream(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { s.relay(e, w, r) })),
		})
	}
	return []service.Service{{
		Name:        s.name,
		Protocol:    s.provider.Protocol,
		Description: s.provider.Description,
		Endpoints:   endpoints,
		FirstLine:   s.firstLine,
	}}
}

// record is the one log line of a call.
type record struct {
	realm     string
	status    int
	up, down  int64
	requestID string
	// credential is the kind of the credential of the call, for a provider
	// that has two.
	credential string
	// traceID and parentSpanID are the trace of the call and the span that
	// it is below, from the one service.TraceHeader that arrived. Both are
	// empty when the call has none or one that is not valid. The Linker's
	// line of the same relayed call has the same trace, and has this span as
	// its own.
	traceID, parentSpanID string
	err                   string
	// reader reads the count of the answer. It is nil when the call has no
	// reader, and noCount then says why. ended says that the answer ended
	// whole.
	reader  *countReader
	noCount string
	ended   bool
}

// relay passes one call of the endpoint e to the provider and its answer to
// the client.
func (s *Service) relay(e Endpoint, w http.ResponseWriter, r *http.Request) {
	began := time.Now()
	scope, err := service.Scope(r.Context())
	if err != nil {
		service.WriteError(w, err)
		return
	}
	rec := &record{realm: scope.String(), noCount: noAnswer}
	if tp, ok := service.ParseTraceParent(r.Header.Values(service.TraceHeader)); ok {
		rec.traceID, rec.parentSpanID = tp.TraceID, tp.SpanID
	}
	hasBody := r.Body != nil && r.Body != http.NoBody && r.ContentLength != 0
	var up *upBody
	// fail answers with an error of the service's own. An answer that
	// leaves the body unread says that the connection closes. Without it,
	// Go's server reads up to 256 KiB more of the body before it sends the
	// answer, and waits for a client that sends no more.
	fail := func(status int, message string, retry Retry, header http.Header) {
		if hasBody && (up == nil || up.stop()) {
			header.Set("Connection", "close")
		}
		rec.status = status
		rec.down += s.failure(w, Failure{Status: status, Message: message, Retry: retry}, header)
	}
	defer func() {
		if up != nil {
			rec.up = up.count()
		}
		attrs := []any{
			slog.String("realm", rec.realm),
			slog.Int("status", rec.status),
			slog.Duration("duration", time.Since(began)),
			slog.Int64("bytes_up", rec.up),
			slog.Int64("bytes_down", rec.down),
			slog.String("request_id", rec.requestID),
		}
		if rec.credential != "" {
			attrs = append(attrs, slog.String("credential", rec.credential))
		}
		if rec.traceID != "" {
			attrs = append(attrs, slog.String("trace_id", rec.traceID), slog.String("parent_span_id", rec.parentSpanID))
		}
		if rec.reader != nil {
			var facts []service.Fact
			if rec.ended {
				rec.reader.End()
				facts, rec.noCount = rec.reader.Result()
			} else {
				rec.noCount = noEnd
			}
			for _, f := range facts {
				if service.FactsOf(r.Context()).Add(f.Key, f.Value) {
					attrs = append(attrs, slog.String(f.Key, f.Value))
				}
			}
		}
		if rec.noCount != "" {
			attrs = append(attrs, slog.String("no_count", rec.noCount))
		}
		s.log.Info("call", append(attrs, slog.String("error", rec.err))...)
	}()

	path, query := e.Path, r.URL.RawQuery
	if e.Part != "" {
		id, ok := partOf(e.Part, r.URL)
		if !ok {
			rec.err = "the call lacks its " + e.Part + ", or it is not valid, or the call has another query"
			fail(http.StatusBadRequest, "this endpoint takes the query "+e.Part+"=ID, with an ID of letters, digits, - _ : and . alone", RetryUnsaid, http.Header{})
			return
		}
		path, query = strings.Replace(path, "{}", id, 1), ""
	}
	if e.Query != nil && (r.URL.ForceQuery && r.URL.RawQuery == "" || !e.Query(r.URL.RawQuery)) {
		rec.err = "the call has a query, which the endpoint does not take"
		fail(http.StatusBadRequest, "this endpoint does not take the query of this call", RetryUnsaid, http.Header{})
		return
	}

	if e.Local != nil {
		body := e.Local()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		n, _ := w.Write(body)
		rec.status, rec.down, rec.noCount = http.StatusOK, int64(n), noForm
		return
	}

	release, bound := s.admit(rec.realm)
	if release == nil {
		rec.err = "the bound of " + bound + " is reached"
		fail(http.StatusTooManyRequests, "the sealab inference service has reached its bound of "+bound, RetryLater,
			http.Header{"Retry-After": {"1"}})
		return
	}
	defer release()

	key, account, err := s.load()
	if err != nil {
		rec.err = err.Error()
		// Another try cannot succeed until the operator acts.
		fail(http.StatusInternalServerError, "the inference service cannot read the key of this service; the operator must repair it", RetryNever, http.Header{})
		return
	}
	header := outboundHeader(r.Header)
	to := &route{origin: s.origin, transport: s.transport}
	var refused *Refusal
	if s.provider.Account != nil {
		rec.credential = "key"
	}
	if account {
		rec.credential = "account"
		to, refused = s.account, s.setLogin(header, key)
		if e.AccountPath != "" {
			path = e.AccountPath
		}
	} else if s.provider.SetCredential != nil {
		refused = s.provider.SetCredential(header, key)
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	// refuse answers a refusal of the provider's rule of a credential, and
	// reports whether there was one. Unless the refusal says another status,
	// it has the same status as a key file that cannot serve: another try
	// cannot succeed until the operator acts.
	refuse := func(refused *Refusal) bool {
		if refused == nil {
			return false
		}
		rec.err = refused.Record
		if a := refused.Answer; a != nil {
			down := w.Header()
			clear(down)
			for name, values := range a.Header {
				down[name] = values
			}
			down.Set("Content-Length", strconv.Itoa(len(a.Body)))
			if hasBody && (up == nil || up.stop()) {
				down.Set("Connection", "close")
			}
			w.WriteHeader(a.Status)
			n, _ := w.Write(a.Body)
			rec.status, rec.down = a.Status, int64(n)
			return true
		}
		fail(cmp.Or(refused.Status, http.StatusInternalServerError), refused.Message, RetryNever, http.Header{})
		return true
	}
	if s.provider.Exchange != nil {
		refused = s.provider.Exchange(ctx, s.do(to), e.Name, header, key, nil)
	}
	// creds is every credential that the call sends upstream: the key, and
	// each value that SetCredential, Exchange or the login set in a header.
	creds := [][]byte{key}
	sent := func(h http.Header) {
		base := outboundHeader(r.Header)
		for name, values := range h {
			for _, v := range values {
				if !slices.Contains(base[name], v) {
					creds = append(creds, []byte(v))
				}
			}
		}
	}
	sent(header)
	if refuse(refused) {
		return
	}

	if hasBody {
		up = &upBody{src: r.Body, length: r.ContentLength, done: make(chan struct{})}
		if s.provider.Stale != nil {
			up.keepMax = maxReplay
		}
		defer up.release()
	}
	var wrote atomic.Bool
	var conn atomic.Pointer[providerConn]
	var informational atomic.Int32
	trace := &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			if pc, ok := info.Conn.(*providerConn); ok {
				conn.Store(pc)
			}
		},
		Got1xxResponse: func(int, textproto.MIMEHeader) error {
			if informational.Add(1) > max1xx {
				return errTooMany1xx
			}
			return nil
		},
		WroteRequest: func(httptrace.WroteRequestInfo) { wrote.Store(true) },
	}
	out := s.outbound(httptrace.WithClientTrace(ctx, trace), e.Method, to.origin, path, query, header, up)

	resp, err := to.transport.RoundTrip(out)
	if err == nil && s.provider.Stale != nil && s.provider.Stale(resp.StatusCode, resp.Header) {
		if again, ok := up.replay(); ok {
			resp.Body.Close()
			wrote.Store(false)
			conn.Store(nil)
			informational.Store(0)
			fresh := outboundHeader(r.Header)
			refused := s.provider.Exchange(ctx, s.do(to), e.Name, fresh, key, header)
			sent(fresh)
			if refuse(refused) {
				return
			}
			if up = again; up != nil {
				defer up.release()
			}
			out = s.outbound(httptrace.WithClientTrace(ctx, trace), e.Method, to.origin, path, query, fresh, up)
			resp, err = to.transport.RoundTrip(out)
		} else {
			// The call cannot go again, but the credential is no good: the
			// provider must not meet it on the next call. The result is
			// the provider's rule's own business, and the caller gets the
			// answer that it has.
			s.provider.Exchange(ctx, s.do(to), e.Name, outboundHeader(r.Header), key, header)
		}
	}
	if err != nil {
		var ne net.Error
		switch {
		case r.Context().Err() != nil:
			rec.err = "the client went away"
		case up != nil && up.failed():
			rec.err = "the body broke off"
			fail(http.StatusBadRequest, "the body of the call broke off", RetryUnsaid, http.Header{})
		case wrote.Load() && errors.As(err, &ne) && ne.Timeout():
			rec.err = "the answer did not begin in time: " + diagnosis(err)
			fail(http.StatusGatewayTimeout, "the provider's answer did not begin within "+to.transport.ResponseHeaderTimeout.String(), RetryLater, http.Header{})
		default:
			rec.err = "the provider cannot be reached: " + diagnosis(err)
			fail(http.StatusBadGateway, "the inference service cannot reach the provider", RetryLater, http.Header{})
		}
		return
	}
	defer resp.Body.Close()

	pc := conn.Load()
	var named []string
	ok := pc != nil
	if ok {
		named, ok = pc.head.Connection(int(informational.Load()))
		pc.head.Done()
	}
	switch {
	case !ok:
		rec.err = "the provider cannot be reached: the head of the answer cannot be read again"
		fail(http.StatusBadGateway, "the inference service cannot reach the provider", RetryLater, http.Header{})
		return
	case resp.StatusCode == http.StatusSwitchingProtocols || resp.StatusCode >= 300 && resp.StatusCode < 400:
		// A service never redirects, and the service follows no
		// redirect to another host.
		rec.err = fmt.Sprintf("the provider answered %d, which the service does not pass", resp.StatusCode)
		fail(http.StatusBadGateway, "the provider answered with a redirect, which the inference service does not follow", RetryLater, http.Header{})
		return
	}

	down := w.Header()
	for name, values := range resp.Header {
		down[name] = values
	}
	for _, name := range named {
		down.Del(name)
	}
	hop.Remove(down)
	removeScope(down)
	down.Del("Content-Length")
	ok2xx := resp.StatusCode >= 200 && resp.StatusCode < 300
	// A trailer needs an answer with no Content-Length.
	if resp.ContentLength >= 0 && bodyAllowed(resp.StatusCode) && !ok2xx {
		down.Set("Content-Length", strconv.FormatInt(resp.ContentLength, 10))
	}
	if !account {
		// A login holds more than a header can echo, and the service cannot
		// tell which part a provider may send back: the record takes no id
		// from the provider for a call with a login.
		rec.requestID = requestID(down.Get(s.provider.RequestID), creds...)
	}
	if account && resp.StatusCode == http.StatusUnauthorized {
		// The service knows only that its own check let the call out.
		rec.err = "the backend refused the account login"
	}
	if up != nil && up.stop() {
		// The provider answered before the body ended. The service reads
		// no more of the body, so the connection cannot carry another
		// request.
		down.Set("Connection", "close")
	}
	switch {
	case e.Count == 0:
		rec.noCount = noForm
	case !ok2xx:
		rec.noCount = noStatus
	case !identity(resp.Header.Values("Content-Encoding")):
		rec.noCount = noEncoding
	default:
		mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
		rec.reader, rec.noCount = newCountReader(e.Count, mt == "text/event-stream"), ""
	}
	w.WriteHeader(resp.StatusCode)
	rec.status = resp.StatusCode
	rc := http.NewResponseController(w)
	if err := rc.Flush(); err != nil {
		rec.err = "the client went away"
		return
	}

	var stalled atomic.Bool
	timer := time.AfterFunc(s.stillness, func() { stalled.Store(true); cancel() })
	defer timer.Stop()
	buf := make([]byte, partSize)
	for {
		n, err := resp.Body.Read(buf)
		timer.Reset(s.stillness)
		if n > 0 {
			m, werr := w.Write(buf[:n])
			rec.down += int64(m)
			if werr != nil || rc.Flush() != nil {
				rec.err = "the client went away"
				return
			}
			if rec.reader != nil {
				rec.reader.Write(buf[:m])
			}
		}
		if err == io.EOF {
			rec.ended = true
			return
		}
		if err != nil {
			switch {
			case stalled.Load():
				rec.err = "the answer broke off: no byte arrived for " + s.stillness.String()
			case r.Context().Err() != nil:
				rec.err = "the client went away"
				return
			default:
				rec.err = "the answer broke off: " + diagnosis(err)
			}
			// The status is sent, so no error answer can follow. The
			// server cuts the connection, and the client learns that the
			// answer is incomplete.
			panic(http.ErrAbortHandler)
		}
	}
}

var errTooMany1xx = errors.New("too many informational answers")

// admit counts a call of the realm path realm, and returns the end of the
// call. When the call would pass a bound, it counts nothing, and returns nil
// and the bound. The count is by the exact realm path: in this epoch, the
// realms below a realm have bounds of their own.
func (s *Service) admit(realm string) (func(), string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.calls >= s.maxCalls:
		return nil, fmt.Sprintf("%d calls at once for this service", s.maxCalls)
	case s.byRealm[realm] >= s.maxCallsPerRealm:
		return nil, fmt.Sprintf("%d calls at once for the caller's realm", s.maxCallsPerRealm)
	}
	s.calls++
	s.byRealm[realm]++
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.calls--
		if s.byRealm[realm]--; s.byRealm[realm] == 0 {
			delete(s.byRealm, realm)
		}
	}, ""
}

// diagnosis names the kind of a failure on the way to the provider in a
// fixed text, for the record. The text of such an error can quote bytes of
// the provider, such as a malformed line of the head of an answer, and a
// provider that echoes its request puts the key there. So no log line holds
// the text of the error itself.
func diagnosis(err error) string {
	var (
		op     *net.OpError
		dns    *net.DNSError
		errno  syscall.Errno
		cert   *tls.CertificateVerificationError
		record tls.RecordHeaderError
		ne     net.Error
	)
	text := "the connection broke, or the answer is not one of HTTP/1.1"
	switch {
	case errors.Is(err, hop.ErrHeadTooLarge):
		text = "the head of the answer is too large"
	case errors.Is(err, errTooMany1xx):
		text = "too many informational answers"
	case errors.As(err, &cert):
		text = "the provider's certificate does not verify"
	case errors.As(err, &record):
		text = "the provider does not speak TLS"
	case errors.As(err, &dns):
		text = "the provider's name does not resolve"
	case errors.As(err, &errno):
		text = errno.Error()
	case errors.As(err, &ne) && ne.Timeout():
		text = "a timeout"
	case errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF):
		text = "the provider closed the connection early"
	case errors.As(err, &op) && op.Op == "remote error":
		text = "the provider sent a TLS alert"
	}
	if errors.As(err, &op) && op.Op != "remote error" {
		text = op.Op + ": " + text
	}
	return text
}

// outboundHeader returns the end-to-end headers of a call without any
// credential and without the trace context, for the request to the provider.
func outboundHeader(in http.Header) http.Header {
	header := in.Clone()
	hop.Remove(header)
	hop.RemoveOwn(header)
	for name := range header {
		if IsCredential(name) || isTraceContext(name) {
			delete(header, name)
		}
	}
	// The transport writes these from the fields of the request.
	header.Del("Host")
	header.Del("Content-Length")
	// The transport waits for no 100 Continue.
	header.Del("Expect")
	// The service reads the count of tokens from the answer, so the provider
	// must not compress it. A call with no Accept-Encoding accepts any
	// encoding.
	header.Set("Accept-Encoding", "identity")
	// The transport adds a User-Agent of its own unless the header is
	// present, and writes none when it is empty.
	if _, ok := header["User-Agent"]; !ok {
		header["User-Agent"] = []string{""}
	}
	return header
}

// outbound returns the request to the provider: the method, the provider's
// path, its query, header, which outboundHeader made and the
// provider's rule gave the credential of the service, and the body.
func (s *Service) outbound(ctx context.Context, method string, origin *url.URL, path, query string, header http.Header, up *upBody) *http.Request {
	u := &url.URL{Scheme: origin.Scheme, Host: origin.Host, Path: path, RawQuery: query}
	out := (&http.Request{
		Method:     cmp.Or(method, http.MethodPost),
		URL:        u,
		Proto:      "HTTP/1.1",
		ProtoMajor: 1,
		ProtoMinor: 1,
		Header:     header,
		Host:       origin.Host,
		Body:       http.NoBody,
	}).WithContext(ctx)
	if up != nil {
		out.Body = up
		out.ContentLength = up.length
		if up.length < 0 {
			out.TransferEncoding = []string{"chunked"}
		}
	}
	return out
}

// The rule of a credential: the one list of what the service removes from a
// call. A name is compared without case, and with "_" read as "-", because
// some servers read X-Api_Key as X-Api-Key. A header is a credential when its
// name holds one of credentialParts, or when its last word is "token", as in
// X-Auth-Token, X-Session-Token and Private-Token. "token" as another word,
// or "tokens", names a count of the model's tokens, such as X-Token-Count or
// X-Max-Tokens, and such a header passes.
//
// Authorization, Proxy-Authorization, X-Api-Key and Cookie are among the
// headers that the rule removes. It removes too much rather than pass a
// client's credential on. The rule is the same for every provider, so each
// provider's package must show that no header of its format that a client
// needs matches it, as package anthropic does for anthropic-version and
// anthropic-beta.
var (
	credentialParts    = []string{"auth", "api-key", "apikey", "secret", "password", "credential", "cookie", "signature"}
	credentialLastWord = "token"
)

// IsCredential reports whether a header of this name can carry a credential.
func IsCredential(name string) bool {
	n := strings.ReplaceAll(strings.ToLower(name), "_", "-")
	for _, p := range credentialParts {
		if strings.Contains(n, p) {
			return true
		}
	}
	return n == credentialLastWord || strings.HasSuffix(n, "-"+credentialLastWord)
}

// RemoveNamed removes each header of names from h, in any case of letters and
// with "_" for "-", as a server reads a name. A name is lower-case and has "-".
// A provider uses it for the headers that select an account, which IsCredential
// does not match.
func RemoveNamed(h http.Header, names []string) {
	for name := range h {
		if slices.Contains(names, strings.ReplaceAll(strings.ToLower(name), "_", "-")) {
			delete(h, name)
		}
	}
}

// isTraceContext reports whether name is a header that carries the trace
// context of a call, or what a tracing system passes along it. The trace of
// a call names sealab's own spans, and the provider is outside the host, so
// the relay sends it none of the three.
func isTraceContext(name string) bool {
	return strings.EqualFold(name, service.TraceHeader) || strings.EqualFold(name, service.TraceStateHeader) || strings.EqualFold(name, service.BaggageHeader)
}

func removeScope(h http.Header) {
	for name := range h {
		if strings.EqualFold(name, service.ScopeHeader) {
			delete(h, name)
		}
	}
}

func bodyAllowed(status int) bool {
	return status >= 200 && status != http.StatusNoContent && status != http.StatusNotModified
}

// requestID returns the provider's request id for a log line: at most
// maxRequestID bytes of visible ASCII, or "?" for any other value, and for a
// value that holds a run of minKeyRun bytes of a credential, or the whole
// credential when it is shorter: a provider that sends a part of a credential
// back must not write it into the log. The credentials are the key and
// whatever else the call sent upstream. A service with no key has none to
// leak.
func requestID(v string, creds ...[]byte) string {
	if len(v) > maxRequestID || leaks(v, creds) {
		return "?"
	}
	for i := 0; i < len(v); i++ {
		if v[i] <= 0x20 || v[i] > 0x7e {
			return "?"
		}
	}
	return v
}

// minKeyRun is the length of a run of the key that a request id may not hold.
// A key that is shorter is one run, and the id may not hold all of it.
const minKeyRun = 8

func leaks(v string, creds [][]byte) bool {
	for _, key := range creds {
		n := min(minKeyRun, len(key))
		for i := 0; n > 0 && i+n <= len(key); i++ {
			if strings.Contains(v, string(key[i:i+n])) {
				return true
			}
		}
	}
	return false
}

// failure answers with f, an error of the service's own, in the provider's
// format, with the headers of header and the provider's, and no others, and
// returns the number of bytes of the body that it wrote.
func (s *Service) failure(w http.ResponseWriter, f Failure, header http.Header) int64 {
	h := w.Header()
	clear(h)
	for name, values := range header {
		h[name] = values
	}
	return s.provider.WriteError(w, f)
}

// WriteJSON answers with status and v as one line of JSON, and returns the
// number of bytes of the body. A provider writes its error with it.
func WriteJSON(w http.ResponseWriter, status int, v any) int64 {
	body, _ := json.Marshal(v)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	n, _ := w.Write(append(body, '\n'))
	return int64(n)
}

// upBody is the client's body as the transport reads it.
//
// When the provider answers before the body has ended, stop closes the gate:
// a later Read waits until the call ends and then fails, and a Read in
// progress drops what it read. A Read must not fail at once instead: the
// transport takes a failed read of the body for a broken connection, and
// closes it, which cuts the answer that the provider is sending.
//
// A body of known length ends at its length: upBody then answers io.EOF
// itself, and never reads the client's body again. The transport reads once
// more after the last byte, to find a body longer than its length, and that
// read can come after the answer has begun.
type upBody struct {
	src    io.Reader
	length int64

	mu      sync.Mutex
	n       int64
	ended   bool
	stopped bool
	err     error
	done    chan struct{}
	once    sync.Once
	// keepMax, when it is above zero, bounds the part of the body that
	// kept holds, for replay. over says that the body passed the bound.
	keepMax int
	kept    []byte
	over    bool
}

var errStopped = errors.New("the provider answered before the body ended")

func (b *upBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	if b.stopped {
		b.mu.Unlock()
		<-b.done
		return 0, errStopped
	}
	if b.length >= 0 && b.n >= b.length {
		b.ended = true
		b.mu.Unlock()
		return 0, io.EOF
	}
	if b.length >= 0 && int64(len(p)) > b.length-b.n {
		p = p[:b.length-b.n]
	}
	b.mu.Unlock()
	n, err := b.src.Read(p)
	b.mu.Lock()
	if b.stopped {
		b.mu.Unlock()
		<-b.done
		return 0, errStopped
	}
	b.n += int64(n)
	if b.keepMax > 0 && !b.over {
		if len(b.kept)+n > b.keepMax {
			b.over, b.kept = true, nil
		} else {
			b.kept = append(b.kept, p[:n]...)
		}
	}
	if err == io.EOF || b.length >= 0 && b.n >= b.length {
		b.ended = true
	}
	if err != nil && err != io.EOF {
		b.err = err
	}
	b.mu.Unlock()
	return n, err
}

// Close does not close the client's body: the server owns it.
func (b *upBody) Close() error { return nil }

// replay returns a body that holds the same bytes, to send the call again,
// and reports whether it can: the body must have ended whole within the
// bound. A call with no body, which is a nil upBody, can always be sent
// again.
func (b *upBody) replay() (*upBody, bool) {
	if b == nil {
		return nil, true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.ended || b.stopped || b.over || b.keepMax == 0 || b.err != nil {
		return nil, false
	}
	return &upBody{src: bytes.NewReader(b.kept), length: int64(len(b.kept)), keepMax: b.keepMax, done: make(chan struct{})}, true
}

// stop closes the gate unless the body has ended, and reports whether it did.
func (b *upBody) stop() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.ended {
		b.stopped = true
	}
	return b.stopped
}

// release ends a Read that waits at the gate.
func (b *upBody) release() { b.once.Do(func() { close(b.done) }) }

func (b *upBody) failed() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.err != nil
}

func (b *upBody) count() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.n
}

// identity reports whether the Content-Encoding values of an answer name no
// encoding: none, or only identity.
func identity(values []string) bool {
	for _, v := range values {
		for _, e := range strings.Split(v, ",") {
			if e = strings.TrimSpace(e); e != "" && !strings.EqualFold(e, "identity") {
				return false
			}
		}
	}
	return true
}

// partOf returns the value of the one query parameter name of u, if the query
// holds it once and holds nothing else, and the value is an id that a path may
// carry: letters, digits and "-", "_", ":" and ".", with a letter or a digit
// first, so that it is never "." or "..".
func partOf(name string, u *url.URL) (string, bool) {
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil || len(q) != 1 || len(q[name]) != 1 {
		return "", false
	}
	v := q[name][0]
	if v == "" || len(v) > maxPart {
		return "", false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case i > 0 && (c == '-' || c == '_' || c == ':' || c == '.'):
		default:
			return "", false
		}
	}
	return v, true
}

// do makes the Do of a call on the route to: one request to the provider, with
// the same transport as the call, and its answer, whole.
func (s *Service) do(to *route) Do {
	return func(req *http.Request) (*Reply, error) {
		req = req.Clone(req.Context())
		req.URL.Scheme, req.URL.Host, req.Host = to.origin.Scheme, to.origin.Host, to.origin.Host
		req.Header.Set("Accept-Encoding", "identity")
		if _, ok := req.Header["User-Agent"]; !ok {
			req.Header["User-Agent"] = []string{""}
		}
		var conn atomic.Pointer[providerConn]
		req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
			GotConn: func(info httptrace.GotConnInfo) {
				if pc, ok := info.Conn.(*providerConn); ok {
					conn.Store(pc)
				}
			},
		}))
		resp, err := to.transport.RoundTrip(req)
		if err != nil {
			return nil, errors.New(diagnosis(err))
		}
		defer resp.Body.Close()
		if pc := conn.Load(); pc != nil {
			pc.head.Done()
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxReply+1))
		if err != nil || len(body) > maxReply {
			return nil, errors.New("the answer of the provider broke off or is too long")
		}
		return &Reply{Status: resp.StatusCode, Header: resp.Header, Body: body}, nil
	}
}
