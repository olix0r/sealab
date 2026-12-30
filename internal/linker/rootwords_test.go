package linker

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// The words that the tests give the root: one of each kind.
const rootWords = `"images":{"img":"localhost/img"},"networks":{"inet":"` + inet + `"},"devices":{"gpu":"` + gpu + `"}`

// giveRoot makes, as the host c, a Bind of the root with the members, and fails
// the test when it is refused.
func giveRoot(t *testing.T, c caller, members string) map[string]any {
	t.Helper()
	return callOK(t, c, realmSvc+"/Bind", `{`+members+`}`)
}

// newBareLinker is newTestLinker with a root that holds no word.
func newBareLinker(t *testing.T, fr *fakeRunner, mod func(*Config)) (*Linker, string) {
	t.Helper()
	dir, state := shortDir(t), filepath.Join(shortDir(t), "state")
	if err := writeRootRecord(state, `{"id":"root-realm","services":null}`); err != nil {
		t.Fatal(err)
	}
	l, err := newLinkerAt(t, fr, dir, state, mod)
	if err != nil {
		t.Fatal(err)
	}
	return l, dir
}

// refused makes a Bind that must get invalid_argument, and returns the message.
func refused(t *testing.T, c caller, body string) string {
	t.Helper()
	a := mustCall(t, c, "POST", realmSvc+"/Bind", body)
	wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
	return messageOf(a)
}

// wantSources compares the images of the realm ref, as WORD=SOURCE.
func wantSources(t *testing.T, l *Linker, ref string, want ...string) {
	t.Helper()
	var got []string
	for _, i := range showImages(t, rootCaller(l), ref) {
		got = append(got, i.Image+"="+i.Source)
	}
	if !slices.Equal(got, want) {
		t.Errorf("the images of %s are %q, want %q", ref, got, want)
	}
}

// The host gives the root words of the three kinds in one call. A realm below
// takes each by its word, its tasks get the sources of the host, and a restart
// keeps both.
func TestTheRootHoldsWordsAndARealmBelowTakesThem(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newBareLinker(t, fr, nil)
	given := giveRoot(t, rootCaller(l), rootWords)
	if !jsonEqual(given["images"], []imageEntry{{"img", "localhost/img", ""}}) || !jsonEqual(given["networks"], []networkEntry{{"inet", inet, ""}}) || !jsonEqual(given["devices"], []deviceEntry{{"gpu", gpu, ""}}) {
		t.Errorf("the answer of Bind is %v", given)
	}
	if out := callOK(t, rootCaller(l), realmSvc+"/New", `{"name":"top","images":{"i":"img"},"networks":{"n":"inet"}}`); !jsonEqual(out["images"], []map[string]string{{"given": "img", "image": "i", "source": "localhost/img"}}) {
		t.Errorf("the answer of New is %v", out)
	}
	callOK(t, rootCaller(l), realmSvc+"/Bind", `{"realm":"top","devices":{"d":"gpu"}}`)
	callOK(t, rootCaller(l), realmSvc+"/New", `{"name":"top/low","images":{"j":"i"}}`)
	check := func(l *Linker) {
		t.Helper()
		if shown := callOK(t, rootCaller(l), realmSvc+"/Show", `{}`); !jsonEqual(shown["images"], given["images"]) || !jsonEqual(shown["networks"], given["networks"]) || !jsonEqual(shown["devices"], given["devices"]) {
			t.Errorf("Show of the root gives %v", shown)
		}
		wantSources(t, l, "top/low", "j=localhost/img")
		n := len(fr.started())
		spawnIn(t, rootCaller(l), `{"realm":"top","image":"i","network":"n","devices":["d"]}`)
		if got := fr.started()[n]; got.Image != "localhost/img" || got.Network != inet || !slices.Equal(got.Devices, []string{gpu}) {
			t.Errorf("the Runner started %+v", got)
		}
	}
	check(l)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	check(relink(t, fr, l, nil))
}

