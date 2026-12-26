package linker

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

const proto = "example.org/echo/v1"

// namesTable is the host of these tests: test.A has a protocol, and test.B
// has none.
func namesTable() *fakeHost {
	return hostOf(map[string]http.Handler{
		serviceA: stating(serviceA, proto),
		"test.B": answering("test.B"),
	})
}

// pathSeen returns the path that answering saw, from its answer.
func pathSeen(t *testing.T, a answer) string {
	t.Helper()
	if a.status != http.StatusOK {
		t.Fatalf("the call answered %d %s", a.status, a.body)
	}
	var got struct{ Service, Path string }
	if err := json.Unmarshal(a.body, &got); err != nil {
		t.Fatalf("the call answered %s", a.body)
	}
	return got.Path
}

// twoLevels makes, for the host, the realm "a" that binds anthropic.cheap to
// test.A and holds both of the system's services, and runs the task A in it;
// A makes the realm "b" that binds anthropic to anthropic.cheap and runs the task B in
// it. It returns A and B.
func twoLevels(t *testing.T, l *Linker, dir string) (a, b string) {
	t.Helper()
	root := rootCaller(l)
	newNamed(t, root, `{"name":"a","bind":{"anthropic.cheap":"`+serviceA+`","`+RealmService+`":"`+RealmService+`","`+TaskService+`":"`+TaskService+`"}}`)
	a = spawnIn(t, root, `{"realm":"a","image":"img"}`)
	ca := socketCaller(socketOf(dir, a))
	newBelow(t, ca, `{"name":"b","bind":{"anthropic":"anthropic.cheap"}}`)
	b = spawnIn(t, ca, `{"realm":"b","image":"img"}`)
	return a, b
}

func TestATaskCallsAServiceByANameOfItsRealm(t *testing.T) {
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) { c.Services = namesTable() })
	id := startTask(t, rootCaller(l), `{"anthropic":"`+serviceA+`"}`)
	c := socketCaller(socketOf(dir, id))
	if got := pathSeen(t, mustCall(t, c, "POST", "/anthropic/Call?x=1", `{}`)); got != "/"+serviceA+"/Call" {
		t.Fatalf("the service saw the path %s, want its own name in it", got)
	}
	wantCodeOf(t, mustCall(t, c, "POST", "/"+serviceA+"/Call", `{}`), http.StatusNotFound, service.NotFound)
	if got := heldNames(t, c); !slices.Equal(got, []string{"anthropic"}) {
		t.Fatalf("the task lists %v", got)
	}
}

// A task two levels down calls anthropic, which its maker bound to anthropic.cheap,
// which the host bound to test.A. The service sees its own name, and the task
// reaches neither name above its own.
func TestTheRenameHopsUpToAServiceOfTheHost(t *testing.T) {
	var log lockedBuffer
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) {
		c.Services = namesTable()
		logTo(&log)(c)
	})
	_, b := twoLevels(t, l, dir)
	c := socketCaller(socketOf(dir, b))
	if got := pathSeen(t, mustCall(t, c, "POST", "/anthropic/Call", `{}`)); got != "/"+serviceA+"/Call" {
		t.Fatalf("the service saw the path %s", got)
	}
	for _, name := range []string{"anthropic.cheap", serviceA} {
		wantCodeOf(t, mustCall(t, c, "POST", "/"+name+"/Call", `{}`), http.StatusNotFound, service.NotFound)
	}
	// The line of a call can come after its answer. Wait for the lines of
	// all three calls of b: the loop also checks what a line does not have.
	ofB := func() (out []map[string]any) {
		for _, line := range logLines(t, &log, "call") {
			if line["realm"] == b {
				out = append(out, line)
			}
		}
		return out
	}
	waitFor(t, func() bool { return len(ofB()) >= 3 })
	var found bool
	for _, line := range ofB() {
		if line["service"] == "anthropic" && line["endpoint"] == "Call" {
			found = true
			if line["host_service"] != serviceA {
				t.Fatalf("the line of the call is %v, want host_service %s", line, serviceA)
			}
		}
		if line["service"] != "anthropic" {
			if _, ok := line["host_service"]; ok {
				t.Fatalf("the line of a call of a name that the task does not hold names a service of the host: %v", line)
			}
		}
	}
	if !found {
		t.Fatalf("no line of the call: %s", log.String())
	}
}

