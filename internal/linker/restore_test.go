package linker

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// relink makes a second Linker on the directories of l, as a restart of the
// Linker's unit does.
func relink(t *testing.T, fr *fakeRunner, l *Linker, mod func(*Config)) *Linker {
	t.Helper()
	l2, err := newLinkerAt(t, fr, l.dir, l.state, mod)
	if err != nil {
		t.Fatal(err)
	}
	return l2
}

func logTo(buf *lockedBuffer) func(*Config) {
	return func(c *Config) { c.Log = slog.New(slog.NewJSONHandler(buf, nil)) }
}

// logLines returns the lines of buf whose msg is msg.
func logLines(t *testing.T, buf *lockedBuffer, msg string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for raw := range strings.SplitSeq(strings.TrimSpace(buf.String()), "\n") {
		if raw == "" {
			continue
		}
		var line map[string]any
		if err := json.Unmarshal([]byte(raw), &line); err != nil {
			t.Fatal(err)
		}
		if line["msg"] == msg {
			lines = append(lines, line)
		}
	}
	return lines
}

func recordFile(l *Linker, id string) string { return filepath.Join(l.state, id+".json") }

func TestNewAndSpawnWriteARecordThatOnlyTheHostUserReads(t *testing.T) {
	state := filepath.Join(shortDir(t), "state")
	// A state directory that exists with a wider mode is narrowed.
	if err := os.Mkdir(state, 0o755); err != nil {
		t.Fatal(err)
	}
	dir := shortDir(t)
	l, err := newLinkerAt(t, newFakeRunner(), dir, state, nil)
	if err != nil {
		t.Fatal(err)
	}
	root := rootCaller(l)
	realm := newImgs(t, root, `{"name":"a","bind":`+spawning+`}`)
	taskID := spawnIn(t, root, `{"realm":"a","image":"img","label":"one"}`)
	grandID := spawnIn(t, socketCaller(socketOf(dir, taskID)), `{"image":"img2"}`)
	for id, want := range map[string]map[string]any{
		realm:   {"id": realm, "parent": RootRealm, "name": "a", "no_run": true, "services": map[string]any{sysRealm: sysRealm, sysTask: sysTask}, "memory_max": float64(runner.DefaultMemoryMax), "processes_max": float64(defaultProcesses), "images": map[string]any{"img": "@root:img", "img2": "@root:img2"}},
		taskID:  {"id": taskID, "parent": realm, "label": "one", "image": "localhost/img", "word": "img", "inherits": true, "services": nil, "trace_by": service.TraceByLinker},
		grandID: {"id": grandID, "parent": taskID, "image": "localhost/img2", "word": "img2", "inherits": true, "services": nil, "trace_by": service.TraceByLinker},
	} {
		got := readRecordMap(t, l, id)
		if _, ok := got["started_at"]; ok != (id != realm) {
			t.Errorf("the record of %s is %v: started_at is there only for a task", id, got)
		}
		delete(got, "started_at")
		// A task's record holds its trace context and the word of who
		// chose the trace, and a realm's holds neither.
		trace, _ := got["trace"].(string)
		if _, ok := service.ParseTraceParent([]string{trace}); ok != (id != realm) {
			t.Errorf("the record of %s is %v: a valid trace is there only for a task", id, got)
		}
		delete(got, "trace")
		// A task's record holds the span of its life.
		if span, _ := got["span"].(string); validSpanID(span) != (id != realm) {
			t.Errorf("the record of %s is %v: the span of a life is there only for a task", id, got)
		}
		delete(got, "span")
		if !reflect.DeepEqual(got, want) {
			t.Errorf("the record of %s is %v, want %v", id, got, want)
		}
	}
	for path, want := range map[string]os.FileMode{
		state:                  os.ModeDir | 0o700,
		recordFile(l, realm):   0o600,
		recordFile(l, taskID):  0o600,
		recordFile(l, grandID): 0o600,
	} {
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode() != want {
			t.Errorf("%s: mode %v, want %v", path, info.Mode(), want)
		}
	}
	callOK(t, root, realmSvc+"/Remove", `{"realm":"a"}`)
	if es := entries(t, state); len(es) != 0 {
		t.Fatalf("the state directory holds %v after the removal", es)
	}
}

func TestARestartRestoresEveryRealmAndTask(t *testing.T) {
	fr := newFakeRunner()
	l1, dir := newTestLinker(t, fr, nil)
	childID := startTask(t, rootCaller(l1), `["`+RealmService+`","`+TaskService+`","`+serviceA+`"]`)
	grandID := startTaskBelow(t, socketCaller(socketOf(dir, childID)), `["`+serviceA+`"]`)
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}

	var log lockedBuffer
	l2 := relink(t, fr, l1, logTo(&log))
	child := socketCaller(socketOf(dir, childID))
	grand := socketCaller(socketOf(dir, grandID))
	if got := heldNames(t, child); !slices.Equal(got, []string{sysRealm, sysTask, serviceA}) {
		t.Fatalf("the task lists %v", got)
	}
	if got := heldNames(t, grand); !slices.Equal(got, []string{serviceA}) {
		t.Fatalf("the task's task lists %v", got)
	}
	if a := mustCall(t, grand, "POST", "/"+serviceA+"/Call", `{}`); a.status != http.StatusOK {
		t.Fatalf("the task's task's held name answered %d %s", a.status, a.body)
	}
	for _, path := range []string{"/" + runner.ReadService + "/List", realmSvc + "/New"} {
		wantCodeOf(t, mustCall(t, grand, "POST", path, `{}`), http.StatusNotFound, service.NotFound)
	}
	// The task still binds only what it holds.
	wantCodeOf(t, mustCall(t, child, "POST", realmSvc+"/New", `{"name":"x","bind":["test.B"]}`), http.StatusNotFound, service.NotFound)

	restored := map[string]map[string]any{}
	for _, line := range logLines(t, &log, "task restored") {
		restored[line["realm"].(string)] = line
	}
	if len(restored) != 2 || restored[childID]["parent"] != realmOfTask(t, l2, childID) || restored[grandID]["parent"] != realmOfTask(t, l2, grandID) || restored[grandID]["image"] != "localhost/img" {
		t.Fatalf("task restored lines: %v", restored)
	}
	if got := fr.stopped(); len(got) != 0 {
		t.Fatalf("the restart stopped %v", got)
	}

	// The realm that the task made belongs to the realm that the task is
	// in: the host reads it, and the task removes it.
	callOK(t, rootCaller(l2), realmSvc+"/Show", `{"realm":"`+realmOfTask(t, l2, grandID)+`"}`)
	callOK(t, child, realmSvc+"/Remove", `{"realm":"`+realmOfTask(t, l2, grandID)+`"}`)
	wantClosed(t, dir, grandID)
	callOK(t, rootCaller(l2), realmSvc+"/Remove", `{"realm":"`+realmOfTask(t, l2, childID)+`"}`)
	wantClosed(t, dir, childID)
	if es := entries(t, l2.state); len(es) != 0 {
		t.Fatalf("the state directory holds %v", es)
	}
}

