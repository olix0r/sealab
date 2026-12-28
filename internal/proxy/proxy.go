// Package proxy is the entry wrapper of a task's container, for the programs
// that need a provider's address. It serves a local address for each kind of
// provider that the realm holds, and maps each call to a call of the realm's
// name on the realm socket. Then it runs one command as a child, stays the
// container's first process, and exits with the command's status.
// docs/epochs/2026-11-20-cornelius.md, "Decisions", "A model call", gives the
// rule of the mapping. The package knows no program that it serves: a Kind
// holds the facts of one provider, with the provider's own handler of its
// wire, and the general parts take every word of the provider's from the
// kind. A further kind is one entry of Kinds. It needs a handler of its own only
// when its wire is no call of a method and a path that a Call states.
package proxy

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"tangled.org/olix0r.net/sealab/internal/find"
	"tangled.org/olix0r.net/sealab/internal/hop"
	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/internal/inbox"
	"tangled.org/olix0r.net/sealab/internal/inference/anthropic"
	"tangled.org/olix0r.net/sealab/internal/inference/antigravity"
	"tangled.org/olix0r.net/sealab/internal/inference/tinker"
	"tangled.org/olix0r.net/sealab/internal/linker"
	"tangled.org/olix0r.net/sealab/internal/paths"
	"tangled.org/olix0r.net/sealab/internal/printable"
	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/service"
)

const (
	// Name is the name under which the binary runs as the proxy.
	Name = runner.ProxyName
	// DefaultKillAfter is how long the proxy waits for the command after it
	// passed on a stop, before it kills the command. It is below the 10
	// seconds that the Runner's stop gives the container.
	DefaultKillAfter = 8 * time.Second
	// DefaultDir is the directory of the unix addresses. It is below /tmp,
	// which every task can write: a tmpfs of the task, so that the path is
	// the same in every task and no task shares it with another.
	DefaultDir = "/tmp/sealab-proxy"
	// ReadTimeout bounds each read of the realm socket. To GET /, the Linker
	// answers after at most its own bound, so the read waits for that bound
	// and a margin: a read that gives up first reads nothing from a healthy
	// realm that holds one slow service.
	ReadTimeout = linker.DescribeTimeout + 2*time.Second
)

// Kind is one kind of provider that the proxy can serve. A kind is one entry
// of Kinds. The general parts name no kind. Code that serves a purpose of its
// own looks a kind up by its name with Lookup, as the guide of "sealab skill"
// does for the kinds anthropic and openai.
type Kind struct {
	// Name is the name of the kind, which also makes the variable that
	// names the realm's service: see ServiceVar.
	Name string
	// Protocol is the protocol that the realm's name must have. The proxy
	// finds the kind by its name, and the protocol only catches a name that
	// is bound to a service of another API: it grants nothing.
	Protocol string
	// DefaultService is the realm's name when the variable is not set.
	DefaultService string
	// Network and Address are the local address. For "unix", Address is a
	// file name in the directory of the addresses; for "tcp", a host and a
	// port.
	Network, Address string
	// Calls are the calls of the provider on the address, one or more.
	// Warmup is the path of the client's warm-up request, which the address
	// answers itself. A kind whose client sends no warm-up has "" for Warmup.
	Calls  []Call
	Warmup string
	// Connections bounds the open connections to the address. Zero means
	// MaxConnections. A kind whose client runs many calls at once, each on a
	// connection of its own, sets a higher bound.
	Connections int
	// Failure is the body of an error in the provider's own error format,
	// for a status, a code and one message. The code is sealab's own, or the
	// proxy's: a form that has no member for it leaves it out.
	Failure func(status int, code, message string) any
	// Handler is the provider's own handler of its wire. It maps the
	// provider's calls to calls of the realm's name service on the realm
	// socket, and notes each failure. It takes what is the provider's from
	// the kind k that it serves.
	Handler func(k Kind, socket, service string, notes *Notes) http.Handler
}

// Call is one call of a provider: the path of the call on the address, and the
// endpoint of the realm's name that it reaches. Method is the method of the
// call, POST when empty. A call with a Part ends its Path in "/", and the rest
// of the request's path is the ID: the call reaches the endpoint with the query
// Part=ID, and the request's own query after it.
type Call struct {
	Path, Endpoint string
	Method, Part   string
}

// method returns the method of the call.
func (c Call) method() string {
	return cmp.Or(c.Method, http.MethodPost)
}

// match reports whether the request is a call c, and returns the query that
// the call has at the realm socket. An ID holds no "/" and no "..", and is not
// empty: the service checks the rest of it.
func (c Call) match(r *http.Request) (query string, ok bool) {
	if r.Method != c.method() || r.URL.RawPath != "" {
		return "", false
	}
	if c.Part == "" {
		return r.URL.RawQuery, r.URL.Path == c.Path
	}
	id, found := strings.CutPrefix(r.URL.Path, c.Path)
	if !found || id == "" || strings.Contains(id, "/") || strings.Contains(id, "..") {
		return "", false
	}
	query = c.Part + "=" + url.QueryEscape(id)
	if r.URL.RawQuery != "" {
		query += "&" + r.URL.RawQuery
	}
	return query, true
}

// Handle makes the handler of the kind for the realm's name service.
func (k Kind) Handle(socket, service string, notes *Notes) http.Handler {
	return k.Handler(k, socket, service, notes)
}

// Error answers in the provider's own error format, with the status and with
// the code and the message of Failure.
func (k Kind) Error(w http.ResponseWriter, status int, code, message string) {
	body, _ := json.Marshal(k.Failure(status, code, message))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(body)
}