func TestNewAndBindRefuseNamesThatAreNeitherAListNorAnObject(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"grow"}`)
	for _, bind := range []string{
		`"` + serviceA + `"`, `1`, `true`, `[1]`, `[["` + serviceA + `"]]`, `{"anthropic":1}`, `{"anthropic":["` + serviceA + `"]}`, `{"anthropic":null}`,
		// A name on the left appears once.
		`{"anthropic":"` + serviceA + `","anthropic":"` + serviceA + `"}`,
		`["` + serviceA + `","` + serviceA + `"]`,
		// A name on the left is a service name.
		`{"no..name":"` + serviceA + `"}`, `{"":"` + serviceA + `"}`,
	} {
		wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/New", `{"name":"x","bind":`+bind+`}`), http.StatusBadRequest, service.InvalidArgument)
		wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"grow","bind":`+bind+`}`), http.StatusBadRequest, service.InvalidArgument)
	}
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"grow","bind":[]}`), http.StatusBadRequest, service.InvalidArgument)
	if n := len(fr.made()); n != 1 {
		t.Fatalf("the Runner got %d Makes", n)
	}
}

// A name on the right that the source does not hold is refused as a name that
// does not exist, whatever the name on the left.
func TestANameOnTheRightThatTheSourceDoesNotHoldIsRefusedAsOneThatDoesNotExist(t *testing.T) {
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) { c.Services = namesTable() })
	a, _ := twoLevels(t, l, dir)
	c := socketCaller(socketOf(dir, a))
	missing := mustCall(t, c, "POST", realmSvc+"/New", `{"name":"x","bind":{"anthropic":"no.such"}}`)
	wantCodeOf(t, missing, http.StatusNotFound, service.NotFound)
	for _, right := range []string{serviceA, "test.B", runner.WriteService, runner.ReadService, "sealab.other"} {
		wantIdentical(t, mustCall(t, c, "POST", realmSvc+"/New", `{"name":"x","bind":{"anthropic":"`+right+`"}}`), missing)
		wantIdentical(t, mustCall(t, c, "POST", realmSvc+"/Bind", `{"realm":"b","bind":{"other":"`+right+`"}}`), missing)
	}
	wantIdentical(t, mustCall(t, c, "POST", realmSvc+"/New", `{"name":"x","bind":["`+serviceA+`"]}`), missing)
}

// A service of the system binds under any path, and a path that reads as the
// system's binds to any service: no right comes from the spelling of a path.
func TestTheSystemsNamesBindUnderAnyName(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, func(c *Config) { c.Services = namesTable() })
	root := rootCaller(l)
	newNamed(t, root, `{"name":"grow"}`)
	for i, bind := range []string{
		`{"realm":"` + RealmService + `"}`,
		`{"tasks":"` + TaskService + `"}`,
		`{"` + TaskService + `":"` + RealmService + `"}`,
		`{"` + RealmService + `":"` + serviceA + `"}`,
		`{"` + TaskService + `":"` + serviceA + `"}`,
		`{"` + runner.ReadService + `":"` + serviceA + `"}`,
		`{"` + runner.WriteService + `":"` + serviceA + `"}`,
		`{"sealab.linker.Realm":"` + serviceA + `"}`,
		`{"sealab.other":"` + serviceA + `"}`,
		`{"sealab":"` + serviceA + `"}`,
	} {
		newNamed(t, root, fmt.Sprintf(`{"name":"x%d","bind":%s}`, i, bind))
		callOK(t, root, realmSvc+"/Bind", `{"realm":"grow","bind":`+bind+`}`)
	}
	// The path says nothing of the service: /tasks is the task service, and
	// the path of the realm service is the host's test.A.
	in := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"grow","image":"img"}`)))
	callOK(t, in, "/tasks/List", `{}`)
	if a := mustCall(t, in, "POST", realmSvc+"/List", `{}`); !strings.Contains(string(a.body), `"service":"`+serviceA+`"`) {
		t.Errorf("the path of the realm service, bound to %s, answers %d %s", serviceA, a.status, a.body)
	}
}

