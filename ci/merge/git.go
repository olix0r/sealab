package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// mirror is the queue's copy of the branches of the remote. The queue joins
// commits in it, with no checkout: the copy is bare, so no attribute of a branch
// chooses a merge driver or a filter.
type mirror struct {
	dir, remote string
	// limit is the most time of one fetch or push.
	limit time.Duration
	// mu holds the fetches one after another.
	mu sync.Mutex
}

// committer makes the merge commits. The public history of main shows it, so it
// names no host.
var committer = []string{"GIT_COMMITTER_NAME=merge queue", "GIT_COMMITTER_EMAIL=noreply@sealab.invalid"}

// unlock removes the lock files of the copy. Only a fetch of the queue makes
// one, so while no fetch runs, a lock file there is what a killed git left.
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
		if _, err := git(context.Background(), "", nil, "init", "-q", "--bare", dir); err != nil {
			return nil, err
		}
	}
	return &mirror{dir: dir, remote: remote, limit: 5 * time.Minute}, nil
}

// git runs git with stdin as its input and env beside the environment. It gives
// the output also with an error.
func git(ctx context.Context, stdin string, env []string, args ...string) (string, error) {
	var out, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(stdin), &out, &stderr
	cmd.Env = append(os.Environ(), env...)
	// A remote helper that outlives a killed git holds standard error open.
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Run(); err != nil {
		said := strings.TrimSpace(stderr.String())
		return out.String(), fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, said[max(len(said)-500, 0):])
	}
	return out.String(), nil
}

// run runs git in the copy.
func (m *mirror) run(ctx context.Context, stdin string, args ...string) (string, error) {
	return git(ctx, stdin, committer, append([]string{"-C", m.dir}, args...)...)
}

// exited says whether err is the end of a program with the status code.
func exited(err error, code int) bool {
	var e *exec.ExitError
	return errors.As(err, &e) && e.ExitCode() == code
}

func (m *mirror) fetch(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := unlock(m.dir); err != nil {
		return err
	}
	// A fetch that hangs would hold mu, and so the line.
	ctx, cancel := context.WithTimeout(ctx, m.limit)
	defer cancel()
	// No maintenance goes on in the background, where it would work on the copy
	// beside the next fetch.
	_, err := m.run(ctx, "", "-c", "maintenance.autoDetach=false", "-c", "gc.autoDetach=false", "fetch", "-q", "--prune", m.remote, "+refs/heads/*:refs/heads/*")
	return err
}

// push moves branch at the remote to commit. With force, it may rewind the
// branch. Without, git refuses a move that is no fast-forward. A lease does not
// do that: with one, git rewinds a branch that holds what the lease names.
func (m *mirror) push(ctx context.Context, commit, branch string, force bool) error {
	ctx, cancel := context.WithTimeout(ctx, m.limit)
	defer cancel()
	ref := commit + ":refs/heads/" + branch
	if force {
		ref = "+" + ref
	}
	_, err := m.run(ctx, "", "push", "-q", m.remote, ref)
	return err
}

// resolve gives the full id of the commit that rev names.
func (m *mirror) resolve(ctx context.Context, rev string) (string, error) {
	out, err := m.run(ctx, "", "rev-parse", "--verify", "--quiet", rev+"^{commit}")
	return strings.TrimSpace(out), err
}

// commits gives the number of commits whose ids start with prefix.
func (m *mirror) commits(ctx context.Context, prefix string) (int, error) {
	out, err := m.run(ctx, "", "rev-parse", "--disambiguate="+prefix)
	if err != nil {
		return 0, err
	}
	n := 0
	for id := range strings.Lines(out) {
		kind, err := m.run(ctx, "", "cat-file", "-t", strings.TrimSpace(id))
		if err != nil {
			return 0, err
		}
		if strings.TrimSpace(kind) == "commit" {
			n++
		}
	}
	return n, nil
}

// holds says whether the history of rev has commit.
func (m *mirror) holds(ctx context.Context, rev, commit string) (bool, error) {
	_, err := m.run(ctx, "", "merge-base", "--is-ancestor", commit, rev)
	if exited(err, 1) {
		return false, nil
	}
	return err == nil, err
}

// onBranch says whether a branch has the commit.
func (m *mirror) onBranch(ctx context.Context, commit string) (bool, error) {
	out, err := m.run(ctx, "", "for-each-ref", "--count=1", "--contains="+commit, "refs/heads")
	return out != "", err
}

// bases are the merge bases of a and b.
func (m *mirror) bases(ctx context.Context, a, b string) ([]string, error) {
	out, err := m.run(ctx, "", "merge-base", "--all", a, b)
	if exited(err, 1) {
		return nil, nil
	}
	return strings.Fields(out), err
}

// changed are the files that commit changed since its merge base with main. A
// file that moved is both of its names.
func (m *mirror) changed(ctx context.Context, main, commit string) ([]string, error) {
	out, err := m.run(ctx, "", "diff", "--name-only", "--no-renames", "-z", main+"..."+commit)
	return nulls(out), err
}

// nulls are the parts of out, each of which ends with a NUL.
func nulls(out string) []string {
	if out == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
}

// join gives the tree of the merge of commit into main, and whether it is
// clean. When it is not, files are those that git cannot join, and named the
// paths of its conflicts. A conflict can have no file, as when git cannot tell
// where a directory moved, so neither list says that a merge is clean.
func (m *mirror) join(ctx context.Context, main, commit string) (tree string, clean bool, files, named []string, err error) {
	out, err := m.run(ctx, "", "merge-tree", "--write-tree", "--name-only", "--messages", "-z", main, commit)
	if err != nil && !exited(err, 1) {
		return "", false, nil, nil, err
	}
	clean = err == nil
	parts := nulls(out)
	if len(parts) == 0 {
		return "", false, nil, nil, fmt.Errorf("git merge-tree of %s and %s gave no tree", main, commit)
	}
	// The tree and the files come first. An empty part ends them, and each
	// message is then the number of its paths, the paths, its type and its
	// text.
	end := slices.Index(parts, "")
	if end < 0 {
		return parts[0], clean, parts[1:], nil, nil
	}
	for rest := parts[end+1:]; len(rest) > 0; {
		n, err := strconv.Atoi(rest[0])
		if err != nil || n < 0 || len(rest) < n+3 {
			return "", false, nil, nil, fmt.Errorf("git merge-tree of %s and %s gave a message that does not parse", main, commit)
		}
		if strings.HasPrefix(rest[n+1], "CONFLICT") {
			named = append(named, rest[1:n+1]...)
		}
		rest = rest[n+3:]
	}
	return parts[0], clean, parts[1:end], named, nil
}

// commit makes the merge of commit into main, with the tree, the message and
// the author. An empty author is that of commit.
func (m *mirror) commit(ctx context.Context, tree, main, commit, message, author string) (string, error) {
	if author == "" {
		out, err := m.run(ctx, "", "log", "-1", "--format=%an <%ae>", commit)
		if err != nil {
			return "", err
		}
		author = strings.TrimSuffix(out, "\n")
	}
	name, address, _ := strings.Cut(strings.TrimSuffix(author, ">"), " <")
	out, err := git(ctx, message, append([]string{"GIT_AUTHOR_NAME=" + name, "GIT_AUTHOR_EMAIL=" + address}, committer...),
		"-C", m.dir, "commit-tree", tree, "-p", main, "-p", commit, "-F", "-")
	return strings.TrimSpace(out), err
}
