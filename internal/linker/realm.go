// Package linker serves realms and their tasks. A realm holds a set of names,
// each bound to a service; a `Bind` adds names, attributes, images, networks,
// devices and allowances of an island at any time, and leads a word to the same
// source, or a path of the island to the same text, by another way at any time. A name that is above or below one that the realm holds is an
// exception: it changes where a path leads, and waits for the tasks that reach
// the path. Any other change is made only while no task runs or starts in the
// realm or below it. The root holds the words of images, networks and devices of the host, and the
// text of each allowance, that a realm directly below it takes. A task holds its realm's names,
// and the Linker forwards a request only to a service that one of them
// reaches. The Linker answers the system's services, which the root holds at
// /sys/realm, /sys/task and /sys/volume, each to the realm that reaches it.
// docs/realm-contract.md, "What the Linker does", fixes the behavior.
package linker

import (
	"cmp"
	"context"
	"encoding/json"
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

	"tangled.org/olix0r.net/sealab/internal/hop"
	"tangled.org/olix0r.net/sealab/internal/paths"
	"tangled.org/olix0r.net/sealab/internal/runner"
	sealabservice "tangled.org/olix0r.net/sealab/service"
)

// Services maps each service name to the handler that serves it: a table that
// does not change, for a realm that NewRealm makes.
type Services map[string]http.Handler

// table is what a name of a realm reaches now. The host's services change
// while realms live, so a realm asks the table at each request.
type table interface {
	// names returns every name that the table has now, sorted, or an error
	// when the table cannot list them now.
	names() ([]string, error)
	// lookup returns the handler of name, or nil when the table does not
	// have the name now.
	lookup(name string) http.Handler
}

func (s Services) names() ([]string, error) { return slices.Sorted(maps.Keys(s)), nil }

func (s Services) lookup(name string) http.Handler { return s[name] }

// Realm serves one realm's socket.
type Realm struct {
	name string
	// path is the realm's path, which every request that the realm
	// forwards carries in service.ScopeHeader.
	path sealabservice.RealmPath
	// t is what the realm's names reach.
	t table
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
	// self says where the caller is, for the member realm of GET /. It is
	// nil for a realm that is no realm of a Linker, and for the host's.
	self func() selfInfo
	// volumes gives the member volumes of GET /. It is nil for a realm
	// that is no realm of a Linker.
	volumes func(context.Context) ([]volumeEntry, error)
	log     *slog.Logger
	// describeTimeout bounds the wait for the descriptions of GET /.
	describeTimeout time.Duration
	// describing holds one token for each answer to GET / that the realm
	// builds; see serveRoot.
	describing chan struct{}
	// clock times the retry of a failed description that protocols keeps.
	clock clock
	// served is what protocols keeps of each server's description, by token.
	keptMu sync.Mutex
	kept   map[string]*kept
	// spans takes the Linker's span of a call. It is nil for a realm that
	// is no realm of a Linker.
	spans *spanSender
	// closing closes when Linker.Close begins. It is nil for a realm that is
	// no realm of a Linker.
	closing <-chan struct{}
	// trace is the trace context of the task whose socket this is, when
	// traced is set: the trace of the task, and the span that its calls are
	// below, which is the span of the task's life when the task's record
	// holds one. The root has none, and a realm that is no realm of a
	// Linker.
	trace  sealabservice.TraceParent
	traced bool
	// traceBy says who chose trace: a value of sealabservice.TraceByAttr,
	// or empty when the task's record names none.
	traceBy string
}

// NewRealm makes the realm called name, at path, which holds the named
// services of table, each under its own name. The list never changes
// afterward. A held name that the table lacks answers unavailable. A nil log
// discards the log lines. The name is for the log; the path is what a service
// learns of the caller.
func NewRealm(name string, path sealabservice.RealmPath, table Services, holds []string, log *slog.Logger) (*Realm, error) {
	bound := make(map[string]string, len(holds))
	for _, s := range holds {
		bound[s] = s
	}
	return newRealm(name, path, table, bound, false, log)
}

