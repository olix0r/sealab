//go:build cgo

// Package telemetry is the telemetry service: a service of the host that
// takes the telemetry of a realm's tasks, in the format OTLP as JSON or as
// protobuf, states
// on each export where it came from, keeps it, and passes it on. A second
// service of the same process, with its own name, answers a reader from what
// the first one kept.
//
// The intake is a relay and no collector: it has four verbs, take, stamp,
// keep and pass on. It reads an export to stamp it, to count it, and to read
// out the spans, and the model calls that they state, that the read service
// gives and sums. It decides nothing from
// what it takes. A standard collector can stand behind it as the next
// receiver.
//
// The store is SQLite through cgo. A package that only names the protocol
// imports tangled.org/olix0r.net/sealab/internal/telemetry/otlp, and not this one.
package telemetry

import (
	"bytes"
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
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"tangled.org/olix0r.net/sealab/internal/hop"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/service"
)

// MaxResources bounds the resources of one export. The service writes its
// attributes on each resource, which costs far more memory than an empty
// resource has bytes, so it counts the resources before it writes on any. A
// harness sends one resource in an export.
const MaxResources = 1024

// stampsAtOnce is the count of the exports that the service reads as a tree
// and keeps at one time. The tree of an export takes many times its bytes,
// and every task of every realm can send at once, so the others wait.
const stampsAtOnce = 4

// The bounds of the exports that the intake reads or holds at one time: those of
// one path, those of all paths, and those of the system, which have places of their
// own. Each export takes up to MaxExport of memory, and MaxKept as it is kept, and
// one task can open many connections, so no bound of a connection stands for these.
const (
	maxPathExports   = 8
	maxExports       = 64
	maxSystemExports = 8
)

// bodyTimeout bounds the read of the body of an export, and the write of its
// answer. A caller that sends no byte holds a place of its path until then. An
// answer that its caller does not read holds the head of the request.
const bodyTimeout = 30 * time.Second

// writeTimeout bounds the wait of a write of Follow for its reader.
const writeTimeout = time.Minute

// The bounds of the calls of the read service at one time: those of one path,
// those of all paths together, and those of the root, which have places of
// their own. A call of Follow lasts until its caller ends it, and holds a line
// of up to 2 MiB while the caller does not read. sealab top runs up to 8 calls
// of Follow at once, and more reads beside them.
const (
	maxPathReads = 32
	maxReads     = 128
	maxRootReads = 64
)

// Protocol is what the intake service speaks to its clients.
const Protocol = otlp.Protocol

// MaxExport bounds the body of one export. The service holds a whole export
// in memory to stamp it, and docs/realm-contract.md, "What a service does",
// lets a service hold at most 1 MiB of a body.
const MaxExport = 1 << 20

// MaxKept bounds an export as the service keeps it. The service writes its
// attributes on each resource, so an export of many small resources grows
// under the stamp, far above MaxExport. A reader of Follow holds one kept
// export in memory, so the growth has a bound.
const MaxKept = 2*MaxExport - 4<<10

const (
	// DefaultMaxBytes bounds the exports that the service keeps, by the sum
	// of their bytes. The database is larger than the sum by its own
	// overhead, and by what the service keeps of exports that are gone.
	DefaultMaxBytes = 512 << 20
	// DefaultMaxRowsBytes bounds the rows that the service reads out of the
	// exports, model calls, calls that wait and spans, by their sizes (rows.go).
	// The records of connections have a bound of their own, maxConnections.
	DefaultMaxRowsBytes = 1 << 30
	// forwardTimeout bounds the wait for the next receiver. The call of the
	// task waits for it, so it is short.
	forwardTimeout = 5 * time.Second
)

// The attributes that the service states on each resource. A task writes no
// attribute of this prefix on a resource: the service removes each one, so
// that what a reader finds there is the system's word alone.
const (
	prefix      = "sealab."
	pathAttr    = "sealab.path"
	speakerAttr = "sealab.speaker"
	// speakerTask is the speaker of an export that came through a realm's
	// socket. speakerSystem is that of an export in the root's path, which
	// only a part of the host can state, and of an export that the Linker
	// states as its own, in CONNECT.
	speakerTask   = "task"
	speakerSystem = "system"
	// speakerServer is the speaker of an answer of Trace and of Follow alone:
	// a span of the server of a connection, which the caller reads at its own
	// path.
	speakerServer = "server"
)

