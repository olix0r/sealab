package runner

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"tangled.org/olix0r.net/sealab/service"
)

// profile is a seccomp profile in the resolved form of podman's: it has no
// member for a condition on a capability or an architecture, and no archMap.
type profile struct {
	DefaultAction   string   `json:"defaultAction"`
	DefaultErrnoRet uint     `json:"defaultErrnoRet"`
	Architectures   []string `json:"architectures"`
	Syscalls        []struct {
		Names    []string `json:"names"`
		Action   string   `json:"action"`
		ErrnoRet uint     `json:"errnoRet"`
		Args     []struct {
			Index    int    `json:"index"`
			Value    uint64 `json:"value"`
			ValueTwo uint64 `json:"valueTwo"`
			Op       string `json:"op"`
		} `json:"args"`
	} `json:"syscalls"`
}

func parseProfile(t *testing.T, data []byte) profile {
	t.Helper()
	var p profile
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&p); err != nil {
		t.Fatalf("the profile: %v", err)
	}
	return p
}

// errno is the profile's answer to the system call name with args: 0 when it
// allows the call. The kernel's filter has no order among the rules, so two
// rules that match must give one answer.
func (p profile) errno(t *testing.T, name string, args ...uint64) uint {
	t.Helper()
	var answers []uint
	for _, r := range p.Syscalls {
		if !slices.Contains(r.Names, name) {
			continue
		}
		match := true
		for _, a := range r.Args {
			var v uint64
			if a.Index < len(args) {
				v = args[a.Index]
			}
			switch a.Op {
			case "SCMP_CMP_EQ":
				match = match && v == a.Value
			case "SCMP_CMP_NE":
				match = match && v != a.Value
			case "SCMP_CMP_GT":
				match = match && v > a.Value
			case "SCMP_CMP_MASKED_EQ":
				match = match && v&a.Value == a.ValueTwo
			default:
				t.Fatalf("%s: the operator %q", name, a.Op)
			}
		}
		if !match {
			continue
		}
		switch r.Action {
		case "SCMP_ACT_ALLOW":
			answers = append(answers, 0)
		case "SCMP_ACT_ERRNO":
			// libseccomp refuses a rule that says what the default says.
			if r.ErrnoRet == p.DefaultErrnoRet || r.ErrnoRet == 0 {
				t.Fatalf("%s: a rule with the errno %d", name, r.ErrnoRet)
			}
			answers = append(answers, r.ErrnoRet)
		default:
			t.Fatalf("%s: the action %q", name, r.Action)
		}
	}
	if len(answers) == 0 {
		return p.DefaultErrnoRet
	}
	if slices.Min(answers) != slices.Max(answers) {
		t.Fatalf("%s%v: the rules give the answers %v", name, args, answers)
	}
	return answers[0]
}

// startedProfile starts a task and returns the path of the profile that its
// command names.
func startedProfile(t *testing.T, r *Runner, f *fakeManager, id string) string {
	t.Helper()
	if err := os.Mkdir(filepath.Join(r.Realms, id), 0o700); err != nil {
		t.Fatal(err)
	}
	call(t, service.Handler(r.Services()...), "/"+WriteService+"/Start", `{"id":"`+id+`","image":"localhost/i"}`, &struct{}{})
	argv := f.started["sealab-realm-"+id+".service"].Argv
	for _, a := range argv {
		if path, ok := strings.CutPrefix(a, "--security-opt=seccomp="); ok {
			return path
		}
	}
	t.Fatalf("the command names no seccomp profile: %q", argv)
	return ""
}

