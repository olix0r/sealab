package linker

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// launch is what New and Run share once the new child c of caller is drawn: it
// reserves c's name or label and counts a start in flight below c's parent, opens c's
// directory and, when h is not nil, serves h on c's socket, writes c's record,
// and calls begin, which asks the Runner for c's task or for c's realm. It
// keeps c when c's parent is still live, and then, for a task whose record
// holds a span of its life, queues the record of the task's start, the log
// record of startOf. It returns the end
// of c's task when the watch saw it before c entered l.realms; the caller
// acts on it after its log line.
func (l *Linker) launch(ctx context.Context, caller, c *child, h http.Handler, begin func(context.Context) error) (*runner.Task, error) {
	if err := l.beginStart(caller, c); err != nil {
		return nil, err
	}
	// counted is true while this start is in l.launching.
	counted := true
	defer func() {
		if counted {
			l.mu.Lock()
			delete(l.launching, c)
			// The names of a task whose start failed go, but for a name that a
			// realm directly below holds.
			if c.isTask() && len(c.rec.Serve) > 0 {
				// A keep that fails is logged: the start failed anyway.
				l.keepServedLocked(c)
				l.refreshHeldLocked(c.parent)
			}
			// The daemon above c waits while c counts as a start, with no
			// timer. A removal of c that landed before this has woken it too
			// early.
			l.kickLocked(daemonOf(c))
			l.mu.Unlock()
		}
	}()
	// The Linker opens the directory and writes the first record while it
	// holds l.mu.
	l.mu.Lock()
	if err := c.open(h, l.bound(c.id, l.turnsOfLocked(c)), l.log); err != nil {
		l.mu.Unlock()
		l.log.Error("a realm directory cannot open", slog.String("realm", c.id), slog.Any("error", err))
		return nil, err
	}
	// The record comes before the Runner's call, so that no crash leaves a
	// task or a realm that no record names. A realm's record holds the
	// intent to remove until the Runner made the realm: a New that a crash
	// cuts short never answered, so it is no realm, and the next start
	// removes its record and what the Runner made of it. Do not restore such
	// a realm: the Runner may never have made it, and no task of it would
	// start.
	rec := c.rec
	rec.Closing = c.isSlice()
	err := l.writeRecord(rec)
	l.mu.Unlock()
	if err != nil {
		l.log.Error("a record cannot be written", slog.String("realm", c.id), slog.Any("error", err))
		c.close()
		l.dropRecord(c.id)
		return nil, err
	}
	if err := begin(ctx); err != nil {
		l.log.Warn("the Runner did not make it", slog.String("realm", c.id), slog.String("kind", kindOf(c)), slog.Any("error", err))
		if mayHaveStarted(err) {
			// The caller's context may be over, as when a client hangs
			// up during Run, so the removal has its own bound.
			l.closeNow(context.WithoutCancel(ctx), c, "the Runner did not make it", service.RootPath())
		} else if job, _ := l.beginClose(c, "the Runner did not make it", false); job != nil {
			l.dropRecords(job)
		}
		// service.WriteError passes a *service.Error to the caller and
		// turns any other error into "internal".
		return nil, err
	}

	l.mu.Lock()
	ok := l.liveLocked(c.parent)
	var recErr error
	if ok && c.isSlice() {
		// Under the lock, as Bind writes the record.
		if recErr = l.writeRecord(c.rec); recErr != nil {
			l.log.Error("a record cannot be written", slog.String("realm", c.id), slog.Any("error", recErr))
			ok = false
		}
	}
	early, endedEarly := l.early[c.id]
	var start callSpan
	if ok {
		l.realms[c.id] = c
		delete(l.launching, c)
		counted = false
		delete(l.early, c.id)
		// The record of a task's start is made here, under the lock: once
		// the task is in l.realms, the watch can end it and write c.rec,
		// and no read of c.rec outside the lock is safe.
		if c.isTask() {
			start = startOf(c, c.rec)
		}
	}
	l.mu.Unlock()
	// After the unlock, as addLives makes syscalls, and only for a record:
	// addLives looks up the telemetry service for any span it gets. The
	// watch can end the task in between, so the span of a task's life can
	// go before the record of its start.
	if start.start {
		l.spans.addLives([]callSpan{start})
	}
	if recErr != nil {
		l.closeNow(context.WithoutCancel(ctx), c, "its record cannot be written", service.RootPath())
		return nil, errNotRecorded
	}
	if !ok {
		// The Linker closed, or the parent went or ended, while the Runner
		// made c. No caller learns the id, so nothing else can remove it.
		l.closeNow(context.WithoutCancel(ctx), c, "its parent went during its start", service.RootPath())
		return nil, errClosed
	}
	if endedEarly {
		return &early.run, nil
	}
	return nil, nil
}