// Kinds are the kinds of provider that the proxy knows.
var Kinds = []Kind{{
	Name:           "anthropic",
	Protocol:       anthropic.Protocol,
	DefaultService: "anthropic",
	Network:        "unix",
	Address:        "anthropic.sock",
	Calls:          []Call{{Path: "/v1/messages", Endpoint: anthropic.EndpointName}},
	Warmup:         "/api/hello",
	Failure:        anthropicFailure,
	Handler:        relayHandler,
}, {
	// No package of the repository holds the service of this protocol on this
	// base, so the entry holds the strings. The client speaks to no unix
	// socket, so the address is a port of the loopback, which is the
	// task's own.
	Name:           "openai",
	Protocol:       "openai.com/responses/v1",
	DefaultService: "openai",
	Network:        "tcp",
	Address:        "127.0.0.1:11811",
	Calls:          []Call{{Path: "/v1/responses", Endpoint: "Responses"}},
	Failure:        openAIFailure,
	Handler:        relayHandler,
}, {
	// The client dials an origin, and speaks to no unix socket, so the address
	// is a port of the loopback. The paths are the provider's own, as the
	// provider of the service states them.
	Name:           "antigravity",
	Protocol:       antigravity.Protocol,
	DefaultService: "antigravity",
	Network:        "tcp",
	Address:        "127.0.0.1:11812",
	Calls:          antigravityCalls(),
	Failure:        googleFailure,
	Handler:        relayHandler,
}, {
	// The SDK takes one base address, so the address is a port of the
	// loopback. The paths are /api/v1/ and the provider's path below its base.
	Name:           "tinker",
	Protocol:       tinker.Protocol,
	DefaultService: "tinker",
	Network:        "tcp",
	Address:        "127.0.0.1:11813",
	Calls:          tinkerCalls(),
	Connections:    TinkerConnections,
	Failure:        tinkerFailure,
	Handler:        relayHandler,
}}

// tinkerCalls are the calls of the SDK: each endpoint of the provider of the
// service, at /api/v1/ and its path below the provider's base. A path that ends
// in "{}" is a call with the Part of the endpoint.
func tinkerCalls() []Call {
	var calls []Call
	for _, e := range tinker.Provider(nil).Endpoints {
		path := "/api/v1/" + strings.TrimPrefix(e.Path, tinker.Base)
		path, _ = strings.CutSuffix(path, "{}")
		calls = append(calls, Call{Path: path, Endpoint: e.Name, Method: e.Method, Part: e.Part})
	}
	return calls
}

// antigravityCalls are the calls of agy: each endpoint of the provider of the
// service, at its path.
func antigravityCalls() []Call {
	var calls []Call
	for _, e := range antigravity.Provider(nil).Endpoints {
		calls = append(calls, Call{Path: e.Path, Endpoint: e.Name})
	}
	return calls
}

// Lookup returns the kind of that name.
func Lookup(name string) (Kind, bool) {
	for _, k := range Kinds {
		if k.Name == name {
			return k, true
		}
	}
	return Kind{}, false
}

// ServiceVar is the variable that names the realm's service for the kind.
func (k Kind) ServiceVar() string {
	return "SEALAB_PROXY_" + strings.ToUpper(k.Name) + "_SERVICE"
}

// MaxConnections bounds the open connections to an address, unless the kind
// sets its own bound. A client holds one connection for a whole run, and a few
// more while it retries; the bound leaves a margin above that, and keeps a tool
// that opens connections in a loop from holding the proxy's descriptors.
const MaxConnections = 32

// TinkerConnections is the bound for the kind tinker. The SDK runs up to 400
// calls at once, and over HTTP/1.1 each call holds a connection, a long poll
// for up to about 45 seconds. The bound leaves a margin above 400.
const TinkerConnections = 512

// bound returns the bound on the open connections to the address of the kind.
func (k Kind) bound() int {
	return cmp.Or(k.Connections, MaxConnections)
}

// ErrServed is what Listen returns for an address that another sealab-proxy of
// the container serves already, for the same kind and the same name of the
// realm: see probe. That program owns the address: the caller serves nothing
// at it, and removes nothing of it.
var ErrServed = errors.New("the address is served already")

// LocalAddress is the address at which the kind is served: for "unix", the
// file Address in dir, the directory of the addresses, and else Address.
func (k Kind) LocalAddress(dir string) string {
	if k.Network == "unix" {
		return filepath.Join(dir, k.Address)
	}
	return k.Address
}

// Listen makes the kind's address for the realm's name service. For a unix
// address, it makes dir with the mode 0700 when it is not there, and refuses a
// dir that is a link or that another user owns. A socket at the path that
// refuses a connect is stale, and Listen replaces it. An address that another
// program holds is served already only when that program answers as a proxy of
// the same kind for the same name, and Listen then returns ErrServed. A holder
// of another name, or a program that is no proxy, is a failed listen: a second
// proxy must not send its calls to another service than the one that it chose.
// The address is ready once Listen returns, so that a program that starts later
// finds it.
func (k Kind) Listen(dir, service string) (net.Listener, error) {
	addr := k.LocalAddress(dir)
	if k.Network == "unix" {
		if err := inbox.MakeDir(dir); err != nil {
			return nil, err
		}
		// The kernel limits the path of a unix socket to 107 bytes.
		if len(addr) > 107 {
			return nil, fmt.Errorf("the path of the address %s is longer than 107 bytes", addr)
		}
		if info, err := os.Lstat(addr); err == nil && info.Mode().Type() == os.ModeSocket {
			conn, err := net.DialTimeout("unix", addr, time.Second)
			if err == nil {
				conn.Close()
			}
			// Only a refusal says that nobody listens. Any other answer is a
			// program that runs: it is served already only when it is a proxy
			// of this name.
			if !errors.Is(err, syscall.ECONNREFUSED) {
				return nil, k.heldBy(addr, service, fmt.Errorf("cannot listen at the address %s of the kind %s: a program that is no %s holds it", addr, k.Name, Name))
			}
			os.Remove(addr)
		}
	}
	ln, err := net.Listen(k.Network, addr)
	if err != nil {
		err = fmt.Errorf("cannot listen at the address %s of the kind %s: %w", addr, k.Name, err)
		if k.Network == "tcp" && errors.Is(err, syscall.EADDRINUSE) {
			return nil, k.heldBy(addr, service, err)
		}
		return nil, err
	}
	return ln, nil
}

