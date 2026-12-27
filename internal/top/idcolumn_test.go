package top

import (
	"testing"
)

// The filter finds a realm by its id, a task by its id and its label, and a
// line by the word daemon.
func TestTheFilterFindsALineByItsIdItsNameOrItsLabel(t *testing.T) {
	s := &snapshot{realms: []realm{{ID: "rrrr0001", Name: "team"}, {ID: "rrrr0002", Name: "idle"}}, tasks: []task{
		{ID: "dddd0001", Realm: "team", Label: "bot", State: "stopped", daemon: true},
		{ID: "tttt0001", Realm: "team", Label: "lead", State: "running"},
		{ID: "tttt0002", Realm: "idle", State: "running"},
		{ID: "dddd0002", Realm: "idle", State: "waiting", daemon: true, of: daemon{Cron: "0 3 1 * *"}},
	}}
	for text, want := range map[string]string{
		"rrrr0002": "idle /",
		"tttt0001": "team tttt0001 /",
		"lead":     "team tttt0001 /",
		"daemon":   "idle dddd0002 team dddd0001 /",
		"cron":     "idle dddd0002 /",
		// A text with a mark finds the names as the tree writes them.
		"idle/":     "idle /",
		"&bot":      "team dddd0001 /",
		"team&bot":  "team dddd0001 /",
		"team#lead": "team tttt0001 /",
		"idle#":     "idle tttt0002 /",
		"idle":      "idle /",
	} {
		if got := names(filtered(s.lines(nil), text)); got != want {
			t.Errorf("the filter %q keeps %q, want %q", text, got, want)
		}
	}
}
