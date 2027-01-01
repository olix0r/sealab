//go:build cgo

package telemetry

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/service"

	sqlite3 "github.com/mattn/go-sqlite3"
)

// storeFile is the name of the database in the service's directory.
const storeFile = "telemetry.db"

// storeDriver is SQLite with the one setting that a connection string cannot
// carry: SQLite keeps what a sort needs in memory, and writes no temporary
// file. The unit of the service has a read-only root, and a directory for a
// temporary file may not be there. It is a variable so that a test can record
// the statements that the store runs.
var storeDriver = "sqlite3_sealab_telemetry"

func init() {
	sql.Register(storeDriver, &sqlite3.SQLiteDriver{
		ConnectHook: func(c *sqlite3.SQLiteConn) error {
			_, err := c.Exec("PRAGMA temp_store = MEMORY", nil)
			return err
		},
	})
}

// The store has two layers. An export is one row, whole, and the service
// removes the oldest above its bound. A model call and a span are rows that
// the service read out of an export, and they stay when their export goes:
// they have a bound of their own, of their sizes, above which the rows of the
// exports that arrived first go (see trimRows).
//
// connection holds the Linker's record of each connection, which the rule of a
// server's span reads (connectionOf). It is a table apart from span, so the
// bound of the rows does not take a record while the connection lives on. It
// has a bound of its own, a count, maxConnections: used is the sequence number
// of the last export that brought the record or a call on the connection, and
// the record unused the longest goes first. A refused ask gives no
// connection, so it has no record.
//
// seq is never used twice: AUTOINCREMENT keeps the last one apart from the
// rows, so a cursor holds across a removal and across a start.
//
// A path is kept with "/" at its end. Every character of an id sorts above
// "/", so the paths at and below one path are one range of an index; see
// span.
//
// model_call_sum holds every column that Usage reads, the sequence number
// that the cursor of Usage bounds too, so that Usage reads the index alone
// and sorts nothing.
//
// span_order holds the spans of a trace in the order in which Trace gives
// them, with the path, so that one part of a trace reads from its place on
// and sorts nothing. Without it, each part reads and sorts the whole trace,
// and the cost of all parts grows with the square of the trace.
//
// The index does not bound a part by what its reader may read. A part steps
// over each span of a path outside the reader's scope, so all parts together
// cost the whole trace, and a sender of many spans in a trace still slows a
// reader of that trace who can read few of them.
//
// gone holds, for each path, the last sequence number of an export of that
// path that the service removed. Follow reads it to say that exports after a
// cursor are gone, and it says so of the caller's own paths alone.
//
// arrival holds, for each export that brought rows and whose rows the store
// holds, its time and the sum of the sizes of its rows; rows_gone holds the
// latest time of an export whose rows went. model_call_seq and span_seq let a
// trim remove the rows of the first exports as one range.
const schema = `
CREATE TABLE IF NOT EXISTS export(
  seq    INTEGER PRIMARY KEY AUTOINCREMENT,
  at     INTEGER NOT NULL,
  path   TEXT NOT NULL,
  signal TEXT NOT NULL,
  bytes  INTEGER NOT NULL,
  body   TEXT NOT NULL) STRICT;
CREATE INDEX IF NOT EXISTS export_path ON export(path, seq, signal);
CREATE TABLE IF NOT EXISTS model_call(
  seq         INTEGER NOT NULL,
  at          INTEGER NOT NULL,
  path        TEXT NOT NULL,
  model       TEXT NOT NULL,
  input       INTEGER,
  output      INTEGER,
  cache_read  INTEGER,
  cache_write INTEGER,
  trace_id    TEXT NOT NULL) STRICT;
CREATE INDEX IF NOT EXISTS model_call_sum ON model_call(path, model, at, seq, input, output, cache_read, cache_write);
CREATE INDEX IF NOT EXISTS model_call_seq ON model_call(seq);
-- counted holds the key of each row of model_call: the speaker and the path
-- that sent the span of the call, and the ids of the span as sent. A sender
-- that tries again delivers a span more than once: see insertCall. The
-- speaker is a part of the key for the reason that it is a part of
-- span_trace.
CREATE TABLE IF NOT EXISTS counted(
  seq      INTEGER NOT NULL,
  speaker  TEXT NOT NULL,
  path     TEXT NOT NULL,
  trace_id TEXT NOT NULL,
  span_id  TEXT NOT NULL) STRICT;
CREATE UNIQUE INDEX IF NOT EXISTS counted_key ON counted(speaker, path, trace_id, span_id);
CREATE INDEX IF NOT EXISTS counted_seq ON counted(seq);
-- waiting holds each model call of a server's span that came before the
-- Linker's record of its connection: see connectionOf.
CREATE TABLE IF NOT EXISTS waiting(
  seq         INTEGER NOT NULL,
  speaker     TEXT NOT NULL,
  path        TEXT NOT NULL,
  link_trace  TEXT NOT NULL,
  link_span   TEXT NOT NULL,
  at          INTEGER NOT NULL,
  model       TEXT NOT NULL,
  input       INTEGER,
  output      INTEGER,
  cache_read  INTEGER,
  cache_write INTEGER,
  trace_id    TEXT NOT NULL,
  span_id     TEXT NOT NULL) STRICT;
CREATE INDEX IF NOT EXISTS waiting_link ON waiting(link_trace, link_span);
CREATE INDEX IF NOT EXISTS waiting_seq ON waiting(seq);
-- served holds each span of a server that counts for the caller of its
-- connection by the rule of connectionOf, and each that waits for the record of
-- its connection, with no caller. Its trace is the one that the sender gave, so
-- a caller reads the span in the trace of the call also when join moved it. A
-- span counts once, as in counted. name is the caller's name of the server, and
-- host the host's, or "". status and the bytes are the server's word of its
-- answer, or NULL.
CREATE TABLE IF NOT EXISTS served(
  span       INTEGER NOT NULL,
  seq        INTEGER NOT NULL,
  speaker    TEXT NOT NULL,
  path       TEXT NOT NULL,
  trace_id   TEXT NOT NULL,
  span_id    TEXT NOT NULL,
  link_trace TEXT NOT NULL,
  link_span  TEXT NOT NULL,
  start      INTEGER NOT NULL,
  caller     TEXT NOT NULL,
  name       TEXT NOT NULL,
  host       TEXT NOT NULL,
  status     INTEGER,
  bytes_up   INTEGER,
  bytes_down INTEGER) STRICT;
CREATE UNIQUE INDEX IF NOT EXISTS served_key ON served(speaker, path, trace_id, span_id);
CREATE INDEX IF NOT EXISTS served_link ON served(link_trace, link_span);
CREATE INDEX IF NOT EXISTS served_trace ON served(trace_id, start, span);
CREATE INDEX IF NOT EXISTS served_name ON served(name, caller);
CREATE INDEX IF NOT EXISTS served_host ON served(host, caller);
CREATE INDEX IF NOT EXISTS served_seq ON served(seq);
CREATE TABLE IF NOT EXISTS connection(
  trace_id TEXT NOT NULL,
  span_id  TEXT NOT NULL,
  path     TEXT NOT NULL,
  start    INTEGER NOT NULL,
  facts    TEXT NOT NULL,
  used     INTEGER NOT NULL) STRICT;
CREATE UNIQUE INDEX IF NOT EXISTS connection_key ON connection(trace_id, span_id);
CREATE INDEX IF NOT EXISTS connection_used ON connection(used);
CREATE TABLE IF NOT EXISTS span(
  id       INTEGER PRIMARY KEY AUTOINCREMENT,
  seq      INTEGER NOT NULL,
  path     TEXT NOT NULL,
  speaker  TEXT NOT NULL,
  trace_id TEXT NOT NULL,
  span_id  TEXT NOT NULL,
  parent   TEXT NOT NULL,
  name     TEXT NOT NULL,
  start    INTEGER NOT NULL,
  duration INTEGER NOT NULL,
  failed   INTEGER NOT NULL,
  trace_by TEXT NOT NULL,
  links    TEXT NOT NULL,
  -- facts holds the facts of a span of the system, and of a span of a server
  -- with a marked link, in the form of factsText.
  -- For its span of a task's life, named otlp.TaskSpanName, which has no
  -- facts, it holds the label and the realm name as the two pairs label=...
  -- and realm_name=..., in this order, each when present. A row of a build
  -- before the two members holds the empty text there.
  facts    TEXT NOT NULL,
  open     INTEGER NOT NULL) STRICT;
CREATE UNIQUE INDEX IF NOT EXISTS span_trace ON span(trace_id, span_id, path, speaker);
CREATE INDEX IF NOT EXISTS span_order ON span(trace_id, start, id, path);
CREATE INDEX IF NOT EXISTS span_seq ON span(seq);
CREATE TABLE IF NOT EXISTS arrival(
  seq   INTEGER PRIMARY KEY,
  at    INTEGER NOT NULL,
  bytes INTEGER NOT NULL) STRICT;
CREATE TABLE IF NOT EXISTS rows_gone(
  one INTEGER PRIMARY KEY CHECK (one = 1),
  at  INTEGER NOT NULL) STRICT;
CREATE TABLE IF NOT EXISTS gone(
  path TEXT PRIMARY KEY,
  upto INTEGER NOT NULL) STRICT, WITHOUT ROWID;
`

