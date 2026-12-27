package linker

// The tests of a bind below a server that a realm holds through a lent set.
// Such a path answers as the same path answers the realm that holds the bind,
// but for the left side that the caller wrote.

import (
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// lentBelowFixture is belowFixture where test.A describes v1, and the daemon pear is stopped.
func lentBelowFixture(t *testing.T) *belowFixture {
	t.Helper()
	f := newBelowFixture(t)
	f.daemonIn(t, "peers", "pear", "pear")
	callOK(t, f.root, taskSvc+"/StopDaemon", `{"realm":"peers","daemon":"pear"}`)
	f.l.host.(*fakeHost).put(serviceA, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method != http.MethodGet:
			io.WriteString(w, r.URL.Path)
		case r.URL.Path == "/"+serviceA+"/v1" || r.URL.Path == "/"+serviceA:
			io.WriteString(w, description(serviceA))
		default:
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"code":"not_found","message":"test.A has no such path"}`)
		}
	}))
	return f
}

// drainSpans takes the spans of a test that reads none: its calls make more
// than the receiver holds, and Close sends what waits.
func drainSpans(t *testing.T, f *belowFixture) {
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	go func() {
		for {
			select {
			case <-f.telemetry:
			case <-done:
				return
			}
		}
	}()
}

// side is one realm and the path there of what a test compares.
type side struct {
	realm, id string
	task      caller
}

// lentPair is a path of a realm that holds binds below servers, and the path of
// a realm below that leads there through lent sets.
type lentPair struct {
	above, below         side
	abovePath, belowPath string
	// aboveLeft is the left side of the path of above, and belowLeft that of
	// below.
	aboveLeft, belowLeft string
}

// asAbove writes text, which the realm below got, with the left side of the
// realm above.
func (p lentPair) asAbove(text string) string {
	text = regexp.MustCompile(`"`+regexp.QuoteMeta(p.belowLeft)+`(["/])`).ReplaceAllString(text, `"`+p.aboveLeft+`$1`)
	return strings.ReplaceAll(text, p.belowPath, p.abovePath)
}

// explainedEnd is what Explain says of a path, apart from the way there.
func (p lentPair) explainedEnd(a answer) string {
	var out explainOutput
	var e struct{ Code string }
	if a.status != http.StatusOK {
		json.Unmarshal(a.body, &e)
		return e.Code
	}
	json.Unmarshal(a.body, &out)
	// Each realm names the right side of its own first bind.
	if _, why, ok := strings.Cut(out.Reason, " leads to nothing: "); ok {
		out.Reason = why
	}
	if _, why, ok := strings.Cut(out.Reason, " goes on below a server "); ok {
		out.Reason = why
	}
	out.Steps = nil
	b, _ := json.Marshal(out)
	return string(b)
}

// compare fails the test unless a call, a GET, a GET of the host and each
// Explain of the path give the same from both sides.
func (p lentPair) compare(t *testing.T, root caller) {
	t.Helper()
	check := func(what, above, below string) {
		t.Helper()
		if above != below {
			t.Errorf("%s of %s from %s gives %s, and of %s from %s %s", what, p.belowPath, p.below.realm, below, p.abovePath, p.above.realm, above)
		}
	}
	show := func(a answer) string {
		return fmt.Sprintf("%d %s", a.status, strings.TrimSpace(string(a.body)))
	}
	for _, method := range []string{"POST", "GET"} {
		check(method, show(mustCall(t, p.above.task, method, p.abovePath, `{}`)),
			p.asAbove(show(mustCall(t, p.below.task, method, p.belowPath, `{}`))))
	}
	check("GET of the host", show(mustCall(t, root, "GET", "/@"+p.above.id+":"+p.abovePath[1:], "")),
		p.asAbove(show(mustCall(t, root, "GET", "/@"+p.below.id+":"+p.belowPath[1:], ""))))
	body := func(realm, path string) string { return `{"realm":"` + realm + `","path":"` + path + `"}` }
	check("Explain of the host", p.explainedEnd(mustCall(t, root, "POST", realmSvc+"/Explain", body(p.above.realm, p.abovePath))),
		p.asAbove(p.explainedEnd(mustCall(t, root, "POST", realmSvc+"/Explain", body(p.below.realm, p.belowPath)))))
}

