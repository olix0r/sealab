package front

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"tangled.org/olix0r.net/sealab/internal/connectclient/connecttest"
	"tangled.org/olix0r.net/sealab/internal/find/findtest"
	"tangled.org/olix0r.net/sealab/service"
)

// post is a stand-in's call of the address that its front gave it: Claude Code
// and agy get theirs in a variable, and Codex in a setting of its arguments.
func post(name string) string {
	switch name {
	case "claude":
		return `curl -sS --unix-socket "$ANTHROPIC_UNIX_SOCKET" -d '{}' http://localhost/v1/messages >> "$REC/answers"` + "\n"
	case "codex":
		return `base=$(printf '%s\n' "$@" | sed -n 's/^model_providers\.sealab\.base_url="\(.*\)"$/\1/p' | tail -n 1)
curl -sS -d '{}' "$base/responses" >> "$REC/answers"
`
	}
	return `curl -sS -d '{}' "$CLOUD_CODE_URL/v1internal:generateContent" >> "$REC/answers"` + "\n"
}

// calls are the calls that reach the realm for post.
var calls = map[string]string{
	"claude": "POST /s/messages/Messages",
	"codex":  "POST /s/responses/Responses",
	"agy":    "POST /s/agy/GenerateContent",
}

// script puts script in the place of the stand-in of name.
func (f *fixture) script(t *testing.T, name, script string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.libexec, name), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
}

// A front serves the address of its kind and that of OTLP itself while the
// harness runs, and removes them after it.
func TestAFrontServesItsAddressesInATaskWithNoProxy(t *testing.T) {
	for _, name := range frontNames {
		for _, args := range [][]string{{"task"}, {"--version"}} {
			f := standIn(t, "")
			f.script(t, name, recorder+post(name)+
				`curl -sS -d '{}' "$OTEL_EXPORTER_OTLP_ENDPOINT/v1/traces" >> "$REC/answers"`+"\n"+`echo $PPID > "$REC/ppid"`+"\n")
			cmd := f.command(t, name, goodEnv, args...)
			r := finish(t, cmd)
			if r.status != 0 || r.stderr != "" {
				t.Fatalf("%s %q: status %d, stderr %q", name, args, r.status, r.stderr)
			}
			if f.realm.Count(calls[name]) != 1 || f.realm.Count("POST /s/telemetry/Traces") != 1 {
				t.Errorf("%s %q: the realm saw %v", name, args, f.realm.Seen())
			}
			if got := strings.TrimSpace(f.read(t, "ppid")); got != strconv.Itoa(cmd.Process.Pid) {
				t.Errorf("%s %q: the parent of the harness is %s, and the front %d", name, args, got, cmd.Process.Pid)
			}
			if left, err := filepath.Glob(filepath.Join(f.dir, "*.sock")); err != nil || len(left) != 0 {
				t.Errorf("%s %q: the sockets %q stay, %v", name, args, left, err)
			}
		}
	}
}

// Each front serves addresses of its own: two of one task, with no proxy below
// them, each reach the model, and the one that ends takes nothing from the
// other.
func TestAFrontKeepsItsAddressAfterAnotherFrontOfTheTaskEnds(t *testing.T) {
	for _, name := range frontNames {
		for _, args := range [][]string{{"task"}, {"--x"}} {
			f := standIn(t, "")
			f.script(t, name, `: > "$REC/up-$N"
while [ ! -e "$REC/go-$N" ]; do sleep 0.01; done
curl -sS -d '{}' "$OTEL_EXPORTER_OTLP_ENDPOINT/v1/traces" >> "$REC/answers"
`+post(name))
			var cmds [2]*exec.Cmd
			var errs [2]syncBuffer
			for i := range cmds {
				n := strconv.Itoa(i + 1)
				cmds[i] = f.command(t, name, append(slices.Clone(goodEnv), "N="+n), args...)
				cmds[i].Stderr = &errs[i]
				if err := cmds[i].Start(); err != nil {
					t.Fatal(err)
				}
				f.waitFor(t, cmds[i], "up-"+n)
			}
			for i, cmd := range cmds {
				if err := os.WriteFile(filepath.Join(f.rec, "go-"+strconv.Itoa(i+1)), nil, 0o600); err != nil {
					t.Fatal(err)
				}
				if r := await(t, cmd, func() (string, string) { return "", errs[i].String() }); r.status != 0 || r.stderr != "" {
					t.Errorf("%s %q: front %d: status %d, stderr %q", name, args, i+1, r.status, r.stderr)
				}
			}
			if n := f.realm.Count(calls[name]); n != 2 {
				t.Errorf("%s %q: %d calls reached the realm, want one of each front", name, args, n)
			}
			if n := f.realm.Count("POST /s/telemetry/Traces"); n != 2 {
				t.Errorf("%s %q: %d exports reached the realm, want one of each front", name, args, n)
			}
		}
	}
}