// serve serves h on ln with the rules of a realm socket: the Linker's own
// listener and server, with the kind's bound in place of a realm's bound, and
// the stillness still. The Linker's server speaks HTTP/2 too, and this one is
// set to HTTP/1.1 alone. It bounds the head of a request, and passes
// "OPTIONS *" to h, which answers it with a 404 like any other request. A connection above the bound gets unavailable
// in the kind's own error format, and the client retries it as any 503.
func serve(ln net.Listener, k Kind, h http.Handler, still time.Duration) *http.Server {
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := linker.NewServer(h, nil)
	srv.Protocols = new(http.Protocols)
	srv.Protocols.SetHTTP1(true)
	go srv.Serve(linker.BoundListener(ln, k.bound(), still, "the proxy's address "+ln.Addr().String(), quiet, k.Failure))
	return srv
}

// relayHandler serves the address of a kind whose wire is a call of each of its
// Calls, which the realm's service answers. A kind with a Warmup answers it too.
// A request that is one of the kind's Calls, with any query, becomes a POST
// of /NAME/ENDPOINT of that call with that query on the realm socket, also when
// the call of the provider is a GET. The body and the answer
// pass as they arrive, through the code of the Linker's relay, which holds at
// most 32 KiB of either and frames the hop anew. A call on the socket of the
// name goes to the service or to the Linker, as the Linker decided for the
// connection.
// An error of sealab's own reaches the client in the provider's format; see
// translator. The handler answers every other request itself, in the
// provider's error format, and sends nothing else to the socket.
func relayHandler(k Kind, socket, name string, notes *Notes) http.Handler {
	relay := linker.Upstream(socket)
	// The name's own socket takes each call at its endpoint alone. A Linker
	// with no sockets of calls makes none. The Linker makes and removes a
	// socket also while the task runs, so each call looks again.
	own := filepath.Join(filepath.Dir(socket), "call", name+".sock")
	direct := linker.Upstream(own)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var endpoint, query string
		matched := slices.ContainsFunc(k.Calls, func(c Call) bool {
			q, ok := c.match(r)
			endpoint, query = c.Endpoint, q
			return ok
		})
		switch {
		case matched:
			out := r.Clone(r.Context())
			// The realm socket takes a call with POST alone, and the service
			// makes the call of the provider's own method.
			out.Method = http.MethodPost
			out.URL = &url.URL{Path: find.URL(name, endpoint), RawQuery: query}
			// The relay goes to a provider, so no header of sealab's passes. The
			// Linker sets the one scope.
			hop.RemoveOwn(out.Header)
			tr := &translator{ResponseWriter: w, kind: k, service: name, endpoint: endpoint}
			// A relay that panics has cut the answer: the panic goes
			// on, and finish does not run.
			to := relay
			if info, err := os.Stat(own); err == nil && info.Mode()&os.ModeSocket != 0 {
				out.URL.Path = find.URL(endpoint)
				to = direct
			}
			to.ServeHTTP(tr, out)
			tr.finish(notes)
		case k.Warmup != "" && r.Method == http.MethodHead && r.RequestURI == k.Warmup:
			// The client's warm-up, matched exactly. It is not sent
			// over a unix socket, and the Linker refuses HEAD.
			w.WriteHeader(http.StatusOK)
		default:
			k.Error(w, http.StatusNotFound, "not_found",
				k.notFoundMark(name)+" and nothing else; "+r.Method+" "+r.URL.Path+" does not reach the realm")
		}
	})
}

// anthropicFailure is the body of an error in Anthropic's format. It has no
// member for the code.
func anthropicFailure(status int, _, message string) any {
	return map[string]any{
		"type":  "error",
		"error": map[string]string{"type": anthropicErrorType(status), "message": message},
	}
}

// tinkerFailure is the body of an error in the form of the Tinker service's own
// failures. It has no member for the code.
func tinkerFailure(_ int, _, message string) any {
	return map[string]string{"detail": message}
}

// googleFailure is the body of an error in Google's format. It has no member
// for the code.
func googleFailure(status int, _, message string) any {
	return antigravity.ErrorBody(status, message)
}

// openAIFailure is the body of an error in OpenAI's format, with the code.
func openAIFailure(status int, code, message string) any {
	return map[string]any{"error": map[string]any{
		"message": message, "type": openAIErrorType(status), "param": nil, "code": code,
	}}
}

// openAIErrorType is the type of OpenAI's error for a status.
func openAIErrorType(status int) string {
	switch {
	case status == http.StatusUnauthorized:
		return "authentication_error"
	case status == http.StatusForbidden:
		return "permission_error"
	case status == http.StatusTooManyRequests:
		return "rate_limit_error"
	case status >= 500:
		return "server_error"
	}
	return "invalid_request_error"
}

// anthropicErrorType is the type of the provider's error for a status.
func anthropicErrorType(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "invalid_request_error"
	case http.StatusUnauthorized:
		return "authentication_error"
	case http.StatusForbidden:
		return "permission_error"
	case http.StatusNotFound:
		return "not_found_error"
	case http.StatusRequestEntityTooLarge:
		return "request_too_large"
	case http.StatusTooManyRequests:
		return "rate_limit_error"
	}
	return "api_error"
}

// maxSealabError is the most of an error answer that the proxy holds back,
// to learn whether it is an error of sealab's own. The Linker's errors are one
// short line. An answer above it is not sealab's, and passes as it arrives.
const maxSealabError = 4 << 10

// translator passes an answer through, except an error of sealab's own: the
// Linker's, or the relay's when the socket cannot be reached. The client
// expects the provider's format, and reads sealab's {"code","message"} as a
// wrong model. So the translator holds an answer until its end when it can be
// sealab's: a status of 400 or more, the content type application/json, and a
// body of at most maxSealabError. It then gives the client the kind's error
// format with the same status, if the body is an error of sealab's own, and
// otherwise passes the head and the body as they came. A held answer that
// grows above maxSealabError passes at that point. Every other answer, a
// stream among them, passes at once: the head goes out at WriteHeader, and
// each part at its Flush.
//
// Unwrap lets the relay reach the connection through it, for its deadlines
// and its full duplex.
type translator struct {
	http.ResponseWriter
	kind     Kind
	service  string
	endpoint string
	status   int
	// held says that the head waits, with the body so far in body.
	held bool
	body []byte
	// left says that the client left before an answer began, so that an
	// error of the relay says nothing of the service.
	left bool
}

