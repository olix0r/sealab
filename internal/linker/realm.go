// Package linker serves realms and their tasks. A realm holds a set of names,
// each bound to a service; a `Bind` adds names, images, networks,
// devices and tethers at any time, changes live_max at any time, and leads a
// bind to the same end, a word to the same source, or a path of a tether to the
// same text, by another way at any time. A name that is above or below one that the realm holds is an
// exception: it changes where a path leads, and waits for the tasks that reach
// the path. Any other change is made only while no task runs or starts in the
// realm or below it. The root holds the words of images, networks and devices of the host, and the
// text of each tether, that a realm directly below it takes. A task holds its realm's names,
// and the Linker hands a connection only to a server that one of them
// reaches. The Linker answers the system's services, which the root holds at
// /sys/realm, /sys/service, /sys/task, /sys/version and /sys/volume, each to the realm that
// reaches it.
// docs/realm-contract.md, "What the Linker does", fixes the behavior.
package linker

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"tangled.org/olix0r.net/sealab/internal/paths"
	"tangled.org/olix0r.net/sealab/internal/runner"
	sealabservice "tangled.org/olix0r.net/sealab/service"
)

// Realm serves one realm's socket.
type Realm struct {
	name string
	// path is the realm's path, from which a server learns its caller.
	path sealabservice.RealmPath
	// t is what the realm's names reach.
	t *realmTable
	// all says that the realm holds every name of t under its own name, as
	// the host's socket does. Otherwise it holds the names of bound and no
	// other, whether t has their services now or not. The names that the root
	// binds inward are in held too.
	all bool
	// held is the names that the realm holds, each with its bind, which
	// leads to the name of t that it reaches.
	// A request cannot reach a handler for a name that is absent there, so a
	// service that is not bound and a service that does not exist take the
	// same code path. Bind adds names to it and binds held names to new
	// sources while the realm serves.
	held *heldSet
	// self says where the caller is, for the member realm of List of
	// /sys/service. It is nil for the host's.
	self func() selfInfo
	// volumes gives the member volumes of that List.
	volumes func(context.Context) ([]volumeEntry, error)
	log     *slog.Logger
	// describeTimeout bounds the wait for the descriptions of that List.
	describeTimeout time.Duration
	// describing holds one token for each answer with descriptions that the
	// realm builds; see list.
	describing chan struct{}
	// child is the task whose socket this is, or nil for the root.
	child *child
	// clock times the retry of a failed description that protocols keeps.
	clock clock
	// served is what protocols keeps of each server's description, by token.
	keptMu sync.Mutex
	kept   map[string]*kept
	// spans takes the Linker's span of a connection and of a call.
	spans *spanSender
	// closing closes when Linker.Close begins.
	closing <-chan struct{}
	// trace is the trace context of the task whose socket this is, when
	// traced is set: the trace of the task, and the span that its calls are
	// below, which is the span of the task's life when the task's record
	// holds one. The root has none.
	trace  sealabservice.TraceParent
	traced bool
	// traceBy says who chose trace: a value of sealabservice.TraceByAttr,
	// or empty when the task's record names none.
	traceBy string
}

// newRealmHeld makes a realm over t with the names of held, which the realm
// shares with every realm that holds the same set. With all, the realm holds
// every name that t has at each request, under its own name, and held must have
// no name.
func newRealmHeld(name string, path sealabservice.RealmPath, t *realmTable, held *heldSet, all bool, log *slog.Logger) (*Realm, error) {
	if path.IsZero() {
		return nil, fmt.Errorf("realm %s: no realm path", name)
	}
	h := held.load()
	if all && len(h.bound) > 0 {
		return nil, fmt.Errorf("realm %s: a realm that holds every name has no list", name)
	}
	for named, b := range h.bound {
		if !validKey(named) || len(b.Right.Parts()) == 0 {
			return nil, fmt.Errorf("realm %s: %q to %q does not bind a service name to a service name", name, named, strings.Join(b.Right.Parts(), "/"))
		}
	}
	return &Realm{name: name, path: path, t: t, all: all, held: held, log: cmp.Or(log, slog.New(slog.DiscardHandler)), describeTimeout: describeTimeout, describing: make(chan struct{}, maxDescribing), clock: systemClock{}}, nil
}

