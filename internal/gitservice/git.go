// Package gitservice is the git service and its helper.
//
// The service is a service of the host that is bound to one remote. It keeps
// a bare copy of the remote, answers the remote's refs, gives a caller the
// commits that it lacks as a git bundle, and pushes to the remote the refs
// that its configuration allows. It runs real git for each of these, and it
// keeps nothing for a realm.
//
// The helper is the program git-remote-sealab, which git runs for a remote
// whose URL is sealab::NAME. It calls the realm's path /NAME on the realm
// socket, so sealab::git/sealab is /git/sealab.
//
// The two share the protocol Protocol: the bodies and answers that this
// package writes and reads on both sides. docs/reference/git.md, "The git service", says
// what each side does.
package gitservice

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// Protocol is what the service speaks and the helper calls: the endpoints
// Refs, Fetch and Push, with the bodies and answers of this package. The
// service states it in its description.
const Protocol = "sealab.olix0r.net/git/v1"

// zeroID is the object id of no object: as the old value of an update, the
// ref must not exist.
const zeroID = "0000000000000000000000000000000000000000"

// maxHead bounds the part of a body of Fetch or Push before its bundle. A
// service holds at most 1 MiB of a body in memory.
const maxHead = 1 << 20

// oidRE is an object id of SHA-1 in full, in lower case. SHA-1 is the hash
// of the copy, which makeCopy states to git init, of a bundle of
// version 2, and of zeroID. The service and the helper refuse a longer id.
var oidRE = regexp.MustCompile(`^[0-9a-f]{40}$`)

func validID(s string) bool { return oidRE.MatchString(s) }

