package cli

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

)

// hostAt is a home with no sealab, on a system that has nothing of what the
// host needs, and whose user manager answers.
func hostAt(t *testing.T) Getenv {
	t.Helper()
	old, oldRoot := installRun, installRoot
	t.Cleanup(func() { installRun, installRoot = old, oldRoot })
	installRoot = t.TempDir()
	installRun = func(_ context.Context, name string, args ...string) (string, error) {
		if len(args) > 2 && args[2] == "--property=LoadState" {
			return "not-found\n", nil
		}
		return "\n", nil
	}
	home := t.TempDir()
	return lookup(map[string]string{"HOME": home, "XDG_RUNTIME_DIR": filepath.Join(home, "run"), "USER": "me"})
}

func hostRun(env Getenv, args ...string) (int, string, string) {
	var out, errb strings.Builder
	code := Run(args, strings.NewReader(""), &out, &errb, env)
	return code, out.String(), errb.String()
}

// A refused install prints each problem on a line of its own, and with --json
// one object.
func TestARefusedInstallPrintsEachProblem(t *testing.T) {
	env := hostAt(t)
	code, out, errb := hostRun(env, "host", "install", "--images", t.TempDir())
	if code != 1 || out != "" || !strings.HasPrefix(errb, "sealab: host install: the checks failed, and nothing changed:\n- ") ||
		!strings.Contains(errb, "\n- no program /usr/bin/podman:") || !strings.Contains(errb, "\n- no program /bin/sh:") {
		t.Errorf("exit %d, stdout %q, stderr:\n%s", code, out, errb)
	}
	code, out, errb = hostRun(env, "host", "install", "--images", t.TempDir(), "--json")
	if code != 1 || errb != "" || !strings.HasPrefix(out, `{"code":"unavailable","message":"the checks failed, and nothing changed: `) || strings.Count(out, "\n") != 1 {
		t.Errorf("--json: exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

// host install takes no realm and no argument, and calls no program for a
// misuse.
func TestHostInstallRefusesAMisuse(t *testing.T) {
	env := hostAt(t)
	installRun = func(context.Context, string, ...string) (string, error) {
		t.Error("a misuse ran a program")
		return "", nil
	}
	for _, args := range [][]string{
		{"host", "install", "--realm", "x"},
		{"host", "install", "extra"},
		{"host", "install", "--", "x"},
	} {
		if code, _, errb := hostRun(env, args...); code != 2 || !strings.Contains(errb, `"sealab host install`) {
			t.Errorf("%q: exit %d, %q", args, code, errb)
		}
	}
}

// The calls of the Linker are those of the root's words and of the realms.
func TestTheInstallAsksTheHostsLinker(t *testing.T) {
	var bodies []string
	sock := unixListen(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies = append(bodies, r.URL.Path+" "+string(body))
		switch r.URL.Path {
		case "/sys/version/Get":
			io.WriteString(w, `{"version":"v0.1.0","modified":false,"platform":"linux/amd64","built_by":"go"}`)
		case "/sys/realm/Show":
			io.WriteString(w, `{"images":[{"image":"base","source":"localhost/b"},{"image":"sealab","source":"localhost/s"}]}`)
		case "/sys/realm/List":
			io.WriteString(w, `{"realms":[{"id":"a1","name":"team"}]}`)
		default:
			io.WriteString(w, `{}`)
		}
	}))
	l := hostLinker{sock}
	ctx := context.Background()
	b, err := l.Version(ctx)
	if err != nil || b.Version != "v0.1.0" {
		t.Errorf("Version: %+v, %v", b, err)
	}
	if got, err := l.Word(ctx, "sealab"); err != nil || got != "localhost/s" {
		t.Errorf("Word: %q, %v", got, err)
	}
	if got, err := l.Word(ctx, "none"); err != nil || got != "" {
		t.Errorf("Word of no word: %q, %v", got, err)
	}
	if err := l.Bind(ctx, "sealab", "localhost/s@sha256:1"); err != nil {
		t.Errorf("Bind: %v", err)
	}
	if got, err := l.Realms(ctx); err != nil || got["a1"] != "team" {
		t.Errorf("Realms: %v, %v", got, err)
	}
	if want := `/sys/realm/Bind {"images":{"sealab":"localhost/s@sha256:1"}}`; !slices.Contains(bodies, want) {
		t.Errorf("the calls %q lack %s", bodies, want)
	}
}

// A program's failure holds what it wrote on standard error, and not what it
// wrote on standard output, which can hold the variables of a task.
func TestAFailedProgramSaysItsStandardError(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "p")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho --env=TOKEN=hunter2\necho the cause >&2\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := runProgram(context.Background(), script)
	if err == nil || !strings.Contains(err.Error(), "the cause") || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("%v", err)
	}
	if out, err := runProgram(context.Background(), "/bin/sh", "-c", "echo yes"); err != nil || out != "yes\n" {
		t.Errorf("%q, %v", out, err)
	}
}