// CallerLeft is how the relay says that the client left.
func (t *translator) CallerLeft() { t.left = true }

func (t *translator) WriteHeader(status int) {
	if t.status != 0 {
		return
	}
	t.status = status
	if status >= 400 && mayBeSealabs(t.Header()) {
		t.held = true
		return
	}
	t.ResponseWriter.WriteHeader(status)
}

// mayBeSealabs reports whether the head of an error answer can be sealab's.
func mayBeSealabs(h http.Header) bool {
	mt, _, err := mime.ParseMediaType(h.Get("Content-Type"))
	if err != nil || mt != "application/json" {
		return false
	}
	if cl := h.Get("Content-Length"); cl != "" {
		n, err := strconv.ParseInt(cl, 10, 64)
		return err == nil && n <= maxSealabError
	}
	return true
}

func (t *translator) Write(p []byte) (int, error) {
	if t.status == 0 {
		t.WriteHeader(http.StatusOK)
	}
	if !t.held {
		return t.ResponseWriter.Write(p)
	}
	if len(t.body)+len(p) <= maxSealabError {
		t.body = append(t.body, p...)
		return len(p), nil
	}
	// Too long to be sealab's: the head and what was held go out.
	if err := t.release(); err != nil {
		return 0, err
	}
	return t.ResponseWriter.Write(p)
}

// FlushError flushes, except while the head is held.
func (t *translator) FlushError() error {
	if t.held {
		return nil
	}
	return http.NewResponseController(t.ResponseWriter).Flush()
}

func (t *translator) Unwrap() http.ResponseWriter { return t.ResponseWriter }

// release sends the held head and body as they came.
func (t *translator) release() error {
	t.held = false
	t.ResponseWriter.WriteHeader(t.status)
	_, err := t.ResponseWriter.Write(t.body)
	t.body = nil
	return err
}

// finish ends a held answer. An error of sealab's own becomes the kind's
// error with the same status, with sealab's code and message and what a
// person does about it, and the same text becomes a note, but not for a
// client that left. Any other answer goes out as it came.
func (t *translator) finish(notes *Notes) {
	if !t.held {
		return
	}
	code, message, ok := sealabError(t.body)
	if !ok {
		t.release()
		return
	}
	t.held = false
	text := t.kind.explain(t.service, t.endpoint, code, message)
	if !t.left {
		notes.add(t.kind.Name, code, text)
	}
	t.Header().Del("Content-Length")
	t.kind.Error(t.ResponseWriter, t.status, code, "sealab: "+text)
}

// sealabError returns the code and the message of an error of sealab's own,
// docs/realm-contract.md, "Errors": an object with exactly the members code
// and message, both strings, as the repository's strict decoder reads it: no
// member of another case, none twice, none else, and nothing after it. The
// provider's error has the member type, and is not one.
func sealabError(body []byte) (code, message string, ok bool) {
	var e struct {
		Code    *string `json:"code"`
		Message *string `json:"message"`
	}
	if service.Decode(body, &e) != nil || e.Code == nil || e.Message == nil || *e.Code == "" {
		return "", "", false
	}
	// The code and the message are another program's words, and the proxy
	// prints them.
	return printable.Line(*e.Code), printable.Line(*e.Message), true
}

// explain says what an error of sealab's own means for a call of the kind,
// and what a person does about it.
func (k Kind) explain(service, endpoint, code, message string) string {
	head := fmt.Sprintf("the realm socket answered %s (%s) to %s/%s", code, message, service, endpoint)
	switch code {
	case "not_found":
		return head + ": " + bindLine(service, k.Protocol, "")
	case "unavailable":
		return head + ": the service is down or cannot be reached, or the host no longer has it; the host's operator starts it."
	}
	return head + "."
}

// bindLine says what the maker of the realm gives, so that the proxy finds
// the service. The command line holds REALM and never the realm's name: the
// root names a realm by its own id, and a maker that is a task of the realm
// above knows its child by the last part of it. The realm named realm is said
// in words, when it is known, and "of the root" of a name with parts alone.
func bindLine(service, protocol, realm string) string {
	of := "this realm"
	switch {
	case strings.Contains(realm, "/"):
		of = "this realm, the realm " + realm + " of the root,"
	case realm != "":
		// A name of one part can be the last part of a longer name.
		of = "this realm, the realm " + realm + ","
	}
	return fmt.Sprintf("the maker of %[3]s binds %[1]s to a service of the protocol %[2]s that the maker holds: sealab realm bind REALM --bind %[1]s=SOURCE, with REALM the name that the maker gives the realm; `sealab realm show` shows what this realm holds.", service, protocol, of)
}

// Notes are the proxy's lines for a person. The client retries failed calls, so
// the proxy collects one note per kind and code, and writes the notes to
// standard error if the command fails. A command that ends well leaves no line, even
// when a call failed and then passed on a retry. A command that fails leaves
// the line of each pair of kind and code that a call of the run failed with,
// a call that passed on a retry included. A failure makes a note when the
// realm socket answered with an error of sealab's own, to a client that had
// not left.
type Notes struct {
	mu    sync.Mutex
	seen  map[[2]string]bool
	lines []string
}

// NewNotes returns an empty set of notes.
func NewNotes() *Notes { return &Notes{seen: map[[2]string]bool{}} }

func (n *Notes) add(kind, code, line string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	key := [2]string{kind, code}
	if n.seen[key] {
		return
	}
	n.seen[key] = true
	n.lines = append(n.lines, line)
}

// Lines returns the notes so far, in order.
func (n *Notes) Lines() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.lines)
}

// write writes each note as one line to w.
func (n *Notes) write(w io.Writer) {
	for _, line := range n.Lines() {
		fmt.Fprintf(w, "sealab-proxy: %s\n", line)
	}
}