// heldSet is the names, volumes and images of one realm. Bind replaces the
// whole set at once, so a reader sees the set before a Bind or after it. A
// task shares the set of the realm that it runs in, so a name or an image that
// a Bind sets reaches every task in that realm at its next call.
type heldSet struct {
	p atomic.Pointer[held]
	// reach is what reached keeps.
	reach atomic.Pointer[reach]
	// up is the held set of the realm that lends to this one: the realm
	// above, or the root. It is nil for the root and for a realm of no
	// Linker. id is the realm's id, RootRealm for the root, and empty for a
	// realm of no Linker. Neither changes.
	up *heldSet
	id string
	// hostHas reports whether the host has a service of the name. The root's set
	// has it alone.
	hostHas func(name string) bool
}

// held is one version of a heldSet. It never changes.
type held struct {
	// bound maps each name to its bind, as internal/paths reads it: see
	// resolve.go.
	bound map[string]paths.Bind
	// names lists the names in order.
	names []string
	// shown holds each name of names as a client writes it. A listing does
	// not build them, for it reads far more names than a change sets.
	shown []string
	// volumes are the realm's volumes, as the Runner mounts them, sorted
	// by path. A realm's volumes are no names: they are apart, and a
	// volume and a name may be spelled alike.
	volumes []runner.Volume
	// heldWords are what the realm holds by words, and its tethers. Like
	// volumes, they are no names.
	heldWords
}

// heldOf returns the current version of the held set of c, or nil for the root.
func heldOf(c *child) *held {
	if c == nil {
		return nil
	}
	return c.held.load()
}

// of makes h the held set of the realm id, which up lends to.
func (h *heldSet) of(id string, up *heldSet) *heldSet {
	h.id, h.up = id, up
	return h
}

func newHeldSet(bound map[string]paths.Bind, w heldWords, volumes ...runner.Volume) *heldSet {
	h := &heldSet{}
	h.store(bound, w, volumes...)
	return h
}

func (h *heldSet) load() *held { return h.p.Load() }

// store replaces the names with bound, which it copies, and what the realm
// holds by words and its tethers with w, which no one changes after, and the volumes with
// volumes.
func (h *heldSet) store(bound map[string]paths.Bind, w heldWords, volumes ...runner.Volume) {
	bound = maps.Clone(bound)
	if bound == nil {
		bound = map[string]paths.Bind{}
	}
	next := &held{bound: bound, names: slices.Sorted(maps.Keys(bound)), volumes: volumes, heldWords: w}
	next.shown = make([]string, len(next.names))
	for i, name := range next.names {
		next.shown[i] = "/" + name
	}
	h.p.Store(next)
}

// has reports whether the set holds name.
func (h *heldSet) has(name string) bool {
	_, ok := h.load().bound[name]
	return ok
}

// holds returns the names that the realm holds now, sorted, and the version of
// its held set that they are from. Only a realm that holds every name of its
// table can fail to list them.
func (m *Realm) holds() (names []string, h *held, err error) {
	h = m.held.load()
	if m.all {
		names, err = m.t.names()
		return names, h, err
	}
	return h.names, h, nil
}

// found is what a path of a request leads to from the realm.
type found struct {
	// kind is paths.Server for a path that a bind leads to a server,
	// paths.Unavailable for a bind that leads to nothing, and paths.NotFound
	// for a path that no bind takes, that a lent set does not hold, or that is
	// a set itself.
	kind paths.Kind
	// used counts the parts of the path that name the server, and below holds
	// the rest of the path, which goes to the server.
	used  int
	below []string
	// bound counts the parts of the path that binds name: the parts down to the
	// end of the realm's own left side, and further down where a bind of a
	// lender takes them through a lent set. It is 0 when no bind takes the
	// path.
	bound int
	// to is the server, and nil when nothing serves it now. target is the
	// token of the server, or its name when it is a service of the host or of
	// the system, and host the name of the host that the path reaches, for the
	// log.
	to     *destination
	target string
	host   string
	// message says why kind is paths.Unavailable.
	message string
}

