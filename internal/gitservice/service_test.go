package gitservice

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

func TestTheDescriptionStatesTheProtocol(t *testing.T) {
	w := newWorld(t)
	d := servicetest.Check(t, w.h, "git.test")
	if d.Protocol != Protocol {
		t.Errorf("the protocol is %q, want %q", d.Protocol, Protocol)
	}
	var names []string
	for _, e := range d.Endpoints {
		names = append(names, e.Name)
	}
	if strings.Join(names, " ") != "Refs Fetch Push" {
		t.Errorf("the endpoints are %v", names)
	}
}

// The description shows the name by which a realm holds the service by
// convention.
func TestTheDescriptionShowsTheNamesOfTheJob(t *testing.T) {
	d := servicetest.Check(t, newWorld(t).h, "git.test")
	if !strings.Contains(d.Description, "such as s/git,") {
		t.Errorf("the description is %q", d.Description)
	}
}

func TestRefsFetchesAndAnswersTheRemote(t *testing.T) {
	w := newWorld(t)
	one := w.at("refs/heads/main")
	sh(t, w.env, w.outside, "tag", "-a", "-m", "v1", "v1")
	sh(t, w.env, w.outside, "push", "--quiet", "origin", "v1")
	tag := w.at("refs/tags/v1")
	resp := w.post("/r", "Refs", strings.NewReader("{}"))
	if resp.StatusCode != 200 {
		t.Fatalf("Refs: %d", resp.StatusCode)
	}
	var out refsOutput
	decode(t, resp, &out)
	if out.Head != "refs/heads/main" {
		t.Errorf("the head is %q", out.Head)
	}
	got := map[string]string{}
	for _, r := range out.Refs {
		got[r.Ref] = r.ID
	}
	if len(got) != 2 || got["refs/heads/main"] != one || got["refs/tags/v1"] != tag {
		t.Errorf("the refs are %v, want main at %s and v1 at %s", got, one, tag)
	}
	if typ := sh(t, w.env, w.svc.c.Copy, "cat-file", "-t", tag); typ != "tag" {
		t.Errorf("the copy holds the tag as %q", typ)
	}
}

func TestRefsWhenTheRemoteIsDown(t *testing.T) {
	w := newWorld(t)
	if err := os.Rename(w.remote, w.remote+".gone"); err != nil {
		t.Fatal(err)
	}
	resp := w.post("/r", "Refs", strings.NewReader("{}"))
	var e service.Error
	decode(t, resp, &e)
	if resp.StatusCode != http.StatusServiceUnavailable || e.Code != service.Unavailable {
		t.Fatalf("Refs of a remote that is gone: %d %+v", resp.StatusCode, e)
	}
	if rec := w.records(); !strings.Contains(rec[len(rec)-1], "result=failed") || !strings.Contains(rec[len(rec)-1], "error=") {
		t.Errorf("the record of the call is %q", rec[len(rec)-1])
	}
}

// fetchBody is a body of Fetch.
func fetchBody(wants []head, haves ...string) io.Reader {
	var b bytes.Buffer
	writeFetch(&b, wants, haves)
	return &b
}

func TestFetchGivesOnlyWhatTheCallerLacks(t *testing.T) {
	w := newWorld(t)
	one := w.at("refs/heads/main")
	two := w.commit("two")
	sh(t, w.env, w.outside, "push", "--quiet", "origin", "HEAD:refs/heads/main")
	w.post("/r", "Refs", strings.NewReader("{}"))

	resp := w.post("/r", "Fetch", fetchBody([]head{{two, "refs/heads/main"}}, one))
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("Fetch: %d %s", resp.StatusCode, b)
	}
	bundle, _ := io.ReadAll(resp.Body)
	// A prerequisite is "-" obj-id SP comment LF, by gitformat-bundle(5),
	// "Format", with an empty comment.
	if !bytes.HasPrefix(bundle, []byte("# v2 git bundle\n-"+one+" \n"+two+" refs/heads/main\n\n")) {
		t.Fatalf("the bundle's header is %q", bundle[:min(len(bundle), 200)])
	}
	// A repository that holds one takes the bundle, and gets the commit,
	// its tree and its new blob: three objects.
	dir := t.TempDir()
	sh(t, w.env, dir, "init", "--quiet", "--bare", "r.git")
	r := filepath.Join(dir, "r.git")
	sh(t, w.env, r, "fetch", "--quiet", w.remote, one+":refs/heads/one")
	before := strings.Count(sh(t, w.env, r, "rev-list", "--objects", "--all"), "\n")
	cmd := gitCommand(context.Background(), w.env, r, "bundle", "unbundle", "/dev/stdin")
	cmd.Stdin = bytes.NewReader(bundle)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("unbundle: %v %s", err, out)
	}
	sh(t, w.env, r, "update-ref", "refs/heads/two", two)
	after := strings.Count(sh(t, w.env, r, "rev-list", "--objects", "--all"), "\n")
	if after-before != 3 {
		t.Errorf("the bundle added %d objects, want 3", after-before)
	}
	// A repository without one refuses it: one is a prerequisite.
	sh(t, w.env, dir, "init", "--quiet", "--bare", "empty.git")
	cmd = gitCommand(context.Background(), w.env, filepath.Join(dir, "empty.git"), "bundle", "unbundle", "/dev/stdin")
	cmd.Stdin = bytes.NewReader(bundle)
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "prerequisite") {
		t.Errorf("an empty repository took a bundle whose prerequisite it lacks: %v %s", err, out)
	}
}

