package top

import (
	"regexp"
	"strings"
	"testing"
)

// The tree has the id of a line in the column ID and the name alone in the
// column NAME, after the indentation: the name of a realm, the label of a task,
// the name of a daemon. A task with no label has an empty NAME. the line / has no id.
func TestTheTreeShowsTheIdAndTheNameInTheirOwnColumns(t *testing.T) {
	h := teamHost()
	h.tasks = `{"tasks":[
	 {"id":"tttt0001","realm":"team","label":"lead","state":"running"},
	 {"id":"tttt0002","realm":"team","state":"running"}],
	 "daemons":[{"id":"dddd0001","name":"bot","realm":"team","state":"stopped"}]}`
	sim, _ := screen(t, serveHost(t, h))
	wait(t, sim, "ID", "NAME", "STATE")
	for _, c := range []struct{ re, what string }{
		{`^\S*\s*rrrr0001 team/\s`, "a realm"},
		{`^\S*\s*rrrr0002   sub/\s`, "a realm below a realm"},
		{`^\S*\s*tttt0001   lead\s+run`, "a task with a label"},
		{`^\S*\s*tttt0002\s+run`, "a task with no label"},
		{`^\S*\s*dddd0001   &bot\s+stop\s+-\s`, "a daemon"},
		{`^\S*\s*/\s`, "/"},
	} {
		re := regexp.MustCompile(c.re)
		waitFor(t, c.what+" matches "+c.re, func() bool {
			for _, l := range text(sim) {
				if re.MatchString(strings.TrimLeft(l, "│ ")) {
					return true
				}
			}
			return false
		})
	}
	for _, l := range text(sim) {
		if strings.Contains(l, "tttt0002 ") && strings.Contains(l, "tttt0002 -") {
			t.Errorf("a task with no label shows a dash: %q", l)
		}
	}
}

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