// entry is what the proxy reads of an entry of GET / or of a set.
type entry struct {
	Service  string `json:"service"`
	Protocol string `json:"protocol"`
	// Error is set for a service that the realm holds and whose
	// description cannot be read now.
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// realmHolds is what the realm socket says of the realm.
type realmHolds struct {
	// Name is the name of the realm, which is "" when GET / gives none or is
	// not read.
	Name string
	// Entries are those of the set /model when Set, and else those of GET /.
	Entries []entry
	Set     bool
	// Telemetry is the name by which the proxy calls the intake of telemetry,
	// or "" when it serves none.
	Telemetry string
}

// modelSet is the path of the set of the models.
const modelSet = "/model"

// form is the name by which the realm holds the model named name.
func (h realmHolds) form(name string) string {
	if h.Set {
		return modelSet + "/" + name
	}
	return name
}

// get sends GET of path to the realm socket, and waits at most timeout for
// the answer. An answer that is an error of sealab's own is a *service.Error
// within the error.
func get(ctx context.Context, socket, path string, timeout time.Duration) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://sealab"+path, nil)
	if err != nil {
		return nil, err
	}
	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", socket)
			},
			DisableKeepAlives: true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cannot reach the realm socket %s: %w", socket, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, fmt.Errorf("cannot reach the realm socket %s: %w", socket, err)
	}
	if resp.StatusCode != http.StatusOK {
		if code, message, ok := sealabError(body); ok {
			return nil, fmt.Errorf("the realm socket %s answered GET %s with status %d: %w", socket, path, resp.StatusCode, &service.Error{Code: code, Message: message})
		}
		return nil, fmt.Errorf("the realm socket %s answered GET %s with status %d", socket, path, resp.StatusCode)
	}
	return body, nil
}

// isNotFound says that err of get is an error with the code not_found.
func isNotFound(err error) bool {
	var e *service.Error
	return errors.As(err, &e) && e.Code == service.NotFound
}

// listing reads GET / of the realm socket. An entry with an error is a service
// that the realm holds and that is down.
func listing(ctx context.Context, socket string, timeout time.Duration) (realmHolds, error) {
	body, err := get(ctx, socket, "/", timeout)
	if err != nil {
		return realmHolds{}, err
	}
	var root struct {
		Realm *struct {
			Name string `json:"name"`
		} `json:"realm"`
		Services []entry `json:"services"`
	}
	if err := json.Unmarshal(body, &root); err != nil {
		return realmHolds{}, fmt.Errorf("the realm socket %s answered GET / with no JSON: %w", socket, err)
	}
	h := realmHolds{Entries: root.Services}
	if root.Realm != nil {
		h.Name = root.Realm.Name
	}
	return h, nil
}

// holds reads what the proxy serves: the set of the models, or GET / when
// GET of the set gives no set with entries, and the intake of telemetry. Each
// request waits at most timeout.
func holds(ctx context.Context, socket string, timeout time.Duration) (realmHolds, error) {
	var set struct {
		Entries []entry `json:"entries"`
	}
	// An error, or an answer that is no JSON, leaves the set with no entries,
	// and so does the description of a service with the name model. The
	// search of GET / follows, and its own failure is the one to tell.
	if body, err := get(ctx, socket, modelSet, timeout); err == nil && json.Unmarshal(body, &set) != nil {
		set.Entries = nil
	}
	h := realmHolds{Entries: set.Entries, Set: set.Entries != nil}
	var root *realmHolds
	if !h.Set {
		r, err := listing(ctx, socket, timeout)
		if err != nil {
			return realmHolds{}, err
		}
		h, root = r, &r
	}
	// An intake that does not answer costs the command nothing.
	intake := find.TelemetryWrite
	name, err := new(find.Cache).Find(intake, func(url string) ([]byte, error) {
		return get(ctx, socket, url, timeout)
	}, isNotFound)
	switch {
	case err != nil:
	case name == intake.Path:
		h.Telemetry = name
	default:
		if root == nil {
			r, err := listing(ctx, socket, timeout)
			if err != nil {
				break
			}
			root = &r
		}
		h.Telemetry, _ = telemetryService(*root)
	}
	return h, nil
}

// service returns what the realm must hold for the kind: the value of the
// kind's variable, or the default when it is not set or is empty. The value
// is a path of the realm, with its "/", or a name, which the proxy looks for
// in the set of the models and then in the list. The second result is true
// when the variable names it. A value that is neither is an error.
func (k Kind) service(environ []string) (string, bool, error) {
	name := variable(environ, k.ServiceVar())
	if name == "" {
		return k.DefaultService, false, nil
	}
	if p, err := paths.Parse(name); err == nil && !p.Local() {
		return name, true, nil
	}
	if !service.ValidServedName(name) {
		// The value is not put into a command line: it is no name.
		return "", true, fmt.Errorf("the variable %s does not hold a path of the realm or a valid name of a service: %q is not a valid name", k.ServiceVar(), name)
	}
	return name, true, nil
}

// at returns what the realm holds at path alone: the description that GET of
// the path gives, as an entry. A path that the realm does not hold gives no
// entry, and a path whose description cannot be read gives an entry with the
// error.
func at(ctx context.Context, socket, path string, timeout time.Duration) realmHolds {
	e := entry{}
	body, err := get(ctx, socket, path, timeout)
	switch {
	case isNotFound(err):
		return realmHolds{}
	case err != nil || json.Unmarshal(body, &e) != nil:
		e.Error = &struct {
			Message string `json:"message"`
		}{"its description cannot be read"}
		var se *service.Error
		if errors.As(err, &se) {
			e.Error.Message = se.Message
		}
	}
	e.Service = path
	return realmHolds{Entries: []entry{e}}
}

// variable returns the value of the variable key in environ, the last one when
// it is there twice, or "" when it is not there.
func variable(environ []string, key string) string {
	value := ""
	for _, e := range environ {
		if v, ok := strings.CutPrefix(e, key+"="); ok {
			value = v
		}
	}
	return value
}

