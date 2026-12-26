package runner

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// The host's source of a network is pasta with an option of a closed list, or
// the name of a podman network. Each word that podman's --network reads as a
// mode is refused, and so is each option of pasta that the list lacks, such as
// one that writes a file or opens a TCP port of the container on the host, and
// each option that is spelled in another way.
func TestOnlyPastaWithAKnownOptionAndTheNameOfANetworkAreSources(t *testing.T) {
	for _, s := range []string{
		"pasta", "pasta:--map-guest-addr,none", "pasta:--no-map-gw", "pasta:-4", "pasta:-T,22", "pasta:-T,65535",
		"pasta:--map-guest-addr,none,--no-map-gw,-4,-T,22,-T,8080",
		"pasta:-u,53", "pasta:-u,1", "pasta:-u,65535", "pasta:-U,53", "pasta:-U,65535",
		"pasta:-u,47842,-4,-u,53,-U,47843,-T,22,-U,53",
		"backend", "podman", "my_net.1-a", "Net", "pasta2", "hostile",
	} {
		if !ValidNetwork(s) {
			t.Errorf("%q is refused", s)
		}
	}
	for _, s := range []string{
		"", "host", "none", "private", "default", "pod", "bridge", "bridge:ip=10.88.0.9", "slirp4netns", "slirp4netns:allow_host_loopback=true",
		"container:abc", "container", "ns:/proc/1/ns/net", "ns",
		"pasta:", "pasta:,", "pasta:-4,", "pasta:--pcap,/tmp/x", "pasta:--log-file,/tmp/x", "pasta:--map-guest-addr", "pasta:--map-guest-addr,10.0.0.1",
		"pasta:--map-guest-addr=none", "pasta:-t,80", "pasta:-t,5", "pasta:--udp-ports,5", "pasta:--udp-ns,5", "pasta:-T", "pasta:-T,auto", "pasta:-T,all", "pasta:-T,0", "pasta:-T,022", "pasta:-T,65536", "pasta:-T,1-65535", "pasta:-T,+22",
		"pasta:-T22", "pasta:-u", "pasta:-u,0", "pasta:-u,053", "pasta:-u,65536", "pasta:-u,1-2", "pasta:-u,127.0.0.1/5", "pasta:-u,5:6", "pasta:-u,all", "pasta:-u,auto", "pasta:-u53",
		"pasta:-U", "pasta:-U,0", "pasta:-U,65536", "pasta:-U,1-2", "pasta:-U,127.0.0.1/5", "pasta:-U,5:6", "pasta:-U,auto", "pasta:-4 --pcap", "pasta:-4\n", "pasta -4", "PASTA:-4",
		"backend:ip=10.0.0.9", "a,b", "a b", "--privileged", "-a", ".a", "a/b", "a=b", "backend\n", "nét",
	} {
		if ValidNetwork(s) {
			t.Errorf("%q is taken", s)
		}
	}
}

// startArgv starts the task cd34 with the members of body beside its id and its
// image, and returns the command of its unit. The directory of the seccomp
// profile, which each Runner of a test has of its own, is taken out.
func startArgv(t *testing.T, members string) []string {
	t.Helper()
	return startArgvOf(t, `,"image":"localhost/i"`+members)
}

// startArgvOf is startArgv with the image among the members.
func startArgvOf(t *testing.T, members string) []string {
	t.Helper()
	h, f, _ := newRunner(t, "cd34")
	f.asked = listed
	call(t, h, "/sealab.runner.Write/Start", `{"id":"cd34"`+members+`}`, &struct{}{})
	argv := f.started["sealab-realm-cd34.service"].Argv
	for i, a := range argv {
		if path, ok := strings.CutPrefix(a, "--security-opt=seccomp="); ok {
			argv[i] = "--security-opt=seccomp=" + filepath.Base(path)
		}
	}
	return argv
}

