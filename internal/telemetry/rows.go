//go:build cgo

package telemetry

import (
	"context"
	"database/sql"
	"errors"
	"math"
)

// The rows that the service reads out of exports, model calls, the calls that
// wait, spans and the spans of servers,
// have one bound of their own for the whole store, beside the bound of the
// exports: a bound of the sum of their sizes. Above it, the rows of the
// exports that arrived first go, whatever their paths, kinds and times.
//
// The order is the store's own order of arrival, the sequence number of an
// export, and never a time that a sender states: a sender chooses the times
// of its rows, and one that dated them ahead would otherwise outlive every
// other sender's rows. An open row is a row as another, and goes with the
// rows of its export; a span that takes its place moves it to the span's
// export.
//
// A trim takes the rows of whole exports, as one range of the sequence
// numbers, in a few statements with no step for each path, so its work does
// not grow with the count of paths. It runs in the transaction of the export
// that brings the rows above the bound, and goes down to the bound: each
// export above it then frees about what it brings, which bounds the work of
// one export by the rows that one export can bring, and by those of one
// export that went before it.
//
// The size of a row is the bytes of its text, counted once for the table and
// once for each index that holds it, and an overhead for each kind of row for
// its numbers and its places in the indexes, so that it is near the bytes
// that the row takes in the file. arrival holds the sum of the sizes of the
// rows of each export, and the store sums it at its open.
// TestTheSizesOfTheExportsAreACountOfTheirRows holds that it equals a count
// of the rows after random writes and trims; TestTheSizeOfARowIsNearItsBytes
// holds the overheads to the file.

// The overheads of a row, beside its text. They are measured with
// TestTheSizeOfARowIsNearItsBytes.
const (
	spanOverhead    = 100
	callOverhead    = 100
	countedOverhead = 30
	servedOverhead  = 100
)

// spanSize returns the size of the row of a span of the path key k.
// span_trace and span_order hold the path and the trace, and span_trace
// the id of the span and the speaker.
func spanSize(k, speaker string, sp tracedSpan) int64 {
	return int64(3*len(k)+2*len(speaker)+3*len(sp.traceID)+2*len(sp.spanID)+len(sp.parent)+len(sp.name)+len(sp.traceBy)+len(linksText(sp.links))+len(sp.factsColumn())) + spanOverhead
}

// callSize returns the size of the row of a model call of the path key k.
// model_call_sum holds the path and the model.
func callSize(k string, c modelCall) int64 {
	return int64(2*len(k)+2*len(c.model)+len(c.traceID)) + callOverhead
}

// countedSize returns the size of the row that holds the key of the model
// call c, whose span the speaker at the path with the key from sent.
// counted_key holds all of it.
func countedSize(speaker, from string, c modelCall) int64 {
	return int64(2*(len(speaker)+len(from)+len(c.traceID)+len(c.spanID))) + countedOverhead
}

// servedSize returns the size of the row of a server's span in served.
// served_key holds the speaker, the path, the trace and the id of the span,
// served_link the link, served_trace the trace, served_name the name and the
// caller, and served_host the host's name and the caller.
func servedSize(speaker, path, trace, spanID string, link spanLink, caller string, names serverNames) int64 {
	return int64(2*(len(speaker)+len(path)+len(spanID)+len(link.traceID)+len(link.spanID)+len(names.caller)+len(names.host))+3*(len(trace)+len(caller))) + servedOverhead
}

// waitingSize returns the size of the row of a call that waits, of the path
// key k, for the connection that link names. waiting_link holds the link.
func waitingSize(speaker, k string, link spanLink, c modelCall) int64 {
	return int64(len(speaker)+len(k)+len(c.model)+len(c.traceID)+len(c.spanID)+2*(len(link.traceID)+len(link.spanID))) + callOverhead
}

// trimRows removes the rows of the exports before seq that arrived first,
// until they hold excess bytes together or no export is left, and returns the
// sum of their sizes. It notes the latest time of those exports in rows_gone.
// An entry of no bytes, whose rows a span moved, adds nothing to either.
func trimRows(ctx context.Context, tx *sql.Tx, seq, excess int64) (int64, error) {
	rows, err := tx.QueryContext(ctx, "SELECT seq, at, bytes FROM arrival WHERE seq < ? AND bytes > 0 ORDER BY seq", seq)
	if err != nil {
		return 0, err
	}
	var upto, freed int64
	latest := int64(math.MinInt64)
	for freed < excess && rows.Next() {
		var at, bytes int64
		if err := rows.Scan(&upto, &at, &bytes); err != nil {
			rows.Close()
			return 0, err
		}
		latest, freed = max(latest, at), freed+bytes
	}
	if err := errors.Join(rows.Close(), rows.Err()); err != nil || freed == 0 {
		return 0, err
	}
	for _, q := range []string{"DELETE FROM span WHERE seq <= ?1", "DELETE FROM model_call WHERE seq <= ?1", "DELETE FROM waiting WHERE seq <= ?1", "DELETE FROM counted WHERE seq <= ?1", "DELETE FROM served WHERE seq <= ?1", "DELETE FROM arrival WHERE seq <= ?1",
		"INSERT INTO rows_gone(one, at) VALUES(1, ?2) ON CONFLICT(one) DO UPDATE SET at = max(at, excluded.at)"} {
		if _, err := tx.ExecContext(ctx, q, upto, latest); err != nil {
			return 0, err
		}
	}
	return freed, nil
}

// rowsGone returns the latest time of an export whose rows went, and whether
// any went.
func rowsGone(ctx context.Context, tx *sql.Tx) (int64, bool, error) {
	var at int64
	err := tx.QueryRowContext(ctx, "SELECT at FROM rows_gone").Scan(&at)
	if err == sql.ErrNoRows {
		return 0, false, nil
	}
	return at, err == nil, err
}