// No service of the Runner resolves for a realm: no New or Bind binds one on
// the right, and a record that names one restores with a name that leads to
// nothing.
func TestNoNameOfARealmReachesTheRunner(t *testing.T) {
	read, seen := runnerLike()
	fr := newFakeRunner()
	l1, dir := newTestLinker(t, fr, func(c *Config) { c.Read = read })
	root := rootCaller(l1)
	for _, bind := range []string{
		`{"w":"` + runner.WriteService + `"}`,
		`{"` + runner.WriteService + `":"` + runner.WriteService + `"}`,
		`{"` + runner.ReadService + `":"` + runner.ReadService + `"}`,
		`{"r":"` + runner.ReadService + `"}`,
	} {
		if a := mustCall(t, root, "POST", realmSvc+"/New", `{"name":"x","bind":`+bind+`}`); a.status == http.StatusOK {
			t.Fatalf("New with %s answered %s", bind, a.body)
		}
	}
	ids := map[string]string{}
	for i, bind := range []string{
		`{"w":"` + runner.WriteService + `"}`,
		`{"` + runner.WriteService + `":"` + runner.WriteService + `"}`,
		`{"r":"` + runner.ReadService + `"}`,
		`{"` + runner.ReadService + `":"` + runner.ReadService + `"}`,
		`{"sealab.linker.Realm":"sealab.linker.Realm"}`,
	} {
		name := fmt.Sprintf("r%d", i)
		id := newNamed(t, root, `{"name":"`+name+`","bind":{"x":"`+serviceA+`"}}`)
		tk := spawnIn(t, root, `{"realm":"`+name+`","image":"img"}`)
		writeRaw(t, l1, id, `{"id":"`+id+`","parent":"root","name":"`+name+`","no_run":true,"services":`+bind+`}`)
		ids[tk] = bind
	}
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	l2 := relink(t, fr, l1, func(c *Config) { c.Read = read })
	l2.cascade.Wait()
	for id, bind := range ids {
		var names map[string]string
		json.Unmarshal([]byte(bind), &names)
		for name := range names {
			wantCodeOf(t, mustCall(t, socketCaller(socketOf(dir, id)), "POST", "/"+name+"/Stop", `{"id":"abcdefgh"}`), http.StatusServiceUnavailable, service.Unavailable)
		}
	}
	if len(*seen) != 0 {
		t.Fatalf("a request reached the Runner: %v", *seen)
	}
}

