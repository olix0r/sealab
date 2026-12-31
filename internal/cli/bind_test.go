package cli

import "testing"

// realm bind takes the options of realm new. A limit that it gives reaches the
// next task, and --exact makes the realm what realm new with the same options
// makes.
func TestBindTakesTheOptionsOfNewAndExact(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "new", "dev", "--bind", "/sealab.task", "--image", "runs")
	wantLines(t, "realm bind --cpus", h.must(t, "realm", "bind", "dev", "--cpus", "2"), `limits  memory 2G, processes 512, cpus 2, live -`)
	id := h.task(t, "dev")
	h.runner.mu.Lock()
	got := h.runner.starts[len(h.runner.starts)-1].CPUMax
	limits := h.runner.limits
	h.runner.mu.Unlock()
	if got != 2000 {
		t.Errorf("the next task got cpu_max %d, want 2000", got)
	}
	if len(limits) != 1 || limits[0].CPUMax != 2000 {
		t.Errorf("the Runner got the limits %+v", limits)
	}
	h.runner.end(id, 0, "")
	h.must(t, "task", "wait", id)
	h.must(t, "realm", "bind", "--image", "other=localhost/other:dev")
	out := h.must(t, "realm", "bind", "dev", "--exact", "--bind", "/sealab.realm", "--image", "other")
	wantLines(t, "realm bind --exact", out, `/sys/realm +sealab\.olix0r\.net/realm/v1 +/sys/realm`, `limits  memory 2G, processes 512, cpus -, live -`)
	wantAbsent(t, "realm bind --exact", out, `sealab.task`, `runs=localhost/runs:dev`)
	code, out, errb := h.sealab("realm", "bind", "dev")
	wantRefusal(t, "no option", code, out, errb, 2, `invalid_argument: "sealab realm bind" needs at least one option: --bind, --image, --network, --device, --tether, --volume, --env, --workdir, --sandbox, --memory, --processes, --cpus, --live or --exact`, "  sealab realm bind [options] [NAME]...\n")
}
