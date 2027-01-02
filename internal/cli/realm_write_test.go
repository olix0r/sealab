package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
)

// writing is a socket in front of the socket of a task, which passes the calls
// that apply reads with and the four by which it writes, and with replaces
// RemoveDaemon too, and fails the test at any other. It keeps each call in
// order.
type writing struct {
	socket string
	// before, when not nil, runs before a call is passed on. When it panics with
	// http.ErrAbortHandler, the call gets no answer and the Linker has it not.
	before func(call string)
	// replaces says that the apply is one with --replace.
	replaces bool
	// edit, when not nil, changes each answer of Show.
	edit  func(map[string]any)
	mu    sync.Mutex
	calls []string
}

var writeCalls = []string{"/sys/realm/New", "/sys/realm/Bind", "/sys/task/NewDaemon", "/sys/volume/New"}

const removeCall = "/sys/task/RemoveDaemon"

// front starts a writing socket. cut names a call that it breaks off, with no
// answer and before the Linker has it.
func front(t *testing.T, h *testHost, id, cut string) *writing {
	t.Helper()
	w := &writing{}
	record := func(r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		w.mu.Lock()
		defer w.mu.Unlock()
		w.calls = append(w.calls, r.URL.Path+" "+string(body))
	}
	edit := func(answer map[string]any) {
		if w.edit != nil {
			w.edit(answer)
		}
	}
	w.socket = inFront(t, h, id, edit, func(rw http.ResponseWriter, r *http.Request, proxy http.Handler) bool {
		record(r)
		if cut != "" && r.URL.Path == cut {
			panic(http.ErrAbortHandler)
		}
		// A handler can still run when a test sets another before.
		w.mu.Lock()
		before := w.before
		w.mu.Unlock()
		if before != nil {
			body, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(body))
			before(r.URL.Path + " " + string(body))
		}
		if r.Method != http.MethodPost || !slices.Contains(writeCalls, r.URL.Path) && (r.URL.Path != removeCall || !w.replaces) {
			return false
		}
		proxy.ServeHTTP(rw, r)
		return true
	})
	return w
}

// writes returns the calls that write, and forgets every call.
func (w *writing) writes() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []string
	for _, c := range w.calls {
		if path, _, _ := strings.Cut(c, " "); slices.Contains(writeCalls, path) || path == removeCall {
			out = append(out, c)
		}
	}
	w.calls = nil
	return out
}

func (w *writing) all() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.calls)
}

// apply runs "sealab realm apply -" with text at the socket.
func (w *writing) apply(text string, more ...string) (int, string, string) {
	return applyAt(w.socket, text, append([]string{"-"}, more...)...)
}

// wantApply applies text, and fails the test unless the status is code, the
// standard output is want and the standard error holds each of said, and, with
// no said, is empty.
func (w *writing) wantApply(t *testing.T, what, text string, code int, want string, said ...string) string {
	t.Helper()
	got, out, errb := w.apply(text)
	if got != code || out != want {
		t.Fatalf("%s: exit %d, want %d, stderr:\n%s\nstdout:\n%s\nwant:\n%s", what, got, code, errb, out, want)
	}
	if len(said) == 0 && errb != "" {
		t.Errorf("%s: stderr:\n%s", what, errb)
	}
	for _, s := range said {
		if !strings.Contains(errb, s) {
			t.Errorf("%s: stderr lacks %q:\n%s", what, s, errb)
		}
	}
	return errb
}

// again applies text a second time: no call writes, and nothing differs.
func (w *writing) again(t *testing.T, text string, said ...string) {
	t.Helper()
	w.writes()
	w.wantApply(t, "the second apply", text, 0, "", said...)
	if got := w.writes(); len(got) != 0 {
		t.Errorf("the second apply wrote: %v", got)
	}
}

// emptyBlog makes the realm name with what the example of the design asks of
// its maker, and returns the host and the id of a task in it.
func emptyBlog(t *testing.T) (*testHost, string) {
	t.Helper()
	h := startTestHost(t, true)
	h.serve(t, "team.posts", "example.org/posts/v1")
	h.serve(t, "telemetry/write", "opentelemetry.io/otlp/v1")
	h.must(t, "realm", "bind", "--image", "base=localhost/base:dev")
	blogRealm(t, h, "blog")
	return h, h.task(t, "blog")
}

func blogRealm(t *testing.T, h *testHost, name string) {
	t.Helper()
	h.must(t, "realm", "new", name, "--bind", "/sys/realm", "--bind", "/sys/service", "--bind", "/sys/task", "--bind", "/sys/volume", "--bind", "/posts.read=/team.posts",
		"--bind", "/telemetry/write", "--image", "base", "--image", "runs")
}

const protocolOf = `"protocol": "sealab.olix0r.net/realm/v1"`