// storeForm is the form of the tables of schema, which the file holds as its
// user_version. A change of a table or of a key gives it a new number: no
// step carries a store over, and openStore refuses a file of another form. A
// new table takes none, as the open of a store makes it.
const storeForm = 8

// spanInsert keeps a span with its end: a new row, or the row of the same
// key while that row is open, and else nothing.
const spanInsert = `INSERT INTO span(seq, path, speaker, trace_id, span_id, parent, name, start, duration, failed, trace_by, links, facts, open)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(trace_id, span_id, path, speaker) DO UPDATE SET
  seq = excluded.seq, parent = excluded.parent, name = excluded.name, start = excluded.start, duration = excluded.duration,
  failed = excluded.failed, trace_by = excluded.trace_by, links = excluded.links, facts = excluded.facts, open = 0
WHERE span.open = 1`

// openSpanInsert keeps an open row when no row has its key.
const openSpanInsert = `INSERT OR IGNORE INTO span(seq, path, speaker, trace_id, span_id, parent, name, start, duration, failed, trace_by, links, facts, open)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

// goneInsert notes, for each path of an export up to a sequence number, the
// last of them in gone, before the exports go. The plus is load-bearing: with
// GROUP BY path, SQLite scans the index of the path of every export, so the
// cost of a removal grows with the count of exports. With +path, it reads the
// range of seq and sorts the exports that go.
const goneInsert = `INSERT INTO gone(path, upto) SELECT path, max(seq) FROM export WHERE seq <= ? GROUP BY +path
ON CONFLICT(path) DO UPDATE SET upto = excluded.upto`

// maxConnections is the most records of connections that the store holds. A
// record of the greatest bounds, two names and a server path of maxSpanName
// bytes and a caller path of 145, takes about 1270 bytes of the file, so the
// table with its two indexes takes at most about 80 MiB.
const maxConnections = 65536

// fillConnections gives a store that has no table of connections the records
// of the newest spans of connections that it holds.
var fillConnections = fmt.Sprintf(`INSERT OR IGNORE INTO connection(trace_id, span_id, path, start, facts, used)
SELECT trace_id, span_id, path, start, facts, seq FROM span
WHERE speaker = '%s' AND name = '%s' AND instr(',' || facts, ',%s=') = 0 ORDER BY seq DESC LIMIT %d;`,
	speakerSystem, otlp.ConnectionSpanName, refusedKey, maxConnections)

// narrowMost is the count of the exports of a path from which a read of them
// walks the exports of all paths by their sequence numbers (see exportsOf).
const narrowMost = 20000

// removeAtOnce is the most exports that one step of a removal reads.
const removeAtOnce = 64

// modelCall is one call of a model, as the facts of a span state it.
type modelCall struct {
	// at is the time of the call in nanoseconds of Unix time: the start of
	// its span.
	at    int64
	model string
	// traceID and spanID are those of the span, as its sender gave them.
	traceID, spanID string
	// A count that the facts do not state, or state as no whole number from 0
	// to maxTokens, is not valid. input is the input that no cache held.
	input, output, cacheRead, cacheWrite sql.NullInt64
}

// The facts of a model call, in the vocabulary of an inference service.
const (
	factModel      = "gen_ai.response.model"
	factInput      = "gen_ai.usage.input_tokens"
	factCacheRead  = "gen_ai.usage.cache_read.input_tokens"
	factCacheWrite = "gen_ai.usage.cache_write.input_tokens"
	factOutput     = "gen_ai.usage.output_tokens"
)

// What a span states of the answer of its call, under the names that
// OpenTelemetry has.
const (
	statusFact = "http.response.status_code"
	upFact     = "http.request.body.size"
	downFact   = "http.response.body.size"
)

// callOf returns the model call that the facts of a span state, and false
// when they state none: no model and no count.
func callOf(sp tracedSpan) (modelCall, bool) {
	c := modelCall{at: sp.start, traceID: cmp.Or(sp.sent, sp.traceID), spanID: sp.spanID}
	var stated bool
	count := func(value string) sql.NullInt64 {
		if n, err := strconv.ParseInt(value, 10, 64); err == nil && n >= 0 && n <= maxTokens {
			return sql.NullInt64{Int64: n, Valid: true}
		}
		return sql.NullInt64{}
	}
	for _, f := range sp.facts {
		switch f.Key {
		case factModel:
			c.model = f.Value
		case factInput:
			c.input = count(f.Value)
		case factCacheRead:
			c.cacheRead = count(f.Value)
		case factCacheWrite:
			c.cacheWrite = count(f.Value)
		case factOutput:
			c.output = count(f.Value)
		default:
			continue
		}
		stated = true
	}
	if c.input.Valid {
		c.input.Int64 = max(0, c.input.Int64-c.cacheRead.Int64-c.cacheWrite.Int64)
	}
	return c, stated
}

// tracedSpan is one span of a trace, as its sender exports it.
type tracedSpan struct {
	// traceID and spanID are hexadecimal digits in lower case, and parent is
	// empty for a span that states none.
	traceID, spanID, parent string
	// sent is the trace id as the sender gave it, when join moved the span,
	// and else empty.
	sent string
	name string
	// start is in nanoseconds of Unix time, and duration in nanoseconds.
	start, duration int64
	failed          bool
	// traceBy is the word of service.TraceByAttr that the span states, or
	// empty. The store keeps it for a span of the system's alone: on a
	// span of a task's it is the task's word about its own choice.
	traceBy string
	// facts are the attributes of the span that service.ValidFact takes, at
	// most maxSpanFacts, one for each key, in the order of the export. A span
	// of a connection of the system has those of connectionFact too. The
	// store keeps them for a span of the system's and for a span with a
	// marked link.
	facts []service.Fact
	// label and realm are the label of the task and the last part of its
	// realm's name, for the span of a task's life, named otlp.TaskSpanName,
	// of the system. Each is empty when absent or when it has not the form
	// of a part of a realm's name. They are no facts. The row keeps them in
	// the column facts: see factsColumn.
	label, realm string
	// status, up and down are what the span states of the answer of its call:
	// the status and the bytes of both bodies. The row of served keeps them.
	status, up, down sql.NullInt64
	// links are the ids of the spans that the span links to, at most
	// maxSpanLinks, in the order of the export.
	links []spanLink
	// connection is the span that a link marks as the Linker's span of a
	// connection, and is empty when no link does.
	connection spanLink
	// open marks the row of the record of a task's start: the span of the
	// task's life, with no end. See startSpans.
	open bool
}

// querier is the database, or one transaction on it.
type querier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// spanLink is a link of a span: the ids of the span that it names.
type spanLink struct{ traceID, spanID string }

// linksText returns links as the column links holds them: for each link its
// trace, a colon and its span, and a comma between two links. The ids are
// hexadecimal digits, so neither sign is in one.
func linksText(links []spanLink) string {
	var b strings.Builder
	for i, l := range links {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(l.traceID + ":" + l.spanID)
	}
	return b.String()
}

// linksOf reads the column links.
func linksOf(text string) []spanLink {
	if text == "" {
		return nil
	}
	var out []spanLink
	for _, l := range strings.Split(text, ",") {
		trace, span, _ := strings.Cut(l, ":")
		out = append(out, spanLink{traceID: trace, spanID: span})
	}
	return out
}

// keptSpan is a span as the store gives it: with its key of the path, and
// its place in the order of its trace.
type keptSpan struct {
	tracedSpan
	id   int64
	path string
	// speaker is who stated the span: speakerSystem or speakerTask.
	speaker string
	// caller is the key of the path for which the span of a server counts,
	// when the reader gets it for that reason, and else empty.
	caller string
}

// store is the database of the service. One connection writes, and a few
// read: with a log ahead of the writes, a reader does not wait for the
// writer, nor the writer for a reader.
type store struct {
	w, r     *sql.DB
	maxBytes int64
	// maxRows bounds the sum of the sizes of the rows of model calls, of the
	// calls that wait and of spans.
	maxRows int64
	// maxConnections bounds the count of the records of connections.
	maxConnections int

	// putting holds one put from its first read of total to its write of
	// total. Without it, a second put reads total between the first one's
	// commit and its write, and the count loses the first one's bytes.
	putting sync.Mutex

	mu sync.Mutex
	// total is the sum of the bytes of the exports that the store holds,
	// and rows the sum of the sizes of its rows.
	total, rows int64
	// changed is closed at the next export.
	changed chan struct{}
}

// openStore opens the database of dir, and makes it when it is not there.
func openStore(dir string, maxBytes, maxRows int64) (*store, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, storeFile)
	// The exports can hold a prompt and a tool's output, so the file is the
	// service's alone. SQLite gives the files beside the database its mode.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	name := func(query string) string {
		return (&url.URL{Scheme: "file", OmitHost: true, Path: path, RawQuery: query}).String()
	}
	// The size of a page holds only when it is set before the first table and
	// before the journal is a log ahead of the writes. So one plain
	// connection sets it and makes the tables.
	first, err := sql.Open(storeDriver, name("_busy_timeout=5000"))
	if err != nil {
		return nil, err
	}
	// The tables are made once, so a file with tables of another form would
	// keep them, and fail later at each statement that names what it lacks.
	var tables, records, form int
	err = first.QueryRow("SELECT count(*), count(*) FILTER (WHERE name = 'connection') FROM sqlite_master").Scan(&tables, &records)
	if err == nil {
		err = first.QueryRow("PRAGMA user_version").Scan(&form)
	}
	if err == nil && tables > 0 && form != storeForm {
		err = fmt.Errorf("the store %s has the form %d, which another build made, and this build reads the form %d alone: move the file and the files beside it away, and start again with an empty store", path, form, storeForm)
	}
	if err != nil {
		first.Close()
		return nil, err
	}
	// The form is written with the tables, in one transaction: a stop
	// between the two would leave tables that no build reads.
	fill := ""
	if records == 0 {
		fill = fillConnections
	}
	for _, q := range []string{"PRAGMA page_size = 8192", "BEGIN;" + schema + fill + fmt.Sprintf("PRAGMA user_version = %d; COMMIT", storeForm)} {
		if _, err := first.Exec(q); err != nil {
			first.Close()
			return nil, err
		}
	}
	if err := first.Close(); err != nil {
		return nil, err
	}
	// synchronous=NORMAL syncs at a checkpoint and not at each commit: a kill
	// of the service loses nothing that it answered, and a loss of power can
	// lose the last exports and leaves the database whole. Telemetry is best
	// effort, and a sync for each export is not.
	const common = "_busy_timeout=5000&_journal_mode=WAL&_synchronous=NORMAL"
	w, err := sql.Open(storeDriver, name(common+"&_txlock=immediate"))
	if err != nil {
		return nil, err
	}
	w.SetMaxOpenConns(1)
	r, err := sql.Open(storeDriver, name(common))
	if err != nil {
		w.Close()
		return nil, err
	}
	r.SetMaxOpenConns(4)
	s := &store{w: w, r: r, maxBytes: maxBytes, maxRows: maxRows, maxConnections: maxConnections, changed: make(chan struct{})}
	if err := w.QueryRow("SELECT (SELECT coalesce(sum(bytes), 0) FROM export), (SELECT coalesce(sum(bytes), 0) FROM arrival)").Scan(&s.total, &s.rows); err != nil {
		s.close()
		return nil, err
	}
	return s, nil
}

func (s *store) close() error {
	return errors.Join(s.r.Close(), s.w.Close())
}

// key returns the text of a realm path in the store: the path with "/" at
// its end.
func key(path string) string {
	if strings.HasSuffix(path, "/") {
		return path
	}
	return path + "/"
}

// afterCommit runs in put after the export is in the store and before the
// count of the kept bytes has it. A test puts a second export there.
var afterCommit = func() {}

// span returns the bounds of the keys at and below a key: from the key, up
// to and without the key with "0" in the place of its last "/". "0" is the
// character after "/", and every character of an id sorts above "/", so the
// range holds /ab/ and /ab/cd/, and not /abc/.
func span(k string) (from, before string) {
	return k, k[:len(k)-1] + "0"
}

// put keeps one export and its rows together, and then removes the oldest
// exports while the store holds more than its bound, and the rows of the
// first exports while the rows are above theirs. It never removes the export
// that it keeps or its rows, so one export above a whole bound is kept alone.
func (s *store) put(ctx context.Context, at int64, path, speaker, signal string, body []byte, spans []tracedSpan) error {
	k := key(path)
	s.putting.Lock()
	defer s.putting.Unlock()
	tx, err := s.w.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, "INSERT INTO export(at, path, signal, bytes, body) VALUES(?, ?, ?, ?, ?)", at, k, signal, len(body), string(body))
	if err != nil {
		return err
	}
	seq, err := res.LastInsertId()
	if err != nil {
		return err
	}
	// here is the sum of the sizes of the rows that this export makes, and
	// moved that of the open rows that its spans take the place of.
	var here, moved int64
	// connected says that this export brought a record of a connection.
	var connected bool
	for _, sp := range spans {
		// A span has an identity, so an export that comes twice gives it
		// once: the unique index holds the trace, the span, the path and
		// the speaker. The speaker is a part of it because a task knows
		// the id of the Linker's span of its call: without the speaker, a
		// task that sent that id first would take the place of the
		// Linker's span.
		//
		// The first export of a span is its row, with one exception: an
		// open row, which only the record of a task's start from the
		// speaker system makes, gives way to the span with its end that
		// comes later with the same key. A task makes no open row, and the
		// speaker in the key keeps a task's span off the system's rows. An
		// open row that comes after the span is ignored, as any second
		// export is.
		traceBy, facts := "", ""
		// A marked span of a task keeps its facts too: they are the only
		// record of a call's facts. A reader gets them when the span counts
		// for a caller, see trace.
		switch {
		case speaker == speakerSystem:
			traceBy, facts = sp.traceBy, sp.factsColumn()
		case sp.connection != (spanLink{}):
			facts = factsText(sp.facts)
		}
		insert := spanInsert
		if sp.open {
			insert = openSpanInsert
		}
		// The speaker system alone makes an open row. The row that a span
		// takes the place of moves to this export, so its size leaves the
		// export of the record.
		var open tracedSpan
		var openSeq int64
		if speaker == speakerSystem && !sp.open {
			var links, column string
			err := tx.QueryRowContext(ctx, "SELECT seq, parent, name, trace_by, links, facts FROM span WHERE trace_id = ? AND span_id = ? AND path = ? AND speaker = ? AND open = 1",
				sp.traceID, sp.spanID, k, speaker).Scan(&openSeq, &open.parent, &open.name, &open.traceBy, &links, &column)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			open.traceID, open.spanID, open.links = sp.traceID, sp.spanID, linksOf(links)
			open.setFactsColumn(column)
		}
		res, err := tx.ExecContext(ctx, insert,
			seq, k, speaker, sp.traceID, sp.spanID, sp.parent, sp.name, sp.start, sp.duration, sp.failed, traceBy, linksText(sp.links), facts, sp.open)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			// A second export of a span makes no row.
			if err != nil {
				return err
			}
			continue
		}
		kept := sp
		kept.traceBy = traceBy
		kept.facts, kept.label, kept.realm = nil, "", ""
		switch {
		case speaker == speakerSystem:
			kept.facts, kept.label, kept.realm = sp.facts, sp.label, sp.realm
		case sp.connection != (spanLink{}):
			kept.facts = sp.facts
		}
		here += spanSize(k, speaker, kept)
		// A span of the system that states a fact of a call is one call,
		// when its row is new: see insertCall. A span
		// of a task is one call of another path when it is a server's span of
		// a call on a connection that the Linker handed to it. So is a span
		// from the host's socket, whose speaker is the system, when a link of
		// it marks a connection: it is no call of the root.
		counted, caller := kept, k
		if speaker == speakerTask || path == "/" && sp.connection != (spanLink{}) {
			counted = tracedSpan{}
			if c, stated := callOf(sp); stated {
				to, _, ok, err := connectionOf(ctx, tx, sp, path)
				if err != nil {
					return err
				}
				if ok {
					counted, caller = sp, to
				} else {
					size, err := wait(ctx, tx, seq, speaker, path, sp.connection, c)
					if err != nil {
						return err
					}
					here += size
				}
			}
		}
		if sp.connection != (spanLink{}) && (speaker == speakerTask || path == "/") {
			id, err := res.LastInsertId()
			if err != nil {
				return err
			}
			size, err := keepServed(ctx, tx, seq, id, speaker, path, sp)
			if err != nil {
				return err
			}
			here += size
		}
		if c, ok := callOf(counted); ok {
			size, err := insertCall(ctx, tx, seq, speaker, k, caller, c)
			if err != nil {
				return err
			}
			here += size
		}
		if speaker == speakerSystem && kept.name == otlp.ConnectionSpanName {
			added, err := keepConnection(ctx, tx, seq, k, kept)
			if err != nil {
				return err
			}
			connected = connected || added
			counts, left, err := countWaiting(ctx, tx, seq, k, kept)
			if err != nil {
				return err
			}
			here += counts
			moved += left
			grown, shrunk, err := countServed(ctx, tx, k, kept)
			if err != nil {
				return err
			}
			moved += shrunk - grown
		}
		if openSeq != 0 {
			// The open row is of an earlier export: an export of logs
			// makes open rows and one of traces makes spans, so no export
			// holds both, and the entry of this export is made below.
			size := spanSize(k, speaker, open)
			if _, err := tx.ExecContext(ctx, "UPDATE arrival SET bytes = bytes - ? WHERE seq = ?", size, openSeq); err != nil {
				return err
			}
			moved += size
		}
	}
	if connected {
		if _, err := tx.ExecContext(ctx, "DELETE FROM connection WHERE rowid IN (SELECT rowid FROM connection ORDER BY used DESC, rowid DESC LIMIT -1 OFFSET ?)", s.maxConnections); err != nil {
			return err
		}
	}
	if here > 0 {
		if _, err := tx.ExecContext(ctx, "INSERT INTO arrival(seq, at, bytes) VALUES(?, ?, ?)", seq, at, here); err != nil {
			return err
		}
	}
	s.mu.Lock()
	total, rows := s.total+int64(len(body)), s.rows+here-moved
	s.mu.Unlock()
	if rows > s.maxRows {
		freed, err := trimRows(ctx, tx, seq, rows-s.maxRows)
		if err != nil {
			return err
		}
		rows -= freed
	}
	for total > s.maxBytes {
		// The oldest exports go, one after the other, until the rest is at
		// the bound, and never the one that this call keeps.
		upto, freed, err := oldest(ctx, tx, seq, total-s.maxBytes)
		if err != nil {
			return err
		}
		if upto == 0 {
			break
		}
		if err := removeExports(ctx, tx, upto); err != nil {
			return err
		}
		total -= freed
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	afterCommit()
	s.mu.Lock()
	s.total, s.rows = total, rows
	close(s.changed)
	s.changed = make(chan struct{})
	s.mu.Unlock()
	return nil
}

// removeExports removes the exports up to the sequence number upto, and notes
// them in gone.
func removeExports(ctx context.Context, tx *sql.Tx, upto int64) error {
	if _, err := tx.ExecContext(ctx, goneInsert, upto); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "DELETE FROM export WHERE seq <= ?", upto)
	return err
}

// oldest returns the sequence number up to which the oldest exports before
// seq hold at least excess bytes together, and the bytes that they hold. It
// reads at most removeAtOnce exports, so it can return fewer bytes than
// excess, and 0 when no export is before seq.
func oldest(ctx context.Context, tx *sql.Tx, seq, excess int64) (upto, freed int64, err error) {
	rows, err := tx.QueryContext(ctx, "SELECT seq, bytes FROM export WHERE seq < ? ORDER BY seq LIMIT ?", seq, removeAtOnce)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	for freed < excess && rows.Next() {
		var n int64
		if err := rows.Scan(&upto, &n); err != nil {
			return 0, 0, err
		}
		freed += n
	}
	return upto, freed, rows.Err()
}

// wait returns a channel that is closed at the next export. A reader takes
// it before it reads, so that it misses no export between its read and its
// wait.
func (s *store) wait() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changed
}

// last returns the newest sequence number that the store gave, or 0.
func last(ctx context.Context, q querier) (int64, error) {
	var seq int64
	err := q.QueryRowContext(ctx, "SELECT seq FROM sqlite_sequence WHERE name = 'export'").Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return seq, err
}

// newest returns the newest sequence number that the store gave, or 0.
func (s *store) newest(ctx context.Context) (int64, error) {
	return last(ctx, s.r)
}

// connectionOf returns the key of the path whose call the span sp of a server
// at path is, the Linker's names of the server, and false for any other span.
// It is the one rule of a server's span, for Usage, Trace, Calls and Follow.
// A span of a server is one call of the path C when (1) a marked link of it
// names a connection of C of which the store holds the record; (2) the record
// names path as the server of the connection, and states no refusal; and (3)
// sp starts at or after the start of the Linker's span of the connection. A
// call whose record went under maxConnections counts for nobody. The caller
// and the server are then
// the Linker's word, and the amount alone is the server's. The parent of sp
// says nothing: for a call that brings a trace context it is the client's span.
//
// The Linker's span ends at its answer to the ask, and the connection lives
// on, so the end of that span bounds nothing.
func connectionOf(ctx context.Context, q querier, sp tracedSpan, path string) (caller string, names serverNames, ok bool, err error) {
	var from, facts string
	var start int64
	err = q.QueryRowContext(ctx, "SELECT path, start, facts FROM connection WHERE trace_id = ? AND span_id = ?",
		sp.connection.traceID, sp.connection.spanID).Scan(&from, &start, &facts)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", names, false, nil
	case err != nil:
		return "", names, false, err
	}
	conn := tracedSpan{start: start, facts: factsOf(facts)}
	if !handedTo(conn, path, sp.start) {
		return "", names, false, nil
	}
	return from, namesOf(conn), true, nil
}

// serverNames are the names of the server of a connection: the one by which the
// caller holds it, and the host's. Each is "" when the Linker's word of the
// connection has none.
type serverNames struct{ caller, host string }

func namesOf(conn tracedSpan) (n serverNames) {
	for _, f := range conn.facts {
		switch f.Key {
		case callerNameKey:
			n.caller = f.Value
		case hostNameKey:
			n.host = f.Value
		}
	}
	return n
}

// keepConnection keeps the record of the connection whose span is conn, of the
// caller with the key caller, of the export seq, and reports whether it wrote
// one. A span replaces the record that the record of its start made.
func keepConnection(ctx context.Context, tx *sql.Tx, seq int64, caller string, conn tracedSpan) (bool, error) {
	if conn.refused() {
		return false, nil
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO connection(trace_id, span_id, path, start, facts, used) VALUES(?, ?, ?, ?, ?, ?)
		ON CONFLICT(trace_id, span_id) DO UPDATE SET start = excluded.start, facts = excluded.facts, used = excluded.used WHERE connection.path = excluded.path`,
		conn.traceID, conn.spanID, caller, conn.start, factsText(ruleFacts(conn.facts)), seq)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ruleFacts returns the facts of facts that the record of a connection holds:
