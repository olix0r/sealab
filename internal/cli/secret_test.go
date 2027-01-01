package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"tangled.org/olix0r.net/sealab/internal/secrets"
)

const madeUp = "MADE-UP-SECRET-cli-5d2e"

// standInCreds puts a stand-in in the place of systemd-creds: it seals a key by
// a prefix that names the host, and records each command line.
func standInCreds(t *testing.T) (argv *[]string) {
	t.Helper()
	argv = new([]string)
	old := systemdCreds
	t.Cleanup(func() { systemdCreds = old })
	systemdCreds = func(_ context.Context, in []byte, args ...string) ([]byte, error) {
		*argv = append(*argv, strings.Join(args, " "))
		switch args[0] {
		case "encrypt":
			return append([]byte("sealed:"), in...), nil
		case "decrypt":
			if key, ok := bytes.CutPrefix(in, []byte("sealed:")); ok {
				return key, nil
			}
		}
		return nil, errors.New("systemd-creds fails")
	}
	return argv
}

// terminal makes the test's output pass for a terminal.
func terminal(t *testing.T) {
	t.Helper()
	old := atTerminal
	t.Cleanup(func() { atTerminal = old })
	atTerminal = func(any) bool { return true }
}

func setFrom(t *testing.T, h *testHost, value string, args ...string) (int, string, string) {
	t.Helper()
	return runInAt(h.root, value, append([]string{"secret", "set"}, args...)...)
}

func TestSecretSetReadsStandardInputAndListGivesNames(t *testing.T) {
	argv := standInCreds(t)
	h := newTestHost(t)
	note := "sealab: the store has no recovery key: \"sealab secret recovery\" makes one\n"
	code, out, errb := setFrom(t, h, madeUp+"\n", "sealab/git/main")
	if code != 0 || out != "secret sealab/git/main set\n" || errb != note {
		t.Fatalf("set: exit %d, %q, %q", code, out, errb)
	}
	code, out, errb = h.sealab("secret", "list")
	if code != 0 || out != "sealab/git/main\n" || errb != note {
		t.Fatalf("list: exit %d, %q, %q", code, out, errb)
	}
	// No argument of systemd-creds holds the key or a value.
	want := []string{
		"encrypt --user --with-key=host+tpm2 --name=sealab-store - -",
		"decrypt --user --name=sealab-store - -",
	}
	if strings.Join(*argv, "\n") != strings.Join(want, "\n") {
		t.Fatalf("systemd-creds ran as %q", *argv)
	}
	if code, _, errb := setFrom(t, h, "", "sealab/git/main"); code == 0 || !strings.Contains(errb, "empty") {
		t.Fatalf("set of an empty value: exit %d, %q", code, errb)
	}
	out = h.must(t, "secret", "remove", "sealab/git/main")
	if out != "secret sealab/git/main removed\n" {
		t.Fatalf("remove: %q", out)
	}
}

// A value that a caller gives as an argument by mistake is in no message: not
// as an argument too many, not as a flag, and not as a name.
func TestSecretSetShowsNoArgument(t *testing.T) {
	standInCreds(t)
	h := newTestHost(t)
	pem := "-----BEGIN " + madeUp + "-----"
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"sealab/git/main", madeUp}, "there is an extra argument"},
		{[]string{"sealab/git/main", pem}, "a flag that it does not have"},
		{[]string{madeUp + " pass"}, "no name of a secret"},
	} {
		code, out, errb := setFrom(t, h, "", c.args...)
		if code != 2 || !strings.Contains(errb, c.want) || strings.Contains(out+errb, madeUp) {
			t.Errorf("set %d arguments: exit %d, %q, %q", len(c.args), code, out, errb)
		}
	}
}

// For a store that is not open and has no recovery key, list does not say to
// make one, which cannot work.
func TestSecretListOfAClosedStoreSaysHowToStartAnother(t *testing.T) {
	standInCreds(t)
	h := newTestHost(t)
	// The store comes after the start of the Linker, which so has no key.
	store := secrets.New(filepath.Join(filepath.Dir(h.root), "state", "secrets"))
	if err := store.Init(make([]byte, secrets.KeySize), []byte("sealed")); err != nil {
		t.Fatal(err)
	}
	code, out, errb := h.sealab("secret", "list")
	want := "sealab: the store of secrets is not open, and it has no recovery key: docs/reference/volumes.md, \"A secret that the host stores\", says how to start a new store\n"
	if code != 0 || out != "" || errb != want {
		t.Fatalf("list: exit %d, %q, %q", code, out, errb)
	}
}

