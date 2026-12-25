package linker

import (
	"context"
	"errors"
	"net/http"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// relayStopGrace is the part of the grace of a stop that a relayed answer has.
// The Linker cannot tell from the form of a call whether its answer has an end
// of its own. A call that ends by itself is most often short, and gets its
// whole answer within this. One that is still open then is cut.
const relayStopGrace = time.Second

// errStopCut is the cause of the end of a context that the stop of the server
// ended.
var errStopCut = errors.New("the Linker stops")

// endAtStop returns a context that also ends, with the cause errStopCut, grace
// after the server of ctx's request begins to stop, and then calls cut when it
// is not nil. The caller calls done before it returns: no call of cut runs
// after done. A context of no server of service.ServeUnix never begins to stop.
func endAtStop(ctx context.Context, grace time.Duration, cut func()) (ended context.Context, done func()) {
	stopping := service.Stopping(ctx)
	ended, cancel := context.WithCancelCause(ctx)
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		select {
		case <-stopping:
		case <-ended.Done():
			return
		}
		select {
		case <-time.After(grace):
		case <-ended.Done():
			return
		}
		cancel(errStopCut)
		if cut != nil {
			cut()
		}
	}()
	return ended, func() {
		cancel(nil)
		<-exited
	}
}

// cutAtStop is endAtStop for a call whose answer the Linker passes on to w: at
// the end it also sets w a write deadline in the past. That ends a write that
// blocks, as for a caller that reads nothing. It also keeps an answer that the
// handler writes after it from the caller, such as the unavailable for a
// service that has not answered: the caller sees the answer cut.
func cutAtStop(w http.ResponseWriter, r *http.Request, grace time.Duration) (*http.Request, func()) {
	ctx, done := endAtStop(r.Context(), grace, func() {
		http.NewResponseController(w).SetWriteDeadline(time.Now())
	})
	return r.WithContext(ctx), done
}

// cutByStop reports whether the stop of the server ended ctx.
func cutByStop(ctx context.Context) bool { return context.Cause(ctx) == errStopCut }
