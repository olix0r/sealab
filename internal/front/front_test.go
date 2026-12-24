package front

import (
	"bytes"
	"errors"
	"maps"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/proxy"
)

// TestMain is the front when the test binary runs under the name of a harness.
// The name alone decides it, so a child never runs the suite. The variables
// FRONT_* give the paths of a test, and the signal FRONT_SIGNAL that the front
// sends to itself at the step FRONT_AT of its inbox.
func TestMain(m *testing.M) {
	switch name := filepath.Base(os.Args[0]); name {
	case "claude", "codex", "agy":
		kinds := slices.Clone(proxy.Kinds)
		for i := range kinds {
			if kinds[i].Network == "tcp" {
				kinds[i].Address = os.Getenv("FRONT_TCP")
			}
		}
		os.Exit(Run(Config{Name: name, Args: os.Args[1:], Environ: os.Environ(), Kinds: kinds,
			atInbox: func(step string) {
				if step == os.Getenv("FRONT_AT") {
					syscall.Kill(os.Getpid(), signals[os.Getenv("FRONT_SIGNAL")])
					time.Sleep(200 * time.Millisecond)
				}
			},
			Libexec: os.Getenv("FRONT_LIBEXEC"), Dir: os.Getenv("FRONT_DIR"), ServeDir: os.Getenv("FRONT_SERVE")}))
	}
	os.Exit(m.Run())
}

// The system prompt of each front, without an inbox.
const systemPrompt = "You work in a task, a container with no network by default, of a sealab realm. " +
	"Before you do anything else, run `sealab skill`, and follow the guide that it prints: it says how to work here. " +
	"No person reads your questions: decide, act, and end with your answer."

// fixture is what a test gives a front: a directory of the programs of the
// vendors with one stand-in for each name, a directory of the local addresses
// where a proxy stands for each kind, a directory of the served names that is
// not there, and a directory of the record.
type fixture struct {
	rec, libexec, dir, serve, tcp string
}

// shortDir is a temporary directory with a short path, because the path of a
// unix socket has at most 107 bytes.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "fr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func listen(t *testing.T, network, address string) net.Listener {
	t.Helper()
	ln, err := net.Listen(network, address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return ln
}

// standIn makes a fixture whose stand-in of each vendor's program runs script.
// The front of codex removes no home, so each stand-in records CODEX_HOME, and
// the test removes a home that a front made below /var/tmp.
func standIn(t *testing.T, script string) *fixture {
	t.Helper()
	dir := shortDir(t)
	f := &fixture{rec: t.TempDir(), libexec: t.TempDir(), dir: dir, serve: filepath.Join(dir, "serve")}
	const home = `[ -z "$CODEX_HOME" ] || printf '%s\n' "$CODEX_HOME" >> "$REC/homes"
`
	t.Cleanup(func() {
		data, _ := os.ReadFile(filepath.Join(f.rec, "homes"))
		for _, h := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(h, "/var/tmp/sealab-codex.") {
				os.RemoveAll(h)
			}
		}
	})
	for _, name := range []string{"claude", "codex", "agy"} {
		if err := os.WriteFile(filepath.Join(f.libexec, name), []byte("#!/bin/sh\n"+home+script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	listen(t, "unix", filepath.Join(dir, "anthropic.sock"))
	f.tcp = listen(t, "tcp", "127.0.0.1:0").Addr().String()
	return f
}

// command is the front under name with args. Its standard input holds a line,
// so that only /dev/null is at its end.
func (f *fixture) command(t *testing.T, name string, env []string, args ...string) *exec.Cmd {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), name)
	if err := os.Symlink(self, link); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(link, args...)
	cmd.Env = append([]string{"PATH=/usr/bin:/bin", "REC=" + f.rec, "FRONT_LIBEXEC=" + f.libexec,
		"FRONT_DIR=" + f.dir, "FRONT_SERVE=" + f.serve, "FRONT_TCP=" + f.tcp}, env...)
	cmd.Stdin = strings.NewReader("a line\n")
	return cmd
}

type result struct {
	status         int
	stdout, stderr string
}

// finish runs cmd under a bound and returns what it gave.
func finish(t *testing.T, cmd *exec.Cmd) result {
	t.Helper()
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	return await(t, cmd, func() (string, string) { return out.String(), errb.String() })
}