// A crash runs no code, so the first Linker never closes here. The second
// finds socket files that the first still listens on, as it would find stale
// ones after a crash, and must need nothing that Close does.
func TestARestartAfterACrashRestoresEveryTask(t *testing.T) {
	fr := newFakeRunner()
	l1, dir := newTestLinker(t, fr, nil)
	childID := startTask(t, rootCaller(l1), `["`+RealmService+`","`+TaskService+`","`+serviceA+`"]`)
	grandID := spawnIn(t, socketCaller(socketOf(dir, childID)), `{"image":"img2"}`)

	var log lockedBuffer
	relink(t, fr, l1, logTo(&log))
	child := socketCaller(socketOf(dir, childID))
	mustCall(t, child, "GET", "/", "")
	mustCall(t, socketCaller(socketOf(dir, grandID)), "POST", "/"+serviceA+"/Call", `{}`)
	// The line of a call can come after its answer.
	waitFor(t, func() bool { return len(logLines(t, &log, "call")) >= 2 })
	var answered []string
	for _, line := range logLines(t, &log, "call") {
		answered = append(answered, line["realm"].(string))
	}
	if !slices.Equal(answered, []string{childID, grandID}) {
		t.Fatalf("the second Linker answered calls of %v, want [%s %s]", answered, childID, grandID)
	}
	callOK(t, child, taskSvc+"/Stop", `{"task":"`+grandID+`"}`)
	if got := fr.stopped(); !slices.Equal(got, []string{grandID}) {
		t.Fatalf("the Runner stopped %v", got)
	}
}

// wantKept fails t unless each of ids is held: it is not served, its
// directory is gone, its record stays, and the Runner was asked to stop or
// to remove none of them.
func wantKept(t *testing.T, fr *fakeRunner, l *Linker, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if childOf(l, id) != nil {
			t.Fatalf("%s is served", id)
		}
		wantClosed(t, l.dir, id)
		if _, err := os.Stat(recordFile(l, id)); err != nil {
			t.Fatalf("the record of %s: %v", id, err)
		}
		for _, call := range fr.callLog() {
			if (strings.HasPrefix(call, "Stop ") || strings.HasPrefix(call, "Remove ")) && strings.HasSuffix(call, " "+id) {
				t.Fatalf("the Runner was asked: %s", call)
			}
		}
	}
}

// A realm that the Runner says it cannot make again is held at a restart,
// with everything below it: a start removes only what a record states the
// removal of.
func TestARestartHoldsARealmThatTheRunnerDoesNotMakeAgainAndEverythingBelowIt(t *testing.T) {
	fr := newFakeRunner()
	l1, dir := newTestLinker(t, fr, nil)
	ids := chain(t, l1, dir)
	sibling := startTask(t, rootCaller(l1), "")
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	fr.lose(ids[0])

	l2 := relink(t, fr, l1, nil)
	l2.cascade.Wait()
	wantOpen(t, dir, sibling)
	wantKept(t, fr, l2, ids...)
	wantCodeOf(t, removeOf(t, rootCaller(l2), "chain"), http.StatusNotFound, service.NotFound)
}

func TestAReconcileRemovesARestoredRealmThatTheRunnerDoesNotMakeAgain(t *testing.T) {
	fr := newFakeRunner()
	l1, dir := newTestLinker(t, fr, nil)
	ids := chain(t, l1, dir)
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	l2 := relink(t, fr, l1, nil)
	wantOpen(t, dir, ids[1])
	fr.lose(ids[0])
	l2.reconcile(t.Context())
	l2.cascade.Wait()
	for _, id := range ids {
		wantClosed(t, dir, id)
	}
	if got := fr.stopped(); !slices.Equal(got, []string{ids[0]}) {
		t.Fatalf("the Runner stopped %v, want [%s]", got, ids[0])
	}
	if es := entries(t, l2.state); len(es) != 0 {
		t.Fatalf("the state directory holds %v", es)
	}
}