// find resolves the path of parts, as the realm's binds give it now.
//
// The resolution reads the parts that have the form of a name, up to the first
// that has not. That part and what follows it are only ever a part of the rest
// below the endpoint. They enter no path of internal/paths and no token, whose
// marks a rest can hold.
func (m *Realm) find(parts []string) found {
	n := nameParts(parts)
	f := m.findNames(parts[:n])
	if n == len(parts) {
		return f
	}
	// A set holds no path with a part that is no name.
	if f.kind != paths.Server && (n == 0 || m.lister().list(strings.Join(parts[:n], "/")).set) {
		return found{kind: paths.NotFound, used: 1}
	}
	f.below = slices.Concat(f.below, parts[n:])
	return f
}

// findNames is find for a path whose parts each have the form of a name.
//
// Every call resolves its path anew. Do not keep the answer in a held set: a
// service of the host moves into a realm and back while the realms that hold
// its name, and their tasks, stay as they are.
func (m *Realm) findNames(parts []string) (f found) {
	miss := found{kind: paths.NotFound, used: min(1, len(parts))}
	if len(parts) == 0 {
		return miss
	}
	miss.below = parts[1:]
	l := m.t.l
	r := m.held.tree().route(strings.Join(parts, "/"))
	if len(r.steps) == 0 && !m.all {
		return miss
	}
	if len(r.steps) > 0 {
		bound := len(parts) - r.kept()
		defer func() { f.bound = bound }()
	}
	if l.hiddenBelow(r) {
		return found{kind: paths.Unavailable, used: miss.used, below: miss.below, message: goneServer}
	}
	if s, ok := r.local(); ok {
		out := found{kind: paths.Server, target: r.target(), message: goneServer}
		if r.sets[len(s.Realm)].id == RootRealm {
			out.host = strings.Join(s.Bind.Left.Parts(), "/")
			l.noteHidden(out.target)
		}
		to, at := l.leadToken(out.target)
		if to == nil {
			out.kind, out.used, out.below = at.kind, miss.used, miss.below
			return out
		}
		// A right side can go on below its server, so the rest can hold parts
		// that the caller did not write. The binds that name the caller's
		// parts are used whole.
		out.to, out.used = to, len(parts)-min(r.kept(), len(at.rest))
		out.below = at.rest
		return out
	}
	if r.answer.Kind != paths.Outside {
		if r.answer.Kind != paths.NotFound {
			miss.kind, miss.message = paths.Unavailable, goneServer
		}
		return miss
	}
	// The binds name no more parts than the server at the root has. A set of
	// the system's is there whatever it holds, so a path of one named part
	// that it does not hold is not found, as in any lent set.
	name, n := outside(r.answer.Rest)
	switch {
	case n == 0 && r.named <= 1:
		return miss
	// A right side can go on below a service of the host, and not below a
	// service of the system: a bind names a whole one. A path below a set of
	// the root is no path below a service, though binds name all of it.
	case n == 0 || n < r.named && (ofSystem(name) || r.answer.InSet()):
		miss.kind, miss.message = paths.Unavailable, goneServer
		return miss
	}
	// The binds that name the caller's parts are used whole: see the local path
	// above.
	out := found{kind: paths.Server, target: name, host: strings.Join(r.answer.Rest[:n], "/"), used: len(parts) - min(r.kept(), len(r.answer.Rest)-n), message: gone}
	out.below = r.answer.Rest[n:]
	out.to = m.t.lookup(name)
	// The root holds what the host has, and no other name.
	if out.to == nil && m.all && len(r.steps) == 0 {
		return miss
	}
	return out
}

// lister returns the view of the realm's paths for one answer.
func (m *Realm) lister() lister { return lister{m: m, l: m.t.l, h: m.held} }

// holdsName reports whether the realm, which holds every name of its table, holds
// name now.
//
// A maker gives name, so a token is refused here: it is the Linker's own word,
// and the root would hold it as it holds any name of its table.
func (m *Realm) holdsName(name string) bool {
	if isToken(name) {
		return false
	}
	target, held := m.target(name)
	return held && (isToken(target) || m.t.lookup(target) != nil)
}

