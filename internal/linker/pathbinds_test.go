package linker

// The tests of a bind that is a path and a path. Each names the point of
// docs/realm-contract.md, "Lending by name" and "A realm's services", that it
// holds.

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
)

// daemonIn makes a daemon in realm that serves names, and binds a server for
// each, which answers with the realm, the name and the path that it got.
func (f *serveFixture) daemonIn(t *testing.T, realm, label string, names ...string) string {
	t.Helper()
	root := rootCaller(f.l)
	serve, _ := json.Marshal(names)
	d := callOK(t, root, taskSvc+"/NewDaemon", `{"name":"`+label+`","realm":"`+realm+`","image":"img","args":["run"],"serve":`+string(serve)+`}`)["id"].(string)
	f.daemonLive(t, d)
	for _, name := range names {
		f.bind(t, d, name, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				fmt.Fprintf(w, `{"service":%q,"protocol":"x.example/%s/v1","description":"d","endpoints":[]}`, name, name)
				return
			}
			io.WriteString(w, realm+" "+r.URL.Path)
		}))
	}
	return d
}

// taskIn returns a caller on the socket of a task of the realm.
func (f *serveFixture) taskIn(t *testing.T, realm string) caller {
	t.Helper()
	return socketCaller(socketOf(f.dir, spawnIn(t, rootCaller(f.l), `{"realm":"`+realm+`","image":"img"}`)))
}

// realms makes each realm of names from the root, with the image img.
func (f *serveFixture) realms(t *testing.T, names ...string) {
	t.Helper()
	for _, n := range names {
		newNamed(t, rootCaller(f.l), `{"name":"`+n+`"}`)
	}
}

// hostAnswer is the body of the stand-in for the service of the host name, for
// a call of the path below it.
func hostAnswer(name, below string) string {
	return `{"service":"` + name + `","path":"/` + name + below + `"}`
}

// rawShow returns the answer of Show of the realm, as it is sent.
func rawShow(t *testing.T, c caller, realm string) []map[string]any {
	t.Helper()
	a := mustCall(t, c, "POST", realmSvc+"/Show", `{"realm":"`+realm+`"}`)
	var out struct{ Services []map[string]any }
	if a.status != http.StatusOK || json.Unmarshal(a.body, &out) != nil {
		t.Fatalf("Show %s answers %d %s", realm, a.status, a.body)
	}
	return out.Services
}

// rawRecord returns the record of id, as it is written.
func rawRecord(t *testing.T, l *Linker, id string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(recordFile(l, id))
	var out map[string]any
	if err == nil {
		err = json.Unmarshal(data, &out)
	}
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// reaches fails the test unless a POST of path answers with want, which is the
// body of a server, or the code of an error.
func reaches(t *testing.T, c caller, path, want string) {
	t.Helper()
	a := mustCall(t, c, "POST", path, `{}`)
	got := strings.TrimSpace(string(a.body))
	if a.status != http.StatusOK {
		var e struct{ Code string }
		json.Unmarshal(a.body, &e)
		got = e.Code
	}
	if got != want {
		t.Errorf("POST %s answers %d %s, want %s", path, a.status, a.body, want)
	}
}

// bindsOf returns each bind of the Show of the realm as "LEFT=RIGHT", where
// the right side is what the maker gave, or else the source.
func bindsOf(t *testing.T, c caller, realm string) []string {
	t.Helper()
	var out []string
	for _, e := range rawShow(t, c, realm) {
		right, _ := e["given"].(string)
		if right == "" {
			right, _ = e["source"].(string)
		}
		out = append(out, e["name"].(string)+"="+right)
	}
	return out
}

// Point 1: a bind takes a path of one part or more on each side, and "/" alone
// is no path.
func TestPoint1ABindIsAPathAndAPath(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "svc", "svc/bsky")
	f.daemonIn(t, "svc/bsky", "read", "read")
	newNamed(t, root, `{"name":"d","bind":{"/a/b":"/test.A","/c/d":"./svc/bsky/read","/test.B":"/test.B"}}`)
	want := []string{"/a/b=/test.A", "/c/d=./svc/bsky/read", "/test.B=/test.B"}
	if got := bindsOf(t, root, "d"); !slices.Equal(got, want) {
		t.Errorf("d holds %v, want %v", got, want)
	}
	// A list takes /a/b for /a/b=/a/b.
	newNamed(t, root, `{"name":"d/e","bind":["/a/b"]}`)
	if got := rawShow(t, root, "d/e"); len(got) != 1 || got[0]["name"] != "/a/b" {
		t.Errorf("d/e holds %v", got)
	}
	task := f.taskIn(t, "d/e")
	reaches(t, task, "/a/b/Call", hostAnswer("test.A", "/Call"))
	for _, body := range []string{
		`{"realm":"d","bind":{"/":"/test.A"}}`,
		`{"realm":"d","bind":{"/x":"/"}}`,
		`{"realm":"d","bind":["/"]}`,
		`{"realm":"d","bind":{"./x":"/test.A"}}`,
		`{"realm":"d","bind":{"/x//y":"/test.A"}}`,
		`{"realm":"d","bind":{"/x/..":"/test.A"}}`,
		`{"realm":"d","bind":{"x/y":"/test.A"}}`,
		`{"bind":{"/":"./a"}}`,
	} {
		wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", body), http.StatusBadRequest, "invalid_argument")
	}
}

