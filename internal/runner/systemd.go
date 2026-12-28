package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	systemdName             = "org.freedesktop.systemd1"
	systemdPath             = dbus.ObjectPath("/org/freedesktop/systemd1")
	systemdManager          = "org.freedesktop.systemd1.Manager"
	systemdServiceInterface = "org.freedesktop.systemd1.Service"
	systemdSliceInterface   = "org.freedesktop.systemd1.Slice"

	errUnitExists = "org.freedesktop.systemd1.UnitExists"
	errNoSuchUnit = "org.freedesktop.systemd1.NoSuchUnit"
	errUnknownObj = "org.freedesktop.DBus.Error.UnknownObject"

	// stopStepTimeout bounds each step of a stop: the Stop command, SIGTERM,
	// SIGKILL, the Stop command once more, and SIGTERM and SIGKILL to the
	// processes that remain. It is longer than stopGrace, so that a Stop
	// command that waits stopGrace before it kills ends on its own.
	stopStepTimeout = stopGrace + 5*time.Second

	// tetherStepTimeout bounds each step of the stop of a network's unit,
	// which begins when the task's unit has ended: SIGTERM, SIGKILL, the
	// command after the end, and SIGTERM and SIGKILL to what remains. sealab-tether
	// ends within two seconds of SIGTERM.
	tetherStepTimeout = 5 * time.Second

	// loggerStepTimeout bounds each step of the stop of a logger's unit, which
	// begins when the units that write its pipe have ended: the wait for the
	// end of its input, and SIGKILL.
	loggerStepTimeout = 2 * time.Second

	// stopTimeout bounds the wait for the units of a slice to leave their
	// active states and to unload. It is longer than the six steps that
	// stopStepTimeout bounds, the five of tetherStepTimeout and the two of
	// loggerStepTimeout, so that a unit ends before the wait does, even
	// when every step times out. The units below a slice stop at once, so
	// the bound does not grow with their number.
	stopTimeout = 2 * time.Minute

	// StopTimeout is the longest that one Stop takes after systemd has
	// accepted it: the wait for the unit to end, and the reset. A caller
	// that gives up on a Stop sooner leaves the unit's end unobserved.
	StopTimeout = stopTimeout

	// StopStepTimeout is stopStepTimeout, for the Linker: a task's end can
	// wait for two such steps, one for each run of the Stop command.
	StopStepTimeout = stopStepTimeout

	// cldExited is the ExecMainCode of a process that exited, as opposed to
	// one that a signal ended.
	cldExited = 1
)

// Systemd is a Manager that drives the systemd user manager over D-Bus.
type Systemd struct {
	conn *dbus.Conn
	// Cgroup is the directory of the host's cgroup tree, as this process sees
	// it. The Runner's container has a tree of its own at /sys/fs/cgroup, so
	// its unit mounts the host's at another path.
	Cgroup string

	// mu guards heard and waits.
	mu sync.Mutex
	// heard holds, for the connection of each live subscription of Watch,
	// the owns that Watch was given.
	heard map[*dbus.Conn]func(unit string) bool
	// waits holds the stem of each stop that waits, by the channel that
	// await gave it.
	waits map[chan struct{}]string
}

// DefaultCgroup is the cgroup tree of a process that is in no container.
const DefaultCgroup = "/sys/fs/cgroup"

var _ Manager = (*Systemd)(nil)

// NewSystemd connects to the session bus. The address comes from
// DBUS_SESSION_BUS_ADDRESS.
func NewSystemd() (*Systemd, error) {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil, err
	}
	return &Systemd{conn: conn, Cgroup: DefaultCgroup}, nil
}

// Close closes the bus connection.
func (s *Systemd) Close() error { return s.conn.Close() }

func (s *Systemd) call(ctx context.Context, method string, args ...any) *dbus.Call {
	return s.conn.Object(systemdName, systemdPath).CallWithContext(ctx, systemdManager+"."+method, 0, args...)
}

// isDBusError reports whether err is the D-Bus error of that name.
func isDBusError(err error, name string) bool {
	var de dbus.Error
	return errors.As(err, &de) && de.Name == name
}

type property struct {
	Name  string
	Value dbus.Variant
}

// execCommand is one element of an ExecStartEx, ExecStopEx or ExecStopPostEx
// property (D-Bus type a(sasas)). Every command carries no-env-expand:
// without it systemd replaces $VAR, ${VAR} and $$ in the arguments with
// values from the user manager's environment, and a caller's string would
// no longer reach the process byte for byte. The Ex properties are the only
// way to set the flag. ignore-failure makes a failed command not fail the
// unit.
type execCommand struct {
	Path  string
	Argv  []string
	Flags []string
}

func newExecCommand(argv []string, ignoreFailure bool) []execCommand {
	flags := []string{"no-env-expand"}
	if ignoreFailure {
		flags = append(flags, "ignore-failure")
	}
	return []execCommand{{argv[0], argv, flags}}
}

type auxUnit struct {
	Name  string
	Props []property
}

