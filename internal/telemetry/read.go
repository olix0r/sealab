//go:build cgo

package telemetry

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
	"tangled.org/olix0r.net/sealab/service"
)

// ReadProtocol is what the read service speaks.
const ReadProtocol = readapi.Protocol

// aliveEvery is the interval at which a follow with nothing to give writes a
// line. It is far below the stillness for which the Linker ends a call.
var aliveEvery = time.Minute

// followAtOnce is the count of the exports that Follow reads in one step.
const followAtOnce = 64

// followLastMost is the most that Follow takes as last.
const followLastMost = 10000

// usageAtOnce is the most rows of one answer of Usage.
var usageAtOnce = 1000

// betweenReads runs between the two reads of one step of Follow: the read
// of which exports come next, and the read of each one. A test removes an
// export there.
var betweenReads = func(int) {}

// callsMost is the most calls of one answer of Calls.
var callsMost = 1000

// traceAtOnce is the most spans of one answer of Trace.
var traceAtOnce = 1000

// The inputs and the answers of Usage and of Trace are in readapi, for a
// reader that holds no store.
type (
	UsageInput  = readapi.UsageInput
	UsageOutput = readapi.UsageOutput
	UsageRow    = readapi.UsageRow
	TraceInput  = readapi.TraceInput
	TraceOutput = readapi.TraceOutput
	Span        = readapi.Span
	Link        = readapi.Link
	CallsInput  = readapi.CallsInput
	CallsOutput = readapi.CallsOutput
	ServedCall  = readapi.ServedCall
)

// followInput is the body of Follow.
type followInput struct {
	Path    string           `json:"path,omitempty"`
	Signals []string         `json:"signals,omitempty"`
	Cursor  string           `json:"cursor,omitempty"`
	Last    *json.RawMessage `json:"last,omitempty"`
	Once    bool             `json:"once,omitempty"`
}

