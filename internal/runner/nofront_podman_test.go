package runner

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/connectclient/connecttest"
)

// These tests are of what a task gets with no proxy in front of its program.

// run starts the task in, of its id, with no more than MinProcesses, and
// returns its end once it has ended. The task stays until the test stops it.
func (e *podmanEnv) run(t *testing.T, in StartInput) Event {
	t.Helper()
	in.ProcessesMax = MinProcesses
	cursor := e.cursor(t)
	e.start(t, in)
	ev, _ := e.waitEnd(t, cursor, in.ID)
	return ev
}

// A service's task runs the entry point of its image with podman's init before
// it, and no proxy. The image sealab is there, as on an installed host.
func TestPodmanAServicesTaskHasNoProxyProcess(t *testing.T) {
	e := testPodman(t)
	e.withImageSealab(t)
	image := e.buildImage(t, `ENTRYPOINT ["sh","-c","for p in /proc/[0-9]*/cmdline; do tr '\\0' ' ' <$p; echo; done","service"]`)
	id := e.newRun(t)
	if err := os.Mkdir(filepath.Join(e.realms, id, serveDir), 0o700); err != nil {
		t.Fatal(err)
	}
	ev := e.run(t, StartInput{ID: id, Image: image, Serve: true})
	out := string(e.outputOf(t, id))
	if ev.State != "exited" || !strings.HasPrefix(out, initCommandLine) || strings.Contains(out, ProxyName) {
		t.Errorf("the service's task ended %s with the processes %q, want process 1 %q and no %s", showEvents([]Event{ev}), out, initCommandLine, ProxyName)
	}
	e.stop(t, id)
}

// A program that is not found, and one that cannot start, end the task with
// the status 1 of podman's init, which says why in the task's log.
func TestPodmanAProgramThatCannotRunEndsItsTaskWithAReadableLine(t *testing.T) {
	for _, mounted := range []bool{false, true} {
		t.Run(map[bool]string{false: "plain", true: "with the image sealab"}[mounted], func(t *testing.T) {
			e := testPodman(t)
			if mounted {
				e.withImageSealab(t)
			}
			for _, c := range []struct{ program, reason string }{
				{"sealab-no-such-program", "No such file or directory"},
				{"/etc/passwd", "Permission denied"},
			} {
				id := e.newRun(t)
				ev := e.run(t, StartInput{ID: id, Image: testImage, Args: []string{c.program}})
				line := "failed to exec pid1: " + c.reason + "\n"
				log := string(e.errorUntil(t, id, func(got string) bool { return strings.Contains(got, line) }))
				if ev.ExitCode == nil || *ev.ExitCode != 1 || !strings.Contains(log, line) {
					t.Errorf("%s: the task ended %s with the log %q, want status 1 and %q", c.program, showEvents([]Event{ev}), log, line)
				}
				e.stop(t, id)
			}
		})
	}
}

// The init that podman gives a task sets the mask of blocked signals that each
// program of the task inherits. catatonit blocks the three stops of a terminal,
// which a program of sealab unblocks for what it runs. Any other signal that an
// init blocks is one that no program of a task gets. The shell reads its own
// mask, because dash gives a program that it starts an empty one.
func TestCoreATaskHasNoSignalBlockedButTheStopsOfATerminal(t *testing.T) {
	const stops = 1<<(syscall.SIGTSTP-1) | 1<<(syscall.SIGTTIN-1) | 1<<(syscall.SIGTTOU-1)
	shell := []string{"sh", "-c", `while read -r k v; do [ "$k" != SigBlk: ] || echo "$v"; done < /proc/$$/status`}
	e := testPodman(t)
	blocked := func(t *testing.T, args []string) uint64 {
		t.Helper()
		id := e.newRun(t)
		ev := e.run(t, StartInput{ID: id, Image: testImage, Args: args})
		out := string(e.outputOf(t, id))
		mask, err := strconv.ParseUint(strings.TrimSpace(out), 16, 64)
		if ev.State != StateExited || err != nil {
			t.Fatalf("%q: the task ended %s and printed %q; its log: %s", args, showEvents([]Event{ev}), out, e.streamOf(t, id, StreamStderr))
		}
		e.stop(t, id)
		return mask
	}
	if mask := blocked(t, shell); mask&^stops != 0 {
		t.Errorf("the program of a task has the signals %#x blocked, want none but %#x", mask, uint64(stops))
	}
	t.Run("below the proxy", func(t *testing.T) {
		e.withImageSealab(t)
		if mask := blocked(t, append([]string{ProxyName, "--"}, shell...)); mask != 0 {
			t.Errorf("a command of %s has the signals %#x blocked, want none", ProxyName, mask)
		}
	})
}

