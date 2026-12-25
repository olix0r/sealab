package cli

import (
	"strings"
	"testing"
)

// The guide and the helps state the limits of what they describe.
func TestTheGuideAndTheHelpsStateTheLimits(t *testing.T) {
	_, team, _ := run("skill", "team")
	for _, c := range []struct{ name, text, want string }{
		{"skill team", team, "is a server, whose realm holds SERVED, a label; the earlier `_` or dot form is still read. - A server calls"},
		{"skill team", team, "`--bind` in `realm new` and `realm bind REALM` then lends SERVICE below."},
		{"realm show", realmShowHelp, "a path that starts at the root, or in a task at the task's own realm, and"},
		{"--json", commonOptions[0].text, "each verb of view takes it with --open or alone, but view output and top with --open only;"},
		{"top", topViewHelp, "label or a state, by the word daemon or cron, and a daemon whose task starts or runs by the id of that task"},
		{"top", topViewHelp, `The line "removed" sums the calls of removed paths with no listed realm above them.`},
	} {
		if !strings.Contains(strings.Join(strings.Fields(c.text), " "), c.want) {
			t.Errorf("%s does not say %q", c.name, c.want)
		}
	}
}