// ownExplain compares whether Explain of each side by its own task refuses the
// path. Such an Explain ends at the maker's bind, so it says no more.
func (p lentPair) ownExplain(t *testing.T) {
	t.Helper()
	ask := func(c caller, path string) int {
		return mustCall(t, c, "POST", realmSvc+"/Explain", `{"path":"`+path+`"}`).status
	}
	if above, below := ask(p.above.task, p.abovePath), ask(p.below.task, p.belowPath); above != below {
		t.Errorf("Explain of %s by a task of %s answers %d, and of %s by a task of %s %d", p.belowPath, p.below.realm, below, p.abovePath, p.above.realm, above)
	}
}

func (f *belowFixture) side(t *testing.T, realm, bind string) side {
	t.Helper()
	body := `{"name":"` + realm + `","bind":{` + bind + `"/sys/realm":"/sys/realm"}}`
	id := newNamed(t, f.root, body)
	return side{realm: realm, id: id, task: f.taskIn(t, realm)}
}

const lentBinds = `"/s/z":"/peers/apple/described","/s/d":"/peers/apple/v1.0","/s/m":"/peers/apple/my-app","/s/h":"/test.A/v1",`

// A bind below a server answers through one lent set and through two as it
// answers the realm that holds it, also when the first part below the server
// has not the form of an endpoint.
func TestABindBelowAServerThroughALentSet(t *testing.T) {
	f := lentBelowFixture(t)
	drainSpans(t, f)
	c := f.side(t, "c", lentBinds)
	d := f.side(t, "c/d", `"/t":"/s",`)
	e := f.side(t, "c/d/e", `"/u":"/t",`)
	for _, below := range []struct {
		side side
		left string
	}{{d, "/t"}, {e, "/u"}} {
		for _, name := range []string{"/z", "/d", "/m", "/h"} {
			for _, rest := range []string{"", "/foo", "/.foo", "/my-app"} {
				p := lentPair{above: c, below: below.side, abovePath: "/s" + name + rest, belowPath: below.left + name + rest, aboveLeft: "/s", belowLeft: below.left}
				p.compare(t, f.root)
				p.ownExplain(t)
			}
		}
		set := lentPair{above: c, below: below.side, abovePath: "/s", belowPath: below.left, aboveLeft: "/s", belowLeft: below.left}
		set.compare(t, f.root)
	}
	// The pairs compare equal answers, so hold what they are too.
	reaches(t, d.task, "/t/d", "/apple/v1.0")
	reaches(t, e.task, "/u/m/foo", "/apple/my-app/foo")
	if a := mustCall(t, f.root, "GET", "/@"+d.id+":t/z", ""); a.status != http.StatusOK || !strings.Contains(string(a.body), "x.example/described/v1") {
		t.Errorf("GET of the host of t/z answers %d %s", a.status, a.body)
	}
	if a := mustCall(t, e.task, "GET", "/u/h", ""); a.status != http.StatusOK || !strings.Contains(string(a.body), `"service":"/u/h"`) {
		t.Errorf("GET /u/h answers %d %s", a.status, a.body)
	}
}

// The line and the span of a call name the path down to the left side of the
// bind that goes on below the server.
func TestTheLineAndTheSpanOfACallThroughALentSet(t *testing.T) {
	f := lentBelowFixture(t)
	f.side(t, "c", lentBinds)
	d := f.side(t, "c/d", `"/t":"/s",`)
	e := f.side(t, "c/d/e", `"/u":"/t",`)
	reaches(t, d.task, "/t/z/foo", "/apple/described/foo")
	reaches(t, e.task, "/u/h", "/"+serviceA+"/v1")
	want := map[string]string{"t/z": "foo", "u/h": ""}
	wantCallLines(t, f.log, want)
	seen := map[string]bool{}
	deadline := time.After(3 * time.Second)
	for len(seen) < len(want) {
		select {
		case s := <-f.telemetry:
			for _, sp := range s.spans {
				name, _ := attrValue(sp, "sealab.service")["stringValue"].(string)
				if endpoint, ok := want[name]; ok {
					seen[name] = true
					if got, _ := attrValue(sp, "sealab.endpoint")["stringValue"].(string); got != endpoint {
						t.Errorf("the span of %s names the endpoint %v, want %q", name, got, endpoint)
					}
				}
			}
		case <-deadline:
			t.Fatalf("spans of %v, want of %v", seen, want)
		}
	}
}

