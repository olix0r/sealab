package runner

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"tangled.org/olix0r.net/sealab/service"
)

// A task under sandbox runs under gVisor's runsc, and so does not call the
// host's kernel directly: docs/realm-contract.md, "A realm under sandbox".
// This file holds each point in which its start differs from the start of
// seat.go. sandboxRuntime alone chooses the runtime, and start gives its
// answer to sandboxScript alone, so a start under sandbox has runsc or does
// not run: no path gives it podman's default runtime.

// ErrNoRunsc refuses sandbox on a host whose Runner has no path of runsc. The
// Linker answers New, Bind, Run and Spawn with it too.
var ErrNoRunsc = service.Errorf(service.Unavailable, `the Runner was started without the path of runsc, so nothing runs under sandbox: install runsc, and have the install give the Runner its path; see "The sandbox" in docs/reference/install.md`)

// runscRE is the form of a path of runsc. The path is in one word of
// sandboxScript with the flags of the runtime, which the shell splits at each
// blank, so it holds no character that a shell splits or expands.
var runscRE = regexp.MustCompile(`^(/[A-Za-z0-9._+-]+)+$`)

// ValidRunsc reports whether path can be the path of runsc: absolute and
// clean, of letters, digits, ".", "_", "+" and "-" between its slashes.
func ValidRunsc(path string) bool {
	return runscRE.MatchString(path) && filepath.Clean(path) == path
}

// sandboxRuntime returns the options of podman that choose the runtime of the
// task in, in one word with a blank between two options: nothing for a task
// that is not under sandbox, and for one that is, runsc with its flags or a
// refusal. They are options of podman and not of run.
//
// Each task uses gVisor's own network stack. With a tether or with a network
// word, no option is a network flag of runsc: the stack takes the interfaces of
// the task's namespace. A task with neither has podman's --network=none, whose
// namespace has no lo that is up, so runsc would give the task no interface.
// Such a task has network=none of runsc, which is gVisor's stack with a
// loopback alone. Do not add it to another task: it takes away the interfaces
// of the namespace. Do not add network=host: it gives the task the socket calls
// of the host's kernel, which the sandbox exists to keep away.
func (r *Runner) sandboxRuntime(in StartInput) (string, error) {
	if !in.Sandbox {
		return "", nil
	}
	if r.Runsc == "" {
		return "", ErrNoRunsc
	}
	// No device is tried under runsc, and /dev/kvm does not open there.
	if len(in.Devices) > 0 {
		return "", service.Errorf(service.InvalidArgument, "a task under sandbox has no device: start it in a realm that is not under sandbox, or without the device")
	}
	if err := CheckSandboxProcesses(in.ProcessesMax); err != nil {
		return "", err
	}
	options := []string{
		"--runtime=" + r.Runsc,
		// runsc makes no cgroup, and its processes stay in the cgroup that
		// podman gave it, in the unit of the task. The limits of the realm's
		// slice bind them there, and a stop or a kill of the unit reaches
		// them. A rootless runsc cannot make a cgroup of its own.
		"--runtime-flag=ignore-cgroups",
	}
	if in.Serve || in.Listen {
		// A task that serves binds a socket in serveMount that the host
		// connects to, and runsc gives the host a socket of the task only
		// with "all". "all" holds "open". An attached task has "all" too:
		// its socket, TaskSocket, is sealab-tether's and not the task's, and
		// "open" is not tried for it.
		options = append(options, "--runtime-flag=host-uds=all")
	} else {
		// The task connects to the socket of its realm directory, which a
		// process of the host holds. Without "open", runsc refuses the
		// connect.
		options = append(options, "--runtime-flag=host-uds=open")
	}
	if in.Network == "" && len(in.Tethers) == 0 {
		options = append(options, "--runtime-flag=network=none")
	}
	return strings.Join(options, " "), nil
}