func TestFetchOfAnObjectThatTheCopyLacks(t *testing.T) {
	w := newWorld(t)
	resp := w.post("/r", "Fetch", fetchBody([]head{{strings.Repeat("ab", 20), "refs/heads/x"}}))
	var e service.Error
	decode(t, resp, &e)
	if resp.StatusCode != 404 || !strings.Contains(e.Message, "Refs") {
		t.Errorf("Fetch of an object that the copy lacks: %d %+v", resp.StatusCode, e)
	}
}

func TestFetchRefusesABodyOfAnotherForm(t *testing.T) {
	w := newWorld(t)
	for _, body := range []string{"", "want x refs/heads/main\n", "give " + strings.Repeat("a", 40) + "\n", strings.Repeat("a", maxHead+1)} {
		resp := w.post("/r", "Fetch", strings.NewReader(body))
		if resp.StatusCode != 400 {
			t.Errorf("Fetch of %.30q: %d, want 400", body, resp.StatusCode)
		}
	}
}

// pushBody is a body of Push: ups, and a bundle of their new values from the
// outside clone, less the haves.
func (w *world) pushBody(ups []update, haves ...string) io.Reader {
	w.t.Helper()
	var b bytes.Buffer
	writeUpdates(&b, ups)
	var heads []head
	for _, u := range ups {
		if u.New != zeroID {
			heads = append(heads, head{u.New, u.Ref})
		}
	}
	if err := writeBundle(context.Background(), w.env, filepath.Join(w.outside, ".git"), &b, heads, haves); err != nil {
		w.t.Fatal(err)
	}
	return &b
}

func TestPushRefusesTheWholePushWhenARefIsOutsideTheConfiguration(t *testing.T) {
	w := newWorld(t, "refs/heads/agent/*")
	one := w.at("refs/heads/main")
	two := w.commit("two")
	resp := w.post("/r", "Push", w.pushBody([]update{
		{zeroID, two, "refs/heads/agent/a"},
		{one, two, "refs/heads/main"},
	}, one))
	var e service.Error
	decode(t, resp, &e)
	if resp.StatusCode != 400 || e.Code != service.InvalidArgument {
		t.Fatalf("Push of a ref outside the configuration: %d %+v", resp.StatusCode, e)
	}
	if !strings.Contains(e.Message, "refs/heads/main") || !strings.Contains(e.Message, "refs/heads/agent/*") {
		t.Errorf("the message does not name the ref and the configuration: %q", e.Message)
	}
	if w.at("refs/heads/main") != one || w.at("refs/heads/agent/a") != "" {
		t.Errorf("the remote changed: main %s, agent/a %q", w.at("refs/heads/main"), w.at("refs/heads/agent/a"))
	}
	if rec := w.records(); !strings.Contains(rec[len(rec)-1], "result=refused") || !strings.Contains(rec[len(rec)-1], "refs/heads/main") {
		t.Errorf("the record is %q", rec[len(rec)-1])
	}
}

func TestPushDeletesNoRef(t *testing.T) {
	w := newWorld(t, "refs/heads/*")
	one := w.at("refs/heads/main")
	var b bytes.Buffer
	writeUpdates(&b, []update{{one, zeroID, "refs/heads/main"}})
	b.WriteString("# v2 git bundle\n\n")
	resp := w.post("/r", "Push", &b)
	var e service.Error
	decode(t, resp, &e)
	if resp.StatusCode != 400 || !strings.Contains(e.Message, "deletes no ref") {
		t.Errorf("Push of a deletion: %d %+v", resp.StatusCode, e)
	}
	if w.at("refs/heads/main") != one {
		t.Error("the remote lost main")
	}
}

