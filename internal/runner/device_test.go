package runner

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// The host's source of a device is a CDI name, VENDOR/CLASS=NAME, or the path
// /dev/kvm. podman reads any other value that is no CDI name as a path of the
// host.
func TestOnlyACDINameOrDevKVMIsADevice(t *testing.T) {
	for _, s := range []string{"/dev/kvm", "nvidia.com/gpu=0", "nvidia.com/gpu=all", "nvidia.com/gpu=0:1", "nvidia.com/gpu=GPU-1a2b", "a/b=c", "vendor.example/my-class_1=x.y"} {
		if !ValidDevice(s) {
			t.Errorf("%q is refused", s)
		}
	}
	for _, s := range []string{
		"", "/dev/sda", "/dev/sda:/dev/x:rwm", "dev/sda", "/dev/gpu=0", "nvidia.com/gpu", "nvidia.com/gpu=", "nvidia.com/=0", "/gpu=0", "gpu=0",
		"nvidia.com/a/gpu=0", "nvidia.com/gpu=0=1", "nvidia.com/gpu=0,nvidia.com/gpu=1", "nvidia.com/gpu=/dev/sda", "nvidia.com/gpu=0:", "nvidia.com/gpu=-0",
		"/dev/kvm/", "/dev//kvm", "//dev/kvm", "/dev/./kvm", "/dev/../dev/kvm", "/dev/kvm:/dev/x", "/dev/kvm:rwm", "/dev/kvm ", "/dev/kvm\n", "dev/kvm", "/dev/KVM", "/dev/kvm0",
		"../dev/x=0", "--privileged", "-a/b=c", "nvidia.com/gpu=0 ", "nvidia.com/gpu=0\n", "nvidia.com/gpü=0",
	} {
		if ValidDevice(s) {
			t.Errorf("%q is taken", s)
		}
	}
}

// A start with CDI devices has each of them, a writable root and the tmpfs that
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
func TestStartRefusesADeviceThatItDoesNotTake(t *testing.T) {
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

// checked is the head of the command of a start that checks /dev/kvm.
var checked = []string{"/bin/sh", "-c", deviceScript, "sh", "/dev/kvm"}

// A start has --group-add=keep-groups and the check of the device when its
// devices hold /dev/kvm, each once. Nothing else of a start gives them.
func TestAStartKeepsTheGroupsForDevKVMAlone(t *testing.T) {
	const text = `"/dev/kvm","--device=/dev/kvm","--group-add=keep-groups","--group-add","keep-groups"`
	for name, c := range map[string]struct {
		members string
		keeps   bool
	}{
		"no device":    {"", false},
		"a CDI device": {`,"devices":["nvidia.com/gpu=0"]`, false},
		"/dev/kvm":     {`,"devices":["/dev/kvm"]`, true},
		"both":         {`,"devices":["nvidia.com/gpu=0","/dev/kvm"]`, true},
		"twice":        {`,"devices":["/dev/kvm","/dev/kvm"]`, true},
		"the text in the arguments and the environment": {`,"args":[` + text + `],"env":{"X":"--group-add=keep-groups /dev/kvm"}`, false},
		"the text in the working directory":             {`,"workdir":"/--group-add=keep-groups/dev/kvm"`, false},
		"the text in the image":                         {`,"image":"localhost/dev/kvm"`, false},
	} {
		t.Run(name, func(t *testing.T) {
			members := c.members
			if !strings.Contains(members, `"image"`) {
				members = `,"image":"localhost/i"` + members
			}
			got := startArgvOf(t, members)
			if wrapped := len(got) > len(checked) && slices.Equal(got[:len(checked)], checked); wrapped != c.keeps {
				t.Errorf("the check of the device: %v, want %v, in %q", wrapped, c.keeps, got)
			}
			i := slices.Index(got, "--")
			if c.keeps {
				// The script of the check has no element "--".
				got, i = got[len(checked):], slices.Index(got[len(checked):], "--")
			}
			var options []string
			for _, a := range got[:i] {
				if strings.HasPrefix(a, "--group-add") {
					options = append(options, a)
				}
			}
			var want []string
			if c.keeps {
				want = []string{"--group-add=keep-groups"}
			}
			if !slices.Equal(options, want) {
				t.Errorf("the options of groups are %q, want %q", options, want)
			}
		})
	}
}

// A start whose only device is /dev/kvm has the read-only root of a start with
// none. Beside a CDI device, its root is that of a start with a CDI device.
func TestAStartWithDevKVMKeepsTheRootReadOnly(t *testing.T) {
	dir := func(a string) bool { return strings.HasPrefix(a, "--volume=") }
	argv := func(members string) []string { return slices.DeleteFunc(startArgv(t, members), dir) }
	want := argv("")
	i := slices.Index(want, "--read-only-tmpfs=true")
	if i < 0 {
		t.Fatalf("a start with no device has the command %q", want)
	}
	want = slices.Concat(checked, slices.Insert(want, i+1, "--device=/dev/kvm", "--group-add=keep-groups"))
	if got := argv(`,"devices":["/dev/kvm"]`); !slices.Equal(got, want) {
		t.Errorf("command\n got %q\nwant %q", got, want)
	}
	cdi := argv(`,"devices":["nvidia.com/gpu=0"]`)
	i = slices.Index(cdi, "--device=nvidia.com/gpu=0")
	want = slices.Concat(checked, slices.Insert(cdi, i, "--device=/dev/kvm"))
	want = slices.Insert(want, slices.Index(want, "--device=nvidia.com/gpu=0")+1, "--group-add=keep-groups")
	if got := argv(`,"devices":["/dev/kvm","nvidia.com/gpu=0"]`); !slices.Equal(got, want) {
		t.Errorf("command\n got %q\nwant %q", got, want)
	}
}

// The check of the device runs first, then the wait for a route, then the shell
// that opens the parts of volumes, then podman.
func TestAStartWithDevKVMChecksItFirst(t *testing.T) {
	parts := []string{"/usr/bin/podman", "unshare", "/bin/sh", "-c", partsScript}
	wait := []string{"/bin/sh", "-c", RouteWait + `; exec "$@"`, "sh"}
	for name, c := range map[string]struct {
		members string
		head    []string
	}{
		"a network": {`"network":"pasta"`, slices.Concat(checked, wait, parts)},
		"tethers":   {`"tethers":["out tls to api.example.com:443"]`, slices.Concat(checked, parts)},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake()
			f.asked = listed
			src := "/host/volumes/sealab-vol-src/_data"
			f.dirs[src], f.dirs[src+"/a"] = true, true
			realms := t.TempDir()
			if err := os.Mkdir(filepath.Join(realms, "cd34"), 0o700); err != nil {
				t.Fatal(err)
			}
			r := &Runner{Manager: f, Podman: "/usr/bin/podman", SealabTether: "/opt/sealab-tether", Realms: realms, Output: t.TempDir()}
			call(t, service.Handler(r.Services()...), "/sealab.runner.Write/Start",
				`{"id":"cd34","image":"localhost/i","devices":["/dev/kvm"],"volumes":[{"name":"team.src","path":"/vol/a","part":"a"}],`+c.members+`}`, &struct{}{})
			got := f.started["sealab-realm-cd34.service"].Argv
			// The line of a task of one unit is after that of sealab-tether.
			if len(got) > 1 && got[1] == "run" {
				got = got[slices.Index(got, "--")+1:]
			}
			if len(got) < len(c.head) || !slices.Equal(got[:len(c.head)], c.head) || !slices.Contains(got, "--group-add=keep-groups") {
				t.Fatalf("command\n got %q\nwant the start %q", got, c.head)
			}
		})
	}
}