// beginStart reserves c's name or label below c's parent and counts a start in
// flight, or refuses it: when the parent is not live, when the name or the
// label is taken, at each cap, and at the bound of a realm above c. The caller
// undoes the count.
func (l *Linker) beginStart(caller, c *child) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.liveLocked(c.parent) {
		return errClosed
	}
	// A Bind can have taken a word of a daemon since newDaemon read it. From
	// here on, the daemon is in l.launching, and each Bind sees it.
	if c.isDaemon() {
		if err := checkDaemonWords(c.parent, c.rec); err != nil {
			return err
		}
	}
	if err := l.uniqueLocked(c); err != nil {
		return err
	}
	if err := l.checkServeLocked(c); err != nil {
		return err
	}
	if l.handleOfLocked(c.id) {
		// freeID drew it free; a name or a label that came after took
		// it.
		return service.Errorf(service.Unavailable, "the new id %s is a name or a label now", c.id)
	}
	switch {
	case len(l.launching) >= l.maxStarts:
		return service.Errorf(service.Unavailable, "the Linker's cap of %s is reached", plural(l.maxStarts, "start in flight", "starts in flight"))
	case l.liveCountLocked(nil) >= l.maxRealms:
		return service.Errorf(service.Unavailable, "the Linker's cap of %s is reached; remove a realm or stop a task", plural(l.maxRealms, "live realm or task", "live realms and tasks"))
	}
	if err := l.checkLiveLocked(caller, c); err != nil {
		return err
	}
	// A start below a task is in the realm of that task. A realm below the
	// root has no realm above it.
	x := c.parent
	if x != nil && !x.isRealm() {
		x = x.inRealm()
	}
	if err := l.checkLockLocked(caller, x); err != nil {
		return err
	}
	if c.isRealm() {
		if err := l.checkHeldNameLocked(caller, c); err != nil {
			return err
		}
		if err := l.checkLoanLocked(caller, nil, c.held.load().volumes); err != nil {
			return err
		}
	}
	l.launching[c] = true
	// A task's names are names of its realm from here. A daemon's are once
	// the Runner made it: see newDaemon.
	if c.isTask() && len(c.rec.Serve) > 0 {
		l.refreshHeldLocked(c.parent)
	}
	return nil
}

// checkLiveLocked refuses c, which caller starts, when a realm above it holds
// as many live realms and tasks as its bound or more. It names that realm only
// to a caller that may know it: the host, or a task in that realm or above it.
// The caller holds l.mu.
func (l *Linker) checkLiveLocked(caller, c *child) error {
	for p := c.parent; p != nil; p = p.parent {
		if p.rec.LiveMax == 0 || uint64(l.liveCountLocked(p)) < p.rec.LiveMax {
			continue
		}
		var b *child
		if caller != nil {
			b = caller.inRealm()
		}
		whose := "a realm above the caller's"
		switch {
		case p == b:
			whose = "the caller's realm"
		case caller == nil || b != nil && b.path.Contains(p.path):
			whose = "the realm " + p.nameFrom(b)
		}
		return service.Errorf(service.Unavailable, "a bound on live realms and tasks is reached, which %s has; remove a realm or stop a task", whose)
	}
	return nil
}

// liveCountLocked is what the cap on live realms counts below top, a realm, or
// on the whole host for a nil top: each realm and each task in l.realms that
// has not ended or whose stop has not landed, each start in flight, and what
// each removal holds. A bound of a realm counts the same. The caller holds
// l.mu.
func (l *Linker) liveCountLocked(top *child) int {
	n := l.closing
	if top != nil {
		n = top.closingBelow
	}
	below := func(d *child) bool { return d != top && top.realmPath().Contains(d.path) }
	for _, d := range l.realms {
		if (!d.ended || d.stopPending) && below(d) {
			n++
		}
	}
	for c := range l.launching {
		if below(c) {
			n++
		}
	}
	return n
}

// countClosingLocked adds n to what the removals hold: on the host, and below p,
// the parent of what is removed, and below each realm above p. The caller holds
// l.mu.
func (l *Linker) countClosingLocked(p *child, n int) {
	l.closing += n
	for ; p != nil; p = p.parent {
		p.closingBelow += n
	}
}

// liveTasksLocked returns each task at or below top, a realm, a daemon or nil
// for the root, that the Runner may hold as running: one that is starting, one
// that has not ended, one whose stop has not landed, and one whose removal has
// not landed. The tasks nearest to top come first, and then those with the least
// id. The caller holds l.mu.
func (l *Linker) liveTasksLocked(top *child) []*child {
	set := map[*child]bool{}
	for _, c := range l.realms {
		if !c.ended || c.stopPending {
			set[c] = true
		}
	}
	for c := range l.launching {
		set[c] = true
	}
	for c := range l.removing {
		set[c] = true
	}
	var tasks []*child
	for c := range set {
		if c.isTask() && top.realmPath().Contains(c.path) {
			tasks = append(tasks, c)
		}
	}
	slices.SortFunc(tasks, func(a, b *child) int {
		return cmp.Or(cmp.Compare(a.path.Depth(), b.path.Depth()), strings.Compare(a.id, b.id))
	})
	return tasks
}

// unlanded returns c and the tasks below it whose stop has not landed.
func (l *Linker) unlanded(c *child) []*child {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.DeleteFunc(l.liveTasksLocked(c), func(d *child) bool { return !d.stopPending })
}

// daemonOf returns the daemon that the task c is below, at any depth, or nil.
func daemonOf(c *child) *child {
	p := c.parent
	for p != nil && p.isTask() {
		p = p.parent
	}
	if p.isDaemon() {
		return p
	}
	return nil
}

// uniqueLocked refuses c when a realm of the same parent has c's name, for a
// realm, or a daemon of the same parent has it, for a daemon, or a task of the
// same parent has c's label, for a task. It counts what has entered and what is
// starting, and not what is being removed: a name and a label are free again
// from the start of a removal. It also refuses a name or a label that is an id;
// see handleIsIDLocked. The caller holds l.mu.
func (l *Linker) uniqueLocked(c *child) error {
	if c.taken(l.allLocked()) {
		if c.isSlice() {
			return service.Errorf(service.AlreadyExists, "%s %s already exists", kindOf(c), c.part)
		}
		return service.Errorf(service.AlreadyExists, "task %s already exists", c.label)
	}
	if l.handleIsIDLocked(c) {
		if c.isSlice() {
			return service.Errorf(service.InvalidArgument, "name %s is the id of a realm or a task", c.part)
		}
		return service.Errorf(service.InvalidArgument, "label %s is the id of a realm or a task", c.label)
	}
	return nil
}