// writeRaw writes the record of id as data, in place of the Linker's own.
func writeRaw(t *testing.T, l *Linker, id, data string) {
	t.Helper()
	if err := os.WriteFile(recordFile(l, id), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A restart restores every name exactly: a task two levels down reaches the
// service of the host through both realms, and a service that was removed and
// written again under the same name is reached again.
func TestARestartRestoresEveryNameExactly(t *testing.T) {
	fr := newFakeRunner()
	l1, dir := newTestLinker(t, fr, func(c *Config) { c.Services = namesTable() })
	a, b := twoLevels(t, l1, dir)
	rb := realmOfTask(t, l1, b)
	data, err := os.ReadFile(recordFile(l1, rb))
	if err != nil {
		t.Fatal(err)
	}
	var rec map[string]json.RawMessage
	if err := json.Unmarshal(data, &rec); err != nil || string(rec["services"]) != `{"/anthropic":"/anthropic.cheap"}` {
		t.Fatalf("the record of %s is %s, want the maker's name on the right", rb, data)
	}
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	h := hostOf(nil)
	relink(t, fr, l1, func(c *Config) { c.Services = h })
	for _, id := range []string{a, b} {
		wantOpen(t, dir, id)
	}
	c := socketCaller(socketOf(dir, b))
	wantCodeOf(t, mustCall(t, c, "POST", "/anthropic/Call", `{}`), http.StatusServiceUnavailable, service.Unavailable)
	readRoot(t, mustCall(t, c, "GET", "/", "")).wantUnavailable(t, "anthropic")
	h.set(namesTable().s)
	if got := pathSeen(t, mustCall(t, c, "POST", "/anthropic/Call", `{}`)); got != "/"+serviceA+"/Call" {
		t.Fatalf("after the restart the service saw the path %s", got)
	}
	wantCodeOf(t, mustCall(t, c, "POST", "/anthropic.cheap/Call", `{}`), http.StatusNotFound, service.NotFound)
	if got := fr.stopped(); len(got) != 0 {
		t.Fatalf("the restart stopped %v", got)
	}
}

// A record that binds a name to one that its source does not hold does not
// restore, so a record cannot widen what a chain of names reaches.
func TestARestoreRefusesANameBoundToOneThatItsSourceDoesNotHold(t *testing.T) {
	fr := newFakeRunner()
	l1, dir := newTestLinker(t, fr, func(c *Config) { c.Services = namesTable() })
	a, b := twoLevels(t, l1, dir)
	rb := realmOfTask(t, l1, b)
	writeRaw(t, l1, rb, `{"id":"`+rb+`","parent":"`+a+`","name":"b","no_run":true,"services":{"anthropic":"`+serviceA+`"}}`)
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	l2 := relink(t, fr, l1, func(c *Config) { c.Services = namesTable() })
	l2.cascade.Wait()
	wantOpen(t, dir, a)
	wantClosed(t, dir, b)
	wantClosed(t, dir, rb)
}

// The description that a task reads names the name that the task asked for,
// in GET / and in GET /<name> alike, and carries the protocol that the service
// states. The service's own description must name the service's own name.
func TestADescriptionNamesTheNameThatTheTaskAskedFor(t *testing.T) {
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) {
		h := namesTable()
		h.put("test.Liar", describing("test.Liar", description("liar")))
		c.Services = h
	})
	id := startTask(t, rootCaller(l), `{"anthropic":"`+serviceA+`","liar":"test.Liar"}`)
	c := socketCaller(socketOf(dir, id))
	r := readRoot(t, mustCall(t, c, "GET", "/", ""))
	entry := r.entry(t, "anthropic")
	var got struct {
		Service, Protocol string
	}
	if err := json.Unmarshal(must(json.Marshal(entry)), &got); err != nil || got.Service != "anthropic" || got.Protocol != proto {
		t.Fatalf("the entry of anthropic is %v", entry)
	}
	if strings.Contains(string(must(json.Marshal(r))), serviceA) {
		t.Fatalf("GET / names the service of the host: %s", must(json.Marshal(r)))
	}
	one := mustCall(t, c, "GET", "/anthropic", "")
	var oneJSON, entryJSON any
	json.Unmarshal(bareService(t, one.body), &oneJSON)
	json.Unmarshal(must(json.Marshal(entry)), &entryJSON)
	if one.status != http.StatusOK || !reflect.DeepEqual(oneJSON, entryJSON) {
		t.Fatalf("GET /anthropic answered %d %s, want the entry of GET / %s", one.status, one.body, must(json.Marshal(entry)))
	}
	// A service whose description names the realm's name, and not its own,
	// does not follow the contract.
	r.wantUnavailable(t, "liar")
	wantCodeOf(t, mustCall(t, c, "GET", "/liar", ""), http.StatusServiceUnavailable, service.Unavailable)
}