// ServeHTTP answers a request on the realm's socket, which is an ask of
// connect/v1 or gets a refusal.
func (m *Realm) ServeHTTP(w http.ResponseWriter, r *http.Request) { m.serveAsk(w, r) }

// readParts returns the parts of a path of the realm, with a name of today
// read as its path, but in a realm that holds a bind of that very name: see
// boundNames.read.
func (m *Realm) readParts(parts []string) []string {
	if key := todayKey(parts[0]); key != parts[0] && !m.held.has(parts[0]) {
		return todayParts(key, parts[1:])
	}
	return parts
}

// serveCall answers one call on a connection that the Linker switched, by the
// rules of docs/realm-contract.md, "What the Linker does", and records it. asked
// is the path of the ask, which leads to the name of a service of the system.
// ask is the trace context of the ask.
//
// Every call resolves asked anew, so an Unbind holds for the next call of a
// connection that switched before it.
func (m *Realm) serveCall(w http.ResponseWriter, r *http.Request, asked []string, ask callTrace) {
	// The escaped path is what the client sent. The decoded path would hide a
	// percent escape.
	path := r.URL.EscapedPath()
	// EscapedPath writes a "%" of its own for some bytes, such as "|", that a
	// client sent as they are. A raw path that is the decoded path holds no
	// escape, and is what the client sent.
	if r.URL.RawPath != "" && r.URL.RawPath == r.URL.Path {
		path = r.URL.RawPath
	}
	// endpoint is empty for a path of another form.
	endpoint := ""
	if parts, ok := splitPath(path); ok && len(parts) == 1 {
		endpoint = parts[0]
	}
	began := time.Now()
	trace := m.traceOf(r.Header, &ask)
	// Spawn gives the trace of its call to the task that it starts.
	r = r.WithContext(context.WithValue(context.WithValue(r.Context(), traceKey{}, trace.next), traceByKey{}, trace.by))
	rec := &statusRecorder{ResponseWriter: w, closing: m.closing, ended: make(chan struct{})}
	defer close(rec.ended)
	r = r.WithContext(context.WithValue(r.Context(), recordKey{}, rec))
	var up *countedBody
	if r.Body != nil && r.Body != http.NoBody {
		up = &countedBody{ReadCloser: r.Body}
		r.Body = up
	}
	finished := false
	f := m.find(asked)
	service := strings.Join(asked, "/")
	// When a relay of the Runner's Output fails after the status is sent,
	// Upstream aborts the handler with panic(http.ErrAbortHandler), and the line
	// must still be written. Do not recover here: the server must see the panic to
	// cut the call, which is how the client learns that the answer is incomplete.
	defer func() {
		attrs := []slog.Attr{
			slog.String("realm", m.name),
			slog.String("service", service),
			slog.String("endpoint", endpoint),
			slog.Int("status", rec.final(finished)),
		}
		if f.host != "" {
			attrs = append(attrs, slog.String("host_service", f.host))
		}
		if !finished || rec.left {
			attrs = append(attrs, slog.Bool("aborted", true))
		}
		// The order of the attributes above is read: demo/demo.sh matches
		// the status and host_service as one run of the line. A new
		// attribute goes after them.
		attrs = append(attrs,
			slog.String("trace_id", trace.next.TraceID),
			slog.String("span_id", trace.next.SpanID),
			slog.String("parent_span_id", trace.parent),
		)
		if trace.by != "" {
			attrs = append(attrs, slog.String("trace_by", trace.by))
		}
		attrs = append(attrs,
			slog.Duration("duration", time.Since(began)),
			slog.Int64("bytes_up", up.count()),
			slog.Int64("bytes_down", rec.sent()),
		)
		if rec.left {
			attrs = append(attrs, slog.String("error", clientWentAway))
		}
		m.log.LogAttrs(r.Context(), slog.LevelInfo, "call", attrs...)
		// The span holds what the line holds. It goes after the line: the line is
		// the record of the call, and the span is best effort.
		if m.spans.wanted(f.host, endpoint) {
			m.spans.add(callSpan{
				path: m.path.String(), trace: trace.next, parent: trace.parent, traceBy: trace.by,
				service: service, target: f.host, endpoint: endpoint,
				status: rec.final(finished), aborted: !finished || rec.left, left: rec.left,
				began: began, duration: time.Since(began),
				up: up.count(), down: rec.sent(),
			})
		}
	}()
	switch {
	case asksUpgrade(r.Header):
		// The connection switched already.
		sealabservice.WriteError(rec, sealabservice.Errorf(sealabservice.InvalidArgument, "a connection cannot be upgraded"))
	case r.Method != http.MethodGet && r.Method != http.MethodPost:
		// This refuses CONNECT in both its forms and OPTIONS *.
		sealabservice.WriteError(rec, sealabservice.Errorf(sealabservice.InvalidArgument, "the method is not GET or POST"))
	case f.kind == paths.NotFound || f.kind == paths.Server && !systemName(f.target):
		sealabservice.WriteError(rec, sealabservice.Errorf(sealabservice.NotFound, "the realm holds the service no more"))
	case f.kind != paths.Server:
		sealabservice.WriteError(rec, sealabservice.Errorf(sealabservice.Unavailable, "%s", f.message))
	case r.Method == http.MethodGet && path == "/":
		m.serveDescription(rec, r, service, service)
	case endpoint == "":
		sealabservice.WriteError(rec, sealabservice.Errorf(sealabservice.NotFound, "not found"))
	default:
		m.t.own.ServeHTTP(rec, m.ownCall(r, f.target, endpoint))
	}
	finished = true
}