// The inner harness inherits the addresses that the environment of the outer
// one names, and the outer harness calls its own again after the inner one
// ended. Codex gets the address of its kind in its arguments, so the inner one
// has its own.
func TestAHarnessStartedInsideAHarnessInheritsTheOuterAddresses(t *testing.T) {
	for _, name := range frontNames {
		f := standIn(t, "")
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		inner := filepath.Join(t.TempDir(), name)
		link(t, self, inner)
		// DEPTH ends the recursion: the inner harness is the same script.
		f.script(t, name, `echo "$ANTHROPIC_UNIX_SOCKET $CLOUD_CODE_URL $OTEL_EXPORTER_OTLP_ENDPOINT" >> "$REC/addresses"
if [ -z "$DEPTH" ]; then
DEPTH=1 "$INNER" inner || exit 5
fi
`+post(name))
		r := f.run(t, name, append(slices.Clone(goodEnv), "INNER="+inner), "outer")
		if r.status != 0 {
			t.Fatalf("%s: status %d, stderr %q", name, r.status, r.stderr)
		}
		if n := f.realm.Count(calls[name]); n != 2 {
			t.Errorf("%s: %d calls, want one of each harness; %s", name, n, r.stderr)
		}
		if got := strings.Split(strings.TrimSpace(f.read(t, "addresses")), "\n"); len(got) != 2 || strings.TrimSpace(got[0]) != strings.TrimSpace(got[1]) {
			t.Errorf("%s: the addresses of the two harnesses are %q, want those of the outer one", name, got)
		}
	}
}

// A front names each thing that keeps it from serving the address of its
// kind, and a start with other arguments goes on with no line.
func TestAFrontNamesWhatKeepsItFromItsAddress(t *testing.T) {
	for name, c := range map[string]struct {
		env    string
		socket string
		status int
		line   string
		starts bool
	}{
		"a variable that is no path": {
			env: "SEALAB_PROXY_ANTHROPIC_SERVICE=/a//b", status: 2,
			line: "SEALAB_PROXY_ANTHROPIC_SERVICE", starts: true,
		},
		"another protocol": {
			env: "SEALAB_PROXY_ANTHROPIC_SERVICE=/s/responses", status: 1,
			line: "openai.com/responses/v1", starts: true,
		},
		"no realm socket": {socket: "/nonexistent/sealab.sock", status: 1, line: "cannot reach the realm socket"},
	} {
		f := standIn(t, recorder)
		if c.socket != "" {
			f.socket = c.socket
		}
		env := append(slices.Clone(goodEnv), c.env)
		r := f.run(t, "claude", env, "task")
		if r.status != c.status || !strings.HasPrefix(r.stderr, "claude: ") || strings.Count(r.stderr, "\n") != 1 || !strings.Contains(r.stderr, c.line) || f.ran() {
			t.Errorf("%s: status %d, stderr %q, harness ran %v", name, r.status, r.stderr, f.ran())
		}
		if name == "another protocol" && !strings.Contains(r.stderr, "anthropic.com/messages/v1") {
			t.Errorf("%s: stderr %q names one protocol", name, r.stderr)
		}
		if !c.starts {
			continue
		}
		if r := f.run(t, "claude", env, "--version"); r.status != 0 || r.stderr != "" || !f.ran() {
			t.Errorf("%s, --version: status %d, stderr %q, harness ran %v", name, r.status, r.stderr, f.ran())
		}
	}
}

