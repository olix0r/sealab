package top

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"tangled.org/olix0r.net/sealab/internal/find"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
)

// The Linker is busy when the calls that it stated, and that ended in the
// last busyIn, took busyFor or more together, each counted for its part in
// that time alone.
const (
	busyIn  = 2 * time.Second
	busyFor = 800 * time.Millisecond
)

// linkerCall is a call that the Linker stated, with the times that its span gives.
type linkerCall struct{ start, end time.Time }

// callsIn returns the calls of an export: the spans of a resource whose
// speaker is the Linker, but the span of a task's life, the span of a
// connection, whose bytes pass no Linker, and the calls to the
// telemetry service: an export of spans says that work happened, and is not
// work, and agents that send their own telemetry make such calls all the
// time. Only times, the speaker and the name are read: no text of a sender
// reaches the mark.
func callsIn(export json.RawMessage) []linkerCall {
	var e struct {
		ResourceSpans []struct {
			Resource struct {
				Attributes []map[string]any `json:"attributes"`
			} `json:"resource"`
			ScopeSpans []struct {
				Spans []map[string]any `json:"spans"`
			} `json:"scopeSpans"`
		} `json:"resourceSpans"`
	}
	if json.Unmarshal(export, &e) != nil {
		return nil
	}
	var out []linkerCall
	for _, rs := range e.ResourceSpans {
		system := false
		for _, a := range rs.Resource.Attributes {
			system = system || a["key"] == "sealab.speaker" && anyValue(a["value"]) == "system"
		}
		if !system {
			continue
		}
		for _, ss := range rs.ScopeSpans {
			for _, sp := range ss.Spans {
				from, okFrom := nanos(sp["startTimeUnixNano"])
				to, okTo := nanos(sp["endTimeUnixNano"])
				if name, _ := sp["name"].(string); okFrom && okTo && to > from && name != otlp.TaskSpanName && name != otlp.ConnectionSpanName && !intake(name[:max(0, strings.LastIndexByte(name, '/'))]) {
					out = append(out, linkerCall{time.Unix(0, from), time.Unix(0, to)})
				}
			}
		}
	}
	return out
}

// intake reports whether path, of a span's name, is one of the intake of
// telemetry: the job, the path below /sys, or a name that the Linker reads as
// its own, which the program of an earlier build calls.
func intake(path string) bool {
	return find.TelemetryWrite.Is(path) || find.LinkerTelemetryWrite.Is(path) || find.URL(path) == "/sys/"+otlp.WriteName
}

// busy holds the calls that ended lately. The goroutine of watch alone uses
// it.
type busy struct{ calls []linkerCall }

// observe adds calls, and says whether the Linker is busy at now.
func (b *busy) observe(now time.Time, calls []linkerCall) bool {
	from := now.Add(-busyIn)
	b.calls = append(b.calls, calls...)
	b.calls = slices.DeleteFunc(b.calls, func(c linkerCall) bool { return !c.end.After(from) })
	var took time.Duration
	for _, c := range b.calls {
		start, end := c.start, c.end
		if start.Before(from) {
			start = from
		}
		if end.After(now) {
			end = now
		}
		if end.After(start) {
			took += end.Sub(start)
		}
	}
	return took >= busyFor
}

// line observes the calls of one line of Follow. A call of the path "/" does
// not count: the host's own programs make those, and this view too.
func (b *busy) line(now time.Time, l followLine) bool {
	if l.Path == "/" {
		return false
	}
	return b.observe(now, callsIn(l.Export))
}

// watch follows the traces of the scope of the tree, and calls poke when the
// Linker is busy, until ctx ends. The scope is the host's path "/", the path
// of the realm that the tree starts at, or at a task's socket the path that
// the service lets the task read. A Follow that ends, or fails, starts again
// after a wait, as followOn does: the mark then says nothing, and rests.
func (v *view) watch(ctx context.Context) {
	var b busy
	cursor, wait := "", retryFirst
	for ctx.Err() == nil {
		got, began := false, time.Now()
		if reader, path := v.scope(ctx); reader != "" {
			last := 0
			if cursor == "" {
				last = 1
			}
			v.c.follow(ctx, reader, path, cursor, last, false, func(l followLine) {
				if l.Cursor != "" {
					cursor = l.Cursor
				}
				got = got || len(l.Export) > 0
				if now := time.Now(); b.line(now, l) {
					v.queueOnly(func() { v.logo.poke(now) })
				}
			})
		}
		if ctx.Err() != nil {
			return
		}
		if got || time.Since(began) > wait {
			wait = retryFirst
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(2*wait, retryMost)
	}
}

// scope returns the read service and the path that watch follows, or no
// reader when the socket has none or the realm that the tree starts at has
// no path.
func (v *view) scope(ctx context.Context) (reader, path string) {
	s, err := v.c.lists(ctx, time.Now())
	if err != nil || s.reader == "" {
		return "", ""
	}
	if v.realmID == "" || s.self != "" {
		return s.reader, "/"
	}
	if scoped, ok := scopedTo(s.lines(nil), v.realmID); ok && scoped[len(scoped)-1].path != "" {
		return s.reader, scoped[len(scoped)-1].path
	}
	return "", ""
}
