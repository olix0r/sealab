package linker

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

const (
	anthropicOut = "out tls to api.anthropic.com:443"
	openaiOut    = "out tls to api.openai.com:443"
)

// giveTethers gives the root each path with its text.
func giveTethers(t *testing.T, c caller, tethers map[string]string) {
	t.Helper()
	giveRoot(t, c, `"tethers":`+jsonOf(tethers))
}

// newTetherLinker is newBareLinker with the image img and with tethers.
func newTetherLinker(t *testing.T, fr *fakeRunner, mod func(*Config), tethers map[string]string) (*Linker, caller) {
	t.Helper()
	l, _ := newBareLinker(t, fr, mod)
	root := rootCaller(l)
	giveRoot(t, root, `"images":{"img":"localhost/img"}`)
	giveTethers(t, root, tethers)
	return l, root
}

// newTetherRealm makes the realm name with the image img and the binds tethers.
func newTetherRealm(t *testing.T, c caller, name, tethers string) string {
	t.Helper()
	return newWords(t, c, `{"name":"`+name+`","tethers":`+tethers+`}`, "img")
}

// tethersOf returns the tethers that an answer of body gives, as
// PATH=TEXT or PATH=TEXT|GIVEN.
func tethersOf(t *testing.T, body []byte) []string {
	t.Helper()
	var shown struct {
		Tethers []struct{ Name, Text, Given string }
	}
	if err := json.Unmarshal(body, &shown); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range shown.Tethers {
		s := e.Name + "=" + e.Text
		if e.Given != "" {
			s += "|" + e.Given
		}
		out = append(out, s)
	}
	return out
}

// wantTethers compares the tethers of Show of the realm ref, or of the root for
// an empty ref.
func wantTethers(t *testing.T, c caller, ref string, want ...string) {
	t.Helper()
	a := mustCall(t, c, "POST", realmSvc+"/Show", `{"realm":"`+ref+`"}`)
	if a.status != http.StatusOK {
		t.Fatalf("Show %s: answer %d %s", ref, a.status, a.body)
	}
	if got := tethersOf(t, a.body); !slices.Equal(got, want) {
		t.Errorf("the tethers of %q are %q, want %q", ref, got, want)
	}
}

