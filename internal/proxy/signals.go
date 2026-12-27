package proxy

import (
	"os"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// The real-time signals of Linux, as podman numbers them: from 34 to 64. Go
// takes 34 for itself, so a program in Go catches those from 35.
const (
	sigRTMin    = syscall.Signal(34)
	sigRTCaught = syscall.Signal(35)
	sigRTMax    = syscall.Signal(64)
)

// Signals are the signals that the proxy takes and passes on to the command.
func Signals() []os.Signal {
	signals := []os.Signal{syscall.SIGTERM, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGHUP, syscall.SIGUSR1, syscall.SIGUSR2, syscall.SIGWINCH}
	for s := sigRTCaught; s <= sigRTMax; s++ {
		signals = append(signals, s)
	}
	return signals
}

// stops says whether sig asks the command to end. The other signals can ask for
// a reload.
func stops(sig os.Signal) bool {
	return sig == syscall.SIGTERM || sig == syscall.SIGINT || sig == syscall.SIGQUIT
}

// pendingStop takes each signal that waits, and returns the first that is a
// stop, or nil. It drops the others: the command did not start, and reads its
// files at its start.
func pendingStop(signals <-chan os.Signal) os.Signal {
	for {
		select {
		case sig := <-signals:
			if stops(sig) {
				return sig
			}
		default:
			return nil
		}
	}
}

// ParseSignal returns the signal that name gives, in the forms of a STOPSIGNAL
// of an image: a number, or a name with or without SIG, such as SIGWINCH, quit
// or SIGRTMIN+3.
func ParseSignal(name string) (syscall.Signal, bool) {
	if n, err := strconv.ParseUint(name, 10, 8); err == nil {
		s := syscall.Signal(n)
		return s, s >= 1 && s <= sigRTMax
	}
	short := strings.TrimPrefix(strings.ToUpper(name), "SIG")
	for _, rt := range []struct {
		word, sign string
		from       syscall.Signal
		direction  int
	}{{"RTMIN", "+", sigRTMin, 1}, {"RTMAX", "-", sigRTMax, -1}} {
		rest, ok := strings.CutPrefix(short, rt.word)
		if !ok {
			continue
		}
		if rest == "" {
			return rt.from, true
		}
		digits, ok := strings.CutPrefix(rest, rt.sign)
		n, err := strconv.ParseUint(digits, 10, 8)
		if !ok || err != nil || n > uint64(sigRTMax-sigRTMin) {
			return 0, false
		}
		return rt.from + syscall.Signal(rt.direction*int(n)), true
	}
	// unix.SignalNum does not know the second names of signals.
	if s, ok := map[string]syscall.Signal{"IOT": syscall.SIGIOT, "CLD": syscall.SIGCLD, "POLL": syscall.SIGPOLL}[short]; ok {
		return s, true
	}
	s := unix.SignalNum("SIG" + short)
	return s, s != 0
}
