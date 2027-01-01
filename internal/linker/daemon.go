package linker

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"tangled.org/olix0r.net/sealab/internal/cron"
	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// A daemon is a standing order to run a task in a realm: when its task has
// ended, the Linker starts the next. The daemon is a realm with no process to
// the Runner and the parent of its tasks to the Linker, so a task of a daemon
// is a task as any other, and the Runner's slice of the daemon gives the use
// of memory and processor of all its runs. To the callers of the Linker the
// daemon is no realm: no name leads to it, and its tasks are in the realm
// that it is in, which holds its names, its volumes, its environment, its
// working directory and its limits.

const (
	// daemonDelayFirst is the wait before the next start after a run that
	// ended, and each next wait doubles, to daemonDelayMax. A run of
	// daemonRunLong or more makes the next wait daemonDelayFirst again.
	daemonDelayFirst = time.Second
	daemonDelayMax   = time.Minute
	daemonRunLong    = time.Minute
)

// The states of a daemon.
const (
	daemonStarting = "starting"
	daemonRunning  = "running"
	daemonWaiting  = "waiting"
	daemonStopped  = "stopped"
)

// clock is the time of a task's start and end, of a daemon's waits and of the
// bound on calls. A test replaces it to move time.
type clock interface {
	Now() time.Time
	// After returns a channel that receives when d has passed, and the
	// function that ends the wait.
	After(d time.Duration) (<-chan time.Time, func() bool)
}

type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now() }

func (systemClock) After(d time.Duration) (<-chan time.Time, func() bool) {
	t := time.NewTimer(d)
	return t.C, t.Stop
}

// daemonRun is the state of a daemon that the Linker does not record. The
// record holds what a start needs and what is shown. A restart begins with no
// wait, so the waits are not recorded.
type daemonRun struct {
	// kick wakes the daemon's loop: a task ended or a stop of it landed, or a
	// daemon start, a stop or a removal came.
	kick chan struct{}
	// startMu is held while the loop makes a start. A stop of the daemon takes
	// it after it records the stop, so that no start is still going on when
	// the stop looks for the tasks to end.
	startMu sync.Mutex
	// The members below are guarded by Linker.mu.
	//
	// delay is the last wait, and nextAt when the next start comes.
	delay  time.Duration
	nextAt time.Time
	// now says that the next start comes with no wait.
	now bool
	// retry says that the last start of a daemon with a schedule failed: its
	// time is not served, and the next start comes at nextAt.
	retry bool
	// unrecorded says that the write of the stop that rec.Stopped holds
	// failed: the next stop of the daemon writes it again.
	unrecorded bool
	// sched is the daemon's schedule, or nil for a daemon with none. A
	// daemon with a schedule has no delay and no nextAt: its next start is
	// the first time of sched after the record's CronSince.
	sched *cron.Schedule
}

func newDaemonRun() *daemonRun { return &daemonRun{kick: make(chan struct{}, 1)} }

// newScheduledRun is newDaemonRun for the daemon with the record rec.
func newScheduledRun(rec record) (*daemonRun, error) {
	m := newDaemonRun()
	if rec.Cron == "" {
		return m, nil
	}
	var err error
	m.sched, err = cron.Parse(rec.Cron)
	return m, err
}

// nextCronLocked returns the next scheduled start of d, which has a schedule.
// The caller holds l.mu.
func (d *child) nextCronLocked() time.Time { return d.run.sched.Next(d.rec.CronSince) }

// ended notes the end of a run that took ran, at at: the next start waits
// daemonDelayFirst after a run of daemonRunLong or more and after the first
// run, and else twice the last wait, to daemonDelayMax.
func (m *daemonRun) ended(ran time.Duration, at time.Time) {
	if ran >= daemonRunLong || m.delay == 0 {
		m.delay = daemonDelayFirst
	} else {
		m.delay = min(2*m.delay, daemonDelayMax)
	}
	m.nextAt = at.Add(m.delay)
}

// kickLocked wakes the loop of d, when d is a daemon. A wake that is already
// waiting is enough.
func (l *Linker) kickLocked(d *child) {
	if !d.isDaemon() || d.run == nil {
		return
	}
	select {
	case d.run.kick <- struct{}{}:
	default:
	}
}

// noteRunEndLocked records the end of the run c of the daemon d, at at: end is
// what the Runner reported, or nil for a stop by the Linker. Unless restoring,
// it also sets the next start, and it wakes the loop. The caller holds l.mu.
func (l *Linker) noteRunEndLocked(d, c *child, end *runner.Task, at time.Time, restoring bool) {
	state, exit := runner.StateStopped, (*int)(nil)
	if end != nil {
		state, exit = end.State, end.ExitCode
	}
	d.rec.LastState, d.rec.LastExit, d.rec.LastEndedAt = state, exit, at
	if !restoring && d.run.sched == nil {
		d.run.ended(at.Sub(c.rec.StartedAt), at)
	}
	l.writeDaemonLocked(d)
	l.kickLocked(d)
}

// writeDaemonLocked writes the record of d. A write that fails is only
// logged: what the record holds for the next start does not change. The
// caller holds l.mu.
func (l *Linker) writeDaemonLocked(d *child) {
	if d.closing {
		return
	}
	if err := l.writeRecord(d.rec); err != nil {
		l.log.Error("the state of a daemon cannot be written", slog.String("realm", d.id), slog.Any("error", err))
	}
}

// superviseDaemons starts the loop of each daemon that a restore made.
func (l *Linker) superviseDaemons() {
	l.mu.Lock()
	var daemons []*child
	for _, c := range l.realms {
		if c.isDaemon() && !c.closing {
			daemons = append(daemons, c)
		}
	}
	l.mu.Unlock()
	for _, d := range daemons {
		l.superviseDaemon(d)
	}
}

// superviseDaemon runs the loop of d until d goes or the Linker closes. The
// first step after the loop begins, as after a start of the Linker, starts a
// task with no wait when none runs, unless the daemon has a schedule: that
// daemon starts one task at once only when it missed a time. The wait for a next start holds no lock
// and makes no call.
func (l *Linker) superviseDaemon(d *child) {
	l.background(func() {
		if !l.dropSharedServe(d) {
			return
		}
		first := true
		for {
			act, until := l.daemonStep(d, first)
			first = false
			switch act {
			case daemonEnd:
				return
			case daemonStart:
				l.startDaemonTask(d)
				continue
			case daemonStop:
				_, err := l.stopDaemonTasks(l.cascadeCtx, d, func(*child) service.RealmPath { return service.RootPath() }, "stopped with daemon "+d.part)
				if err == nil {
					continue
				}
				l.log.Warn("the Linker could not stop a task of a stopped daemon; it tries again", slog.String("realm", d.id), slog.String("name", d.part), slog.Any("error", err))
				until = l.clock.Now().Add(l.retryFirst)
			}
			var timer <-chan time.Time
			stop := func() bool { return true }
			if !until.IsZero() {
				timer, stop = l.clock.After(until.Sub(l.clock.Now()))
			}
			select {
			case <-d.run.kick:
			case <-timer:
			case <-l.cascadeCtx.Done():
				stop()
				return
			}
			stop()
		}
	})
}

