package runner

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/service"
)

// The host's source of a device is a CDI name, VENDOR/CLASS=NAME. podman reads
// any other value of --device as a path of the host.
func TestOnlyACDINameIsADevice(t *testing.T) {
	for _, s := range []string{"nvidia.com/gpu=0", "nvidia.com/gpu=all", "nvidia.com/gpu=0:1", "nvidia.com/gpu=GPU-1a2b", "a/b=c", "vendor.example/my-class_1=x.y"} {
		if !ValidDevice(s) {
			t.Errorf("%q is refused", s)
		}
	}
	for _, s := range []string{
		"", "/dev/sda", "/dev/sda:/dev/x:rwm", "dev/sda", "/dev/gpu=0", "nvidia.com/gpu", "nvidia.com/gpu=", "nvidia.com/=0", "/gpu=0", "gpu=0",
		"nvidia.com/a/gpu=0", "nvidia.com/gpu=0=1", "nvidia.com/gpu=0,nvidia.com/gpu=1", "nvidia.com/gpu=/dev/sda", "nvidia.com/gpu=0:", "nvidia.com/gpu=-0",
		"../dev/x=0", "--privileged", "-a/b=c", "nvidia.com/gpu=0 ", "nvidia.com/gpu=0\n", "nvidia.com/gpü=0",
	} {
		if ValidDevice(s) {
			t.Errorf("%q is taken", s)
		}
	}
}

// A start with devices has each of them, a writable root and the tmpfs that
// --read-only-tmpfs mounts, and each other argument of a start with none.
func TestAStartWithADeviceChangesTheRootAndAddsTheDevicesAlone(t *testing.T) {
	dir := func(a string) bool { return strings.HasPrefix(a, "--volume=") }
	want := slices.DeleteFunc(startArgv(t, ""), dir)
	i := slices.Index(want, "--read-only")
	if i < 0 || want[i+1] != "--read-only-tmpfs=true" {
		t.Fatalf("a start with no device has the command %q", want)
	}
	want = slices.Replace(want, i, i+2, "--tmpfs=/tmp", "--tmpfs=/var/tmp", "--tmpfs=/run", "--device=nvidia.com/gpu=1", "--device=nvidia.com/gpu=0")
	if got := slices.DeleteFunc(startArgv(t, `,"devices":["nvidia.com/gpu=1","nvidia.com/gpu=0"]`), dir); !slices.Equal(got, want) {
		t.Fatalf("command\n got %q\nwant %q", got, want)
	}
}

// The Runner checks each source itself, whatever its caller checked.
func TestStartRefusesADeviceThatIsNoCDIName(t *testing.T) {
	h, f, _ := newRunner(t, "a")
	w := call(t, h, "/sealab.runner.Write/Start", `{"id":"a","image":"localhost/i","devices":["nvidia.com/gpu=0","/dev/sda"]}`, nil)
	var e service.Error
	json.Unmarshal(w.Body.Bytes(), &e)
	if e.Code != service.InvalidArgument || !strings.Contains(e.Message, `"/dev/sda" is no device of a task: `+DeviceRule) {
		t.Errorf("answer %d %s, want invalid_argument with the rule", w.Code, w.Body.String())
	}
	if len(f.order) != 0 {
		t.Errorf("units were made: %v", f.order)
	}
}
