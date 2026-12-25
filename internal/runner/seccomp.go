package runner

import (
	"bytes"
	"cmp"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
)

// The seccomp profile of each task. The Runner holds it, so that a task's
// system calls do not rest on podman's default of the host.
//
// seccomp.json is derived from the file seccomp.json of containers/common,
// which has the Apache License 2.0. It is that file as podman resolves it for a
// container with no capability, for both architectures, with these changes:
//
//   - socket and socketpair succeed for AF_UNIX, AF_INET, AF_INET6 and
//     AF_NETLINK alone. Each other family gets EAFNOSUPPORT, which takes one
//     rule for each number below 16, because libseccomp takes one comparison of
//     an argument in a rule, and the default takes no second errno. AF_VSOCK
//     in particular is bound to no network namespace.
//
//   - socket and socketpair for AF_INET and AF_INET6 succeed for the protocols
//     0, 1 (ICMP), 6 (TCP), 17 (UDP) and 58 (ICMPv6) alone. Each other protocol
//     gets EPROTONOSUPPORT, at which Go's network library takes TCP in place of
//     MPTCP. It takes one rule for each number below 58, as a family does. A
//     rule that allows one of the two families alone must not stand beside
//     these: it matches each protocol.
//
//   - With the protocol 0, socket and socketpair for AF_INET and AF_INET6
//     succeed for SOCK_STREAM and SOCK_DGRAM alone, which gives TCP and UDP.
//     Each other type gets EPROTONOSUPPORT. The kernel takes the protocol of
//     the type, which is SCTP for SOCK_SEQPACKET. It reads the type from the
//     low four bits of argument 1, so each rule compares it under the mask 15.
//     It takes one rule for each of the 16 types.
//
//   - keyctl, add_key and request_key get EPERM. The user keyring belongs to a
//     uid and a user namespace, and no other namespace parts it. Tasks of any
//     two realms can share both, and the name of a key carries bytes.
//
//   - socketcall is not there, and seccompProfile gives the profile the 64-bit
//     architecture of the host alone: the filter ends a thread that makes a
//     32-bit or an x32 call. socketcall hides a socket's family behind a
//     pointer, where no filter reads it.
//
//   - No task makes a user namespace, in which its process would hold each
//     capability: unshare and clone with CLONE_NEWUSER get EPERM. The flags of
//     each are argument 0 on x86_64 and on aarch64. clone3 passes its flags
//     behind a pointer, so it is out and gets ENOSYS, at which a C library
//     takes clone.
//
//   - setns is allowed alone. The resolved default names it in an ALLOW rule
//     and in an EPERM rule, and in a task the ALLOW rule wins.
//
// io_uring_setup, io_uring_enter and io_uring_register stay out: such a ring
// makes a socket with no check of seccomp.
//
//go:embed seccomp.json
var seccompRules []byte

// seccompFile is the name of the profile's file. It is no task id, so no pass
// and no sweep of the output directory takes it.
const seccompFile = "seccomp.json"

// seccompProfile returns the profile of a task on a host of goarch.
func seccompProfile(goarch string) ([]byte, error) {
	arch, ok := map[string]string{"amd64": "SCMP_ARCH_X86_64", "arm64": "SCMP_ARCH_AARCH64"}[goarch]
	if !ok {
		return nil, fmt.Errorf("sealab has no seccomp profile for the architecture %s", goarch)
	}
	var p map[string]any
	if err := json.Unmarshal(seccompRules, &p); err != nil {
		return nil, err
	}
	p["architectures"] = []string{arch}
	return json.Marshal(p)
}

// seccompPath is the path of the profile that each task's podman reads. It is
// in the output directory, which the host and the Runner see at one path and no
// task mounts. A Runner with no output directory keeps it in the realms
// directory, of which a task mounts only the directory of its own id.
func (r *Runner) seccompPath() string {
	return filepath.Join(cmp.Or(r.Output, r.Realms), seccompFile)
}

// writeSeccomp makes the file at seccompPath hold the Runner's profile. Each
// start calls it, so that a file that is missing, cut or of another version of
// the profile never reaches a new task. It writes a new file and renames it
// onto the path, so that a reader and a crash find a whole profile. A task
// that runs keeps the filter that its container got.
func (r *Runner) writeSeccomp() error {
	want, err := seccompProfile(runtime.GOARCH)
	if err != nil {
		return err
	}
	path := r.seccompPath()
	if f, err := openFile(path, os.O_RDONLY); err == nil {
		have, err := io.ReadAll(io.LimitReader(f, int64(len(want))+1))
		f.Close()
		if err == nil && bytes.Equal(have, want) {
			return nil
		}
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+seccompFile+"-")
	if err != nil {
		return err
	}
	// After the rename, there is nothing to remove.
	defer os.Remove(f.Name())
	_, err = f.Write(want)
	if err == nil {
		err = f.Sync()
	}
	if err := cmp.Or(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