// A store that lost its file check takes no new key over its values: set fails
// and changes no file.
func TestSecretSetOnAStoreWithNoCheckChangesNoFile(t *testing.T) {
	standInCreds(t)
	h := newTestHost(t)
	if code, _, errb := setFrom(t, h, madeUp, "a"); code != 0 {
		t.Fatal(errb)
	}
	store := filepath.Join(filepath.Dir(h.root), "state", "secrets")
	if err := os.Remove(filepath.Join(store, "check")); err != nil {
		t.Fatal(err)
	}
	before := storeFiles(store)
	code, out, errb := setFrom(t, h, madeUp+"-other", "a")
	if code == 0 || out != "" || !strings.Contains(errb, "its file check is missing") {
		t.Fatalf("set: exit %d, %q, %q", code, out, errb)
	}
	if after := storeFiles(store); after != before {
		t.Fatalf("set changed the store:\n%s\nfrom:\n%s", after, before)
	}
}

func echoes(t *testing.T, pts *os.File) bool {
	t.Helper()
	state, err := unix.IoctlGetTermios(int(pts.Fd()), unix.TCGETS)
	if err != nil {
		t.Fatal(err)
	}
	return state.Lflag&unix.ECHO != 0
}

// atPrompt runs the command with a terminal as its standard input, and waits
// for the prompt.
func atPrompt(t *testing.T, h *testHost, prompt string, args ...string) (ptmx, pts *os.File, done chan int, errb *syncBuffer) {
	t.Helper()
	ptmx, pts = ptyPair(t)
	done, errb = make(chan int, 1), &syncBuffer{}
	go func() { done <- Run(args, pts, io.Discard, errb, at(h.root)) }()
	for end := time.Now().Add(5 * time.Second); !strings.Contains(errb.String(), prompt+": ") || echoes(t, pts); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%q: no prompt with the echo off: %q", args, errb.String())
		}
	}
	return ptmx, pts, done, errb
}

func commandEnded(t *testing.T, done chan int, errb *syncBuffer, want int) {
	t.Helper()
	select {
	case code := <-done:
		if code != want {
			t.Fatalf("exit %d, %q", code, errb.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("the command did not end: %q", errb.String())
	}
}

// At a terminal, set and recover read one line with the echo off. An interrupt
// ends the read with canceled and 130, and the terminal is as it was.
func TestASecretPromptEndsAtAnInterrupt(t *testing.T) {
	standInCreds(t)
	terminal(t)
	h := newTestHost(t)
	keep := make(chan os.Signal, 1)
	signal.Notify(keep, syscall.SIGINT)
	defer signal.Stop(keep)
	ended := func(done chan int, errb *syncBuffer, want int) {
		t.Helper()
		commandEnded(t, done, errb, want)
	}
	interrupted := func(prompt string, args ...string) {
		t.Helper()
		_, pts, done, errb := atPrompt(t, h, prompt, args...)
		if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
			t.Fatal(err)
		}
		ended(done, errb, 130)
		if want := prompt + ": \nsealab: canceled: the read of the " + prompt + " was interrupted\n"; errb.String() != want {
			t.Errorf("stderr %q, want %q", errb.String(), want)
		}
		if !echoes(t, pts) {
			t.Error("the echo stays off")
		}
	}
	interrupted("value", "secret", "set", "a")
	// A line that the terminal gets is the value.
	ptmx, pts, done, errb := atPrompt(t, h, "value", "secret", "set", "a")
	if _, err := io.WriteString(ptmx, madeUp+"\n"); err != nil {
		t.Fatal(err)
	}
	ended(done, errb, 0)
	if !echoes(t, pts) || strings.Contains(errb.String(), madeUp) {
		t.Errorf("echo %v, stderr %q", echoes(t, pts), errb.String())
	}
	h.must(t, "secret", "recovery")
	interrupted("recovery key", "secret", "recover")
}

// The terminal drops each byte of a line after the 4095th, and gives the
// newline. A line of 4095 bytes can so be one that it cut: set and recover
// refuse it, and set changes no file.
func TestASecretPromptRefusesALineThatTheTerminalCanCut(t *testing.T) {
	standInCreds(t)
	terminal(t)
	h := newTestHost(t)
	typed := func(n int, want int, prompt string, args ...string) string {
		t.Helper()
		ptmx, _, done, errb := atPrompt(t, h, prompt, args...)
		if _, err := io.WriteString(ptmx, strings.Repeat("x", n)+"\n"); err != nil {
			t.Fatal(err)
		}
		commandEnded(t, done, errb, want)
		return errb.String()
	}
	dir := filepath.Join(filepath.Dir(h.root), "state", "secrets")
	typed(4094, 0, "value", "secret", "set", "a")
	sealed, err := os.ReadFile(secrets.SealedPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	store := secrets.New(dir)
	if err := store.Unlock(bytes.TrimPrefix(sealed, []byte("sealed:"))); err != nil {
		t.Fatal(err)
	}
	stored, err := store.Read("a")
	if err != nil {
		t.Fatal(err)
	}
	if got := string(stored[0].Value); got != strings.Repeat("x", 4094) {
		t.Fatalf("stored %d bytes of 4094", len(got))
	}
	h.must(t, "secret", "recovery")
	before := storeFiles(dir)
	refused := func(n int, prompt string, args ...string) {
		t.Helper()
		want := prompt + ": \nsealab: invalid_argument: the " + prompt + " at a terminal has at most 4094 bytes: give a longer one on standard input from a file\n"
		if got := typed(n, 2, prompt, args...); !strings.HasPrefix(got, want) {
			t.Errorf("%d bytes: stderr %q, want the start %q", n, got, want)
		}
	}
	refused(4095, "value", "secret", "set", "a")
	refused(5000, "value", "secret", "set", "a")
	refused(5000, "recovery key", "secret", "recover")
	if after := storeFiles(dir); after != before {
		t.Errorf("a refused line changed the store:\n%s\nfrom:\n%s", after, before)
	}
}

// storeFiles returns each file of the store in dir, with its content.
func storeFiles(dir string) string {
	out := ""
	filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			data, _ := os.ReadFile(path)
			out += path + " " + string(data) + "\n"
		}
		return err
	})
	return out
}

