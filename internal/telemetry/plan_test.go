//go:build cgo

package telemetry

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	sqlite3 "github.com/mattn/go-sqlite3"
)

// statements holds what the connections of the recording driver run while on:
// the arguments of the first run of each statement, and each line of this
// package that was on the stack of a run.
type statements struct {
	mu    sync.Mutex
	on    bool
	args  map[string][]any
	lines map[string]map[int]bool
}

func (s *statements) record(query string, args []driver.NamedValue) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.on {
		return
	}
	if _, ok := s.args[query]; !ok {
		var values []any
		for _, a := range args {
			values = append(values, a.Value)
		}
		s.args[query] = values
	}
	pc := make([]uintptr, 32)
	frames := runtime.CallersFrames(pc[:runtime.Callers(2, pc)])
	for {
		f, more := frames.Next()
		name := filepath.Base(f.File)
		if s.lines[name] == nil {
			s.lines[name] = map[int]bool{}
		}
		s.lines[name][f.Line] = true
		if !more {
			return
		}
	}
}

var recording = &statements{}

// recordingDriver is the store's own driver, with its hook, and records each
// run of a statement.
type recordingDriver struct{ name string }

func (d recordingDriver) Open(dsn string) (driver.Conn, error) {
	db, err := sql.Open(d.name, "")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	c, err := db.Driver().Open(dsn)
	if err != nil {
		return nil, err
	}
	return recordingConn{c.(*sqlite3.SQLiteConn)}, nil
}

type recordingConn struct{ *sqlite3.SQLiteConn }

func (c recordingConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	recording.record(query, args)
	return c.SQLiteConn.ExecContext(ctx, query, args)
}

func (c recordingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	recording.record(query, args)
	return c.SQLiteConn.QueryContext(ctx, query, args)
}

func (c recordingConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	s, err := c.SQLiteConn.PrepareContext(ctx, query)
	if err != nil {
		return nil, err
	}
	return recordingStmt{s.(*sqlite3.SQLiteStmt), query}, nil
}

type recordingStmt struct {
	*sqlite3.SQLiteStmt
	query string
}

func (s recordingStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	recording.record(s.query, args)
	return s.SQLiteStmt.ExecContext(ctx, args)
}

func (s recordingStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	recording.record(s.query, args)
	return s.SQLiteStmt.QueryContext(ctx, args)
}

var registerRecording = sync.OnceFunc(func() {
	sql.Register("sqlite3_recording", recordingDriver{storeDriver})
})

// writes sends the exports of one round of a workload that takes each branch of
// put: a server's spans before and after the record of their connection, one
// that the rule holds for and one that it does not, a span of a task's life
// over its open row, and a model call of the system.
func writes(t *testing.T, f *fixture, round int) {
	t.Helper()
	id := 100 * (round + 1)
	server := func(first int) {
		sendSpans(t, f.h, "/svc/s1",
			linkedCall(first, id, true, noon.Add(time.Second), "counts"),
			linkedCall(first+1, id, true, noon.Add(-time.Second), "early"))
	}
	server(id + 1)
	connectionEndsAs(t, f.h, id, "/ab/t1", "/svc/s1")
	server(id + 3)
	sendAs(t, f.h, "/ab/t2", "Logs", strings.Replace(startRecord(), lifeSpan, spanID(id+5), 1), true)
	sendAs(t, f.h, "/ab/t2", "Traces", strings.Replace(lifeOfTask(), lifeSpan, spanID(id+5), 1), true)
	send(t, f.h, "/ab/t3", call{"m", noon, 1, 1, 1, 1})
}

// statementCalls returns the calls that run a statement, in put and in each
// function of this package that put calls, directly or not. A call is found by
// the name of what it calls.
func statementCalls(t *testing.T) []struct{ from, to token.Position } {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	decls := map[string][]*ast.FuncDecl{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			if d, ok := d.(*ast.FuncDecl); ok {
				decls[d.Name.Name] = append(decls[d.Name.Name], d)
			}
		}
	}
	var out []struct{ from, to token.Position }
	seen, next := map[string]bool{"put": true}, []string{"put"}
	for len(next) > 0 {
		name := next[0]
		next = next[1:]
		for _, d := range decls[name] {
			ast.Inspect(d, func(n ast.Node) bool {
				c, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				var called string
				switch fun := c.Fun.(type) {
				case *ast.Ident:
					called = fun.Name
				case *ast.SelectorExpr:
					called = fun.Sel.Name
				}
				switch called {
				case "Exec", "ExecContext", "Query", "QueryContext", "QueryRow", "QueryRowContext":
					out = append(out, struct{ from, to token.Position }{fset.Position(c.Pos()), fset.Position(c.End())})
				default:
					if !seen[called] {
						seen[called], next = true, append(next, called)
					}
				}
				return true
			})
		}
	}
	return out
}

