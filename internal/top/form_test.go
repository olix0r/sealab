package top

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// workView returns a view that has read one list of tasks of the realm
// "team", each of them with the label and the state given, in the order
// given.
func workView(t *testing.T, tasks ...task) *view {
	t.Helper()
	v := newTestView(t)
	v.update(&snapshot{at: time.Now(), realms: []realm{{ID: "rrrr0001", Name: "team"}, {ID: "rrrr0002", Name: "team/sub"}}, tasks: tasks}, nil)
	return v
}

// The names of the work hold realms, labels and a count, and no id: the same
// work has the same names in another process, in another order, under a
// filter, and with lines hidden.
func TestTheWorkIsNamedByRealmsAndLabelsAndNoId(t *testing.T) {
	a := workView(t,
		task{ID: "tttt0001", Realm: "team", Label: "build", State: "running"},
		task{ID: "tttt0002", Realm: "team/sub", Label: "test", State: "running"},
		task{ID: "tttt0003", Realm: "team", Label: "build", State: "running"},
		task{ID: "tttt0004", Realm: "team", Label: "old", State: "exited"},
	)
	want := a.work()
	if len(want) != 3 {
		t.Fatalf("the work has %d names, want 3 (the task that ended is no work): %q", len(want), want)
	}
	for _, n := range want {
		if n == "" || strings.Contains(n, "tttt") || strings.Contains(n, "rrrr") {
			t.Errorf("the name %q holds an id", n)
		}
	}
	b := workView(t,
		task{ID: "zzzz9999", Realm: "team", Label: "old", State: "exited"},
		task{ID: "yyyy8888", Realm: "team", Label: "build", State: "running"},
		task{ID: "xxxx7777", Realm: "team/sub", Label: "test", State: "running"},
		task{ID: "wwww6666", Realm: "team", Label: "build", State: "running"},
	)
	got := b.work()
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("other ids and another order give %q, want %q", got, want)
	}
	// The filter and the folds hide lines, and the work stays.
	b.filterOn = "test"
	b.fillTree()
	b.folded = map[string]bool{"realm team": true}
	b.fillTree()
	again := b.work()
	slices.Sort(again)
	if !slices.Equal(again, want) {
		t.Errorf("a filter and a fold give %q, want %q", again, want)
	}
	// Two tasks of one name differ by the count, and one task has none.
	if len(want) != len(slices.Compact(slices.Clone(want))) {
		t.Errorf("two tasks of one name have one name: %q", want)
	}
}

// symmetric says that g is the same under the 8 mirrorings of the square
// around the centre of the chamber.
func symmetric(g grid) bool {
	for y := range g {
		for x := range g[y] {
			dx, dy := x-lifeX, y-lifeY
			for _, p := range [][2]int{{-dx, dy}, {dx, -dy}, {dy, dx}} {
				i, j := lifeX+p[0], lifeY+p[1]
				if i >= 0 && i < dots && j >= 0 && j < dots && g[j][i] != g[y][x] {
					return false
				}
			}
		}
	}
	return true
}

// Each form that the search finds is symmetric, rests or cycles by the
// rules, stays clear of the edge of the chamber in each generation, and has
// cells enough to read as a mark. The seed blooms into it.
func TestEachFormIsSymmetricAndComesToRest(t *testing.T) {
	found := 0
	for i := range 40 {
		names := []string{fmt.Sprintf("team/task work-%d#1", i), fmt.Sprintf("team/sub/task work-%d", i*7)}
		seed, form := pick(names)
		if form == pulsar {
			continue
		}
		found++
		if !symmetric(seed) || !symmetric(form) {
			t.Errorf("names %q: seed or form is not symmetric", names)
		}
		if n := population(form); n < formCells {
			t.Errorf("names %q: the form has %d cells, want %d", names, n, formCells)
		}
		g, n := seed, 0
		for ; g != form && n < 200; n++ {
			if !clearOfEdge(g) {
				t.Errorf("names %q: generation %d touches the edge", names, n)
			}
			g = bloom(g)
		}
		if g != form || n < formBloomMin {
			t.Errorf("names %q: the seed reaches the form after %d generations: %v", names, n, g == form)
		}
		// The form cycles with a short period.
		p, c := 0, form
		for c = bloom(c); c != form && p < 16; p++ {
			c = bloom(c)
		}
		if c != form {
			t.Errorf("names %q: the form has no short cycle", names)
		}
	}
	if found < 30 {
		t.Errorf("the search found a form for %d of 40 works, want 30", found)
	}
}

