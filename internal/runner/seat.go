package runner

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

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
// facts into <id>.facts. The empty file <id>.run says that a signal that ends
// the unit's main process is a failure of sealab-tether, also to a Runner that
// starts later.

const (
	// The range of a bound that sealab-tether takes for a stream.
	minKeep = 4 << 10
	maxKeep = 1 << 30
)

// The variables of a unit that sealab-tether reads, each with the "=" before
// its value: the table of "What the seat does" in tether/docs/reference.md,
// which a test holds to this block.
const (
	stdoutVariable     = "SEALAB_TETHER_STDOUT="
	stdoutKeepVariable = "SEALAB_TETHER_STDOUT_KEEP="
	stderrVariable     = "SEALAB_TETHER_STDERR="
	stderrKeepVariable = "SEALAB_TETHER_STDERR_KEEP="
	notifyVariable     = "SEALAB_TETHER_NOTIFY="
	allowVariable      = "SEALAB_TETHER_ALLOW="
	atVariable         = "SEALAB_TETHER_AT="
	factsVariable      = "SEALAB_TETHER_FACTS="
	factsKeepVariable  = "SEALAB_TETHER_FACTS_KEEP="
	// callerVariable gives the unit of an attached task the socket of its
	// caller.
	callerVariable = "SEALAB_TETHER_CALLER="
	forVariable    = "SEALAB_TETHER_FOR="
	// linkerVariable gives it the socket at which the Linker hands over the
	// caller's connection.
	linkerVariable = "SEALAB_TETHER_LINKER="
	// serveVariable gives sealab-tether the number of the descriptor of the
	// listening socket of a task's connection, and taskVariable the id of that
	// task.
	serveVariable = "SEALAB_TETHER_SERVE="
	taskVariable  = "SEALAB_TETHER_TASK="
)

// notifyScript is the script of the shell that stands before podman on the
// line of a task of one unit.
// systemd gives the path of the unit's notify socket to the unit's first process
// in NOTIFY_SOCKET, so the Runner need not know the path. podman gives its
// monitor no NOTIFY_SOCKET, and does give it SEALAB_TETHER_NOTIFY. systemd
// cannot set this: it would expand each "$" of the line, and a task's command
// may hold one.
const notifyScript = notifyVariable + `"$NOTIFY_SOCKET" exec "$@"`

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

// TaskSocket is the name of the socket of a task in its realm directory, at
// which the task's sealab-tether takes the delivery of a connection.
const TaskSocket = "task.sock"

// listenVariable states the descriptor of the listening socket of a task.
// It is apart from the block of the variables that the reference of
// sealab-tether holds: sealab-tether does not read it yet.
const listenVariable = "SEALAB_TETHER_LISTEN="

// listenRedirect moves the standard input of the unit, which is the task's
// listening socket, to descriptor 3 of the command before it. It is on the
// command alone: the script of parts holds descriptor 3 for a part.
const listenRedirect = " 3<&0 </dev/null"

// listenScript runs the line of podman of a task that listens and has no part.
const listenScript = `exec "$@"` + listenRedirect

// seatListenPartsScript is seatPartsScript for a task that listens.
var seatListenPartsScript = strings.Replace(seatPartsScript, `run "$@"`, `run "$@"`+listenRedirect, 1)

// listenTask binds the socket of a task in the realm directory dir, with mode
// 0600, and returns it as a file, for the unit of the task. The socket file
// stays when the file closes: it goes with the directory.
func listenTask(dir string) (*os.File, error) {
	path := filepath.Join(dir, TaskSocket)
	ln, err := net.ListenUnix("unixpacket", &net.UnixAddr{Name: path, Net: "unixpacket"})
	if err != nil {
		return nil, fmt.Errorf("the socket of the task cannot be made: %w", err)
	}
	ln.SetUnlinkOnClose(false)
	defer ln.Close()
	var f *os.File
	if err = os.Chmod(path, 0o600); err == nil {
		f, err = ln.File()
	}
	if err != nil {
		os.Remove(path)
		return nil, fmt.Errorf("the socket of the task cannot be made: %w", err)
	}
	return f, nil
}

// Attached reports whether env, the variables of a unit as "systemctl show"
// prints them, is that of an attached task, which "task run" without --detach
// waits for.
func Attached(env string) bool {
	return strings.Contains(env, callerVariable) || strings.Contains(env, listenVariable)
}

// seatEnv returns the variables of the unit of the task in, whose result is at
// output and whose log is at log.
func (r *Runner) seatEnv(in StartInput, output, log string) []string {
	env := []string{
		stdoutVariable + output, stdoutKeepVariable + strconv.FormatInt(max(r.outputs().limit, minKeep), 10),
		stderrVariable + log, stderrKeepVariable + strconv.Itoa(LogKeep),
	}
	// With a caller, the task is attached: sealab-tether connects to it.
	if in.Caller != "" {
		env = append(env, callerVariable+in.Caller)
	}
	if in.Listen {
		env = append(env, listenVariable+"3")
	}
	// With handed, the caller's path is also that of the Linker's socket, at
	// which sealab-tether takes the caller's connection.
	if in.Handed {
		env = append(env, linkerVariable+in.Caller)
	}
	if len(in.Tethers) > 0 {
		facts, _ := r.outputs().logPath(in.ID, StreamTether)
		env = append(env,
			allowVariable+JoinRules(in.Tethers),
			atVariable+r.tetherPath(in.ID),
			factsVariable+facts, factsKeepVariable+strconv.Itoa(LogKeep),
		)
	}
	return append(env, tetherForEnv(in)...)
}

// leavesPid returns the line of podman of a task whose monitor gets no notify
// socket from podman. The monitor writes its pid to pidfile, which podman
// reads.
func leavesPid(argv []string, pidfile string) []string {
	i := slices.Index(argv, "--sdnotify=conmon")
	argv[i] = "--sdnotify=ignore"
	return slices.Insert(argv, i+1, "--conmon-pidfile="+pidfile)
}

// runNames returns the paths of the pidfile and of the mark <id>.run of the
// task id.
func (o *outputs) runNames(id string) []string {
	p, ok := o.path(id)
	if !ok {
		return nil
	}
	return []string{p + pidSuffix, p + runSuffix}
}

// createRun makes the empty file of the log of a new task, its mark <id>.run
// and each file of more, each with mode 0600. It returns the path of
// the log. sealab-tether makes none of these files.
func (o *outputs) createRun(id string, more ...string) (string, error) {
	log, _ := o.logPath(id, StreamStderr)
	mark, _ := o.path(id)
	for _, p := range append([]string{log, mark + runSuffix}, more...) {
		f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY|syscall.O_NOFOLLOW, 0o600)
		if err != nil {
			return "", err
		}
		f.Close()
	}
	return log, nil
}