// those that the rule of a server's span reads.
func ruleFacts(facts []service.Fact) []service.Fact {
	return slices.DeleteFunc(slices.Clone(facts), func(f service.Fact) bool {
		return f.Key != serverPathKey && f.Key != callerNameKey && f.Key != hostNameKey
	})
}

// recorded reports whether the store holds the record of the connection that
// link names.
func recorded(ctx context.Context, tx *sql.Tx, link spanLink) (known bool, err error) {
	err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM connection WHERE trace_id = ? AND span_id = ?)",
		link.traceID, link.spanID).Scan(&known)
	return known, err
}

// keepServed keeps the row id of the span sp of a server at path in served, when the
// span counts for the caller of its connection or waits for that connection,
// and returns the size of the row. It keeps none, and returns 0, when the rule
// has failed, or when the store holds the span already. A span that counts
// refreshes the record of its connection.
func keepServed(ctx context.Context, tx *sql.Tx, seq, id int64, speaker, path string, sp tracedSpan) (int64, error) {
	caller, names, ok, err := connectionOf(ctx, tx, sp, path)
	if err != nil {
		return 0, err
	}
	if ok {
		if _, err := tx.ExecContext(ctx, "UPDATE connection SET used = ?1 WHERE trace_id = ?2 AND span_id = ?3 AND used < ?1",
			seq, sp.connection.traceID, sp.connection.spanID); err != nil {
			return 0, err
		}
	} else if known, err := recorded(ctx, tx, sp.connection); err != nil || known {
		return 0, err
	}
	trace := cmp.Or(sp.sent, sp.traceID)
	res, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO served(span, seq, speaker, path, trace_id, span_id, link_trace, link_span, start, caller, name, host, status, bytes_up, bytes_down) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
		id, seq, speaker, path, trace, sp.spanID, sp.connection.traceID, sp.connection.spanID, sp.start, caller, names.caller, names.host, sp.status, sp.up, sp.down)
	if err != nil {
		return 0, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return 0, err
	}
	return servedSize(speaker, path, trace, sp.spanID, sp.connection, caller, names), nil
}