// sealed returns c, which fails the test when an answer holds one of names, the
// names of the services of the host, or a path at or below one of lefts, the
// left sides of the realms above the caller's.
func sealed(t *testing.T, c caller, realm string, names, lefts []string) caller {
	forms := make([]string, 0, len(names)+len(lefts))
	for _, name := range names {
		forms = append(forms, regexp.QuoteMeta(name)+`\b`)
	}
	for _, left := range lefts {
		forms = append(forms, `(^|[\s"'(])`+regexp.QuoteMeta(left)+`($|[\s"'),:;/.])`)
	}
	held := regexp.MustCompile(strings.Join(forms, "|"))
	return func(method, path, body string) (answer, error) {
		a, err := c(method, path, body)
		if found := held.FindString(string(a.body)); found != "" {
			t.Errorf("%s %s of %s answers %d %s, which holds %q", method, path, realm, a.status, a.body, found)
		}
		return a, err
	}
}

// lentTree is what one tree of the random test binds, lends and asks.
type lentTree struct {
	// binds are the binds of the realm at the top, but for the local one.
	// local is the right side of that one, and is empty in a tree without it.
	// daemon says that the realm below that side has the daemon q.
	binds  []string
	local  string
	daemon bool
	// The first realm below binds lent as left, and second of it as /own.
	// deeper counts the realms below that one.
	lent, second, left string
	deeper             int
	// The last realm below asks paths, which are below lent. ownRest is below
	// second.
	paths   []string
	ownRest string
}

// drawLentTree draws the next tree of r.
func drawLentTree(r *rand.Rand) lentTree {
	pick := func(from []string) string { return from[r.IntN(len(from))] }
	// The key l is for the maker's local bind.
	keys := []string{"a", "b", "c/x", "c/y", "l"}
	rights := []string{
		"/peers/apple/described", "/peers/apple/v1.0", "/peers/apple/my-app", "/peers/apple/set",
		"/peers/apple/set/leaf", "/peers/apple/described/x", "/peers/apple/none", "/peers/apple",
		"/peers/apple/set/leaf/x", "/peers/apple/a/b/c", "/peers/apple/Cap", "/peers/apple/sealab.task",
		"/peers/apple/a-b-c", "/peers/apple/" + longPart,
		"/peers/pear", "/peers/pear/my-app", "/peers/pear/a/b/c", "/peers", "/peers/none",
		"/test.A", "/test.A/v1", "/test.A/none", "/test.A/v1/a/b",
	}
	rests := []string{"", "", "/foo", "/.foo", "/my-app", "/leaf", "/press/x", "/x/.foo", "/apple", "/apple/v1.0",
		"/a/b/c", "/x/.foo/y", "/Cap", "/sealab.task", "/a-b-c/1", "/apple/my-app/1"}
	var tree lentTree
	var bound []string
	for _, k := range keys {
		if r.IntN(2) == 0 {
			bound = append(bound, k)
		}
	}
	if len(bound) == 0 {
		bound = []string{pick(keys)}
	}
	for _, k := range bound {
		if k != "l" {
			tree.binds = append(tree.binds, `"/s/`+k+`":"`+pick(rights)+`",`)
		}
	}
	// A daemon is there in half of the trees with a local bind.
	if slices.Contains(bound, "l") {
		tree.local = "./r"
		if r.IntN(2) == 0 {
			tree.daemon = true
			tree.local = pick([]string{"./r", "./r/q", "./r/q/a/b/c"})
		}
	}
	// The set that is lent is /s, or /s/c when a bind is below it.
	tree.lent = "/s"
	if r.IntN(3) == 0 && slices.ContainsFunc(bound, func(k string) bool { return strings.HasPrefix(k, "c/") }) {
		tree.lent = "/s/c"
	}
	var names []string
	for _, k := range bound {
		if rel, ok := strings.CutPrefix("/s/"+k, tree.lent); ok && strings.HasPrefix(rel, "/") {
			names = append(names, rel)
		}
	}
	// The first realm below also binds one name of the set on its own.
	tree.second = pick(names)
	names = append(names, "/nothing", "/c")
	tree.left = pick([]string{"/t", "/y/w"})
	tree.deeper = r.IntN(3)
	for range 6 {
		tree.paths = append(tree.paths, pick(names)+pick(rests))
	}
	tree.ownRest = pick(rests)
	return tree
}

