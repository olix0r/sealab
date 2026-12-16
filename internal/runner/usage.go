package runner

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

// Usage is what the kernel counts for the cgroup of a unit: the resident
// memory of its processes, in bytes, and the processor time, in microseconds. For a task's unit
// it is the task alone. For the slice of a realm with no task it is the
// realm with every task and realm below it, from the time the slice was
// made. Either is nil when the host does not give it.
type Usage struct {
	MemoryBytes *uint64
	CPUUsec     *uint64
}

// usageWait bounds the wait for the replies of the reads of one List or
// Get; the sends of the reads have no bound of their own. A unit whose reply
// is late has no Usage, and the answer no error.
const usageWait = 500 * time.Millisecond

// addUsage sets the Usage of each task of tasks whose realm is in running,
// with one Usage of every unit. A realm that has a service unit gets the
// Usage of that unit; a realm with no task, which has none, gets the Usage of
// its slice.
func (r *Runner) addUsage(ctx context.Context, tasks []Task, running []*realm) {
	unitOf := make(map[string]string, len(running))
	units := make([]Unit, 0, len(running))
	for _, rm := range running {
		unit := rm.service
		if unit == nil {
			unit = rm.slice
		}
		if unit == nil {
			continue
		}
		unitOf[rm.path.Last()] = unit.Name
		units = append(units, *unit)
	}
	if len(units) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, usageWait)
	defer cancel()
	got := r.Manager.Usage(ctx, units)
	for i := range tasks {
		if u, ok := got[unitOf[tasks[i].ID]]; ok {
			tasks[i].MemoryBytes, tasks[i].CPUUsec = u.MemoryBytes, u.CPUUsec
		}
	}
}

// Usage reads ControlGroup and CPUUsageNSec of each unit, at the object path
// that systemd listed for it, and the memory.stat of that cgroup. It does not
// read MemoryCurrent: that counts the cache of files too, which stays with the
// slice of a realm after the tasks that read them end, and which the kernel
// takes back when it needs the memory. systemd answers each property only on the
// interface that holds it, so a name that ends in .slice reads the Slice
// interface and any other name reads the Service interface. It sends every read on the one
// connection before it waits for a reply: systemd has no call that gives the
// properties of many units, so n units cost 2n calls. On one host the reads
// of 100 running units took 4 to 5 ms; the time grows with the count of
// units (TestMeasureTheUsageOfAHundredUnits).
func (s *Systemd) Usage(ctx context.Context, units []Unit) map[string]Usage {
	type read struct {
		name       string
		group, cpu *dbus.Call
	}
	reads := make([]read, 0, len(units))
	for _, u := range units {
		obj := s.conn.Object(systemdName, dbus.ObjectPath(u.Path))
		iface := usageInterface(u.Name)
		get := func(property string) *dbus.Call {
			return obj.GoWithContext(ctx, "org.freedesktop.DBus.Properties.Get", 0, nil, iface, property)
		}
		reads = append(reads, read{u.Name, get("ControlGroup"), get("CPUUsageNSec")})
	}
	out := make(map[string]Usage, len(units))
	for _, rd := range reads {
		// godbus ends a call when ctx ends, so each wait ends by then.
		group, cpu := <-rd.group.Done, <-rd.cpu.Done
		if u, ok := s.usageOf(group, cpu); ok {
			out[rd.name] = u
		}
	}
	return out
}

// usageInterface is the interface of systemd that holds the usage
// properties of the unit called name.
func usageInterface(name string) string {
	if strings.HasSuffix(name, ".slice") {
		return systemdSliceInterface
	}
	return systemdServiceInterface
}

// usageOf is the Usage of the replies to the reads of ControlGroup and of
// CPUUsageNSec. systemd gives the greatest 64-bit number for a time that it
// does not know, such as of a unit that just failed; that is no value. It
// reports false when it has neither.
func (s *Systemd) usageOf(group, cpu *dbus.Call) (Usage, bool) {
	var u Usage
	var v dbus.Variant
	if group.Store(&v) == nil {
		if path, ok := v.Value().(string); ok {
			u.MemoryBytes = s.resident(path)
		}
	}
	v = dbus.Variant{}
	if cpu.Store(&v) == nil {
		if n, ok := v.Value().(uint64); ok && n != math.MaxUint64 {
			usec := n / 1000
			u.CPUUsec = &usec
		}
	}
	return u, u.MemoryBytes != nil || u.CPUUsec != nil
}

// resident is the resident memory of the processes at and below the cgroup:
// their anonymous pages and the pages of files that they map, each page
// once. It is nil when the kernel gives no such counts: the cgroup is gone, or
// its manager has no memory controller.
func (s *Systemd) resident(cgroup string) *uint64 {
	if len(cgroup) < 2 || cgroup[0] != '/' || filepath.Clean(cgroup) != cgroup {
		return nil
	}
	stat, err := os.ReadFile(filepath.Join(s.Cgroup, cgroup, "memory.stat"))
	if err != nil {
		return nil
	}
	var sum uint64
	found := 0
	for line := range strings.Lines(string(stat)) {
		name, count, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		if name != "anon" && name != "file_mapped" {
			continue
		}
		n, err := strconv.ParseUint(count, 10, 64)
		if err != nil {
			return nil
		}
		sum += n
		found++
	}
	if found != 2 {
		return nil
	}
	return &sum
}