// A realm directly below the root takes no source of the host at New and at
// Bind, and the refusal gives the command that gives the root the word. So does
// the refusal of a word that the root lacks.
func TestARealmBelowTheRootIsRefusedASourceOfTheHost(t *testing.T) {
	l, _ := newBareLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	callOK(t, root, realmSvc+"/New", `{"name":"top"}`)
	for _, c := range []struct {
		members, want string
		status        int
	}{
		{`"images":{"base":"localhost/base:dev"}`, "sealab realm bind --image base=localhost/base:dev", http.StatusBadRequest},
		{`"networks":{"inet":"` + inet + `"}`, "sealab realm bind --network inet=" + inet, http.StatusBadRequest},
		{`"devices":{"gpu":"` + gpu + `"}`, "sealab realm bind --device gpu=" + gpu, http.StatusBadRequest},
		{`"networks":{"inet":"pasta"}`, "sealab realm bind --network inet=pasta", http.StatusNotFound},
		{`"networks":{"inet":"wan"}`, "sealab realm bind --network wan=SOURCE", http.StatusNotFound},
		{`"images":{"base":"base"}`, "sealab realm bind --image base=SOURCE", http.StatusNotFound},
		{`"images":{"base":"@root:base"}`, "sealab realm bind --image base=SOURCE", http.StatusBadRequest},
		{`"devices":{"disk":"/dev/sda"}`, "sealab realm bind --device disk=SOURCE", http.StatusBadRequest},
	} {
		for _, a := range []answer{
			mustCall(t, root, "POST", realmSvc+"/New", `{"name":"x",`+c.members+`}`),
			mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"top",`+c.members+`}`),
			mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"top","exact":true,`+c.members+`}`),
		} {
			if m := messageOf(a); a.status != c.status || !strings.Contains(m, "`"+c.want+"`") {
				t.Errorf("%s: answer %d %q, want %d and the command %q", c.members, a.status, m, c.status, c.want)
			}
		}
	}
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Show", `{"realm":"x"}`), http.StatusNotFound, service.NotFound)
}

// The refusal of a source of the host names the word of the root that leads to it
// already, whatever word the realm gives, and no command. For a source that no
// word leads to, under a word that the root holds with another source, the
// command does not change that word.
func TestTheRefusalOfASourceReadsTheWordsOfTheRoot(t *testing.T) {
	l, _ := newBareLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	giveRoot(t, root, rootWords)
	giveRoot(t, root, `"networks":{"plain":"pasta"}`)
	callOK(t, root, realmSvc+"/New", `{"name":"top"}`)
	for _, c := range []struct {
		members, want string
		status        int
	}{
		{`"images":{"img":"localhost/img"}`, `"localhost/img" is not a word of the root, and a realm directly below the root takes an image by such a word: the root holds it under the word img, so give the source img`, http.StatusBadRequest},
		{`"images":{"other":"localhost/img"}`, "the root holds it under the word img, so give the source img", http.StatusBadRequest},
		{`"networks":{"inet":"` + inet + `"}`, "the root holds it under the word inet, so give the source inet", http.StatusBadRequest},
		{`"networks":{"inet":"pasta"}`, "the root holds it under the word plain, so give the source plain", http.StatusNotFound},
		{`"devices":{"gpu":"` + gpu + `"}`, "the root holds it under the word gpu, so give the source gpu", http.StatusBadRequest},
		{`"images":{"img":"localhost/new"}`, "on the host, run `sealab realm bind --image WORD=localhost/new` first, and then give the source WORD", http.StatusBadRequest},
	} {
		for _, a := range []answer{
			mustCall(t, root, "POST", realmSvc+"/New", `{"name":"x",`+c.members+`}`),
			mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"top",`+c.members+`}`),
		} {
			if m := messageOf(a); a.status != c.status || !strings.HasSuffix(m, c.want) {
				t.Errorf("%s: answer %d %q, want %d and %q", c.members, a.status, m, c.status, c.want)
			}
		}
	}
}

// A Bind of the root checks each source as a source of the host, and takes the
// whole call or nothing of it, the names with the words.
func TestABindOfTheRootIsTakenWholeOrNotAtAll(t *testing.T) {
	f := newRootFixture(t)
	root := rootCaller(f.l)
	callOK(t, root, realmSvc+"/Bind", `{"images":{"one":"localhost/one"}}`)
	before := readRecordMap(t, f.l, rootRecordID)
	many := map[string]string{}
	for i := range maxImages {
		many[fmt.Sprintf("w%d", i)] = "localhost/w"
	}
	for _, c := range []struct{ members, want string }{
		{`"images":{"a":"localhost/a"},"networks":{"n":"host"}`, `"host" is not ` + networkKind.form},
		{`"images":{"a":"localhost/a"},"devices":{"d":"/dev/sda"}`, `"/dev/sda" is not ` + deviceKind.form},
		{`"images":{"a":"a"}`, `"a" is not ` + imageKind.form},
		{`"images":{"Bad":"localhost/a"}`, "is not the word of an image"},
		{`"images":` + jsonOf(many), fmt.Sprintf("the root has at most %d images", maxImages)},
		{`"images":{"a":"localhost/a"},"env":{"A":"1"}`, "the call gives env"},
	} {
		if m := refused(t, root, `{`+c.members+`}`); !strings.Contains(m, c.want) {
			t.Errorf("%s: the message is %q, want %q", c.members, m, c.want)
		}
	}
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"images":{"a":"localhost/a"},"bind":{"/bot":"./svc/none"}}`), http.StatusNotFound, service.NotFound)
	if after := readRecordMap(t, f.l, rootRecordID); !jsonEqual(before, after) {
		t.Errorf("the record of the root is %v, was %v", after, before)
	}
	callOK(t, root, realmSvc+"/Bind", `{"images":{"a":"localhost/a"},"bind":{"/bot":"./svc/inbox"}}`)
	if after := readRecordMap(t, f.l, rootRecordID); !jsonEqual(after["own"], map[string]string{"bot": "svc/inbox"}) || len(after["images"].(map[string]any)) != len(before["images"].(map[string]any))+1 {
		t.Errorf("the record of the root is %v", after)
	}
}

