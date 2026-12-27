package top

import (
	"slices"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
)

// wantCells waits until the line of name has the cells want right after its
// name: the state, the image and the network.
func wantCells(t *testing.T, sim tcell.SimulationScreen, name string, want ...string) {
	t.Helper()
	waitFor(t, name+" with the cells "+strings.Join(want, " "), func() bool {
		for _, l := range text(sim) {
			if _, rest, ok := strings.Cut(l, name); ok {
				got := strings.Fields(rest)
				return len(got) >= len(want) && slices.Equal(got[:len(want)], want)
			}
		}
		return false
	})
}
