//go:build cgo

package label

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	sqlite3 "github.com/mattn/go-sqlite3"
)

// storeFile is the name of the database in the service's directory.
const storeFile = "label.db"

// storeForm is the form of the tables, in the database's user_version.
const storeForm = 1

// storeDriver is SQLite with the one setting that a connection string cannot
// carry: SQLite keeps what a sort needs in memory, and writes no temporary
// file, because a service of the host has a read-only root.
const storeDriver = "sqlite3_sealab_label"

func init() {
	sql.Register(storeDriver, &sqlite3.SQLiteDriver{
		ConnectHook: func(c *sqlite3.SQLiteConn) error {
			_, err := c.Exec("PRAGMA temp_store = MEMORY", nil)
			return err
		},
	})
}

// The log is the table entry: one row for each label that the service signed,
// a removal included. seq is never used twice, because AUTOINCREMENT keeps the
// last one apart from the rows. A row has live set while its label holds, and
// the unique index of live rows allows one for each subject and value, so two
// transactions cannot both apply a pair. at is the time of the call by the
// service's clock, which the bounds count; it differs from cts, which never
// goes back.
const schema = `
CREATE TABLE meta (did TEXT NOT NULL, pubkey TEXT NOT NULL);
CREATE TABLE entry (
	seq     INTEGER PRIMARY KEY AUTOINCREMENT,
	subject TEXT    NOT NULL,
	value   TEXT    NOT NULL,
	neg     INTEGER NOT NULL,
	cts     TEXT    NOT NULL,
	sig     BLOB    NOT NULL,
	at      INTEGER NOT NULL,
	live    INTEGER NOT NULL
);
CREATE UNIQUE INDEX entry_live ON entry (subject, value) WHERE live = 1;
CREATE INDEX entry_live_seq ON entry (seq) WHERE live = 1;
CREATE INDEX entry_at ON entry (at);
CREATE TABLE excluded (subject TEXT NOT NULL, value TEXT NOT NULL, PRIMARY KEY (subject, value)) WITHOUT ROWID;
`

// ctsLayout is the form of cts.
const ctsLayout = "2006-01-02T15:04:05.000Z"

// entry is one row of the log.
type entry struct {
	seq   int64
	label Label
}

// store is the log. One connection writes, and a transaction on it is
// immediate, so the transactions of writes run one after the other. A pool
// of other connections reads, and WAL lets them read while the writer
// commits.
type store struct {
	w, r *sql.DB
	now  func() time.Time
	did  string
	key  *secp256k1.PrivateKey
	// first is the number of the first entry of an empty log.
	first int64

	mu      sync.Mutex
	changed chan struct{}
}

// openStore opens the database of dir, and makes it when it is not there. It
// fails when the database was made for another DID or another key.
func openStore(dir, did, pubkey string, now func() time.Time, key *secp256k1.PrivateKey, first int64) (*store, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, storeFile)
	// A label that nobody published yet is the operator's, so the file is
	// the service's alone.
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
	// synchronous=FULL syncs at each commit: a label that a caller saw as
	// applied survives a loss of power too.
	const common = "_busy_timeout=5000&_journal_mode=WAL&_synchronous=FULL"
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
	r.SetMaxOpenConns(8)
	s := &store{w: w, r: r, now: now, did: did, key: key, first: first, changed: make(chan struct{})}
	if err := s.init(did, pubkey); err != nil {
		s.close()
		return nil, err
	}
	return s, nil
}