// ReadServices returns the read service.
func (s *Service) ReadServices() []service.Service {
	out := service.Service{
		Name:     otlp.ReadName,
		Protocol: ReadProtocol,
		Description: "Reads the telemetry that the tasks of the caller's realm and of the realms below it sent. " +
			"A caller reads its own path and what is below it, and nothing else: each path in a question and in an answer is below the caller's own, so / is the caller. " +
			"A task's own path has nothing below it, so a task reads what it sent itself. " +
			"The service keeps the exports up to a bound and removes the oldest first, and keeps the model calls, the calls that wait for the record of their connection, and the spans that it read out of them up to a bound of their own, above which the rows of the exports that it took first go. " +
			"It keeps the records of connections apart from those rows, up to a count of " + strconv.Itoa(maxConnections) + ", above which the record unused the longest goes.",
		Endpoints: []service.Endpoint{
			{
				Name: "Usage",
				Description: "Returns what a path and the paths below it spent on model calls: for each path and model the count of the calls, the tokens by kind, and the times of the first and the last call. " +
					"It gives no cost. " +
					"It sums the facts that an inference service stated of its call on its span of the call: gen_ai.response.model and the four keys gen_ai.usage.input_tokens, gen_ai.usage.cache_read.input_tokens, gen_ai.usage.cache_write.input_tokens and gen_ai.usage.output_tokens. A span that states one of them is one call, when it is a span of the speaker system or one that the rule below covers. A span counts once, by its speaker, the path that sent it, its trace id and its span id: a sender that delivers it again, before or after the Linker's record of its connection, adds no call and changes no sum. A span of a task is one call of another path when it states one of them, it has a link with the attribute sealab.connection to the Linker's span of a connection of that path, the service holds the record of that connection, that connection led to the path that sent the span, the Linker's span states no status but 101, and the span starts at or after the start of the Linker's span. The Linker's span ends at the answer to the ask and the connection lives on, so that end bounds nothing. The service holds the records of at most " + strconv.Itoa(maxConnections) + " connections: the record unused the longest goes first, a call on a connection refreshes its record, and a call whose record went counts for nobody. A parent that is the Linker's span of the connection, with no such link, gives nothing. Such a span counts also when it comes before the Linker's record of the connection: it counts when the record comes. A span from the host's socket with such a link follows the same rule, and is no call of the root. Any other span of a task, a record of a harness such as the event api_request of Claude Code, and a call that stated no fact are in no sum. " +
					"A count is stated when it is a whole number from 0 to 2^40, and else it is not stated. input_tokens is the input less the cache read and the cache write that the call stated, and at least 0. " +
					"uncounted_calls holds the calls of the row that state no count of the input or of the output, and calls holds them too; the cache kinds are not in it, because a provider may state none. " +
					"A call stays in the sums when the service no longer keeps its export, until its row goes under the bound of the rows: rows_after then says the time of the latest export whose rows went, and a call of an export that the service took up to it can be gone. " +
					"A later part counts without the calls whose rows went after the first part. " +
					"An answer has at most 1000 rows; an answer with more to give has the member more, and Usage with the same input and that value as after gives the next rows. " +
					"invalid_argument: the path is no path, since or until is no time in RFC 3339, or after is no value of more.",
				Examples: []service.Example{{
					Input:  `{"path":"/k3v9x2ma","since":"2026-12-14T00:00:00Z"}`,
					Output: `{"rows":[{"path":"/k3v9x2ma/p07dq4ze","model":"claude-sonnet-5-5","calls":5,"input_tokens":10,"output_tokens":244,"cache_read_tokens":81587,"cache_write_tokens":1219,"uncounted_calls":0,"first":"2026-12-14T12:00:00Z","last":"2026-12-14T12:00:14Z"}],"cursor":"28"}`,
				}},
				Call: service.Typed(s.usage),
			},
			{
				Name: "Trace",
				Description: "Returns the spans of one trace that the caller can read: for each span the path that sent it, its id, its parent's id, its name, its start, its duration, whether it states an error, the ids of each span that it links to, and for a span of the system's who chose its trace. " +
					"It gives the facts of a span of the speaker system, and of a span of a server of a connection, which the server wrote, and no other attribute and no event of a span; of a link it gives the ids alone. Of a span with the name sealab.connection and the speaker system, facts holds these, each when the store has it: url.path, the path of the ask as the client wrote it, without its query and without the scheme, login and host of an absolute URL, of at most " + strconv.Itoa(otlp.MaxConnectionPath) + " bytes; sealab.service, the name by which the caller holds the service; sealab.host_service, the root's name of it; http.response.status_code, 101 or the status of the refusal; error.message, the message of the refusal, of at most " + strconv.Itoa(otlp.MaxConnectionReason) + " bytes, or a fixed text for a start object of a task that is refused with invalid_argument; and sealab.server.path, the server's path below your own, only when it is your own path or below it, which the path in the question does not change. error is true for a refusal, also below 500. A span that an older Linker wrote has no url.path and no error.message, and a row that an older service kept has no status 101. A span with that name and another speaker has no facts. Follow gives the export that holds the rest, while the service keeps it; of a span of the speaker server it gives the facts, the status and the bytes of the answer, and no other attribute and no event. " +
					"A span keeps its first 16 facts that follow the rules of the facts of a call; any other span of a task, and the span of a task's life, have none. " +
					"The span of a task's life, open or ended, of the speaker system also gives label, the task's label, and realm_name, the last part of the name of its realm, from the Linker's attributes; a value that has not the form of a part of a realm's name is dropped, and they are no facts. " +
					"A span keeps its first 16 links with valid ids; a link with other ids is dropped, and the links after the sixteenth are dropped, with no mark. " +
					"A span of a task's life is open, with no duration, from the Linker's record of the task's start until the span comes with its end, and for good when it never comes. " +
					"A span stays in the answer when the service no longer keeps its export, until its row goes under the bound of the rows: rows_after then says the time of the latest export whose rows went, and a span of an export that the service took up to it can be gone; a span that came twice goes with its first export. " +
					"An open span is a row as another: when it goes, the answer lacks the span of the task's life until it comes with its end, and the task's spans name a parent that the answer does not hold. " +
					"A span is in a trace when its ids are 32 and 16 hexadecimal digits; a span that a sender gave twice is one span. " +
					"A sender chooses its ids, so two paths can state one span_id, and so can a task and the system in one path: a span is one by its path, its speaker and its span_id together. " +
					"A span with the speaker task is the word of a program of that path, in each field. " +
					"A span with the speaker system, of a path below the root of the host, is the Linker's: of an ask of a connection that the path made, of a call of a service below /sys that the Linker serves itself, or of a task's life. " +
					"A span with the name sealab.connection and the speaker system is the Linker's span of a connection that the path made to a server. The Linker writes it when it answers the ask, and it runs from the ask to the answer. A store can also hold those that the Linker of v0.1.0-rc.4 wrote, and one that is open there stays open. " +
					"Of its span of a call, the Linker states the path, the service in the name, the start, the duration, the span_id and the error, which is true when the answer was 500 or above or the call was cut. " +
					"The caller of the call chose the endpoint in its name, and a span with no error can be a call that was refused. " +
					"trace_by says who chose the trace of such a span: linker when the Linker started the trace, client when a call chose it with a traceparent that names another trace than that of its task, and maker when a maker chose it in the TRACEPARENT of a task's environment. " +
					"The word goes down with the trace: a task has the word of the call that started it, so linker stands only where no client and no maker above chose the trace. " +
					"A trace that a client or a maker chose is a claim, and can be the trace of another path. " +
					"The word says nothing of the parent. A call that brings a traceparent chooses its parent, also in the trace of its own task, where it keeps the word of that task. " +
					"So tasks that share a trace, such as a task and the tasks that it started, can each put a span with linker below a span of another path in that trace. A span does not say whether its call brought a traceparent, so a reader cannot tell a parent that the caller chose from one that the Linker states. " +
					"The answer holds also each span that a server of such a connection sent of a call on it, when the rule of Usage for a server's span holds for it as the service takes the span, or as it takes the record of the connection, with or without the facts of a model call: in the trace that the server gave it, also when the service moved the span to another trace. " +
					"An answer whose path in the question holds the server's path gives such a span with the speaker task at the server's path. Any other answer gives it with the speaker server and the path that made the connection, and never with the server's path, also when the caller can read that path. A span that fails the rule is not in the answer for the connection. " +
					"At the root of the host, a span with the speaker system is the Linker's span of a call from the host's socket, or the word of a caller of that socket. " +
					"A trace of which the caller can read no span gives an empty list, as a trace that the service does not know does. " +
					"The spans come in the order of their starts, at most 1000 in one answer; an answer with more to give has a cursor. " +
					"The trace of a task is the trace of the call that started it, or the trace that the task's environment names in TRACEPARENT: Show of the task gives its id. A call of the task that brings no trace context of its own is in that trace, but for one on a connection whose ask brought a traceparent of its own. " +
					"A span with the name sealab.task and the speaker system, of a path below the root, is the span of a task's life, for the task of that path, which the Linker states when the task ends: its start, its end as the Linker learned it, and an error when the task failed or was lost. " +
					"Before that, from the Linker's record of the task's start, the answer holds the same span open, with open true and no duration, so a task that runs is in its trace. " +
					"It is below the Linker's span of the Run or Spawn that started the task, which has the path of the caller, or below the span that a maker named in the TRACEPARENT of the task's environment. The task's calls with no trace context of their own are below it, but for those on a connection that an ask switched, which are below the span of the ask. A span below it names a parent that this answer does not hold only when the Linker's record of the start was lost, or the task started while the host had no telemetry service. " +
					"invalid_argument: trace_id is no 32 hexadecimal digits or is all zeros, the path is no path, or the cursor is none of this endpoint.",
				Examples: []service.Example{{
					Input:  `{"trace_id":"4bf92f3577b34da6a3ce929d0e0e4736"}`,
					Output: `{"spans":[{"speaker":"task","path":"/k3v9x2ma/p07dq4ze","span_id":"00f067aa0ba902b7","name":"claude_code.interaction","start":"2026-12-14T12:00:00Z","duration_ns":5000000000},{"speaker":"task","path":"/k3v9x2ma/p07dq4ze","span_id":"53995c3f42cd8ad8","parent_span_id":"00f067aa0ba902b7","name":"claude_code.llm_request","start":"2026-12-14T12:00:02Z","duration_ns":1500000000}]}`,
				}},
				Call: service.Typed(s.trace),
			},
			{
				Name: "Calls",
				Description: "Returns the newest calls, at most 1000, that the servers of connections state of a service that a path and the paths below it hold: for each call the path that made the connection, the name, the endpoint, the trace, the span, the start, the duration and whether the call failed. " +
					"It holds the calls on a connection from a caller to a server, which the Linker did not see: the server states each with a span, which counts by the rule of Usage for a server's span, with or without the facts of a model call. The Linker's span of a connection ends at the answer to the ask and the connection lives on, so the answer holds each call that starts at or after the start of that span. A call that comes after the record of its connection went, under the bound of the records that Usage states, is not in it. " +
					"The answer never names the server's path. status, bytes_up and bytes_down are what the server's span states of its answer, and the server's word: a call whose span states none has none. For a caller at the root of the host that asks for the path /, service is the root's name of the service; for any other caller or path, it is the name by which the callers hold it. " +
					"A call stays when the service no longer keeps its export, until its row goes under the bound of the rows. " +
					"invalid_argument: the path is no path.",
				Examples: []service.Example{{
					Input:  `{"service":"model","path":"/k3v9x2ma"}`,
					Output: `{"calls":[{"path":"/k3v9x2ma/p07dq4ze","service":"model","endpoint":"Messages","trace_id":"4bf92f3577b34da6a3ce929d0e0e4736","span_id":"53995c3f42cd8ad8","start":"2026-12-14T12:00:02Z","duration_ns":1500000000,"status":200,"bytes_up":512,"bytes_down":2048}]}`,
				}},
				Call: service.Typed(s.calls),
			},
			{
				Name: "Follow",
				Description: "Gives each export after a cursor, as it comes, until the caller ends the call; with once, it gives what the service holds when the call starts, and then ends. " +
					"The exports of a path are those that the path and the paths below it sent, and those of a server elsewhere that hold a call on a connection of one of them. In the place of such an export of a server, export holds the spans that count for those callers and no other, made of the rows: a resource for each caller and each name by which it holds the server, with sealab.path as the caller, sealab.speaker as server and that name as service.name; the path of the line is that of the first. A form that would make the line longer than its bound holds only the first of those spans that fit, and says no count of the others; Trace gives them. A span whose connection the service does not know when the reader passes its export is not given later. " +
					"The body is a JSON object with five members, each of which may be absent: path, the caller's own path as / or a path below it, for the exports of that path and below; signals, a list of traces, metrics and logs, for those signals alone; cursor, from Usage or from a line of this answer, for the exports after it; last, a whole number from 1 to 10000, for the newest exports; and once, true or false, for a whole answer. With last N, the answer starts with the Nth newest export that the service holds when the call starts, at and below the path and of the signals, gives those in the order of their cursors, and goes on as without last; with fewer, it starts with the oldest. last and cursor together are refused. With neither, the answer starts with the oldest export that the service keeps. " +
					"With once true, the answer gives each export that the service holds when the call starts and that the other members select, in the order of their cursors, and then ends with no error and no line for the end; with no such export it ends with none. An export that comes while the answer is under way can be in it or not, and never makes it go on. once goes with each other member: with last, the newest exports alone; with cursor, the exports after it, so that a call with the cursor of the last line gives what came since. The call starts no wait for new exports and sends no empty object. " +
					"The answer is a stream of JSON objects, one to a line, with the content type application/x-ndjson, and a line has at most 2 MiB. " +
					"A line with the member export is one export: export is OTLP in JSON, as opentelemetry.io/docs/specs/otlp defines it, and is the export whole, or for an export of a server elsewhere the form above; path is the path that sent it, or for that form the path of the first caller, below the caller's own; signal is its signal; at is when the service took it, in RFC 3339; and cursor continues after this line. " +
					"Below its resources an export that a path of the question sent is as its sender wrote it, but the service removes the attribute sealab.server.path from each span and record of an export of the speaker system. A span that a task sent can hold the attribute sealab.trace_by, which is the Linker's word only in an export whose resource has sealab.speaker as system. " +
					"A line with the member gone alone, which is true, says that exports of the caller's path are no longer kept, at the place in the stream where they were; it says no count. A caller with no cursor, or with last, has no such line before its first export. " +
					"An empty object says that the call lives. A line with the member error ends the answer: it is an error in the form of every service. " +
					"invalid_argument, before the stream starts: the body is above 65536 bytes or is no such object, the path is no path, a signal is none of the three, the cursor is none of this service, last is none of 1 to 10000, or last comes with a cursor.",
				Call: service.Stream(http.HandlerFunc(s.follow)),
			},
		},
	}
	for i := range out.Endpoints {
		e := &out.Endpoints[i]
		e.Admit, e.IOTimeout = s.admitRead, s.bodyTimeout
		bound := fmt.Sprintf(" The service holds at most %d calls of its endpoints of one path and %d of all paths at once, and at most %d of the root, which count apart, and refuses one more with unavailable. The read of a body takes at most %v", maxPathReads, maxReads, maxRootReads, bodyTimeout)
		if e.Name == "Follow" {
			// The handler bounds its own reads and writes.
			e.IOTimeout = 0
			bound += fmt.Sprintf(". A call of Follow counts until it ends, and it ends when a write waits %v for its reader, or when its client takes no byte of its HTTP/2 connection for 30 seconds.", writeTimeout)
		} else {
			bound += ", and so does the write of the answer."
		}
		e.Description += bound
	}
	return []service.Service{out}
}