// The steps of the loop of a daemon.
type daemonAct int

const (
	// daemonWait waits until a time, or with a zero time until a kick.
	daemonWait daemonAct = iota
	// daemonStart starts a task now.
	daemonStart
	// daemonStop stops the tasks that run below a stopped daemon.
	daemonStop
	// daemonEnd ends the loop.
	daemonEnd
)

// daemonStep decides what the loop of d does next, and until when it waits.
func (l *Linker) daemonStep(d *child, first bool) (daemonAct, time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || d.closing {
		return daemonEnd, time.Time{}
	}
	live := l.liveTasksLocked(d)
	if d.rec.Stopped {
		// A task that runs below a stopped daemon, as after a crash between
		// the record of the stop and the stop of the task, ends here. A task
		// whose stop has not landed has its own retry.
		for _, c := range live {
			if l.realms[c.id] == c && !c.ended {
				return daemonStop, time.Time{}
			}
		}
		return daemonWait, time.Time{}
	}
	if len(live) > 0 {
		return daemonWait, time.Time{}
	}
	now := l.clock.Now()
	if d.run.sched != nil {
		// A time that passed during a run is served once, when the run
		// has ended: CronSince moves to now, past every time that passed.
		// A start that fails serves no time: CronSince moves when a start
		// passes, so a restart after a failed start still finds the time
		// missed, and the daemon tries again after the wait of the other
		// daemons.
		next := d.nextCronLocked()
		if d.run.retry {
			next = d.run.nextAt
		}
		if next.IsZero() && !d.run.now {
			// The schedule has no next time: the daemon waits for a kick.
			return daemonWait, time.Time{}
		}
		if !d.run.now && now.Before(next) {
			return daemonWait, next
		}
		d.run.now = false
		return daemonStart, time.Time{}
	}
	if first || d.run.now || !now.Before(d.run.nextAt) {
		d.run.now = false
		return daemonStart, time.Time{}
	}
	return daemonWait, d.run.nextAt
}

// startDaemonTask starts one task of d, unless d is stopped or goes. A start
// that fails counts as a run that failed.
func (l *Linker) startDaemonTask(d *child) {
	d.run.startMu.Lock()
	defer d.run.startMu.Unlock()
	l.mu.Lock()
	if l.closed || d.closing || d.rec.Stopped {
		l.mu.Unlock()
		return
	}
	in := runInput{Image: d.rec.Word, Network: d.rec.Network, Devices: d.rec.DeviceWords, Args: d.rec.Args, Env: maps.Clone(d.rec.Env), Workdir: d.rec.Workdir, Secrets: d.rec.Secrets}
	l.mu.Unlock()
	// Each start is a trace of its own, which the Linker chose.
	next, _ := service.NextHop(nil)
	ctx := context.WithValue(context.WithValue(l.cascadeCtx, traceKey{}, next), traceByKey{}, service.TraceByLinker)
	ctx, cancel := context.WithTimeout(ctx, l.callTimeout)
	defer cancel()
	begin := l.runner.Start
	if len(d.rec.Serve) > 0 {
		begin = l.serving(begin)
	}
	_, err := l.runIn(ctx, nil, d, in, begin)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || d.closing {
		return
	}
	if err == nil {
		d.rec.Starts++
		if d.run.sched != nil {
			// The start serves each time up to now.
			d.rec.CronSince = l.clock.Now()
			d.run.retry, d.run.delay = false, 0
		}
		l.writeDaemonLocked(d)
		return
	}
	l.log.Warn("a daemon did not start its task; the Linker tries again after a wait", slog.String("realm", d.id), slog.String("name", d.part), slog.Any("error", err))
	now := l.clock.Now()
	d.rec.LastState, d.rec.LastExit, d.rec.LastEndedAt = runner.StateFailed, nil, now
	d.run.ended(0, now)
	if d.run.sched != nil {
		d.run.retry = true
	}
	l.writeDaemonLocked(d)
}

// dropSharedServe ends the tasks of a daemon that has a directory serve in its
// own directory, and removes that directory. A Linker that gave the daemon the
// directory mounted it in each task, so such a task listens there, where no
// call dials. The directory alone says so, and it goes only after the end of
// each task is recorded, so that a Linker that restarts in between still stops
// the task. A stop that cannot be recorded is tried again; a stop that the
// Runner does not take is tried again as each stop is. It reports false when the
// Linker closes first.
func (l *Linker) dropSharedServe(d *child) bool {
	shared := filepath.Join(d.dir, serveName)
	for {
		if _, err := os.Lstat(shared); errors.Is(err, fs.ErrNotExist) {
			return true
		}
		_, err := l.stopDaemonTasks(l.cascadeCtx, d, func(*child) service.RealmPath { return service.RootPath() }, "its socket is in the directory serve of daemon "+d.part)
		if err == nil {
			break
		}
		l.log.Warn("the Linker could not stop a task that uses the directory serve of its daemon; it tries again", slog.String("realm", d.id), slog.String("name", d.part), slog.Any("error", err))
		if !l.sleep(l.retryFirst) {
			return false
		}
	}
	// A directory of a mode that bars the Linker would fail the removal.
	emptyDirIn(d.dir, serveName)
	if err := os.RemoveAll(shared); err != nil {
		l.log.Warn("the Linker could not remove the directory serve of a daemon; a restart tries again", slog.String("realm", d.id), slog.String("name", d.part), slog.Any("error", err))
	}
	return true
}

