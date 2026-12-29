package linker

// The tests of the system's services at their paths. Each names the point of
// docs/realm-contract.md, "The system's paths", that it holds.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/host"
)

// setEntriesOf returns the member service of each entry of GET of the set path.
func setEntriesOf(t *testing.T, c caller, path string) []string {
	t.Helper()
	a := mustCall(t, c, "GET", path, "")
	var out struct{ Entries []struct{ Service string } }
	if a.status != http.StatusOK || json.Unmarshal(a.body, &out) != nil || out.Entries == nil {
		t.Fatalf("GET %s answers %d %s, want a set", path, a.status, a.body)
	}
	var names []string
	for _, e := range out.Entries {
		names = append(names, e.Service)
	}
	return names
}

// refusedWith fails the test unless a POST of path with body answers the code,
// and returns the message.
func refusedWith(t *testing.T, c caller, path, body, code string) string {
	t.Helper()
	a := mustCall(t, c, "POST", path, body)
	var e struct{ Code, Message string }
	json.Unmarshal(a.body, &e)
	if a.status == http.StatusOK || e.Code != code {
		t.Fatalf("POST %s %s answers %d %s, want %s", path, body, a.status, a.body, code)
	}
	return e.Message
}

// servicesOf returns the member services of the record of id, as it is written.
func servicesOf(t *testing.T, l *Linker, id string) map[string]any {
	t.Helper()
	m, _ := rawRecord(t, l, id)["services"].(map[string]any)
	return m
}

var sysPaths = []string{"/sys/realm", "/sys/service", "/sys/task", "/sys/version", "/sys/volume"}

// Point 1: the Linker serves its own services at /sys/realm, /sys/service,
// /sys/task, /sys/version and /sys/volume, /sys is a set that lists the five, and the root
// holds them with no bind and no record.
func TestTheRootServesItsOwnServicesBelowSys(t *testing.T) {
	f := newServeFixture(t)
	check := func() {
		t.Helper()
		root := rootCaller(f.l)
		if got := setEntriesOf(t, root, "/sys"); !slices.Equal(got, sysPaths) {
			t.Errorf("GET /sys lists %v, want %v", got, sysPaths)
		}
		for _, p := range sysPaths {
			a := mustCall(t, root, "GET", p, "")
			var d struct{ Service string }
			if json.Unmarshal(a.body, &d); a.status != http.StatusOK || d.Service != p {
				t.Errorf("GET %s answers %d %s, want the description of %s", p, a.status, a.body, p)
			}
			if p == "/sys/version" {
				callOK(t, root, p+"/Get", `{}`)
			} else {
				callOK(t, root, p+"/List", `{}`)
			}
		}
		names := heldNames(t, root)
		for _, p := range sysPaths {
			if !slices.Contains(names, p) {
				t.Errorf("GET / of the root lists %v, which lacks %s", names, p)
			}
		}
		if i := slices.IndexFunc(names, func(n string) bool { return strings.HasPrefix(n, "/sealab") || strings.HasPrefix(n, "sealab") }); i >= 0 {
			t.Errorf("GET / of the root lists %s", names[i])
		}
		if own := rawRecord(t, f.l, rootRecordID)["own"]; own != nil {
			t.Errorf("the record of the root holds the binds %v, want none", own)
		}
		// Show of the root lists them as it lists a service of the host: with
		// no source.
		var shown struct{ Services []map[string]any }
		a := mustCall(t, root, "POST", "/sys/realm/Show", `{}`)
		if json.Unmarshal(a.body, &shown); a.status != http.StatusOK {
			t.Fatalf("Show of the root answers %d %s", a.status, a.body)
		}
		var listed []string
		for _, e := range shown.Services {
			if name, _ := e["name"].(string); strings.HasPrefix(name, "/sys/") {
				listed = append(listed, name)
				if len(e) != 2 || e["protocol"] == nil {
					t.Errorf("Show of the root gives %v, want a name and a protocol alone", e)
				}
			}
		}
		if !slices.Equal(listed, sysPaths) {
			t.Errorf("Show of the root lists %v, want %v", listed, sysPaths)
		}
	}
	check()
	f.restart(t, nil)
	check()
}

