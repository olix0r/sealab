//go:build cgo

package label

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// The two paths of the public side that read. appealPath and reportPath are the
// other two, and a service without a directory does not have them.
const (
	queryPath     = "/xrpc/com.atproto.label.queryLabels"
	subscribePath = "/xrpc/com.atproto.label.subscribeLabels"
)

// The bounds of the public side.
const (
	// maxHead is the most bytes of the head of a request.
	maxHead = 16 << 10
	// headSlop is what net/http adds to MaxHeaderBytes when it limits the
	// bytes that it reads for a head.
	headSlop = 4096
	// defaultHeadTimeout bounds the time to read the head of a request, as
	// the Linker bounds it on a realm socket.
	defaultHeadTimeout = 10 * time.Second
	// maxQueryLimit and defaultQueryLimit bound the labels of one answer of
	// queryLabels.
	maxQueryLimit     = 250
	defaultQueryLimit = 50
	// maxURIPatterns bounds the patterns of one query of queryLabels, so
	// that one request cannot make the store match without end.
	maxURIPatterns = 100
	// streamBatch is how many entries a stream reads from the log at once.
	streamBatch = 100
)

// streams counts the open streams and ends them at Close.
type streams struct {
	mu     sync.Mutex
	open   int
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

func (s *streams) init() { s.ctx, s.cancel = context.WithCancel(context.Background()) }

func (s *streams) close() {
	s.cancel()
	s.wg.Wait()
}

// admit counts a stream, or refuses it above max. It returns the count.
func (s *streams) admit(max int) (int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.open >= max || s.ctx.Err() != nil {
		return s.open, false
	}
	s.open++
	s.wg.Add(1)
	return s.open, true
}

func (s *streams) release() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.open--
	s.wg.Done()
	return s.open
}

// PublicServer returns the server of the second socket: the two paths of
// Bluesky's label lexicon, read only, and with a directory the two paths of an
// appeal. It has its own bounds on the head.
func (l *Labeler) PublicServer() *http.Server {
	timeout := l.c.HeadTimeout
	if timeout == 0 {
		timeout = defaultHeadTimeout
	}
	return &http.Server{
		Handler: http.HandlerFunc(l.public),
		// "OPTIONS *" must reach the handler, which answers 404.
		DisableGeneralOptionsHandler: true,
		ReadHeaderTimeout:            timeout,
		IdleTimeout:                  time.Minute,
		// net/http reads MaxHeaderBytes and headSlop bytes for a head.
		MaxHeaderBytes: maxHead - headSlop,
	}
}

// public serves a path exactly as it is: it normalizes none.
func (l *Labeler) public(w http.ResponseWriter, r *http.Request) {
	var h http.HandlerFunc
	switch r.URL.Path {
	case queryPath:
		h = l.queryLabels
	case subscribePath:
		h = l.subscribeLabels
	case appealPath, reportPath:
		if l.c.Directory != nil {
			l.appeal(w, r)
			return
		}
	}
	if h == nil {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "this path is read with GET", http.StatusMethodNotAllowed)
		return
	}
	h(w, r)
}

// invalid answers with status 400 and the form of an error of XRPC.
func invalid(w http.ResponseWriter, format string, args ...any) {
	writeXRPCError(w, http.StatusBadRequest, "InvalidRequest", format, args...)
}

func writeXRPCError(w http.ResponseWriter, status int, name, format string, args ...any) {
	msg := format
	if len(args) > 0 {
		msg = strings.TrimSpace(strings.ReplaceAll(fmt.Sprintf(format, args...), "\n", " "))
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"error": name, "message": msg})
}

// cursorOf reads the cursor of a request: a number that an earlier answer
// gave. The parameter is absent, or it holds digits.
func cursorOf(q url.Values) (n int64, present bool, err error) {
	if !q.Has("cursor") {
		return 0, false, nil
	}
	n, err = strconv.ParseInt(q.Get("cursor"), 10, 64)
	if err != nil || n < 0 || q.Get("cursor")[0] == '+' {
		return 0, true, errors.New("cursor must be a number that an answer gave")
	}
	return n, true, nil
}

// jsonLabel is a label as the JSON of XRPC has it.
type jsonLabel struct {
	Ver int               `json:"ver"`
	Src string            `json:"src"`
	URI string            `json:"uri"`
	Val string            `json:"val"`
	Neg bool              `json:"neg,omitempty"`
	CTS string            `json:"cts"`
	Sig map[string]string `json:"sig"`
}