// StartSlice starts a transient slice with the limits of sl. SetSliceLimits
// changes them later.
func (s *Systemd) StartSlice(ctx context.Context, name string, sl Slice) error {
	props := []property{{"Description", dbus.MakeVariant(sl.Description)}}
	if sl.MemoryMax > 0 {
		props = append(props,
			property{"MemoryMax", dbus.MakeVariant(sl.MemoryMax)},
			property{"MemorySwapMax", dbus.MakeVariant(uint64(0))},
		)
	}
	if sl.TasksMax > 0 {
		props = append(props, property{"TasksMax", dbus.MakeVariant(sl.TasksMax)})
	}
	if sl.CPUMax > 0 {
		// The property is in microseconds for each second: one core is 1000000, and CPUMax is in thousandths.
		props = append(props, property{"CPUQuotaPerSecUSec", dbus.MakeVariant(sl.CPUMax * 1000)})
	}
	err := s.call(ctx, "StartTransientUnit", name, "fail", props, []auxUnit{}).Err
	if isDBusError(err, errUnitExists) {
		return ErrExists
	}
	return err
}

// SetSliceLimits sets MemoryMax, TasksMax and CPUQuotaPerSecUSec of the loaded
// slice name, in the form of StartSlice. A limit of 0 becomes infinity, which
// SliceLimits reads as 0, and the property is not cleared. MemorySwapMax is set
// to 0 when sl.MemoryMax is above 0, and is left as it is otherwise.
//
// The slice is looked up first: SetUnitProperties takes properties for a name
// that systemd does not know, loads the name, and leaves a drop-in directory
// for it under user.control.
func (s *Systemd) SetSliceLimits(ctx context.Context, name string, sl Slice) error {
	if err := s.call(ctx, "GetUnit", name).Err; err != nil {
		if isDBusError(err, errNoSuchUnit) {
			return ErrNoUnit
		}
		return err
	}
	limit := func(n, scale uint64) dbus.Variant {
		if n == 0 {
			return dbus.MakeVariant(uint64(math.MaxUint64))
		}
		return dbus.MakeVariant(n * scale)
	}
	props := []property{
		{"MemoryMax", limit(sl.MemoryMax, 1)},
		{"TasksMax", limit(sl.TasksMax, 1)},
		{"CPUQuotaPerSecUSec", limit(sl.CPUMax, 1000)},
	}
	if sl.MemoryMax > 0 {
		props = append(props, property{"MemorySwapMax", dbus.MakeVariant(uint64(0))})
	}
	err := s.call(ctx, "SetUnitProperties", name, true, props).Err
	if isDBusError(err, errNoSuchUnit) {
		return ErrNoUnit
	}
	return err
}

// SliceLimits reads MemoryMax, TasksMax and CPUMax of the slice name.
// systemd gives infinity, the largest uint64, for no limit.
func (s *Systemd) SliceLimits(ctx context.Context, name string) (Slice, error) {
	var path dbus.ObjectPath
	if err := s.call(ctx, "GetUnit", name).Store(&path); err != nil {
		if isDBusError(err, errNoSuchUnit) {
			return Slice{}, ErrNoUnit
		}
		return Slice{}, err
	}
	var sl Slice
	for prop, v := range map[string]*uint64{"MemoryMax": &sl.MemoryMax, "TasksMax": &sl.TasksMax, "CPUQuotaPerSecUSec": &sl.CPUMax} {
		var got dbus.Variant
		if err := s.conn.Object(systemdName, path).CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", 0, systemdSliceInterface, prop).Store(&got); err != nil {
			return Slice{}, err
		}
		if n, ok := got.Value().(uint64); ok && n != math.MaxUint64 {
			*v = n
		}
	}
	sl.CPUMax /= 1000
	return sl, nil
}