// failingCalls puts before the fixture's realm one that answers each call with
// an error of sealab's own.
func failingCalls(t *testing.T, realm *findtest.Stand) (socket string) {
	t.Helper()
	l := connecttest.New(t)
	l.Realm(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			service.WriteError(w, service.Errorf(service.Unavailable, "the stand-in is down"))
			return
		}
		realm.ServeHTTP(w, r)
	}))
	return l.Socket
}

// A harness that fails gets the lines about the calls that failed after it, and
// one that ends with 0 gets none.
func TestAFrontWritesTheNotesOfAHarnessThatFails(t *testing.T) {
	for _, status := range []int{0, 3} {
		for _, args := range [][]string{{"task"}, {"--version"}} {
			f := standIn(t, "")
			f.script(t, "claude", post("claude")+"exit "+strconv.Itoa(status)+"\n")
			f.socket = failingCalls(t, f.realm)
			r := f.run(t, "claude", goodEnv, args...)
			noted := strings.Contains(r.stderr, "sealab-proxy: ") && strings.Contains(r.stderr, "the stand-in is down")
			if r.status != status || noted != (status != 0) {
				t.Errorf("%q: status %d, stderr %q", args, r.status, r.stderr)
			}
		}
	}
}

// ptyPair opens a new pseudo-terminal.
func ptyPair(t *testing.T) (master, slave *os.File) {
	t.Helper()
	m, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skip("no pseudo-terminal:", err)
	}
	t.Cleanup(func() { m.Close() })
	if err := unix.IoctlSetPointerInt(int(m.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetInt(int(m.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	s, err := os.OpenFile("/dev/pts/"+strconv.Itoa(n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return m, s
}

// onTerminal starts cmd as the leader of a session whose controlling terminal
// is a new pseudo-terminal, as a shell starts a job in the foreground, and
// returns the other end.
func onTerminal(t *testing.T, cmd *exec.Cmd) (master *os.File, output func() string) {
	t.Helper()
	m, s := ptyPair(t)
	var mu sync.Mutex
	var out bytes.Buffer
	go func() {
		buf := make([]byte, 1024)
		for {
			n, err := m.Read(buf)
			mu.Lock()
			out.Write(buf[:n])
			mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = s, s, s
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
	return m, func() string {
		mu.Lock()
		defer mu.Unlock()
		return out.String()
	}
}

// waitStatus waits, under a bound, for the next change of the process of cmd:
// its end, or a stop.
func waitStatus(t *testing.T, cmd *exec.Cmd) syscall.WaitStatus {
	t.Helper()
	for range 1000 {
		var ws syscall.WaitStatus
		pid, err := syscall.Wait4(cmd.Process.Pid, &ws, syscall.WUNTRACED|syscall.WNOHANG, nil)
		if err != nil {
			t.Fatal(err)
		}
		if pid == cmd.Process.Pid {
			return ws
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the front did not stop or end")
	return 0
}

// holdHarness records its parent, its process group and the terminal's, each
// INT and WINCH, and ends with 7 when $REC/go is there. It waits with no child:
// a shell that waits for one runs a trap once for two INT that come meanwhile.
const holdHarness = `trap 'echo INT >> "$REC/ints"' INT
trap 'stty size < /dev/tty >> "$REC/size"' WINCH
cut -d' ' -f4,5,8 /proc/$$/stat > "$REC/groups"
: > "$REC/up"
while [ ! -e "$REC/go" ]; do :; done
exit 7
`

// podman's init blocks the stops of a terminal in the program of a task, and a
// program inherits that. The harness of a front has none blocked, so that
// Ctrl-Z stops it, and the front stays the process that was started.
//
// The shell reads its own mask: dash gives a program that it starts an empty one.
func TestAHarnessHasNoBlockedStop(t *testing.T) {
	const readMask = `while read -r k v; do [ "$k" != SigBlk: ] || echo "$v"; done < /proc/$$/status`
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	blocked := filepath.Join(t.TempDir(), "blocked")
	link(t, self, blocked)
	for _, name := range frontNames {
		for _, args := range [][]string{{"task"}, {"--x"}} {
			f := standIn(t, readMask+` > "$REC/mask"; echo $PPID > "$REC/ppid"`+"\n")
			cmd := f.command(t, name, goodEnv, args...)
			cmd.Args = append([]string{"blocked", cmd.Path, name}, args...)
			cmd.Path = blocked
			if r := finish(t, cmd); r.status != 0 {
				t.Fatalf("%s %q: status %d, stderr %q", name, args, r.status, r.stderr)
			}
			if got := f.read(t, "mask"); got != "0000000000000000\n" {
				t.Errorf("%s %q: the harness has %q", name, args, got)
			}
			if got := strings.TrimSpace(f.read(t, "ppid")); got != strconv.Itoa(cmd.Process.Pid) {
				t.Errorf("%s %q: the parent of the harness is %s, and the front %d", name, args, got, cmd.Process.Pid)
			}
		}
	}
}

// shellJob is a shell with job control that runs its arguments as a job, records
// the status when the job stops, puts it in the foreground again, and records
// the status of its end.
const shellJob = `set -m
"$@"
echo $? > "$REC/stopped"
fg > /dev/null
echo $? > "$REC/status"
`

// redirectedJob is shellJob for a job with no standard stream on the terminal.
const redirectedJob = `set -m
"$@" </dev/null >/dev/null 2>&1
echo $? > "$REC/stopped"
fg > /dev/null
echo $? > "$REC/status"
`

// backgroundJob starts its arguments as a job in the background, waits until
// the job stops, puts it in the foreground once, and records the status.
const backgroundJob = `set -m
"$@" &
while [ -z "$(jobs -ps)" ]; do sleep 0.05; done
sleep 0.3
fg > /dev/null
echo $? > "$REC/status"
`

// eventually waits for the file name of the record to hold want.
func (f *fixture) eventually(t *testing.T, name, want string) {
	t.Helper()
	var got []byte
	for range 500 {
		got, _ = os.ReadFile(filepath.Join(f.rec, name))
		if string(got) == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s holds %q, want %q", name, got, want)
}

// A front that serves an address stays between the terminal and an interactive
// harness. The harness stays in the foreground, gets each Ctrl-C once, each
// change of the window's size, stops and goes on with the front, and gives the
// front its status.
func TestAnInteractiveFrontKeepsTheTerminal(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is missing")
	}
	for _, name := range frontNames {
		f := standIn(t, holdHarness)
		cmd := f.command(t, name, nil)
		cmd.Path, cmd.Args = bash, []string{"bash", "--norc", "--noprofile", "-c", shellJob, "bash", cmd.Path}
		m, output := onTerminal(t, cmd)
		f.waitFor(t, cmd, "up")
		// The front leads the foreground group, and the harness is its child in
		// that group.
		if g := strings.Fields(f.read(t, "groups")); len(g) != 3 || g[0] != g[1] || g[1] != g[2] {
			t.Errorf("%s: the parent, the group and the foreground group are %v, want one number", name, g)
		}
		io.WriteString(m, "\x03")
		f.eventually(t, "ints", "INT\n")
		if err := unix.IoctlSetWinsize(int(m.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Row: 33, Col: 99}); err != nil {
			t.Fatal(err)
		}
		f.eventually(t, "size", "33 99\n")
		io.WriteString(m, "\x1a")
		// 147 is 128 and SIGSTOP: the shell saw its job stop.
		f.eventually(t, "stopped", "147\n")
		// The second Ctrl-C shows that the front and the harness go on.
		time.Sleep(200 * time.Millisecond)
		io.WriteString(m, "\x03")
		f.eventually(t, "ints", "INT\nINT\n")
		os.WriteFile(filepath.Join(f.rec, "go"), nil, 0o600)
		if ws := waitStatus(t, cmd); !ws.Exited() {
			t.Errorf("%s: the shell did not end: %v, %s", name, ws, output())
		}
		f.eventually(t, "status", "7\n")
	}
}

// A front whose standard streams are all redirected has a terminal still: Ctrl-Z
// stops the job, and one Ctrl-C reaches the harness once.
func TestARedirectedFrontKeepsTheJobOfItsTerminal(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is missing")
	}
	for _, c := range [][]string{{"claude", "-p", "x"}, {"claude", "a task"}, {"codex", "--x"}} {
		f := standIn(t, holdHarness)
		cmd := f.command(t, c[0], goodEnv, c[1:]...)
		cmd.Args = append([]string{"bash", "--norc", "--noprofile", "-c", redirectedJob, "bash", cmd.Path}, c[1:]...)
		cmd.Path = bash
		m, output := onTerminal(t, cmd)
		f.waitFor(t, cmd, "up")
		io.WriteString(m, "\x03")
		f.eventually(t, "ints", "INT\n")
		time.Sleep(200 * time.Millisecond)
		f.eventually(t, "ints", "INT\n")
		io.WriteString(m, "\x1a")
		f.eventually(t, "stopped", "147\n")
		os.WriteFile(filepath.Join(f.rec, "go"), nil, 0o600)
		if ws := waitStatus(t, cmd); !ws.Exited() {
			t.Errorf("%q: the shell did not end: %v, %s", c, ws, output())
		}
		f.eventually(t, "status", "7\n")
	}
}

// resumedJob is a shell with job control that runs its arguments as a job and,
// when the job stops, runs then on it and records the status of its next
// change: a stop, or its end.
func resumedJob(redirect, then string) string {
	return `set -m
"$@" ` + redirect + `
echo $? > "$REC/stopped"
` + then + `
wait %1
echo $? > "$REC/status"
`
}

// slowHarness is holdHarness for a harness that takes a while to end at TERM.
const slowHarness = `trap 'sleep 0.3; exit 5' TERM
` + holdHarness

// After Ctrl-Z, bg lets the front and its harness go on in the background, and
// kill ends both. Each case repeats, because the TSTP of the Ctrl-Z can reach
// the front's loop before or after the front stops. The shell sleeps after the
// kill: a wait that follows at once can find the job stopped still.
func TestAStoppedFrontGoesOnAfterBgAndEndsAfterKill(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is missing")
	}
	for _, c := range []struct {
		args                   []string
		redirect, then, status string
	}{
		// The harness sees go only after the front had time to stop it again.
		{[]string{"--x"}, "", `bg > /dev/null; sleep 0.3; : > "$REC/go"`, "7\n"},
		{[]string{"-p", "x"}, "</dev/null >/dev/null 2>&1", `bg > /dev/null; sleep 0.3; : > "$REC/go"`, "7\n"},
		// 5 is the status of the harness's own end at TERM.
		{[]string{"--x"}, "", `kill %1; sleep 0.1`, "5\n"},
		{[]string{"-p", "x"}, "</dev/null >/dev/null 2>&1", `kill %1; sleep 0.1`, "5\n"},
	} {
		for run := range 24 {
			f := standIn(t, slowHarness)
			cmd := f.command(t, "claude", goodEnv, c.args...)
			cmd.Args = append([]string{"bash", "--norc", "--noprofile", "-c", resumedJob(c.redirect, c.then), "bash", cmd.Path}, c.args...)
			cmd.Path = bash
			m, output := onTerminal(t, cmd)
			f.waitFor(t, cmd, "up")
			io.WriteString(m, "\x1a")
			if ws := waitStatus(t, cmd); !ws.Exited() {
				t.Fatalf("%q, %s: run %d: the shell did not end: %v, %s", c.args, c.then, run, ws, output())
			}
			if got := f.read(t, "status"); got != c.status {
				t.Errorf("%q, %s: run %d: status %q, want %q: %s", c.args, c.then, run, got, c.status, output())
				break
			}
		}
	}
}

// A harness that reads the terminal in the background stops with its front,
// and one fg resumes both.
func TestOneFgResumesAFrontThatReadTheTerminalInTheBackground(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is missing")
	}
	for _, name := range frontNames {
		f := standIn(t, "read -r line < /dev/tty\nexit 7\n")
		cmd := f.command(t, name, nil)
		cmd.Path, cmd.Args = bash, []string{"bash", "--norc", "--noprofile", "-c", backgroundJob, "bash", cmd.Path}
		m, output := onTerminal(t, cmd)
		io.WriteString(m, "a line\n")
		if ws := waitStatus(t, cmd); !ws.Exited() {
			t.Errorf("%s: the shell did not end: %v, %s", name, ws, output())
		}
		f.eventually(t, "status", "7\n")
	}
}

// On a terminal with tostop, a front in the background that writes its lines
// after the harness ended writes them and ends.
func TestAFrontThatWritesItsLastLinesInTheBackgroundEnds(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is missing")
	}
	f := standIn(t, "")
	f.script(t, "claude", post("claude")+"exit 3\n")
	f.socket = failingCalls(t, f.realm)
	cmd := f.command(t, "claude", goodEnv, "--x")
	cmd.Args = []string{"bash", "--norc", "--noprofile", "-c", `set -m
stty tostop
"$@" &
wait $!
echo $? > "$REC/status"
`, "bash", cmd.Path, "--x"}
	cmd.Path = bash
	_, output := onTerminal(t, cmd)
	if ws := waitStatus(t, cmd); !ws.Exited() {
		t.Errorf("the shell did not end: %v, %s", ws, output())
	}
	f.eventually(t, "status", "3\n")
	if !strings.Contains(output(), "the stand-in is down") {
		t.Errorf("the terminal shows %q", output())
	}
}

// A harness that stops itself alone, as a program that reads Ctrl-Z as a byte
// can, stops the front too, so that the shell takes the terminal back.
func TestAFrontStopsWithAHarnessThatStopsItself(t *testing.T) {
	f := standIn(t, "kill -STOP $$\nexit 7\n")
	cmd := f.command(t, "claude", nil)
	_, output := onTerminal(t, cmd)
	if ws := waitStatus(t, cmd); !ws.Stopped() {
		t.Fatalf("the front did not stop: %v, %s", ws, output())
	}
	syscall.Kill(-cmd.Process.Pid, syscall.SIGCONT)
	if ws := waitStatus(t, cmd); !ws.Exited() || ws.ExitStatus() != 7 {
		t.Errorf("status %v, want the exit 7: %s", ws, output())
	}
}

// A signal that ends an interactive harness ends the front too, so that the
// shell sees the same end as with no front between.
func TestAnInteractiveFrontEndsByTheSignalOfItsHarness(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGKILL} {
		f := standIn(t, fmt.Sprintf("kill -%d $$\n", int(sig)))
		cmd := f.command(t, "claude", nil)
		_, output := onTerminal(t, cmd)
		if ws := waitStatus(t, cmd); !ws.Signaled() || ws.Signal() != sig {
			t.Errorf("%v: status %#x: %s", sig, ws, output())
		}
	}
}

// A signal for the front alone, and no terminal's, reaches the interactive
// harness.
func TestASignalForAnInteractiveFrontReachesItsHarness(t *testing.T) {
	for _, name := range frontNames {
		for word, sig := range signals {
			f := standIn(t, trapping)
			cmd := f.command(t, name, nil)
			defer defaultSignals()()
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			f.waitFor(t, cmd, "up")
			cmd.Process.Signal(sig)
			if r := await(t, cmd, func() (string, string) { return "", "" }); r.status != 9 || f.read(t, "signal") != word+"\n" {
				t.Errorf("%s, %s: status %d", name, word, r.status)
			}
		}
	}
}
