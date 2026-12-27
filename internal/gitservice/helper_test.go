package gitservice

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/service"
)

// TestMain runs the test binary as the helper when git runs it under the
// helper's name: helperPath links that name to the binary.
func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == HelperName {
		os.Exit(HelperMain(os.Args[1:], os.Getenv("SEALAB_SOCKET"), os.Getenv("GIT_DIR"), os.Environ(), os.Stdin, os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

// realm stands in for a realm socket: GET / lists the names that it holds,
// and a call of the name git reaches the service as the realm path /r, as the
// Linker passes it on. A realm with held false holds no name, and the Linker
// answers not_found to a call of git.
func (w *world) realm(held bool) string {
	w.t.Helper()
	return listen(w.t, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/" {
			rw.Header().Set("Content-Type", "application/json")
			if held {
				fmt.Fprintf(rw, `{"services":[{"service":"/git","protocol":%q}]}`, Protocol)
			} else {
				rw.Write([]byte(`{"services":[]}`))
			}
			return
		}
		endpoint, ok := strings.CutPrefix(r.URL.Path, "/git/")
		if !held || !ok {
			service.WriteError(rw, service.Errorf(service.NotFound, "not found"))
			return
		}
		r.URL.Path = "/git.test/" + endpoint
		r.URL.RawPath = ""
		r.Header.Set(service.ScopeHeader, "/r")
		w.h.ServeHTTP(rw, r)
	}))
}

// task is a client of the realm socket, as a task of the work image is: its
// git finds the helper on PATH, and the helper finds the socket in
// SEALAB_SOCKET.
type task struct {
	w   *world
	env []string
	dir string
}

// newTask links the helper's name to the test binary, which TestMain runs
// as the helper, and returns a task of the realm socket socket.
func (w *world) newTask(socket string) *task {
	w.t.Helper()
	bin := w.t.TempDir()
	self, err := os.Executable()
	if err != nil {
		w.t.Fatal(err)
	}
	if err := os.Symlink(self, filepath.Join(bin, HelperName)); err != nil {
		w.t.Fatal(err)
	}
	env := append(gitEnv(w.t), "SEALAB_SOCKET="+socket)
	for i, kv := range env {
		if strings.HasPrefix(kv, "PATH=") {
			env[i] = "PATH=" + bin + ":" + strings.TrimPrefix(kv, "PATH=")
		}
	}
	return &task{w: w, env: env, dir: w.t.TempDir()}
}

func (k *task) git(dir string, args ...string) string {
	k.w.t.Helper()
	return sh(k.w.t, k.env, filepath.Join(k.dir, dir), args...)
}

func (k *task) gitErr(dir string, args ...string) (string, error) {
	return shErr(k.env, filepath.Join(k.dir, dir), args...)
}

func (k *task) commit(dir, name string, content []byte) string {
	k.w.t.Helper()
	if err := os.WriteFile(filepath.Join(k.dir, dir, name), content, 0o644); err != nil {
		k.w.t.Fatal(err)
	}
	k.git(dir, "add", name)
	k.git(dir, "commit", "--quiet", "-m", name)
	return k.git(dir, "rev-parse", "HEAD")
}

