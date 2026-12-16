package runner

import (
	"context"
	"fmt"
	"math"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

func (f *fakeManager) Usage(ctx context.Context, units []Unit) map[string]Usage {
	var names []string
	for _, u := range units {
		names = append(names, u.Name)
	}
	f.usageReads = append(f.usageReads, slices.Sorted(slices.Values(names)))
	if f.usageLate {
		<-ctx.Done()
		return nil
	}
	out := map[string]Usage{}
	for _, n := range names {
		if u, ok := f.usage[n]; ok {
			out[n] = u
		}
	}
	return out
}

func n64(v uint64) *uint64 { return &v }

// shown writes a Usage for a message.
func shownUsage(u Usage) string {
	show := func(v *uint64) string {
		if v == nil {
			return "none"
		}
		return fmt.Sprint(*v)
	}
	return "memory " + show(u.MemoryBytes) + " cpu_usec " + show(u.CPUUsec)
}

// List and Get with usage give the memory and the processor time of a
// running task, as its unit's Usage; a task that does not run has neither,
// and a running task whose unit gives none has neither, with no error. A
// list reads every unit in one Usage, and 0 is a value.
func TestListAndGetWithUsageGiveTheUsageOfARunningTask(t *testing.T) {
	h, f, _ := newRunner(t)
	tree(f)
	f.usage = map[string]Usage{
		"sealab-realm-a.service":   {MemoryBytes: n64(16 << 20), CPUUsec: n64(0)},
		"sealab-realm-a-b.service": {MemoryBytes: n64(1), CPUUsec: n64(1)},
		"sealab-realm-x.service":   {MemoryBytes: n64(1), CPUUsec: n64(1)},
	}
	var out struct{ Tasks []Task }
	callAs(t, h, "/", "/sealab.runner.Read/List", `{"usage":true}`, &out)
	for _, task := range out.Tasks {
		var want Usage
		if task.ID == "a" {
			want = f.usage["sealab-realm-a.service"]
		}
		if got := (Usage{task.MemoryBytes, task.CPUUsec}); !reflect.DeepEqual(got, want) {
			t.Errorf("task %s (%s) has %s, want %s", task.ID, task.State, shownUsage(got), shownUsage(want))
		}
	}
	if want := [][]string{{"sealab-realm-a.service", "sealab-realm-ab.service"}}; !reflect.DeepEqual(f.usageReads, want) {
		t.Errorf("List read %q, want the running tasks' units in one read, %q", f.usageReads, want)
	}
	var one Task
	callAs(t, h, "/", "/sealab.runner.Read/Get", `{"id":"a","usage":true}`, &one)
	if one.MemoryBytes == nil || *one.MemoryBytes != 16<<20 || one.CPUUsec == nil || *one.CPUUsec != 0 {
		t.Errorf("Get gives %s", shownUsage(Usage{one.MemoryBytes, one.CPUUsec}))
	}
	f.usageReads, one = nil, Task{}
	callAs(t, h, "/", "/sealab.runner.Read/Get", `{"id":"x","usage":true}`, &one)
	if one.MemoryBytes != nil || one.CPUUsec != nil || f.usageReads != nil {
		t.Errorf("Get of an ended task gives %s, and read %q", shownUsage(Usage{one.MemoryBytes, one.CPUUsec}), f.usageReads)
	}
}

// List and Get with usage give a realm with no task the Usage of its slice,
// the realm with every task and realm below it; a running task keeps the
// Usage of its unit alone.
func TestListAndGetWithUsageGiveAnOpenRealmTheUsageOfItsSlice(t *testing.T) {
	h, f, _ := newRunner(t)
	f.add("/hold", "sealab realm with no task", "")
	f.add("/run", "sealab task", "active")
	f.usage = map[string]Usage{
		"sealab-realm-hold.slice":  {MemoryBytes: n64(32 << 20), CPUUsec: n64(7)},
		"sealab-realm-run.service": {MemoryBytes: n64(1), CPUUsec: n64(2)},
		"sealab-realm-run.slice":   {MemoryBytes: n64(9), CPUUsec: n64(9)},
	}
	var out struct{ Tasks []Task }
	callAs(t, h, "/", "/sealab.runner.Read/List", `{"usage":true}`, &out)
	for _, task := range out.Tasks {
		want := f.usage["sealab-realm-"+task.ID+".slice"]
		if task.ID == "run" {
			want = f.usage["sealab-realm-run.service"]
		}
		if got := (Usage{task.MemoryBytes, task.CPUUsec}); !reflect.DeepEqual(got, want) {
			t.Errorf("task %s (%s) has %s, want %s", task.ID, task.State, shownUsage(got), shownUsage(want))
		}
	}
	if want := [][]string{{"sealab-realm-hold.slice", "sealab-realm-run.service"}}; !reflect.DeepEqual(f.usageReads, want) {
		t.Errorf("List read %q, want %q in one read", f.usageReads, want)
	}
	var one Task
	callAs(t, h, "/", "/sealab.runner.Read/Get", `{"id":"hold","usage":true}`, &one)
	if want := f.usage["sealab-realm-hold.slice"]; !reflect.DeepEqual(Usage{one.MemoryBytes, one.CPUUsec}, want) {
		t.Errorf("Get gives %s, want %s", shownUsage(Usage{one.MemoryBytes, one.CPUUsec}), shownUsage(want))
	}
}

// A List or a Get that does not ask for usage reads nothing, and gives no
// task the members.
func TestACallThatDoesNotAskForUsageReadsNone(t *testing.T) {
	h, f, _ := newRunner(t)
	tree(f)
	f.usage = map[string]Usage{"sealab-realm-a.service": {MemoryBytes: n64(1), CPUUsec: n64(1)}}
	var out struct{ Tasks []Task }
	callAs(t, h, "/", "/sealab.runner.Read/List", `{}`, &out)
	var one Task
	callAs(t, h, "/", "/sealab.runner.Read/Get", `{"id":"a"}`, &one)
	for _, task := range append(out.Tasks, one) {
		if task.MemoryBytes != nil || task.CPUUsec != nil {
			t.Errorf("task %s has %s", task.ID, shownUsage(Usage{task.MemoryBytes, task.CPUUsec}))
		}
	}
	if f.usageReads != nil {
		t.Errorf("the calls read %q", f.usageReads)
	}
}

// A Usage that does not answer by usageWait leaves the tasks with neither
// member, and the List answers by then.
func TestAUsageThatIsLateGivesNone(t *testing.T) {
	h, f, _ := newRunner(t)
	tree(f)
	f.usageLate = true
	f.usage = map[string]Usage{"sealab-realm-a.service": {MemoryBytes: n64(1), CPUUsec: n64(1)}}
	start := time.Now()
	var out struct{ Tasks []Task }
	callAs(t, h, "/", "/sealab.runner.Read/List", `{"usage":true}`, &out)
	if took := time.Since(start); took < usageWait || took > usageWait+2*time.Second {
		t.Errorf("the List took %v, want about %v", took, usageWait)
	}
	for _, task := range out.Tasks {
		if task.MemoryBytes != nil || task.CPUUsec != nil {
			t.Errorf("task %s has %s", task.ID, shownUsage(Usage{task.MemoryBytes, task.CPUUsec}))
		}
	}
}

// A reply of systemd becomes a Usage: the processor time in microseconds,
// 0 as a value, and a value that systemd does not know, the greatest 64-bit
// number, as none. A host whose user manager has no memory controller gives
// that for MemoryCurrent. A failed read is none.
func TestAReplyOfSystemdIsAUsage(t *testing.T) {
	reply := func(v any) *dbus.Call { return &dbus.Call{Body: []any{dbus.MakeVariant(v)}} }
	failed := &dbus.Call{Err: context.DeadlineExceeded}
	for _, c := range []struct {
		what     string
		mem, cpu *dbus.Call
		want     Usage
		ok       bool
	}{
		{"both", reply(uint64(16093184)), reply(uint64(380865000)), Usage{n64(16093184), n64(380865)}, true},
		{"zero", reply(uint64(0)), reply(uint64(0)), Usage{n64(0), n64(0)}, true},
		{"no memory controller", reply(uint64(math.MaxUint64)), reply(uint64(153619000)), Usage{nil, n64(153619)}, true},
		{"neither known", reply(uint64(math.MaxUint64)), reply(uint64(math.MaxUint64)), Usage{}, false},
		{"a failed read", failed, reply(uint64(1000)), Usage{nil, n64(1)}, true},
		{"both failed", failed, failed, Usage{}, false},
		{"another type", reply("16093184"), failed, Usage{}, false},
	} {
		got, ok := usageOf(c.mem, c.cpu)
		if !reflect.DeepEqual(got, c.want) || ok != c.ok {
			t.Errorf("%s: %s %v, want %s %v", c.what, shownUsage(got), ok, shownUsage(c.want), c.ok)
		}
	}
}

// On the real user manager: a running unit has a Usage, read at the path
// that systemd lists for it, and a unit that is not loaded has none.
func TestSystemdUsageOfARunningUnit(t *testing.T) {
	t.Parallel()
	m, ctx := testManager(t), testContext(t)
	name := newTestUnit(t, m)
	if err := start(ctx, m, name, notifying("/usr/bin/sleep", "30")); err != nil {
		t.Fatal(err)
	}
	unit := waitFor(t, ctx, m, name, "active")
	missing := Unit{Name: "sealabtestnone.service", Path: "/org/freedesktop/systemd1/unit/sealabtestnone_2eservice"}
	got := m.Usage(ctx, []Unit{unit, missing})
	u, ok := got[name]
	if !ok || u.CPUUsec == nil {
		t.Fatalf("the Usage of a running unit is %s %v, want one with the processor time", shownUsage(u), ok)
	}
	if _, ok := got[missing.Name]; ok {
		t.Errorf("a unit that is not loaded has the Usage %s", shownUsage(got[missing.Name]))
	}
	t.Logf("a sleep: %s", shownUsage(u))
	ended, cancel := context.WithCancel(ctx)
	cancel()
	if got := m.Usage(ended, []Unit{unit}); len(got) != 0 {
		t.Errorf("a read whose context ended gives %v", got)
	}
}

// The time of the reads of a list of 100 running units, on the real user
// manager, beside the time of the listing that List makes in any case. It
// runs with SEALAB_MEASURE=1 alone.
func TestMeasureTheUsageOfAHundredUnits(t *testing.T) {
	if os.Getenv("SEALAB_MEASURE") != "1" {
		t.Skip("a measure: SEALAB_MEASURE=1 runs it")
	}
	m, ctx := testManager(t), testContext(t)
	n := hostNames(t, m)
	var names []string
	for range 100 {
		name := newTestUnitIn(t, m, n)
		if err := start(ctx, m, name, notifying("/usr/bin/sleep", "120")); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	var units []Unit
	for _, name := range names {
		units = append(units, waitFor(t, ctx, m, name, "active"))
	}
	pattern := n.realmPrefix() + "-*"
	for round := range 5 {
		start := time.Now()
		listed, err := m.List(ctx, pattern)
		took := time.Since(start)
		if err != nil {
			t.Fatal(err)
		}
		start = time.Now()
		rctx, cancel := context.WithTimeout(ctx, usageWait)
		got := m.Usage(rctx, units)
		cancel()
		read := time.Since(start)
		t.Logf("round %d: the listing of %d units took %v; the reads of %d units took %v, and %d have a Usage", round, len(listed), took, len(units), read, len(got))
	}
}

// systemd answers MemoryCurrent and CPUUsageNSec of a slice on the Slice
// interface alone, and of a service on the Service interface alone.
func TestUsageReadsASliceOnTheSliceInterface(t *testing.T) {
	for name, want := range map[string]string{
		"sealab-realm-a.slice":   "org.freedesktop.systemd1.Slice",
		"sealab-realm-a.service": "org.freedesktop.systemd1.Service",
	} {
		if got := usageInterface(name); got != want {
			t.Errorf("%s reads on %s, want %s", name, got, want)
		}
	}
}