// callTrace is the trace context of one call at the Linker: what the Linker
// sends on to a service, and the span of the client that the call is below.
type callTrace struct {
	// next has the trace of the call, and the Linker's own span of the
	// call, which is the parent of the service's span.
	next sealabservice.TraceParent
	// parent is the span that the call is below: the client's span, or for a
	// call with no valid trace context the span of the ask on a switched
	// connection, and else the span of the caller's task. It is empty when the
	// client sent no valid context, the request is on no switched connection and
	// the caller has no trace: the Linker then started the trace.
	parent string
	// by says who chose the trace that the call is in: a value of
	// sealabservice.TraceByAttr, or empty for a call in the trace of a
	// task whose record names none. It is a word of the trace and no word
	// of the parent: a parent that the client named is the client's claim
	// whatever by says.
	by string
}

// traceKey is the key of a call's trace context in the context of its
// request: a sealabservice.TraceParent with the Linker's span of the call.
type traceKey struct{}

// recordKey is the key of a call's *statusRecorder in the context of its
// request, for a handler whose writer does not lead to it; see leftWriter and
// freeAnswered.
type recordKey struct{}

// traceByKey is the key of callTrace.by in the context of a call's request.
// A task that the call starts takes it as the word of its own trace.
type traceByKey struct{}

// traceOf returns the trace context of the head h of an ask, or of a call on
// the connection of the ask asked.
//
// A request with a valid context of its own keeps it. A request with none on a
// connection that the Linker switched is in the trace of the ask, below the span of
// the ask. Any other request with none is in the trace of the caller's task, below
// the span of the task's life: the Linker
// knows the task by its socket, so a program that sends no header is in the
// trace all the same. A caller with no trace, the root or a task of an
// earlier Linker, starts a trace at each such request.
//
// The word of who chose the trace is a word of the trace. A call in the
// trace of its task has the task's word, which the task has from the call
// that started it, so the Linker's word stands only where no client and
// no maker above chose the trace. A context that names the trace of the caller's own task
// chose a parent in it and no trace, so the task's word stands there too: a
// harness that sends a context in its task's trace does not turn each of
// its calls into a claim. A context that names another trace is a client's
// choice.
func (m *Realm) traceOf(h http.Header, asked *callTrace) callTrace {
	next, parent := sealabservice.NextHop(h.Values(sealabservice.TraceHeader))
	switch {
	case parent != "":
		by := sealabservice.TraceByClient
		if m.traced && next.TraceID == m.trace.TraceID {
			by = m.traceBy
		}
		return callTrace{next: next, parent: parent, by: by}
	case asked != nil:
		return callTrace{next: sealabservice.TraceParent{TraceID: asked.next.TraceID, SpanID: next.SpanID, Flags: asked.next.Flags}, parent: asked.next.SpanID, by: asked.by}
	case m.traced:
		return callTrace{next: sealabservice.TraceParent{TraceID: m.trace.TraceID, SpanID: next.SpanID, Flags: m.trace.Flags}, parent: m.trace.SpanID, by: m.traceBy}
	}
	return callTrace{next: next, by: sealabservice.TraceByLinker}
}