// restoreDaemon restores the daemon of r below parent, as restoreRealm
// restores a realm. It returns the daemon, or nil and the reason that it is
// not restored, or an error of I/O, which fails the start.
func (l *Linker) restoreDaemon(r record, parent *child, again bool) (*child, string, error) {
	if !parent.isRealm() {
		l.log.Error("a daemon cannot be restored", slog.String("realm", r.ID), slog.String("error", "it is not below a realm"))
		return nil, "it is not below a realm", nil
	}
	path, err := parent.realmPath().Child(r.ID)
	if err != nil {
		l.log.Error("a daemon cannot be restored", slog.String("realm", r.ID), slog.Any("error", err))
		return nil, "it cannot be restored", nil
	}
	// A record can hold what no call makes, so the depth is checked here as
	// at NewDaemon.
	if err := checkDaemonDepth(parent.realmPath().Depth(), r.Name); err != nil {
		l.log.Error("a daemon cannot be restored", slog.String("realm", r.ID), slog.Any("error", err))
		return nil, "it cannot be restored", nil
	}
	if again {
		var e *service.Error
		if err := l.makeAgain(l.cascadeCtx, r, parent); errors.As(err, &e) && e.Code == service.InvalidArgument {
			l.log.Error("the Runner cannot make a daemon again", slog.String("realm", r.ID), slog.Any("error", err))
			return nil, reasonNotMade, nil
		} else if err != nil {
			l.log.Warn("the Runner did not make a daemon again; it is restored with its record, and a start of its task makes it again", slog.String("realm", r.ID), slog.Any("error", err))
		}
	}
	run, err := newScheduledRun(r)
	if err != nil {
		l.log.Error("a daemon cannot be restored", slog.String("realm", r.ID), slog.String("cron", r.Cron), slog.Any("error", err))
		return nil, "its schedule is none", nil
	}
	c := &child{id: r.ID, path: path, dir: filepath.Join(l.dir, r.ID), parent: parent, rec: r, part: r.Name, held: parent.held, served: make(chan struct{}), run: run}
	l.mu.Lock()
	if gone := l.parentGoneLocked(parent); gone != "" {
		l.mu.Unlock()
		return nil, gone, nil
	}
	if !validNamePart(c.part) || c.taken(l.allLocked()) {
		l.mu.Unlock()
		l.log.Error("a daemon cannot be restored", slog.String("realm", r.ID), slog.String("name", r.Name), slog.String("error", "its name is no name, or another daemon of its realm has it"))
		return nil, "it cannot be restored", nil
	}
	err = c.reopen(nil, nil, l.log)
	if err == nil {
		l.realms[r.ID] = c
	}
	l.mu.Unlock()
	if err != nil {
		return nil, "", err
	}
	l.log.Info("daemon restored", slog.String("realm", r.ID), slog.String("name", c.part), slog.String("parent", parent.name()), slog.Bool("stopped", r.Stopped))
	return c, "", nil
}

type daemonNewInput struct {
	Name    string            `json:"name" jsonschema:"The daemon's name: one part, a lower-case letter, then lower-case letters, digits or -, at most 63 bytes. A name is unique among the daemons of one realm."`
	Realm   string            `json:"realm" jsonschema:"The realm that the daemon is in, a realm that the caller made: its name as the caller writes it, such as daftpunk, or its id. The daemon holds what the realm holds, and the realm is always named."`
	Image   string            `json:"image" jsonschema:"The image that each task of the daemon runs: a word of the realm's images, as Show of /sys/realm lists them, such as agent."`
	Network string            `json:"network,omitempty" jsonschema:"The network of each task of the daemon: a word of the realm's networks, as for Spawn and Run. When absent, each task has the tethers that the realm holds at its start, and has no network when the realm holds none."`
	Devices []string          `json:"devices,omitempty" jsonschema:"The devices of each task of the daemon: words of the realm's devices, as for Spawn and Run. When absent, the tasks have none."`
	Args    []string          `json:"args,omitempty" jsonschema:"What the image runs: the command and its arguments, as for Spawn and Run. When absent, the image's own command runs."`
	Env     map[string]string `json:"env,omitempty" jsonschema:"Environment variables of each task of the daemon, by name, as for Spawn and Run."`
	Workdir string            `json:"workdir,omitempty" jsonschema:"The working directory in which each task of the daemon starts, in place of its realm's, as for Spawn and Run."`
	Serve   []string          `json:"serve,omitempty" jsonschema:"The names that the daemon serves. Each is a label, which is a lower-case letter, then lower-case letters, digits or -, with a letter or a digit last, of at most 63 bytes. The earlier form is still read: a service name, as a realm's names are, of at most 84 bytes. A name appears once, and is not one that the maker bound in the daemon's realm, one that a bind of the realm is below, an inward name of the realm that has a target, or a name that another daemon or a task of the realm serves; with local, only the last of these is checked. Without local, the realm that the daemon is in binds each name, /NAME to ./NAME: its tasks call it, and it may lend it to the realms below it. NewDaemon is refused with already_exists when the realm holds /NAME or a path below it. Each task of the daemon binds a unix socket at /run/sealab/serve/NAME.sock for each name, with mode 0666, and the system calls that socket. serve and cron together are refused. Absent: the daemon serves no name."`
	Local   bool              `json:"local,omitempty" jsonschema:"true makes the names of serve local: the daemon serves ./NAME, and the system makes no bind of it, so no task of the realm calls it until the realm or its maker binds ./NAME. A name that the realm still holds with nothing that serves it is a bind to ./NAME, and reaches the daemon. Its maker reaches it by the path ./REALM/NAME. true with no serve is refused. Absent or false: the realm binds each name."`
	Cron    string            `json:"cron,omitempty" jsonschema:"A schedule in UTC, as cron has it: five fields separated by spaces, minute (0 to 59), hour (0 to 23), day of the month (1 to 31), month (1 to 12) and day of the week (0 to 6, 0 is Sunday), such as 0 3 1 * * for 03:00 UTC on the first of each month. A field is a number, *, a list with commas, a range with -, or a step with / after * or a range. There are no names, no @ forms and no sixth field. When both day fields do not begin with *, a time matches when either day field matches. With cron, the daemon starts no task at once, and starts one at each time that the expression matches. Absent: the daemon starts a task at once, and each time that its task has ended."`
	Secrets []string          `json:"secrets,omitempty" jsonschema:"The secrets that each task of the daemon has, as Spawn takes them. Each start reads them anew, so a new value reaches the next task. Only the host gives them: a task that does gets permission_denied."`
}

type daemonInput struct {
	Daemon string `json:"daemon" jsonschema:"The daemon: its name in its realm, or its id."`
	Realm  string `json:"realm" jsonschema:"The realm that the daemon is in: its name as the caller writes it, or its id."`
}

type daemonStartInput struct {
	Daemon string `json:"daemon" jsonschema:"The daemon: its name in its realm, or its id."`
	Realm  string `json:"realm" jsonschema:"The realm that the daemon is in: its name as the caller writes it, or its id."`
	Now    bool   `json:"now,omitempty" jsonschema:"true starts a task of a daemon with cron at once. When absent or false, such a daemon waits for its next time. A daemon with no cron starts a task at once either way. It changes nothing for a daemon that is not stopped."`
}

