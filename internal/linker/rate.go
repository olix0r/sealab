package linker

import (
	"context"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// The bound on the calls of the tasks of one realm together, as
// docs/realm-contract.md, "The caps", says: a bucket that holds callBurst
// turns, is full at first, and gains one each callEvery. Each call takes one.
const (
	callBurst = 10000
	callEvery = time.Millisecond
)

// turns is the bucket of one realm. It has locks of its own, so that a call
// waits for no lock that a call of another realm takes.
type turns struct {
	burst int
	every time.Duration
	clock clock
	// head holds a value while one of the calls that wait is the next to
	// take a turn. The others wait to send on it, in the order that they came.
	head chan struct{}

	mu sync.Mutex
	// full is the time at which the bucket is full again.
	full time.Time
	// waiting counts the calls that wait. While there is one, no call takes a
	// turn past them: the newest calls would take each turn as it comes.
	waiting int
}

// take takes a turn when the bucket holds one and no call waits, and reports
// whether it did.
func (t *turns) take() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.waiting == 0 && t.untilLocked() == 0
}

// untilLocked takes a turn and returns 0, or returns the time until the bucket
// holds one. The caller holds t.mu.
func (t *turns) untilLocked() time.Duration {
	now := t.clock.Now()
	if t.full.Before(now) {
		t.full = now
	}
	if d := t.full.Sub(now) - time.Duration(t.burst-1)*t.every; d > 0 {
		return d
	}
	t.full = t.full.Add(t.every)
	return 0
}

// wait takes a turn for the call of ctx on s, and waits until there is one. It
// reports false, with no turn taken, when the client of the call goes away
// first.
func (t *turns) wait(ctx context.Context, s *stillConn) bool {
	if t.take() {
		return true
	}
	t.count(1)
	defer t.count(-1)
	select {
	case t.head <- struct{}{}:
	case <-ctx.Done():
		return false
	}
	defer func() { <-t.head }()
	for ctx.Err() == nil && !s.hungUp() {
		t.mu.Lock()
		d := t.untilLocked()
		t.mu.Unlock()
		if d == 0 {
			return true
		}
		passed, stop := t.clock.After(d)
		select {
		case <-passed:
		case <-ctx.Done():
			stop()
		}
	}
	return false
}

func (t *turns) count(n int) {
	t.mu.Lock()
	t.waiting += n
	t.mu.Unlock()
}

// hungUp reports whether the client has closed the connection. The context of a
// call does not tell this on HTTP/1.1 while the body of the call is unread:
// Go's server watches for the end of the connection only after the body.
func (s *stillConn) hungUp() bool {
	c, ok := s.Conn.(syscall.Conn)
	if !ok {
		return false
	}
	raw, err := c.SyscallConn()
	if err != nil {
		return false
	}
	hung := false
	raw.Control(func(fd uintptr) {
		// POLLHUP says that both directions are shut. A client that
		// shut its writes alone still reads an answer.
		p := []unix.PollFd{{Fd: int32(fd)}}
		n, err := unix.Poll(p, 0)
		hung = err == nil && n == 1 && p[0].Revents&unix.POLLHUP != 0
	})
	return hung
}

// newTurns returns a full bucket with the figures of l.
func (l *Linker) newTurns() *turns {
	return &turns{burst: l.callBurst, every: l.callEvery, clock: l.clock, head: make(chan struct{}, 1)}
}

// turnsOfLocked returns the bucket of the calls of the task c: that of the
// realm that c is in, which each task of the realm has. The caller holds l.mu.
func (l *Linker) turnsOfLocked(c *child) *turns {
	for !c.isRealm() && c.parent != nil {
		c = c.parent
	}
	if c.turns == nil {
		c.turns = l.newTurns()
	}
	return c.turns
}