// signal is one signal of OTLP.
type signal = otlp.Signal

var signals = otlp.Signals

// Config is the configuration of a Service.
type Config struct {
	// Name is the name of the service of the host.
	Name string
	// ReadName is the name of the read service, or empty for none. It is
	// another name than Name: a realm's maker binds each one apart.
	ReadName string
	// Dir is the directory of the store. It exists, and the service alone
	// writes in it.
	Dir string
	// MaxBytes bounds the exports that the service keeps, by the sum of
	// their bytes. Zero is the default.
	MaxBytes int64
	// MaxRowsBytes bounds the rows that the service reads out of the
	// exports, by the sum of their sizes. Zero is the default.
	MaxRowsBytes int64
	// ForwardSocket is the unix socket of the next receiver of OTLP over
	// HTTP, such as a standard collector, or empty for none.
	ForwardSocket string
	// Log receives the line of each call. A nil Log discards it.
	Log *slog.Logger
}

// Service is the telemetry service.
type Service struct {
	name, readName string
	log            *slog.Logger
	forward        *http.Client
	store          *store
	// gate holds one place for each export that the service reads as a
	// tree at one time; see stampsAtOnce.
	gate chan struct{}
	// intake counts the exports that the service reads or holds, and reads the
	// calls of the read service.
	intake, reads places
	// bodyTimeout is the constant bodyTimeout. A test sets it.
	bodyTimeout time.Duration
	// writeTimeout is the constant writeTimeout. A test sets it.
	writeTimeout time.Duration
	// stamping is called with true when an export has a place of gate, and
	// with false when it gives the place back. A test counts with it.
	stamping func(begin bool)
	// stopping is closed when the service stops: a follow has no end of its
	// own, and a server that shuts down waits for each call.
	stopping chan struct{}
	stop     sync.Once
}

// New makes a Service, and opens its store.
func New(cfg Config) (*Service, error) {
	if !service.ValidServiceName(cfg.Name) {
		return nil, fmt.Errorf("%q is no service name", cfg.Name)
	}
	if cfg.Dir == "" {
		return nil, errors.New("it needs a directory to keep the exports in")
	}
	if info, err := os.Stat(cfg.Dir); err != nil {
		return nil, fmt.Errorf("the directory of the store: %w", err)
	} else if !info.IsDir() {
		return nil, fmt.Errorf("%s is no directory", cfg.Dir)
	}
	if cfg.ReadName != "" && !service.ValidServiceName(cfg.ReadName) {
		return nil, fmt.Errorf("%q is no service name", cfg.ReadName)
	}
	if cfg.ReadName == cfg.Name {
		return nil, errors.New("the read service needs another name than the service that takes the exports")
	}
	cfg.MaxBytes = cmp.Or(cfg.MaxBytes, DefaultMaxBytes)
	if cfg.MaxBytes < 1 {
		return nil, errors.New("the bound of the exports is at least 1 byte")
	}
	cfg.MaxRowsBytes = cmp.Or(cfg.MaxRowsBytes, DefaultMaxRowsBytes)
	if cfg.MaxRowsBytes < 1 {
		return nil, errors.New("the bound of the rows is at least 1 byte")
	}
	cfg.Log = cmp.Or(cfg.Log, slog.New(slog.DiscardHandler))
	st, err := openStore(cfg.Dir, cfg.MaxBytes, cfg.MaxRowsBytes)
	if err != nil {
		return nil, fmt.Errorf("the store of the exports: %w", err)
	}
	s := &Service{name: cfg.Name, readName: cfg.ReadName, log: cfg.Log, store: st, gate: make(chan struct{}, stampsAtOnce), intake: newPlaces("exports", maxPathExports, maxExports, maxSystemExports), reads: newPlaces("reads", maxPathReads, maxReads, maxRootReads), bodyTimeout: bodyTimeout, writeTimeout: writeTimeout, stopping: make(chan struct{})}
	if socket := cfg.ForwardSocket; socket != "" {
		s.forward = &http.Client{
			Timeout: forwardTimeout,
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					return (&net.Dialer{}).DialContext(ctx, "unix", socket)
				},
			},
		}
	}
	return s, nil
}

// EndFollows ends every call of Follow, and each later one at once. A
// server calls it when it shuts down.
func (s *Service) EndFollows() {
	s.stop.Do(func() { close(s.stopping) })
}

