package main

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// The copy of the tree holds no file of a version control system and no build.
// A worktree of git has a file .git, which "git init" in the copy would read.
func TestTheCopyOfTheTreeLeavesOutTheStateOfTheCheckout(t *testing.T) {
	from, to := t.TempDir(), filepath.Join(t.TempDir(), "tree")
	for _, name := range []string{"go.mod", ".git", ".jj/repo", "bin/sealab", "tether/target/debug", "internal/bin/a.go"} {
		path := filepath.Join(from, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := copyTree(from, to); err != nil {
		t.Fatal(err)
	}
	var got []string
	fs.WalkDir(os.DirFS(to), ".", func(path string, d fs.DirEntry, err error) error {
		if !d.IsDir() {
			got = append(got, path)
		}
		return err
	})
	if want := []string{"go.mod", "internal/bin/a.go"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// The id names each file that the rows measure, also one that git ignores, and
// it does not change with the time of the run.
func TestTheIDOfTheTree(t *testing.T) {
	id := func(ignored string) string {
		tree := t.TempDir()
		for name, content := range map[string]string{".gitignore": "out\n", "out": ignored} {
			if err := os.WriteFile(filepath.Join(tree, name), []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		got, err := (&bench{ctx: context.Background()}).commitTree(tree)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	one, again, other := id("a"), id("a"), id("b")
	if len(one) < 40 || one != again || one == other {
		t.Errorf("got %q, %q and %q", one, again, other)
	}
}

// The line below the table says which ways the processors and the bounds do not
// hold, and a version that differs between the ways has a note.
func TestTheNotesOfTheRun(t *testing.T) {
	b := &bench{options: options{cpus: 4, runs: 5}, report: report{CPUs: []int{0, 1, 2, 3}}, info: map[string]map[string]string{
		"go":  {"bare": "go1.1", "task": "go1.2"},
		"git": {"bare": "git 2", "task": "git 2"},
	}}
	b.versions()
	want := []string{
		"processors [0 1 2 3], memory 4G, median of 5 runs; a ratio is to bare; a task under sandbox has a quota of 4 processors and can run on any of the host; the start of bare and of podman has no bound",
		"go: bare go1.1, task go1.2",
	}
	if !slices.Equal(b.report.Notes, want) {
		t.Errorf("got %q, want %q", b.report.Notes, want)
	}
}

// underAFile is a path that no folder can have.
func underAFile(t *testing.T) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(file, "out")
}

// A wrong --out ends the run before it measures. With no program on PATH, a run
// that goes on makes nothing on the host.
func TestAWrongFolderEndsTheRunAtItsStart(t *testing.T) {
	out := underAFile(t)
	t.Setenv("PATH", t.TempDir())
	if err := run([]string{"--cpus", "1", "--out", out}); !errors.Is(err, syscall.ENOTDIR) {
		t.Errorf("got %v", err)
	}
}

// A folder that cannot be written ends the run before it measures. The run
// leaves nothing in a folder that it can write.
func TestTheStartOfARunWritesInTheFolder(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	shut, open := t.TempDir(), t.TempDir()
	if err := os.Chmod(shut, 0o555); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"--cpus", "1", "--out", shut}); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("got %v", err)
	}
	// With no program on PATH, the run ends after it saw the folder.
	err := run([]string{"--cpus", "1", "--out", open})
	entries, readErr := os.ReadDir(open)
	if err == nil || readErr != nil || len(entries) > 0 {
		t.Errorf("got %v, and the folder holds %v, %v", err, entries, readErr)
	}
}

// The run names the file of every run only when it wrote it.
func TestTheRunNamesOnlyAFileThatItWrote(t *testing.T) {
	b := &bench{options: options{out: t.TempDir()}, report: report{Started: "2026-01-02T03:04:05Z"}}
	// A folder has the name of the file.
	if err := os.Mkdir(filepath.Join(b.out, "bench-20260102T030405Z.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	said, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	defer func(stderr *os.File) { os.Stderr = stderr }(os.Stderr)
	os.Stderr = said
	err = b.write()
	content, readErr := os.ReadFile(said.Name())
	if !errors.Is(err, syscall.EISDIR) || readErr != nil || strings.Contains(string(content), "every run is in") {
		t.Errorf("got %v, %v and %q", err, readErr, content)
	}
}

// The measures are not lost with a file that cannot be written.
func TestAFaultOfTheFileLeavesTheTable(t *testing.T) {
	b := &bench{options: options{out: underAFile(t)}, report: report{Samples: []sample{{Way: "task", Row: "compute", Value: 3}}}}
	var table strings.Builder
	err := b.finish(&table)
	if !errors.Is(err, syscall.ENOTDIR) || !strings.Contains(table.String(), "3.00 s") {
		t.Errorf("got %v and the table %q", err, table.String())
	}
}

// A run takes fewer processors than it has, and at least one.
func TestTheRunNeverTakesEveryProcessor(t *testing.T) {
	var set unix.CPUSet
	if err := unix.SchedGetaffinity(0, &set); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	for _, n := range []int{-1, 0, set.Count()} {
		err := run([]string{"--cpus", strconv.Itoa(n), "--out", t.TempDir()})
		if err == nil || !strings.HasPrefix(err.Error(), "--cpus ") {
			t.Errorf("--cpus %d: %v", n, err)
		}
	}
}

func TestARealmOfTwoPartsIsRefused(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	err := (&bench{options: options{realm: "a/b"}, ctx: context.Background()}).setUp()
	if err == nil || !strings.HasPrefix(err.Error(), "--realm a/b") {
		t.Errorf("got %v", err)
	}
}