// A task's Bind with no realm still takes names alone.
func TestATaskGivesItsOwnRealmNoWord(t *testing.T) {
	f := newOwnFixture(t)
	giveRoot(t, rootCaller(f.l), `"images":{"other":"localhost/other"}`)
	if m := refused(t, f.inA(t), `{"images":{"other":"img"}}`); !strings.Contains(m, "takes only bind and exact, and the call gives images") {
		t.Errorf("the message is %q", m)
	}
}

// oldState writes the records that a Linker from before the words of the root
// wrote: the realm team, whose words lead to sources of the host, and the
// realm team/low. The network db is a podman network whose name has the form
// of a word.
func oldState(t *testing.T) (state string, records map[string]string) {
	t.Helper()
	records = map[string]string{
		"h2n6c4vr": `{"id":"h2n6c4vr","parent":"root","name":"team","services":{"sealab.realm":"sealab.realm"},"images":{"base":"localhost/base:dev","work":"localhost/work:dev"},"networks":{"db":"backend","inet":"pasta"},"devices":{"gpu":"nvidia.com/gpu=0"},"memory_max":2147483648,"processes_max":512,"no_run":true}`,
		"k3v9x2ma": `{"id":"k3v9x2ma","parent":"h2n6c4vr","name":"low","services":{},"images":{"b":"base"},"networks":{"db":"db"},"no_run":true}`,
	}
	state = filepath.Join(shortDir(t), "state")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	for id, data := range records {
		if err := os.WriteFile(filepath.Join(state, id+".json"), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return state, records
}

func oldLinker(t *testing.T) (*Linker, *fakeRunner, map[string]string) {
	t.Helper()
	fr := newFakeRunner()
	state, records := oldState(t)
	l, err := newLinkerAt(t, fr, shortDir(t), state, nil)
	if err != nil {
		t.Fatal(err)
	}
	return l, fr, records
}

// A record from before the root held words restores as it is, and its tasks and
// those of the realm below start with the same sources. A word of the root that
// is spelled as a source of the record changes nothing. A Bind that does not
// name such a word leaves it, also after a restart.
func TestARecordWithSourcesOfTheHostKeepsThem(t *testing.T) {
	l, fr, records := oldLinker(t)
	giveRoot(t, rootCaller(l), `"images":{"other":"localhost/other"},"networks":{"backend":"pasta:-4","pasta":"pasta:-4"}`)
	for id, data := range records {
		if got, err := os.ReadFile(recordFile(l, id)); err != nil || string(got) != data {
			t.Errorf("the record of %s is %s, %v", id, got, err)
		}
	}
	callOK(t, rootCaller(l), realmSvc+"/Bind", `{"realm":"team","images":{"extra":"other"}}`)
	check := func(l *Linker) {
		t.Helper()
		wantSources(t, l, "team", "base=localhost/base:dev", "extra=localhost/other", "work=localhost/work:dev")
		n := len(fr.started())
		spawnIn(t, rootCaller(l), `{"realm":"team","image":"work","network":"inet","devices":["gpu"]}`)
		spawnIn(t, rootCaller(l), `{"realm":"team/low","image":"b","network":"db"}`)
		if s := fr.started()[n]; s.Image != "localhost/work:dev" || s.Network != "pasta" || !slices.Equal(s.Devices, []string{gpu}) {
			t.Errorf("the task of team started as %+v", s)
		}
		if s := fr.started()[n+1]; s.Image != "localhost/base:dev" || s.Network != "backend" {
			t.Errorf("the task of low started as %+v", s)
		}
	}
	check(l)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	check(relink(t, fr, l, nil))
}

// A Bind that leads a word to the same source of the host is taken while tasks
// and daemons run, in the realm and below it, and is recorded: the realm then
// follows the root. One that leads elsewhere is refused.
func TestARealmMovesToAWordOfTheRootWhileItsTasksRun(t *testing.T) {
	l, _, _ := oldLinker(t)
	root := rootCaller(l)
	giveRoot(t, rootCaller(l), `"images":{"base":"localhost/base:dev","elsewhere":"localhost/elsewhere"},"networks":{"lan":"backend"},"devices":{"gpu":"nvidia.com/gpu=0"}`)
	task := spawnIn(t, root, `{"realm":"team","image":"base"}`)
	low := spawnIn(t, root, `{"realm":"team/low","image":"b","network":"db"}`)
	callOK(t, root, taskSvc+"/NewDaemon", `{"name":"live","realm":"team/low","image":"b"}`)
	if m := refused(t, root, `{"realm":"team","images":{"base":"elsewhere"},"networks":{"db":"lan"}}`); !strings.Contains(m, "live") {
		t.Errorf("the refusal is %q", m)
	}
	callOK(t, root, realmSvc+"/Bind", `{"realm":"team","images":{"base":"base"},"networks":{"db":"lan"},"devices":{"gpu":"gpu"}}`)
	wantSources(t, l, "team/low", "b=localhost/base:dev")
	callOK(t, root, taskSvc+"/RemoveDaemon", `{"daemon":"live","realm":"team/low"}`)
	callOK(t, root, taskSvc+"/Stop", `{"realm":"team","task":"`+task+`"}`)
	callOK(t, root, taskSvc+"/Stop", `{"realm":"team/low","task":"`+low+`"}`)
	giveRoot(t, rootCaller(l), `"images":{"base":"localhost/new"},"networks":{"lan":"pasta"}`)
	wantSources(t, l, "team", "base=localhost/new", "work=localhost/work:dev")
	wantSources(t, l, "team/low", "b=localhost/new")
	wantVolumes(t, "the networks of low", showNetworks(t, root, "team/low"), []networkEntry{{"db", "pasta", ""}})
	// With exact, a word that stays may move too, and one that goes waits.
	spawnIn(t, root, `{"realm":"team","image":"base"}`)
	giveRoot(t, rootCaller(l), `"images":{"work":"localhost/work:dev"},"networks":{"inet":"pasta"}`)
	exact := `{"realm":"team","exact":true,"bind":["/sealab.realm"],"images":{"base":"base","work":"work"},"networks":{"db":"lan","inet":"inet"}`
	if m := refused(t, root, exact+`}`); !strings.Contains(m, "the realm team") {
		t.Errorf("the refusal is %q", m)
	}
	callOK(t, root, realmSvc+"/Bind", exact+`,"devices":{"gpu":"gpu"}}`)
}

// The rule holds at any depth: a word of a realm below moves to another word of
// the realm above that leads to the same source, while a task runs.
func TestAWordBelowMovesToAWordOfTheSameSourceWhileATaskRuns(t *testing.T) {
	l, _ := newBareLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	giveRoot(t, rootCaller(l), `"images":{"a":"localhost/x","b":"localhost/x","c":"localhost/c"}`)
	callOK(t, root, realmSvc+"/New", `{"name":"top","images":{"a":"a","b":"b","c":"c"}}`)
	low := callOK(t, root, realmSvc+"/New", `{"name":"top/low","images":{"i":"a"}}`)["id"].(string)
	spawnIn(t, root, `{"realm":"top/low","image":"i"}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"top/low","images":{"i":"b"}}`)
	if got := readRecordMap(t, l, low)["images"]; !jsonEqual(got, map[string]string{"i": "b"}) {
		t.Errorf("the record holds %v", got)
	}
	refused(t, root, `{"realm":"top/low","images":{"i":"c"}}`)
}

// A change of a word of the root waits for the tasks of each realm that holds
// its source through that word, at any depth, and the refusal names one. A task
// of any other realm, also of one between, and an added word do not hinder it.
// Each realm that holds the word then has the new source.
func TestAChangeOfAWordOfTheRootWaitsForTheTasksThatHoldIt(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newBareLinker(t, fr, nil)
	root := rootCaller(l)
	giveRoot(t, rootCaller(l), `"images":{"img":"localhost/img","same":"localhost/x","x":"localhost/x"}`)
	callOK(t, root, realmSvc+"/New", `{"name":"top","images":{"i":"img","x":"x","s":"same"}}`)
	callOK(t, root, realmSvc+"/New", `{"name":"top/mid","images":{"m":"x","i":"i"}}`)
	callOK(t, root, realmSvc+"/New", `{"name":"top/mid/low","images":{"l":"m"}}`)
	callOK(t, root, realmSvc+"/New", `{"name":"top/other","images":{"i":"i","s":"s"}}`)
	callOK(t, root, realmSvc+"/New", `{"name":"aside","images":{"i":"img"}}`)
	spawnIn(t, root, `{"realm":"top/other","image":"i"}`)
	spawnIn(t, root, `{"realm":"aside","image":"i"}`)
	low := spawnIn(t, root, `{"realm":"top/mid/low","image":"l"}`)
	if m := refused(t, root, `{"exact":true,"images":{"img":"localhost/img","same":"localhost/x"}}`); !strings.Contains(m, "the realm top below would lose") || !strings.Contains(m, "image x") {
		t.Errorf("the refusal of a removal is %q", m)
	}
	if m := refused(t, root, `{"images":{"x":"localhost/y"}}`); !strings.Contains(m, low) || !strings.Contains(m, "the realm top/mid/low") {
		t.Errorf("the refusal is %q", m)
	}
	giveRoot(t, rootCaller(l), `"images":{"more":"localhost/more","x":"localhost/x"}`)
	callOK(t, root, taskSvc+"/Stop", `{"realm":"top/mid/low","task":"`+low+`"}`)
	callOK(t, root, taskSvc+"/NewDaemon", `{"name":"live","realm":"top/mid","image":"m"}`)
	// The daemon refuses the change once it has a task.
	waitFor(t, func() bool {
		return callOK(t, root, taskSvc+"/ShowDaemon", `{"daemon":"live","realm":"top/mid"}`)["state"] == daemonRunning
	})
	if m := refused(t, root, `{"images":{"x":"localhost/y"}}`); !strings.Contains(m, "live") || !strings.Contains(m, "the realm top/mid") {
		t.Errorf("the refusal is %q", m)
	}
	callOK(t, root, taskSvc+"/StopDaemon", `{"daemon":"live","realm":"top/mid"}`)
	// The stop answers a moment before the Linker lets go of the task.
	waitFor(t, func() bool {
		got, err := root("POST", realmSvc+"/Bind", `{"images":{"x":"localhost/y"}}`)
		return err == nil && got.status == 200
	})
	check := func(l *Linker) {
		t.Helper()
		wantSources(t, l, "top", "i=localhost/img", "s=localhost/x", "x=localhost/y")
		wantSources(t, l, "top/mid/low", "l=localhost/y")
		wantSources(t, l, "top/other", "i=localhost/img", "s=localhost/x")
	}
	check(l)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	check(relink(t, fr, l, nil))
}

// A task of a realm that goes holds its source until the removal lands.
func TestAChangeOfAWordOfTheRootWaitsForARemovalThatHasNotLanded(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newBareLinker(t, fr, quickRetries)
	root := rootCaller(l)
	giveRoot(t, rootCaller(l), `"images":{"img":"localhost/img"}`)
	callOK(t, root, realmSvc+"/New", `{"name":"top","images":{"i":"img"}}`)
	spawnIn(t, root, `{"realm":"top","image":"i"}`)
	fail := func(err error) {
		fr.mu.Lock()
		defer fr.mu.Unlock()
		fr.removeErr = err
	}
	fail(errDown)
	callOK(t, root, realmSvc+"/Remove", `{"realm":"top"}`)
	refused(t, root, `{"exact":true}`)
	fail(nil)
	waitFor(t, func() bool {
		return mustCall(t, root, "POST", realmSvc+"/Bind", `{"exact":true}`).status == http.StatusOK
	})
}

// A word that a realm below holds does not go, and the refusal names the realm.
// With exact, each kind follows the call, one that it does not give included,
// and a call that the root refuses for a word takes no name away.
func TestAnExactBindOfTheRootActsOnEveryKind(t *testing.T) {
	f := newRootFixture(t)
	root := rootCaller(f.l)
	exact := func(images string) string {
		return `{"exact":true,"bind":{"/bot":"./svc/inbox"},"images":` + images + `}`
	}
	giveRoot(t, rootCaller(f.l), `"bind":{"/bot":"./svc/inbox","/adm":"./svc/other"},"images":{"held":"localhost/held","free":"localhost/free"},"networks":{"inet":"pasta"},"devices":{"gpu":"`+gpu+`"}`)
	callOK(t, root, realmSvc+"/New", `{"name":"holds","images":{"h":"held"}}`)
	kept := readRecordMap(t, f.l, rootRecordID)
	if m := refused(t, root, `{"exact":true,"bind":{"/bot":"./svc/inbox"}}`); !strings.Contains(m, "the realm ") || !strings.Contains(m, "image") {
		t.Errorf("the refusal is %q", m)
	}
	if got := readRecordMap(t, f.l, rootRecordID); !jsonEqual(got, kept) {
		t.Errorf("a refused call left the record %v, want %v", got, kept)
	}
	held := map[string]string{}
	for word, from := range kept["images"].(map[string]any) {
		if word != "free" {
			held[word] = from.(string)
		}
	}
	callOK(t, root, realmSvc+"/Bind", exact(jsonOf(held)))
	got := readRecordMap(t, f.l, rootRecordID)
	if got["networks"] != nil || got["devices"] != nil || !jsonEqual(got["images"], held) || !jsonEqual(got["own"], map[string]string{"bot": "svc/inbox"}) {
		t.Errorf("the record of the root is %v", got)
	}
}

// A New whose root changed after New read it is refused, and a realm that is
// being made follows a change of the root.
func TestANewFollowsAWordOfTheRootThatChanges(t *testing.T) {
	fr := newFakeRunner()
	var l *Linker
	var during bool
	l, _ = newBareLinker(t, fr, func(c *Config) {
		c.drawID = func() string {
			if during {
				// The draw holds l.mu, as a Bind that commits does.
				h := l.root.held.load()
				l.root.held.store(h.bound, heldWords{images: map[string]string{"img": "localhost/new"}})
			}
			return newID()
		}
	})
	root := rootCaller(l)
	giveRoot(t, rootCaller(l), `"images":{"img":"localhost/img"}`)
	during = true
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/New", `{"name":"b","images":{"i":"img"}}`), http.StatusServiceUnavailable, service.Unavailable)
	during = false
	giveRoot(t, rootCaller(l), `"images":{"img":"localhost/img","other":"localhost/o"}`)
	var a answer
	makeOfB(fr, func() {
		a = mustCall(t, root, "POST", realmSvc+"/Bind", `{"images":{"img":"localhost/late"}}`)
	})
	callOK(t, root, realmSvc+"/New", `{"name":"b","images":{"i":"img"}}`)
	if a.status != http.StatusOK {
		t.Fatalf("the Bind answered %d %s", a.status, a.body)
	}
	wantSources(t, l, "b", "i=localhost/late")
}

// hookedClock runs hook at each Now.
type hookedClock struct {
	systemClock
	hook func()
}

func (c *hookedClock) Now() time.Time {
	c.hook()
	return c.systemClock.Now()
}

// A start reads the source of its image, and a Bind of the root sees the start
// only later. A change of the word between the two refuses the start, so no task
// runs the source that the word had before the answer of the Bind.
func TestAStartDoesNotRunTheOldSourceOfAWordThatChanged(t *testing.T) {
	fr := newFakeRunner()
	c := &hookedClock{hook: func() {}}
	l, _ := newBareLinker(t, fr, func(cfg *Config) { cfg.clock = c })
	root := rootCaller(l)
	giveRoot(t, root, `"images":{"img":"localhost/img"}`)
	callOK(t, root, realmSvc+"/New", `{"name":"a","images":{"i":"img"}}`)
	// The Bind reads the clock too, while the hook waits for its answer.
	var began atomic.Bool
	var bind answer
	c.hook = func() {
		if began.CompareAndSwap(false, true) {
			bind = mustCall(t, root, "POST", realmSvc+"/Bind", `{"images":{"img":"localhost/new"}}`)
		}
	}
	a := mustCall(t, root, "POST", taskSvc+"/Spawn", `{"realm":"a","image":"i"}`)
	if bind.status != http.StatusOK {
		t.Fatalf("the Bind answered %d %s, and the Spawn %d %s", bind.status, bind.body, a.status, a.body)
	}
	wantCodeOf(t, a, http.StatusServiceUnavailable, service.Unavailable)
}

// GET / of the host gives the root's words. A task learns nothing of the root:
// GET / and Show give it the source of its realm's word, as the host gives it.
func TestATaskLearnsTheSourceOfAWordAndNothingOfTheRoot(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newBareLinker(t, fr, nil)
	giveRoot(t, rootCaller(l), `"images":{"secretword":"localhost/img","unlent":"localhost/unlent"}`)
	var about struct {
		About  string
		Images []imageEntry
	}
	json.Unmarshal(mustCall(t, rootCaller(l), "GET", "/", "").body, &about)
	wantVolumes(t, "GET / of the host", about.Images, []imageEntry{{"secretword", "localhost/img", ""}, {"unlent", "localhost/unlent", ""}})
	callOK(t, rootCaller(l), realmSvc+"/New", `{"name":"top","bind":`+spawning+`,"images":{"i":"secretword"}}`)
	inside := socketCaller(socketOf(dir, spawnIn(t, rootCaller(l), `{"realm":"top","image":"i"}`)))
	for _, a := range []answer{mustCall(t, inside, "GET", "/", ""), mustCall(t, inside, "POST", realmSvc+"/Show", `{}`)} {
		if s := string(a.body); !strings.Contains(s, `"images":[{"image":"i","source":"localhost/img"}]`) || strings.Contains(s, "secretword") || strings.Contains(s, "unlent") || strings.Contains(s, "@root") {
			t.Errorf("a task reads %s", s)
		}
	}
	m := messageOf(mustCall(t, inside, "POST", realmSvc+"/New", `{"name":"x","images":{"i":"localhost/img"}}`))
	if m != `"localhost/img" is not a word of the realm above: a realm below takes an image by the word of the realm above` {
		t.Errorf("a task is told %q", m)
	}
}

// A record of the root with a word that is none is held: the root holds
// no word, a realm that takes one is held with its record, and a realm whose
// record names a source of the host restores.
func TestARecordOfTheRootWithABadWordIsHeld(t *testing.T) {
	l, fr, _ := oldLinker(t)
	giveRoot(t, rootCaller(l), `"images":{"img":"localhost/img"}`)
	takes := callOK(t, rootCaller(l), realmSvc+"/New", `{"name":"takes","images":{"i":"img"}}`)["id"].(string)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	putRecord(t, l, rootRecordID, map[string]any{"networks": map[string]string{"n": "host"}})
	l = relink(t, fr, l, nil)
	if shown := callOK(t, rootCaller(l), realmSvc+"/Show", `{}`); shown["images"] != nil || shown["networks"] != nil {
		t.Errorf("Show of the root gives %v", shown)
	}
	wantCodeOf(t, mustCall(t, rootCaller(l), "POST", realmSvc+"/Bind", `{"images":{"img":"localhost/img"}}`), http.StatusBadRequest, service.InvalidArgument)
	wantCodeOf(t, mustCall(t, rootCaller(l), "POST", realmSvc+"/Show", `{"realm":"takes"}`), http.StatusNotFound, service.NotFound)
	readRecordMap(t, l, takes)
	wantSources(t, l, "team/low", "b=localhost/base:dev")
}

// A daemon starts its next task with the source that the root gives its word
// then.
func TestADaemonTakesTheNewSourceOfAWordOfTheRoot(t *testing.T) {
	d := newDaemonTest(t)
	giveRoot(t, rootCaller(d.l), `"images":{"tool":"localhost/one"}`)
	callOK(t, d.root, realmSvc+"/New", `{"name":"held","images":{"t":"tool"}}`)
	callOK(t, d.root, taskSvc+"/NewDaemon", `{"name":"live","realm":"held","image":"t"}`)
	d.starts(1)
	callOK(t, d.root, taskSvc+"/StopDaemon", `{"daemon":"live","realm":"held"}`)
	giveRoot(t, rootCaller(d.l), `"images":{"tool":"localhost/two"}`)
	callOK(t, d.root, taskSvc+"/StartDaemon", `{"daemon":"live","realm":"held"}`)
	d.starts(2)
	if got := []string{d.fr.started()[0].Image, d.fr.started()[1].Image}; !slices.Equal(got, []string{"localhost/one", "localhost/two"}) {
		t.Errorf("the daemon started %q", got)
	}
}

// A change of the root that leaves out the entry that holds its record
// repairs it: the root has its names and its words again, with no restart, and
// a realm that the restore held comes back at the next start. A change that
// keeps the entry is refused, and names it.
func TestAChangeThatRemovesTheBadEntryRepairsAHeldRoot(t *testing.T) {
	for name, c := range map[string]struct {
		bad    map[string]any
		repair string
		says   string
	}{
		"an unbind of a word":        {map[string]any{"networks": map[string]string{"n": "host"}}, `{"unbind":{"networks":["n"]}}`, `"host" is not`},
		"an exact Bind without it":   {map[string]any{"networks": map[string]string{"n": "host"}}, `{"images":{"img":"localhost/img"},"exact":true}`, `"host" is not`},
		"an unbind of a name":        {map[string]any{"own": map[string]string{"lib": ""}}, `{"unbind":{"bind":["/lib"]}}`, `"lib" with no target`},
		"an exact Bind with no name": {map[string]any{"own": map[string]string{"lib": ""}}, `{"images":{"img":"localhost/img"},"exact":true}`, `"lib" with no target`},
	} {
		l, fr, _ := oldLinker(t)
		giveRoot(t, rootCaller(l), `"images":{"img":"localhost/img"}`)
		callOK(t, rootCaller(l), realmSvc+"/New", `{"name":"takes","images":{"i":"img"}}`)
		if err := l.Close(); err != nil {
			t.Fatal(err)
		}
		putRecord(t, l, rootRecordID, c.bad)
		l = relink(t, fr, l, nil)
		a := mustCall(t, rootCaller(l), "POST", realmSvc+"/Bind", `{"images":{"more":"localhost/more"}}`)
		if m := messageOf(a); a.status != http.StatusBadRequest || !strings.Contains(m, c.says) || !strings.Contains(m, "the record of the root is held") || !strings.Contains(m, "take that entry away with unbind, or with exact and what the root is to hold when unbind refuses its key, or, when a realm takes that word or tether, give it a source that passes the checks with bind") {
			t.Errorf("%s: a Bind that keeps the entry answers %d %q, want a refusal of a held record with %q", name, a.status, m, c.says)
		}
		if a := mustCall(t, rootCaller(l), "POST", realmSvc+"/Bind", c.repair); a.status != http.StatusOK {
			t.Errorf("%s: the repair answers %d %q", name, a.status, messageOf(a))
			continue
		}
		if shown := callOK(t, rootCaller(l), realmSvc+"/Show", `{}`); !jsonEqual(shown["images"], []map[string]string{{"image": "img", "source": "localhost/img"}}) || shown["networks"] != nil {
			t.Errorf("%s: after the repair, Show of the root gives %v", name, shown)
		}
		callOK(t, rootCaller(l), realmSvc+"/Bind", `{"images":{"more":"localhost/more"}}`)
		if err := l.Close(); err != nil {
			t.Fatal(err)
		}
		l = relink(t, fr, l, nil)
		callOK(t, rootCaller(l), realmSvc+"/Show", `{"realm":"takes"}`)
	}
}

// An unbind that leaves the bad entry of a held root is refused, and the record
// stays.
func TestAnUnbindThatKeepsTheBadEntryOfAHeldRootIsRefused(t *testing.T) {
	l, fr, _ := oldLinker(t)
	giveRoot(t, rootCaller(l), `"images":{"img":"localhost/img","two":"localhost/two"}`)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	putRecord(t, l, rootRecordID, map[string]any{"networks": map[string]string{"n": "host"}})
	l = relink(t, fr, l, nil)
	before := readRecordMap(t, l, rootRecordID)
	a := mustCall(t, rootCaller(l), "POST", realmSvc+"/Bind", `{"unbind":{"images":["two"]}}`)
	wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
	wantSays(t, messageOf(a), "the record of the root is held", `"host" is not`)
	if rec := readRecordMap(t, l, rootRecordID); !jsonEqual(rec, before) {
		t.Errorf("the record of the root went from %v to %v", before, rec)
	}
	if shown := callOK(t, rootCaller(l), realmSvc+"/Show", `{}`); shown["networks"] != nil {
		t.Errorf("Show of the root gives %v", shown)
	}
}

// An unbind refuses a key that is malformed, so the refusal of a held root
// names exact too, and an exact Bind takes such an entry away.
func TestAnEntryWithAMalformedKeyGoesByAnExactBind(t *testing.T) {
	for name, c := range map[string]struct {
		bad    map[string]any
		unbind string
	}{
		"a word":         {map[string]any{"images": map[string]string{"Bad": "localhost/img"}}, `{"unbind":{"images":["Bad"]}}`},
		"a tether":       {map[string]any{"tethers": map[string]string{"/T//x": inet}}, `{"unbind":{"tethers":["/T//x"]}}`},
		"an inward name": {map[string]any{"own": map[string]string{"Li b": ""}}, `{"unbind":{"bind":["/Li b"]}}`},
	} {
		l, fr, _ := oldLinker(t)
		giveRoot(t, rootCaller(l), `"images":{"img":"localhost/img"}`)
		if err := l.Close(); err != nil {
			t.Fatal(err)
		}
		putRecord(t, l, rootRecordID, c.bad)
		l = relink(t, fr, l, nil)
		wantCodeOf(t, mustCall(t, rootCaller(l), "POST", realmSvc+"/Bind", c.unbind), http.StatusBadRequest, service.InvalidArgument)
		wantSays(t, refused(t, rootCaller(l), `{"images":{"more":"localhost/more"}}`), "the record of the root is held", "or with exact and what the root is to hold when unbind refuses its key")
		callOK(t, rootCaller(l), realmSvc+"/Bind", `{"images":{"img":"localhost/img"},"exact":true}`)
		if shown := callOK(t, rootCaller(l), realmSvc+"/Show", `{}`); !jsonEqual(shown["images"], []map[string]string{{"image": "img", "source": "localhost/img"}}) {
			t.Errorf("%s: after the repair, Show of the root gives %v", name, shown)
		}
	}
}

// A bad word of a held root that a held realm takes does not go: a Bind that
// gives the word a source that passes repairs the record, and the realm
// restores at the next start.
func TestABadWordThatAHeldRealmTakesIsRepairedByANewSource(t *testing.T) {
	l, fr, _ := oldLinker(t)
	giveRoot(t, rootCaller(l), `"networks":{"n":"`+inet+`"}`)
	callOK(t, rootCaller(l), realmSvc+"/New", `{"name":"takes","networks":{"i":"n"}}`)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	putRecord(t, l, rootRecordID, map[string]any{"networks": map[string]string{"n": "host"}})
	l = relink(t, fr, l, nil)
	for _, body := range []string{`{"unbind":{"networks":["n"]}}`, `{"exact":true}`} {
		wantSays(t, refused(t, rootCaller(l), body), "a held realm", "takes --network i")
	}
	callOK(t, rootCaller(l), realmSvc+"/Bind", `{"networks":{"n":"`+inet+`"}}`)
	if shown := callOK(t, rootCaller(l), realmSvc+"/Show", `{}`); !jsonEqual(shown["networks"], []map[string]string{{"network": "n", "source": inet}}) {
		t.Errorf("after the repair, Show of the root gives %v", shown)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	l = relink(t, fr, l, nil)
	callOK(t, rootCaller(l), realmSvc+"/Show", `{"realm":"takes"}`)
}
