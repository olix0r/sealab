package linker

// The tests of the names that a record from before can hold as paths:
// docs/realm-contract.md, "The system's paths".

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

// fiveNames are the five names that an earlier Linker read as paths, each with
// its path.
var fiveNames = map[string]string{
	"sealab.realm":           "/sys/realm",
	"sealab.task":            "/sys/task",
	"sealab.volume":          "/sys/volume",
	"sealab.telemetry.write": "/telemetry/write",
	"sealab.telemetry.read":  "/telemetry/read",
}

// A caller's name of before is a name like any other: a daemon serves it, a bind
// holds it, no path of the system answers under it, and it stays after a start.
// A name of before that a caller gives to the root as an inward name stays a
// name like any other across restarts. readRoot() reads the root's record
// apart from rewriteBefore(), so this holds that reader: were it to read the
// name as a path, the Linker would not start.
func TestANameOfBeforeThatACallerGivesTheRootStaysAcrossARestart(t *testing.T) {
	for name := range fiveNames {
		t.Run(name, func(t *testing.T) {
			f := newServeFixture(t)
			f.realms(t, "svc")
			f.daemonIn(t, "svc", "srv", "x")
			callOK(t, rootCaller(f.l), "/sys/realm/Bind", `{"bind":{"/`+name+`":"./svc/x"}}`)
			newNamed(t, rootCaller(f.l), `{"name":"u","bind":["/`+name+`"]}`)
			for range 2 {
				f.restart(t, nil)
				reaches(t, f.taskIn(t, "u"), "/"+name+"/Call", "svc /x/Call")
			}
		})
	}
}

func TestANameOfBeforeThatACallerGivesIsANameLikeAnyOther(t *testing.T) {
	for name := range fiveNames {
		t.Run(name, func(t *testing.T) {
			f := newServeFixture(t)
			root := rootCaller(f.l)
			svc := newNamed(t, root, `{"name":"svc"}`)
			f.daemonIn(t, "svc", "srv", name)
			lent := newNamed(t, root, `{"name":"lent","bind":{"/`+name+`":"/test.A"}}`)
			newNamed(t, root, `{"name":"paths","bind":["/sys","/telemetry"]}`)
			check := func() {
				t.Helper()
				reaches(t, f.taskIn(t, "svc"), "/"+name+"/Call", "svc /"+name+"/Call")
				reaches(t, f.taskIn(t, "lent"), "/"+name+"/Call", hostAnswer("test.A", "/Call"))
				reaches(t, f.taskIn(t, "paths"), "/"+name+"/List", "not_found")
				if got := servicesOf(t, f.l, lent); got["/"+name] != "/test.A" {
					t.Errorf("the record of lent holds %v", got)
				}
			}
			check()
			before, err := os.ReadFile(f.l.recordPath(svc))
			if err != nil {
				t.Fatal(err)
			}
			f.restart(t, nil)
			f.daemonIn(t, "svc", "srv2", "other")
			f.daemonIn(t, "svc", "srv3", "x"+name)
			if after, _ := os.ReadFile(f.l.recordPath(svc)); string(after) != string(before) {
				t.Errorf("the record of svc is %s, was %s", after, before)
			}
			if got := servicesOf(t, f.l, lent); got["/"+name] != "/test.A" {
				t.Errorf("the record of lent after a start holds %v", got)
			}
		})
	}
}