type daemonShowInput struct {
	Daemon string `json:"daemon" jsonschema:"The daemon: its name in its realm, or its id."`
	Realm  string `json:"realm" jsonschema:"The realm that the daemon is in: its name as the caller writes it, or its id."`
	Usage  bool   `json:"usage,omitempty" jsonschema:"true asks for memory_bytes and cpu_usec of the daemon: the figures of the daemon with every run of it, as the kernel counts them for the daemon's slice. The system then reads them from the host, so a caller that does not show them leaves this out. When absent or false, the daemon has neither."`
}

type daemonListInput struct {
	Realm string `json:"realm,omitempty" jsonschema:"The realm: its name as the caller writes it, or its id. With realm, List gives the daemons in that realm and in the realms below it. Without realm, List gives every readable daemon."`
}

type daemonOutput struct {
	ID           string            `json:"id" jsonschema:"The daemon's id. Each task of the daemon has it as its parent."`
	Name         string            `json:"name" jsonschema:"The daemon's name in its realm."`
	Realm        string            `json:"realm,omitempty" jsonschema:"The name of the realm that the daemon is in, when the caller made that realm."`
	Image        string            `json:"image" jsonschema:"The full name of the image that the next task of the daemon runs: the one that the realm's word leads to now. Empty when the realm holds no such word."`
	Word         string            `json:"word" jsonschema:"The word of the realm's images that the daemon was made with."`
	Network      string            `json:"network,omitempty" jsonschema:"The word of the realm's networks that the daemon was made with. Absent when it gave none."`
	Devices      []string          `json:"devices,omitempty" jsonschema:"The words of the realm's devices that the daemon was made with. Absent when it gave none."`
	Args         []string          `json:"args,omitempty" jsonschema:"What each task runs. Absent when the daemon gave none."`
	Env          map[string]string `json:"env,omitempty" jsonschema:"The env that the daemon gave, without the realm's. Absent when it gave none."`
	Workdir      string            `json:"workdir,omitempty" jsonschema:"The workdir that the daemon gave, and not the realm's. Absent when it gave none."`
	Tethered     bool              `json:"tethered,omitempty" jsonschema:"true when the daemon's start names no network and its realm holds a tether now: its next task gets the tethers. Only List of /sys/task and ListDaemons give it. Absent otherwise."`
	State        string            `json:"state" jsonschema:"starting: the task of the daemon starts, as the task's own state says, so the names that it serves may not answer yet. running: a task of the daemon runs, or its stop has not landed. waiting: the next task starts at next_at. stopped: daemon stop is in force, and no task starts until daemon start. A task may still run until its stop lands: see task."`
	Serve        []string          `json:"serve,omitempty" jsonschema:"The names that the daemon serves, as NewDaemon took them. Absent for a daemon that serves none."`
	Local        bool              `json:"local,omitempty" jsonschema:"true when the names of serve are local: the system made no bind of them. Absent otherwise."`
	Cron         string            `json:"cron,omitempty" jsonschema:"The daemon's schedule in UTC, as NewDaemon took it. Absent for a daemon with none."`
	NextAt       time.Time         `json:"next_at,omitzero" jsonschema:"When the next task starts, as RFC 3339 text. Present while the daemon waits, and absent when its schedule has no next time. With cron, it is the next time that the expression matches, the time of the next try after a start that failed, or the present time when a time was missed or a start is due now."`
	Task         string            `json:"task,omitempty" jsonschema:"The id of the task that is starting or runs, or whose stop has not landed, also while the state is stopped. Absent when no task of the daemon is live."`
	Starts       int               `json:"starts" jsonschema:"The number of tasks that the daemon started."`
	LastState    string            `json:"last_state,omitempty" jsonschema:"How the last run ended: the state of its task, exited, failed or stopped. A start that failed is a run that failed. Absent before the first run ends."`
	LastExitCode *int              `json:"last_exit_code,omitempty" jsonschema:"The exit status of the last run. Absent when it ended with no status, and before the first run ends."`
	LastEndedAt  time.Time         `json:"last_ended_at,omitzero" jsonschema:"When the system learned that the last run ended, as RFC 3339 text."`
	MemoryBytes  *uint64           `json:"memory_bytes,omitempty" jsonschema:"The resident memory of the processes of the daemon now, in bytes, with the tasks that run in it: as the kernel counts it for the daemon's slice. Only Show with usage gives it. Absent when the host gives none, with no error."`
	CPUUsec      *uint64           `json:"cpu_usec,omitempty" jsonschema:"The processor time that the daemon's runs have used, in microseconds, since the daemon was made, as the kernel counts it for the daemon's slice. Only Show with usage gives it. Absent when the host gives none, with no error."`
	Secrets      []string          `json:"secrets,omitempty" jsonschema:"The secrets that each task of the daemon has, each NAME=SOURCE, and never a value. Absent when the daemon has none."`
}

type daemonListOutput struct {
	Daemons []daemonOutput `json:"daemons" jsonschema:"Each readable daemon, sorted by path. It is empty when there are none."`
}

type daemonStopOutput struct {
	Done bool `json:"done" jsonschema:"true when the system confirms that the task of the daemon has ended, and false when it cannot confirm it: the stop is accepted and goes on, and the daemon starts no other task."`
}

type daemonRemoveOutput struct {
	TasksStopped int  `json:"tasks_stopped" jsonschema:"The number of tasks that were starting or running, which the removal stopped."`
	TasksRemoved int  `json:"tasks_removed" jsonschema:"The number of tasks that had ended, which the removal removed with what they printed."`
	Done         bool `json:"done" jsonschema:"true when every task has ended and everything is gone, and false when the removal is accepted and goes on."`
}

func noDaemon(ref string) error {
	return service.Errorf(service.NotFound, "daemon %s not found", ref)
}

// daemonNamed returns the daemon that ref names in the realm that realm names,
// for caller: a name read first, or an id. With own, it must be one that
// caller acts on, see mayStop, and without, one that it reads, see mayRead.
// Every other daemon answers noDaemon, as one that does not exist.
func (l *Linker) daemonNamed(caller *child, ref, realm string, own bool) (*child, error) {
	if realm == "" {
		return nil, service.Errorf(service.InvalidArgument, "a daemon is named in a realm: give realm")
	}
	x, err := l.realmNamed(caller, realm)
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil, errStopping
	}
	var found *child
	for _, d := range l.realms {
		if d.isDaemon() && d.parent == x && d.part == ref {
			found = d
		}
	}
	if d := l.realms[ref]; found == nil && d.isDaemon() && d.parent == x {
		found = d
	}
	switch {
	case found == nil:
		return nil, noDaemon(ref)
	case own && !mayStop(caller, found):
		return nil, noDaemon(ref)
	case !own && !mayRead(caller, found):
		return nil, noDaemon(ref)
	}
	return found, nil
}

