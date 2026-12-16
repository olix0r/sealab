package runner

import (
	"context"
	"math"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

// Usage is what the kernel counts for the cgroup of a unit: the memory in
// use, in bytes, and the processor time, in microseconds. For a task's unit
// it is the task alone. For the slice of a realm with no task it is the
// realm with every task and realm below it, from the time the slice was
// made. Either is nil when systemd does not give it.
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

// Usage reads MemoryCurrent and CPUUsageNSec of each unit, at the object
// path that systemd listed for it. systemd answers each property only on the
// interface that holds it, so a name that ends in .slice reads the Slice
// interface and any other name reads the Service interface. It sends every read on the one
// connection before it waits for a reply: systemd has no call that gives the
// properties of many units, so n units cost 2n calls. On one host the reads
// of 100 running units took 4 to 5 ms; the time grows with the count of
// units (TestMeasureTheUsageOfAHundredUnits).
func (s *Systemd) Usage(ctx context.Context, units []Unit) map[string]Usage {
	type read struct {
		name     string
		mem, cpu *dbus.Call
	}
	reads := make([]read, 0, len(units))
	for _, u := range units {
		obj := s.conn.Object(systemdName, dbus.ObjectPath(u.Path))
		iface := usageInterface(u.Name)
		get := func(property string) *dbus.Call {
			return obj.GoWithContext(ctx, "org.freedesktop.DBus.Properties.Get", 0, nil, iface, property)
		}
		reads = append(reads, read{u.Name, get("MemoryCurrent"), get("CPUUsageNSec")})
	}
	out := make(map[string]Usage, len(units))
	for _, rd := range reads {
		// godbus ends a call when ctx ends, so each wait ends by then.
		mem, cpu := <-rd.mem.Done, <-rd.cpu.Done
		if u, ok := usageOf(mem, cpu); ok {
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

// usageOf is the Usage of the replies to the reads of MemoryCurrent and of
// CPUUsageNSec. systemd gives the greatest 64-bit number for a value that
// it does not know, such as MemoryCurrent when the user manager has no
// memory controller, or of a unit that just failed; that is no value. It
// reports false when it has neither.
func usageOf(mem, cpu *dbus.Call) (Usage, bool) {
	value := func(c *dbus.Call) *uint64 {
		var v dbus.Variant
		if c.Store(&v) != nil {
			return nil
		}
		n, ok := v.Value().(uint64)
		if !ok || n == math.MaxUint64 {
			return nil
		}
		return &n
	}
	u := Usage{MemoryBytes: value(mem), CPUUsec: value(cpu)}
	if u.CPUUsec != nil {
		usec := *u.CPUUsec / 1000
		u.CPUUsec = &usec
	}
	return u, u.MemoryBytes != nil || u.CPUUsec != nil
}
