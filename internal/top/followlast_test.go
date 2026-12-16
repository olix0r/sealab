package top

import (
	"reflect"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"sealab/internal/rex"
)

// The stream of the view of a task, of a realm and of the host asks the
// newest lines that it holds, with no cursor.
func TestTheStreamOfAViewAsksTheLastLinesThatItHolds(t *testing.T) {
	for name, view := range map[string]rex.View{
		"task":  {Kind: rex.Task, ID: "tttt0001"},
		"realm": {Kind: rex.Realm, ID: "rrrr0001"},
		"host":  {Kind: rex.Host},
	} {
		t.Run(name, func(t *testing.T) {
			h := teamHost()
			h.show = running
			h.realmShow = teamRealm
			viewScreen(t, serveHost(t, h), view)
			waitFor(t, "a Follow", func() bool { return len(h.follows()) == 1 })
			if got := h.lasts(); !reflect.DeepEqual(got, []int{maxStream}) {
				t.Errorf("the stream asks last %v, want [%d]", got, maxStream)
			}
			if got := h.cursors(); !reflect.DeepEqual(got, []string{""}) {
				t.Errorf("the stream asks the cursors %q, want none", got)
			}
		})
	}
}

// A Follow that starts again after a cut goes on from its cursor, with no
// last. One that was cut before its first cursor asks last again.
func TestAFollowAfterACutAsksLastOnlyBeforeItsFirstCursor(t *testing.T) {
	old := retryFirst
	retryFirst = 50 * time.Millisecond
	t.Cleanup(func() { retryFirst = old })
	h := teamHost()
	sim, _ := viewScreen(t, serveHost(t, h), rex.View{Kind: rex.Host})
	wait(t, sim, "stream of TOTAL")
	h.feed <- exportLine("/rrrr0003/tttt0004", span("kept", 1, ""))
	wait(t, sim, "kept")
	h.mu.Lock()
	close(h.feed)
	h.mu.Unlock()
	waitFor(t, "a second Follow", func() bool { return len(h.lasts()) >= 2 })
	if got := h.lasts()[:2]; !reflect.DeepEqual(got, []int{maxStream, 0}) {
		t.Errorf("the calls ask last %v, want [%d 0]", got, maxStream)
	}
	if got := h.cursors()[:2]; !reflect.DeepEqual(got, []string{"", "c"}) {
		t.Errorf("the calls ask the cursors %q, want an empty one and c", got)
	}
}

func TestAFollowCutBeforeItsFirstCursorAsksLastAgain(t *testing.T) {
	old := retryFirst
	retryFirst = 50 * time.Millisecond
	t.Cleanup(func() { retryFirst = old })
	h := teamHost()
	close(h.feed)
	viewScreen(t, serveHost(t, h), rex.View{Kind: rex.Host})
	waitFor(t, "two Follows", func() bool { return len(h.lasts()) >= 2 })
	if got := h.lasts()[:2]; !reflect.DeepEqual(got, []int{maxStream, maxStream}) {
		t.Errorf("the calls ask last %v, want [%d %d]", got, maxStream, maxStream)
	}
}

// The view of a trace needs the attributes of each span of a task, and asks
// no last.
func TestTheViewOfATraceAsksNoLast(t *testing.T) {
	h := traceHost(driverTrace())
	sim, _ := traceScreen(t, serveHost(t, h), 140, 30, "")
	wait(t, sim, "sealab.task driver-earlyanswer")
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyRight, 0)
	waitFor(t, "a Follow", func() bool { return len(h.lasts()) > 0 })
	if got := h.lasts(); !reflect.DeepEqual(got, []int{0}) {
		t.Errorf("the view of a trace asks last %v, want none", got)
	}
}
