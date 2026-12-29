package cli

import (
	"slices"
	"strings"
	"testing"
)

// A realm holds devices by words, and a task that gives words, one --device
// for each, has the host's devices. realm show, task show, daemon list and
// daemon show name them, and none of them for a task with none.
func TestARealmATaskAndADaemonShowTheirDevices(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "bind", "--device", "gpu=nvidia.com/gpu=0")
	h.must(t, "realm", "new", "team", "--bind", "/sys/service", "--image", "runs", "--bind", "/sealab.realm", "--device", "gpu")
	h.must(t, "realm", "bind", "--device", "two=nvidia.com/gpu=1")
	h.must(t, "realm", "bind", "team", "--device", "two")
	plain := h.task(t, "team")
	id := strings.TrimSpace(h.must(t, "task", "run", "--detach", "--realm", "team", "--device", "two", "--device", "gpu", "runs"))
	if got, want := h.runner.starts[1].Devices, []string{"nvidia.com/gpu=1", "nvidia.com/gpu=0"}; h.runner.starts[0].Devices != nil || !slices.Equal(got, want) {
		t.Errorf("the start has the devices %q, want %q", got, want)
	}
	table := []string{`DEVICE +SOURCE`, `gpu +nvidia\.com/gpu=0`, `two +nvidia\.com/gpu=1`}
	wantLines(t, "realm show", h.must(t, "realm", "show", "team"), append(table,
		`TASK +LABEL +IMAGE +DEVICES +STATE +STATUS`, id+` +- +runs +two, gpu +running +-`, plain+` +- +runs +- +running +-`)...)
	_, own, _ := h.in(id, "realm", "show")
	wantLines(t, "realm show in the task", own, table...)
	wantLines(t, "task show", h.must(t, "task", "show", id), `devices +two, gpu`)
	if out := h.must(t, "task", "show", plain); strings.Contains(out, "devices") {
		t.Errorf("task show of a task with no device prints\n%s", out)
	}
	wantLines(t, "daemon new", h.must(t, "daemon", "new", "live", "--realm", "team", "--device", "gpu", "runs"), `devices +gpu`)
	h.must(t, "daemon", "new", "calm", "--realm", "team", "runs")
	wantLines(t, "daemon list", h.must(t, "daemon", "list"), `DAEMON +ID +REALM +IMAGE +NETWORK +DEVICES +STATE +STARTS +LAST +CRON +SERVE`,
		`calm +[a-z0-9]{8} +team +runs +- +- .*`, `live +[a-z0-9]{8} +team +runs +- +gpu .*`)
	if code, _, errb := h.sealab("realm", "new", "x", "--device", "=nvidia.com/gpu=0"); code != 2 || !strings.Contains(errb, "--device") {
		t.Errorf("--device with no word: exit %d, %q", code, errb)
	}
}
