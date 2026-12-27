// Package runner starts, stops, removes and enumerates tasks. A task is one
// container, started as a transient systemd user unit that wraps "podman run".
// systemd holds the state of each task's unit; the output directory holds what
// each task printed, the mark of each stop and the seccomp profile; the event
// log decides the end of each task once (events.endLocked).
//
// Each task is in a realm of its own, and each realm has its own slice, below
// the slice of the realm that started it. A realm has at most one task: Make
// makes a realm with no task, a slice with no unit, in which later tasks
// start. A task that has ended keeps its slice, and so stays readable, until
// Remove clears it. Every call acts on the scope of the call: the caller's
// realm and every realm below it. The Runner alone turns a realm path into
// names, and no answer shows one.
//
// A detached task has one unit, in which sealab-tether is podman's monitor and,
// with tethers, holds the task's network (seat.go). An attached task with
// tethers has a second unit beside its own, in its slice, which runs
// sealab-tether and holds the network. The end of either unit ends the other. A start of the Linker gives tethers when it names no
// network and its realm holds them.
package runner

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"golang.org/x/sys/unix"

	"tangled.org/olix0r.net/sealab/internal/version"
	"tangled.org/olix0r.net/sealab/service"
)

const (
	ReadService  = "sealab.runner.Read"
	WriteService = "sealab.runner.Write"

	sliceSuffix   = ".slice"
	serviceSuffix = ".service"

	// stopIdentifier is the journal's identifier of what a task's stop
	// commands print. Those lines go to the journal and not to the task's
	// output, which holds what the task's own processes printed.
	stopIdentifier = "sealab-stop"

	// MaxDepth is the greatest depth of a realm. The root is at depth 0.
	// At depth 16 the cgroup path of a container stays far from systemd's
	// limit of 4096 bytes, where systemd fails without an error; see
	// TestTheNamesOfTheDeepestRealmFit. The prose states the depth as
	// sealab's rule, and gives no reason that names the backend.
	MaxDepth = 16
	// maxUnitName is systemd's limit on the length of a unit name.
	maxUnitName = 255

	// MinProcesses is the least processes_max that the Runner accepts.
	// podman's own threads count against a slice's TasksMax while it starts
	// a task. On a host with 16 CPUs, one task of quay.io/podman/stable
	// peaked at 39 to 44 processes and threads during its start; at a limit
	// of 40, two starts of three failed with status 126, and at 48 every
	// start worked. The count is likely to grow with the number of CPUs,
	// through the threads of podman's Go runtime, so the margin is wide. The
	// prose of StartInput.ProcessesMax and of Start gives this value as
	// sealab's rule, with no reason that names the backend.
	MinProcesses = 64
	// DefaultMemoryMax is the memory limit of a realm or a task directly
	// below the root that names none. Below a realm, one that names none
	// has no limit of its own, so every task has a limit above it. A task's
	// /tmp is a tmpfs, whose files are memory, so a task with no limit could
	// fill the host's memory through /tmp. The figure is well above the
	// agent's need: the harness holds about 130 MiB of its own, one agent
	// finished under a limit of 512 MiB, and the limit of a realm also binds
	// the child agents below it. The prose of
	// StartInput.MemoryMax, of MakeInput.MemoryMax and of the Linker's
	// newInput gives this value.
	DefaultMemoryMax = 2 << 30
	// maxLabel bounds a label, in bytes.
	maxLabel = 64
	// maxTaskJSON bounds one task in the JSON of List, in bytes; see
	// TestTheLargestTaskFitsItsBound. MaxListTasks tasks then fit in 1 MiB,
	// which is eight times the Linker's default cap on live realms.
	maxTaskJSON  = 1024
	MaxListTasks = (1<<20 - 64) / maxTaskJSON

	// realmMount is where a task sees its realm directory.
	realmMount = "/run/sealab"
	// serveMount is where a task with serve sees the serve directory of its
	// own realm directory.
	serveMount = realmMount + "/serve"

	// stopGrace is the time that a task has to end after SIGTERM, before
	// podman kills it. A plain command such as "sleep" never ends on
	// SIGTERM: it is pid 1 of its pid namespace, which ignores every signal
	// that it has no handler for. A Stop of such a task takes stopGrace. 10
	// s is podman's own default, and a task that handles SIGTERM needs far
	// less.
	stopGrace = 10 * time.Second
	// stopAnswerWait bounds the wait of Stop for the ends that it asked
	// for. It is longer than stopGrace, so that a task that ignores SIGTERM
	// still lands within one answer. After it, Stop answers that the stop is
	// accepted and not done, and the events of Wait tell when it lands.
	stopAnswerWait = stopGrace + 5*time.Second
)

// The states of a task in List, Get and the events of Wait.
const (
	StateStarting = "starting"
	StateRunning  = "running"
	StateExited   = "exited"
	StateFailed   = "failed"
	StateStopped  = "stopped"
	// StateOpen is the state of a realm with no task in List and Get. It is
	// no state of a task: such a realm never starts, runs or ends.
	StateOpen = "open"
	// StateRemoved is the state of the event of a removal: the task is gone.
	// No answer of List or Get has it.
	StateRemoved = "removed"
)

// Ended reports whether a task in state has ended: it exited, failed or was
// stopped.
func Ended(state string) bool {
	return state == StateExited || state == StateFailed || state == StateStopped
}

// Unit is a systemd unit as the Manager reports it.
type Unit struct {
	Name string
	// Description is the unit's description, which holds a realm's label.
	Description string
	// Active is systemd's ActiveState.
	Active string
	// Path is the unit's object path on the bus, as systemd lists it.
	Path string
	// Job is the type of the unit's queued job, such as "start", or empty
	// when no job is queued. A unit stays inactive after Start until its
	// start job runs.
	Job string
	// ExitCode is the exit status of the main process of a failed service.
	// It is nil when a signal ended that process.
	ExitCode *int
}

// Command is what a transient unit runs. Each argument list starts with an
// absolute path.
type Command struct {
	// Argv starts the service. The unit is activating until a process of the
	// unit reports with sd_notify that the service is ready. Argv may put
	// processes in sub-cgroups of the unit's cgroup.
	Argv []string
	// Stop ends what Argv started. systemd runs it when the unit stops, and
	// once more after the unit's processes end in any way. It must succeed
	// when nothing is left to end. When it is empty, signals alone end the
	// unit.
	Stop []string
	// Output is the absolute path of a file that the unit appends its
	// standard output to. Every command of the unit writes there, Stop too.
	// When it is empty, the unit's output goes to systemd's default, the
	// journal.
	Output string
	// Stdout, when it is set, is the unit's standard output in place of the
	// file of Output. The unit's end of the pipe is a copy that the manager
	// takes: the caller may close Stdout after Start returns.
	Stdout *os.File
	// Stderr, when it is set, is the unit's standard error, and Stdin, when
	// it is set, is the unit's standard input. Each is a pipe's end, or for
	// Stderr a file that is open for appending, and the manager takes a copy
	// of it as it does of Stdout. When Stderr is empty, standard error goes
	// where standard output goes.
	Stderr, Stdin *os.File
	// Tethers, when it is set, is a second unit that the same call of the
	// manager makes, in the same slice. The command's unit starts after it is
	// ready or has failed.
	Tethers *TetherUnit
	// After names the units that start before the unit and stop after it:
	// the task's loggers.
	After []string
	// NotifyMain says that the first process of Argv stays as the unit's main
	// process, reports that the service is ready by itself, and writes the
	// task's files. The unit takes the report from that process alone, and its
	// standard output and standard error are the journal: Output, Stdout,
	// Stderr and After are then empty.
	NotifyMain bool
	// Env holds the variables of the unit, each as NAME=VALUE.
	Env []string
	// Files, when it is above 0, bounds the open descriptors of each process
	// of the unit.
	Files uint64
}

// TetherUnit is the unit that holds a task's network. It stops once no unit
// wants it.
type TetherUnit struct {
	Name string
	// Argv starts the service. The unit is activating until it reports with
	// sd_notify that it is ready. StopPost runs after every end of the unit,
	// and its failure counts for nothing.
	Argv, StopPost []string
	// Env holds the variables of the unit, each as NAME=VALUE.
	Env []string
	// Stdout and Stderr are the unit's ends of pipes, as of Command.
	Stdout, Stderr *os.File
}

// Slice is what the Runner sets on a slice when it makes it. A zero limit is
// no limit.
type Slice struct {
	Description string
	// MemoryMax is a limit in bytes. With it, the slice also allows no
	// swap: on a host with swap, a process past MemoryMax swaps and lives.
	MemoryMax uint64
	TasksMax  uint64
	// CPUMax is a limit on CPU time in thousandths of one core: 1000 is one
	// core.
	CPUMax uint64
}

var (
	// ErrExists reports that a unit of that name is loaded.
	ErrExists = errors.New("the unit exists")
	// ErrNoUnit reports that no unit of that name is loaded.
	ErrNoUnit = errors.New("no such unit")
	// ErrNotStopped reports that systemd did not take a stop: no unit of
	// the subtree was asked to stop.
	ErrNotStopped = errors.New("systemd did not take the stop")
)

// Manager is the part of the systemd user manager that the Runner uses.
type Manager interface {
	// StartSlice makes a transient slice with s. It returns ErrExists when
	// the name is in use. The parent slice, which systemd derives from the
	// name, must exist: the Runner makes every slice itself, from the top
	// down.
	StartSlice(ctx context.Context, name string, s Slice) error
	// SliceLimits returns the limits of the loaded slice name, zero for
	// none, as StartSlice takes them. It returns ErrNoUnit when no such
	// slice is loaded.
	SliceLimits(ctx context.Context, name string) (Slice, error)
	// SetSliceLimits sets the limits of the loaded slice name to those of s,
	// in the form that StartSlice takes: a limit of 0 is no limit. It sets
	// no swap when s.MemoryMax is above 0, and leaves it as it is otherwise.
	// It returns ErrNoUnit when no such slice is loaded.
	SetSliceLimits(ctx context.Context, name string, s Slice) error
	// Start starts a transient service in slice that runs cmd. It returns
	// ErrExists when the name is in use.
	Start(ctx context.Context, unit, slice, description string, cmd Command) error
	// List returns the loaded units whose names match one of the glob
	// patterns. A unit that it does not return is not loaded: the answers
	// not_found of Get, Stop and Remove rest on this, and the Linker takes
	// them for a stop or a removal that landed. systemd keeps it across a
	// reload: it answers no call while it reloads, and a call that waits
	// for the reload gets every unit that the reload loaded again.
	List(ctx context.Context, patterns ...string) ([]Unit, error)
	// StopServices stops each service named stem.service or stem-*.service
	// that is starting or running, and waits until none of them is. It
	// leaves every slice, and every service that fails, loaded. It returns
	// ErrNoUnit when no slice stem.slice is loaded, and an error that wraps
	// ErrNotStopped when systemd took no stop. Any other error, such as the
	// end of ctx during the wait, leaves the stops that systemd took to go
	// on.
	StopServices(ctx context.Context, stem string) error
	// StartLogger starts a transient service in slice that runs argv with
	// input, the read end of a pipe, as its standard input. The manager takes
	// a copy of input, so the caller may close it after StartLogger returns.
	// The unit ends by itself when every end of writing of the pipe is
	// closed. A stop sends it no signal that ends it, and kills it after a
	// bound, so that it writes what the pipe holds. It returns ErrExists when
	// the name is in use.
	StartLogger(ctx context.Context, unit, slice string, argv []string, input *os.File) error
	// Ask runs argv in the transient service unit, and returns what argv
	// wrote on its standard output once it has ended. Its standard error
	// goes to the journal.
	Ask(ctx context.Context, unit string, argv []string) ([]byte, error)
	// Read runs argv in the transient service unit as Ask does, and returns
	// what argv writes on its standard output as it comes, for a command that
	// does not end by itself. The reader ends with EOF once the unit has
	// unloaded. When ctx ends, the unit is stopped, and the caller may read
	// while it stops. Close closes the reader alone.
	Read(ctx context.Context, unit string, argv []string) (io.ReadCloser, error)
	// Usage returns the Usage of each of the service units and slice units
	// that it read before ctx ended, by the unit's name. The Usage of a
	// slice counts every task and realm below it. A unit that it could not read
	// has no entry.
	Usage(ctx context.Context, units []Unit) map[string]Usage
	// Stop stops the slice stem.slice, which ends every unit in it and below
	// it at once. It waits until every unit named stem.slice, stem.service
	// or stem-* has ended, resets each one that failed, and waits until
	// none is loaded. It returns ErrNoUnit when no such slice is loaded,
	// and an error that wraps ErrNotStopped when systemd did not take the
	// stop. Any other error leaves it open whether the units stop.
	Stop(ctx context.Context, stem string) error
}

// Runner serves the two Runner services.
type Runner struct {
	Manager Manager
	// Podman is the absolute path of podman on the host.
	Podman string
	// SealabTether is the absolute path of sealab-tether on the host, which
	// is the monitor of each detached task, writes the logs of each other
	// task, and makes the network of a task that has tethers. The command
	// runner always has it. A Runner of a test may have none, with a Manager
	// that runs no program; no task then starts with tethers.
	SealabTether string
	// SealabImage is the full name of the image sealab, which each task then
	// has at /run/sealab-bin, and whose proxy starts the program of the task's
	// image (sealab.go). When it is empty, a task's image holds sealab itself.
	// FindSealabImage finds it, and each task gets the image that it found.
	SealabImage string
	// CAFile is the path of the host's bundle of certificate authorities,
	// which a task with a network or with tethers gets at CAPath. It is
	// empty for a Runner that gives no task one.
	CAFile string
	// Realms is the directory that holds each realm's directory, at
	// Realms/<id>. It is an absolute path with no colon and no comma, and it
	// is the same path on the host, where podman reads it, and here. A Runner
	// with no Output keeps the seccomp profile of its tasks in it.
	Realms string
	// Watcher reports systemd's changes of units, from which the Runner
	// keeps the log that Wait reads; Watch runs it. Without one, the log
	// holds no event of systemd, Wait answers from the start, and nothing
	// sweeps the output directory.
	Watcher Watcher
	// Log receives the log lines of Watch, with those of the sweep of the
	// output, and of FreeOutput. A nil Log discards them.
	Log *slog.Logger
	// Output is the directory of the files that hold what each task printed
	// on standard output, Output/<id>, and the seccomp profile of the tasks,
	// which podman reads on the host, so it is the same path there and here.
	// The Runner makes each file. It hands
	// the descriptor to the task's unit, or, for a detached task, gives the
	// path to sealab-tether. It must be on a disk; see output.go.
	// When it is empty, a task's standard output goes to the journal, and
	// Output of stdout answers no byte; the files of the logs are then in
	// Realms.
	Output string
	// OutputLimit is the number of bytes of a task's standard output that the
	// Runner keeps, the first ones, and the bound of an answer with the end of
	// a log. Zero is DefaultOutputLimit, and a value above 1 GiB is 1 GiB.
	OutputLimit int64
	// SystemdCat is the absolute path of systemd-cat on the host. A task's
	// stop commands run under it, so that what they print goes to the
	// journal and not into the task's output. When it is empty, the stop
	// commands print into the task's output, but for a detached task: there
	// their standard output goes to the journal, and their standard error
	// into the task's log.
	SystemdCat string

	// names are the names of the Runner's slices, units and containers.
	// The zero value is the installed Runner's. The tests give each Runner
	// names of its own.
	names names

	// mu makes the checks of Start and the units that it makes one step, so
	// that two Starts cannot both find an id free. Stop and Remove hold it
	// only to list the tasks that they end and to add the realm to
	// stopping; they do not hold it while systemd ends them, which can take
	// minutes.
	mu sync.Mutex
	// stopping counts, for each realm path, the Stops and Removes of it in
	// progress. Start refuses a task below a realm in it. The listing of a
	// Stop or a Remove is then every task that it ends: a task that Start
	// made before is in it, and no task is made after it. Without this, a
	// Start between the listing and the stop would be ended with no mark,
	// and a Remove would leave its file.
	stopping map[service.RealmPath]int

	// sealabID is the id of SealabImage.
	sealabID string
	// linkMu guards linkAnswers, which keeps the answers of imageScript, each
	// by its arguments.
	linkMu      sync.Mutex
	linkAnswers map[string][]byte

	// evs is the event log, which ev makes at the first use with logSize
	// entries; zero is defaultLogSize.
	evOnce  sync.Once
	evs     *events
	logSize int

	outOnce sync.Once
	out     *outputs
}