// No statement that a write runs scans a table or an index that grows with the
// store: the cost of a write at a bound does not grow with the store. The test
// records the statements of writes to a store at its bounds, and reads the
// plan of each, without the counts of ANALYZE, as the service runs, and with
// them. A plan does not show the length of a range that a SEARCH reads.
// BenchmarkAWriteAtTheBounds times one kind of write at the bounds.
func TestNoStatementOfAWriteScansWhatGrowsWithTheStore(t *testing.T) {
	registerRecording()
	name := storeDriver
	storeDriver = "sqlite3_recording"
	t.Cleanup(func() { storeDriver = name })
	f := newFixture(t, nil)
	const filled = 100
	for i := range filled {
		writes(t, f, i)
	}
	s := f.s.store
	s.maxBytes, s.maxRows = s.total, s.rows
	s.maxConnections = int(rowCount(t, f, "SELECT count(*) FROM connection"))

	recording.mu.Lock()
	recording.on, recording.args, recording.lines = true, map[string][]any{}, map[string]map[int]bool{}
	recording.mu.Unlock()
	for i := range 3 {
		writes(t, f, filled+i)
	}
	recording.mu.Lock()
	recording.on = false
	recording.mu.Unlock()

	for _, c := range statementCalls(t) {
		ran := false
		for line := c.from.Line; line <= c.to.Line; line++ {
			ran = ran || recording.lines[c.from.Filename][line]
		}
		if !ran {
			t.Errorf("no write of the test runs the statement at %s:%d: add to writes what runs it", c.from.Filename, c.from.Line)
		}
	}

	// The one scan: the delete of the records above maxConnections reads
	// connection_used, and maxConnections bounds that index.
	const bounded = "SCAN connection USING COVERING INDEX connection_used"
	for _, counts := range []string{"without", "with"} {
		if counts == "with" {
			if _, err := s.w.Exec("ANALYZE"); err != nil {
				t.Fatal(err)
			}
		}
		excepted := false
		for query, args := range recording.args {
			plan := planLines(t, s.w, query, args...)
			// A delete of every row of a table has a plan of no line.
			if len(plan) == 0 && strings.HasPrefix(query, "DELETE") {
				t.Errorf("%s ANALYZE, %q deletes every row", counts, query)
			}
			for _, line := range plan {
				scan := strings.HasPrefix(line, "SCAN ") && line != "SCAN CONSTANT ROW"
				// An automatic index and a skip-scan read every row too. So can a
				// SEARCH with no constraint, which is how SQLite shows a lone
				// max() or min().
				scan = scan || strings.Contains(line, "AUTOMATIC") || strings.Contains(line, "(ANY(")
				scan = scan || strings.HasPrefix(line, "SEARCH ") && !strings.Contains(line, "(")
				switch {
				case line == bounded && strings.HasPrefix(query, "DELETE FROM connection "):
					excepted = true
				case scan:
					t.Errorf("%s ANALYZE, the plan of %q has %q", counts, query, line)
				}
			}
		}
		if !excepted {
			t.Errorf("%s ANALYZE, no delete from connection has %q: remove the exception", counts, bounded)
		}
	}
}

