// Package service is for a program that serves a sealab service: endpoints
// that a caller reaches by a name, over a unix socket. It is the service side
// of docs/realm-contract.md: descriptions, calls with a JSON body, endpoints in
// another format, and errors. It also serves the socket, for a daemon or a task
// that serves a name and for a program that is no task, and it reads the key
// file of a service that holds a secret.
//
// A Service is a name and its endpoints. Typed makes an endpoint of a function,
// and Stream makes one in another format. Handler serves services over HTTP,
// NewServer makes a server of it, and ServeAt serves a server on the socket,
// as a server of connect/v1. The example of the package is the
// least program that serves a name. Package servicetest checks a service in
// its tests.
//
// The names of this package can change until the module has a first version.
package service

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"

	"tangled.org/olix0r.net/sealab/internal/hop"
)

// The error codes of docs/realm-contract.md, "Errors". They are Connect's
// codes.
const (
	InvalidArgument = "invalid_argument"
	NotFound        = "not_found"
	AlreadyExists   = "already_exists"
	Internal        = "internal"
	Unavailable     = "unavailable"
	Unknown         = "unknown"
	// PermissionDenied refuses a call that the caller's place bars, such as
	// a change of a realm that has a secret.
	PermissionDenied = "permission_denied"
)

var statuses = map[string]int{
	InvalidArgument: http.StatusBadRequest,
	NotFound:        http.StatusNotFound,
	AlreadyExists:   http.StatusConflict,
	Internal:        http.StatusInternalServerError,
	Unavailable:     http.StatusServiceUnavailable,
	Unknown:         http.StatusInternalServerError,

	PermissionDenied: http.StatusForbidden,
}

// Error is an error that a client sees as it is.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// Status returns the HTTP status of the error's code.
func (e *Error) Status() int {
	if s, ok := statuses[e.Code]; ok {
		return s
	}
	return http.StatusInternalServerError
}

// Errorf makes an Error.
func Errorf(code, format string, args ...any) error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// maxMessage bounds the message of an error that EncodeError encodes, in bytes.
// A message may quote a part of the body, and JSON can make each byte of it
// six, so an error of a body of 1 MiB would pass the 1 MiB that a client
// reads of one answer. With the bound, an error is at most a few tens of KiB.
const maxMessage = 4 << 10

// WriteError answers with err. An error that is not an Error becomes
// "internal" with a fixed message, so that no detail of a failure reaches a
// client by accident. A message above maxMessage bytes is cut, at a whole
// character, and ends with "…".
func WriteError(w http.ResponseWriter, err error) {
	status, body := EncodeError(err)
	body = append(body, '\n')
	w.Header().Set("Content-Type", "application/json")
	// The answer keeps its length also when it is flushed.
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	w.Write(body)
}

// EncodeError returns the status and the JSON of the error that a client sees
// for err, as WriteError and WriteErrorFrame both send it: with no newline at
// its end, and with the message cut as WriteError cuts it. It serves a writer
// that has no http.ResponseWriter, such as one of a raw connection.
func EncodeError(err error) (status int, body []byte) {
	var e *Error
	if !errors.As(err, &e) {
		e = &Error{Code: Internal, Message: "the service failed"}
	}
	if len(e.Message) > maxMessage {
		cut := maxMessage
		for cut > 0 && !utf8.RuneStart(e.Message[cut]) {
			cut--
		}
		e = &Error{Code: e.Code, Message: e.Message[:cut] + "…"}
	}
	body, _ = json.Marshal(e)
	return e.Status(), body
}

// Endpoint is one call of a service.
type Endpoint struct {
	Name string
	// Description says what a call does, what it returns, and what each
	// error code means here. Its reader has nothing else.
	Description string
	// Examples are served in the description. Each one must fit the
	// schemas of Call; servicetest.Check checks that. An endpoint that
	// Stream makes has none.
	Examples []Example
	// Call is the endpoint's function. Typed makes an endpoint in the
	// convention of sealab's own services, and Stream one in another
	// format.
	Call Call
	// TakesRest says that the endpoint takes a path below its own, which Rest
	// gives. An endpoint that does not say so answers not_found for one.
	TakesRest bool
	// Admit, when not nil, takes each call of the endpoint or refuses it,
	// before anything reads the body. Scope(ctx) gives the caller. An error is
	// the answer of the call, as WriteError writes it. Else Handler calls
	// release when the call has ended. A refused call has a span, as each call
	// has, so a bound on calls belongs here and not in a handler around
	// Handler.
	Admit func(ctx context.Context) (release func(), err error)
	// IOTimeout, when not 0, bounds the read of the body and the write of the
	// answer of a call of an endpoint that Typed makes: a caller that stalls
	// either does not hold the call for longer. A handler of Stream bounds its
	// own reads and writes. It also bounds the write of the refusal of Admit,
	// in the place of the 30 seconds that Handler otherwise gives it.
	IOTimeout time.Duration
}

