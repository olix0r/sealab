package cli

import (
	"strings"
	"testing"
)

// The lookup of a service of the system (point 9 of the forms) reads GET of its
// path. A path that is a set states no protocol, so the command calls the
// service by today's name, and a listing that gives paths holds that name.
func TestPoint9TheLookupCallsTodaysNameWhereTheSystemsPathIsASet(t *testing.T) {
	h := newTestHost(t)
	h.serve(t, "team.anthropic", "anthropic.com/messages/v1")
	h.must(t, "realm", "new", "team", "--bind", "sealab.task", "--bind", "/sys/task/extra=team.anthropic", "--image", "runs")
	id := h.task(t, "team")
	code, out, errb := h.in(id, "service", "describe", "/sys/task", "--json")
	if code != 0 || !strings.Contains(out, `"entries"`) {
		t.Fatalf("describe of the set: exit %d, stdout %q, stderr %q", code, out, errb)
	}
	if code, out, errb = h.in(id, "task", "list"); code != 0 {
		t.Errorf("task list beside a set at /sys/task: exit %d, stdout %q, stderr %q", code, out, errb)
	}
	// A realm with the set and without the service gets the refusal that names
	// what it lacks, also for the name written as a path.
	h.must(t, "realm", "new", "bare", "--bind", "/sys/task/extra=team.anthropic", "--image", "runs")
	bare := h.task(t, "bare")
	code, out, errb = h.in(bare, "task", "list")
	wantRefusal(t, "task list with no sealab.task", code, out, errb, 1, "not_found: realm bare does not hold sealab.task", "")
}

// --bind takes a path on each side (point 1 of the forms), and a refusal names
// the source that is missing and no other.
func TestPoint1BindTakesAPathOnEachSide(t *testing.T) {
	h := newTestHost(t)
	h.serve(t, "team.anthropic", "anthropic.com/messages/v1")
	h.must(t, "realm", "new", "team", "--image", "runs")
	h.must(t, "realm", "new", "team/kid", "--image", "runs")
	h.must(t, "daemon", "new", "inbox", "--realm", "team/kid", "--serve", "inbox", "runs")
	out := h.must(t, "realm", "new", "user", "--bind", "/model/anthropic=/team.anthropic", "--bind", "/mail=./team/kid/inbox")
	wantLines(t, "realm new", out, `/mail +\S+ +/team/kid/inbox`, `/model/anthropic +anthropic\.com/messages/v1 +/team\.anthropic`)
	out = h.must(t, "realm", "bind", "team", "--bind", "/y/z=./kid/inbox")
	wantLines(t, "realm bind", out, `/y/z +\S+ +\./kid/inbox`)
	code, out, errb := h.sealab("realm", "new", "other", "--bind", "/a=/team.anthropic", "--bind", "/b=/team.nosuch")
	if code != 1 || out != "" || !strings.Contains(errb, "the host holds no name /team.nosuch to bind;") {
		t.Errorf("a source that the host does not hold: exit %d, stdout %q, stderr %q", code, out, errb)
	}
}