// Start starts a transient service in slice. It does not set CollectMode, so
// a failed unit stays loaded until Stop resets it.
func (s *Systemd) Start(ctx context.Context, unit, slice, description string, cmd Command) error {
	if len(cmd.Argv) == 0 {
		return errors.New("empty argument list")
	}
	access := "all"
	if cmd.NotifyMain {
		access = "main"
	}
	props := []property{
		{"Description", dbus.MakeVariant(description)},
		{"Slice", dbus.MakeVariant(slice)},
		{"ExecStartEx", dbus.MakeVariant(newExecCommand(cmd.Argv, false))},
		// The unit is activating until a process of the unit reports that
		// it is ready. "all" accepts that report from a process other than
		// the one that ExecStart started, and "main" from the main process
		// alone.
		{"Type", dbus.MakeVariant("notify")},
		{"NotifyAccess", dbus.MakeVariant(access)},
		// systemd leaves the sub-cgroups that ExecStart makes to it, and
		// still kills every process in them when the unit ends.
		{"Delegate", dbus.MakeVariant(true)},
		// SIGTERM goes to the main process alone, after the Stop command
		// has run. The SIGKILL that follows goes to every process left in
		// the unit's cgroup.
		{"KillMode", dbus.MakeVariant("mixed")},
		{"TimeoutStopUSec", dbus.MakeVariant(uint64(stopStepTimeout / time.Microsecond))},
	}
	if len(cmd.Env) > 0 {
		// systemd takes each value as it is: it reads no specifier and no
		// variable in one.
		props = append(props, property{"Environment", dbus.MakeVariant(cmd.Env)})
	}
	if cmd.Files > 0 {
		props = append(props, openFiles(cmd.Files)...)
	}
	if cmd.NotifyMain {
		props = append(props,
			property{"StandardOutput", dbus.MakeVariant("journal")},
			property{"StandardError", dbus.MakeVariant("journal")},
		)
	}
	if cmd.Output != "" || cmd.Stdout != nil {
		// systemd keeps each descriptor until the unit ends and gives it
		// to each command of the unit: the descriptor of Command.Output
		// as standard output, or Command.Stdout when it is set. When
		// Stderr is empty, both streams go to standard output. The file is
		// open with O_APPEND, so every write lands at the end, in the order
		// of the writes, and the size of the file counts every byte.
		//
		// The path must not go to systemd instead, as "append:" in a unit
		// file: systemd would open the path again for each command, as the
		// host user. crun gives a container's standard streams to the
		// container's user, so a task whose user is not root owns its file,
		// with mode 0600, and a task of any user can set any mode on it.
		// The stop commands would then fail to start, a clean exit would
		// be a failure, and podman would keep the container's record. No
		// mode that the Runner sets survives the task.
		var fd dbus.UnixFD
		if cmd.Stdout != nil {
			// A pipe: the task's writes need it in blocking mode, which
			// Fd sets, for a full non-blocking pipe fails a write.
			fd = dbus.UnixFD(cmd.Stdout.Fd())
		} else {
			f, err := os.OpenFile(cmd.Output, os.O_WRONLY|os.O_APPEND|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
			if err != nil {
				return fmt.Errorf("the output of %s: %w", unit, err)
			}
			// godbus sends the descriptor with the call, and systemd takes a
			// copy of its own, so this one closes after the call.
			defer f.Close()
			fd = dbus.UnixFD(f.Fd())
		}
		// systemd gives a unit with a descriptor for standard output alone
		// that descriptor as standard error too (see Ask), so both are
		// always set.
		errFD := fd
		if cmd.Stderr != nil {
			errFD = dbus.UnixFD(cmd.Stderr.Fd())
		}
		props = append(props,
			property{"StandardOutputFileDescriptor", dbus.MakeVariant(fd)},
			property{"StandardErrorFileDescriptor", dbus.MakeVariant(errFD)},
		)
	} else if cmd.Stderr != nil {
		props = append(props, property{"StandardErrorFileDescriptor", dbus.MakeVariant(dbus.UnixFD(cmd.Stderr.Fd()))})
	}
	if cmd.Stdin != nil {
		// A pipe, which Fd puts in blocking mode: the task's reads need it.
		props = append(props, property{"StandardInputFileDescriptor", dbus.MakeVariant(dbus.UnixFD(cmd.Stdin.Fd()))})
	}
	if len(cmd.Stop) > 0 {
		props = append(props,
			// systemd runs ExecStop only for a unit that became active,
			// and ExecStopPost after every end of the unit, also a kill
			// and a failed start.
			property{"ExecStopEx", dbus.MakeVariant(newExecCommand(cmd.Stop, false))},
			// A failure here must not turn a service that exited with
			// status 0 into a failed unit.
			property{"ExecStopPostEx", dbus.MakeVariant(newExecCommand(cmd.Stop, true))},
		)
	}
	aux := []auxUnit{}
	after := cmd.After
	if i := cmd.Tethers; i != nil {
		// Wants and not BindsTo or Requires: with one of those, a network
		// that does not start leaves a unit that never runs. systemd unloads
		// that unit, and the Runner reads a slice with no unit as a task
		// that exited with status 0.
		props = append(props,
			property{"Wants", dbus.MakeVariant([]string{i.Name})},
		)
		after = append(slices.Clone(after), i.Name)
		aux = append(aux, auxUnit{i.Name, tetherProperties(slice, i, cmd.After)})
	}
	if len(after) > 0 {
		props = append(props, property{"After", dbus.MakeVariant(after)})
	}
	err := s.call(ctx, "StartTransientUnit", unit, "fail", props, aux).Err
	if isDBusError(err, errUnitExists) {
		return ErrExists
	}
	return err
}

// exitStatuses is the value of a property such as SuccessExitStatus (D-Bus
// type (aiai)): the statuses and the signals.
type exitStatuses struct {
	Statuses, Signals []int32
}

// openFiles bounds the open descriptors of each process of a unit at n.
func openFiles(n uint64) []property {
	return []property{{"LimitNOFILE", dbus.MakeVariant(n)}, {"LimitNOFILESoft", dbus.MakeVariant(n)}}
}

// tetherProperties are the properties of the unit of the network i in slice.
// The unit starts after the units after, and stops before them.
func tetherProperties(slice string, i *TetherUnit, after []string) []property {
	props := []property{
		{"Description", dbus.MakeVariant("sealab holds the network of a task")},
		{"Slice", dbus.MakeVariant(slice)},
		{"ExecStartEx", dbus.MakeVariant(newExecCommand(i.Argv, false))},
		{"Type", dbus.MakeVariant("notify")},
		{"NotifyAccess", dbus.MakeVariant("all")},
		// The network ends with its task: no unit but the task's wants it.
		{"StopWhenUnneeded", dbus.MakeVariant(true)},
		{"ExecStopPostEx", dbus.MakeVariant(newExecCommand(i.StopPost, true))},
		// The unit unloads also when it fails: the task's unit holds how the
		// task ended.
		{"CollectMode", dbus.MakeVariant("inactive-or-failed")},
		// "podman unshare" ends with status 1 at a stop.
		{"SuccessExitStatus", dbus.MakeVariant(exitStatuses{[]int32{1}, []int32{}})},
		// A stop of the slice ends the task and then its network, both within
		// stopTimeout.
		{"TimeoutStopUSec", dbus.MakeVariant(uint64(tetherStepTimeout / time.Microsecond))},
		{"StandardOutputFileDescriptor", dbus.MakeVariant(dbus.UnixFD(i.Stdout.Fd()))},
		{"StandardErrorFileDescriptor", dbus.MakeVariant(dbus.UnixFD(i.Stderr.Fd()))},
	}
	props = append(props, openFiles(tetherFiles)...)
	// As the variables of a Command, each value is taken as it is.
	if len(i.Env) > 0 {
		props = append(props, property{"Environment", dbus.MakeVariant(i.Env)})
	}
	if len(after) > 0 {
		props = append(props, property{"After", dbus.MakeVariant(after)})
	}
	return props
}

// StartLogger starts a transient service in slice that runs argv with input as
// its standard input. What argv prints goes to the journal, under the unit. The
// unit ends by itself when every end of writing of the pipe is closed, and
// CollectMode then unloads it, also after a failure. systemd takes a copy of
// input, so the caller may close it after StartLogger returns.
//
// A stop sends SIGCONT, which ends nothing, so the unit goes on to the end of
// its input, and SIGKILL loggerStepTimeout later, when a copy of the pipe's end
// of writing is still open. The task's unit and its network's unit have After=
// for this one, so a stop of the slice ends them first.
func (s *Systemd) StartLogger(ctx context.Context, unit, slice string, argv []string, input *os.File) error {
	props := []property{
		{"Description", dbus.MakeVariant("sealab logs a task")},
		{"Slice", dbus.MakeVariant(slice)},
		{"ExecStartEx", dbus.MakeVariant(newExecCommand(argv, false))},
		{"Type", dbus.MakeVariant("exec")},
		{"CollectMode", dbus.MakeVariant("inactive-or-failed")},
		{"StandardInputFileDescriptor", dbus.MakeVariant(dbus.UnixFD(input.Fd()))},
		{"StandardOutput", dbus.MakeVariant("journal")},
		{"StandardError", dbus.MakeVariant("journal")},
		{"KillSignal", dbus.MakeVariant(int32(syscall.SIGCONT))},
		{"TimeoutStopUSec", dbus.MakeVariant(uint64(loggerStepTimeout / time.Microsecond))},
	}
	err := s.call(ctx, "StartTransientUnit", unit, "fail", props, []auxUnit{}).Err
	if isDBusError(err, errUnitExists) {
		return ErrExists
	}
	return err
}

// maxAsk bounds what Ask reads of a command's standard output.
const maxAsk = 1 << 20

// Ask runs argv as a transient service, and reads its standard output from a
// pipe until every copy of the pipe's end of writing is closed: argv's at its
// end, and systemd's when it unloads the unit, which CollectMode makes it do
// after a failure too. A failed command is then an output that its caller
// cannot read. Its standard error is the Runner's own, so its reason is in
// the Runner's journal: systemd gives a unit that has a descriptor for its
// standard output alone that descriptor as its standard error too, and the
// property StandardError does not change that.
func (s *Systemd) Ask(ctx context.Context, unit string, argv []string) ([]byte, error) {
	r, err := s.startPiped(ctx, unit, argv)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	if deadline, ok := ctx.Deadline(); ok {
		r.SetReadDeadline(deadline)
	}
	return io.ReadAll(io.LimitReader(r, maxAsk))
}

// Read runs argv as Ask does, with the same properties, and returns the read
// end of the pipe at once, for a command that does not end by itself. The reader gives each byte that argv wrote, and
// then EOF once systemd has unloaded the unit, as Ask's rule for the pipe says.
// When ctx ends, Read asks systemd to stop the unit, with a context of its own
// that stopStepTimeout bounds, and the reader ends after the stop. A deadline
// of ctx is also the unit's own bound, which holds when the Runner is gone. A
// caller reads while the unit stops. Close closes the read end alone: argv then ends
// on its next write.
func (s *Systemd) Read(ctx context.Context, unit string, argv []string) (io.ReadCloser, error) {
	var bound []property
	if deadline, ok := ctx.Deadline(); ok {
		// systemd takes a bound of 0 for none.
		bound = []property{{"RuntimeMaxUSec", dbus.MakeVariant(uint64(max(time.Until(deadline).Microseconds(), 1)))}}
	}
	r, err := s.startPiped(ctx, unit, argv, bound...)
	if err != nil {
		return nil, err
	}
	go func() {
		<-ctx.Done()
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopStepTimeout)
		defer cancel()
		s.call(stopCtx, "StopUnit", unit, "replace")
	}()
	return r, nil
}