// Example is one call and its answer. Input and Output each hold one JSON
// object.
type Example struct {
	Input  string
	Output string
}

// Service is a named list of endpoints.
type Service struct {
	Name string
	// Protocol is what a service speaks to its clients, such as
	// anthropic.com/messages/v1, or empty. The Linker passes it into a
	// listing, and refuses one that is no reference.
	Protocol string
	// Description says what the service is for.
	Description string
	Endpoints   []Endpoint
	// Unrecorded says that no call of the service sends a span. The service
	// that takes spans is one: the export of the span of a call would be a
	// call of it, with a span of its own.
	Unrecorded bool
}

// Call is a typed function with the schemas of its input and its output, or
// the handler of an endpoint in another format.
type Call struct {
	input, output *jsonschema.Schema
	check         *jsonschema.Resolved
	// f receives the body, which is "{}" when the client sent none.
	f func(ctx context.Context, body []byte) (any, error)
	// stream is the handler of an endpoint that Stream makes, and nil for one
	// that Typed makes.
	stream http.Handler
}

// Stream makes the Call of an endpoint in another format: an endpoint without
// schemas and without examples, whose Description names the format, says
// where it is defined, and says that a client uses the endpoint through
// tooling that speaks it. docs/realm-contract.md, "Descriptions", gives the
// rule.
//
// h serves each call: a POST of the endpoint's path, or, for an endpoint that
// takes a rest, of a path below it, which Rest gives, in a request that carries
// one valid ScopeHeader. Handler checks all of that before h
// runs, and h learns the caller with Scope(r.Context()), as every endpoint
// does; the header itself does not reach h. h reads the body itself and
// writes the answer itself, as a stream. Neither has a limit of its size, and
// h must hold at most 1 MiB of either in memory, as docs/realm-contract.md,
// "What a service does", requires: read and write in parts, and flush with
// http.NewResponseController(w).Flush to send a part at once. That Flush
// returns an error when the part cannot be sent.
//
// A stream goes one way at a time, as docs/realm-contract.md, "A stream",
// says: h reads the body before it writes the answer. Once h has written the
// status of its answer, a read of the body fails, so that no handler depends
// on a body and an answer that overlap.
//
// The body, the answer and the errors are the format's. Handler keeps the
// rules that bind every service: a 101 or a 3xx that h writes becomes
// internal, and h cannot take the connection.
func Stream(h http.Handler) Call {
	if h == nil {
		panic("service: Stream of a nil handler")
	}
	return Call{stream: h}
}

// Typed makes the Call of f. The schema of the body is derived from In, and
// the schema of the answer from Out, with jsonschema.For. Both must be struct
// types, so that both schemas are objects.
//
// The derived schema is the one source of the description and of the check of
// a body:
//   - A member is required unless its json tag has omitempty or omitzero. Mark
//     a member that a caller may leave out with omitempty, also on an input.
//   - An object of a struct type allows no other member.
//   - No schema allows null, at any depth; see withoutNull. A list or a map in
//     an input is absent or it is a list or a map.
//   - A member's jsonschema tag is its prose. It must not start with
//     "WORD=", where WORD has no space. The module escapes <, > and & in it,
//     so a client would read \u003c; servicetest.Check refuses them.
//   - A type that reads its own JSON, such as one that takes a list or an
//     object, gives its own schema with a method JSONSchema; see Schemer.
//
// A body must fit the input schema, and then decode into In by Decode. The
// second check stays because encoding/json and jsonschema.For name a few
// fields differently, such as an embedded struct with a json tag. Where they
// differ, a body is refused and not read two ways.
//
// Typed panics when a schema cannot be derived. A service is declared once,
// at start, so this is a programming error.
func Typed[In, Out any](f func(context.Context, In) (Out, error)) Call {
	input := SchemaFor[In]()
	output := SchemaFor[Out]()
	check, err := input.Resolve(nil)
	if err != nil {
		panic(fmt.Sprintf("service: the schema of %v: %v", reflect.TypeFor[In](), err))
	}
	return Call{
		input:  input,
		output: output,
		check:  check,
		f: func(ctx context.Context, body []byte) (any, error) {
			if err := fits(body, check, input); err != nil {
				return nil, err
			}
			var in In
			if err := Decode(body, &in); err != nil {
				return nil, err
			}
			return f(ctx, in)
		},
	}
}