// sandboxRefusedStatus is the exit status of a unit that starts no task under
// sandbox: the host cannot run runsc, podman did not mount the image sealab,
// the script cannot mark that mount, or it cannot bind a part of a volume. It
// is the status of the task's unit, and so of the task.
const sandboxRefusedStatus = 5

// MinSandboxProcesses is the least limit on processes and threads that sealab
// takes for a start under sandbox. gVisor's own threads count in the limit, and
// with too few the task ends at its start with no line of sealab. The floor is
// above what a task that runs "true" needs on a host of 16 processors.
const MinSandboxProcesses = 128

// CheckSandboxProcesses refuses a limit n on processes and threads below
// MinSandboxProcesses, for a start under sandbox. Zero is no limit.
func CheckSandboxProcesses(n uint64) error {
	if n != 0 && n < MinSandboxProcesses {
		return service.Errorf(service.InvalidArgument, "the limit on processes is %d, and the least value under sandbox is %d, because gVisor's threads count in it", n, MinSandboxProcesses)
	}
	return nil
}

// sandboxDirName is the name of the directory, beside the seccomp profile,
// that holds for each task under sandbox the directory of the mounts of its
// script, named by the task's id. No task writes it. Its name is no task's id,
// so no sweep of the output takes it for a file of a task.
const sandboxDirName = "sandbox.d"

// sandboxDir is the directory of the mounts of the task id, or for an empty id
// the directory of them all, or "" for a Runner with no directory for the
// seccomp profile.
func (r *Runner) sandboxDir(id string) string {
	if r.Output == "" && r.Realms == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(r.seccompPath()), sandboxDirName, id)
}

// sandboxReleaseScript is the script that the unit of a task under sandbox
// runs after its processes end, in "podman unshare /bin/sh -c". Its arguments
// are the directory of the task's mounts, podman's path and the id of the
// image sealab. It undoes the mounts of the script of the start: the parts that
// the script bound in the directory $own, and the mount of the image, which the
// file $own/image marks. It removes no file below a part, because it removes
// directories only when they are empty.
//
// This script alone unmounts, with one exception: the script of the start
// unmounts the image when it cannot write its mark. It unmounts nothing else,
// because systemd kills it when the unit's main process ends, at whatever point
// it then is.
//
// podman counts the mounts of an image, over all tasks, so a second unmount for
// one mount takes the mount of another task. The mark goes before the unmount:
// a release that is killed between the two leaves the image mounted, and no
// second release unmounts it.
const sandboxReleaseScript = `own=$1; podman=$2; image=$3
for d in "$own"/[0-9]; do
	[ ! -d "$d" ] || { umount -l "$d" 2>/dev/null; rmdir "$d"; }
done
[ ! -e "$own/image" ] || { rm -f "$own/image" && "$podman" image unmount -- "$image" >/dev/null; }
[ ! -d "$own" ] || rmdir "$own"
`

// releaseCommand is the command of the unit of the task id that runs
// sandboxReleaseScript.
func (r *Runner) releaseCommand(id string) []string {
	return r.journaled([]string{r.Podman, "unshare", "/bin/sh", "-c", sandboxReleaseScript, "sh", r.sandboxDir(id), r.Podman, r.sealabID})
}

