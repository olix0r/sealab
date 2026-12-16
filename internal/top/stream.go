package top

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The bounds of the stream. A span is what its sender wrote, so each text
// of it has a bound when its line is made, once: a cell holds no more than
// its column shows, and a line keeps no more of its span than the bounds
// of its detail. So 1000 lines hold at most about 32 MiB, and a cell of a
// line holds at most 8 bytes for each of its cells on the screen, whatever
// the length of the span's text.
const (
	// maxStream is the most lines that the stream holds: the oldest go
	// first.
	maxStream = 1000
	// maxName and maxWhere are the most cells of a span's name and of the
	// place of its path in the stream.
	maxName  = 32
	maxWhere = 24
	// maxText is the most bytes of one text of the detail: a value, a key,
	// a name.
	maxText = 4 << 10
	// maxItems is the most attributes of one list, and the most events and
	// links of one span, that the detail shows.
	maxItems = 64
	// maxDetail is the most bytes of the whole detail of a span.
	maxDetail = 32 << 10
)

// spanLine is a line of the stream: a span of an export, or a note.
type spanLine struct {
	// cells are the texts of the line's cells, made once, in the order of
	// streamHead.
	cells [5]string
	// detail is the text of the span's detail, or empty for a note.
	detail string
	// seq numbers the lines of a stream in their order, from 1: the stream
	// sets it.
	seq int
	// traceID and spanID are the ids that the span states, as text: o opens
	// the trace only when they have the form of an id.
	traceID, spanID string
}

// streamHead names the stream's columns. A narrow pane shows the columns
// from the left and cuts the last that it shows, so the time, the duration
// and the mark of an error come first, then the name, which a narrow pane
// cuts, and last the place of the span below the path of the view.
var streamHead = [5]string{"TIME", "DURATION", "", "NAME", "WHERE"}

// The places of the cells of a line of the stream.
const (
	timeCell = iota
	durationCell
	errorCell
	nameCell
	whereCell
)

// note returns a line of the stream that says text, which the view wrote.
// It is short, so its column does not cut it.
func note(text string) spanLine {
	var l spanLine
	l.cells[nameCell] = text
	return l
}

// whereOf names the path of a span below base, the path of the view:
// nothing for base itself, and else the task or the realm at the
// path's end, by its label when labelOf gives one.
func whereOf(base, path string, labelOf func(string) string) string {
	if path == base {
		return ""
	}
	id := path[strings.LastIndex(path, "/")+1:]
	if label := labelOf(id); label != "" {
		return label
	}
	return id
}

// spansOf returns the lines of one line of Follow: the spans of its export
// in their order, or a note for a line that says that exports are gone. An
// empty line, which says that the call lives, has none. An export holds
// what its sender wrote below its resources, so the reads here take any
// shape and keep what they cannot read as absent. For an export that the
// view cannot read, spansOf returns a note and the reason. base and labelOf
// name the place of each span, as whereOf does.
func spansOf(l followLine, base string, labelOf func(string) string) ([]spanLine, string) {
	if l.Gone {
		return []spanLine{note("older exports are gone")}, ""
	}
	if len(l.Export) == 0 {
		return nil, ""
	}
	var export struct {
		ResourceSpans []struct {
			ScopeSpans []struct {
				Spans []map[string]any `json:"spans"`
			} `json:"scopeSpans"`
		} `json:"resourceSpans"`
	}
	if err := json.Unmarshal(l.Export, &export); err != nil {
		return []spanLine{note("an export it cannot read")}, err.Error()
	}
	var out []spanLine
	for _, rs := range export.ResourceSpans {
		for _, ss := range rs.ScopeSpans {
			for _, sp := range ss.Spans {
				out = append(out, lineOf(l.Path, whereOf(base, l.Path, labelOf), sp))
			}
		}
	}
	return out, ""
}

