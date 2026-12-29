package linker

// The tests of a record from before that holds a name of today beside a path
// that meets the path of that name: docs/realm-contract.md, "The system's
// paths".

import (
	"slices"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/host"
)

// A record that holds a name of today and its path with one right side
// restores with one bind, of the path.
func TestARecordWithANameOfTodayAndItsPathToOneRightSideHoldsOneBind(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	top := newNamed(t, root, `{"name":"top","bind":["/sys/task","/sys/realm"]}`)
	kid := newNamed(t, root, `{"name":"top/kid","bind":["/sys/task"]}`)
	f.restart(t, map[string]map[string]any{
		top: {"services": map[string]string{"/sealab.task": "/sealab.task", "/sys/task": "/sys/task", "/sealab.realm": "/sealab.realm"}},
		kid: {"services": map[string]string{"/sealab.task": "/sealab.task", "/sys/task": "/sys/task"}},
	})
	root = rootCaller(f.l)
	// A body gives no such pair: the two are one left side.
	for _, bind := range []string{`{"/sealab.task":"/sys/task","/sys/task":"/sys/task"}`, `["/sealab.task","/sys/task"]`} {
		if m := refusedWith(t, root, "/sys/realm/New", `{"name":"both","bind":`+bind+`}`, "invalid_argument"); !strings.Contains(m, "bind gives /sys/task twice") {
			t.Errorf("the refusal of the bind %s is %q", bind, m)
		}
	}
	if got, want := bindsOf(t, root, "top"), []string{"/sys/realm=/sys/realm", "/sys/task=/sys/task"}; !slices.Equal(got, want) {
		t.Errorf("Show of top gives %v, want %v", got, want)
	}
	for _, realm := range []string{"top", "top/kid"} {
		in := f.taskIn(t, realm)
		callOK(t, in, "/sealab.task/List", `{}`)
		callOK(t, in, "/sys/task/List", `{}`)
	}
}

// A record that holds a name of today and its path with two right sides
// restores with both: the name is a path of its own in that realm, a request
// of it reaches the system's service, and a realm below that binds either
// reaches what it reached.
func TestARecordWithANameOfTodayAndItsPathToAnotherRightSideHoldsBoth(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "svc")
	f.daemonIn(t, "svc", "srv", "x")
	callOK(t, root, "/sys/realm/Bind", `{"bind":{"/team.x":"./svc/x"}}`)
	top := newNamed(t, root, `{"name":"top","bind":["/sys/task","/sys/realm","/team.x"]}`)
	kid := newNamed(t, root, `{"name":"top/kid","bind":["/sys/task"]}`)
	two := newNamed(t, root, `{"name":"top/two","bind":{"/a":"/team.x"}}`)
	f.restart(t, map[string]map[string]any{
		top: {"services": map[string]string{"/sealab.task": "/sealab.task", "/sealab.realm": "/sealab.realm", "/sys/task": "/team.x", "/team.x": "/team.x"}},
		kid: {"services": map[string]string{"/sealab.task": "/sealab.task"}},
		two: {"services": map[string]string{"/a": "/sys/task"}},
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
		callOK(t, in, "/sealab.realm/List", `{}`)
		reaches(t, in, "/sys/task/Call", "svc /x/Call")
		// The realm below reads the name as the path, and its right side is
		// the name that its maker holds.
		in = f.taskIn(t, "top/kid")
		callOK(t, in, "/sealab.task/List", `{}`)
		callOK(t, in, "/sys/task/List", `{}`)
		reaches(t, f.taskIn(t, "top/two"), "/a/Call", "svc /x/Call")
	}
	check()
	f.restart(t, nil)
	check()
	// A change writes the name as the realm holds it, and the next start reads
	// it so again.
	callOK(t, rootCaller(f.l), "/sys/realm/Bind", `{"realm":"top","bind":{"/b":"/team.x"}}`)
	if got := servicesOf(t, f.l, top); got["/sealab.task"] != "/sys/task" || got["/sys/task"] != "/team.x" || got["/sys/realm"] != "/sys/realm" {
		t.Errorf("the record of top after a change holds %v", got)
	}
	extra = "/b=/team.x"
	f.restart(t, nil)
	check()
	// A bind of the name from that realm lends what the name leads to there.
	newNamed(t, rootCaller(f.l), `{"name":"top/new","bind":["/sealab.task"]}`)
	callOK(t, f.taskIn(t, "top/new"), "/sys/task/List", `{}`)
}

