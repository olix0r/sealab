package proxy

import (
	"context"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// defaults keeps the signals at their default for the commands that a test
// starts: a shell cannot trap a signal that it inherits as ignored, as INT and
// QUIT of a test that runs in the background.
func defaults(t *testing.T) {
	t.Helper()
	ch := make(chan os.Signal, 64)
	signal.Notify(ch, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGHUP, syscall.SIGTERM)
	t.Cleanup(func() { signal.Stop(ch) })
}

// started runs the proxy with a command and returns, once the command wrote the
// file ready, the channel of its signals and that of its status.
func (r *run) started(t *testing.T) (chan os.Signal, chan int) {
	t.Helper()
	defaults(t)
	signals := make(chan os.Signal, 4)
	r.c.Signals = signals
	done := make(chan int, 1)
	go func() {
		status, _ := Run(context.Background(), r.c)
		done <- status
	}()
	waitFor(t, r.path("ready"))
	return signals, done
}

func result(t *testing.T, done chan int) int {
	t.Helper()
	select {
	case status := <-done:
		return status
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not end")
		return 0
	}
}

// A command that records its signal, and goes on until the file go is there. It
// bounds itself, so that a kill that does not come leaves no process behind.
func recording(signal string) string {
	return `trap 'echo got > "$DIR/got"' ` + signal + `; : > "$DIR/ready"
i=0; while [ ! -e "$DIR/go" ] && [ $i -lt 250 ]; do sleep 0.02; i=$((i+1)); done; exit 3`
}

// TERM, INT and QUIT ask the program to end, and start the wait before the
// kill. The others can ask for a reload, and start no wait.
func TestOnlyAStopStartsTheWaitBeforeTheKill(t *testing.T) {
	for _, c := range []struct {
		sig   syscall.Signal
		trap  string
		stops bool
	}{
		{syscall.SIGTERM, "TERM", true},
		{syscall.SIGINT, "INT", true},
		{syscall.SIGQUIT, "QUIT", true},
		{syscall.SIGHUP, "HUP", false},
		{syscall.SIGUSR1, "USR1", false},
		{syscall.SIGUSR2, "USR2", false},
		{syscall.SIGWINCH, "WINCH", false},
		{syscall.Signal(37), "37", false},
	} {
		sock := servicetest.Listen(t, holdsAnthropic(anthropicService))
		r := newRun(t, sock, recording(c.trap))
		r.c.KillAfter = 200 * time.Millisecond
		signals, done := r.started(t)
		signals <- c.sig
		waitFor(t, r.path("got"))
		time.Sleep(600 * time.Millisecond)
		os.WriteFile(r.path("go"), nil, 0o644)
		want := 3
		if c.stops {
			want = 128 + int(syscall.SIGKILL)
		}
		if status := result(t, done); status != want {
			t.Errorf("%s: status %d, want %d", c.trap, status, want)
		}
	}
}

// With a stop signal the command gets it in the place of TERM, and the wait
// before the kill starts all the same. A signal that is no TERM stays as it is.
func TestTheStopSignalTakesThePlaceOfTERM(t *testing.T) {
	sock := servicetest.Listen(t, holdsAnthropic(anthropicService))
	const script = `trap 'exit 7' WINCH; trap 'exit 8' TERM; trap 'exit 9' INT; : > "$DIR/ready"
i=0; while [ $i -lt 250 ]; do sleep 0.02; i=$((i+1)); done; exit 3`
	for sig, want := range map[syscall.Signal]int{syscall.SIGTERM: 7, syscall.SIGINT: 9} {
		r := newRun(t, sock, script)
		r.c.StopSignal = syscall.SIGWINCH
		signals, done := r.started(t)
		signals <- sig
		if status := result(t, done); status != want {
			t.Errorf("%v: status %d, want %d", sig, status, want)
		}
	}
	// A command that ignores the stop signal is killed.
	r := newRun(t, sock, `trap '' WINCH; : > "$DIR/ready"; i=0; while [ $i -lt 250 ]; do sleep 0.02; i=$((i+1)); done; exit 3`)
	r.c.StopSignal, r.c.KillAfter = syscall.SIGWINCH, 200*time.Millisecond
	signals, done := r.started(t)
	signals <- syscall.SIGTERM
	if status := result(t, done); status != 128+int(syscall.SIGKILL) {
		t.Errorf("a command that ignores the stop signal: status %d", status)
	}
}

// Before the command starts, TERM, INT and QUIT end the run, and the proxy
// drops the others: the command reads its files at its start.
func TestBeforeTheStartOnlyAStopEndsTheRun(t *testing.T) {
	sock := servicetest.Listen(t, holdsAnthropic(anthropicService))
	for sig, stops := range map[syscall.Signal]bool{
		syscall.SIGTERM: true, syscall.SIGINT: true, syscall.SIGQUIT: true,
		syscall.SIGHUP: false, syscall.SIGUSR1: false, syscall.SIGWINCH: false, syscall.Signal(37): false,
	} {
		r := newRun(t, sock, `: > "$DIR/ran"; exit 9`)
		signals := make(chan os.Signal, 4)
		r.c.Signals = signals
		r.c.beforeStart = func() { signals <- sig }
		status, err := r.runBounded(t)
		want := 9
		if stops {
			want = 128 + int(sig)
		}
		if err != nil || status != want || r.ran() == stops {
			t.Errorf("%v: status %d, %v, ran %v", sig, status, err, r.ran())
		}
	}
}

// A signal that is no stop does not end the read of the realm either.
func TestAReloadDuringTheReadLeavesTheStartToGoOn(t *testing.T) {
	release := make(chan struct{})
	holds := holdsAnthropic(anthropicService)
	sock := servicetest.Listen(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
		holds.ServeHTTP(w, r)
	}))
	r := newRun(t, sock, `: > "$DIR/ran"; exit 4`)
	signals := make(chan os.Signal, 4)
	r.c.Signals = signals
	done := make(chan int, 1)
	go func() {
		status, _ := Run(context.Background(), r.c)
		done <- status
	}()
	time.Sleep(100 * time.Millisecond)
	signals <- syscall.SIGHUP
	time.Sleep(100 * time.Millisecond)
	close(release)
	if status := result(t, done); status != 4 || !r.ran() {
		t.Errorf("status %d, ran %v", status, r.ran())
	}
}

func TestParseSignalReadsTheFormsOfAStopSignalOfAnImage(t *testing.T) {
	for name, want := range map[string]syscall.Signal{
		"SIGWINCH": syscall.SIGWINCH, "WINCH": syscall.SIGWINCH, "sigquit": syscall.SIGQUIT,
		"SIGINT": syscall.SIGINT, "15": syscall.SIGTERM, "64": 64,
		"SIGRTMIN": 34, "SIGRTMIN+3": 37, "RTMAX": 64, "SIGRTMAX-1": 63,
		"SIGIOT": syscall.SIGABRT, "CLD": syscall.SIGCHLD, "sigpoll": syscall.SIGIO,
	} {
		if got, ok := ParseSignal(name); !ok || got != want {
			t.Errorf("ParseSignal(%q) = %d, %v; want %d", name, got, ok, want)
		}
	}
	for _, name := range []string{"", "SIG", "SIGNONE", "0", "65", "-1", "+3", "SIGRTMIN+31", "SIGRTMAX-31", "SIGRTMIN-1", "SIGRTMIN+", "RTMIN+x"} {
		if got, ok := ParseSignal(name); ok {
			t.Errorf("ParseSignal(%q) = %d, want none", name, got)
		}
	}
}
