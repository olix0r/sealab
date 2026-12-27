package release

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A stand-in writes its call to $CALLS and succeeds. The stand-in of go gives
// $FAIL to "go build". That of cargo makes the program that "cargo build" names
// by the directory of its manifest.
const standIn = `#!/bin/sh
echo "${0##*/} CGO_ENABLED=${CGO_ENABLED-} CC=${CC-} $*" >> "$CALLS"
[ "${0##*/} $1" != "go build" ] || exit "${FAIL:-0}"
if [ "${0##*/} $1" = "cargo build" ]; then
	for manifest; do :; done
	dir=${manifest%/Cargo.toml}
	mkdir -p "$CARGO_TARGET_DIR/$6/release"
	touch "$CARGO_TARGET_DIR/$6/release/sealab-${dir##*/}"
	echo "flags of ${dir##*/}: $RUSTFLAGS" >> "$CALLS"
fi
`

func write(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
}

// checkout is a new tree of git with release/build and no commit.
func checkout(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir := t.TempDir()
	script, err := os.ReadFile("build")
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "release/build"), string(script), 0o755)
	write(t, filepath.Join(dir, "site/install.sh"), "true\n", 0o644)
	git(t, dir, "init", "-q")
	return dir
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=a", "-c", "user.email=a@example.com"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func commit(t *testing.T, dir string) {
	t.Helper()
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "a")
}

// build runs release/build of dir with stand-ins, and gives what it printed,
// its calls and whether it succeeded.
func build(t *testing.T, dir string, env []string, args ...string) (string, string, bool) {
	t.Helper()
	tools := t.TempDir()
	for _, name := range []string{"go", "cargo", "rustc"} {
		write(t, filepath.Join(tools, name), standIn, 0o755)
	}
	calls := filepath.Join(tools, "calls")
	cmd := exec.Command(filepath.Join(dir, "release/build"), args...)
	cmd.Env = append(os.Environ(), "PATH="+tools+":"+os.Getenv("PATH"), "CALLS="+calls,
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	called, _ := os.ReadFile(calls)
	return string(out), string(called), err == nil
}

func TestBuildRefuses(t *testing.T) {
	clean := func(t *testing.T) string {
		dir := checkout(t)
		commit(t, dir)
		return dir
	}
	full := t.TempDir()
	write(t, filepath.Join(full, ".hidden"), "", 0o644)
	other := filepath.Join(full, ".hidden")
	for name, c := range map[string]struct {
		dir  func(*testing.T) string
		args []string
		want string
	}{
		"no argument":    {clean, nil, "usage: release/build OUT"},
		"an option":      {clean, []string{"--fast", t.TempDir()}, "usage: release/build OUT"},
		"no commit":      {checkout, []string{t.TempDir()}, "has no commit"},
		"a changed file": {func(t *testing.T) string { d := clean(t); write(t, d+"/site/install.sh", "false\n", 0o644); return d }, []string{t.TempDir()}, "has changes"},
		"a new file":     {func(t *testing.T) string { d := clean(t); write(t, d+"/new.go", "", 0o644); return d }, []string{t.TempDir()}, "has changes"},
		"a tree below a tree": {func(t *testing.T) string {
			top := clean(t)
			script, _ := os.ReadFile("build")
			write(t, top+"/below/release/build", string(script), 0o755)
			commit(t, top)
			return top + "/below"
		}, []string{t.TempDir()}, "has no commit"},
		"no site/install.sh": {func(t *testing.T) string {
			d := checkout(t)
			if err := os.Remove(d + "/site/install.sh"); err != nil {
				t.Fatal(err)
			}
			commit(t, d)
			return d
		}, []string{t.TempDir()}, "has no site/install.sh"},
		"OUT that holds a file": {clean, []string{full}, "is not an empty directory"},
		"OUT that is a file":    {clean, []string{other}, "is not an empty directory"},
	} {
		t.Run(name, func(t *testing.T) {
			out, calls, ok := build(t, c.dir(t), nil, c.args...)
			if ok || !strings.Contains(out, c.want) || calls != "" {
				t.Errorf("got success %v, the calls %q and:\n%s\nwant %q", ok, calls, out, c.want)
			}
		})
	}
}

// A build that fails ends the command, and nothing is packed.
func TestBuildEndsAtAFailedBuild(t *testing.T) {
	dir := checkout(t)
	commit(t, dir)
	out, calls, ok := build(t, dir, []string{"FAIL=1"}, filepath.Join(t.TempDir(), "out"))
	if ok || strings.Count(calls, " build ") != 1 || strings.Contains(calls, "release/pack") {
		t.Errorf("got success %v, the calls:\n%s\n%s", ok, calls, out)
	}
}

// readOnly takes the permission to write from dir and all below it, until the
// test ends.
func readOnly(t *testing.T, dir string) {
	t.Helper()
	chmod := func(change func(os.FileMode) os.FileMode) error {
		return filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			return os.Chmod(path, change(info.Mode().Perm()))
		})
	}
	t.Cleanup(func() {
		if err := chmod(func(m os.FileMode) os.FileMode { return m | 0o200 }); err != nil {
			t.Error(err)
		}
	})
	if err := chmod(func(m os.FileMode) os.FileMode { return m &^ 0o222 }); err != nil {
		t.Fatal(err)
	}
}

// line is the one call that holds each of the words.
func line(t *testing.T, calls string, words ...string) string {
	t.Helper()
	var found []string
next:
	for _, l := range strings.Split(calls, "\n") {
		for _, w := range words {
			if !strings.Contains(l+" ", w) {
				continue next
			}
		}
		found = append(found, l)
	}
	if len(found) != 1 {
		t.Fatalf("got %d calls with %q in:\n%s", len(found), words, calls)
	}
	return found[0]
}

