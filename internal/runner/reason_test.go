package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/service"
	"tangled.org/olix0r.net/sealab/internal/service/servicetest"
)

// stopLags is a manager whose Stop ends the task's unit in systemd's listing,
// lets a Get see it, and unloads the units, while the signal of the end
// reaches the log only after the Remove has returned and has removed the
// mark: the log's signals lag behind systemd.
type stopLags struct {
	*fakeManager
	during func()
}

func (s *stopLags) Stop(ctx context.Context, stem string) error {
	for name, u := range s.units {
		if strings.HasSuffix(name, serviceSuffix) && (name == stem+serviceSuffix || strings.HasPrefix(name, stem+"-")) {
			u.Active, u.ExitCode = "failed", code(137)
			s.units[name] = u
		}
	}
	s.during()
	return s.fakeManager.Stop(ctx, stem)
}

func TestAnEndThatTheLogAppliesAfterTheRemoveHasTheReasonThatGetGave(t *testing.T) {
	r, _, f, out := outputRunner(t, 0)
	f.add("/t", "sealab realm with no task", "")
	f.add("/t/a", "sealab task", "active")
	runs(r, "/t/a")
	h := service.Handler(r.Services()...)
	from := waitAs(t, h, "/", WaitInput{})
	var during Task
	r.Manager = &stopLags{f, func() { call(t, h, "/"+ReadService+"/Get", `{"id":"a"}`, &during) }}
	h = service.Handler(r.Services()...)
	call(t, h, "/sealab.runner.Write/Remove", `{"id":"t"}`, &struct{}{})
	if _, err := os.Lstat(filepath.Join(out, "a"+stoppedSuffix)); !os.IsNotExist(err) {
		t.Fatalf("the mark outlives the Remove: %v", err)
	}
	ends(r, "/t/a", cldExited, 137, "failed")
	got := waitAs(t, h, "/", WaitInput{Cursor: from.Cursor})
	if during.Reason != ReasonStopped || during.State != StateStopped || reasonOfEnd(t, got.Events, "a") != ReasonStopped {
		t.Fatalf("Get during the stop gives %q, and the event %s", during.Reason, showEvents(got.Events))
	}
}

// A Stop that systemd did not take leaves no mark, so a later end by itself is
// self, in the event and in Get.
func TestAStopThatSystemdRefusesLeavesNoMark(t *testing.T) {
	r, _, f, out := outputRunner(t, 0)
	f.add("/a", "sealab task", "active")
	runs(r, "/a")
	r.Manager = &stopHook{fakeManager: f, err: fmt.Errorf("%w: the bus said no", ErrNotStopped)}
	h := service.Handler(r.Services()...)
	from := waitAs(t, h, "/", WaitInput{})
	w := call(t, h, "/sealab.runner.Write/Stop", `{"id":"a"}`, nil)
	if w.Code == http.StatusOK {
		t.Fatalf("a refused Stop answered %d", w.Code)
	}
	if _, err := os.Lstat(filepath.Join(out, "a"+stoppedSuffix)); !os.IsNotExist(err) {
		t.Fatalf("the mark of a refused stop is there: %v", err)
	}
	ends(r, "/a", cldExited, 3, "failed")
	f.units["sealab-realm-a.service"] = Unit{Name: "sealab-realm-a.service", Description: "sealab task", Active: "failed", ExitCode: code(3)}
	got := waitAs(t, h, "/", WaitInput{Cursor: from.Cursor})
	var task Task
	call(t, h, "/"+ReadService+"/Get", `{"id":"a"}`, &task)
	if reasonOfEnd(t, got.Events, "a") != ReasonSelf || task.Reason != ReasonSelf {
		t.Fatalf("the event %s, and Get %q", showEvents(got.Events), task.Reason)
	}
}

// A stop whose outcome is not known keeps its marks: the stop may land.
func TestAStopWithAnUnknownOutcomeKeepsItsMarks(t *testing.T) {
	r, _, f, out := outputRunner(t, 0)
	f.add("/a", "sealab task", "active")
	runs(r, "/a")
	r.Manager = &stopHook{fakeManager: f, err: context.DeadlineExceeded}
	h := service.Handler(r.Services()...)
	if stopTask(t, h, "/", "a") {
		t.Fatal("a stop whose outcome is not known is done")
	}
	if _, err := os.Lstat(filepath.Join(out, "a"+stoppedSuffix)); err != nil {
		t.Fatalf("the mark of a stop that may land is gone: %v", err)
	}
}

