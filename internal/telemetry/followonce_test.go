//go:build cgo

package telemetry

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// whole reads the answer of Follow to its end and returns the model of each
// export and the cursor of the last one. It fails the test when the answer
// has no end, or when a line comes that is neither an export nor a sign of
// life.
func (f *follower) whole() (models []string, cursor string) {
	f.t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case line, ok := <-f.lines:
			if !ok {
				return models, cursor
			}
			if len(line) == 0 {
				continue
			}
			if line["export"] == nil {
				f.t.Fatalf("a whole answer holds the line %v, want exports alone", line)
			}
			models = append(models, modelOf(f.t, line))
			cursor = line["cursor"].(string)
		case <-deadline:
			f.t.Fatalf("the answer has no end after %v", models)
		}
	}
}

// With once, the answer gives what the store holds, in the order of now, and
// ends. It ends also when there is nothing to give.
func TestFollowOnceEndsWithWhatTheStoreHolds(t *testing.T) {
	for name, c := range map[string]struct{ body, want string }{
		"empty store":     {`{"once":true}`, ""},
		"no export":       {`{"once":true,"path":"/zz"}`, ""},
		"three":           {`{"once":true}`, "one two three"},
		"last":            {`{"once":true,"last":2}`, "two three"},
		"cursor":          {`{"once":true,"cursor":"1"}`, "two three"},
		"signal and path": {`{"once":true,"path":"/ab","signals":["traces"]}`, "one two three"},
		"false":           {`{"once":false,"last":1}`, "three"},
	} {
		t.Run(name, func(t *testing.T) {
			h, _, _ := newService(t, nil)
			if name != "empty store" && name != "no export" {
				for _, m := range []string{"one", "two", "three"} {
					send(t, h, "/ab/t1", call{m, noon, 1, 1, 1, 1})
				}
			}
			f := follow(t, h, "/", c.body)
			if name == "false" {
				if got := models(t, f, 1); got != c.want {
					t.Fatalf("Follow gives %q, want %q", got, c.want)
				}
				f.none()
				select {
				case _, ok := <-f.lines:
					if !ok {
						t.Fatal("a call without once ended")
					}
				default:
				}
				return
			}
			got, _ := f.whole()
			if strings.Join(got, " ") != c.want {
				t.Fatalf("Follow %s gives %q, want %q", c.body, got, c.want)
			}
		})
	}
}

// The last cursor of a whole answer starts the next one at what came since.
func TestFollowOnceCursorContinuesAfterTheLastExport(t *testing.T) {
	h, _, _ := newService(t, nil)
	send(t, h, "/ab/t1", call{"one", noon, 1, 1, 1, 1})
	send(t, h, "/ab/t1", call{"two", noon, 1, 1, 1, 1})
	_, cursor := follow(t, h, "/", `{"once":true}`).whole()
	send(t, h, "/ab/t1", call{"three", noon, 1, 1, 1, 1})
	send(t, h, "/ab/t1", call{"four", noon, 1, 1, 1, 1})
	got, _ := follow(t, h, "/", `{"once":true,"cursor":"`+cursor+`"}`).whole()
	if strings.Join(got, " ") != "three four" {
		t.Fatalf("the second answer is %q, want three four", got)
	}
}

// A sender that never stops makes no answer go on: the answer holds what the
// store held at its start, and it may hold more.
func TestFollowOnceEndsWhileExportsKeepComing(t *testing.T) {
	h, _, _ := newService(t, nil)
	for _, m := range []string{"one", "two", "three"} {
		send(t, h, "/ab/t1", call{m, noon, 1, 1, 1, 1})
	}
	var stop atomic.Bool
	t.Cleanup(func() { stop.Store(true); betweenReads = func(int) {} })
	betweenReads = func(int) {
		if !stop.Load() {
			send(t, h, "/ab/t1", call{"more", noon, 1, 1, 1, 1})
		}
	}
	got, _ := follow(t, h, "/", `{"once":true}`).whole()
	if len(got) < 3 || strings.Join(got[:3], " ") != "one two three" {
		t.Fatalf("the answer is %q, want one two three first", got)
	}
}

// A store with more exports than one step reads is given whole.
func TestFollowOnceGivesMoreThanOneStep(t *testing.T) {
	h, _, _ := newService(t, nil)
	n := followAtOnce*2 + 5
	for i := range n {
		send(t, h, "/ab/t1", call{"m" + strconv.Itoa(i), noon, 1, 1, 1, 1})
	}
	got, _ := follow(t, h, "/", `{"once":true}`).whole()
	if len(got) != n || got[0] != "m0" || got[n-1] != "m"+strconv.Itoa(n-1) {
		t.Fatalf("the answer holds %d exports, want %d", len(got), n)
	}
}

// A call with once sends no sign of life, and holds no wait for new exports.
func TestFollowOnceWaitsForNothing(t *testing.T) {
	defer func(d time.Duration) { aliveEvery = d }(aliveEvery)
	aliveEvery = time.Millisecond
	h, _, _ := newService(t, nil)
	send(t, h, "/ab/t1", call{"one", noon, 1, 1, 1, 1})
	f := follow(t, h, "/", `{"once":true}`)
	for line := range f.lines {
		if len(line) == 0 {
			t.Fatal("a whole answer holds a sign of life")
		}
	}
}

// last and cursor stay refused with once.
func TestFollowOnceRefusesLastWithCursor(t *testing.T) {
	h, _, _ := newService(t, nil)
	for _, body := range []string{`{"once":true,"last":3,"cursor":"0"}`, `{"once":"yes"}`} {
		if w := servicetest.Serve(h, "/ab", "POST", "/"+readName+"/Follow", body); w.Code != http.StatusBadRequest {
			t.Errorf("Follow %s is not refused", body)
		}
	}
}

// The end of an answer with once says that the reader has everything, so a
// stop of the service that cuts the answer must not look like that end. A
// stop also sets a deadline on the writes, which breaks most such answers
// first; the recorder here takes no deadline, so the handler alone must do it.
func TestAStopCutsAnAnswerWithOnce(t *testing.T) {
	f := newFixture(t, nil)
	for i := range followAtOnce + 5 {
		send(t, f.h, "/ab/t1", call{"m" + strconv.Itoa(i), noon, 1, 1, 1, 1})
	}
	t.Cleanup(func() { betweenReads = func(int) {} })
	betweenReads = func(i int) {
		if i == followAtOnce-1 {
			f.s.EndFollows()
		}
	}
	w := httptest.NewRecorder()
	defer func() {
		if r := recover(); r != http.ErrAbortHandler {
			t.Fatalf("the handler ends with %v after %d of %d exports, want http.ErrAbortHandler", r, strings.Count(w.Body.String(), "\n"), followAtOnce+5)
		}
	}()
	f.h.ServeHTTP(w, servicetest.NewRequest("/", "POST", "/"+readName+"/Follow", `{"once":true}`))
}