func TestPlainGitClonesFetchesAndPushesThroughTheHelper(t *testing.T) {
	w := newWorld(t, "refs/heads/agent/*")
	k := w.newTask(w.realm(true))
	one := w.at("refs/heads/main")

	k.git("", "clone", "--quiet", "sealab::git", "c")
	if got := k.git("c", "rev-parse", "HEAD"); got != one {
		t.Fatalf("the clone is at %s, want %s", got, one)
	}
	if got := k.git("c", "symbolic-ref", "HEAD"); got != "refs/heads/main" {
		t.Errorf("the clone checked out %s", got)
	}

	// A fetch brings only the new commit: the bundle has the clone's
	// commit as its prerequisite.
	two := w.commit("two")
	sh(t, w.env, w.outside, "push", "--quiet", "origin", "HEAD:refs/heads/main")
	k.git("c", "fetch", "--quiet", "origin")
	if got := k.git("c", "rev-parse", "origin/main"); got != two {
		t.Fatalf("origin/main is %s after the fetch, want %s", got, two)
	}
	rec := w.records()
	if last := rec[len(rec)-1]; !strings.Contains(last, "endpoint=Fetch") || !strings.Contains(last, "wants=1 haves=1") {
		t.Errorf("the fetch's record is %q, want one want and one have", last)
	}

	// A push of a ref that the service allows lands.
	k.git("c", "checkout", "--quiet", "-b", "work", "origin/main")
	three := k.commit("c", "three", []byte("three\n"))
	k.git("c", "push", "--quiet", "origin", "work:refs/heads/agent/work")
	if w.at("refs/heads/agent/work") != three {
		t.Fatalf("the remote's agent/work is %q, want %s", w.at("refs/heads/agent/work"), three)
	}

	// A push of a ref that it does not allow is refused, and names the
	// ref.
	out, err := k.gitErr("c", "push", "origin", "work:refs/heads/main")
	if err == nil || !strings.Contains(out, "refs/heads/main") || !strings.Contains(out, "allows refs/heads/agent/*") {
		t.Errorf("a push of main: %v\n%s", err, out)
	}
	if w.at("refs/heads/main") != two {
		t.Error("main moved")
	}

	// A push with force that moves the ref back lands.
	k.git("c", "push", "--quiet", "origin", "+"+one+":refs/heads/agent/work")
	if w.at("refs/heads/agent/work") != one {
		t.Errorf("the push back left agent/work at %s", w.at("refs/heads/agent/work"))
	}
	// A deletion is refused.
	if out, err := k.gitErr("c", "push", "origin", ":refs/heads/agent/work"); err == nil || !strings.Contains(out, "deletes no ref") {
		t.Errorf("a deletion: %v\n%s", err, out)
	}
}

func TestAPushOfMoreThanOneMiBAndAFullClone(t *testing.T) {
	w := newWorld(t, "refs/heads/*")
	k := w.newTask(w.realm(true))
	k.git("", "clone", "--quiet", "sealab::git", "c")
	big := make([]byte, 3<<20)
	rand.Read(big)
	id := k.commit("c", "big", big)
	k.git("c", "push", "--quiet", "origin", "HEAD:refs/heads/big")
	if w.at("refs/heads/big") != id {
		t.Fatalf("the push of 3 MiB did not land")
	}
	k.git("", "clone", "--quiet", "--branch", "big", "sealab::git", "d")
	if got, err := os.ReadFile(filepath.Join(k.dir, "d", "big")); err != nil || len(got) != len(big) {
		t.Errorf("the second clone's file: %d bytes, %v", len(got), err)
	}
}

func TestARealmWithoutTheNameCannotFetchOrPush(t *testing.T) {
	w := newWorld(t, "refs/heads/*")
	with := w.newTask(w.realm(true))
	with.git("", "clone", "--quiet", "sealab::git", "c")
	without := w.newTask(w.realm(false))
	without.dir = with.dir
	for _, args := range [][]string{{"fetch", "origin"}, {"push", "origin", "HEAD:refs/heads/x"}} {
		out, err := without.gitErr("c", args...)
		if err == nil || !strings.Contains(out, "this realm holds no name git") {
			t.Errorf("git %s in a realm without git: %v\n%s", args[0], err, out)
		}
	}
	if w.at("refs/heads/x") != "" {
		t.Error("the push landed")
	}
}

// A realm that holds the name for a service of another protocol is told that,
// and not that it holds no name.
func TestAFetchSaysThatTheNameLeadsToAServiceOfAnotherProtocol(t *testing.T) {
	w := newWorld(t, "refs/heads/*")
	with := w.newTask(w.realm(true))
	with.git("", "clone", "--quiet", "sealab::git", "c")
	other := w.newTask(listen(t, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/" {
			rw.Write([]byte(`{"services":[{"service":"/git","protocol":"other/v1"}]}`))
			return
		}
		service.WriteError(rw, service.Errorf(service.NotFound, "not found"))
	})))
	other.dir = with.dir
	out, err := other.gitErr("c", "fetch", "origin")
	if err == nil || !strings.Contains(out, `this realm's name git leads to a service of the protocol "other/v1"`) {
		t.Errorf("git fetch: %v\n%s", err, out)
	}
}