// Task is a task as a client sees it. No unit name, no path and no state of
// the backend appears here, so that another backend can serve the same API.
type Task struct {
	ID            string  `json:"id" jsonschema:"The task's id: 1 to 32 lower-case letters and digits. It is also the id of the task's realm."`
	Parent        string  `json:"parent,omitempty" jsonschema:"The id of the task or of the realm with no task that the task is directly below. It is absent when that one is outside the scope of the call, and for a task that the root started."`
	Label         *string `json:"label,omitempty" jsonschema:"The label that the starter gave the task or the realm, a name for people. It is absent when the starter gave none. The Runner decides nothing by it."`
	State         string  `json:"state" jsonschema:"One of six states. starting: the task's container is being made; a task is starting from the moment that Start accepts it. running: the container exists. exited: the container ended with status 0. failed: the container ended with another status, could not start, or lost the sealab-tether that carried it. stopped: a Stop or a Remove ended the task, of the task itself or of a task above it, while it was starting or running. A task that has ended stays, with what it printed, until Remove clears it. open: a realm with no task, which Make made: it has no container and no end of its own, the tasks whose parent it is run in it, and it stays until Remove clears it."`
	ExitCode      *int    `json:"exit_code,omitempty" jsonschema:"The exit status of a task that has ended: 0 for exited; the container's own status for failed, such as 137 when the kernel killed the container's main process at the memory limit; and for stopped the status with which the container ended: a stop sends SIGTERM, and SIGKILL after the grace of the stop, so it is 143 or another status of the task's own when the task ended on SIGTERM, and 137 when SIGKILL ended it. It is absent while the task is starting or running, for a realm with no task, when a signal ended the task with no status, as for the reason tether, and for a task that a stop ended before its container ran."`
	Reason        string  `json:"reason,omitempty" jsonschema:"Why a task that has ended ended, one of three values. self: the task ended by itself: its command exited, or it crashed, or the kernel killed it, also at the memory limit. stopped: a Stop or a Remove ended it, and the state is stopped. tether: the sealab-tether that carried the task was killed or failed, or the network of a task that started detached ended while the task ran, so the state is failed and the task has no exit status. The first of the event of the end and an answer of Get or List decides the state and the reason of the end, and neither changes after. It is absent while the task is starting or running."`
	OutputKept    int64   `json:"output_kept" jsonschema:"The number of bytes of the task's standard output that the Runner keeps: the first bytes that the task printed on standard output, up to the Runner's limit. It is the count that the Runner keeps, and not the size of one answer of Output. For a task that still runs, the count of now."`
	OutputDropped int64   `json:"output_dropped" jsonschema:"The number of bytes that the task printed on standard output after the kept bytes, which the Runner dropped. Above 0, the end of the output is missing, and the result is cut. The kept and the dropped bytes together are every byte that the task printed on standard output."`
	MemoryBytes   *uint64 `json:"memory_bytes,omitempty" jsonschema:"The resident memory of the processes of the task's unit now, in bytes: their own pages and the pages of files that they map, without the cache of files. A memory limit counts more: that cache, the files in /tmp and the kernel's own memory. The kernel counts it for the unit's cgroup: the task alone, without the tasks below it. For a realm with no task, the realm with every task and realm below it, together. Present while the task is running and for a realm with no task, when the host gives it; absent otherwise, with no error."`
	CPUUsec       *uint64 `json:"cpu_usec,omitempty" jsonschema:"The processor time that the task's unit has used since it started, in microseconds, as the kernel counts it for the unit's cgroup: the task alone, without the tasks below it. For a realm with no task, the realm with every task and realm below it, together, counted from the time the realm was made. Present while the task is running and for a realm with no task, when systemd gives it; absent otherwise, with no error."`
}

// StartInput is the body of Start. It has no member for a path to mount or for
// the parent: the Runner derives the mount of the realm directory from the id,
// Volumes names each volume by its source, and the scope of the call is the
// parent.
type StartInput struct {
	ID           string            `json:"id" jsonschema:"The id of the new task and of its realm: 1 to 32 lower-case letters and digits, unique on the host at any depth. The directory with this id in the realms directory must exist; the task sees it at /run/sealab."`
	Image        string            `json:"image" jsonschema:"An image that the host already holds, by its full name: host[:port]/path[:tag][@sha256:digest], such as localhost/client:dev or quay.io/fedora/fedora:41. The host has a dot or is localhost. A short name such as ubuntu:24.04, an image id and a name with a transport prefix such as oci-archive: or dir: are refused. The host never pulls an image."`
	Args         []string          `json:"args,omitempty" jsonschema:"The command and its arguments. When absent, the image's own command is the task's."`
	Env          map[string]string `json:"env,omitempty" jsonschema:"Environment variables of the task, by name. A name has letters, digits and underscores, and does not start with a digit. Other processes of the host user can read the values, so no value may be a secret."`
	Label        *string           `json:"label,omitempty" jsonschema:"A name for people, which List and Get show: at most 64 bytes, with no control character. The Runner decides nothing by it. The Linker gives the task's label here, and keeps its own rules for a label. When absent, the task has no label; an empty label is a label."`
	MemoryMax    uint64            `json:"memory_max,omitempty" jsonschema:"A memory limit in bytes for this task and every task below it, together. The task's realm may also use no swap. When the limit is reached, the kernel kills a process. A limit above the limit of a realm above has no effect: the lower one binds. When absent, the limit is 2 GiB (2147483648 bytes) for a task directly below the root, as for a realm, and below any other realm none of its own: the limit of a realm above binds it. So a task always has a limit, because its /tmp and /var/tmp are memory, and every byte that it writes there counts against the limit."`
	ProcessesMax uint64            `json:"processes_max,omitempty" jsonschema:"A limit on the number of processes and threads of this task and every task below it, together. The least value is 64. A limit above the limit of a realm above has no effect: the lower one binds. When absent, the task has no limit of its own."`
	CPUMax       uint64            `json:"cpu_max,omitempty" jsonschema:"A bound on CPU for this task, in thousandths of one core: 1000 is one core. The task's container gets podman's --cpus with this bound, so that a program in the task reads it in its own cpu.max. The least value is 10, a hundredth of one core. When absent, the task's container gets no such argument."`
	Workdir      string            `json:"workdir,omitempty" jsonschema:"The working directory in which the task starts: an absolute, clean path of at most 1024 bytes, not below /tmp, /var/tmp, /run or /dev. One in a volume of the task must be a directory there, or Start answers invalid_argument and starts nothing; one on the image's root that is missing fails the task at its start. When absent, the task starts in its image's own, else in /: the image's must be an absolute, clean path of at most 1024 bytes without a control character, and one below /run/sealab or below a read-only volume must be a directory there; podman makes any other that is missing. No part of the path of either is a link in the image, or Start answers invalid_argument. With the image sealab, the image's own is not below /run/sealab-bin, or Start answers invalid_argument."`
	Volumes      []Volume          `json:"volumes,omitempty" jsonschema:"The volumes of the task, each at its path: one that the host offers, by a name that Volumes gives, a volume that a realm on the task's path owns, by the realm's id and the volume's name. With a part, the task has that directory of the volume alone. When a volume is not on the host now, Start answers unavailable, and podman makes no empty one. When absent, the task has no volume."`
	Network      string            `json:"network,omitempty" jsonschema:"The network of the task: pasta, alone or with options after a colon, or the name of a podman network of the host. The options of pasta are --map-guest-addr,none, --no-map-gw, -4, -T,PORT, -u,PORT and -U,PORT, joined by commas, and no other. -u,PORT opens UDP port PORT of the host, on each of its addresses, to the task. -U,PORT gives the task UDP port PORT of the host's loopback. The traffic does not pass through the caller. The task is starting until the host has a default route. When absent, the task has no network."`
	Devices      []string          `json:"devices,omitempty" jsonschema:"The devices of the task, each the CDI name of a device of the host, VENDOR/CLASS=NAME, such as nvidia.com/gpu=0, or the path /dev/kvm. Any other path is refused. A task with /dev/kvm has each further group of the account. The root file system of a task with a device other than /dev/kvm is not read-only. When absent, the task has no device."`
	Tethers      []string          `json:"tethers,omitempty" jsonschema:"The rules of the task's tethers, one in each text: at most 64, each as CheckTethers takes it. The task then has a network that is closed by default and reaches what the tethers lead to, and nothing else. With tethers, network must be absent. When the host has no sealab-tether, a start with tethers is refused and starts nothing. An absent or empty list is no rule."`
	TetherFor    string            `json:"tether_for,omitempty" jsonschema:"What the network of the task's tethers serves, for a reader of a process list on the host: such as the task's realm and its label. The Runner gives sealab-tether at most 128 bytes of it, each that is no printable ASCII as \"?\", and decides nothing by it. A start with no tethers does not use it."`
	Serve        bool              `json:"serve,omitempty" jsonschema:"When true, the task has the directory serve of its own realm directory at /run/sealab/serve, read-write, so that it can bind a unix socket there that the host can reach. The directory serve must exist, and be no link, in the realm directory of the task; if it is not a directory, Start answers invalid_argument and starts nothing. When absent or false, the task has no such mount."`
}

// MakeInput is the body of Make. It has the members of a realm and no other:
// a realm with no task has no container, so it takes no image, no command, no
// variable, no network, no device and no mount.
type MakeInput struct {
	ID           string  `json:"id" jsonschema:"The id of the new realm: 1 to 32 lower-case letters and digits, unique on the host at any depth. A task that Start starts with the new realm's path as its scope has this id as its parent."`
	Label        *string `json:"label,omitempty" jsonschema:"A name for people, which List and Get show: at most 64 bytes, with no control character. The Runner decides nothing by it. The Linker gives the realm's name here, and keeps its own rules for a name. When absent, the realm has no label; an empty label is a label."`
	MemoryMax    uint64  `json:"memory_max,omitempty" jsonschema:"A memory limit in bytes for every task below the new realm, together, with no swap. A limit above the limit of a realm above has no effect: the lower one binds. When absent, the limit is 2 GiB (2147483648 bytes) for a realm directly below the root, as for a task, and below any other realm none of its own: the limit of a realm above binds it."`
	ProcessesMax uint64  `json:"processes_max,omitempty" jsonschema:"A limit on the number of processes and threads of every task below the new realm, together. The least value is 64. A limit above the limit of a realm above has no effect: the lower one binds. When absent, the realm has no limit of its own."`
	CPUMax       uint64  `json:"cpu_max,omitempty" jsonschema:"A bound on the CPU time of every task below the new realm, together, in thousandths of one core: 1000 is one core. The least value is 10, a hundredth of one core. A bound above the bound of a realm above has no effect: the lower one binds. When absent, the realm has no bound of its own."`
}

// LimitInput is the body of Limit.
type LimitInput struct {
	ID           string `json:"id" jsonschema:"The id of a realm with no task, directly below the caller: 1 to 32 lower-case letters and digits."`
	MemoryMax    uint64 `json:"memory_max,omitempty" jsonschema:"A memory limit in bytes for every task below the realm, together, with no swap. A limit above the limit of a realm above has no effect: the lower one binds. When absent, the limit is 2 GiB (2147483648 bytes) for a realm directly below the root, as for a task, and below any other realm none of its own: the limit of a realm above binds it."`
	ProcessesMax uint64 `json:"processes_max,omitempty" jsonschema:"A limit on the number of processes and threads of every task below the realm, together. The least value is 64. A limit above the limit of a realm above has no effect: the lower one binds. When absent, the realm has no limit of its own."`
	CPUMax       uint64 `json:"cpu_max,omitempty" jsonschema:"A bound on the CPU time of every task below the realm, together, in thousandths of one core: 1000 is one core. The least value is 10, a hundredth of one core. A bound above the bound of a realm above has no effect: the lower one binds. When absent, the realm has no bound of its own."`
}

type listOutput struct {
	Tasks []Task `json:"tasks" jsonschema:"The tasks in the scope of the call, and the realms with no task among them, sorted by id. It is empty when there are none."`
}

type idInput struct {
	ID string `json:"id" jsonschema:"The id of a task, or of a realm with no task: 1 to 32 lower-case letters and digits."`
}

type listInput struct {
	Usage bool `json:"usage,omitempty" jsonschema:"true asks for memory_bytes and cpu_usec of each task that is running and of each realm with no task. The Runner then reads them from systemd, two calls for each such entry, so a caller that does not show them leaves this out. A realm with no task gets the figures of the realm with every task and realm below it. When absent or false, no entry has them."`
}

type getInput struct {
	ID    string `json:"id" jsonschema:"The id of a task, or of a realm with no task: 1 to 32 lower-case letters and digits."`
	Usage bool   `json:"usage,omitempty" jsonschema:"true asks for memory_bytes and cpu_usec of each task that is running and of each realm with no task. The Runner then reads them from systemd, two calls for each such entry, so a caller that does not show them leaves this out. A realm with no task gets the figures of the realm with every task and realm below it. When absent or false, no entry has them."`
}

type startOutput struct {
	ID string `json:"id" jsonschema:"The id of the task or of the realm, which every later call names it by."`
}

// VersionOutput is the answer of Version.
type VersionOutput struct {
	version.Build
	Tethers bool `json:"tethers" jsonschema:"true when the Runner has a path for sealab-tether. It is the Runner's setting, and no test that a tether works."`
}

