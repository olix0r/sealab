package linker

import (
	"bytes"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"
)

// givenBody is what Show of a realm gives of what its maker gave, in the form
// of the members of New.
type givenBody struct {
	Bind     map[string]string `json:"bind"`
	Images   map[string]string `json:"images"`
	Networks map[string]string `json:"networks"`
	Devices  map[string]string `json:"devices"`
	Volumes  []string          `json:"volumes"`
}

// givenOf returns the given of each entry of Show of the realm ref that has
// one.
func givenOf(t *testing.T, c caller, ref string) givenBody {
	t.Helper()
	type entry struct{ Name, Image, Network, Device, Given string }
	var shown struct{ Services, Images, Networks, Devices, Volumes []entry }
	raw, _ := json.Marshal(showOf(t, c, ref))
	if err := json.Unmarshal(raw, &shown); err != nil {
		t.Fatal(err)
	}
	words := func(in []entry, key func(entry) string) map[string]string {
		out := map[string]string{}
		for _, e := range in {
			if e.Given != "" {
				out[key(e)] = e.Given
			}
		}
		return out
	}
	out := givenBody{
		Bind:     words(shown.Services, func(e entry) string { return e.Name }),
		Images:   words(shown.Images, func(e entry) string { return e.Image }),
		Networks: words(shown.Networks, func(e entry) string { return e.Network }),
		Devices:  words(shown.Devices, func(e entry) string { return e.Device }),
		Volumes:  []string{},
	}
	for _, v := range shown.Volumes {
		if v.Given != "" {
			out.Volumes = append(out.Volumes, v.Given)
		}
	}
	return out
}

// makeAgainFrom makes the realm name with what givenOf returned.
func makeAgainFrom(t *testing.T, c caller, name string, g givenBody) {
	t.Helper()
	// givenOf reads each path of Show as its name.
	g.Bind = asPaths(g.Bind)
	body, _ := json.Marshal(struct {
		Name string `json:"name"`
		givenBody
	}{name, g})
	callOK(t, c, realmSvc+"/New", string(body))
}

func wantGiven(t *testing.T, what string, got, want givenBody) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s:\n got %+v\nwant %+v", what, got, want)
	}
}