// Point 2: the forms a=b, a and a=r/s are /a=/b, /a=/a and /a=./r/s.
func TestPoint2TodaysFormsAreTaken(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "a/r")
	f.daemonIn(t, "a/r", "s", "s")
	callOK(t, root, realmSvc+"/Bind", `{"realm":"a","bind":{"x":"test.A","bot":"r/s"}}`)
	got := bindsOf(t, root, "a")
	for _, want := range []string{"/x=/test.A", "/bot=./r/s", "/test.B=/test.B"} {
		if !slices.Contains(got, want) {
			t.Errorf("a holds %v, want %s among them", got, want)
		}
	}
	rec := rawRecord(t, f.l, f.a)
	if got := fmt.Sprint(rec["services"], rec["own"]); got != "map[/test.A:/test.A /test.B:/test.B /x:/test.A] map[/bot:./r/s]" {
		t.Errorf("the record of a holds %s", got)
	}
}

// Point 2: a record of today restores, each name answers as before, and no
// record is written.
func TestPoint2ATreeOfTodaysRecordsRestoresAndNothingIsWritten(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	c := newNamed(t, root, `{"name":"a/b/c"}`)
	f.restart(t, map[string]map[string]any{
		f.daemon: {"serve": []string{"inbox"}},
		f.a:      {"services": map[string]string{"test.A": "test.A", "x": "test.B", "test.B": "test.B"}, "own": map[string]string{"bot": "b/inbox"}},
		c:        {"services": map[string]string{"in": "inbox"}},
	})
	records := func() string {
		var out []string
		for _, id := range []string{f.a, f.b, c} {
			r := rawRecord(t, f.l, id)
			out = append(out, fmt.Sprint(r["services"], r["own"]))
		}
		return strings.Join(out, "; ")
	}
	before := records()
	f.restart(t, nil)
	f.daemonLive(t, f.daemon)
	f.bind(t, f.daemon, "inbox", answersOK)
	inA, inC := f.taskIn(t, "a"), f.taskIn(t, "a/b/c")
	reaches(t, inA, "/test.A/Call", hostAnswer("test.A", "/Call"))
	reaches(t, inA, "/x/Call", hostAnswer("test.B", "/Call"))
	reaches(t, inA, "/bot/Call", `{"ok":true}`)
	reaches(t, inC, "/in/Call", `{"ok":true}`)
	if after := records(); after != before {
		t.Errorf("the restore wrote the records: %s, was %s", after, before)
	}
	// The next change writes the new form.
	callOK(t, rootCaller(f.l), realmSvc+"/Bind", `{"realm":"a","bind":{"/y":"/test.A"}}`)
	if got := fmt.Sprint(rawRecord(t, f.l, f.a)["services"]); got != "map[/test.A:/test.A /test.B:/test.B /x:/test.B /y:/test.A]" {
		t.Errorf("after a Bind the record holds %s", got)
	}
}

