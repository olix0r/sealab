package cli

import (
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// The command sends each signal to its parent, which is the proxy, and ends with
// 7 when the signal comes back to it. The test takes the signals too, so that
// one that the proxy does not pass on ends no process of the test.
func TestTheProxyTakesEachSignalThatItPassesOn(t *testing.T) {
	guard := make(chan os.Signal, 64)
	all := []syscall.Signal{syscall.SIGTERM, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGHUP,
		syscall.SIGUSR1, syscall.SIGUSR2, syscall.SIGWINCH, 35, 37, 64}
	for _, sig := range all {
		signal.Notify(guard, sig)
	}
	t.Cleanup(func() { signal.Stop(guard) })
	script := func(send, trap syscall.Signal) string {
		return `trap 'exit 7' ` + strconv.Itoa(int(trap)) + `; kill -` + strconv.Itoa(int(send)) + ` $PPID
i=0; while [ $i -lt 100 ]; do sleep 0.02; i=$((i+1)); done; exit 1`
	}
	for _, sig := range all {
		if status, _, errs := proxyRun(t, "--", "sh", "-c", script(sig, sig)); status != 7 {
			t.Errorf("signal %d: status %d, stderr %q", sig, status, errs)
		}
	}
	// --stop-signal gives the command that signal in the place of TERM.
	for _, args := range [][]string{{"--stop-signal", "SIGWINCH"}, {"--stop-signal=WINCH"}} {
		args = append(args, "--", "sh", "-c", script(syscall.SIGTERM, syscall.SIGWINCH))
		if status, _, errs := proxyRun(t, args...); status != 7 {
			t.Errorf("%q: status %d, stderr %q", args, status, errs)
		}
	}
}

func TestAStopSignalThatTheProxyDoesNotKnowIsAUsageError(t *testing.T) {
	for _, args := range [][]string{
		{"--stop-signal", "SIGNONE", "--", "echo", "ran"},
		{"--stop-signal=", "--", "echo", "ran"},
		{"--stop-signal"},
	} {
		status, out, errs := proxyRun(t, args...)
		if status != 2 || out != "" || !strings.HasPrefix(errs, "sealab-proxy: ") || !strings.Contains(errs, "--stop-signal") || strings.Count(errs, "\n") != 1 {
			t.Errorf("%q: status %d, stdout %q, stderr %q", args, status, out, errs)
		}
	}
}