// countServed takes the spans of servers that wait for the connection whose
// span conn, of the caller with the key caller, the store now holds. It gives
// each for which the rule holds its caller, and drops the others. It returns
// the size that the rows of the first grew by, and that of the rows that went,
// each already in the export of its row.
func countServed(ctx context.Context, tx *sql.Tx, caller string, conn tracedSpan) (grown, shrunk int64, err error) {
	type waiting struct {
		id, seq, start               int64
		speaker, path, trace, spanID string
	}
	rows, err := tx.QueryContext(ctx, "SELECT rowid, seq, start, speaker, path, trace_id, span_id FROM served WHERE link_trace = ? AND link_span = ? AND caller = ''",
		conn.traceID, conn.spanID)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	var all []waiting
	for rows.Next() {
		var w waiting
		if err := rows.Scan(&w.id, &w.seq, &w.start, &w.speaker, &w.path, &w.trace, &w.spanID); err != nil {
			return 0, 0, err
		}
		all = append(all, w)
	}
	if err := errors.Join(rows.Close(), rows.Err()); err != nil {
		return 0, 0, err
	}
	link := spanLink{traceID: conn.traceID, spanID: conn.spanID}
	for _, w := range all {
		var delta int64
		if handedTo(conn, w.path, w.start) {
			names := namesOf(conn)
			if _, err := tx.ExecContext(ctx, "UPDATE served SET caller = ?, name = ?, host = ? WHERE rowid = ?", caller, names.caller, names.host, w.id); err != nil {
				return 0, 0, err
			}
			delta = servedSize(w.speaker, w.path, w.trace, w.spanID, link, caller, names) - servedSize(w.speaker, w.path, w.trace, w.spanID, link, "", serverNames{})
			grown += delta
		} else {
			if _, err := tx.ExecContext(ctx, "DELETE FROM served WHERE rowid = ?", w.id); err != nil {
				return 0, 0, err
			}
			size := servedSize(w.speaker, w.path, w.trace, w.spanID, link, "", serverNames{})
			delta, shrunk = -size, shrunk+size
		}
		if _, err := tx.ExecContext(ctx, "UPDATE arrival SET bytes = bytes + ? WHERE seq = ?", delta, w.seq); err != nil {
			return 0, 0, err
		}
	}
	return grown, shrunk, nil
}

