package linker

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/service"
)

const claude = "localhost/sealab-claude:dev"

// showImages returns the images that Show gives of the realm ref, for c.
func showImages(t *testing.T, c caller, ref string) []imageEntry {
	t.Helper()
	var shown struct{ Images []imageEntry }
	raw, _ := json.Marshal(callOK(t, c, realmSvc+"/Show", `{"realm":"`+ref+`"}`))
	json.Unmarshal(raw, &shown)
	return shown.Images
}

func taskShown(t *testing.T, c caller, realm, task string) map[string]any {
	t.Helper()
	return callOK(t, c, taskSvc+"/Show", `{"realm":"`+realm+`","task":"`+task+`"}`)
}

// A word that the maker gives leads to a full name: Show lists it, a Spawn by
// the word starts the full name, and the task records both.
func TestARealmRunsTheImageOfItsWord(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	giveRoot(t, root, `"images":{"claude":"`+claude+`","base":"localhost/base"}`)
	newNamed(t, root, `{"name":"top","images":{"claude":"claude","base":"base"}}`)
	wantVolumes(t, "the images", showImages(t, root, "top"), []imageEntry{{"base", "localhost/base", "base"}, {"claude", claude, "claude"}})
	id := spawnIn(t, root, `{"realm":"top","image":"claude"}`)
	if got := fr.started()[0].Image; got != claude {
		t.Fatalf("the Runner started %q, want %q", got, claude)
	}
	shown := taskShown(t, root, "top", id)
	if shown["image"] != claude || shown["word"] != "claude" {
		t.Fatalf("Show of the task gives %v", shown)
	}
}

// A realm below takes an image by the word of the realm above, and no other
// way.
func TestARealmBelowTakesAnImageByTheWordAbove(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	giveRoot(t, root, `"images":{"claude":"`+claude+`"}`)
	newNamed(t, root, `{"name":"top","bind":`+spawning+`,"images":{"claude":"claude"}}`)
	inside := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"top","image":"claude"}`)))
	newBelow(t, inside, `{"name":"low","images":{"agent":"claude"}}`)
	spawnIn(t, root, `{"realm":"top/low","image":"agent"}`)
	if got := fr.started()[1].Image; got != claude {
		t.Fatalf("the Runner started %q, want %q", got, claude)
	}
	wantCodeOf(t, mustCall(t, inside, "POST", realmSvc+"/New", `{"name":"full","images":{"agent":"`+claude+`"}}`), http.StatusBadRequest, service.InvalidArgument)
	a := mustCall(t, inside, "POST", realmSvc+"/New", `{"name":"lost","images":{"agent":"gemini"}}`)
	wantCodeOf(t, a, http.StatusNotFound, service.NotFound)
	wantMessage(t, a, "the source holds no image gemini")
}

// A Bind of the root takes a full name as a source, and a word has the form of a
// label.
func TestTheHostRefusesAnImageThatIsNoFullNameOrNoWord(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	for _, body := range []string{
		`{"images":{"x":"ubuntu:24.04"}}`,
		`{"images":{"x":"x"}}`,
		`{"images":{"Bad":"localhost/x"}}`,
		`{"images":{"a/b":"localhost/x"}}`,
	} {
		wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", body), http.StatusBadRequest, service.InvalidArgument)
	}
}

// A realm holds at most maxImages images, at New and over the merged set at a
// Bind.
func TestARealmHoldsAtMostSomeImages(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	images := func(from, to int) string {
		var parts []string
		for i := from; i < to; i++ {
			parts = append(parts, fmt.Sprintf(`"i%d":"img"`, i))
		}
		return `{` + strings.Join(parts, ",") + `}`
	}
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/New", `{"name":"big","images":`+images(0, maxImages+1)+`}`), http.StatusBadRequest, service.InvalidArgument)
	newNamed(t, root, `{"name":"top","images":`+images(0, maxImages-1)+`}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"top","images":`+images(maxImages-1, maxImages)+`}`)
	a := mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"top","images":{"more":"img"}}`)
	wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
	wantMessage(t, a, fmt.Sprintf("a realm has at most %d images", maxImages))
}