func TestARestartWaitsForTheRunner(t *testing.T) {
	fr := newFakeRunner()
	l1, dir := newTestLinker(t, fr, nil)
	id := startTask(t, rootCaller(l1), "")
	realm := realmOfTask(t, l1, id)
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	unreachable := service.Errorf(service.Unavailable, "the Runner cannot be reached")
	quick := func(c *Config) {
		c.restoreWait = 300 * time.Millisecond
		c.restoreRetry = 50 * time.Millisecond
	}

	fr.mu.Lock()
	fr.listErr = unreachable
	fr.mu.Unlock()
	start := time.Now()
	if _, err := newLinkerAt(t, fr, l1.dir, l1.state, quick); err == nil {
		t.Fatal("New succeeded with no Runner to check the records against")
	}
	if took := time.Since(start); took < 300*time.Millisecond {
		t.Fatalf("New gave up after %v", took)
	}
	fr.mu.Lock()
	lists := fr.lists
	fr.mu.Unlock()
	if lists < 2 {
		t.Fatalf("New asked the Runner %d times", lists)
	}
	// Nothing changed: the next start can still restore the task.
	if got := entries(t, dir); !sameSet(got, []string{id, realm}) {
		t.Fatalf("the realm directory holds %v", got)
	}
	if got := entries(t, l1.state); !sameSet(got, []string{id + ".json", realm + ".json"}) {
		t.Fatalf("the state directory holds %v", got)
	}

	// The Runner comes back while New waits.
	go func() {
		time.Sleep(100 * time.Millisecond)
		fr.mu.Lock()
		fr.listErr = nil
		fr.mu.Unlock()
	}()
	relink(t, fr, l1, quick)
	wantOpen(t, dir, id)
	if got := fr.stopped(); len(got) != 0 {
		t.Fatalf("the Runner stopped %v", got)
	}
}