// newDaemon makes a daemon for caller. See NewDaemon.
func (l *Linker) newDaemon(ctx context.Context, caller *child, in daemonNewInput) (daemonOutput, error) {
	if err := checkSecretsCaller(caller, in.Secrets); err != nil {
		return daemonOutput{}, err
	}
	if !validNamePart(in.Name) {
		return daemonOutput{}, service.Errorf(service.InvalidArgument, "%q is not a daemon's name: a lower-case letter, then lower-case letters, digits or \"-\", at most %d bytes", in.Name, maxNamePart)
	}
	if in.Realm == "" {
		return daemonOutput{}, service.Errorf(service.InvalidArgument, "a daemon is in a realm: give realm")
	}
	if in.Image == "" {
		return daemonOutput{}, service.Errorf(service.InvalidArgument, "a daemon needs an image")
	}
	if err := checkEnv("a task", in.Env); err != nil {
		return daemonOutput{}, err
	}
	if err := checkWorkdir(in.Workdir); err != nil {
		return daemonOutput{}, err
	}
	if err := cmp.Or(checkLocal(in.Serve, in.Local), checkServe(in.Serve, in.Cron)); err != nil {
		return daemonOutput{}, err
	}
	var sched *cron.Schedule
	if in.Cron != "" {
		var err error
		if sched, err = cron.Parse(in.Cron); err != nil {
			return daemonOutput{}, service.Errorf(service.InvalidArgument, "cron: %v", err)
		}
	}
	x, err := l.realmNamed(caller, in.Realm)
	if err != nil {
		return daemonOutput{}, err
	}
	if err := checkDaemonDepth(x.realmPath().Depth(), ""); err != nil {
		return daemonOutput{}, err
	}
	full, err := imageOf(x, in.Image)
	if err != nil {
		return daemonOutput{}, err
	}
	if _, _, err := x.held.load().use(in.Network, in.Devices); err != nil {
		return daemonOutput{}, err
	}
	// Each start reads the values anew. This read refuses a daemon whose
	// starts would all fail.
	refs, _, err := l.loadSecrets(in.Secrets)
	if err != nil {
		return daemonOutput{}, err
	}
	id := l.freeID()
	path, err := x.realmPath().Child(id)
	if err != nil {
		return daemonOutput{}, err
	}
	run := newDaemonRun()
	run.sched = sched
	rec := record{ID: id, Parent: x.name(), Name: in.Name, Word: in.Image, Image: full, Network: in.Network, DeviceWords: in.Devices, Args: in.Args, Env: in.Env, Workdir: in.Workdir, IsDaemon: true, Cron: in.Cron, Serve: slices.Clone(in.Serve), Local: in.Local, Secrets: refs}
	if in.Cron != "" {
		rec.Cron, rec.CronSince = sched.String(), l.clock.Now()
	}
	c := &child{id: id, path: path, dir: filepath.Join(l.dir, id), parent: x, rec: rec, part: in.Name, held: x.held, served: make(chan struct{}), run: run}
	if _, err := l.launch(ctx, caller, c, nil, func(ctx context.Context) error {
		return l.runner.Make(ctx, x.realmPath(), runner.MakeInput{ID: id, Label: &in.Name})
	}); err != nil {
		return daemonOutput{}, err
	}
	l.log.Info("daemon made", slog.String("realm", id), slog.String("name", in.Name), slog.String("parent", x.name()), slog.String("image", full))
	if len(in.Serve) > 0 {
		l.mu.Lock()
		l.refreshHeldLocked(x)
		l.mu.Unlock()
	}
	l.superviseDaemon(c)
	// The daemon is made: a Runner that cannot be read fails nothing, and
	// startsLocked takes the task that it did not give for one that starts.
	runs, _ := l.runsOf(ctx, scopeOf(caller, c), false)
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.daemonAnswer(caller, c, runs), nil
}

// checkDaemonWords refuses the record rec of a daemon in the realm x when x
// does not hold a word that it names.
func checkDaemonWords(x *child, rec record) error {
	if _, err := imageOf(x, rec.Word); err != nil {
		return err
	}
	_, _, err := x.held.load().use(rec.Network, rec.DeviceWords)
	return err
}

// imageOf returns the full name that the word of the images of the realm x
// leads to, or the refusal that Spawn gives.
func imageOf(x *child, word string) (string, error) {
	images := x.held.load().images
	if full, ok := images[word]; ok {
		return full, nil
	}
	list := imageList(images)
	if !validNamePart(word) {
		return "", service.Errorf(service.InvalidArgument, "%s is no word of the realm's images: a daemon runs an image by the realm's word; its images: %s", quotedImage(word), list)
	}
	return "", service.Errorf(service.NotFound, "the realm holds no image %s; its images: %s", word, list)
}

// startsLocked reports whether the present task of d, a daemon with a live
// task, starts: its start is in flight, or runs, the Runner's tasks, gives it as
// starting. A task that runs does not hold is not known to run, so it counts as
// one that starts. A task below another, and a task that ended and whose stop
// has not landed, do not start. The caller holds l.mu.
func (l *Linker) startsLocked(d *child, runs map[string]runner.Task) bool {
	c := l.liveTasksLocked(d)[0]
	if l.launching[c] {
		return true
	}
	run, ok := runs[c.id]
	return c.parent == d && !c.ended && (!ok || run.State == runner.StateStarting)
}

// daemonAnswer is daemonOut with the state starting for a daemon whose task
// starts, as runs, the Runner's tasks in a scope that holds d, and the starts in
// flight say. The caller holds l.mu.
func (l *Linker) daemonAnswer(caller, d *child, runs map[string]runner.Task) daemonOutput {
	out := l.daemonOut(caller, d)
	if out.State == daemonRunning && l.startsLocked(d, runs) {
		out.State = daemonStarting
	}
	return out
}