// The start rewrites each record from before that holds one of the five names,
// also the record of a realm that does not restore, and of a realm below it.
func TestTheStartWritesARecordFromBeforeInPaths(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	top := newNamed(t, root, `{"name":"top","bind":["/sys","/telemetry"]}`)
	kid := newNamed(t, root, `{"name":"top/kid","bind":["/sys/task"]}`)
	gone := newNamed(t, root, `{"name":"gone","bind":["/sys/task"]}`)
	below := newNamed(t, root, `{"name":"gone/below","bind":["/sys/task"]}`)
	var list []string
	for name := range fiveNames {
		list = append(list, name)
	}
	slices.Sort(list)
	all := map[string]string{}
	for _, name := range list {
		all[name] = name
	}
	task := map[string]string{"/sealab.task": "/sealab.task"}
	f.restart(t, map[string]map[string]any{
		top:   {"paths": nil, "services": all},
		kid:   {"paths": nil, "services": task},
		gone:  {"paths": nil, "services": task, "networks": map[string]string{"gone": "gone"}},
		below: {"paths": nil, "services": task},
	})
	want := map[string]any{}
	for _, path := range fiveNames {
		want[path] = path
	}
	if got := servicesOf(t, f.l, top); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("the record of top holds %v, want %v", got, want)
	}
	for what, id := range map[string]string{"kid": kid, "gone": gone, "below": below} {
		if got := servicesOf(t, f.l, id); len(got) != 1 || got["/sys/task"] != "/sys/task" {
			t.Errorf("the record of %s holds %v, want /sys/task", what, got)
		}
	}
	callOK(t, f.taskIn(t, "top/kid"), "/sys/task/List", `{}`)
}

// A write of a record from before that fails fails the start with a message
// that names the record, and that record stays as it is. The next start
// writes it.
func TestAFailedWriteOfARecordFromBeforeFailsTheStart(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	top := newNamed(t, root, `{"name":"top","bind":["/sys/task"]}`)
	kid := newNamed(t, root, `{"name":"top/kid","bind":["/sys/task"]}`)
	if err := f.l.Close(); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{top, kid} {
		putRecord(t, f.l, id, map[string]any{"paths": nil, "services": map[string]string{"/sealab.task": "/sealab.task"}})
	}
	before, err := os.ReadFile(recordFile(f.l, kid))
	if err != nil {
		t.Fatal(err)
	}
	full := errors.New("disk full")
	_, err = newLinkerAt(t, f.fr, f.l.dir, f.l.state, func(c *Config) {
		f.config(c)
		c.storeFault = func(op, id string) error {
			if op == "write" && id == kid {
				return full
			}
			return nil
		}
	})
	if !errors.Is(err, full) || !strings.Contains(err.Error(), "the record "+kid+" holds a name from before") {
		t.Fatalf("the start gives %v, want the failed write of the record %s", err, kid)
	}
	if after, _ := os.ReadFile(recordFile(f.l, kid)); string(after) != string(before) {
		t.Errorf("the record of kid is %s, was %s", after, before)
	}
	f.l = relink(t, f.fr, f.l, f.config)
	for what, id := range map[string]string{"top": top, "kid": kid} {
		if got := servicesOf(t, f.l, id); len(got) != 1 || got["/sys/task"] != "/sys/task" {
			t.Errorf("the record of %s holds %v, want /sys/task", what, got)
		}
	}
	callOK(t, f.taskIn(t, "top/kid"), "/sys/task/List", `{}`)
}

// An inward name of a realm's record from before that is one of the five
// names is written as its path.
func TestTheStartWritesAnInwardNameFromBeforeInPaths(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	own := newNamed(t, root, `{"name":"own"}`)
	newNamed(t, root, `{"name":"own/kid"}`)
	f.daemonIn(t, "own/kid", "srv", "guard")
	f.restart(t, map[string]map[string]any{
		own: {"paths": nil, "own": map[string]string{"/sealab.task": "./kid/guard"}},
	})
	if got, want := bindsOf(t, rootCaller(f.l), "own"), []string{"/sys/task=./kid/guard"}; !slices.Equal(got, want) {
		t.Errorf("Show of own gives %v, want %v", got, want)
	}
	reaches(t, f.taskIn(t, "own"), "/sys/task/Call", "own/kid /guard/Call")
}

// No description of a service of the system says that a name of before is
// read as a path.
func TestNoDescriptionOfTheLinkerNamesANameOfBefore(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	for _, path := range []string{RealmPath, TaskPath, VolumePath} {
		d := string(mustCall(t, root, "GET", "/"+path, "").body)
		for name := range fiveNames {
			if strings.Contains(d, "such as "+name) || strings.Contains(d, "such as /"+name) {
				t.Errorf("the description of /%s gives %s as a name that is read as a path", path, name)
			}
		}
	}
}