// judge says whether the realm holds the name service with the kind's
// protocol. When it does not, absent says whether the realm holds no such
// name at all, and err is one line that says what the maker of the realm must
// bind. The listing gives each name's protocol from the service's own
// description, so a service that does not answer has none, and judge says
// that it is down.
func (k Kind) judge(h realmHolds, service string) (absent bool, err error) {
	for _, s := range h.Entries {
		if find.URL(s.Service) != find.URL(service) {
			continue
		}
		if s.Protocol == k.Protocol {
			return false, nil
		}
		// Another name helps, and a bind of the held name does not: a bind of
		// a held name to another source is refused while a task runs, and
		// the proxy runs in a task of this realm. A service that is down has
		// no protocol to compare.
		if s.Error != nil {
			return false, fmt.Errorf("this realm's name %s leads to a service that is unavailable now, so its protocol is not known: %s", service, printable.Line(strings.Join(strings.Fields(s.Error.Message), " ")))
		}
		now := "no protocol"
		if s.Protocol != "" {
			now = "the protocol " + s.Protocol
		}
		// The variable of a kind holds a name, and with a set the proxy
		// looks for it in the set.
		under, bind, value := "another name", "OTHER", "that name"
		if h.Set {
			under, bind, value = "another name of the set", modelSet+"/OTHER", "OTHER"
		}
		return false, fmt.Errorf("this realm's name %[1]s is held by a service of another protocol (%[2]s), and the kind %[3]s speaks %[4]s: the maker of this realm binds a service of the protocol %[4]s under %[6]s, with sealab realm bind REALM --bind %[7]s=SOURCE, and sets %[5]s to %[8]s", service, now, k.Name, k.Protocol, k.ServiceVar(), under, bind, value)
	}
	return true, fmt.Errorf("this realm holds no name %s, which the proxy calls for the kind %s: %s", service, k.Name, bindLine(service, k.Protocol, h.Name))
}

// Config is one run of the proxy.
type Config struct {
	// Socket is the realm socket.
	Socket string
	// Dir holds the unix addresses; DefaultDir when "".
	Dir string
	// Require names the kinds that must be served.
	Require []string
	// Path is the command's program, and Args its argument list, Args[0]
	// included.
	Path string
	Args []string
	// Environ is the program's environment, and the command gets it: the
	// proxy removes no variable, changes none, and adds those alone that
	// point at the certificates of a task (see pointAtCerts). A nil Environ
	// is an empty one.
	Environ []string
	// Stdin, Stdout and Stderr are the task's own, so that the command
	// reads and writes them with no copy between. Stderr is also the
	// proxy's. A nil Stdin is /dev/null.
	Stdin, Stdout, Stderr *os.File
	// Signals are the signals that the proxy passes on to the command (see
	// Signals).
	Signals <-chan os.Signal
	// ReadTimeout bounds each read of the realm socket; the package
	// constant ReadTimeout when 0.
	ReadTimeout time.Duration
	// StopSignal is the signal that the command gets in the place of TERM;
	// TERM itself when 0.
	StopSignal syscall.Signal
	// KillAfter is the wait after a stop, TERM, INT or QUIT, before the command
	// is killed; DefaultKillAfter when 0.
	KillAfter time.Duration
	// kinds is a test's own table, with addresses of its own: nil gives
	// Kinds.
	kinds []Kind
	// beforeStart is a test's hook, called as the last step before the
	// command starts.
	beforeStart func()
	// otlpAddress is a test's own address of OTLP; "" gives OTLPAddress.
	otlpAddress string
	// caFile is a test's own path of the host's certificates; "" gives
	// runner.CAPath.
	caFile string
}

