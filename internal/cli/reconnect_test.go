package cli

import (
	"testing"
	"time"
)

// startedID waits until the stand-in Runner has started n tasks, and returns
// the id of the last.
func startedID(t *testing.T, h *testHost, n int) string {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		h.runner.mu.Lock()
		got := len(h.runner.starts)
		var id string
		if got >= n {
			id = h.runner.starts[n-1].ID
		}
		h.runner.mu.Unlock()
		if id != "" {
			return id
		}
	}
	t.Fatal("no task started")
	return ""
}

func waitUntilCLI(t *testing.T, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !cond(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the condition did not come to hold")
		}
	}
}