// check makes the realms of the tree below c<i>, fails the test unless they
// answer below as above, and removes them.
func (tree lentTree) check(t *testing.T, f *belowFixture, i int, hostNames []string) {
	t.Helper()
	name := fmt.Sprintf("c%d", i)
	c := f.side(t, name, strings.Join(tree.binds, ""))
	made := []string{name}
	binds := tree.binds
	// The local bind is made after the realm below, which it names.
	if tree.local != "" {
		f.realms(t, name+"/r")
		made = append(made, name+"/r")
		if tree.daemon {
			f.daemonIn(t, name+"/r", "q", "q")
		}
		b := `"/s/l":"` + tree.local + `"`
		binds = append(slices.Clip(binds), b)
		callOK(t, f.root, realmSvc+"/Bind", `{"realm":"`+name+`","bind":{`+b+`}}`)
	}
	c.task = sealed(t, c.task, name, hostNames, []string{"/peers"})

	lent, second, left := tree.lent, tree.second, tree.left
	above := []string{"/peers", "/s"}
	first := f.side(t, name+"/d", `"`+left+`":"`+lent+`","/own":"`+lent+second+`",`)
	first.task = sealed(t, first.task, first.realm, hostNames, above)
	made = append(made, first.realm)
	below, belowLeft := first, left
	above = append(above, left, "/own")
	for _, next := range []struct{ name, left string }{{"/e", "/u"}, {"/f", "/down"}}[:tree.deeper] {
		below = f.side(t, below.realm+next.name, `"`+next.left+`":"`+belowLeft+`",`)
		below.task = sealed(t, below.task, below.realm, hostNames, above)
		made = append(made, below.realm)
		belowLeft = next.left
		above = append(above, next.left)
	}
	pair := func(below side, aboveLeft, belowLeft, rel string) lentPair {
		return lentPair{above: c, below: below, abovePath: aboveLeft + rel, belowPath: belowLeft + rel, aboveLeft: aboveLeft, belowLeft: belowLeft}
	}
	// A task's Explain follows its own local bind, and ends at its maker's
	// bind. At /s/l, c and the realm below so know different things.
	ownExplain := func(p lentPair) {
		if p.abovePath != "/s/l" && !strings.HasPrefix(p.abovePath, "/s/l/") {
			p.ownExplain(t)
		}
	}
	for _, path := range tree.paths {
		p := pair(below, lent, belowLeft, path)
		p.compare(t, f.root)
		ownExplain(p)
	}
	pair(below, lent, belowLeft, "").compare(t, f.root)
	for _, rest := range []string{"", tree.ownRest} {
		p := pair(first, lent+second, "/own", rest)
		p.compare(t, f.root)
		ownExplain(p)
	}
	for _, s := range []side{c, first, below} {
		mustCall(t, s.task, "GET", "/", "")
	}
	for _, realm := range slices.Backward(made) {
		callOK(t, f.root, realmSvc+"/Remove", `{"realm":"`+realm+`"}`)
	}
	if t.Failed() {
		t.Fatalf("the binds %v, %s lent as %s to %s, and %s as /own", binds, lent, belowLeft, below.realm, lent+second)
	}
}

// Random trees of binds below servers, each lent as a set through one to three
// realms, answer below as they answer above. No answer to a realm names a
// service of the host or a left side from above it.
//
// All trees come from one seed. The parts run at the same time, each in a
// fixture of its own: one after another, the trees take many minutes with the
// race detector.
func TestLentSetsOfBindsBelowServersAnswerAsAbove(t *testing.T) {
	if testing.Short() {
		t.Skip("200 trees")
	}
	const seed1, seed2, parts = 3, 4, 8
	r := rand.New(rand.NewPCG(seed1, seed2))
	trees := make([]lentTree, 200)
	for i := range trees {
		trees[i] = drawLentTree(r)
	}
	for part := range parts {
		t.Run(fmt.Sprintf("part%d", part), func(t *testing.T) {
			t.Parallel()
			f := lentBelowFixture(t)
			drainSpans(t, f)
			// The service answers without its own name, so that the name in
			// an answer is the Linker's.
			f.l.host.(*fakeHost).put(serviceA, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				below := strings.TrimPrefix(r.URL.Path, "/"+serviceA)
				switch {
				case r.Method != http.MethodGet:
					io.WriteString(w, "host "+below)
				case below == "/v1" || below == "":
					io.WriteString(w, description(serviceA))
				default:
					w.WriteHeader(http.StatusNotFound)
					io.WriteString(w, `{"code":"not_found","message":"the service has no such path"}`)
				}
			}))
			hostNames, err := f.l.host.Names()
			if err != nil {
				t.Fatal(err)
			}
			for i := part; i < len(trees); i += parts {
				// A failure ends the part, and its last line names the tree.
				func() {
					defer func() {
						if t.Failed() {
							t.Logf("seed %d, %d: tree %d", seed1, seed2, i)
						}
					}()
					trees[i].check(t, f, i, hostNames)
				}()
			}
		})
	}
}