// admitRead takes a place for a call of the read service, until the call ends.
// The root is the system: its callers are the operator's, whom no task shuts
// out.
func (s *Service) admitRead(ctx context.Context) (func(), error) {
	caller, err := service.Scope(ctx)
	if err != nil {
		return nil, err
	}
	return s.reads.enter(caller.String(), caller.IsRoot())
}

// below returns the absolute path of a path that a caller gave, which is
// below the caller's own path.
func below(caller service.RealmPath, given string) (service.RealmPath, error) {
	if given == "" {
		return caller, nil
	}
	rel, err := service.ParseRealmPath(given)
	if err != nil {
		return service.RealmPath{}, service.Errorf(service.InvalidArgument, "%q is no path: use / for your own path, or a path below it, such as /k3v9x2ma", given)
	}
	p := caller
	for _, id := range rel.Parts() {
		if p, err = p.Child(id); err != nil {
			return service.RealmPath{}, err
		}
	}
	return p, nil
}

// relative returns a key of the store as the caller reads it: the path below
// the caller's own.
func relative(caller service.RealmPath, k string) string {
	rest := strings.TrimSuffix(strings.TrimPrefix(k, key(caller.String())), "/")
	return "/" + rest
}

func instant(nanos int64) string {
	return time.Unix(0, nanos).UTC().Format(time.RFC3339Nano)
}