// A Bind adds an image, which a task of the realm runs at its next Spawn, at
// any time. A word that leads elsewhere is a change, which waits for the tasks.
func TestABindAddsAnImage(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"top","bind":`+spawning+`}`)
	task := spawnIn(t, root, `{"realm":"top","image":"img"}`)
	inside := socketCaller(socketOf(dir, task))
	wantCodeOf(t, mustCall(t, inside, "POST", taskSvc+"/Spawn", `{"image":"claude"}`), http.StatusNotFound, service.NotFound)
	giveRoot(t, root, `"images":{"claude":"`+claude+`"}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"top","images":{"claude":"claude"}}`)
	spawnIn(t, inside, `{"image":"claude"}`)
	if got := fr.started()[1].Image; got != claude {
		t.Fatalf("the Runner started %q, want %q", got, claude)
	}
	giveRoot(t, root, `"images":{"claude2":"localhost/other"}`)
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"top","images":{"claude":"claude2"}}`), http.StatusBadRequest, service.InvalidArgument)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"top","images":{"claude":"claude"}}`)
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"top"}`), http.StatusBadRequest, service.InvalidArgument)
}

// A word may be spelled as a name: the two are apart.
func TestAWordAndANameMayBeSpelledAlike(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	giveRoot(t, root, `"images":{"anthropic":"localhost/x"}`)
	newNamed(t, root, `{"name":"top","bind":{"anthropic":"`+serviceA+`"},"images":{"anthropic":"anthropic"}}`)
	if got := showImages(t, root, "top"); len(got) != 1 {
		t.Fatalf("images %v", got)
	}
}

// A Spawn of a word that the realm lacks says which images it holds.
func TestASpawnOfAMissingWordNamesTheImages(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	giveRoot(t, root, `"images":{"b":"localhost/b","a":"localhost/a"}`)
	newNamed(t, root, `{"name":"top","images":{"b":"b","a":"a"}}`)
	callOK(t, root, realmSvc+"/New", `{"name":"bare"}`)
	a := mustCall(t, root, "POST", taskSvc+"/Spawn", `{"realm":"top","image":"c"}`)
	wantCodeOf(t, a, http.StatusNotFound, service.NotFound)
	wantMessage(t, a, "the realm holds no image c; its images: a, b")
	a = mustCall(t, root, "POST", taskSvc+"/Spawn", `{"realm":"bare","image":"c"}`)
	wantMessage(t, a, "the realm holds no image c; its images: none")
	// An image that is no word gets no start.
	a = mustCall(t, root, "POST", taskSvc+"/Spawn", `{"realm":"bare","image":"ubuntu:24.04"}`)
	wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
	if got := fr.started(); len(got) != 0 {
		t.Fatalf("the Runner started %v", got)
	}
}