// stopOutput is the answer of Stop.
type stopOutput struct {
	Done bool `json:"done" jsonschema:"true when every task that the stop ends has ended. false when the stop is accepted and has not yet landed: it goes on, and the end of each task comes as an event of Wait, with the state stopped."`
}

// version answers Version: the build of the Runner, and whether it has a path
// for sealab-tether.
func (r *Runner) version(context.Context, struct{}) (VersionOutput, error) {
	return VersionOutput{Build: version.Current(), Tethers: r.SealabTether != ""}, nil
}

// Services returns the read service and the write service. They are two
// services so that a realm can hold one without the other.
//
// Their prose names no other service, as docs/realm-contract.md, "What a
// service does", requires. It names nothing of the backend either: the least
// processes_max and the greatest depth are sealab's rules there, and their
// reasons are in the comments of MinProcesses and MaxDepth.
func (r *Runner) Services() []service.Service {
	return []service.Service{
		{
			Name:        ReadService,
			Description: "Reads tasks, waits for them to change, and returns what they printed. It also says which build runs here. A task is one container, in a realm of its own, with no network and no device unless its start gives them. Tasks form a tree: a task that starts another is its parent. A call sees the tasks in its scope: the caller's own task and every task below it, at any depth. A task outside the scope is not found, exactly as a task that does not exist. A task stays after it ends, with its state and what it printed, until someone removes it.",
			Endpoints: []service.Endpoint{
				{
					Name:        "List",
					Description: "Lists the tasks in the scope of the call, sorted by id: the caller's own task and every task below it, and the realms with no task among them, as open. A task's parent is shown only when the parent is in the scope. The input is empty, or has usage. The answer holds at most " + strconv.Itoa(MaxListTasks) + " tasks, so that it stays below 1 MiB. Errors: internal when the tasks cannot be read, and when the scope holds more tasks than that.",
					Examples: []service.Example{{
						Input:  `{}`,
						Output: `{"tasks":[{"id":"k3v9x2ma","label":"work-a","state":"running","output_kept":1048576,"output_dropped":52428800},{"id":"p07dq4ze","parent":"k3v9x2ma","label":"sleep-c","state":"stopped","exit_code":137,"reason":"stopped","output_kept":0,"output_dropped":0},{"id":"t5n1b8wq","parent":"k3v9x2ma","state":"failed","exit_code":137,"reason":"self","output_kept":412,"output_dropped":0}]}`,
					}},
					Call: service.Typed(r.list),
				},
				{
					Name:        "Get",
					Description: "Returns one task in the scope of the call, in the form that List gives. Errors: invalid_argument when the id is not 1 to 32 lower-case letters and digits; not_found when no task in the scope has the id, which is the same answer for a task outside the scope as for an id that no task has.",
					Examples: []service.Example{{
						Input:  `{"id":"p07dq4ze"}`,
						Output: `{"id":"p07dq4ze","parent":"k3v9x2ma","label":"sleep-c","state":"exited","exit_code":0,"reason":"self","output_kept":13,"output_dropped":0}`,
					}},
					Call: service.Typed(r.get),
				},
				{
					Name: "Wait",
					Description: fmt.Sprintf("Waits for a task in the scope of the call to change, and answers once. A change is an event: a task started running, a task ended, or a task was removed. Each event gives the task's id, its parent by the rule of List, its label, and its new state: running, exited, failed, stopped or removed. The event of an end gives the exit status when the task has one, and the reason: self when the task ended by itself, stopped when a Stop or a Remove ended it, and tether when the sealab-tether that carried it was killed or failed, or the network of a task that started detached ended while the task ran. A task makes at most one event of each kind, in that order; a task that started and ended between two looks of the Runner gives only its end. An event stays readable after its task is removed. "+
						"Give the cursor of the last answer to read the events after it, or no cursor to start from now; the first call is then {} and answers at once with a cursor. "+
						"The call answers at once when events after the cursor exist, or when dropped is above 0. Otherwise it holds the call for timeout_seconds, at most %[1]d, and then answers with no event, which is not an error: call again with the cursor of that answer. A client's own timeout must be longer than timeout_seconds. The call also ends when the client goes away. "+
						"The Runner keeps the last %[2]d events of the whole host, and an answer holds at most %[3]d of them; the next call gives the rest. dropped counts the changes in the scope after the cursor that no event shows: events that the log no longer held, and changes that the Runner could not see, such as a task that someone outside sealab ended while the Runner was not watching. When dropped is above 0, read every task again with List. "+
						"A cursor is opaque, and it says nothing of tasks outside the scope: two cursors differ by chance alone. It is valid only in the scope that it came from. A cursor of the Runner before a restart gets dropped 1, no event and a fresh cursor, at once. "+
						"A kill at the memory limit ends by itself, as failed with the reason self. "+
						"Errors: invalid_argument when the cursor is not one that Wait gave in this scope, which is the answer for a cursor of another scope too, and when timeout_seconds is below 0 or above %[1]d; unavailable when the Runner has just started and does not yet watch the tasks: try again in a second.",
						MaxWaitSeconds, defaultLogSize, maxAnswerEvents),
					Examples: []service.Example{{
						Input:  `{}`,
						Output: `{"events":[],"cursor":"AdLCRUW2dXtDzao_9oOGcw2L4oeB4-66Fr0lq_TEL1W_DmZQ10GicbLvfokVi-j9k-xW3l4","dropped":0}`,
					}, {
						Input:  `{"cursor":"AdLCRUW2dXtDzao_9oOGcw2L4oeB4-66Fr0lq_TEL1W_DmZQ10GicbLvfokVi-j9k-xW3l4","timeout_seconds":60}`,
						Output: `{"events":[{"id":"p07dq4ze","parent":"k3v9x2ma","label":"sleep-c","state":"running"},{"id":"p07dq4ze","parent":"k3v9x2ma","label":"sleep-c","state":"failed","exit_code":4,"reason":"self"}],"cursor":"AdLCRUW2dXtDWLuqNKCQ-GzJFXO7S_LyglJiMJrByWXhApGedBys887KAurdQWBxx5_6rQk","dropped":0}`,
					}, {
						Input:  `{"cursor":"AdLCRUW2dXtDWLuqNKCQ-GzJFXO7S_LyglJiMJrByWXhApGedBys887KAurdQWBxx5_6rQk","timeout_seconds":60}`,
						Output: `{"events":[{"id":"p07dq4ze","parent":"k3v9x2ma","label":"sleep-c","state":"removed"}],"cursor":"AdLCRUW2dXtDv7Xa_6yF4C3taaZkILgMEPx2kNL8hJmm2dsugDkRqIPxc2jlzQekJ9ZCO2c","dropped":0}`,
					}},
					Call: service.Typed(r.wait),
				},
				{
					Name: "Output",
					Description: fmt.Sprintf("Returns what a task in the scope of the call printed on one of its two streams, or the facts of its tethers. The two streams are the bytes that the task's processes wrote to standard output and to standard error, each in the order of the writes. Standard error also holds what podman says when it cannot start the task, and, for a task that started detached, what sealab-tether says. The Runner keeps the two streams apart, and keeps no order between them. The stream tether is not one that the task writes: it holds the facts of the task's tethers, one line for each opening and each refusal, which say what the task reached. It is read as stderr is, with the end of the log, follow and lines, by the same callers, and is empty for a task that had no tether. "+
						"The body of the call is one JSON object with the member id, required; the member stream, stdout, stderr or tether, stdout when absent, and any other value, an empty string and null too, is invalid_argument; the member from, a count of bytes from the start of stdout, 0 when absent, and for stderr and tether it must be 0; the member lines, a count of lines of stderr or of tether, 0 when absent, that bounds the end of the log to that many last lines when it is above 0, and for stdout it must be 0; and the member follow, a boolean that is false when absent: {\"id\":\"p07dq4ze\"}. The answer is not JSON: on success with follow false it has status 200, Content-Type application/octet-stream and a Content-Length, and its body is the kept bytes. The kept bytes of stdout, from the byte that from names when it is given, are exactly as the task printed them: they need not be text, need not be UTF-8, and need not end with a newline. "+
						"The Runner keeps at most %[1]d bytes of stdout, the first bytes, and drops and counts the bytes after them: a result is whole, or its count of dropped bytes is above 0 and it is cut. The log of a task is what it wrote to standard error, as it wrote it, and the host keeps the last %[3]d bytes of it. The answer of stderr is the end of the log: its last bytes, at most %[1]d. When bytes of the log lie before them, the answer starts at the first line that begins among them, and a line longer than all of them shows its end. An answer of stdout has the header %[2]s: the position of the first byte of the answer, the from that the call gave, 0 when absent, and the dropped bytes lie after the answer. It and Content-Length come from one look at the file. An answer of stderr has no such header. Get and List give the bytes that the Runner keeps of stdout as output_kept and the bytes that it dropped as output_dropped, from a look of their own; none depends on from or on stream. "+
						"With from, the answer of stdout starts at that byte, counted as the header %[2]s counts, with follow and without it. A from from the limit to the size gives an empty answer, and the header gives that from. A from beyond the size of stdout is the error invalid_argument, whose message says that the output is shorter than the caller's count; a caller that has seen more bytes than the stream now holds knows that the task truncated it. A from above 0 for stderr or tether is the error invalid_argument, whose message says that from counts the bytes of stdout alone. "+
						"With follow false, Output returns the retained bytes of the requested stream at the start of the call. Once standard output reaches its limit, later writes add no bytes to its retained prefix. A task that has ended gives the same, also after a Stop, until someone removes it; a Remove removes the output with the task. "+
						"With follow true, the answer is a stream that follows the task: it has status 200, Content-Type application/octet-stream and no Content-Length, and, for stdout, the header %[2]s. Its body is the kept bytes as they are at the call, from the byte that from names, then each byte that the task prints, as it comes, and not a byte that the Runner dropped before the call or, for stdout, at or past the limit: a follow of stdout past the limit moves no byte until the task ends. For stderr, the body is the end of the log, then each byte that the log gains, until the task has ended and the log is whole; a follow that falls behind what the host keeps of the log jumps to the first byte that is kept. The stream ends when the task has ended and every byte that the file holds, up to the limit for stdout, is sent. A task that has ended gives those bytes and the stream then ends, for stderr and tether once the log is whole. The task never waits for the reader. A client that goes away ends its stream. A stream that ends with no last chunk was cut also when the Runner stops or restarts, and when the task truncated its file and the follow saw it shrink: for stdout, call again with from at the header %[2]s of the last answer of the caller plus the bytes of its body that the caller has; for stderr, call again with no from, and the answer holds the end of the log again. An exact output is promised for a task that only appends to its output: a task that truncates and writes again between two looks of the follow is not seen. "+
						"Errors, each a JSON object with a code and a message: invalid_argument when the body is not that object, the stream is not stdout, stderr or tether, from is above 0 for stderr or tether, lines is below 0 or above 0 for stdout, or the id is not 1 to 32 lower-case letters and digits; not_found when no task in the scope has the id, which is the same answer for a task outside the scope as for an id that no task has; internal when the output cannot be read.",
						r.outputs().limit, OutputDroppedHeader, LogKeep),
					Call: service.Stream(http.HandlerFunc(r.output)),
				},
				{
					Name:        "Version",
					Description: "Says which build of the program runs here, and whether it has a path for sealab-tether. The input is empty.",
					Examples: []service.Example{{
						Input:  `{}`,
						Output: `{"version":"v0.1.0","commit":"8989caff1564c6b4666563ea44671b4d95adaafe","date":"2026-12-26T19:17:46Z","modified":false,"platform":"linux/amd64","built_by":"nix","tethers":true}`,
					}},
					Call: service.Typed(r.version),
				},
				{
					Name:        "Volumes",
					Description: "Lists the volumes that the host offers, by name: each volume of podman with the label " + VolumeLabel + ", under the label's value, and the directory of the host that a volume is made of. The Runner asks podman at each call and keeps no list. A volume is the host's, and a removal of a task or of a realm leaves it. Takes no input. Errors: internal when podman's volumes cannot be listed.",
					Examples: []service.Example{{
						Input:  `{}`,
						Output: `{"volumes":["team.gocache","team.keys","team.src"],"directories":{"team.keys":"/srv/keys"}}`,
					}},
					Call: service.Typed(r.listVolumes),
				},
			},
		},
		{
			Name:        WriteService,
			Description: "Starts, stops and removes tasks, makes realms with no task, and makes and removes the volumes that the host offers, in the root's scope, and the volumes that a realm owns, in the realm's scope. A task is one container, made from an image that the host already holds, in a realm of its own, with no network and no device unless its start gives them. A call acts on its scope: the caller's own task and every task below it. Start places the new task directly below the caller, Make places a realm with no task there, Limit sets the limits of a realm with no task that exists, Stop ends a task and every task below it and leaves them readable, and Remove clears a task that has ended, or a realm with no task, with everything below it. A limit on a realm binds every task below it.",
			Endpoints: []service.Endpoint{
				{
					Name:        "Start",
					Description: fmt.Sprintf("Starts a task directly below the caller and returns its id. The task sees its realm directory at /run/sealab, read-only, and with serve, the directory serve of its own realm directory at /run/sealab/serve, read-write, and each volume of volumes at its path, and no other host path but the certificates below. When the Runner mounts the image sealab, the task has it too, read-only, at /run/sealab-bin, and the proxy there starts the command of the task. A task with a network or with tethers has the host's bundle of certificate authorities, read-only, at %[6]s, unless the Runner gives none or the host has no such file at the start. The root file system of a task with no device, or with /dev/kvm alone, is read-only: it can write only below /tmp, /var/tmp and /dev/shm, each a tmpfs whose bytes count against memory_max, with serve below /run/sealab/serve, and, when it runs as root, in /run and /dev. A task with another device writes wherever its user may, on the host's disk outside those, and no limit counts it. It holds no capability and gains none. No health check of its image runs, and a start makes no directory in the realm directory or in a read-only volume for what its image holds; it does not check a WORKDIR of the image that passes a link in a volume that the task writes. The task is starting from the moment that the call accepts it; the call returns then, and does not wait for the container to run or to end. A task with a network is starting until the host has a default route, and it fails when none comes in the time that the host gives a start. With tethers in place of network, the task has a network that reaches what the tethers lead to and nothing else; it waits for no route. When that network cannot start, such as when another program holds a port of an \"in\" rule, the task fails and its log says why, and when it ends while the task runs, the task fails for the reason tether, with no exit status, and its log says so. sealab's rules: a task is at most %[1]d levels below the root, and processes_max is at least %[2]d. Errors: invalid_argument for an id, an image, a network, a device, a variable name, a label or a limit that is not allowed, for a processes_max below %[2]d, for a task deeper than %[1]d levels, when the realm directory of the id does not exist or is not a directory, and for serve when the directory serve of the realm directory of the id is no directory or a link; invalid_argument for an image with a link on the path of a mount of the task or of its working directory, and for an image of no layer; when the Runner mounts the image sealab, invalid_argument for a start with no args of an image that names no command, for an image that runs as root with a malformed label devcontainer.metadata, and for a task with no workdir whose image has a WORKDIR below /run/sealab-bin, and for an image that the host does not have, and unavailable when podman gives no config of the image; for a task with no workdir whose image has a WORKDIR that is no absolute, clean path of at most 1024 bytes without a control character, or one below its realm directory or a read-only volume that is no directory there; invalid_argument for a task that has the host's certificates and no workdir, whose image has a WORKDIR below /run/sealab-certs; internal when the host does not say whether it has its certificates; invalid_argument for tethers beside a network, for more than %[4]d rules of tethers, or for a text that is no rule by its form; unavailable for tethers on a host that has no sealab-tether; unavailable when the host has no sealab-tether that it can run, and internal when it does not say whether it has one; invalid_argument for a volume that is not at /vol/NAME or whose source is not one, and for a part that is no path of the form or no directory in its volume, and for more than %[3]d volumes with a part; unavailable when a volume of volumes is not on the host, and when the directory of the host that it is made of is not there or has a link on its path; internal when podman's volumes cannot be listed, and when podman does not answer whether a directory is there or what the image holds; not_found when the caller is not live: its own task is not starting or running, or a task above it is not, or it is a realm with no task that is being removed, and also while a Stop or a Remove of it or of a realm above it is in progress; already_exists when a task or a realm with the id exists anywhere on the host, also a task that has ended and that no one has removed, and when the output of an earlier task with the id is not yet removed. A part that is no directory of its volume when the start opens it fails the task at its start with status 3 and one line in its log that names /vol/NAME. A start with /dev/kvm fails the task with status %[5]d and one line in its log when the host has no such device, or when the user manager of the account cannot read and write it.", MaxDepth, MinProcesses, MaxParts, MaxRules, deviceRefusedStatus, CAPath),
					Examples: []service.Example{{
						Input:  `{"id":"p07dq4ze","image":"localhost/client:dev","args":["sh","-c","sleep 300"],"env":{"MODE":"demo"},"label":"sleep-c"}`,
						Output: `{"id":"p07dq4ze"}`,
					}, {
						Input:  `{"id":"k3v9x2ma","image":"localhost/builder:dev","label":"work-a","memory_max":268435456,"processes_max":256}`,
						Output: `{"id":"k3v9x2ma"}`,
					}},
					Call: service.Typed(r.startTask),
				},
				{
					Name:        "StartForeground",
					Description: fmt.Sprintf("Starts a task as Start does, and answers with frames of the task's standard output and standard error as the task writes them, while the body gives the task's standard input. Its body and its answer overlap, and the Linker alone calls it. The body is one JSON object on its first line, the input of Start, up to the first newline or the end of the body: {\"id\":\"p07dq4ze\",\"image\":\"localhost/client:dev\",\"args\":[\"tar\",\"c\",\"/vol/src\"]}. Each byte of the body after that line is sent to the task's standard input, with no bound, and the end of the body is the end of the input. A body that breaks cuts the answer. The task is the same as one that Start starts, with the same checks, and differs in its three standard streams, which are pipes, and in how the host holds it: when its network ends while it runs, it fails with status 137. The answer is not JSON: on success it has status 200 and Content-Type application/octet-stream, no Content-Length, and it begins at once, before the task prints. Its body is frames. A frame is one byte for the kind, four bytes for the length of the payload with the high byte first, and the payload, at most 1048576 bytes. The kinds are 0, alive, with no payload; 1, output, the bytes that the task wrote to standard output; and 2, log, the bytes that the task wrote to standard error. The bytes of each kind are in the order that the task wrote them, and all frames have one order. The Runner writes an alive frame when it wrote no frame for one minute. The answer ends in order when the task has ended and every byte that it wrote is sent, with an empty output frame and an empty log frame, and no status: the caller reads the task's state with Get. The Runner keeps the output as for Start, so Get and List show output_kept and output_dropped for it. The log goes to its file too: the Runner writes each part to the task's logger before it sends the part's frame. A caller that goes away ends the answer and closes the pipes, so the task's next write fails; the Runner stops the task when the answer ends before the task does, unless the Runner is closing or the task closed its standard output and its standard error. The answer is cut, with no last chunk, when the Runner stops or restarts, when it cannot send a byte, and when the body breaks. Errors, each a JSON object with a code and a message, and only before the answer begins: the errors of Start, and invalid_argument when the first line is not that object or when it has serve. Start's limits apply: a task is at most %[1]d levels below the root, and processes_max is at least %[2]d.", MaxDepth, MinProcesses),
					Call:        service.Duplex(http.HandlerFunc(r.startForeground)),
				},
				{
					Name:        "Make",
					Description: fmt.Sprintf("Makes a realm with no task directly below the caller and returns its id: a realm with its label and its limits, and no container. A Start whose scope is the new realm places a task in it, and the realm's limits bind every task in it together. The realm has no end of its own: List and Get show it as open until a Remove of it or of a realm above it, which ends every task in it and clears them. Errors: invalid_argument for an id, a label or a limit that is not allowed, for a processes_max below %[2]d, and for a realm deeper than %[1]d levels; not_found when the caller is not live, as for Start; already_exists when a task or a realm with the id exists anywhere on the host.", MaxDepth, MinProcesses),
					Examples: []service.Example{{
						Input:  `{"id":"h2n6c4vr","label":"team-work","memory_max":4294967296,"processes_max":512}`,
						Output: `{"id":"h2n6c4vr"}`,
					}},
					Call: service.Typed(r.make),
				},
				{
					Name:        "Limit",
					Description: fmt.Sprintf("Sets the three limits of a realm with no task that exists directly below the caller, also while a task runs in it: each limit that the call does not give is no limit of its own, as for Make, and a Make of the realm with the same limits that the call gives answers as one that made it. Errors: invalid_argument for a limit that is not allowed, and for a processes_max below %d; not_found when no realm with no task has the id directly below the caller, when the id is a task, when the realm is not live, when a Stop or a Remove of the realm is in progress, and when the caller is not live.", MinProcesses),
					Examples: []service.Example{{
						Input:  `{"id":"h2n6c4vr","memory_max":4294967296,"cpu_max":2000}`,
						Output: `{}`,
					}},
					Call: service.Typed(r.limit),
				},
				{
					Name:        "Stop",
					Description: fmt.Sprintf("Ends a task in the scope of the call, and every task below it, that is starting or running, all at once, and waits for them to end. Each such task ends as stopped, with the reason stopped, and stays with what it printed until Remove clears it. Nothing starts below a stopped task. A task that had ended keeps its own end, and the tasks below it that still run end as stopped. A Stop of a realm with no task ends every task in it, and the realm stays open. done is true when every end has landed. When an end does not land within %d seconds, done is false: the stop is accepted and goes on, and the end of each task comes as an event of Wait. Errors: invalid_argument when the id is not 1 to 32 lower-case letters and digits; not_found when no task or realm with no task in the scope has the id; internal when the stop cannot be asked for, and nothing is stopped.", int(stopAnswerWait/time.Second)),
					Examples: []service.Example{{
						Input:  `{"id":"k3v9x2ma"}`,
						Output: `{"done":true}`,
					}, {
						Input:  `{"id":"p07dq4ze"}`,
						Output: `{"done":false}`,
					}},
					Call: service.Typed(r.stop),
				},
				{
					Name:        "Remove",
					Description: "Clears a task in the scope of the call that has ended, or a realm with no task, with every task and realm below it and what each printed, and waits until they are gone. A task below it that still runs is ended first, and its end is stopped. Each task that it clears makes the event removed. Once every task below has ended, it removes each stopped container of a task that names a volume that a realm that it clears owns, and then each such volume, also of a realm that systemd no longer holds. Errors: internal when podman does not list the containers that name a volume, does not remove a stopped container of a task that names it, or does not remove a volume: a Remove again tries again; invalid_argument when the id is not 1 to 32 lower-case letters and digits, and when the task is starting or running: stop it first; not_found when no task or realm with no task in the scope has the id.",
					Examples: []service.Example{{
						Input:  `{"id":"k3v9x2ma"}`,
						Output: `{}`,
					}},
					Call: service.Typed(r.remove),
				},
				{
					Name:        "MakeVolume",
					Description: "Makes a volume that the host offers under the name: a volume of podman with the label " + VolumeLabel + ", whose value is the name, and whose podman name is the base name, then -vol-, then the name with each dot written as a dash. The volume has no owner until the first task that mounts it. With directory, its files are those of that directory of the host, which podman mounts with the options type=none and o=bind, and no mount changes an owner. In the scope of a realm, it makes a volume that the realm owns instead: a volume of podman with the label " + RealmLabel + ", whose value is the realm's path, and no label " + VolumeLabel + ", and whose podman name is the base name, then -rvol-, then the realm's id, then a dash, then the name with each dot written as a dash. Volumes does not list it. Errors: invalid_argument when the name is not a service name, when the directory is no directory of the form that the member gives, and when a call in the scope of a realm gives one; already_exists when the host offers a volume under the name, or in a realm's scope when the realm owns one; internal when podman's volumes cannot be listed, and when podman does not answer whether the directory is there or that it made the volume.",
					Examples: []service.Example{{
						Input:  `{"name":"main.src"}`,
						Output: `{}`,
					}, {
						Input:  `{"name":"main.keys","directory":"/srv/keys"}`,
						Output: `{}`,
					}},
					Call: service.Typed(r.makeScopeVolume),
				},
				{
					Name:        "RemoveVolume",
					Description: "Removes the volume that the host offers under the name, by the name that podman gives it, also when a unit or a person made it. A directory of the host that the volume is made of stays, with its files. It does not ask whether a realm holds the volume. In the scope of a realm, it removes the volume that the realm owns under the name, and no other. Before it removes the volume, it removes each stopped container of the Runner's names, the base name then -task- and the id, that names the volume; a running container, and a container of another name, stay, and podman then refuses the removal. Errors: invalid_argument when the name is not a service name; not_found when the host offers no volume under the name, or in a realm's scope when the realm owns none; internal when podman's volumes, or the containers that name the volume, cannot be listed, when podman does not answer that it removed each stopped container that it was asked to remove, and when podman does not answer that it removed the volume.",
					Examples: []service.Example{{
						Input:  `{"name":"main.src"}`,
						Output: `{}`,
					}},
					Call: service.Typed(r.removeScopeVolume),
				},
				{
					Name:        "CheckTethers",
					Description: "Checks that each text is one rule of a tether: it answers nothing when each one is. It starts no task. Errors: invalid_argument when a text is no rule, with the reason, and for more than " + strconv.Itoa(MaxRules) + " texts; unavailable when the host has no sealab-tether; internal when the texts cannot be checked.",
					Examples: []service.Example{{
						Input:  `{"tethers":["out tls to api.example.com:443"]}`,
						Output: `{}`,
					}},
					Call: service.Typed(r.checkTethers),
				},
			},
		},
	}
}

