//go:build cgo

package telemetry

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/service"
)

// pagesUsed returns the bytes of the pages that the store uses, after a
// checkpoint that writes the log into the file.
func pagesUsed(t *testing.T, s *store) int64 {
	t.Helper()
	if _, err := s.w.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatal(err)
	}
	var pages, free, size int64
	if err := s.w.QueryRow("SELECT (SELECT page_count FROM pragma_page_count), (SELECT freelist_count FROM pragma_freelist_count), (SELECT page_size FROM pragma_page_size)").Scan(&pages, &free, &size); err != nil {
		t.Fatal(err)
	}
	return (pages - free) * size
}

// The size of a row is near the bytes that it takes in the file, for a span
// and for a span with the facts of a model call, which makes a row of each,
// of a short path and of a path of 145 bytes, the deepest that a realm path
// reaches: within a tenth, either way.
func TestTheSizeOfARowIsNearItsBytes(t *testing.T) {
	const n, perExport = 20000, 1000
	for _, depth := range []int{1, 16} {
		k := "/" + strings.Repeat("abcdefgh/", depth)
		for _, kind := range []string{"span", "call"} {
			s, err := openStore(t.TempDir(), 1<<40, 1<<40)
			if err != nil {
				t.Fatal(err)
			}
			before := pagesUsed(t, s)
			for e := range n / perExport {
				var spans []tracedSpan
				for i := range perExport {
					id := e*perExport + i + 1
					if kind == "span" {
						spans = append(spans, tracedSpan{traceID: fmt.Sprintf("%032x", id/50+1), spanID: fmt.Sprintf("%016x", id), parent: fmt.Sprintf("%016x", id-1), name: "claude_code.llm_request", start: int64(id), duration: 1000})
					} else {
						spans = append(spans, tracedSpan{traceID: "40c5ebff1b66ee17db148a89e6965d4e", spanID: fmt.Sprintf("%016x", id), name: "anthropic/Messages", start: int64(id), duration: 1000,
							facts: []service.Fact{{Key: factModel, Value: "claude-sonnet-5-5"}, {Key: factInput, Value: "81210"}, {Key: factOutput, Value: "200"}, {Key: factCacheRead, Value: "80000"}, {Key: factCacheWrite, Value: "1200"}}})
					}
				}
				if err := s.put(context.Background(), int64(e+1), k, speakerSystem, "x", []byte("{}"), spans); err != nil {
					t.Fatal(err)
				}
			}
			file := float64(pagesUsed(t, s)-before) / n
			counted := float64(s.rows) / n
			s.close()
			t.Logf("a %s of a path of %d bytes: %.1f bytes in the file, %.1f counted", kind, len(k), file, counted)
			if counted < file*0.9 || counted > file*1.1 {
				t.Errorf("a %s of a path of %d bytes takes %.1f bytes in the file and counts %.1f: more than a tenth apart", kind, len(k), file, counted)
			}
		}
	}
}
