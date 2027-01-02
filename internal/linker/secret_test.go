package linker

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/internal/secrets"
	"tangled.org/olix0r.net/sealab/service"
)

const secretSvc = "/sealab.secret"

// The values of the tests are made up, and easy to find.
const (
	valueMain = "MADE-UP-SECRET-main-9f3a"
	valueDev  = "MADE-UP-SECRET-dev-4c1b"
)

var storeKey = bytes.Repeat([]byte{7}, secrets.KeySize)

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

// keyFile writes key as the unit of the Linker leaves it, and returns the
// option that gives it to a Linker.
func keyFile(t *testing.T, key []byte) func(*Config) {
	t.Helper()
	p := filepath.Join(shortDir(t), "store")
	if key != nil {
		if err := os.WriteFile(p, key, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return func(c *Config) { c.SecretKey = p }
}

func setSecret(t *testing.T, root caller, name, value string) {
	t.Helper()
	callOK(t, root, secretSvc+"/Set", jsonOf(map[string]any{"name": name, "value": []byte(value)}))
}

// initStore makes the store as "sealab secret set" does first, and sets the two
// made-up values of the tests.
func initStore(t *testing.T, root caller) {
	t.Helper()
	callOK(t, root, secretSvc+"/Init", `{"key":"`+b64(storeKey)+`","sealed":"`+b64([]byte("sealed"))+`"}`)
	setSecret(t, root, "sealab/git/main", valueMain)
	setSecret(t, root, "sealab/git/dev", valueDev)
}

// secretTest is a daemonTest with an open store.
func secretTest(t *testing.T) *daemonTest {
	t.Helper()
	d := newDaemonTest(t, keyFile(t, storeKey))
	initStore(t, d.root)
	return d
}

// filesOf returns each file and directory of the secrets of the task id, with
// its mode, and the content of each file; nil when the task has none.
func filesOf(t *testing.T, dir, id string) map[string]string {
	t.Helper()
	top := filepath.Join(dir, id, "secrets")
	if _, err := os.Lstat(top); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	out := map[string]string{}
	err := filepath.WalkDir(top, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(top, p)
		v := info.Mode().Perm().String()
		if !e.IsDir() {
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			v += " " + string(data)
		}
		out[rel] = v
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

const (
	fileMode = "-r-------- "
	dirMode  = "-r-x------"
)

func wantFiles(t *testing.T, got, want map[string]string) {
	t.Helper()
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("the secrets are %v, want %v", got, want)
	}
}

func lastInput(fr *fakeRunner) runner.StartInput {
	s := fr.started()
	return s[len(s)-1]
}

func TestASecretAndADirectoryReachTheTaskAsFiles(t *testing.T) {
	d := secretTest(t)
	id := spawnIn(t, d.root, `{"realm":"a","image":"img","secrets":["one=sealab/git/main","git=sealab/git"]}`)
	if !lastInput(d.fr).Secrets {
		t.Fatal("the Runner was not asked for /secrets")
	}
	wantFiles(t, filesOf(t, d.dir, id), map[string]string{
		".": dirMode, "one": fileMode + valueMain,
		"git": dirMode, "git/main": fileMode + valueMain, "git/dev": fileMode + valueDev,
	})
	got := callOK(t, d.root, taskSvc+"/Show", `{"task":"`+id+`"}`)
	if fmt.Sprint(got["secrets"]) != "[one=sealab/git/main git=sealab/git]" {
		t.Fatalf("show gives %v", got["secrets"])
	}
}

func TestATaskWithNoSecretHasNoneAlsoBesideADaemonThatHasOne(t *testing.T) {
	d := secretTest(t)
	d.make("git", `,"secrets":["git=sealab/git/main"]`)
	ids := d.starts(1)
	id := spawnIn(t, d.root, `{"realm":"a","image":"img"}`)
	if lastInput(d.fr).Secrets {
		t.Fatal("the task was started with /secrets")
	}
	wantFiles(t, filesOf(t, d.dir, id), nil)
	wantFiles(t, filesOf(t, d.dir, ids[0]), map[string]string{".": dirMode, "git": fileMode + valueMain})
}

func TestOnlyTheHostGivesASecret(t *testing.T) {
	d := secretTest(t)
	newNamed(t, d.root, `{"name":"top","bind":`+spawning+`}`)
	task := socketCaller(socketOf(d.dir, spawnIn(t, d.root, `{"realm":"top","image":"img"}`)))
	newBelow(t, task, `{"name":"sub"}`)
	n := len(d.fr.started())
	for path, body := range map[string]string{
		"/Spawn":     `{"image":"img","secrets":["git=sealab/git/main"]}`,
		"/NewDaemon": `{"name":"g","realm":"sub","image":"img","secrets":["git=sealab/git/main"]}`,
	} {
		refusedWith(t, task, taskSvc+path, body, "permission_denied")
	}
	refusedWith(t, task, taskSvc+"/Spawn", `{"realm":"sub","image":"img","secrets":["x=none"]}`, "permission_denied")
	if len(d.fr.started()) != n {
		t.Fatal("a task started")
	}
}

func TestNoTaskReachesTheCallsOfTheStore(t *testing.T) {
	d := secretTest(t)
	// The host calls them.
	got := callOK(t, d.root, secretSvc+"/List", `{}`)
	if fmt.Sprint(got["secrets"]) != "[sealab/git/dev sealab/git/main]" || got["recovery"] != false {
		t.Fatalf("list gives %v", got)
	}
	newNamed(t, d.root, `{"name":"top","bind":["/sys/realm","/sys/service","/sys/task","/sys/volume"]}`)
	task := socketCaller(socketOf(d.dir, spawnIn(t, d.root, `{"realm":"top","image":"img"}`)))
	for _, path := range []string{secretSvc + "/List", secretSvc + "/Status", "/sys" + secretSvc + "/List", "/sys/secret/List"} {
		refusedWith(t, task, path, `{}`, "not_found")
	}
	for _, bind := range []string{`["/sealab.secret"]`, `{"/x":"/sealab.secret"}`} {
		a := mustCall(t, task, "POST", realmSvc+"/New", `{"name":"sub","bind":`+bind+`}`)
		wantCodeOf(t, a, 404, "not_found")
		a = mustCall(t, d.root, "POST", realmSvc+"/New", `{"name":"sub2","bind":`+bind+`}`)
		wantCodeOf(t, a, 404, "not_found")
	}
}

func TestAStartTakesSecretsWithinTheLimits(t *testing.T) {
	d := secretTest(t)
	spawn := func(refs []string, code string) {
		t.Helper()
		body := `{"realm":"a","image":"img","secrets":` + jsonOf(refs) + `}`
		refusedWith(t, d.root, taskSvc+"/Spawn", body, code)
		refusedWith(t, d.root, taskSvc+"/NewDaemon", `{"name":"x","realm":"a","image":"img","secrets":`+jsonOf(refs)+`}`, code)
	}
	var many []string
	for i := range secrets.MaxRefs + 1 {
		many = append(many, fmt.Sprintf("s%d=sealab/git/main", i))
	}
	spawn(many, "invalid_argument")
	spawn([]string{"a=sealab/git/main", "a=sealab/git/dev"}, "invalid_argument")
	spawn([]string{"a/b=sealab/git/main"}, "invalid_argument")
	spawn([]string{"a=../x"}, "invalid_argument")
	spawn([]string{"a=none"}, "not_found")
	for i := range secrets.MaxFiles/2 + 1 {
		setSecret(t, d.root, fmt.Sprintf("many/f%02d", i), "v")
	}
	// The two options take the directory twice: together they pass the limit.
	spawn([]string{"a=many", "b=many"}, "invalid_argument")
	refusedWith(t, d.root, secretSvc+"/Set", jsonOf(map[string]any{"name": "big", "value": make([]byte, secrets.MaxValue+1)}), "invalid_argument")
	spawnIn(t, d.root, `{"realm":"a","image":"img","secrets":["a=many"]}`)
}

func TestADaemonKeepsItsSecretsOverARestartAndAReboot(t *testing.T) {
	d := secretTest(t)
	d.make("git", `,"secrets":["git=sealab/git/main"]`)
	ids := d.starts(1)
	setSecret(t, d.root, "sealab/git/main", "MADE-UP-SECRET-new")
	// A value does not change under a task that runs.
	wantFiles(t, filesOf(t, d.dir, ids[0]), map[string]string{".": dirMode, "git": fileMode + valueMain})
	// next ends the daemon's task, if one runs, and moves the clock until the
	// n-th start, which has the new value.
	next := func(n int) {
		t.Helper()
		if s := d.fr.started(); len(s) == n-1 {
			d.settle("git")
			if d.running() > 0 {
				d.end(s[n-2].ID, runner.StateExited, ptr(0))
			}
		}
		waitFor(t, func() bool {
			d.clk.advance(daemonDelayMax)
			return len(d.fr.started()) >= n
		})
		ids := d.starts(n)
		wantFiles(t, filesOf(t, d.dir, ids[n-1]), map[string]string{".": dirMode, "git": fileMode + "MADE-UP-SECRET-new"})
	}
	next(2)
	d.restart()
	next(3)
	d.l.Close()
	reboot(t, d.fr, d.dir)
	d.restart()
	next(4)
}

func TestAStoreThatDoesNotOpenStopsNoOtherWork(t *testing.T) {
	store := func(l *Linker, parts ...string) string {
		return filepath.Join(append([]string{l.state, "secrets"}, parts...)...)
	}
	junk := func(p string) {
		if err := os.WriteFile(p, []byte("junk"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const (
		recovers   = "sealab secret recover opens it"
		noRecovery = "it has no recovery key"
	)
	for name, c := range map[string]struct {
		key      []byte
		recovery bool
		break_   func(l *Linker)
		says     string
	}{
		"no key file":                {nil, true, func(*Linker) {}, recovers},
		"no key file, no recovery":   {nil, false, func(*Linker) {}, noRecovery},
		"another key":                {bytes.Repeat([]byte{8}, 32), false, func(*Linker) {}, noRecovery},
		"a short key":                {[]byte("x"), true, func(*Linker) {}, recovers},
		"damaged check":              {storeKey, true, func(l *Linker) { junk(store(l, "check")) }, recovers},
		"damaged check, no recovery": {storeKey, false, func(l *Linker) { junk(store(l, "check")) }, noRecovery},
		"damaged value":              {storeKey, false, func(l *Linker) { junk(store(l, "values", "sealab", "git", "main")) }, "the secret sealab/git/main is damaged: sealab secret set writes it again"},
		"gone":                       {storeKey, false, func(l *Linker) { os.Remove(store(l, "values", "sealab", "git", "main")) }, "no secret sealab/git/main"},
	} {
		t.Run(name, func(t *testing.T) {
			d := secretTest(t)
			if c.recovery {
				callOK(t, d.root, secretSvc+"/Recovery", `{}`)
			}
			d.make("git", `,"secrets":["git=sealab/git/main"]`)
			ids := d.starts(1)
			d.end(ids[0], runner.StateExited, ptr(0))
			c.break_(d.l)
			d.opts = []func(*Config){keyFile(t, c.key)}
			d.restart()
			// The Linker serves, and another task runs.
			spawnIn(t, d.root, `{"realm":"a","image":"img"}`)
			for path, body := range map[string]string{
				"/Spawn":     `{"realm":"a","image":"img","secrets":["git=sealab/git/main"]}`,
				"/NewDaemon": `{"name":"x","realm":"a","image":"img","secrets":["git=sealab/git/main"]}`,
			} {
				answer := mustCall(t, d.root, "POST", taskSvc+path, body)
				var e service.Error
				json.Unmarshal(answer.body, &e)
				if answer.status == 200 || !strings.Contains(e.Message, c.says) {
					t.Fatalf("%s: %d %s, want a message with %q", path, answer.status, answer.body, c.says)
				}
			}
			waitFor(t, func() bool { return strings.Contains(d.log.String(), "a daemon did not start its task") })
			if got := d.show("git"); got["state"] != daemonWaiting {
				t.Fatalf("the daemon is %v", got)
			}
			if !strings.Contains(d.log.String(), c.says) {
				t.Fatalf("no line says %q: %s", c.says, d.log.String())
			}
		})
	}
}

// A message about damage names what is damaged, and what writes it again.
func TestAMessageAboutDamageNamesWhatIsDamaged(t *testing.T) {
	d := secretTest(t)
	callOK(t, d.root, secretSvc+"/Recovery", `{}`)
	junk := func(size int, parts ...string) {
		p := filepath.Join(append([]string{d.l.state, "secrets"}, parts...)...)
		if err := os.WriteFile(p, bytes.Repeat([]byte("j"), size), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	junk(4, "values", "sealab", "git", "main")
	msg := refusedWith(t, d.root, taskSvc+"/Spawn", `{"realm":"a","image":"img","secrets":["g=sealab"]}`, "internal")
	if want := "the secret sealab/git/main is damaged: sealab secret set writes it again"; msg != want {
		t.Errorf("the message is %q, want %q", msg, want)
	}
	// Shorter and longer than the file is.
	for _, size := range []int{4, 100} {
		junk(size, "recovery")
		msg = refusedWith(t, d.root, secretSvc+"/RecoveryBlob", `{}`, "internal")
		if want := "the recovery key of the store is damaged: while the store is open, sealab secret recovery makes another"; msg != want {
			t.Errorf("%d bytes: the message is %q, want %q", size, msg, want)
		}
	}
}

func TestNoValueReachesARecordALogAnErrorOrAnAnswer(t *testing.T) {
	d := secretTest(t)
	var said bytes.Buffer
	say := func(path, body string) {
		said.Write(mustCall(t, d.root, "POST", path, body).body)
	}
	d.make("git", `,"secrets":["git=sealab/git"]`)
	ids := d.starts(1)
	say(taskSvc+"/Show", `{"task":"`+ids[0]+`","realm":"a"}`)
	say(taskSvc+"/ShowDaemon", `{"daemon":"git","realm":"a"}`)
	say(taskSvc+"/List", `{"usage":true}`)
	say(realmSvc+"/Show", `{"realm":"a"}`)
	say(secretSvc+"/List", `{}`)
	say(secretSvc+"/Status", `{}`)
	// Each path that can fail with a value at hand.
	say(secretSvc+"/Set", jsonOf(map[string]any{"name": "sealab", "value": []byte(valueMain)}))
	say(secretSvc+"/Set", jsonOf(map[string]any{"name": "../x", "value": []byte(valueMain)}))
	say(secretSvc+"/Set", `{"name":"x","value":"`+valueMain+`"}`)
	say(secretSvc+"/Set", `{"name":"x","value":123,"`+valueMain+`":1}`)
	say(secretSvc+"/Set", valueMain)
	d.fr.mu.Lock()
	d.fr.onStart = func(runner.StartInput) error { return service.Errorf(service.Internal, "the Runner fails") }
	d.fr.mu.Unlock()
	say(taskSvc+"/Spawn", `{"realm":"a","image":"img","secrets":["git=sealab/git"]}`)
	said.Write([]byte(jsonOf(d.fr.started())))
	said.WriteString(d.log.String())
	entries, err := os.ReadDir(d.l.state)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		data, _ := os.ReadFile(filepath.Join(d.l.state, e.Name()))
		said.Write(data)
	}
	for _, v := range []string{valueMain, valueDev, b64([]byte(valueMain)), b64(storeKey)} {
		if bytes.Contains(said.Bytes(), []byte(v)) {
			t.Fatalf("%q is in what the Linker wrote: %s", v, said.String())
		}
	}
}

// secretDirs returns the ids of the realm directories that hold secrets.
func secretDirs(t *testing.T, dir string) []string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(dir, "*", "secrets"))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, p := range found {
		ids = append(ids, filepath.Base(filepath.Dir(p)))
	}
	return ids
}

func TestTheFilesGoWithTheTask(t *testing.T) {
	d := secretTest(t)
	spawn := func() string {
		return spawnIn(t, d.root, `{"realm":"a","image":"img","secrets":["git=sealab/git"]}`)
	}
	want := func(ids ...string) {
		t.Helper()
		slices.Sort(ids)
		if got := secretDirs(t, d.dir); !slices.Equal(got, ids) {
			t.Fatalf("the directories with secrets are of %v, want %v", got, ids)
		}
	}
	stopped, exited, kept, away := spawn(), spawn(), spawn(), spawn()
	want(stopped, exited, kept, away)
	callOK(t, d.root, taskSvc+"/Stop", `{"task":"`+stopped+`","realm":"a"}`)
	want(exited, kept, away)
	d.end(exited, runner.StateExited, ptr(0))
	want(kept, away)
	d.fr.mu.Lock()
	d.fr.onStart = func(runner.StartInput) error { return service.Errorf(service.InvalidArgument, "no") }
	d.fr.mu.Unlock()
	refusedWith(t, d.root, taskSvc+"/Spawn", `{"realm":"a","image":"img","secrets":["git=sealab/git"]}`, "invalid_argument")
	d.fr.mu.Lock()
	d.fr.onStart = nil
	d.fr.mu.Unlock()
	want(kept, away)
	// The Linker is killed: one task ends while it is away, and a directory of
	// secrets stays that no record names.
	d.l.Close()
	endRun(d.fr, away, runner.StateExited, ptr(0))
	stray := filepath.Join(d.dir, "stray001", "secrets", "git")
	if err := os.MkdirAll(stray, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stray, "main"), []byte(valueMain), 0o400); err != nil {
		t.Fatal(err)
	}
	os.Chmod(stray, 0o500)
	d.restart()
	want(kept)
	wantFiles(t, filesOf(t, d.dir, kept), map[string]string{
		".": dirMode, "git": dirMode, "git/main": fileMode + valueMain, "git/dev": fileMode + valueDev,
	})
	callOK(t, d.root, realmSvc+"/Remove", `{"realm":"a"}`)
	want()
}

func TestTheRecoveryKeyOpensTheStoreWhereTheFirstKeyDoesNot(t *testing.T) {
	d := secretTest(t)
	out := callOK(t, d.root, secretSvc+"/Recovery", `{}`)
	recovery := out["key"].(string)
	if callOK(t, d.root, secretSvc+"/List", `{}`)["recovery"] != true {
		t.Fatal("list says that there is no recovery key")
	}
	d.opts = []func(*Config){keyFile(t, nil)}
	d.restart()
	if st := callOK(t, d.root, secretSvc+"/Status", `{}`); st["store"] != true || st["open"] != false || st["unit"] != true {
		t.Fatalf("status %v", st)
	}
	refusedWith(t, d.root, secretSvc+"/Set", jsonOf(map[string]any{"name": "x", "value": []byte("v")}), "unavailable")
	refusedWith(t, d.root, secretSvc+"/Recovery", `{}`, "unavailable")
	var blob struct{ Blob []byte }
	if err := json.Unmarshal(mustCall(t, d.root, "POST", secretSvc+"/RecoveryBlob", `{}`).body, &blob); err != nil {
		t.Fatal(err)
	}
	key, err := secrets.Unwrap(blob.Blob, recovery)
	if err != nil {
		t.Fatal(err)
	}
	refusedWith(t, d.root, secretSvc+"/Reseal", `{"key":"`+b64(bytes.Repeat([]byte{1}, 32))+`","sealed":"eA=="}`, "invalid_argument")
	callOK(t, d.root, secretSvc+"/Reseal", `{"key":"`+b64(key)+`","sealed":"`+b64([]byte("sealed-here"))+`"}`)
	id := spawnIn(t, d.root, `{"realm":"a","image":"img","secrets":["git=sealab/git/main"]}`)
	wantFiles(t, filesOf(t, d.dir, id), map[string]string{".": dirMode, "git": fileMode + valueMain})
	if data, err := os.ReadFile(filepath.Join(d.l.state, "secrets", "key")); err != nil || string(data) != "sealed-here" {
		t.Fatalf("sealed %q %v", data, err)
	}
}

func TestALinkerWithNoKeyPathSetsNoSecret(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	if st := callOK(t, root, secretSvc+"/Status", `{}`); st["unit"] != false || st["store"] != false {
		t.Fatalf("status %v", st)
	}
	msg := refusedWith(t, root, secretSvc+"/Init", `{"key":"`+b64(storeKey)+`","sealed":"eA=="}`, "unavailable")
	if !strings.Contains(msg, "sealab host install") {
		t.Fatalf("the message is %q", msg)
	}
}

func TestTheStoreIsNoRecord(t *testing.T) {
	d := secretTest(t)
	d.restart()
	if strings.Contains(d.log.String(), "a file that is not a record") {
		t.Fatalf("the log says that the store is no record: %s", d.log.String())
	}
}

// A store that is there and does not open has its line in the log at the start,
// before a start asks for a secret.
func TestAStoreThatDoesNotOpenSaysSoAtTheStartOfTheLinker(t *testing.T) {
	d := secretTest(t)
	const says = "no start gets a secret: the store of secrets is not open"
	if strings.Contains(d.log.String(), says) {
		t.Fatalf("an open store: %s", d.log.String())
	}
	d.opts = []func(*Config){keyFile(t, nil)}
	d.restart()
	if !strings.Contains(d.log.String(), says) {
		t.Fatalf("no line says %q: %s", says, d.log.String())
	}
}