// Run reads what the realm holds, serves the address of each kind that the realm
// holds, starts the command, passes
// each signal on to it, and returns its exit status: the status of an exit, or
// 128 and the number of the signal that ended it. The error is the proxy's
// own, before the command ran, and the status is then 1, or 126 for a command
// that the system cannot start.
//
// A kind is required when Require names it or its variable is set. A kind
// that is required and not served is an error, and the command does not
// start. Any other kind that is not served costs the command nothing: the
// proxy says why on Stderr, except when the realm holds no name of the kind's
// default. A stop that arrives before the command starts ends Run at once,
// with 128 and its number, and Run drops any other signal. When the command
// fails, Run writes the notes of failed calls to Stderr after its end.
func Run(ctx context.Context, c Config) (int, error) {
	kinds := Kinds
	if c.kinds != nil {
		kinds = c.kinds
	}
	for _, name := range c.Require {
		if !slices.ContainsFunc(kinds, func(k Kind) bool { return k.Name == name }) {
			return 1, fmt.Errorf("unknown kind %q", name)
		}
	}
	// The names come first: a value that is no name ends the run before the
	// read waits for anything.
	type chosen struct {
		service string
		named   bool
	}
	chosenFor := make([]chosen, len(kinds))
	for i, k := range kinds {
		name, named, err := k.service(c.Environ)
		if err != nil {
			return 1, err
		}
		chosenFor[i] = chosen{name, named}
	}
	held, sig, err := discover(ctx, c)
	if sig != nil {
		return signalStatus(sig), nil
	}
	dir := cmp.Or(c.Dir, DefaultDir)
	notes := NewNotes()
	readErr := err
	for i, k := range kinds {
		service, named := chosenFor[i].service, chosenFor[i].named
		need := named || slices.Contains(c.Require, k.Name)
		problem, absent := readErr, false
		if readErr != nil {
			problem = fmt.Errorf("the kind %s is not served: %w", k.Name, readErr)
		} else {
			in, timeout := held, cmp.Or(c.ReadTimeout, ReadTimeout)
			if strings.HasPrefix(service, "/") {
				// A path is in no set and in no list for the proxy: the
				// realm says what is there.
				in = at(ctx, c.Socket, service, timeout)
				in.Name = held.Name
			} else {
				service = held.form(service)
			}
			absent, problem = k.judge(in, service)
			if absent && need && held.Set {
				// The line for a person gives the realm's name, which GET /
				// alone says.
				if root, err := listing(ctx, c.Socket, timeout); err == nil {
					held.Name, in.Name = root.Name, root.Name
					_, problem = k.judge(in, service)
				}
			}
		}
		if problem != nil {
			if need {
				return 1, problem
			}
			if readErr == nil && !absent {
				fmt.Fprintf(c.Stderr, "%s: the kind %s is not served: %v\n", Name, k.Name, problem)
			}
			continue
		}
		ln, err := k.Listen(dir, service)
		if errors.Is(err, ErrServed) {
			// Another program of the container serves the address: the
			// kind is served, and this proxy owns nothing of it.
			continue
		}
		if err != nil {
			if need {
				return 1, err
			}
			fmt.Fprintf(c.Stderr, "%s: the kind %s is not served: %v\n", Name, k.Name, err)
			continue
		}
		srv := serve(ln, k, k.Handle(c.Socket, service, notes), linker.StillTimeout)
		defer srv.Close()
	}
	if readErr != nil {
		fmt.Fprintf(c.Stderr, "%s: no kind is served: %v\n", Name, readErr)
	} else if name := held.Telemetry; name != "" {
		ln, err := net.Listen("tcp", cmp.Or(c.otlpAddress, OTLPAddress))
		switch {
		case err == nil:
			srv := serve(ln, Kind{Failure: otlpFailure}, otlpHandler(c.Socket, name), linker.StillTimeout)
			defer srv.Close()
		case errors.Is(err, syscall.EADDRINUSE):
			// Another program of the container holds the address, such
			// as a proxy that started this one's command. It is not
			// looked at: telemetry is no part of what the command needs.
		default:
			fmt.Fprintf(c.Stderr, "%s: the telemetry of this realm's name %s is not served: %v\n", Name, name, err)
		}
	}
	env := pointAtCerts(c.Environ, cmp.Or(c.caFile, runner.CAPath))
	cmd := &exec.Cmd{Path: c.Path, Args: c.Args, Env: env, Stdout: c.Stdout, Stderr: c.Stderr}
	if c.Stdin != nil {
		cmd.Stdin = c.Stdin
	}
	if c.beforeStart != nil {
		c.beforeStart()
	}
	status, err := supervise(cmd, c.Signals, c.StopSignal, c.KillAfter)
	if err != nil {
		// The program was found, and the system cannot start it.
		// The argument may be the text of a task, so the line holds its
		// start alone, and the error without the path.
		return 126, fmt.Errorf("cannot start %.40q: %w", c.Args[0], cmp.Or(errors.Unwrap(err), err))
	}
	if status != 0 {
		notes.write(c.Stderr)
	}
	return status, nil
}

// certVariables name a file of certificate authorities to the programs that
// read them: SSL_CERT_FILE to Go and to OpenSSL, and GIT_SSL_CAINFO to git,
// which in Debian uses GnuTLS and reads no SSL_CERT_FILE.
var certVariables = []string{"SSL_CERT_FILE", "GIT_SSL_CAINFO"}

// pointAtCerts returns env, never nil, with each of certVariables naming the
// file at path, when the file is there. A variable that env holds stays as it
// is, also an empty one: the image or the task set it.
func pointAtCerts(env []string, path string) []string {
	env = append([]string{}, env...)
	if _, err := os.Stat(path); err != nil {
		return env
	}
	for _, name := range certVariables {
		if !slices.ContainsFunc(env, func(e string) bool { return strings.HasPrefix(e, name+"=") }) {
			env = append(env, name+"="+path)
		}
	}
	return env
}

// OTLPAddress is the address of OTLP over HTTP that the proxy serves in a
// realm that holds a telemetry service. It is the default address of an
// exporter of OTLP over HTTP, so a program needs no variable for it. The
// loopback of a task is its own.
const OTLPAddress = "127.0.0.1:4318"

// telemetryService returns the realm's name of the telemetry service, which
// is host.TelemetryWriteName when the realm holds it, it answers and it states
// otlp.Protocol. The proxy finds the service by that name of the system's: a
// protocol that another service states grants nothing, so a server of the
// realm cannot pose as the intake. The proxy serves OTLP beside the kinds and
// not as one of them: it has three paths and no provider, no program requires
// it, and no variable names its service.
func telemetryService(h realmHolds) (string, bool) {
	for _, e := range h.Entries {
		if find.URL(e.Service) == find.URL(host.TelemetryWriteName) && e.Protocol == otlp.Protocol && e.Error == nil {
			return host.TelemetryWriteName, true
		}
	}
	return "", false
}

// otlpHandler serves the address of OTLP over HTTP for the realm's name of a
// telemetry service. A POST of one of the three paths of OTLP becomes a POST
// of the endpoint of its signal on the realm socket, through the Linker's own
// relay. The answer passes as it is: an exporter reads the status alone. The
// handler answers every other request itself, and sends nothing else to the
// socket.
func otlpHandler(socket, name string) http.Handler {
	relay := linker.Upstream(socket)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		endpoint, ok := otlp.Endpoint(r.URL.Path)
		if !ok || r.Method != http.MethodPost || r.URL.RawPath != "" {
			Kind{Failure: otlpFailure}.Error(w, http.StatusNotFound, "not_found",
				Name+" serves OTLP over HTTP for the name "+name+": POST /v1/traces, /v1/metrics and /v1/logs and nothing else")
			return
		}
		out := r.Clone(r.Context())
		out.URL = &url.URL{Path: find.URL(name, endpoint)}
		// The Linker sets the one scope; a stated one goes nowhere.
		out.Header.Del(service.ScopeHeader)
		relay.ServeHTTP(w, out)
	})
}

// otlpFailure is the body of an error of the address of OTLP: the code and
// the message, as a service of sealab's gives them.
func otlpFailure(_ int, code, message string) any {
	return map[string]string{"code": code, "message": message}
}

