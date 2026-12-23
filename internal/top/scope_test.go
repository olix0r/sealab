package top

import (
	"context"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"

	"tangled.org/olix0r.net/sealab/internal/rex"
	"tangled.org/olix0r.net/sealab/internal/rex/rextest"
)

// scopedHost is foldHost with calls of a path that the lists no longer hold.
func scopedHost() *host {
	h := foldHost()
	h.usage.Rows = append(h.usage.Rows, row("/gone/task", "big", 1, 1, 1, 0, 0, "2026-12-14T11:58:30Z"))
	return h
}

func scopedScreen(t *testing.T, h *host, realm string, opts ...Option) tcell.SimulationScreen {
	t.Helper()
	sim, _ := screen(t, serveHost(t, h), append(opts, WithRealm(realm))...)
	return sim
}

// With a realm, the line of the realm stands in the place of the line /, first and
// in sight, with the sums of what is below it, and below it is what is below
// the realm: no the line /, no other realm, and no line removed.
func TestTopAtARealmHasItsLineInThePlaceOfTotal(t *testing.T) {
	sim := scopedScreen(t, scopedHost(), "rrrr0001")
	line := wait(t, sim, "team/ ", "10 ")
	wait(t, sim, "tttt0001 lead")
	wait(t, sim, "tttt0005   kid1")
	wait(t, sim, "sub")
	splitSub(t, sim)
	if rows := text(sim); rowOf(t, sim, "team/ ") != rowOf(t, sim, "NAME")+1 {
		t.Errorf("the line of the realm is not under the head:\n%s", strings.Join(rows, "\n"))
	}
	for _, gone := range []string{rootRow, "idle", "removed"} {
		screenLacks(t, sim, gone)
	}
	if !strings.Contains(line, "2 models") {
		t.Errorf("the line of the realm lacks its sums: %q", line)
	}
}

// A realm below another has its whole name on its line.
func TestTopAtARealmBelowAnotherHasItsWholeName(t *testing.T) {
	sim := scopedScreen(t, scopedHost(), "rrrr0002")
	wait(t, sim, "team/sub/ ", "0:00:00", "8.0 MiB")
	wait(t, sim, "tttt0003 worker")
	screenLacks(t, sim, "tttt0001")
}

// The line of the realm does not fold, and Enter on it opens the view of that
// realm.
func TestTheLineOfTheRealmDoesNotFoldAndOpensItsView(t *testing.T) {
	h := scopedHost()
	s := rextest.New(t, "")
	socket := serveHost(t, h)
	sim, _ := screen(t, socket, WithRealm("rrrr0001"), WithRex(stubRex(t, s, socket)))
	wait(t, sim, "tttt0001 lead")
	clickOn(t, sim, "team/ ")
	selected(t, sim, "team/ ")
	key(sim, tcell.KeyLeft, 0)
	key(sim, tcell.KeyLeft, 0)
	wait(t, sim, "tttt0001 lead")
	screenLacks(t, sim, "team +")
	key(sim, tcell.KeyEnter, 0)
	callsAre(t, s, openView(socket, "below", ownBlock, rex.View{Kind: rex.Realm, ID: "rrrr0001"}))
}

// When the realm is removed while the view runs, the last picture stays and
// the line of status says so.
func TestTopKeepsItsLastPictureWhenTheRealmIsRemoved(t *testing.T) {
	h := scopedHost()
	sim := scopedScreen(t, h, "rrrr0001")
	wait(t, sim, "tttt0001 lead")
	h.mu.Lock()
	h.realms = `{"realms":[{"id":"rrrr0003","name":"idle"}]}`
	h.tasks = `{"tasks":[]}`
	h.mu.Unlock()
	wantBar(t, sim, 140, topKeysText, "removed")
	wait(t, sim, "tttt0001 lead")
	wait(t, sim, "team/ ")
}

// sealab top with no realm still has the line / and the line removed.
func TestTopWithNoRealmKeepsTotalAndRemoved(t *testing.T) {
	sim, _ := screen(t, serveHost(t, scopedHost()))
	wait(t, sim, rootRow)
	wait(t, sim, "removed")
}

// The tree at 44 columns and 18 rows, at 30 columns, and at 5 rows keeps its
// head, its first line and its status, with the line / or with the line of a realm.
func TestTheTreeInSmallPanes(t *testing.T) {
	for _, size := range [][2]int{{44, 18}, {30, 30}, {140, 5}} {
		for _, realm := range []string{"", "rrrr0001"} {
			sim, _ := sizedTop(t, serveHost(t, scopedHost()), size[0], size[1], realm)
			wait(t, sim, "NAME")
			wait(t, sim, "q Quit")
			if realm == "" {
				// The narrow panes have no column ID.
				waitFor(t, "the line /", func() bool {
					s := strings.Join(text(sim), "\n")
					return strings.Contains(s, rootRow) || strings.Contains(s, "║/  ")
				})
			} else {
				wait(t, sim, "team")
			}
			for _, l := range text(sim) {
				if w := len([]rune(l)); w > size[0] {
					t.Errorf("at %dx%d a line of %d characters: %q", size[0], size[1], w, l)
				}
			}
		}
	}
}

// sizedTop runs the tree on a screen of width by height, from a realm or from
// the host.
func sizedTop(t *testing.T, socket string, width, height int, realm string) (tcell.SimulationScreen, <-chan error) {
	t.Helper()
	sim := initialized(width, height)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		var opts []Option
		if realm != "" {
			opts = append(opts, WithRealm(realm))
		}
		done <- Run(ctx, socket, sim, opts...)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return sim, done
}
