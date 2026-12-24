package find

import "testing"

// A list of a realm's services gives each name as a path, so today's name with
// "/" first is today's name.
func TestTodayReadsTodaysNameAsAPath(t *testing.T) {
	for _, name := range []string{"sealab.realm", "/sealab.realm", "/sys/realm"} {
		if got := Today(name); got != "sealab.realm" {
			t.Errorf("Today(%q) is %q, want sealab.realm", name, got)
		}
	}
}