// SchemaFor derives the schema of the struct type T with jsonschema.For, as
// Typed does: a member is required unless its json tag has omitempty or
// omitzero, an object allows no other member, and no schema allows null. It
// panics when T is not a struct type or has no schema.
func SchemaFor[T any]() *jsonschema.Schema {
	t := reflect.TypeFor[T]()
	if t.Kind() != reflect.Struct {
		panic(fmt.Sprintf("service: %v is not a struct type; an input and an output are JSON objects", t))
	}
	schemas := map[reflect.Type]*jsonschema.Schema{}
	ownSchemas(t, schemas, map[reflect.Type]bool{})
	s, err := jsonschema.For[T](&jsonschema.ForOptions{TypeSchemas: schemas})
	if err != nil {
		panic(fmt.Sprintf("service: %v", err))
	}
	withoutNull(s)
	return s
}

// Schemer is a type that gives its own schema. jsonschema.For derives a
// schema from a Go type, and a type whose UnmarshalJSON takes more than one
// form of JSON has a schema that no Go type gives. The schema must allow
// exactly what UnmarshalJSON takes: the body is checked against it first.
type Schemer interface {
	JSONSchema() *jsonschema.Schema
}

var schemer = reflect.TypeFor[Schemer]()

// ownSchemas adds the schema of each Schemer within t to schemas: t itself,
// the fields of a struct, and the elements of a pointer, a slice, an array
// and a map.
func ownSchemas(t reflect.Type, schemas map[reflect.Type]*jsonschema.Schema, seen map[reflect.Type]bool) {
	if seen[t] {
		return
	}
	seen[t] = true
	if t.Implements(schemer) {
		schemas[t] = reflect.Zero(t).Interface().(Schemer).JSONSchema()
		return
	}
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
		ownSchemas(t.Elem(), schemas, seen)
	case reflect.Struct:
		for _, f := range reflect.VisibleFields(t) {
			ownSchemas(f.Type, schemas, seen)
		}
	}
}

// withoutNull removes "null" from the type of s and of every schema within it.
// jsonschema.For allows null for each slice and each pointer, and the module
// offers no option that does not: JSONSCHEMAGODEBUG=typeschemasnull=1 spares
// slices only, and it is read from the process environment. A schema that
// allows null says more than a service does:
//   - An output holds a slice that the service has made, and it is never null.
//   - A pointer with omitempty is present with a value or absent.
//   - An input list or map is absent or it is a list or a map. A client that
//     sends null gets invalid_argument, the same for every list and map.
//
// A required pointer that is nil still encodes as null, and then
// servicetest.Output fails on the answer.
func withoutNull(s *jsonschema.Schema) {
	if s == nil {
		return
	}
	if len(s.Types) > 0 {
		types := slices.DeleteFunc(slices.Clone(s.Types), func(t string) bool { return t == "null" })
		if len(types) == 1 {
			s.Type, s.Types = types[0], nil
		} else {
			s.Types = types
		}
	}
	for _, p := range s.Properties {
		withoutNull(p)
	}
	withoutNull(s.Items)
	withoutNull(s.AdditionalProperties)
}

// fits reports an invalid argument unless body fits the resolved schema. The
// message names the member and says what was expected, because a client reads
// it to fix its call.
func fits(body []byte, check *jsonschema.Resolved, schema *jsonschema.Schema) error {
	var instance any
	if err := json.Unmarshal(body, &instance); err != nil {
		return Errorf(InvalidArgument, "the body does not fit inputSchema: %v", err)
	}
	if err := check.Validate(instance); err != nil {
		return Errorf(InvalidArgument, "the body does not fit inputSchema%s", explain(err.Error(), schema))
	}
	return nil
}

// Decode decodes data, one JSON object, into the value that v points to, as
// strictly as the body of a call: a member name must equal a JSON name of the
// Go type byte for byte, no object may repeat a name, and no member may be
// unknown. It reports an invalid argument.
func Decode(data []byte, v any) error {
	t := reflect.TypeOf(v)
	if t == nil || t.Kind() != reflect.Pointer {
		return Errorf(Internal, "Decode needs a pointer")
	}
	if err := checkBody(data, t.Elem()); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return Errorf(InvalidArgument, "the body does not fit the input: %v", err)
	}
	return nil
}