// init makes the tables and the one row of meta, or checks that they are the
// ones of this start.
func (s *store) init(did, pubkey string) error {
	tx, err := s.w.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var tables, form int
	if err := tx.QueryRow("SELECT count(*) FROM sqlite_master").Scan(&tables); err != nil {
		return err
	}
	if err := tx.QueryRow("PRAGMA user_version").Scan(&form); err != nil {
		return err
	}
	switch {
	case tables == 0:
		if _, err := tx.Exec(schema); err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT INTO meta VALUES (?, ?)", did, pubkey); err != nil {
			return err
		}
		if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", storeForm)); err != nil {
			return err
		}
	case form != storeForm:
		return fmt.Errorf("the database has the form %d, which another build made, and this build reads the form %d alone", form, storeForm)
	default:
		var d, k string
		if err := tx.QueryRow("SELECT did, pubkey FROM meta").Scan(&d, &k); err != nil {
			return err
		}
		// A log under another DID or another key would not verify for a
		// subscriber that holds a cursor into it.
		if d != did {
			return fmt.Errorf("the database holds the log of the DID %s, and this start has the DID %s: the log would break for each subscriber, so give the DID of the log, or an empty state directory", d, did)
		}
		if k != pubkey {
			return fmt.Errorf("the database holds the log of the key %s, and this start has the key %s: the log would break for each subscriber, so give the key of the log, or an empty state directory", k, pubkey)
		}
	}
	// AUTOINCREMENT gives the first entry the number above the one in
	// sqlite_sequence. Entries are never deleted, so a log without entries
	// has had none, and this start sets its first number. A log with entries
	// keeps its own.
	var entries int
	if err := tx.QueryRow("SELECT count(*) FROM entry").Scan(&entries); err != nil {
		return err
	}
	if entries == 0 {
		if _, err := tx.Exec("DELETE FROM sqlite_sequence WHERE name = 'entry'"); err != nil {
			return err
		}
		if s.first > 1 {
			if _, err := tx.Exec("INSERT INTO sqlite_sequence (name, seq) VALUES ('entry', ?)", s.first-1); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func (s *store) close() error { return errors.Join(s.r.Close(), s.w.Close()) }

// waiter returns a channel that closes at the next commit of an entry.
func (s *store) waiter() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changed
}

func (s *store) notify() {
	s.mu.Lock()
	defer s.mu.Unlock()
	close(s.changed)
	s.changed = make(chan struct{})
}

// bound is the bound that refused a change.
type bound struct {
	per string // "hour" or "second"
	max int
}

func (b *bound) Error() string {
	return fmt.Sprintf("the bound of %d in %s is reached", b.max, b.in())
}

// in names the window of the bound, with its article.
func (b *bound) in() string {
	if b.per == "hour" {
		return "an hour"
	}
	return "a second"
}

// errExcluded is the refusal of Apply for a pair that the operator excluded,
// or that an appeal of the account did.
var errExcluded = errors.New("the pair is excluded")

// limits are the bounds on changes.
type limits struct{ perHour, perSecond int }

// set makes the label of the pair hold when neg is false, and not hold when
// neg is true. It returns the new entry, or nil when the pair already is as
// asked. A nil limits holds nothing back: no exclusion and no bound.
func (s *store) set(ctx context.Context, subject, value string, neg bool, lim *limits) (*entry, error) {
	tx, err := s.w.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if lim != nil && !neg {
		var n int
		if err := tx.QueryRow("SELECT count(*) FROM excluded WHERE subject = ? AND value = ?", subject, value).Scan(&n); err != nil {
			return nil, err
		}
		if n > 0 {
			return nil, errExcluded
		}
	}
	e, err := s.write(tx, subject, value, neg, lim)
	if err != nil || e == nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	s.notify()
	return e, nil
}

// write is the part of set that runs in the transaction.
func (s *store) write(tx *sql.Tx, subject, value string, neg bool, lim *limits) (*entry, error) {
	var live int
	if err := tx.QueryRow("SELECT count(*) FROM entry WHERE subject = ? AND value = ? AND live = 1", subject, value).Scan(&live); err != nil {
		return nil, err
	}
	if (live == 1) != neg {
		return nil, nil
	}
	now := s.now()
	if lim != nil {
		for _, b := range []struct {
			per    string
			window time.Duration
			max    int
		}{{"hour", time.Hour, lim.perHour}, {"second", time.Second, lim.perSecond}} {
			var n int
			if err := tx.QueryRow("SELECT count(*) FROM entry WHERE at > ?", now.Add(-b.window).UnixNano()).Scan(&n); err != nil {
				return nil, err
			}
			if n >= b.max {
				return nil, &bound{b.per, b.max}
			}
		}
	}
	// cts is later than that of each entry before it, also when the clock
	// goes back.
	cts := now.UTC().Truncate(time.Millisecond)
	var last string
	switch err := tx.QueryRow("SELECT cts FROM entry ORDER BY seq DESC LIMIT 1").Scan(&last); {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return nil, err
	default:
		prev, err := time.Parse(ctsLayout, last)
		if err != nil {
			return nil, err
		}
		if !cts.After(prev) {
			cts = prev.Add(time.Millisecond)
		}
	}
	l := Label{Src: s.did, URI: subject, Val: value, CTS: cts.Format(ctsLayout), Neg: neg}
	l.sign(s.key)
	if neg {
		if _, err := tx.Exec("UPDATE entry SET live = 0 WHERE subject = ? AND value = ? AND live = 1", subject, value); err != nil {
			return nil, err
		}
	}
	res, err := tx.Exec("INSERT INTO entry (subject, value, neg, cts, sig, at, live) VALUES (?, ?, ?, ?, ?, ?, ?)",
		subject, value, neg, l.CTS, l.Sig, now.UnixNano(), !neg)
	if err != nil {
		return nil, err
	}
	seq, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return &entry{seq, l}, nil
}

// exclude records or lifts the exclusion of a pair, for the operator. It removes the
// label when it holds, and no bound holds it back. It returns the removal's
// entry, or nil.
func (s *store) exclude(ctx context.Context, subject, value string, undo bool) (*entry, error) {
	tx, err := s.w.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var e *entry
	if undo {
		_, err = tx.Exec("DELETE FROM excluded WHERE subject = ? AND value = ?", subject, value)
	} else {
		e, err = s.excludePair(tx, subject, value)
	}
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	if e != nil {
		s.notify()
	}
	return e, nil
}

// excludePair is the part of exclude and of excludeAll that runs in the
// transaction: it records the exclusion of a pair, and removes its label when
// it holds.
func (s *store) excludePair(tx *sql.Tx, subject, value string) (*entry, error) {
	if _, err := tx.Exec("INSERT OR IGNORE INTO excluded VALUES (?, ?)", subject, value); err != nil {
		return nil, err
	}
	return s.write(tx, subject, value, true, nil)
}

// appealable reports whether a label of the account holds, or a pair of it is
// excluded.
func (s *store) appealable(ctx context.Context, subject string) (ok bool, err error) {
	err = s.r.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM entry WHERE subject = ? AND live = 1)
		OR EXISTS (SELECT 1 FROM excluded WHERE subject = ?)`, subject, subject).Scan(&ok)
	return ok, err
}

// excludeAll excludes the account for each of values in one transaction, and
// returns the entries of the removals. It does the same for a label that holds
// with another value, one that the operator took out of the service, because
// the account appeals against each label that a subscriber sees.
func (s *store) excludeAll(ctx context.Context, subject string, values []string) ([]*entry, error) {
	tx, err := s.w.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	held, err := s.scan(tx.Query("SELECT "+entryColumns+" FROM entry WHERE subject = ? AND live = 1 ORDER BY seq", subject))
	if err != nil {
		return nil, err
	}
	values = slices.Clone(values)
	for _, e := range held {
		if !slices.Contains(values, e.label.Val) {
			values = append(values, e.label.Val)
		}
	}
	var out []*entry
	for _, v := range values {
		e, err := s.excludePair(tx, subject, v)
		if err != nil {
			return nil, err
		}
		if e != nil {
			out = append(out, e)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	if len(out) > 0 {
		s.notify()
	}
	return out, nil
}

// newest returns the number of the newest entry. An empty log has the number
// below its first one.
func (s *store) newest() (n int64, err error) {
	err = s.r.QueryRow("SELECT coalesce(max(seq), ?) FROM entry", s.first-1).Scan(&n)
	return n, err
}

const entryColumns = "seq, subject, value, neg, cts, sig"

func (s *store) scan(rows *sql.Rows, err error) ([]entry, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []entry
	for rows.Next() {
		var e entry
		var neg bool
		if err := rows.Scan(&e.seq, &e.label.URI, &e.label.Val, &neg, &e.label.CTS, &e.label.Sig); err != nil {
			return nil, err
		}
		e.label.Src, e.label.Neg = s.did, neg
		out = append(out, e)
	}
	return out, rows.Err()
}

// entries returns up to limit entries with a number above after, oldest first.
func (s *store) entries(after int64, limit int) ([]entry, error) {
	return s.scan(s.r.Query("SELECT "+entryColumns+" FROM entry WHERE seq > ? ORDER BY seq LIMIT ?", after, limit))
}

// held returns up to limit labels that hold now with a number above after, by
// number, of the value when it is not empty, and of a subject that has one
// of the prefixes or one of the whole texts when either list is not empty. A
// label that is removed and applied again has a new number.
func (s *store) held(after int64, limit int, value string, whole, prefixes []string) ([]entry, error) {
	q := "SELECT " + entryColumns + " FROM entry WHERE live = 1 AND seq > ?"
	args := []any{after}
	if value != "" {
		q += " AND value = ?"
		args = append(args, value)
	}
	if len(whole)+len(prefixes) > 0 {
		q += " AND (0"
		for _, w := range whole {
			q += " OR subject = ?"
			args = append(args, w)
		}
		for _, p := range prefixes {
			q += " OR substr(subject, 1, ?) = ?"
			args = append(args, len(p), p)
		}
		q += ")"
	}
	return s.scan(s.r.Query(q+" ORDER BY seq LIMIT ?", append(args, limit)...))
}
