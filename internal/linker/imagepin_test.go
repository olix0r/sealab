package linker

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// started gives the image and the id of the config of the last start of fr.
func lastStart(t *testing.T, fr *fakeRunner) (image, id string) {
	t.Helper()
	s := fr.started()
	last := s[len(s)-1]
	if last.Config == nil {
		t.Fatalf("the start of %s has no config", last.Image)
	}
	return last.Image, last.Config.ID
}

// runs spawns a task of the word in the realm and returns the id of its image.
func runs(t *testing.T, l *Linker, fr *fakeRunner, realm, word string) string {
	t.Helper()
	spawnIn(t, rootCaller(l), `{"realm":"`+realm+`","image":"`+word+`"}`)
	_, id := lastStart(t, fr)
	return id
}

const movedID = "1111111111111111111111111111111111111111111111111111111111111111"

// A tag that moves reaches no task until a Bind of the word of the root, also
// after a restart. A Bind with the same name resolves it again, and is taken
// while a task of the word runs.
func TestATagThatMovesReachesATaskAtTheNextBindOfItsWord(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	const name = "localhost/dev:dev"
	giveRoot(t, rootCaller(l), `"images":{"dev":"`+name+`"}`)
	callOK(t, rootCaller(l), realmSvc+"/New", `{"name":"a","images":{"dev":"dev"}}`)
	callOK(t, rootCaller(l), realmSvc+"/New", `{"name":"a/b","images":{"w":"dev"}}`)
	fr.tag(name, movedID)
	want := func(when, id string) {
		t.Helper()
		for realm, word := range map[string]string{"a": "dev", "a/b": "w"} {
			if got := runs(t, l, fr, realm, word); got != id {
				t.Errorf("%s: a task of %s runs %s, want %s", when, realm, got, id)
			}
		}
	}
	want("after the tag moved", idOf(name))
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	l = relink(t, fr, l, nil)
	want("after a restart", idOf(name))
	giveRoot(t, rootCaller(l), `"images":{"dev":"`+name+`"}`)
	want("after a new Bind", movedID)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	l = relink(t, fr, l, nil)
	want("after a restart that follows", movedID)
}

// Two words of one name each keep the image of their own Bind.
func TestTwoWordsOfOneNameKeepTheirOwnImages(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	const name = "localhost/dev:dev"
	giveRoot(t, rootCaller(l), `"images":{"one":"`+name+`"}`)
	fr.tag(name, movedID)
	giveRoot(t, rootCaller(l), `"images":{"two":"`+name+`"}`)
	callOK(t, rootCaller(l), realmSvc+"/New", `{"name":"a","images":{"one":"one","two":"two"}}`)
	if got := runs(t, l, fr, "a", "one"); got != idOf(name) {
		t.Errorf("one runs %s", got)
	}
	if got := runs(t, l, fr, "a", "two"); got != movedID {
		t.Errorf("two runs %s", got)
	}
}

// A Bind of the root whose image is missing is refused whole: the word keeps
// its image, and no other word of the call is taken.
func TestABindOfAMissingImageIsRefusedAndTheWordKeepsItsImage(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	giveRoot(t, rootCaller(l), `"images":{"dev":"localhost/dev:1"}`)
	fr.hold("localhost/dev:2", false)
	for _, body := range []string{
		`{"images":{"dev":"localhost/dev:2","other":"localhost/other"}}`,
		`{"exact":true,"images":{"dev":"localhost/dev:2"}}`,
	} {
		a := mustCall(t, rootCaller(l), "POST", realmSvc+"/Bind", body)
		wantCodeOf(t, a, 400, "invalid_argument")
		wantMessage(t, a, "the host has no image localhost/dev:2")
	}
	callOK(t, rootCaller(l), realmSvc+"/New", `{"name":"a","images":{"dev":"dev"}}`)
	if got := runs(t, l, fr, "a", "dev"); got != idOf("localhost/dev:1") {
		t.Errorf("the task runs %s", got)
	}
	if _, ok := readRecordMap(t, l, rootRecordID)["images"].(map[string]any)["other"]; ok {
		t.Error("the root holds the word other of the refused call")
	}
}