// A process whose parent has ended is reaped: none stays as a zombie beside a
// program that waits for no child of another. The program here is perl, which
// reaps its own children alone.
func TestPodmanAnOrphanOfATaskIsReaped(t *testing.T) {
	e := testPodman(t)
	const script = `system("(sleep 0.2 &)"); sleep 2;
for (glob("/proc/[0-9]*/stat")) { open(my $f, "<", $_) or next; my $l = <$f>; print "zombie: $l" if $l =~ /\) Z / }
print "looked\n"`
	id := e.newRun(t)
	ev := e.run(t, StartInput{ID: id, Image: testImage, Args: []string{"perl", "-e", script}})
	if out := string(e.outputOf(t, id)); ev.ExitCode == nil || *ev.ExitCode != 0 || out != "looked\n" {
		t.Errorf("the task ended %s and printed %q, want no zombie", showEvents([]Event{ev}), out)
	}
	e.stop(t, id)
}

// harnessRealm gives the task id a realm socket, whose realm holds a model's
// service and a telemetry service, each a stand-in that answers each call with
// an empty object. calls returns the paths of the calls so far.
func (e *podmanEnv) harnessRealm(t *testing.T, id string) (calls func() []string) {
	t.Helper()
	protocols := map[string]string{"/s/messages": "anthropic.com/messages/v1", "/s/telemetry": "opentelemetry.io/otlp/v1"}
	var mu sync.Mutex
	var got []string
	l := connecttest.New(t)
	l.Realm(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method != http.MethodGet:
			mu.Lock()
			got = append(got, r.URL.Path)
			mu.Unlock()
			io.WriteString(w, `{}`)
		case protocols[r.URL.Path] != "":
			json.NewEncoder(w).Encode(map[string]any{"service": r.URL.Path, "protocol": protocols[r.URL.Path], "description": "A stand-in.", "endpoints": []any{}})
		default:
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"code":"not_found","message":"the stand-in holds no such name"}`)
		}
	}))
	// A socket keeps its server under its new name.
	if err := os.Rename(l.Socket, filepath.Join(e.realms, id, "sealab.sock")); err != nil {
		t.Fatal(err)
	}
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), got...)
	}
}

// claudeImage makes an image whose program claude is script, at the path where
// the front of Claude Code looks first. It stands for Claude Code.
func (e *podmanEnv) claudeImage(t *testing.T, script string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return e.makeImage(t, strings.NewReader("FROM "+testImage+"\nCOPY --chmod=0755 claude /usr/local/libexec/sealab/claude\n"), func(image string) []string {
		return []string{"build", "--pull=never", "--network=none", "--tag=" + image, "--file=-", dir}
	})
}

// standInClaude calls the model and sends a trace at the addresses that its
// environment names, as Claude Code does, prints the processes of the task on
// its standard error, and ends with the result event of a task. It is Perl,
// because the image has no curl. It leaves Claude Code itself untried: what
// that program does with the variables, and its own processes.
const standInClaude = `#!/usr/bin/perl
use Socket qw(AF_UNIX AF_INET SOCK_STREAM pack_sockaddr_un pack_sockaddr_in inet_aton);
sub post {
	my ($sock, $path, $body) = @_;
	syswrite($sock, "POST $path HTTP/1.1\r\nHost: localhost\r\nContent-Type: application/json\r\nContent-Length: " . length($body) . "\r\nConnection: close\r\n\r\n$body");
	local $/;
	my ($status) = <$sock> =~ m{^HTTP/1\.1 (\d+)};
	return $status // "none";
}
my ($m, $o);
socket($m, AF_UNIX, SOCK_STREAM, 0) && connect($m, pack_sockaddr_un($ENV{ANTHROPIC_UNIX_SOCKET})) or die "the model's address: $!\n";
my $model = post($m, "/v1/messages", '{"messages":"sealabtask"}');
my ($port) = ($ENV{OTEL_EXPORTER_OTLP_ENDPOINT} // "") =~ /:(\d+)$/ or die "no address of OTLP\n";
socket($o, AF_INET, SOCK_STREAM, 0) && connect($o, pack_sockaddr_in($port, inet_aton("127.0.0.1"))) or die "the address of OTLP: $!\n";
my $trace = post($o, "/v1/traces", '{"resourceSpans":[]}');
for (glob("/proc/[0-9]*/cmdline")) { open(my $f, "<", $_) or next; local $/; my $l = <$f>; $l =~ tr/\0/ /; print STDERR "process: $l\n" }
print "{\"type\":\"result\",\"result\":\"model $model telemetry $trace\"}\n";
`

// claude as the program of a task reaches its model and sends its telemetry
// through its front, with no proxy in front of it.
func TestPodmanClaudeReachesItsModelWithNoProxyInFront(t *testing.T) {
	e := testPodman(t)
	e.withImageSealab(t)
	image := e.claudeImage(t, standInClaude)
	id := e.newRun(t)
	calls := e.harnessRealm(t, id)
	ev := e.run(t, StartInput{ID: id, Image: image, Args: []string{"claude", "Say a word."}})
	out := string(e.outputOf(t, id))
	log := string(e.errorUntil(t, id, func(got string) bool { return strings.Contains(got, "process: ") }))
	if ev.ExitCode == nil || *ev.ExitCode != 0 || out != "model 200 telemetry 200\n" {
		t.Errorf("the task ended %s and printed %q; its log: %s", showEvents([]Event{ev}), out, log)
	}
	want := []string{"/s/messages/Messages", "/s/telemetry/Traces"}
	if got := calls(); strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("the realm got the calls %q, want %q", got, want)
	}
	if !strings.Contains(log, "process: "+initCommandLine) || strings.Contains(log, ProxyName) {
		t.Errorf("the processes of the task, want podman's init and no %s: %s", ProxyName, log)
	}
	e.stop(t, id)
}

// A harness that ignores TERM is killed at the end of stopGrace, by the stop of
// its unit: no program in front of it starts a timer of its own.
func TestPodmanAHarnessThatIgnoresTermIsKilledAtTheUnitsStopBound(t *testing.T) {
	e := testPodman(t)
	e.withImageSealab(t)
	image := e.claudeImage(t, "#!/bin/sh\ntrap '' TERM\necho ready >&2\nexec sleep 300\n")
	id := e.newRun(t)
	e.harnessRealm(t, id)
	e.start(t, StartInput{ID: id, Image: image, Args: []string{"claude", "Say a word."}, ProcessesMax: MinProcesses})
	ready := func(got string) bool { return strings.Contains(got, "ready\n") }
	if log := string(e.errorUntil(t, id, ready)); !ready(log) {
		t.Fatalf("the harness did not start; the log: %s", log)
	}
	began := time.Now()
	if !stopTask(t, e.h, "/", id) {
		t.Fatalf("the stop of %s is not done", id)
	}
	// podman waits stopGrace before it kills; the half second is the slack
	// of the two clocks.
	if took := time.Since(began); took < stopGrace-500*time.Millisecond || took >= stopStepTimeout {
		t.Errorf("the stop took %v, want %v to %v", took, stopGrace, stopStepTimeout)
	}
	if task := e.waitState(t, id, StateStopped, 30*time.Second); task.ExitCode == nil || *task.ExitCode != 137 {
		t.Errorf("the task is %s, want stopped with status 137", show(task))
	}
	e.stop(t, id)
}
