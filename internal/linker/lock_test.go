package linker

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// lockFixture is a task with /sys/realm, /sys/task and /sys/volume, which is
// above each realm that it made, and a daemon that has a secret in one of them.
//
//	top            the realm of the task
//	top/git        the locked realm: it holds data/sub, and the daemon is in it
//	top/git/sub    a realm below the locked one
//	top/beside     a realm beside it
//	top/holder     a realm that held data before the daemon was there
//	top/good, evil two sets
//	top/mid        a realm that gives a name and a word to the realm below
//	top/mid/git    a second locked realm
type lockFixture struct {
	*daemonTest
	task   caller
	socket string // the socket of that task
	run    string // the id of the first task of the daemon in top/git
}

func newLockFixture(t *testing.T, state string) *lockFixture {
	t.Helper()
	f := &lockFixture{daemonTest: secretTest(t)}
	callOK(t, f.root, realmSvc+"/Bind", `{"images":{"evil":"localhost/evil:latest"}}`)
	newWords(t, f.root, `{"name":"top","bind":["/sys/realm","/sys/task","/sys/volume"]}`, "img", "evil")
	f.socket = socketOf(f.dir, spawnIn(t, f.root, `{"realm":"top","image":"img"}`))
	f.task = socketCaller(f.socket)
	callOK(t, f.task, "/sys/volume/New", `{"name":"data"}`)
	make := func(body string) {
		t.Helper()
		callOK(t, f.task, "/sys/realm/New", body)
	}
	make(`{"name":"good"}`)
	make(`{"name":"evil"}`)
	make(`{"name":"git","images":{"img":"img"},"volumes":["data/sub:data"]}`)
	make(`{"name":"git/sub","images":{"img":"img"}}`)
	make(`{"name":"beside","images":{"img":"img"}}`)
	make(`{"name":"holder","images":{"img":"img"},"volumes":["data:data:ro"]}`)
	make(`{"name":"mid","images":{"img":"img","other":"evil"},"bind":{"/n":"./good"}}`)
	make(`{"name":"mid/git","images":{"img":"img"},"bind":["/n"]}`)
	realms := []string{"top/mid/git", "top/git"}
	for _, realm := range realms {
		callOK(t, f.root, taskSvc+"/NewDaemon", `{"name":"server","realm":"`+realm+`","image":"img","secrets":["key=sealab/git/main"]}`)
	}
	f.starts(3)
	for i, realm := range realms {
		named := `{"daemon":"server","realm":"` + realm + `"}`
		f.run, _ = callOK(t, f.root, taskSvc+"/ShowDaemon", named)["task"].(string)
		switch state {
		case daemonWaiting:
			f.end(f.run, runner.StateExited, ptr(0))
			f.clk.waitWaits(t, i+1)
		case daemonStopped:
			callOK(t, f.root, taskSvc+"/StopDaemon", named)
		}
	}
	return f
}

// A lockCall is one call of the task above. Refused says that the lock refuses
// it. Busy says that while the daemon's task runs, another rule refuses it
// first.
type lockCall struct {
	method  string
	path    string
	body    string // RUN is the id of the daemon's task
	refused bool
	busy    bool
}