// A Spawn takes a word of the realm's images, and a full name gets
// invalid_argument that lists the images, with no start: from the host, in a
// realm with no image, and from a task that names no realm.
func TestASpawnOfAFullNameIsRefusedAndNamesTheImages(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	giveRoot(t, root, `"images":{"a":"localhost/a","b":"localhost/b"}`)
	newNamed(t, root, `{"name":"top","bind":`+spawning+`,"images":{"a":"a","b":"b"}}`)
	callOK(t, root, realmSvc+"/New", `{"name":"bare"}`)
	refuse := func(c caller, body, list string) {
		t.Helper()
		a := mustCall(t, c, "POST", taskSvc+"/Spawn", body)
		wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
		wantMessage(t, a, `"localhost/a" is no word of the realm's images: a task runs an image by the realm's word; its images: `+list)
	}
	refuse(root, `{"realm":"top","image":"localhost/a"}`, "a, b")
	refuse(root, `{"realm":"bare","image":"localhost/a"}`, "none")
	inside := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"top","image":"a"}`)))
	refuse(inside, `{"image":"localhost/a"}`, "a, b")
	if got := fr.started(); len(got) != 1 {
		t.Fatalf("the Runner started %v, want the one task that ran by a word", got)
	}
}

// A refusal of a long full name quotes a cut of the name, says so, and still
// ends with the sorted list of the words, below the cut of WriteError: the
// complete list of a realm with the most images of 20 bytes, and with words of
// the longest form as many as fit and the count of the rest.
func TestASpawnOfALongNameIsRefusedWithTheList(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	for realm, size := range map[string]int{"top": 20, "wide": maxNamePart} {
		words := make([]string, maxImages)
		images := map[string]string{}
		for i := range words {
			words[i] = fmt.Sprintf("w%02d", i) + strings.Repeat("x", size-3)
			images[words[i]] = "img"
		}
		body, _ := json.Marshal(map[string]any{"name": realm, "images": images})
		newNamed(t, root, string(body))
		list := strings.Join(words, ", ")
		if size == maxNamePart {
			list = strings.Join(words[:31], ", ") + " and 33 more"
		}
		// Control characters are the widest once quoted.
		for _, name := range []string{"localhost/" + strings.Repeat("a", 4000), strings.Repeat("\x00", 4000), strings.Repeat("é", 2000)} {
			req, _ := json.Marshal(map[string]string{"realm": realm, "image": name})
			a := mustCall(t, root, "POST", taskSvc+"/Spawn", string(req))
			wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
			var e service.Error
			json.Unmarshal(a.body, &e)
			if want := "; its images: " + list; !strings.HasSuffix(e.Message, want) {
				t.Fatalf("the message ends %q, want the suffix %q", e.Message[max(0, len(e.Message)-80):], want)
			}
			if !strings.Contains(e.Message, "cut") {
				t.Fatalf("the message does not say that the name was cut: %q", e.Message[:200])
			}
		}
	}
	if got := fr.started(); len(got) != 0 {
		t.Fatalf("the Runner started %v", got)
	}
}

// A restart keeps the realm's images, and a task's word.
func TestARealmKeepsItsImagesAcrossARestart(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	giveRoot(t, root, `"images":{"claude":"`+claude+`"}`)
	newNamed(t, root, `{"name":"top","bind":`+spawning+`,"images":{"claude":"claude"}}`)
	task := spawnIn(t, root, `{"realm":"top","image":"claude"}`)
	inside := socketCaller(socketOf(dir, task))
	newBelow(t, inside, `{"name":"low","images":{"agent":"claude"}}`)
	giveRoot(t, root, `"images":{"base":"localhost/base"}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"top","images":{"base":"base"}}`)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	l2 := relink(t, fr, l, nil)
	root = rootCaller(l2)
	wantVolumes(t, "the images", showImages(t, root, "top"), []imageEntry{{"base", "localhost/base", "base"}, {"claude", claude, "claude"}})
	wantVolumes(t, "the images below", showImages(t, root, "top/low"), []imageEntry{{"agent", claude, ""}})
	if shown := taskShown(t, root, "top", task); shown["word"] != "claude" || shown["image"] != claude {
		t.Fatalf("Show of the task gives %v", shown)
	}
	spawnIn(t, root, `{"realm":"top/low","image":"agent"}`)
	if got := fr.started(); got[len(got)-1].Image != claude {
		t.Fatalf("the Runner started %+v", got[len(got)-1])
	}
}

// A realm whose image does not resolve is held, as one whose volume does not.
func TestARecordWhoseImageFailsIsHeld(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	giveRoot(t, root, `"images":{"claude":"`+claude+`"}`)
	dev := newNamed(t, root, `{"name":"dev","images":{"claude":"claude"}}`)
	task := spawnIn(t, root, `{"realm":"dev","image":"claude"}`)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	rec := readRecordMap(t, l, dev)
	rec["images"] = map[string]any{"claude": "ubuntu:24.04"}
	raw, _ := json.Marshal(rec)
	if err := os.WriteFile(recordFile(l, dev), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	l2 := relink(t, fr, l, nil)
	wantKept(t, fr, l2, dev, task)
}

// GET / and Show without realm give the images of the caller's realm: those of
// the root on the host.
func TestTheRootAndShowGiveTheImages(t *testing.T) {
	l, dir := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	giveRoot(t, root, `"images":{"claude":"`+claude+`"}`)
	newNamed(t, root, `{"name":"top","bind":`+spawning+`,"images":{"claude":"claude"}}`)
	inside := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"top","image":"claude"}`)))
	want := []imageEntry{{"claude", claude, ""}}
	wantVolumes(t, "GET / of the task", readRoot(t, mustCall(t, inside, "GET", "/", "")).Images, want)
	var shown struct{ Images []imageEntry }
	raw, _ := json.Marshal(callOK(t, inside, realmSvc+"/Show", `{}`))
	json.Unmarshal(raw, &shown)
	wantVolumes(t, "Show of the task's realm", shown.Images, want)
	wantVolumes(t, "GET / of the host", readRoot(t, mustCall(t, root, "GET", "/", "")).Images,
		[]imageEntry{{"claude", claude, ""}, {"i", "localhost/i", ""}, {"img", "localhost/img", ""}, {"img2", "localhost/img2", ""}})
}

