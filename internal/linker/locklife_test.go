package linker

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// The tests of how long a secret locks a realm: until the Runner says that the
// task ended, or that its stop or removal landed.

const (
	oneSecret = `,"secrets":["k=sealab/git/main"]`
	bindSide  = `{"realm":"beside","env":{"A":"b"}}`
)

// lockedSide is a tree fixture with the realm top/beside, which holds a part of
// the volume data, and a task there that has a secret.
func lockedSide(t *testing.T) (f *lockFixture, side, task string) {
	t.Helper()
	f = newTreeFixture(t)
	f.opts = append(f.opts, quickRetries)
	f.restart()
	callOK(t, f.task, "/sys/realm/New", `{"name":"beside","images":{"img":"img"},"volumes":["data/sub:data"]}`)
	callOK(t, f.task, "/sys/realm/New", `{"name":"other","images":{"img":"img"}}`)
	side = realmID(t, f.l, "top/beside")
	task = spawnIn(t, f.root, `{"realm":"top/beside","image":"img"`+oneSecret+`}`)
	return f, side, task
}

// realmID returns the id of the live realm of the path.
func realmID(t *testing.T, l *Linker, name string) string {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	for id, c := range l.realms {
		if c.isRealm() && c.fullName() == name {
			return id
		}
	}
	t.Fatalf("no realm %s", name)
	return ""
}

// wantLocked fails t unless the task above gets no loan of the part of data
// that the realm with the secret has.
func (f *lockFixture) wantLocked() {
	f.t.Helper()
	refusedWith(f.t, f.task, "/sys/realm/New", `{"name":"x","volumes":["data/sub:d"]}`, "permission_denied")
}

// wantOpened fails t unless the task above gets that loan.
func (f *lockFixture) wantOpened() {
	f.t.Helper()
	callOK(f.t, f.task, "/sys/realm/New", `{"name":"y","volumes":["data/sub:d"]}`)
}

func TestAStopThatDidNotLandKeepsTheLockOfATaskThatALaterCheckHolds(t *testing.T) {
	f, _, id := lockedSide(t)
	setStopErr(f.fr, errDown)
	callOK(t, f.root, taskSvc+"/Stop", `{"task":"`+id+`","realm":"top/beside"}`)
	f.wantLocked()
	holdByReconcile(t, f.fr, f.l, id)
	f.wantLocked()
	// The Runner's answer opens it.
	f.end(id, runner.StateExited, ptr(0))
	f.wantOpened()
}

func TestAHeldTaskLocksUntilTheRunnerSaysThatItEnded(t *testing.T) {
	for name, stop := range map[string]bool{"runs": false, "its record says that it ended": true} {
		t.Run(name, func(t *testing.T) {
			f, _, id := lockedSide(t)
			if stop {
				setStopErr(f.fr, errDown)
				callOK(t, f.root, taskSvc+"/Stop", `{"task":"`+id+`","realm":"top/beside"}`)
			}
			setParent(f.fr, id, "zzzzzzzz")
			f.restart()
			f.wantLocked()
			f.restart()
			f.wantLocked()
			endRun(f.fr, id, runner.StateExited, ptr(0))
			if err := f.l.reconcile(context.Background()); err != nil {
				t.Fatal(err)
			}
			f.wantOpened()
		})
	}
}

// The event of a removal says that a held task is gone.
func TestTheRemovedEventOpensTheLockOfAHeldTask(t *testing.T) {
	f, _, id := lockedSide(t)
	f.opts = append(f.opts, watching)
	setParent(f.fr, id, "zzzzzzzz")
	f.restart()
	f.wantLocked()
	holding(t, f.fr)
	f.fr.emit(runner.Event{ID: id, State: runner.StateRemoved})
	waitFor(t, func() bool {
		f.l.mu.Lock()
		defer f.l.mu.Unlock()
		return f.l.secretHolders[id] == nil
	})
	f.wantOpened()
}