// A Get that gave self for a task whose end the log had not yet applied fixes
// the reason: a Stop that begins after it does not mark the task, so that a
// Runner after a restart gives self too, and the event gives self.
func TestAReasonThatGetGaveIsTheReasonOfTheEvent(t *testing.T) {
	r, h, f, out := outputRunner(t, 0)
	f.add("/a", "sealab task", "active")
	runs(r, "/a")
	from := waitAs(t, h, "/", WaitInput{})
	// systemd lists the end; its signal has not reached the log.
	f.units["sealab-realm-a.service"] = Unit{Name: "sealab-realm-a.service", Description: "sealab task", Active: "failed", ExitCode: code(3)}
	var task Task
	call(t, h, "/"+ReadService+"/Get", `{"id":"a"}`, &task)
	// A Stop whose listing came before the end.
	rm := &realm{path: mustRealmPath(t, "/a"), slice: &Unit{Active: "active"}, service: &Unit{Active: "active"}}
	r.markStopped([]*realm{rm})
	if _, err := os.Lstat(filepath.Join(out, "a"+stoppedSuffix)); !os.IsNotExist(err) {
		t.Fatalf("a task whose reason Get gave is marked: %v", err)
	}
	ends(r, "/a", cldExited, 3, "failed")
	got := waitAs(t, h, "/", WaitInput{Cursor: from.Cursor})
	if task.Reason != ReasonSelf || reasonOfEnd(t, got.Events, "a") != ReasonSelf {
		t.Fatalf("Get gives %q, and the event %s", task.Reason, showEvents(got.Events))
	}
}

// guarded makes a fakeManager safe for calls from several goroutines.
type guarded struct {
	mu sync.Mutex
	*fakeManager
}

func (g *guarded) List(ctx context.Context, patterns ...string) ([]Unit, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.fakeManager.List(ctx, patterns...)
}

func (g *guarded) set(name string, u Unit) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.units[name] = u
}

// A stop, an end by itself and a Get race, and a Remove removes the mark
// before the log applies the end. Whichever decides first, the event and every
// Get that gave a reason agree, every time.
func TestTheRaceOfAStopAnEndAndAGetGivesOneReasonEverywhere(t *testing.T) {
	seen := map[string]int{}
	for i := range 200 {
		r, _, f, _ := outputRunner(t, 0)
		f.add("/a", "sealab task", "active")
		g := &guarded{fakeManager: f}
		r.Manager = g
		h := service.Handler(r.Services()...)
		runs(r, "/a")
		from := waitAs(t, h, "/", WaitInput{})
		rm := &realm{path: mustRealmPath(t, "/a"), slice: &Unit{Active: "active"}, service: &Unit{Active: "active"}}
		var wg sync.WaitGroup
		var gets [2]string
		wg.Add(3)
		go func() {
			defer wg.Done()
			r.markStopped([]*realm{rm})
		}()
		go func() {
			defer wg.Done()
			g.set("sealab-realm-a.service", Unit{Name: "sealab-realm-a.service", Description: "sealab task", Active: "failed", ExitCode: code(3)})
			for k := range gets {
				w := servicetest.Serve(h, "/", "POST", "/"+ReadService+"/Get", `{"id":"a"}`)
				var task Task
				if w.Code == http.StatusOK {
					json.Unmarshal(w.Body.Bytes(), &task)
				}
				gets[k] = task.Reason
			}
		}()
		go func() {
			defer wg.Done()
			// A Remove removes the mark, at any moment.
			r.outputs().remove("a")
		}()
		wg.Wait()
		ends(r, "/a", cldExited, 3, "failed")
		got := waitAs(t, h, "/", WaitInput{Cursor: from.Cursor})
		ev := reasonOfEnd(t, got.Events, "a")
		for _, reason := range gets {
			if reason != "" && reason != ev {
				t.Fatalf("try %d: Get gives %q, and the event %q", i, reason, ev)
			}
		}
		seen[ev]++
	}
	t.Logf("reasons in 200 races: %v", seen)
}
