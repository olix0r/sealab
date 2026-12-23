package bsky

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"tangled.org/olix0r.net/sealab/internal/service"
)

// DefaultStreamOrigin is the public Jetstream of the east of the United States.
const DefaultStreamOrigin = "wss://jetstream.us-east.bsky.network"

// ParseStreamOrigin reads the address of Jetstream, as ParseOrigin reads the
// address of the AppView, with the scheme ws or wss.
func ParseStreamOrigin(s string) (*url.URL, error) {
	return parseOrigin(s, "ws", "wss")
}

const (
	subscribePath = "/xrpc/network.bsky.jetstream.subscribeEvents"
	// profileCollection is the one collection that Changes reads.
	profileCollection = "app.bsky.actor.profile"
	// maxMessage is the most bytes of a message of Jetstream, and so of a
	// line of the answer, which holds less of each message than the message.
	maxMessage = 2 << 20
	// maxCursorBody is the most bytes of the body of Changes.
	maxCursorBody = 1 << 10
	// firstTime is the lowest cursor that Jetstream reads as a time in
	// microseconds, and so the most that a cursor of a sequence number may be
	// below. A time that is too old starts at the oldest change that Jetstream
	// holds.
	firstTime = 1_000_000_000_000_000
)

// The bounds on calls of Changes at once. A call holds a connection to
// Jetstream for as long as its answer lasts.
const (
	maxStreams         = 16
	maxStreamsPerRealm = 4
)

// timing holds the periods of a stream. The zero value is not valid: a
// Config that leaves it zero gets defaultTiming.
type timing struct {
	// alive is the period of an empty object when nothing else came.
	alive time.Duration
	// idle is the time without a message after which the service sends a ping,
	// and pong is the time that it waits for the pong.
	idle, pong time.Duration
}

var defaultTiming = timing{alive: time.Minute, idle: 30 * time.Second, pong: 10 * time.Second}

// streamBounds counts the calls of one endpoint, in all and for each realm path.
type streamBounds struct {
	mu      sync.Mutex
	calls   int
	byRealm map[string]int
}

// admit counts a call of the realm path realm, and returns the end of the
// call. When the call would pass a bound, it counts nothing and returns nil
// and the bound.
func (b *streamBounds) admit(realm string, most, mostPerRealm int) (func(), string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case b.calls >= most:
		return nil, fmt.Sprintf("%d calls at once for this service", most)
	case b.byRealm[realm] >= mostPerRealm:
		return nil, fmt.Sprintf("%d calls at once for the caller's realm", mostPerRealm)
	}
	if b.byRealm == nil {
		b.byRealm = map[string]int{}
	}
	b.calls++
	b.byRealm[realm]++
	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.calls--
		if b.byRealm[realm]--; b.byRealm[realm] == 0 {
			delete(b.byRealm, realm)
		}
	}, ""
}

// cursorOf reads the body of Changes and returns the cursor, which is "" when
// the body gives none.
func cursorOf(body io.Reader) (string, error) {
	data, err := io.ReadAll(io.LimitReader(body, maxCursorBody+1))
	if err != nil || len(data) > maxCursorBody {
		return "", service.Errorf(service.InvalidArgument, "the body is not a JSON object of at most %d bytes", maxCursorBody)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return "", nil
	}
	var in struct {
		Cursor json.RawMessage `json:"cursor"`
	}
	if err := service.Decode(data, &in); err != nil {
		return "", err
	}
	if in.Cursor == nil {
		return "", nil
	}
	var cursor string
	if err := json.Unmarshal(in.Cursor, &cursor); err != nil || string(in.Cursor) == "null" {
		return "", service.Errorf(service.InvalidArgument, "cursor must be a text: the cursor of a line of an earlier answer")
	}
	n, err := strconv.ParseUint(cursor, 10, 63)
	if err != nil || n == 0 || n >= firstTime || cursor[0] == '+' {
		return "", service.Errorf(service.InvalidArgument, "the cursor %q is no cursor of this endpoint: use the cursor of a line of an earlier answer, which is digits of a number from 1 to %d", cursor, firstTime-1)
	}
	return cursor, nil
}

// line is one line of the answer of Changes.
type line struct {
	Change *change    `json:"change,omitempty"`
	Gone   bool       `json:"gone,omitempty"`
	Cursor string     `json:"cursor,omitempty"`
	Error  *lineError `json:"error,omitempty"`
}

type change struct {
	DID       string          `json:"did"`
	Operation string          `json:"operation"`
	Time      string          `json:"time"`
	Record    json.RawMessage `json:"record,omitempty"`
}

type lineError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// event is a message of Jetstream. An error has Type "error", and a message
// that holds an event has a payload. A payload with no seq is a notice of the
// cursor.
type event struct {
	Type    string `json:"$type"`
	Error   string `json:"error"`
	Message string `json:"message"`
	Payload *struct {
		Seq       *int64          `json:"seq"`
		DID       string          `json:"did"`
		Time      string          `json:"time"`
		Operation string          `json:"operation"`
		Record    json.RawMessage `json:"record"`
		Name      string          `json:"name"`
	} `json:"payload"`
}