func TestShowSaysWhatARealmHoldsAndWhereEachNameLeads(t *testing.T) {
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) { c.Services = namesTable() })
	root := rootCaller(l)
	a, b := twoLevels(t, l, dir)
	ca := socketCaller(socketOf(dir, a))
	names := func(m map[string]any) []any { return m["services"].([]any) }
	obj := func(kv ...string) map[string]any {
		m := map[string]any{}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}

	// The task about itself: names and protocols, as GET / gives them,
	// the name of its realm and its id.
	self := callOK(t, ca, realmSvc+"/Show", `{}`)
	want := []any{obj("name", "anthropic.cheap", "protocol", proto), obj("name", sysRealm, "protocol", RealmProtocol), obj("name", sysTask, "protocol", TaskProtocol)}
	if !reflect.DeepEqual(names(self), want) || self["name"] != "a" || self["task"] != a {
		t.Fatalf("A about itself: %v, want the names %v", self, want)
	}
	// A realm that it made: also its own name that each leads to.
	child := callOK(t, ca, realmSvc+"/Show", `{"realm":"b"}`)
	want = []any{obj("name", "anthropic", "protocol", proto, "to", "anthropic.cheap", "given", "anthropic.cheap")}
	if !reflect.DeepEqual(names(child), want) {
		t.Fatalf("A about b: %v, want %v", child, want)
	}
	for _, got := range []map[string]any{self, child} {
		if strings.Contains(string(must(json.Marshal(got))), serviceA) {
			t.Fatalf("a task that holds no %s under that name learns it: %v", serviceA, got)
		}
	}
	// The host holds the host's names under their own.
	if got, want := names(callOK(t, root, realmSvc+"/Show", `{"realm":"a"}`)), []any{
		obj("name", "anthropic.cheap", "protocol", proto, "to", serviceA, "given", serviceA), obj("name", sysRealm, "protocol", RealmProtocol, "to", sysRealm, "given", sysRealm), obj("name", sysTask, "protocol", TaskProtocol, "to", sysTask, "given", sysTask),
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the host about a: %v, want %v", got, want)
	}
	if got, want := names(callOK(t, root, realmSvc+"/Show", `{}`)), []any{
		obj("name", sysRealm, "protocol", RealmProtocol), obj("name", sysTask, "protocol", TaskProtocol), obj("name", sysVersion, "protocol", VersionProtocol), obj("name", sysVolume, "protocol", VolumeProtocol), obj("name", serviceA, "protocol", proto), obj("name", "test.B"),
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the host about itself: %v, want %v", got, want)
	}

	// A realm outside the caller's scope answers as one that does not exist.
	none := mustCall(t, ca, "POST", realmSvc+"/Show", `{"realm":"zzzzzzzz"}`)
	wantCodeOf(t, none, http.StatusNotFound, service.NotFound)
	wantAlike(t, mustCall(t, ca, "POST", realmSvc+"/Show", `{"realm":"a"}`), none)
	wantAlike(t, mustCall(t, ca, "POST", realmSvc+"/Show", `{"realm":"`+realmOfTask(t, l, a)+`"}`), none)
	rootNone := mustCall(t, root, "POST", realmSvc+"/Show", `{"realm":"zzzzzzzz"}`)
	wantAlike(t, mustCall(t, root, "POST", realmSvc+"/Show", `{"realm":"b"}`), rootNone)
	// Each answer repeats the reference that the caller gave, and no more.
	wantMessage(t, none, "realm zzzzzzzz not found")
	wantMessage(t, mustCall(t, ca, "POST", realmSvc+"/Show", `{"realm":"a"}`), "realm a not found")
	wantMessage(t, rootNone, "realm zzzzzzzz not found")
	wantMessage(t, mustCall(t, root, "POST", realmSvc+"/Show", `{"realm":"b"}`), "realm b not found")
	wantMessage(t, mustCall(t, ca, "POST", taskSvc+"/Show", `{"task":"nolabel"}`), "task nolabel not found")
	wantMessage(t, mustCall(t, ca, "POST", taskSvc+"/Show", `{"task":"zzzzzzzz"}`), "task zzzzzzzz not found")
	// The realm that A made belongs to a, and the host, which made a, reads
	// it as a/b, with the host's own name that each name leads to.
	if got := callOK(t, root, realmSvc+"/Show", `{"realm":"`+realmOfTask(t, l, b)+`"}`); got["name"] != "a/b" || !reflect.DeepEqual(names(got), []any{obj("name", "anthropic", "protocol", proto, "to", serviceA)}) {
		t.Fatalf("the host about b: %v", got)
	}
	// A task that holds neither service reads itself in GET /.
	wantCodeOf(t, mustCall(t, socketCaller(socketOf(dir, b)), "POST", realmSvc+"/Show", `{}`), http.StatusNotFound, service.NotFound)
}