// refused reports whether the span of a connection states a refusal.
func (sp tracedSpan) refused() bool { return sp.hasFact(refusedKey) }

// handedTo reports whether the span conn of a connection says that the Linker
// handed it to path, and at is not before its start.
func handedTo(conn tracedSpan, path string, at int64) bool {
	return !conn.refused() && at >= conn.start && slices.Contains(conn.facts, service.Fact{Key: serverPathKey, Value: path})
}

// wait keeps the call c of a server at path until the Linker's record of the
// connection comes, and returns the size of its row. It keeps none, and
// returns 0, when link names no connection, or names one whose record the
// store holds: the rule has then failed for it.
func wait(ctx context.Context, tx *sql.Tx, seq int64, speaker, path string, link spanLink, c modelCall) (int64, error) {
	if link == (spanLink{}) {
		return 0, nil
	}
	if known, err := recorded(ctx, tx, link); err != nil || known {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO waiting(seq, speaker, path, link_trace, link_span, at, model, input, output, cache_read, cache_write, trace_id, span_id) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
		seq, speaker, path, link.traceID, link.spanID, c.at, c.model, c.input, c.output, c.cacheRead, c.cacheWrite, c.traceID, c.spanID); err != nil {
		return 0, err
	}
	return waitingSize(speaker, key(path), link, c), nil
}