// A listing can lack a task that runs, so a task that a restart does not find
// locks its realm until the stop of it lands.
func TestATaskThatAListDoesNotGiveLocksUntilItsStopLands(t *testing.T) {
	for _, when := range []string{"at a restart", "at a later check"} {
		for name, stopped := range map[string]bool{"": false, ", a stop of it began": true} {
			t.Run(when+name, func(t *testing.T) {
				f, _, id := lockedSide(t)
				setStopErr(f.fr, errDown)
				if stopped {
					callOK(t, f.root, taskSvc+"/Stop", `{"task":"`+id+`","realm":"top/beside"}`)
				}
				f.fr.forget(id)
				if when == "at a restart" {
					f.restart()
				} else if err := f.l.reconcile(context.Background()); err != nil {
					t.Fatal(err)
				}
				f.wantLocked()
				setStopErr(f.fr, nil)
				waitFor(t, func() bool { return len(f.l.unlanded(f.l.task(id))) == 0 })
				f.wantOpened()
			})
		}
	}
}

// The end of a task that the Runner does not list is a guess also when no
// record of it can be written.
func TestALostTaskWhoseEndCannotBeRecordedStaysLocked(t *testing.T) {
	f, _, id := lockedSide(t)
	setStopErr(f.fr, errDown)
	f.l.mu.Lock()
	f.l.storeFault = func(op, of string) error {
		if op == "write" && of == id {
			return errors.New("the disk is full")
		}
		return nil
	}
	f.l.mu.Unlock()
	f.fr.forget(id)
	if err := f.l.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.wantLocked()
}

func TestARemovalThatARestartResumesKeepsTheLockUntilItLands(t *testing.T) {
	f, _, _ := lockedSide(t)
	setStopErr(f.fr, errDown)
	mustCall(t, f.root, "POST", realmSvc+"/Remove", `{"realm":"top/beside"}`)
	f.wantLocked()
	f.restart()
	f.wantLocked()
	refusedWith(t, f.task, "/sys/realm/Bind", `{"bind":{"/y":"./other"}}`, "permission_denied")
	setStopErr(f.fr, nil)
	waitFor(t, func() bool { return f.l.removalsLanded() })
	f.wantOpened()
	callOK(t, f.task, "/sys/realm/Bind", `{"bind":{"/y":"./other"}}`)
}

// A realm that the host removes takes a held task with it, but for one that the
// Runner places elsewhere.
func TestTheRemovalOfTheRealmOpensTheLockOfAHeldTask(t *testing.T) {
	for name, disputed := range map[string]bool{"held": false, "placed elsewhere": true} {
		t.Run(name, func(t *testing.T) {
			f, _, id := lockedSide(t)
			if disputed {
				setParent(f.fr, id, "zzzzzzzz")
				f.restart()
			} else {
				f.l = rewriteRecord(t, f.fr, f.l, id, func(rec map[string]any) { delete(rec, "inherits") })
				f.root = rootCaller(f.l)
			}
			f.wantLocked()
			callOK(t, f.root, realmSvc+"/Remove", `{"realm":"top/beside"}`)
			if disputed {
				f.wantLocked()
			} else {
				f.wantOpened()
			}
		})
	}
}

// heldGit is a lock fixture whose realm top/git, with the daemon that has a
// secret and the realm git/sub, a restore holds.
func heldGit(t *testing.T, how string) (f *lockFixture, git string) {
	t.Helper()
	f = newLockFixture(t, daemonStopped)
	git = realmID(t, f.l, "top/git")
	if how == "disputed" {
		setParent(f.fr, git, "zzzzzzzz")
		f.restart()
	} else {
		f.l = rewriteRecord(t, f.fr, f.l, git, func(rec map[string]any) { rec["images"] = map[string]any{"img": "gone"} })
		f.root = rootCaller(f.l)
	}
	f.l.mu.Lock()
	defer f.l.mu.Unlock()
	if f.l.realms[git] != nil {
		t.Fatal("the realm is not held")
	}
	return f, git
}