// names are the names on the host of one Runner's slices, units and
// containers. They are all made from one base, here "sealab":
//
//	sealab.slice                 the slice above every realm
//	sealab-realm.slice           its child, which holds every realm
//	sealab-realm-a-b.slice       the slice of the realm /a/b
//	sealab-realm-a-b.service     the unit of the task of /a/b
//	sealab-task-b                the container of the task b
//	sealab-log-b.service         the logger of the task b, when it has one
//	sealab-tether-b.service      the unit of the network of the task b
//	sealab-tetherlog-b.service   the logger of that network's facts
//
// A Runner lists, watches and clears every unit and container of its own
// names as its own, and takes no other. The methods of names are the only
// code that makes or reads such a name.
//
// The base is lower-case letters and digits, with no dash. systemd reads each
// dash in a slice's name as one level: with a dash in the base, the top slice
// would be below a slice that no Runner makes and no Runner stops. No unit of
// the installed components starts with sealab-realm-, so that a pattern for
// realms matches none of theirs.
type names struct {
	// base is empty for the installed Runner, whose base is installedBase.
	base string
}

const installedBase = "sealab"

func (n names) baseName() string {
	return cmp.Or(n.base, installedBase)
}

// top returns the slice above every realm. Its child is realmsSlice, by
// systemd's rule for the names of slices.
func (n names) top() string { return n.baseName() + sliceSuffix }

// realmsSlice returns the slice that holds every realm.
func (n names) realmsSlice() string { return n.realmPrefix() + sliceSuffix }

// realmPrefix starts the name of every realm's slice and unit.
func (n names) realmPrefix() string { return n.baseName() + "-realm" }

// offeredVolume returns the name of the volume that the host offers under
// the name, at the root. Each dot is a dash, and the name holds no dash, so
// no two names give one. It never starts with -rvol-.
func (n names) offeredVolume(name string) string {
	return n.baseName() + "-vol-" + strings.ReplaceAll(name, ".", "-")
}

// realmVolume returns the name of the volume name that the realm id owns: the
// base, then -rvol-, then the id, then - and the name with each dot written
// as a dash. An id holds lower-case letters and digits alone, and a service
// name holds no dash, so no two pairs give one name. No other name starts
// with -rvol-: offeredVolume starts with -vol-.
func (n names) realmVolume(id, name string) string {
	return n.baseName() + "-rvol-" + id + "-" + strings.ReplaceAll(name, ".", "-")
}

// logger returns the name of the unit of the task id's logger. It starts with
// the base and "-log-", and never with realmPrefix, so that owns, parseUnit,
// patterns and ofID take it for no realm's unit. It is in the slice of the
// task's realm, so a stop of that slice stops it, after the task's unit.
func (n names) logger(id string) string { return n.baseName() + "-log-" + id + serviceSuffix }

// tether returns the name of the unit that holds the task id's network, and
// tetherLogger that of the logger of what it prints on standard output. Like
// logger's, neither starts with realmPrefix.
func (n names) tether(id string) string { return n.baseName() + "-tether-" + id + serviceSuffix }

func (n names) tetherLogger(id string) string {
	return n.baseName() + "-tetherlog-" + id + serviceSuffix
}

// once returns a new name for a unit that does one job and ends. Its part job
// keeps it apart from the pattern of each realm and the name of each logger.
func (n names) once(job string) string {
	return n.baseName() + "-" + job + "-" + strings.ToLower(rand.Text()) + serviceSuffix
}

// container returns the name of the container of the task id.
func (n names) container(id string) string { return n.baseName() + "-task-" + id }

// A realm's names share one stem, the realm path under realmPrefix: the realm
// /a/b has the slice sealab-realm-a-b.slice and the unit
// sealab-realm-a-b.service. systemd reads each dash in a slice's name as one
// level, so the slice of /a/b is inside the slice of /a. An id has no dash,
// so the stem of a realm is never the start of a sibling's stem followed by
// a dash: a pattern stem-* matches the realm's subtree and nothing else.
//
// The unit of a task keeps the stem of its realm, as
// docs/epochs/2026-11-20-burial.md, "The id and the path", rules: one listing
// by the stem gives a subtree exactly. The word "task" names the container and
// the descriptions.