// lockCalls names every method of the three services.
var lockCalls = []lockCall{
	{method: "realm.List", path: "/sys/realm/List", body: `{}`},
	{method: "realm.Show", path: "/sys/realm/Show", body: `{"realm":"git"}`},
	{method: "realm.Explain", path: "/sys/realm/Explain", body: `{"realm":"git","path":"/x"}`},
	{method: "realm.Remove", path: "/sys/realm/Remove", body: `{"realm":"git"}`},

	{method: "realm.New", path: "/sys/realm/New", body: `{"name":"git/new","images":{"img":"img"}}`, refused: true},
	{method: "realm.New", path: "/sys/realm/New", body: `{"name":"git/sub/new"}`, refused: true},
	{method: "realm.New", path: "/sys/realm/New", body: `{"name":"x","volumes":["data/sub:d"]}`, refused: true},
	{method: "realm.New", path: "/sys/realm/New", body: `{"name":"x","volumes":["data/sub:d:ro"]}`, refused: true},
	{method: "realm.New", path: "/sys/realm/New", body: `{"name":"x","volumes":["data:d"]}`, refused: true},
	{method: "realm.New", path: "/sys/realm/New", body: `{"name":"x","volumes":["data/sub/deeper:d"]}`, refused: true},
	{method: "realm.New", path: "/sys/realm/New", body: `{"name":"holder/x","volumes":["data:data:ro"]}`, refused: true},
	{method: "realm.New", path: "/sys/realm/New", body: `{"name":"x","volumes":["data/subway:d","data/other:e"]}`},
	{method: "realm.New", path: "/sys/realm/New", body: `{"name":"x","images":{"img":"img"}}`},

	{method: "realm.Bind", path: "/sys/realm/Bind", body: `{"realm":"git","env":{"LD_PRELOAD":"/vol/data/x"}}`, refused: true},
	{method: "realm.Bind", path: "/sys/realm/Bind", body: `{"realm":"git","workdir":"/vol/data"}`, refused: true},
	{method: "realm.Bind", path: "/sys/realm/Bind", body: `{"realm":"git","images":{"x":"evil"}}`, refused: true},
	{method: "realm.Bind", path: "/sys/realm/Bind", body: `{"realm":"git/sub","env":{"A":"b"}}`, refused: true},
	{method: "realm.Bind", path: "/sys/realm/Bind", body: `{"realm":"beside","volumes":["data/sub:d"]}`, refused: true},
	{method: "realm.Bind", path: "/sys/realm/Bind", body: `{"realm":"holder","volumes":["data:data"]}`, refused: true},
	{method: "realm.Bind", path: "/sys/realm/Bind", body: `{"realm":"holder","volumes":["data:data:ro"],"env":{"A":"b"}}`},
	{method: "realm.Bind", path: "/sys/realm/Bind", body: `{"realm":"beside","env":{"A":"b"}}`},
	{method: "realm.Bind", path: "/sys/realm/Bind", body: `{"realm":"mid","images":{"img":"evil"}}`, refused: true, busy: true},
	{method: "realm.Bind", path: "/sys/realm/Bind", body: `{"realm":"mid","bind":{"/n":"./evil"}}`, refused: true, busy: true},
	{method: "realm.Bind", path: "/sys/realm/Bind", body: `{"realm":"mid","env":{"A":"b"}}`, busy: true},

	{method: "task.Run", path: "/sys/task/Run", body: `{"realm":"git","image":"img"}`, refused: true},
	{method: "task.Spawn", path: "/sys/task/Spawn", body: `{"realm":"git","image":"img"}`, refused: true},
	{method: "task.Spawn", path: "/sys/task/Spawn", body: `{"realm":"git/sub","image":"img"}`, refused: true},
	{method: "task.Spawn", path: "/sys/task/Spawn", body: `{"realm":"beside","image":"img"}`},
	{method: "task.NewDaemon", path: "/sys/task/NewDaemon", body: `{"name":"x","realm":"git","image":"img"}`, refused: true},
	{method: "task.NewDaemon", path: "/sys/task/NewDaemon", body: `{"name":"x","realm":"git/sub","image":"img"}`, refused: true},
	{method: "task.StartDaemon", path: "/sys/task/StartDaemon", body: `{"daemon":"server","realm":"git"}`, refused: true},
	{method: "task.List", path: "/sys/task/List", body: `{"realm":"git"}`},
	{method: "task.Show", path: "/sys/task/Show", body: `{"task":"RUN","realm":"git"}`},
	{method: "task.Wait", path: "/sys/task/Wait", body: `{"task":"RUN","realm":"git"}`},
	{method: "task.Output", path: "/sys/task/Output", body: `{"task":"RUN","realm":"git"}`},
	{method: "task.Stop", path: "/sys/task/Stop", body: `{"task":"RUN","realm":"git"}`},
	{method: "task.Remove", path: "/sys/task/Remove", body: `{"task":"RUN","realm":"git"}`},
	{method: "task.ListDaemons", path: "/sys/task/ListDaemons", body: `{"realm":"git"}`},
	{method: "task.ShowDaemon", path: "/sys/task/ShowDaemon", body: `{"daemon":"server","realm":"git"}`},
	{method: "task.StopDaemon", path: "/sys/task/StopDaemon", body: `{"daemon":"server","realm":"git"}`},
	{method: "task.RemoveDaemon", path: "/sys/task/RemoveDaemon", body: `{"daemon":"server","realm":"git"}`},

	{method: "volume.New", path: "/sys/volume/New", body: `{"name":"own","realm":"git"}`, refused: true},
	{method: "volume.New", path: "/sys/volume/New", body: `{"name":"own","realm":"git/sub"}`, refused: true},
	{method: "volume.New", path: "/sys/volume/New", body: `{"name":"own","realm":"beside"}`},
	{method: "volume.List", path: "/sys/volume/List", body: `{"realm":"git"}`},
	{method: "volume.Show", path: "/sys/volume/Show", body: `{"name":"data"}`},
	{method: "volume.Remove", path: "/sys/volume/Remove", body: `{"name":"spare","realm":"git"}`},
}

