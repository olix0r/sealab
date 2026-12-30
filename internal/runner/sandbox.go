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
var ErrNoRunsc = service.Errorf(service.Unavailable, `this host has no runsc, so nothing runs under sandbox: install runsc and run "sealab host install" again; see "The sandbox" in docs/reference/install.md`)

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
	if len(in.Tethers) > 0 {
		// The network of a tether is in the namespace that sealab-tether
		// made, and gVisor's own network stack does not work with it. The
		// task then uses the network stack of the host's kernel in that
		// namespace. A task with no tether keeps gVisor's own.
		options = append(options, "--runtime-flag=network=host")
	}
	return strings.Join(options, " "), nil
}

// sandboxRefusedStatus is the exit status of a unit that starts no task under
// sandbox: the host cannot run runsc, or podman did not mount the image
// sealab. It is the status of the task's unit, and so of the task.
const sandboxRefusedStatus = 5

// sandboxScript is seatPartsScript for a task under sandbox. Its first two
// arguments are the answer of sandboxRuntime and the id of the image sealab,
// which is empty for a Runner that mounts none. The script puts the options of
// the runtime before the word run.
//
// runsc makes no mount of the type overlay, which is what podman gives it for
// --mount=type=image, so the script mounts the image itself and gives the run
// a bind of that mount, read-only, at sealabMount. The task then has the files
// of the image that the Runner found at its own start, as a task that is not
// under sandbox has them: a Runner of a new sealab finds the new image. Do not
// bind a directory of the host that holds a copy of the files: an install of a
// new sealab leaves the copy as it is.
//
// The trap takes the mount away when podman has returned: the sandbox holds
// its own bind by then, and podman counts each mount of an image, so a mount
// that stays would hold the image of an older sealab on the host. A mount that
// the script did not see succeed stays, as in imageScript.
var sandboxScript = underSandbox(seatPartsScript)

// sandboxListenScript is sandboxScript for a task that listens.
var sandboxListenScript = underSandbox(seatListenPartsScript)

func underSandbox(script string) string {
	const run = `"$podman" --conmon="$conmon" run`
	return "runtime=$1; image=$2; shift 2\n" + strings.Replace(script, run, strings.ReplaceAll(`if [ -n "$image" ]; then
	bin=
	trap '[ -z "$bin" ] || "$podman" image unmount -- "$image" >/dev/null' EXIT
	trap 'exit 1' HUP INT PIPE TERM
	bin=$("$podman" image mount -- "$image") || { echo "sealab: podman did not mount the image sealab, so no task starts under sandbox" >&2; exit @STATUS@; }
	set -- "--mount=type=bind,src=$bin,dst=`+sealabMount+`,ro" "$@"
fi
"$podman" --conmon="$conmon" $runtime run`, "@STATUS@", strconv.Itoa(sandboxRefusedStatus)), 1)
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
