package proxy

import (
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// jobSignals are the stops of a terminal. A program that stops by one of them
// itself can stop a second time, when it then reads that its child stopped.
var jobSignals = []os.Signal{syscall.SIGTSTP, syscall.SIGTTIN, syscall.SIGTTOU}

// UnblockStops makes the program start again, in the same process, when it was
// started with a signal of jobSignals blocked, and then returns in a program
// that has none blocked. catatonit, podman's init, blocks them in the program of
// a task, and a child inherits that: Ctrl-Z would stop no job below it.
//
// Go gives a child the mask that the program itself started with, so a change
// of the mask here reaches a child only after an exec. Call it before the
// program reads, opens or starts anything. When the exec fails, the program goes
// on as it is.
func UnblockStops() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var mask unix.Sigset_t
	if unix.PthreadSigmask(unix.SIG_BLOCK, nil, &mask) != nil {
		return
	}
	// A word of Val is 32 or 64 bits wide.
	width := int(unsafe.Sizeof(mask.Val[0])) * 8
	blocked := false
	for _, s := range jobSignals {
		n := int(s.(syscall.Signal)) - 1
		word, bit := &mask.Val[n/width], n%width
		blocked = blocked || *word&(1<<bit) != 0
		*word &^= 1 << bit
	}
	if !blocked || unix.PthreadSigmask(unix.SIG_SETMASK, &mask, nil) != nil {
		return
	}
	if self, err := os.Executable(); err == nil {
		syscall.Exec(self, os.Args, os.Environ())
	}
}

// NotifyChild takes the signals that a program passes on to a child that shares
// its process group and terminal: those of Signals. It takes TSTP, TTIN and
// TTOU too, so that the program stops only when Await sees that its child
// stopped. A signal that the program was started to ignore stays ignored, and
// the child ignores it too.
func NotifyChild() (signals chan os.Signal, stop func()) {
	signals = make(chan os.Signal, 64)
	for _, s := range append(Signals(), jobSignals...) {
		if !signal.Ignored(s) {
			signal.Notify(signals, s)
		}
	}
	return signals, func() { signal.Stop(signals) }
}

// terminal returns the foreground group of the controlling terminal. It asks
// /dev/tty, because each standard stream of a job can be redirected.
func terminal() (group int, ok bool) {
	fd, err := unix.Open("/dev/tty", unix.O_RDONLY|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return 0, false
	}
	defer unix.Close(fd)
	group, err = unix.IoctlGetInt(fd, unix.TIOCGPGRP)
	return group, err == nil
}

// foreground says whether this process is in the foreground of its terminal.
func foreground() bool {
	group, ok := terminal()
	return ok && group == syscall.Getpgrp()
}

// stop stops this process, and returns once it goes on. The signal goes to the
// calling thread, which then runs no further before the stop.
func stop() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	syscall.Tgkill(os.Getpid(), syscall.Gettid(), syscall.SIGSTOP)
}

// Await passes each signal of Signals on to the started cmd, and waits for its
// end. The terminal sends INT, QUIT and WINCH to its whole foreground group, the
// child among it, so that they are not passed on there. It sends TSTP, TTIN and
// TTOU to the child too, and they are never passed on: the program can stop
// before it reads its TSTP, and that TSTP, passed on after a bg or a kill, stops
// the child again. A child that stops on a
// terminal, by Ctrl-Z or by its own act, stops this program too, so that a
// shell sees its job stop and takes the terminal back; when the program goes
// on, so does the child. As the container's first process, the program reaps
// every process that the child leaves.
//
// A stop starts no timer that kills the child: a Ctrl-C is a stop, and an
// interactive program goes on after it.
func Await(cmd *exec.Cmd, signals <-chan os.Signal) syscall.WaitStatus {
	pid, of := cmd.Process.Pid, cmd.Process.Pid
	if os.Getpid() == 1 {
		of = -1
	}
	ended := make(chan syscall.WaitStatus, 1)
	go func() {
		for {
			var ws syscall.WaitStatus
			got, err := syscall.Wait4(of, &ws, syscall.WUNTRACED, nil)
			switch {
			case err == syscall.EINTR:
			case err != nil:
				// The status 1: the child cannot be waited for.
				ended <- syscall.WaitStatus(1 << 8)
				return
			case got != pid:
			case ws.Stopped():
				if _, ok := terminal(); ok {
					stop()
					syscall.Kill(pid, syscall.SIGCONT)
				}
			default:
				ended <- ws
				return
			}
		}
	}()
	for {
		select {
		case ws := <-ended:
			// With no child to stop it, the program writes its last lines also
			// from the background: while it catches TTOU, such a write to a
			// terminal with tostop repeats without end. signal.Reset does not
			// give TTOU its default back.
			signal.Ignore(syscall.SIGTTIN, syscall.SIGTTOU)
			cmd.Process.Release()
			return ws
		case sig := <-signals:
			switch sig {
			case syscall.SIGTSTP, syscall.SIGTTIN, syscall.SIGTTOU:
				// The terminal sends them to the child too.
				continue
			case syscall.SIGINT, syscall.SIGQUIT, syscall.SIGWINCH:
				if foreground() {
					continue
				}
			}
			cmd.Process.Signal(sig)
		}
	}
}

// EndAs gives the exit status of a child that ended with ws. A child that INT,
// TERM, HUP or KILL ended ends this program by the same signal, so that a shell
// sees the end that it would see with no program between; the first process of
// a container ignores it, and gets the status.
func EndAs(ws syscall.WaitStatus) int {
	if ws.Signaled() {
		switch sig := ws.Signal(); sig {
		case syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGKILL:
			signal.Reset(sig)
			syscall.Kill(os.Getpid(), sig)
			time.Sleep(100 * time.Millisecond)
		}
	}
	return statusOf(ws)
}