func TestPushRefusesABundleThatLacksANewValue(t *testing.T) {
	w := newWorld(t, "refs/heads/*")
	one := w.at("refs/heads/main")
	two := w.commit("two")
	three := w.commit("three")
	w.post("/r", "Refs", strings.NewReader("{}"))
	var b, bundle bytes.Buffer
	writeUpdates(&b, []update{{zeroID, three, "refs/heads/x"}})
	// The bundle names three as its head, and holds two.
	writeBundle(context.Background(), w.env, filepath.Join(w.outside, ".git"), &bundle, []head{{two, "refs/heads/x"}}, []string{one})
	b.Write(bytes.Replace(bundle.Bytes(), []byte(two+" refs/heads/x\n"), []byte(three+" refs/heads/x\n"), 1))
	resp := w.post("/r", "Push", &b)
	var e service.Error
	decode(t, resp, &e)
	if resp.StatusCode != 400 || !strings.Contains(e.Message, "does not give each NEW") || w.at("refs/heads/x") != "" {
		t.Errorf("Push whose bundle lacks NEW: %d %+v, the remote's x %q", resp.StatusCode, e, w.at("refs/heads/x"))
	}
}

// pushOf calls Push and returns its answer.
func (w *world) pushOf(ups []update, haves ...string) pushOutput {
	w.t.Helper()
	// The helper lists before each push, and the list fetches the
	// prerequisites into the copy.
	w.post("/r", "Refs", strings.NewReader("{}"))
	resp := w.post("/r", "Push", w.pushBody(ups, haves...))
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		w.t.Fatalf("Push: %d %s", resp.StatusCode, b)
	}
	var out pushOutput
	decode(w.t, resp, &out)
	return out
}

func TestPushLandsAnAllowedRefWhichMayMoveInAnyWay(t *testing.T) {
	w := newWorld(t, "refs/heads/agent/*")
	one := w.at("refs/heads/main")
	two := w.commit("two")
	out := w.pushOf([]update{{zeroID, two, "refs/heads/agent/a/b"}}, one)
	if len(out.Refs) != 1 || !out.Refs[0].Landed || w.at("refs/heads/agent/a/b") != two {
		t.Fatalf("the push of a new ref: %+v, the remote has %q", out, w.at("refs/heads/agent/a/b"))
	}
	// Back to one, which is no fast forward: the bundle holds no object.
	out = w.pushOf([]update{{two, one, "refs/heads/agent/a/b"}}, one, two)
	if !out.Refs[0].Landed || w.at("refs/heads/agent/a/b") != one {
		t.Fatalf("the push back: %+v", out)
	}
	if rec := w.records(); !strings.Contains(rec[len(rec)-1], `refs="refs/heads/agent/a/b=landed"`) || !strings.Contains(rec[len(rec)-1], "realm=/r") {
		t.Errorf("the record is %q", rec[len(rec)-1])
	}
}

func TestPushWithAWrongOldValueDoesNotLand(t *testing.T) {
	w := newWorld(t, "refs/heads/*")
	one := w.at("refs/heads/main")
	two := w.commit("two")
	three := w.commit("three")
	// The caller expects two at main, and the remote holds one.
	out := w.pushOf([]update{{two, three, "refs/heads/main"}, {zeroID, three, "refs/heads/other"}}, one)
	if len(out.Refs) != 2 || out.Refs[0].Landed || !strings.Contains(out.Refs[0].Reason, "stale info") {
		t.Errorf("the push with a wrong old value: %+v", out.Refs)
	}
	if !out.Refs[1].Landed {
		t.Errorf("the other ref, with a right old value, did not land: %+v", out.Refs[1])
	}
	if w.at("refs/heads/main") != one {
		t.Error("main moved")
	}
	// A ref that must not exist, and exists, does not land either.
	out = w.pushOf([]update{{zeroID, two, "refs/heads/main"}}, one)
	if out.Refs[0].Landed || w.at("refs/heads/main") != one {
		t.Errorf("the push of a ref that exists, as new: %+v", out.Refs)
	}
}

func TestPushWhenTheRemoteIsDown(t *testing.T) {
	w := newWorld(t, "refs/heads/*")
	one := w.at("refs/heads/main")
	two := w.commit("two")
	body := w.pushBody([]update{{one, two, "refs/heads/main"}}, one)
	// The copy needs one for the bundle's prerequisite.
	w.post("/r", "Refs", strings.NewReader("{}"))
	os.Rename(w.remote, w.remote+".gone")
	resp := w.post("/r", "Push", body)
	var out pushOutput
	decode(t, resp, &out)
	if resp.StatusCode != 200 || len(out.Refs) != 1 || out.Refs[0].Landed || !strings.Contains(out.Refs[0].Reason, "cannot be reached") {
		t.Errorf("Push to a remote that is gone: %d %+v", resp.StatusCode, out)
	}
	if rec := w.records(); !strings.Contains(rec[len(rec)-1], "error=") {
		t.Errorf("the record does not say why: %q", rec[len(rec)-1])
	}
	if w.holds(two) || len(w.quarantines()) != 0 {
		t.Errorf("the push that did not land is in the service's directory: the copy holds it %v, quarantines %q", w.holds(two), w.quarantines())
	}
}