// daemonOut is the answer about the daemon d for caller, but for the state
// starting, which daemonAnswer gives: see there. The caller holds l.mu.
func (l *Linker) daemonOut(caller, d *child) daemonOutput {
	out := daemonOutput{ID: d.id, Name: d.part, Cron: d.rec.Cron, Word: d.rec.Word, Network: d.rec.Network, Devices: d.rec.DeviceWords, Args: d.rec.Args, Env: d.rec.Env, Workdir: d.rec.Workdir, Serve: d.rec.Serve, Local: d.rec.Local, Secrets: d.rec.Secrets,
		Starts: d.rec.Starts, LastState: d.rec.LastState, LastExitCode: d.rec.LastExit, LastEndedAt: d.rec.LastEndedAt}
	// The image is the one that a start takes now, as startDaemonTask does.
	out.Image = d.held.load().images[d.rec.Word]
	if r := d.inRealm(); inReach(caller, r) {
		b, _ := base(caller)
		out.Realm = r.nameFrom(b)
	}
	live := l.liveTasksLocked(d)
	if len(live) > 0 {
		out.Task = live[0].id
	}
	switch {
	case d.rec.Stopped:
		out.State = daemonStopped
	case len(live) > 0:
		out.State = daemonRunning
	default:
		out.State, out.NextAt = daemonWaiting, d.run.nextAt
		if d.run.sched != nil && !d.run.retry {
			out.NextAt = d.nextCronLocked()
		}
		// A schedule with no next time leaves next_at absent.
		never := d.run.sched != nil && !d.run.retry && out.NextAt.IsZero()
		if d.run.now || !never && out.NextAt.Before(l.clock.Now()) {
			out.NextAt = l.clock.Now()
		}
	}
	return out
}

