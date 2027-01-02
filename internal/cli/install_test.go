package cli

import (
	"archive/tar"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/version"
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
		if len(args) == 1 && args[0] == "--version" {
			return "conmon version 2.1.13\nserve: SEALAB_TETHER_SERVE\n", nil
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

// The command runs "sealab linker --check" over the state directory of the user.
func TestAnInstallRunsTheLinkersCheck(t *testing.T) {
	env := hostAt(t)
	home, _ := env("HOME")
	state := filepath.Join(home, ".local", "state", "sealab")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "state"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, errb := hostRun(env, "host", "install", "--images", t.TempDir())
	if !strings.Contains(errb, "\n- the Linker of this version cannot start with what the host holds: ") {
		t.Errorf("stderr:\n%s", errb)
	}
}

// host uninstall prints what it leaves, also where it finds no unit.
func TestHostUninstallPrintsWhatItLeaves(t *testing.T) {
	env := hostAt(t)
	code, out, errb := hostRun(env, "host", "uninstall", "--dry-run")
	if code != 0 || errb != "" || !strings.HasPrefix(out, "dry run: nothing changed\nThis command leaves:\n- ") {
		t.Errorf("exit %d, stderr %q, stdout:\n%s", code, errb, out)
	}
	code, out, _ = hostRun(env, "host", "uninstall", "--json")
	if code != 0 || !strings.HasPrefix(out, `{"dry_run":false,"steps":[],"left":["`) {
		t.Errorf("--json: exit %d, %s", code, out)
	}
}

// passingHost is a home with no sealab on a host that passes each check, with a
// stand-in for the Linker. It returns the directory of the image archives too.
func passingHost(t *testing.T) (Getenv, string) {
	t.Helper()
	env := hostAt(t)
	put := func(path, text string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
	}
	put(filepath.Join(installRoot, "proc/sys/kernel/osrelease"), "6.12.1\n", 0o644)
	for _, p := range []string{"usr/bin/podman", "usr/bin/systemd-cat", "usr/bin/mkdir", "usr/bin/rm", "usr/bin/timeout", "bin/sh", "usr/lib/systemd/user-generators/podman-user-generator"} {
		put(filepath.Join(installRoot, p), "", 0o755)
	}
	for _, p := range []string{"etc/subuid", "etc/subgid"} {
		put(filepath.Join(installRoot, p), fmt.Sprintf("%d:100000:65536\n", os.Getuid()), 0o644)
	}

	// sealab-tether stands beside the running binary, which is that of the
	// test. O_EXCL keeps a program that is there already.
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err != nil {
		t.Fatal(err)
	}
	tether := filepath.Join(filepath.Dir(exe), "sealab-tether")
	f, err := os.OpenFile(tether, os.O_CREATE|os.O_EXCL, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	t.Cleanup(func() { os.Remove(tether) })

	images := t.TempDir()
	for _, name := range []string{"sealab.oci.tar", "telemetry.oci.tar"} {
		var b strings.Builder
		w := tar.NewWriter(&b)
		index := `{"manifests":[{"digest":"sha256:` + strings.Repeat("a", 64) + `"}]}`
		if err := w.WriteHeader(&tar.Header{Name: "index.json", Mode: 0o644, Size: int64(len(index))}); err != nil {
			t.Fatal(err)
		}
		io.WriteString(w, index)
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		put(filepath.Join(images, name), b.String(), 0o644)
	}

	sock := unixListen(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/sys/version/Get" {
			json.NewEncoder(w).Encode(version.Current())
			return
		}
		io.WriteString(w, `{}`)
	}))
	// The path of a socket is short, and that of a test's directory is not.
	runtime, err := os.MkdirTemp("", "sl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(runtime) })
	link := filepath.Join(runtime, hostSocketTail)
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sock, link); err != nil {
		t.Fatal(err)
	}
	return func(name string) (string, bool) {
		if name == "XDG_RUNTIME_DIR" {
			return runtime, true
		}
		return env(name)
	}, images
}

// An install that passes prints each step and then what it did, and with --json
// one object with the steps. A dry run says that nothing changed.
func TestAHostInstallPrintsItsStepsAndItsEnd(t *testing.T) {
	setUp := "sealab " + version.Current().Version + " is set up. A first task:\n  sealab realm new first --bind /sys/service --image sealab\n  sealab task run --realm first sealab -- service list\n"
	for _, c := range []struct {
		dry  bool
		args []string
		end  string
	}{
		{true, []string{"--dry-run"}, "dry run: nothing changed\n"},
		{false, nil, setUp},
	} {
		for _, asJSON := range []bool{false, true} {
			// A subtest each, so that each case has its own host and tether.
			t.Run(fmt.Sprintf("dry=%v,json=%v", c.dry, asJSON), func(t *testing.T) {
				env, images := passingHost(t)
				args := append([]string{"host", "install", "--images", images}, c.args...)
				if asJSON {
					args = append(args, "--json")
				}
				code, out, errb := hostRun(env, args...)
				if code != 0 || errb != "" {
					t.Fatalf("exit %d, stderr %q, stdout:\n%s", code, errb, out)
				}
				if !asJSON {
					if !strings.HasPrefix(out, "loginctl enable-linger\n") || !strings.HasSuffix(out, "\n"+c.end) {
						t.Errorf("stdout:\n%s", out)
					}
					return
				}
				var got struct {
					DryRun *bool    `json:"dry_run"`
					Steps  []string `json:"steps"`
				}
				if err := json.Unmarshal([]byte(out), &got); err != nil || got.DryRun == nil || *got.DryRun != c.dry || len(got.Steps) == 0 || got.Steps[0] != "loginctl enable-linger" {
					t.Errorf("%v, stdout %q", err, out)
				}
			})
		}
	}
}

// A "sealab linker --check" that cannot run says nothing of a start, so it
// refuses no install.
func TestACheckThatCannotRunRefusesNoInstall(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	env, images := passingHost(t)
	home, _ := env("HOME")
	state := filepath.Join(home, ".local", "state", "sealab", "state")
	if err := os.MkdirAll(filepath.Dir(state), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(state, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(state, 0o700) })
	if code, out, errb := hostRun(env, "host", "install", "--dry-run", "--images", images); code != 0 || errb != "" {
		t.Errorf("exit %d, stderr %q, stdout:\n%s", code, errb, out)
	}
}

// The two commands that a host install prints work as printed: the realm that
// the first makes holds what the program of the second asks for.
func TestTheFirstTaskOfAHostInstallListsItsServices(t *testing.T) {
	env, images := passingHost(t)
	code, out, errb := hostRun(env, "host", "install", "--images", images)
	_, text, ok := strings.Cut(out, "A first task:\n")
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if code != 0 || !ok || len(lines) != 2 {
		t.Fatalf("exit %d, stderr %q, stdout:\n%s", code, errb, out)
	}
	realm := strings.Fields(lines[0])[1:]
	run, program, _ := strings.Cut(lines[1], " -- ")
	// The options of task run come before the image, which is the last word.
	words := strings.Fields(run)[1:]
	task := slices.Insert(words, len(words)-1, "--detach")
	h := newTestHost(t)
	h.must(t, "realm", "bind", "--image", "sealab=localhost/sealab:dev")
	h.must(t, realm...)
	id := strings.TrimSpace(h.must(t, task...))
	if code, out, errb := h.in(id, strings.Fields(program)...); code != 0 || !strings.Contains(out, "/sys/service") {
		t.Errorf("%s in the task: exit %d, stdout %q, stderr %q", program, code, out, errb)
	}
}