// bound reads an instant of a window, and gives missing for an absent one.
func bound(name, value string, missing int64) (int64, error) {
	if value == "" {
		return missing, nil
	}
	t, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return 0, service.Errorf(service.InvalidArgument, "%s is %q, which is no time in RFC 3339, such as 2026-12-14T12:00:00Z", name, value)
	}
	return t.UnixNano(), nil
}

func (s *Service) usage(ctx context.Context, in UsageInput) (UsageOutput, error) {
	caller, err := service.Scope(ctx)
	if err != nil {
		return UsageOutput{}, err
	}
	path, err := below(caller, in.Path)
	if err != nil {
		return UsageOutput{}, err
	}
	since, err := bound("since", in.Since, math.MinInt64)
	if err != nil {
		return UsageOutput{}, err
	}
	until, err := bound("until", in.Until, math.MaxInt64)
	if err != nil {
		return UsageOutput{}, err
	}
	// The place of the last row of the part before: the cursor of the first
	// part, the path of the row as the caller reads it, and its model. Each
	// part sums the calls up to that one cursor, so the parts sum one state
	// of the store, and a reader that follows from the cursor gets each
	// export that no part counted. A model can hold any byte, so it is last.
	var afterKey, afterModel string
	var upto int64
	if in.After != "" {
		place, err := base64.RawURLEncoding.DecodeString(in.After)
		first, rest, found := strings.Cut(string(place), "\x00")
		rel, model, found2 := strings.Cut(rest, "\x00")
		var p service.RealmPath
		ok := err == nil && found && found2
		if ok {
			upto, err = strconv.ParseInt(first, 10, 64)
			ok = err == nil && upto >= 0 && strconv.FormatInt(upto, 10) == first
		}
		if ok {
			p, err = below(caller, rel)
			ok = err == nil
		}
		if !ok {
			return UsageOutput{}, service.Errorf(service.InvalidArgument, "after is %q, which is no place of Usage: give the member more of the answer before, or none", in.After)
		}
		afterKey, afterModel = key(p.String()), model
	} else {
		upto = -1
	}
	// One row above the part says whether the sums have more.
	sums, cursor, gone, anyGone, err := s.store.usage(ctx, path.String(), since, until, upto, afterKey, afterModel, usageAtOnce+1)
	if err != nil {
		s.log.LogAttrs(ctx, 0, "usage", slogErr(err))
		return UsageOutput{}, service.Errorf(service.Unavailable, "the store cannot be read")
	}
	out := UsageOutput{Rows: make([]UsageRow, 0, min(len(sums), usageAtOnce)), Cursor: strconv.FormatInt(cursor, 10)}
	if anyGone {
		out.RowsAfter = instant(gone)
	}
	if len(sums) > usageAtOnce {
		sums = sums[:usageAtOnce]
		last := sums[len(sums)-1]
		out.More = base64.RawURLEncoding.EncodeToString([]byte(out.Cursor + "\x00" + relative(caller, last.path) + "\x00" + last.model))
	}
	for _, u := range sums {
		out.Rows = append(out.Rows, UsageRow{
			Path: relative(caller, u.path), Model: u.model, Calls: u.calls,
			UncountedCalls: u.uncounted, InputTokens: u.input, OutputTokens: u.output, CacheReadTokens: u.cacheRead, CacheWriteTokens: u.cacheWrite,
			First: instant(u.first), Last: instant(u.last),
		})
	}
	return out, nil
}

