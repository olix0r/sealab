package runner

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/service"
)

func TestMakePutsCPUMaxOnTheRealmsSlice(t *testing.T) {
	h, f, _ := newRunner(t)
	call(t, h, "/sealab.runner.Write/Make", `{"id":"top","cpu_max":2500}`, &struct{}{})
	if got := f.slices["sealab-realm-top.slice"].CPUMax; got != 2500 {
		t.Fatalf("CPUMax %d, want 2500", got)
	}
	call(t, h, "/sealab.runner.Write/Make", `{"id":"free"}`, &struct{}{})
	if got := f.slices["sealab-realm-free.slice"].CPUMax; got != 0 {
		t.Fatalf("CPUMax %d, want none", got)
	}
}

func TestLimitSetsTheThreeLimitsOnTheRealmsSlice(t *testing.T) {
	h, f, _ := newRunner(t)
	call(t, h, "/sealab.runner.Write/Make", `{"id":"top","cpu_max":1000}`, &struct{}{})
	call(t, h, "/sealab.runner.Write/Limit", `{"id":"top","memory_max":4096,"processes_max":100,"cpu_max":2500}`, &struct{}{})
	if got, want := f.slices["sealab-realm-top.slice"], (Slice{MemoryMax: 4096, TasksMax: 100, CPUMax: 2500}); got.MemoryMax != want.MemoryMax || got.TasksMax != want.TasksMax || got.CPUMax != want.CPUMax {
		t.Fatalf("limits %+v, want %+v", got, want)
	}
	call(t, h, "/sealab.runner.Write/Limit", `{"id":"top"}`, &struct{}{})
	if got := f.slices["sealab-realm-top.slice"]; got.CPUMax != 0 || got.TasksMax != 0 || got.MemoryMax != DefaultMemoryMax {
		t.Fatalf("limits %+v, want the default memory limit of a realm below the root and no other", got)
	}
}

func TestAMakeWithTheLimitsOfALimitMakesNothing(t *testing.T) {
	h, f, _ := newRunner(t)
	call(t, h, "/sealab.runner.Write/Make", `{"id":"top","cpu_max":1000}`, &struct{}{})
	call(t, h, "/sealab.runner.Write/Limit", `{"id":"top","cpu_max":2000}`, &struct{}{})
	n := len(f.order)
	call(t, h, "/sealab.runner.Write/Make", `{"id":"top","cpu_max":2000}`, &struct{}{})
	if len(f.order) != n {
		t.Fatalf("made %v", f.order[n:])
	}
	wantCode(t, call(t, h, "/sealab.runner.Write/Make", `{"id":"top","cpu_max":1000}`, nil), service.AlreadyExists)
}

func TestLimitOfNoRealmWithNoTaskIsNotFound(t *testing.T) {
	h, f, _ := newRunner(t, "a")
	wantCode(t, call(t, h, "/sealab.runner.Write/Limit", `{"id":"none","cpu_max":2000}`, nil), service.NotFound)
	call(t, h, "/sealab.runner.Write/Start", `{"id":"a","image":"localhost/i"}`, &struct{}{})
	before := f.slices["sealab-realm-a.slice"]
	wantCode(t, call(t, h, "/sealab.runner.Write/Limit", `{"id":"a","cpu_max":2000}`, nil), service.NotFound)
	if f.slices["sealab-realm-a.slice"] != before {
		t.Fatalf("the slice of a task changed")
	}
}

func TestLimitOutsideTheRulesIsInvalid(t *testing.T) {
	h, f, _ := newRunner(t)
	call(t, h, "/sealab.runner.Write/Make", `{"id":"top","cpu_max":1000}`, &struct{}{})
	wantCode(t, call(t, h, "/sealab.runner.Write/Limit", `{"id":"top","processes_max":10}`, nil), service.InvalidArgument)
	wantCode(t, call(t, h, "/sealab.runner.Write/Limit", `{"id":"top","cpu_max":9}`, nil), service.InvalidArgument)
	if got := f.slices["sealab-realm-top.slice"].CPUMax; got != 1000 {
		t.Fatalf("CPUMax %d, want 1000", got)
	}
}

func TestStartGivesThePodmanArgumentCPUsBeforeTheSeparator(t *testing.T) {
	for _, c := range []struct {
		max  uint64
		want string
	}{{500, "--cpus=0.5"}, {4000, "--cpus=4"}, {1250, "--cpus=1.25"}, {10, "--cpus=0.01"}, {125, "--cpus=0.125"}, {1005, "--cpus=1.005"}} {
		h, f, _ := newRunner(t, "a")
		call(t, h, "/sealab.runner.Write/Start", fmt.Sprintf(`{"id":"a","image":"localhost/i","cpu_max":%d}`, c.max), &struct{}{})
		argv := f.started["sealab-realm-a.service"].Argv
		at := slices.Index(argv, c.want)
		if at < 0 || at > slices.Index(argv, "--") {
			t.Errorf("cpu_max %d: %q has no %s before --", c.max, argv, c.want)
		}
		if got := f.slices["sealab-realm-a.slice"].CPUMax; got != 0 {
			t.Errorf("the task's own slice has CPUMax %d: the realm's slice holds the sum", got)
		}
	}
}

func TestStartWithNoCPUMaxGivesNoCPUsArgument(t *testing.T) {
	h, f, _ := newRunner(t, "a")
	call(t, h, "/sealab.runner.Write/Start", `{"id":"a","image":"localhost/i"}`, &struct{}{})
	for _, a := range f.started["sealab-realm-a.service"].Argv {
		if strings.HasPrefix(a, "--cpus") {
			t.Fatalf("argument %s", a)
		}
	}
}

func TestAMakeOfARealmWithAnotherCPUMaxIsNotTheSameRealm(t *testing.T) {
	h, _, _ := newRunner(t)
	call(t, h, "/sealab.runner.Write/Make", `{"id":"top","cpu_max":1000}`, &struct{}{})
	call(t, h, "/sealab.runner.Write/Make", `{"id":"top","cpu_max":1000}`, &struct{}{})
	wantCode(t, call(t, h, "/sealab.runner.Write/Make", `{"id":"top","cpu_max":2000}`, nil), service.AlreadyExists)
	wantCode(t, call(t, h, "/sealab.runner.Write/Make", `{"id":"top"}`, nil), service.AlreadyExists)
}

func TestACPUMaxOutsideTheRuleIsInvalid(t *testing.T) {
	h, f, _ := newRunner(t, "a")
	for _, path := range []string{"Make", "Start"} {
		for _, n := range []uint64{1, 9, math.MaxUint64/1000 + 1, math.MaxUint64} {
			body := fmt.Sprintf(`{"id":"a","image":"localhost/i","cpu_max":%d}`, n)
			if path == "Make" {
				body = fmt.Sprintf(`{"id":"a","cpu_max":%d}`, n)
			}
			w := call(t, h, "/sealab.runner.Write/"+path, body, nil)
			wantCode(t, w, service.InvalidArgument)
			if n < 10 && !strings.Contains(w.Body.String(), "10, a hundredth of one core") {
				t.Errorf("the refusal %s does not give the least value", w.Body.String())
			}
		}
	}
	if len(f.order) != 0 {
		t.Fatalf("made %v", f.order)
	}
	call(t, h, "/sealab.runner.Write/Start", `{"id":"a","image":"localhost/i","cpu_max":10}`, &struct{}{})
}
