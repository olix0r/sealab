package top

import (
	"sync"
	"testing"
	"time"

	"sealab/internal/rex"
)

// teamRealm is the answer of Show for the realm team.
func teamRealm(id string) (int, string) {
	return 200, `{"id":"` + id + `","name":"team","memory_max":2147483648,"processes_max":64,"cpu_max":2000,"memory_bytes":26214400,"cpu_usec":3000000}`
}

// A realm that is removed keeps what the view shows. The view says so, and
// reads Show of the realm no more.
func TestTheViewOfARemovedRealmKeepsWhatItShowsAndSaysSo(t *testing.T) {
	h := teamHost()
	var mu sync.Mutex
	gone, shows := false, 0
	h.realmShow = func(id string) (int, string) {
		mu.Lock()
		defer mu.Unlock()
		shows++
		if gone {
			return 404, `{"code":"not_found","message":"no realm"}`
		}
		return teamRealm(id)
	}
	sim, _ := viewScreen(t, serveHost(t, h), rex.View{Kind: rex.Realm, ID: "rrrr0001"})
	wait(t, sim, "limits", "memory 2.0 GiB")
	mu.Lock()
	gone = true
	mu.Unlock()
	wait(t, sim, "removed", "the realm is removed")
	wait(t, sim, "limits", "memory 2.0 GiB")
	mu.Lock()
	n := shows
	mu.Unlock()
	time.Sleep(5 * pollEvery)
	mu.Lock()
	defer mu.Unlock()
	if shows != n {
		t.Errorf("the view read Show %d more times after not_found", shows-n)
	}
}

// A removal and a read that failed come first after the id, on the one line.
func TestASmallViewSaysARemovalAndAFailureFirst(t *testing.T) {
	h := teamHost()
	h.show = func(id string) (int, string) { return 500, `{"code":"internal","message":"no way"}` }
	sim, _ := sizedView(t, serveHost(t, h), rex.View{Kind: rex.Task, ID: "tttt0001"}, 140, 12)
	wait(t, sim, "tttt0001", "read failed: ")
	h.mu.Lock()
	h.show = func(id string) (int, string) { return 404, `{"code":"not_found","message":"no task"}` }
	h.mu.Unlock()
	wait(t, sim, "tttt0001", "removed")
}