// Point 2: the telemetry service of the host is at /telemetry/write, and the
// root lends it as any path. The service keeps its own name in the path that
// it gets.
func TestTheRootHoldsTheTelemetryServiceAtItsPath(t *testing.T) {
	f := newServeFixture(t)
	f.l.host.(*fakeHost).put(host.TelemetryReadName, answering(host.TelemetryReadName))
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"tel","bind":["/telemetry/read"]}`)
	newNamed(t, root, `{"name":"all","bind":["/telemetry"]}`)
	check := func() {
		t.Helper()
		f.l.host.(*fakeHost).put(host.TelemetryReadName, answering(host.TelemetryReadName))
		root := rootCaller(f.l)
		want := []string{"/telemetry/read", "/telemetry/write"}
		if got := setEntriesOf(t, root, "/telemetry"); !slices.Equal(got, want) {
			t.Errorf("GET /telemetry lists %v, want %v", got, want)
		}
		reaches(t, root, "/telemetry/read/Usage", hostAnswer(host.TelemetryReadName, "/Usage"))
		reaches(t, f.taskIn(t, "tel"), "/telemetry/read/Usage", hostAnswer(host.TelemetryReadName, "/Usage"))
		reaches(t, f.taskIn(t, "tel"), "/telemetry/write/v1/traces", "not_found")
		reaches(t, f.taskIn(t, "all"), "/telemetry/read/Usage", hostAnswer(host.TelemetryReadName, "/Usage"))
		if got, want := bindsOf(t, root, "tel"), []string{"/telemetry/read=/telemetry/read"}; !slices.Equal(got, want) {
			t.Errorf("Show of tel gives %v, want %v", got, want)
		}
	}
	check()
	f.restart(t, nil)
	check()
}

// Point 3: a realm lends the system's paths as any path: the set, one path, one
// path under another, and a set under another path. A realm that holds
// /sys/task alone makes no realm, and a realm that reaches the realm service by
// another path makes one.
func TestARealmLendsTheSystemsPathsAsAnyPath(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	whole := newNamed(t, root, `{"name":"whole","bind":["/sys"]}`)
	newNamed(t, root, `{"name":"one","bind":["/sys/task"]}`)
	newNamed(t, root, `{"name":"other","bind":{"/t":"/sys/task"}}`)
	newNamed(t, root, `{"name":"set","bind":{"/s":"/sys"}}`)
	newNamed(t, root, `{"name":"set/kid","bind":{"/k/realm":"/s/realm","/k/task":"/s/task"}}`)
	check := func() {
		t.Helper()
		root := rootCaller(f.l)
		in := f.taskIn(t, "whole")
		if got := setEntriesOf(t, in, "/sys"); !slices.Equal(got, sysPaths) {
			t.Errorf("GET /sys in whole lists %v, want %v", got, sysPaths)
		}
		callOK(t, in, "/sys/realm/List", `{}`)
		callOK(t, in, "/sys/volume/List", `{}`)
		in = f.taskIn(t, "one")
		callOK(t, in, "/sys/task/List", `{}`)
		reaches(t, in, "/sys/realm/List", "not_found")
		reaches(t, in, "/sys/volume/List", "not_found")
		in = f.taskIn(t, "other")
		callOK(t, in, "/t/List", `{}`)
		reaches(t, in, "/sys/task/List", "not_found")
		in = f.taskIn(t, "set")
		if got, want := setEntriesOf(t, in, "/s"), []string{"/s/realm", "/s/service", "/s/task", "/s/version", "/s/volume"}; !slices.Equal(got, want) {
			t.Errorf("GET /s in set lists %v, want %v", got, want)
		}
		// The realm reaches the realm service by /s/realm alone, and acts on
		// the realm below it.
		if got := callOK(t, in, "/s/realm/Show", `{"realm":"kid"}`)["name"]; got != "kid" {
			t.Errorf("Show of kid in set names %v", got)
		}
		in = f.taskIn(t, "set/kid")
		callOK(t, in, "/k/realm/List", `{}`)
		callOK(t, in, "/k/task/List", `{}`)
		if got, want := bindsOf(t, root, "other"), []string{"/t=/sys/task"}; !slices.Equal(got, want) {
			t.Errorf("Show of other gives %v, want %v", got, want)
		}
		if got := servicesOf(t, f.l, whole); len(got) != 1 || got["/sys"] != "/sys" {
			t.Errorf("the record of whole holds %v, want /sys=/sys", got)
		}
	}
	check()
	f.restart(t, nil)
	check()
}

// Point 3: a realm that holds the path /sys/realm, and whose path leads to
// another service, reaches no realm service: it acts on no realm.
func TestAPathOfTheRealmServiceToAnotherServiceActsOnNoRealm(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"fake","bind":{"/sys/realm":"/test.A","/sys/task":"/sys/task"}}`)
	newNamed(t, root, `{"name":"fake/kid"}`)
	check := func() {
		t.Helper()
		in := f.taskIn(t, "fake")
		reaches(t, in, "/sys/realm/List", hostAnswer("test.A", "/List"))
		// The task service acts on a realm below only for a caller that
		// reaches the realm service.
		refusedWith(t, in, "/sys/task/Spawn", `{"realm":"kid","image":"img"}`, "not_found")
	}
	check()
	f.restart(t, nil)
	check()
}