// A maker makes a realm again from what Show gives of what it gave, at the
// root and one realm below: given is the maker's word and not what the word
// leads to, and the maker's mode of a volume and not the mode in effect.
func TestShowGivesWhatTheMakerGaveAndNewTakesItAgain(t *testing.T) {
	l, dir := newTestLinker(t, volumeRunner("host.src", "host.data"), nil)
	root := rootCaller(l)
	callOK(t, root, realmSvc+"/Bind", `{"networks":{"inet":"pasta"},"devices":{"gpu":"nvidia.com/gpu=0"}}`)
	newNamed(t, root, `{"name":"p","bind":{"/team":"/`+serviceA+`","/sealab.realm":"/sealab.realm","/sealab.task":"/sealab.task"},"images":{"base":"img"},"networks":{"net":"inet"},"devices":{"card":"gpu"},"volumes":["host.src:src:ro","host.data/sub:part"]}`)
	want := givenBody{
		Bind:     map[string]string{"team": serviceA, sysRealm: sysRealm, sysTask: sysTask},
		Images:   map[string]string{"base": "img"},
		Networks: map[string]string{"net": "inet"},
		Devices:  map[string]string{"card": "gpu"},
		Volumes:  []string{"host.data/sub:part:rw", "host.src:src:ro"},
	}
	got := givenOf(t, root, "p")
	wantGiven(t, "a realm below the root", got, want)
	makeAgainFrom(t, root, "p2", got)
	wantGiven(t, "the realm made again below the root", givenOf(t, root, "p2"), want)

	task := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"p","image":"base"}`)))
	// The realm p holds src read-only, so c has it read-only whatever its
	// maker asks, and given keeps what the maker asked.
	callOK(t, task, realmSvc+"/New", `{"name":"c","bind":{"/svc":"/team"},"images":{"tool":"base"},"networks":{"wan":"net"},"devices":{"accel":"card"},"volumes":["src:code:rw","part/deeper:sub:ro"]}`)
	want = givenBody{
		Bind:     map[string]string{"svc": "team"},
		Images:   map[string]string{"tool": "base"},
		Networks: map[string]string{"wan": "net"},
		Devices:  map[string]string{"accel": "card"},
		Volumes:  []string{"src:code:rw", "part/deeper:sub:ro"},
	}
	got = givenOf(t, task, "c")
	wantGiven(t, "a realm that a task made", got, want)
	if v := showVolumes(t, task, "c"); !slices.ContainsFunc(v, func(e volumeEntry) bool { return e.Name == "code" && e.Mode == "ro" }) {
		t.Errorf("the volume code is not read-only: %+v", v)
	}
	makeAgainFrom(t, task, "c2", got)
	wantGiven(t, "the realm that the task made again", givenOf(t, task, "c2"), want)

	// Bind answers as Show does.
	shown := callOK(t, task, realmSvc+"/Bind", `{"realm":"c","bind":{"/more":"/team"}}`)
	if e := nameEntryOf(t, shown, "more"); e["given"] != "team" {
		t.Errorf("the answer of Bind gives %v for more", e)
	}
}

// What the maker of a realm two levels down gave can say which word of the
// realm between it took, which no other member of Show or List says when two
// words lead to one source: Show has no given for such a realm. A task of the
// realm between reads it.
func TestShowGivesNoGivenForARealmTwoLevelsDown(t *testing.T) {
	l, dir := newTestLinker(t, volumeRunner("host.src"), nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"a","bind":{"/one":"/`+serviceA+`","/two":"/`+serviceA+`","/sealab.realm":"/sealab.realm","/sealab.task":"/sealab.task"},"images":{"img":"img","same":"img"},"volumes":["host.src:src:ro"]}`)
	newNamed(t, root, `{"name":"a/b","bind":{"/x":"/two"},"images":{"img":"same"},"volumes":["src:src:rw"]}`)
	none := givenBody{Bind: map[string]string{}, Images: map[string]string{}, Networks: map[string]string{}, Devices: map[string]string{}, Volumes: []string{}}
	wantGiven(t, "Show of a/b for the host", givenOf(t, root, "a/b"), none)
	task := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"a","image":"img"}`)))
	want := none
	want.Bind = map[string]string{"x": "two"}
	want.Images = map[string]string{"img": "same"}
	want.Volumes = []string{"src:src:rw"}
	wantGiven(t, "Show of b for a task of a", givenOf(t, task, "b"), want)
}

// A realm lends a served name to a realm below. The entry there has the server
// as source and no to, so given alone is the maker's word in a form that New
// takes.
func TestShowGivesTheWordForALentNameThatLeadsToAServer(t *testing.T) {
	l, dir := newTestLinker(t, volumeRunner(), nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"p","bind":["/sealab.realm","/sealab.task"],"images":{"img":"img"}}`)
	callOK(t, root, taskSvc+"/NewDaemon", `{"name":"srv","realm":"p","image":"img","args":["run"],"serve":["inbox"]}`)
	task := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"p","image":"img"}`)))
	callOK(t, task, realmSvc+"/New", `{"name":"c","bind":{"/in":"/inbox"}}`)
	want := givenBody{Bind: map[string]string{"in": "inbox"}, Images: map[string]string{}, Networks: map[string]string{}, Devices: map[string]string{}, Volumes: []string{}}
	got := givenOf(t, task, "c")
	wantGiven(t, "a lent served name", got, want)
	makeAgainFrom(t, task, "c2", got)
	wantGiven(t, "the realm made again", givenOf(t, task, "c2"), want)
}

// A served name and an inward name of a realm have no given, and neither has a
// source that a record of an earlier form holds in place of a word of the
// root. Show with no realm, List and GET / have no given at all.
func TestOnlyARecordedWordIsGiven(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	b := callOK(t, root, realmSvc+"/Show", `{"realm":"a/b"}`)["id"].(string)
	k := newNamed(t, root, `{"name":"k","bind":["/sealab.realm","/sealab.task"]}`)
	f.restart(t, map[string]map[string]any{
		f.daemon: {"serve": []string{"inbox"}},
		f.a:      {"own": map[string]string{"bot": "b/inbox"}},
		b:        {},
		k:        {"images": map[string]string{"img": "localhost/img"}},
	})
	root = rootCaller(f.l)

	a := givenOf(t, root, "a")
	wantGiven(t, "a realm with an inward name", a, givenBody{
		Bind:     map[string]string{serviceA: serviceA, "test.B": "test.B"},
		Images:   map[string]string{"img": "img"},
		Networks: map[string]string{}, Devices: map[string]string{}, Volumes: []string{},
	})
	if got := givenOf(t, root, "k").Images; len(got) != 0 {
		t.Errorf("Show gives the images %v of a record with a full name", got)
	}

	// A task of p holds sealab.realm, has names, words and a volume of its
	// own, and a realm below.
	newNamed(t, root, `{"name":"p","bind":["/sealab.realm","/sealab.task","/`+serviceA+`"]}`)
	own := socketCaller(socketOf(f.dir, spawnIn(t, root, `{"realm":"p","image":"img"}`)))
	newBelow(t, own, `{"name":"q","bind":["/`+serviceA+`"]}`)
	callOK(t, root, taskSvc+"/NewDaemon", `{"name":"srv","realm":"p","image":"img","args":["run"],"serve":["other"]}`)
	if e := nameEntryOf(t, showOf(t, root, "p"), "other"); e["source"] != "daemon srv" || e["given"] != nil {
		t.Errorf("Show gives %v for a served name", e)
	}
	for what, c := range map[string]caller{"the host": root, "a task": own} {
		noGiven(t, what+", Show", mustCall(t, c, "POST", realmSvc+"/Show", `{}`))
		noGiven(t, what+", List", mustCall(t, c, "POST", realmSvc+"/List", `{}`))
		noGiven(t, what+", GET /", mustCall(t, c, "GET", "/", ""))
	}
}

// noGiven fails when the answer a is an error, or when an entry of it has a
// member given. The descriptions of GET / name the member and are no entries.
func noGiven(t *testing.T, what string, a answer) {
	t.Helper()
	var out map[string]json.RawMessage
	if a.status != http.StatusOK || json.Unmarshal(a.body, &out) != nil {
		t.Errorf("%s: answer %d %s", what, a.status, a.body)
		return
	}
	for _, member := range []string{"services", "images", "networks", "devices", "volumes", "realms"} {
		if member == "services" {
			var entries []map[string]any
			json.Unmarshal(out[member], &entries)
			for _, e := range entries {
				if _, ok := e["given"]; ok {
					t.Errorf("%s: %v has given", what, e)
				}
			}
			continue
		}
		if bytes.Contains(out[member], []byte(`"given"`)) {
			t.Errorf("%s: %s: %s", what, member, out[member])
		}
	}
}