// newRealm makes a realm over t, whose names are the keys of bound, each
// reaching the name of t that it maps to. With all, the realm holds every
// name that t has at each request, under its own name, and bound must be
// empty.
func newRealm(name string, path sealabservice.RealmPath, t table, bound map[string]string, all bool, log *slog.Logger) (*Realm, error) {
	binds := make(map[string]paths.Bind, len(bound))
	for named, target := range bound {
		if !validService(named) || !validService(target) {
			return nil, fmt.Errorf("realm %s: %q to %q does not bind a service name to a service name", name, named, target)
		}
		binds[named] = lentBind(named, target)
	}
	return newRealmHeld(name, path, t, newHeldSet(binds, heldWords{}), all, log)
}

// newRealmHeld is newRealm with the names of held, which the realm shares
// with every realm that holds the same set.
func newRealmHeld(name string, path sealabservice.RealmPath, t table, held *heldSet, all bool, log *slog.Logger) (*Realm, error) {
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
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Realm{name: name, path: path, t: t, all: all, held: held, log: log, describeTimeout: describeTimeout, describing: make(chan struct{}, maxDescribing), clock: systemClock{}}, nil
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
	// heldWords are what the realm holds by words, and its island. Like
	// volumes, they are no names.
	heldWords
	// attrs are the realm's attributes: see knownAttrs. They are no names.
	attrs map[string]string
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
// holds by words and its island with w, which no one changes after, and the volumes with
// volumes. The attributes stay.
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
	if old := h.p.Load(); old != nil {
		next.attrs = old.attrs
	}
	h.p.Store(next)
}

