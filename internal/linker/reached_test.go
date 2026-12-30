package linker

import (
	"runtime"
	"sync"
	"sync/atomic"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/paths"
)

// reached keeps an answer only for the versions of the held sets that the
// answer is of. A Bind that lands while reached walks does not leave the
// answer of the version before under the version after: base decides from
// this answer whether a task acts on realms.
func TestReachedKeepsNoAnswerOfAVersionBefore(t *testing.T) {
	root := newHeldSet(map[string]paths.Bind{SystemRealm: ownBind(SystemRealm, SystemRealm)}, heldWords{}).of(RootRealm, nil)
	with := map[string]paths.Bind{TaskPath: lentBind(TaskPath, TaskPath)}
	h := newHeldSet(nil, heldWords{}).of("r", root)
	var stop atomic.Bool
	var readers sync.WaitGroup
	// Each reader yields after each call. A reader that does not yield holds
	// its processor until the scheduler preempts it, and on few processors
	// each yield of the loop below then waits for that. With one processor,
	// only a preemption puts a change inside a walk, so there the test can
	// pass with the fault that it is for.
	for range 4 {
		readers.Go(func() {
			for !stop.Load() {
				h.reached(TaskPath)
				runtime.Gosched()
			}
		})
	}
	defer readers.Wait()
	defer stop.Store(true)
	changes := 200000
	if testing.Short() {
		changes = 20000
	}
	for i := range changes {
		next, want := with, 1
		if i%2 == 1 {
			next, want = nil, 0
		}
		h.store(next, heldWords{})
		// A reader that walked the version before stores its answer after
		// the change, so the answer is read twice.
		for range 2 {
			if got := h.reached(TaskPath); len(got) != want {
				t.Fatalf("after change %d, reached gives %v, and the realm holds %d paths to the service", i, got, want)
			}
			runtime.Gosched()
		}
	}
}