func jsonOf(l Label) jsonLabel {
	return jsonLabel{1, l.Src, l.URI, l.Val, l.Neg, l.CTS, map[string]string{"$bytes": base64.RawStdEncoding.EncodeToString(l.Sig)}}
}

// queryLabels gives the labels that hold now, from one source, one of whose
// patterns the subject matches.
func (l *Labeler) queryLabels(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := defaultQueryLimit
	if q.Has("limit") {
		n, err := strconv.Atoi(q.Get("limit"))
		if err != nil || len(q["limit"]) != 1 || n < 1 || n > maxQueryLimit {
			invalid(w, "limit must be a number from 1 to %d", maxQueryLimit)
			return
		}
		limit = n
	}
	after, _, err := cursorOf(q)
	if err != nil {
		invalid(w, "%v", err)
		return
	}
	if len(q["uriPatterns"]) > maxURIPatterns {
		invalid(w, "uriPatterns takes at most %d patterns", maxURIPatterns)
		return
	}
	var whole, prefixes []string
	for _, p := range q["uriPatterns"] {
		// A pattern is a whole text, or a prefix with * at its end.
		if prefix, ok := strings.CutSuffix(p, "*"); ok {
			prefixes = append(prefixes, prefix)
		} else {
			whole = append(whole, p)
		}
	}
	var es []entry
	if sources := q["sources"]; len(sources) == 0 || contains(sources, l.c.DID) {
		es, err = l.store.held(after, limit+1, "", whole, prefixes)
		if err != nil {
			writeXRPCError(w, http.StatusInternalServerError, "InternalServerError", "the service cannot read its log")
			return
		}
	}
	out := struct {
		Cursor string      `json:"cursor,omitempty"`
		Labels []jsonLabel `json:"labels"`
	}{Labels: []jsonLabel{}}
	if len(es) > limit {
		es = es[:limit]
		out.Cursor = strconv.FormatInt(es[limit-1].seq, 10)
	}
	for _, e := range es {
		out.Labels = append(out.Labels, jsonOf(e.label))
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// subscribeLabels sends each entry of the log after a cursor, and then each
// new one, one frame for each entry.
func (l *Labeler) subscribeLabels(w http.ResponseWriter, r *http.Request) {
	after, given, err := cursorOf(r.URL.Query())
	if err != nil {
		invalid(w, "%v", err)
		return
	}
	n, ok := l.streams.admit(l.c.MaxStreams)
	if !ok {
		writeXRPCError(w, http.StatusServiceUnavailable, "ServiceUnavailable", "the service holds as many streams as it takes")
		return
	}
	defer func() { l.logStreams("stream ended", l.streams.release()) }()
	// The data is public and the stream sends no cookie, so a page of another
	// origin may read it.
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer conn.CloseNow()
	l.logStreams("stream opened", n)

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	defer context.AfterFunc(l.streams.ctx, cancel)()
	// The stream reads nothing but the pongs and the close of the client.
	ctx = conn.CloseRead(ctx)

	newest, err := l.store.newest()
	if err != nil {
		return
	}
	if !given {
		after = newest
	}
	send := func(frame []byte) bool {
		wctx, cancel := context.WithTimeout(ctx, l.c.WriteTimeout)
		defer cancel()
		return conn.Write(wctx, websocket.MessageBinary, frame) == nil
	}
	if after > newest {
		if send(errorFrame("FutureCursor", "the cursor is above the newest number of the log")) {
			conn.Close(websocket.StatusNormalClosure, "")
		}
		return
	}
	tick := time.NewTicker(l.c.PingEvery)
	defer tick.Stop()
	ping := func() bool {
		pctx, cancel := context.WithTimeout(ctx, l.c.WriteTimeout)
		defer cancel()
		return conn.Ping(pctx) == nil
	}
	for {
		// The channel comes before the read, so an entry that commits
		// between the read and the wait wakes the wait.
		changed := l.store.waiter()
		select {
		case <-tick.C:
			if !ping() {
				return
			}
		default:
		}
		es, err := l.store.entries(after, streamBatch)
		if err != nil {
			return
		}
		for _, e := range es {
			if !send(labelsFrame(e.seq, []Label{e.label})) {
				return
			}
			after = e.seq
		}
		if len(es) == streamBatch {
			continue
		}
		select {
		case <-changed:
		case <-tick.C:
			if !ping() {
				return
			}
		case <-ctx.Done():
			return
		}
	}
}

// logStreams writes how many streams are open. It names no address.
func (l *Labeler) logStreams(msg string, open int) {
	if l.c.Log != nil {
		l.c.Log.Info(msg, slog.Int("streams", open))
	}
}