// The description of New gives bind the schema that a client reads as a list
// of names or an object of names.
func TestNewDescribesBindAsAListOrAnObjectOfNames(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	a := mustCall(t, rootCaller(l), "GET", "/"+RealmService, "")
	var d struct {
		Endpoints []struct {
			Name        string
			InputSchema struct {
				Properties map[string]json.RawMessage
			}
		}
	}
	if err := json.Unmarshal(a.body, &d); err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, e := range d.Endpoints {
		if e.Name != "New" && e.Name != "Bind" {
			continue
		}
		seen++
		var got map[string]any
		if err := json.Unmarshal(e.InputSchema.Properties["bind"], &got); err != nil {
			t.Fatal(err)
		}
		delete(got, "description")
		want := map[string]any{
			"type":                 []any{"array", "object"},
			"items":                map[string]any{"type": "string"},
			"uniqueItems":          true,
			"additionalProperties": map[string]any{"type": "string"},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("the schema of bind of %s is %v, want %v", e.Name, got, want)
		}
	}
	if seen != 2 {
		t.Fatal("no endpoint New or Bind")
	}
}

// aliases returns an object of names that binds n names, a0 and on, to the
// name to.
func aliases(n int, to string) string {
	parts := make([]string, n)
	for i := range parts {
		parts[i] = fmt.Sprintf(`"a%d":%q`, i, to)
	}
	return "{" + strings.Join(parts, ",") + "}"
}

// A realm has at most 128 binds. A New and a Bind that bind more are
// refused before any other check, and the Runner is not called.
func TestTheNamesOfARealmAreBounded(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"grow","bind":`+aliases(60, serviceA)+`}`)
	for _, bind := range []string{aliases(129, serviceA), aliases(129, "no.such"), aliases(5000, serviceA)} {
		wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/New", `{"name":"x","bind":`+bind+`}`), http.StatusBadRequest, service.InvalidArgument)
		wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"grow","bind":`+bind+`}`), http.StatusBadRequest, service.InvalidArgument)
	}
	// A Bind counts the names that the realm holds.
	more := strings.ReplaceAll(aliases(69, serviceA), `"a`, `"b`)
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"grow","bind":`+more+`}`), http.StatusBadRequest, service.InvalidArgument)
	if m := len(fr.made()); m != 1 {
		t.Fatalf("the Runner got %d Makes", m)
	}
	newNamed(t, root, `{"name":"x","bind":`+aliases(128, serviceA)+`}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"grow","bind":`+strings.ReplaceAll(aliases(68, serviceA), `"a`, `"b`)+`}`)
}

// A record with more names than the bound does not keep the Linker from its
// start: the realm is held, as a realm whose names fail any other check of
// New, and so is everything below it.
func TestARestoreHoldsARealmWithMoreNamesThanTheBound(t *testing.T) {
	fr := newFakeRunner()
	l1, dir := newTestLinker(t, fr, nil)
	a := startTask(t, rootCaller(l1), `["`+serviceA+`"]`)
	ra := realmOfTask(t, l1, a)
	keep := startTask(t, rootCaller(l1), aliases(128, serviceA))
	big := strings.TrimSuffix(aliases(128, serviceA), "}") + `,"` + RealmService + `":"` + RealmService + `"}`
	writeRaw(t, l1, ra, `{"id":"`+ra+`","parent":"root","name":"big","no_run":true,"services":`+big+`}`)
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	l2 := relink(t, fr, l1, nil)
	l2.cascade.Wait()
	wantOpen(t, dir, keep)
	wantKept(t, fr, l2, ra, a)
}

// A name on the left that starts with sealab in any case is a name like any
// other: it binds, and a call of it reaches what it is bound to.
func TestANameOnTheLeftThatStartsWithSealabBinds(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"grow"}`)
	for i, left := range []string{"Sealab.task", "SEALAB.realm", "Sealab", "sealabx", "SealabX.y", "sEaLaB.other"} {
		newNamed(t, root, fmt.Sprintf(`{"name":"y%d","bind":{"%s":"%s"}}`, i, left, serviceA))
		callOK(t, root, realmSvc+"/Bind", `{"realm":"grow","bind":{"`+left+`":"`+serviceA+`"}}`)
		in := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"grow","image":"img"}`)))
		if a := mustCall(t, in, "POST", "/"+left+"/Call", `{}`); !strings.Contains(string(a.body), `"service":"`+serviceA+`"`) {
			t.Errorf("a call of %s answers %d %s", left, a.status, a.body)
		}
	}
	newNamed(t, root, `{"name":"x","bind":{"seal":"`+serviceA+`","notsealab":"`+serviceA+`"}}`)
}