func TestAHeldRealmThatHasASecretStaysLocked(t *testing.T) {
	for _, how := range []string{"disputed", "does not restore"} {
		t.Run(how, func(t *testing.T) {
			f, _ := heldGit(t, how)
			for _, body := range []string{
				`{"name":"x","volumes":["data/sub:d"]}`,
				`{"name":"x","volumes":["data/sub:d:ro"]}`,
				`{"name":"x","volumes":["data:d"]}`,
				`{"name":"x","volumes":["data/sub/deeper:d"]}`,
				`{"name":"holder/x","volumes":["data:data:ro"]}`,
			} {
				refusedWith(t, f.task, "/sys/realm/New", body, "permission_denied")
			}
			// Each bind above it, of the caller's own realm too.
			for _, body := range []string{
				`{"bind":{"/y":"./good"}}`,
				`{"unbind":{"bind":["/sys/volume"]}}`,
			} {
				refusedWith(t, f.task, "/sys/realm/Bind", body, "permission_denied")
			}
			// What does not reach it passes, and so does the host.
			callOK(t, f.task, "/sys/realm/Bind", bindSide)
			callOK(t, f.task, "/sys/realm/New", `{"name":"x","volumes":["data/subway:d"]}`)
			callOK(t, f.root, realmSvc+"/Bind", `{"realm":"top","images":{"more":"img"}}`)
			callOK(t, f.task, "/sys/realm/Show", `{"realm":"beside"}`)
		})
	}
}

// A task that made a realm with the name of a held one would stand where the
// host looks for the realm that has the secret.
func TestNoTaskMakesARealmWithTheNameOfALockedHeldRealm(t *testing.T) {
	f, _ := heldGit(t, "disputed")
	for _, body := range []string{`{"name":"git"}`, `{"name":"git","images":{"img":"img"}}`} {
		wantHeldName(t, mustCall(t, f.task, "POST", "/sys/realm/New", body))
	}
	for _, body := range []string{`{"name":"git/new"}`, `{"name":"git/sub/new"}`} {
		refusedWith(t, f.task, "/sys/realm/New", body, "not_found")
	}
	callOK(t, f.task, "/sys/realm/New", `{"name":"mid/git2"}`)
	callOK(t, f.root, realmSvc+"/New", `{"name":"top/git"}`)
}

// wantHeldName fails t unless a is the refusal of the name of a held realm.
func wantHeldName(t *testing.T, a answer) {
	t.Helper()
	wantCodeOf(t, a, 403, "permission_denied")
	const want = "a held realm has this name, and a daemon or a task there has a secret: the host alone can make a realm of this name"
	var e service.Error
	json.Unmarshal(a.body, &e)
	if e.Message != want {
		t.Errorf("message %q, want %q", e.Message, want)
	}
}

// A realm that a later check holds keeps its child, and no record stands for
// its daemon: its name is refused while the removal of the daemon has not
// landed.
func TestNoTaskMakesARealmWithTheNameOfARealmThatALaterCheckHolds(t *testing.T) {
	f := newLockFixture(t, daemonRunning)
	setStopErr(f.fr, errDown)
	holdByReconcile(t, f.fr, f.l, realmID(t, f.l, "top/git"))
	wantHeldName(t, mustCall(t, f.task, "POST", "/sys/realm/New", `{"name":"git"}`))
}

// The held realm can be above the realm that has the secret.
func TestNoTaskMakesARealmWithTheNameOfAHeldRealmAboveTheSecret(t *testing.T) {
	f := newLockFixture(t, daemonRunning)
	setStopErr(f.fr, errDown)
	holdByReconcile(t, f.fr, f.l, realmID(t, f.l, "top/mid"))
	wantHeldName(t, mustCall(t, f.task, "POST", "/sys/realm/New", `{"name":"mid"}`))
}

// A realm that a later check holds has its volumes while the removal below it
// has not landed, also a part that the realm with the secret does not have.
func TestNoTaskLendsAVolumeOfARealmThatALaterCheckHolds(t *testing.T) {
	f := newTreeFixture(t)
	callOK(t, f.task, "/sys/realm/New", `{"name":"up","images":{"img":"img"},"volumes":["data/sub:d"]}`)
	callOK(t, f.task, "/sys/realm/New", `{"name":"up/low","images":{"img":"img"},"volumes":["d/deep:d"]}`)
	spawnIn(t, f.root, `{"realm":"top/up/low","image":"img"`+oneSecret+`}`)
	setStopErr(f.fr, errDown)
	holdByReconcile(t, f.fr, f.l, realmID(t, f.l, "top/up"))
	refusedWith(t, f.task, "/sys/realm/New", `{"name":"x","volumes":["data/sub/other:d"]}`, "permission_denied")
}