const blogText = `{` + protocolOf + `,
  "volumes": ["code", "index"],
  "bind": {"/find": "./search/find"},
  "realms": {
    "search": {
      "bind": ["/posts.read", "/telemetry/write"],
      "images": {"base": "base"},
      "volumes": ["code:code:ro", "index:index"],
      "env": {"DATA_DIR": "/vol/index", "TOKEN": "text-secret"},
      "workdir": "/vol/code",
      "processes_max": 64,
      "daemons": {"server": {"image": "base", "args": ["python3", "lookup.py"], "serve": ["find"]}}
    }
  }
}`

func TestApplyMakesTheExampleAndASecondApplyWritesNothing(t *testing.T) {
	t.Parallel()
	h, id := emptyBlog(t)
	h.must(t, "volume", "new", "code", "--realm", "blog")
	w := front(t, h, id, "")
	w.wantApply(t, "the first apply", blogText, 0, "volume index: made\nrealm search: made\ndaemon search/server: made\ninward /find: made\n")
	if code, out, errb := applyAt(w.socket, blogText, "--check", "-"); code != 0 || out != "" || errb != "" {
		t.Errorf("--check after the apply: exit %d, stdout %q, stderr %q", code, out, errb)
	}
	w.again(t, blogText)
	if code, out, errb := w.apply(blogText, "--json"); code != 0 || out != `{"changes":[],"differences":[]}`+"\n" || errb != "" {
		t.Errorf("apply --json: exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

func TestApplyWithJSONGivesTheChangesAndTheDifferences(t *testing.T) {
	t.Parallel()
	h, id := emptyBlog(t)
	w := front(t, h, id, "")
	code, out, errb := w.apply(`{`+protocolOf+`,"volumes":["code"]}`, "--json")
	want := `{"changes":[{"kind":"volume","name":"code","status":"made"}],"differences":[]}` + "\n"
	if code != 0 || out != want || errb != "" {
		t.Errorf("apply --json: exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

// Two realms serve names to each other: each is made without the name that the
// other serves, and gets it once the caller's realm holds it.
func TestApplyMakesTwoRealmsThatServeNamesToEachOther(t *testing.T) {
	t.Parallel()
	h, id := emptyBlog(t)
	w := front(t, h, id, "")
	const text = `{` + protocolOf + `,
  "bind": {"/x": "./a/x", "/y": "./b/y"},
  "realms": {
    "a": {"bind": ["/y"], "images": {"base": "base"}, "daemons": {"d": {"image": "base", "serve": ["x"]}}},
    "b": {"bind": ["/x"], "images": {"base": "base"}, "daemons": {"d": {"image": "base", "serve": ["y"]}}}
  }
}`
	w.wantApply(t, "the first apply", text, 0, "realm a: made\nrealm b: made\ndaemon a/d: made\ndaemon b/d: made\ninward /x: made\ninward /y: made\nbind a /y: made\nbind b /x: made\n")
	w.again(t, text)
}

// sourcesOf returns the source of each name of the realm, as the host reads it.
func sourcesOf(t *testing.T, h *testHost, realm string) map[string]string {
	t.Helper()
	var out realmOut
	if err := json.Unmarshal([]byte(h.must(t, "realm", "show", "--json", realm)), &out); err != nil {
		t.Fatal(err)
	}
	m := map[string]string{}
	for _, s := range out.Services {
		m[s.Name] = s.Source
	}
	return m
}

// A stated realm loses what its text omits, and keeps its inward names, also
// one whose path leads nowhere now, which an exact Bind drops unless it gives
// the name back. A change that only adds sends no exact.
func TestApplyMakesAStatedRealmExactAndKeepsItsInwardNames(t *testing.T) {
	t.Parallel()
	h, id := emptyBlog(t)
	w := front(t, h, id, "")
	text := func(members string) string {
		return `{` + protocolOf + `,"realms":{"search":{"bind":["/posts.read"],` + members + `}}}`
	}
	const before = `"images":{"base":"base","runs":"runs"},"env":{"KEEP":"a","GONE":"text-secret"},"processes_max":64,"memory_max":268435456`
	w.wantApply(t, "the first apply", text(before), 0, "realm search: made\n")
	h.must(t, "realm", "new", "blog/search/store", "--image", "base")
	h.must(t, "daemon", "new", "db", "--realm", "blog/search/store", "--serve", "api", "base")
	h.must(t, "realm", "bind", "blog/search", "--bind", "/api=./store/api")
	h.must(t, "daemon", "remove", "db", "--realm", "blog/search/store")
	// Neither a served name nor a name with the empty target is one to give
	// back: inbox is left of a removed daemon, and page is of a stopped one.
	h.must(t, "daemon", "new", "mail", "--realm", "blog/search", "--serve", "inbox", "base")
	h.must(t, "realm", "bind", "blog/search/store", "--bind", "/inbox")
	h.must(t, "daemon", "remove", "mail", "--realm", "blog/search")
	h.must(t, "daemon", "new", "web", "--realm", "blog/search", "--serve", "page", "base")
	h.must(t, "daemon", "stop", "web", "--realm", "blog/search")

	w.writes()
	const web, stopped = `"daemons":{"web":{"image":"base","serve":["page"]}},`, "sealab: daemon search/web: is stopped"
	const added = web + `"images":{"base":"base","runs":"runs","more":"runs"},"env":{"KEEP":"a","GONE":"text-secret"},"processes_max":64,"memory_max":268435456`
	w.wantApply(t, "an addition", text(added), 0, "realm search: changed\n", stopped)
	if got := w.writes(); len(got) != 1 || strings.Contains(got[0], `"exact"`) {
		t.Errorf("an addition wrote: %v", got)
	}

	const less = web + `"images":{"base":"base"},"env":{"KEEP":"a"},"processes_max":64`
	w.wantApply(t, "a loss", text(less), 0, "realm search: changed\n", stopped)
	if got := w.writes(); len(got) != 1 || !strings.Contains(got[0], `"exact":true`) {
		t.Errorf("a loss wrote: %v", got)
	}
	if got := sourcesOf(t, h, "blog/search")["/api"]; got != "./store/api" {
		t.Errorf("the inward name api of search leads to %q, want ./store/api", got)
	}
	w.again(t, text(less), stopped)
}

// Another target of an inward name of the caller's realm is one Bind with
// exact, which gives every other inward name back. Each Bind with exact comes
// right after a Show of the same realm.
func TestApplyGivesAnInwardNameItsNewTargetAndKeepsTheRest(t *testing.T) {
	t.Parallel()
	h, id := emptyBlog(t)
	w := front(t, h, id, "")
	const realms = `"realms":{"a":{"images":{"base":"base"},"daemons":{"d":{"image":"base","serve":["x","z"]}}},"b":{"images":{"base":"base"},"daemons":{"d":{"image":"base","serve":["x"]}}},"c":{"bind":["/posts.read"]}}`
	w.wantApply(t, "the first apply", `{`+protocolOf+`,"bind":{"/x":"./a/x","/other":"./a/z"},`+realms+`}`, 0,
		"realm a: made\nrealm b: made\nrealm c: made\ndaemon a/d: made\ndaemon b/d: made\ninward /other: made\ninward /x: made\n")
	w.writes()
	const moved = `{` + protocolOf + `,"bind":{"/x":"./b/x"},` + realms + `}`
	w.wantApply(t, "another target", moved, 3, "inward /x: changed\ninward /other: not stated: text -, realm \"./a/z\"\n")
	calls := w.all()
	i := slices.IndexFunc(calls, func(c string) bool { return strings.HasPrefix(c, "/sys/realm/Bind ") })
	if i < 1 || calls[i] != `/sys/realm/Bind {"bind":{"/other":"./a/z","/x":"./b/x"},"exact":true}` || calls[i-1] != "/sys/realm/Show {}" {
		t.Errorf("the calls: %q", calls)
	}
	w.writes()

	// A stated realm too.
	w.wantApply(t, "a loss", strings.Replace(moved, `"bind":["/posts.read"]`, "", 1), 3, "realm c: changed\ninward /other: not stated: text -, realm \"./a/z\"\n")
}

// A change that work blocks names that work, adds no daemon to that realm, and
// the rest goes on.
func TestApplyNamesTheWorkThatBlocksAChangeAndGoesOn(t *testing.T) {
	t.Parallel()
	h, id := emptyBlog(t)
	w := front(t, h, id, "")
	two := func(data, extra, other string) string {
		return strings.NewReplacer(`"DATA_DIR": "/vol/index"`, `"DATA_DIR": "`+data+`"`,
			`"daemons": {`, `"daemons": {`+extra, `"search": {`, `"other": {`+other+`}, "search": {`).Replace(blogText)
	}
	before := two("/vol/index", "", `"processes_max": 64`)
	if code, _, errb := w.apply(before); code != 0 {
		t.Fatal(errb)
	}
	task := strings.TrimSpace(h.must(t, "task", "run", "--detach", "--realm", "blog/search", "--label", "hold", "base"))
	h.eventually(t, `task .*`, "daemon", "show", "server", "--realm", "blog/search")
	// A task that ended, a stopped daemon and one that waits block no change.
	ended := strings.TrimSpace(h.must(t, "task", "run", "--detach", "--realm", "blog/search", "--label", "past", "base"))
	h.must(t, "task", "stop", ended)
	h.must(t, "daemon", "new", "idle", "--realm", "blog/search", "base")
	h.must(t, "daemon", "stop", "idle", "--realm", "blog/search")
	h.must(t, "daemon", "new", "weekly", "--realm", "blog/search", "--cron", "0 0 1 1 *", "base")
	if shown := h.must(t, "realm", "show", "--json", "blog/search"); !strings.Contains(shown, ended) || !strings.Contains(shown, `"idle"`) {
		t.Fatalf("Show does not give the ended task and the stopped daemon:\n%s", shown)
	}
	w.writes()
	errb := w.wantApply(t, "a blocked change", two("/vol/other", `"extra": {"image": "base"}, `, `"processes_max": 128`), 3,
		"realm other: changed\nenv search DATA_DIR: differs\ndaemon search/extra: missing\ndaemon search/idle: not stated\ndaemon search/weekly: not stated\n",
		"sealab: realm search: invalid_argument: the daemon server runs in the realm search",
		"sealab: realm search: the daemon server is not stopped\n",
		"sealab: realm search: the task "+task+" (label hold) runs\n",
		"sealab: realm search: apply makes no new daemon there, because the change of the realm was refused\n")
	if strings.Contains(errb, ended) || strings.Contains(errb, "idle") || strings.Contains(errb, "weekly") {
		t.Errorf("stderr names work that blocks nothing:\n%s", errb)
	}
	if strings.Contains(errb, "secret") {
		t.Errorf("stderr shows a value of a variable:\n%s", errb)
	}
	for _, c := range w.writes() {
		if strings.HasPrefix(c, "/sys/task/NewDaemon") {
			t.Errorf("apply made a daemon: %s", c)
		}
	}
}

// A realm that the Linker refuses to make stops no other. Apply makes no daemon
// in it, and lends it no name that a later call makes.
func TestApplyGoesOnAfterARefusal(t *testing.T) {
	t.Parallel()
	h, id := emptyBlog(t)
	w := front(t, h, id, "")
	const text = `{` + protocolOf + `,"realms":{
  "small":{"bind":["/find"],"images":{"base":"base"},"processes_max":1,"daemons":{"d":{"image":"base"}}},
  "wide":{"images":{"base":"base"},"daemons":{"d":{"image":"base","serve":["find"]}}}},"bind":{"/find":"./wide/find"}}`
	errb := w.wantApply(t, "a refused New", text, 3, "realm wide: made\ndaemon wide/d: made\ninward /find: made\nrealm small: missing\n",
		"sealab: realm small: invalid_argument: ",
		"sealab: realm small: apply makes no daemon there, because the realm was not made\n")
	if strings.Count(errb, "\n") != 2 {
		t.Errorf("stderr has more than the refusal and its result:\n%s", errb)
	}
	for _, c := range w.writes() {
		if strings.HasPrefix(c, "/sys/realm/Bind ") && strings.Contains(c, `"realm":"small"`) {
			t.Errorf("apply changed a realm that was not made: %s", c)
		}
	}
}

// An object of each kind that the text does not state stays, and is a
// difference.
func TestApplyRemovesNothingThatTheTextDoesNotState(t *testing.T) {
	t.Parallel()
	h, id := emptyBlog(t)
	w := front(t, h, id, "")
	if code, _, errb := w.apply(blogText); code != 0 {
		t.Fatal(errb)
	}
	for _, args := range [][]string{
		{"volume", "new", "spare"},
		{"realm", "new", "extra"},
		{"daemon", "new", "more", "--realm", "search", "base"},
		{"realm", "bind", "--bind", "/seek=./search/find"},
	} {
		if code, _, errb := h.in(id, args...); code != 0 {
			t.Fatal(errb)
		}
	}
	w.writes()
	w.wantApply(t, "unstated objects", blogText, 3, `volume spare: not stated
inward /seek: not stated: text -, realm "./search/find"
realm extra: not stated
daemon search/more: not stated
`)
	if got := w.writes(); len(got) != 0 {
		t.Errorf("apply wrote: %v", got)
	}
	// A volume that the realm owns is a source, stated or not.
	lends := strings.Replace(blogText, `"search": {`, `"m": {"volumes": ["spare:spare"]}, "search": {`, 1)
	w.wantApply(t, "a volume that the text does not list", lends, 3, `realm m: made
volume spare: not stated
inward /seek: not stated: text -, realm "./search/find"
realm extra: not stated
daemon search/more: not stated
`)
}

// A source that the caller's realm lacks and the text does not make refuses the
// apply before its first write, and so does a service of the system that a
// call needs.
func TestApplyChangesNothingWhenASourceIsMissing(t *testing.T) {
	t.Parallel()
	h := newTestHost(t)
	h.must(t, "realm", "new", "bare", "--bind", "/sys/service", "--bind", "/sys/realm", "--image", "runs")
	w := front(t, h, h.task(t, "bare"), "")
	const text = `{` + protocolOf + `,"volumes":["code"],"bind":{"/find":"./search/find"},"realms":{
  "a":{"images":{"base":"runs"}},
  "search":{"bind":["/find","/posts.read"],"images":{"base":"nope"},"networks":{"n":"inet"},"devices":{"g":"gpu"},
    "volumes":["code:code","code/sub:sub","ghost:g"],"daemons":{"server":{"image":"base"}}}}}`
	code, out, errb := w.apply(text)
	wantRefusal(t, "a missing source", code, out, errb, 1, `not_found: apply changed nothing, because the realm lacks what the text needs: `+
		`volumes[0]: /sys/volume, to make the volume code; `+
		`realms.search.bind["/posts.read"]: the name /posts.read; `+
		`realms.search.images.base: the image nope; `+
		`realms.search.networks.n: the network inet; `+
		`realms.search.devices.g: the device gpu; `+
		`realms.search.volumes[2]: the volume ghost; `+
		`realms.search.daemons.server: /sys/task, to make the daemon`, "")
	if got := w.writes(); len(got) != 0 {
		t.Errorf("apply wrote: %v", got)
	}
}

// A service of the system that the caller holds with a broken bind is no service
// that the realm lacks: the call that needs it gives its own answer.
func TestApplyLacksNoServiceThatItHoldsWithABrokenBind(t *testing.T) {
	t.Parallel()
	h := newTestHost(t)
	h.must(t, "realm", "new", "top", "--bind", "/sys/service", "--bind", "/sys/realm", "--bind", "/t=/sys/task", "--bind", "/v=/sys/volume", "--image", "runs")
	h.must(t, "realm", "new", "top/x", "--bind", "/sys/service", "--bind", "/sys/realm", "--bind", "/sys/task=/t", "--bind", "/sys/volume=/v", "--image", "runs")
	h.must(t, "realm", "new", "g", "--image", "runs")
	h.must(t, "daemon", "new", "gone", "--realm", "g", "--serve", "gone", "runs")
	h.must(t, "realm", "bind", "--bind", "/gone=./g/gone")
	h.must(t, "realm", "bind", "top", "--bind", "/t=/gone", "--bind", "/v=/gone")
	h.must(t, "daemon", "remove", "gone", "--realm", "g")
	w := front(t, h, h.task(t, "top/x"), "")
	const text = `{` + protocolOf + `,"volumes":["vv"],"realms":{"a":{"images":{"base":"runs"},"daemons":{"d":{"image":"base"}}}}}`
	w.wantApply(t, "broken /sys/task and /sys/volume", text, 3, "realm a: made\nvolume vv: missing\ndaemon a/d: missing\n",
		"volume vv: unavailable: no task serves this name now", "daemon a/d: unavailable: no task serves this name now")
}

// An inward name whose path leads nowhere yet is reported, and so is the name
// lent from it. The apply after the lower text makes both.
func TestApplyOfANameTwoLevelsDown(t *testing.T) {
	t.Parallel()
	h, id := emptyBlog(t)
	w := front(t, h, id, "")
	const upper = `{` + protocolOf + `,"bind":{"/api":"./search/store/api"},"realms":{
  "front":{"bind":["/api"]},
  "search":{"bind":["/sys/service","/sys/realm","/sys/task"],"images":{"base":"base"}}}}`
	w.wantApply(t, "the first apply", upper, 3, `realm front: made
realm search: made
inward /api: missing: text "./search/store/api", realm -
bind front /api: missing: text "/api", realm -
`, "sealab: inward /api: not_found: ")

	lower := front(t, h, strings.TrimSpace(h.must(t, "task", "run", "--detach", "--realm", "blog/search", "base")), "")
	lower.wantApply(t, "the lower text", `{`+protocolOf+`,"realms":{"store":{"images":{"base":"base"},"daemons":{"db":{"image":"base","serve":["api"]}}}}}`, 0,
		"realm store: made\ndaemon store/db: made\n")

	w.wantApply(t, "the upper text again", upper, 0, "inward /api: made\nbind front /api: made\n")
	w.again(t, upper)
}

// What --print writes in one realm, apply makes in another that holds the same
// names.
func TestApplyOfAPrintedTextMakesTheSameInside(t *testing.T) {
	t.Parallel()
	h, _ := applyHost(t)
	h.must(t, "realm", "new", "copy", "--bind", "/sys/service", "--bind", "/sys/realm", "--bind", "/sys/task", "--bind", "/sys/volume", "--bind", "/posts.read=/team.posts",
		"--image", "runs", "--network", "inet", "--device", "gpu", "--volume", "team.code:code", "--volume", "team.docs:docs:ro")
	w := front(t, h, h.task(t, "copy"), "")
	code, _, errb := w.apply(printedInside)
	if code != 0 || errb != "" {
		t.Fatalf("apply of a printed text: exit %d, stderr:\n%s", code, errb)
	}
	if code, out, errb := applyAt(w.socket, printedInside, "--check", "-"); code != 0 || out != "" || errb != "" {
		t.Errorf("--check: exit %d, stdout %q, stderr %q", code, out, errb)
	}
	w.again(t, printedInside)
}

// A daemon that differs is not changed, a stopped one is neither started nor
// replaced, and one that waits after a failed run changes no status.
func TestApplyLeavesDaemonsAsTheyAreAndNamesThem(t *testing.T) {
	t.Parallel()
	h, id := emptyBlog(t)
	w := front(t, h, id, "")
	text := func(arg string) string {
		return `{` + protocolOf + `,"realms":{"r":{"images":{"base":"base"},"daemons":{"d":{"image":"base","args":["` + arg + `"]}}}}}`
	}
	if code, _, errb := w.apply(text("a")); code != 0 {
		t.Fatal(errb)
	}
	// After two failed runs the daemon waits 2 seconds before its next one, and
	// each failed run doubles the wait. On a busy machine an apply can take
	// longer, and then it reads a daemon that runs: the count of starts shows
	// that, and the test applies again in the next wait.
	starts := func(shown string) string {
		_, n, _ := strings.Cut(shown, "\nstarts ")
		return strings.Fields(n)[0]
	}
	for run := 1; ; run++ {
		out := h.eventually(t, `state +running`, "daemon", "show", "d", "--realm", "blog/r")
		_, task, _ := strings.Cut(out, "\ntask ")
		h.runner.end(strings.Fields(task)[0], 1, "")
		waits := h.eventually(t, `state +waiting.*`, "daemon", "show", "d", "--realm", "blog/r")
		if run < 2 {
			continue
		}
		w.writes()
		code, out, errb := w.apply(text("a"))
		if got := w.writes(); len(got) != 0 {
			t.Errorf("apply of a daemon that failed wrote: %v", got)
		}
		if run < 4 && starts(h.must(t, "daemon", "show", "d", "--realm", "blog/r")) != starts(waits) {
			continue
		}
		if code != 0 || out != "" || !strings.Contains(errb, "sealab: daemon r/d: waits after a failed run\n") {
			t.Errorf("a daemon that failed: exit %d, stdout:\n%s\nstderr:\n%s", code, out, errb)
		}
		break
	}

	// A daemon that is not stopped and that differs is one that --replace
	// replaces.
	code, _, errb := w.apply(text("b"))
	if code != 3 || !strings.Contains(errb, "sealab: daemon r/d: differs from the text, and apply without --replace does not change a daemon; \"sealab realm apply --replace\" replaces it\n") {
		t.Errorf("a daemon that runs and differs: exit %d, stderr:\n%s", code, errb)
	}
	w.writes()

	if code, _, errb := h.in(id, "daemon", "stop", "d", "--realm", "r"); code != 0 {
		t.Fatal(errb)
	}
	w.wantApply(t, "a stopped daemon", text("a"), 0, "", "sealab: daemon r/d: is stopped; apply neither starts nor replaces it\n")
	w.wantApply(t, "a stopped daemon that differs", text("b"), 3, "args r/d: differs: text [\"b\"], realm [\"a\"]\n",
		"sealab: daemon r/d: differs from the text, and apply does not change a daemon\n"+
			"sealab: daemon r/d: is stopped; apply neither starts nor replaces it\n")
	if got := w.writes(); len(got) != 0 {
		t.Errorf("apply wrote: %v", got)
	}
}

// A call that gets no answer ends the apply, and the message says what was done
// before it.
func TestApplyEndsAtACallWithNoAnswer(t *testing.T) {
	t.Parallel()
	h, id := emptyBlog(t)
	w := front(t, h, id, "/sys/task/NewDaemon")
	code, out, errb := w.apply(blogText)
	const want = "sealab: unavailable: apply ended: the call for daemon search/server got no answer, and may have been made. Made before it: volume code, volume index, realm search. "
	if code != 1 || out != "" || !strings.HasPrefix(errb, want) || strings.Count(errb, "\n") != 1 {
		t.Errorf("apply: exit %d, stdout %q, stderr:\n%s", code, out, errb)
	}
	if got := w.writes(); len(got) != 4 {
		t.Errorf("apply wrote after the failure: %v", got)
	}
}

// A last read that gets no answer ends the apply, and the message says what was
// made before it.
func TestApplyEndsWhenItCannotReadTheRealmAgain(t *testing.T) {
	t.Parallel()
	h, id := emptyBlog(t)
	w := front(t, h, id, "")
	made := false
	w.before = func(call string) {
		if made && strings.HasPrefix(call, "/sys/realm/Show ") {
			panic(http.ErrAbortHandler)
		}
		made = made || strings.HasPrefix(call, "/sys/volume/New ")
	}
	code, out, errb := w.apply(`{` + protocolOf + `,"volumes":["code"]}`)
	const want = "sealab: unavailable: apply ended: the realm cannot be read again. Made before it: volume code. "
	if code != 1 || out != "" || !strings.HasPrefix(errb, want) || strings.Count(errb, "\n") != 1 {
		t.Errorf("apply: exit %d, stdout %q, stderr:\n%s", code, out, errb)
	}
}

// between runs change once, after apply read the whole inside and right before
// it reads the caller's realm, or with a name the realm name, again. Each Show
// of the first read comes once.
func (w *writing) between(name string, change func()) {
	want, seen := "/sys/realm/Show {}", 0
	if name != "" {
		want = `/sys/realm/Show {"realm":"` + name + `"}`
	}
	w.before = func(call string) {
		if call != want {
			return
		}
		if seen++; seen == 2 {
			change()
		}
	}
}

// A Bind with exact of a stated realm comes from the read right before it, and
// not from the first one: a source that another gave a waiting name and an
// inward name that another added stay, and a member that another took away
// needs no call.
func TestApplyTakesAnExactBindOfAStatedRealmFromTheReadBeforeIt(t *testing.T) {
	t.Parallel()
	h, id := emptyBlog(t)
	w := front(t, h, id, "")
	const before = `{` + protocolOf + `,"realms":{"c":{"bind":{"/find":"/posts.read"},"images":{"base":"base"},"env":{"GONE":"1"}}}}`
	w.wantApply(t, "the first apply", before, 0, "realm c: made\n")
	h.must(t, "realm", "new", "blog/c/store", "--image", "base")
	h.must(t, "daemon", "new", "db", "--realm", "blog/c/store", "--serve", "api", "base")
	h.must(t, "realm", "bind", "blog", "--bind", "/posts.other=/team.posts")
	w.between("c", func() {
		for _, args := range [][]string{
			{"realm", "bind", "c", "--bind", "/api=./store/api"},
			{"daemon", "remove", "db", "--realm", "c/store"},
			{"realm", "bind", "c", "--bind", "/find=/posts.other"},
		} {
			if code, _, errb := h.in(id, args...); code != 0 {
				t.Error(errb)
			}
		}
	})
	w.wantApply(t, "a source by hand", `{`+protocolOf+`,"bind":{"/later":"./c/nothing"},"realms":{"c":{"bind":{"/find":"/later"},"images":{"base":"base"}}}}`, 3, `realm c: changed
inward /later: missing: text "./c/nothing", realm -
bind c /find: differs: text "/later", realm "/posts.other"
`, "sealab: inward /later: not_found: ")
	if got := sourcesOf(t, h, "blog/c")["/api"]; got != "./store/api" {
		t.Errorf("the inward name api of c leads to %q, want ./store/api", got)
	}

	w.before = nil
	w.wantApply(t, "the first text again", before, 0, "realm c: changed\n")
	w.writes()
	w.between("c", func() {
		if code, _, errb := h.in(id, "realm", "bind", "c", "--exact", "--bind", "/find=/posts.read", "--image", "base"); code != 0 {
			t.Error(errb)
		}
	})
	w.wantApply(t, "a loss by hand", strings.Replace(before, `,"env":{"GONE":"1"}`, "", 1), 0, "")
	if got := w.writes(); len(got) != 0 {
		t.Errorf("apply wrote: %v", got)
	}
}

// An inward name that another removed after the first read is made and not
// changed, and one that another gave the new path needs no call.
func TestApplyTakesAnInwardNameFromTheReadBeforeItsBind(t *testing.T) {
	t.Parallel()
	const text = `{` + protocolOf + `,"bind":{"/x":"./a/x"},"realms":{"a":{"images":{"base":"base"},"daemons":{"d":{"image":"base","serve":["x","z"]}}}}}`
	moved := strings.Replace(text, `"./a/x"`, `"./a/z"`, 1)
	for _, c := range []struct {
		name, out string
		hand      []string
		writes    []string
	}{
		{"a name that went", "inward /x: made\n", []string{"realm", "bind", "--exact"}, []string{`/sys/realm/Bind {"bind":{"/x":"./a/z"}}`}},
		{"a name with the new path", "", []string{"realm", "bind", "--exact", "--bind", "/x=./a/z"}, nil},
	} {
		h, id := emptyBlog(t)
		w := front(t, h, id, "")
		if code, _, errb := w.apply(text); code != 0 {
			t.Fatal(errb)
		}
		w.writes()
		w.between("", func() {
			if code, _, errb := h.in(id, c.hand...); code != 0 {
				t.Errorf("%s: %s", c.name, errb)
			}
		})
		w.wantApply(t, c.name, moved, 0, c.out)
		if got := w.writes(); !slices.Equal(got, c.writes) {
			t.Errorf("%s: apply wrote %q, want %q", c.name, got, c.writes)
		}
	}
}

// An exact Bind gives what apply read right before it: a name that another adds
// to the caller's realm in between goes, and so does a member that another adds
// to a stated realm.
func TestApplyUndoesAChangeThatLandsBetweenItsReadAndItsExactBind(t *testing.T) {
	t.Parallel()
	h, id := emptyBlog(t)
	w := front(t, h, id, "")
	const realms = `"realms":{"a":{"images":{"base":"base"},"daemons":{"d":{"image":"base","serve":["x","z"]}}},"c":{"images":{"base":"base","runs":"runs"}}}`
	if code, _, errb := w.apply(`{` + protocolOf + `,"bind":{"/x":"./a/x"},` + realms + `}`); code != 0 {
		t.Fatal(errb)
	}
	w.before = func(call string) {
		switch {
		case strings.HasPrefix(call, `/sys/realm/Bind {"realm":"c"`):
			if code, _, errb := h.in(id, "realm", "bind", "c", "--env", "BYHAND=1"); code != 0 {
				t.Error(errb)
			}
		case strings.HasPrefix(call, `/sys/realm/Bind {"bind"`):
			if code, _, errb := h.in(id, "realm", "bind", "--bind", "/byhand=./a/z"); code != 0 {
				t.Error(errb)
			}
		}
	}
	less := strings.Replace(realms, `,"runs":"runs"`, "", 1)
	w.wantApply(t, "an apply with a change by hand", `{`+protocolOf+`,"bind":{"/x":"./a/z"},`+less+`}`, 0, "realm c: changed\ninward /x: changed\n")
}

// A name that a stated realm has, and that the text binds to an inward name
// that leads nowhere yet, stays with its old source, also in an exact Bind.
func TestApplyKeepsANameThatWaitsForItsNewSource(t *testing.T) {
	t.Parallel()
	h, id := emptyBlog(t)
	w := front(t, h, id, "")
	w.wantApply(t, "the first apply", `{`+protocolOf+`,"realms":{"c":{"bind":{"/find":"/posts.read"},"env":{"GONE":"1"}}}}`, 0, "realm c: made\n")
	w.wantApply(t, "a source that leads nowhere", `{`+protocolOf+`,"bind":{"/api":"./c/nothing"},"realms":{"c":{"bind":{"/find":"/api"}}}}`, 3, `realm c: changed
inward /api: missing: text "./c/nothing", realm -
bind c /find: differs: text "/api", realm "/posts.read"
`, "sealab: inward /api: not_found: ")
}

// takes is a text where the realm c takes the name api, which a daemon of s
// serves, under its name find, and states the daemons of c.
func takes(daemons string) string {
	return `{` + protocolOf + `,"bind":{"/api":"./s/api"},"realms":{
  "c":{"bind":{"/find":"/api"},"images":{"base":"base"}` + daemons + `},
  "s":{"images":{"base":"base"},"daemons":{"d":{"image":"base","serve":["api"]}}}}}`
}

const took = `{` + protocolOf + `,"realms":{"c":{"bind":{"/find":"/posts.read"},"images":{"base":"base"}}}}`

// A new daemon would block the change of a source that waits for an inward name,
// so the next apply makes it, and the text comes to agree.
func TestApplyMakesNoDaemonThatWouldBlockALaterBind(t *testing.T) {
	t.Parallel()
	h, id := emptyBlog(t)
	w := front(t, h, id, "")
	w.wantApply(t, "the first apply", took, 0, "realm c: made\n")
	// A daemon with a schedule waits, so it blocks no change, and apply makes
	// it, also after one that it leaves out.
	text := takes(`,"daemons":{"n":{"image":"base"},"z":{"image":"base","cron":"0 0 1 1 *"}}`)
	w.wantApply(t, "the new source", text, 3, "realm s: made\ndaemon c/z: made\ndaemon s/d: made\ninward /api: made\nbind c /find: changed\ndaemon c/n: missing\n",
		"sealab: realm c: apply makes no new daemon there, because it would block the change of the name /find to the source /api\n")
	w.wantApply(t, "the apply after it", text, 0, "daemon c/n: made\n")
	w.again(t, text)
}

// The last Bind of a stated realm is refused like any other, and names the work
// that blocks it.
func TestApplyNamesTheDaemonThatBlocksTheLastBind(t *testing.T) {
	t.Parallel()
	h, id := emptyBlog(t)
	w := front(t, h, id, "")
	w.wantApply(t, "the first apply", strings.Replace(took, `"base"}}`, `"base"},"daemons":{"n":{"image":"base"}}}`, 1), 0, "realm c: made\ndaemon c/n: made\n")
	h.eventually(t, `state +running`, "daemon", "show", "n", "--realm", "blog/c")
	w.wantApply(t, "the new source", takes(`,"daemons":{"n":{"image":"base"}}`), 3,
		"realm s: made\ndaemon s/d: made\ninward /api: made\nbind c /find: differs: text \"/api\", realm \"/posts.read\"\n",
		"sealab: realm c: invalid_argument: the daemon n runs in the realm c",
		"sealab: realm c: the daemon n is not stopped\n")
}