func TestJJFetchesAndPushesFromAnAddedWorkspace(t *testing.T) {
	jj, err := exec.LookPath("jj")
	if err != nil {
		t.Skip("jj is missing")
	}
	w := newWorld(t, "refs/heads/agent/*")
	k := w.newTask(w.realm(true))
	config := filepath.Join(t.TempDir(), "jj.toml")
	os.WriteFile(config, nil, 0o600)
	k.env = append(k.env, "JJ_CONFIG="+config, "JJ_USER=t", "JJ_EMAIL=t@t.invalid")
	run := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command(jj, args...)
		cmd.Dir = filepath.Join(k.dir, dir)
		cmd.Env = k.env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("jj %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return string(out)
	}
	run("", "git", "clone", "--colocate", "sealab::git", "j")
	run("j", "workspace", "add", "../j2")

	two := w.commit("two")
	sh(t, w.env, w.outside, "push", "--quiet", "origin", "HEAD:refs/heads/main")
	run("j2", "git", "fetch")
	if got := strings.TrimSpace(run("j2", "log", "--no-graph", "-r", "main@origin", "-T", "commit_id")); got != two {
		t.Fatalf("main@origin is %s after jj git fetch, want %s", got, two)
	}

	run("j2", "new", "main@origin", "-m", "four")
	os.WriteFile(filepath.Join(k.dir, "j2", "four"), []byte("four\n"), 0o644)
	run("j2", "bookmark", "create", "agent/four", "-r", "@")
	run("j2", "git", "push", "--bookmark", "agent/four")
	four := strings.TrimSpace(run("j2", "log", "--no-graph", "-r", "agent/four", "-T", "commit_id"))
	if w.at("refs/heads/agent/four") != four {
		t.Fatalf("the remote's agent/four is %q, want %s", w.at("refs/heads/agent/four"), four)
	}
	// Back to main, with jj's lease on four.
	run("j2", "bookmark", "set", "agent/four", "-r", "main@origin", "--allow-backwards")
	run("j2", "git", "push", "--bookmark", "agent/four")
	if w.at("refs/heads/agent/four") != two {
		t.Errorf("the push back left agent/four at %s", w.at("refs/heads/agent/four"))
	}
}

// fakeHelper is a helper of a realm socket whose service answers Refs with
// refs and Fetch with fetch, in a bare repository of its own.
func fakeHelper(t *testing.T, refs string, fetch []byte) *Helper {
	t.Helper()
	needGit(t)
	env := gitEnv(t)
	dir := t.TempDir()
	sh(t, env, dir, "init", "--quiet", "--bare", "r.git")
	socket := listen(t, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/git/Refs":
			rw.Write([]byte(refs))
		case "/git/Fetch":
			rw.Write(fetch)
		default:
			service.WriteError(rw, service.Errorf(service.NotFound, "not found"))
		}
	}))
	return &Helper{Name: "git", Socket: socket, GitDir: filepath.Join(dir, "r.git"), Env: env}
}

// A remote sealab::git/NAME is the path /git/NAME of the realm, and the line
// of a path that the realm does not hold gives the bind of that path.
func TestTheHelperTakesAPathOfTheRealm(t *testing.T) {
	needGit(t)
	id := strings.Repeat("a", 40)
	var seen []string
	socket := listen(t, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.Path)
		switch r.URL.Path {
		case "/git/sealab/Refs":
			rw.Write([]byte(`{"head":"refs/heads/a","refs":[{"ref":"refs/heads/a","id":"` + id + `"}]}`))
		case "/":
			rw.Write([]byte(`{"services":[]}`))
		default:
			service.WriteError(rw, service.Errorf(service.NotFound, "not found"))
		}
	}))
	run := func(name string) (string, error) {
		var out bytes.Buffer
		h := &Helper{Name: name, Socket: socket, GitDir: t.TempDir(), Env: gitEnv(t)}
		err := h.Run(t.Context(), strings.NewReader("list\n"), &out)
		return out.String(), err
	}
	for _, name := range []string{"git/sealab", "/git/sealab"} {
		if out, err := run(name); err != nil || out != id+" refs/heads/a\n@refs/heads/a HEAD\n\n" {
			t.Errorf("a list of sealab::%s: %v %q, after %v", name, err, out, seen)
		}
	}
	if _, err := run("git/none"); err == nil || !strings.Contains(err.Error(), "--bind /git/none=SOURCE") {
		t.Errorf("a list of a path that the realm does not hold: %v", err)
	}
	for _, name := range []string{"git//x", "./git", "git/", ""} {
		if _, err := run(name); err == nil || !strings.Contains(err.Error(), "does not name a service") {
			t.Errorf("a list of sealab::%s: %v", name, err)
		}
	}
}