// The form of a work is the same for the names in any order, and two works
// differ in their forms.
func TestTheFormOfAWorkIsTheSameInAnyOrderAndWorksDiffer(t *testing.T) {
	_, a := pick([]string{"x/task a", "y/task b", "z/task c"})
	_, b := pick([]string{"z/task c", "x/task a", "y/task b"})
	if a != b {
		t.Errorf("the order of the names changes the form")
	}
	forms := map[grid]bool{}
	for i := range 20 {
		_, f := pick([]string{fmt.Sprintf("team/task w%d", i)})
		forms[f] = true
	}
	if len(forms) < 10 {
		t.Errorf("20 works have %d forms, want at least 10", len(forms))
	}
}

// With no work the form is the pulsar, and a search that finds none gives
// the pulsar too.
func TestWithNoWorkOrNoFormTheFormIsThePulsar(t *testing.T) {
	if s, f := pick(nil); s != pulsar || f != pulsar {
		t.Errorf("no work gives a form that is not the pulsar")
	}
	tries := formTries
	t.Cleanup(func() { formTries = tries })
	formTries = 0
	if s, f := pick([]string{"team/task a"}); s != pulsar || f != pulsar {
		t.Errorf("a search with no tries gives a form that is not the pulsar")
	}
	v := workView(t, task{ID: "tttt0001", Realm: "team", Label: "a", State: "exited"})
	if v.logo.form != pulsar || v.logo.live != pulsar {
		t.Errorf("a list with no running task gives a form that is not the pulsar")
	}
}

// play steps the mark by hand until the clock would stop, and returns the
// frames that it took.
func play(l *logo, now time.Time) (time.Time, int) {
	for f := 0; f < 600; f++ {
		now = now.Add(frameEvery)
		if l.step(now) == 0 {
			return now, f
		}
		if l.phase == rests && !l.running {
			return now, f
		}
	}
	return now, 600
}

// The first list sets the form with no bloom. A task that starts or ends
// blooms the chamber once, with the Linker quiet, and it settles to the new
// form.
func TestATaskThatStartsOrEndsBloomsTheChamberToTheNewForm(t *testing.T) {
	v := workView(t, task{ID: "tttt0001", Realm: "team", Label: "a", State: "running"})
	l := v.logo
	if l.phase != rests || l.live == pulsar || l.live != l.form {
		t.Fatalf("the first list gives phase %d, live pulsar %v, rest %v; want a form at rest", l.phase, l.live == pulsar, l.live == l.form)
	}
	first := l.live
	snap := func(tasks ...task) *snapshot {
		return &snapshot{at: time.Now(), realms: []realm{{ID: "rrrr0001", Name: "team"}}, tasks: tasks}
	}
	// The same list again changes nothing.
	v.update(snap(task{ID: "tttt0001", Realm: "team", Label: "a", State: "running"}), nil)
	if l.phase != rests || l.live != first {
		t.Errorf("a list of the same work blooms")
	}
	now := time.Unix(100, 0)
	v.update(snap(task{ID: "tttt0001", Realm: "team", Label: "a", State: "running"}, task{ID: "tttt0002", Realm: "team", Label: "b", State: "running"}), nil)
	if l.phase != blooms {
		t.Fatalf("a task that starts gives the phase %d, want %d", l.phase, blooms)
	}
	if !time.Now().After(l.until) {
		t.Fatalf("the Linker is not quiet")
	}
	bloomed := map[grid]bool{}
	for range 600 {
		now = now.Add(frameEvery)
		d := l.step(now)
		bloomed[l.live] = true
		if l.phase == rests {
			break
		}
		if d != frameEvery {
			t.Fatalf("a frame lasts %v", d)
		}
	}
	_, want := pick(v.work())
	if l.phase != rests || l.live != want || want == first || want == pulsar {
		t.Errorf("after a task starts the mark is at phase %d, at the form of the work: %v", l.phase, l.live == want)
	}
	if len(bloomed) < formBloomMin {
		t.Errorf("the bloom showed %d pictures", len(bloomed))
	}
	// The last task ends: the chamber blooms to the pulsar.
	v.update(snap(task{ID: "tttt0001", Realm: "team", Label: "a", State: "exited"}, task{ID: "tttt0002", Realm: "team", Label: "b", State: "exited"}), nil)
	if l.phase != blooms {
		t.Fatalf("the end of the last task gives the phase %d, want %d", l.phase, blooms)
	}
	play(l, now)
	if l.phase != rests || l.live != pulsar {
		t.Errorf("after the last task ends the mark is at phase %d, at the pulsar: %v", l.phase, l.live == pulsar)
	}
}