// allLocked returns every realm and task that has entered or is starting, and
// the realm sys with what is in it, which l.realms does not hold: it has no
// record. The caller holds l.mu.
func (l *Linker) allLocked() []*child {
	return slices.AppendSeq(slices.Concat(l.system, slices.Collect(maps.Values(l.realms))), maps.Keys(l.launching))
}

// An id names one thing. A lookup reads a name before an id, and a label
// before an id, so a name or a label that equals an id would hide the thing
// of that id from the one who looks it up. So a realm's name and a task's
// label are never the id of a realm or a task that every one who reads the
// name or the label can see, and a new id is never a realm's name or a
// task's label anywhere on the host; see freeID.

// handleIsIDLocked reports whether another realm or task that has entered or
// is starting at or below c's parent has c's name or label as its id, except
// that a realm name skips tasks whose nearest realm is its parent. The caller
// holds l.mu.
//
// A realm's name is read among the realms of its parent: by the host as a
// part of a path, and as one part by each task of the parent that holds
// RealmService. The host can read every task, while a task in the parent can
// read itself and the tasks below it in that same realm. Do not check the tasks directly in the parent: the answer
// would tell a task whether a task beside it has an id.
//
// A task's label is read in its parent, the realm or the task that it runs
// in, by every one who acts on that parent, and each of them sees all that
// is below the parent.
func (l *Linker) handleIsIDLocked(c *child) bool {
	handle, scope := c.label, c.parent.realmPath()
	if c.isSlice() {
		handle = c.part
	}
	if handle == "" {
		return false
	}
	for _, d := range l.allLocked() {
		// The ids of sys are names, which no one gives as an id.
		if d == c || d.id != handle || inSystem(d.path) || !scope.Contains(d.path) {
			continue
		}
		if c.isSlice() && c.parent != nil && d.isTask() && d.inRealm() == c.parent {
			continue
		}
		return true
	}
	return false
}

// handleOfLocked reports whether id is the name of a realm or the label of a
// task anywhere on the host. The caller holds l.mu.
func (l *Linker) handleOfLocked(id string) bool {
	for _, d := range l.allLocked() {
		if d.isSlice() && d.part == id || d.isTask() && d.label == id {
			return true
		}
	}
	return false
}

// freeID draws a new id until it is no realm's name and no task's label, and
// no id that the Linker holds: a realm or a task that has entered or is
// starting, one that has a record, as an ended task, a removal that has
// not landed and a held one have, and one that a record names above it. The
// new record would be written over the old one.
func (l *Linker) freeID() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	for {
		if id := l.drawID(); !l.handleOfLocked(id) && !l.idHeldLocked(id) {
			return id
		}
	}
}

// idHeldLocked reports whether the Linker holds id. The caller holds l.mu.
func (l *Linker) idHeldLocked(id string) bool {
	for _, d := range l.allLocked() {
		if d.id == id {
			return true
		}
	}
	_, err := os.Lstat(l.recordPath(id))
	return l.above[id] || !errors.Is(err, fs.ErrNotExist)
}