// stem returns the name stem of the realm at p, which is not the root.
func (n names) stem(p service.RealmPath) string {
	return n.realmPrefix() + "-" + strings.Join(p.Parts(), "-")
}

// patterns returns the glob patterns that match every unit of the realms in
// scope: the scope's own slice and unit, and every unit below it.
func (n names) patterns(scope service.RealmPath) []string {
	if scope.IsRoot() {
		return []string{n.realmPrefix() + "-*"}
	}
	s := n.stem(scope)
	return []string{s + sliceSuffix, s + serviceSuffix, s + "-*"}
}

// ofID returns the glob patterns that match the slice and the unit of the
// realm id at any depth. An id has no dash, so they match the realms of
// exactly this id.
func (n names) ofID(id string) []string {
	s := n.realmPrefix() + "-" + id
	t := n.realmPrefix() + "-*-" + id
	return []string{s + sliceSuffix, s + serviceSuffix, t + sliceSuffix, t + serviceSuffix}
}

// owns reports whether unit may be a unit of one of the Runner's realms. A
// Watcher drops every change of a unit that it does not own.
func (n names) owns(unit string) bool {
	return strings.HasPrefix(unit, n.realmPrefix()+"-")
}

// parseUnit reads the realm path and the kind of a unit name, the reverse of
// stem. It reports false for a name of another form.
func (n names) parseUnit(name string) (p service.RealmPath, slice bool, ok bool) {
	rest, ok := strings.CutPrefix(name, n.realmPrefix()+"-")
	if !ok {
		return service.RealmPath{}, false, false
	}
	if r, ok := strings.CutSuffix(rest, sliceSuffix); ok {
		rest, slice = r, true
	} else if r, ok := strings.CutSuffix(rest, serviceSuffix); ok {
		rest = r
	} else {
		return service.RealmPath{}, false, false
	}
	p, err := service.ParseRealmPath("/" + strings.ReplaceAll(rest, "-", "/"))
	if err != nil {
		return service.RealmPath{}, false, false
	}
	return p, slice, true
}

// The description of a realm's slice and unit holds its label. It tells "no
// label" from an empty label: "sealab task" has none, and `sealab task ""` has
// the empty one.
//
// The slice of a realm with no task has its own prefix. systemd holds no other
// mark of such a realm, and the Runner keeps none: a slice with no unit is
// otherwise the slice of a task that exited with status 0, whose unit systemd
// has unloaded, or of a task that a Start is making. A label cannot forge the
// mark, because it is quoted after a space.
//
// Every other description is of a form that this Runner does not make, such
// as "sealab realm" of an earlier Runner, whose tasks were "runs". Such a realm
// is foreign: no answer shows it. Do not read the old forms as tasks: an
// earlier Runner's units carry its own stop commands and names, and its
// realms have records of an earlier Linker.
const (
	taskPrefix   = "sealab task"
	noTaskPrefix = "sealab realm with no task"
)

// The kinds of a description.
const (
	foreignKind = iota
	taskKind
	noTaskKind
)

func description(label *string) string { return describe(taskPrefix, label) }

func noTaskDescription(label *string) string { return describe(noTaskPrefix, label) }

func describe(prefix string, label *string) string {
	if label == nil {
		return prefix
	}
	return prefix + " " + strconv.Quote(*label)
}

// parseDescription returns the label of a description and its kind.
func parseDescription(desc string) (label *string, kind int) {
	for _, k := range []struct {
		prefix string
		kind   int
	}{{noTaskPrefix, noTaskKind}, {taskPrefix, taskKind}} {
		if desc == k.prefix {
			return nil, k.kind
		}
		q, ok := strings.CutPrefix(desc, k.prefix+" ")
		if !ok {
			continue
		}
		l, err := strconv.Unquote(q)
		if err != nil {
			return nil, foreignKind
		}
		return &l, k.kind
	}
	return nil, foreignKind
}

// realm is what systemd holds of one realm: its slice, its task's unit, or
// both. A task that exits with status 0 is unloaded at once, and its slice
// stays until a Remove. A realm with no task has its slice alone, which
// noTaskPrefix marks.
type realm struct {
	path    service.RealmPath
	slice   *Unit
	service *Unit
	// starting says that a Start of this Runner made the realm's slice and
	// had not made its unit when the units were listed; see
	// events.startingLocked.
	starting bool
}

// realms lists the realms in scope, by id, with one listing.
func (r *Runner) realms(ctx context.Context, scope service.RealmPath) (map[string]*realm, error) {
	e := r.ev()
	since := e.enter()
	defer e.leave()
	units, err := r.Manager.List(ctx, r.names.patterns(scope)...)
	if err != nil {
		return nil, err
	}
	byID := realmsIn(r.names, units, scope)
	e.mu.Lock()
	for _, rm := range byID {
		rm.starting = rm.service == nil && e.startingLocked(rm.path, since)
	}
	e.mu.Unlock()
	return byID, nil
}

// realmsIn groups the listed units of the realms in scope, by id, and leaves
// out every foreign realm.
func realmsIn(n names, units []Unit, scope service.RealmPath) map[string]*realm {
	byID := allRealmsIn(n, units, scope)
	for id, rm := range byID {
		if rm.foreign() {
			delete(byID, id)
		}
	}
	return byID
}

// allRealmsIn groups the listed units of the realms in scope, by id, the
// foreign ones too.
func allRealmsIn(n names, units []Unit, scope service.RealmPath) map[string]*realm {
	byID := map[string]*realm{}
	for _, u := range units {
		p, isSlice, ok := n.parseUnit(u.Name)
		// The patterns are exact, and this check costs nothing: a unit
		// outside the scope never reaches an answer.
		if !ok || !scope.Contains(p) || p.IsRoot() {
			continue
		}
		rm := byID[p.Last()]
		if rm == nil {
			rm = &realm{path: p}
			byID[p.Last()] = rm
		} else if rm.path != p {
			// Two realms of one id: an id is unique on the host, and Start
			// refuses a second. Keep the first that systemd listed.
			continue
		}
		if isSlice {
			rm.slice = &u
		} else {
			rm.service = &u
		}
	}
	return byID
}

// kind returns the kind of the realm by its slice, or by its unit when the
// listing holds no slice.
func (rm *realm) kind() int {
	if rm.slice != nil {
		_, k := parseDescription(rm.slice.Description)
		return k
	}
	if rm.service != nil {
		_, k := parseDescription(rm.service.Description)
		return k
	}
	return foreignKind
}

// noTask reports whether the realm is a realm with no task, by its slice.
func (rm *realm) noTask() bool { return rm.slice != nil && rm.kind() == noTaskKind }

// foreign reports whether the realm is of a form that this Runner does not
// make: its slice's or its unit's description is not one of this Runner's, or
// a realm with no task has a unit.
func (rm *realm) foreign() bool {
	if rm.kind() == foreignKind {
		return true
	}
	if rm.service == nil {
		return false
	}
	_, k := parseDescription(rm.service.Description)
	return k != taskKind || rm.noTask()
}

// task turns a realm into a task as a caller in scope sees it, from what
// systemd holds alone. A realm with no task is open, whatever else systemd
// lists below its name. An end that this gives is not yet decided: shown and
// the event log decide it once, and may make it stopped.
func (rm *realm) task(scope service.RealmPath) Task {
	task := Task{ID: rm.path.Last(), State: StateExited}
	if parent, ok := rm.path.Parent(); ok && !parent.IsRoot() && scope.Contains(parent) {
		task.Parent = parent.Last()
	}
	if rm.slice != nil {
		task.Label, _ = parseDescription(rm.slice.Description)
	} else if rm.service != nil {
		task.Label, _ = parseDescription(rm.service.Description)
	}
	switch {
	case rm.noTask():
		task.State = StateOpen
	case rm.service != nil:
		task.State, task.ExitCode = state(*rm.service)
	case rm.starting:
		task.State = StateStarting
	default:
		// systemd unloads a unit that ends with status 0, and only that
		// one: a unit that fails stays until a Remove resets it.
		task.ExitCode = exitZero()
	}
	return task
}

func exitZero() *int {
	n := 0
	return &n
}

// state maps a task's unit to the state of the task.
func state(u Unit) (string, *int) {
	switch u.Active {
	case "activating":
		return StateStarting, nil
	case "failed":
		return StateFailed, u.ExitCode
	case "inactive":
		if u.Job == "start" {
			return StateStarting, nil
		}
		return StateExited, exitZero()
	}
	// "active", and "deactivating" and "reloading", in which the container
	// still exists.
	return StateRunning, nil
}

// live reports whether the task's unit is starting or running, and neither it
// nor its slice is being stopped. A realm with no task is live while its slice
// is active or starting and not being stopped, as the root's is. A slice is
// starting while it is inactive with a start job: StartSlice returns once
// systemd has queued the job, so a Start right after a Make can find it so.
func (rm *realm) live() bool {
	if rm.foreign() || rm.slice == nil || rm.slice.Job == "stop" {
		return false
	}
	if rm.slice.Active != "active" && !(rm.slice.Active == "inactive" && rm.slice.Job == "start") {
		return false
	}
	if rm.noTask() {
		return rm.service == nil
	}
	if rm.service == nil || rm.service.Job == "stop" {
		return false
	}
	switch rm.service.Active {
	case "activating", "active", "reloading":
		return true
	case "inactive":
		return rm.service.Job == "start"
	}
	return false
}

// stoppedByHand reports whether rm is a realm with no task whose slice is
// loaded and inactive with no job: someone other than the Runner stopped it,
// as "systemctl --user stop" of the slices does, also at a shutdown. The
// Runner stops a realm's slice only in a Remove, under stopping, and that
// unloads it. A unit below that failed keeps the slice loaded, and the
// Runner then lists the realm as open.
//
// The start of a slice below it starts it again, and the realms above it, with
// the limits that each was made with: systemd starts the slice above a slice
// that starts, and keeps the limits of a transient slice while it is loaded.
// A realm whose slice is gone is not this: it is not listed, and the Linker
// makes it again.
func (rm *realm) stoppedByHand() bool {
	return !rm.foreign() && rm.noTask() && rm.service == nil && rm.slice.Active == "inactive" && rm.slice.Job == ""
}

func (r *Runner) list(ctx context.Context, in listInput) (listOutput, error) {
	scope, err := service.Scope(ctx)
	if err != nil {
		return listOutput{}, err
	}
	byID, err := r.realms(ctx, scope)
	if err != nil {
		return listOutput{}, err
	}
	if len(byID) > MaxListTasks {
		return listOutput{}, service.Errorf(service.Internal, "the scope holds %d tasks, and List answers at most %d", len(byID), MaxListTasks)
	}
	tasks := []Task{}
	var running []*realm
	for _, rm := range byID {
		task, err := r.shown(rm, scope)
		if err != nil {
			return listOutput{}, err
		}
		if in.Usage && (task.State == StateRunning || task.State == StateOpen) {
			running = append(running, rm)
		}
		tasks = append(tasks, task)
	}
	r.addUsage(ctx, tasks, running)
	slices.SortFunc(tasks, func(a, b Task) int { return strings.Compare(a.ID, b.ID) })
	return listOutput{tasks}, nil
}

// errNoTask is the one answer for an id that no task in the scope has. It does
// not name the id, so that it is the same for every id, in the scope or not.
var errNoTask = service.Errorf(service.NotFound, "no task in the scope of the call has that id")

func (r *Runner) get(ctx context.Context, in getInput) (Task, error) {
	scope, err := service.Scope(ctx)
	if err != nil {
		return Task{}, err
	}
	if !service.ValidID(in.ID) {
		return Task{}, service.Errorf(service.InvalidArgument, "%q is not a task id", in.ID)
	}
	byID, err := r.realms(ctx, scope)
	if err != nil {
		return Task{}, err
	}
	rm, ok := byID[in.ID]
	if !ok {
		return Task{}, errNoTask
	}
	task, err := r.shown(rm, scope)
	if err != nil || !in.Usage || task.State != StateRunning && task.State != StateOpen {
		return task, err
	}
	tasks := []Task{task}
	r.addUsage(ctx, tasks, []*realm{rm})
	return tasks[0], nil
}

// shown returns the task of rm as an answer of List or Get shows it: with the
// counts of its output, and the state, the status and the reason of its end,
// which the event log decides once for each task, so that an event and Get
// give the same.
func (r *Runner) shown(rm *realm, scope service.RealmPath) (Task, error) {
	task := rm.task(scope)
	if task.State == StateOpen {
		// No task, so no output and no end.
		return task, nil
	}
	kept, dropped, err := r.outputs().counts(task.ID)
	if err != nil {
		r.log().Warn("the output of a task cannot be read", slog.String("task", task.ID), slog.Any("error", err))
		return Task{}, service.Errorf(service.Internal, "the output of the task %s cannot be read", task.ID)
	}
	task.OutputKept, task.OutputDropped = kept, dropped
	if Ended(task.State) {
		task.State, task.ExitCode, task.Reason = r.ev().end(rm.path, task.State, task.ExitCode)
	}
	return task, nil
}

// startTask is Start: a task whose standard output the Runner keeps and whose
// standard error goes to its log.
func (r *Runner) startTask(ctx context.Context, in StartInput) (startOutput, error) {
	out, _, _, err := r.start(ctx, in, nil, nil, nil)
	return out, err
}