// countWaiting takes the calls that wait for the connection whose span conn,
// of the caller with the key caller, the export seq brought. It counts those
// for which the rule holds, as calls of seq, and drops the others. It returns
// the size of the rows of the calls, and the size that left the exports of the
// calls that waited.
func countWaiting(ctx context.Context, tx *sql.Tx, seq int64, caller string, conn tracedSpan) (counted, left int64, err error) {
	type waiting struct {
		id, seq       int64
		speaker, path string
		c             modelCall
	}
	rows, err := tx.QueryContext(ctx, "SELECT rowid, seq, speaker, path, at, model, input, output, cache_read, cache_write, trace_id, span_id FROM waiting WHERE link_trace = ? AND link_span = ?",
		conn.traceID, conn.spanID)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	var all []waiting
	for rows.Next() {
		var w waiting
		if err := rows.Scan(&w.id, &w.seq, &w.speaker, &w.path, &w.c.at, &w.c.model, &w.c.input, &w.c.output, &w.c.cacheRead, &w.c.cacheWrite, &w.c.traceID, &w.c.spanID); err != nil {
			return 0, 0, err
		}
		all = append(all, w)
	}
	if err := errors.Join(rows.Close(), rows.Err()); err != nil {
		return 0, 0, err
	}
	for _, w := range all {
		size := waitingSize(w.speaker, key(w.path), spanLink{traceID: conn.traceID, spanID: conn.spanID}, w.c)
		if _, err := tx.ExecContext(ctx, "DELETE FROM waiting WHERE rowid = ?", w.id); err != nil {
			return 0, 0, err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE arrival SET bytes = bytes - ? WHERE seq = ?", size, w.seq); err != nil {
			return 0, 0, err
		}
		left += size
		if !handedTo(conn, w.path, w.c.at) {
			continue
		}
		n, err := insertCall(ctx, tx, seq, w.speaker, key(w.path), caller, w.c)
		if err != nil {
			return 0, 0, err
		}
		counted += n
	}
	return counted, left, nil
}

// insertCall keeps the call c of the path with the key k, of the export seq,
// whose span the speaker at the path with the key from sent, and returns the
// size of its rows. It keeps none, and returns 0, when the store holds a call
// of that span: a span counts once, by its speaker, the path that sent it and
// its ids.
func insertCall(ctx context.Context, tx *sql.Tx, seq int64, speaker, from, k string, c modelCall) (int64, error) {
	res, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO counted(seq, speaker, path, trace_id, span_id) VALUES(?, ?, ?, ?, ?)", seq, speaker, from, c.traceID, c.spanID)
	if err != nil {
		return 0, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return 0, err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO model_call(seq, at, path, model, input, output, cache_read, cache_write, trace_id) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)",
		seq, c.at, k, c.model, c.input, c.output, c.cacheRead, c.cacheWrite, c.traceID)
	return callSize(k, c) + countedSize(speaker, from, c), err
}

// sum is one row of Usage: the model calls of one path and one model.
type sum struct {
	path, model                          string
	calls, uncounted                     int64
	input, output, cacheRead, cacheWrite int64
	first, last                          int64
}

// usage returns the sums of the model calls at and below a path, whose time
// is at or after since and before until, in the order of the path and the
// model, and at most limit of them. A sum comes after the key and the model
// of afterKey and afterModel, which are those of the last sum of the part
// before, or empty for the first part. It returns with the sums the newest
// sequence number that they count, of one state of the store.
//
// The store adds the counts as numbers with a fraction, which do not
// overflow, and wholeSum returns such a sum as an integer. sum() of SQLite
// fails when its integers overflow, and the query with it: rows that a
// sender chose would then end Usage for their path and every path above.
//
// upto is the cursor of an earlier part of the same sums, or below 0 for the
// first part. The store counts the calls of the exports up to the cursor that
// it returns: upto, or for the first part the last sequence number. A model
// call outlives its export, so a later part counts what the first cursor
// counted, less the calls whose rows went between the parts. It returns with
// them the latest time of an export whose rows went, and whether any went.
func (s *store) usage(ctx context.Context, path string, since, until, upto int64, afterKey, afterModel string, limit int) (out []sum, cursor, gone int64, anyGone bool, err error) {
	from, before := span(key(path))
	tx, err := s.r.BeginTx(ctx, nil)
	if err != nil {
		return nil, 0, 0, false, err
	}
	defer tx.Rollback()
	if gone, anyGone, err = rowsGone(ctx, tx); err != nil {
		return nil, 0, 0, false, err
	}
	cursor, err = last(ctx, tx)
	if err != nil {
		return nil, 0, 0, false, err
	}
	// A cursor above the last one is a caller's own invention.
	if upto >= 0 && upto < cursor {
		cursor = upto
	}
	rows, err := tx.QueryContext(ctx, usageQuery, from, before, since, until, cursor, afterKey, afterModel, limit)
	if err != nil {
		return nil, 0, 0, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var u sum
		var input, output, cacheRead, cacheWrite, uncounted float64
		if err := rows.Scan(&u.path, &u.model, &u.calls, &input, &output, &cacheRead, &cacheWrite, &uncounted, &u.first, &u.last); err != nil {
			return nil, 0, 0, false, err
		}
		u.uncounted, u.input, u.output, u.cacheRead, u.cacheWrite = wholeSum(uncounted), wholeSum(input), wholeSum(output), wholeSum(cacheRead), wholeSum(cacheWrite)
		out = append(out, u)
	}
	return out, cursor, gone, anyGone, rows.Err()
}

// wholeSum returns a sum of counts as an integer: the sum, or the greatest
// integer for a sum at or above it. A sum above 2^53 is near and not exact.
func wholeSum(sum float64) int64 {
	if sum >= math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(sum)
}

const usageQuery = `SELECT path, model, count(*), total(input), total(output), total(cache_read), total(cache_write), total(input IS NULL OR output IS NULL), min(at), max(at)
	FROM model_call WHERE path >= ? AND path < ? AND at >= ? AND at < ? AND seq <= ? AND (path, model) > (?, ?) GROUP BY path, model ORDER BY path, model LIMIT ?`

