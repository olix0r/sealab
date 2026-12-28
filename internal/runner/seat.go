package runner

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"

	"tangled.org/olix0r.net/sealab/service"
)

// A task has one unit, with tethers or with none, attached or detached:
// docs/realm-contract.md, "A task's end". The first process of the unit
// is "podman --conmon sealab-tether run --detach": podman starts sealab-tether
// in the place of its monitor, and leaves. sealab-tether tells systemd that it
// is the unit's main process, and then lets the task start. It takes its options
// from the variables of the unit, writes the result and the log into the two
// files that the Runner made, and ends with the task's status after the last
// byte. The unit's standard error is the file of the log too, so it holds what
// podman says at a start that fails, and what sealab-tether says. With tethers it
// also makes the task's network in the file of the network, and writes its
// facts into <id>.facts. A signal that ends it says that it did not carry the
// task to its end, so such a task has the mark <id>.run (run.go).

// notifyScript is the script of the shell that stands before podman on the
// line of a task of one unit.
// systemd gives the path of the unit's notify socket to the unit's first process
// in NOTIFY_SOCKET, so the Runner need not know the path. podman gives its
// monitor no NOTIFY_SOCKET, and does give it SEALAB_TETHER_NOTIFY. systemd
// cannot set this: it would expand each "$" of the line, and a task's command
// may hold one.
const notifyScript = `SEALAB_TETHER_NOTIFY="$NOTIFY_SOCKET" exec "$@"`

// giveNotifySocket returns the command that runs argv with the variable
// SEALAB_TETHER_NOTIFY.
func giveNotifySocket(argv []string) []string {
	return append([]string{"/bin/sh", "-c", notifyScript, "sh"}, argv...)
}

// seatScript says "yes" for a regular file that the user of the Runner can
// run, at the path of its argument, and "no" for anything else. It runs on the
// host: the Runner runs in a container and does not see the host's files.
const seatScript = `if [ -f "$1" ] && [ -x "$1" ]; then echo yes; else echo no; fi`

// seatPartsScript is partsScript for a podman run that has sealab-tether, the
// first argument, as its monitor. --conmon is an option of podman and not of
// run.
var seatPartsScript = "conmon=$1; shift\n" + strings.Replace(partsScript, `"$podman" run`, `"$podman" --conmon="$conmon" run`, 1)

// checkSeat refuses a start when the host cannot run sealab-tether. podman
// takes its own monitor, and says nothing, for a program that is not there.
func (r *Runner) checkSeat(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, checkBound)
	defer cancel()
	out, err := r.Manager.Ask(ctx, r.names.once("seat"), []string{"/bin/sh", "-c", seatScript, "sh", r.SealabTether})
	switch answer := strings.TrimSpace(string(out)); {
	case err == nil && answer == "yes":
		return nil
	case err == nil && answer == "no":
		r.log().Error("the host cannot run sealab-tether, so no task starts", slog.String("path", r.SealabTether))
		return service.Errorf(service.Unavailable, `this host has no sealab-tether that it can run, so no task starts: see "Install" in docs/reference/install.md`)
	case err == nil:
		err = fmt.Errorf("the host answered %.40q", answer)
	}
	r.log().Error("the host did not say whether it can run sealab-tether", slog.String("path", r.SealabTether), slog.Any("error", err))
	return service.Errorf(service.Internal, "the host did not say whether it can run sealab-tether")
}

// callerVariable gives the unit of an attached task the socket of its caller.
const callerVariable = "SEALAB_TETHER_CALLER="

// Attached reports whether env, the variables of a unit as "systemctl show"
// prints them, is that of an attached task, which "task run" without --detach
// waits for.
func Attached(env string) bool { return strings.Contains(env, callerVariable) }

// callDir is the directory of a task's sockets in its realm directory.
const callDir = "call"

// seatEnv returns the variables of the unit of the task in, whose result is at
// output and whose log is at log.
func (r *Runner) seatEnv(in StartInput, output, log string) []string {
	env := []string{
		"SEALAB_TETHER_STDOUT=" + output, "SEALAB_TETHER_STDOUT_KEEP=" + strconv.FormatInt(max(r.outputs().limit, minKeep), 10),
		"SEALAB_TETHER_STDERR=" + log, "SEALAB_TETHER_STDERR_KEEP=" + strconv.Itoa(LogKeep),
	}
	// With a caller, the task is attached: sealab-tether connects to it.
	if in.Caller != "" {
		env = append(env, callerVariable+in.Caller)
	}
	// With a control socket, sealab-tether holds the sockets of the task's
	// calls in the directory callDir.
	if in.Calls != "" {
		env = append(env, "SEALAB_TETHER_CALLS="+in.Calls, "SEALAB_TETHER_CALL_DIR="+filepath.Join(r.realmDir(in.ID), callDir))
	}
	if len(in.Tethers) > 0 {
		facts, _ := r.outputs().logPath(in.ID, StreamTether)
		env = append(env,
			"SEALAB_TETHER_ALLOW="+JoinRules(in.Tethers),
			"SEALAB_TETHER_AT="+r.tetherPath(in.ID),
			"SEALAB_TETHER_FACTS="+facts, "SEALAB_TETHER_FACTS_KEEP="+strconv.Itoa(LogKeep),
		)
	}
	return append(env, tetherForEnv(in)...)
}
