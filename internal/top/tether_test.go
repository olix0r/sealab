package top

import (
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
)

// tetherRealm is the answer of Show for a realm with two tethers, a network and
// no other thing.
func tetherRealm(id string) (int, string) {
	return 200, `{"id":"` + id + `","name":"team","networks":[{"network":"inet","source":"pasta"}],
	"tethers":[{"name":"/providers/anthropic","text":"out tls to api.anthropic.com:443"},{"name":"/providers/openai","text":"out tls to api.openai.com:443"}]}`
}

// The part holds of the view of a realm has a section tethers after networks,
// with a line for each tether, and Enter on a line opens nothing.
func TestTheViewOfARealmListsItsTethers(t *testing.T) {
	sim := holdScreen(t, tetherRealm, 80, 30)
	wait(t, sim, "tethers    2  /providers/anthropic, /providers/openai")
	nextRow(t, sim, "networks   1", "tethers    2")
	nextRow(t, sim, "tethers    2", "devices    0")
	key(sim, tcell.KeyTab, 0)
	presses(sim, tcell.KeyDown, 5)
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "  /providers/anthropic  out tls to api.anthropic.com:443")
	wait(t, sim, "  /providers/openai     out tls to api.openai.com:443")
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "  /providers/openai     out tls to api.openai.com:443")
	screenLacks(t, sim, " service ")
}

// nextRow says that the row below the one that holds x holds y.
func nextRow(t *testing.T, sim tcell.SimulationScreen, x, y string) {
	t.Helper()
	waitFor(t, y+" below "+x, func() bool {
		rows := text(sim)
		for i, l := range rows[:len(rows)-1] {
			if strings.Contains(l, x) {
				return strings.Contains(rows[i+1], y)
			}
		}
		return false
	})
}
