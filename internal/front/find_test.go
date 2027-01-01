package front

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// program writes at dir/name a stand-in that records label and its arguments.
func program(t *testing.T, dir, name, label string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho "+label+` > "$REC/which"`+"\n: > \"$REC/args\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func link(t *testing.T, target, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

// The front starts the first program that it finds: that of libexec, then each
// on PATH in order, then that of $HOME/.local/bin. It passes over an entry of
// PATH that is not absolute, also when it holds a program.
func TestTheFrontStartsTheFirstProgramThatItFinds(t *testing.T) {
	for _, name := range frontNames {
		f := standIn(t, recorder)
		os.Remove(filepath.Join(f.libexec, name))
		one, two, home := t.TempDir(), t.TempDir(), t.TempDir()
		env := []string{"PATH=relative:" + one + ":" + two + ":/usr/bin:/bin", "HOME=" + home}
		work := t.TempDir()
		program(t, filepath.Join(work, "relative"), name, "relative")
		// Each step puts a program that the front must prefer to those before.
		for _, step := range []struct{ dir, label string }{
			{filepath.Join(home, ".local", "bin"), "home"}, {two, "second"}, {one, "first"}, {f.libexec, "libexec"},
		} {
			program(t, step.dir, name, step.label)
			cmd := f.command(t, name, env, "--version")
			cmd.Dir = work
			r := finish(t, cmd)
			if r.status != 0 || f.read(t, "which") != step.label+"\n" {
				t.Errorf("%s: status %d, stderr %q, want the program of %s", name, r.status, r.stderr, step.label)
			}
		}
	}
}

// A file with no execute bit does not hide a program that comes after it.
func TestTheFrontPrefersAProgramThatCanRun(t *testing.T) {
	for _, name := range frontNames {
		f := standIn(t, recorder)
		os.Remove(filepath.Join(f.libexec, name))
		plain, executable := t.TempDir(), t.TempDir()
		if err := os.Chmod(program(t, plain, name, "plain"), 0o644); err != nil {
			t.Fatal(err)
		}
		program(t, executable, name, "executable")
		r := f.run(t, name, []string{"PATH=" + plain + ":" + executable + ":/usr/bin:/bin"}, "--version")
		if r.status != 0 || f.read(t, "which") != "executable\n" {
			t.Errorf("%s: status %d, stderr %q, want the program that can run", name, r.status, r.stderr)
		}
	}
}

// A front skips itself and each link that leads to a file named sealab, or it
// would start itself without end. The arguments are no task, so a front that
// does not skip itself replaces itself, and starts no process.
func TestTheFrontSkipsItselfAndEachLinkToTheBinary(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range frontNames {
		f := standIn(t, recorder)
		os.Remove(filepath.Join(f.libexec, name))
		itself, linked, chain, real := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
		binary := program(t, t.TempDir(), "sealab", "binary")
		link(t, self, filepath.Join(itself, name))
		link(t, binary, filepath.Join(linked, name))
		link(t, filepath.Join(linked, name), filepath.Join(chain, name))
		program(t, real, name, "real")
		env := []string{"PATH=" + itself + ":" + linked + ":" + chain + ":" + real + ":/usr/bin:/bin"}
		f.socket = filepath.Join(f.dir, "no.sock")
		r := f.run(t, name, env, "--version")
		if r.status != 0 || f.read(t, "which") != "real\n" {
			t.Errorf("%s: status %d, stderr %q", name, r.status, r.stderr)
		}
	}
}

func TestWithNoProgramOfTheVendorTheFrontEndsWith127(t *testing.T) {
	products := map[string]string{"claude": "Claude Code", "codex": "the Codex CLI", "agy": "the Antigravity CLI"}
	for _, name := range frontNames {
		for _, args := range [][]string{{"task"}, {"--version"}} {
			f := standIn(t, recorder)
			os.Remove(filepath.Join(f.libexec, name))
			r := f.run(t, name, slices.Clone(goodEnv), args...)
			want := name + ": this image holds no " + name + ": install " + products[name] + " in the image, on its PATH\n"
			if r.status != 127 || r.stderr != want {
				t.Errorf("%s %q: status %d, stderr %q, want 127 and %q", name, args, r.status, r.stderr, want)
			}
		}
	}
}

// A program that is there and does not start gives 126. The system gives "no
// such file or directory" also for a program with no loader, so the line says
// what else can be absent.
func TestAProgramThatCannotStartEndsTheFrontWith126(t *testing.T) {
	const absent = "or the C library or the interpreter that it needs is not in the image"
	for _, name := range frontNames {
		for _, args := range [][]string{{"task"}, {"--version"}} {
			for _, c := range []struct {
				content string
				mode    os.FileMode
				want    string
				absent  bool
			}{
				{"#!/bin/sh\n", 0o644, "permission denied", false},
				{"#!/nonexistent/interpreter\n", 0o755, "no such file or directory, " + absent, true},
			} {
				f := standIn(t, recorder)
				path := filepath.Join(f.libexec, name)
				os.Remove(path)
				if err := os.WriteFile(path, []byte(c.content), c.mode); err != nil {
					t.Fatal(err)
				}
				// No stand-in records a home here, so the test gives one.
				r := f.run(t, name, append(slices.Clone(goodEnv), "CODEX_HOME="+t.TempDir()), args...)
				want := name + ": cannot start " + path + ": " + c.want + "\n"
				if r.status != 126 || r.stderr != want || strings.Contains(r.stderr, absent) != c.absent {
					t.Errorf("%s %q: status %d, stderr %q, want 126 and %q", name, args, r.status, r.stderr, want)
				}
			}
		}
	}
}
