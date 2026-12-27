package runner

import (
	"os"
	"slices"
	"strconv"
	"syscall"
)

// A detached task with no tethers has one unit, whose main process is
// "sealab-tether run": docs/realm-contract.md, "A task's end". Its arguments
// are the line of "podman run", which the program runs without reading a word
// of it. It reports the unit ready, writes the result and the log into the two
// files that the Runner made, and ends with the status of the process in the
// pidfile, which is conmon, after the last byte. A signal that ends it says
// that it did not carry the task to its end.
//
// Beside the result <id>, such a task has the log <id>.log, the pidfile
// <id>.pid, and the empty file <id>.run. The last says that the unit is of
// this form, also to a Runner that starts later: a signal that ends the main
// process of an earlier unit says nothing of a tether.

const (
	// The range of a bound that "sealab-tether run" takes.
	minKeep = 4 << 10
	maxKeep = 1 << 30
)

// leavesPid returns the line of podman of a task whose conmon is not the main
// process of the unit: it reports nothing to systemd, and writes its pid to
// pidfile.
func leavesPid(argv []string, pidfile string) []string {
	i := slices.Index(argv, "--sdnotify=conmon")
	argv[i] = "--sdnotify=ignore"
	return slices.Insert(argv, i+1, "--conmon-pidfile="+pidfile)
}

// runArgs returns the line of "sealab-tether run" that starts argv.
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

// createRun makes the empty file of the log of a new task of "sealab-tether
// run", and the mark of its form, each with mode 0600. It returns the path of
// the log. The program makes no file.
func (o *outputs) createRun(id string) (string, error) {
	log, _ := o.logPath(id, StreamStderr)
	mark, _ := o.path(id)
	for _, p := range []string{log, mark + runSuffix} {
		f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY|syscall.O_NOFOLLOW, 0o600)
		if err != nil {
			return "", err
		}
		f.Close()
	}
	return log, nil
}