func TestTheLockNamesEveryMethod(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	named := map[string]bool{}
	for _, c := range lockCalls {
		named[c.method] = true
	}
	for service, s := range map[string]service.Service{
		"realm": l.realmService(nil, l.root), "task": l.taskService(nil, l.root), "volume": l.volumeService(nil),
	} {
		for _, e := range s.Endpoints {
			if !named[service+"."+e.Name] {
				t.Errorf("lockCalls has no row for %s.%s: say whether the lock refuses it", service, e.Name)
			}
		}
	}
}

func TestTheLockRefusesATaskAbove(t *testing.T) {
	for _, state := range []string{daemonRunning, daemonWaiting, daemonStopped} {
		t.Run(state, func(t *testing.T) {
			for _, c := range lockCalls {
				t.Run(c.method+" "+c.body, func(t *testing.T) {
					f := newLockFixture(t, state)
					if c.method == "volume.Remove" {
						callOK(t, f.root, "/"+VolumeService+"/New", `{"name":"spare","realm":"top/git"}`)
					}
					var a answer
					if c.method == "task.Run" {
						// Run is a call on an ask of its own.
						resp := sendAsk(t, f.socket, askHead(taskSvc+"/Run")+c.body+"\n").response(t)
						a.status = resp.StatusCode
						if a.status != http.StatusSwitchingProtocols {
							a.body, _ = io.ReadAll(resp.Body)
						}
					} else {
						a = mustCall(t, f.task, "POST", c.path, strings.ReplaceAll(c.body, "RUN", f.run))
					}
					var e service.Error
					json.Unmarshal(a.body, &e)
					switch {
					case c.busy && state == daemonRunning:
						if c.refused && a.status == 200 {
							t.Fatalf("answer %d %s, want a refusal", a.status, a.body)
						}
					case c.refused:
						wantCodeOf(t, a, 403, "permission_denied")
					case e.Code == "permission_denied":
						t.Fatalf("the lock refused it: %s", a.body)
					case a.status != 200 && !(c.method == "task.Remove" && state == daemonRunning):
						t.Fatalf("answer %d %s", a.status, a.body)
					}
				})
			}
		})
	}
}

// The host passes the lock.
func TestTheHostPassesTheLock(t *testing.T) {
	f := newLockFixture(t, daemonStopped)
	callOK(t, f.root, realmSvc+"/Bind", `{"realm":"top/git","env":{"A":"b"}}`)
	callOK(t, f.root, taskSvc+"/StartDaemon", `{"daemon":"server","realm":"top/git"}`)
	spawnIn(t, f.root, `{"realm":"top/git","image":"img"}`)
	newBelow(t, f.root, `{"name":"top/git/new"}`)
}

// A task that holds the realm's own place is in the realm, and one that no
// longer runs or a daemon that is gone locks nothing.
func TestTheLockGoesWithWhatHasTheSecret(t *testing.T) {
	f := newLockFixture(t, daemonRunning)
	refused := func(body string) {
		t.Helper()
		refusedWith(t, f.task, "/sys/realm/Bind", body, "permission_denied")
	}
	// A one-off task that has a secret locks its realm while it lives.
	id := spawnIn(t, f.root, `{"realm":"top/beside","image":"img","secrets":["k=sealab/git/main"]}`)
	refused(`{"realm":"beside","env":{"A":"b"}}`)
	callOK(t, f.task, "/sys/task/Stop", `{"task":"`+id+`","realm":"beside"}`)
	callOK(t, f.task, "/sys/realm/Bind", `{"realm":"beside","env":{"A":"b"}}`)
	// The lock holds over a restart of the Linker.
	f.restart()
	refused(`{"realm":"git","env":{"A":"b"}}`)
	callOK(t, f.task, "/sys/task/RemoveDaemon", `{"daemon":"server","realm":"git"}`)
	callOK(t, f.task, "/sys/realm/Bind", `{"realm":"git","env":{"A":"b"}}`)
}

