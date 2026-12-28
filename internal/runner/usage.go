package runner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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

// usageWait bounds the reads of Usage for one List or Get. A unit that is not
// read by then has no Usage, and the answer no error.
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

// Usage reads the cpu.stat and the memory.stat of the cgroup of each unit. It
// does not read MemoryCurrent or memory.current: they count the cache of files
// too, which stays with the slice of a realm after the tasks that read them
// end, and which the kernel takes back when it needs the memory. It asks
// systemd nothing of a unit, since a listing has many units and each question
// costs both processes. The cgroup of a unit follows from its name, below the
// manager's own.
func (s *Systemd) Usage(ctx context.Context, units []Unit) map[string]Usage {
	root, err := s.managerCgroup(ctx)
	if err != nil {
		return nil
	}
	out := make(map[string]Usage, len(units))
	for _, unit := range units {
		if ctx.Err() != nil {
			break
		}
		dir := filepath.Join(s.Cgroup, root, cgroupOf(unit.Name))
		u := Usage{MemoryBytes: resident(dir), CPUUsec: processorTime(dir)}
		if u.MemoryBytes != nil || u.CPUUsec != nil {
			out[unit.Name] = u
		}
	}
	return out
}

// managerCgroup is the control group of the user manager, which holds that of
// every unit. It stays for the life of the manager, so it is read until one
// read succeeds, and then kept.
func (s *Systemd) managerCgroup(ctx context.Context) (string, error) {
	s.mu.Lock()
	root := s.root
	s.mu.Unlock()
	if root != "" {
		return root, nil
	}
	var v dbus.Variant
	if err := s.conn.Object(systemdName, systemdPath).CallWithContext(ctx, propertiesInterface+".Get", 0, systemdManager, "ControlGroup").Store(&v); err != nil {
		return "", err
	}
	root, ok := v.Value().(string)
	if !ok || root == "" {
		return "", fmt.Errorf("ControlGroup of the manager is %v", v)
	}
	s.mu.Lock()
	s.root = root
	s.mu.Unlock()
	return root, nil
}

// cgroupOf is the control group of the unit called name, below the manager's.
// systemd reads each dash in the name of a slice as one level, so the slice
// a-b.slice is in a.slice. A service is in the slice of its own stem, which is
// where Start puts each task's unit; Usage takes no other service.
func cgroupOf(name string) string {
	stem, service := strings.CutSuffix(name, serviceSuffix)
	stem = strings.TrimSuffix(stem, sliceSuffix)
	var group strings.Builder
	for i := range len(stem) + 1 {
		if i == len(stem) || stem[i] == '-' {
			group.WriteString("/" + stem[:i] + sliceSuffix)
		}
	}
	if service {
		group.WriteString("/" + name)
	}
	return group.String()
}

// processorTime is the processor time of the processes at and below the cgroup
// at dir, in microseconds. It is nil when the kernel gives none: the cgroup is
// gone.
func processorTime(dir string) *uint64 {
	n, ok := counts(filepath.Join(dir, "cpu.stat"), "usage_usec")
	if !ok {
		return nil
	}
	return &n
}

// resident is the resident memory of the processes at and below the cgroup at
// dir: their anonymous pages and the pages of files that they map, each page
// once. It is nil when the kernel gives no such counts: the cgroup is gone, or
// its manager has no memory controller.
func resident(dir string) *uint64 {
	n, ok := counts(filepath.Join(dir, "memory.stat"), "anon", "file_mapped")
	if !ok {
		return nil
	}
	return &n
}

// counts is the sum of the counts of names in a stat file of a cgroup. It
// reports false unless the file holds a number for each name.
func counts(file string, names ...string) (uint64, bool) {
	stat, err := os.ReadFile(file)
	if err != nil {
		return 0, false
	}
	var sum uint64
	found := 0
	for line := range strings.Lines(string(stat)) {
		name, count, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		if !slices.Contains(names, name) {
			continue
		}
		n, err := strconv.ParseUint(count, 10, 64)
		if err != nil {
			return 0, false
		}
		sum += n
		found++
	}
	return sum, found == len(names)
}
