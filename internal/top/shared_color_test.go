package top

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// sharedHost has realms that each share their line: lab with a task, whose
// label has the form of a tag, and bot, jev and old with a daemon that waits
// after a run that ended, one that failed and one that stopped.
func sharedHost() *host {
	next := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
	daemon := func(id, name, realm, state, last string) string {
		return `{"id":"` + id + `","name":"` + name + `","realm":"` + realm + `","state":"` + state + `","last_state":"` + last + `","next_at":"` + next + `"}`
	}
	return &host{
		realms: `{"realms":[{"id":"rrrr0001","name":"lab"},{"id":"rrrr0002","name":"bot"},{"id":"rrrr0003","name":"jev"},{"id":"rrrr0004","name":"old"}]}`,
		tasks: `{"tasks":[{"id":"tttt0001","realm":"lab","label":"[red]x","state":"running"}],"daemons":[` +
			daemon("dddd0001", "simhorse", "bot", "waiting", "exited") + `,` +
			daemon("dddd0002", "jev", "jev", "waiting", "failed") + `,` +
			daemon("dddd0003", "gone", "old", "stopped", "") + `]}`,
	}
}

// On a shared line the realm's part has the color of a realm, and the mark
// and what follows it have the style that they have on a line of their own.
func TestTheHalvesOfASharedLineHaveTheirColors(t *testing.T) {
	sim, _ := screen(t, serveHost(t, sharedHost()))
	// The last line is the selected one until the selection moves.
	clickOn(t, sim, rootRow)
	for _, c := range []struct {
		row, realm, rest string
		color            int
		dim              bool
	}{
		// The label of the task reads as no tag.
		{"lab#[red]x", "lab", "#[red]x", plain, false},
		{"bot&simhorse", "bot", "&simhorse", plain, false},
		{"jev&", "jev", "&", red, false},
		{"old&gone", "old", "&gone", plain, true},
	} {
		wait(t, sim, c.row)
		wantLook(t, sim, c.row, c.realm, blue, 0, dim|rev)
		attr, none := dim, rev
		if !c.dim {
			attr, none = 0, dim|rev
		}
		wantLook(t, sim, c.row, c.rest, c.color, attr, none)
	}
	// The selected line is in one style.
	clickOn(t, sim, "jev&")
	selected(t, sim, "jev&")
	wantLook(t, sim, "jev&", "jev", plain, rev, dim)
	wantLook(t, sim, "jev&", "&", plain, rev, dim)
}

// The tags of a shared name take no cell: the column of the name is as wide
// as the widest name, and a cut name ends in "…" in the style of its half.
func TestASharedNameKeepsItsWidthAndItsCut(t *testing.T) {
	h := sharedHost()
	sim, _ := screen(t, serveHost(t, h))
	wait(t, sim, "old&gone", "stop")
	head := wait(t, sim, "NAME", "STATE")
	// The widest name is bot&simhorse, of 12 cells.
	between := head[strings.Index(head, "NAME"):strings.Index(head, "STATE")]
	if got := utf8.RuneCountInString(between); got != 13 {
		t.Errorf("STATE stands %d cells after NAME, want 13: %q", got, head)
	}
	h.mu.Lock()
	h.tasks = strings.Replace(h.tasks, "[red]x", strings.Repeat("y", 60), 1)
	h.mu.Unlock()
	cut := "lab#" + strings.Repeat("y", maxTreeName-len("lab#")-1) + "…"
	wait(t, sim, cut)
	clickOn(t, sim, rootRow)
	wantLook(t, sim, cut, "lab", blue, 0, dim|rev)
	wantLook(t, sim, cut, "#y", plain, 0, dim|rev)
	wantLook(t, sim, cut, "…", plain, 0, dim|rev)
}