// countedBody is the body of a call that counts the bytes that the Linker
// reads of it, for the line of the call. A relay reads the body in a
// goroutine of its own, and the line can be written while that read ends.
type countedBody struct {
	io.ReadCloser
	n atomic.Int64
}

func (b *countedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.n.Add(int64(n))
	return n, err
}

// count returns the bytes read. A call with no body has a nil countedBody.
func (b *countedBody) count() int64 {
	if b == nil {
		return 0
	}
	return b.n.Load()
}

// notFound returns the message for the path of a request that the realm does
// not hold. For a name of today whose service the realm holds under another
// path alone, it names that path: the caller wrote the name of a service that
// it has, and the path is the realm's own to know.
func (m *Realm) notFound(path string) string {
	name, _, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	key := todayKey(name)
	if at := m.held.reached(key); key != name && len(at) > 0 && !slices.Contains(at, key) {
		return fmt.Sprintf("not found: /%s is read as /%s, which the realm does not hold; the realm holds that service at /%s", name, key, at[0])
	}
	return "not found"
}

// serveRead answers the host's Describe of the path of parts of the realm: the
// entries of a set, or what a server answers at the path. A path that leads to
// a service of the host has no answer: the host reads a service of the host by
// its own name. Below a server, the host reads only what a set of the server
// holds: each other path there is an endpoint, which the host does not call.
func (m *Realm) serveRead(w http.ResponseWriter, r *http.Request, parts []string) {
	f := m.find(parts)
	if f.kind != paths.Server && m.serveIfSet(w, r, parts) {
		return
	}
	switch {
	case f.kind == paths.NotFound || f.kind == paths.Server && (!isToken(f.target) || len(f.below) > 0 && !validKey(f.below[0])):
		sealabservice.WriteError(w, sealabservice.Errorf(sealabservice.NotFound, "not found"))
	case f.kind != paths.Server || f.to == nil:
		sealabservice.WriteError(w, sealabservice.Errorf(sealabservice.Unavailable, "%s", f.message))
	// The server's answer for what the name leads to says that the rest of
	// the path is below a set.
	case len(parts) > f.used && !m.answersSet(r, strings.Join(parts[:f.used], "/"), m.find(parts[:f.used]).target):
		sealabservice.WriteError(w, sealabservice.Errorf(sealabservice.NotFound, "not found"))
	default:
		m.serveDescription(w, r, strings.Join(parts, "/"), f.target, f.below...)
	}
}

// serveIfSet answers for the path of parts when it is a set, and reports
// whether it did.
func (m *Realm) serveIfSet(w http.ResponseWriter, r *http.Request, parts []string) bool {
	s := m.lister()
	key := strings.Join(parts, "/")
	in := s.list(key)
	if in.set {
		m.serveSet(w, r, s, key, in)
	}
	return in.set
}

// ownCall returns a copy of r as service.Handler takes a call of the endpoint of
// the system's service name: with the path /NAME/ENDPOINT, and with the caller in
// service.ScopeHeader. It removes each value of the header that the client sent, in
// any letter case.
func (m *Realm) ownCall(r *http.Request, name, endpoint string) *http.Request {
	r = r.Clone(r.Context())
	for h := range r.Header {
		if strings.EqualFold(h, sealabservice.ScopeHeader) {
			delete(r.Header, h)
		}
	}
	r.Header.Set(sealabservice.ScopeHeader, m.path.String())
	r.URL.Path = "/" + name + "/" + endpoint
	r.URL.RawPath = r.URL.Path
	return r
}