// start starts the task in. A task with no stdin, stdout and stderr, of a
// Runner with an output directory, is one unit, whose monitor writes both of its
// files (seat.go). Every other task has a logger, which start starts before it:
// the unit that writes the task's standard error to its log. A stdin, a stdout or a stderr that is
// not nil is the unit's end of a pipe, which is the task's standard stream in
// place of its file; the caller closes it after start returns. The unit then
// writes nothing to the file of the standard output. A stdout makes start
// return the open file, which the caller appends the task's output to and
// closes; it is nil when the Runner has no output directory. Without a stderr, the task's standard error
// is the logger's pipe, and start closes the Runner's end of it. With one,
// start returns the end of writing of the logger's pipe, which the caller
// writes the log to and closes.
func (r *Runner) start(ctx context.Context, in StartInput, stdin, stdout, stderr *os.File) (startOutput, *os.File, *os.File, error) {
	scope, err := service.Scope(ctx)
	if err != nil {
		return startOutput{}, nil, nil, err
	}
	p, err := r.checkStart(scope, in.ID, in.Label, in.ProcessesMax, in.CPUMax)
	if err != nil {
		return startOutput{}, nil, nil, err
	}
	// Directly below the root the default limit holds, as for Make. Below
	// a realm, a task that names none has no limit of its own: the realm's
	// binds it, and every realm and task directly below the root has one.
	if scope.IsRoot() {
		in.MemoryMax = MemoryLimit(in.MemoryMax)
	}
	argv, err := r.podmanArgs(in)
	if err != nil {
		return startOutput{}, nil, nil, err
	}
	// A detached task is one unit, with sealab-tether as podman's monitor, and
	// it has a pidfile; see seat.go.
	pidfile := ""
	if p, ok := r.outputs().path(in.ID); ok && stdin == nil && stdout == nil && stderr == nil {
		pidfile = p + pidSuffix
	}
	// No task starts without the profile.
	if err := r.writeSeccomp(); err != nil {
		if r.Log != nil {
			r.Log.Error("the seccomp profile cannot be written, so no task starts", slog.String("path", r.seccompPath()), slog.Any("error", err))
		}
		return startOutput{}, nil, nil, service.Errorf(service.Internal, "the task does not start: the Runner cannot write its seccomp profile")
	}
	// podman is asked before the lock, because an ask starts a unit.
	mounts, parts, dirs, err := r.volumeArgs(ctx, scope, in.Volumes)
	if err != nil {
		return startOutput{}, nil, nil, err
	}
	if err := r.checkWorkdir(ctx, in.Workdir, dirs); err != nil {
		return startOutput{}, nil, nil, err
	}
	certs := false
	if r.CAFile != "" && (in.Network != "" || len(in.Tethers) > 0) {
		if certs, err = r.hasCAFile(ctx); err != nil {
			r.log().Error("the host did not say whether it has the bundle of certificate authorities", slog.String("path", r.CAFile), slog.Any("error", err))
			return startOutput{}, nil, nil, service.Errorf(service.Internal, "the host did not say whether it has its bundle of certificate authorities")
		}
	}
	if certs {
		mounts = append(mounts, "--volume="+r.CAFile+":"+CAPath+":ro")
	}
	image, err := r.checkImage(ctx, in, dirs, certs)
	if err != nil {
		return startOutput{}, nil, nil, err
	}
	if pidfile != "" {
		if err := r.checkSeat(ctx); err != nil {
			return startOutput{}, nil, nil, err
		}
	}
	if r.SealabImage != "" {
		if argv, err = r.withSealab(in, image); err != nil {
			return startOutput{}, nil, nil, err
		}
	}
	if pidfile != "" {
		argv = leavesPid(argv, pidfile)
	}
	argv = slices.Insert(argv, slices.Index(argv, "--"), mounts...)
	switch {
	case len(parts) > 0:
		// argv is podman's path, "run" and the arguments of the run.
		script := []string{r.Podman, "unshare", "/bin/sh", "-c", partsScript, "sh"}
		if pidfile != "" {
			script = []string{r.Podman, "unshare", "/bin/sh", "-c", seatPartsScript, "sh", r.SealabTether}
		}
		argv = slices.Concat(script, []string{r.Podman, strconv.Itoa(len(parts) / 2)}, parts, argv[2:])
	case pidfile != "":
		argv = slices.Insert(argv, 1, "--conmon", r.SealabTether)
	}
	if pidfile != "" {
		argv = giveNotifySocket(argv)
	}
	if in.Network != "" {
		argv = waitForRoute(argv)
	}
	if keepsGroups(in.Devices) {
		argv = checkDevice(kvmDevice, argv)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.admit(ctx, scope, in.ID); err != nil {
		return startOutput{}, nil, nil, err
	}
	if err := r.checkRealmDir(in.ID); err != nil {
		return startOutput{}, nil, nil, err
	}
	if in.Serve {
		if err := r.checkServeDir(in.ID); err != nil {
			return startOutput{}, nil, nil, err
		}
	}
	// No unit has the id. The task's unit appends to its new file.
	o := r.outputs()
	output, err := o.create(in.ID)
	if errors.Is(err, errLeftOver) {
		return startOutput{}, nil, nil, service.Errorf(service.AlreadyExists, "the output of an earlier task %s is not yet removed", in.ID)
	}
	if err != nil {
		return startOutput{}, nil, nil, fmt.Errorf("the output of %s cannot be made: %w", in.ID, err)
	}
	started := false
	defer func() {
		if !started {
			o.remove(in.ID)
		}
	}()
	// The unit's standard output is the pipe, so the file stays empty, and
	// the caller writes to it what the pipe gives.
	var kept *os.File
	if stdout != nil && output != "" {
		kept, err = os.OpenFile(output, os.O_WRONLY|os.O_APPEND|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return startOutput{}, nil, nil, fmt.Errorf("the output of %s cannot be opened: %w", in.ID, err)
		}
		defer func() {
			if !started {
				kept.Close()
			}
		}()
	}
	// sealab-tether makes the network's file in the directory, and does not make the
	// directory.
	if len(in.Tethers) > 0 {
		if err := os.MkdirAll(r.tethersDir(), 0o700); err != nil {
			return startOutput{}, nil, nil, fmt.Errorf("the directory of the tethers cannot be made: %w", err)
		}
	}
	if err := r.ensureTop(ctx); err != nil {
		return startOutput{}, nil, nil, err
	}
	// From here until its unit exists, the task is starting: a reader that
	// finds its slice with no unit reads it so, and not as exited. See
	// events.startingLocked.
	e := r.ev()
	e.begin(p)
	slice := r.names.stem(p) + sliceSuffix
	switch err := r.Manager.StartSlice(ctx, slice, Slice{
		Description: description(in.Label),
		MemoryMax:   in.MemoryMax,
		TasksMax:    in.ProcessesMax,
	}); {
	case errors.Is(err, ErrExists):
		e.settle(p)
		return startOutput{}, nil, nil, service.Errorf(service.AlreadyExists, "a task %s exists", in.ID)
	case err != nil:
		e.settle(p)
		return startOutput{}, nil, nil, err
	}
	// The signals of the task's unit carry no label, so the log learns it
	// here, before the unit exists.
	e.expect(p, in.Label)
	unit := r.names.stem(p) + serviceSuffix
	var logW *os.File
	if pidfile != "" {
		var log string
		// The files of a task with tethers: its facts, and the file of the
		// network, which podman refuses when it is not there.
		var more []string
		if len(in.Tethers) > 0 {
			facts, _ := o.logPath(in.ID, StreamTether)
			more = []string{facts, r.tetherPath(in.ID)}
		}
		if log, err = o.createRun(in.ID, more...); err == nil {
			// The unit's standard error, and not the program's alone: what
			// podman says at a start that fails is in the task's log.
			var said *os.File
			if said, err = os.OpenFile(log, os.O_WRONLY|os.O_APPEND|syscall.O_NOFOLLOW, 0); err == nil {
				// The manager takes its own copy.
				defer said.Close()
				cmd := Command{Argv: argv, Stop: r.podmanStopArgs(in.ID), Stderr: said, Env: r.seatEnv(in, output, log)}
				if len(in.Tethers) > 0 {
					cmd.Files = tetherFiles
				}
				err = r.Manager.Start(ctx, unit, slice, description(in.Label), cmd)
			}
		}
	} else {
		// The logger starts before the task, in the task's slice, and ends by
		// itself when the pipe has no end of writing left. The Runner closes
		// its ends, or, with a stderr, the caller closes the one that start
		// returns. systemd closes its copy when the task's unit ends, also
		// when it fails.
		logger := r.names.logger(in.ID)
		var logR *os.File
		logR, logW, err = os.Pipe()
		if err == nil {
			err = r.startLogger(ctx, logger, slice, in.ID, StreamStderr, logR)
			logR.Close()
		}
		if err == nil {
			errFile := stderr
			if errFile == nil {
				errFile = logW
			}
			cmd := Command{Argv: argv, Stop: r.podmanStopArgs(in.ID), Output: output, Stdin: stdin, Stdout: stdout, Stderr: errFile, After: []string{logger}}
			// The network's unit writes its reason where the task's log goes,
			// and its facts to a logger of their own, which ends as the task's
			// does.
			var factsW *os.File
			if len(in.Tethers) > 0 {
				if factsW, err = r.startFactsLogger(ctx, in.ID, slice); err == nil {
					cmd.After = append(cmd.After, r.names.tetherLogger(in.ID))
					cmd.Tethers = r.tetherUnit(in, factsW, errFile)
				}
			}
			if err == nil {
				err = r.Manager.Start(ctx, unit, slice, description(in.Label), cmd)
			}
			// The manager has its copy of each end that a unit writes. A logger
			// ends only when every end of writing of its pipe is closed, and
			// the Stop below waits for each logger.
			if factsW != nil {
				factsW.Close()
			}
		}
	}
	if logW != nil && (err != nil || stderr == nil) {
		logW.Close()
		logW = nil
	}
	if err != nil {
		// The slice is this Start's own, and it holds no task: at most the
		// task's loggers, which the Stop ends too. The task stays starting
		// until the Stop returns, so that no reader takes a slice with no
		// task's unit for a task that exited. A Stop that fails leaves the
		// slice, and so does a Runner that stops between the slice and the
		// unit: a reader then takes the slice for a task that exited with
		// status 0. The caller got an error, and removes it. Only a mark
		// that outlives the Runner would read it as failed.
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), StopTimeout)
		defer cancel()
		r.Manager.Stop(stopCtx, r.names.stem(p))
		e.forget(p)
		e.settle(p)
		if errors.Is(err, ErrExists) {
			return startOutput{}, nil, nil, service.Errorf(service.AlreadyExists, "a task %s exists", in.ID)
		}
		return startOutput{}, nil, nil, err
	}
	e.settle(p)
	started = true
	return startOutput{ID: in.ID}, logW, kept, nil
}

// make makes a realm with no task: its slice, and nothing in it. It takes the
// checks of Start that do not concern a task.
//
// A Make of a realm that exists already at the same place, with the same label
// and the same limits, answers as one that made it: see madeAt. So the Linker
// makes sure that a recorded realm's slice exists by one Make, at a restore and
// at a Run, and does not ask first.
func (r *Runner) make(ctx context.Context, in MakeInput) (startOutput, error) {
	scope, err := service.Scope(ctx)
	if err != nil {
		return startOutput{}, err
	}
	p, err := r.checkStart(scope, in.ID, in.Label, in.ProcessesMax, in.CPUMax)
	if err != nil {
		return startOutput{}, err
	}
	// Directly below the root the default limit holds, as for a task. Below
	// any other realm, a realm that names none has no limit of its own: every
	// realm and task directly below the root has a limit, and the lowest
	// above binds.
	memory := in.MemoryMax
	if scope.IsRoot() {
		memory = MemoryLimit(memory)
	}
	sl := Slice{Description: noTaskDescription(in.Label), MemoryMax: memory, TasksMax: in.ProcessesMax, CPUMax: in.CPUMax}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.admit(ctx, scope, in.ID); err != nil {
		if e := (*service.Error)(nil); errors.As(err, &e) && e.Code == service.AlreadyExists && r.madeAt(ctx, p, sl) {
			return startOutput{ID: in.ID}, nil
		}
		return startOutput{}, err
	}
	if err := r.ensureTop(ctx); err != nil {
		return startOutput{}, err
	}
	switch err := r.Manager.StartSlice(ctx, r.names.stem(p)+sliceSuffix, sl); {
	case errors.Is(err, ErrExists):
		return startOutput{}, service.Errorf(service.AlreadyExists, "a realm %s exists", in.ID)
	case err != nil:
		return startOutput{}, err
	}
	return startOutput{ID: in.ID}, nil
}

