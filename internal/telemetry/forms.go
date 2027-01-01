//go:build cgo

package telemetry

import (
	"database/sql"
	"encoding/json"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/service"
)

// The service reads two things out of an export of traces: the spans of its
// traces, and the facts of the model calls that their senders wrote on their
// spans.
// Usage sums the calls, and Trace gives the spans.

func object(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

// members returns the objects of the list that a member of v holds.
func members(v any, member string) []map[string]any {
	list, _ := object(v)[member].([]any)
	var out []map[string]any
	for _, el := range list {
		if o, ok := el.(map[string]any); ok {
			out = append(out, o)
		}
	}
	return out
}

func text(value map[string]any) string {
	s, _ := value["stringValue"].(string)
	return s
}

// number reads a 64-bit integer of OTLP as JSON, which is a number or the
// text of one. It is 0 and false for anything else.
func number(v any) (int64, bool) {
	var s string
	switch v := v.(type) {
	case json.Number:
		s = v.String()
	case string:
		s = v
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

// A model call's row stays after its export is gone, so each member of it
// has a bound. maxTokens is the greatest count of one kind in one call. The
// greatest context of a model is far below it, and 8 million calls at the
// bound stay below the greatest integer of the store.
const maxTokens = 1 << 40

// cut returns s, or the longest start of s of whole characters that has at
// most most bytes.
func cut(s string, most int) string {
	if len(s) <= most {
		return s
	}
	s = s[:most]
	for len(s) > 0 {
		r, size := utf8.DecodeLastRuneInString(s)
		if r != utf8.RuneError || size != 1 {
			break
		}
		s = s[:len(s)-1]
	}
	return s
}

// maxSpanName is the most bytes of a span's name that the service keeps. A
// span's row stays after its export is gone, so each member of it has a
// bound.
const maxSpanName = 256

// maxSpanLinks is the most links of one span that the service keeps, the
// first in their order. A link is how a span names a trace that it does not
// belong to, and a span names one; a consumer of a batch names one for each
// message, and a row has a bound.
const maxSpanLinks = 16

// maxSpanFacts is the most facts of one span that the service keeps, the
// first in their order. It is the most that a service states for one call.
const maxSpanFacts = 16

// hasFact reports whether a fact of sp has the key.
func (sp *tracedSpan) hasFact(key string) bool {
	return slices.ContainsFunc(sp.facts, func(f service.Fact) bool { return f.Key == key })
}

// factOf returns the fact that an attribute states: its key and its value as
// text, a stringValue as it is and an intValue as its decimal text. It
// returns false for a pair that the rules of service.ValidFact do not take.
func factOf(kv map[string]any) (service.Fact, bool) {
	key, _ := kv["key"].(string)
	value := object(kv["value"])
	text, ok := value["stringValue"].(string)
	if !ok {
		n, ok := number(value["intValue"])
		if !ok {
			return service.Fact{}, false
		}
		text = strconv.FormatInt(n, 10)
	}
	return service.Fact{Key: key, Value: text}, service.ValidFact(key, text)
}

// factsText returns facts as the column facts holds them: for each fact its
// key, "=" and its value, and "," between two facts. No key and no value
// holds either sign.
func factsText(facts []service.Fact) string {
	parts := make([]string, len(facts))
	for i, f := range facts {
		parts[i] = f.Key + "=" + f.Value
	}
	return strings.Join(parts, ",")
}

// factsOf reads the column facts.
func factsOf(text string) []service.Fact {
	if text == "" {
		return nil
	}
	var out []service.Fact
	for _, p := range strings.Split(text, ",") {
		key, value, _ := strings.Cut(p, "=")
		out = append(out, service.Fact{Key: key, Value: value})
	}
	return out
}

// The keys of the two pairs that the column facts holds for the span of a
// task's life.
const (
	lifeLabelKey = "label"
	lifeRealmKey = "realm_name"
)

// factsColumn returns the text of the column facts for sp: the two pairs of a
// task's life, or the facts of any other span.
func (sp tracedSpan) factsColumn() string {
	if sp.name != otlp.TaskSpanName {
		return factsText(sp.facts)
	}
	var pairs []service.Fact
	if sp.label != "" {
		pairs = append(pairs, service.Fact{Key: lifeLabelKey, Value: sp.label})
	}
	if sp.realm != "" {
		pairs = append(pairs, service.Fact{Key: lifeRealmKey, Value: sp.realm})
	}
	return factsText(pairs)
}

// setFactsColumn reads the column facts into sp, as factsColumn writes it.
func (sp *tracedSpan) setFactsColumn(text string) {
	facts := factsOf(text)
	if sp.name != otlp.TaskSpanName {
		sp.facts = facts
		return
	}
	for _, f := range facts {
		switch f.Key {
		case lifeLabelKey:
			sp.label = f.Value
		case lifeRealmKey:
			sp.realm = f.Value
		}
	}
}

// lifeName returns the value of an attribute of a task's life that must be a
// part of a realm's name, or "" for any other value. No sign of the column
// facts is in such a value.
func lifeName(kv map[string]any) string {
	if v := text(object(kv["value"])); runner.ValidNamePart(v) {
		return v
	}
	return ""
}

// tracedSpans returns the spans that the resources of an export of sig hold.
// The form is the one of OTLP, so every sender of traces has it. at is the
// start of a span that states none.
//
// A span is of a trace when its ids are as OTLP writes them in JSON: 32 and
// 16 hexadecimal digits, and not all zero. Another span is in no trace, and
// its export is kept as every export is. A row holds no event of the span,
// and of a link the ids alone. It holds two kinds of attribute, and the store
// keeps the first for a span of the system's alone, and the second for such a
// span and for a span with a marked link: service.TraceByAttr, of which it
// keeps one of three words; and the facts of the span, each attribute that
// service.ValidFact takes, the first maxSpanFacts, one for each key. With
// system true, the speaker of the export is the system, and its span named
// otlp.ConnectionSpanName has the facts of connectionFact too, one for each
// key. With content on, any other attribute is a prompt. The span of
// a task's life, named otlp.TaskSpanName, has no facts: its attributes are
// the Linker's own word, not a service's. It keeps instead the label and the
// realm name, each when it has the form of a part of a realm's name.
func tracedSpans(sig signal, resources []any, at int64, system bool) []tracedSpan {
	if sig.Name != "traces" {
		return nil
	}
	var out []tracedSpan
	for _, res := range resources {
		for _, scope := range members(res, "scopeSpans") {
			for _, sp := range members(scope, "spans") {
				t := tracedSpan{start: at}
				var ok bool
				if t.traceID, ok = hexID(sp["traceId"], 32); !ok {
					continue
				}
				if t.spanID, ok = hexID(sp["spanId"], 16); !ok {
					continue
				}
				t.parent, _ = hexID(sp["parentSpanId"], 16)
				for _, l := range members(sp, "links") {
					if len(t.links) == maxSpanLinks {
						break
					}
					lt, okT := hexID(l["traceId"], 32)
					ls, okS := hexID(l["spanId"], 16)
					if okT && okS {
						t.links = append(t.links, spanLink{traceID: lt, spanID: ls})
					}
				}
				t.connection, _ = connectionLink(sp)
				name, _ := sp["name"].(string)
				t.name = cut(name, maxSpanName)
				if start, _ := number(sp["startTimeUnixNano"]); start > 0 {
					t.start = start
					if end, _ := number(sp["endTimeUnixNano"]); end > start {
						t.duration = end - start
					}
				}
				switch code := object(sp["status"])["code"].(type) {
				case json.Number:
					t.failed = code.String() == "2"
				case string:
					t.failed = code == "STATUS_CODE_ERROR"
				}
				for _, kv := range members(sp, "attributes") {
					if system && t.name == otlp.ConnectionSpanName {
						if f, ok := connectionFact(kv); ok {
							if !t.hasFact(f.Key) {
								t.facts = append(t.facts, f)
							}
							continue
						}
					}
					if kv["key"] == service.TraceByAttr {
						switch by := text(object(kv["value"])); by {
						case service.TraceByLinker, service.TraceByClient, service.TraceByMaker:
							t.traceBy = by
						}
						continue
					}
					if t.name == otlp.TaskSpanName {
						switch kv["key"] {
						case otlp.TaskLabelAttr:
							t.label = lifeName(kv)
						case otlp.RealmNameAttr:
							t.realm = lifeName(kv)
						}
						continue
					}
					t.setAnswer(kv)
					if f, ok := factOf(kv); ok && len(t.facts) < maxSpanFacts && !t.hasFact(f.Key) {
						t.facts = append(t.facts, f)
					}
				}
				out = append(out, t)
			}
		}
	}
	return out
}

// setAnswer reads into sp what an attribute states of the answer of a call,
// under the names that OpenTelemetry has. The last value of a key stands: a
// server writes its own after the facts. It reads nothing from a value that is
// no status or no count.
func (sp *tracedSpan) setAnswer(kv map[string]any) {
	v := &sp.status
	least, most := int64(100), int64(599)
	switch kv["key"] {
	case statusFact:
	case upFact:
		v, least, most = &sp.up, 0, math.MaxInt64
	case downFact:
		v, least, most = &sp.down, 0, math.MaxInt64
	default:
		return
	}
	n, ok := number(object(kv["value"])["intValue"])
	*v = sql.NullInt64{Int64: n, Valid: ok && n >= least && n <= most}
}

// startSpans returns the rows of the records of tasks' starts in the
// resources of an export of logs: for each log record with the event name
// otlp.TaskStartedEvent and valid ids, an open span of the name
// otlp.TaskSpanName, which starts at the record's time, with the parent, the
// word of its trace, the label and the realm name that its attributes give. The caller passes the
// resources of an export of the speaker system alone: a task's record makes
// no row.
func startSpans(sig signal, resources []any, at int64) []tracedSpan {
	if sig.Name != "logs" {
		return nil
	}
	var out []tracedSpan
	for _, res := range resources {
		for _, scope := range members(res, "scopeLogs") {
			for _, rec := range members(scope, "logRecords") {
				event, _ := rec["eventName"].(string)
				if event != otlp.TaskStartedEvent && event != otlp.ConnectionStartedEvent {
					continue
				}
				t := tracedSpan{start: at, name: otlp.TaskSpanName, open: true}
				if event == otlp.ConnectionStartedEvent {
					t.name = otlp.ConnectionSpanName
				}
				var ok bool
				if t.traceID, ok = hexID(rec["traceId"], 32); !ok {
					continue
				}
				if t.spanID, ok = hexID(rec["spanId"], 16); !ok {
					continue
				}
				if start, _ := number(rec["timeUnixNano"]); start > 0 {
					t.start = start
				}
				for _, kv := range members(rec, "attributes") {
					switch kv["key"] {
					case otlp.ServerPathAttr, connectionServiceAttr, connectionHostAttr:
						if f, ok := connectionFact(kv); ok && !t.hasFact(f.Key) {
							t.facts = append(t.facts, f)
						}
					case otlp.ParentSpanAttr:
						t.parent, _ = hexID(text(object(kv["value"])), 16)
					case service.TraceByAttr:
						switch by := text(object(kv["value"])); by {
						case service.TraceByLinker, service.TraceByClient, service.TraceByMaker:
							t.traceBy = by
						}
					case otlp.TaskLabelAttr:
						t.label = lifeName(kv)
					case otlp.RealmNameAttr:
						t.realm = lifeName(kv)
					}
				}
				out = append(out, t)
			}
		}
	}
	return out
}

// hexID returns an id of OTLP in lower case, when v is the text of exactly
// digits hexadecimal digits that are not all zero.
func hexID(v any, digits int) (string, bool) {
	s, _ := v.(string)
	if len(s) != digits || strings.Trim(s, "0") == "" {
		return "", false
	}
	for _, c := range []byte(s) {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return "", false
		}
	}
	return strings.ToLower(s), true
}

// The keys in the column facts of a connection's span or record: the path of
// the server of the connection, the name by which the caller holds the
// service and the host's name, the path that the client asked for, and the
// message and the status of the answer. The facts of a span of the system
// hold no key of sealab's own, so no key starts with "sealab.".
const (
	serverPathKey = "server.path"
	callerNameKey = "caller.name"
	hostNameKey   = "host.name"
	askedKey      = "asked.path"
	reasonKey     = "refusal.reason"
	// switchedKey holds the status 101. A row that an older build of the
	// service wrote has none.
	switchedKey = "switched"
	// refusedKey holds the status of the answer to an ask that the Linker or
	// the server refused. A span of the Linker of v0.1.0-rc.4 states no
	// status, and is of no refusal.
	refusedKey = "refused"
)

// connectionServiceAttr is the Linker's attribute of the name by which the
// caller of a connection holds the service.
const connectionServiceAttr = "sealab.service"

// connectionHostAttr is the Linker's attribute of the name of the host that the
// name of a connection leads to, as on its span of a call.
const connectionHostAttr = "sealab.host_service"

// The column facts divides at "," and "=", which the asked path and the
// reason can hold, so escapeText writes them as escapes and unescapeText reads
// them back. No other key holds a text with either.
var (
	escapeText   = strings.NewReplacer("%", "%25", ",", "%2C", "=", "%3D")
	unescapeText = strings.NewReplacer("%25", "%", "%2C", ",", "%3D", "=")
)

// connectionFact returns the fact of an attribute of the Linker's connection:
// otlp.ServerPathAttr, connectionServiceAttr, connectionHostAttr,
// otlp.ConnectionPathAttr, otlp.ConnectionReasonAttr or a status. It returns
// false for any other attribute. It cuts and cleans the asked path and the
// reason. It returns false for a server's path or a name that is above
// maxSpanName bytes, that is no path, or that the column facts cannot hold.
func connectionFact(kv map[string]any) (service.Fact, bool) {
	switch kv["key"] {
	case statusFact:
		if n, ok := number(object(kv["value"])["intValue"]); ok {
			key := refusedKey
			if n == http.StatusSwitchingProtocols {
				key = switchedKey
			}
			return service.Fact{Key: key, Value: strconv.FormatInt(n, 10)}, true
		}
	case otlp.ConnectionPathAttr:
		if v := otlp.ConnectionText(text(object(kv["value"])), otlp.MaxConnectionPath); v != "" {
			return service.Fact{Key: askedKey, Value: escapeText.Replace(v)}, true
		}
	case otlp.ConnectionReasonAttr:
		if v := otlp.ConnectionText(text(object(kv["value"])), otlp.MaxConnectionReason); v != "" {
			return service.Fact{Key: reasonKey, Value: escapeText.Replace(v)}, true
		}
	case otlp.ServerPathAttr:
		p, err := service.ParseRealmPath(text(object(kv["value"])))
		if err == nil && len(p.String()) <= maxSpanName {
			return service.Fact{Key: serverPathKey, Value: p.String()}, true
		}
	case connectionServiceAttr, connectionHostAttr:
		key := callerNameKey
		if kv["key"] == connectionHostAttr {
			key = hostNameKey
		}
		if name := text(object(kv["value"])); name != "" && len(name) <= maxSpanName && !strings.ContainsAny(name, ",=") {
			return service.Fact{Key: key, Value: name}, true
		}
	}
	return service.Fact{}, false
}

// connectionFacts returns the facts that Trace gives a reader of the span of a
// connection, under the names of the Linker's attributes. The server's path
// can name ids above the reader, so the reader gets it only when it is at or
// below the reader's own path, and then relative to that path.
func connectionFacts(reader service.RealmPath, facts []service.Fact) map[string]string {
	out := map[string]string{}
	for _, f := range facts {
		switch f.Key {
		case askedKey:
			out[otlp.ConnectionPathAttr] = unescapeText.Replace(f.Value)
		case reasonKey:
			out[otlp.ConnectionReasonAttr] = unescapeText.Replace(f.Value)
		case callerNameKey:
			out[connectionServiceAttr] = f.Value
		case hostNameKey:
			out[connectionHostAttr] = f.Value
		case refusedKey, switchedKey:
			out[statusFact] = f.Value
		case serverPathKey:
			if k := key(f.Value); within(reader, k) {
				out[otlp.ServerPathAttr] = relative(reader, k)
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
