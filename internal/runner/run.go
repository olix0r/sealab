package runner

import (
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// An earlier Runner started a detached task with no tethers as one unit whose
// main process is "sealab-tether run": no Start makes one, and such a task is
// read, followed, stopped and removed as long as it lives. Its arguments are the
// line of "podman run". It writes the result and the log into the two files that
// that Runner made, and ends with the status of the process in the pidfile,
// which is conmon, after the last byte.
//
// Beside the result <id>, such a task has the log <id>.log, the pidfile
// <id>.pid, and the empty file <id>.run, as a detached task of seat.go has. The
// last says that a signal that ends the main process of the unit says that
// sealab-tether did not carry the task to its end, also to a Runner that starts
// later: a signal that ends the main process of a unit with no such file says
// nothing of a tether.

const (
	// The range of a bound that sealab-tether takes for a stream.
	minKeep = 4 << 10
	maxKeep = 1 << 30
)

// leavesPid returns the line of podman of a task whose monitor gets no notify
// socket from podman. The monitor writes its pid to pidfile, which podman
// reads.
func leavesPid(argv []string, pidfile string) []string {
	i := slices.Index(argv, "--sdnotify=conmon")
	argv[i] = "--sdnotify=ignore"
	return slices.Insert(argv, i+1, "--conmon-pidfile="+pidfile)
}

// runArgs returns the line of "sealab-tether run" that starts argv. No Start
// uses it.
func (r *Runner) runArgs(argv []string, output, log, pidfile string) []string {
	return append([]string{
		r.SealabTether, "run",
		"--stdout", output, "--stdout-keep", strconv.FormatInt(max(r.outputs().limit, minKeep), 10),
		"--stderr", log, "--stderr-keep", strconv.Itoa(LogKeep),
		"--pidfile", pidfile,
		"--",
	}, argv...)
}

// runNames returns the paths of the pidfile and of the mark of the form of the
// task id.
func (o *outputs) runNames(id string) []string {
	p, ok := o.path(id)
	if !ok {
		return nil
	}
	return []string{p + pidSuffix, p + runSuffix}
}

// createRun makes the empty file of the log of a new detached task, the mark of
// its form and each file of more, each with mode 0600. It returns the path of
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

// AttachedCommand reports whether line is the command line of the unit of an
// attached task, which "task run" without --detach waits for. podman's own
// monitor alone tells systemd of the start: see leavesPid for the other.
func AttachedCommand(line string) bool { return strings.Contains(line, " --sdnotify=conmon ") }
