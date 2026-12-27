package runner

import (
	"context"
	"errors"
	"testing"
	"time"
)

// These tests drive the stops of Systemd against the stand-in bus.

const stemA = "sealab-realm-a"

func running(name string) listedUnit {
	return listedUnit{Name: name, Load: "loaded", Active: "active", Path: "/u", JobPath: "/"}
}

func ended(name string) listedUnit {
	return listedUnit{Name: name, Load: "loaded", Active: "inactive", Path: "/u", JobPath: "/"}
}

var stops = map[string]func(*Systemd, context.Context, string) error{
	"Stop":         (*Systemd).Stop,
	"StopServices": (*Systemd).StopServices,
}

// subscribedBus is a stand-in bus, which is also the bus at the address that a
// subscription connects to.
func subscribedBus(t *testing.T) (*wireBus, *Systemd) {
	t.Helper()
	b, s := newWireBus(t)
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+b.sock)
	return b, s
}

// stopping starts stop, and returns the channel of its result once it has
// asked for n stops and made its listings, and waits.
func stopping(t *testing.T, b *wireBus, n, lists int, stop func() error) <-chan error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- stop() }()
	waitUntil(t, func() bool {
		l, s, _ := b.seen()
		return s >= n && l >= lists
	})
	return done
}

func stillStops(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		t.Fatalf("the stop returned before the last unit was gone: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
}

func returns(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(2 * time.Second):
		t.Fatal("the stop did not return")
		return nil
	}
}

func TestAStopOfThreeTasksListsOnlyAfterAChangeAndEndsWithTheLastUnit(t *testing.T) {
	a, ab, abc := stemA+serviceSuffix, stemA+"-b"+serviceSuffix, stemA+"-b-c"+serviceSuffix
	slice := running(stemA + sliceSuffix)
	for name, c := range map[string]struct {
		lists int
		last  []listedUnit
	}{
		// Stop waits for the units to unload, and StopServices for their
		// ends alone.
		"Stop":         {2, nil},
		"StopServices": {3, []listedUnit{slice, ended(a), ended(ab), ended(abc)}},
	} {
		t.Run(name, func(t *testing.T) {
			b, s := subscribedBus(t)
			b.set(slice, running(a), running(ab), running(abc))
			n := 1
			if name == "StopServices" {
				n = 3
			}
			done := stopping(t, b, n, c.lists, func() error { return stops[name](s, t.Context(), stemA) })
			time.Sleep(200 * time.Millisecond)
			if lists, _, _ := b.seen(); lists != c.lists {
				t.Fatalf("%d listings with no change, want %d", lists, c.lists)
			}
			b.changes(a, slice, ended(a), running(ab), running(abc))
			waitUntil(t, func() bool { lists, _, _ := b.seen(); return lists == c.lists+1 })
			stillStops(t, done)
			b.changes(ab, slice, ended(a), ended(ab), running(abc))
			waitUntil(t, func() bool { lists, _, _ := b.seen(); return lists == c.lists+2 })
			stillStops(t, done)
			b.changes(abc, c.last...)
			if err := returns(t, done); err != nil {
				t.Fatal(err)
			}
			// The stop's own subscription ends with it.
			waitUntil(t, func() bool {
				b.mu.Lock()
				defer b.mu.Unlock()
				return b.closed == 1
			})
		})
	}
}

// A stop uses the subscription of a Watch that reports its units, and makes
// none of its own. With no such subscription, also when it ends during the
// stop, the stop subscribes.
func TestAStopHearsAWatchThatReportsItsUnitsAndElseSubscribes(t *testing.T) {
	a := stemA + serviceSuffix
	slice := running(stemA + sliceSuffix)
	for name, c := range map[string]struct {
		owns bool
		// breaks says that the watch ends during the stop.
		breaks bool
		want   int
	}{
		"the watch reports the units":  {owns: true, want: 1},
		"the watch reports others":     {owns: false, want: 2},
		"the watch ends during a stop": {owns: true, breaks: true, want: 2},
	} {
		t.Run(name, func(t *testing.T) {
			b, s := subscribedBus(t)
			b.set(slice, running(a))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			sub, err := s.Watch(ctx, func(string) bool { return c.owns })
			if err != nil {
				t.Fatal(err)
			}
			go func() {
				for range sub.Changes {
				}
			}()
			done := stopping(t, b, 1, 3, func() error { return s.StopServices(t.Context(), stemA) })
			if c.breaks {
				cancel()
				waitUntil(t, func() bool { _, _, n := b.seen(); return n == 2 })
			}
			// A change of another realm's unit makes no listing due,
			// also when the watch reports it.
			if c.owns && !c.breaks {
				b.changes(stemA+"z"+serviceSuffix, slice, running(a))
				stillStops(t, done)
				if lists, _, _ := b.seen(); lists != 3 {
					t.Fatalf("%d listings after another realm's change, want 3", lists)
				}
			}
			b.changes(a, slice, ended(a))
			if err := returns(t, done); err != nil {
				t.Fatal(err)
			}
			if _, _, n := b.seen(); n != c.want {
				t.Fatalf("%d subscriptions, want %d", n, c.want)
			}
		})
	}
}

