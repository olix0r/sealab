package top

import (
	"cmp"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

// maxCalls is the most calls that the view of a service holds.
const maxCalls = 200

// The attributes of the Linker's span of a call (docs/reference/telemetry.md,
// "The Linker's spans").
const (
	serviceAttr  = "sealab.service"
	hostAttr     = "sealab.host_service"
	endpointAttr = "sealab.endpoint"
	statusAttr   = "http.response.status_code"
	upAttr       = "sealab.bytes_up"
	downAttr     = "sealab.bytes_down"
)

// intoCall is a call into a name, as the Linker's span states it.
type intoCall struct {
	trace, span, path string
	endpoint, status  string
	start             time.Time
	dur               time.Duration
	// up and down are the bytes each way, or -1 when the span has none.
	up, down int64
	err      bool
}

// intoKey says which call a line is.
type intoKey struct{ trace, path, span string }

func (c intoCall) key() intoKey { return intoKey{c.trace, c.path, c.span} }

// callsInto returns the calls into the name that the spans of a line of Follow
// state: the spans of the speaker system whose attribute sealab.service is
// name, or, when the view is at the path at = "/", whose attribute
// sealab.host_service is name: a realm may hold a name of the host under
// another name, and a span of a call into a server has no sealab.host_service
// but for a name that the root binds. A sender writes the export, so the read takes any
// shape, and only the attributes named above are read.
func callsInto(l followLine, at, name string) []intoCall {
	if len(l.Export) == 0 {
		return nil
	}
	var export struct {
		ResourceSpans []struct {
			Resource struct {
				Attributes []map[string]any `json:"attributes"`
			} `json:"resource"`
			ScopeSpans []struct {
				Spans []map[string]any `json:"spans"`
			} `json:"scopeSpans"`
		} `json:"resourceSpans"`
	}
	if json.Unmarshal(l.Export, &export) != nil {
		return nil
	}
	var out []intoCall
	for _, rs := range export.ResourceSpans {
		system := false
		for _, a := range rs.Resource.Attributes {
			system = system || a["key"] == "sealab.speaker" && anyValue(a["value"]) == "system"
		}
		if !system {
			continue
		}
		for _, ss := range rs.ScopeSpans {
			for _, sp := range ss.Spans {
				if c, ok := callOf(sp, l.Path, at, name); ok {
					out = append(out, c)
				}
			}
		}
	}
	return out
}

// callOf reads one span of the Linker, which came at path, and says whether it
// is a call into name for a view at the path at.
func callOf(sp map[string]any, path, at, name string) (intoCall, bool) {
	attrs := map[string]string{}
	list, _ := sp["attributes"].([]any)
	for _, a := range list {
		if m, ok := a.(map[string]any); ok {
			if k, _ := m["key"].(string); k != "" {
				attrs[k] = anyValue(m["value"])
			}
		}
	}
	trace, _ := sp["traceId"].(string)
	id, _ := sp["spanId"].(string)
	from, okFrom := nanos(sp["startTimeUnixNano"])
	key := serviceAttr
	if at == "/" {
		key = hostAttr
	}
	// The span of a connection is no call: each call on it has its own span,
	// which the server states.
	if spanName, _ := sp["name"].(string); spanName == otlp.ConnectionSpanName {
		return intoCall{}, false
	}
	if attrs[key] != name || trace == "" || id == "" || !okFrom {
		return intoCall{}, false
	}
	c := intoCall{trace: strings.ToLower(trace), span: strings.ToLower(id), path: path, endpoint: attrs[endpointAttr], status: attrs[statusAttr],
		start: time.Unix(0, from), up: bytesAttr(attrs[upAttr]), down: bytesAttr(attrs[downAttr])}
	if to, ok := nanos(sp["endTimeUnixNano"]); ok && to > from {
		c.dur = time.Duration(to - from)
	}
	if st, ok := sp["status"].(map[string]any); ok {
		c.err = isError(st["code"])
	}
	return c, true
}

// servedInto returns the calls that Calls gives, as the lines of the view, with
// the status and the bytes that each server states.
func servedInto(calls []readapi.ServedCall) []intoCall {
	var out []intoCall
	for _, c := range calls {
		start, err := time.Parse(time.RFC3339Nano, c.Start)
		if err != nil {
			continue
		}
		status := ""
		if c.Status != 0 {
			status = strconv.Itoa(c.Status)
		}
		count := func(n *int64) int64 {
			if n == nil {
				return -1
			}
			return *n
		}
		out = append(out, intoCall{trace: c.TraceID, span: c.SpanID, path: c.Path, endpoint: c.Endpoint, status: status,
			start: start, dur: time.Duration(c.DurationNS), up: count(c.BytesUp), down: count(c.BytesDown), err: c.Error})
	}
	return out
}

// bytesAttr reads a count of bytes, or -1.
func bytesAttr(v string) int64 {
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		return -1
	}
	return n
}

// newestCalls returns the newest n of the calls, the oldest first, and how
// many it dropped. Two calls that start together stay in the order that they
// came in. A call that came twice, as a Follow that starts again can give it,
// is one.
func newestCalls(calls []intoCall, n int) ([]intoCall, int) {
	seen := map[intoKey]bool{}
	var out []intoCall
	for _, c := range calls {
		if !seen[c.key()] {
			seen[c.key()] = true
			out = append(out, c)
		}
	}
	slices.SortStableFunc(out, func(a, b intoCall) int { return a.start.Compare(b.start) })
	if len(out) <= n {
		return out, 0
	}
	return out[len(out)-n:], len(out) - n
}

// caller is the task that made a call: its id and its label.
type caller struct{ id, label string }

// name is the label of the task, and else its id.
func (c caller) name() string { return cmp.Or(c.label, c.id) }

// callerAt returns the caller of the path: the task that the lists hold at the
// path, and else the last part of the path, which is a task's id or a realm's.
// The path "/" is the host.
func callerAt(path string, tasks map[string]caller) caller {
	if c, ok := tasks[path]; ok {
		return c
	}
	if path == "/" {
		return caller{"", "host"}
	}
	return caller{path[strings.LastIndex(path, "/")+1:], ""}
}

// callersOf returns the tasks of the lists by their paths.
func callersOf(snap *snapshot) map[string]caller {
	labels := map[string]string{}
	for _, t := range snap.tasks {
		labels[t.ID] = t.Label
	}
	out := map[string]caller{}
	for _, l := range snap.lines(nil) {
		if l.kind == taskLine && l.path != "" && l.path != "/" {
			out[l.path] = caller{l.name, labels[l.name]}
		}
	}
	return out
}

// callCells writes the cells of the line of a call: the time, the caller, the
// endpoint, the status, the duration and the bytes each way. day says that the
// time has the day.
func callCells(c intoCall, who caller, day bool) []string {
	layout := "15:04:05"
	if day {
		layout = "01-02 15:04:05"
	}
	bytes := func(n int64) string {
		if n < 0 {
			return "-"
		}
		return bytesOf(uint64(n))
	}
	return []string{c.start.Local().Format(layout), who.name(), dash(c.endpoint), dash(c.status), durText(c.dur, false), bytes(c.up), bytes(c.down)}
}

// otherDay says that a call is of another day than today.
func otherDay(calls []intoCall) bool {
	today := time.Now().Format("01-02")
	return slices.ContainsFunc(calls, func(c intoCall) bool { return c.start.Local().Format("01-02") != today })
}