// asksUpgrade reports whether a request asks for a protocol upgrade: it has an
// Upgrade header, even an empty one, or its Connection header lists upgrade.
// Either alone is refused, so that no reading of the pair by a proxy or a
// service can find an upgrade that this check missed.
func asksUpgrade(h http.Header) bool {
	if _, ok := h["Upgrade"]; ok {
		return true
	}
	for _, v := range h["Connection"] {
		for token := range strings.SplitSeq(v, ",") {
			if strings.EqualFold(strings.TrimSpace(token), "upgrade") {
				return true
			}
		}
	}
	return false
}

// splitPath returns the parts of the path of a request: /PART, with more parts
// after a "/". The first part names a path, and each later part is a restPart.
//
// A realm's binds bound what it reaches only through this rule. A server gets
// the rest of a path, so a path that it might normalize, such as
// /a/../b, must never reach it. Do not
// relax this to path.Clean or to a prefix match: the first parts would still
// name a held service while the path reaches another one.
func splitPath(path string) (parts []string, ok bool) {
	rest, ok := strings.CutPrefix(path, "/")
	if !ok {
		return nil, false
	}
	parts = strings.Split(rest, "/")
	if !validKey(parts[0]) || slices.ContainsFunc(parts[1:], func(p string) bool { return !restPart(p) }) {
		return nil, false
	}
	return parts, true
}

// restPart reports whether p, which holds no "/", can be a part of a path below
// its first: it is not empty, "." or "..", and holds no "%", space or control
// character. A server could decode a "%" to a "/" or a ".", and a space would
// end the path in a request line that a bridge writes.
func restPart(p string) bool {
	return p != "" && p != "." && p != ".." && !strings.ContainsFunc(p, func(c rune) bool {
		return c == '%' || c == ' ' || unicode.IsControl(c)
	})
}

// nameParts counts the parts at the start of parts that each have the form of
// a part of a name.
func nameParts(parts []string) int {
	if i := slices.IndexFunc(parts, func(p string) bool { return !validKey(p) }); i >= 0 {
		return i
	}
	return len(parts)
}

// validService reports whether s is a service name.
func validService(s string) bool { return sealabservice.ValidServiceName(s) }

// validPart reports whether s is one part of a name, such as an endpoint name.
func validPart(s string) bool { return sealabservice.ValidNamePart(s) }

// statusRecorder keeps the final status and the count of the answer's bytes
// for the log line. Unwrap lets Upstream flush through it, so that a response
// is relayed as it arrives.
type statusRecorder struct {
	http.ResponseWriter
	// status is the final status, or 0 while none is sent.
	status int
	// down counts the bytes of the answer's body that were written.
	down atomic.Int64
	// left says that the caller left before an answer began. What is written
	// after that reaches no one who is known to read it, so the record holds
	// no status and no byte of it.
	left bool
	// closing closes when Linker.Close begins.
	closing <-chan struct{}
	// ended closes when the handler of the call has returned.
	ended chan struct{}
}

// clientWentAway is the error of the record of a call whose caller left.
const clientWentAway = "the client went away"

// CallerLeft is how Upstream says that the caller left before an answer
// began. Linker.Close closes the server of each task's socket, which ends the
// context of a call as a caller that leaves does, so nothing is noted once it
// begins. A nil closing never closes.
func (s *statusRecorder) CallerLeft() {
	select {
	case <-s.closing:
	default:
		s.left = true
	}
}

// sent returns the bytes of the answer's body for the record.
func (s *statusRecorder) sent() int64 {
	if s.left {
		return 0
	}
	return s.down.Load()
}

// leftWriter is a writer that does not lead to the call's statusRecorder, with
// the CallerLeft of that recorder. It keeps http.Flusher, which a handler
// asserts on its writer, and Unwrap lets http.ResponseController reach the
// deadlines.
type leftWriter struct {
	http.ResponseWriter
	rec *statusRecorder
	// stopping closes when the Linker begins to stop. A call that endAtStop
	// does not cut ends then with the context of a caller that left, so
	// nothing is noted from that time on.
	stopping <-chan struct{}
}

func (w leftWriter) CallerLeft() {
	select {
	case <-w.stopping:
	default:
		w.rec.CallerLeft()
	}
}

// Flush passes the flush on.
func (w leftWriter) Flush() { w.FlushError() }