// listDaemons answers List of NewDaemon's service for caller.
func (l *Linker) listDaemons(ctx context.Context, caller *child, ref string) (daemonListOutput, error) {
	var top *child
	if ref != "" {
		x, err := l.realmNamed(caller, ref)
		if err != nil {
			return daemonListOutput{}, err
		}
		top = x
	}
	scope := readScope(caller)
	if top != nil {
		scope = top.path
	}
	runs, err := l.runsOf(ctx, scope, false)
	if err != nil {
		return daemonListOutput{}, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return daemonListOutput{Daemons: l.daemonsLocked(caller, top, runs)}, nil
}

// daemonsLocked returns the daemons that caller reads, in the realm top and
// below it, or everywhere for a nil top, sorted by path, with runs as daemonAnswer
// takes them. The caller holds l.mu.
func (l *Linker) daemonsLocked(caller, top *child, runs map[string]runner.Task) []daemonOutput {
	var ds []*child
	for _, d := range l.realms {
		if d.isDaemon() && (caller == nil || mayRead(caller, d)) && (top == nil || top.realmPath().Contains(d.path)) {
			ds = append(ds, d)
		}
	}
	slices.SortFunc(ds, func(a, b *child) int { return strings.Compare(a.path.String(), b.path.String()) })
	out := make([]daemonOutput, len(ds))
	for i, d := range ds {
		out[i] = l.daemonAnswer(caller, d, runs)
		out[i].Tethered = d.rec.Network == "" && len(d.held.load().tethers) > 0
	}
	return out
}

// showDaemon answers Show of the daemon service for caller.
func (l *Linker) showDaemon(ctx context.Context, caller *child, in daemonShowInput) (daemonOutput, error) {
	d, err := l.daemonNamed(caller, in.Daemon, in.Realm, false)
	if err != nil {
		return daemonOutput{}, err
	}
	runs, err := l.runsOf(ctx, scopeOf(caller, d), false)
	if err != nil {
		return daemonOutput{}, err
	}
	l.mu.Lock()
	out := l.daemonAnswer(caller, d, runs)
	l.mu.Unlock()
	if !in.Usage {
		return out, nil
	}
	getCtx, cancel := context.WithTimeout(ctx, l.callTimeout)
	defer cancel()
	run, err := l.runner.Get(getCtx, scopeOf(caller, d), d.id, true)
	switch {
	case isNotFound(err):
	case err != nil:
		return daemonOutput{}, err
	case run.State == runner.StateOpen:
		out.MemoryBytes, out.CPUUsec = run.MemoryBytes, run.CPUUsec
	}
	return out, nil
}

// stopDaemon records the stop of the daemon, and then ends its task. The stop
// is final until startDaemon.
//
// A stop that cannot be recorded, as on a full disk, holds while this Linker
// runs, and its task is stopped as stopChild stops it then. The answer says
// so: the next Linker reads a record of a daemon that runs, and starts it.
func (l *Linker) stopDaemon(ctx context.Context, caller *child, in daemonInput) (daemonStopOutput, error) {
	d, err := l.daemonNamed(caller, in.Daemon, in.Realm, true)
	if err != nil {
		return daemonStopOutput{}, err
	}
	l.mu.Lock()
	if d.closing {
		l.mu.Unlock()
		return daemonStopOutput{}, noDaemon(in.Daemon)
	}
	if !d.rec.Stopped || d.run.unrecorded {
		rec := d.rec
		rec.Stopped = true
		err := l.writeRecord(rec)
		if err != nil {
			l.log.Error("a daemon stop cannot be recorded; the daemon is stopped while this Linker runs", slog.String("realm", d.id), slog.Any("error", err))
		}
		d.rec.Stopped, d.run.unrecorded = true, err != nil
	}
	recorded := !d.run.unrecorded
	l.mu.Unlock()
	// A start that began before the record is whole when this returns, and
	// none begins after it.
	d.run.startMu.Lock()
	d.run.startMu.Unlock()
	done, err := l.stopDaemonTasks(ctx, d, func(c *child) service.RealmPath { return scopeOf(caller, c) }, "stopped with daemon "+d.part+" by "+caller.name())
	if !recorded || errors.Is(err, errNotRecorded) {
		then := "a Linker that starts before a stop is recorded starts it again"
		if recorded {
			then = "its task ends for the Linker when the Runner says so"
		}
		return daemonStopOutput{}, unrecorded(done, "daemon "+in.Daemon, then)
	}
	if err != nil {
		return daemonStopOutput{}, err
	}
	return daemonStopOutput{Done: done}, nil
}

// stopDaemonTasks stops each task of d that the Linker serves or whose stop has
// not landed, in the scope that scope gives, and reports whether every stop
// landed. A task that is starting or whose removal has not landed is not
// stopped here, and the answer is false. The error is errNotRecorded when a stop
// could not be recorded, and the Runner was asked for each: see stopChild.
func (l *Linker) stopDaemonTasks(ctx context.Context, d *child, scope func(*child) service.RealmPath, reason string) (bool, error) {
	l.mu.Lock()
	live := l.liveTasksLocked(d)
	var held []*child
	for _, c := range live {
		if l.realms[c.id] == c {
			held = append(held, c)
		}
	}
	l.mu.Unlock()
	done := len(held) == len(live)
	var unrecorded error
	for _, c := range held {
		ok, err := l.stopChild(ctx, c, scope(c), reason)
		if errors.Is(err, errNotRecorded) {
			// The Runner was asked, and the next task is asked too.
			unrecorded, err = err, nil
		}
		if err != nil {
			return false, err
		}
		done = done && ok
	}
	return done, unrecorded
}

// startDaemon ends the stop of the daemon. A daemon with no schedule, or a call
// with now, starts a task with no wait, and the answer says starting. A daemon
// with a schedule else waits for the next time after now. It changes nothing for
// a daemon that is not stopped.
func (l *Linker) startDaemon(ctx context.Context, caller *child, in daemonStartInput) (daemonOutput, error) {
	d, err := l.daemonNamed(caller, in.Daemon, in.Realm, true)
	if err != nil {
		return daemonOutput{}, err
	}
	// As in newDaemon, a Runner that cannot be read fails nothing.
	runs, _ := l.runsOf(ctx, scopeOf(caller, d), false)
	l.mu.Lock()
	defer l.mu.Unlock()
	if d.closing {
		return daemonOutput{}, noDaemon(in.Daemon)
	}
	if err := l.checkLockLocked(caller, d.parent); err != nil {
		return daemonOutput{}, err
	}
	starts := false
	if d.rec.Stopped {
		rec := d.rec
		rec.Stopped = false
		if d.run.sched != nil {
			rec.CronSince = l.clock.Now()
		}
		if err := l.writeRecord(rec); err != nil {
			l.log.Error("a daemon start cannot be recorded", slog.String("realm", d.id), slog.Any("error", err))
			return daemonOutput{}, errNotRecorded
		}
		d.rec.Stopped, d.rec.CronSince = false, rec.CronSince
		// The try after a failed start ends too: it would start a task before
		// the next time.
		starts = d.run.sched == nil || in.Now
		d.run.now, d.run.retry = starts, false
		l.kickLocked(d)
	}
	out := l.daemonAnswer(caller, d, runs)
	// The loop has yet to make the start, so no task shows it.
	if starts && out.State == daemonWaiting {
		out.State, out.NextAt = daemonStarting, time.Time{}
	}
	return out, nil
}

// removeDaemon removes the daemon and its tasks, as removeRealm removes a
// realm.
func (l *Linker) removeDaemon(ctx context.Context, caller *child, in daemonInput) (daemonRemoveOutput, error) {
	d, err := l.daemonNamed(caller, in.Daemon, in.Realm, true)
	if err != nil {
		return daemonRemoveOutput{}, err
	}
	job, err := l.beginCloseWith(d, "removed by "+caller.name(), true, nil, func() (func(), error) { return l.keepServedLocked(d) })
	if err != nil {
		return daemonRemoveOutput{}, err
	}
	if job == nil {
		return daemonRemoveOutput{}, noDaemon(in.Daemon)
	}
	out := daemonRemoveOutput{TasksStopped: job.stopped, TasksRemoved: job.removed}
	out.Done = l.removeNow(ctx, job, scopeOf(caller, d)) == nil
	return out, nil
}

// maxServeName is the most bytes of a served name: a unix socket's path holds
// 107 bytes, and the socket of a name is service.ServeDir, a slash, the name and
// ".sock".
const maxServeName = 107 - len(service.ServeDir) - len("/") - len(".sock")

// checkLocal refuses local with no names to serve.
func checkLocal(serve []string, local bool) error {
	if local && len(serve) == 0 {
		return service.Errorf(service.InvalidArgument, "local goes with serve: it says of the names that are served that the realm binds none")
	}
	return nil
}

// checkServe refuses the names that a daemon or a task serves when they or cron,
// which a daemon alone has, break a rule that reads nothing of the realm: serve
// with cron, a name twice, a name that service.ValidServedName does not
// take, a name of more than maxServeName bytes, and a name of today that is read as a path of two parts.
// beginStart makes the checks that read the realm.
func checkServe(serve []string, cron string) error {
	if len(serve) > 0 && cron != "" {
		return service.Errorf(service.InvalidArgument, "serve and cron together are refused: a daemon with a schedule answers nearly never")
	}
	seen := map[string]bool{}
	for _, name := range serve {
		switch {
		case !service.ValidServedName(name):
			return service.Errorf(service.InvalidArgument, "serve gives %.256q, which is not a service name: %s", name, service.ServedNameForm)
		case todayKey(name) != name:
			return service.Errorf(service.InvalidArgument, "serve gives %s, which is read as the path /%s: a daemon or a task serves a name of one part", name, todayKey(name))
		case len(name) > maxServeName:
			return service.Errorf(service.InvalidArgument, "serve gives a name of %d bytes: a served name has at most %d bytes, so that its socket path in the task fits the 107 bytes of a unix socket's path", len(name), maxServeName)
		case seen[name]:
			return service.Errorf(service.InvalidArgument, "serve gives %s twice", name)
		}
		seen[name] = true
	}
	return nil
}

// checkServeLocked refuses the names that the new daemon or task c serves when
// another daemon or task of its realm serves one. Unless the names are local,
// the realm binds each, and c is refused when the realm holds one already: a
// name that the maker bound, a name that a bind of the realm is below, or an
// inward name that has a target. An inward name with the empty target is a name
// that nothing serves, and c may serve it. The names that the realm binds count
// together toward the bound. The caller holds l.mu.
func (l *Linker) checkServeLocked(c *child) error {
	if len(c.rec.Serve) == 0 {
		return nil
	}
	x := c.parent
	served, taken := l.servedWith(x, true), l.takenLocked(x)
	for _, name := range c.rec.Serve {
		held := slices.Contains(taken, name)
		if !c.rec.Local {
			_, bound := x.rec.Services[name]
			// A server takes each path below its name, so a bind below the
			// name takes it too.
			for key := range x.held.load().bound {
				bound = bound || key != name && under(key, name)
			}
			target, own := x.rec.Own[name]
			held = held || bound || own && target != ""
		}
		if held {
			return service.Errorf(service.AlreadyExists, "the realm holds the name %s", name)
		}
	}
	if c.rec.Local {
		return nil
	}
	return x.rec.Services.checkCount(ownedCount(x.rec.Own, append(slices.Clone(served), c.rec.Serve...)))
}

// keepServedLocked writes, for each name that the daemon or the task d serves
// and that a realm directly below its realm holds, the empty target in the
// inward names of the realm: the name stays when d goes or ends, as a name that
// nothing serves. It writes the realm's record before the caller removes the
// record of d or records its end. A name that no realm below holds goes with d,
// and so does an empty target that an earlier removal kept. It runs under the
// lock that ends or closes d, so that a Bind of a realm below cannot add the
// name between the keep and the close.
// It returns the function that puts the realm's old record back, for a close
// that fails after the keep, or nil. It does nothing for a realm that is being
// removed, whose record holds the intent. The caller holds l.mu.
func (l *Linker) keepServedLocked(d *child) (func(), error) {
	x := d.parent
	// A local name has no bind to keep.
	if len(d.rec.Serve) == 0 || d.rec.Local || l.realms[x.id] != x || x.closing {
		return nil, nil
	}
	own := maps.Clone(x.rec.Own)
	for _, name := range d.rec.Serve {
		held := l.heldBelow(x, name)
		if target, ok := own[name]; !ok && held {
			if own == nil {
				own = map[string]string{}
			}
			own[name] = ""
		} else if ok && target == "" && !held {
			delete(own, name)
		}
	}
	if maps.Equal(own, x.rec.Own) {
		return nil, nil
	}
	old := x.rec.Own
	rec := x.rec
	rec.Own = own
	if err := l.writeRecord(rec); err != nil {
		l.log.Error("the served names cannot be kept in their realm", slog.String("realm", x.id), slog.Any("error", err))
		return nil, errNotRecorded
	}
	x.rec.Own = own
	return func() {
		x.rec.Own = old
		if err := l.writeRecord(x.rec); err != nil {
			l.log.Error("the names of a realm cannot be put back after a removal that failed", slog.String("realm", x.id), slog.Any("error", err))
		}
	}, nil
}

// refreshHeldLocked sets the held set of the realm x from its record and the
// names that its daemons and tasks serve now, so that a name that one began to
// serve or stopped to serve changes what each task of the realm holds. The caller
// holds l.mu.
func (l *Linker) refreshHeldLocked(x *child) {
	h := x.held.load()
	bound, err := realmHeldNames(x.id, x.rec, l.servedIn(x), heldOf(x.parent))
	if err != nil {
		l.log.Error("the names of a realm cannot be resolved after a change of what serves them", slog.String("realm", x.id), slog.Any("error", err))
		return
	}
	x.held.store(bound, h.heldWords, h.volumes...)
}

// makeServeDir makes the directory serve in the task's directory dir, or sets
// its mode when it is there.
func makeServeDir(dir string) error {
	p := filepath.Join(dir, serveName)
	if err := os.Mkdir(p, serveDirMode); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	if info, err := os.Lstat(p); err != nil {
		return err
	} else if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", p)
	}
	return os.Chmod(p, serveDirMode)
}