func (s *Service) trace(ctx context.Context, in TraceInput) (TraceOutput, error) {
	caller, err := service.Scope(ctx)
	if err != nil {
		return TraceOutput{}, err
	}
	id, ok := hexID(in.TraceID, 32)
	if !ok {
		return TraceOutput{}, service.Errorf(service.InvalidArgument, "trace_id is %q, which is no id of a trace: it has 32 hexadecimal digits that are not all zero, such as 4bf92f3577b34da6a3ce929d0e0e4736", in.TraceID)
	}
	path, err := below(caller, in.Path)
	if err != nil {
		return TraceOutput{}, err
	}
	// The cursor is the place of the last span of the part before: its
	// start and the id of its row.
	afterStart, afterID := int64(math.MinInt64), int64(0)
	if in.Cursor != "" {
		start, row, found := strings.Cut(in.Cursor, ".")
		var e1, e2 error
		afterStart, e1 = strconv.ParseInt(start, 10, 64)
		afterID, e2 = strconv.ParseInt(row, 10, 64)
		if !found || e1 != nil || e2 != nil || afterID < 1 {
			return TraceOutput{}, service.Errorf(service.InvalidArgument, "the cursor %q is none of Trace: give the cursor of the answer before, or none", in.Cursor)
		}
	}
	// One span above the part says whether the trace has more.
	spans, gone, anyGone, err := s.store.trace(ctx, path.String(), id, afterStart, afterID, traceAtOnce+1)
	if err != nil {
		s.log.LogAttrs(ctx, 0, "trace", slogErr(err))
		return TraceOutput{}, service.Errorf(service.Unavailable, "the store cannot be read")
	}
	out := TraceOutput{Spans: make([]Span, 0, min(len(spans), traceAtOnce))}
	if anyGone {
		out.RowsAfter = instant(gone)
	}
	if len(spans) > traceAtOnce {
		spans = spans[:traceAtOnce]
		last := spans[len(spans)-1]
		out.Cursor = strconv.FormatInt(last.start, 10) + "." + strconv.FormatInt(last.id, 10)
	}
	for _, sp := range spans {
		// A span of a server that is not at or below the path of the question
		// is given at the path that made the connection: its own path can name
		// ids above the caller's realm.
		if sp.caller != "" && !within(path, sp.path) {
			sp.speaker, sp.path, sp.label, sp.realm = speakerServer, sp.caller, "", ""
		}
		var links []Link
		for _, l := range sp.links {
			links = append(links, Link{TraceID: l.traceID, SpanID: l.spanID})
		}
		var facts map[string]string
		failed := sp.failed
		switch {
		case sp.name != otlp.ConnectionSpanName:
			for _, f := range sp.facts {
				if facts == nil {
					facts = map[string]string{}
				}
				facts[f.Key] = f.Value
			}
		case sp.speaker == speakerSystem:
			// A refusal below 500 sets no status on the span, and is an
			// error to a reader all the same.
			facts, failed = connectionFacts(caller, sp.facts), failed || sp.refused()
		}
		out.Spans = append(out.Spans, Span{
			Speaker: sp.speaker, Path: relative(caller, sp.path), SpanID: sp.spanID, ParentSpanID: sp.parent, Name: sp.name,
			Start: instant(sp.start), DurationNS: sp.duration, Error: failed, TraceBy: sp.traceBy, Facts: facts, Label: sp.label, RealmName: sp.realm, Links: links, Open: sp.open,
		})
	}
	return out, nil
}