// A reason names the right side of the first bind only when that right side
// leads to nothing, and not when a part that the caller wrote after it does.
func TestExplainNamesARightSideThatLeadsToNothing(t *testing.T) {
	f := lentBelowFixture(t)
	f.side(t, "c", lentBinds+`"/x":"/telemetry/write","/y":"/telemetry","/w":"/peers/none",`)
	f.side(t, "c/d", `"/t":"/s","/x":"/y",`)
	for path, want := range map[string]string{
		`{"realm":"c/d","path":"/t/none"}`:   "no bind holds /t/none",
		`{"realm":"c/d","path":"/x/q"}`:      "a bind leads to nothing",
		`{"realm":"c","path":"/w"}`:          "there is no daemon or realm at ./peers/none",
		`{"realm":"c/d","path":"/t/none/x"}`: "no bind holds /t/none/x",
	} {
		if _, why := explain(t, f.root, path); why != want {
			t.Errorf("Explain %s gives the reason %q, want %q", path, why, want)
		}
	}
}

// A refusal names no server that the right side of the bind does not spell.
func TestARefusalBelowALentBindNamesNoWrongServer(t *testing.T) {
	f := lentBelowFixture(t)
	f.side(t, "c", lentBinds)
	f.side(t, "c/d", `"/t":"/s",`)
	a := mustCall(t, f.root, "POST", realmSvc+"/New", `{"name":"c/d/e","bind":{"/u":"/t/z/sub","/u/v":"/t/z"}}`)
	if a.status == http.StatusOK || !strings.Contains(string(a.body), "below /u, which leads to a server") {
		t.Errorf("New answers %d %s", a.status, a.body)
	}
}

// A path below a set of the root that the set lacks is no path below a service
// of the host: the call and the read of the host say that no task serves it.
func TestAPathBelowASetOfTheRootThatItLacksIsUnavailable(t *testing.T) {
	f := lentBelowFixture(t)
	callOK(t, f.root, realmSvc+"/Bind", `{"bind":{"/deep/more":"./peers"}}`)
	f.side(t, "c", `"/s":"/deep",`)
	d := f.side(t, "c/d", `"/n":"/s/none",`)
	for _, path := range []string{"/n", "/n/foo"} {
		for what, a := range map[string]answer{
			"POST":            mustCall(t, d.task, "POST", path, `{}`),
			"GET of the host": mustCall(t, f.root, "GET", "/@"+d.id+":"+path[1:], ""),
		} {
			if a.status != http.StatusServiceUnavailable || !strings.Contains(string(a.body), goneServer) {
				t.Errorf("%s %s answers %d %s, want 503 %q", what, path, a.status, a.body, goneServer)
			}
		}
	}
}

// A right side of the caller's own bind can go on below a server through a lent
// set. The path then names the caller's left side alone, and a reason names
// that right side.
func TestARightSideBelowAServerThroughALentSetInABind(t *testing.T) {
	f := lentBelowFixture(t)
	drainSpans(t, f)
	f.side(t, "c", lentBinds)
	f.side(t, "c/d", `"/t":"/s",`)
	e := f.side(t, "c/d/e", `"/v":"/t/d/sub",`)
	reaches(t, e.task, "/v/foo", "/apple/v1.0/sub/foo")
	wantExplained(t, f.root, `{"realm":"c/d/e","path":"/v"}`, `{"steps":[{"realm":"c/d/e","from":"/v","to":"/t/d/sub","path":"/t/d/sub"},{"realm":"c/d","from":"/t","to":"/s","path":"/s/d/sub"},{"realm":"c","from":"/s/d","to":"/peers/apple/v1.0","path":"/peers/apple/v1.0/sub"},{"from":"/peers","to":"./peers","path":"./peers/apple/v1.0/sub"}],"end":"server","realm":"peers","daemon":"apple","name":"apple","rest":"v1.0/sub"}`, "/t/d/sub goes on below a server that gives no description of that path")
}

// A bind that is below a server can have a right side that leads to nothing,
// and the reason names that right side too.
func TestExplainNamesTheRightSideOfABindBelowAServer(t *testing.T) {
	f := lentBelowFixture(t)
	f.realms(t, "o", "o/r")
	callOK(t, f.root, realmSvc+"/Bind", `{"realm":"o","bind":{"/s":"./r"}}`)
	newNamed(t, f.root, `{"name":"o/g","bind":{"/m":"/s/t","/m/x":"/s/none"}}`)
	f.daemonIn(t, "o/r", "t", "t")
	_, why := explain(t, f.root, `{"realm":"o/g","path":"/m/x"}`)
	if want := "/s/none leads to nothing: the bind of /m/x is below /m, which leads to a server and is no set"; why != want {
		t.Errorf("Explain gives the reason %q, want %q", why, want)
	}
}