// checkBody reports an invalid argument unless body is exactly one JSON
// object in which no object repeats a member name. When t is a struct type,
// each member name must also equal a JSON name of t's fields byte for byte,
// and so on for the values within.
//
// Decode alone does not do this, and Decoder.More does not find trailing data:
// it is false before a ']' or a '}', so `{}]` passes it. Decode also matches a
// member name to a field without regard to case, and it keeps the last of two
// equal names. A client or an adapter that checks a body against inputSchema
// compares names exactly. Under either rule of Decode, the service would act
// on another body than the one that was checked: a check of
// `{"image":"a","IMAGE":"b"}` sees the image "a", and Decode fills in "b".
func checkBody(body []byte, t reflect.Type) error {
	// json.Valid requires one value and bounds the depth of nesting, which
	// bounds the recursion of checkValue.
	if !json.Valid(body) {
		return Errorf(InvalidArgument, "the body is not one JSON value")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	if tok, _ := dec.Token(); tok != json.Delim('{') {
		return Errorf(InvalidArgument, "the body is not a JSON object")
	}
	return checkObject(dec, t)
}

var unmarshaler = reflect.TypeFor[json.Unmarshaler]()

// checkValue checks the value whose first token is next in dec. t is the Go
// type that the value decodes into, or nil when it is not known.
func checkValue(dec *json.Decoder, t reflect.Type) error {
	tok, err := dec.Token()
	if err != nil {
		return Errorf(InvalidArgument, "the body is not one JSON value")
	}
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t != nil && reflect.PointerTo(t).Implements(unmarshaler) {
		// The type reads its own names.
		t = nil
	}
	switch tok {
	case json.Delim('{'):
		return checkObject(dec, t)
	case json.Delim('['):
		var elem reflect.Type
		if t != nil && (t.Kind() == reflect.Slice || t.Kind() == reflect.Array) {
			elem = t.Elem()
		}
		for dec.More() {
			if err := checkValue(dec, elem); err != nil {
				return err
			}
		}
		_, err := dec.Token()
		return err
	}
	return nil
}

// checkObject checks the members of an object whose '{' dec has read.
func checkObject(dec *json.Decoder, t reflect.Type) error {
	var fields map[string]reflect.Type
	var elem reflect.Type
	if t != nil {
		switch t.Kind() {
		case reflect.Struct:
			fields = jsonFields(t)
		case reflect.Map:
			elem = t.Elem()
		}
	}
	seen := map[string]bool{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return Errorf(InvalidArgument, "the body is not one JSON value")
		}
		name := tok.(string)
		if seen[name] {
			return Errorf(InvalidArgument, "the member %q occurs twice", name)
		}
		seen[name] = true
		sub := elem
		if fields != nil {
			f, ok := fields[name]
			if !ok {
				return Errorf(InvalidArgument, "the body does not fit the input: no member %q", name)
			}
			sub = f
		}
		if err := checkValue(dec, sub); err != nil {
			return err
		}
	}
	_, err := dec.Token()
	return err
}

// jsonFields maps each JSON name of struct type t to the type of its field, as
// encoding/json names them: the name in the tag, or else the field's name. The
// fields of an embedded struct without a tag name count as t's own.
func jsonFields(t reflect.Type) map[string]reflect.Type {
	fields := map[string]reflect.Type{}
	for i := range t.NumField() {
		f := t.Field(i)
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		ft := f.Type
		if f.Anonymous && name == "" {
			for ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if ft.Kind() == reflect.Struct {
				for n, sub := range jsonFields(ft) {
					if _, ok := fields[n]; !ok {
						fields[n] = sub
					}
				}
				continue
			}
		}
		if !f.IsExported() {
			continue
		}
		if name == "" {
			name = f.Name
		}
		fields[name] = ft
	}
	return fields
}

// answerTimeout bounds the write of an answer that Handler states itself, for an
// endpoint with no IOTimeout.
var answerTimeout = 30 * time.Second

// maxBody bounds the body of a call.
const maxBody = 1 << 20