// Close closes the store.
func (s *Service) Close() error {
	if s.forward != nil {
		s.forward.CloseIdleConnections()
	}
	return s.store.close()
}

// Services returns the service that takes the exports, with an endpoint for
// each signal.
func (s *Service) Services() []service.Service {
	out := service.Service{
		Name:     s.name,
		Protocol: Protocol,
		// The span of a call of it would be a call of it.
		Unrecorded: true,
		Description: "Takes the telemetry of a task, and the Linker's spans and records of tasks' starts, as OpenTelemetry defines it: OTLP over HTTP, encoded as JSON or as protobuf. " +
			"It states on each export the realm path of the caller, keeps the export, and answers. " +
			"Nothing is read here. A client uses the service through an exporter of OTLP, which the image's proxy serves at a local address.",
	}
	for _, sig := range signals {
		out.Endpoints = append(out.Endpoints, service.Endpoint{
			Name: sig.Endpoint,
			Description: "Takes one export of " + sig.Name + ": the body of a POST to " + sig.Path + " of OTLP over HTTP, as JSON or as protobuf, of at most " + strconv.Itoa(MaxExport) + " bytes, with the content type application/json or application/x-protobuf and no content encoding. " +
				"The format is defined at opentelemetry.io/docs/specs/otlp, and a client uses the endpoint through an exporter that speaks it. " +
				"The answer is an empty JSON object, or no bytes as application/x-protobuf for an export of protobuf; an error is JSON in either form. " +
				"The service keeps an export of protobuf as the same JSON. " +
				"invalid_argument: the body is not such an export, or it is above the bound, or as JSON with the service's attributes on each resource it is above " + strconv.Itoa(MaxKept) + " bytes, " +
				"or as protobuf it has more than " + strconv.Itoa(MaxMessages) + " messages, nests them deeper than " + strconv.Itoa(maxDepth) + ", or has a field of the wrong wire type; the export is not kept. " +
				"unavailable: the service holds as many exports of the caller, or of all callers, as it takes at once, or it cannot keep the export; send it again later. " +
				"The service writes its own attributes of the prefix sealab. on each resource, and removes each one that the client wrote there. " +
				"For a task's export of traces or logs with a Traceparent header, it puts each span and log record of another trace in the trace of that header, which is the task's trace unless the program named another, and links a moved span to its place.",
			Call: service.Stream(s.take(sig)),
		})
	}
	return []service.Service{out}
}

// places counts the calls that a service holds at one time, by the path of the
// caller, and refuses one above a bound. The calls of the system count apart.
type places struct {
	// what names the calls in a refusal.
	what                       string
	maxPath, maxAll, maxSystem int

	mu          sync.Mutex
	paths       map[string]int
	all, system int
}

func newPlaces(what string, maxPath, maxAll, maxSystem int) places {
	return places{what: what, maxPath: maxPath, maxAll: maxAll, maxSystem: maxSystem, paths: map[string]int{}}
}

// enter takes a place for a call of path, before anything reads its body, and
// returns the function that gives it back. With no place free, it refuses the
// call, and does not wait: a wait would hold the connections of the callers.
func (p *places) enter(path string, system bool) (leave func(), err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if system {
		if p.system == p.maxSystem {
			return nil, service.Errorf(service.Unavailable, "the service holds %d %s of the system, the most that it takes at once", p.maxSystem, p.what)
		}
		p.system++
		return func() { p.mu.Lock(); defer p.mu.Unlock(); p.system-- }, nil
	}
	switch {
	case p.paths[path] == p.maxPath:
		return nil, service.Errorf(service.Unavailable, "the service holds %d %s of the caller, the most that it takes at once; send again later", p.maxPath, p.what)
	case p.all == p.maxAll:
		return nil, service.Errorf(service.Unavailable, "the service holds %d %s, the most that it takes at once; send again later", p.maxAll, p.what)
	}
	p.paths[path]++
	p.all++
	return func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.all--
		if p.paths[path]--; p.paths[path] == 0 {
			delete(p.paths, path)
		}
	}, nil
}

// record is the one log line of a call.
type record struct {
	realm, signal         string
	status                int
	up                    int64
	records               int
	forwarded             *int
	forwardErr            string
	traceID, parentSpanID string
	err                   string
}