// discover reads what the realm holds, as holds does, and ends at once when a
// stop arrives first: it then returns the signal. Each request waits at most
// ReadTimeout, and a stop of the task must not wait for it, because the
// Runner kills the container 10 seconds after its stop. A read that failed
// gives the error and no names.
func discover(ctx context.Context, c Config) (h realmHolds, sig os.Signal, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type result struct {
		h   realmHolds
		err error
	}
	got := make(chan result, 1)
	go func() {
		h, err := holds(ctx, c.Socket, cmp.Or(c.ReadTimeout, ReadTimeout))
		got <- result{h, err}
	}()
	for {
		select {
		case r := <-got:
			// A stop that came with the answer still stops the start.
			if sig := pendingStop(c.Signals); sig != nil {
				return realmHolds{}, sig, nil
			}
			return r.h, nil, r.err
		case sig := <-c.Signals:
			if !stops(sig) {
				continue
			}
			cancel()
			<-got
			return realmHolds{}, sig, nil
		}
	}
}

// signalStatus is the exit status of a process that sig ended, as a shell
// gives it.
func signalStatus(sig os.Signal) int {
	if s, ok := sig.(syscall.Signal); ok {
		return 128 + int(s)
	}
	return 128 + int(syscall.SIGTERM)
}

// supervise starts cmd, unless a stop waits, passes each signal on to it, with
// stopSignal in the place of TERM when it is not 0, kills it killAfter after the
// first stop (DefaultKillAfter when 0), and returns its exit status.
func supervise(cmd *exec.Cmd, signals <-chan os.Signal, stopSignal syscall.Signal, killAfter time.Duration) (int, error) {
	// A stop that waits here arrived after the read: it starts nothing.
	if sig := pendingStop(signals); sig != nil {
		return signalStatus(sig), nil
	}
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	ended := make(chan int, 1)
	go func() { ended <- wait(cmd) }()
	var kill <-chan time.Time
	for {
		select {
		case status := <-ended:
			return status, nil
		case sig := <-signals:
			if sig == syscall.SIGTERM && stopSignal != 0 {
				cmd.Process.Signal(stopSignal)
			} else {
				cmd.Process.Signal(sig)
			}
			if stops(sig) && kill == nil {
				kill = time.After(cmp.Or(killAfter, DefaultKillAfter))
			}
		case <-kill:
			cmd.Process.Kill()
		}
	}
}

// wait returns the exit status of the command. As the
// container's first process, the proxy also reaps every process that it
// leaves, as a command's tools can: they become the proxy's children,
// and no one else would reap them.
func wait(cmd *exec.Cmd) int {
	if os.Getpid() != 1 {
		err := cmd.Wait()
		var xe *exec.ExitError
		if err != nil && !errors.As(err, &xe) {
			return 1
		}
		return statusOf(cmd.ProcessState.Sys().(syscall.WaitStatus))
	}
	pid := cmd.Process.Pid
	for {
		var ws syscall.WaitStatus
		got, err := syscall.Wait4(-1, &ws, 0, nil)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			return 1
		}
		if got == pid {
			return statusOf(ws)
		}
	}
}

func statusOf(ws syscall.WaitStatus) int {
	if ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return ws.ExitStatus()
}

// probeTimeout bounds the connect and the whole read of probe.
const probeTimeout = time.Second

// markPattern finds the kind and the name of the realm in the mark of a 404.
var markPattern = regexp.MustCompile(regexp.QuoteMeta(Name) + ` serves the kind (\S+) for the name (\S+): POST `)

// probe asks the program that holds the address whether it is a proxy: a GET
// of / gets the 404 that the handler gives, which carries the mark. The mark
// says the kind and the name of the realm that the proxy serves. Any program
// that holds the address answers a connect, so the connect alone says
// nothing. The read of the head and the body together is bound in time by
// probeTimeout and in bytes by maxSealabError, and an answer that does not end
// within them is no proxy's. A proxy that holds the bound of connections
// answers with its refusal, which is no mark: the start then fails.
func probe(network, addr string) (kind, service string, ok bool) {
	conn, err := net.DialTimeout(network, addr, probeTimeout)
	if err != nil {
		return "", "", false
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(probeTimeout))
	if _, err := io.WriteString(conn, "GET / HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n"); err != nil {
		return "", "", false
	}
	resp, err := http.ReadResponse(bufio.NewReader(io.LimitReader(conn, maxSealabError)), &http.Request{Method: http.MethodGet})
	if err != nil {
		return "", "", false
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusNotFound {
		return "", "", false
	}
	m := markPattern.FindStringSubmatch(string(body))
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}

// heldBy says what a program that holds the address means for a proxy of the
// kind for the realm's name service. It returns ErrServed when the holder is
// a proxy of the same kind for the same name, and otherwise cause, or one
// line that names the holder's name when the holder is a proxy of the same
// kind for another name: the calls of this proxy would then go to the service
// of that name.
func (k Kind) heldBy(addr, service string, cause error) error {
	kind, held, ok := probe(k.Network, addr)
	switch {
	case !ok || kind != k.Name:
		return cause
	case held == service:
		return ErrServed
	}
	return fmt.Errorf("the address %s is served by another %s for the name %s, and this proxy serves the kind %s for the name %s", addr, Name, held, k.Name, service)
}

// notFoundMark is the text of the handler's own 404 by which a proxy is
// known. It says the kind, the name of the realm that the proxy serves, and
// the calls: for each method, in the order of its first call, the method and
// the paths of its calls, separated by ", ", and the methods separated by "; ".
// The path of a call with a Part ends in ID. The first call of a kind is a
// POST, because markPattern reads ": POST ".
func (k Kind) notFoundMark(service string) string {
	var methods []string
	paths := map[string][]string{}
	for _, c := range k.Calls {
		path := c.Path
		if c.Part != "" {
			path += "ID"
		}
		if _, ok := paths[c.method()]; !ok {
			methods = append(methods, c.method())
		}
		paths[c.method()] = append(paths[c.method()], path)
	}
	var calls []string
	for _, m := range methods {
		calls = append(calls, m+" "+strings.Join(paths[m], ", "))
	}
	return fmt.Sprintf("%s serves the kind %s for the name %s: %s", Name, k.Name, service, strings.Join(calls, "; "))
}
