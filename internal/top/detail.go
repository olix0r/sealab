package top

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The bounds of the detail of a span. A span is what its sender wrote, so
// each text of it has a bound when its detail is made, once: a line keeps no
// more of its span than these, and a text of a line holds at most 8 bytes for
// each of its cells on the screen, whatever the length of the span's text.
const (
	// maxName and maxWhere are the most cells of a span's name, and of the
	// label and the realm of a task, on a line.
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

// detailOfSpan writes the detail of a span of an export at the path.
func detailOfSpan(path string, sp map[string]any) string {
	name, _ := sp["name"].(string)
	name = cutBytes(name, maxText)
	start, okStart := nanos(sp["startTimeUnixNano"])
	end, okEnd := nanos(sp["endTimeUnixNano"])
	dur := "open"
	if okStart && okEnd && end >= start {
		dur = time.Duration(end - start).Round(time.Millisecond).String()
	} else if okEnd {
		dur = "-"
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
	return d.String()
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