func TestTwoCallsAtOnceKeepTheCopyWhole(t *testing.T) {
	w := newWorldOf(t, Config{Allow: []string{"refs/heads/*"}, MaxCalls: 9})
	one := w.at("refs/heads/main")
	w.post("/r", "Refs", strings.NewReader("{}"))
	socket := listen(t, w.h)
	for round := range 4 {
		// The remote moves, so each Refs of the round fetches, and a
		// push runs beside them.
		name := string(rune('a' + round))
		sh(t, w.env, w.outside, "checkout", "--quiet", "-B", "b", one)
		id := w.commit("b" + name)
		body := w.pushBody([]update{{zeroID, id, "refs/heads/b" + name}}, one)
		// Many refs move, so that each fetch writes many and two fetches
		// at once would meet on a ref's lock.
		var refs strings.Builder
		for i := range 300 {
			fmt.Fprintf(&refs, "update refs/heads/o%s%d %s\n", name, i, id)
		}
		cmd := exec.Command("git", "update-ref", "--stdin")
		cmd.Dir, cmd.Env, cmd.Stdin = w.outside, w.env, strings.NewReader(refs.String())
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("update-ref: %v %s", err, out)
		}
		sh(t, w.env, w.outside, "push", "--quiet", "origin", "refs/heads/o"+name+"*:refs/heads/o"+name+"*")
		var wg sync.WaitGroup
		codes := make(chan int, 9)
		for range 8 {
			wg.Go(func() { codes <- postTo(t, socket, "/r", "/git.test/Refs", strings.NewReader("{}")).StatusCode })
		}
		wg.Go(func() { codes <- postTo(t, socket, "/r", "/git.test/Push", body).StatusCode })
		wg.Wait()
		close(codes)
		for c := range codes {
			if c != 200 {
				t.Errorf("round %d: a call at once answered %d", round, c)
			}
		}
		if w.at("refs/heads/b"+name) != id {
			t.Errorf("b%s did not land", name)
		}
	}
	if out, err := shErr(w.env, w.svc.c.Copy, "fsck", "--strict", "--no-dangling"); err != nil {
		t.Errorf("the copy is not whole: %v %s", err, out)
	}
}

func TestEachCallWritesOneLineOfRecord(t *testing.T) {
	w := newWorld(t, "refs/heads/*")
	w.post("/a/b", "Refs", strings.NewReader("{}"))
	w.post("/a/b", "Fetch", fetchBody([]head{{w.at("refs/heads/main"), "refs/heads/main"}}))
	rec := w.records()
	if len(rec) != 2 {
		t.Fatalf("the record has %d lines: %q", len(rec), rec)
	}
	for i, endpoint := range []string{"Refs", "Fetch"} {
		if !strings.Contains(rec[i], "msg=call endpoint="+endpoint+" realm=/a/b") || !strings.Contains(rec[i], "result=ok") {
			t.Errorf("the line of %s is %q", endpoint, rec[i])
		}
	}
}

func TestAllowedIsTheRuleOfARefspecPattern(t *testing.T) {
	for _, c := range []struct {
		patterns []string
		ref      string
		want     bool
	}{
		{[]string{"refs/heads/main"}, "refs/heads/main", true},
		{[]string{"refs/heads/main"}, "refs/heads/mainx", false},
		{[]string{"refs/heads/agent/*"}, "refs/heads/agent/a", true},
		{[]string{"refs/heads/agent/*"}, "refs/heads/agent/a/b", true},
		{[]string{"refs/heads/agent/*"}, "refs/heads/agent", false},
		{[]string{"refs/heads/agent-*"}, "refs/heads/agent-x", true},
		{[]string{"refs/heads/*/wip"}, "refs/heads/a/wip", true},
		{[]string{"refs/heads/*/wip"}, "refs/heads/a/wipe", false},
		{nil, "refs/heads/main", false},
	} {
		if got := Allowed(c.patterns, c.ref); got != c.want {
			t.Errorf("Allowed(%q, %q) = %v", c.patterns, c.ref, got)
		}
	}
	for _, p := range []string{"heads/main", "refs/heads/*/*", "refs/heads/a b"} {
		if ValidPattern(p) {
			t.Errorf("ValidPattern(%q)", p)
		}
	}
}

