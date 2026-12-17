//go:build cgo

package label

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/coder/websocket"
)

func withFirstSeq(n int64) func(*Config) { return func(c *Config) { c.FirstSeq = n } }

func TestTheFirstSeqFlagTakesAWholeNumberFromOneToTheMaximum(t *testing.T) {
	c := newCommandRig(t)
	for _, bad := range []string{"0", "-1", "x", "", "1.5", "+1", strconv.FormatInt(MaxFirstSeq+1, 10), "9223372036854775808"} {
		if code, msg := runOnce(c.with("--first-seq", bad)); code != 1 || !strings.Contains(msg, "first-seq") {
			t.Errorf("--first-seq %q: %d %q", bad, code, msg)
		}
	}
	if MaxFirstSeq != 1<<53-1<<32 {
		t.Errorf("the maximum is %d", int64(MaxFirstSeq))
	}
	stderr, stop := start(t, c.with("--first-seq", strconv.FormatInt(MaxFirstSeq, 10)), c.state, c.sock)
	if want := fmt.Sprintf("newest_seq=%d", int64(MaxFirstSeq)-1); !strings.Contains(stderr.String(), want) {
		t.Errorf("the start line lacks %s: %s", want, stderr)
	}
	if err := stop(); err != nil {
		t.Error(err)
	}
}

func TestAnEmptyLogWithAFirstNumberHasTheNewestNumberBelowIt(t *testing.T) {
	r := newRig(t, withFirstSeq(100))
	if n := r.newest(); n != 99 {
		t.Errorf("the newest number is %d, want 99", n)
	}
	r.change("Apply", subjectA, "spam")
	if n := r.newest(); n != 100 {
		t.Errorf("after the first entry the newest number is %d, want 100", n)
	}
	r.change("Apply", subjectB, "spam")
	if n := r.newest(); n != 101 {
		t.Errorf("the numbers after the first grow by one: %d, want 101", n)
	}
	if n := newRig(t, withFirstSeq(1)).newest(); n != 0 {
		t.Errorf("a first number of 1: the newest number is %d, want 0", n)
	}
}

func TestACursorAtMostBelowTheFirstNumberWaitsForTheFirstEntry(t *testing.T) {
	r := newRig(t, withFirstSeq(100))
	p := r.serve()
	zero, low, edge := p.dial("?cursor=0"), p.dial("?cursor=50"), p.dial("?cursor=99")
	future := p.dial("?cursor=100")
	if f := p.next(future); f.Op != -1 || f.Error != "FutureCursor" {
		t.Errorf("cursor 100 of an empty log: %+v", f)
	}
	r.change("Apply", subjectA, "spam")
	for name, c := range map[string]*websocket.Conn{"0": zero, "50": low, "99": edge} {
		if got := p.seqs(c, 1); !slices.Equal(got, []uint64{100}) {
			t.Errorf("cursor %s: %v, want [100]", name, got)
		}
	}
}

func TestALogWithEntriesGoesOnFromItsNewestEntryAndTheFlagChangesNothingInIt(t *testing.T) {
	r := newRig(t, withFirstSeq(100))
	r.change("Apply", subjectA, "spam")
	r.change("Apply", subjectB, "spam")
	// The flag stays over a restart, and another one changes nothing, also one above the newest number.
	for _, first := range []int64{100, 1, 0, 500} {
		r.mod = []func(*Config){withFirstSeq(first)}
		r.crash()
		if n := r.newest(); n != 101 {
			t.Fatalf("restart with first %d: the newest number is %d, want 101", first, n)
		}
	}
	p := r.serve()
	r.change("Apply", subjectC, "spam")
	if n := r.newest(); n != 102 {
		t.Errorf("the next number is %d, want 102", n)
	}
	// A cursor below the first entry gets the log from its first entry.
	c := p.dial("?cursor=5")
	if got := p.seqs(c, 3); !slices.Equal(got, []uint64{100, 101, 102}) {
		t.Errorf("cursor 5: %v", got)
	}
	// A cursor above the newest entry is a future cursor.
	if f := p.next(p.dial("?cursor=103")); f.Op != -1 || f.Error != "FutureCursor" {
		t.Errorf("cursor 103: %+v", f)
	}
}

func TestAnEmptyLogTakesTheFirstNumberOfEachStart(t *testing.T) {
	r := newRig(t, withFirstSeq(100))
	r.mod = []func(*Config){withFirstSeq(200)}
	r.crash()
	if n := r.newest(); n != 199 {
		t.Errorf("the newest number is %d, want 199", n)
	}
	r.mod = nil
	r.crash()
	if n := r.newest(); n != 0 {
		t.Errorf("without the flag the newest number is %d, want 0", n)
	}
	r.change("Apply", subjectA, "spam")
	if n := r.newest(); n != 1 {
		t.Errorf("the first number is %d, want 1", n)
	}
}