// A start with a network has that network in the place of none and the wait for
// a route before podman, and each other argument of a start with none.
func TestAStartWithANetworkChangesTheNetworkAlone(t *testing.T) {
	const source = "pasta:--map-guest-addr,none,-T,22"
	dir := func(a string) bool { return strings.HasPrefix(a, "--volume=") }
	want := slices.DeleteFunc(startArgv(t, ""), dir)
	i := slices.Index(want, "--network=none")
	if i < 0 {
		t.Fatalf("a start with no network has the command %q", want)
	}
	want[i] = "--network=" + source
	want = append([]string{"/bin/sh", "-c", RouteWait + `; exec "$@"`, "sh"}, want...)
	if got := slices.DeleteFunc(startArgv(t, `,"network":"`+source+`"`), dir); !slices.Equal(got, want) {
		t.Fatalf("command\n got %q\nwant %q", got, want)
	}
}

// The wait comes before the shell that opens the parts of volumes.
func TestAStartWithANetworkAndAPartWaitsFirst(t *testing.T) {
	h, f, _ := newRunner(t, "ef56")
	f.asked = listed
	src := "/host/volumes/sealab-vol-src/_data"
	f.dirs[src], f.dirs[src+"/a"] = true, true
	call(t, h, "/sealab.runner.Write/Start", `{"id":"ef56","image":"localhost/i","network":"pasta","volumes":[{"name":"team.src","path":"/vol/a","part":"a"}]}`, &struct{}{})
	got := f.started["sealab-realm-ef56.service"].Argv
	head := []string{"/bin/sh", "-c", RouteWait + `; exec "$@"`, "sh", "/usr/bin/podman", "unshare", "/bin/sh"}
	if len(got) < len(head) || !slices.Equal(got[:len(head)], head) || !slices.Contains(got, "--network=pasta") {
		t.Fatalf("command\n got %q\nwant the start %q", got, head)
	}
}

// The Runner checks the source itself, whatever its caller checked.
func TestStartRefusesANetworkThatIsNoSource(t *testing.T) {
	for _, source := range []string{"host", "none", "container:abc", "pasta:--pcap,/tmp/x"} {
		h, f, _ := newRunner(t, "a")
		w := call(t, h, "/sealab.runner.Write/Start", `{"id":"a","image":"localhost/i","network":"`+source+`"}`, nil)
		var e service.Error
		json.Unmarshal(w.Body.Bytes(), &e)
		if e.Code != service.InvalidArgument || !strings.Contains(e.Message, NetworkRule) {
			t.Errorf("%s: answer %d %s, want invalid_argument with the rule", source, w.Code, w.Body.String())
		}
		if len(f.order) != 0 {
			t.Errorf("%s: units were made: %v", source, f.order)
		}
	}
}

// The command of a start waits while the host has no default route, runs podman
// with its arguments byte for byte once the host has one, and ends with the
// status of podman. The stand-in for ip gives a route at its fifth call.
func TestTheStartOfANetworkWaitsForADefaultRoute(t *testing.T) {
	bin := t.TempDir()
	calls := filepath.Join(bin, "calls")
	for name, text := range map[string]string{
		"ip":     "#!/bin/sh\necho x >>'" + calls + "'\n[ $(wc -l <'" + calls + "') -lt 5 ] || echo default via 10.0.0.1\n",
		"podman": "#!/bin/sh\nprintf '%s|' \"$@\"\nwc -l <'" + calls + "'\nexit 7\n",
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	argv := waitForRoute([]string{filepath.Join(bin, "podman"), "run", "a b", "$HOME"})
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
	cmd.WaitDelay = time.Second
	timer := time.AfterFunc(20*time.Second, func() { cmd.Process.Kill() })
	defer timer.Stop()
	out, _ := cmd.Output()
	if got := string(out); got != "run|a b|$HOME|5\n" || cmd.ProcessState.ExitCode() != 7 {
		t.Fatalf("podman printed %q and the status is %d", got, cmd.ProcessState.ExitCode())
	}
}
