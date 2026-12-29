package linker

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// On the host, a local path of one part that leads to nothing is refused.
func TestABindOfTheHostRefusesALocalNameThatItDoesNotHold(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	for body, name := range map[string]string{
		`{"bind":{"/a":"./nothing"}}`:           "nothing",
		`{"bind":{"/a2":"./test.A"}}`:           "test.A",
		`{"exact":true,"bind":{"/a":"./gone"}}`: "gone",
	} {
		a := mustCall(t, root, "POST", realmSvc+"/Bind", body)
		wantCodeOf(t, a, http.StatusNotFound, "not_found")
		if m := messageOf(a); !strings.Contains(m, "the host holds no served name "+name+":") {
			t.Errorf("Bind %s says %q", body, m)
		}
	}
}

// A record that holds a circle of inward binds restores, and leads nowhere.
func TestACircleOfARecordLeadsNowhere(t *testing.T) {
	f := newServeFixture(t)
	f.realms(t, "o")
	id := realmIDOf(t, f.l, "o")
	f.restart(t, map[string]map[string]any{id: {"own": map[string]string{"/a": "./b", "/b": "./a"}}})
	reaches(t, f.taskIn(t, "o"), "/a/Call", "unavailable")
}

// GET lists a set that a local path leads to.
func TestGETListsASetThatALocalPathLeadsTo(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "o", "o/r", "o/r/x")
	f.daemonIn(t, "o/r/x", "s", "s")
	callOK(t, root, realmSvc+"/Bind", `{"realm":"o","bind":{"/c":"./r/x"}}`)
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/rc":"./o/r/x"}}`)
	newNamed(t, root, `{"name":"u","bind":{"/c":"./o/r/x","/rc":"/rc","/c1":"./o/r"}}`)
	task := f.taskIn(t, "u")
	for set, entry := range map[string]string{"/c": "/c/s", "/rc": "/rc/s", "/c1": "/c1/x/"} {
		for _, c := range []struct {
			c    caller
			path string
		}{{task, set}, {root, "/@" + realmIDOf(t, f.l, "u") + ":" + set[1:]}} {
			if got, _ := listedPaths(t, c.c, c.path, "entries"); !slices.Equal(got, []string{entry}) {
				t.Errorf("GET %s lists %v", c.path, got)
			}
		}
	}
	got, _ := listedPaths(t, task, "/", "services")
	if want := []string{"/c/s", "/c1/x/s", "/rc/s"}; !slices.Equal(got, want) {
		t.Errorf("GET / gives %v, want %v", got, want)
	}
}

// Show gives the source of an inward bind whose two sides are one.
func TestShowGivesTheSourceOfABindWhoseSidesAreOne(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "o", "o/r", "kid")
	f.daemonIn(t, "o/r", "q", "q")
	f.daemonIn(t, "kid", "q", "q")
	callOK(t, root, realmSvc+"/Bind", `{"realm":"o","bind":["/sealab.realm"]}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"o","bind":{"/r":"./r"}}`)
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/kid":"./kid"}}`)
	task := f.taskIn(t, "o")
	for name, x := range map[string]struct {
		c                 caller
		body, entry, want string
	}{
		"the task":            {task, `{}`, "/r", "/r=./r"},
		"the host of o":       {root, `{"realm":"o"}`, "/r", "/r=./r"},
		"the host of its own": {root, `{}`, "/kid", "/kid=./kid"},
	} {
		var out struct {
			Services []struct{ Name, Source string }
		}
		a := mustCall(t, x.c, "POST", realmSvc+"/Show", x.body)
		if err := json.Unmarshal(a.body, &out); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, e := range out.Services {
			if e.Name == x.entry {
				got = append(got, e.Name+"="+e.Source)
			}
		}
		if !slices.Equal(got, []string{x.want}) {
			t.Errorf("%s: Show gives %v, want %s: %s", name, got, x.want, a.body)
		}
	}
	// A realm below holds the bind from o: its source starts at the root.
	newNamed(t, root, `{"name":"o/c","bind":["/r"]}`)
	var out struct {
		Services []struct{ Name, Source string }
	}
	a := mustCall(t, root, "POST", realmSvc+"/Show", `{"realm":"o/c"}`)
	if err := json.Unmarshal(a.body, &out); err != nil || len(out.Services) != 1 || out.Services[0].Source != "/o/r" {
		t.Errorf("Show of o/c answers %s, want the source /o/r of /r", a.body)
	}
}

// A Bind that repeats a bind as the realm holds it is taken when the realm
// that it names is gone: the bind is no circle of inward names.
func TestABindRepeatsABindWhoseSidesAreOneAfterItsRealmIsGone(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "o", "o/r")
	callOK(t, root, realmSvc+"/Bind", `{"realm":"o","bind":{"/r":"./r"}}`)
	callOK(t, root, realmSvc+"/Remove", `{"realm":"o/r"}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"o","exact":true,"bind":{"/r":"./r","/test.A":"/test.A"}}`)
}