// The root holds the text of each tether, a realm below takes tethers by
// the paths of the realm above, whole or by a prefix, and can rename them. Show
// and GET / give them, with given for a realm directly below the caller's, and
// a restart keeps the answers. A record with no tether has no member tethers.
func TestARealmTakesTheTethersOfTheRealmAbove(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newBareLinker(t, fr, nil)
	root := rootCaller(l)
	giveRoot(t, root, `"images":{"img":"localhost/img"}`)
	given := giveRoot(t, root, `"tethers":{"/providers/anthropic":"`+anthropicOut+`","/providers/openai":"`+openaiOut+`"}`)
	all := []string{"/providers/anthropic=" + anthropicOut, "/providers/openai=" + openaiOut}
	raw, _ := json.Marshal(given)
	if got := tethersOf(t, raw); !slices.Equal(got, all) {
		t.Errorf("the answer of Bind gives %q", got)
	}
	newTetherRealm(t, root, "models", `{"/providers":"/providers"}`)
	made := mustCall(t, root, "POST", realmSvc+"/New", `{"name":"models/claude","images":{"img":"img"},"tethers":{"/llm":"/providers/anthropic"}}`)
	if got := tethersOf(t, made.body); !slices.Equal(got, []string{"/llm=" + anthropicOut}) {
		t.Errorf("the answer of New gives %q: %s", got, made.body)
	}
	plain := newWords(t, root, `{"name":"plain"}`, "img")
	task := spawnIn(t, root, `{"realm":"models/claude","image":"img"}`)
	check := func(l *Linker) {
		t.Helper()
		root := rootCaller(l)
		wantTethers(t, root, "", all...)
		wantTethers(t, root, "models",
			"/providers/anthropic="+anthropicOut+"|/providers=/providers",
			"/providers/openai="+openaiOut+"|/providers=/providers")
		// Two levels below the caller's realm, no entry has given.
		wantTethers(t, root, "models/claude", "/llm="+anthropicOut)
		if a := mustCall(t, socketCaller(socketOf(l.dir, task)), "GET", "/", ""); !slices.Equal(tethersOf(t, a.body), []string{"/llm=" + anthropicOut}) {
			t.Errorf("GET / of a task of models/claude gives %s", a.body)
		}
		if a := mustCall(t, root, "GET", "/", ""); !slices.Equal(tethersOf(t, a.body), all) {
			t.Errorf("GET / of the root gives %s", a.body)
		}
		if a := mustCall(t, root, "POST", realmSvc+"/Show", `{"realm":"plain"}`); strings.Contains(string(a.body), `"tethers"`) {
			t.Errorf("a realm with no tether answers %s", a.body)
		}
	}
	check(l)
	if rec := readRecordMap(t, l, plain); rec["tethers"] != nil {
		t.Errorf("the record of a realm with no tether is %v", rec)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	check(relink(t, fr, l, nil))
}

// A task of a realm that holds the realm service reads its realm's tethers in
// Show without realm, with no given.
func TestShowWithoutRealmGivesTheCallersTethers(t *testing.T) {
	l, root := newTetherLinker(t, newFakeRunner(), nil, map[string]string{"/a": anthropicOut})
	newWords(t, root, `{"name":"top","bind":["/sys/realm"],"tethers":{"/b":"/a"}}`, "img")
	task := spawnIn(t, root, `{"realm":"top","image":"img"}`)
	own := socketCaller(socketOf(l.dir, task))
	wantTethers(t, own, "", "/b="+anthropicOut)
}

// Of two left sides at or above a path, the longest alone takes it, also when
// it has nothing there, and a bind below another is taken when the shorter one
// gives a single tether.
func TestTheLongestBindOfATetherWins(t *testing.T) {
	_, root := newTetherLinker(t, newFakeRunner(), nil, map[string]string{
		"/providers/a": "out a", "/providers/b": "out b", "/providersx": "out x", "/more/deep": "out deep",
	})
	newTetherRealm(t, root, "swap", `{"/p":"/providers","/p/a":"/providers/b"}`)
	wantTethers(t, root, "swap", "/p/a=out b|/p/a=/providers/b", "/p/b=out b|/p=/providers")
	newTetherRealm(t, root, "hole", `{"/p":"/providers","/p/a":"/more"}`)
	wantTethers(t, root, "hole", "/p/a/deep=out deep|/p/a=/more", "/p/b=out b|/p=/providers")
	newTetherRealm(t, root, "both", `{"/llm":"/providers/a","/llm/x":"/providers/b"}`)
	wantTethers(t, root, "both", "/llm=out a|/llm=/providers/a", "/llm/x=out b|/llm/x=/providers/b")
	newTetherRealm(t, root, "renamed", `{"/models/remote":"/providers"}`)
	wantTethers(t, root, "renamed", "/models/remote/a=out a|/models/remote=/providers", "/models/remote/b=out b|/models/remote=/providers")
	a := mustCall(t, root, "POST", realmSvc+"/New", `{"name":"x","tethers":{"/p":"/providers","/p/a":"/more","/p/b":"/more"}}`)
	wantCodeOf(t, a, http.StatusNotFound, service.NotFound)
	if m := messageOf(a); !strings.Contains(m, "/p=/providers") || !strings.Contains(m, "no tether at /providers or below it, or a longer bind takes each one") {
		t.Errorf("the refusal is %q", m)
	}
}

// The root takes the text of a tether under a path, and no path below
// another.
func TestTheRootRefusesAMalformedTether(t *testing.T) {
	_, root := newTetherLinker(t, newFakeRunner(), nil, map[string]string{"/kept": "out kept"})
	many := map[string]string{}
	for i := range maxRules {
		many[fmt.Sprintf("/w%d", i)] = "out w"
	}
	long := "out " + strings.Repeat("a", runner.MaxRuleText-4)
	giveTethers(t, root, map[string]string{"/long": long, "/in": "in x from host", "/eq": "out a=b"})
	for _, c := range []struct{ tethers, want string }{
		{`{"a":"out a"}`, `"a" is no path of a tether`},
		{`{"/":"out a"}`, `"/" is no path of a tether`},
		{`{"/a b":"out a"}`, `"/a b" is no path of a tether`},
		{`{"./a":"out a"}`, `"./a" is no path of a tether`},
		{`{"/a":"/kept"}`, "the root takes the text of a tether, such as `out tls to api.example.com:443`"},
		{`{"/a":"tls to x"}`, `starts with "in " or "out "`},
		{`{"/a":"out"}`, `starts with "in " or "out "`},
		{`{"/a":"out a\u0001"}`, "printable ASCII"},
		{`{"/a":"out é"}`, "printable ASCII"},
		{`{"/a":"out a, out b"}`, "a semicolon goes between two rules"},
		{`{"/a":"` + long + `a"}`, "at most 1024 bytes"},
		{`{"/a":"out a","/a/b/c":"out c"}`, "the root holds /a and /a/b/c below it"},
		{`{"/kept/b":"out b"}`, "the root holds /kept and /kept/b below it"},
		{jsonOf(many), fmt.Sprintf("the root holds at most %d rules of tethers", maxRules)},
	} {
		if m := refused(t, root, `{"tethers":`+c.tethers+`}`); !strings.Contains(m, c.want) {
			t.Errorf("%s: the message is %q, want %q", c.tethers, m, c.want)
		}
	}
	wantTethers(t, root, "", "/eq=out a=b", "/in=in x from host", "/kept=out kept", "/long="+long)
	// The bound is of the paths of the root, the call's and those it keeps.
	a := mustCall(t, root, "POST", realmSvc+"/Bind", `{"exact":true,"images":{"img":"localhost/img"},"tethers":`+jsonOf(many)+`}`)
	if a.status != http.StatusOK {
		t.Fatalf("%d paths: answer %d %s", maxRules, a.status, a.body)
	}
}

// A realm below gives a path of its own and a path of the realm above, and
// holds at most 64 rules.
func TestARealmBelowRefusesAMalformedTether(t *testing.T) {
	// 32 paths below one prefix: two binds of it give 64, and one more path
	// passes the bound.
	tethers := map[string]string{"/one": "out one"}
	for i := range 32 {
		tethers[fmt.Sprintf("/many/w%02d", i)] = "out w"
	}
	_, root := newTetherLinker(t, newFakeRunner(), nil, tethers)
	newTetherRealm(t, root, "top", `{"/many":"/many","/one":"/one"}`)
	const command = "`sealab realm bind --tether NAME='out tls to HOST:443'`"
	for _, c := range []struct {
		realm, tethers, want string
		status               int
		code                 string
		// command says that the message gives the command for the host.
		command bool
	}{
		{"x", `{"a":"/many"}`, `"a" is no path of a tether`, 400, service.InvalidArgument, false},
		{"x", `{"/a":"many"}`, "a realm takes a path of the realm above", 400, service.InvalidArgument, true},
		{"x", `{"/a":"out a"}`, "a realm takes a path of the realm above", 400, service.InvalidArgument, true},
		{"top/x", `{"/a":"out a"}`, "a realm takes a path of the realm above", 400, service.InvalidArgument, false},
		{"x", `{"/a":"/none"}`, "/a=/none", 404, service.NotFound, false},
		{"top/x", `{"/a":"/many/w99"}`, "no tether at /many/w99 or below it", 404, service.NotFound, false},
		{"x", `{"/a":"/many","/b":"/many","/c":"/one"}`, fmt.Sprintf("a realm holds at most %d rules", maxRules), 400, service.InvalidArgument, false},
		{"top/x", `{"/a":"/many","/b":"/many","/c":"/one"}`, fmt.Sprintf("a realm holds at most %d rules", maxRules), 400, service.InvalidArgument, false},
	} {
		answers := []answer{mustCall(t, root, "POST", realmSvc+"/New", `{"name":"`+c.realm+`","tethers":`+c.tethers+`}`)}
		// A Bind of top takes its paths from the root, as New of x does.
		if c.realm == "x" {
			answers = append(answers, mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"top","exact":true,"tethers":`+c.tethers+`}`))
		}
		for _, a := range answers {
			wantCodeOf(t, a, c.status, c.code)
			m := messageOf(a)
			if !strings.Contains(m, c.want) || strings.Contains(m, command) != c.command {
				t.Errorf("%s: the message is %q, want %q, and the command: %v", c.tethers, m, c.want, c.command)
			}
		}
	}
	// 64 paths are taken.
	newTetherRealm(t, root, "full", `{"/a":"/many","/b":"/many"}`)
}

// A Bind merges the tethers, and exact replaces them. A realm's own Bind takes
// none.
func TestABindMergesTheTethersAndExactReplacesThem(t *testing.T) {
	l, root := newTetherLinker(t, newFakeRunner(), nil, map[string]string{"/a": "out a", "/b": "out b"})
	id := newWords(t, root, `{"name":"top","bind":["/sys/realm"],"tethers":{"/a":"/a"}}`, "img")
	callOK(t, root, realmSvc+"/Bind", `{"realm":"top","tethers":{"/b":"/b"}}`)
	// A later Bind merges with what the earlier one left.
	callOK(t, root, realmSvc+"/Bind", `{"realm":"top","env":{"A":"1"}}`)
	wantTethers(t, root, "top", "/a=out a|/a=/a", "/b=out b|/b=/b")
	if rec := readRecordMap(t, l, id); !jsonEqual(rec["tethers"], map[string]string{"/a": "/a", "/b": "/b"}) {
		t.Errorf("the record is %v", rec)
	}
	callOK(t, root, realmSvc+"/Bind", `{"realm":"top","exact":true,"images":{"img":"img"},"bind":["/sys/realm"],"tethers":{"/c":"/b"}}`)
	wantTethers(t, root, "top", "/c=out b|/c=/b")
	task := socketCaller(socketOf(l.dir, spawnIn(t, root, `{"realm":"top","image":"img"}`)))
	if m := refused(t, task, `{"tethers":{"/d":"/c"}}`); !strings.Contains(m, "the call gives tethers") {
		t.Errorf("the message is %q", m)
	}
}

// tetherTree has the root with /providers/a, /providers/b and /other/z, the
// realm top with /providers, top/mid with it as /p, top/mid/low with it as /q,
// the realm one with /providers/a alone, and the realm aside with /other.
func tetherTree(t *testing.T, fr *fakeRunner, mod func(*Config)) (*Linker, caller) {
	t.Helper()
	l, root := newTetherLinker(t, fr, mod, map[string]string{"/providers/a": "out a", "/providers/b": "out b", "/other/z": "out z"})
	newTetherRealm(t, root, "top", `{"/providers":"/providers"}`)
	newTetherRealm(t, root, "top/mid", `{"/p":"/providers"}`)
	newTetherRealm(t, root, "top/mid/low", `{"/q":"/p"}`)
	newTetherRealm(t, root, "one", `{"/a":"/providers/a"}`)
	newTetherRealm(t, root, "aside", `{"/o":"/other"}`)
	return l, root
}

// A tether that the root or a realm between adds below a prefix reaches each
// realm below it, while tasks run there.
func TestAnAddedTetherReachesEachRealmBelowAPrefix(t *testing.T) {
	fr := newFakeRunner()
	l, root := tetherTree(t, fr, nil)
	spawnIn(t, root, `{"realm":"top","image":"img"}`)
	spawnIn(t, root, `{"realm":"top/mid/low","image":"img"}`)
	giveTethers(t, root, map[string]string{"/providers/c": "out c"})
	wantTethers(t, root, "top/mid/low", "/q/a=out a", "/q/b=out b", "/q/c=out c")
	// The Bind of top adds a path below the prefix that mid takes.
	callOK(t, root, realmSvc+"/Bind", `{"realm":"top","tethers":{"/providers/z":"/other/z"}}`)
	check := func(l *Linker) {
		t.Helper()
		root := rootCaller(l)
		wantTethers(t, root, "top/mid", "/p/a=out a", "/p/b=out b", "/p/c=out c", "/p/z=out z")
		wantTethers(t, root, "top/mid/low", "/q/a=out a", "/q/b=out b", "/q/c=out c", "/q/z=out z")
	}
	check(l)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	check(relink(t, fr, l, nil))
}

// A Bind of a realm between that changes a text, or takes a path away, waits for
// the tasks. One that leads a path to the same text is taken at once.
func TestABindThatChangesATetherWaitsForTheTasks(t *testing.T) {
	l, root := tetherTree(t, newFakeRunner(), nil)
	giveTethers(t, root, map[string]string{"/same": "out a"})
	spawnIn(t, root, `{"realm":"top/mid/low","image":"img"}`)
	for _, c := range []string{
		`{"/providers/a":"/other/z"}`,
		// The longer bind takes /providers/a from the prefix and gives it
		// nothing of the same name.
		`{"/providers/a":"/other"}`,
	} {
		if m := refused(t, root, `{"realm":"top","tethers":`+c+`}`); !strings.Contains(m, "the realm top/mid/low") || !strings.Contains(m, "tethers") {
			t.Errorf("%s: the refusal is %q", c, m)
		}
	}
	callOK(t, root, realmSvc+"/Bind", `{"realm":"top","tethers":{"/providers/a":"/same"}}`)
	wantTethers(t, root, "top/mid/low", "/q/a=out a", "/q/b=out b")
	// The record takes the bind, though the tethers are the same.
	id := callOK(t, root, realmSvc+"/Show", `{"realm":"top"}`)["id"].(string)
	if rec := readRecordMap(t, l, id); !jsonEqual(rec["tethers"], map[string]string{"/providers": "/providers", "/providers/a": "/same"}) {
		t.Errorf("the record of top is %v", rec)
	}
}

// A changed text and a removal wait for each task and daemon of a realm that
// holds the path, at any depth, and for no other.
func TestAChangeOfATetherOfTheRootWaitsForTheTasksThatHoldIt(t *testing.T) {
	fr := newFakeRunner()
	_, root := tetherTree(t, fr, nil)
	spawnIn(t, root, `{"realm":"aside","image":"img"}`)
	spawnIn(t, root, `{"realm":"one","image":"img"}`)
	// No task holds /providers/b.
	giveTethers(t, root, map[string]string{"/providers/b": "out b2"})
	low := spawnIn(t, root, `{"realm":"top/mid/low","image":"img"}`)
	const keeps = `"images":{"img":"localhost/img"},"tethers":{"/providers/a":"out a","/other/z":"out z"}`
	for _, body := range []string{`{"tethers":{"/providers/b":"out b3"}}`, `{"exact":true,` + keeps + `}`} {
		if m := refused(t, root, body); !strings.Contains(m, low) || !strings.Contains(m, "the realm top/mid/low") {
			t.Errorf("%s: the refusal is %q", body, m)
		}
	}
	callOK(t, root, taskSvc+"/Stop", `{"realm":"top/mid/low","task":"`+low+`"}`)
	callOK(t, root, taskSvc+"/NewDaemon", `{"name":"live","realm":"top/mid","image":"img"}`)
	if m := refused(t, root, `{"tethers":{"/providers/b":"out b3"}}`); !strings.Contains(m, "the daemon live") {
		t.Errorf("the refusal is %q", m)
	}
	callOK(t, root, taskSvc+"/StopDaemon", `{"daemon":"live","realm":"top/mid"}`)
	// The stop answers a moment before the Linker lets go of the task.
	waitFor(t, func() bool {
		return mustCall(t, root, "POST", realmSvc+"/Bind", `{"exact":true,`+keeps+`}`).status == http.StatusOK
	})
	// Each realm below then holds less.
	wantTethers(t, root, "top/mid/low", "/q/a=out a")
}

// A removal that is not yet landed still holds what its tasks hold.
func TestAChangeOfATetherWaitsForARemovalThatHasNotLanded(t *testing.T) {
	fr := newFakeRunner()
	_, root := tetherTree(t, fr, quickRetries)
	spawnIn(t, root, `{"realm":"one","image":"img"}`)
	fail := func(err error) {
		fr.mu.Lock()
		defer fr.mu.Unlock()
		fr.removeErr = err
	}
	fail(errDown)
	callOK(t, root, realmSvc+"/Remove", `{"realm":"one"}`)
	const change = `{"tethers":{"/providers/a":"out a2"}}`
	refused(t, root, change)
	fail(nil)
	waitFor(t, func() bool {
		return mustCall(t, root, "POST", realmSvc+"/Bind", change).status == http.StatusOK
	})
}

// A removal that leaves a bind of a realm below with no path is refused.
func TestARemovalThatLeavesABindWithNoTetherIsRefused(t *testing.T) {
	_, root := tetherTree(t, newFakeRunner(), nil)
	m := refused(t, root, `{"exact":true,"images":{"img":"localhost/img"},"tethers":{"/providers/a":"out a","/providers/b":"out b"}}`)
	if !strings.Contains(m, "the realm aside below would lose what it holds") || !strings.Contains(m, "/o=/other") {
		t.Errorf("the refusal is %q", m)
	}
}

// A tether that the root adds below a prefix can take a realm that holds the
// prefix over its bound, and is then refused.
func TestAnAddedTetherThatPassesTheBoundOfARealmIsRefused(t *testing.T) {
	tethers := map[string]string{}
	for i := range 32 {
		tethers[fmt.Sprintf("/many/w%02d", i)] = "out w"
	}
	_, root := newTetherLinker(t, newFakeRunner(), nil, tethers)
	newTetherRealm(t, root, "twice", `{"/a":"/many","/b":"/many"}`)
	if m := refused(t, root, `{"tethers":{"/many/more":"out more"}}`); !strings.Contains(m, "the realm twice") || !strings.Contains(m, "at most 64 rules") {
		t.Errorf("the refusal is %q", m)
	}
}

// A Bind of a realm between that adds a tether can take a realm below over
// its bound through a prefix, and is then refused.
func TestATetherThatABindAddsPastTheBoundOfARealmBelowIsRefused(t *testing.T) {
	tethers := map[string]string{"/more": "out more"}
	for i := range 32 {
		tethers[fmt.Sprintf("/many/w%02d", i)] = "out w"
	}
	_, root := newTetherLinker(t, newFakeRunner(), nil, tethers)
	newTetherRealm(t, root, "top", `{"/m":"/many"}`)
	newTetherRealm(t, root, "top/low", `{"/a":"/m","/b":"/m"}`)
	held := func() []string {
		return tethersOf(t, mustCall(t, root, "POST", realmSvc+"/Show", `{"realm":"top/low"}`).body)
	}
	before := held()
	m := refused(t, root, `{"realm":"top","tethers":{"/m/more":"/more"}}`)
	if !strings.Contains(m, "the realm top/low below") || !strings.Contains(m, "at most 64 rules") {
		t.Errorf("the refusal is %q", m)
	}
	if after := held(); len(after) != 64 || !slices.Equal(after, before) {
		t.Errorf("the tethers of top/low are %q, and were %q", after, before)
	}
}

// A record whose bind gives no path is held at a restore.
func TestARecordWhoseTethersGiveNothingIsHeld(t *testing.T) {
	fr := newFakeRunner()
	l, root := newTetherLinker(t, fr, nil, map[string]string{"/a": "out a"})
	id := newTetherRealm(t, root, "top", `{"/a":"/a"}`)
	newTetherRealm(t, root, "kept", `{"/a":"/a"}`)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	putRecord(t, l, id, map[string]any{"tethers": map[string]string{"/a": "/none"}})
	l = relink(t, fr, l, nil)
	wantCodeOf(t, mustCall(t, rootCaller(l), "POST", realmSvc+"/Show", `{"realm":"top"}`), http.StatusNotFound, service.NotFound)
	readRecordMap(t, l, id)
	wantTethers(t, rootCaller(l), "kept", "/a=out a|/a=/a")
}

// A record of the root with a bad tether is held, as with a bad word.
func TestARecordOfTheRootWithABadTetherIsHeld(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTetherLinker(t, fr, nil, map[string]string{"/a": "out a"})
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	putRecord(t, l, rootRecordID, map[string]any{"tethers": map[string]string{"/a": "bad"}})
	l = relink(t, fr, l, nil)
	wantTethers(t, rootCaller(l), "")
	wantCodeOf(t, mustCall(t, rootCaller(l), "POST", realmSvc+"/Bind", `{"tethers":{"/a":"out a"}}`), http.StatusInternalServerError, service.Internal)
}

// The descriptions of New and Bind give the bound of the paths, and the
// descriptions of the two services say which task has tethers.
func TestTheDescriptionsSayTheTethers(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	var d struct {
		Description string
		Endpoints   []struct {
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
	text := map[string]string{"the service": d.Description, "about": about}
	for _, e := range d.Endpoints {
		text[e.Name] = e.Description
		for name, p := range e.InputSchema.Properties {
			text[e.Name+" "+name] = p.Description
		}
	}
	d.Endpoints = nil
	if err := json.Unmarshal(mustCall(t, rootCaller(l), "GET", "/"+TaskService, "").body, &d); err != nil {
		t.Fatal(err)
	}
	text["the task service"] = d.Description
	for _, e := range d.Endpoints {
		text["task "+e.Name] = e.Description
		for name, p := range e.InputSchema.Properties {
			text["task "+e.Name+" "+name] = p.Description
		}
	}
	if !strings.Contains(text["Bind"], "when a call adds or changes a tether on a host with no sealab-tether") {
		t.Errorf("Bind does not say what a host with no sealab-tether refuses")
	}
	for where, want := range map[string]string{
		"the service":            "A task of the realm whose start gives no network has the realm's tethers",
		"about":                  "A task of the realm whose start gives no network has the realm's tethers",
		"the task service":       "A start that gives none gives the task the realm's tethers",
		"task Spawn network":     "When absent, the task has its realm's tethers",
		"task NewDaemon network": "each task has the tethers that the realm holds at its start",
		"task Spawn":             "the host has no sealab-tether",
		"List":                   "with tethered when it holds a tether now",
		"task List":              "A task that started with a tether has tethered",
		"task ListDaemons":       "with tethered when its start names no network and its realm holds a tether",
		"New networks":           "a task that gives none has the realm's tethers",
		"New tethers":            fmt.Sprintf("At most %d rules", maxRules),
		"New":                    "A prefix also gives what is added below it later.",
		"Show":                   "its tethers",
		"Bind":                   fmt.Sprintf("After Bind, the realm's tethers may hold at most %d rules.", maxRules),
		"Bind tethers":           "A prefix also gives what is added below it later.",
		"Bind realm":             "and on the host images, networks, devices and tethers too",
		"Bind exact":             "each word and each tether of the root that it does not give goes too",
	} {
		if !strings.Contains(text[where], want) {
			t.Errorf("%s does not say %q", where, want)
		}
	}
	// A tether is a text of one or more rules, and each bound counts rules.
	for where, want := range map[string]string{
		"the service":  "each a path with a text of one or more rules",
		"about":        `with the rules of the tether as "text"`,
		"New tethers":  "At most 64 rules, counted after the prefixes are read",
		"Bind":         "A rule that is added to a tether is a change of it",
		"Bind tethers": `each path with the text of one tether as its source: one rule or more, with ";" between two`,
	} {
		if !strings.Contains(text[where], want) {
			t.Errorf("%s does not say %q", where, want)
		}
	}
}

// A realm whose removal has not landed follows no change, so a Bind above it can
// leave it with tethers that no longer resolve. A change of the root's tethers
// then counts as one that changes what its tasks hold.
func TestTethersThatDoNotResolveCountAsChanged(t *testing.T) {
	tethers := map[string]string{"/more": "out more"}
	for i := range 32 {
		tethers[fmt.Sprintf("/many/w%02d", i)] = "out w"
	}
	fr := newFakeRunner()
	_, root := newTetherLinker(t, fr, quickRetries, tethers)
	newTetherRealm(t, root, "top", `{"/m":"/many"}`)
	newTetherRealm(t, root, "top/low", `{"/a":"/m","/b":"/m"}`)
	spawnIn(t, root, `{"realm":"top/low","image":"img"}`)
	fr.mu.Lock()
	fr.removeErr = errDown
	fr.mu.Unlock()
	callOK(t, root, realmSvc+"/Remove", `{"realm":"top/low"}`)
	// The realm is closing, so this Bind does not check it, and it would now
	// hold 66 paths.
	callOK(t, root, realmSvc+"/Bind", `{"realm":"top","tethers":{"/m/more":"/more"}}`)
	tethers["/many/w00"] = "out w2"
	delete(tethers, "/many/w31")
	before := tethersOf(t, mustCall(t, root, "GET", "/", "").body)
	m := refused(t, root, `{"exact":true,"images":{"img":"localhost/img"},"tethers":`+jsonOf(tethers)+`}`)
	if !strings.Contains(m, "the realm top/low") || !strings.Contains(m, "tether") {
		t.Errorf("the refusal is %q", m)
	}
	if after := tethersOf(t, mustCall(t, root, "GET", "/", "").body); !slices.Equal(after, before) {
		t.Errorf("the tethers of the root are %q, and were %q", after, before)
	}
}
