//go:build cgo

package telemetry

import (
	"context"
	"encoding/binary"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"tangled.org/olix0r.net/sealab/internal/service"
)

// idSpans returns an export of traces with n spans of ids alone, the most
// rows that one export makes, from the id first on.
func idSpans(first, n int) []byte {
	scope := &tracepb.ScopeSpans{}
	for i := range n {
		trace, span := make([]byte, 16), make([]byte, 8)
		binary.BigEndian.PutUint64(trace[8:], uint64(first+i)/100+1)
		binary.BigEndian.PutUint64(span, uint64(first+i)+1)
		scope.Spans = append(scope.Spans, &tracepb.Span{TraceId: trace, SpanId: span})
	}
	body, err := proto.Marshal(&tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{ScopeSpans: []*tracepb.ScopeSpans{scope}}}})
	if err != nil {
		panic(err)
	}
	return body
}

// The time that the worst export holds the writer, through the service's own
// intake: the export of the most spans that the intake takes, from a path of
// 145 bytes, the deepest that a realm path reaches, which the size of a span
// counts three times, into a store at its bound whose rows that arrived
// first are of exports of one row each, the smallest rows: a model call of a
// path of 10 bytes with no model, no request id and no trace, which counts
// 120 bytes. So its trim removes the most rows and exports. It runs with
// SEALAB_MEASURE=1 alone, and states what it measured.
//
// On one host, on disk, with a bound of 64 MiB: the export counted 18.7 MB
// of rows, and put held the writer at most 755 ms, with a trim of 156,007
// exports; 291 ms into an empty store. Through the intake it took 795 ms.
func TestMeasureTheWorstExport(t *testing.T) {
	if os.Getenv("SEALAB_MEASURE") != "1" {
		t.Skip("a measure: SEALAB_MEASURE=1 runs it")
	}
	f := newFixture(t, func(c *Config) { c.MaxRowsBytes = 64 << 20; c.MaxBytes = 1 << 40 })
	deep := strings.Repeat("/abcdefgh", 16)
	// The most spans of ids alone that the intake takes in one export.
	n := 36000
	for ; n > 0; n -= 100 {
		if len(idSpans(0, n)) > MaxExport {
			continue
		}
		w := export(f.h, deep, "Traces", "application/x-protobuf", string(idSpans(1<<40, n)))
		if w.Code == http.StatusOK {
			break
		}
	}
	t.Logf("the probe ended at %d spans", n)
	probe := rowCount(t, f, "SELECT count(*) FROM span")
	t.Logf("one export of protobuf holds %d spans of ids alone, %d bytes, %d bytes of rows", probe, len(idSpans(0, n)), f.s.store.rows)
	for _, fill := range []string{"calls", "spans"} {
		g := newFixture(t, func(c *Config) { c.MaxRowsBytes = 64 << 20; c.MaxBytes = 1 << 40 })
		ctx := context.Background()
		// The store fills until its first trim.
		for i := 0; rowCount(t, g, "SELECT count(*) FROM rows_gone") == 0; i++ {
			path := fmt.Sprintf("/f%07x", i%4096)
			span := tracedSpan{traceID: fmt.Sprintf("%032x", i/100+1), spanID: fmt.Sprintf("%016x", i+1)}
			if fill == "calls" {
				span.facts = []service.Fact{{Key: factOutput, Value: "1"}}
			}
			spans := []tracedSpan{span}
			if err := g.s.store.put(ctx, time.Now().UnixNano(), path, speakerSystem, "x", []byte("{}"), spans); err != nil {
				t.Fatal(err)
			}
		}
		exports := rowCount(t, g, "SELECT count(*) FROM arrival")
		t.Logf("filled with %d exports", exports)
		// The writer is held by put alone: the intake decodes and stamps
		// an export before it. So put of the same spans, with a body of the
		// greatest kept export, is the time that one export holds it. The
		// rounds take turns with an export through the intake, and each
		// finds the store's first rows of the fill.
		body := []byte(strings.Repeat("x", MaxKept))
		put := func(st *store, round int) time.Duration {
			var spans []tracedSpan
			for i := range n {
				id := (10+round)*n + i
				spans = append(spans, tracedSpan{traceID: fmt.Sprintf("%032x", id/100+1), spanID: fmt.Sprintf("%016x", id+1)})
			}
			start := time.Now()
			if err := st.put(ctx, time.Now().UnixNano(), deep, speakerTask, "traces", body, spans); err != nil {
				t.Fatal(err)
			}
			return time.Since(start)
		}
		for round := range 3 {
			before := rowCount(t, g, "SELECT count(*) FROM arrival")
			if round == 1 {
				start := time.Now()
				w := export(g.h, deep, "Traces", "application/x-protobuf", string(idSpans(round*n, n)))
				took := time.Since(start)
				if w.Code != http.StatusOK {
					t.Fatalf("the export: %d %s", w.Code, w.Body)
				}
				t.Logf("a store of %d bytes of rows in %d exports of one %s each: an export of %d spans through the intake took %v, and its trim took %d exports", g.s.store.maxRows, exports, fill[:len(fill)-1], n, took, before+1-rowCount(t, g, "SELECT count(*) FROM arrival"))
				continue
			}
			took := put(g.s.store, round)
			t.Logf("a store of %d bytes of rows in %d exports of one %s each: put of %d spans held the writer %v, and its trim took %d exports", g.s.store.maxRows, exports, fill[:len(fill)-1], n, took, before+1-rowCount(t, g, "SELECT count(*) FROM arrival"))
		}
		empty := newFixture(t, nil)
		t.Logf("put of the same spans into an empty store held the writer %v", put(empty.s.store, 0))
		// The same export into an empty store, for the part of the trim.
		e := newFixture(t, nil)
		start := time.Now()
		export(e.h, deep, "Traces", "application/x-protobuf", string(idSpans(0, n)))
		t.Logf("the same export into an empty store took %v", time.Since(start))
	}
}