// Point 3: a refusal for a caller that reaches no realm service names the
// path of the root, and no name of today.
func TestTheRefusalOfACallerWithNoRealmServiceNamesThePath(t *testing.T) {
	f := newServeFixture(t)
	newNamed(t, rootCaller(f.l), `{"name":"one","bind":["/sys/task"]}`)
	err := f.l.bindOwn(context.Background(), f.l.realms[spawnIn(t, rootCaller(f.l), `{"realm":"one","image":"img"}`)], bindInput{})
	if err == nil || !strings.Contains(err.Error(), "/sys/realm") || strings.Contains(err.Error(), "sealab.realm") {
		t.Errorf("the refusal is %v, want one that names /sys/realm", err)
	}
}

// Point 4: a name that starts with sealab is a name like any other, at a bind
// and at a served name.
func TestANameThatStartsWithSealabIsANameLikeAnyOther(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	d := newNamed(t, root, `{"name":"d","bind":{"/sealab.x":"/test.A","/Sealab/y":"/test.B"}}`)
	f.daemonIn(t, "d", "srv", "sealabd")
	check := func() {
		t.Helper()
		in := f.taskIn(t, "d")
		reaches(t, in, "/sealab.x/Call", hostAnswer("test.A", "/Call"))
		reaches(t, in, "/Sealab/y/Call", hostAnswer("test.B", "/Call"))
		reaches(t, in, "/sealabd/Call", "d /sealabd/Call")
		want := []string{"/Sealab/y=/test.B", "/sealab.x=/test.A", "/sealabd=./sealabd"}
		// The second daemon is there after the restart alone.
		got := slices.DeleteFunc(bindsOf(t, rootCaller(f.l), "d"), func(b string) bool { return strings.HasPrefix(b, "/other=") })
		for i, b := range got {
			// The source of a served name is the daemon's.
			if strings.HasPrefix(b, "/sealabd=") {
				got[i] = "/sealabd=./sealabd"
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("Show of d gives %v, want %v", got, want)
		}
		if got := servicesOf(t, f.l, d); got["/sealab.x"] != "/test.A" || got["/Sealab/y"] != "/test.B" {
			t.Errorf("the record of d holds %v", got)
		}
	}
	check()
	f.restart(t, nil)
	f.daemonIn(t, "d", "srv2", "other")
	check()
}

// Point 4: a realm may serve sys, and then its own /sys is what it serves. The
// served name and a maker's bind of /sys meet with already_exists, and the
// name takes the place of no service of the system for another realm.
func TestARealmMayServeSysAndTakesNoPlaceOfTheSystems(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"own"}`)
	f.daemonIn(t, "own", "srv", "sys")
	newNamed(t, root, `{"name":"own/kid","bind":["/sys"]}`)
	newNamed(t, root, `{"name":"lent","bind":["/sys"]}`)
	newNamed(t, root, `{"name":"part","bind":["/sys/task"]}`)
	check := func() {
		t.Helper()
		root := rootCaller(f.l)
		reaches(t, f.taskIn(t, "own"), "/sys/task/List", "own /sys/task/List")
		// The realm below holds what its maker's /sys is, and the realm beside
		// holds the system's.
		reaches(t, f.taskIn(t, "own/kid"), "/sys/task/List", "own /sys/task/List")
		callOK(t, f.taskIn(t, "lent"), "/sys/task/List", `{}`)
		callOK(t, root, "/sys/task/List", `{}`)
		for _, realm := range []string{"lent", "part"} {
			m := refusedWith(t, root, "/sys/task/NewDaemon", `{"name":"s","realm":"`+realm+`","image":"img","args":["run"],"serve":["sys"]}`, "already_exists")
			if !strings.Contains(m, "sys") {
				t.Errorf("the refusal in %s is %q, want one that names sys", realm, m)
			}
		}
		refusedWith(t, root, "/sys/realm/Bind", `{"realm":"own","bind":["/sys"]}`, "already_exists")
		refusedWith(t, root, "/sys/realm/Bind", `{"realm":"own","bind":["/sys/task"]}`, "already_exists")
	}
	check()
	f.restart(t, nil)
	f.daemonIn(t, "own", "srv2", "other")
	check()
}

// Point 4: the root holds /sys for the Linker, so no bind and no served name
// of the root takes a path of the system's.
func TestTheRootBindsNoPathOfTheSystems(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "svc")
	f.daemonIn(t, "svc", "srv", "x")
	for _, left := range []string{"/sys", "/sys/task", "/sys/task/x", "/telemetry", "/telemetry/write"} {
		m := refusedWith(t, root, "/sys/realm/Bind", `{"bind":{"`+left+`":"./svc/x"}}`, "already_exists")
		if !strings.Contains(m, "/sys") && !strings.Contains(m, "/telemetry") {
			t.Errorf("the refusal of %s is %q", left, m)
		}
	}
	callOK(t, root, "/sys/realm/Bind", `{"bind":{"/sys/other":"./svc/x"}}`)
	reaches(t, root, "/sys/other/Call", "svc /x/Call")
	callOK(t, root, "/sys/task/List", `{}`)
	f.restart(t, nil)
	f.daemonIn(t, "svc", "srv2", "y")
	root = rootCaller(f.l)
	reaches(t, root, "/sys/other/Call", "svc /x/Call")
	callOK(t, root, "/sys/task/List", `{}`)
	if got := setEntriesOf(t, root, "/sys"); !slices.Equal(got, []string{"/sys/other", "/sys/realm", "/sys/service", "/sys/task", "/sys/version", "/sys/volume"}) {
		t.Errorf("GET /sys lists %v", got)
	}
}

var todaysNames = map[string]string{
	"sealab.realm":           "/sys/realm",
	"sealab.task":            "/sys/task",
	"sealab.volume":          "/sys/volume",
	"sealab.telemetry.write": "/telemetry/write",
	"sealab.telemetry.read":  "/telemetry/read",
}

// Point 5: a name of today in a bind and in the path of a request is read as
// its path, and Show and the record give the path.
func TestTodaysNamesAreReadAsTheirPaths(t *testing.T) {
	f := newServeFixture(t)
	f.l.host.(*fakeHost).put(host.TelemetryReadName, answering(host.TelemetryReadName))
	root := rootCaller(f.l)
	list := newNamed(t, root, `{"name":"list","bind":["/sealab.realm","/sealab.task","/sealab.volume","/sealab.telemetry.write","/sealab.telemetry.read"]}`)
	object := newNamed(t, root, `{"name":"object","bind":{"/sealab.realm":"/sealab.realm","/sealab.task":"/sealab.task"}}`)
	newNamed(t, root, `{"name":"other","bind":{"/t":"/sealab.task","/sys/realm":"/sys/realm"}}`)
	check := func() {
		t.Helper()
		f.l.host.(*fakeHost).put(host.TelemetryReadName, answering(host.TelemetryReadName))
		root := rootCaller(f.l)
		var want []string
		for name, path := range todaysNames {
			want = append(want, path+"="+path)
			for _, c := range []caller{root, f.taskIn(t, "list")} {
				old, now := mustCall(t, c, "GET", "/"+name, ""), mustCall(t, c, "GET", path, "")
				// The stand-in for the intake has no description.
				described := strings.Contains(string(now.body), `"service":"`+path+`"`) || path == "/telemetry/write" && now.status == http.StatusServiceUnavailable
				if old.status != now.status || string(old.body) != string(now.body) || !described {
					t.Errorf("GET /%s answers %d %s, and GET %s answers %d %s", name, old.status, old.body, path, now.status, now.body)
				}
			}
		}
		slices.Sort(want)
		if got := bindsOf(t, root, "list"); !slices.Equal(got, want) {
			t.Errorf("Show of list gives %v, want %v", got, want)
		}
		got := servicesOf(t, f.l, list)
		for _, path := range todaysNames {
			if got[path] != path {
				t.Errorf("the record of list holds %v, which lacks %s", got, path)
			}
		}
		if got := servicesOf(t, f.l, object); len(got) != 2 || got["/sys/realm"] != "/sys/realm" || got["/sys/task"] != "/sys/task" {
			t.Errorf("the record of object holds %v", got)
		}
		in := f.taskIn(t, "object")
		callOK(t, in, "/sealab.task/List", `{}`)
		callOK(t, in, "/sealab.realm/List", `{}`)
		reaches(t, in, "/sealab.volume/List", "not_found")
		reaches(t, f.taskIn(t, "list"), "/sealab.telemetry.read/Usage", hostAnswer(host.TelemetryReadName, "/Usage"))
		// A realm that holds the service under another path alone answers
		// not_found, and the message names that path.
		in = f.taskIn(t, "other")
		callOK(t, in, "/t/List", `{}`)
		if m := refusedWith(t, in, "/sealab.task/List", `{}`, "not_found"); !strings.Contains(m, "/t") || !strings.Contains(m, "/sys/task") {
			t.Errorf("the refusal of /sealab.task in other is %q, want one that names /sys/task and /t", m)
		}
		if m := refusedWith(t, f.taskIn(t, "list"), "/sealab.task/None", `{}`, "not_found"); strings.Contains(m, "/sys") {
			t.Errorf("the refusal of an endpoint that is not there is %q", m)
		}
	}
	check()
	f.restart(t, nil)
	check()
}

// Point 5: a record of today's form restores, for the root, a realm and a realm
// below, each answers as before, and the next change of a realm writes its
// record in the new form.
func TestARecordOfTodaysFormRestoresAndIsWrittenAnewAtAChange(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "svc")
	f.daemonIn(t, "svc", "srv", "x")
	callOK(t, root, "/sys/realm/Bind", `{"bind":{"/team.x":"./svc/x"}}`)
	top := newNamed(t, root, `{"name":"top","bind":["/sys","/team.x","/telemetry/write"]}`)
	kid := newNamed(t, root, `{"name":"top/kid","bind":["/sys/task","/sys/realm"]}`)
	f.restart(t, map[string]map[string]any{
		rootRecordID: {"own": map[string]string{"team.x": "svc/x"}},
		top:          {"services": map[string]string{"sealab.realm": "sealab.realm", "sealab.task": "sealab.task", "sealab.volume": "sealab.volume", "team.x": "team.x", "sealab.telemetry.write": "sealab.telemetry.write"}},
		kid:          {"services": map[string]string{"/sealab.task": "/sealab.task", "/sealab.realm": "/sealab.realm"}},
	})
	f.daemonIn(t, "svc", "srv2", "y")
	root = rootCaller(f.l)
	reaches(t, root, "/team.x/Call", "svc /x/Call")
	callOK(t, root, "/sealab.realm/List", `{}`)
	callOK(t, root, "/sys/realm/List", `{}`)
	for _, realm := range []string{"top", "top/kid"} {
		in := f.taskIn(t, realm)
		for _, p := range []string{"/sealab.task", "/sys/task", "/sealab.realm", "/sys/realm"} {
			callOK(t, in, p+"/List", `{}`)
		}
	}
	in := f.taskIn(t, "top")
	callOK(t, in, "/sealab.volume/List", `{}`)
	reaches(t, in, "/team.x/Call", "svc /x/Call")
	reaches(t, in, "/sealab.telemetry.write/v1/traces", "{}")
	reaches(t, f.taskIn(t, "top/kid"), "/sys/volume/List", "not_found")
	want := []string{"/sys/realm=/sys/realm", "/sys/task=/sys/task", "/sys/volume=/sys/volume", "/team.x=/team.x", "/telemetry/write=/telemetry/write"}
	if got := bindsOf(t, root, "top"); !slices.Equal(got, want) {
		t.Errorf("Show of top gives %v, want %v", got, want)
	}
	// A change writes the record in the new form.
	callOK(t, root, "/sys/realm/Bind", `{"realm":"top/kid","bind":["/team.x"]}`)
	if got := servicesOf(t, f.l, kid); len(got) != 3 || got["/sys/task"] != "/sys/task" || got["/sys/realm"] != "/sys/realm" {
		t.Errorf("the record of kid after a change holds %v", got)
	}
	f.restart(t, nil)
	callOK(t, f.taskIn(t, "top/kid"), "/sealab.task/List", `{}`)
}

// The Linker does not start while the host has a service sys or telemetry, or
// with a record of the root that binds a path that is one of the six, is
// above one or is below one. No record changes, and the Linker starts when
// the cause is gone.
func TestTheLinkerDoesNotStartOverAPathOfTheSystems(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "svc")
	f.daemonIn(t, "svc", "srv", "x")
	callOK(t, root, "/sys/realm/Bind", `{"bind":{"/team.x":"./svc/x"}}`)
	if err := f.l.Close(); err != nil {
		t.Fatal(err)
	}
	own := readRecordMap(t, f.l, rootRecordID)["own"]
	for _, c := range []struct {
		name, service, bind, want string
	}{
		{"a service sys of the host", "sys", "", "the host has a service sys"},
		{"a service telemetry of the host", "telemetry", "", "the host has a service telemetry"},
		{"a bind of a path of the six", "", "/sys/task", "the record of the root binds /sys/task, which meets /sys/task"},
		{"a bind of the version path", "", "/sys/version", "the record of the root binds /sys/version, which meets /sys/version"},
		{"a bind above the six", "", "/telemetry", "the record of the root binds /telemetry, which meets /telemetry/"},
		{"a bind below one of the six", "", "/sys/realm/deep", "the record of the root binds /sys/realm/deep, which meets /sys/realm"},
	} {
		if c.bind != "" {
			putRecord(t, f.l, rootRecordID, map[string]any{"own": map[string]string{c.bind: "./svc/x"}})
		}
		written, err := os.ReadFile(recordFile(f.l, rootRecordID))
		if err != nil {
			t.Fatal(err)
		}
		l, err := newLinkerAt(t, f.fr, f.l.dir, f.l.state, func(cfg *Config) {
			f.config(cfg)
			if c.service != "" {
				cfg.Services.(*fakeHost).put(c.service, answering(c.service))
			}
		})
		if err == nil {
			l.Close()
			t.Fatalf("%s: the Linker starts", c.name)
		}
		if !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "every record stays") {
			t.Errorf("%s: the start fails with %q, want %q", c.name, err, c.want)
		}
		// A bind of the root has a way out: the line says what to type, with
		// the path that the record holds.
		if c.bind != "" {
			for _, want := range []string{"with the Linker from before the update running", `"sealab realm unbind --bind ` + c.bind + `"`, "and then update again"} {
				if !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "\n") {
					t.Errorf("%s: the start fails with %q, want one line with %q", c.name, err, want)
				}
			}
		}
		// The check of a switch reads the directory of the services as it
		// is, so another name alone leaves the old directory to refuse.
		if c.service != "" && !strings.Contains(err.Error(), "remove the directory "+c.service+" from the directory of the host's services") {
			t.Errorf("%s: the start fails with %q, with no way to take the old name away", c.name, err)
		}
		if after, _ := os.ReadFile(recordFile(f.l, rootRecordID)); string(after) != string(written) {
			t.Errorf("%s: the record of the root changed to %s", c.name, after)
		}
		putRecord(t, f.l, rootRecordID, map[string]any{"own": own})
	}
	f.l = relink(t, f.fr, f.l, f.config)
	reaches(t, rootCaller(f.l), "/team.x/Call", "svc /x/Call")
}

// For each service, a realm keeps the first maxReached paths that lead to it.
// A path beyond them calls the service, and a realm below that holds the
// service through such a path alone holds it for no check.
func TestARealmKeepsTheFirstPathsThatLeadToOneService(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	binds := map[string]string{}
	for i := range 100 {
		binds[fmt.Sprintf("/p/a%03d", i)] = "/sys/task"
	}
	body, _ := json.Marshal(map[string]any{"name": "m", "bind": binds})
	newNamed(t, root, string(body))
	b := newNamed(t, root, `{"name":"m/b","bind":{"/s1":"/p","/s2":"/p","/s3":"/p"}}`)
	c := newNamed(t, root, `{"name":"m/b/c","bind":{"/t":"/s3/a099","/u":"/s1/a000"}}`)
	d := newNamed(t, root, `{"name":"m/b/d","bind":{"/t":"/s3/a099"}}`)
	reached := func(id string) []string {
		f.l.mu.Lock()
		h := f.l.realms[id].held
		f.l.mu.Unlock()
		return h.reached(TaskPath)
	}
	if got := reached(b); len(got) != maxReached || got[0] != "s1/a000" || got[maxReached-1] != "s3/a055" {
		t.Errorf("b keeps %d paths, from %s to %s, want %d, from s1/a000 to s3/a055", len(got), got[0], got[len(got)-1], maxReached)
	}
	if got := reached(c); !slices.Equal(got, []string{"u"}) {
		t.Errorf("c keeps %v, want u alone", got)
	}
	if got := reached(d); len(got) != 0 {
		t.Errorf("d keeps %v, want none", got)
	}
	callOK(t, f.taskIn(t, "m/b/d"), "/t/List", `{}`)
}