// A Bind above a realm that a later check holds is refused while the removal
// below it has not landed.
func TestNoTaskBindsAboveARealmThatALaterCheckHolds(t *testing.T) {
	f := newLockFixture(t, daemonRunning)
	setStopErr(f.fr, errDown)
	holdByReconcile(t, f.fr, f.l, realmID(t, f.l, "top/mid/git"))
	for _, body := range []string{`{"bind":{"/y":"./good"}}`, `{"realm":"mid","env":{"A":"b"}}`} {
		refusedWith(t, f.task, "/sys/realm/Bind", body, "permission_denied")
	}
}

// A later check can hold a realm with a secret while the Runner sets the limits
// of a Bind above it. The Bind checks the lock again, is refused, and sets the
// old limits back.
func TestNoTaskBindsAboveARealmThatALaterCheckHoldsWhileTheBindSetsLimits(t *testing.T) {
	f := newLockFixture(t, daemonStopped)
	setStopErr(f.fr, errDown)
	git := realmID(t, f.l, "top/mid/git")
	var once sync.Once
	f.fr.onLimit = func(runner.LimitInput) {
		once.Do(func() { holdByReconcile(t, f.fr, f.l, git) })
	}
	refusedWith(t, f.task, "/sys/realm/Bind", `{"realm":"mid","cpu_max":2500}`, "permission_denied")
	if got := f.fr.limited(); len(got) != 2 || got[1].CPUMax != 0 {
		t.Errorf("the Runner got %+v, want the Limit of the Bind and the one that sets it back", got)
	}
}

// A task gets no Bind of a realm above a held realm that it names with realm,
// whatever the change.
func TestNoTaskBindsANamedRealmAboveAHeldRealmThatHasASecret(t *testing.T) {
	f := newLockFixture(t, daemonStopped)
	setParent(f.fr, realmID(t, f.l, "top/mid/git"), "zzzzzzzz")
	f.restart()
	for _, body := range []string{
		`{"realm":"mid","bind":{"/y":"./good"}}`,
		`{"realm":"mid","env":{"A":"b"}}`,
		`{"realm":"mid","unbind":{"bind":["/n"]}}`,
	} {
		refusedWith(t, f.task, "/sys/realm/Bind", body, "permission_denied")
	}
}

// The daemon below a held realm counts for it, and for each held realm above.
func TestAHeldRealmIsLockedForASecretBelowIt(t *testing.T) {
	f := newTreeFixture(t)
	callOK(t, f.task, "/sys/realm/New", `{"name":"up","images":{"img":"img"},"volumes":["data/sub:d"]}`)
	callOK(t, f.task, "/sys/realm/New", `{"name":"up/low","images":{"img":"img"},"volumes":["d/deep:d"]}`)
	f.lockBelow(t, "top/up/low", daemonStopped)
	setParent(f.fr, realmID(t, f.l, "top/up"), "zzzzzzzz")
	f.restart()
	refusedWith(t, f.task, "/sys/realm/New", `{"name":"x","volumes":["data/sub/other:d"]}`, "permission_denied")
	refusedWith(t, f.task, "/sys/realm/Bind", `{"bind":{"/y":"./good"}}`, "permission_denied")
	refusedWith(t, f.task, "/sys/realm/New", `{"name":"up"}`, "permission_denied")
}

// A restore can hold the realm with the secret, and a later check a realm above
// it. No removal is pending then, and the realm above is locked all the same.
func TestAHeldRealmIsLockedForASecretBelowARealmThatARestoreHeld(t *testing.T) {
	f := newTreeFixture(t)
	callOK(t, f.task, "/sys/realm/New", `{"name":"up","images":{"img":"img"},"volumes":["data/sub:d"]}`)
	callOK(t, f.task, "/sys/realm/New", `{"name":"up/low","images":{"img":"img"},"volumes":["d/deep:d"]}`)
	f.lockBelow(t, "top/up/low", daemonStopped)
	up := realmID(t, f.l, "top/up")
	setParent(f.fr, realmID(t, f.l, "top/up/low"), "zzzzzzzz")
	f.restart()
	holdByReconcile(t, f.fr, f.l, up)
	wantHeldName(t, mustCall(t, f.task, "POST", "/sys/realm/New", `{"name":"up"}`))
	refusedWith(t, f.task, "/sys/realm/New", `{"name":"x","volumes":["data/sub/other:d"]}`, "permission_denied")
}