func TestTheRecordOfAFailureHoldsWhatGitSaid(t *testing.T) {
	err := gitError("ls-remote", errors.New("exit status 128"), "fatal: '/r' does not appear to be a git repository\nfatal: Could not read from remote repository.\n\nPlease make sure you have the correct access rights\nand the repository exists.\n")
	want := "git ls-remote: exit status 128: fatal: '/r' does not appear to be a git repository; fatal: Could not read from remote repository.; Please make sure you have the correct access rights; and the repository exists."
	if err.Error() != want {
		t.Errorf("the error is\n%s\nwant\n%s", err, want)
	}
}

func TestTheServiceTakesIDsOfSHA1Alone(t *testing.T) {
	w := newWorld(t, "refs/heads/*")
	long := strings.Repeat("ab", 32)
	e := w.refused("Fetch", fetchBody([]head{{long, "refs/heads/main"}}), http.StatusBadRequest)
	if !strings.Contains(e.Message, "SHA-1") {
		t.Errorf("Fetch of an id of 64 digits: %+v", e)
	}
	e = w.refused("Push", strings.NewReader(long+" "+long+" refs/heads/x\n\n"), http.StatusBadRequest)
	if !strings.Contains(e.Message, "SHA-1") {
		t.Errorf("Push of an id of 64 digits: %+v", e)
	}
}

// newCopy calls New for the copy dir of the remote.
func newCopy(dir, remote string) error {
	_, err := New(Config{Name: "git.test", Remote: remote, Copy: dir, Log: discardLog, Env: []string{"PATH=" + os.Getenv("PATH")}})
	return err
}

// New makes a copy only in a directory that is absent or empty, and takes
// again only a copy that it made of the same remote. It refuses every other
// directory, writes nothing in it, and says what the operator does.
func TestNewTakesOnlyItsOwnCopyOfItsRemote(t *testing.T) {
	needGit(t)
	env := gitEnv(t)
	dir := t.TempDir()
	own := filepath.Join(dir, "copy.git")
	empty := filepath.Join(dir, "empty")
	os.Mkdir(empty, 0o700)
	for _, d := range []string{own, empty} {
		if err := newCopy(d, "/r"); err != nil {
			t.Fatalf("New in the directory %s: %v", d, err)
		}
		if got, _ := shErr(env, d, "rev-parse", "--show-object-format"); got != "sha1" {
			t.Errorf("the copy in %s is of %q", d, got)
		}
	}
	// Its own copy, again: New gives it the copy's settings, and removes
	// a quarantine that a push left.
	sh(t, env, own, "config", "gc.auto", "1")
	left := filepath.Join(own, "objects", "quarantine-1", "pack")
	os.MkdirAll(left, 0o700)
	os.WriteFile(filepath.Join(left, "x.pack"), []byte("x"), 0o600)
	if err := newCopy(own, "/r"); err != nil {
		t.Fatal(err)
	}
	if got, _ := shErr(env, own, "config", "gc.auto"); got != "0" {
		t.Errorf("gc.auto is %q in the copy that New found", got)
	}
	if _, err := os.Stat(filepath.Dir(left)); !os.IsNotExist(err) {
		t.Errorf("the quarantine that a push left is there: %v", err)
	}

	sh(t, env, dir, "init", "--quiet", "--bare", "bare.git")
	sh(t, env, dir, "init", "--quiet", "--bare", "--object-format=sha256", "sha256.git")
	sh(t, env, dir, "config", "--file", filepath.Join(dir, "sha256.git", "config"), "sealab.remote", "/r")
	sh(t, env, dir, "init", "--quiet", "work")
	sh(t, env, dir, "config", "--file", filepath.Join(dir, "work", ".git", "config"), "sealab.remote", "/r")
	other := filepath.Join(dir, "other")
	os.Mkdir(other, 0o700)
	os.WriteFile(filepath.Join(other, "x"), []byte("x"), 0o600)
	for _, c := range []struct{ dir, why string }{
		{own, "a copy of /r, and the service's remote is /s"},
		{filepath.Join(dir, "bare.git"), "names no remote"},
		{filepath.Join(dir, "sha256.git"), "sha256"},
		{filepath.Join(dir, "work", ".git"), "not bare"},
		{filepath.Join(dir, "work"), "is no repository"},
		{other, "is no repository"},
	} {
		before := listing(t, c.dir)
		err := newCopy(c.dir, "/s")
		if err == nil || !strings.Contains(err.Error(), c.why) || !strings.Contains(err.Error(), "remove it") {
			t.Errorf("New with the remote /s in %s: %v, want %q", c.dir, err, c.why)
		}
		if after := listing(t, c.dir); after != before {
			t.Errorf("New changed what is in %s", c.dir)
		}
	}
}

