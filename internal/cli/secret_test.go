package cli

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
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
	if code, _, errb := setFrom(t, h, madeUp, "sealab/git/main", madeUp); code != 2 || strings.Contains(errb, "set\n") {
		t.Fatalf("set with a value as an argument: exit %d, %q", code, errb)
	}
	out = h.must(t, "secret", "remove", "sealab/git/main")
	if out != "secret sealab/git/main removed\n" {
		t.Fatalf("remove: %q", out)
	}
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