// A form that settles early blooms once too: each of many works gets one new
// task with the Linker quiet, and the seed of its form shows once.
func TestAQuietBloomPlaysOnce(t *testing.T) {
	for w := range 300 {
		l := &logo{live: pulsar, form: pulsar, want: pulsar, seed: -1}
		l.wantSeed, l.want = pick([]string{fmt.Sprintf("w%d", w)})
		if l.want == pulsar {
			continue
		}
		l.phase, l.running = blooms, true
		now, seeds := time.Unix(100, 0), 0
		for f := 0; f < 600 && l.phase == blooms; f++ {
			now = now.Add(frameEvery)
			l.step(now)
			if l.live == l.wantSeed {
				seeds++
			}
		}
		if seeds != 1 || l.phase == blooms || l.live != l.want {
			t.Errorf("work w%d: its seed showed %d times, phase %d, at its form: %v", w, seeds, l.phase, l.live == l.want)
		}
	}
}

// When the work changes at any frame of a bloom and of the pulse after it, the
// newest work has the last word.
func TestTheNewestWorkHasTheLastWord(t *testing.T) {
	for during := range 150 {
		v := workView(t, task{ID: "tttt0001", Realm: "team", Label: "a", State: "running"})
		l := v.logo
		// The tether has a length, as a draw gives it: the pulse takes frames.
		l.height = 30
		now := time.Unix(100, 0)
		snap := func(label string) *snapshot {
			return &snapshot{at: time.Now(), realms: []realm{{ID: "rrrr0001", Name: "team"}}, tasks: []task{{ID: "tttt0001", Realm: "team", Label: label, State: "running"}}}
		}
		v.update(snap("b"), nil)
		for range during {
			now = now.Add(frameEvery)
			l.step(now)
		}
		pulsing := l.phase == goesOut
		v.update(snap("c"), nil)
		_, newest := pick(v.work())
		for f := 0; f < 800; f++ {
			now = now.Add(frameEvery)
			l.step(now)
			if !pulsing && l.phase == goesOut && l.form != newest {
				t.Errorf("after %d frames the pulse goes up before the form of the newest work", during)
			}
			if l.phase == rests && f > 3 {
				// The blink of a running task lets the clock go on.
				break
			}
		}
		_, want := pick(v.work())
		if l.phase != rests || l.live != want {
			t.Errorf("after %d frames of the first bloom the mark ends at phase %d, at the form of the newest work: %v", during, l.phase, l.live == want)
		}
	}
}

// While the Linker is busy, the blooms settle to the form of the work.
func TestABusyLinkerBloomsToTheFormOfTheWork(t *testing.T) {
	v := workView(t, task{ID: "tttt0001", Realm: "team", Label: "a", State: "running"})
	l := v.logo
	form := l.live
	now := time.Unix(100, 0)
	l.poke(now)
	blooms := 0
	was := form
	for range 1500 {
		now = now.Add(frameEvery)
		l.poke(now)
		l.step(now)
		if l.live != was && was == form {
			blooms++
		}
		was = l.live
		if blooms == 3 && l.live == form {
			break
		}
	}
	if blooms < 3 {
		t.Fatalf("a busy Linker made %d blooms", blooms)
	}
	for range 400 {
		now = now.Add(frameEvery)
		if l.step(now) == 0 || l.phase == rests {
			break
		}
	}
	if l.live != form || l.form != form {
		t.Errorf("the busy blooms end away from the form of the work")
	}
}