// within reports whether the key k is at or below the path.
func within(path service.RealmPath, k string) bool {
	from, before := span(key(path.String()))
	return k >= from && k < before
}

func (s *Service) calls(ctx context.Context, in CallsInput) (CallsOutput, error) {
	caller, err := service.Scope(ctx)
	if err != nil {
		return CallsOutput{}, err
	}
	path, err := below(caller, in.Path)
	if err != nil {
		return CallsOutput{}, err
	}
	calls, gone, anyGone, err := s.store.servedCalls(ctx, path.String(), in.Service, callsMost)
	if err != nil {
		s.log.LogAttrs(ctx, 0, "calls", slogErr(err))
		return CallsOutput{}, service.Errorf(service.Unavailable, "the store cannot be read")
	}
	out := CallsOutput{Calls: make([]ServedCall, 0, len(calls))}
	if anyGone {
		out.RowsAfter = instant(gone)
	}
	for _, c := range calls {
		out.Calls = append(out.Calls, ServedCall{
			Path: relative(caller, c.caller), Service: c.name, Endpoint: c.endpoint[strings.LastIndexByte(c.endpoint, '/')+1:],
			TraceID: c.traceID, SpanID: c.spanID, Start: instant(c.start), DurationNS: c.duration, Error: c.failed,
			Status: int(c.status.Int64), BytesUp: stated(c.up), BytesDown: stated(c.down),
		})
	}
	return out, nil
}

// stated returns the number of n, or nil for none.
func stated(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	return &n.Int64
}

