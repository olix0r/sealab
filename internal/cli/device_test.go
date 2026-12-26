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
	h.must(t, "realm", "new", "team", "--image", "runs", "--bind", "sealab.realm", "--device", "gpu")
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

// The helps and the guide say how a realm holds a device, how a task takes it,
// and what such a task can write.
func TestTheHelpsAndTheGuideSayWhatADeviceIs(t *testing.T) {
	_, core, _ := run("skill")
	_, task, _ := run("skill", "task")
	_, realm, _ := run("skill", "realm")
	for _, c := range []struct{ name, text, want string }{
		{"realm new", realmNewHelp, "--device WORD[=SOURCE]"},
		{"realm new", realmNewHelp, "sealab realm new team --network inet --device gpu"},
		{"realm new", realmNewHelp, "No limit bounds the memory of a device."},
		{"realm show", realmShowHelp, "images, networks, devices, volumes and environment"},
		{"realm show", realmShowHelp, "images, its networks, its devices, its volumes"},
		{"realm bind", realmBindHelp, "--device WORD[=SOURCE]"},
		{"realm bind", realmBindHelp, "sealab realm bind --device gpu=nvidia.com/gpu=0"},
		{"realm bind", realmBindHelp, "For the root, SOURCE is a CDI name, VENDOR/CLASS=NAME, or the path /dev/kvm, and no other path"},
		{"realm bind", realmBindHelp, "A change that adds names, images, networks, devices, attributes and tethers is taken at any time, but for a name above or below another one of the realm."},
		{"task run", taskRunHelp, "  --device WORD "},
		{"task run", taskRunHelp, "a read-only root unless --device names a device other than /dev/kvm"},
		{"task show", taskShowHelp, "realm, image, network, devices, state"},
		{"daemon new", daemonNewHelp, "  --device WORD "},
		{"daemon list", daemonListHelp, "DEVICES"},
		{"top", topViewHelp, "the networks, the tethers and\nthe devices of a line"},
		{"the guide", core, "Only a device other than /dev/kvm makes its root writable"},
		{"the guide", core, "volumes, images, networks, devices, and each service"},
		{"the task topic", task, "`--network WORD` gives a task one network of its realm, in place of its tethers, and each `--device WORD` a device."},
		{"the realm topic", realm, "`--image WORD=SOURCE`, `--network WORD=SOURCE` and `--device WORD=SOURCE` give a realm below a word of its parent's."},
	} {
		if !strings.Contains(unbroken(c.text), unbroken(c.want)) {
			t.Errorf("%s does not say %q", c.name, c.want)
		}
	}
}