// emptyDirIn removes everything inside the directory name of the directory
// dir. A task made the content of serve: a link in it is removed, not followed,
// and a directory of a mode that bars the Linker, name itself too, is made
// readable first, with a chmod of the opened directory, so that no link leads
// the chmod elsewhere.
func emptyDirIn(dir, name string) error {
	p := filepath.Join(dir, name)
	parent, err := unix.Open(dir, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return &os.PathError{Op: "open", Path: dir, Err: err}
	}
	defer unix.Close(parent)
	fd, err := openDirAt(parent, name)
	if err != nil {
		return &os.PathError{Op: "open", Path: p, Err: err}
	}
	return emptyAt(fd, p)
}

// removeDir removes the directory of a realm, a daemon or a task, with what a
// task left in its directory serve and with its secrets.
func removeDir(dir string) error {
	// Most have neither directory, and a failure to empty one shows in the
	// removal.
	emptyDirIn(dir, serveName)
	emptyDirIn(dir, secretsName)
	return os.RemoveAll(dir)
}

// emptyAt removes the entries of the directory that fd opens, and closes fd.
func emptyAt(fd int, path string) error {
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	entries, err := f.ReadDir(-1)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		var st unix.Stat_t
		if err := unix.Fstatat(fd, e.Name(), &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			errs = append(errs, &os.PathError{Op: "stat", Path: filepath.Join(path, e.Name()), Err: err})
			continue
		}
		if st.Mode&unix.S_IFMT != unix.S_IFDIR {
			if err := unix.Unlinkat(fd, e.Name(), 0); err != nil && err != unix.ENOENT {
				errs = append(errs, &os.PathError{Op: "remove", Path: filepath.Join(path, e.Name()), Err: err})
			}
			continue
		}
		sub, err := openDirAt(fd, e.Name())
		if err != nil {
			errs = append(errs, &os.PathError{Op: "open", Path: filepath.Join(path, e.Name()), Err: err})
			continue
		}
		if err := emptyAt(sub, filepath.Join(path, e.Name())); err != nil {
			errs = append(errs, err)
			continue
		}
		if err := unix.Unlinkat(fd, e.Name(), unix.AT_REMOVEDIR); err != nil && err != unix.ENOENT {
			errs = append(errs, &os.PathError{Op: "remove", Path: filepath.Join(path, e.Name()), Err: err})
		}
	}
	return errors.Join(errs...)
}

// openDirAt opens the directory name of the directory parent for reading, after
// it adds u+rwx to the mode of the directory. It follows no link: the open of
// the directory with O_PATH refuses one, and the chmod is of the opened
// directory, through its descriptor.
func openDirAt(parent int, name string) (int, error) {
	pfd, err := unix.Openat(parent, name, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	var st unix.Stat_t
	if err := unix.Fstat(pfd, &st); err == nil && st.Mode&0o700 != 0o700 {
		// An O_PATH descriptor takes no fchmod: the chmod goes through its
		// entry in /proc, which is the opened directory and not a path.
		unix.Chmod(fmt.Sprintf("/proc/self/fd/%d", pfd), st.Mode&0o7777|0o700)
	}
	unix.Close(pfd)
	return unix.Openat(parent, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
}

// serving returns begin, a start of the Runner, for a task that serves names:
// it makes the directory serve in the task's own directory, which launch made,
// and asks for the mount of it.
func (l *Linker) serving(begin func(context.Context, service.RealmPath, runner.StartInput) error) func(context.Context, service.RealmPath, runner.StartInput) error {
	return func(ctx context.Context, scope service.RealmPath, in runner.StartInput) error {
		if err := makeServeDir(filepath.Join(l.dir, in.ID)); err != nil {
			return err
		}
		in.Serve = true
		return begin(ctx, scope, in)
	}
}