// line is one line of the answer of Follow.
type line struct {
	Cursor string          `json:"cursor,omitempty"`
	Path   string          `json:"path,omitempty"`
	Signal string          `json:"signal,omitempty"`
	At     string          `json:"at,omitempty"`
	Export json.RawMessage `json:"export,omitempty"`
	Gone   bool            `json:"gone,omitempty"`
}

func (s *Service) follow(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, err := service.Scope(ctx)
	if err != nil {
		service.WriteError(w, err)
		return
	}
	rc := http.NewResponseController(w)
	rc.SetReadDeadline(time.Now().Add(s.bodyTimeout))
	// An error before the stream has the bound of a write too: it can quote
	// the body, and be above what HTTP/2 buffers.
	refuse := func(err error) {
		rc.SetWriteDeadline(time.Now().Add(s.writeTimeout))
		defer rc.SetWriteDeadline(time.Time{})
		service.WriteError(w, err)
		rc.Flush()
	}
	path, names, cursor, last, once, fresh, err := followOf(caller, r.Body)
	if err != nil {
		// Over HTTP/1.1, the answer to a body that is not read to its end
		// closes the connection: net/http otherwise reads the rest of the body
		// first, and a caller that stalls then takes the time of the answer.
		if r.ProtoMajor == 1 {
			w.Header().Set("Connection", "close")
		}
		refuse(err)
		return
	}
	// The server watches the connection for its end while the call goes on.
	rc.SetReadDeadline(time.Time{})
	if last > 0 {
		if cursor, err = s.store.before(ctx, path.String(), names, last); err != nil {
			s.log.LogAttrs(ctx, 0, "follow", slogErr(err))
			refuse(service.Errorf(service.Unavailable, "the store cannot be read"))
			return
		}
	}
	// With once, the answer ends at the newest export that the store holds
	// now: an export that comes later never extends it. This read comes after
	// the one of last: in the other order, an export between the two would be
	// one of the last N and past the end.
	end := int64(math.MaxInt64)
	if once {
		if end, err = s.store.newest(ctx); err != nil {
			s.log.LogAttrs(ctx, 0, "follow", slogErr(err))
			refuse(service.Errorf(service.Unavailable, "the store cannot be read"))
			return
		}
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	// Each write has writeTimeout to reach its reader: a line that nobody
	// takes does not hold the call. A stop ends a write at once, and no write
	// after it moves that deadline.
	var deadline sync.Mutex
	stopped := false
	writeBy := func(t time.Time) {
		deadline.Lock()
		defer deadline.Unlock()
		if !stopped {
			rc.SetWriteDeadline(t)
		}
	}
	flush := func() error {
		writeBy(time.Now().Add(s.writeTimeout))
		defer writeBy(time.Time{})
		return rc.Flush()
	}
	// A line holds an export as the store holds it. json.Marshal would
	// write <, > and & of the export as six bytes each, and a line would
	// then be far above the bound of a kept export.
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	write := func(v any) error {
		buf.Reset()
		if err := enc.Encode(v); err != nil {
			return err
		}
		writeBy(time.Now().Add(s.writeTimeout))
		if _, err := w.Write(buf.Bytes()); err != nil {
			return err
		}
		return flush()
	}
	if err := flush(); err != nil {
		return
	}
	fail := func(err error) {
		if ctx.Err() == nil {
			s.log.LogAttrs(ctx, 0, "follow", slogErr(err))
			write(map[string]any{"error": map[string]string{"code": service.Unavailable, "message": "the store cannot be read"}})
		}
	}
	alive := time.NewTicker(aliveEvery)
	defer alive.Stop()
	// saidLoss is true from a line of a loss until the next export: the
	// lost exports between two exports that the reader gets are one loss.
	saidLoss := false
	// seen is the place up to which the reads found no more exports of the
	// path: see store.after. The cursor stays at the last line.
	var seen int64
	// A write waits for a reader that does not read, and a stop must not
	// wait for that reader: the stop sets a deadline that ends the write.
	// The controller is of use only while the handler runs, so the handler
	// waits for the goroutine before it returns.
	returned, watched := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(watched)
		select {
		case <-s.stopping:
			deadline.Lock()
			defer deadline.Unlock()
			stopped = true
			rc.SetWriteDeadline(time.Now())
		case <-returned:
		}
	}()
	defer func() {
		close(returned)
		<-watched
	}()
	for {
		// The read ends before the wait, and before each write to the
		// caller: a read that stays open stops the database from trimming
		// its log.
		select {
		case <-s.stopping:
			if once {
				// The end of the answer says that it is whole. This one is
				// not, so the connection breaks in its place.
				panic(http.ErrAbortHandler)
			}
			return
		default:
		}
		var changed <-chan struct{}
		if !once {
			changed = s.store.wait()
		}
		seqs, gone, next, err := s.store.after(ctx, path.String(), names, cursor, seen, end, followAtOnce)
		if err != nil {
			fail(err)
			return
		}
		seen = next
		// A loss is said at its place, and one run of lost exports is
		// one loss. A reader with no cursor asks for what is kept, so it
		// has lost nothing before the first export that it gets: fresh is
		// true until then. After it, the reader loses as every reader can.
		lost := func() error {
			if fresh || saidLoss {
				return nil
			}
			saidLoss = true
			return write(line{Gone: true})
		}
		if gone > cursor {
			// The cursor moves to what is gone, so the reader hears of one
			// loss once.
			if err := lost(); err != nil {
				return
			}
			cursor = gone
		}
		for i, seq := range seqs {
			betweenReads(i)
			e, ok, err := s.store.get(ctx, seq)
			if err == nil && ok && !within(path, e.path) {
				e, ok, err = s.store.callsOf(ctx, path.String(), e)
			}
			if err != nil {
				fail(err)
				return
			}
			cursor = seq
			if !ok {
				// The export went between the two reads. The cursor is
				// now past it, so the next read does not say so.
				if err := lost(); err != nil {
					return
				}
				continue
			}
			if err := write(line{Cursor: strconv.FormatInt(seq, 10), Path: relative(caller, e.path), Signal: e.signal, At: instant(e.at), Export: e.body}); err != nil {
				return
			}
			fresh, saidLoss = false, false
		}
		// A reader with no cursor that got nothing in its first step
		// waits for what comes, and what comes and goes unread is a loss.
		fresh = false
		if len(seqs) > 0 {
			continue
		}
		if once {
			return
		}
		select {
		case <-changed:
		case <-alive.C:
			if err := write(struct{}{}); err != nil {
				return
			}
		case <-ctx.Done():
			return
		case <-s.stopping:
			return
		}
	}
}