// The Runner keeps the images of the words of the root, and no other: after a
// Bind, a new Bind, a refused Bind, an unbind and a restart.
func TestTheRunnerKeepsTheImagesOfTheWordsOfTheRoot(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	want := func(when string, ids ...string) {
		t.Helper()
		slices.Sort(ids)
		if got := fr.lastKept(); !slices.Equal(got, ids) {
			t.Errorf("%s: the Runner keeps %q, want %q", when, got, ids)
		}
	}
	start := []string{idOf("localhost/i"), idOf("localhost/img"), idOf("localhost/img2")}
	with := func(ids ...string) []string { return append(slices.Clone(start), ids...) }
	want("at the start", start...)
	giveRoot(t, rootCaller(l), `"images":{"dev":"localhost/dev:dev"}`)
	want("after a Bind", with(idOf("localhost/dev:dev"))...)
	fr.tag("localhost/dev:dev", movedID)
	giveRoot(t, rootCaller(l), `"images":{"dev":"localhost/dev:dev"}`)
	want("after a new Bind", with(movedID)...)
	fr.hold("localhost/gone", false)
	wantCodeOf(t, mustCall(t, rootCaller(l), "POST", realmSvc+"/Bind", `{"images":{"a":"localhost/a","gone":"localhost/gone"}}`), 400, "invalid_argument")
	want("after a refused Bind", with(movedID)...)
	callOK(t, rootCaller(l), realmSvc+"/Bind", `{"unbind":{"images":["dev"]}}`)
	want("after an unbind", start...)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	fr.kept = nil
	l = relink(t, fr, l, nil)
	want("after a restart", start...)
}

// A record from before the root's images were checked is checked at the start
// of the Linker: the root's words, and the names that a realm directly below
// the root holds from before the root held words. Such a task runs the id of
// that check.
func TestARecordFromBeforeTheCheckIsCheckedAtTheStart(t *testing.T) {
	l, fr, records := oldLinker(t)
	for _, name := range []string{"localhost/base:dev", "localhost/work:dev"} {
		fr.tag(name, movedID)
	}
	if got := runs(t, l, fr, "team", "work"); got != idOf("localhost/work:dev") {
		t.Errorf("the task of team runs %s: the tag moved after the start", got)
	}
	if got := runs(t, l, fr, "team/low", "b"); got != idOf("localhost/base:dev") {
		t.Errorf("the task of low runs %s", got)
	}
	checked, _ := readRecordMap(t, l, rootRecordID)["checked"].(map[string]any)
	for _, key := range []string{"localhost/base:dev", "localhost/work:dev"} {
		if _, ok := checked[key]; !ok {
			t.Errorf("the record of the root has no check of %s: %v", key, checked)
		}
	}
	for id, data := range records {
		if got, err := os.ReadFile(recordFile(l, id)); err != nil || string(got) != data {
			t.Errorf("the record of %s is %s, %v", id, got, err)
		}
	}
}

// A word whose image the host does not hold at the start of the Linker stays.
// A start of it is refused with the error of the check, until the image is
// there.
func TestAWordWithNoImageAtTheStartOfTheLinkerIsCheckedByATask(t *testing.T) {
	fr := newFakeRunner()
	fr.hold("localhost/img", false)
	l, _ := newTestLinker(t, fr, nil)
	callOK(t, rootCaller(l), realmSvc+"/New", `{"name":"a","images":{"img":"img"}}`)
	a := mustCall(t, rootCaller(l), "POST", taskSvc+"/Spawn", `{"realm":"a","image":"img"}`)
	wantCodeOf(t, a, 400, "invalid_argument")
	wantMessage(t, a, "the host has no image localhost/img")
	fr.hold("localhost/img", true)
	if got := runs(t, l, fr, "a", "img"); got != idOf("localhost/img") {
		t.Errorf("the task runs %s", got)
	}
	fr.tag("localhost/img", movedID)
	if got := runs(t, l, fr, "a", "img"); got != idOf("localhost/img") {
		t.Errorf("the next task runs %s", got)
	}
	if n := len(slices.DeleteFunc(slices.Clone(fr.imageChecks), func(s string) bool { return s != "localhost/img" })); n != 3 {
		t.Errorf("%d checks of localhost/img, want those of the start, of the refused task and of the first task", n)
	}
}