// Handler serves the given services on the paths of the contract: paths of the
// form /<service>, /<service>/<endpoint> and /<service>/<endpoint>/<rest>,
// which a server of connect/v1 makes of the path that the client sends. This
// handler never normalizes a path.
//
// GET of /<service> gives the description. A path below an endpoint that takes
// a rest goes to that endpoint, and Rest gives the endpoint what follows its
// part. A path below any other endpoint is not found, as is one with an empty
// part, "." or ".." after the endpoint.
//
// Every request must carry exactly one ScopeHeader whose value is a realm
// path, also a request for a description and a request for a path that no
// service has. Any other request gets invalid_argument, as
// docs/realm-contract.md, "What a service does", requires. A call's endpoint
// reads the path with Scope.
//
// An endpoint that Stream makes is matched the same way, and its handler runs
// only for a POST of its path, or of a path below it that it takes, in a valid
// scope.
//
// An answer that Handler states itself, which is a description, the refusal of
// Admit or an error, has 30 seconds to reach its caller, or the endpoint's
// IOTimeout: a caller that does not read it holds no call for longer.
//
// Handler panics on an endpoint without a Call, on an example that is not
// JSON, and on an endpoint that Stream makes with examples.
func Handler(services ...Service) http.Handler {
	descriptions := map[string][]byte{}
	calls := map[string]func(context.Context, []byte) (any, error){}
	streams := map[string]Call{}
	takesRest := map[string]bool{}
	unrecorded := map[string]bool{}
	admits := map[string]func(context.Context) (func(), error){}
	timeouts := map[string]time.Duration{}
	for _, s := range services {
		body, err := describe(s)
		if err != nil {
			panic(fmt.Sprintf("service %s: %v", s.Name, err))
		}
		descriptions["/"+s.Name] = body
		for _, e := range s.Endpoints {
			takesRest["/"+s.Name+"/"+e.Name] = e.TakesRest
			unrecorded["/"+s.Name+"/"+e.Name] = s.Unrecorded
			admits["/"+s.Name+"/"+e.Name] = e.Admit
			timeouts["/"+s.Name+"/"+e.Name] = e.IOTimeout
			if e.Call.stream != nil {
				streams["/"+s.Name+"/"+e.Name] = e.Call
				continue
			}
			calls["/"+s.Name+"/"+e.Name] = e.Call.f
		}
	}

	// find returns the endpoint of path, and the rest below it when it takes one.
	find := func(path string) (endpoint, rest string, ok bool) {
		if above, below, ok := splitRest(path); ok && takesRest[above] {
			path, rest = above, below
		}
		return path, rest, calls[path] != nil || streams[path].stream != nil
	}
	serves := func(path string) bool {
		_, _, ok := find(path)
		return ok
	}
	return &handler{serves: serves, serve: func(w http.ResponseWriter, r *http.Request) {
		scope, err := scopeOf(r.Header.Values(ScopeHeader))
		if err != nil {
			refuseBy(w, err, answerTimeout)
			return
		}
		path := r.URL.EscapedPath()
		// EscapedPath writes a "%" of its own for some bytes, such as "|", that
		// the request has as they are. A raw path that is the decoded path holds
		// no escape, and is what the request has.
		if r.URL.RawPath != "" && r.URL.RawPath == r.URL.Path {
			path = r.URL.RawPath
		}
		if body, ok := descriptions[path]; ok {
			if r.Method != http.MethodGet {
				refuseBy(w, Errorf(InvalidArgument, "a description is read with GET"), answerTimeout)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			rc := http.NewResponseController(w)
			boundUnread(w, answerTimeout)
			bounded(answerTimeout, rc.SetWriteDeadline, func() {
				w.Write(body)
				rc.Flush()
			})
			return
		}
		path, rest, ok := find(path)
		if !ok {
			refuseBy(w, Errorf(NotFound, "not found"), answerTimeout)
			return
		}
		if rest != "" {
			r = r.WithContext(context.WithValue(r.Context(), restKey{}, rest))
		}
		stream, isStream := streams[path]
		if r.Method != http.MethodPost {
			refuseBy(w, Errorf(InvalidArgument, "a call is made with POST"), answerTimeout)
			return
		}
		facts := &Facts{}
		serve := func(w http.ResponseWriter) {
			if admit := admits[path]; admit != nil {
				release, err := admit(withScope(r.Context(), scope))
				if err != nil {
					refuseBy(w, err, cmp.Or(timeouts[path], answerTimeout))
					return
				}
				defer release()
			}
			if isStream {
				serveStream(stream, w, r, scope, facts)
				return
			}
			serveTyped(calls[path], timeouts[path], w, r, scope, facts)
		}
		if unrecorded[path] {
			serve(w)
			return
		}
		// The span has the name of the endpoint; its resource names the service.
		around(w, r, path[strings.LastIndexByte(path, '/')+1:], facts, serve)
	}}
}

// handler is what Handler returns.
type handler struct {
	serve http.HandlerFunc
	// serves says whether path is that of an endpoint, or one below it that it
	// takes. A server of connect/v1 refuses an ask whose rest leads to none.
	serves func(path string) bool
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) { h.serve(w, r) }

// serveTyped answers a call of an endpoint that Typed makes. timeout is the
// endpoint's IOTimeout.
func serveTyped(call func(context.Context, []byte) (any, error), timeout time.Duration, w http.ResponseWriter, r *http.Request, scope RealmPath, facts *Facts) {
	rc := http.NewResponseController(w)
	fail := func(err error) { writeErrorBy(w, err, cmp.Or(timeout, answerTimeout)) }
	var body []byte
	var err error
	began := time.Now()
	bounded(timeout, rc.SetReadDeadline, func() {
		body, err = io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	})
	if err != nil {
		// Nothing here reads the rest of the body. On HTTP/1.1, net/http reads
		// some of it, so that a caller that writes its whole body before it
		// reads still gets the answer. That read has the bound of boundUnread,
		// and never one after that of the body: after a body that stalls, the
		// deadline has passed.
		by := time.Now().Add(cmp.Or(timeout, answerTimeout) / 2)
		if end := began.Add(timeout); timeout > 0 && end.Before(by) {
			by = end
		}
		rc.SetReadDeadline(by)
		fail(Errorf(InvalidArgument, "the body cannot be read"))
		return
	}
	// JSON's own whitespace, and not Unicode's: a body of U+00A0 is
	// not JSON, so it is not an empty body either.
	if len(bytes.Trim(body, " \t\r\n")) == 0 {
		body = []byte("{}")
	}
	if err := checkBody(body, nil); err != nil {
		fail(err)
		return
	}
	ctx := withFacts(withScope(r.Context(), scope), facts)
	if tp, ok := ParseTraceParent(r.Header.Values(TraceHeader)); ok {
		ctx = withTrace(ctx, tp)
	}
	out, err := call(ctx, body)
	if err != nil {
		fail(err)
		return
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		fail(err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	bounded(timeout, rc.SetWriteDeadline, func() {
		w.Write(append(encoded, '\n'))
		if timeout > 0 {
			rc.Flush()
		}
	})
}

// bounded runs a read or a write with a deadline of timeout, when timeout is
// above 0. The deadline goes after it: the server watches the connection while
// the call runs.
func bounded(timeout time.Duration, set func(time.Time) error, f func()) {
	if timeout > 0 {
		set(time.Now().Add(timeout))
		defer set(time.Time{})
	}
	f()
}

// writeErrorBy is WriteError with timeout for the answer to reach the caller.
// It flushes within that bound: HTTP/2 holds a small answer until the handler
// returns, and no deadline ends that write.
func writeErrorBy(w http.ResponseWriter, err error, timeout time.Duration) {
	rc := http.NewResponseController(w)
	bounded(timeout, rc.SetWriteDeadline, func() {
		WriteError(w, err)
		rc.Flush()
	})
}

// boundUnread bounds the read of a body that nothing has read, for an answer
// with timeout to reach its caller. On HTTP/1.1, net/http reads the body before
// it writes the head of an answer, and the deadline of the write does not end
// that read. This one ends before it, so that the answer still goes. It stays
// after the call, for net/http reads the body again as it closes it.
func boundUnread(w http.ResponseWriter, timeout time.Duration) {
	http.NewResponseController(w).SetReadDeadline(time.Now().Add(timeout / 2))
}

// refuseBy is writeErrorBy for a call whose body nothing has read.
func refuseBy(w http.ResponseWriter, err error, timeout time.Duration) {
	boundUnread(w, timeout)
	writeErrorBy(w, err, timeout)
}

// splitRest splits /<service>/<endpoint>/<rest>, and reports false for any
// other path, and for a rest with an empty part, "." or "..".
func splitRest(path string) (endpoint, rest string, ok bool) {
	parts := strings.Split(path, "/")
	if len(parts) < 4 || slices.ContainsFunc(parts[3:], func(p string) bool { return p == "" || p == "." || p == ".." }) {
		return "", "", false
	}
	return strings.Join(parts[:3], "/"), strings.Join(parts[3:], "/"), true
}

// serveStream runs the handler of an endpoint in another format in scope.
// The handler learns the scope from Scope alone, and the request that it gets
// carries no header whose name starts with "Sealab-". A pass-through that
// copies the request's headers onward then cannot pass the caller's realm path
// on, or any other header of sealab's.
func serveStream(c Call, w http.ResponseWriter, r *http.Request, scope RealmPath, facts *Facts) {
	r = r.Clone(withFacts(withScope(r.Context(), scope), facts))
	r = r.WithContext(hop.WithOwn(r.Context(), hop.RemoveOwn(r.Header)))
	sw := &streamWriter{w: w}
	if r.Body != nil {
		r.Body = &streamBody{ReadCloser: r.Body, sw: sw}
	}
	c.stream.ServeHTTP(sw, r)
	if !sw.wrote {
		sw.WriteHeader(http.StatusOK)
	}
}

// streamWriter is the ResponseWriter of an endpoint in another format. It
// turns a 101 and every 3xx into internal, as docs/realm-contract.md, "What a
// service does", forbids both, and sends no other 1xx. It flushes, and sets the
// deadline of a read and of a write, so that a handler can end one that blocks. It offers nothing else: neither Hijack
// nor Unwrap, so that http.ResponseController cannot reach the connection.
type streamWriter struct {
	w http.ResponseWriter
	// wrote says that the status is sent, and refused that it was
	// refused; the handler's writes after a refusal go nowhere.
	wrote, refused bool
	// answered says that the status is sent. streamBody reads it, perhaps
	// in another goroutine than the writer's.
	answered atomic.Bool
}

// streamBody is the body of a call to an endpoint in another format. It
// fails a read that starts after the answer has begun.
type streamBody struct {
	io.ReadCloser
	sw *streamWriter
}

var errBodyAfterAnswer = errors.New("service: the body is read after the answer began; a stream goes one way at a time")

func (b *streamBody) Read(p []byte) (int, error) {
	if b.sw.answered.Load() {
		return 0, errBodyAfterAnswer
	}
	return b.ReadCloser.Read(p)
}

var errRefusedStatus = errors.New("service: the handler wrote a status that a service never sends")

func (s *streamWriter) Header() http.Header { return s.w.Header() }

func (s *streamWriter) WriteHeader(status int) {
	switch {
	case s.wrote:
		return
	case status == http.StatusSwitchingProtocols || status >= 300 && status < 400:
		s.wrote, s.refused = true, true
		s.answered.Store(true)
		clear(s.w.Header())
		refuseBy(s.w, Errorf(Internal, "the service failed"), answerTimeout)
		return
	case status >= 100 && status < 200:
		return
	}
	s.wrote = true
	s.answered.Store(true)
	s.w.WriteHeader(status)
}

func (s *streamWriter) Write(b []byte) (int, error) {
	if !s.wrote {
		s.WriteHeader(http.StatusOK)
	}
	if s.refused {
		return 0, errRefusedStatus
	}
	return s.w.Write(b)
}

func (s *streamWriter) Flush() { s.FlushError() }

// SetWriteDeadline sets the deadline of the writes to the client; a deadline in
// the past ends a write that blocks. http.ResponseController.SetWriteDeadline
// calls it.
func (s *streamWriter) SetWriteDeadline(t time.Time) error {
	return http.NewResponseController(s.w).SetWriteDeadline(t)
}

// SetReadDeadline sets the deadline of the reads of the body.
// http.ResponseController.SetReadDeadline calls it.
func (s *streamWriter) SetReadDeadline(t time.Time) error {
	return http.NewResponseController(s.w).SetReadDeadline(t)
}

// FlushError flushes, and returns the error of a part that cannot be sent.
// http.ResponseController.Flush calls it.
func (s *streamWriter) FlushError() error {
	if !s.wrote {
		s.WriteHeader(http.StatusOK)
	}
	if s.refused {
		return errRefusedStatus
	}
	return http.NewResponseController(s.w).Flush()
}

// describe encodes the description of s, with the members of
// docs/realm-contract.md, "Descriptions", and no others. An endpoint in
// another format has name and description alone.
func describe(s Service) ([]byte, error) {
	type example struct {
		Input  json.RawMessage `json:"input"`
		Output json.RawMessage `json:"output"`
	}
	type endpoint struct {
		Name         string             `json:"name"`
		Description  string             `json:"description"`
		InputSchema  *jsonschema.Schema `json:"inputSchema"`
		OutputSchema *jsonschema.Schema `json:"outputSchema"`
		Examples     []example          `json:"examples"`
	}
	type other struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	type description struct {
		Service     string `json:"service"`
		Protocol    string `json:"protocol,omitempty"`
		Description string `json:"description"`
		Endpoints   []any  `json:"endpoints"`
	}
	// A nil list would encode as null, and the contract says [].
	d := description{Service: s.Name, Protocol: s.Protocol, Description: s.Description, Endpoints: []any{}}
	for _, e := range s.Endpoints {
		if e.Call.stream != nil {
			if len(e.Examples) > 0 {
				return nil, fmt.Errorf("the endpoint %s has no schemas, and has examples", e.Name)
			}
			d.Endpoints = append(d.Endpoints, other{e.Name, e.Description})
			continue
		}
		if e.Call.f == nil {
			return nil, fmt.Errorf("the endpoint %s has no Call", e.Name)
		}
		examples := []example{}
		for _, x := range e.Examples {
			examples = append(examples, example{json.RawMessage(x.Input), json.RawMessage(x.Output)})
		}
		d.Endpoints = append(d.Endpoints, endpoint{e.Name, e.Description, e.Call.input, e.Call.output, examples})
	}
	// Prose may show a path such as /<service>, and an agent reads it as
	// sent. json.Marshal would send \u003cservice\u003e.
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(d); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// explain turns an error of jsonschema-go into a message for a client. The
// module's error reads "validating root: validating /properties/a: <reason>":
// one prefix for each schema that it entered, and the reason of the innermost.
// The reason can quote the whole value that failed, so only known reasons are
// passed on, rewritten, and any other is cut short.
//
// The schema path names members, not places in the value: "mounts[].source"
// is the source of some mount. The module does not report which one.
func explain(msg string, root *jsonschema.Schema) string {
	path := "root"
	for {
		rest, ok := strings.CutPrefix(msg, "validating ")
		if !ok {
			break
		}
		where, reason, ok := strings.Cut(rest, ": ")
		if !ok {
			break
		}
		path, msg = where, reason
	}
	member, schema := memberPath(path, root)
	at := ""
	if member != "" {
		at = " at " + member
	}
	if names, ok := strings.CutPrefix(msg, "required: missing properties: "); ok {
		return at + ": missing " + plural("member", names)
	}
	if names, ok := strings.CutPrefix(msg, "unexpected additional properties "); ok {
		known := "this object takes no members"
		if schema != nil && len(schema.PropertyOrder) > 0 {
			known = "the members are " + quoted(schema.PropertyOrder)
		}
		return at + ": unknown " + plural("member", names) + "; " + known
	}
	if m := typeReason.FindStringSubmatch(msg); m != nil {
		want := strings.ReplaceAll(strings.Trim(m[2], `"`), ", ", " or ")
		want = strings.TrimPrefix(want, "one of ")
		return at + ": want " + strings.Trim(want, `"`) + ", got " + m[1]
	}
	const max = 200
	if len(msg) > max {
		msg = msg[:max] + "..."
	}
	return at + ": " + msg
}

// typeReason matches the module's reason for a value of the wrong type,
// "type: <value> has type "integer", want "string"". The value comes first and
// may hold any text, so the match anchors on the end.
var typeReason = regexp.MustCompile(`has type "([a-z]+)", want (one of "[a-z, ]+"|"[a-z]+")$`)

// memberPath turns a schema path such as /properties/mounts/items/properties/
// source into mounts[].source, and finds the schema there.
func memberPath(path string, root *jsonschema.Schema) (string, *jsonschema.Schema) {
	if path == "root" {
		return "", root
	}
	var b strings.Builder
	s := root
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for i := 0; i < len(parts); i++ {
		switch parts[i] {
		case "properties":
			if i+1 == len(parts) {
				return path, nil
			}
			i++
			if b.Len() > 0 {
				b.WriteByte('.')
			}
			b.WriteString(parts[i])
			if s != nil {
				s = s.Properties[parts[i]]
			}
		case "items":
			b.WriteString("[]")
			if s != nil {
				s = s.Items
			}
		case "additionalProperties":
			b.WriteString(".*")
			if s != nil {
				s = s.AdditionalProperties
			}
		default:
			return path, nil
		}
	}
	return b.String(), s
}

// plural reads the module's list of names, written with %q as ["a" "b"], and
// writes `member "a"` or `members "a", "b"`. A name is a client's own text, so
// each one is cut short, and so is the list.
func plural(noun, list string) string {
	var names []string
	rest := strings.TrimPrefix(list, "[")
	for {
		q, err := strconv.QuotedPrefix(rest)
		if err != nil {
			break
		}
		name, _ := strconv.Unquote(q)
		names = append(names, name)
		rest = strings.TrimPrefix(rest[len(q):], " ")
	}
	if len(names) == 1 {
		return noun + " " + quoted(names)
	}
	return noun + "s " + quoted(names)
}

// quoted writes at most maxNames names, each quoted and cut to maxName bytes.
func quoted(names []string) string {
	const maxNames, maxName = 8, 64
	var q []string
	for i, n := range names {
		if i == maxNames {
			q = append(q, "...")
			break
		}
		if len(n) > maxName {
			n = n[:maxName] + "..."
		}
		q = append(q, strconv.Quote(n))
	}
	return strings.Join(q, ", ")
}