// take returns the handler of the endpoint of sig.
func (s *Service) take(sig signal) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		began := time.Now()
		scope, err := service.Scope(r.Context())
		if err != nil {
			service.WriteError(w, err)
			return
		}
		rec := &record{realm: scope.String(), signal: sig.Name, status: http.StatusOK}
		if tp, ok := service.ParseTraceParent(r.Header.Values(service.TraceHeader)); ok {
			rec.traceID, rec.parentSpanID = tp.TraceID, tp.SpanID
		}
		defer func() { s.line(r.Context(), rec, time.Since(began)) }()
		rc := http.NewResponseController(w)
		// Each answer has bodyTimeout from its own start, and not from that of
		// the call, which can wait for the next receiver. The flush is within
		// that bound: HTTP/2 holds a small answer until the handler returns, and
		// no deadline ends that write.
		//
		// leave gives the place of the call back, once it has one. The caller
		// can send its next export as soon as it has the answer, so the place
		// is free before the write.
		leave := func() {}
		answer := func(write func()) {
			leave()
			rc.SetWriteDeadline(time.Now().Add(s.bodyTimeout))
			defer rc.SetWriteDeadline(time.Time{})
			write()
			rc.Flush()
		}
		fail := func(err error) {
			var e *service.Error
			if !errors.As(err, &e) {
				e = &service.Error{Code: service.Internal, Message: err.Error()}
			}
			rec.status, rec.err = e.Status(), e.Message
			answer(func() { service.WriteError(w, e) })
		}
		// refuse is fail for a call whose body nothing has read to its end. On
		// HTTP/1.1, net/http reads the body before it writes the head of the
		// answer, so that read has a bound that ends before the one of the
		// write, and never after the one of the body, which bodyBy holds from
		// the start of the read. It stays after the call, for net/http reads
		// the body again as it closes it.
		var bodyBy time.Time
		refuse := func(err error) {
			by := time.Now().Add(s.bodyTimeout / 2)
			if !bodyBy.IsZero() && bodyBy.Before(by) {
				by = bodyBy
			}
			rc.SetReadDeadline(by)
			fail(err)
		}
		speaker := speakerTask
		if scope.IsRoot() {
			speaker = speakerSystem
		}
		// The Linker states its own export in CONNECT. The server of
		// deliveries gives that to the handler as service.SpeakerHeader,
		// after it removes each such header that the client wrote. The path
		// of such an export is the path that it is about.
		switch stated := hop.Own(r.Context()).Values(service.SpeakerHeader); {
		case len(stated) == 0:
		case len(stated) == 1 && stated[0] == service.SpeakerSystem:
			speaker = speakerSystem
		default:
			refuse(service.Errorf(service.InvalidArgument, "the header %s is not %s", service.SpeakerHeader, service.SpeakerSystem))
			return
		}
		free, err := s.intake.enter(scope.String(), speaker == speakerSystem)
		if err != nil {
			refuse(err)
			return
		}
		leave = sync.OnceFunc(free)
		defer leave()
		bodyBy = time.Now().Add(s.bodyTimeout)
		rc.SetReadDeadline(bodyBy)
		body, asProtobuf, err := readExport(r)
		rec.up = int64(len(body))
		if err != nil {
			refuse(err)
			return
		}
		// The server watches the connection for its end while the call goes on.
		rc.SetReadDeadline(time.Time{})
		var task *service.TraceParent
		if tp, ok := service.ParseTraceParent(r.Header.Values(service.TraceHeader)); ok && speaker == speakerTask {
			task = &tp
		}
		stamped, err := s.keep(r.Context(), rec, sig, scope.String(), speaker, task, body, asProtobuf, began.UnixNano())
		if err != nil {
			// The line keeps the cause that keep wrote, which the caller
			// does not get.
			cause := rec.err
			fail(err)
			if cause != "" {
				rec.err = cause
			}
			return
		}
		if stamped != nil && s.forward != nil {
			status, err := s.passOn(r.Context(), sig, stamped)
			rec.forwarded = &status
			if err != nil {
				rec.forwardErr = err.Error()
			}
		}
		// The answer has the form of the export. An empty message of
		// protobuf is no bytes: the Export*ServiceResponse with no
		// partial_success.
		out, contentType := "{}\n", "application/json"
		if asProtobuf {
			out, contentType = "", protobufType
		}
		w.Header().Set("Content-Type", contentType)
		// With its length, the flush sends the whole answer.
		w.Header().Set("Content-Length", strconv.Itoa(len(out)))
		answer(func() { io.WriteString(w, out) })
	})
}