func TestSecretSetSaysWhenTheHostCannotSeal(t *testing.T) {
	standInCreds(t)
	systemdCreds = func(context.Context, []byte, ...string) ([]byte, error) { return nil, errors.New("no TPM") }
	h := newTestHost(t)
	code, out, errb := setFrom(t, h, madeUp, "a")
	if code == 0 || out != "" || !strings.Contains(errb, "no TPM") || strings.Contains(errb, madeUp) {
		t.Fatalf("set: exit %d, %q, %q", code, out, errb)
	}
	if code, out, _ := h.sealab("secret", "list"); code != 0 || out != "" {
		t.Fatalf("list: exit %d, %q", code, out)
	}
}

func TestSecretRecoveryShowsItsKeyAtATerminalAlone(t *testing.T) {
	standInCreds(t)
	h := newTestHost(t)
	if code, _, errb := setFrom(t, h, madeUp, "a"); code != 0 {
		t.Fatal(errb)
	}
	code, out, errb := h.sealab("secret", "recovery")
	if code == 0 || out != "" || !strings.Contains(errb, "terminal") {
		t.Fatalf("recovery to no terminal: exit %d, %q, %q", code, out, errb)
	}
	// The refusal makes no key.
	if _, _, errb := h.sealab("secret", "list"); !strings.Contains(errb, "no recovery key") {
		t.Fatalf("list: %q", errb)
	}
	terminal(t)
	key := strings.TrimSpace(h.must(t, "secret", "recovery"))
	if len(key) < 52 || strings.Contains(key, " ") {
		t.Fatalf("the key is %q", key)
	}
	if _, _, errb := h.sealab("secret", "list"); errb != "" {
		t.Fatalf("list: %q", errb)
	}
	if code, _, errb := runInAt(h.root, "AAAA-BBBB\n", "secret", "recover"); code == 0 || !strings.Contains(errb, "does not open") {
		t.Fatalf("recover with another key: exit %d, %q", code, errb)
	}
	code, out, errb = runInAt(h.root, strings.ToLower(key)+"\n", "secret", "recover")
	if code != 0 || out != "the store of secrets is open, and this host unlocks it\n" {
		t.Fatalf("recover: exit %d, %q, %q", code, out, errb)
	}
}

func TestATaskHasNoSecretCommand(t *testing.T) {
	standInCreds(t)
	terminal(t)
	h := newTestHost(t)
	h.must(t, "realm", "new", "top", "--bind", "/sys/realm", "--bind", "/sys/service", "--bind", "/sys/task", "--image", "runs")
	id := h.task(t, "top")
	for _, args := range [][]string{{"secret", "set", "a"}, {"secret", "list"}, {"secret", "remove", "a"}, {"secret", "recovery"}, {"secret", "recover"}} {
		code, out, errb := h.inWith(madeUp, id, args...)
		if code == 0 || out != "" || !strings.Contains(errb, "on the host alone") {
			t.Errorf("sealab %v in a task: exit %d, %q, %q", args, code, out, errb)
		}
	}
	if code, _, errb := h.sealab("secret", "list", "--realm", "top"); code != 2 {
		t.Errorf("list of a realm: exit %d, %q", code, errb)
	}
}