// In a realm that holds a name of today as a path of its own, a Bind of the
// name binds that path. When the path of the name meets no bind any more, the
// next start reads the name as its path.
func TestABindOfANameOfTodayInARealmThatHoldsItBindsTheName(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "svc")
	f.daemonIn(t, "svc", "srv", "x")
	callOK(t, root, "/sys/realm/Bind", `{"bind":{"/team.x":"./svc/x"}}`)
	top := newNamed(t, root, `{"name":"top","bind":["/sys/task","/sys/realm","/team.x"]}`)
	kid := newNamed(t, root, `{"name":"top/kid","bind":["/sys/task"]}`)
	f.restart(t, map[string]map[string]any{
		top: {"services": map[string]string{"/sealab.task": "/sealab.task", "/sealab.realm": "/sealab.realm", "/sys/task": "/team.x", "/team.x": "/team.x"}},
		kid: {"services": map[string]string{"/sealab.task": "/sealab.task"}},
	})
	root = rootCaller(f.l)
	callOK(t, root, "/sys/realm/Bind", `{"realm":"top","exact":true,"images":{"img":"img"},"bind":["/sealab.task","/sealab.realm","/team.x"]}`)
	want := []string{"/sealab.task=/sys/task", "/sys/realm=/sys/realm", "/team.x=/team.x"}
	if got := bindsOf(t, root, "top"); !slices.Equal(got, want) {
		t.Errorf("Show of top after the Bind gives %v, want %v", got, want)
	}
	f.restart(t, nil)
	want = []string{"/sys/realm=/sys/realm", "/sys/task=/sys/task", "/team.x=/team.x"}
	if got := bindsOf(t, rootCaller(f.l), "top"); !slices.Equal(got, want) {
		t.Errorf("Show of top after the Bind and a start gives %v, want %v", got, want)
	}
	for _, realm := range []string{"top", "top/kid"} {
		in := f.taskIn(t, realm)
		callOK(t, in, "/sealab.task/List", `{}`)
		callOK(t, in, "/sys/task/List", `{}`)
	}
}

// A record that holds a name of today beside an inward name at its path
// restores, with the realm below it, and each leads where it led.
func TestARecordWithANameOfTodayAndAnInwardNameAtItsPathHoldsBoth(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	own := newNamed(t, root, `{"name":"own","bind":["/sys/task","/sys/realm"]}`)
	newNamed(t, root, `{"name":"own/kid"}`)
	f.daemonIn(t, "own/kid", "srv", "guard")
	f.restart(t, map[string]map[string]any{
		own: {"services": map[string]string{"/sealab.task": "/sealab.task", "/sealab.realm": "/sealab.realm"}, "own": map[string]string{"/sys/task": "./kid/guard"}},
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

// A record that holds a name of today in a realm whose daemon serves the set
// of its path restores, and each leads where it led.
func TestARecordWithANameOfTodayAndAServerAtItsSetHoldsBoth(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	tel := newNamed(t, root, `{"name":"tel"}`)
	f.daemonIn(t, "tel", "srv", "telemetry")
	f.restart(t, map[string]map[string]any{
		tel: {"services": map[string]string{host.TelemetryWriteName: host.TelemetryWriteName}},
	})
	in := f.taskIn(t, "tel")
	reaches(t, in, "/sealab.telemetry.write/v1/traces", "{}")
	reaches(t, in, "/telemetry/Call", "tel /telemetry/Call")
	reaches(t, in, "/telemetry/write/Call", "tel /telemetry/write/Call")
}
