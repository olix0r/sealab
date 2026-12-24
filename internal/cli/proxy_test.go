package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/inbox"
	"tangled.org/olix0r.net/sealab/internal/proxy"
	"tangled.org/olix0r.net/sealab/service"
)

// proxyRun runs the proxy with files for its standard output and error, and
// returns the status and what it wrote.
func proxyRun(t *testing.T, args ...string) (status int, stdout, stderr string) {
	t.Helper()
	dir := t.TempDir()
	out, _ := os.Create(filepath.Join(dir, "stdout"))
	errOut, _ := os.Create(filepath.Join(dir, "stderr"))
	defer out.Close()
	defer errOut.Close()
	env := func(k string) (string, bool) {
		if k == "SEALAB_SOCKET" {
			return filepath.Join(dir, "none.sock"), true
		}
		return "", false
	}
	status = ProxyMain(args, nil, out, errOut, env)
	o, _ := os.ReadFile(out.Name())
	e, _ := os.ReadFile(errOut.Name())
	return status, string(o), string(e)
}

func TestProxyHelpIsItsOwn(t *testing.T) {
	status, out, _ := proxyRun(t, "--help")
	if status != 0 || !strings.HasPrefix(out, "usage: sealab-proxy [--require KIND]... [--inbox] [--] COMMAND [ARG]...") {
		t.Fatalf("status %d, %q", status, out)
	}
	for _, k := range proxy.Kinds {
		want := []string{k.Name, k.Protocol, k.ServiceVar(), k.DefaultService, proxyAddress(k)}
		for _, s := range want {
			if !strings.Contains(out, s) {
				t.Errorf("the help lacks %q of the kind %s", s, k.Name)
			}
		}
	}
	words := strings.Join(strings.Fields(out), " ")
	for _, s := range []string{"unix " + proxy.DefaultDir + "/anthropic.sock", "tcp 127.0.0.1:11811", "tcp 127.0.0.1:11812", "call /v1internal:streamGenerateContent, endpoint StreamGenerateContent", "call GET /api/v1/get_server_capabilities, endpoint GetServerCapabilities", "call GET /api/v1/samplers/ID, endpoint Samplers with the query id=ID", "A variable that is empty is not set", "requires the kind of its harness, always: anthropic for claude, openai for codex and antigravity for agy", "for the same kind and the same name of the realm, is left as it is", "or a proxy of another name, is a failed listen", "126", "127"} {
		if !strings.Contains(words, s) {
			t.Errorf("the help lacks %q", s)
		}
	}
}

// The flag --inbox reaches the proxy: only with it does a bad name of the inbox
// end the proxy before the command.
func TestTheFlagInboxAsksForTheInbox(t *testing.T) {
	t.Setenv("SEALAB_INBOX", "no name")
	if status, _, errOut := proxyRun(t, "--inbox", "true"); status != 1 || !strings.Contains(errOut, "SEALAB_INBOX") {
		t.Errorf("with the flag: status %d, %q", status, errOut)
	}
	if status, _, errOut := proxyRun(t, "true"); status != 0 || strings.Contains(errOut, "SEALAB_INBOX") {
		t.Errorf("without the flag: status %d, %q", status, errOut)
	}
}

// The help says what the inbox takes and gives.
func TestProxyHelpSaysWhatTheInboxIs(t *testing.T) {
	_, out, _ := proxyRun(t, "--help")
	words := strings.Join(strings.Fields(out), " ")
	for _, s := range []string{"--inbox", service.ServeDir, "SEALAB_INBOX, or inbox when", inbox.Protocol, "1 to 65536 bytes", "at most 64 messages", proxy.DefaultDir + "/inbox.sock", "from 0 to 3600"} {
		if !strings.Contains(words, s) {
			t.Errorf("the help lacks %q", s)
		}
	}
}

func TestProxyIsNoCommandOfSealab(t *testing.T) {
	for _, args := range [][]string{{"agent"}, {"agent", "--help"}, {"sealab-proxy", "--help"}} {
		if code, _, _ := run(args...); code != 2 {
			t.Errorf("sealab %q: exit %d, want 2", args, code)
		}
	}
	_, top, _ := run("--help")
	if strings.Contains(top, "proxy") || strings.Contains(top, "sealab agent") {
		t.Errorf("sealab --help names the proxy or the agent command:\n%s", top)
	}
}

func TestProxyMisuseIsAUsageError(t *testing.T) {
	for _, args := range [][]string{
		nil,
		{"--"},
		{"--require", "anthropic"},
		{"--require", "anthropic", "--"},
		{"--require"},
		{"--require", "nonesuch", "--", "true"},
		{"--nonesuch", "--", "true"},
	} {
		status, out, errs := proxyRun(t, args...)
		if status != 2 || out != "" || !strings.HasPrefix(errs, "sealab-proxy: ") || strings.Count(errs, "\n") != 1 {
			t.Errorf("%q: status %d, stdout %q, stderr %q", args, status, out, errs)
		}
	}
}

func TestProxyWithAMissingCommandEndsWith127(t *testing.T) {
	status, _, errs := proxyRun(t, "--", "no-such-command-of-sealab")
	if status != 127 || !strings.Contains(errs, "no-such-command-of-sealab") {
		t.Errorf("status %d, %q", status, errs)
	}
}