// listing is every path below dir, with its size, a line each.
func listing(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, _ := d.Info()
		fmt.Fprintf(&b, "%s %d\n", p, info.Size())
		return nil
	})
	return b.String()
}

// The push to the remote sends the refs that the call names, and no tag that
// git would follow by a setting of the copy.
func TestPushSendsNoTagThatGitWouldFollow(t *testing.T) {
	w := newWorld(t, "refs/heads/*")
	one := w.at("refs/heads/main")
	two := w.commit("two")
	w.post("/r", "Refs", strings.NewReader("{}"))
	sh(t, w.env, w.svc.c.Copy, "config", "push.followTags", "true")
	sh(t, w.env, w.svc.c.Copy, "tag", "-a", "-m", "extra", "extra", one)
	resp := w.post("/r", "Push", w.pushBody([]update{{zeroID, two, "refs/heads/x"}}, one))
	if resp.StatusCode != 200 || w.at("refs/heads/x") != two {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("Push: %d %s", resp.StatusCode, b)
	}
	if got := w.at("refs/tags/extra"); got != "" {
		t.Errorf("the push sent the tag extra, %s, which the call does not name", got)
	}
}

// A removal of a quarantine that fails is a line of the record.
func TestAQuarantineThatCannotBeRemovedIsALineOfTheRecord(t *testing.T) {
	needGit(t)
	real, _ := exec.LookPath("git")
	bin := t.TempDir()
	// The git of the service makes the quarantine of a push one that its
	// owner cannot change, as it starts the push to the remote.
	script := "#!/bin/sh\nif [ \"$3\" = push ]; then chmod 0500 \"$GIT_OBJECT_DIRECTORY\"; fi\nexec " + real + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	// exec finds git on the PATH of the test's own process.
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	w := newWorld(t, "refs/heads/*")
	t.Cleanup(func() {
		for _, q := range w.quarantines() {
			os.Chmod(q, 0o700)
		}
	})
	one := w.at("refs/heads/main")
	two := w.commit("two")
	if out := w.pushOf([]update{{zeroID, two, "refs/heads/x"}}, one); !out.Refs[0].Landed {
		t.Fatalf("Push: %+v", out)
	}
	left := w.quarantines()
	if len(left) != 1 {
		t.Fatalf("the quarantines left: %q", left)
	}
	if !strings.Contains(w.log.String(), left[0]) {
		t.Errorf("the record does not name the quarantine %s:\n%s", left[0], w.log.String())
	}
}

// A remote whose ids are of SHA-256 is an error of Refs that says so, and not
// a list.
func TestRefsOfARemoteOfAnotherHashSaysSo(t *testing.T) {
	needGit(t)
	env := gitEnv(t)
	dir := t.TempDir()
	remote := filepath.Join(dir, "remote.git")
	sh(t, env, dir, "init", "--quiet", "--bare", "--initial-branch=main", "--object-format=sha256", remote)
	sh(t, env, dir, "clone", "--quiet", remote, "outside")
	os.WriteFile(filepath.Join(dir, "outside", "a"), []byte("a\n"), 0o644)
	sh(t, env, filepath.Join(dir, "outside"), "add", "a")
	sh(t, env, filepath.Join(dir, "outside"), "commit", "--quiet", "-m", "a")
	sh(t, env, filepath.Join(dir, "outside"), "push", "--quiet", "origin", "HEAD:refs/heads/main")
	log := &syncBuffer{}
	svc, err := New(Config{Name: "git.test", Remote: remote, Copy: filepath.Join(dir, "copy.git"), Log: slog.New(slog.NewTextHandler(log, nil)), Env: []string{"PATH=" + os.Getenv("PATH")}})
	if err != nil {
		t.Fatal(err)
	}
	resp := postTo(t, listen(t, svc.Handler()), "/r", "/git.test/Refs", strings.NewReader("{}"))
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == 200 || !strings.Contains(string(b), "SHA-1") {
		t.Errorf("Refs of a remote of SHA-256: %d %s", resp.StatusCode, b)
	}
}