func TestTheHelperChecksTheListBeforeItPrintsALine(t *testing.T) {
	id := strings.Repeat("a", 40)
	good := `{"ref":"refs/heads/a","id":"` + id + `"}`
	for why, refs := range map[string]string{
		"an id that is not one":     `{"refs":[` + good + `,{"ref":"refs/heads/b","id":"x"}]}`,
		"an id of 64 digits":        `{"refs":[` + good + `,{"ref":"refs/heads/b","id":"` + strings.Repeat("a", 64) + `"}]}`,
		"a name with a space":       `{"refs":[` + good + `,{"ref":"refs/heads/b c","id":"` + id + `"}]}`,
		"a name with a newline":     `{"refs":[` + good + `,{"ref":"refs/heads/b\n` + id + ` refs/heads/c","id":"` + id + `"}]}`,
		"a name that git refuses":   `{"refs":[` + good + `,{"ref":"refs/heads/b..c","id":"` + id + `"}]}`,
		"a ref of no branch or tag": `{"refs":[` + good + `,{"ref":"refs/notes/b","id":"` + id + `"}]}`,
		"a ref twice":               `{"refs":[` + good + `,` + good + `]}`,
		"a HEAD of no listed ref":   `{"head":"refs/heads/b","refs":[` + good + `]}`,
		"a HEAD of a tag":           `{"head":"refs/tags/t","refs":[` + good + `,{"ref":"refs/tags/t","id":"` + id + `"}]}`,
	} {
		h := fakeHelper(t, refs, nil)
		var out bytes.Buffer
		if err := h.Run(t.Context(), strings.NewReader("list\n"), &out); err == nil || out.Len() != 0 {
			t.Errorf("a list with %s: %v, and the helper printed %q", why, err, out.String())
		}
	}
	h := fakeHelper(t, `{"head":"refs/heads/a","refs":[`+good+`]}`, nil)
	var out bytes.Buffer
	if err := h.Run(t.Context(), strings.NewReader("list\n"), &out); err != nil || out.String() != id+" refs/heads/a\n@refs/heads/a HEAD\n\n" {
		t.Errorf("a list that is well formed: %v %q", err, out.String())
	}
}

func TestTheHelperChecksThatAFetchBroughtEachCommit(t *testing.T) {
	needGit(t)
	env := gitEnv(t)
	dir := t.TempDir()
	sh(t, env, dir, "init", "--quiet", "--bare", "empty.git")
	// A bundle that names a head and holds no object.
	cmd := gitCommand(t.Context(), env, filepath.Join(dir, "empty.git"), "pack-objects", "--stdout", "-q")
	cmd.Stdin = strings.NewReader("")
	pack, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("a", 40)
	bundle := append([]byte("# v2 git bundle\n"+id+" refs/heads/a\n\n"), pack...)
	h := fakeHelper(t, "", bundle)
	var out bytes.Buffer
	if err := h.Run(t.Context(), strings.NewReader("fetch "+id+" refs/heads/a\n\n"), &out); err == nil || !strings.Contains(err.Error(), id) {
		t.Errorf("a fetch whose bundle lacks the commit: %v, and the helper printed %q", err, out.String())
	}
}