// keep stamps one export and keeps it, and returns it as it is kept, or nil
// for an export that holds no resource. It holds a place of the gate from
// the read of the tree to the end of the write, and not while the export
// goes to the next receiver: that wait is the receiver's.
func (s *Service) keep(ctx context.Context, rec *record, sig signal, path, speaker string, task *service.TraceParent, body []byte, asProtobuf bool, at int64) ([]byte, error) {
	select {
	case s.gate <- struct{}{}:
	case <-ctx.Done():
		return nil, service.Errorf(service.Unavailable, "the call ended while it waited for its turn")
	}
	defer func() { <-s.gate }()
	if s.stamping != nil {
		s.stamping(true)
		defer s.stamping(false)
	}
	// A server's span of a call is in the caller's trace. It stays there, and
	// does not join the server's task, when the rule of connectionOf holds for
	// its link as the store is now.
	holds := func(sp map[string]any) bool {
		link, ok := connectionLink(sp)
		if !ok {
			return false
		}
		start, _ := number(sp["startTimeUnixNano"])
		if start <= 0 {
			start = at
		}
		_, _, ok, err := connectionOf(ctx, s.store.r, tracedSpan{connection: link, start: start}, path)
		if err != nil {
			s.log.Warn("the connection of a span was not read", "error", err)
		}
		return ok
	}
	// sent holds, for each span that join moves, the trace id that the sender
	// gave, by the ids that the span has after the move.
	sent := map[[2]string]string{}
	stays := func(sp map[string]any) bool {
		if holds(sp) {
			return true
		}
		from, okT := hexID(sp["traceId"], 32)
		id, okS := hexID(sp["spanId"], 16)
		if okT && okS && from != task.TraceID {
			sent[[2]string{task.TraceID, id}] = from
		}
		return false
	}
	stamped, resources, err := stamp(body, asProtobuf, sig, path, speaker, task, stays)
	if err != nil {
		return nil, err
	}
	rec.records = count(resources, sig)
	if len(stamped) > MaxKept {
		return nil, service.Errorf(service.InvalidArgument, "the export as the service keeps it, as JSON with the attributes that the service writes on each resource, has %d bytes, above %d", len(stamped), MaxKept)
	}
	if stamped == nil {
		return nil, nil
	}
	// The store is the record: an export that the service cannot keep is
	// refused, so that the client learns of the loss.
	spans := tracedSpans(sig, resources, at, speaker == speakerSystem)
	for i, sp := range spans {
		spans[i].sent = sent[[2]string{sp.traceID, sp.spanID}]
	}
	if speaker == speakerSystem {
		spans = append(spans, startSpans(sig, resources, at)...)
		// The path of the server of a connection is for the row of its span
		// alone: it can name ids above the caller's realm.
		if dropServerPaths(resources, sig) {
			if stamped, err = encode(resources, sig); err != nil {
				return nil, err
			}
		}
	}
	if err := s.store.put(ctx, at, path, speaker, sig.Name, stamped, spans); err != nil {
		rec.err = err.Error()
		return nil, service.Errorf(service.Unavailable, "the export cannot be kept")
	}
	return stamped, nil
}

// readExport reads the body of an export, and says whether it is protobuf.
// It refuses a body that is neither JSON nor protobuf by its content type,
// one with a content encoding, and one above MaxExport.
func readExport(r *http.Request) ([]byte, bool, error) {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || (mt != "application/json" && mt != protobufType) {
		return nil, false, service.Errorf(service.InvalidArgument, "an export has the content type application/json or %s: OTLP over HTTP as JSON or as protobuf", protobufType)
	}
	asProtobuf := mt == protobufType
	if enc := r.Header.Get("Content-Encoding"); enc != "" && !strings.EqualFold(enc, "identity") {
		return nil, asProtobuf, service.Errorf(service.InvalidArgument, "an export has no content encoding, and this one has %q", enc)
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, MaxExport+1))
	if err != nil {
		return body, asProtobuf, service.Errorf(service.InvalidArgument, "the body cannot be read")
	}
	if len(body) > MaxExport {
		return body, asProtobuf, service.Errorf(service.InvalidArgument, "an export has at most %d bytes", MaxExport)
	}
	return body, asProtobuf, nil
}

