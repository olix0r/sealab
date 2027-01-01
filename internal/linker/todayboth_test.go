package linker

// The tests of a record from before that holds one of the five names beside a
// path that meets the path of that name: docs/realm-contract.md, "The system's
// paths".

import (
	"slices"
	"testing"
)

// A record that holds a name from before and its path with one right side
// restores with one bind, of the path.
func TestARecordWithANameOfBeforeAndItsPathToOneRightSideHoldsOneBind(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	top := newNamed(t, root, `{"name":"top","bind":["/sys/task","/sys/realm"]}`)
	kid := newNamed(t, root, `{"name":"top/kid","bind":["/sys/task"]}`)
	f.restart(t, map[string]map[string]any{
		top: {"paths": nil, "services": map[string]string{"/sealab.task": "/sealab.task", "/sys/task": "/sys/task", "/sealab.realm": "/sealab.realm"}},
		kid: {"paths": nil, "services": map[string]string{"/sealab.task": "/sealab.task", "/sys/task": "/sys/task"}},
	})
	root = rootCaller(f.l)
	if got, want := bindsOf(t, root, "top"), []string{"/sys/realm=/sys/realm", "/sys/task=/sys/task"}; !slices.Equal(got, want) {
		t.Errorf("Show of top gives %v, want %v", got, want)
	}
	for _, realm := range []string{"top", "top/kid"} {
		in := f.taskIn(t, realm)
		callOK(t, in, "/sys/task/List", `{}`)
		reaches(t, in, "/sealab.task/List", "not_found")
	}
}

// A record that holds a name from before and its path with two right sides
// restores with both: the name is a path of its own in that realm, which leads
// to the system's service, and a realm below that binds either reaches what it
// reached.
func TestARecordWithANameOfBeforeAndItsPathToAnotherRightSideHoldsBoth(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "svc")
	f.daemonIn(t, "svc", "srv", "x")
	callOK(t, root, "/sys/realm/Bind", `{"bind":{"/team.x":"./svc/x"}}`)
	top := newNamed(t, root, `{"name":"top","bind":["/sys/task","/sys/realm","/team.x"]}`)
	kid := newNamed(t, root, `{"name":"top/kid","bind":["/sys/task"]}`)
	two := newNamed(t, root, `{"name":"top/two","bind":{"/a":"/team.x"}}`)
	f.restart(t, map[string]map[string]any{
		top: {"paths": nil, "services": map[string]string{"/sealab.task": "/sealab.task", "/sealab.realm": "/sealab.realm", "/sys/task": "/team.x", "/team.x": "/team.x"}},
		kid: {"paths": nil, "services": map[string]string{"/sealab.task": "/sealab.task"}},
		two: {"paths": nil, "services": map[string]string{"/a": "/sys/task"}},
	})
	extra := ""
	check := func() {
		t.Helper()
		root := rootCaller(f.l)
		want := []string{"/sealab.task=/sys/task", "/sys/realm=/sys/realm", "/sys/task=/team.x", "/team.x=/team.x"}
		if extra != "" {
			want = slices.Insert(want, 0, extra)
		}
		if got := bindsOf(t, root, "top"); !slices.Equal(got, want) {
			t.Errorf("Show of top gives %v, want %v", got, want)
		}
		in := f.taskIn(t, "top")
		callOK(t, in, "/sealab.task/List", `{}`)
		callOK(t, in, "/sys/realm/List", `{}`)
		reaches(t, in, "/sys/task/Call", "svc /x/Call")
		// The realm below holds the path, and its right side is the name
		// that its maker holds.
		in = f.taskIn(t, "top/kid")
		callOK(t, in, "/sys/task/List", `{}`)
		reaches(t, in, "/sealab.task/List", "not_found")
		reaches(t, f.taskIn(t, "top/two"), "/a/Call", "svc /x/Call")
	}
	check()
	f.restart(t, nil)
	check()
	// A change writes the name as the realm holds it, and the next start keeps
	// it.
	callOK(t, rootCaller(f.l), "/sys/realm/Bind", `{"realm":"top","bind":{"/b":"/team.x"}}`)
	if got := servicesOf(t, f.l, top); got["/sealab.task"] != "/sys/task" || got["/sys/task"] != "/team.x" || got["/sys/realm"] != "/sys/realm" {
		t.Errorf("the record of top after a change holds %v", got)
	}
	extra = "/b=/team.x"
	f.restart(t, nil)
	check()
	// A bind of the name from that realm lends what the name leads to there.
	newNamed(t, rootCaller(f.l), `{"name":"top/new","bind":["/sealab.task"]}`)
	callOK(t, f.taskIn(t, "top/new"), "/sealab.task/List", `{}`)
}

