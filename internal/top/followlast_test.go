package top

import (
	"reflect"
	"testing"

	"github.com/gdamore/tcell/v2"
)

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