// dial opens the connection to Jetstream for a cursor. When Jetstream has
// dropped the changes after a cursor that is a sequence number, it starts at
// the oldest change that it holds, and reports it in tooOld: the caller must
// say gone.
func (r *reader) dial(ctx context.Context, cursor string) (conn *websocket.Conn, tooOld bool, err error) {
	for {
		q := url.Values{"kinds": {"commit"}, "collections": {profileCollection}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		u := *r.streamOrigin
		u.Path = subscribePath
		u.RawQuery = q.Encode()
		dctx, cancel := context.WithTimeout(ctx, callTimeout)
		c, resp, err := websocket.Dial(dctx, u.String(), &websocket.DialOptions{HTTPClient: r.dialer})
		cancel()
		if err == nil {
			stateStatus(ctx, resp.StatusCode)
			return c, tooOld, nil
		}
		if resp != nil && resp.StatusCode == http.StatusBadRequest && cursor != "" && cursor != strconv.Itoa(firstTime) {
			var e struct{ Error string }
			if body, _ := io.ReadAll(resp.Body); json.Unmarshal(body, &e) == nil && e.Error == "CursorTooOld" {
				cursor, tooOld = strconv.Itoa(firstTime), true
				continue
			}
		}
		stateErrorType(ctx, errUpstream)
		if resp != nil {
			stateStatus(ctx, resp.StatusCode)
			return nil, false, service.Errorf(service.Unavailable, "Jetstream answered with the status %d", resp.StatusCode)
		}
		return nil, false, service.Errorf(service.Unavailable, "Jetstream did not answer")
	}
}

// frame is what the reader of the connection hands over.
type frame struct {
	data []byte
	err  error
}

// changes serves Changes.
func (r *reader) changes(w http.ResponseWriter, req *http.Request) {
	ctx := req.Context()
	scope, err := service.Scope(ctx)
	if err != nil {
		service.WriteError(w, err)
		return
	}
	cursor, err := cursorOf(req.Body)
	if err != nil {
		service.WriteError(w, err)
		return
	}
	release, bound := r.streams.admit(scope.String(), maxStreams, maxStreamsPerRealm)
	if release == nil {
		stateErrorType(ctx, errBound)
		service.WriteError(w, service.Errorf(service.Unavailable, "the service has reached its bound of %s", bound))
		return
	}
	defer release()
	conn, owedGone, err := r.dial(ctx, cursor)
	if err != nil {
		service.WriteError(w, err)
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(maxMessage)
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	rc := http.NewResponseController(w)
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	// A record is as it came, with <, > and & as they were.
	enc.SetEscapeHTML(false)
	write := func(l line) error {
		buf.Reset()
		if err := enc.Encode(l); err != nil {
			return err
		}
		if _, err := w.Write(buf.Bytes()); err != nil {
			return err
		}
		return rc.Flush()
	}
	if rc.Flush() != nil {
		return
	}

	// The stream ends when sctx does: the caller went, or the reader of the
	// connection found a failure, which is the cause.
	sctx, end := context.WithCancelCause(ctx)
	var done sync.WaitGroup
	defer done.Wait()
	defer end(nil)
	msgs := make(chan frame)
	var reading atomic.Bool
	var last, got atomic.Int64
	last.Store(time.Now().UnixNano())
	done.Add(2)
	// The reader holds one message, and hands it over when the loop below has
	// written the one before. A caller that reads slowly so slows the read of
	// Jetstream.
	go func() {
		defer done.Done()
		for {
			last.Store(time.Now().UnixNano())
			reading.Store(true)
			_, data, err := conn.Read(sctx)
			reading.Store(false)
			got.Add(1)
			select {
			case msgs <- frame{data, err}:
			case <-sctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	// The pinger tells a connection that died with no word. Only the Read of
	// the reader answers a ping, so it pings when the reader waits for a
	// message, and counts a failure only when the reader waited all the time.
	go func() {
		defer done.Done()
		after := r.timing.idle
		for {
			select {
			case <-sctx.Done():
				return
			case <-time.After(after):
			}
			after = r.timing.idle
			if !reading.Load() {
				continue
			}
			if since := time.Since(time.Unix(0, last.Load())); since < r.timing.idle {
				after = r.timing.idle - since
				continue
			}
			before := got.Load()
			pctx, cancel := context.WithTimeout(sctx, r.timing.pong)
			err := conn.Ping(pctx)
			cancel()
			switch {
			case err == nil:
				last.Store(time.Now().UnixNano())
			case sctx.Err() != nil:
				return
			case reading.Load() && got.Load() == before:
				end(errNoPong)
				return
			}
		}
	}()

	fail := func(code, message string) {
		write(line{Error: &lineError{Code: code, Message: message}})
	}
	alive := time.NewTimer(r.timing.alive)
	defer alive.Stop()
	for {
		var out []line
		var stop *lineError
		select {
		case <-sctx.Done():
			if ctx.Err() == nil {
				stateErrorType(ctx, errUpstream)
				fail(service.Unavailable, "Jetstream did not answer a ping, so the connection is taken as dead: call again with the last cursor")
			}
			return
		case <-service.Stopping(ctx):
			fail(service.Unavailable, "the service is stopping: call again with the last cursor")
			return
		case <-alive.C:
			out = []line{{}}
		case f := <-msgs:
			if f.err != nil {
				if ctx.Err() == nil {
					stateErrorType(ctx, errUpstream)
					fail(service.Unavailable, brokenMessage(f.err))
				}
				return
			}
			out, stop, owedGone = lineOf(f.data, owedGone)
		}
		if stop != nil {
			if stop.Code == service.Unavailable {
				stateErrorType(ctx, errUpstream)
			}
			out = append(out, line{Error: stop})
		}
		for _, l := range out {
			if write(l) != nil {
				return
			}
		}
		if stop != nil {
			return
		}
		if len(out) > 0 {
			alive.Reset(r.timing.alive)
		}
	}
}

var errNoPong = errors.New("no pong")

// brokenMessage says why the connection to Jetstream ended.
func brokenMessage(err error) string {
	if errors.Is(err, websocket.ErrMessageTooBig) {
		return fmt.Sprintf("a message of Jetstream is above %d bytes: call again with the last cursor", maxMessage)
	}
	return "the connection to Jetstream broke: call again with the last cursor"
}

// lineOf turns a message of Jetstream into the lines of the answer. stop is
// not nil when the answer ends with it. owedGone is true while the caller
// must still get a gone before a change.
func lineOf(data []byte, owedGone bool) (out []line, stop *lineError, stillOwed bool) {
	var e event
	if json.Unmarshal(data, &e) != nil {
		return nil, &lineError{service.Unavailable, "a message of Jetstream is not JSON: call again with the last cursor"}, owedGone
	}
	switch {
	case e.Type == "error":
		return nil, &lineError{service.Unavailable, fmt.Sprintf("Jetstream sent the error %q: %q. Call again with the last cursor", e.Error, e.Message)}, owedGone
	case e.Payload == nil:
		return nil, nil, owedGone
	case e.Payload.Seq == nil:
		switch e.Payload.Name {
		case "OutdatedCursor":
			return []line{{Gone: true}}, nil, false
		case "FutureCursor":
			return nil, &lineError{service.InvalidArgument, "the cursor is above the newest change that Jetstream holds, and the stream does not start at the present in its place"}, owedGone
		}
		return nil, nil, owedGone
	}
	p := e.Payload
	switch p.Operation {
	case "create", "update", "delete":
	default:
		return nil, nil, owedGone
	}
	if owedGone {
		out = append(out, line{Gone: true})
	}
	return append(out, line{
		Change: &change{DID: p.DID, Operation: p.Operation, Time: p.Time, Record: p.Record},
		Cursor: strconv.FormatInt(*p.Seq+1, 10),
	}), nil, false
}

const changesDescription = "Gives each change of a public profile, as it comes, until the caller ends the call. " +
	"The profiles are the records of the collection app.bsky.actor.profile that Bluesky's Jetstream (github.com/bluesky-social/jetstream) sends; about one change comes in a second on the whole network. " +
	"Each call is one connection to Jetstream, and the cursor is Jetstream's own: the service keeps no log and no cursor, and Jetstream holds about 36 hours of changes. " +
	"The body is a JSON object with one member, cursor, which may be absent: the text of the cursor of a line of an earlier answer, from 1 to 999999999999999 as digits. With no cursor, the answer starts at the present. " +
	"The answer is a stream of JSON objects, one to a line, with the content type application/x-ndjson, and the service sends each line at once. A line has at most 2 MiB. " +
	"A line with the member change is one change: change has did, the account; operation, create, update or delete; time, when Jetstream saw it, in RFC 3339; and record, the profile's record as it came, which a delete does not have. cursor continues after this line: a call with it does not give this change again. A caller that saves the cursor of each line it has dealt with loses no change. " +
	"A line with the member gone, which is true, says that Jetstream no longer holds the changes after the caller's cursor, so the caller lost some. The answer then goes on from the oldest change that Jetstream holds, and the line comes before every change of that answer. It may have no cursor. " +
	"An empty object each minute, when nothing else came, says that the call lives. " +
	"A line with the member error ends the answer: it is an error in the form of every service, with code and message. It comes when the connection to Jetstream breaks, when Jetstream sends an error or a message above 2 MiB, when Jetstream does not answer a ping in 10 seconds, and when the cursor is above the newest change that Jetstream holds (invalid_argument). The service does not connect again by itself: the caller calls again with the cursor of its last line. " +
	"A caller that reads slowly slows the read of Jetstream, and a caller that is too slow for Jetstream gets an error line. " +
	"At most 16 calls run at once, and 4 for one realm path: a call above a bound gets unavailable, and the message names the bound. " +
	"Errors before the first line, as a JSON object with a status: invalid_argument when the body is not an object with a cursor of that form, and unavailable when Jetstream does not answer, answers with a status other than 101, or when a bound is reached. " +
	"A client uses the endpoint through tooling that reads NDJSON."