// The root holds 64 words of images, each with a config near the largest that
// the Runner answers, and each has its own check in one record. A change of the
// root costs about one write of that record, and not one for each word.
func TestARootOfTheMostImagesKeepsEachCheck(t *testing.T) {
	fr := newFakeRunner()
	fr.imageEnv = []string{strings.Repeat("x", 255<<10)}
	l, _ := newTestLinker(t, fr, nil)
	words := []string{`"img":"localhost/img"`}
	for i := range maxImages - 1 {
		words = append(words, fmt.Sprintf(`"w%d":"localhost/i%d"`, i, i))
	}
	giveRoot(t, rootCaller(l), `"exact":true,"images":{`+strings.Join(words, ",")+`}`)
	checked, _ := readRecordMap(t, l, rootRecordID)["checked"].(map[string]any)
	if len(checked) != maxImages || len(fr.lastKept()) != maxImages {
		t.Errorf("%d checks, %d kept, want %d", len(checked), len(fr.lastKept()), maxImages)
	}
	// The least of three times is that of the work, and not of another load.
	least := func(f func(i int)) time.Duration {
		var out time.Duration
		for i := range 3 {
			start := time.Now()
			f(i)
			if d := time.Since(start); i == 0 || d < out {
				out = d
			}
		}
		return out
	}
	write := least(func(int) {
		l.mu.Lock()
		defer l.mu.Unlock()
		if err := l.writeRecord(l.rootRec); err != nil {
			t.Fatal(err)
		}
	})
	change := least(func(i int) {
		giveRoot(t, rootCaller(l), fmt.Sprintf(`"networks":{"n%d":"pasta"}`, i))
	})
	if change > 8*write {
		t.Errorf("a change of the root takes %v, and one write of its record %v", change, write)
	}
}

// A root whose record is held says nothing of what to keep, so the Runner is
// not asked to keep an image, and takes no name away.
func TestAHeldRootAsksTheRunnerToKeepNothing(t *testing.T) {
	fr := newFakeRunner()
	state := filepath.Join(shortDir(t), "state")
	if err := writeRootRecord(state, `{"id":"another"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := newLinkerAt(t, fr, shortDir(t), state, nil); err != nil {
		t.Fatal(err)
	}
	fr.mu.Lock()
	defer fr.mu.Unlock()
	if len(fr.kept) != 0 {
		t.Errorf("the Runner was asked to keep %q", fr.kept)
	}
}

// A change of the root keeps the check of a full name that a realm holds from
// before the root held words.
func TestAChangeOfTheRootKeepsTheCheckOfAFullName(t *testing.T) {
	l, fr, _ := oldLinker(t)
	const name = "localhost/work:dev"
	fr.tag(name, movedID)
	giveRoot(t, rootCaller(l), `"images":{"work":"`+name+`"}`)
	if got := runs(t, l, fr, "team", "work"); got != idOf(name) {
		t.Errorf("the task of team runs %s", got)
	}
	if !slices.Contains(fr.lastKept(), idOf(name)) {
		t.Errorf("the Runner keeps %q", fr.lastKept())
	}
}

// A start of the Linker drops the check of a full name that no record holds.
func TestAStartDropsTheCheckOfANameThatNoRecordHolds(t *testing.T) {
	fr := newFakeRunner()
	state := filepath.Join(shortDir(t), "state")
	if err := writeRootRecord(state, `{"id":"root-realm","services":null,"checked":{"localhost/gone:dev":{"name":"localhost/gone:dev","id":"`+movedID+`","layers":1}}}`); err != nil {
		t.Fatal(err)
	}
	l, err := newLinkerAt(t, fr, shortDir(t), state, nil)
	if err != nil {
		t.Fatal(err)
	}
	if checked, ok := readRecordMap(t, l, rootRecordID)["checked"]; ok {
		t.Errorf("the record of the root holds the checks %v", checked)
	}
	if got := fr.lastKept(); len(got) != 0 {
		t.Errorf("the Runner keeps %q", got)
	}
}