// planLines returns the lines of the plan of a statement.
func planLines(t *testing.T, db *sql.DB, query string, args ...any) []string {
	t.Helper()
	rows, err := db.Query("EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatalf("the plan of %q: %v", query, err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return plan
}

// recordAnew starts a new record of the statements that run, and stops it at the
// end of the test.
func recordAnew(t *testing.T) {
	recording.mu.Lock()
	defer recording.mu.Unlock()
	recording.on, recording.args, recording.lines = true, map[string][]any{}, map[string]map[int]bool{}
	t.Cleanup(func() {
		recording.mu.Lock()
		defer recording.mu.Unlock()
		recording.on = false
	})
}

// unions returns the recorded queries of the exports of a path, with the
// arguments of the first run of each.
func unions() map[string][]any {
	recording.mu.Lock()
	defer recording.mu.Unlock()
	out := map[string][]any{}
	for query, args := range recording.args {
		if strings.Contains(query, " UNION ") {
			out[query] = args
		}
	}
	return out
}

// recordingFixture is a fixture whose store runs on the recording driver.
func recordingFixture(t *testing.T) *fixture {
	t.Helper()
	registerRecording()
	name := storeDriver
	storeDriver = "sqlite3_recording"
	t.Cleanup(func() { storeDriver = name })
	return newFixture(t, nil)
}

// A read of the exports of a path with few of them reads the index of the
// path, and does not walk the exports of all paths. A read of a path with many
// walks them by their sequence numbers, and sorts nothing: it ends at its
// limit. Follow reads so with a cursor and with last.
func TestTheReadOfAPathTakesThePlanOfItsBreadth(t *testing.T) {
	f := recordingFixture(t)
	for _, m := range []string{"one", "two", "three"} {
		send(t, f.h, "/few/t1", call{m, noon, 1, 1, 1, 1})
	}
	s := f.s.store
	// Above narrowMost exports of /big, which no test of a plan sends one by one.
	if _, err := s.w.Exec(`WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c WHERE x < ?)
		INSERT INTO export(at, path, signal, bytes, body) SELECT x, '/big/t' || (x % 100) || '/', 'traces', 2, '{}' FROM c`, narrowMost+1000); err != nil {
		t.Fatal(err)
	}
	// The answers are those of either plan.
	for body, want := range map[string]string{
		`{"once":true,"path":"/few"}`:          "one two three",
		`{"once":true,"path":"/few","last":2}`: "two three",
	} {
		if got, _ := follow(t, f.h, "/", body).whole(); strings.Join(got, " ") != want {
			t.Errorf("Follow %s gives %q, want %q", body, got, want)
		}
	}
	const (
		byPath = "SEARCH export USING COVERING INDEX export_path"
		bySeq  = "SEARCH export USING INTEGER PRIMARY KEY"
	)
	for _, counts := range []string{"without", "with"} {
		if counts == "with" {
			if _, err := s.w.Exec("ANALYZE"); err != nil {
				t.Fatal(err)
			}
		}
		for path, want := range map[string]string{"/none": byPath, "/few": byPath, "/big": bySeq, "/": bySeq} {
			for _, last := range []string{"", `,"last":1`} {
				recordAnew(t)
				// No export is of the logs, so each read goes to its end.
				follow(t, f.h, "/", `{"once":true,"signals":["logs"],"path":"`+path+`"`+last+`}`).whole()
				queries := unions()
				if len(queries) == 0 {
					t.Fatalf("Follow of %s runs no query of the exports", path)
				}
				for query, args := range queries {
					plan := strings.Join(planLines(t, s.w, query, args...), "; ")
					if !strings.Contains(plan, want) || want == bySeq && strings.Contains(plan, "TEMP B-TREE") {
						t.Errorf("%s ANALYZE, Follow of %s%s has the plan %q, want %q", counts, path, last, plan, want)
					}
				}
			}
		}
	}
}

// An open Follow that got nothing of its path up to an export reads the
// exports of its path after that one alone, at the next change of the store.
func TestAQuietFollowDoesNotReadAgainWhatItRead(t *testing.T) {
	f := recordingFixture(t)
	send(t, f.h, "/other/t1", call{"before", noon, 1, 1, 1, 1})
	fl := follow(t, f.h, "/", `{"path":"/quiet","cursor":"0"}`)
	fl.none()
	recordAnew(t)
	send(t, f.h, "/other/t1", call{"change", noon, 1, 1, 1, 1})
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		queries := unions()
		for _, args := range queries {
			// The third argument is the sequence number after which the read
			// takes the exports of the path.
			if args[2] != int64(1) {
				t.Fatalf("the read takes the exports of the path after %v, want after 1", args[2])
			}
		}
		if len(queries) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the change of the store made no read")
		}
	}
	send(t, f.h, "/quiet/t1", call{"mine", noon, 1, 1, 1, 1})
	if got := models(t, fl, 1); got != "mine" {
		t.Fatalf("the export of the path is %q, want mine", got)
	}
}
