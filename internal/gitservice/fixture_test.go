package gitservice

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/service"
)

// needGit skips a test on a host without git.
func needGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is missing")
	}
}

// gitEnv is the environment of the tests' own git: no config of the host,
// and an identity for a commit.
func gitEnv(t *testing.T) []string {
	home := t.TempDir()
	return []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t.invalid",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t.invalid",
		"LC_ALL=C",
	}
}

// sh runs git with args in dir, and returns its standard output, trimmed.
func sh(t *testing.T, env []string, dir string, args ...string) string {
	t.Helper()
	out, err := shErr(env, dir, args...)
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

func shErr(env []string, dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = env
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	return strings.TrimSpace(out.String()), err
}

// world is a remote at a path with a clone that writes to it from outside
// the service, and a service of the remote.
type world struct {
	t      *testing.T
	env    []string
	remote string
	// outside is a clone of the remote that pushes to it directly.
	outside string
	svc     *Service
	h       http.Handler
	log     *syncBuffer
}

// newWorld makes a remote with one commit on main, and a service that allows
// allow.
func newWorld(t *testing.T, allow ...string) *world {
	t.Helper()
	return newWorldOf(t, Config{Allow: allow})
}

// newWorldOf is newWorld with the patterns and the bounds of c.
func newWorldOf(t *testing.T, c Config) *world {
	t.Helper()
	needGit(t)
	w := &world{t: t, env: gitEnv(t), log: &syncBuffer{}}
	dir := t.TempDir()
	w.remote = filepath.Join(dir, "remote.git")
	w.outside = filepath.Join(dir, "outside")
	sh(t, w.env, dir, "init", "--quiet", "--bare", "--initial-branch=main", w.remote)
	sh(t, w.env, dir, "clone", "--quiet", w.remote, w.outside)
	w.commit("one")
	sh(t, w.env, w.outside, "push", "--quiet", "origin", "HEAD:refs/heads/main")
	c.Name = "git.test"
	c.Remote = w.remote
	c.Copy = filepath.Join(dir, "copy.git")
	c.Log = slog.New(slog.NewTextHandler(w.log, nil))
	c.Env = []string{"PATH=" + os.Getenv("PATH")}
	svc, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	w.svc = svc
	w.h = svc.Handler()
	return w
}

// commit commits a file named and holding text in the outside clone, and
// returns the commit's id.
func (w *world) commit(text string) string {
	w.t.Helper()
	if err := os.WriteFile(filepath.Join(w.outside, text), []byte(text+"\n"), 0o644); err != nil {
		w.t.Fatal(err)
	}
	sh(w.t, w.env, w.outside, "add", text)
	sh(w.t, w.env, w.outside, "commit", "--quiet", "-m", text)
	return sh(w.t, w.env, w.outside, "rev-parse", "HEAD")
}

// at returns the id of ref at the remote, or "" when it has none.
func (w *world) at(ref string) string {
	out, err := shErr(w.env, w.remote, "rev-parse", "--verify", "--quiet", ref)
	if err != nil {
		return ""
	}
	return out
}

// post calls the endpoint of the service as the realm path scope.
func (w *world) post(scope, endpoint string, body io.Reader) *http.Response {
	w.t.Helper()
	socket := listen(w.t, w.h)
	return postTo(w.t, socket, scope, "/git.test/"+endpoint, body)
}

func postTo(t *testing.T, socket, scope, path string, body io.Reader) *http.Response {
	t.Helper()
	resp, err := postErr(socket, scope, path, body)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

// postErr is postTo for a goroutine of a test, which may not stop the test.
// The caller closes the answer's body.
func postErr(socket, scope, path string, body io.Reader) (*http.Response, error) {
	c := &http.Client{Transport: &http.Transport{DialContext: dialUnix(socket)}}
	req, err := http.NewRequest(http.MethodPost, "http://sealab"+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set(service.ScopeHeader, scope)
	return c.Do(req)
}

func dialUnix(socket string) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}
}

// listen serves h on a new unix socket, and returns its path. A unix
// socket's path is short, so it is below os.TempDir and not t.TempDir.
func listen(t *testing.T, h http.Handler) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "gs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return socket
}

// holds reports whether the service's copy holds the object id.
func (w *world) holds(id string) bool {
	_, err := shErr(w.env, w.svc.c.Copy, "cat-file", "-e", id)
	return err == nil
}

// quarantines returns the quarantines that are left in the copy.
func (w *world) quarantines() []string {
	left, _ := filepath.Glob(filepath.Join(w.svc.c.Copy, "objects", "quarantine-*"))
	return left
}

// refused calls the endpoint and returns its error, which must have the
// status status.
func (w *world) refused(endpoint string, body io.Reader, status int) service.Error {
	w.t.Helper()
	resp := w.post("/r", endpoint, body)
	var e service.Error
	decode(w.t, resp, &e)
	if resp.StatusCode != status {
		w.t.Fatalf("%s: %d %+v, want %d", endpoint, resp.StatusCode, e, status)
	}
	return e
}

// records returns the lines of the record.
func (w *world) records() []string {
	return strings.Split(strings.TrimSpace(w.log.String()), "\n")
}

// syncBuffer is a buffer that calls at once may write.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// decode decodes the JSON answer of resp into v.
func decode(t *testing.T, resp *http.Response, v any) {
	t.Helper()
	if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
		t.Fatal(err)
	}
}