func profileRunner(t *testing.T) (*Runner, *fakeManager) {
	t.Helper()
	f := newFake()
	return &Runner{PodmanSocket: f.service(t), Manager: f, Podman: "/usr/bin/podman", Realms: t.TempDir(), Output: t.TempDir()}, f
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// The profile is in the output directory, which the host and the Runner see at
// one path and no task mounts, and not below the realms directory.
func TestAStartNamesAProfileInTheOutputDirectory(t *testing.T) {
	r, f := profileRunner(t)
	path := startedProfile(t, r, f, "ab12")
	if filepath.Dir(path) != r.Output {
		t.Fatalf("the profile %s, want one in %s", path, r.Output)
	}
	// Its name is no id, so that no pass and no sweep of the output takes it.
	if service.ValidID(filepath.Base(path)) {
		t.Fatalf("the name of %s is an id", path)
	}
	p := parseProfile(t, readFile(t, path))
	if p.DefaultAction != "SCMP_ACT_ERRNO" || p.DefaultErrnoRet != uint(syscall.ENOSYS) {
		t.Fatalf("the default %s %d, want ENOSYS", p.DefaultAction, p.DefaultErrnoRet)
	}
}

func TestTheProfileAnswersEachCall(t *testing.T) {
	r, f := profileRunner(t)
	p := parseProfile(t, readFile(t, startedProfile(t, r, f, "ab12")))
	const (
		ok           = 0
		eperm        = uint(syscall.EPERM)
		einval       = uint(syscall.EINVAL)
		enosys       = uint(syscall.ENOSYS)
		eafnosupport = uint(syscall.EAFNOSUPPORT)
		noprotocol   = uint(syscall.EPROTONOSUPPORT)

		newUser = uint64(syscall.CLONE_NEWUSER)
		sigchld = uint64(syscall.SIGCHLD)
		// The flags of a thread of glibc.
		thread = uint64(0x3d0f00)
	)
	open := []uint64{syscall.AF_UNIX, syscall.AF_INET, syscall.AF_INET6, syscall.AF_NETLINK}
	families := []uint64{46, 255, 1<<32 | 2, 1<<32 | 40, ^uint64(0)}
	for n := range uint64(46) {
		families = append(families, n)
	}
	for _, name := range []string{"socket", "socketpair"} {
		for _, family := range families {
			want := eafnosupport
			if slices.Contains(open, family) {
				want = ok
			}
			for _, args := range [][]uint64{{family, 1, 0}, {family, 2, 17}, {family, 3, 9}} {
				w := want
				switch {
				case name == "socket" && family == syscall.AF_NETLINK && args[2] == 9:
					w = einval // NETLINK_AUDIT
				case (family == syscall.AF_INET || family == syscall.AF_INET6) && args[2] == 9:
					w = noprotocol
				}
				if got := p.errno(t, name, args...); got != w {
					t.Errorf("%s%v: errno %d, want %d", name, args, got, w)
				}
			}
		}
	}
	for _, c := range []struct {
		name string
		args []uint64
		want uint
	}{
		{"socketcall", []uint64{1}, enosys},
		{"io_uring_setup", nil, enosys},
		{"io_uring_enter", nil, enosys},
		{"io_uring_register", nil, enosys},
		{"a_call_of_a_later_kernel", nil, enosys},
		{"read", nil, ok},
		{"connect", nil, ok},
		{"accept4", nil, ok},
		{"execve", nil, ok},
		{"mount", nil, ok},
		{"ptrace", nil, ok},
		{"arch_prctl", nil, ok},
		{"set_tls", nil, ok},
		{"personality", []uint64{0}, ok},
		{"personality", []uint64{0xffffffff}, ok},
		{"personality", []uint64{1}, enosys},
		{"bpf", nil, eperm},
		{"perf_event_open", nil, eperm},
		{"chroot", nil, eperm},
		{"setns", nil, ok},
		{"open_by_handle_at", nil, eperm},
		// 1 is KEYCTL_JOIN_SESSION_KEYRING, and 11 is KEYCTL_READ.
		{"keyctl", []uint64{1}, eperm},
		{"keyctl", []uint64{11}, eperm},
		{"add_key", nil, eperm},
		{"request_key", nil, eperm},
		{"userfaultfd", nil, eperm},
		// No user namespace. The flags of clone are argument 0 on x86_64
		// and on aarch64. A C library takes clone when clone3 is ENOSYS.
		{"unshare", []uint64{newUser}, eperm},
		{"unshare", []uint64{newUser | syscall.CLONE_NEWNET}, eperm},
		{"unshare", []uint64{1<<32 | newUser}, eperm},
		{"unshare", []uint64{syscall.CLONE_FS | syscall.CLONE_FILES}, ok},
		{"unshare", []uint64{syscall.CLONE_NEWNET}, ok},
		{"clone", []uint64{sigchld}, ok},
		{"clone", []uint64{thread}, ok},
		{"clone", []uint64{sigchld, newUser}, ok},
		{"clone", []uint64{sigchld | newUser}, eperm},
		{"clone", []uint64{thread | newUser}, eperm},
		{"clone", []uint64{^uint64(0)}, eperm},
		{"clone3", nil, enosys},
	} {
		if got := p.errno(t, c.name, c.args...); got != c.want {
			t.Errorf("%s%v: errno %d, want %d", c.name, c.args, got, c.want)
		}
	}
}

// Beside a protocol other than 0, the type of a socket and its bits decide
// nothing, and a number above 32 bits is no protocol. A rule for the family
// alone gives two answers here.
func TestTheProfilePassesFiveProtocolsOfTheInternet(t *testing.T) {
	data, err := seccompProfile("amd64")
	if err != nil {
		t.Fatal(err)
	}
	p := parseProfile(t, data)
	open := []uint64{0, syscall.IPPROTO_ICMP, syscall.IPPROTO_TCP, syscall.IPPROTO_UDP, syscall.IPPROTO_ICMPV6}
	protocols := []uint64{1<<32 | syscall.IPPROTO_TCP, ^uint64(0)}
	for n := range uint64(300) {
		protocols = append(protocols, n)
	}
	for _, name := range []string{"socket", "socketpair"} {
		for _, family := range []uint64{syscall.AF_INET, syscall.AF_INET6} {
			for _, protocol := range protocols {
				want := uint(syscall.EPROTONOSUPPORT)
				if slices.Contains(open, protocol) {
					want = 0
				}
				for _, kind := range []uint64{syscall.SOCK_STREAM, syscall.SOCK_DGRAM, syscall.SOCK_RAW, syscall.SOCK_SEQPACKET, syscall.SOCK_STREAM | syscall.SOCK_CLOEXEC | syscall.SOCK_NONBLOCK} {
					// TestTheProfilePassesProtocolZeroForTCPAndUDPAlone
					// holds each type of the protocol 0.
					if protocol == 0 {
						continue
					}
					if got := p.errno(t, name, family, kind, protocol); got != want {
						t.Errorf("%s(%d, %#x, %d): errno %d, want %d", name, family, kind, protocol, got, want)
					}
				}
			}
		}
	}
}

// The protocol 0 takes the kernel's protocol of the type: SCTP for
// SOCK_SEQPACKET. So it passes for a stream and for a datagram alone. The kernel
// reads the type from the low four bits, and takes the flags above them. A Unix
// socket keeps each type.
func TestTheProfilePassesProtocolZeroForTCPAndUDPAlone(t *testing.T) {
	data, err := seccompProfile("amd64")
	if err != nil {
		t.Fatal(err)
	}
	p := parseProfile(t, data)
	for _, name := range []string{"socket", "socketpair"} {
		for kind := range uint64(16) {
			for _, flags := range []uint64{0, syscall.SOCK_CLOEXEC | syscall.SOCK_NONBLOCK} {
				for _, family := range []uint64{syscall.AF_INET, syscall.AF_INET6} {
					want := uint(syscall.EPROTONOSUPPORT)
					if kind == syscall.SOCK_STREAM || kind == syscall.SOCK_DGRAM {
						want = 0
					}
					if got := p.errno(t, name, family, kind|flags, 0); got != want {
						t.Errorf("%s(%d, %#x, 0): errno %d, want %d", name, family, kind|flags, got, want)
					}
				}
				if got := p.errno(t, name, syscall.AF_UNIX, kind|flags, 0); got != 0 {
					t.Errorf("%s(AF_UNIX, %#x, 0): errno %d, want 0", name, kind|flags, got)
				}
			}
		}
	}
}

// A profile has the 64-bit architecture of the Runner's host alone, so that a
// 32-bit or an x32 call, which can hide a socket's family behind a pointer,
// does not reach the kernel.
func TestTheProfileIsForOne64BitArchitecture(t *testing.T) {
	for goarch, want := range map[string]string{"amd64": "SCMP_ARCH_X86_64", "arm64": "SCMP_ARCH_AARCH64"} {
		data, err := seccompProfile(goarch)
		if err != nil {
			t.Fatal(err)
		}
		if got := parseProfile(t, data).Architectures; !slices.Equal(got, []string{want}) {
			t.Errorf("%s: the architectures %q, want %q alone", goarch, got, want)
		}
	}
	if _, err := seccompProfile("386"); err == nil {
		t.Errorf("a Runner of a 32-bit host has a profile")
	}
}

// A file that holds anything but the Runner's profile is replaced at the next
// start: one of another version, one that a crash cut, and a link.
func TestAStartReplacesAProfileThatIsNotTheRunners(t *testing.T) {
	r, f := profileRunner(t)
	path := startedProfile(t, r, f, "one")
	want := readFile(t, path)
	other := filepath.Join(t.TempDir(), "other")
	if err := os.WriteFile(other, []byte(`{"defaultAction":"SCMP_ACT_ALLOW"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for i, spoil := range []func() error{
		func() error { return os.WriteFile(path, []byte(`{"defaultAction":"SCMP_ACT_ALLOW"}`), 0o600) },
		func() error { return os.WriteFile(path, want[:len(want)/2], 0o600) },
		func() error { return os.WriteFile(path, append(slices.Clone(want), 'x'), 0o600) },
		func() error { return os.Remove(path) },
		func() error {
			os.Remove(path)
			return os.Symlink(other, path)
		},
	} {
		if err := spoil(); err != nil {
			t.Fatal(err)
		}
		// A Runner that starts again, on the same directories.
		r = &Runner{PodmanSocket: f.service(t), Manager: f, Podman: r.Podman, Realms: r.Realms, Output: r.Output}
		startedProfile(t, r, f, "again"+string(rune('a'+i)))
		if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
			t.Fatalf("%d: the profile is no regular file: %v %v", i, info, err)
		}
		if got := readFile(t, path); !bytes.Equal(got, want) {
			t.Fatalf("%d: the profile holds %d bytes, want the Runner's %d", i, len(got), len(want))
		}
	}
	entries, err := os.ReadDir(r.Output)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			t.Errorf("%s is left in the output directory", e.Name())
		}
	}
}

func TestAStartWhoseProfileCannotBeWrittenStartsNothing(t *testing.T) {
	r, f := profileRunner(t)
	path := startedProfile(t, r, f, "one")
	// A directory in place of the file stops the write, also for root.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(path, "full"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(r.Realms, "two"), 0o700); err != nil {
		t.Fatal(err)
	}
	made := len(f.order)
	w := call(t, service.Handler(r.Services()...), "/"+WriteService+"/Start", `{"id":"two","image":"localhost/i"}`, nil)
	wantCode(t, w, service.Internal)
	if !strings.Contains(w.Body.String(), "seccomp profile") {
		t.Errorf("the answer %s does not name the seccomp profile", w.Body)
	}
	if len(f.order) != made {
		t.Errorf("the start made %q", f.order[made:])
	}
}