// validRef reports whether name is the full name of a branch or a tag that
// git check-ref-format takes, by the rules of git-check-ref-format(1).
func validRef(name string) bool {
	rest, ok := strings.CutPrefix(name, "refs/heads/")
	if !ok {
		rest, ok = strings.CutPrefix(name, "refs/tags/")
	}
	if !ok || rest == "" || strings.HasSuffix(name, "/") || strings.HasSuffix(name, ".") ||
		strings.Contains(name, "..") || strings.Contains(name, "@{") || strings.Contains(name, "//") {
		return false
	}
	for _, c := range []byte(name) {
		if c < 0x20 || c == 0x7f || strings.IndexByte(" ~^:?*[\\", c) >= 0 {
			return false
		}
	}
	for part := range strings.SplitSeq(rest, "/") {
		if strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

// gitRun runs git with args in the repository dir, with env as its whole
// environment, and returns its standard output. stdin, when not nil, is its
// standard input. The error holds the end of what git wrote on standard
// error.
func gitRun(ctx context.Context, env []string, dir string, stdin io.Reader, args ...string) ([]byte, error) {
	var out bytes.Buffer
	err := gitTo(ctx, env, dir, stdin, &out, args...)
	return out.Bytes(), err
}

// gitTo runs git as gitRun does, and writes its standard output to stdout. A
// caller that reads none of it passes io.Discard, so that no memory holds it.
func gitTo(ctx context.Context, env []string, dir string, stdin io.Reader, stdout io.Writer, args ...string) error {
	cmd := gitCommand(ctx, env, dir, args...)
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	var errs bytes.Buffer
	cmd.Stderr = &tail{max: 2048, b: &errs}
	if err := cmd.Run(); err != nil {
		return gitError(args[0], err, errs.String())
	}
	return nil
}

// gitCommand is the command of git with args in dir. A stop of ctx sends
// SIGTERM, so that git removes its lock files, and SIGKILL 10 seconds later.
func gitCommand(ctx context.Context, env []string, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append([]string{"--git-dir", dir}, args...)...)
	cmd.Env = env
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	// A child of git, such as ssh or index-pack, can hold a pipe after git
	// ends; the wait for the pipe is bounded too.
	cmd.WaitDelay = 10 * time.Second
	return cmd
}

// gitError is the error of a git command that failed, with what it wrote on
// standard error.
func gitError(verb string, err error, stderr string) error {
	msg := oneLine(stderr, 600)
	if msg == "" {
		return fmt.Errorf("git %s: %v", verb, err)
	}
	return fmt.Errorf("git %s: %v: %s", verb, err, msg)
}

// oneLine joins the lines of s that are not blank with "; ", with each run of
// white space made one space, and keeps the last max bytes. git often writes
// a line that says what failed, and then lines of advice or of the objects
// that it is about.
func oneLine(s string, max int) string {
	var lines []string
	for l := range strings.Lines(s) {
		if f := strings.Fields(l); len(f) > 0 {
			lines = append(lines, strings.Join(f, " "))
		}
	}
	out := strings.Join(lines, "; ")
	if len(out) > max {
		out = "…" + out[len(out)-max:]
	}
	return out
}

// tail keeps the last max bytes that are written to it.
type tail struct {
	max int
	b   *bytes.Buffer
}

func (t *tail) Write(p []byte) (int, error) {
	t.b.Write(p)
	if over := t.b.Len() - t.max; over > 0 {
		t.b.Next(over)
	}
	return len(p), nil
}

// objectTypes returns the type of each of ids in the repository dir, by
// git cat-file: "commit", "tree", "blob", "tag", or "missing".
func objectTypes(ctx context.Context, env []string, dir string, ids []string) (map[string]string, error) {
	types := make(map[string]string, len(ids))
	if len(ids) == 0 {
		return types, nil
	}
	in := strings.Join(ids, "\n") + "\n"
	out, err := gitRun(ctx, env, dir, strings.NewReader(in), "cat-file", "--batch-check=%(objectname) %(objecttype)")
	if err != nil {
		return nil, err
	}
	for line := range strings.Lines(string(out)) {
		id, typ, ok := strings.Cut(strings.TrimSpace(line), " ")
		if ok {
			types[id] = typ
		}
	}
	return types, nil
}

// head is a head of a bundle: an object id and the name of its ref.
type head struct{ id, ref string }

// writeBundle writes to w a git bundle of version 2 from the repository dir.
// Its heads are heads, and its pack holds the objects that the heads reach
// and that no commit of haves reaches: a thin pack, whose deltas may have a
// base in those commits.
//
// Each of haves that is a commit of dir is a prerequisite of the bundle, and
// every other is dropped: git bundle unbundle refuses a bundle whose
// prerequisites the receiver lacks, and every have is a commit that the
// receiver is known to hold.
//
// git bundle create cannot write this bundle: it refuses a head that is an
// object id and not a ref, and a bundle that holds no object, which a ref
// that moves back to a commit of the receiver's needs.
func writeBundle(ctx context.Context, env []string, dir string, w io.Writer, heads []head, haves []string) error {
	types, err := objectTypes(ctx, env, dir, haves)
	if err != nil {
		return err
	}
	var prereqs []string
	seen := map[string]bool{}
	for _, id := range haves {
		if types[id] == "commit" && !seen[id] {
			seen[id] = true
			prereqs = append(prereqs, id)
		}
	}
	bw := bufio.NewWriter(w)
	bw.WriteString("# v2 git bundle\n")
	// A prerequisite is "-" obj-id SP comment LF, by gitformat-bundle(5),
	// "Format"; its comment is empty.
	for _, id := range prereqs {
		fmt.Fprintf(bw, "-%s \n", id)
	}
	var revs strings.Builder
	for _, h := range heads {
		fmt.Fprintf(bw, "%s %s\n", h.id, h.ref)
		fmt.Fprintf(&revs, "%s\n", h.id)
	}
	bw.WriteString("\n")
	if err := bw.Flush(); err != nil {
		return err
	}
	for _, id := range prereqs {
		fmt.Fprintf(&revs, "^%s\n", id)
	}
	cmd := gitCommand(ctx, env, dir, "pack-objects", "--stdout", "--thin", "--delta-base-offset", "--revs", "-q")
	cmd.Stdin = strings.NewReader(revs.String())
	cmd.Stdout = w
	var errs bytes.Buffer
	cmd.Stderr = &tail{max: 2048, b: &errs}
	if err := cmd.Run(); err != nil {
		return gitError("pack-objects", err, errs.String())
	}
	return nil
}

// errLong is the error of a body whose part before the bundle passes maxHead.
var errLong = fmt.Errorf("the lines of the body pass %d bytes", maxHead)

// readLine reads one line of r, without its newline, and counts its bytes
// against *left. At the end of r it returns io.EOF, also after a last line
// with no newline, which it returns first.
func readLine(r *bufio.Reader, left *int) (string, error) {
	var line []byte
	for {
		part, err := r.ReadSlice('\n')
		*left -= len(part)
		if *left < 0 {
			return "", errLong
		}
		line = append(line, part...)
		switch {
		case err == nil:
			return string(line[:len(line)-1]), nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF) && len(line) > 0:
			return string(line), nil
		default:
			return "", err
		}
	}
}

// update is one ref of a push: the value that the caller expects at the
// remote, Old, which is zeroID for a ref that must not exist, and the value
// that it asks for, New.
type update struct {
	Old, New, Ref string
}