// startPiped starts argv as a transient service whose standard output is a
// pipe, and returns the pipe's end of reading. The Runner's end of writing is
// closed, so the read ends when every other copy is closed.
func (s *Systemd) startPiped(ctx context.Context, unit string, argv []string, more ...property) (*os.File, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	props := []property{
		{"Description", dbus.MakeVariant("sealab asks the host")},
		{"ExecStartEx", dbus.MakeVariant(newExecCommand(argv, false))},
		{"Type", dbus.MakeVariant("exec")},
		{"CollectMode", dbus.MakeVariant("inactive-or-failed")},
		{"StandardOutputFileDescriptor", dbus.MakeVariant(dbus.UnixFD(w.Fd()))},
		{"StandardErrorFileDescriptor", dbus.MakeVariant(dbus.UnixFD(os.Stderr.Fd()))},
	}
	err = s.call(ctx, "StartTransientUnit", unit, "fail", append(props, more...), []auxUnit{}).Err
	w.Close()
	if err != nil {
		r.Close()
		return nil, err
	}
	return r, nil
}

type listedUnit struct {
	Name        string
	Description string
	Load        string
	Active      string
	Sub         string
	Following   string
	Path        dbus.ObjectPath
	JobID       uint32
	JobType     string
	JobPath     dbus.ObjectPath
}