// FlushError passes the flush on, with its error.
func (w leftWriter) FlushError() error {
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w leftWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (s *statusRecorder) WriteHeader(status int) {
	// No handler of a realm writes a 1xx: Upstream relays none, and the
	// Linker's own handlers write none. A 1xx here is not final, so it
	// does not count; the server treats 101 as final, and so does this.
	informational := status >= 100 && status < 200 && status != http.StatusSwitchingProtocols
	if s.status == 0 && !informational {
		s.status = status
	}
	s.ResponseWriter.WriteHeader(status)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	n, err := s.ResponseWriter.Write(b)
	s.down.Add(int64(n))
	return n, err
}

func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// final returns the status for the log line. A handler that returns without a
// status gets 200 from the server. A handler that aborts before it sends a
// status sends none, and the line says 0, as for a caller that left.
func (s *statusRecorder) final(finished bool) int {
	if s.left {
		return 0
	}
	if s.status == 0 && finished {
		return http.StatusOK
	}
	return s.status
}

// The bounds of NewServer and of boundListener. docs/realm-contract.md,
// "What the Linker does", bounds the head of a request and not a body or an
// answer that still moves.
const (
	// maxHeaderBytes bounds the head of a request, which the server holds
	// whole while it parses it.
	maxHeaderBytes = 64 << 10
	// maxStreams bounds the open calls of one HTTP/2 connection. Go's
	// default is 250.
	maxStreams = 100
	// readHeaderTimeout bounds the reading of the head of a request. A
	// client on a unix socket sends a head at once. On a new connection it
	// also bounds the wait for the first request, so a connection that
	// sends nothing does not hold a place under the bound on connections.
	readHeaderTimeout = 10 * time.Second
	// stillTimeout closes a connection on which nothing moves: no byte is
	// read from it and none is written to it. It also closes a kept
	// connection that sends no request. On HTTP/2 it also cuts a call on
	// which no byte of its body and none of its answer moves, whatever
	// else moves on the connection. It is long because an answer that is
	// not streamed can take minutes to begin, as a model's answer does,
	// and a client keeps one connection across its own long pauses. It is
	// the one bound on a body or an answer, and it holds only while
	// nothing moves.
	stillTimeout = 15 * time.Minute
)

// DescribeTimeout is the most that List of /sys/service waits for the
// descriptions of the realm's services, for a client that must wait at least
// that long for the answer.
const DescribeTimeout = describeTimeout

// StillTimeout is the stillness after which a realm socket closes a
// connection and cuts a call, for a server in front of a realm socket that
// keeps the same rule.
const StillTimeout = stillTimeout

// NewServer returns the HTTP server for one realm socket. Serve it on a
// listener from Linker.Listener, which adds the bounds on connections and on
// calls, and stillTimeout.
//
// The server speaks HTTP/1.1 and, by prior knowledge, HTTP/2 without TLS. It
// serves at most 100 concurrent streams on one HTTP/2 connection, and offers
// no extended CONNECT. It passes "OPTIONS *" to h, so that the realm's rules
// answer it and log it, and not the server's own handler.
//
// The errors of Go's own server go to log as warnings. With a nil log, they go
// to the standard log.
//
// Do not set ReadTimeout or WriteTimeout. ReadTimeout bounds the whole body
// of a request, and WriteTimeout runs from the moment the server reads a
// request's head, so each would cut a body or an answer that streams.
func NewServer(h http.Handler, log *slog.Logger) *http.Server {
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	srv := &http.Server{
		Handler:                      answersEarly(counted(h)),
		Protocols:                    protocols,
		HTTP2:                        &http.HTTP2Config{MaxConcurrentStreams: maxStreams},
		DisableGeneralOptionsHandler: true,
		MaxHeaderBytes:               maxHeaderBytes,
		ReadHeaderTimeout:            readHeaderTimeout,
		IdleTimeout:                  stillTimeout,
		// A connection from boundListener ends its calls when it is
		// still; see stillConn.
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			if s, ok := c.(*stillConn); ok {
				return context.WithValue(s.bind(ctx), stillConnKey{}, s)
			}
			return ctx
		},
	}
	if log != nil {
		srv.ErrorLog = slog.NewLogLogger(log.Handler(), slog.LevelWarn)
	}
	return srv
}