// After a fetch, the helper checks that the repository holds all that each
// wanted commit reaches, and not the commit alone.
func TestTheHelperChecksThatAFetchBroughtAllThatACommitNeeds(t *testing.T) {
	needGit(t)
	env := gitEnv(t)
	dir := t.TempDir()
	sh(t, env, dir, "init", "--quiet", "src")
	src := filepath.Join(dir, "src")
	os.WriteFile(filepath.Join(src, "a"), []byte("a\n"), 0o644)
	sh(t, env, src, "add", "a")
	sh(t, env, src, "commit", "--quiet", "-m", "a")
	id := sh(t, env, src, "rev-parse", "HEAD")
	tree := sh(t, env, src, "rev-parse", "HEAD^{tree}")
	// A bundle whose pack holds the commit, and not its tree.
	cmd := gitCommand(t.Context(), env, filepath.Join(src, ".git"), "pack-objects", "--stdout", "-q")
	cmd.Stdin = strings.NewReader(id + "\n")
	pack, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	bundle := append([]byte("# v2 git bundle\n"+id+" refs/heads/a\n\n"), pack...)
	h := fakeHelper(t, "", bundle)
	var out bytes.Buffer
	if err := h.Run(t.Context(), strings.NewReader("fetch "+id+" refs/heads/a\n\n"), &out); err == nil || !strings.Contains(err.Error(), tree) {
		t.Errorf("a fetch whose bundle lacks the commit's tree: %v, and the helper printed %q", err, out.String())
	}
}

func TestTheHelperTakesIDsOfSHA1Alone(t *testing.T) {
	h := fakeHelper(t, "", nil)
	var out bytes.Buffer
	if err := h.Run(t.Context(), strings.NewReader("option cas refs/heads/a:"+strings.Repeat("a", 64)+"\n"), &out); err != nil || !strings.HasPrefix(out.String(), "error") || !strings.Contains(out.String(), "SHA-1") {
		t.Errorf("a lease of an id of 64 digits: %v %q", err, out.String())
	}
}

func TestValidRefIsTheRuleOfGit(t *testing.T) {
	needGit(t)
	env := gitEnv(t)
	for _, name := range []string{
		"refs/heads/a", "refs/heads/a/b", "refs/tags/v1.0", "refs/heads/ü", "refs/heads/a-b_c+d",
		"refs/heads/a b", "refs/heads/a\tb", "refs/heads/a\x7fb", "refs/heads/a~b", "refs/heads/a^b", "refs/heads/a:b",
		"refs/heads/a?b", "refs/heads/a*b", "refs/heads/a[b", "refs/heads/a\\b", "refs/heads/a..b", "refs/heads/a@{b",
		"refs/heads/a//b", "refs/heads/a/", "refs/heads/a.", "refs/heads/.a", "refs/heads/a/.b", "refs/heads/a.lock",
		"refs/heads/a.lock/b", "refs/heads/@", "refs/heads/a@b", "refs/heads/a.b",
	} {
		_, err := shErr(env, t.TempDir(), "check-ref-format", name)
		if got, want := validRef(name), err == nil; got != want {
			t.Errorf("validRef(%q) = %v, and git check-ref-format says %v", name, got, want)
		}
	}
	for _, name := range []string{"refs/heads/", "refs/notes/a", "HEAD", "refs/heads"} {
		if validRef(name) {
			t.Errorf("validRef(%q), which is no branch or tag", name)
		}
	}
}

// git 2.39 does not read a bundle from "-": "git bundle unbundle -" ends there
// with "could not open '-'". A stand-in git refuses as it does. The test runs
// the helper in its own process, because git puts its own directory before PATH
// for a helper that it starts.
func TestAFetchGivesTheBundleToAGitThatReadsNoBundleFromADash(t *testing.T) {
	w := newWorld(t, "refs/heads/*")
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is missing")
	}
	bin := t.TempDir()
	script := "#!/bin/sh\nif [ \"$3 $4 $5\" = \"bundle unbundle -\" ]; then echo \"error: could not open '-'\" >&2; exit 1; fi\nexec " + real + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	socket, env, dir := w.realm(true), gitEnv(t), t.TempDir()
	sh(t, env, dir, "init", "--quiet", "--bare", ".")
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	one := w.at("refs/heads/main")
	var out, errs bytes.Buffer
	in := strings.NewReader("list\nfetch " + one + " refs/heads/main\n\n\n")
	if status := HelperMain([]string{"origin", "git"}, socket, dir, env, in, &out, &errs); status != 0 {
		t.Fatalf("status %d, stderr %s", status, errs.String())
	}
	if got := sh(t, env, dir, "cat-file", "-t", one); got != "commit" {
		t.Errorf("the repository holds %s as %q", one, got)
	}
}