// A refusal names no realm that the caller cannot see.
func TestARefusedLoanNamesTheVolumeAlone(t *testing.T) {
	f := newLockFixture(t, daemonStopped)
	msg := refusedWith(t, f.task, "/sys/realm/New", `{"name":"x","volumes":["data:d"]}`, "permission_denied")
	if !strings.Contains(msg, "data") || strings.Contains(msg, "top/") {
		t.Fatalf("the message is %q", msg)
	}
}

// lockBelow makes a daemon with a secret in the realm, and stops it, so that no
// rule about a running task answers for the lock.
func (f *lockFixture) lockBelow(t *testing.T, realm string) {
	t.Helper()
	named := `{"daemon":"server","realm":"` + realm + `"}`
	callOK(t, f.root, taskSvc+"/NewDaemon", `{"name":"server","realm":"`+realm+`","image":"img","secrets":["k=sealab/git/main"]}`)
	callOK(t, f.root, taskSvc+"/StopDaemon", named)
}

// A task of the locked realm holds no secret, and the lock holds for it too,
// also for a call that names no realm.
func TestTheLockRefusesATaskOfTheLockedRealm(t *testing.T) {
	f := newLockFixture(t, daemonStopped)
	callOK(t, f.task, "/sys/realm/New", `{"name":"own","images":{"img":"img"},"bind":["/sys/realm","/sys/task","/sys/volume"]}`)
	callOK(t, f.task, "/sys/realm/New", `{"name":"own/below"}`)
	task := socketCaller(socketOf(f.dir, spawnIn(t, f.root, `{"realm":"top/own","image":"img"}`)))
	f.lockBelow(t, "top/own")
	for _, c := range [][2]string{
		{"/sys/task/Spawn", `{"image":"img"}`},
		{"/sys/realm/New", `{"name":"x"}`},
		{"/sys/volume/New", `{"name":"v"}`},
		{"/sys/realm/Bind", `{"bind":{"/y":"./below"}}`},
		{"/sys/realm/Bind", `{"unbind":{"bind":["/y"]}}`},
	} {
		refusedWith(t, task, c[0], c[1], "permission_denied")
	}
}

// A change of a realm above that reaches a locked realm is refused: an unbind
// of the realm, an unbind above that uncovers another target, a bind with no
// realm that leads a name elsewhere, and the end of a sandbox.
func TestTheLockRefusesAChangeAboveThatReaches(t *testing.T) {
	f := newLockFixture(t, daemonStopped)
	// The host has runsc, so a realm can be under sandbox.
	f.fr.mu.Lock()
	f.fr.version = runnerAnswers(runner.VersionOutput{Sandbox: true}, nil)
	f.fr.mu.Unlock()
	make := func(body string) {
		t.Helper()
		callOK(t, f.task, "/sys/realm/New", body)
	}
	make(`{"name":"good/sub"}`)
	make(`{"name":"up","images":{"img":"img"},"bind":{"/n":"./good","/n/sub":"./evil"}}`)
	make(`{"name":"up/git","images":{"img":"img"},"bind":{"/k":"/n/sub"}}`)
	callOK(t, f.task, "/sys/realm/Bind", `{"bind":{"/in":"./good"}}`)
	make(`{"name":"follow","images":{"img":"img"},"bind":["/in"]}`)
	make(`{"name":"box","images":{"img":"img"},"sandbox":true}`)
	make(`{"name":"box/git","images":{"img":"img"}}`)
	for _, realm := range []string{"top/up/git", "top/follow", "top/box/git"} {
		f.lockBelow(t, realm)
	}
	for _, body := range []string{
		`{"realm":"git","unbind":{"images":["img"]}}`,
		`{"realm":"up","unbind":{"bind":["/n/sub"]}}`,
		`{"bind":{"/in":"./evil"},"exact":true}`,
		`{"realm":"box","sandbox":false}`,
	} {
		refusedWith(t, f.task, "/sys/realm/Bind", body, "permission_denied")
	}
}
