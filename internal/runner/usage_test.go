package runner

import (
	"context"
	"fmt"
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

// The files of a cgroup become a Usage: the resident memory that the kernel
// counts, without the cache of files, and the processor time in microseconds.
// 0 is a value. A file that is not there, such as the memory.stat of a cgroup
// with no memory controller, or that lacks a count, gives none.
func TestTheFilesOfACgroupAreAUsage(t *testing.T) {
	const memory = "anon 16000000\nfile 900000000\nkernel 5000\nshmem 70\nfile_mapped 93184\nfile_dirty 1\n"
	const cpu = "usage_usec 380865\nuser_usec 1\nsystem_usec 2\n"
	b, s, _ := costBus(t)
	for _, c := range []struct {
		what        string
		memory, cpu string
		want        Usage
		ok          bool
	}{
		{"both", memory, cpu, Usage{n64(16093184), n64(380865)}, true},
		{"zero", "anon 0\nfile 900000000\nfile_mapped 0\n", "usage_usec 0\n", Usage{n64(0), n64(0)}, true},
		{"no memory controller", "", cpu, Usage{nil, n64(380865)}, true},
		{"a file that lacks a count", "anon 16000000\nfile 900000000\n", cpu, Usage{nil, n64(380865)}, true},
		{"a count that is no number", "anon x\nfile_mapped 0\n", cpu, Usage{nil, n64(380865)}, true},
		{"no processor time", memory, "user_usec 1\n", Usage{n64(16093184), nil}, true},
		{"neither", "", "", Usage{}, false},
	} {
		unit := Unit{Name: "sealab-realm-a.slice"}
		files := map[string]string{}
		for name, content := range map[string]string{"memory.stat": c.memory, "cpu.stat": c.cpu} {
			if content != "" {
				files[name] = content
			}
		}
		s.Cgroup = t.TempDir()
		cgroupFiles(t, s, "sealab.slice/sealab-realm.slice/"+unit.Name, files)
		got, ok := s.Usage(context.Background(), []Unit{unit})[unit.Name]
		if !reflect.DeepEqual(got, c.want) || ok != c.ok {
			t.Errorf("%s: %s %v, want %s %v", c.what, shownUsage(got), ok, shownUsage(c.want), c.ok)
		}
	}
	// Each call but the first uses the manager's cgroup that the first read.
	if got := b.asked(); got != 1 {
		t.Errorf("the calls ask %d properties, want 1", got)
	}
}

// Each dash in the name of a slice is one level, and a service is in the slice
// of its own stem.
func TestTheCgroupOfAUnitFollowsFromItsName(t *testing.T) {
	for name, want := range map[string]string{
		"sealab.slice":             "/sealab.slice",
		"sealab-realm-a-b.slice":   "/sealab.slice/sealab-realm.slice/sealab-realm-a.slice/sealab-realm-a-b.slice",
		"sealab-realm-a-b.service": "/sealab.slice/sealab-realm.slice/sealab-realm-a.slice/sealab-realm-a-b.slice/sealab-realm-a-b.service",
		"sealabtestnone.service":   "/sealabtestnone.slice/sealabtestnone.service",
	} {
		if got := cgroupOf(name); got != want {
			t.Errorf("%s is in %s, want %s", name, got, want)
		}
	}
}

// A read of the manager's cgroup that does not succeed is not kept.
func TestAUsageAfterAFailedReadOfTheManagersCgroupReadsItAgain(t *testing.T) {
	b, s, _ := costBus(t)
	unit := Unit{Name: "sealab-realm-a.slice"}
	cgroupFiles(t, s, "sealab.slice/sealab-realm.slice/sealab-realm-a.slice", map[string]string{"cpu.stat": "usage_usec 1\n"})
	b.setCgroup("")
	if got := s.Usage(context.Background(), []Unit{unit}); len(got) != 0 {
		t.Errorf("with no cgroup of the manager: %v", got)
	}
	b.setCgroup(managerCgroup)
	if got := s.Usage(context.Background(), []Unit{unit}); len(got) != 1 {
		t.Errorf("once the manager gives its cgroup: %v", got)
	}
}

// On the real user manager: a running unit has a Usage, read in the cgroup
// that systemd gives for it, and a unit that is not loaded has none.
func TestSystemdUsageOfARunningUnit(t *testing.T) {
	t.Parallel()
	m, ctx := testManager(t), testContext(t)
	name := newTestUnit(t, m)
	if err := start(ctx, m, name, notifying("/usr/bin/sleep", "30")); err != nil {
		t.Fatal(err)
	}
	unit := waitFor(t, ctx, m, name, "active")
	missing := Unit{Name: "sealabtestnone.service"}
	root, err := m.managerCgroup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for unit, iface := range map[string]string{name: systemdServiceInterface, sliceOf(name): systemdSliceInterface} {
		var path dbus.ObjectPath
		if err := m.call(ctx, "GetUnit", unit).Store(&path); err != nil {
			t.Fatal(err)
		}
		var group dbus.Variant
		if err := m.conn.Object(systemdName, path).CallWithContext(ctx, propertiesInterface+".Get", 0, iface, "ControlGroup").Store(&group); err != nil {
			t.Fatal(err)
		}
		if want := root + cgroupOf(unit); group.Value() != want {
			t.Errorf("systemd has %s in %v, and its name gives %s", unit, group.Value(), want)
		}
	}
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