// withAttrs replaces the attributes with attrs, which it copies, and returns h.
func (h *heldSet) withAttrs(attrs map[string]string) *heldSet {
	next := *h.load()
	next.attrs = maps.Clone(attrs)
	h.p.Store(&next)
	return h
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

// reach reports whether the realm holds name, and returns what the name
// reaches now: the name of the table that it is bound to, that name's
// handler. The handler is nil for a held name that no service serves now.
//
// A caller gives name, so a token is refused here: it is the Linker's own word,
// and the root would hold it as it holds any name of its table.
func (m *Realm) reach(name string) (h http.Handler, target string, held bool) {
	if isToken(name) {
		return nil, "", false
	}
	if target, held = m.target(name); !held {
		return nil, "", false
	}
	h = m.t.lookup(target)
	if h == nil && m.all && !isToken(target) {
		return nil, "", false
	}
	return h, target, true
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
	// h is the handler of the server, and nil when nothing serves it now.
	// target is what h gets in place of the used parts, and host the name of
	// the host that the path reaches, for the log.
	h      http.Handler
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
	// A server gets the parts, and serve refuses one that stands as the
	// endpoint, which it never is. With no server the endpoint is not known,
	// and is at least the part that follows the bind.
	if (f.kind != paths.Server || f.h == nil) && n <= f.bound {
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
	t, linked := m.t.(*realmTable)
	r := m.held.tree().route(strings.Join(parts, "/"))
	if len(r.steps) == 0 && !m.all {
		return miss
	}
	if len(r.steps) > 0 {
		bound := len(parts) - r.kept()
		defer func() { f.bound = bound }()
	}
	if linked && t.l.hiddenBelow(r) {
		return found{kind: paths.Unavailable, used: miss.used, below: miss.below, message: goneServer}
	}
	if s, ok := r.local(); ok {
		if !linked {
			return miss
		}
		out := found{kind: paths.Server, target: r.target(), message: goneServer}
		if r.sets[len(s.Realm)].id == RootRealm {
			out.host = strings.Join(s.Bind.Left.Parts(), "/")
			t.l.noteHidden(out.target)
		}
		call, at := t.l.leadToken(out.target, t.from)
		if call == nil {
			out.kind, out.used, out.below = at.kind, miss.used, miss.below
			return out
		}
		// A right side can go on below its server, so the rest can hold parts
		// that the caller did not write. The binds that name the caller's
		// parts are used whole.
		out.h, out.used = call, len(parts)-min(r.kept(), len(at.rest))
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
	case n == 0 || n < r.named && (todayKey(name) != name || r.answer.InSet()):
		miss.kind, miss.message = paths.Unavailable, goneServer
		return miss
	}
	// The binds that name the caller's parts are used whole: see the local path
	// above.
	out := found{kind: paths.Server, target: name, host: strings.Join(r.answer.Rest[:n], "/"), used: len(parts) - min(r.kept(), len(r.answer.Rest)-n), message: gone}
	out.below = r.answer.Rest[n:]
	out.h = m.t.lookup(name)
	// The root holds what the host has, and no other name.
	if out.h == nil && m.all && len(r.steps) == 0 {
		return miss
	}
	return out
}

// lister returns the view of the realm's paths for one answer, and false for a
// realm of no Linker.
func (m *Realm) lister() (lister, bool) {
	t, ok := m.t.(*realmTable)
	if !ok {
		return lister{}, false
	}
	return lister{m: m, l: t.l, h: m.held}, true
}

// holdsName reports whether the realm holds name now.
func (m *Realm) holdsName(name string) bool {
	_, _, held := m.reach(name)
	return held
}

func (m *Realm) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// The escaped path is what the client sent. The decoded path would hide a
	// percent escape, and a service that decodes it could then see a
	// different path than the one checked here.
	path := r.URL.EscapedPath()
	// EscapedPath writes a "%" of its own for some bytes, such as "|", that a
	// client sent as they are. A raw path that is the decoded path holds no
	// escape, and is what the client sent.
	if r.URL.RawPath != "" && r.URL.RawPath == r.URL.Path {
		path = r.URL.RawPath
	}
	// splitPath reads no list of services, so the log line can carry what the
	// client asked for, whichever rule answers. serve sets them to the path of
	// the server and the endpoint when a bind leads to one. Both are empty for
	// a path of another form.
	parts, wellFormed := splitPath(path)
	if wellFormed {
		// A name of today is read as its path, but in a realm that holds a
		// bind of that very name: see boundNames.read.
		if key := todayKey(parts[0]); key != parts[0] && !m.held.has(parts[0]) {
			parts = todayParts(key, parts[1:])
		}
	}
	service, endpoint := "", ""
	if wellFormed {
		if service = parts[0]; len(parts) == 2 {
			endpoint = parts[1]
		}
	}
	began := time.Now()
	// Every call has a trace context, whichever rule answers it, so that
	// the line of a refusal joins the client's trace as the line of a
	// forwarded call does.
	trace := m.traceOf(r)
	// A service of the system reads the trace of its call from the context:
	// Run and Spawn give it to the task that they start.
	r = r.WithContext(context.WithValue(context.WithValue(r.Context(), traceKey{}, trace.next), traceByKey{}, trace.by))
	rec := &statusRecorder{ResponseWriter: w, closing: m.closing}
	r = r.WithContext(context.WithValue(r.Context(), recordKey{}, rec))
	var up *countedBody
	if r.Body != nil && r.Body != http.NoBody {
		up = &countedBody{ReadCloser: r.Body}
		r.Body = up
	}
	finished := false
	// target is the path of the root that the asked path reaches: of a
	// service of the host or of the system, or one that the root binds. It is empty for any
	// other server, and when the realm does not hold the name or no rule reads it.
	// serve sets it before it calls the service: a relay that aborts does
	// not return, and the line and the span of a call that was cut name the
	// service too.
	target := ""
	// server says that the call goes to a server, which is a task and no
	// service of the host.
	server := false
	// states says that the Linker reads the facts of the answer.
	states := false
	// called is the endpoint that the server gets of a call. It is one of the
	// right side's when the right side ends at an endpoint.
	called := ""
	// When a relay fails after the status is sent, Upstream aborts the
	// handler with panic(http.ErrAbortHandler), and the line must still be
	// written. Do not recover here: the server must see the panic to cut the
	// connection, which is how the client learns that the response is
	// incomplete.
	defer func() {
		attrs := []slog.Attr{
			slog.String("realm", m.name),
			slog.String("service", service),
			slog.String("endpoint", endpoint),
			slog.Int("status", rec.final(finished)),
		}
		if target != "" {
			attrs = append(attrs, slog.String("host_service", target))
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
		)
		if trace.parent != "" {
			attrs = append(attrs, slog.String("parent_span_id", trace.parent))
		}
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
		// The error is not kept: it can quote the service's words.
		var facts []sealabservice.Fact
		var err error
		if states {
			facts, err = sealabservice.ReadFacts(rec.trailer)
			// The caller gets the facts that the span gets, so that they
			// cross a bridge, also when this host makes no span. rec has a
			// trailer only of an answer that was relayed to its end, which
			// came in chunks: it goes to the caller with no Content-Length.
			sealabservice.SendFacts(rec, facts)
		}
		// The span holds what the line holds, and the facts that the
		// service states, which the line does not hold. It goes after the
		// line: the line is the record of the call, and the span is best
		// effort.
		if path := m.path.String(); m.spans.wanted(path == "/", target, server, cmp.Or(endpoint, called)) {
			m.spans.add(callSpan{
				facts: facts, factsDropped: err != nil,
				path: path, trace: trace.next, parent: trace.parent, traceBy: trace.by,
				service: service, target: target, endpoint: endpoint,
				status: rec.final(finished), aborted: !finished || rec.left, left: rec.left,
				began: began, duration: time.Since(began),
				up: up.count(), down: rec.sent(),
			})
		}
	}()
	m.serve(rec, r, path, parts, wellFormed, trace, &service, &endpoint, &called, &target, &server, &states)
	finished = true
}

// callTrace is the trace context of one call at the Linker: what the Linker
// sends on to a service, and the span of the client that the call is below.
type callTrace struct {
	// next has the trace of the call, and the Linker's own span of the
	// call, which is the parent of the service's span.
	next sealabservice.TraceParent
	// parent is the span that the call is below: the client's span, or for
	// a call with no valid trace context the span of the caller's task. It
	// is empty when the client sent no valid context and the caller has no
	// trace: the Linker then started the trace.
	parent string
	// client says that the trace is the one that the client's own context
	// names.
	client bool
	// by says who chose the trace that the call is in: a value of
	// sealabservice.TraceByAttr, or empty for a call in the trace of a
	// task whose record names none. It is a word of the trace and no word
	// of the parent: with client set, the parent is the client's claim
	// whatever by says.
	by string
}

// traceKey is the key of a call's trace context in the context of its
// request: a sealabservice.TraceParent with the Linker's span of the call.
type traceKey struct{}

// recordKey is the key of a call's *statusRecorder in the context of its
// request, for a handler whose writer does not lead to it; see leftWriter.
type recordKey struct{}

// traceByKey is the key of callTrace.by in the context of a call's request.
// A task that the call starts takes it as the word of its own trace.
type traceByKey struct{}

// traceOf returns the trace context of a client's request. It reads the
// header before any rule removes one, so a context that the client also
// names in Connection still names the trace of the line.
//
// A request with a valid context of its own keeps it. A request with none
// is in the trace of the caller's task, below the span of the task's life: the Linker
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
func (m *Realm) traceOf(r *http.Request) callTrace {
	next, parent := sealabservice.NextHop(r.Header.Values(sealabservice.TraceHeader))
	switch {
	case parent != "":
		by := sealabservice.TraceByClient
		if m.traced && next.TraceID == m.trace.TraceID {
			by = m.traceBy
		}
		return callTrace{next: next, parent: parent, client: true, by: by}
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

// serve answers one request by the rules of docs/realm-contract.md, "What the
// Linker does", in their order. It sets reached to the name of the host that
// the asked name reaches (see hostName), when the last rules read one, sets
// server when the name reaches a server, and sets states when the Linker reads
// the facts of the answer: a service of the host states them, and a server does
// when the realm of its daemon or task holds FactsAttr, as anyone who can make a
// daemon, or run a task that serves, could else state a count of tokens that no
// one spent. It sets them before it answers, so that a caller whose service
// aborts the handler still learns the name. Only GET / and the last rules read what the realm
// holds, so the answer of every other rule does not depend on which services
// exist.
func (m *Realm) serve(w http.ResponseWriter, r *http.Request, path string, parts []string, wellFormed bool, trace callTrace, service, endpoint, called, reached *string, server, states *bool) {
	switch {
	case asksUpgrade(r.Header):
		// An upgraded connection is a byte tunnel that these rules no
		// longer govern.
		writeError(w, http.StatusBadRequest, "invalid_argument", "a connection cannot be upgraded")
	case r.Method != http.MethodGet && r.Method != http.MethodPost:
		// This refuses CONNECT in both its forms and OPTIONS *.
		writeError(w, http.StatusBadRequest, "invalid_argument", "the method is not GET or POST")
	case r.Method == http.MethodGet && path == "/":
		m.serveRoot(w, r)
	case m.all && r.Method == http.MethodGet && strings.HasPrefix(path, "/@"):
		// The host reads a path of a realm that is a set, and the
		// description of a server that a path leads to. It calls no
		// endpoint this way.
		view, parts, ok := m.view(strings.TrimPrefix(path, "/@"))
		if !ok {
			writeError(w, http.StatusNotFound, "not_found", "not found")
			return
		}
		*server = true
		view.serveRead(w, r, parts)
	case !wellFormed:
		writeError(w, http.StatusNotFound, "not_found", "not found")
	default:
		f := m.find(parts)
		asked := strings.Join(parts[:f.used], "/")
		if f.kind == paths.Server {
			// The line and the span name what the caller called: a part of a
			// right side that goes on below the server is no part of it.
			*service, *endpoint = asked, ""
			if len(parts) > f.used {
				*endpoint = parts[f.used]
			}
			if r.Method != http.MethodGet && len(f.below) > 0 {
				*called = f.below[0]
			}
		}
		// A token never reaches the line of the call, the span, or the answer.
		*reached = f.host
		*server = isToken(f.target)
		call, served := f.h.(*serverCall)
		*states = !*server || served && call.facts
		if f.kind != paths.Server && r.Method == http.MethodGet && m.serveIfSet(w, r, parts) {
			return
		}
		switch {
		case f.kind == paths.NotFound:
			writeError(w, http.StatusNotFound, "not_found", m.notFound(path))
		case f.h == nil || f.kind != paths.Server:
			// A bind leads to nothing now: no service of the host has the
			// name, or no daemon and no task serves the path. Either may come
			// back.
			writeError(w, http.StatusServiceUnavailable, "unavailable", f.message)
		case r.Method == http.MethodGet && len(f.below) == 0:
			// The description passes the check of GET /, so the two
			// answers agree.
			m.serveDescription(w, r, asked, asked)
		case badEndpoint(parts, f):
			writeError(w, http.StatusNotFound, "not_found", "not found")
		case r.Method == http.MethodGet && served:
			// The answer of a server is checked at each path below it too.
			m.serveDescription(w, r, strings.Join(parts, "/"), f.target, f.below...)
		case r.Method == http.MethodGet && len(parts) == f.used:
			// A right side goes on below a service of the host. Its own
			// answer names no path of the realm.
			m.serveDescription(w, r, asked, f.target, f.below...)
		default:
			out := m.stated(r, f.target, f.below, trace)
			// The system's services are the Linker's own, and say for
			// themselves which of their calls the stop cuts. Every other
			// answer is relayed.
			if !systemName(f.target) {
				var done func()
				out, done = cutAtStop(w, out, relayStopGrace)
				defer done()
			}
			f.h.ServeHTTP(w, out)
		}
	}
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

// badEndpoint reports whether the caller's path of parts writes the first part
// below the server in a form that the server does not take: below the name of a
// server, what is no part of a path, and below a service of the host or of the
// system, what is no endpoint name. Where a right side goes on below the server,
// that first part is the right side's, and each part that the caller writes is
// rest.
func badEndpoint(parts []string, f found) bool {
	if len(f.below) == 0 || len(f.below) != len(parts)-f.used {
		return false
	}
	// A server refuses what it does not serve, and can serve a set, whose
	// names are parts of a path.
	if isToken(f.target) {
		return !validKey(f.below[0])
	}
	return !validPart(f.below[0])
}

// serveRead answers the host's GET of the path of parts of the realm: the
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
	case f.kind == paths.NotFound || f.kind == paths.Server && (!isToken(f.target) || badEndpoint(parts, f)):
		writeError(w, http.StatusNotFound, "not_found", "not found")
	case f.kind != paths.Server || f.h == nil:
		writeError(w, http.StatusServiceUnavailable, "unavailable", f.message)
	// The server's answer for what the name leads to says that the rest of
	// the path is below a set.
	case len(parts) > f.used && !m.answersSet(r, strings.Join(parts[:f.used], "/"), m.find(parts[:f.used]).target):
		writeError(w, http.StatusNotFound, "not_found", "not found")
	default:
		m.serveDescription(w, r, strings.Join(parts, "/"), f.target, f.below...)
	}
}

// serveIfSet answers GET of the path of parts when it is a set, and reports
// whether it did.
func (m *Realm) serveIfSet(w http.ResponseWriter, r *http.Request, parts []string) bool {
	s, ok := m.lister()
	if !ok {
		return false
	}
	key := strings.Join(parts, "/")
	in := s.list(key)
	if in.set {
		m.serveSet(w, r, s, key, in)
	}
	return in.set
}

// stated returns a copy of r that states this realm as the caller, with the
// path of the host's service target in place of the name that the realm
// asked for. It first removes the hop-by-hop headers and every header that
// Connection names, then every service.ScopeHeader of the client's request,
// in any letter case, and then sets exactly one, to the realm's path. A
// service learns its caller from this header alone, so no header that a
// client sent may reach it.
//
// The order is load-bearing. A client that names Sealab-Realm in Connection
// asks every hop to remove it; removed after it is set, the realm's own
// header would go and the service would see none.
//
// It removes every service.SpeakerHeader and sets none: the Linker alone
// states that header, on its own exports of telemetry, and a caller that
// could state it would speak as the system.
//
// It sets exactly one service.TraceHeader the same way: the trace of the
// call, with the Linker's span as the parent. The client's
// service.TraceStateHeader passes only beside the client's own trace: beside
// a trace that the Linker started, or the trace of the caller's task, it
// would speak of a trace that the client did not name. The trace context states nothing of the caller: a client chooses
// it. The rule for the trace state reads whether the client's value is valid,
// and no rule reads it to decide who the caller is or what the caller may do.
//
// The path becomes target and then below, the parts of the path below the
// server, so that a service sees its own name and matches its paths as it
// always does. The path has passed splitPath, so it holds no escape, and the
// raw path is the path: the service gets the bytes that the caller sent.
func (m *Realm) stated(r *http.Request, target string, below []string, trace callTrace) *http.Request {
	r = r.Clone(r.Context())
	hop.Remove(r.Header)
	for name := range r.Header {
		switch {
		case strings.EqualFold(name, sealabservice.ScopeHeader), strings.EqualFold(name, sealabservice.TraceHeader), strings.EqualFold(name, sealabservice.SpeakerHeader):
			delete(r.Header, name)
		case strings.EqualFold(name, sealabservice.TraceStateHeader) && !trace.client:
			delete(r.Header, name)
		}
	}
	r.Header.Set(sealabservice.ScopeHeader, m.path.String())
	r.Header.Set(sealabservice.TraceHeader, trace.next.String())
	r.URL.Path = "/" + strings.Join(append([]string{target}, below...), "/")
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
// A realm's binds bound what it reaches only through this rule. Several
// services can share one upstream socket, so a path that a service might
// normalize, such as /a.Read/../a.Write/Start, must never be forwarded. Do not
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
// character. A service could decode a "%" to a "/" or a ".", and a space would
// end the path in the request line that the Linker writes.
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

func writeError(w http.ResponseWriter, status int, code, message string) {
	body, _ := json.Marshal(struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}{code, message})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(append(body, '\n'))
}

// statusRecorder keeps the final status and the count of the answer's bytes
// for the log line. Unwrap lets Upstream flush through it, so that a response
// is relayed as it arrives.
type statusRecorder struct {
	http.ResponseWriter
	// status is the final status, or 0 while none is sent.
	status int
	// down counts the bytes of the answer's body that were written.
	down atomic.Int64
	// trailer is the trailer of the service's answer, which Upstream gives
	// when it relays the answer to its end. A call that was cut has none.
	trailer http.Header
	// left says that the caller left before an answer began. What is written
	// after that reaches no one who is known to read it, so the record holds
	// no status and no byte of it.
	left bool
	// closing closes when Linker.Close begins.
	closing <-chan struct{}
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

// setTrailer is how Upstream gives the trailer of the service's answer.
func (s *statusRecorder) setTrailer(t http.Header) { s.trailer = t }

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

// DescribeTimeout is the most that GET / of a realm socket waits for the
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