// The check of a device ends the command with one line when the path is not
// there, or when the account cannot both read and write it. Else it prints
// nothing and runs the command with its arguments whole.
func TestTheCheckOfADeviceRefusesOneThatTheAccountCannotOpen(t *testing.T) {
	const script = `printf '%s|' "$@"; exit 7`
	run := func(t *testing.T, path string) (status int, stdout, stderr string) {
		t.Helper()
		argv := checkDevice(path, []string{"/bin/sh", "-c", script, "sh", "a b", `"q' $HOME`, "", "end"})
		cmd := exec.Command(argv[0], argv[1:]...)
		var out, errb strings.Builder
		cmd.Stdout, cmd.Stderr = &out, &errb
		timer := time.AfterFunc(20*time.Second, func() { cmd.Process.Kill() })
		defer timer.Stop()
		var x *exec.ExitError
		if err := cmd.Run(); err != nil && !errors.As(err, &x) {
			t.Fatal(err)
		}
		return cmd.ProcessState.ExitCode(), out.String(), errb.String()
	}
	file := func(t *testing.T, mode os.FileMode) string {
		path := filepath.Join(t.TempDir(), "a device")
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	refused := func(t *testing.T, path, line string) {
		t.Helper()
		// The contract states the number.
		if status, stdout, stderr := run(t, path); status != 4 || stdout != "" || stderr != line+"\n" {
			t.Errorf("status %d, standard output %q, standard error %q, want %d and %q", status, stdout, stderr, 4, line)
		}
	}
	t.Run("a file that opens", func(t *testing.T) {
		if status, stdout, stderr := run(t, file(t, 0o600)); status != 7 || stdout != `a b|"q' $HOME||end|` || stderr != "" {
			t.Errorf("status %d, standard output %q, standard error %q", status, stdout, stderr)
		}
	})
	t.Run("no file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "kvm")
		refused(t, path, "sealab: the host has no device "+path)
	})
	for _, mode := range []os.FileMode{0, 0o400, 0o200} {
		t.Run("mode "+mode.String(), func(t *testing.T) {
			if os.Geteuid() == 0 {
				t.Skip("root opens a file of each mode")
			}
			path := file(t, mode)
			refused(t, path, "sealab: the user manager of the account does not have the group of the device "+path+": a manager that started before the account got the group gets it at its next start, such as after a reboot")
		})
	}
}