// A push whose bundle names a prerequisite that the copy lacks is refused,
// also when its pack holds every object.
func TestPushRefusesABundleWhosePrerequisiteTheCopyLacks(t *testing.T) {
	w := newWorld(t, "refs/heads/*")
	two := w.commit("two")
	w.post("/r", "Refs", strings.NewReader("{}"))
	absent := strings.Repeat("ab", 20)
	var b bytes.Buffer
	writeUpdates(&b, []update{{zeroID, two, "refs/heads/x"}})
	var bundle bytes.Buffer
	writeBundle(t.Context(), w.env, filepath.Join(w.outside, ".git"), &bundle, []head{{two, "refs/heads/x"}}, nil)
	b.Write(bytes.Replace(bundle.Bytes(), []byte("# v2 git bundle\n"), []byte("# v2 git bundle\n-"+absent+" \n"), 1))
	e := w.refused("Push", &b, http.StatusBadRequest)
	if !strings.Contains(e.Message, absent) || w.at("refs/heads/x") != "" {
		t.Errorf("a push whose prerequisite the copy lacks: %+v, the remote's x %q", e, w.at("refs/heads/x"))
	}
}

// Fetch takes as the name of a want only the name of a branch or a tag,
// which its bundle's header holds.
func TestFetchRefusesANameThatIsNoRef(t *testing.T) {
	w := newWorld(t)
	one := w.at("refs/heads/main")
	w.post("/r", "Refs", strings.NewReader("{}"))
	for _, name := range []string{"refs/heads/a\tb", "refs/heads/a b", "x"} {
		resp := w.post("/r", "Fetch", strings.NewReader("want "+one+" "+name+"\n"))
		if resp.StatusCode != http.StatusBadRequest {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
			t.Errorf("Fetch of the name %q: %d %q", name, resp.StatusCode, b)
		}
	}
}

var discardLog = slog.New(slog.DiscardHandler)

// forwardOnly is a world whose service pushes each ref, and fast-forwards
// alone those that patterns name. The remote holds two at main, and one is its
// parent.
func forwardOnly(t *testing.T, patterns ...string) (w *world, one, two string) {
	t.Helper()
	w = newWorldOf(t, Config{Allow: []string{"refs/*"}, ForwardOnly: patterns})
	one = w.at("refs/heads/main")
	two = w.commit("two")
	sh(t, w.env, w.outside, "push", "--quiet", "origin", "HEAD:refs/heads/main")
	return w, one, two
}

// child commits text on parent in the outside clone.
func (w *world) child(parent, text string) string {
	w.t.Helper()
	sh(w.t, w.env, w.outside, "checkout", "--quiet", "--detach", parent)
	return w.commit(text)
}

func TestPushRefusesAMoveOfAForwardOnlyRefThatIsNoFastForward(t *testing.T) {
	w, one, two := forwardOnly(t, "refs/heads/main", "refs/tags/*")
	side := w.child(one, "side")
	sh(t, w.env, w.outside, "tag", "-a", "-m", "v1", "v1", one)
	sh(t, w.env, w.outside, "push", "--quiet", "origin", "v1")
	v1 := w.at("refs/tags/v1")
	sh(t, w.env, w.outside, "tag", "-a", "-m", "v2", "v2", two)
	v2 := sh(t, w.env, w.outside, "rev-parse", "v2")
	w.post("/r", "Refs", strings.NewReader("{}"))
	for name, c := range map[string]struct {
		u    update
		want string
	}{
		"a rewind":                 {update{two, one, "refs/heads/main"}, "no fast-forward"},
		"a commit beside the tip":  {update{two, side, "refs/heads/main"}, "no fast-forward"},
		"an old that no one holds": {update{strings.Repeat("ab", 20), two, "refs/heads/main"}, "has no commit"},
		"a tag that takes a newer": {update{v1, v2, "refs/tags/v1"}, "no commit"},
	} {
		var body bytes.Buffer
		writeUpdates(&body, []update{c.u, {zeroID, side, "refs/heads/other"}})
		if err := writeBundle(context.Background(), w.env, filepath.Join(w.outside, ".git"), &body,
			[]head{{c.u.New, c.u.Ref}, {side, "refs/heads/other"}}, []string{two}); err != nil {
			t.Fatal(err)
		}
		resp := w.post("/r", "Push", &body)
		var e struct {
			service.Error
			Refs []pushed
		}
		decode(t, resp, &e)
		if resp.StatusCode != 400 || e.Code != service.InvalidArgument || !strings.Contains(e.Message, c.u.Ref) ||
			!strings.Contains(e.Message, "--forward-only") || !strings.Contains(e.Message, c.want) {
			t.Errorf("%s: %d %+v", name, resp.StatusCode, e)
		}
		if w.at("refs/heads/main") != two || w.at("refs/tags/v1") != v1 || w.at("refs/heads/other") != "" {
			t.Fatalf("%s: the remote changed: main %s, v1 %s, other %q", name, w.at("refs/heads/main"), w.at("refs/tags/v1"), w.at("refs/heads/other"))
		}
	}
}