// sandboxScript is seatPartsScript for a task under sandbox. Its first three
// arguments are the answer of sandboxRuntime, the id of the image sealab,
// which is empty for a Runner that mounts none, and the directory of the
// task's mounts. The script puts the options of the runtime before the word
// run.
//
// runsc's file server cannot bind the source /proc/PID/fd/N, which
// seatPartsScript gives podman. So the script binds each descriptor to a
// directory of its own and gives podman that directory. mount gets
// --no-canonicalize: without it, mount reads the link of the descriptor and
// binds the path, which a swap for a link can change after the check.
//
// runsc makes no mount of the type overlay, which is what podman gives it for
// --mount=type=image, so the script mounts the image itself and gives the run
// a bind of that mount, read-only, at sealabMount. The task then has the files
// of the image that the Runner found at its own start, as a task that is not
// under sandbox has them: a Runner of a new sealab finds the new image. Do not
// bind a directory of the host that holds a copy of the files: an install of a
// new sealab leaves the copy as it is.
//
// The unit runs sandboxReleaseScript after its processes end, which takes the
// mounts away: the sandbox holds its own binds while it runs, and a mount that
// stays would hold the image of an older sealab on the host.
//
// The script mounts the image and writes the mark in one command
// substitution, so a signal that the shell traps takes effect after the mark.
// A stop signals the unit's main process, which is `podman unshare` and not
// this script. systemd then kills the script, so a stop between the mount and
// the mark leaves the image mounted. A SIGKILL between the two leaves it
// mounted too. Do not write the mark before the mount: the release then
// unmounts a mount that the script did not make.
var sandboxScript = underSandbox(seatPartsScript)

// sandboxListenScript is sandboxScript for a task that listens.
var sandboxListenScript = underSandbox(seatListenPartsScript)

func underSandbox(script string) string {
	const descriptor = `set -- "$@" "--mount=type=bind,src=/proc/$$/fd/$fd,$2"`
	const run = `"$podman" --conmon="$conmon" run`
	refuse := strings.NewReplacer("@STATUS@", strconv.Itoa(sandboxRefusedStatus))
	script = strings.Replace(script, descriptor, refuse.Replace(`mkdir -p "$own/$fd" 2>/dev/null && mount --no-canonicalize --bind "/proc/$$/fd/$fd" "$own/$fd" 2>/dev/null || { echo "sealab: the part of the volume at $at cannot be bound, so no task starts under sandbox" >&2; exit @STATUS@; }
	set -- "$@" "--mount=type=bind,src=$own/$fd,$2"`), 1)
	script = strings.Replace(script, run, refuse.Replace(`if [ -n "$image" ]; then
	bin=$("$podman" image mount -- "$image" || { echo "sealab: podman did not mount the image sealab, so no task starts under sandbox" >&2; exit 1; }
		mkdir -p "$own" && true >"$own/image" || { "$podman" image unmount -- "$image" >/dev/null; echo "sealab: the script cannot mark its mount of the image sealab, so no task starts under sandbox" >&2; exit 1; }) || exit @STATUS@
	set -- "--mount=type=bind,src=$bin,dst=`+sealabMount+`,ro" "$@"
fi
"$podman" --conmon="$conmon" $runtime run`), 1)
	return "runtime=$1; image=$2; own=$3; shift 3\ntrap 'exit 1' HUP INT PIPE TERM\n" + script
}

// noRunscScript is the command of the unit of a task under sandbox on a host
// that cannot run runsc, whose path is its argument: one line in the task's
// log, and no podman, which would name a runtime that is not there in words
// of its own.
var noRunscScript = `echo "sealab: the host cannot run runsc at $1, so no task starts under sandbox" >&2; exit ` + strconv.Itoa(sandboxRefusedStatus)

// checkRunsc asks the host whether it can run runsc, as checkSeat asks for
// sealab-tether. For a host that cannot, it logs the path and answers false:
// the start then fails as a task (noRunscScript).
func (r *Runner) checkRunsc(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, checkBound)
	defer cancel()
	out, err := r.Manager.Ask(ctx, r.names.once("runsc"), []string{"/bin/sh", "-c", seatScript, "sh", r.Runsc})
	switch answer := strings.TrimSpace(string(out)); {
	case err == nil && answer == "yes":
		return true, nil
	case err == nil && answer == "no":
		r.log().Error("the host cannot run runsc, so the task under sandbox fails at its start", slog.String("path", r.Runsc))
		return false, nil
	case err == nil:
		err = fmt.Errorf("the host answered %.40q", answer)
	}
	r.log().Error("the host did not say whether it can run runsc", slog.String("path", r.Runsc), slog.Any("error", err))
	return false, service.Errorf(service.Internal, "the host did not say whether it can run runsc")
}