// lineOf makes the line of a span of the path, which shows as where.
func lineOf(path, where string, sp map[string]any) spanLine {
	name, _ := sp["name"].(string)
	name = cutBytes(name, maxText)
	start, okStart := nanos(sp["startTimeUnixNano"])
	end, okEnd := nanos(sp["endTimeUnixNano"])
	at, dur := "-", "open"
	if okStart {
		at = time.Unix(0, start).Local().Format("15:04:05.000")
	}
	if okStart && okEnd && end >= start {
		dur = time.Duration(end - start).Round(time.Millisecond).String()
	} else if okEnd {
		dur = "-"
	}
	mark := ""
	if st, ok := sp["status"].(map[string]any); ok && isError(st["code"]) {
		mark = "error"
	}
	d := &detail{}
	d.field("name", name)
	d.field("path", path)
	d.field("trace", sp["traceId"])
	d.field("span", sp["spanId"])
	d.field("parent", sp["parentSpanId"])
	if okStart {
		d.field("start", time.Unix(0, start).UTC().Format(time.RFC3339Nano))
		d.field("duration", dur)
	}
	d.field("kind", sp["kind"])
	if st, ok := sp["status"].(map[string]any); ok {
		d.field("status", st["code"])
		d.field("message", st["message"])
	}
	d.attributes("", sp["attributes"])
	if events, ok := sp["events"].([]any); ok && len(events) > 0 {
		d.write("events\n")
		for i, e := range events {
			if i == maxItems {
				d.write(fmt.Sprintf("  … and %d more events\n", len(events)-maxItems))
				break
			}
			ev, _ := e.(map[string]any)
			at := ""
			if n, ok := nanos(ev["timeUnixNano"]); ok {
				at = time.Unix(0, n).UTC().Format("15:04:05.000000") + " "
			}
			d.value("  "+at, valueText(ev["name"]), "  ")
			d.attributes("  ", ev["attributes"])
		}
	}
	if links, ok := sp["links"].([]any); ok && len(links) > 0 {
		d.write("links\n")
		for i, l := range links {
			if i == maxItems {
				d.write(fmt.Sprintf("  … and %d more links\n", len(links)-maxItems))
				break
			}
			link, _ := l.(map[string]any)
			d.value("  ", valueText(link["traceId"])+" "+valueText(link["spanId"]), "  ")
		}
	}
	l := spanLine{detail: d.String()}
	l.traceID, _ = sp["traceId"].(string)
	l.spanID, _ = sp["spanId"].(string)
	l.cells[timeCell], l.cells[durationCell], l.cells[errorCell] = at, dur, mark
	l.cells[nameCell], l.cells[whereCell] = cell(name, maxName), cell(where, maxWhere)
	return l
}

// detail builds the text of a span's detail, to at most maxDetail bytes.
// The detail is a TextView that reads no tags, so its text needs no escape
// of "[", and it holds the values of many lines: a line of a value after its
// first starts with "| ", below the value, so no value makes a line that
// reads as a field of the detail.
type detail struct {
	b   strings.Builder
	cut bool
}

func (d *detail) write(s string) {
	if d.cut {
		return
	}
	if d.b.Len()+len(s) > maxDetail {
		d.b.WriteString("… the detail is cut at " + strconv.Itoa(maxDetail>>10) + " KiB\n")
		d.cut = true
		return
	}
	d.b.WriteString(s)
}

func (d *detail) String() string { return d.b.String() }

// field writes one field of the span, when it has a value.
func (d *detail) field(name string, v any) {
	if text := valueText(v); text != "" {
		d.value(fmt.Sprintf("%-10s ", name), text, "")
	}
}

// value writes head and the text of a value, cut to maxText bytes, with
// "?" for each control character, and each line after its first below it
// after "| ".
func (d *detail) value(head, text, indent string) {
	lines := strings.Split(cutBytes(text, maxText), "\n")
	d.write(head + oneLine(lines[0]) + "\n")
	for _, l := range lines[1:] {
		d.write(indent + strings.Repeat(" ", min(len(head)-len(indent), 12)) + "| " + oneLine(l) + "\n")
	}
}

// attributes writes the attributes of OTLP's JSON, one to a line, in the
// order of their keys, below a head.
func (d *detail) attributes(indent string, v any) {
	list, ok := v.([]any)
	if !ok || len(list) == 0 {
		return
	}
	type kv struct{ k, v string }
	var kvs []kv
	for i, a := range list {
		if i == maxItems {
			break
		}
		m, _ := a.(map[string]any)
		key, _ := m["key"].(string)
		kvs = append(kvs, kv{oneLine(cutBytes(key, maxText)), anyValue(m["value"])})
	}
	sort.SliceStable(kvs, func(i, j int) bool { return kvs[i].k < kvs[j].k })
	d.write(indent + "attributes\n")
	for _, a := range kvs {
		d.value(indent+"  "+a.k+" = ", a.v, indent+"  ")
	}
	if len(list) > maxItems {
		d.write(fmt.Sprintf("%s  … and %d more attributes\n", indent, len(list)-maxItems))
	}
}

// nanos reads a time of OTLP's JSON: an integer of 64 bits, as text or as a
// number.
func nanos(v any) (int64, bool) {
	switch v := v.(type) {
	case string:
		n, err := strconv.ParseInt(v, 10, 64)
		return n, err == nil
	case float64:
		return int64(v), true
	}
	return 0, false
}

// isError reports whether a code of a status is OTLP's error: 2, or its
// name.
func isError(code any) bool {
	switch c := code.(type) {
	case float64:
		return c == 2
	case string:
		return c == "2" || c == "STATUS_CODE_ERROR"
	}
	return false
}

// anyValue writes an AnyValue of OTLP's JSON: a string as it is, and any
// other value as its JSON.
func anyValue(v any) string {
	m, ok := v.(map[string]any)
	if ok && len(m) == 1 {
		if s, ok := m["stringValue"].(string); ok {
			return s
		}
		for _, inner := range m {
			return valueText(inner)
		}
	}
	return valueText(v)
}

// valueText writes a value of JSON: a string as it is, and any other value
// as its JSON. A missing value is empty.
func valueText(v any) string {
	switch v := v.(type) {
	case nil:
		return ""
	case string:
		return v
	}
	b, _ := json.Marshal(v)
	return string(b)
}