func await(t *testing.T, cmd *exec.Cmd, streams func() (string, string)) result {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		var xe *exec.ExitError
		if err != nil && !errors.As(err, &xe) {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		cmd.Process.Kill()
		t.Fatal("the front did not end")
	}
	r := result{status: cmd.ProcessState.ExitCode()}
	r.stdout, r.stderr = streams()
	return r
}

func (f *fixture) run(t *testing.T, name string, env []string, args ...string) result {
	t.Helper()
	return finish(t, f.command(t, name, env, args...))
}

func (f *fixture) read(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.rec, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// ran says whether the stand-in recorded its arguments.
func (f *fixture) ran() bool {
	_, err := os.Stat(filepath.Join(f.rec, "args"))
	return err == nil
}

// recorder records the arguments, each ended by a NUL, the environment, whether
// standard input is at its end, and the process.
const recorder = `for a; do printf '%s\0' "$a"; done > "$REC/args"
env > "$REC/env"
echo $$ > "$REC/pid"
if read -r line; then echo open > "$REC/stdin"; else echo end > "$REC/stdin"; fi
`

func (f *fixture) args(t *testing.T) []string {
	t.Helper()
	s := f.read(t, "args")
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(s, "\x00"), "\x00")
}

func (f *fixture) env(t *testing.T) []string {
	t.Helper()
	return strings.Split(strings.TrimSuffix(f.read(t, "env"), "\n"), "\n")
}