// A word of the realm below leads, through its parent's word, to the parent's
// full name. Rebinding it through another word of the parent is a change, and
// the realm below takes it.
func TestABindOfARealmBelowTakesTheParentsWord(t *testing.T) {
	l, dir := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	giveRoot(t, root, `"images":{"a":"`+claude+`","b":"`+claude+`"}`)
	newNamed(t, root, `{"name":"top","bind":`+spawning+`,"images":{"a":"a","b":"b"}}`)
	inside := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"top","image":"a"}`)))
	newBelow(t, inside, `{"name":"low","images":{"x":"a"}}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"top/low","images":{"x":"b","y":"b"}}`)
	want := []imageEntry{{"x", claude, ""}, {"y", claude, ""}}
	wantVolumes(t, "images of top/low", showImages(t, root, "top/low"), want)
}

// A Bind that gives a name and an image changes nothing when the image fails.
func TestABindWithAnImageThatFailsAddsNoName(t *testing.T) {
	l, dir := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	giveRoot(t, root, `"images":{"a":"`+claude+`"}`)
	newNamed(t, root, `{"name":"top","bind":`+spawning+`,"images":{"a":"a"}}`)
	inside := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"top","image":"a"}`)))
	callOK(t, inside, realmSvc+"/New", `{"name":"low"}`)
	a := mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"top/low","bind":["`+RealmService+`"],"images":{"x":"missing"}}`)
	wantCodeOf(t, a, http.StatusNotFound, service.NotFound)
	raw, _ := json.Marshal(callOK(t, root, realmSvc+"/Show", `{"realm":"top/low"}`))
	var shown struct{ Services []nameEntry }
	json.Unmarshal(raw, &shown)
	if len(shown.Services) != 0 {
		t.Fatalf("the realm holds the names %v after a refused Bind", shown.Services)
	}
}

// A Bind that adds an image runs while a task of the realm reads GET /.
// Under -race, a Bind that rewrites the whole record is a race.
func TestABindOfImagesWhileATaskReadsTheRoot(t *testing.T) {
	l, dir := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"top","bind":`+spawning+`}`)
	inside := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"top","image":"img"}`)))
	stop := make(chan struct{})
	var readers sync.WaitGroup
	for range 4 {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-stop:
					return
				default:
					mustCall(t, inside, "GET", "/", "")
				}
			}
		}()
	}
	// The realm holds img already.
	for i := 0; i < maxImages-1; i++ {
		callOK(t, root, realmSvc+"/Bind", fmt.Sprintf(`{"realm":"top","images":{"w%d":"img"}}`, i))
	}
	close(stop)
	readers.Wait()
}

// The published descriptions of New and Bind say what maxImages holds.
func TestTheDescriptionsSayTheLimitOfImages(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	var d struct {
		Endpoints []struct {
			Name        string
			Description string
			InputSchema struct {
				Properties map[string]struct{ Description string }
			}
		}
	}
	if err := json.Unmarshal(mustCall(t, rootCaller(l), "GET", "/"+RealmService, "").body, &d); err != nil {
		t.Fatal(err)
	}
	says := func(where, text, want string) {
		t.Helper()
		if !strings.Contains(text, want) {
			t.Errorf("%s does not say %q:\n%s", where, want, text)
		}
	}
	var seen int
	for _, e := range d.Endpoints {
		switch e.Name {
		case "New":
			seen++
			says("images of New", e.InputSchema.Properties["images"].Description, fmt.Sprintf("At most %d images.", maxImages))
		case "Bind":
			seen++
			says("Bind", e.Description, fmt.Sprintf("After Bind, the realm may hold at most %d image words.", maxImages))
		}
	}
	if seen != 2 {
		t.Fatalf("the description of %s has %d of the endpoints New and Bind", RealmService, seen)
	}
}

// The service tells a caller that Spawn takes a word of the realm's images and no
// full name, and when Show leaves out the word of a task.
func TestTheDescriptionsSayThatSpawnTakesOnlyAWord(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	type endpoint struct {
		Name        string
		Description string
		InputSchema struct {
			Properties map[string]struct{ Description string }
		}
		OutputSchema struct {
			Properties map[string]struct{ Description string }
		}
	}
	var d struct{ Endpoints []endpoint }
	if err := json.Unmarshal(mustCall(t, rootCaller(l), "GET", "/"+TaskService, "").body, &d); err != nil {
		t.Fatal(err)
	}
	says := func(where, text, want string) {
		t.Helper()
		if !strings.Contains(text, want) {
			t.Errorf("%s does not say %q:\n%s", where, want, text)
		}
	}
	var seen int
	for _, e := range d.Endpoints {
		switch e.Name {
		case "Spawn":
			seen++
			says("image of Spawn", e.InputSchema.Properties["image"].Description, "a word of the realm's images, as Show lists them")
			says("Spawn", e.Description, "for a nonempty image string outside the word syntax, the message lists the realm's images")
			if strings.Contains(e.InputSchema.Properties["image"].Description, "full name") {
				t.Errorf("image of Spawn speaks of a full name: %s", e.InputSchema.Properties["image"].Description)
			}
		case "Show":
			seen++
			says("word of Show", e.OutputSchema.Properties["word"].Description, "Absent when the task's record holds none.")
		}
	}
	if seen != 2 {
		t.Fatalf("the description of %s has %d of the endpoints Spawn and Show", TaskService, seen)
	}
}

// A task reads one set of names and images in each answer. A Bind that adds a
// name and an image while a task's GET / and Show wait for a description gives
// neither answer one half of the Bind: both give the set that they began
// with, and a read after the Bind gives both additions.
func TestAMixedBindShowsAWaitingReaderOneSet(t *testing.T) {
	const slow = "test.Slow"
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	var armed, held atomic.Int32
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) {
		inner := answering(slow)
		c.Services.(*fakeHost).put(slow, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && r.URL.EscapedPath() == "/"+slow && armed.Load() == 1 && held.Add(1) <= 2 {
				entered <- struct{}{}
				<-release
			}
			inner.ServeHTTP(w, r)
		}))
	})
	root := rootCaller(l)
	newNamed(t, root, `{"name":"top","bind":["`+RealmService+`","`+TaskService+`","`+slow+`"]}`)
	inside := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"top","image":"img"}`)))

	type shownSet struct {
		Services []nameEntry
		Images   []imageEntry
	}
	show := func() shownSet {
		var s shownSet
		raw, _ := json.Marshal(callOK(t, inside, realmSvc+"/Show", `{}`))
		json.Unmarshal(raw, &s)
		return s
	}
	armed.Store(1)
	var root1 rootAnswer
	var show1 shownSet
	var readers sync.WaitGroup
	readers.Add(2)
	go func() {
		defer readers.Done()
		root1 = readRoot(t, mustCall(t, inside, "GET", "/", ""))
	}()
	go func() {
		defer readers.Done()
		show1 = show()
	}()
	// Each reader has read the held set before it asks for the description.
	<-entered
	<-entered
	giveRoot(t, root, `"images":{"a":"localhost/x"}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"top","bind":{"second":"`+serviceA+`"},"images":{"a":"a"}}`)
	close(release)
	readers.Wait()

	if got := root1.names(); slices.Contains(got, "second") || len(root1.Images) != 1 {
		t.Errorf("GET / that began before the Bind gives the names %v and the images %v", got, root1.Images)
	}
	if slices.ContainsFunc(show1.Services, func(n nameEntry) bool { return n.Name == "second" }) || len(show1.Images) != 1 {
		t.Errorf("Show that began before the Bind gives the names %v and the images %v", show1.Services, show1.Images)
	}
	root2 := readRoot(t, mustCall(t, inside, "GET", "/", ""))
	if got := root2.names(); !slices.Contains(got, "second") || len(root2.Images) != 2 {
		t.Errorf("GET / after the Bind gives the names %v and the images %v", got, root2.Images)
	}
	show2 := show()
	if !slices.ContainsFunc(show2.Services, func(n nameEntry) bool { return n.Name == "second" }) || len(show2.Images) != 2 {
		t.Errorf("Show after the Bind gives the names %v and the images %v", show2.Services, show2.Images)
	}
}