func (s *Systemd) listed(ctx context.Context, patterns ...string) ([]listedUnit, error) {
	var units []listedUnit
	if err := s.call(ctx, "ListUnitsByPatterns", []string{}, patterns).Store(&units); err != nil {
		return nil, err
	}
	return units, nil
}

// List returns the loaded units that match one of the glob patterns, in one
// call. A failed service whose main process exited carries its exit status.
func (s *Systemd) List(ctx context.Context, patterns ...string) ([]Unit, error) {
	listed, err := s.listed(ctx, patterns...)
	if err != nil {
		return nil, err
	}
	units := make([]Unit, 0, len(listed))
	for _, l := range listed {
		u := Unit{Name: l.Name, Description: l.Description, Active: l.Active, Job: l.JobType, Path: string(l.Path)}
		if l.Active == "failed" && strings.HasSuffix(l.Name, serviceSuffix) {
			code, err := s.serviceInt32(ctx, l.Path, "ExecMainCode")
			if err == nil && code == cldExited {
				var status int32
				status, err = s.serviceInt32(ctx, l.Path, "ExecMainStatus")
				c := int(status)
				u.ExitCode = &c
			}
			switch {
			case isDBusError(err, errUnknownObj):
				// The unit was unloaded between the calls.
				continue
			case err != nil:
				return nil, fmt.Errorf("%s: %w", l.Name, err)
			}
		}
		units = append(units, u)
	}
	return units, nil
}

// serviceInt32 reads a property of type int32 of a service unit.
func (s *Systemd) serviceInt32(ctx context.Context, path dbus.ObjectPath, name string) (int32, error) {
	var v dbus.Variant
	err := s.conn.Object(systemdName, path).CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", 0,
		systemdServiceInterface, name).Store(&v)
	if err != nil {
		return 0, err
	}
	n, ok := v.Value().(int32)
	if !ok {
		return 0, fmt.Errorf("%s is %T", name, v.Value())
	}
	return n, nil
}