// Point 3: a bind lends everything below it, now and later, and a path that
// the source holds none of answers not_found at the bind.
func TestPoint3ABindLendsEverythingBelowIt(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "svc", "svc/bsky")
	f.daemonIn(t, "svc/bsky", "read", "read")
	// The example of the note: the service of the host, as a set and as one.
	newNamed(t, root, `{"name":"set","bind":{"/bsky":"./svc/bsky"}}`)
	newNamed(t, root, `{"name":"one","bind":{"/bsky/read":"./svc/bsky/read"}}`)
	set, one := f.taskIn(t, "set"), f.taskIn(t, "one")
	reaches(t, set, "/bsky/read/Call", "svc/bsky /read/Call")
	reaches(t, one, "/bsky/read/Call", "svc/bsky /read/Call")
	// A daemon that starts later, and one of a realm below, need no bind.
	f.daemonIn(t, "svc/bsky", "write", "write")
	f.realms(t, "svc/bsky/label")
	f.daemonIn(t, "svc/bsky/label", "mods", "mods")
	reaches(t, set, "/bsky/write/Call", "svc/bsky /write/Call")
	reaches(t, set, "/bsky/label/mods/Call", "svc/bsky/label /mods/Call")
	reaches(t, one, "/bsky/write/Call", "not_found")
	// A source may lend a path by a bind of it, by a bind above it that leads
	// to a set, and by a bind below it.
	newNamed(t, root, `{"name":"set/a","bind":{"/x":"/bsky/label"}}`)
	newNamed(t, root, `{"name":"one/a","bind":{"/y":"/bsky"}}`)
	reaches(t, f.taskIn(t, "set/a"), "/x/mods/Call", "svc/bsky/label /mods/Call")
	reaches(t, f.taskIn(t, "one/a"), "/y/read/Call", "svc/bsky /read/Call")
	// A path below a server is lent too, and the server takes it.
	newNamed(t, root, `{"name":"set/c","bind":{"/x":"/bsky/read/Call"}}`)
	newNamed(t, root, `{"name":"c","bind":{"/x":"./svc/bsky/read/Call"}}`)
	reaches(t, f.taskIn(t, "set/c"), "/x", "svc/bsky /read/Call")
	reaches(t, f.taskIn(t, "c"), "/x", "svc/bsky /read/Call")
	for _, body := range []string{
		`{"name":"set/b","bind":{"/x":"/other"}}`,
		`{"name":"one/b","bind":{"/x":"/bsky/write"}}`,
		`{"name":"b","bind":{"/x":"./svc/none"}}`,
		`{"name":"b","bind":{"/x":"/model/none"}}`,
	} {
		wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/New", body), http.StatusNotFound, "not_found")
	}
}

// Point 4: only a set takes a longer bind below it, no realm has two binds with
// one left side, and a realm has at most 128 binds.
func TestPoint4ALongerBindIsTakenBelowASetOnly(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "svc", "svc/bsky")
	f.daemonIn(t, "svc/bsky", "read", "read")
	for _, body := range []string{
		`{"name":"d","bind":{"/s":"/test.A","/s/x":"/test.B"}}`,
		`{"name":"d","bind":{"/s":"./svc/bsky","/s/read/x":"/test.B"}}`,
		`{"name":"d","bind":{"/s":"./svc/bsky/read","/s/x":"/test.B"}}`,
	} {
		wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/New", body), http.StatusBadRequest, "invalid_argument")
	}
	newNamed(t, root, `{"name":"d","bind":{"/s":"./svc/bsky","/s/other":"/test.B"}}`)
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/New", `{"name":"e","bind":["test.A","/test.A"]}`), http.StatusBadRequest, "invalid_argument")
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"d","bind":{"/s/read/x":"/test.B"}}`), http.StatusBadRequest, "invalid_argument")
	bound := map[string]string{}
	for i := range 128 {
		bound[fmt.Sprintf("/n/x%d", i)] = "/test.A"
	}
	body, _ := json.Marshal(map[string]any{"name": "many", "bind": bound})
	newNamed(t, root, string(body))
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"many","bind":{"/more":"/test.A"}}`), http.StatusBadRequest, "invalid_argument")
}

