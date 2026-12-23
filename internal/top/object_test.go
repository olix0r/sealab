package top

import (
	"strings"
	"sync"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/rex"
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

// The upper part of a realm names each realm below it, by its name within the
// realm, and a realm that only starts with the same letters is none of them.
func TestTheViewOfARealmNamesTheRealmsBelowIt(t *testing.T) {
	h := teamHost()
	h.realmShow = teamRealm
	h.realms = `{"realms":[{"id":"rrrr0001","name":"team"},{"id":"rrrr0002","name":"team/work"},{"id":"rrrr0003","name":"teams"},{"id":"rrrr0004","name":"team/review"},{"id":"rrrr0005","name":"team/work/deep"}]}`
	sim, _ := viewScreen(t, serveHost(t, h), rex.View{Kind: rex.Realm, ID: "rrrr0001"})
	wait(t, sim, "below   review, work, work/deep ")
	h.mu.Lock()
	h.failList = true
	h.mu.Unlock()
	wait(t, sim, "failed")
	wait(t, sim, "below   review, work, work/deep ")
	h.mu.Lock()
	h.failList, h.realms = false, `{"realms":[{"id":"rrrr0001","name":"team"}]}`
	h.mu.Unlock()
	waitFor(t, "no line for the realms below", func() bool {
		return !strings.Contains(strings.Join(text(sim), "\n"), "below ")
	})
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

// A removed realm and a removed task show the fact removed, and keep their keys.
func TestTheLineOfStatusOfARemovedSubjectSaysRemovedAndKeepsTheKeys(t *testing.T) {
	for _, tc := range []struct {
		name string
		view rex.View
		keys string
	}{
		{"realm", rex.View{Kind: rex.Realm, ID: "rrrr0001"}, realmKeysText},
		{"task", rex.View{Kind: rex.Task, ID: "tttt0001"}, taskKeysText},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := teamHost()
			h.realmShow = teamRealm
			h.show = running
			sim, _ := viewScreen(t, serveHost(t, h), tc.view)
			wait(t, sim, tc.keys)
			h.mu.Lock()
			h.realmShow = func(string) (int, string) { return 404, `{"code":"not_found","message":"gone"}` }
			h.show = func(string) (int, string) { return 404, `{"code":"not_found","message":"gone"}` }
			h.realms = `{"realms":[]}`
			h.tasks = `{"tasks":[]}`
			h.mu.Unlock()
			waitFor(t, "the fact removed", func() bool {
				r := lastRow(sim)
				return strings.HasPrefix(r, tc.keys) && strings.HasSuffix(r, "removed")
			})
		})
	}
}

// A failed read of Show takes the line, and a good read gives the keys back.
func TestAFailedReadOfShowTakesTheLineOfStatus(t *testing.T) {
	h := teamHost()
	h.show = func(string) (int, string) { return 500, `{"code":"internal","message":"no way"}` }
	sim, _ := viewScreen(t, serveHost(t, h), rex.View{Kind: rex.Task, ID: "tttt0001"})
	waitFor(t, "the read failed in the line", func() bool {
		r := lastRow(sim)
		return strings.HasPrefix(r, "read failed: ") && !strings.Contains(r, "Quit")
	})
	h.mu.Lock()
	h.show = running
	h.mu.Unlock()
	waitFor(t, "the keys", func() bool { return strings.HasPrefix(lastRow(sim), taskKeysText) })
}