// readFetch reads the body of Fetch: lines "want ID REF", one for each
// object that the caller asks for, with the name of a branch or a tag that
// it gives the object, and lines "have ID", one for each commit that the
// caller holds. The name goes into the header of the bundle, whose lines
// git reads by their spaces.
func readFetch(r io.Reader) (wants []head, haves []string, err error) {
	br, left := bufio.NewReader(r), maxHead
	for {
		line, err := readLine(br, &left)
		if errors.Is(err, io.EOF) {
			return wants, haves, nil
		}
		if err != nil {
			return nil, nil, err
		}
		f := strings.Split(line, " ")
		switch {
		case len(f) == 3 && f[0] == "want" && validID(f[1]) && validRef(f[2]):
			wants = append(wants, head{f[1], f[2]})
		case len(f) == 2 && f[0] == "have" && validID(f[1]):
			haves = append(haves, f[1])
		default:
			return nil, nil, fmt.Errorf("a line of the body is neither \"want ID REF\", with the name of a branch or a tag, nor \"have ID\", with an id of SHA-1 of 40 digits: %.80q", line)
		}
	}
}

// writeFetch writes the body of Fetch.
func writeFetch(w io.Writer, wants []head, haves []string) error {
	bw := bufio.NewWriter(w)
	for _, h := range wants {
		fmt.Fprintf(bw, "want %s %s\n", h.id, h.ref)
	}
	for _, id := range haves {
		fmt.Fprintf(bw, "have %s\n", id)
	}
	return bw.Flush()
}

// readUpdates reads the head of a body of Push: lines "OLD NEW REF", up to a
// blank line. The bundle follows in br.
func readUpdates(br *bufio.Reader) ([]update, error) {
	left := maxHead
	var ups []update
	for {
		line, err := readLine(br, &left)
		if errors.Is(err, io.EOF) {
			return nil, errors.New("the body ends before the blank line that comes before the bundle")
		}
		if err != nil {
			return nil, err
		}
		if line == "" {
			return ups, nil
		}
		f := strings.Split(line, " ")
		if len(f) != 3 || !validID(f[0]) || !validID(f[1]) || f[2] == "" {
			return nil, fmt.Errorf("a line of the body is not \"OLD NEW REF\", with ids of SHA-1 of 40 digits: %.80q", line)
		}
		ups = append(ups, update{Old: f[0], New: f[1], Ref: f[2]})
	}
}

// readBundle reads the header of a bundle of version 2 from br, up to its
// blank line, and returns the ids of its heads and of its prerequisites. The
// pack follows in br. The header counts against maxHead, as the lines of a
// body do.
func readBundle(br *bufio.Reader) (heads map[string]bool, prereqs []string, err error) {
	left := maxHead
	if line, err := readLine(br, &left); err != nil || line != "# v2 git bundle" {
		return nil, nil, errors.New("the body's bundle does not start with \"# v2 git bundle\"")
	}
	heads = map[string]bool{}
	for {
		line, err := readLine(br, &left)
		if errors.Is(err, io.EOF) {
			return nil, nil, errors.New("the body's bundle ends before its pack")
		}
		if err != nil {
			return nil, nil, err
		}
		if line == "" {
			return heads, prereqs, nil
		}
		if rest, ok := strings.CutPrefix(line, "-"); ok {
			id, _, _ := strings.Cut(rest, " ")
			if !validID(id) {
				return nil, nil, fmt.Errorf("a prerequisite of the bundle is not \"-ID COMMENT\": %.80q", line)
			}
			prereqs = append(prereqs, id)
			continue
		}
		id, name, _ := strings.Cut(line, " ")
		if !validID(id) || name == "" {
			return nil, nil, fmt.Errorf("a head of the bundle is not \"ID REF\": %.80q", line)
		}
		heads[id] = true
	}
}

// writeUpdates writes the head of a body of Push, with its blank line.
func writeUpdates(w io.Writer, ups []update) error {
	bw := bufio.NewWriter(w)
	for _, u := range ups {
		fmt.Fprintf(bw, "%s %s %s\n", u.Old, u.New, u.Ref)
	}
	bw.WriteString("\n")
	return bw.Flush()
}

// Allowed reports whether ref matches one of patterns. A pattern is a ref's
// full name, or a name with one "*", which matches any run of characters,
// "/" among them, as in the pattern of a refspec of git.
func Allowed(patterns []string, ref string) bool {
	for _, p := range patterns {
		pre, post, glob := strings.Cut(p, "*")
		if !glob && p == ref || glob && len(ref) >= len(pre)+len(post) && strings.HasPrefix(ref, pre) && strings.HasSuffix(ref, post) {
			return true
		}
	}
	return false
}

// ValidPattern reports whether p is a pattern that Allowed takes: a name
// that starts with refs/ and has at most one "*".
func ValidPattern(p string) bool {
	return strings.HasPrefix(p, "refs/") && strings.Count(p, "*") <= 1 && !strings.ContainsAny(p, " \t\n\\")
}