// Points 4 and 5, with the guard of the note: the longest left side wins.
func TestPoint5TheGuardNarrowsOneNameOfASet(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "svc", "svc/ant", "svc/llama")
	f.daemonIn(t, "svc/ant", "anthropic", "anthropic")
	f.daemonIn(t, "svc/llama", "llama", "llama")
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/model/anthropic":"./svc/ant/anthropic","/model/llama":"./svc/llama/llama"}}`)
	newNamed(t, root, `{"name":"foo","bind":["/model","sealab.realm","sealab.task"]}`)
	newNamed(t, root, `{"name":"foo/guard","bind":["/model/anthropic","sealab.realm","sealab.task"]}`)
	budget := f.daemonIn(t, "foo/guard", "budget", "budget")
	newNamed(t, root, `{"name":"foo/work","bind":{"/model":"/model","/model/anthropic":"./guard/budget","/sealab.realm":"/sealab.realm"}}`)
	newNamed(t, root, `{"name":"foo/trusted","bind":["/model"]}`)
	newNamed(t, root, `{"name":"foo/work/below","bind":["/model"]}`)
	const ant, llama, guarded = "svc/ant /anthropic/Call", "svc/llama /llama/Call", "foo/guard /budget/Call"
	for _, x := range []struct{ realm, anthropic, llama string }{
		{"foo", ant, llama},
		{"foo/guard", ant, "not_found"},
		{"foo/work", guarded, llama},
		{"foo/trusted", ant, llama},
		{"foo/work/below", guarded, llama},
	} {
		task := f.taskIn(t, x.realm)
		reaches(t, task, "/model/anthropic/Call", x.anthropic)
		reaches(t, task, "/model/llama/Call", x.llama)
	}
	work := f.taskIn(t, "foo/work")
	callOK(t, root, taskSvc+"/StopDaemon", `{"realm":"foo/guard","daemon":"budget"}`)
	reaches(t, work, "/model/anthropic/Call", "unavailable")
	callOK(t, root, taskSvc+"/RemoveDaemon", `{"realm":"foo/guard","daemon":"`+budget+`"}`)
	reaches(t, work, "/model/anthropic/Call", "unavailable")
	callOK(t, root, realmSvc+"/Remove", `{"realm":"foo/guard"}`)
	reaches(t, work, "/model/anthropic/Call", "unavailable")
}

// The shape of /atrt in the note: a realm takes a set of the root below a
// shorter path, and a realm below takes one path of it.
func TestPoint5AProjectTakesItsSetBelowAShorterPath(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "svc", "svc/read", "svc/account")
	f.daemonIn(t, "svc/read", "read", "read")
	f.daemonIn(t, "svc/account", "simhorse", "simhorse")
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/atrt/bsky/read":"./svc/read/read","/atrt/bsky/account/simhorse":"./svc/account/simhorse"}}`)
	newNamed(t, root, `{"name":"atrt","bind":{"/bsky":"/atrt/bsky"}}`)
	newNamed(t, root, `{"name":"atrt/bot","bind":{"/bsky/account":"/bsky/account/simhorse"}}`)
	atrt, bot := f.taskIn(t, "atrt"), f.taskIn(t, "atrt/bot")
	reaches(t, atrt, "/bsky/read/Call", "svc/read /read/Call")
	reaches(t, atrt, "/bsky/account/simhorse/Call", "svc/account /simhorse/Call")
	reaches(t, bot, "/bsky/account/Call", "svc/account /simhorse/Call")
	reaches(t, bot, "/bsky/read/Call", "not_found")
}