// secretHost is a host with a secret, a realm git, and the daemon server in it
// that has the secret.
func secretHost(t *testing.T) *testHost {
	t.Helper()
	standInCreds(t)
	h := newTestHost(t)
	if code, _, errb := setFrom(t, h, madeUp, "sealab/git/main"); code != 0 {
		t.Fatal(errb)
	}
	h.must(t, "realm", "new", "top", "--bind", "/sys/realm", "--bind", "/sys/service", "--bind", "/sys/task", "--image", "runs")
	h.must(t, "realm", "new", "top/git", "--image", "runs")
	h.must(t, "daemon", "new", "server", "--realm", "top/git", "--secret", "key=sealab/git/main", "runs")
	return h
}

func TestSecretOfATaskAndADaemonShows(t *testing.T) {
	h := secretHost(t)
	line := "secret  key=sealab/git/main\n"
	if out := h.must(t, "daemon", "show", "server", "--realm", "top/git"); !strings.Contains(out, line) || strings.Contains(out, madeUp) {
		t.Fatalf("daemon show:\n%s", out)
	}
	out := h.must(t, "task", "run", "--detach", "--realm", "top", "--secret", "key=sealab/git/main", "--secret", "sealab", "runs")
	out = h.must(t, "task", "show", strings.TrimSpace(out), "--realm", "top")
	if !strings.Contains(out, line) || !strings.Contains(out, "secret  sealab=sealab\n") || strings.Contains(out, madeUp) {
		t.Fatalf("task show:\n%s", out)
	}
}

// A command that the lock refuses names the code of the refusal.
func TestACommandThatTheLockRefusesNamesItsCode(t *testing.T) {
	h := secretHost(t)
	id := h.task(t, "top")
	code, out, errb := h.in(id, "task", "run", "--detach", "--realm", "git", "runs")
	if code != 1 || !strings.HasPrefix(errb, "sealab: permission_denied: the realm is locked") || strings.Contains(errb, "internal") {
		t.Errorf("exit %d, %q, %q", code, out, errb)
	}
	code, out, errb = h.in(id, "task", "run", "--detach", "--json", "--realm", "git", "runs")
	if code != 1 || !strings.Contains(out, `"code":"permission_denied"`) {
		t.Errorf("--json: exit %d, %q, %q", code, out, errb)
	}
}

// A text of realm apply holds the names of a daemon's secrets, and an apply
// that finds the same ones changes nothing.
func TestApplyKeepsTheSecretsOfADaemon(t *testing.T) {
	h := secretHost(t)
	id := h.task(t, "top")
	code, text, errb := h.in(id, "realm", "apply", "--print")
	if code != 0 || !strings.Contains(text, "key=sealab/git/main") || strings.Contains(text, madeUp) {
		t.Fatalf("--print: exit %d, %s\n%s", code, errb, text)
	}
	// The text that --print wrote differs in nothing, and another secret
	// does.
	for _, same := range []string{text, strings.Replace(text, "key=sealab/git/main", "sealab=sealab", 1)} {
		code, out, errb := h.inWith(same, id, "realm", "apply", "--check", "-")
		if want := same != text; (code != 0) != want {
			t.Errorf("--check: exit %d\n%s%s", code, out, errb)
		}
	}
}

// An apply by a task cannot make a daemon with a secret again, so it does not
// remove one.
func TestApplyByATaskDoesNotRemoveADaemonWithASecret(t *testing.T) {
	h := secretHost(t)
	id := h.task(t, "top")
	code, text, errb := h.in(id, "realm", "apply", "--print")
	if code != 0 {
		t.Fatal(errb)
	}
	changed := strings.Replace(text, `"image": "runs"`, `"image": "runs", "args": ["other"]`, 1)
	if changed == text {
		t.Fatalf("the text has no image of a daemon:\n%s", text)
	}
	code, out, errb := h.inWith(changed, id, "realm", "apply", "--replace", "-")
	if code == 0 || !strings.Contains(errb, "only the host can make it again with its secrets") {
		t.Errorf("apply --replace: exit %d\n%s%s", code, out, errb)
	}
	h.must(t, "daemon", "show", "server", "--realm", "top/git")
}

// A text can name a secret with no SOURCE, which is the one that the Linker
// records as NAME=NAME.
func TestADifferenceOfSecretsReadsNoSourceAsTheName(t *testing.T) {
	text, live := daemonMembers{Secrets: []string{"git"}}, daemonMembers{Secrets: []string{"git=git"}}
	if d := daemonDifferences(text, live); len(d) != 0 {
		t.Errorf("differences %v", d)
	}
}
