package bsky

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"tangled.org/olix0r.net/sealab/internal/service"
)

const (
	// maxWaitSeconds is the longest that WaitNotifications holds a call.
	maxWaitSeconds = 60
	// maxWaiters bounds the calls of WaitNotifications at once.
	maxWaiters = 32
	// pollEvery is the least time between two polls: 60 of them in 5 minutes.
	// Bluesky documents a bound of 3000 requests in 5 minutes for an address.
	pollEvery = 5 * time.Second
	// pollAfterFailure is the time from a poll that failed to the next one. It
	// is below maxWaitSeconds, so that a call of that length sees a poll.
	pollAfterFailure = 30 * time.Second
	// watchedPage is how many notifications a poll reads. A notification can
	// come in below a newer one, so the first alone does not tell each change.
	watchedPage = 50
)

type waitNotificationsInput struct {
	Cursor         string `json:"cursor,omitempty" jsonschema:"The cursor of the last answer, copied. Absent at the first call, which then answers as soon as the service knows the list."`
	TimeoutSeconds int    `json:"timeout_seconds" jsonschema:"How long to hold the call while nothing changes, in whole seconds, from 1 to 60."`
}

type waitNotificationsAnswer struct {
	Changed bool   `json:"changed" jsonschema:"Whether the newest notifications are others than at the cursor of the call. False: the time passed, or the service stops."`
	Cursor  string `json:"cursor" jsonschema:"The cursor for the next call. It is opaque. It is the cursor of the call when the time passed before the service knew the list, and then empty when the call had none."`
}

// watch tells the calls that wait when the account's list of notifications
// changes. One goroutine polls the server for all of them, and it ends when
// nobody waits.
//
// A cursor is a digest of the list, so watch keeps nothing for a caller, and a
// cursor of an earlier process of the service serves.
type watch struct {
	// poll reads the list and returns its digest, which is not empty. Nothing
	// cancels a poll when its waiters go: it can hold a sign-in or a refresh,
	// and to cut one leaves the session without tokens for signInHold.
	poll func() (string, error)

	mu      sync.Mutex
	waiters int
	running bool          // whether the goroutine lives
	next    time.Time     // the earliest time of the next poll
	digest  string        // of the last poll of the goroutine that did not fail; empty before
	err     error         // of the last poll of the goroutine
	polled  chan struct{} // closes at the end of the next poll
}

func newWatch(poll func() (string, error)) *watch {
	return &watch{poll: poll, polled: make(chan struct{})}
}

// wait answers when the digest is not cursor, when d passed, or when the
// service stops. It gives the error of a poll that failed while it waited, and
// at its time the error of the last poll: it then cannot say that nothing
// changed.
func (w *watch) wait(ctx context.Context, cursor string, d time.Duration) (waitNotificationsAnswer, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.waiters >= maxWaiters {
		stateErrorType(ctx, errBound)
		return waitNotificationsAnswer{}, service.Errorf(service.Unavailable, "%d calls wait already, and the service holds no more", maxWaiters)
	}
	w.waiters++
	defer func() { w.waiters-- }()
	timer := time.NewTimer(d)
	defer timer.Stop()
	for {
		if w.digest != "" && w.digest != cursor {
			return waitNotificationsAnswer{Changed: true, Cursor: w.digest}, nil
		}
		if !w.running {
			w.running = true
			go w.run()
		}
		polled, over := w.polled, false
		w.mu.Unlock()
		select {
		case <-polled:
		case <-timer.C:
			over = true
		case <-service.Stopping(ctx):
			w.mu.Lock()
			return waitNotificationsAnswer{Cursor: cursor}, nil
		case <-ctx.Done():
			w.mu.Lock()
			return waitNotificationsAnswer{}, ctx.Err()
		}
		w.mu.Lock()
		if w.err != nil {
			return waitNotificationsAnswer{}, w.err
		}
		if over {
			return waitNotificationsAnswer{Changed: w.digest != "" && w.digest != cursor, Cursor: cmp.Or(w.digest, cursor)}, nil
		}
	}
}