// followOf reads the body of Follow. last is 0 when the body has none. once
// says that the body asks for a whole answer. fresh says that it has no cursor.
// followBodyMost bounds the body of a call of Follow.
const followBodyMost = 64 << 10

func followOf(caller service.RealmPath, body io.Reader) (path service.RealmPath, names []string, cursor int64, last int, once, fresh bool, err error) {
	// One byte past the bound says that more of the body remains. A read that
	// stops at the bound takes such a call, and the first flush of the answer
	// then reads the rest of the body with no deadline.
	raw, err := io.ReadAll(io.LimitReader(body, followBodyMost+1))
	if err != nil {
		return path, nil, 0, 0, false, false, service.Errorf(service.InvalidArgument, "the body cannot be read")
	}
	if len(raw) > followBodyMost {
		return path, nil, 0, 0, false, false, service.Errorf(service.InvalidArgument, "the body is above %d bytes", followBodyMost)
	}
	var in followInput
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := service.Decode(raw, &in); err != nil {
			return path, nil, 0, 0, false, false, err
		}
	}
	if path, err = below(caller, in.Path); err != nil {
		return path, nil, 0, 0, false, false, err
	}
	for _, name := range in.Signals {
		known := false
		for _, sig := range signals {
			known = known || sig.Name == name
		}
		if !known {
			return path, nil, 0, 0, false, false, service.Errorf(service.InvalidArgument, "%q is no signal: use traces, metrics or logs", name)
		}
	}
	if names = in.Signals; len(names) == 0 {
		for _, sig := range signals {
			names = append(names, sig.Name)
		}
	}
	if in.Cursor != "" {
		if cursor, err = strconv.ParseInt(in.Cursor, 10, 64); err != nil || cursor < 0 {
			return path, nil, 0, 0, false, false, service.Errorf(service.InvalidArgument, "%q is no cursor: use the cursor of Usage or of a line of Follow", in.Cursor)
		}
	}
	if in.Last != nil {
		n, err := strconv.ParseFloat(string(*in.Last), 64)
		if err != nil || n != math.Trunc(n) || n < 1 || n > followLastMost {
			return path, nil, 0, 0, false, false, service.Errorf(service.InvalidArgument, "%s is no last: use a whole number from 1 to %d", *in.Last, followLastMost)
		}
		last = int(n)
		if in.Cursor != "" {
			return path, nil, 0, 0, false, false, service.Errorf(service.InvalidArgument, "last and cursor each say where to start: give one")
		}
	}
	return path, names, cursor, last, in.Once, in.Cursor == "", nil
}