// What follows -- is the command, whatever it looks like.
func TestProxyTakesTheCommandAfterTheDashesWhateverItLooksLike(t *testing.T) {
	status, out, _ := proxyRun(t, "--require=nonesuchbutlater", "--", "true")
	if status != 2 || out != "" {
		t.Fatalf("an unknown kind with =: status %d", status)
	}
	status, out, errs := proxyRun(t, "--", "echo", "--require", "anthropic")
	if status != 0 || out != "--require anthropic\n" || !strings.Contains(errs, "no kind is served") {
		t.Errorf("status %d, stdout %q, stderr %q", status, out, errs)
	}
}

// A command that is not found gives 127. A command that is found and that
// cannot be started gives 126: a file with no execute bit, a script whose
// interpreter is missing, and a directory.
func TestProxyGivesEachCommandThatCannotStartItsStatus(t *testing.T) {
	dir := t.TempDir()
	plain := filepath.Join(dir, "plain")
	os.WriteFile(plain, []byte("#!/bin/sh\n"), 0o644)
	script := filepath.Join(dir, "script")
	os.WriteFile(script, []byte("#!/no/such/interpreter\n"), 0o755)
	for _, c := range []struct {
		command string
		want    int
	}{
		{"no-such-command-of-sealab", 127},
		{filepath.Join(dir, "absent"), 127},
		{plain, 126},
		{script, 126},
		{dir, 126},
	} {
		status, _, errs := proxyRun(t, "--", c.command)
		if status != c.want || !strings.HasPrefix(errs, "sealab-proxy: ") {
			t.Errorf("%s: status %d, want %d; stderr %q", c.command, status, c.want, errs)
		}
	}
}

// Two --require flags hold: with no realm socket, the first of them ends the
// run, and a kind that the table lacks is a misuse whichever flag names it.
func TestProxyTakesTwoRequireFlags(t *testing.T) {
	status, _, errs := proxyRun(t, "--require", "anthropic", "--require", "openai", "--", "true")
	if status != 1 || !strings.Contains(errs, "realm socket") {
		t.Errorf("status %d, stderr %q", status, errs)
	}
	if status, _, _ := proxyRun(t, "--require", "anthropic", "--require=nonesuch", "--", "true"); status != 2 {
		t.Errorf("an unknown second kind: status %d", status)
	}
}

// A task whose first argument is no program, as a task with no program before it
// is, gets one line that says what the first argument of a task is. The line
// holds at most 40 characters of the argument, which is the text of a task. A
// text with a slash is a path to the system, which answers for a long part or
// for a part below a file with another error than for a missing file.
func TestProxySaysThatTheFirstArgumentOfATaskNamesItsProgram(t *testing.T) {
	long := strings.Repeat("é", 40) + " and the rest of the task"
	// The system refuses to look below a directory that the user cannot
	// read, such as /root in a task of another user.
	closed := filepath.Join(t.TempDir(), "closed")
	if err := os.Mkdir(closed, 0); err != nil {
		t.Fatal(err)
	}
	cases := []struct{ argument, shown string }{
		{"the task", `"the task"`},
		{long, `"` + strings.Repeat("é", 40) + `"`},
		{"read docs/" + strings.Repeat("x", 300), `"read docs/` + strings.Repeat("x", 30) + `"`},
		{"/etc/passwd/is/no/directory", `"/etc/passwd/is/no/directory"`},
		{"two\nlines", `"two\nlines"`},
	}
	// Root reads every directory.
	below := closed + "/notes holds the token: say what is in it"
	if _, err := os.Stat(below); errors.Is(err, fs.ErrPermission) {
		cases = append(cases, struct{ argument, shown string }{below, fmt.Sprintf("%.40q", below)})
	}
	for _, c := range cases {
		status, _, errs := proxyRun(t, "--", c.argument)
		want := "sealab-proxy: the first argument, " + c.shown + ", is no program of the image: the first argument of a task names the program that it runs\n"
		if status != 127 || errs != want {
			t.Errorf("%.60q: status %d, stderr %q, want %q", c.argument, status, errs, want)
		}
	}
}

// A first argument that is found and cannot be started may be the text of a
// task too, so its line holds its start once, and the reason does not repeat it.
func TestProxyHoldsTheStartAloneOfACommandThatCannotStart(t *testing.T) {
	dir := filepath.Join(t.TempDir(), strings.Repeat("d", 60))
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(dir, "plain")
	script := filepath.Join(dir, "script")
	for path, mode := range map[string]os.FileMode{plain: 0o644, script: 0o755} {
		if err := os.WriteFile(path, []byte("#!/no/such/interpreter\n"), mode); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct{ argument, line string }{
		{plain, "cannot run %.40q: permission denied"},
		{dir, "cannot run %.40q: is a directory"},
		{script, "cannot start %.40q: no such file or directory"},
	} {
		status, _, errs := proxyRun(t, "--", c.argument)
		want := "sealab-proxy: " + fmt.Sprintf(c.line, c.argument) + "\n"
		// The proxy says first that it serves no kind, when it gets so far.
		if status != 126 || !strings.HasSuffix(errs, want) || strings.Contains(errs, strings.Repeat("d", 41)) {
			t.Errorf("%s: status %d, stderr %q, want %q", filepath.Base(c.argument), status, errs, want)
		}
	}
}