// A Spawn by a word reads the images of the realm that the task runs in. A
// task that names a realm below its own gets that realm's images, and not its
// own, and a word that only the caller's realm holds is not found there.
func TestASpawnFromATaskReadsTheImagesOfTheTargetRealm(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	giveRoot(t, root, `"images":{"a":"localhost/one","b":"localhost/two","c":"localhost/three"}`)
	newNamed(t, root, `{"name":"top","bind":`+spawning+`,"images":{"a":"a","b":"b","c":"c"}}`)
	inside := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"top","image":"a"}`)))
	newBelow(t, inside, `{"name":"sub","images":{"a":"b"}}`)
	spawnIn(t, inside, `{"image":"a"}`)
	spawnIn(t, inside, `{"realm":"sub","image":"a"}`)
	var got []string
	for _, s := range fr.started()[1:] {
		got = append(got, s.Image)
	}
	if want := []string{"localhost/one", "localhost/two"}; !slices.Equal(got, want) {
		t.Fatalf("the Runner started %v, want %v", got, want)
	}
	a := mustCall(t, inside, "POST", taskSvc+"/Spawn", `{"realm":"sub","image":"c"}`)
	wantCodeOf(t, a, http.StatusNotFound, service.NotFound)
	wantMessage(t, a, "the realm holds no image c; its images: a")
}

// Wait gives the word of a task, as Show does.
func TestWaitGivesTheWordOfATask(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	giveRoot(t, root, `"images":{"claude":"`+claude+`"}`)
	newNamed(t, root, `{"name":"top","images":{"claude":"claude"}}`)
	byWord := spawnIn(t, root, `{"realm":"top","image":"claude"}`)
	got := callOK(t, root, taskSvc+"/Wait", `{"realm":"top","task":"`+byWord+`"}`)
	if got["word"] != "claude" || got["image"] != claude {
		t.Errorf("Wait gives %v", got)
	}
}

// A rule that Run and Spawn share is named for both: a description that names
// Spawn names Run too. The description of Run itself is the one exception: it
// speaks of its own call without the word, and names Spawn as the other call.
func TestTheDescriptionsThatNameSpawnNameRun(t *testing.T) {
	spawn, run := regexp.MustCompile(`\bSpawn\b`), regexp.MustCompile(`\bRun\b`)
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	var found int
	var walk func(where string, v any)
	walk = func(where string, v any) {
		switch v := v.(type) {
		case map[string]any:
			for k, m := range v {
				if s, ok := m.(string); ok && k == "description" {
					found++
					if where != TaskService+"/endpoints/Run" && spawn.MatchString(s) && !run.MatchString(s) {
						t.Errorf("%s names Spawn and not Run:\n%s", where, s)
					}
					continue
				}
				walk(where+"/"+k, m)
			}
		case []any:
			for i, m := range v {
				name := fmt.Sprint(i)
				if o, ok := m.(map[string]any); ok {
					if n, ok := o["name"].(string); ok {
						name = n
					}
				}
				walk(where+"/"+name, m)
			}
		}
	}
	for _, service := range []string{RealmService, TaskService} {
		var d any
		if err := json.Unmarshal(mustCall(t, rootCaller(l), "GET", "/"+service, "").body, &d); err != nil {
			t.Fatal(err)
		}
		walk(service, d)
	}
	var root struct{ About string }
	if err := json.Unmarshal(mustCall(t, rootCaller(l), "GET", "/", "").body, &root); err != nil {
		t.Fatal(err)
	}
	if spawn.MatchString(root.About) && !run.MatchString(root.About) {
		t.Errorf("about names Spawn and not Run:\n%s", root.About)
	}
	if found == 0 || root.About == "" {
		t.Fatalf("the test read %d descriptions and an about of %d bytes", found, len(root.About))
	}
}