// A record that does not parse holds what it names and what is below it.
func TestARecordThatDoesNotParseHoldsWhatItNames(t *testing.T) {
	fr := newFakeRunner()
	l1, dir := newTestLinker(t, fr, nil)
	a := startTask(t, rootCaller(l1), spawning)
	ra := realmOfTask(t, l1, a)
	b := spawnIn(t, socketCaller(socketOf(dir, a)), `{"image":"img"}`)
	other := startTask(t, rootCaller(l1), "")
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		ra + ".json": `{"id":`,
		// A write that a crash cut short leaves a temporary file.
		"." + other + ".json.123": `{}`,
		// A file that is not a record is left alone.
		"notes": `x`,
	} {
		if err := os.WriteFile(filepath.Join(l1.state, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var log lockedBuffer
	l2 := relink(t, fr, l1, logTo(&log))
	l2.cascade.Wait()
	wantOpen(t, dir, other)
	// No realm can serve a's names, so a and b are held with ra.
	wantKept(t, fr, l2, ra, a, b)
	if got := entries(t, l2.state); !sameSet(got, []string{other + ".json", realmOfTask(t, l2, other) + ".json", "notes", ra + ".json", a + ".json", b + ".json"}) {
		t.Fatalf("the state directory holds %v", got)
	}
	if n := len(logLines(t, &log, "a realm record cannot be read")); n != 1 {
		t.Fatalf("%d lines say that a record cannot be read, want 1:\n%s", n, log.String())
	}
	if n := len(linesOf(t, &log, "held: the Linker serves it and what is below it no more, and stops and removes nothing of them; their records stay", ra)); n != 1 {
		t.Fatalf("%d lines say that %s is held, want 1:\n%s", n, ra, log.String())
	}
}

// An error of I/O at a start fails the start and changes nothing, so that
// systemd starts the Linker again: a record that cannot be read, and a realm
// directory that cannot be made again. The next start that passes restores
// everything.
func TestAnErrorOfIOFailsTheStartAndChangesNothing(t *testing.T) {
	fr := newFakeRunner()
	l1, dir := newTestLinker(t, fr, nil)
	ids := chain(t, l1, dir)
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	rec := recordFile(l1, ids[0])
	aside := filepath.Join(t.TempDir(), "record")
	realmDir := filepath.Join(dir, ids[2])
	for _, c := range []struct {
		name        string
		spoil, mend func() error
	}{
		{"a record that is a directory",
			func() error {
				if err := os.Rename(rec, aside); err != nil {
					return err
				}
				return os.Mkdir(rec, 0o700)
			},
			func() error {
				if err := os.Remove(rec); err != nil {
					return err
				}
				return os.Rename(aside, rec)
			}},
		{"a realm directory that is a file",
			func() error {
				if err := os.Remove(realmDir); err != nil {
					return err
				}
				return os.WriteFile(realmDir, nil, 0o600)
			},
			func() error { return os.Remove(realmDir) }},
	} {
		if err := c.spoil(); err != nil {
			t.Fatal(err)
		}
		states := entries(t, l1.state)
		if _, err := newLinkerAt(t, fr, l1.dir, l1.state, nil); err == nil {
			t.Fatalf("%s: the Linker started", c.name)
		}
		if got := entries(t, l1.state); !slices.Equal(got, states) {
			t.Fatalf("%s: the state directory holds %v, want %v", c.name, got, states)
		}
		for _, call := range fr.callLog() {
			if strings.HasPrefix(call, "Stop ") || strings.HasPrefix(call, "Remove ") {
				t.Fatalf("%s: the Runner was asked: %s", c.name, call)
			}
		}
		if err := c.mend(); err != nil {
			t.Fatal(err)
		}
	}
	l2 := relink(t, fr, l1, nil)
	for _, id := range ids {
		if childOf(l2, id) == nil {
			t.Fatalf("%s did not restore", id)
		}
	}
}

// A realm that the Runner holds and no record names is not removed when a
// held record is below it, by the records or by the Runner's list: its
// removal would take the held realm with it, and the volumes that it owns.
// The Runner's list holds what is below too, or only the realm above, as when
// systemd lost the held realm and podman still holds its volumes.
func TestAStartRemovesNothingAboveAHeldRecord(t *testing.T) {
	for _, lost := range []bool{false, true} {
		t.Run(fmt.Sprintf("lost=%v", lost), func(t *testing.T) {
			fr := newFakeRunner()
			l1, dir := newTestLinker(t, fr, nil)
			ids := chain(t, l1, dir)
			if err := l1.Close(); err != nil {
				t.Fatal(err)
			}
			if lost {
				for _, id := range ids[1:] {
					fr.forget(id)
				}
			}
			if err := os.Remove(recordFile(l1, ids[0])); err != nil {
				t.Fatal(err)
			}
			l2 := relink(t, fr, l1, nil)
			l2.cascade.Wait()
			wantKept(t, fr, l2, ids[1:]...)
			for _, call := range fr.callLog() {
				if strings.HasPrefix(call, "Stop ") || strings.HasPrefix(call, "Remove ") {
					t.Fatalf("the Runner was asked: %s", call)
				}
			}
			if !listed(fr, ids[0]) {
				t.Fatalf("the Runner no longer lists %s", ids[0])
			}
		})
	}
}

// A start that holds a record removes nothing that no record names, and says
// so in the journal. The realms a, a/b and a/b/c lose the records of a and b,
// and the Runner lists a alone, as after a stop of the slices below it: no
// record and no list links a to the held c, whose volumes the Runner's
// removal of a would take.
func TestAStartThatHoldsARecordRemovesNothingThatNoRecordNames(t *testing.T) {
	fr := newFakeRunner()
	l1, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l1)
	a := newImgs(t, root, `{"name":"a"}`)
	b := newImgs(t, root, `{"name":"a/b"}`)
	c := newImgs(t, root, `{"name":"a/b/c"}`)
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	fr.forget(b)
	fr.forget(c)
	for _, id := range []string{a, b} {
		if err := os.Remove(recordFile(l1, id)); err != nil {
			t.Fatal(err)
		}
	}
	var buf lockedBuffer
	l2 := relink(t, fr, l1, logTo(&buf))
	l2.cascade.Wait()
	wantKept(t, fr, l2, c)
	for _, call := range fr.callLog() {
		if strings.HasPrefix(call, "Stop ") || strings.HasPrefix(call, "Remove ") {
			t.Fatalf("the Runner was asked: %s", call)
		}
	}
	if !listed(fr, a) {
		t.Fatalf("the Runner no longer lists %s", a)
	}
	const msg = "a record is held, so the start removes nothing that no record names"
	if lines := logLines(t, &buf, msg); len(lines) != 1 {
		t.Fatalf("the journal says %q %d times, want once", msg, len(lines))
	}
}

// The line of a start that holds a record names each realm and each task
// that the start would have removed, by its path of ids, the top-most first,
// up to its bound, and counts the rest. The Runner lists nine realms that no
// record names, a task below the first and a realm below that task.
func TestAStartThatHoldsARecordNamesWhatItDidNotRemove(t *testing.T) {
	fr := newFakeRunner()
	l1, _ := newTestLinker(t, fr, nil)
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recordFile(l1, "h0000000"), []byte(`{"id":"h0000000","parent":"p0000000","name":"n","no_run":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var want []any
	for i := range 9 {
		id := fmt.Sprintf("s%07d", i)
		fr.set(id, runAnswer{run: runner.Task{ID: id, State: runner.StateOpen}})
		want = append(want, "/"+id)
	}
	fr.set("t0000000", runAnswer{run: runner.Task{ID: "t0000000", Parent: "s0000000", State: runner.StateRunning}})
	fr.set("u0000000", runAnswer{run: runner.Task{ID: "u0000000", Parent: "t0000000", State: runner.StateOpen}})
	want = append(want, "/s0000000/t0000000")
	var buf lockedBuffer
	l2 := relink(t, fr, l1, logTo(&buf))
	l2.cascade.Wait()
	lines := logLines(t, &buf, "a record is held, so the start removes nothing that no record names")
	if len(lines) != 1 {
		t.Fatalf("the journal has %d lines of the hold, want one", len(lines))
	}
	if got := lines[0]["strays"]; !reflect.DeepEqual(got, want) || lines[0]["rest"] != 1.0 {
		t.Fatalf("the line names %v and counts %v more, want %v and 1", got, lines[0]["rest"], want)
	}
	for _, call := range fr.callLog() {
		if strings.HasPrefix(call, "Stop ") || strings.HasPrefix(call, "Remove ") {
			t.Fatalf("the Runner was asked: %s", call)
		}
	}
}

// A new id is not the id of a realm above a held record, which has no record
// of its own: a new realm of that id would take the held realm below it at
// the next start, with the volumes that it owns.
func TestANewIDIsNotTheIDAboveAHeldRecord(t *testing.T) {
	fr := newFakeRunner()
	l1, dir := newTestLinker(t, fr, drawFrom("a1000000", "b1000000", "c1000000", "d1000000"))
	ids := chain(t, l1, dir)
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	reboot(t, fr, dir)
	if err := os.Remove(recordFile(l1, ids[0])); err != nil {
		t.Fatal(err)
	}
	l2 := relink(t, fr, l1, drawFrom(ids[0], "e1000000"))
	if id := newImgs(t, rootCaller(l2), `{"name":"chain"}`); id == ids[0] {
		t.Fatalf("the new realm has the id %s, which the held record %s names as its realm above", id, ids[1])
	}
}

// No call is served before the start knows each id that a held record names
// above it: a New in that gap could draw such an id. A watcher, which a task
// of the first realm that the restore reaches starts, waits for the end of
// the restore, and then asks whether the id is reserved. Many held records
// widen the gap that the start would leave.
func TestNoCallIsServedBeforeTheIDsAboveTheHeldRecordsAreKnown(t *testing.T) {
	fr := newFakeRunner()
	l1, _ := newTestLinker(t, fr, nil)
	x := newImgs(t, rootCaller(l1), `{"name":"x"}`)
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	for i := range 2000 {
		rec := fmt.Sprintf(`{"id":"h%07d","parent":"p%07d","name":"n","no_run":true}`, i, i)
		if err := os.WriteFile(recordFile(l1, fmt.Sprintf("h%07d", i)), []byte(rec), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	reserved := make(chan bool, 1)
	relink(t, fr, l1, afterRestoreOf(&x, func(l *Linker) {
		go func() {
			for {
				l.mu.Lock()
				if !l.restoring {
					reserved <- l.above["p0001999"]
					l.mu.Unlock()
					return
				}
				l.mu.Unlock()
			}
		}()
	}))
	if !<-reserved {
		t.Fatal("the restore served calls before it reserved the id above a held record")
	}
}

// A record whose realm above has no record is held: its realm is not made
// again, and nothing of it is stopped or removed.
func TestARecordWhoseRealmAboveIsGoneIsHeld(t *testing.T) {
	fr := newFakeRunner()
	l1, dir := newTestLinker(t, fr, nil)
	ids := chain(t, l1, dir)
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	reboot(t, fr, dir)
	if err := os.Remove(recordFile(l1, ids[0])); err != nil {
		t.Fatal(err)
	}
	l2 := relink(t, fr, l1, nil)
	l2.cascade.Wait()
	wantKept(t, fr, l2, ids[1:]...)
	if m := fr.made(); len(m) != 0 {
		t.Fatalf("the Runner made %+v", m)
	}
}

func TestARestartEndsATaskThatEndedAndLogsItsStatus(t *testing.T) {
	fr := newFakeRunner()
	l1, dir := newTestLinker(t, fr, nil)
	failed := startTask(t, rootCaller(l1), "")
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	endRun(fr, failed, "failed", ptr(3))

	var log lockedBuffer
	l2 := relink(t, fr, l1, logTo(&log))
	l2.cascade.Wait()

	wantClosed(t, dir, failed)
	if got := fr.stopped(); len(got) != 0 {
		t.Fatalf("the Runner stopped %v", got)
	}
	lines := linesOf(t, &log, "task restored", failed)
	if len(lines) != 1 || lines[0]["ended"] != true || lines[0]["state"] != "failed" {
		t.Fatalf("the lines are %v, want one with ended and state failed", lines)
	}
}

// A stop that the Runner did not land is tried again after a restart: the
// task's record says that it ended, and the Runner still runs it.
func TestAStopThatDidNotLandIsTriedAgainAfterARestart(t *testing.T) {
	fr := newFakeRunner()
	l1, dir := newTestLinker(t, fr, quickRetries)
	id := startTask(t, rootCaller(l1), "")
	setStopErr(fr, errDown)
	if out := callOK(t, rootCaller(l1), taskSvc+"/Stop", `{"task":"`+id+`"}`); out["done"] != false {
		t.Fatalf("Stop answered %v", out)
	}
	wantClosed(t, dir, id)
	if m := readRecordMap(t, l1, id); m["ended"] != true {
		t.Fatalf("the record is %v; it must say that the task ended", m)
	}
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	setStopErr(fr, nil)
	l2 := relink(t, fr, l1, nil)
	l2.cascade.Wait()
	if shown := callOK(t, rootCaller(l2), taskSvc+"/Show", `{"task":"`+id+`"}`); shown["state"] != runner.StateStopped {
		t.Fatalf("the task shows %v", shown)
	}
	// The realm alone counts toward the cap after the stop landed.
	l2.mu.Lock()
	live := l2.liveCountLocked()
	l2.mu.Unlock()
	if live != 1 {
		t.Fatalf("%d count toward the cap after the stop landed, want the realm alone", live)
	}
}

// setParent makes the Runner list id below parent, or below the root for "".
func setParent(fr *fakeRunner, id, parent string) {
	fr.mu.Lock()
	defer fr.mu.Unlock()
	a := fr.runs[id]
	a.run.Parent = parent
	fr.runs[id] = a
}

// disputed runs the tasks M and X for the host, and has M make N, a realm or a
// task, with a task below it. The Runner then lists N below parent: X for
// "x", the root for "".
func disputed(t *testing.T, fr *fakeRunner, l *Linker, dir string, realm bool, parent string) (m, x, n, below string) {
	t.Helper()
	root := rootCaller(l)
	m = startTask(t, root, spawning)
	x = startTask(t, root, spawning)
	cm := socketCaller(socketOf(dir, m))
	if realm {
		n = newWordsBelow(t, cm, `{"name":"n","bind":`+spawning+`}`, "img", "img2")
		below = spawnIn(t, cm, `{"realm":"n","image":"img"}`)
	} else {
		n = spawnIn(t, cm, `{"image":"img"}`)
		below = spawnIn(t, socketCaller(socketOf(dir, n)), `{"image":"img"}`)
	}
	if parent == "x" {
		parent = x
	}
	setParent(fr, n, parent)
	return m, x, n, below
}

// wantHeld fails t unless n is not served, nothing of it was stopped, and its
// record stays as it was, with no intent to close. below is held with it at a
// start, and else goes with a removal of its own.
func wantHeld(t *testing.T, fr *fakeRunner, l *Linker, dir, n, below string, start bool) {
	t.Helper()
	l.mu.Lock()
	_, live := l.realms[n]
	l.mu.Unlock()
	if live {
		t.Fatalf("%s is live", n)
	}
	wantClosed(t, dir, n)
	wantClosed(t, dir, below)
	if start {
		wantKept(t, fr, l, n, below)
		return
	}
	if got := fr.stopped(); !slices.Equal(got, []string{below}) {
		t.Fatalf("the Runner stopped %v, want [%s] alone", got, below)
	}
	if rec := readRecordMap(t, l, n); rec["closing"] != nil {
		t.Fatalf("the record of %s is %v, want no intent to close", n, rec)
	}
	if _, err := os.Stat(recordFile(l, below)); !os.IsNotExist(err) {
		t.Fatalf("the record of %s is still there: %v", below, err)
	}
}

// A record and the Runner that differ on the parent of a realm or a task hold
// it at a restore: it is not served, and nothing of it is stopped, because the
// Linker cannot prove that the Runner's is the record's. Its record stays, so
// the next start holds it again. What is below it by the records is held with
// it.
func TestARestoreHoldsWhatTheRecordAndTheRunnerPlaceApart(t *testing.T) {
	for _, realm := range []bool{false, true} {
		for _, parent := range []string{"x", ""} {
			t.Run(fmt.Sprintf("realm=%v,parent=%q", realm, parent), func(t *testing.T) {
				fr := newFakeRunner()
				l1, dir := newTestLinker(t, fr, nil)
				m, x, n, below := disputed(t, fr, l1, dir, realm, parent)
				if err := l1.Close(); err != nil {
					t.Fatal(err)
				}
				l2 := relink(t, fr, l1, nil)
				l2.cascade.Wait()
				wantOpen(t, dir, m)
				wantOpen(t, dir, x)
				wantHeld(t, fr, l2, dir, n, below, true)
				if err := l2.Close(); err != nil {
					t.Fatal(err)
				}
				l3 := relink(t, fr, l1, nil)
				l3.cascade.Wait()
				wantHeld(t, fr, l3, dir, n, below, true)
			})
		}
	}
}

// The watch's reconcile does the same with a live realm or task whose parent
// the Runner gives otherwise: it closes it in the Linker, stops nothing of
// it, and leaves its record, and what is below it goes.
func TestAReconcileHoldsWhatTheRecordAndTheRunnerPlaceApart(t *testing.T) {
	for _, realm := range []bool{false, true} {
		t.Run(fmt.Sprintf("realm=%v", realm), func(t *testing.T) {
			fr := newFakeRunner()
			l, dir := newTestLinker(t, fr, nil)
			m, x, n, below := disputed(t, fr, l, dir, realm, "x")
			if err := l.reconcile(context.Background()); err != nil {
				t.Fatal(err)
			}
			l.cascade.Wait()
			wantOpen(t, dir, m)
			wantOpen(t, dir, x)
			wantHeld(t, fr, l, dir, n, below, false)
			cm := socketCaller(socketOf(dir, m))
			wantCodeOf(t, removeOf(t, cm, n), http.StatusNotFound, service.NotFound)
			wantCodeOf(t, mustCall(t, cm, "POST", taskSvc+"/Stop", `{"task":"`+n+`"}`), http.StatusNotFound, service.NotFound)
		})
	}
}

// afterRestoreOf runs f once, after the restore of the realm or the task whose
// id *id holds, and before the restore of what is below it.
func afterRestoreOf(id *string, f func(l *Linker)) func(*Config) {
	return func(c *Config) {
		c.restored = func(l *Linker, restored string) {
			if restored == *id {
				f(l)
			}
		}
	}
}

// A realm or a task is served as soon as it is restored, and the restore goes
// on with what is below it. No call acts in that gap (see
// TestACallBeforeTheRestoreIsWholeAnswersUnavailableAndRemovesNothing), but
// an end or a removal that the Linker makes itself must still reach what is
// below it that the restore has not reached yet: none of it may be served
// below a parent that goes or that ended, and none may stay in the Linker
// below a parent that goes.
func TestARemovalOrAnEndBetweenTwoRestoresReachesWhatIsBelow(t *testing.T) {
	for _, c := range []struct {
		name string
		// build makes what is restored and returns the parent that the hook
		// acts on and one below it.
		build func(t *testing.T, fr *fakeRunner, l *Linker, dir string) (parent, below string)
		// act removes or ends parent in the hook.
		act func(t *testing.T, fr *fakeRunner, l *Linker, dir, parent string)
		// ended says that below stays, ended, and is not removed.
		ended bool
	}{{
		name: "a task ends before the restore of the task that it ran",
		build: func(t *testing.T, fr *fakeRunner, l *Linker, dir string) (string, string) {
			p := startTask(t, rootCaller(l), spawning)
			return p, spawnIn(t, socketCaller(socketOf(dir, p)), `{"image":"img"}`)
		},
		act: func(t *testing.T, fr *fakeRunner, l *Linker, dir, parent string) {
			endRun(fr, parent, "exited", ptr(0))
			l.ended(runner.Event{ID: parent, State: "exited"})
		},
		ended: true,
	}, {
		name: "a reconcile finds a realm gone, and not made again, before the restore of its task",
		build: func(t *testing.T, fr *fakeRunner, l *Linker, dir string) (string, string) {
			ids := chain(t, l, dir)
			return ids[2], ids[3]
		},
		act: func(t *testing.T, fr *fakeRunner, l *Linker, dir, parent string) {
			fr.lose(parent)
			if err := l.reconcile(t.Context()); err != nil {
				t.Error(err)
			}
		},
	}, {
		name: "a reconcile holds a realm whose parent the Runner disputes before the restore of its task",
		build: func(t *testing.T, fr *fakeRunner, l *Linker, dir string) (string, string) {
			ids := chain(t, l, dir)
			return ids[2], ids[3]
		},
		act: func(t *testing.T, fr *fakeRunner, l *Linker, dir, parent string) {
			setParent(fr, parent, "zzzzzzzz")
			if err := l.reconcile(t.Context()); err != nil {
				t.Error(err)
			}
		},
	}} {
		t.Run(c.name, func(t *testing.T) {
			fr := newFakeRunner()
			l1, dir := newTestLinker(t, fr, quickRetries)
			parent, below := c.build(t, fr, l1, dir)
			if err := l1.Close(); err != nil {
				t.Fatal(err)
			}
			var log lockedBuffer
			acted := false
			l2 := relink(t, fr, l1, func(cfg *Config) {
				quickRetries(cfg)
				logTo(&log)(cfg)
				afterRestoreOf(&parent, func(l *Linker) {
					acted = true
					c.act(t, fr, l, dir, parent)
				})(cfg)
			})
			if !acted {
				t.Fatalf("%s was not restored, so the hook never ran", parent)
			}
			l2.cascade.Wait()
			wantClosed(t, dir, below)
			for _, line := range logLines(t, &log, "task restored") {
				if line["realm"] == below && line["ended"] != true {
					t.Errorf("%s was restored, and served, below %s: %v", below, parent, line)
				}
			}
			for _, line := range logLines(t, &log, "realm restored") {
				if line["realm"] == below {
					t.Errorf("%s was restored below %s: %v", below, parent, line)
				}
			}
			l2.mu.Lock()
			d, held := l2.realms[below]
			l2.mu.Unlock()
			if c.ended {
				if !held || !d.ended {
					t.Errorf("the Linker does not hold %s as ended below %s, which ended", below, parent)
				}
				if st := fr.runs[below].run.State; st == runner.StateRunning {
					t.Errorf("the task %s still runs", below)
				}
				return
			}
			if held {
				t.Errorf("the Linker holds %s, whose parent %s went", below, parent)
			}
			if listed(fr, below) {
				t.Errorf("%s was not removed in the Runner", below)
			}
			if _, err := os.Lstat(recordFile(l2, below)); !os.IsNotExist(err) {
				t.Errorf("the record of %s is still there: %v", below, err)
			}
		})
	}
}

// drawFrom makes the Linker draw the ids of ids in turn, so that a test
// chooses the order in which the restore reaches them: by id, below each
// parent.
func drawFrom(ids ...string) func(*Config) {
	var mu sync.Mutex
	return func(c *Config) {
		c.drawID = func() string {
			mu.Lock()
			defer mu.Unlock()
			id := ids[0]
			ids = ids[1:]
			return id
		}
	}
}

// A task is served as soon as it is restored, before the realms and the tasks
// that the restore reaches after it. Until the restore is whole, every call of
// the system's services answers unavailable, so that no call reads a part of
// the realms or acts on it. A New of the name of a realm that the restore has
// not reached yet would otherwise make a second realm of that name, and the
// restore would then remove the first, with its tasks.
func TestACallBeforeTheRestoreIsWholeAnswersUnavailableAndRemovesNothing(t *testing.T) {
	fr := newFakeRunner()
	l1, dir := newTestLinker(t, fr, drawFrom("a1000000", "b1000000", "c1000000", "d1000000"))
	// The task b1000000 in the realm chain made chain/below, c1000000, and
	// runs d1000000 in it. The restore reaches b1000000 before c1000000.
	ids := chain(t, l1, dir)
	tk, below, inBelow := ids[1], ids[2], ids[3]
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	answers := map[string]answer{}
	l2 := relink(t, fr, l1, func(cfg *Config) {
		drawFrom("e1000000")(cfg)
		afterRestoreOf(&tk, func(l *Linker) {
			c := socketCaller(socketOf(dir, tk))
			answers["New"] = mustCall(t, c, "POST", realmSvc+"/New", `{"name":"below"}`)
			answers["realm List"] = mustCall(t, c, "POST", realmSvc+"/List", `{}`)
			answers["task Show"] = mustCall(t, c, "POST", taskSvc+"/Show", `{"task":"`+inBelow+`"}`)
		})(cfg)
	})
	if len(answers) == 0 {
		t.Fatal("the hook never ran")
	}
	for name, a := range answers {
		t.Run(name, func(t *testing.T) { wantCodeOf(t, a, http.StatusServiceUnavailable, service.Unavailable) })
	}
	l2.cascade.Wait()
	c := socketCaller(socketOf(dir, tk))
	if got := callOK(t, c, realmSvc+"/Show", `{"realm":"below"}`)["id"]; got != below {
		t.Errorf("the realm below is %v, want %s", got, below)
	}
	if got := callOK(t, c, taskSvc+"/Show", `{"task":"`+inBelow+`"}`)["state"]; got != "running" {
		t.Errorf("the task %s is %v, want running", inBelow, got)
	}
	if removed := fr.removed(); slices.Contains(removed, below) {
		t.Errorf("the Runner removed %s: %v", below, removed)
	}
}

// A new id is never the id of a task that the Linker still holds, an ended
// one included: its record would be written over.
func TestANewIDIsNotTheIDOfAnEndedTask(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, drawFrom("r1000000", "t1000000", "t1000000", "t2000000"))
	root := rootCaller(l)
	newImgs(t, root, `{"name":"x"}`)
	old := spawnIn(t, root, `{"realm":"x","image":"img"}`)
	endRun(fr, old, "exited", ptr(0))
	if err := l.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if id := spawnIn(t, root, `{"realm":"x","image":"img"}`); id == old {
		t.Fatalf("the new task has the id %s of the ended task", id)
	}
	if got := readRecordMap(t, l, old); got["ended"] != true {
		t.Fatalf("the record of the ended task %s is %v", old, got)
	}
}

// A task that ended while the Linker was down ends at the restore, and its
// realm then holds at most maxEndedInRealm ended tasks: the one that ended
// first goes.
func TestARestoreTrimsTheEndedTasksOfARealm(t *testing.T) {
	fr := newFakeRunner()
	l1, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l1)
	newImgs(t, root, `{"name":"x"}`)
	var ids []string
	for range maxEndedInRealm + 1 {
		ids = append(ids, spawnIn(t, root, `{"realm":"x","image":"img"}`))
	}
	for _, id := range ids[:maxEndedInRealm] {
		endRun(fr, id, "exited", ptr(0))
	}
	if err := l1.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	endRun(fr, ids[maxEndedInRealm], "exited", ptr(0))
	l2 := relink(t, fr, l1, nil)
	l2.cascade.Wait()
	var out struct {
		Tasks []taskOutput `json:"tasks"`
	}
	json.Unmarshal(mustCall(t, rootCaller(l2), "POST", taskSvc+"/List", `{"realm":"x"}`).body, &out)
	if len(out.Tasks) != maxEndedInRealm {
		t.Fatalf("the realm holds %d ended tasks after the restore, want %d", len(out.Tasks), maxEndedInRealm)
	}
}

// A record that an older Linker wrote holds the member answer. It restores
// whole, and the task gives no answer: Show and Wait have no member answer,
// their output schemas have no property answer, sealab.task has no endpoint
// Answer, and a call of it is not_found. A record that the restore writes
// again, because it finds the end of the task, holds no member answer.
func TestARecordThatHoldsAnAnswerRestoresAndGivesNoAnswer(t *testing.T) {
	fr := newFakeRunner()
	l1, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l1)
	ended := startTask(t, root, "")
	found := startTask(t, root, "")
	live := startTask(t, root, spawning)
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	// The record of ended says that the task ended, as the one that an older
	// Linker wrote after the end. The record of found does not.
	rec := readRecordMap(t, l1, ended)
	rec["answer"], rec["ended"], rec["ended_at"] = "x", true, time.Now().UTC().Format(time.RFC3339Nano)
	delete(rec, "word")
	writeRecordMap(t, l1, ended, rec)
	rec = readRecordMap(t, l1, found)
	rec["answer"] = "x"
	delete(rec, "word")
	writeRecordMap(t, l1, found, rec)
	endRun(fr, ended, "exited", ptr(0))
	endRun(fr, found, "exited", ptr(0))
	before, err := os.ReadFile(recordFile(l1, ended))
	if err != nil {
		t.Fatal(err)
	}

	l2 := relink(t, fr, l1, nil)
	l2.cascade.Wait()
	for _, id := range []string{ended, found} {
		body := `{"task":"` + id + `"}`
		for _, ep := range []string{"/Show", "/Wait"} {
			got := callOK(t, rootCaller(l2), taskSvc+ep, body)
			if _, ok := got["answer"]; ok || got["state"] != "exited" {
				t.Errorf("%s of %s gives %v, want the task as it ended and no member answer", ep, id, got)
			}
		}
	}
	if after, err := os.ReadFile(recordFile(l2, ended)); err != nil || string(after) != string(before) {
		t.Errorf("the record of a task that the record says ended changed: %q, %v", after, err)
	}
	if data, err := os.ReadFile(recordFile(l2, found)); err != nil || strings.Contains(string(data), "answer") {
		t.Errorf("the record that the restore wrote again holds an answer: %q, %v", data, err)
	}
	var d struct {
		Endpoints []struct {
			Name         string
			OutputSchema struct{ Properties map[string]json.RawMessage }
		}
	}
	if err := json.Unmarshal(mustCall(t, rootCaller(l2), "GET", "/"+TaskService, "").body, &d); err != nil {
		t.Fatal(err)
	}
	for _, e := range d.Endpoints {
		if e.Name == "Answer" {
			t.Errorf("sealab.task describes the endpoint Answer")
		}
		if _, ok := e.OutputSchema.Properties["answer"]; ok {
			t.Errorf("the output schema of %s has the property answer", e.Name)
		}
	}
	a := mustCall(t, socketCaller(socketOf(dir, live)), "POST", taskSvc+"/Answer", `{"answer":"x"}`)
	wantCodeOf(t, a, http.StatusNotFound, service.NotFound)
}

// A Linker that ends between the Limit of a Bind and its record leaves the
// slice with the limits of the Bind. A restore states the limits of the record
// on each realm that the Runner lists, and keeps the realm when the Runner
// refuses them or is away.
func TestARestoreStatesTheLimitsOfARealmThatTheRunnerLists(t *testing.T) {
	for _, limitErr := range []error{nil, service.Errorf(service.Unavailable, "the Runner cannot be reached")} {
		fr := newFakeRunner()
		l, _ := newTestLinker(t, fr, nil)
		root := rootCaller(l)
		dev := newNamed(t, root, `{"name":"dev","memory_max":104857600,"processes_max":100,"cpu_max":1000}`)
		sub := newNamed(t, root, `{"name":"dev/sub","cpu_max":500}`)
		fr.mu.Lock()
		fr.limitErr = limitErr
		fr.mu.Unlock()
		l2 := relink(t, fr, l, nil)
		want := []runner.LimitInput{{ID: dev, MemoryMax: 104857600, ProcessesMax: 100, CPUMax: 1000}, {ID: sub, CPUMax: 500}}
		if got := fr.limited(); !slices.Equal(got, want) {
			t.Errorf("with the Limit error %v, the Runner got %+v, want %+v", limitErr, got, want)
		}
		showOf(t, rootCaller(l2), "dev/sub")
	}
}