// taken reports whether another of others below c's parent has c's name, or
// c's label.
func (c *child) taken(others []*child) bool {
	for _, d := range others {
		if d == c || d.parent != c.parent || d.isDaemon() != c.isDaemon() || d.isRealm() != c.isRealm() {
			continue
		}
		if c.isSlice() && c.part != "" && d.part == c.part || c.isTask() && c.label != "" && d.label == c.label {
			return true
		}
	}
	return false
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// labelAttr is the log attribute of a label. A child with no label logs none.
func labelAttr(label *string) slog.Attr {
	if label == nil {
		return slog.Attr{}
	}
	return slog.String("label", *label)
}

// liveLocked reports whether something can be made below c, or below the root
// for a nil c: the Linker is open, and c is not being removed and is not a
// task that ended. The caller holds l.mu.
func (l *Linker) liveLocked(c *child) bool {
	return !l.closed && (c == nil || !c.closing && !c.ended)
}

// endLater ends the task c, which ended by itself or by a stop of a task above
// it, and stops in the background what still runs below it. See endTask.
func (l *Linker) endLater(c *child, reason string, run *runner.Task) {
	if job, _ := l.endTask(c, reason, run, false, run); job != nil {
		l.retryStop(job, 0)
	}
}

// stopJob is the stop of an ended task in the Runner, which ends every task
// below it that still runs, and leaves each readable.
type stopJob struct {
	// c is the task whose id the Runner stops.
	c *child
	// pending holds the tasks whose stopPending the job clears when the stop
	// lands. It is guarded by Linker.mu.
	pending []*child
}

// endTask ends the task c and what it started, and returns the stop that is
// left to do in the Runner, or nil when there is none or c has ended already.
//
// c stays in l.realms, ended, until a Remove of it or of its realm: its socket
// goes, and it can make and run nothing more. Each task below it, through
// tasks, ends with it and stays. No realm is below a task: a realm that c
// made is below the realm that c is in, and stays. With stop, a Stop ends c itself, and the record of the end
// must be written before anything else happens, or endTask changes nothing and
// returns errNotRecorded. Without it, c ended by itself, and a record that
// cannot be written is only logged: the Runner lists c as ended, and a restore
// reads the end from there.
//
// The stop of the job is one Stop of c in the Runner: it ends c, when stop is
// true, and every task below it that still runs. It ends too a c that the Runner
// does not list, which end says with reasonLost: a list can lack a task that
// runs, so c is pending until that stop lands.
//
// end is the end that the span of c's life states: the Runner's report of it,
// or the Linker's own answer about a task that the Runner lost, or nil for an
// end that the Linker makes with a stop.
func (l *Linker) endTask(c *child, reason string, run *runner.Task, stop bool, end *runner.Task) (*stopJob, error) {
	l.mu.Lock()
	if c.closing || c.ended {
		l.mu.Unlock()
		return nil, nil
	}
	tasks := l.belowTasksLocked(c)
	now := l.clock.Now()
	ended := c.rec
	ended.Ended, ended.EndedAt = true, now
	// The names that a realm below holds are kept before the end is recorded:
	// a restart between the two finds them in the realm.
	undo, err := l.keepServedLocked(c)
	if err != nil && stop {
		l.mu.Unlock()
		return nil, err
	}
	// The record is written under the lock: a removal of c sets closing
	// under the same lock, then writes its intent, and drops the record
	// after its stop. Outside the lock, this write could land after either,
	// and put back a record without the intent, or a record of a task that
	// is gone.
	if err := l.writeRecord(ended); err != nil {
		if stop {
			if undo != nil {
				undo()
			}
			l.mu.Unlock()
			return nil, errNotRecorded
		}
		l.log.Error("the end of a task cannot be written", slog.String("realm", c.id), slog.Any("error", err))
	}
	c.rec.Ended, c.rec.EndedAt, c.ended, c.endedAt = true, now, true, now
	if len(c.rec.Serve) > 0 {
		l.refreshHeldLocked(c.parent)
	}
	if c.parent.isDaemon() {
		l.noteRunEndLocked(c.parent, c, end, now, false)
	}
	lives := []callSpan{lifeOf(c, ended, now, end)}
	for _, d := range tasks {
		rec := d.rec
		rec.Ended, rec.EndedAt = true, now
		if err := l.writeRecord(rec); err != nil {
			l.log.Error("the end of a task cannot be written", slog.String("realm", d.id), slog.Any("error", err))
		}
		d.rec.Ended, d.rec.EndedAt, d.ended, d.endedAt = true, now, true, now
		lives = append(lives, lifeOf(d, rec, now, nil))
	}
	pending := tasks
	if stop || end != nil && end.Reason == reasonLost {
		pending = append(pending, c)
	}
	var job *stopJob
	if len(pending) > 0 {
		job = &stopJob{c: c, pending: pending}
		for _, d := range pending {
			d.stopPending = true
		}
	}
	l.mu.Unlock()

	l.spans.addLives(lives)
	l.closeTask(c, reason, runAttrs(run)...)
	for _, d := range tasks {
		l.closeTask(d, "task "+c.id+" ended")
	}
	holders := []*child{c.parent}
	for _, d := range tasks {
		holders = append(holders, d.parent)
	}
	for _, h := range slices.Compact(holders) {
		l.trimEnded(h)
	}
	l.trimHost()
	return job, nil
}

// belowTasksLocked returns what ends with the task c: each task below it that
// runs. A task below that ended already ended what it started. The caller
// holds l.mu.
//
// A task below c whose own Run has not returned is not in l.realms; it finds
// c ended when it lands, and removes itself.
func (l *Linker) belowTasksLocked(c *child) []*child {
	var tasks []*child
	front := []*child{c}
	for len(front) > 0 {
		p := front[0]
		front = front[1:]
		for _, d := range l.realms {
			if d.parent == p && d.isTask() && !d.ended {
				tasks = append(tasks, d)
				front = append(front, d)
			}
		}
	}
	return tasks
}

// closeTask closes the socket of the ended task c, removes its directory, and
// logs its end with attrs. c stays.
func (l *Linker) closeTask(c *child, reason string, attrs ...any) {
	if err := c.close(); err != nil {
		l.log.Error("a task's socket did not close", slog.String("realm", c.id), slog.Any("error", err))
		return
	}
	l.log.Info("task ended", append([]any{slog.String("realm", c.id), slog.String("label", c.label), slog.String("reason", reason)}, attrs...)...)
}

// trimEnded removes the ended tasks of holder, the realm or the task that they
// run in, that ended first, until it holds maxEndedInRealm.
func (l *Linker) trimEnded(holder *child) {
	l.trim(maxEndedInRealm, "its realm", func(d *child) bool { return d.parent == holder })
}

// trimHost removes the ended tasks of the whole host that ended first, until
// the host holds l.maxEnded. Each removal counts toward the cap on live
// realms and tasks until it lands, so a Runner that does not remove them
// stops new tasks at the cap, and not before.
func (l *Linker) trimHost() {
	l.trim(l.maxEnded, "the host", func(*child) bool { return true })
}

// trim removes the ended tasks that in reports, those that ended first, until
// holder, the text of who holds them, holds keep.
func (l *Linker) trim(keep int, holder string, in func(*child) bool) {
	l.mu.Lock()
	var ended []*child
	for _, d := range l.realms {
		if d.ended && d.isTask() && in(d) {
			ended = append(ended, d)
		}
	}
	l.mu.Unlock()
	if len(ended) <= keep {
		return
	}
	slices.SortFunc(ended, func(a, b *child) int {
		return cmp.Or(a.endedAt.Compare(b.endedAt), strings.Compare(a.id, b.id))
	})
	for _, d := range ended[:len(ended)-keep] {
		l.closeLater(d, fmt.Sprintf("%s holds more than %d ended tasks, and it ended first", holder, keep))
	}
}

// tryStopTask asks the Runner, in scope, for the stop of job. It reports
// whether the stop landed, and clears stopPending of the job's tasks when it
// did. A task that the Runner does not hold is stopped.
func (l *Linker) tryStopTask(ctx context.Context, job *stopJob, scope service.RealmPath) (bool, error) {
	stopCtx, cancel := context.WithTimeout(ctx, l.stopTimeout)
	defer cancel()
	done, err := l.runner.Stop(stopCtx, scope, job.c.id)
	if isNotFound(err) {
		done, err = true, nil
	}
	if err != nil {
		return false, err
	}
	if done {
		l.mu.Lock()
		for _, d := range job.pending {
			d.stopPending = false
			l.kickLocked(daemonOf(d))
		}
		job.pending = nil
		l.mu.Unlock()
	}
	return done, nil
}

// stopUnrecorded asks the Runner, in scope, to stop every task at id and below
// it, for a Stop or a Remove whose record cannot be written, as on a full
// disk. It reports whether the stop landed. An id that the Runner does not
// hold is stopped.
//
// It changes no record and nothing that the Linker holds. Each task ends as
// one that ended by itself, when the Runner says so (see ended), and the
// Runner's own mark says that a stop ended it. So the caller keeps the power
// to stop, and no restart finds a record that states what did not happen. Do
// not end the task in the Linker here: a Linker that restarts before the stop
// lands would serve a task that this one called ended, and a name that a
// realm below holds would go with no record of it in its realm.
func (l *Linker) stopUnrecorded(ctx context.Context, scope service.RealmPath, id string) (bool, error) {
	stopCtx, cancel := context.WithTimeout(ctx, l.stopTimeout)
	defer cancel()
	done, err := l.runner.Stop(stopCtx, scope, id)
	if isNotFound(err) {
		return true, nil
	}
	l.log.Error("a stop cannot be recorded; the Runner was asked to stop all the same", slog.String("realm", id), slog.Bool("done", done), slog.Any("error", err))
	return done, err
}

// unrecorded is the answer of a call that had the Runner stop what, and could
// not record it: see stopUnrecorded. done says whether the stop landed, and
// then tells the rest.
func unrecorded(done bool, what, then string) error {
	landed := "is stopped"
	if !done {
		landed = "is being stopped, and the stop has not landed"
	}
	return service.Errorf(service.Internal, "%s %s, and the Linker cannot record it, as on a full disk: %s", what, landed, then)
}

// retryStop tries the stop of job again in the background, until it lands,
// its task is removed or held, or the Linker closes. tries counts the tries so
// far: with none, the first try is at once. Each try is the Linker's own work,
// so it carries the root's path.
//
// A removal stops the task with everything below it, and takes the job's
// tasks out of Linker.realms, so the job has nothing left to do. A held task
// must not be stopped by its id: see hold.
func (l *Linker) retryStop(job *stopJob, tries int) {
	l.background(func() {
		pause := l.retryFirst
		for {
			if tries > 0 {
				if !l.sleep(pause) {
					return
				}
				pause = nextPause(pause, l.retryMax)
			}
			l.mu.Lock()
			gone := job.c.closing
			l.mu.Unlock()
			if gone {
				return
			}
			tries++
			done, err := l.tryStopTask(l.cascadeCtx, job, service.RootPath())
			if done || l.cascadeCtx.Err() != nil {
				return
			}
			if err == nil {
				err = errNotLanded
			}
			l.log.Warn("the Runner did not stop an ended task's tasks; the Linker tries again",
				slog.String("realm", job.c.id), slog.Int("tries", tries), slog.Any("error", err))
		}
	})
}

// background runs f in the background while the Linker runs, counted in
// l.cascade, and does nothing when the Linker is closed. A record holds what
// f would do, so the next Linker does it.
func (l *Linker) background(f func()) {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	l.cascade.Add(1)
	l.mu.Unlock()
	go func() {
		defer l.cascade.Done()
		f()
	}()
}

// closeJob is the removal of a realm or a task in the Runner. One Stop and one
// Remove of it end every task below it and clear them, so the job holds one
// id. The records of the child and of everything below it stay until the
// removal lands.
type closeJob struct {
	id    string
	label *string
	// below lists what is below, each after everything below it, so that
	// their records go before the record that holds the intent.
	below []string
	// stopped, removed and realms count what the removal takes: the tasks
	// that were starting or running, the tasks that had ended, and the
	// realms.
	stopped, removed, realms int
	// counted is the number of realms and tasks that the job counts in
	// Linker.closing, guarded by Linker.mu: each, live or ended, until the
	// removal lands, and then none. An ended task counts here too: until the
	// Runner confirms the removal, the Runner still holds it.
	counted int
	// parent is the parent of the job's own child, nil for the root: counted
	// is below it.
	parent *child
	// live holds the tasks of the removal that count in Linker.removing until
	// it lands, guarded by Linker.mu.
	live []*child
}

// closeNow removes c and everything below it, and tries once to remove c in
// the Runner, in scope and within ctx. When the try fails, the Linker tries
// again in the background, while it runs. It returns the error of the try,
// or nil when the removal landed or another closer has c.
func (l *Linker) closeNow(ctx context.Context, c *child, reason string, scope service.RealmPath) error {
	job, _ := l.beginClose(c, reason, false)
	if job == nil {
		return nil
	}
	return l.removeNow(ctx, job, scope)
}

// removeNow tries once to remove the child of job in the Runner, in scope and
// within ctx. When the try fails, the Linker tries again in the background,
// while it runs. It returns the error of the try.
func (l *Linker) removeNow(ctx context.Context, job *closeJob, scope service.RealmPath) error {
	err := l.tryRemove(ctx, job, scope)
	if err != nil {
		l.logTry(job, 1, err)
		l.retry(job, 1)
	}
	return err
}

// closeLater removes c and everything below it, and removes c in the Runner in
// the background. See beginClose.
func (l *Linker) closeLater(c *child, reason string) {
	if job, _ := l.beginClose(c, reason, false); job != nil {
		l.retry(job, 0)
	}
}

// beginClose forgets c and everything below it: each realm and task whose
// parent is c, and each below those, and so on. It records the removal
// first, see recordClose, and then closes c and each below it, so that none
// of them is served or named again, also after a restart. It returns the
// removal that is left to do in the Runner, or nil when another closer has c.
//
// With mustRecord, a removal whose intent cannot be written is not begun:
// beginClose changes nothing, removes no record, and returns errNotRecorded.
// Do not remove the record in place of the intent there: the records below
// it would then be held at the next start, with no intent left to remove
// them from. Without mustRecord, the removal goes on through recordClose,
// which then removes those records too, and its error is only logged. Every caller but a Remove
// removes a child that the Runner no longer holds, or never made, or that
// its parent's end or removal takes, and a restore reaches the same end
// again from the Runner's list.
//
// Everything below c must go with it: what is below a removed realm could
// never be named again. Linker.Close does not come here: it removes nothing.
//
// A New or a Run in progress below c finds its parent closing when it lands,
// and removes what it made. The walk cannot find it: it is not in l.realms.
// The comparison by pointer keeps a closer from forgetting another child that
// took the same id afterward.
func (l *Linker) beginClose(c *child, reason string, mustRecord bool) (*closeJob, error) {
	return l.beginCloseWith(c, reason, mustRecord, nil, nil)
}

// beginCloseWith is beginClose, with the end that the span of c's life states
// when c is a task that the Linker has not seen end: the Runner's report of its
// end, or the Linker's own answer about a task that the Runner lost. With nil,
// c ran when it was removed, and the span says so.
//
// It takes a step too, which runs under l.mu, after the
// check that c is not closing and before anything of c's close is recorded or
// set. An error of the step is the error of beginCloseWith, and c is not
// closing then. The step returns the function that undoes it, which runs when
// the write of c's intent fails, or nil. The step is nil for none.
//
// A daemon that serves names keeps them in its realm in the same step, whether
// or not mustRecord, and so does a task that has not ended: a name that a realm
// below holds stays as a name that nothing serves. The held set of its realm is
// refreshed under the same lock, so that no Bind of a realm below sees the name
// after the daemon or the task is closing.
func (l *Linker) beginCloseWith(c *child, reason string, mustRecord bool, end *runner.Task, step func() (func(), error)) (*closeJob, error) {
	l.mu.Lock()
	if c.closing {
		// Whoever set closing closes c and everything below it. close
		// waits for that close, so c is closed when beginClose returns.
		l.mu.Unlock()
		c.close()
		return nil, nil
	}
	serves := !c.isRealm() && len(c.rec.Serve) > 0
	if step == nil && serves && (c.isTask() && !c.ended || c.isDaemon() && !mustRecord) {
		step = func() (func(), error) {
			undo, err := l.keepServedLocked(c)
			if err != nil && !mustRecord {
				// The removal goes on: the name is only not kept.
				return nil, nil
			}
			return undo, err
		}
	}
	var undo func()
	if step != nil {
		var err error
		if undo, err = step(); err != nil {
			l.mu.Unlock()
			return nil, err
		}
	}
	// The record comes before any act, and under the lock: endTask writes
	// c's record under the same lock, and outside it could put back a
	// record without the intent after this one.
	if intent := c.rec; mustRecord {
		intent.Closing = true
		if err := l.writeRecord(intent); err != nil {
			if undo != nil {
				undo()
			}
			l.mu.Unlock()
			l.log.Error("the intent to close cannot be written; the removal is refused", slog.String("realm", c.id), slog.Any("error", err))
			return nil, errNotRecorded
		}
	}
	job := &closeJob{id: c.id, label: c.rec.Label, parent: c.parent}
	// A task that the Linker served and has not seen end ends at its
	// removal, and its life has its span then. A task that ended has had
	// it. A task that is not in l.realms has none: its start did not
	// succeed, so the Linker never served it, and the caller's span of the
	// Run or Spawn states the failure.
	var lives []callSpan
	now := l.clock.Now()
	take := func(d *child, end *runner.Task) {
		if d.isTask() && !d.ended && l.realms[d.id] == d {
			if end == nil {
				end = &runner.Task{State: runner.StateRemoved}
			}
			lives = append(lives, lifeOf(d, d.rec, now, end))
		}
		d.closing = true
		if l.realms[d.id] == d {
			delete(l.realms, d.id)
		}
		if d.isTask() && (!d.ended || d.stopPending) {
			l.removing[d] = true
			job.live = append(job.live, d)
		}
		switch {
		case d.isDaemon():
			l.kickLocked(d)
		case d.isRealm():
			job.realms++
		case d.ended:
			job.removed++
		default:
			job.stopped++
		}
		job.counted++
	}
	take(c, end)
	// The walk follows parent pointers and not l.realms, so it finds a child
	// whose parent's own New or Run has not yet returned.
	var below []*child
	for _, d := range l.realms {
		for p := d.parent; p != nil; p = p.parent {
			if p == c {
				below = append(below, d)
				break
			}
		}
	}
	for _, d := range below {
		take(d, nil)
	}
	slices.SortFunc(below, func(a, b *child) int { return cmp.Compare(b.path.Depth(), a.path.Depth()) })
	for _, d := range below {
		job.below = append(job.below, d.id)
	}
	if !mustRecord {
		l.recordClose(c.rec, job.below)
	}
	l.countClosingLocked(job.parent, job.counted)
	if serves {
		l.refreshHeldLocked(c.parent)
	}
	l.mu.Unlock()

	l.spans.addLives(lives)
	l.closeOne(c, reason)
	for _, d := range below {
		l.closeOne(d, kindOf(c)+" "+c.id+" is removed")
	}
	return job, nil
}

// recordClose records the removal of the child of rec, so that no later Linker
// serves it again. It writes the intent to close into the record: the next
// Linker then removes it in the Runner and drops the records. When the write
// fails, it removes the record in its place, after the record of each child in
// below, which are the ids below rec, each after everything below it: the next
// Linker then stops the task and each child below, which no record names. It
// returns an error when a removal fails too, and a Linker that started after
// that would restore the child, or hold a child below.
//
// Do not only log a failed write: the record would stay without the intent,
// and a Linker that restarts before the removal lands would serve it again.
// Do not leave a record below either: the next Linker holds a record whose
// parent has none, with its task running, and a start that holds a record
// stops nothing that no record names.
func (l *Linker) recordClose(rec record, below []string) error {
	intent := rec
	intent.Closing = true
	err := l.writeRecord(intent)
	if err == nil {
		return nil
	}
	l.log.Error("the intent to close cannot be written; the record goes in its place, with each record below it", slog.String("realm", rec.ID), slog.Any("below", below), slog.Any("error", err))
	for _, id := range append(slices.Clone(below), rec.ID) {
		if err := l.removeRecord(id); err != nil {
			l.log.Error("the record of a closing child can be neither written nor removed", slog.String("realm", id), slog.Any("error", err))
			return err
		}
	}
	return nil
}

// tryRemove asks the Runner, in scope, to stop the child of job and then to
// remove it, which ends and clears every task below it. When the Runner has
// removed it, or has no such child, tryRemove drops the records of job and
// returns nil. A stop that the Runner accepted and has not finished is
// errNotLanded, and nothing is removed yet.
func (l *Linker) tryRemove(ctx context.Context, job *closeJob, scope service.RealmPath) error {
	if err := l.removeInRunner(ctx, scope, job.id); err != nil {
		return err
	}
	l.dropRecords(job)
	l.log.Info("removed in the Runner", slog.String("realm", job.id), labelAttr(job.label), slog.Any("below", job.below))
	return nil
}

// removeInRunner asks the Runner, in scope, to stop id and then to remove it,
// within l.stopTimeout. An id that the Runner does not hold is removed.
//
// A Stop that answers not_found still leads to a Remove: systemd no longer
// holds the slice, as after a reboot or after a Remove that stopped it and
// then did not remove a volume, and the Runner's Remove of such a realm
// removes the volumes that realms at it and below it own, by their label.
func (l *Linker) removeInRunner(ctx context.Context, scope service.RealmPath, id string) error {
	stopCtx, cancel := context.WithTimeout(ctx, l.stopTimeout)
	defer cancel()
	done, err := l.runner.Stop(stopCtx, scope, id)
	switch {
	case isNotFound(err):
	case err != nil:
		return err
	case !done:
		return errNotLanded
	}
	if err := l.runner.Remove(stopCtx, scope, id); err != nil && !isNotFound(err) {
		return err
	}
	return nil
}

// dropRecords drops the records of the children below job, then the record of
// job's own child, which holds the intent. The removal has landed, so they no
// longer count toward the cap.
func (l *Linker) dropRecords(job *closeJob) {
	for _, id := range job.below {
		l.dropRecord(id)
	}
	l.dropRecord(job.id)
	l.mu.Lock()
	l.secretRemovedLocked(job.id)
	l.countClosingLocked(job.parent, -job.counted)
	job.counted = 0
	for _, d := range job.live {
		delete(l.removing, d)
		l.kickLocked(daemonOf(d))
	}
	job.live = nil
	l.mu.Unlock()
}

// retry tries the removal of job again in the background, until it lands or
// the Linker closes. tries counts the tries so far: with none, the first try
// is at once; after one, the first pause comes first. Each try is the
// Linker's own work, so it carries the root's path.
func (l *Linker) retry(job *closeJob, tries int) {
	l.background(func() {
		pause := l.retryFirst
		for {
			if tries > 0 {
				if !l.sleep(pause) {
					return
				}
				pause = nextPause(pause, l.retryMax)
			}
			tries++
			err := l.tryRemove(l.cascadeCtx, job, service.RootPath())
			if err == nil || l.cascadeCtx.Err() != nil {
				return
			}
			l.logTry(job, tries, err)
		}
	})
}

func (l *Linker) logTry(job *closeJob, tries int, err error) {
	l.log.Warn("the Runner did not remove what goes; the Linker tries again",
		slog.String("realm", job.id), labelAttr(job.label), slog.Int("tries", tries), slog.Any("error", err))
}

// nextPause returns the pause after pause: twice as long, to max.
func nextPause(pause, max time.Duration) time.Duration {
	return min(2*pause, max)
}

// sleep waits for d, and reports false when the Linker closes first.
func (l *Linker) sleep(d time.Duration) bool { return sleepIn(l.cascadeCtx, d) }

// sleepIn waits for d, and reports false when ctx ends first.
func sleepIn(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// closeOne closes c, which is already forgotten, and logs the result. It leaves
// c's record.
func (l *Linker) closeOne(c *child, reason string) {
	if err := c.close(); err != nil {
		l.log.Error("a realm directory did not close", slog.String("realm", c.id), slog.Any("error", err))
		return
	}
	l.log.Info(kindOf(c)+" removed", slog.String("realm", c.id), labelAttr(c.rec.Label), slog.String("name", c.part), slog.String("reason", reason))
}

// runAttrs returns the log attributes for a task that ended: its state and,
// when the Runner gave one, its exit status. It returns none for a nil task.
func runAttrs(run *runner.Task) []any {
	if run == nil {
		return nil
	}
	attrs := []any{slog.String("state", run.State)}
	if run.ExitCode != nil {
		attrs = append(attrs, slog.Int("exit_code", *run.ExitCode))
	}
	return attrs
}

// mayHaveStarted reports whether a task or a realm may exist after the
// Runner's Start or Make failed with err. The Linker draws the id at random,
// so one with that id can only be the one that this call asked for, except
// after two answers: already_exists says that one with the id is another's,
// and invalid_argument says that the Runner made nothing. Any other failure,
// such as a lost connection or a context that ended, can follow a start.
func mayHaveStarted(err error) bool {
	var e *service.Error
	if errors.As(err, &e) {
		return e.Code != service.AlreadyExists && e.Code != service.InvalidArgument
	}
	return true
}

// name returns the id of c, or RootRealm for the root.
func (c *child) name() string {
	if c == nil {
		return RootRealm
	}
	return c.id
}

// realmPath returns the path of c, or the root's path for a nil c.
func (c *child) realmPath() service.RealmPath {
	if c == nil {
		return service.RootPath()
	}
	return c.path
}

// The modes of a realm directory and its socket. A process in a task that is
// not root in its container maps to a subordinate uid of the host, and these
// modes let it connect. They stop no host user: the directory above all realm
// directories, at mode 0700, keeps every other host user out. Every process
// in a task therefore holds the task's realm, as docs/realm-contract.md, "The
// socket", says. os.Chmod sets each mode, because the umask would narrow
// what os.Mkdir and net.Listen make.
const (
	realmDirMode = 0o711
	socketMode   = 0o666
	// serveName is the directory of a task that serves names, in the task's
	// directory. Its mode lets a task that runs as another user bind there.
	serveName    = "serve"
	serveDirMode = 0o777
)

// open makes the realm directory and its socket, and serves h on it. The
// socket accepts connections when open returns. A realm, whose h
// is nil, gets the directory and no socket: no process is in it to call one.
//
// os.Mkdir, and not os.MkdirAll, reserves the id: every realm that is open or
// starting has its directory, so a second realm cannot take a live id. A
// realm needs its directory for this alone.
func (c *child) open(h http.Handler, bound func(net.Listener) net.Listener, log *slog.Logger) error {
	if err := os.Mkdir(c.dir, realmDirMode); err != nil {
		return err
	}
	if err := os.Chmod(c.dir, realmDirMode); err != nil {
		os.RemoveAll(c.dir)
		return err
	}
	if h == nil {
		return nil
	}
	if err := c.listen(h, bound, log); err != nil {
		os.RemoveAll(c.dir)
		return err
	}
	return nil
}

// reopen serves h in the directory of a realm that a Linker before this one
// served, or, for a nil h, makes the directory of a realm again. It replaces the socket file that the earlier Linker left, at the
// same path. A task mounts the directory and not the socket file, so it sees
// the new socket; a client opens a connection for each call, so its next
// call reaches it.
//
// It makes the directory again when it is absent. A task whose directory was
// removed cannot see the new one, but the realm keeps its place below its
// parent, which can still stop the task.
func (c *child) reopen(h http.Handler, bound func(net.Listener) net.Listener, log *slog.Logger) error {
	if err := os.Mkdir(c.dir, realmDirMode); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	if info, err := os.Lstat(c.dir); err != nil {
		return err
	} else if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", c.dir)
	}
	if err := os.Chmod(c.dir, realmDirMode); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(c.dir, socketName)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if h == nil {
		return nil
	}
	return c.listen(h, bound, log)
}

// listen makes the socket in c's directory and serves h on it, through the
// listener that bound makes. The server's own errors go to log.
func (c *child) listen(h http.Handler, bound func(net.Listener) net.Listener, log *slog.Logger) error {
	socket := filepath.Join(c.dir, socketName)
	ln, err := net.Listen("unix", socket)
	if err != nil {
		return err
	}
	// The socket file stays when the listener closes: close removes it with
	// the directory, and Linker.Close leaves it for the next Linker.
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	if err := os.Chmod(socket, socketMode); err != nil {
		ln.Close()
		os.Remove(socket)
		return err
	}
	c.ln = ln
	c.srv = NewServer(h, log)
	go func() {
		defer close(c.served)
		c.srv.Serve(bound(ln))
	}()
	return nil
}

// stopServing closes the server and the listener, and waits for Serve to
// return. It leaves the directory and the socket file.
//
// It does not wait for a request in progress. http.Server.Close cancels the
// context of each one, and launch checks that the parent is still live before
// it keeps a new realm or task.
func (c *child) stopServing() {
	c.stopOnce.Do(func() {
		if c.srv == nil {
			// A realm has no server, and neither has a task that
			// ended before this Linker started.
			return
		}
		c.srv.Close()
		// Serve also closes the listener, but perhaps not yet.
		c.ln.Close()
		<-c.served
	})
}

// close stops serving and removes the directory, and with it the socket
// file. Every call waits for the first one to finish and returns its result.
func (c *child) close() error {
	c.closeOnce.Do(func() {
		c.stopServing()
		c.closeErr = removeDir(c.dir)
	})
	return c.closeErr
}

// newID returns idLength random characters of idAlphabet. The id names the
// realm or the task, its directory and its realm on the Runner's tree.
// rand.Text is not used: its alphabet is
// upper case.
func newID() string {
	b := make([]byte, idLength)
	for i := range b {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(idAlphabet))))
		if err != nil {
			panic(err)
		}
		b[i] = idAlphabet[n.Int64()]
	}
	return string(b)
}

func isNotFound(err error) bool {
	var e *service.Error
	return errors.As(err, &e) && e.Code == service.NotFound
}