// waitFor waits for the file name of the record.
func (f *fixture) waitFor(t *testing.T, cmd *exec.Cmd, name string) {
	t.Helper()
	for range 500 {
		if _, err := os.Stat(filepath.Join(f.rec, name)); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	cmd.Process.Kill()
	t.Fatalf("the harness did not write %s", name)
}

// defaultSignals sets the signals to their default for a process that the test
// then starts, until stop. The test's process may ignore one, as under nohup,
// and the front of codex hands that on to its harness.
func defaultSignals() (stop func()) {
	ch := make(chan os.Signal, 1)
	for _, sig := range signals {
		signal.Notify(ch, sig)
	}
	return func() { signal.Stop(ch) }
}

// signalled starts the front of name, sends it sig once the stand-in is up,
// and returns the status.
func (f *fixture) signalled(t *testing.T, name string, sig syscall.Signal, env ...string) result {
	t.Helper()
	cmd := f.command(t, name, env, "task")
	defer defaultSignals()()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	f.waitFor(t, cmd, "up")
	if err := cmd.Process.Signal(sig); err != nil {
		t.Fatal(err)
	}
	return await(t, cmd, func() (string, string) { return "", "" })
}

// trapping is a stand-in that records the signal that it gets and ends with 9.
// Its sleep holds no pipe of the front.
const trapping = `for s in TERM INT HUP QUIT; do trap "echo $s > \"$REC/signal\"; kill \$!; exit 9" $s; done
printf '%s' "$HOME" > "$REC/home"
sleep 30 >/dev/null 2>&1 &
echo up > "$REC/up"
wait
`

var signals = map[string]syscall.Signal{"TERM": syscall.SIGTERM, "INT": syscall.SIGINT, "HUP": syscall.SIGHUP, "QUIT": syscall.SIGQUIT}

var frontNames = []string{"claude", "codex", "agy"}

// The environment that lets each front start.
var goodEnv = []string{"CODEX_MAX_RETRIES=4"}

func TestAMissingProgramOfTheVendorEndsTheFrontWith126(t *testing.T) {
	for _, name := range frontNames {
		for _, args := range [][]string{{"task"}, {"--version"}} {
			f := standIn(t, recorder)
			path := filepath.Join(f.libexec, name)
			os.Remove(path)
			// No stand-in records a home here, so the test gives one.
			r := f.run(t, name, append(slices.Clone(goodEnv), "CODEX_HOME="+t.TempDir()), args...)
			if r.status != 126 || !strings.HasPrefix(r.stderr, name+": ") || !strings.Contains(r.stderr, path) || strings.Count(r.stderr, "\n") != 1 {
				t.Errorf("%s %q: status %d, stderr %q", name, args, r.status, r.stderr)
			}
		}
	}
}

func TestTheProgramOfTheVendorIsBelowLibexec(t *testing.T) {
	if got := (Config{}).withDefaults().Libexec; got != "/usr/local/libexec/sealab" {
		t.Errorf("the directory of the programs is %q", got)
	}
}

// The default local address is that of the proxy.
func TestTheDefaultDirectoryOfTheAddressesIsThatOfTheProxy(t *testing.T) {
	if got := (Config{}).withDefaults().Dir; got != proxy.DefaultDir {
		t.Errorf("the directory of the addresses is %q", got)
	}
}

// Arguments that are no task go to the vendor's program as they are. The front
// needs no proxy and no variable then, and is the program.
func TestOtherArgumentsReplaceTheFrontWithTheProgramOfTheVendor(t *testing.T) {
	for _, name := range frontNames {
		for _, args := range [][]string{nil, {"--version"}, {"-"}, {"--"}, {"-p", "a task"}, {"exec", "a task"}, {"a", "b"}, {"--", "a", "b"}, {"", ""}} {
			f := standIn(t, recorder)
			os.Remove(filepath.Join(f.dir, "anthropic.sock"))
			cmd := f.command(t, name, []string{"CLAUDE_CODE_MAX_RETRIES=x", "CODEX_HOME=/nonexistent/h"}, args...)
			want := slices.Clone(cmd.Env)
			r := finish(t, cmd)
			if r.status != 0 || r.stderr != "" || !f.ran() {
				t.Fatalf("%s %q: status %d, stderr %q", name, args, r.status, r.stderr)
			}
			if got := f.args(t); !slices.Equal(got, args) {
				t.Errorf("%s: arguments %q, want %q", name, got, args)
			}
			got := f.env(t)
			for _, e := range want {
				if !slices.Contains(got, e) {
					t.Errorf("%s %q: the program lacks %q", name, args, e)
				}
			}
			for _, e := range got {
				if k, _, _ := strings.Cut(e, "="); k == "HOME" || k == "CODEX_HOME" && e != "CODEX_HOME=/nonexistent/h" {
					t.Errorf("%s %q: the program got %q", name, args, e)
				}
			}
			if got := f.read(t, "stdin"); got != "open\n" {
				t.Errorf("%s %q: standard input %q, want that of the front", name, args, got)
			}
			if got := strings.TrimSpace(f.read(t, "pid")); got != strconv.Itoa(cmd.Process.Pid) {
				t.Errorf("%s %q: the program is process %s, and the front %d", name, args, got, cmd.Process.Pid)
			}
		}
	}
}

func TestATaskAfterTwoDashesIsAnyString(t *testing.T) {
	for _, name := range frontNames {
		for _, task := range []string{"-a task", "--", "--version", "a task"} {
			f := standIn(t, recorder)
			r := f.run(t, name, goodEnv, "--", task)
			if r.status != 0 {
				t.Fatalf("%s %q: status %d, stderr %q", name, task, r.status, r.stderr)
			}
			if got := f.args(t); len(got) == 0 || got[len(got)-1] != task && got[len(got)-1] != "--print= "+task {
				t.Errorf("%s: arguments %q lack the task %q", name, got, task)
			}
		}
	}
}

func TestAnEmptyTaskIsRefused(t *testing.T) {
	for _, name := range frontNames {
		for _, args := range [][]string{{""}, {"--", ""}} {
			f := standIn(t, recorder)
			r := f.run(t, name, goodEnv, args...)
			want := name + ": the task must not be empty\n"
			if name == "codex" {
				want = "codex: the task must not be empty, and must not be one dash, which codex reads as a prompt on standard input\n"
			}
			if r.status != 2 || r.stderr != want || f.ran() {
				t.Errorf("%s %q: status %d, stderr %q, harness ran %v", name, args, r.status, r.stderr, f.ran())
			}
		}
	}
}

// The front connects to the address of its kind before it starts the harness.
// A socket that nobody serves is no address.
func TestWithNoAddressOfItsKindTheFrontStartsNoHarness(t *testing.T) {
	kinds := map[string][2]string{"claude": {"anthropic", "anthropic"}, "codex": {"openai", "openai"}, "agy": {"antigravity", "antigravity"}}
	for name, k := range kinds {
		for _, stale := range []bool{false, true} {
			f := standIn(t, recorder)
			sock := filepath.Join(f.dir, "anthropic.sock")
			os.Remove(sock)
			if stale {
				ln, err := net.Listen("unix", sock)
				if err != nil {
					t.Fatal(err)
				}
				ln.(*net.UnixListener).SetUnlinkOnClose(false)
				ln.Close()
			}
			ln := listen(t, "tcp", "127.0.0.1:0")
			f.tcp = ln.Addr().String()
			ln.Close()
			r := f.run(t, name, goodEnv, "task")
			want := name + ": the proxy serves no address of the kind " + k[0] + ": the realm needs the service " + k[1] + "\n"
			if r.status != 1 || r.stderr != want || f.ran() {
				t.Errorf("%s: status %d, stderr %q, harness ran %v", name, r.status, r.stderr, f.ran())
			}
		}
	}
}

// Each signal reaches the harness, and the front ends with its status.
func TestEachSignalForAFrontReachesItsHarness(t *testing.T) {
	for _, name := range frontNames {
		for word, sig := range signals {
			f := standIn(t, trapping)
			r := f.signalled(t, name, sig, goodEnv...)
			if r.status != 9 || f.read(t, "signal") != word+"\n" {
				t.Errorf("%s, %s: status %d, signal %q", name, word, r.status, f.read(t, "signal"))
			}
		}
	}
}

func TestTheFrontExitsWithTheStatusOfTheHarness(t *testing.T) {
	for _, name := range frontNames {
		for script, status := range map[string]int{"exit 3": 3, "kill -TERM $$": 128 + int(syscall.SIGTERM)} {
			r := standIn(t, script).run(t, name, goodEnv, "task")
			// Codex's front is the harness, so a signal ends it: -1.
			if name == "codex" && status > 128 {
				status = -1
			}
			if r.status != status {
				t.Errorf("%s, %s: status %d, want %d", name, script, r.status, status)
			}
		}
	}
}

// The prompt is short and names the guide.
func TestThePromptIsShortAndNamesTheGuide(t *testing.T) {
	if prompt != systemPrompt {
		t.Errorf("the prompt is %q", prompt)
	}
	for _, s := range []string{"in a task", "sealab realm", "no network by default", "`sealab skill`", "No person reads your questions"} {
		if !strings.Contains(prompt, s) {
			t.Errorf("the prompt does not say %q", s)
		}
	}
	if m := regexp.MustCompile(`\b(jj|git|Go|epoch|repository|sealab-work)\b|/tmp|--wait|sleep`).FindString(prompt); m != "" {
		t.Errorf("the prompt says %q, which is the guide's to say", m)
	}
	if n := len(strings.Fields(prompt)); n > 50 {
		t.Errorf("the prompt has %d words, more than 50", n)
	}
	// docs/reference/agents.md, "Claude Code", gives this bound. A name and a
	// number of seconds are one word each.
	if n := len(strings.Fields(inboxSentences("NAME", "N"))); n > 61 {
		t.Errorf("the inbox adds %d words to the prompt, more than 61", n)
	}
}

// The image holds the front of each harness under its name, and the command of
// the hooks, as links to the binary, and the program of each vendor where the
// front starts it, which is not on the path.
func TestTheImageLinksEachFrontAndHoldsEachProgramBelowLibexec(t *testing.T) {
	data, err := os.ReadFile("../../images/agent/Containerfile")
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, name := range append(slices.Collect(maps.Keys(harnesses)), HookName) {
		if !regexp.MustCompile(`ln -s sealab /usr/local/bin/` + name + `\b`).MatchString(text) {
			t.Errorf("images/agent/Containerfile makes no link %s to the binary", name)
		}
	}
	for name := range harnesses {
		if !regexp.MustCompile(`/out` + libexec + "/" + name + `\b`).MatchString(text) {
			t.Errorf("images/agent/Containerfile puts no program at %s/%s", libexec, name)
		}
	}
	if strings.Contains(text, "/out/usr/local/bin") {
		t.Error("images/agent/Containerfile puts a program of a vendor on the path")
	}
}

func sleep() { time.Sleep(10 * time.Millisecond) }

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