func TestAStopWhoseContextEndsWhileItWaitsSaysThatTheServicesDidNotStop(t *testing.T) {
	b, s := subscribedBus(t)
	b.set(running(stemA+sliceSuffix), running(stemA+serviceSuffix))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := stopping(t, b, 1, 3, func() error { return s.StopServices(ctx, stemA) })
	cancel()
	err := returns(t, done)
	want := "the services of " + stemA + sliceSuffix + " did not stop: context canceled"
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrNotStopped) || err.Error() != want {
		t.Fatalf("got %v, want %q", err, want)
	}
}

// The context can end while any call of a stop waits for its reply. The error
// names the stop, whichever call that is.
func TestAStopWhoseContextEndsAtAnyCallSaysThatTheServicesDidNotStop(t *testing.T) {
	const list, stop, subscribe = "ListUnitsByPatterns", "StopUnit", "Subscribe"
	for name, c := range map[string]struct {
		stop   string
		member string
		// n is the count of the listings or of the StopUnits at the call.
		n int
		// none says that systemd took no StopUnit.
		none bool
	}{
		"StopServices, the listing of the slice":      {"StopServices", list, 1, true},
		"StopServices, the listing of the services":   {"StopServices", list, 2, true},
		"StopServices, the first StopUnit":            {"StopServices", stop, 1, false},
		"StopServices, the subscription":              {"StopServices", subscribe, 0, false},
		"StopServices, a listing of the wait":         {"StopServices", list, 3, false},
		"StopServices, a StopUnit of the wait":        {"StopServices", stop, 2, false},
		"Stop, the listing of the slice":              {"Stop", list, 1, true},
		"Stop, the StopUnit of the slice, unanswered": {"Stop", stop, 1, false},
	} {
		t.Run(name, func(t *testing.T) {
			b, s := subscribedBus(t)
			b.set(running(stemA+sliceSuffix), running(stemA+serviceSuffix))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			// The reply waits for the end of the test, so that the call
			// sees the end of ctx and no reply.
			release := make(chan struct{})
			defer close(release)
			b.mu.Lock()
			b.before = func(member string) {
				lists, stops, _ := b.seen()
				if member != c.member || member == list && lists != c.n || member == stop && stops != c.n {
					return
				}
				cancel()
				<-release
			}
			b.mu.Unlock()
			done := make(chan error, 1)
			go func() { done <- stops[c.stop](s, ctx, stemA) }()
			err := returns(t, done)
			want := "the services of " + stemA + sliceSuffix + " did not stop: context canceled"
			if c.none {
				want = ErrNotStopped.Error() + ": " + want
			}
			if !errors.Is(err, context.Canceled) || errors.Is(err, ErrNotStopped) != c.none || err.Error() != want {
				t.Fatalf("got %v, want %q", err, want)
			}
		})
	}
}

// A realm with no unit has nothing to wait for: the stop lists twice, and
// subscribes to nothing.
func TestAStopOfARealmWithNoUnitReturnsAtOnce(t *testing.T) {
	b, s := subscribedBus(t)
	b.set(running(stemA + sliceSuffix))
	if err := s.StopServices(t.Context(), stemA); err != nil {
		t.Fatal(err)
	}
	if lists, _, n := b.seen(); lists != 2 || n != 0 {
		t.Fatalf("%d listings and %d subscriptions, want 2 and 0", lists, n)
	}
}

// The signal of a change that a listing does not show can come before the
// reply of that listing. The stop lists again.
func TestAChangeDuringAListingOfAStopIsNotLost(t *testing.T) {
	b, s := subscribedBus(t)
	a := stemA + serviceSuffix
	slice := running(stemA + sliceSuffix)
	b.set(slice, running(a))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	sub, err := s.Watch(ctx, func(string) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for range sub.Changes {
		}
	}()
	done := make(chan error, 1)
	// The third listing is the first that the stop waits after.
	before := func(member string) {
		if lists, _, _ := b.seen(); member == "ListUnitsByPatterns" && lists == 3 {
			b.changes(a, slice, ended(a))
			time.Sleep(50 * time.Millisecond)
		}
	}
	b.mu.Lock()
	b.before = before
	b.mu.Unlock()
	go func() { done <- s.StopServices(t.Context(), stemA) }()
	if err := returns(t, done); err != nil {
		t.Fatal(err)
	}
}

// A reader of Changes that is behind, as the Runner is while it pauses after a
// listing that failed, holds no wake of a stop.
func TestAStopHearsAChangeWhileTheReaderOfTheWatchIsBehind(t *testing.T) {
	b, s := subscribedBus(t)
	a := stemA + serviceSuffix
	slice := running(stemA + sliceSuffix)
	b.set(slice, running(a))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	sub, err := s.Watch(ctx, func(string) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	for range 2 * changeBuffer {
		b.changes("sealab-realm-z"+serviceSuffix, slice, running(a))
	}
	done := stopping(t, b, 1, 3, func() error { return s.StopServices(t.Context(), stemA) })
	b.changes(a, slice, ended(a))
	if err := returns(t, done); err != nil {
		t.Fatal(err)
	}
	// Every change is there for the reader.
	for range 2*changeBuffer + 1 {
		select {
		case <-sub.Changes:
		case <-time.After(2 * time.Second):
			t.Fatal("a change is gone")
		}
	}
}