// Points 5 and 6: the rest of the path goes to the server.
func TestPoint5TheRestOfThePathGoesToTheServer(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "svc")
	f.daemonIn(t, "svc", "g", "git")
	newNamed(t, root, `{"name":"d","bind":{"/a/b":"./svc/git","test.A":"test.A"}}`)
	task := f.taskIn(t, "d")
	reaches(t, task, "/a/b/Call/x/y.git/info", "svc /git/Call/x/y.git/info")
	reaches(t, task, "/test.A/Call/x", hostAnswer("test.A", "/Call/x"))
	for _, path := range []string{"/a/b/Call/..", "/a/b/Call//x", "/a/b/Call/x%2f", "/test.A/bad-endpoint"} {
		reaches(t, task, path, "not_found")
	}
}

// Point 7: what each path that leads to no server answers.
func TestPoint7TheAnswersOfAPathWithNoServer(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "svc", "svc/bsky")
	read := f.daemonIn(t, "svc/bsky", "read", "read")
	newNamed(t, root, `{"name":"d","bind":{"/set":"./svc/bsky","/one":"./svc/bsky/read","/set/gone/x":"/test.A"}}`)
	task := f.taskIn(t, "d")
	reaches(t, task, "/none/Call", "not_found")
	reaches(t, task, "/set/none/Call", "not_found")
	reaches(t, task, "/set/gone/x/Call", hostAnswer("test.A", "/Call"))
	// The set gains a server above a longer bind.
	f.daemonIn(t, "svc/bsky", "gone", "gone")
	reaches(t, task, "/set/gone/x/Call", "unavailable")
	if !strings.Contains(f.log.String(), "/set/gone, which leads to a server") {
		t.Errorf("the log does not say why: %s", f.log.String())
	}
	reaches(t, task, "/set/gone/Call", "svc/bsky /gone/Call")
	callOK(t, root, taskSvc+"/StopDaemon", `{"realm":"svc/bsky","daemon":"read"}`)
	reaches(t, task, "/one/Call", "unavailable")
	callOK(t, root, taskSvc+"/RemoveDaemon", `{"realm":"svc/bsky","daemon":"`+read+`"}`)
	reaches(t, task, "/one/Call", "unavailable")
	reaches(t, task, "/set/read/Call", "not_found")
	callOK(t, root, realmSvc+"/Remove", `{"realm":"svc/bsky"}`)
	reaches(t, task, "/one/Call", "unavailable")
	reaches(t, task, "/set/read/Call", "unavailable")
}

// Point 8: Show gives each bind as two paths.
func TestPoint8ShowGivesEachBindAsTwoPaths(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "a/r")
	f.daemonIn(t, "a/r", "s", "s")
	callOK(t, root, realmSvc+"/Bind", `{"realm":"a","bind":{"/bot/x":"./r/s"}}`)
	want := []string{"/bot/x=./r/s", "/test.A=/test.A", "/test.B=/test.B"}
	if got := bindsOf(t, root, "a"); !slices.Equal(got, want) {
		t.Errorf("a holds %v, want %v", got, want)
	}
	for _, e := range rawShow(t, root, "a") {
		if e["name"] == "/test.A" && e["to"] != "/test.A" {
			t.Errorf("to of /test.A is %v", e["to"])
		}
		if e["name"] == "/bot/x" && e["protocol"] != "x.example/s/v1" {
			t.Errorf("the protocol of /bot/x is %v", e["protocol"])
		}
	}
}

// entries returns the answer of GET of path as "SERVICE", with "/" after a
// set, and "!" after an error, and whether the answer says that it is cut.
func listedPaths(t *testing.T, c caller, path, member string) ([]string, bool) {
	t.Helper()
	a := mustCall(t, c, "GET", path, "")
	var body struct {
		Entries, Services []struct {
			Service string
			Set     bool
			Error   any
		}
		Cut bool
	}
	if a.status != http.StatusOK || json.Unmarshal(a.body, &body) != nil {
		t.Fatalf("GET %s answers %d %s", path, a.status, a.body)
	}
	list := body.Entries
	if member == "services" {
		list = body.Services
	}
	var out []string
	for _, e := range list {
		s := e.Service
		if e.Set {
			s += "/"
		}
		if e.Error != nil {
			s += "!"
		}
		out = append(out, s)
	}
	return out, body.Cut
}