// In a realm that holds a name from before as a path of its own, a Bind of the
// name binds that path, and the name stays when the path of the name meets no
// bind any more.
func TestABindOfANameOfBeforeInARealmThatHoldsItBindsTheName(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "svc")
	f.daemonIn(t, "svc", "srv", "x")
	callOK(t, root, "/sys/realm/Bind", `{"bind":{"/team.x":"./svc/x"}}`)
	top := newNamed(t, root, `{"name":"top","bind":["/sys/task","/sys/realm","/team.x"]}`)
	kid := newNamed(t, root, `{"name":"top/kid","bind":["/sys/task"]}`)
	f.restart(t, map[string]map[string]any{
		top: {"paths": nil, "services": map[string]string{"/sealab.task": "/sealab.task", "/sealab.realm": "/sealab.realm", "/sys/task": "/team.x", "/team.x": "/team.x"}},
		kid: {"paths": nil, "services": map[string]string{"/sealab.task": "/sealab.task"}},
	})
	root = rootCaller(f.l)
	callOK(t, root, "/sys/realm/Bind", `{"realm":"top","exact":true,"images":{"img":"img"},"bind":{"/sealab.task":"/sys/task","/sys/realm":"/sys/realm","/team.x":"/team.x"}}`)
	want := []string{"/sealab.task=/sys/task", "/sys/realm=/sys/realm", "/team.x=/team.x"}
	if got := bindsOf(t, root, "top"); !slices.Equal(got, want) {
		t.Errorf("Show of top after the Bind gives %v, want %v", got, want)
	}
	f.restart(t, nil)
	if got := bindsOf(t, rootCaller(f.l), "top"); !slices.Equal(got, want) {
		t.Errorf("Show of top after the Bind and a start gives %v, want %v", got, want)
	}
	callOK(t, f.taskIn(t, "top"), "/sealab.task/List", `{}`)
	callOK(t, f.taskIn(t, "top/kid"), "/sys/task/List", `{}`)
}

// A record that holds a name from before beside an inward name at its path
// restores, with the realm below it, and each leads where it led.
func TestARecordWithANameOfBeforeAndAnInwardNameAtItsPathHoldsBoth(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	own := newNamed(t, root, `{"name":"own","bind":["/sys/task","/sys/realm"]}`)
	newNamed(t, root, `{"name":"own/kid"}`)
	f.daemonIn(t, "own/kid", "srv", "guard")
	f.restart(t, map[string]map[string]any{
		own: {"paths": nil, "services": map[string]string{"/sealab.task": "/sealab.task", "/sealab.realm": "/sealab.realm"}, "own": map[string]string{"/sys/task": "./kid/guard"}},
	})
	root = rootCaller(f.l)
	want := []string{"/sealab.task=/sys/task", "/sys/realm=/sys/realm", "/sys/task=./kid/guard"}
	if got := bindsOf(t, root, "own"); !slices.Equal(got, want) {
		t.Errorf("Show of own gives %v, want %v", got, want)
	}
	callOK(t, root, "/sys/realm/Show", `{"realm":"own/kid"}`)
	in := f.taskIn(t, "own")
	callOK(t, in, "/sealab.task/List", `{}`)
	reaches(t, in, "/sys/task/Call", "own/kid /guard/Call")
}

// A record that holds a name from before in a realm whose daemon serves the set
// of its path restores, and each leads where it led.
func TestARecordWithANameOfBeforeAndAServerAtItsSetHoldsBoth(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	tel := newNamed(t, root, `{"name":"tel"}`)
	f.daemonIn(t, "tel", "srv", "telemetry")
	f.restart(t, map[string]map[string]any{
		tel: {"paths": nil, "services": map[string]string{"sealab.telemetry.write": "sealab.telemetry.write"}},
	})
	in := f.taskIn(t, "tel")
	reaches(t, in, "/sealab.telemetry.write/v1/traces", "{}")
	reaches(t, in, "/telemetry/Call", "tel /telemetry/Call")
	reaches(t, in, "/telemetry/write/Call", "tel /telemetry/write/Call")
}