// Stop stops the slice stem.slice, and with it every unit in it and below
// it, and then clears every failed state, so that nothing of the subtree
// remains loaded. The subtree is every unit named stem.slice, stem.service or
// stem-*: every unit of a task or of a realm below is named by its realm path.
// A logger has a name of its own (see names.logger). The stop of the slice
// stops it too.
//
// One StopUnit of the slice queues a stop job for every unit below it, and
// systemd runs them at once: a stop of three tasks at three depths takes as
// long as a stop of one. The units leave their active states later, and
// systemd may record an end as a failure, which leaves a failed unit loaded:
// a process that exits with status 143 on SIGTERM, or a task's main process,
// which ends with status 137 when podman kills its container. A failed unit also keeps its
// slices loaded. Stop therefore waits until no unit of the subtree is
// activating, active, reloading or deactivating, or has a job, and only then
// resets each failed one. A reset before that point would not catch a failure
// that comes after it. Stop then waits until systemd has unloaded every unit
// of the subtree. Between two listings, it sleeps until await's channel says
// that one is due.
//
// A unit of the subtree that is active with no job started after the
// StopUnit. Stop asks for the stop of the slice again, so that no task below a
// stopped realm outlives the Stop.
//
// Once StopUnit is accepted, the wait and the resets do not depend on ctx, and
// only stopTimeout bounds them. A caller that hangs up then leaves units that
// have ended but failed, and nobody would reset them. Stop returns the
// outcome of the wait and the resets, and not the caller's cancellation.
// Before that point, an error that wraps ErrNotStopped says that no StopUnit
// was taken.
func (s *Systemd) Stop(ctx context.Context, stem string) error {
	slice := stem + sliceSuffix
	// systemd can make any slice by its name, so StopUnit of a slice that
	// is not loaded succeeds. Only a listing tells that it is absent.
	if listed, err := s.listed(ctx, slice); err != nil {
		return fmt.Errorf("%w: %w", ErrNotStopped, atEnd(ctx, stem, err))
	} else if len(listed) == 0 {
		return ErrNoUnit
	}
	if err := s.call(ctx, "StopUnit", slice, "replace").Err; err != nil {
		if isDBusError(err, errNoSuchUnit) {
			return ErrNoUnit
		}
		// An error reply is systemd's refusal. Any other error, such as a
		// context that ended or a broken connection, can follow a stop
		// that systemd took.
		var de dbus.Error
		if errors.As(err, &de) {
			return fmt.Errorf("%w: %w", ErrNotStopped, err)
		}
		return atEnd(ctx, stem, err)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
	defer cancel()
	subtree := []string{slice, stem + serviceSuffix, stem + "-*"}
	woken, done := s.await(stem)
	defer done()
	for {
		if err := s.hear(ctx, stem); err != nil {
			return fmt.Errorf("%s did not stop and unload: %w", slice, err)
		}
		listed, err := s.listed(ctx, subtree...)
		if err != nil {
			return err
		}
		if len(listed) == 0 {
			return nil
		}
		busy, late := false, false
		var failed []string
		for _, l := range listed {
			switch {
			case l.JobType != "":
				busy = true
			case l.Active == "failed":
				failed = append(failed, l.Name)
			case l.Active != "inactive":
				busy, late = true, true
			}
		}
		if late {
			if err := s.call(ctx, "StopUnit", slice, "replace").Err; err != nil && !isDBusError(err, errNoSuchUnit) {
				return err
			}
		}
		if !busy {
			for _, name := range failed {
				if err := s.call(ctx, "ResetFailedUnit", name).Err; err != nil && !isDBusError(err, errNoSuchUnit) {
					return err
				}
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s did not stop and unload: %w", slice, ctx.Err())
		case <-woken:
		}
	}
}

// StopServices stops each service of the subtree of stem that is starting
// or running, and waits until none is, within ctx. Between two listings, it
// sleeps until await's channel says that one is due. The subtree's services are
// stem.service and every service named stem-*: every unit of a task below a
// realm's slice is named by its realm path. A logger ends with the writers of
// its pipe, and StopServices does not ask for its stop. It leaves the slices, and every service
// that fails, loaded: a task that a stop ended stays readable, with its exit
// status, until Stop of its slice resets it.
//
// One StopUnit for each service queues the stops, and systemd runs them at
// once. A service that is active with no job during the wait started after
// the StopUnit, or its StopUnit failed: StopServices asks for its stop again,
// so that no task below a stopped one outlives the stop.
//
// It returns ErrNoUnit when no slice stem.slice is loaded, and an error that
// wraps ErrNotStopped when systemd took no StopUnit. An error after that,
// such as the end of ctx, leaves the stops that systemd took to go on.
func (s *Systemd) StopServices(ctx context.Context, stem string) error {
	if listed, err := s.listed(ctx, stem+sliceSuffix); err != nil {
		return fmt.Errorf("%w: %w", ErrNotStopped, atEnd(ctx, stem, err))
	} else if len(listed) == 0 {
		return ErrNoUnit
	}
	subtree := []string{stem + serviceSuffix, stem + "-*" + serviceSuffix}
	listed, err := s.listed(ctx, subtree...)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNotStopped, atEnd(ctx, stem, err))
	}
	taken := 0
	var refused error
	for _, l := range listed {
		if !startingOrRunning(l) {
			continue
		}
		err := s.call(ctx, "StopUnit", l.Name, "replace").Err
		var de dbus.Error
		switch {
		case err == nil:
			taken++
		case isDBusError(err, errNoSuchUnit):
		case errors.As(err, &de):
			refused = err
		default:
			// A context that ended or a broken connection can follow a
			// stop that systemd took.
			return atEnd(ctx, stem, err)
		}
	}
	if taken == 0 && refused != nil {
		return fmt.Errorf("%w: %w", ErrNotStopped, refused)
	}
	// A stop with nothing to wait for subscribes to nothing.
	if !slices.ContainsFunc(listed, startingOrRunning) {
		return nil
	}
	// The end of ctx ends a subscription that hear makes.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	woken, done := s.await(stem)
	defer done()
	for {
		if err := s.hear(ctx, stem); err != nil {
			return servicesNotStopped(stem, err)
		}
		listed, err := s.listed(ctx, subtree...)
		if err != nil {
			return atEnd(ctx, stem, err)
		}
		busy := false
		for _, l := range listed {
			switch {
			case l.JobType != "":
				busy = true
			case startingOrRunning(l):
				busy = true
				if err := s.call(ctx, "StopUnit", l.Name, "replace").Err; err != nil && !isDBusError(err, errNoSuchUnit) {
					return atEnd(ctx, stem, err)
				}
			}
		}
		if !busy {
			return nil
		}
		select {
		case <-ctx.Done():
			return servicesNotStopped(stem, ctx.Err())
		case <-woken:
		}
	}
}

// servicesNotStopped names the stop of the subtree of stem in err.
func servicesNotStopped(stem string, err error) error {
	return fmt.Errorf("the services of %s did not stop: %w", stem+sliceSuffix, err)
}