// Point 9: GET of a set lists what is directly below it, and GET / gives each
// server that the realm reaches.
func TestPoint9APathThatIsASetIsListed(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "svc", "svc/bsky", "svc/bsky/label")
	f.daemonIn(t, "svc/bsky", "read", "read")
	f.daemonIn(t, "svc/bsky/label", "mods", "mods")
	newNamed(t, root, `{"name":"d","bind":{"/bsky":"./svc/bsky","/bsky/other":"/test.A","/gone":"./svc/bsky/read"}}`)
	task := f.taskIn(t, "d")
	for path, want := range map[string][]string{
		"/bsky":       {"/bsky/label/", "/bsky/other", "/bsky/read"},
		"/bsky/label": {"/bsky/label/mods"},
	} {
		if got, _ := listedPaths(t, task, path, "entries"); !slices.Equal(got, want) {
			t.Errorf("GET %s lists %v, want %v", path, got, want)
		}
	}
	for path, want := range map[string]string{"/bsky/read": `"service":"/bsky/read"`, "/gone": `"service":"/gone"`} {
		a := mustCall(t, task, "GET", path, "")
		if a.status != http.StatusOK || !strings.Contains(string(a.body), want) {
			t.Errorf("GET %s answers %d %s", path, a.status, a.body)
		}
	}
	got, cut := listedPaths(t, task, "/", "services")
	want := []string{"/bsky/label/mods", "/bsky/other", "/bsky/read", "/gone"}
	if !slices.Equal(got, want) || cut {
		t.Errorf("GET / gives %v, cut %v, want %v", got, cut, want)
	}
	if a := mustCall(t, task, "GET", "/none", ""); a.status != http.StatusNotFound {
		t.Errorf("GET /none answers %d %s", a.status, a.body)
	}
}

// Point 9: GET / holds at most 256 entries, and says when the list is cut.
func TestPoint9TheListingOfEveryServerIsCut(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "svc")
	var names []string
	for i := range 3 {
		names = append(names, fmt.Sprintf("s%d", i))
	}
	f.daemonIn(t, "svc", "s", names...)
	bound := map[string]string{}
	for i := range 100 {
		bound[fmt.Sprintf("/n%03d", i)] = "./svc"
	}
	body, _ := json.Marshal(map[string]any{"name": "many", "bind": bound})
	newNamed(t, root, string(body))
	got, cut := listedPaths(t, f.taskIn(t, "many"), "/", "services")
	if len(got) != 256 || !cut {
		t.Errorf("GET / gives %d entries, cut %v, want 256 and true", len(got), cut)
	}
}

// A path leads to a task that serves as it leads to a daemon.
func TestPoint3APathLeadsToATaskThatServes(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "kid")
	id := spawnIn(t, root, servingBody("kid", "name"))
	f.serveTask(t, id, "name")
	newNamed(t, root, `{"name":"d","bind":{"/a":"./kid/name"}}`)
	reaches(t, f.taskIn(t, "d"), "/a/Call", `{"ok":true}`)
}

// A set holds the name that a task serves, in its realm and in each realm on
// the way down to it, and GET of the set lists it.
func TestPoint3ASetHoldsTheNameThatATaskServes(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "svc", "svc/kid")
	id := spawnIn(t, root, servingBody("svc/kid", "name"))
	f.serveTask(t, id, "name")
	newNamed(t, root, `{"name":"d","bind":{"/s":"./svc"}}`)
	task := f.taskIn(t, "d")
	reaches(t, task, "/s/kid/name/Call", `{"ok":true}`)
	for path, want := range map[string]string{"/s": `"service":"/s/kid","set":true`, "/s/kid": `"service":"/s/kid/name"`} {
		a := mustCall(t, task, "GET", path, "")
		if a.status != http.StatusOK || !strings.Contains(string(a.body), want) {
			t.Errorf("GET %s answers %d %s, want %s", path, a.status, a.body, want)
		}
	}
}