// traceQuery gives the spans of a trace that are at and below a path, and then,
// with their callers, the spans of servers that count for a caller at and below
// it and that are no such span of the trace.
const traceQuery = `SELECT id, path, speaker, span_id, parent, name, start, duration, failed, trace_by, links, facts, open, '',
		EXISTS (SELECT 1 FROM served c WHERE c.seq = span.seq AND c.span = span.id AND c.caller != '') FROM span
	WHERE trace_id = ?1 AND path >= ?2 AND path < ?3 AND (start, id) > (?4, ?5)
	UNION ALL
	SELECT v.span, s.path, s.speaker, s.span_id, s.parent, s.name, v.start, s.duration, s.failed, s.trace_by, s.links, s.facts, s.open, v.caller, 1 FROM served v JOIN span s ON s.id = v.span
	WHERE v.trace_id = ?1 AND v.caller >= ?2 AND v.caller < ?3 AND (v.start, v.span) > (?4, ?5)
		AND NOT EXISTS (SELECT 1 FROM span t WHERE t.trace_id = ?1 AND t.span_id = s.span_id AND t.path = s.path AND t.speaker = s.speaker AND t.path >= ?2 AND t.path < ?3)
	ORDER BY start, id LIMIT ?6`

// servedCall is one call of a server that counts for a caller.
type servedCall struct {
	caller, name, traceID, spanID, endpoint string
	start, duration                         int64
	failed                                  bool
	status, up, down                        sql.NullInt64
}

// servedCalls returns the newest calls of the name, at most limit, that count
// for a caller at and below path, the oldest first, and the latest time of an
// export whose rows went, and whether any went. At the root, name is the host's
// name of the server, and below it the caller's.
func (s *store) servedCalls(ctx context.Context, path, name string, limit int) (out []servedCall, gone int64, anyGone bool, err error) {
	from, before := span(key(path))
	tx, err := s.r.BeginTx(ctx, nil)
	if err != nil {
		return nil, 0, false, err
	}
	defer tx.Rollback()
	if gone, anyGone, err = rowsGone(ctx, tx); err != nil {
		return nil, 0, false, err
	}
	column := "v.name"
	if path == "/" {
		column = "v.host"
	}
	rows, err := tx.QueryContext(ctx, `SELECT v.caller, v.name, v.trace_id, v.span_id, s.name, v.start, s.duration, s.failed, v.status, v.bytes_up, v.bytes_down FROM served v JOIN span s ON s.id = v.span
		WHERE `+column+` = ? AND v.caller >= ? AND v.caller < ? ORDER BY v.start DESC, v.span DESC LIMIT ?`, name, from, before, limit)
	if err != nil {
		return nil, 0, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var c servedCall
		if err := rows.Scan(&c.caller, &c.name, &c.traceID, &c.spanID, &c.endpoint, &c.start, &c.duration, &c.failed, &c.status, &c.up, &c.down); err != nil {
			return nil, 0, false, err
		}
		out = append(out, c)
	}
	slices.Reverse(out)
	return out, gone, anyGone, rows.Err()
}

// trace returns the next spans of a trace, at and below a path, in the order
// of their starts and at most limit. A span comes after the place that
// afterStart and afterID give, which is the start and the id of the last
// span of the part before, or the least of each for the first part.
//
// Two spans can start at one instant, so the order has the id of the row as
// its second part, and the place holds both. It returns with them the latest
// time of an export whose rows went, and whether any went.
func (s *store) trace(ctx context.Context, path, traceID string, afterStart, afterID int64, limit int) (out []keptSpan, gone int64, anyGone bool, err error) {
	from, before := span(key(path))
	tx, err := s.r.BeginTx(ctx, nil)
	if err != nil {
		return nil, 0, false, err
	}
	defer tx.Rollback()
	if gone, anyGone, err = rowsGone(ctx, tx); err != nil {
		return nil, 0, false, err
	}
	rows, err := tx.QueryContext(ctx, traceQuery, traceID, from, before, afterStart, afterID, limit)
	if err != nil {
		return nil, 0, false, err
	}
	defer rows.Close()
	for rows.Next() {
		sp := keptSpan{tracedSpan: tracedSpan{traceID: traceID}}
		var links, facts string
		var call bool
		if err := rows.Scan(&sp.id, &sp.path, &sp.speaker, &sp.spanID, &sp.parent, &sp.name, &sp.start, &sp.duration, &sp.failed, &sp.traceBy, &links, &facts, &sp.open, &sp.caller, &call); err != nil {
			return nil, 0, false, err
		}
		sp.links = linksOf(links)
		sp.setFactsColumn(facts)
		if sp.speaker != speakerSystem && !call {
			sp.facts = nil
		}
		out = append(out, sp)
	}
	return out, gone, anyGone, rows.Err()
}

// after returns the sequence numbers of the next exports after a cursor, at
// and below a path and of the signals, up to the sequence number upto,
// oldest first and at most limit. An export of a server that holds a call of
// a path there counts as one of these exports: see callsOf. It returns with them the last sequence
// number, at or below the path, of an export that is gone, or 0 for none.
// Both are of one state of the store.
//
// seen is a sequence number up to which the path sent no export of the signals
// after the cursor, or 0. It returns the next one: the newest sequence number
// up to upto when it returns fewer than limit, and else seen. It bounds the
// exports of the path alone: an export of a server gets its call of the path
// when the record of the connection comes, which can be after a read passed it
// by, so the read takes those after the cursor.
//
// The service removes the oldest exports of all paths first, so every export
// that the store holds comes after every one that is gone: a reader whose
// cursor is at gone has missed nothing that is kept.
func (s *store) after(ctx context.Context, path string, signals []string, cursor, seen, upto int64, limit int) (seqs []int64, gone, next int64, err error) {
	from, before := span(key(path))
	tx, err := s.r.BeginTx(ctx, nil)
	if err != nil {
		return nil, 0, 0, err
	}
	defer tx.Rollback()
	if err := tx.QueryRowContext(ctx, "SELECT coalesce(max(upto), 0) FROM gone WHERE path >= ? AND path < ?", from, before).Scan(&gone); err != nil {
		return nil, 0, 0, err
	}
	newest, err := last(ctx, tx)
	if err != nil {
		return nil, 0, 0, err
	}
	upto = min(upto, newest)
	query, args, err := exportsOf(ctx, tx, from, before, cursor, seen, upto, signals)
	if err != nil {
		return nil, 0, 0, err
	}
	rows, err := tx.QueryContext(ctx, query+" ORDER BY 1 LIMIT ?", append(args, limit)...)
	if err != nil {
		return nil, 0, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var seq int64
		if err := rows.Scan(&seq); err != nil {
			return nil, 0, 0, err
		}
		seqs = append(seqs, seq)
	}
	if len(seqs) < limit {
		seen = upto
	}
	return seqs, gone, seen, rows.Err()
}