func TestPushFastForwardsAndMakesAForwardOnlyRef(t *testing.T) {
	w, one, two := forwardOnly(t, "refs/heads/*")
	three := w.commit("three")
	out := w.pushOf([]update{{two, three, "refs/heads/main"}, {zeroID, one, "refs/heads/new"}}, two)
	if !out.Refs[0].Landed || !out.Refs[1].Landed || w.at("refs/heads/main") != three || w.at("refs/heads/new") != one {
		t.Fatalf("%+v, main %s, new %q", out.Refs, w.at("refs/heads/main"), w.at("refs/heads/new"))
	}
	// A ref that the caller takes as new, and that the remote holds, stays.
	out = w.pushOf([]update{{zeroID, one, "refs/heads/main"}}, three)
	if out.Refs[0].Landed || w.at("refs/heads/main") != three {
		t.Errorf("%+v, main %s", out.Refs, w.at("refs/heads/main"))
	}
}

func TestPushMovesARefThatForwardOnlyDoesNotNameInAnyWay(t *testing.T) {
	w, one, two := forwardOnly(t, "refs/heads/main")
	sh(t, w.env, w.outside, "push", "--quiet", "origin", two+":refs/heads/dev")
	out := w.pushOf([]update{{two, one, "refs/heads/dev"}}, two)
	if !out.Refs[0].Landed || w.at("refs/heads/dev") != one || w.at("refs/heads/main") != two {
		t.Errorf("%+v", out.Refs)
	}
}

// The remote moves the ref after the caller read OLD, which is all that the
// service's check reads: before git reads the remote for the push, where the
// lease holds, and after, where the remote's own update holds. Its hook runs
// there.
func TestAForwardOnlyRefThatMovesBeforeThePushLandsStays(t *testing.T) {
	for _, when := range []string{"before the push", "during the push"} {
		t.Run(when, func(t *testing.T) {
			w, one, two := forwardOnly(t, "refs/heads/main")
			side := w.child(one, "side")
			sh(t, w.env, w.outside, "push", "--quiet", "origin", side+":refs/heads/side")
			three := w.child(two, "three")
			w.post("/r", "Refs", strings.NewReader("{}"))
			body := w.pushBody([]update{{two, three, "refs/heads/main"}}, two)
			if when == "during the push" {
				hook := "#!/bin/sh\nunset GIT_QUARANTINE_PATH\nexec git update-ref refs/heads/main " + side + "\n"
				if err := os.WriteFile(filepath.Join(w.remote, "hooks", "pre-receive"), []byte(hook), 0o700); err != nil {
					t.Fatal(err)
				}
			} else {
				sh(t, w.env, w.remote, "update-ref", "refs/heads/main", side)
			}
			var out pushOutput
			decode(t, w.post("/r", "Push", body), &out)
			if len(out.Refs) != 1 || out.Refs[0].Landed || w.at("refs/heads/main") != side {
				t.Errorf("%+v, main %s, want %s", out.Refs, w.at("refs/heads/main"), side)
			}
		})
	}
}

// git takes a name that the remote lacks for a ref whose name ends in it, and
// gives a ref of a push the lease of another whose name ends the other's.
func TestPushMovesNoForwardOnlyRefByAnotherName(t *testing.T) {
	w, one, two := forwardOnly(t, "refs/tags/*", "refs/remotes/*")
	side := w.child(one, "side")
	sh(t, w.env, w.outside, "push", "--quiet", "origin", two+":refs/tags/refs/heads/a", two+":refs/a/x", two+":refs/remotes/refs/a/x")
	out := w.pushOf([]update{{two, one, "refs/heads/a"}}, two)
	if out.Refs[0].Landed || w.at("refs/tags/refs/heads/a") != two {
		t.Errorf("a name that the remote lacks: %+v, the tag is at %s", out.Refs, w.at("refs/tags/refs/heads/a"))
	}
	w.pushOf([]update{{two, two, "refs/a/x"}, {one, side, "refs/remotes/refs/a/x"}}, two)
	if got := w.at("refs/remotes/refs/a/x"); got != two {
		t.Errorf("the lease of another ref: the ref is at %s, want %s", got, two)
	}
}

func TestTheServiceStatesAndChecksItsForwardOnlyPatterns(t *testing.T) {
	w, _, _ := forwardOnly(t, "refs/heads/main")
	d := servicetest.Check(t, w.h, "git.test")
	if said := d.Endpoints[2].Description; !strings.Contains(said, "Except a ref that matches refs/heads/main: it moves by a fast-forward alone") {
		t.Errorf("the description of Push: %q", said)
	}
	c := w.svc.c
	c.ForwardOnly = []string{"heads/main"}
	if _, err := New(c); err == nil || !strings.Contains(err.Error(), "heads/main") {
		t.Errorf("New with a pattern that is no ref: %v", err)
	}
}
