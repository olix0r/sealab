package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// mirror is the gate's copy of the branches and the tags of the remote. The
// gate alone reads the remote.
type mirror struct {
	dir, remote string
	// limit is the most time of one fetch.
	limit time.Duration
	// mu holds the fetches one after another.
	mu sync.Mutex
}

// unlock removes the lock files of the copy. The gate alone writes its copy, so
// while no fetch of it runs, a lock file there is what a killed git left.
func unlock(dir string) error {
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(path, ".lock") {
			return os.Remove(path)
		}
		return err
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func newMirror(dir, remote string) (*mirror, error) {
	if err := unlock(dir); err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(dir, "HEAD")); err != nil {
		if _, err := git(context.Background(), "init", "-q", "--bare", dir); err != nil {
			return nil, err
		}
	}
	return &mirror{dir: dir, remote: remote, limit: 5 * time.Minute}, nil
}

func git(ctx context.Context, args ...string) (string, error) {
	var out, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Stdout, cmd.Stderr = &out, &stderr
	// A remote helper that outlives a killed git holds standard error open.
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, tail(stderr.String()))
	}
	return out.String(), nil
}

func (m *mirror) fetch(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := unlock(m.dir); err != nil {
		return err
	}
	// A fetch that hangs would hold mu, and so the run.
	ctx, cancel := context.WithTimeout(ctx, m.limit)
	defer cancel()
	// No maintenance goes on in the background, where it would work on the copy
	// beside the next fetch.
	_, err := git(ctx, "-C", m.dir, "-c", "maintenance.autoDetach=false", "-c", "gc.autoDetach=false", "fetch", "-q", "--prune", m.remote, "+refs/heads/*:refs/heads/*", "+refs/tags/*:refs/tags/*")
	return err
}

// resolve gives the full id of the commit that rev names.
func (m *mirror) resolve(ctx context.Context, rev string) (string, error) {
	out, err := git(ctx, "-C", m.dir, "rev-parse", "--verify", "--quiet", rev+"^{commit}")
	return strings.TrimSpace(out), err
}

// holds says whether the history of rev has commit.
func (m *mirror) holds(ctx context.Context, rev, commit string) (bool, error) {
	_, err := git(ctx, "-C", m.dir, "merge-base", "--is-ancestor", commit, rev)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return err == nil, err
}

// commits gives the number of commits whose ids start with prefix.
func (m *mirror) commits(ctx context.Context, prefix string) (int, error) {
	out, err := git(ctx, "-C", m.dir, "rev-parse", "--disambiguate="+prefix)
	if err != nil {
		return 0, err
	}
	n := 0
	for id := range strings.Lines(out) {
		kind, err := git(ctx, "-C", m.dir, "cat-file", "-t", strings.TrimSpace(id))
		if err != nil {
			return 0, err
		}
		if strings.TrimSpace(kind) == "commit" {
			n++
		}
	}
	return n, nil
}

// export makes dir a clone at the commit, with no remote.
func (m *mirror) export(ctx context.Context, commit, dir string) error {
	for _, args := range [][]string{
		{"clone", "-q", "--no-hardlinks", "--no-checkout", m.dir, dir},
		{"-C", dir, "checkout", "-q", "--detach", commit},
		{"-C", dir, "remote", "remove", "origin"},
	} {
		if _, err := git(ctx, args...); err != nil {
			return err
		}
	}
	return nil
}

// archive writes the files of the commit to the tar at path.
func (m *mirror) archive(ctx context.Context, commit, path string) error {
	_, err := git(ctx, "-C", m.dir, "archive", "--format=tar", "-o", path, commit)
	return err
}

// tests says which of the names the commit has, each by its package and its
// name. It reads the source files and runs nothing of them. It has a Rust test
// when a .rs file below the directory of its crate holds a function with the
// last part of the test's path as its name. It has a Nix check or build when
// its flake or nix/packages.nix defines it.
func (m *mirror) tests(ctx context.Context, commit string, names []testName) (map[testName]bool, error) {
	has := map[testName]bool{}
	if len(names) == 0 {
		return has, nil
	}
	gomod, err := git(ctx, "-C", m.dir, "show", commit+":go.mod")
	if err != nil {
		return nil, err
	}
	module := ""
	for line := range strings.Lines(gomod) {
		if f := strings.Fields(line); len(f) == 2 && f[0] == "module" {
			module = strings.Trim(f[1], `"`)
		}
	}
	if module == "" {
		return nil, errors.New("go.mod of main names no module")
	}
	read := map[string]bool{}
	for _, n := range names {
		if name, ok := strings.CutPrefix(n.Package, nixWord+":"); ok {
			def := name + " ="
			if x, _ := nixNamed(name); x.check {
				def = "checks.x86_64-linux." + def
			}
			_, err := git(ctx, "-C", m.dir, "grep", "-q", "-F", "-e", def, commit, "--", "flake.nix", "nix/packages.nix")
			var exit *exec.ExitError
			switch {
			case err == nil:
				has[n] = true
			case !errors.As(err, &exit) || exit.ExitCode() != 1:
				return nil, err
			}
			continue
		}
		if i := slices.IndexFunc(programs, func(p program) bool { return p.name == n.Package }); i >= 0 {
			name := n.Test[strings.LastIndex(n.Test, ":")+1:]
			_, err := git(ctx, "-C", m.dir, "grep", "-q", "-F", "-e", "fn "+name+"(", commit, "--", programs[i].dir+"/*.rs")
			var exit *exec.ExitError
			switch {
			case err == nil:
				has[n] = true
			case !errors.As(err, &exit) || exit.ExitCode() != 1:
				return nil, err
			}
			continue
		}
		if read[n.Package] {
			continue
		}
		read[n.Package] = true
		// A package that is not below the module has no test in main.
		below, ok := strings.CutPrefix(n.Package+"/", module+"/")
		if !ok {
			continue
		}
		args := []string{"-C", m.dir, "ls-tree", "--name-only", commit}
		if below != "" {
			args = append(args, "--", below)
		}
		files, err := git(ctx, args...)
		if err != nil {
			return nil, err
		}
		for line := range strings.Lines(files) {
			file := strings.TrimSpace(line)
			if !strings.HasSuffix(path.Base(file), "_test.go") {
				continue
			}
			src, err := git(ctx, "-C", m.dir, "show", commit+":"+file)
			if err != nil {
				return nil, err
			}
			f, err := parser.ParseFile(token.NewFileSet(), file, src, parser.SkipObjectResolution)
			if err != nil {
				continue
			}
			for _, d := range f.Decls {
				if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil {
					has[testName{n.Package, fn.Name.Name}] = true
				}
			}
		}
	}
	return has, nil
}