// exportsOf returns the query of the sequence numbers that after reads, with
// its arguments: the exports of the signals that a path of the range from and
// before sent, after cursor and seen, and those that hold a call of such a
// path, after cursor, both up to upto.
//
// The exports of the path have two plans, and each is slow where the other is
// fast. The index export_path reads every export of the path, and sorts them:
// it suits a path with few. A walk by seq ends at the limit of the query: it
// suits a path with many, and reads the whole table for a path with none.
// SQLite takes the walk for both, so the query names the index for a path with
// fewer than narrowMost exports. A short range of seq needs no count.
func exportsOf(ctx context.Context, q querier, from, before string, cursor, seen, upto int64, signals []string) (string, []any, error) {
	own := max(cursor, seen)
	table := "export"
	if upto-own > narrowMost {
		var n int
		if err := q.QueryRowContext(ctx, "SELECT count(*) FROM (SELECT 1 FROM export INDEXED BY export_path WHERE path >= ? AND path < ? LIMIT ?)", from, before, narrowMost).Scan(&n); err != nil {
			return "", nil, err
		}
		if n < narrowMost {
			table += " INDEXED BY export_path"
		}
	}
	in := "signal IN (?" + strings.Repeat(", ?", len(signals)-1) + ")"
	args := []any{from, before, own, upto}
	for _, sig := range signals {
		args = append(args, sig)
	}
	args = append(args, from, before, cursor, upto)
	for _, sig := range signals {
		args = append(args, sig)
	}
	// The second part selects v.seq and joins with CROSS JOIN, so that it reads
	// served in the order of seq and ends at the limit. With e.seq it sorts
	// each row after the cursor, and with export first it reads every export.
	return "SELECT seq FROM " + table + " WHERE path >= ? AND path < ? AND seq > ? AND seq <= ? AND " + in +
		" UNION SELECT v.seq FROM served v CROSS JOIN export e ON e.seq = v.seq WHERE v.caller >= ? AND v.caller < ? AND v.seq > ? AND v.seq <= ? AND e." + in, args, nil
}

// before returns the cursor that starts the answer of Follow with the nth
// newest export, at and below a path and of the signals: the sequence number
// before that export, or 0 when the store holds fewer than n. It reads
// sequence numbers alone.
func (s *store) before(ctx context.Context, path string, signals []string, n int) (cursor int64, err error) {
	from, upto := span(key(path))
	query, args, err := exportsOf(ctx, s.r, from, upto, 0, 0, math.MaxInt64, signals)
	if err != nil {
		return 0, err
	}
	// The order and the limit are those of the union itself: a query around it
	// makes SQLite read the whole union.
	err = s.r.QueryRowContext(ctx, "SELECT seq - 1 FROM ("+query+" ORDER BY 1 DESC LIMIT 1 OFFSET ?)", append(args, n-1)...).Scan(&cursor)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return cursor, err
}

// callsOf returns what a reader of a path reads in the place of the export e,
// which a server at another path sent: an export of the spans of e that count
// for a caller at and below the path, a resource for each. It is made of the
// rows, so it holds what Trace gives of such a span, and nothing that names
// the server's path. Its path is that of the first caller. It returns false
// when e holds no such call.
//
// The form of a span that states little is longer than the span, so the form
// of an export within MaxKept can be above it. It holds the first spans that
// fit in MaxKept, which keeps a line of Follow within its bound.
func (s *store) callsOf(ctx context.Context, path string, e keptExport) (keptExport, bool, error) {
	from, before := span(key(path))
	rows, err := s.r.QueryContext(ctx, `SELECT v.caller, v.name, v.status, v.bytes_up, v.bytes_down, v.trace_id, s.span_id, s.parent, s.name, v.start, s.duration, s.failed, s.links, s.facts
		FROM served v JOIN span s ON s.id = v.span WHERE v.seq = ? AND v.caller >= ? AND v.caller < ? ORDER BY v.caller, v.name, v.span`, e.seq, from, before)
	if err != nil {
		return e, false, err
	}
	defer rows.Close()
	var resources, spans []any
	var last [2]string
	e.path = ""
	// size is at least the length of the form: the length of each resource and
	// span as encode writes it, with the newline that stands for its comma.
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	size := len(`{"resourceSpans":[]}`)
	for rows.Next() {
		var caller, name, traceID, spanID, parent, endpoint, links, facts string
		var status, up, down sql.NullInt64
		var start, duration int64
		var failed bool
		if err := rows.Scan(&caller, &name, &status, &up, &down, &traceID, &spanID, &parent, &endpoint, &start, &duration, &failed, &links, &facts); err != nil {
			return e, false, err
		}
		e.path = cmp.Or(e.path, caller)
		// No reader gets facts of a span with the name of a connection, as in
		// Trace.
		if endpoint == otlp.ConnectionSpanName {
			facts = ""
		}
		attrs := []any{}
		for _, f := range factsOf(facts) {
			if f.Key == upFact || f.Key == downFact {
				continue
			}
			// The column facts holds text. A whole number is an integer again.
			if n, err := strconv.ParseInt(f.Value, 10, 64); err == nil && n >= 0 && strconv.FormatInt(n, 10) == f.Value {
				attrs = append(attrs, intAttribute(f.Key, n))
			} else {
				attrs = append(attrs, attribute(f.Key, f.Value))
			}
		}
		for _, a := range []struct {
			key string
			n   sql.NullInt64
		}{{statusFact, status}, {upFact, up}, {downFact, down}} {
			if a.n.Valid {
				attrs = append(attrs, intAttribute(a.key, a.n.Int64))
			}
		}
		sp := map[string]any{"traceId": traceID, "spanId": spanID, "name": endpoint, "kind": 2,
			"startTimeUnixNano": strconv.FormatInt(start, 10), "endTimeUnixNano": strconv.FormatInt(start+duration, 10), "attributes": attrs}
		if parent != "" {
			sp["parentSpanId"] = parent
		}
		if failed {
			sp["status"] = map[string]any{"code": 2}
		}
		var linked []any
		for _, l := range linksOf(links) {
			linked = append(linked, map[string]any{"traceId": l.traceID, "spanId": l.spanID})
		}
		if linked != nil {
			sp["links"] = linked
		}
		// The order of the rows puts those of one caller and name together.
		now := [2]string{caller, name}
		var resource map[string]any
		scope := map[string]any{"scope": map[string]any{"name": "sealab.service"}, "spans": []any{}}
		buf.Reset()
		if now != last {
			of := cmp.Or(strings.TrimSuffix(caller, "/"), "/")
			resource = map[string]any{"resource": map[string]any{"attributes": []any{
				attribute("service.name", name), attribute(pathAttr, of), attribute(speakerAttr, speakerServer)}},
				"scopeSpans": []any{scope}}
			if err := enc.Encode(resource); err != nil {
				return e, false, err
			}
		}
		if err := enc.Encode(sp); err != nil {
			return e, false, err
		}
		if size += buf.Len(); size > MaxKept {
			break
		}
		if resource != nil {
			last, spans = now, nil
			resources = append(resources, resource)
		}
		spans = append(spans, sp)
		resources[len(resources)-1].(map[string]any)["scopeSpans"].([]any)[0].(map[string]any)["spans"] = spans
	}
	if err := rows.Err(); err != nil || len(resources) == 0 {
		return e, false, err
	}
	e.body, err = encode(resources, otlp.Signals[0])
	return e, err == nil, err
}

// keptExport is one export that the store holds.
type keptExport struct {
	seq, at      int64
	path, signal string
	body         []byte
}

// get returns one export, and false when the store no longer holds it.
func (s *store) get(ctx context.Context, seq int64) (keptExport, bool, error) {
	e := keptExport{seq: seq}
	var body string
	err := s.r.QueryRowContext(ctx, "SELECT at, path, signal, body FROM export WHERE seq = ?", seq).Scan(&e.at, &e.path, &e.signal, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return e, false, nil
	}
	e.body = []byte(body)
	return e, err == nil, err
}