// atEnd is the error of a call of a stop that depends on ctx: when err is the
// end of ctx, it names the stop. A caller cannot tell from a bare context
// error which stop failed.
func atEnd(ctx context.Context, stem string, err error) error {
	if errors.Is(err, ctx.Err()) {
		return servicesNotStopped(stem, err)
	}
	return err
}

// await registers a stop of the subtree of stem, until done is called. woken
// holds a value once a subscription of Watch has read a change of a unit of
// the subtree or a signal Reloading, or has ended, since the last receive. A
// caller registers before it lists, so that a change that the listing does not
// show is held: a signal says only that a listing is due, and can come before
// the reply of the call that caused it.
func (s *Systemd) await(stem string) (woken <-chan struct{}, done func()) {
	c := make(chan struct{}, 1)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.waits == nil {
		s.waits = map[chan struct{}]string{}
	}
	s.waits[c] = stem
	return c, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.waits, c)
	}
}

// wake tells each stop whose subtree holds unit that a listing is due, and
// every stop when unit is "".
func (s *Systemd) wake(unit string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c, stem := range s.waits {
		if unit == "" || inSubtree(stem, unit) {
			select {
			case c <- struct{}{}:
			default:
			}
		}
	}
}

// inSubtree reports whether unit is stem.slice, stem.service or a unit named
// stem-*.
func inSubtree(stem, unit string) bool {
	return unit == stem+sliceSuffix || unit == stem+serviceSuffix || strings.HasPrefix(unit, stem+"-")
}

// hear sees that a subscription of Watch reports the units of stem. The
// Runner's does when it watches. When none does, hear makes one, which lasts
// until ctx ends.
func (s *Systemd) hear(ctx context.Context, stem string) error {
	s.mu.Lock()
	heard := false
	for _, owns := range s.heard {
		heard = heard || owns(stem+serviceSuffix)
	}
	s.mu.Unlock()
	if heard {
		return nil
	}
	sub, err := s.Watch(ctx, func(unit string) bool { return inSubtree(stem, unit) })
	if err != nil {
		return err
	}
	go func() {
		for range sub.Changes {
		}
	}()
	return nil
}

// startingOrRunning reports whether a listed service has not ended: it is in
// any state but inactive and failed, or a job is queued for it.
func startingOrRunning(l listedUnit) bool {
	return l.JobType != "" || l.Active != "inactive" && l.Active != "failed"
}

const (
	unitPathPrefix      = "/org/freedesktop/systemd1/unit/"
	propertiesInterface = "org.freedesktop.DBus.Properties"
	// changeBuffer is the room between the reader of the signals and the
	// Runner's log. The reader queues without bound behind it, so a full
	// buffer stops neither the connection's reader nor the wakes of a stop.
	changeBuffer = 1024
)