// A stopped daemon, and one that waits between two runs, has no task. It locks
// what is held all the same, while the removal that a later check starts below
// the held realm has not landed.
func TestADaemonWithNoTaskBelowARealmThatALaterCheckHoldsLocksUntilItsRemovalLands(t *testing.T) {
	const (
		loan = `{"name":"x","volumes":["data/sub/other:d"]}`
		bind = `{"bind":{"/y":"./good"}}`
	)
	for _, in := range []string{"top/up", "top/up/low"} {
		for _, state := range []string{daemonStopped, daemonWaiting} {
			t.Run(in+" "+state, func(t *testing.T) {
				f := newTreeFixture(t)
				callOK(t, f.task, "/sys/realm/New", `{"name":"up","images":{"img":"img"},"volumes":["data/sub:d"]}`)
				callOK(t, f.task, "/sys/realm/New", `{"name":"up/low","images":{"img":"img"},"volumes":["d/deep:d"]}`)
				f.lockBelow(t, in, state)
				setStopErr(f.fr, errDown)
				holdByReconcile(t, f.fr, f.l, realmID(t, f.l, "top/up"))
				wantHeldName(t, mustCall(t, f.task, "POST", "/sys/realm/New", `{"name":"up"}`))
				refusedWith(t, f.task, "/sys/realm/New", loan, "permission_denied")
				refusedWith(t, f.task, "/sys/realm/Bind", bind, "permission_denied")
				setStopErr(f.fr, nil)
				waitFor(t, func() bool { return f.l.removalsLanded() })
				callOK(t, f.task, "/sys/realm/New", `{"name":"up"}`)
				callOK(t, f.task, "/sys/realm/New", loan)
				callOK(t, f.task, "/sys/realm/Bind", bind)
			})
		}
	}
}

// A held task counts for its held realm as for a live one: until the Runner
// says that it ended.
func TestAHeldRealmIsLockedForATaskUntilItEnds(t *testing.T) {
	f, side, id := lockedSide(t)
	setParent(f.fr, side, "zzzzzzzz")
	f.restart()
	f.wantLocked()
	refusedWith(t, f.task, "/sys/realm/Bind", `{"bind":{"/y":"./other"}}`, "permission_denied")
	endRun(f.fr, id, runner.StateExited, ptr(0))
	if err := f.l.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.wantOpened()
	callOK(t, f.task, "/sys/realm/Bind", `{"bind":{"/y":"./other"}}`)
	callOK(t, f.task, "/sys/realm/New", `{"name":"beside"}`)
}

// A held realm with no secret refuses nothing.
func TestAHeldRealmWithNoSecretIsNotLocked(t *testing.T) {
	f := newTreeFixture(t)
	callOK(t, f.task, "/sys/realm/New", `{"name":"git","images":{"img":"img"},"volumes":["data/sub:data"]}`)
	setParent(f.fr, realmID(t, f.l, "top/git"), "zzzzzzzz")
	f.restart()
	f.wantOpened()
	callOK(t, f.task, "/sys/realm/Bind", `{"bind":{"/y":"./good"}}`)
	callOK(t, f.task, "/sys/realm/New", `{"name":"git"}`)
}

// A later check removes what is below the realm that it holds, so no daemon
// with a secret comes back with it.
func TestALaterCheckRemovesADaemonWithASecretBelowTheRealmThatItHolds(t *testing.T) {
	f := newLockFixture(t, daemonStopped)
	holdByReconcile(t, f.fr, f.l, realmID(t, f.l, "top/git"))
	waitFor(t, func() bool { return f.l.removalsLanded() })
	f.restart()
	callOK(t, f.task, "/sys/realm/Bind", `{"bind":{"/y":"./good"}}`)
	callOK(t, f.task, "/sys/realm/New", `{"name":"git"}`)
}

// task returns the child of the task id.
func (l *Linker) task(id string) *child {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.realms[id]
}

// removalsLanded reports whether no removal counts toward the cap any more.
func (l *Linker) removalsLanded() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.closing == 0
}

// A later check that holds a task which its own list gives as ended keeps no
// lock: no event of that end comes again.
func TestALaterCheckThatHoldsAnEndedTaskKeepsNoLock(t *testing.T) {
	f, _, id := lockedSide(t)
	endRun(f.fr, id, runner.StateExited, ptr(0))
	holdByReconcile(t, f.fr, f.l, id)
	f.wantOpened()
}