// limit sets the limits of the realm with no task that is live at id below the
// caller. A task in the realm does not stop it: the Linker alone calls limit,
// and at a restore the realm can hold running tasks.
func (r *Runner) limit(ctx context.Context, in LimitInput) (struct{}, error) {
	scope, err := service.Scope(ctx)
	if err != nil {
		return struct{}{}, err
	}
	p, err := r.checkStart(scope, in.ID, nil, in.ProcessesMax, in.CPUMax)
	if err != nil {
		return struct{}{}, err
	}
	memory := in.MemoryMax
	if scope.IsRoot() {
		memory = MemoryLimit(memory)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	notFound := service.Errorf(service.NotFound, "no realm with no task %s is live", in.ID)
	units, err := r.Manager.List(ctx, r.names.ofID(in.ID)...)
	if err != nil {
		return struct{}{}, err
	}
	rm := allRealmsIn(r.names, units, service.RootPath())[in.ID]
	if rm == nil || rm.path != p || !rm.noTask() || !rm.live() || r.stopping[p] > 0 {
		return struct{}{}, notFound
	}
	switch err := r.Manager.SetSliceLimits(ctx, rm.slice.Name, Slice{MemoryMax: memory, TasksMax: in.ProcessesMax, CPUMax: in.CPUMax}); {
	case errors.Is(err, ErrNoUnit):
		return struct{}{}, notFound
	case err != nil:
		return struct{}{}, err
	}
	return struct{}{}, nil
}

// madeAt reports whether a realm with no task of this Runner's form is at p,
// live or stopped by hand, and is not being removed, and its slice has the
// description and the limits of sl. Any other unit of the id, a task, a realm
// at another place or one with other limits, is no realm that a Make can take
// as its own: the Linker makes a realm again by its record, and a slice that
// is not the record's must not pass for it. The caller holds mu.
func (r *Runner) madeAt(ctx context.Context, p service.RealmPath, sl Slice) bool {
	units, err := r.Manager.List(ctx, r.names.ofID(p.Last())...)
	if err != nil || r.stopping[p] > 0 {
		return false
	}
	rm := allRealmsIn(r.names, units, service.RootPath())[p.Last()]
	if rm == nil || rm.path != p || !rm.noTask() || !rm.live() && !rm.stoppedByHand() || rm.slice.Description != sl.Description {
		return false
	}
	got, err := r.Manager.SliceLimits(ctx, rm.slice.Name)
	return err == nil && got.MemoryMax == sl.MemoryMax && got.TasksMax == sl.TasksMax && got.CPUMax == sl.CPUMax
}

// admit checks, under mu, that a new realm id can be placed below scope: no
// Stop or Remove of scope or of a realm above it is in progress, scope and
// every realm above it is live, and no realm of the id exists anywhere on the
// host.
//
// Every realm above must be live, and not only scope: a Stop ends the tasks
// below a task and leaves their slices, so a realm with no task below a
// stopped task keeps an active slice. Without the walk up, a task could start
// in it, below a task that was stopped.
//
// A realm with no task whose slice was stopped by hand passes too: see
// stoppedByHand. The start of the new slice below it starts it again.
func (r *Runner) admit(ctx context.Context, scope service.RealmPath, id string) error {
	for q, ok := scope, !scope.IsRoot(); ok; q, ok = q.Parent() {
		if r.stopping[q] > 0 {
			return service.Errorf(service.NotFound, "the caller's realm is not live")
		}
	}
	if !scope.IsRoot() {
		var above []string
		for q := scope; !q.IsRoot(); q, _ = q.Parent() {
			above = append(above, r.names.stem(q)+sliceSuffix, r.names.stem(q)+serviceSuffix)
		}
		units, err := r.Manager.List(ctx, above...)
		if err != nil {
			return err
		}
		byID := allRealmsIn(r.names, units, service.RootPath())
		for q := scope; !q.IsRoot(); q, _ = q.Parent() {
			rm := byID[q.Last()]
			if rm == nil || rm.path != q || !rm.live() && !rm.stoppedByHand() {
				return service.Errorf(service.NotFound, "the caller's realm is not live")
			}
		}
	}
	// An id is unique on the host at any depth, among the realms of this
	// Runner's names.
	same, err := r.Manager.List(ctx, r.names.ofID(id)...)
	if err != nil {
		return err
	}
	if len(same) > 0 {
		return service.Errorf(service.AlreadyExists, "a task or a realm %s exists", id)
	}
	return nil
}

// checkStart checks what Start and Make can check without systemd, and
// returns the path of the new realm.
func (r *Runner) checkStart(scope service.RealmPath, id string, label *string, processesMax, cpuMax uint64) (service.RealmPath, error) {
	invalid := func(format string, args ...any) (service.RealmPath, error) {
		return service.RealmPath{}, service.Errorf(service.InvalidArgument, format, args...)
	}
	if !service.ValidID(id) {
		return invalid("%q is not a task id: use 1 to 32 lower-case letters and digits", id)
	}
	p, err := scope.Child(id)
	if err != nil {
		return service.RealmPath{}, err
	}
	if p.Depth() > MaxDepth {
		return invalid("the task would be %d levels below the root, and the greatest depth is %d", p.Depth(), MaxDepth)
	}
	if n := len(r.names.stem(p) + serviceSuffix); n > maxUnitName {
		return invalid("the task's name on the host would be %d bytes, and the limit is %d: use shorter ids", n, maxUnitName)
	}
	if err := CheckLabel(label); err != nil {
		return service.RealmPath{}, err
	}
	if err := CheckProcessesMax(processesMax); err != nil {
		return service.RealmPath{}, err
	}
	if err := CheckCPUMax(cpuMax); err != nil {
		return service.RealmPath{}, err
	}
	return p, nil
}

// CheckLabel checks a label by the rule of Start: at most maxLabel bytes, with
// no control character. A nil label is no label, and passes. The Linker
// checks a label with it too, before it makes a realm.
func CheckLabel(label *string) error {
	if label == nil {
		return nil
	}
	if len(*label) > maxLabel {
		return service.Errorf(service.InvalidArgument, "the label has %d bytes, and the limit is %d", len(*label), maxLabel)
	}
	if strings.ContainsFunc(*label, unicode.IsControl) {
		return service.Errorf(service.InvalidArgument, "the label holds a control character")
	}
	return nil
}

// CheckProcessesMax checks a limit on processes and threads by the rule of
// Start: zero, which is no limit, or at least MinProcesses. The Linker checks
// a limit with it too, before it makes a realm.
func CheckProcessesMax(n uint64) error {
	if n != 0 && n < MinProcesses {
		return service.Errorf(service.InvalidArgument, "the limit on processes is %d, and the least value is %d", n, MinProcesses)
	}
	return nil
}

// MinCPUMax is the least cpu_max that the Runner accepts: a hundredth of one
// core. The kernel takes no quota below 1 ms for each period of 100 ms.
const MinCPUMax = 10

// CheckCPUMax checks a bound on CPU in thousandths of one core: zero, which is
// no bound, or at least MinCPUMax and at most what fits the quota in
// microseconds. The Linker checks a bound with it too, before it makes a realm.
func CheckCPUMax(n uint64) error {
	switch {
	case n > math.MaxUint64/1000:
		return service.Errorf(service.InvalidArgument, "the bound on CPU is %d, and the greatest value is %d", n, uint64(math.MaxUint64/1000))
	case n != 0 && n < MinCPUMax:
		return service.Errorf(service.InvalidArgument, "the bound on CPU is %d, and the least value is %d, a hundredth of one core", n, MinCPUMax)
	}
	return nil
}

// MemoryLimit returns the memory limit of a realm or a task directly below the
// root that names n: n, or DefaultMemoryMax when n is zero. The Linker takes
// the limit of a realm that the host makes from it too, so that its record
// holds the limit of the slice.
func MemoryLimit(n uint64) uint64 {
	if n == 0 {
		return DefaultMemoryMax
	}
	return n
}

// ensureTop makes the slices above every realm, from the top down. A slice
// that exists is kept as it is. No property is ever set on a slice that
// exists: a slice that systemd made by itself would then leave a file that a
// later slice of the same name inherits.
func (r *Runner) ensureTop(ctx context.Context) error {
	for _, s := range []struct{ name, description string }{
		{r.names.top(), "sealab"},
		{r.names.realmsSlice(), "sealab realms"},
	} {
		if err := r.Manager.StartSlice(ctx, s.name, Slice{Description: s.description}); err != nil && !errors.Is(err, ErrExists) {
			return fmt.Errorf("%s: %w", s.name, err)
		}
	}
	return nil
}

// begin lists the realm id in scope and adds it to stopping, as one step
// under mu; see Runner.stopping. It returns the realm, every realm of the
// scope, and the function that takes the realm out of stopping again. With
// ended, it refuses a task that is starting or running.
func (r *Runner) begin(ctx context.Context, id string, ended bool) (*realm, map[string]*realm, func(), error) {
	scope, err := service.Scope(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	if !service.ValidID(id) {
		return nil, nil, nil, service.Errorf(service.InvalidArgument, "%q is not a task id", id)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	byID, err := r.realms(ctx, scope)
	if err != nil {
		return nil, nil, nil, err
	}
	rm, ok := byID[id]
	if !ok {
		return nil, nil, nil, errNoTask
	}
	if st := rm.task(scope).State; ended && (st == StateStarting || st == StateRunning) {
		return nil, nil, nil, service.Errorf(service.InvalidArgument, "the task %s is %s", id, st)
	}
	if r.stopping == nil {
		r.stopping = map[service.RealmPath]int{}
	}
	r.stopping[rm.path]++
	done := func() {
		r.mu.Lock()
		if r.stopping[rm.path]--; r.stopping[rm.path] == 0 {
			delete(r.stopping, rm.path)
		}
		r.mu.Unlock()
	}
	return rm, byID, done, nil
}

// within returns the realms of byID at p and below it.
func within(byID map[string]*realm, p service.RealmPath) []*realm {
	var out []*realm
	for _, q := range byID {
		if p.Contains(q.path) {
			out = append(out, q)
		}
	}
	return out
}

// anyLive reports whether a task of realms is starting or running.
func anyLive(realms []*realm) bool {
	for _, q := range realms {
		if st := q.task(service.RootPath()).State; st == StateStarting || st == StateRunning {
			return true
		}
	}
	return false
}

// stop ends every task at the realm id and below it that is starting or
// running, and leaves every slice, so that each task stays readable.
func (r *Runner) stop(ctx context.Context, in idInput) (stopOutput, error) {
	rm, byID, done, err := r.begin(ctx, in.ID, false)
	if err != nil {
		return stopOutput{}, err
	}
	defer done()
	below := within(byID, rm.path)
	if !anyLive(below) {
		return stopOutput{Done: true}, nil
	}
	marked := r.markStopped(below)
	waitCtx, cancel := context.WithTimeout(ctx, stopAnswerWait)
	defer cancel()
	err = r.Manager.StopServices(waitCtx, r.names.stem(rm.path))
	switch {
	case err == nil:
		return stopOutput{Done: true}, nil
	case errors.Is(err, ErrNotStopped):
		// No task was asked to stop, so no end of these tasks is a stop's.
		r.unmarkStopped(marked)
		return stopOutput{}, err
	case errors.Is(err, ErrNoUnit):
		// A Remove cleared the realm meanwhile.
		return stopOutput{}, errNoTask
	}
	// systemd took the stop, and the Runner did not see it land. The marks
	// stay for its ends, which Wait gives.
	r.log().Info("a stop is accepted and has not yet landed", slog.String("task", rm.path.Last()), slog.Any("error", err))
	return stopOutput{Done: false}, nil
}

// remove clears the realm id with every realm below it and their output. It
// refuses a task that is starting or running: Stop ends it first. A task below
// it that still runs ends here, as stopped.
func (r *Runner) remove(ctx context.Context, in idInput) (struct{}, error) {
	rm, byID, done, err := r.begin(ctx, in.ID, true)
	scope, _ := service.Scope(ctx)
	if errors.Is(err, errNoTask) {
		// A realm that systemd lost, as at a reboot, keeps the volumes that
		// it owns until a Remove of it.
		return struct{}{}, cmp.Or(r.removeVolumes(ctx, scope, in.ID), err)
	}
	if err != nil {
		return struct{}{}, err
	}
	defer done()
	below := within(byID, rm.path)
	marked := r.markStopped(below)
	err = r.Manager.Stop(ctx, r.names.stem(rm.path))
	if errors.Is(err, ErrNotStopped) {
		// No task was asked to stop, so no end of these tasks is a stop's.
		r.unmarkStopped(marked)
		return struct{}{}, err
	}
	if err != nil && !errors.Is(err, ErrNoUnit) {
		// The stop may still land, and the marks stay for its ends.
		return struct{}{}, err
	}
	// The tasks are cleared, and their output goes with them. A name that
	// cannot be removed is tried again by FreeOutput.
	o := r.outputs()
	for _, q := range below {
		if err := o.remove(q.path.Last()); err != nil {
			r.log().Warn("the output of a removed task cannot be removed; the Runner tries again", slog.String("task", q.path.Last()), slog.Any("error", err))
		}
	}
	// Every task below has ended. Only a realm with no task owns a volume,
	// and no realm with no task is below a task.
	if rm.noTask() {
		if err := r.removeVolumes(ctx, scope, in.ID); err != nil {
			return struct{}{}, err
		}
	}
	if err != nil {
		return struct{}{}, errNoTask
	}
	return struct{}{}, nil
}

// markStopped marks each task of realms that is starting or running as
// stopped, before the stop that ends it, and returns the paths that it
// marked. A task that has ended keeps its own end: the listing shows it
// ended, the log has applied its end, or a Get or a List has shown its end.
//
// The check of the log and the mark are one step under the log's lock, and the
// log decides the end under the same lock, once, when it applies an end or
// when Get or List shows one; see events.endLocked. A task that ends by itself
// while a stop begins is therefore stopped or keeps its own reason, and the
// event, Get and List all give the same one. The mark wins over an end that systemd saw
// before the stop but that neither the log nor an answer had yet seen.
func (r *Runner) markStopped(realms []*realm) []service.RealmPath {
	o := r.outputs()
	e := r.ev()
	var marked []service.RealmPath
	for _, q := range realms {
		if st := q.task(service.RootPath()).State; st != StateStarting && st != StateRunning {
			continue
		}
		e.mu.Lock()
		if t := e.realms[q.path]; t == nil || t.live() && t.reason == "" {
			if err := o.mark(q.path.Last()); err != nil {
				r.log().Warn("a stop cannot be marked; the task's end will show as by itself", slog.String("task", q.path.Last()), slog.Any("error", err))
			} else {
				if t != nil {
					t.marked = true
				}
				marked = append(marked, q.path)
			}
		}
		e.mu.Unlock()
	}
	return marked
}

// unmarkStopped takes back the marks of a stop that systemd did not take, so
// that a later end by itself shows as self. A task whose end the log or an
// answer has already given keeps it.
func (r *Runner) unmarkStopped(paths []service.RealmPath) {
	o := r.outputs()
	e := r.ev()
	for _, p := range paths {
		e.mu.Lock()
		if t := e.realms[p]; t == nil || t.reason == "" {
			if t != nil {
				t.marked = false
			}
			if err := o.unmark(p.Last()); err != nil {
				r.log().Warn("the mark of a stop that systemd did not take cannot be removed; the task's end will show as stopped", slog.String("task", p.Last()), slog.Any("error", err))
			}
		}
		e.mu.Unlock()
	}
}

// log is the Runner's log, or one that drops each record.
func (r *Runner) log() *slog.Logger {
	return cmp.Or(r.Log, slog.New(slog.DiscardHandler))
}

func (r *Runner) realmDir(id string) string { return filepath.Join(r.Realms, id) }

var imageRE = regexp.MustCompile(`^` +
	`([a-z0-9](?:[a-z0-9.-]*[a-z0-9])?)(?::[0-9]+)?` +
	`(?:/[a-z0-9]+(?:(?:\.|_|__|-+)[a-z0-9]+)*)+` +
	`(?::[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?` +
	`(?:@sha256:[0-9a-f]{64})?$`)

// ValidImage reports whether name is the full name of an image: a host, an
// optional port, one or more path parts, an optional tag and an optional
// digest.
//
// podman reads a transport prefix such as oci-archive: or dir: in the name
// that it gets, and then loads the image from a host path even with
// --pull=never. The grammar leaves no room for a transport: after the first
// colon only digits can follow, and the host must be localhost or must hold
// a dot, as a registry host does for podman. A host such as "dir" with a
// port, as in dir:5/x, is then refused. A short name has no host and is
// refused too, because podman would search registries for it.
func ValidImage(name string) bool {
	m := imageRE.FindStringSubmatch(name)
	return m != nil && (m[1] == "localhost" || strings.Contains(m[1], "."))
}

var pastaRE = regexp.MustCompile(`^pasta(?::` + pastaOption + `(?:,` + pastaOption + `)*)?$`)

// pastaOption is an option of pasta that a source may give, as podman takes it:
// with its value after a comma.
const pastaOption = `(?:--map-guest-addr,none|--no-map-gw|-4|-[TuU],` + portForm + `)`

// portForm is a port, 1 to 65535, with no zero before it.
const portForm = `(?:[1-9][0-9]{0,3}|[1-5][0-9]{4}|6[0-4][0-9]{3}|65[0-4][0-9]{2}|655[0-2][0-9]|6553[0-5])`

var networkRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

// networkModes are the words that podman's --network reads as a mode and not
// as the name of a network. podman makes a network named pod all the same.
var networkModes = []string{"bridge", "container", "default", "host", "none", "ns", "pasta", "pod", "private", "slirp4netns"}

// ValidNetwork reports whether source is a network that a task may have: pasta
// with options of a closed list, or the name of a podman network.
//
// The source reaches podman's command line. An option of pasta can write a
// file of the host, open a port of the container on the host, or give the
// container every port of the host's loopback. An open port of the host is not
// one container's alone: two containers with -u,PORT for one port both run,
// which of them gets a datagram is not defined, and so one can take the traffic
// of the other. The list is therefore closed, and a new option needs a reason
// of its own. -u,PORT opens one UDP port of the host to the container, because
// a program that another host dials over UDP, such as an endpoint of QUIC,
// needs one. -U,PORT gives the container one UDP port of the host's loopback,
// because a second program on the same host reaches such a port only there.
// The name of a network has no colon, so it carries no option of
// podman's, and no mode that joins the network of the host or of another
// container.
func ValidNetwork(source string) bool {
	return pastaRE.MatchString(source) || networkRE.MatchString(source) && !slices.Contains(networkModes, source)
}

// RouteWait is a command of a shell that ends when the host has a default
// route, IPv4 or IPv6. podman makes the network of a container at its start,
// from the host's routes of that moment: at a boot, a start before the host has
// a default route gives the container no route out until its next start.
const RouteWait = "until ip -4 route show default | grep -q . || ip -6 route show default | grep -q .; do sleep 1; done"

// waitForRoute returns the command that runs argv after RouteWait. The wait has
// no bound of its own: systemd's limit on the time of a start ends it, and the
// task has then failed.
func waitForRoute(argv []string) []string {
	return append([]string{"/bin/sh", "-c", RouteWait + `; exec "$@"`, "sh"}, argv...)
}

// NetworkRule says what ValidNetwork takes, for a refusal.
const NetworkRule = "pasta, alone or with a colon and options among --map-guest-addr,none, --no-map-gw, -4, -T,PORT, -u,PORT and -U,PORT, joined by commas, or the name of a podman network"

// deviceRE is the qualified name of a device in the Container Device Interface.
var deviceRE = regexp.MustCompile(`^[a-zA-Z]([a-zA-Z0-9_.-]*[a-zA-Z0-9])?/[a-zA-Z]([a-zA-Z0-9_-]*[a-zA-Z0-9])?=[a-zA-Z0-9]([a-zA-Z0-9_.:-]*[a-zA-Z0-9])?$`)

// kvmDevice is the one device of a task that is a path of the host.
const kvmDevice = "/dev/kvm"

// ValidDevice reports whether source is a device that a task may have: a CDI
// name, or kvmDevice. podman reads any other value of --device that is no CDI
// name as a path of the host.
func ValidDevice(source string) bool { return source == kvmDevice || deviceRE.MatchString(source) }

// DeviceRule says what ValidDevice takes, for a refusal.
const DeviceRule = "the CDI name VENDOR/CLASS=NAME, such as nvidia.com/gpu=0, or the path " + kvmDevice + ", and no other path"

// keepsGroups reports whether a start with devices keeps the further groups of
// the account: the mode of kvmDevice opens it to its group alone. Such a start
// also checks that the account can open the device.
func keepsGroups(devices []string) bool { return slices.Contains(devices, kvmDevice) }

// deviceRefusedStatus is the exit status of deviceScript when it refuses a
// device. It is the status of the task's unit, and so of the task.
const deviceRefusedStatus = 4

// deviceScript takes the path of a device and then a command. It ends with one
// line when the path is not there or the account cannot read and write it, and
// else it runs the command. It runs on the host, in the user manager: the
// Runner runs in a container and cannot read the groups of the manager.
var deviceScript = strings.ReplaceAll(`[ -e "$1" ] || { echo "sealab: the host has no device $1" >&2; exit @STATUS@; }
[ -r "$1" ] && [ -w "$1" ] || { echo "sealab: the user manager of the account does not have the group of the device $1: a manager that started before the account got the group gets it at its next start, such as after a reboot" >&2; exit @STATUS@; }
shift
exec "$@"
`, "@STATUS@", strconv.Itoa(deviceRefusedStatus))

// checkDevice returns the command that runs argv after deviceScript on path.
func checkDevice(path string, argv []string) []string {
	return append([]string{"/bin/sh", "-c", deviceScript, "sh", path}, argv...)
}

// ValidRealms reports whether dir can be the realms directory: an absolute,
// clean path with no colon and no comma, which would change the meaning of a
// podman --volume argument.
func ValidRealms(dir string) bool {
	return filepath.IsAbs(dir) && filepath.Clean(dir) == dir && !strings.ContainsAny(dir, ":,")
}

// podmanArgs builds the argument list for one task.
//
// A task with no network has --network=none. A network takes away no other
// argument, and adds none here: start adds the mount of the host's
// certificates for a task with a network or with tethers. A task with a CDI
// device has a writable root, and each other argument of a task with none.
// kvmDevice has no start hooks, so it leaves the root as it is, and adds
// --group-add=keep-groups: podman gives a container no further group of the
// account without it.
//
// Each value from the caller sits inside one argument of the form
// --option=value, or after "--". podman can then read no value as an option of
// its own. The checks below refuse the values that would still change the
// meaning of an argument: an equals sign in a variable's name. The one mount
// is the Runner's own path, which the command sealab runner checks with
// ValidRealms, and an id, which checkStart has checked: neither has a colon or
// a comma.
func (r *Runner) podmanArgs(in StartInput) ([]string, error) {
	invalid := func(format string, args ...any) ([]string, error) {
		return nil, service.Errorf(service.InvalidArgument, format, args...)
	}
	if !ValidImage(in.Image) {
		return invalid("%q is not an image name: use the full name of an image in local storage, host[:port]/path[:tag][@sha256:digest], such as localhost/client:dev", in.Image)
	}
	network := "none"
	if in.Network != "" {
		if !ValidNetwork(in.Network) {
			return invalid("%q is no network of a task: %s", in.Network, NetworkRule)
		}
		network = in.Network
	}
	if len(in.Tethers) > 0 {
		if in.Network != "" {
			return invalid("a task has a network or tethers, and not both")
		}
		if err := checkTexts(in.Tethers); err != nil {
			return nil, err
		}
		// A start never runs with less wall than it asked for.
		if r.SealabTether == "" {
			return nil, errNoSealabTether
		}
		network = "ns:" + r.tetherPath(in.ID)
	}
	// The root file system is read-only. podman mounts a tmpfs on /tmp,
	// /var/tmp and /run, and /dev/shm is a tmpfs too. The flag
	// --read-only-tmpfs is written out, so that the set does not rest on
	// podman's default. Every byte in a tmpfs counts against the realm's
	// memory limit: a write past the limit is a kill of the task, and
	// not a full disk. So every task has a limit above it: every realm
	// and task directly below the root has one (DefaultMemoryMax).
	root := []string{"--read-only", "--read-only-tmpfs=true"}
	if slices.ContainsFunc(in.Devices, func(d string) bool { return d != kvmDevice }) {
		// The start hooks of a CDI device write into the root, and the start fails
		// on a read-only one. The tmpfs are the same without --read-only, which
		// alone makes podman mount them. The rest of the root is then on the
		// host's disk, where no limit of the realm counts it, and it goes with
		// the container.
		root = []string{"--tmpfs=/tmp", "--tmpfs=/var/tmp", "--tmpfs=/run"}
	}
	for _, d := range in.Devices {
		if !ValidDevice(d) {
			return invalid("%q is no device of a task: %s", d, DeviceRule)
		}
		root = append(root, "--device="+d)
	}
	if keepsGroups(in.Devices) {
		root = append(root, "--group-add=keep-groups")
	}
	argv := []string{
		r.Podman, "run", "--rm",
		// The container's processes stay in sub-cgroups of the unit's
		// cgroup, so that every signal of systemd to the unit reaches them,
		// and the limits of the realm's slice bind them. podman's default
		// puts them in a libpod-*.scope of their own, outside the unit: a
		// stop or a kill of the unit then ends podman and leaves the
		// container running.
		"--cgroups=split",
		// podman returns once the container runs. conmon then tells
		// systemd that the task is ready and that conmon is the unit's main
		// process. conmon exits with the container's status, so the unit's
		// exit status is the container's own. A detached task differs:
		// sealab-tether is the monitor, podman gives it no notify socket, and
		// it tells systemd itself that it is the unit's main process
		// (leavesPid, seat.go).
		"--detach", "--sdnotify=conmon",
		// A container of this name with no unit is left over from a unit
		// that is gone. systemd refuses a second unit of a name, and Start
		// refuses a second realm of an id, so this never replaces the
		// container of a live unit.
		"--replace",
		"--network=" + network,
		// Without this, podman on the host, which has a network, would fetch an image that a client names.
		"--pull=never",
		// The container's processes write straight to the standard output
		// and standard error that the monitor got: a task file and the pipe
		// of the task's logger, or the two pipes of sealab-tether in the
		// monitor's seat. conmon then copies no byte, and no log of podman's
		// holds or limits them.
		"--log-driver=passthrough",
	}
	argv = append(argv, root...)
	argv = append(argv,
		// A path that the image declares a volume of is the image's
		// directory, as the rest of the root is. podman's default
		// gives an anonymous volume of podman there: a disk that no realm
		// gave the task, and that no memory limit binds.
		"--image-volume=ignore",
		// The HEALTHCHECK of an image is a program that no start asked for,
		// which podman would run beside the task.
		"--no-healthcheck",
		// podman's systemd mode, which the name of the program alone turns
		// on, mounts more, such as /var/log/journal, where no check looks.
		"--systemd=false",
		// podman writes no entry in the image's /etc/passwd or /etc/group,
		// and mounts neither: its entry for a user that the image does not
		// know can hold a name of an account of the host.
		"--passwd=false",
		// No capability, and no gain of one through a setuid file. A task
		// whose user is root keeps only what the owner of a file may do.
		// No member of StartInput restores either: a member that gives a
		// capability back would fail open.
		"--cap-drop=all", "--security-opt=no-new-privileges",
		// The Runner's own profile, not podman's default (seccomp.go).
		// start writes the file before the task's unit runs podman.
		"--security-opt=seccomp="+r.seccompPath(),
		// An image may ask for capabilities with this label, as
		// quay.io/podman/stable does. podman grants none of them under
		// --cap-drop=all, and without the empty label it writes an error
		// line about them on its standard error, which is the task's output.
		// The label of the container overrides the image's.
		"--label=io.containers.capabilities=",
		"--name="+r.names.container(in.ID),
	)
	if len(in.Tethers) > 0 {
		argv = append(argv, tetherOptions()...)
	}
	keys := make([]string, 0, len(in.Env))
	for k := range in.Env {
		if !ValidEnvName(k) {
			return invalid("%q is not the name of an environment variable", k)
		}
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		argv = append(argv, "--env="+k+"="+in.Env[k])
	}
	if in.Workdir != "" {
		if !ValidWorkdir(in.Workdir) {
			return invalid("%q is no working directory: %s", in.Workdir, WorkdirRule)
		}
		argv = append(argv, "--workdir="+in.Workdir)
	}
	if in.CPUMax > 0 {
		// The decimal is exact: no float holds 0.001 steps.
		argv = append(argv, fmt.Sprintf("--cpus=%d", in.CPUMax/1000)+decimalFraction(in.CPUMax%1000))
	}
	argv = append(argv, "--volume="+r.realmDir(in.ID)+":"+realmMount+":ro")
	if in.Serve {
		argv = append(argv, "--volume="+filepath.Join(r.realmDir(in.ID), serveDir)+":"+serveMount+":rw")
	}
	argv = append(argv, "--", in.Image)
	return append(argv, in.Args...), nil
}

// checkRealmDir answers invalid_argument unless the realm directory of id is a
// directory. The directory is the Linker's: a directory, and not a link that
// would give the task another host path.
func (r *Runner) checkRealmDir(id string) error {
	if info, err := os.Lstat(r.realmDir(id)); err != nil || !info.IsDir() {
		return service.Errorf(service.InvalidArgument, "the realm directory of %s does not exist or is not a directory", id)
	}
	return nil
}

// serveDir is the name of the directory that a task with serve binds sockets
// in, inside its realm directory.
const serveDir = "serve"

// checkServeDir answers invalid_argument unless serve is a directory, and no
// link, in the realm directory of id. It opens each step with O_NOFOLLOW, so
// that a link in place of the realm directory or of serve leads nowhere.
func (r *Runner) checkServeDir(id string) error {
	refuse := service.Errorf(service.InvalidArgument, "the directory %s of the realm directory of %s does not exist or is not a directory", serveDir, id)
	realm, err := unix.Open(r.realmDir(id), unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return refuse
	}
	defer unix.Close(realm)
	serve, err := unix.Openat(realm, serveDir, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return refuse
	}
	unix.Close(serve)
	return nil
}

// decimalFraction writes thousandths as the fraction of a decimal with no
// trailing zero: 500 is ".5", 0 is "".
func decimalFraction(thousandths uint64) string {
	if thousandths == 0 {
		return ""
	}
	return "." + strings.TrimRight(fmt.Sprintf("%03d", thousandths), "0")
}

// podmanStopArgs builds the command that ends a task. podman sends the
// container SIGTERM, waits stopGrace, sends SIGKILL and removes the
// container. The command succeeds when no container has the name.
//
// systemd's own signals cannot replace this command. SIGTERM from outside
// the container's pid namespace reaches its pid 1 only when pid 1 handles
// it, and a container that systemd kills leaves its record in podman.
//
// systemd gives the stop commands the unit's standard output and standard
// error, which are backed by the task's two files, or, for a detached task, by
// the journal and the file of the task's standard error. podman rm prints the
// container's name, and a warning when it has to kill. Under systemd-cat, both
// go to the journal, as stopIdentifier, and the task's files hold what the task
// printed.
func (r *Runner) podmanStopArgs(id string) []string {
	argv := []string{
		r.Podman, "rm", "--force", "--ignore", "--volumes",
		fmt.Sprintf("--time=%d", int(stopGrace/time.Second)),
		"--", r.names.container(id),
	}
	if r.SystemdCat == "" {
		return argv
	}
	return append([]string{r.SystemdCat, "--identifier=" + stopIdentifier, "--"}, argv...)
}

// MaxWorkdir bounds a working directory, well below the longest path that
// the kernel resolves.
const MaxWorkdir = 1024

// WorkdirRule says what ValidWorkdir takes, for a refusal.
const WorkdirRule = "an absolute, clean path of at most 1024 bytes, not below /tmp, /var/tmp, /run or /dev"

// cleanPath reports whether s is an absolute, clean path of at most MaxWorkdir
// bytes with no NUL.
func cleanPath(s string) bool {
	return len(s) <= MaxWorkdir && filepath.IsAbs(s) && filepath.Clean(s) == s && !strings.ContainsRune(s, 0)
}

// ValidWorkdir reports whether s can be the working directory of a task. The
// Linker checks a realm's and a task's with it, and the Runner each task's.
//
// The path is podman's --workdir, one argument, so no character but NUL
// changes its meaning, and a NUL starts no unit. Below a tmpfs of the task,
// and below its realm directory at /run/sealab, nothing is there at its
// start, and podman's runtime would make the directory, owned by root of the
// container, which a task of another user cannot write; in the realm
// directory it would make it on the host. checkWorkdir checks one in a
// volume.
func ValidWorkdir(s string) bool {
	if !cleanPath(s) {
		return false
	}
	for _, m := range []string{"/tmp", "/var/tmp", "/run", "/dev"} {
		if strings.HasPrefix(s, m+"/") {
			return false
		}
	}
	return true
}

// ValidEnvName reports whether s is the name of an environment variable:
// letters, digits and underscores, not starting with a digit. An equals sign
// in a name would change the meaning of podman's --env.
func ValidEnvName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || i > 0 && c >= '0' && c <= '9' {
			continue
		}
		return false
	}
	return true
}