// stamp returns the export of sig in body as one line of JSON, with path and
// speaker on each of its resources, and the resources as it read them. It
// returns no line for an export that holds no resource. A body of protobuf
// becomes the tree of OTLP's JSON first, in fromProtobuf, and the rest is
// one for both forms.
//
// With task, the trace context of a task's export, it puts the spans and the
// log records of other traces in the task's trace first (join), so that the
// store and the next receiver get the same text.
//
// It reads the export as a tree of JSON and writes the tree again, so a
// member that a client gave twice has one value for every later reader. A
// number keeps its text.
//
// It writes the member of the signal alone, and under it, down to the
// attributes of a resource, the members that OTLP names alone: of an
// element the resource, the scopes of the signal and schemaUrl, of a
// resource attributes and droppedAttributesCount, and of an attribute key
// and value. Any other member there is no part of the export, and it must
// not pass, because a later reader can take it for one that the stamp wrote:
// a parser of protobuf's JSON reads resource_logs as resourceLogs, and Go's
// encoding/json reads Resource, and "resource" with U+017F in the place of
// its s, as resource, and takes the last of them. Such a member would give
// that reader a resource with a path that the sender chose. Below a scope
// the stamp reads nothing and vouches for nothing, so everything passes.
func stamp(body []byte, asProtobuf bool, sig signal, path, speaker string, task *service.TraceParent, stays func(map[string]any) bool) ([]byte, []any, error) {
	bad := func(format string, args ...any) ([]byte, []any, error) {
		return nil, nil, service.Errorf(service.InvalidArgument, "the body is no export of "+sig.Name+": "+format, args...)
	}
	var doc map[string]any
	if asProtobuf {
		var err error
		if doc, err = fromProtobuf(body, sig); err != nil {
			return nil, nil, err
		}
	} else {
		if len(bytes.TrimSpace(body)) == 0 {
			return nil, nil, nil
		}
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.UseNumber()
		if err := dec.Decode(&doc); err != nil {
			return bad("it is no JSON object")
		}
		if _, err := dec.Token(); err != io.EOF {
			return bad("more follows the object")
		}
	}
	for _, other := range signals {
		if _, has := doc[other.Member]; has && other != sig {
			return bad("it has the member %s", other.Member)
		}
	}
	value, has := doc[sig.Member]
	if !has || value == nil {
		return nil, nil, nil
	}
	list, ok := value.([]any)
	if !ok {
		return bad("%s is no list", sig.Member)
	}
	if len(list) == 0 {
		return nil, nil, nil
	}
	if len(list) > MaxResources {
		return bad("it has %d resources, above %d", len(list), MaxResources)
	}
	// known copies the named members that from has into a new object.
	known := func(from map[string]any, names ...string) map[string]any {
		to := make(map[string]any, len(names)+1)
		for _, name := range names {
			if v, has := from[name]; has {
				to[name] = v
			}
		}
		return to
	}
	scopes := "scope" + strings.TrimPrefix(sig.Member, "resource")
	for i, v := range list {
		el, ok := v.(map[string]any)
		if !ok {
			return bad("element %d of %s is no object", i, sig.Member)
		}
		given := map[string]any{}
		if v, has := el["resource"]; has && v != nil {
			if given, ok = v.(map[string]any); !ok {
				return bad("the resource of element %d is no object", i)
			}
		}
		var attrs []any
		if v, has := given["attributes"]; has && v != nil {
			list, ok := v.([]any)
			if !ok {
				return bad("the attributes of the resource of element %d are no list", i)
			}
			for _, a := range list {
				kv, ok := a.(map[string]any)
				if !ok {
					return bad("an attribute of the resource of element %d is no object", i)
				}
				if key, _ := kv["key"].(string); strings.HasPrefix(key, prefix) {
					continue
				}
				attrs = append(attrs, known(kv, "key", "value"))
			}
		}
		res := known(given, "droppedAttributesCount")
		res["attributes"] = append(attrs, attribute(pathAttr, path), attribute(speakerAttr, speaker))
		el = known(el, scopes, "schemaUrl")
		el["resource"] = res
		list[i] = el
	}
	if task != nil {
		join(list, sig, *task, stays)
	}
	out, err := encode(list, sig)
	if err != nil {
		return nil, nil, err
	}
	return out, list, nil
}

