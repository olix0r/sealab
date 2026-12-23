package bsky

import (
	"context"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"tangled.org/olix0r.net/sealab/internal/service"
)

// The length of a wait that the network asks for: defaultWait when Retry-After is
// absent or cannot be read, and at most maxWait.
const (
	defaultWait = 60 * time.Second
	maxWait     = 15 * time.Minute
)

// wait is the time until which the service makes no call to one server. One
// wait serves every endpoint and every realm, because the service is one
// client of the network.
type wait struct {
	mu    sync.Mutex
	until time.Time
}

// left returns the time that remains of the wait at now.
func (w *wait) left(now time.Time) time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	return max(w.until.Sub(now), 0)
}

// extend ends the wait at now+d, unless it ends later already, and reports
// whether that moved the end.
func (w *wait) extend(now time.Time, d time.Duration) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if end := now.Add(d); end.After(w.until) {
		w.until = end
		return true
	}
	return false
}

// retryAfter returns the wait that the headers of an answer of status 429, or
// of 503, ask for, and whether they ask for one. A 429 always asks: with no
// Retry-After, or with one that is neither a number of seconds nor a date, it
// asks for defaultWait. A 503 asks only with a Retry-After.
func retryAfter(status int, h http.Header, now time.Time) (time.Duration, bool) {
	v := h.Get("Retry-After")
	if status != http.StatusTooManyRequests && (status != http.StatusServiceUnavailable || v == "") {
		return 0, false
	}
	d := defaultWait
	if n, err := strconv.ParseUint(v, 10, 63); err == nil {
		d = time.Duration(min(n, uint64(maxWait/time.Second))) * time.Second
	} else if t, err := http.ParseTime(v); err == nil {
		d = min(t.Sub(now), maxWait)
	}
	return max(d, 0), true
}

// waitError is the refusal of a call during a wait.
func (r *reader) waitError(ctx context.Context, who string, left time.Duration) error {
	stateErrorType(ctx, errUpstream)
	return service.Errorf(service.Unavailable, "%s asked the service to wait, and it makes no call to %s for about %d seconds more", r.net.name, who, int(math.Ceil(left.Seconds())))
}

// refusal returns the error of a call that the wait w refuses, or nil.
func (r *reader) refusal(ctx context.Context, w *wait, who string) error {
	if left := w.left(r.clock()); left > 0 {
		return r.waitError(ctx, who, left)
	}
	return nil
}

// asked starts the wait w when the answer of the server who asks for one, and
// returns the error that the call that got the answer gives, or nil. A wait of
// no length is no wait.
func (r *reader) asked(ctx context.Context, w *wait, who string, resp *http.Response) error {
	now := r.clock()
	d, ok := retryAfter(resp.StatusCode, resp.Header, now)
	if !ok || d == 0 {
		return nil
	}
	if w.extend(now, d) {
		r.log.LogAttrs(ctx, slog.LevelInfo, "the service waits before its next call", slog.String("to", who), slog.Int("seconds", int(d/time.Second)))
	}
	return r.waitError(ctx, who, w.left(now))
}
