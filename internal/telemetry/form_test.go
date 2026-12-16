//go:build cgo

package telemetry

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

// A store that another build made is refused at the open, with a message
// that names the file: the tables of a store are made once, so a store with
// other tables would fail later, at each export of spans. A store of this
// build opens again.
func TestAStoreOfAnotherFormIsRefusedAtTheOpen(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, storeFile)
	db, err := sql.Open(storeDriver, "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	// The span table of a build that kept no speaker.
	if _, err := db.Exec(`CREATE TABLE span(id INTEGER PRIMARY KEY, seq INTEGER NOT NULL, path TEXT NOT NULL, trace_id TEXT NOT NULL, span_id TEXT NOT NULL, parent TEXT NOT NULL, name TEXT NOT NULL, start INTEGER NOT NULL, duration INTEGER NOT NULL, failed INTEGER NOT NULL) STRICT;
CREATE UNIQUE INDEX span_trace ON span(trace_id, span_id, path)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if s, err := openStore(dir, 1<<20, 1<<20); err == nil {
		s.close()
		t.Fatal("a store of another build opens")
	} else if !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "another build") {
		t.Fatalf("the open fails with %q, want a message that names %s and says that another build made it", err, path)
	}
	if _, err := New(Config{Name: "a.telemetry", Dir: dir}); err == nil {
		t.Fatal("the service starts on a store of another build")
	}

	fresh := t.TempDir()
	for i := range 2 {
		s, err := openStore(fresh, 1<<20, 1<<20)
		if err != nil {
			t.Fatalf("open %d of a store of this build: %v", i, err)
		}
		// The check of the form reads the file before the size of a page
		// is set, and the size still holds.
		var size, form int
		if err := s.r.QueryRow("PRAGMA page_size").Scan(&size); err != nil || size != 8192 {
			t.Fatalf("open %d: a page has %d bytes, %v, want 8192", i, size, err)
		}
		if err := s.r.QueryRow("PRAGMA user_version").Scan(&form); err != nil || form != storeForm {
			t.Fatalf("open %d: the file has the form %d, %v, want %d", i, form, err, storeForm)
		}
		if err := s.close(); err != nil {
			t.Fatal(err)
		}
	}
}