func TestBuildCompilesEachProgram(t *testing.T) {
	dir := checkout(t)
	commit(t, dir)
	// A checkout that is mounted read-only is enough.
	readOnly(t, dir)
	out, calls, ok := build(t, dir, nil, t.TempDir())
	if !ok {
		t.Fatal(out)
	}
	for _, name := range []string{"sealab", "sealab-svc-anthropic", "sealab-svc-openai", "sealab-svc-antigravity", "sealab-svc-items", "sealab-svc-git"} {
		line(t, calls, "go CGO_ENABLED=0 ", " build -trimpath -buildvcs=true ", "./cmd/"+name+" ")
	}
	line(t, calls, "go CGO_ENABLED=1 CC=musl-gcc build -trimpath -buildvcs=true ", "-extldflags -static", "./cmd/sealab-svc-telemetry ")
	for dir, target := range map[string]string{"tether": "x86_64-unknown-linux-gnu", "bridge": "x86_64-unknown-linux-musl"} {
		line(t, calls, "cargo ", " build --release --locked --offline --target "+target+" ", dir+"/Cargo.toml")
	}
	// The musl target is static by itself, and that of glibc is not.
	if !strings.Contains(line(t, calls, "flags of tether: "), "-C target-feature=+crt-static") {
		t.Errorf("sealab-tether is not static:\n%s", calls)
	}
	if strings.Contains(line(t, calls, "flags of bridge: "), "crt-static") {
		t.Errorf("the flag of sealab-tether goes to sealab-bridge too:\n%s", calls)
	}
	line(t, calls, "go ", " run ./release/pack ", " -musl /usr/share/doc/musl/copyright ",
		" -glibc /usr/share/doc/libc6-dev/copyright ", " -lgpl /usr/share/common-licenses/LGPL-2.1 ")

	// The word is a variable of the linker, which drops a -X that names none.
	// So build sealab with the flag of the release and ask it.
	seal := line(t, calls, "./cmd/sealab ")
	_, flags, ok := strings.Cut(seal, "-ldflags ")
	if !ok {
		t.Fatalf("no -ldflags in %q", seal)
	}
	flags, _, _ = strings.Cut(flags, " -o ")
	bin := filepath.Join(t.TempDir(), "sealab")
	if out, err := exec.Command("go", "build", "-ldflags", flags, "-o", bin, "../cmd/sealab").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	got, err := exec.Command(bin, "version", "--json").Output()
	if err != nil || !strings.Contains(string(got), `"built_by":"release"`) {
		t.Errorf("with %q: got %s and %v", flags, got, err)
	}
	if n := strings.Count(calls, "version.BuildBy"); n != 1 {
		t.Errorf("got %d calls with the word, want that of sealab alone:\n%s", n, calls)
	}
}

func TestCheckRefuses(t *testing.T) {
	tools := t.TempDir()
	calls := filepath.Join(tools, "calls")
	write(t, filepath.Join(tools, "go"), standIn, 0o755)
	for name, args := range map[string][]string{
		"no argument":   nil,
		"two arguments": {t.TempDir(), t.TempDir()},
	} {
		t.Run(name, func(t *testing.T) {
			cmd := exec.Command("./check", args...)
			cmd.Env = append(os.Environ(), "PATH="+tools+":"+os.Getenv("PATH"), "CALLS="+calls)
			out, _ := cmd.CombinedOutput()
			called, _ := os.ReadFile(calls)
			if code := cmd.ProcessState.ExitCode(); code != 2 || !strings.Contains(string(out), "usage: release/check OUT") || len(called) != 0 {
				t.Errorf("got status %d, the calls %q and:\n%s", code, called, out)
			}
		})
	}
}

// release/check runs where the caller stands, so OUT is a path from there, and
// in a task, whose root is read-only, so Go's cache is a new directory.
func TestCheckRunsTheProgramWithItsOwnCache(t *testing.T) {
	tools, from := t.TempDir(), t.TempDir()
	write(t, filepath.Join(tools, "go"), "#!/bin/sh\necho \"$PWD|$GOCACHE|$*\" >\"$CALLS\"\n[ -d \"$GOCACHE\" ] && exit 1\n", 0o755)
	if err := os.Mkdir(filepath.Join(from, "out"), 0o755); err != nil {
		t.Fatal(err)
	}
	script, err := filepath.Abs("check")
	if err != nil {
		t.Fatal(err)
	}
	calls := filepath.Join(tools, "calls")
	cmd := exec.Command(script, "out")
	cmd.Dir = from
	cmd.Env = append(os.Environ(), "PATH="+tools+":"+os.Getenv("PATH"), "CALLS="+calls, "GOCACHE=/nonexistent")
	out, err := cmd.CombinedOutput()
	// The stand-in fails, and so does the command.
	if err == nil {
		t.Errorf("got success:\n%s", out)
	}
	said, err := os.ReadFile(calls)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	f := strings.Split(strings.TrimSpace(string(said)), "|")
	root, _ := filepath.Abs("..")
	want, _ := filepath.EvalSymlinks(filepath.Join(from, "out"))
	if f[0] != root || f[1] == "/nonexistent" || f[2] != "run ./release/vulns "+want {
		t.Errorf("got %q in %q with the cache %q", f[2], f[0], f[1])
	}
	if _, err := os.Stat(f[1]); !os.IsNotExist(err) {
		t.Errorf("the cache %s stays: %v", f[1], err)
	}
}