// run polls while a call waits.
func (w *watch) run() {
	w.mu.Lock()
	defer w.mu.Unlock()
	for w.waiters > 0 {
		if left := time.Until(w.next); left > 0 {
			w.mu.Unlock()
			time.Sleep(left)
			w.mu.Lock()
			continue // the waiters may have gone
		}
		w.next = time.Now().Add(pollEvery)
		w.mu.Unlock()
		digest, err := w.poll()
		w.mu.Lock()
		if w.err = err; err == nil {
			w.digest = digest
		} else {
			w.next = time.Now().Add(pollAfterFailure)
		}
		close(w.polled)
		w.polled = make(chan struct{})
	}
	// After a time with no poll, what the last one gave says nothing of now.
	w.running, w.digest, w.err = false, "", nil
}

// pollError is the error of a poll, with the facts of its request, which each
// call that gets the error states as its own.
type pollError struct {
	error
	facts *service.Facts
}

func (e pollError) Unwrap() error { return e.error }

// pollNotifications reads the first page of the account's notifications and
// returns its digest.
func pollNotifications(sess *Session, n Network) (string, error) {
	ctx := service.WithFacts(context.Background())
	digest, err := digestNotifications(ctx, sess, n)
	if err != nil {
		return "", pollError{err, service.FactsOf(ctx)}
	}
	return digest, nil
}

func digestNotifications(ctx context.Context, sess *Session, n Network) (string, error) {
	status, body, err := sess.Query(ctx, n.id(notificationsQuery), url.Values{"limit": {strconv.Itoa(watchedPage)}}, n.proxy)
	if err != nil {
		return "", err
	}
	a, err := answerOf(ctx, "the server", status, body, nil)
	if err != nil {
		return "", err
	}
	var page struct {
		Notifications []struct {
			URI string `json:"uri"`
		} `json:"notifications"`
	}
	if json.Unmarshal(a.raw, &page) != nil || page.Notifications == nil {
		return "", service.Errorf(service.Internal, "the server's answer has no list of notifications")
	}
	uris := make([]string, len(page.Notifications))
	for i, x := range page.Notifications {
		if x.URI == "" {
			return "", service.Errorf(service.Internal, "a notification of the server's answer has no uri")
		}
		uris[i] = x.URI
	}
	// A read mark or another order is no change.
	slices.Sort(uris)
	sum := sha256.Sum256([]byte(strings.Join(uris, "\n")))
	return hex.EncodeToString(sum[:16]), nil
}

// waitEndpoint returns the endpoint WaitNotifications.
func waitEndpoint(sess *Session, n Network) service.Endpoint {
	w := newWatch(func() (string, error) { return pollNotifications(sess, n) })
	return service.Endpoint{
		Name:        "WaitNotifications",
		Description: "Waits until the account's newest notifications change, for at most timeout_seconds, which is at most 60, and answers with no notification: a caller then reads them with Notifications. It takes the cursor of the last answer, and not one of Notifications. Call it first with no cursor, read Notifications, and call it again with the cursor that it gave: then no notification is missed, also across a restart of the service. An answer with changed false is no error: call again. A notification that goes away is a change too. The service asks the server every " + strconv.Itoa(int(pollEvery/time.Second)) + " seconds while at least one call waits, once for all of them. A client's own timeout must be longer than timeout_seconds. Errors: invalid_argument for a body that does not fit the input, or a timeout_seconds out of its range; unavailable when " + strconv.Itoa(maxWaiters) + " calls wait already; and those of Notifications, when the service could not read the list.",
		Examples: []service.Example{{
			Input:  `{"cursor":"9f86d081884c7d659a2feaa0c55ad015","timeout_seconds":60}`,
			Output: `{"changed":true,"cursor":"60303ae22b998861bce3b28f33eec1be"}`,
		}},
		Call: service.Typed(func(ctx context.Context, in waitNotificationsInput) (waitNotificationsAnswer, error) {
			if in.TimeoutSeconds < 1 || in.TimeoutSeconds > maxWaitSeconds {
				return waitNotificationsAnswer{}, service.Errorf(service.InvalidArgument, "timeout_seconds is %d, and it must be from 1 to %d", in.TimeoutSeconds, maxWaitSeconds)
			}
			if sess == nil {
				return waitNotificationsAnswer{}, service.Errorf(service.Unavailable, "the service has no session")
			}
			a, err := w.wait(ctx, in.Cursor, time.Duration(in.TimeoutSeconds)*time.Second)
			if e, ok := err.(pollError); ok {
				service.FactsOf(ctx).AddAll(e.facts)
				err = e.error
			}
			return a, err
		}),
	}
}