// encode returns the export of sig with resources as one line of JSON.
func encode(resources []any, sig signal) ([]byte, error) {
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(map[string]any{sig.Member: resources}); err != nil {
		return nil, service.Errorf(service.InvalidArgument, "the body is no export of %s: it cannot be written again", sig.Name)
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n")), nil
}

// dropServerPaths removes the attribute otlp.ServerPathAttr from each span
// and log record of resources, and reports whether there was one.
func dropServerPaths(resources []any, sig signal) bool {
	scopes, records := "scopeSpans", "spans"
	if sig.Name == "logs" {
		scopes, records = "scopeLogs", "logRecords"
	}
	found := false
	for _, res := range resources {
		for _, scope := range members(res, scopes) {
			for _, rec := range members(scope, records) {
				attrs, _ := rec["attributes"].([]any)
				kept := slices.DeleteFunc(attrs, func(a any) bool { return object(a)["key"] == otlp.ServerPathAttr })
				if len(kept) < len(attrs) {
					rec["attributes"], found = kept, true
				}
			}
		}
	}
	return found
}

func attribute(key, value string) map[string]any {
	return map[string]any{"key": key, "value": map[string]any{"stringValue": value}}
}

// intAttribute writes the integer as OTLP's JSON does, as text.
func intAttribute(key string, n int64) map[string]any {
	return map[string]any{"key": key, "value": map[string]any{"intValue": strconv.FormatInt(n, 10)}}
}

// count returns the count of the records below the resources of sig: its
// spans, its log records, or the data points of its metrics.
func count(resources []any, sig signal) int {
	each := func(v any, member string, f func(map[string]any)) {
		m, _ := v.(map[string]any)
		list, _ := m[member].([]any)
		for _, el := range list {
			if o, ok := el.(map[string]any); ok {
				f(o)
			}
		}
	}
	length := func(m map[string]any, member string) int {
		list, _ := m[member].([]any)
		return len(list)
	}
	n := 0
	for _, res := range resources {
		switch sig.Name {
		case "traces":
			each(res, "scopeSpans", func(scope map[string]any) { n += length(scope, "spans") })
		case "logs":
			each(res, "scopeLogs", func(scope map[string]any) { n += length(scope, "logRecords") })
		case "metrics":
			each(res, "scopeMetrics", func(scope map[string]any) {
				each(scope, "metrics", func(metric map[string]any) {
					for _, kind := range []string{"gauge", "sum", "histogram", "exponentialHistogram", "summary"} {
						if data, ok := metric[kind].(map[string]any); ok {
							n += length(data, "dataPoints")
						}
					}
				})
			})
		}
	}
	return n
}

// passOn sends one stamped export to the next receiver, and returns its
// status, or 0 with the error when it gave none. A status that is not 2xx
// is an error too. The request carries nothing of the call: no scope and no
// trace context, because the next receiver is no service of sealab's.
func (s *Service) passOn(ctx context.Context, sig signal, export []byte) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://next"+sig.Path, bytes.NewReader(export))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.forward.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, MaxExport))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return resp.StatusCode, fmt.Errorf("the next receiver answered %d", resp.StatusCode)
	}
	return resp.StatusCode, nil
}

// line writes the one log line of a call.
func (s *Service) line(ctx context.Context, rec *record, took time.Duration) {
	attrs := []slog.Attr{
		slog.String("realm", rec.realm),
		slog.String("signal", rec.signal),
		slog.Int("status", rec.status),
		slog.Int("records", rec.records),
		slog.Int64("bytes_up", rec.up),
		slog.Duration("duration", took),
	}
	if rec.forwarded != nil {
		attrs = append(attrs, slog.Int("forwarded", *rec.forwarded), slog.String("forward_error", rec.forwardErr))
	}
	if rec.traceID != "" {
		attrs = append(attrs, slog.String("trace_id", rec.traceID), slog.String("parent_span_id", rec.parentSpanID))
	}
	attrs = append(attrs, slog.String("error", rec.err))
	s.log.LogAttrs(ctx, slog.LevelInfo, "call", attrs...)
}

func slogErr(err error) slog.Attr { return slog.String("error", err.Error()) }