// Watch subscribes to the changes of every unit that owns reports true for, on
// a bus connection of its own, and returns them in the order that systemd sent
// them. The channel closes when ctx ends or when the connection breaks.
//
// The connection is not the one of the Runner's calls. godbus reads replies
// and signals in one loop, and its default handler hands a signal to a new
// goroutine when the channel is full, which loses their order. The
// sequential handler keeps the order and queues without bound, so its reader
// never waits for the Runner.
//
// No match rule narrows to the realm units: a rule's path_namespace matches at
// a whole part, and every realm is in one part. Watch takes the
// PropertiesChanged of every unit and drops at once each that owns does not
// report true for.
//
// Sync asks systemd for a property on the same connection. D-Bus keeps the
// order of the messages from one sender to one receiver, and godbus queues a
// signal in the sequential handler before it hands on the reply that follows
// it, so every signal that systemd sent before its reply is queued when the
// reply arrives. Sync then queues its mark behind them, through the same
// handler.
func (s *Systemd) Watch(ctx context.Context, owns func(unit string) bool) (Subscription, error) {
	handler := dbus.NewSequentialSignalHandler()
	conn, err := dbus.ConnectSessionBus(dbus.WithSignalHandler(handler))
	if err != nil {
		return Subscription{}, err
	}
	fail := func(err error) (Subscription, error) {
		conn.Close()
		return Subscription{}, err
	}
	sender := dbus.WithMatchSender(systemdName)
	// systemd sends UnitRemoved for every unit during a reload, and loads
	// it again. Reloading brackets the reload, so that the Runner takes no
	// such signal for a unit that is gone.
	//
	// The match of Reloading comes before the matches of the units'
	// changes. The bus delivers a signal by the rules in place when it
	// routes it, and keeps the order of one sender's signals. So a
	// subscription that begins inside a reload and gets a change of that
	// reload also gets the Reloading false that ends it. systemd answers no
	// call while it reloads, and it sends Reloading false before it answers
	// the calls that waited, so that signal comes before the mark of Sync.
	// In the other order, a reload that ends between two matches leaves
	// the UnitRemoved of every unit before the mark with no Reloading, and
	// the Runner reads each task as removed.
	for _, member := range []string{"Reloading", "UnitRemoved"} {
		if err := conn.AddMatchSignalContext(ctx, sender,
			dbus.WithMatchInterface(systemdManager),
			dbus.WithMatchMember(member)); err != nil {
			return fail(err)
		}
	}
	if err := conn.AddMatchSignalContext(ctx, sender,
		dbus.WithMatchInterface(propertiesInterface),
		dbus.WithMatchMember("PropertiesChanged"),
		dbus.WithMatchPathNamespace(dbus.ObjectPath(strings.TrimSuffix(unitPathPrefix, "/")))); err != nil {
		return fail(err)
	}
	signals := make(chan *dbus.Signal, changeBuffer)
	conn.Signal(signals)
	// systemd sends the signals of units only while a client is subscribed.
	// The subscription ends with the connection.
	if err := conn.Object(systemdName, systemdPath).CallWithContext(ctx, systemdManager+".Subscribe", 0).Err; err != nil {
		return fail(err)
	}
	s.mu.Lock()
	if s.heard == nil {
		s.heard = map[*dbus.Conn]func(string) bool{}
	}
	s.heard[conn] = owns
	s.mu.Unlock()
	out := make(chan Change, changeBuffer)
	read := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
		case <-read:
		}
		conn.Close()
	}()
	go func() {
		defer close(out)
		defer close(read)
		ended := func() {
			s.mu.Lock()
			delete(s.heard, conn)
			s.mu.Unlock()
			s.wake("")
		}
		defer ended()
		// queue holds what out has no room for. The stops get their
		// wakes while the reader of Changes is behind.
		var queue []Change
		for in := signals; in != nil || len(queue) > 0; {
			var send chan<- Change
			var first Change
			if len(queue) > 0 {
				send, first = out, queue[0]
			}
			select {
			case sig, open := <-in:
				if !open {
					in = nil
					ended()
					continue
				}
				c, ok := changeOf(sig, owns)
				if !ok {
					continue
				}
				switch {
				case c.Reloading != nil:
					s.wake("")
				case !c.Synced:
					s.wake(c.Unit)
				}
				queue = append(queue, c)
			case send <- first:
				queue = queue[1:]
			case <-ctx.Done():
				return
			}
		}
	}()
	mark := func(ctx context.Context) error {
		if err := conn.Object(systemdName, systemdPath).CallWithContext(ctx, propertiesInterface+".Get", 0, systemdManager, "Version").Err; err != nil {
			return err
		}
		handler.DeliverSignal(syncInterface, syncMember, &dbus.Signal{Name: syncInterface + "." + syncMember})
		return nil
	}
	return Subscription{Changes: out, Sync: mark}, nil
}

// syncInterface and syncMember name the mark that Sync queues. No signal of
// systemd has this interface, and the match rules let in no other sender.
const (
	syncInterface = "sealab.runner"
	syncMember    = "Synced"
)

// changeOf reads a signal of a unit that owns reports true for, systemd's
// signal Reloading, or the mark of Sync. It reports false for any other.
func changeOf(sig *dbus.Signal, owns func(unit string) bool) (Change, bool) {
	switch sig.Name {
	case syncInterface + "." + syncMember:
		return Change{Synced: true}, true
	case systemdManager + ".Reloading":
		if len(sig.Body) < 1 {
			return Change{}, false
		}
		active, ok := sig.Body[0].(bool)
		if !ok {
			return Change{}, false
		}
		return Change{Reloading: &active}, true
	case systemdManager + ".UnitRemoved":
		if len(sig.Body) < 1 {
			return Change{}, false
		}
		name, _ := sig.Body[0].(string)
		if !owns(name) {
			return Change{}, false
		}
		return Change{Unit: name, Removed: true}, true
	case propertiesInterface + ".PropertiesChanged":
		name, ok := unitNameOf(sig.Path)
		if !ok || !owns(name) || len(sig.Body) < 2 {
			return Change{}, false
		}
		props, ok := sig.Body[1].(map[string]dbus.Variant)
		if !ok {
			return Change{}, false
		}
		c := Change{Unit: name}
		if v, ok := props["ActiveState"].Value().(string); ok {
			c.Active = v
		}
		if v, ok := props["ExecMainCode"].Value().(int32); ok {
			c.ExecCode = v
		}
		if v, ok := props["ExecMainStatus"].Value().(int32); ok {
			c.ExecStatus = v
		}
		if c.Active == "" && c.ExecCode == 0 {
			return Change{}, false
		}
		return c, true
	}
	return Change{}, false
}

// unitNameOf reads the unit name from the object path of a unit. systemd writes
// each byte of the name that is not an ASCII letter, or a digit after the
// first byte, as _ and two lower-case hex digits.
func unitNameOf(path dbus.ObjectPath) (string, bool) {
	rest, ok := strings.CutPrefix(string(path), unitPathPrefix)
	if !ok || rest == "" {
		return "", false
	}
	var b strings.Builder
	for i := 0; i < len(rest); i++ {
		if rest[i] != '_' {
			b.WriteByte(rest[i])
			continue
		}
		if i+2 >= len(rest) {
			return "", false
		}
		n, err := strconv.ParseUint(rest[i+1:i+3], 16, 8)
		if err != nil {
			return "", false
		}
		b.WriteByte(byte(n))
		i += 2
	}
	return b.String(), true
}
