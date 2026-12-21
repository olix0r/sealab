package top

import (
	"strings"
	"testing"
)

// deviceHost is netHost with devices too: in the realm team, for the daemon,
// and for a task with no network.
func deviceHost() *host {
	h := netHost()
	h.realms = strings.Replace(h.realms, `"name":"team",`, `"name":"team","devices":[{"device":"gpu","source":"nvidia.com/gpu=0"}],`, 1)
	h.tasks = strings.Replace(h.tasks, `"label":"off",`, `"label":"off","devices":["gpu","npu"],`, 1)
	h.tasks = strings.Replace(h.tasks, `"name":"bot",`, `"name":"bot","devices":["gpu"],`, 1)
	return h
}

// The mark of a device stands after the state, and after the marks of a daemon
// and of a network. The cell of the state holds all three.
func TestTheTreeMarksWhatHasADevice(t *testing.T) {
	sim, _ := topScreen(t, serveHost(t, deviceHost()), 140)
	wait(t, sim, "tttt0002   off", "run ▣")
	wait(t, sim, "dddd0001   bot", "stop ↻⇄▣")
	wait(t, sim, "rrrr0001 team", "- ⇄▣")
	for _, l := range text(sim) {
		if (strings.Contains(l, "tttt0001   on") || strings.Contains(l, "rrrr0002 calm")) && strings.Contains(l, "▣") {
			t.Errorf("a line with no device has the mark: %q", l)
		}
	}
	if got := cell(stateOf(line{mark: "◷⇄▣", stateText: "never"}), maxTreeState); got != "never ◷⇄▣" {
		t.Errorf("the cell is %q", got)
	}
}

// The key i names the devices after the network.
func TestTheDetailNamesTheDevices(t *testing.T) {
	for line, want := range map[string]string{
		"rrrr0001 team":  "networks db, inet; devices gpu",
		"tttt0002   off": "running, devices gpu, npu",
		"dddd0001   bot": "stopped, network inet, devices gpu",
	} {
		sim, _ := topScreen(t, serveHost(t, deviceHost()), 140)
		wait(t, sim, line)
		clickOn(t, sim, line)
		rune_(sim, 'i')
		wait(t, sim, want)
	}
}

// The view of a task names its devices, and that of a task with none has no
// such row.
func TestTheViewOfATaskNamesItsDevices(t *testing.T) {
	for _, devices := range [][]string{nil, {"gpu", "npu"}} {
		var got []string
		for _, r := range (&taskShow{Image: "i", State: "running", Devices: devices}).head("tttt0001").rows {
			if r[0] == "devices" {
				got = append(got, r[1])
			}
		}
		if strings.Join(got, "|") != strings.Join(devices, ", ") {
			t.Errorf("devices %q: the rows are %q", devices, got)
		}
	}
}
