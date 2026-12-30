package runner

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"log/slog"
	"sync"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// The Runner learns of a task's start, its end and its removal from systemd's
// signals, keeps the changes in a bounded log in memory, and answers Wait from
// that log. A follow of a task's output learns of the task's end from it too.
//
// A signal has no sequence number, so the Runner lists the realm units after
// each subscription and reconciles what it knew with what it finds. A clean
// exit is unloaded about 100 ms after the process ends, so an event carries
// the exit status that the signal gave; no later read could find it.

const (
	// MaxWaitSeconds is the longest that Wait holds a call.
	MaxWaitSeconds = 60

	// defaultLogSize bounds the event log. Each task makes three events: it
	// runs, it ends, and it is removed. The Linker caps the live realms at
	// 128 by default, so 4096 events hold the events of every realm that the
	// Linker allows ten times over, and a reader that falls behind by a
	// burst of that size still loses nothing. An entry is a path, a label
	// and a few words, at most some hundred bytes, so the log stays under a
	// megabyte.
	defaultLogSize = 4096

	// maxAnswerEvents bounds the events of one answer of Wait, so that an
	// answer stays far below the 1 MiB that the Linker reads of one. A
	// reader with more after its cursor gets them in the next answer.
	maxAnswerEvents = 512

	// resubscribePause and resubscribeMax bound the pause between two tries
	// to subscribe or to list after a failure.
	resubscribePause = time.Second
	resubscribeMax   = 30 * time.Second
	// listTimeout bounds the listing of a reconcile.
	listTimeout = 10 * time.Second
)

// Change is one change of a unit, as a signal of systemd reports it. A field
// that the signal did not carry is zero.
type Change struct {
	Unit string
	// Active is the unit's new ActiveState.
	Active string
	// ExecCode and ExecStatus are the ExecMainCode and ExecMainStatus of a
	// service whose main process ended. ExecCode is 0 while it runs.
	ExecCode   int32
	ExecStatus int32
	// Removed reports that systemd unloaded the unit.
	Removed bool
	// Reloading is systemd's signal Reloading, in a change of no unit: true
	// when a reload of every unit begins, and false when it has ended.
	Reloading *bool
	// Synced is the mark of Subscription.Sync, in a change of no unit.
	Synced bool
}

// Watcher reports the changes of systemd's units.
type Watcher interface {
	// Watch subscribes to the changes of every unit that owns reports
	// true for. Nothing tells what changed between two subscriptions.
	Watch(ctx context.Context, owns func(unit string) bool) (Subscription, error)
}

// Subscription is one subscription to the changes of systemd's units.
type Subscription struct {
	// Changes holds the changes in the order in which systemd sent them.
	// It closes when the ctx of Watch ends or when the subscription
	// breaks.
	Changes <-chan Change
	// Sync puts a change with Synced into Changes after every change that
	// systemd sent before Sync was called. A reader that reads up to the
	// mark has seen each signal of a reload that began before Sync.
	Sync func(ctx context.Context) error
}

// Event is one change of a task as a client sees it.
type Event struct {
	ID       string  `json:"id" jsonschema:"The task's id: 1 to 32 lower-case letters and digits."`
	Parent   string  `json:"parent,omitempty" jsonschema:"The id of the task or of the realm with no task that the task is directly below. It is absent when that one is outside the scope of the call, and for a task that the root started."`
	Label    *string `json:"label,omitempty" jsonschema:"The label that the starter gave the task, a name for people. It is absent when the starter gave none."`
	State    string  `json:"state" jsonschema:"One of five values. running: the container runs. exited: the container ended with status 0. failed: the container ended with another status, was killed, could not start, or lost the sealab-tether that carried it. stopped: a Stop or a Remove ended the task. removed: the task is gone, with what it printed: Remove cleared it."`
	ExitCode *int    `json:"exit_code,omitempty" jsonschema:"The exit status of the task's end: 0 for exited, and the container's own status for failed or stopped, such as 137 when it was killed with SIGKILL, as at a stop or at the memory limit. It is absent for running and removed; when a signal ended the task's own process, so that it has no status; and for a task that a stop ended before its container ran."`
	Reason   string  `json:"reason,omitempty" jsonschema:"Why the task ended, in an event of an end, one of three values. self: the task ended by itself: its command exited, or it crashed, or the kernel killed it, also at the memory limit. stopped: a Stop or a Remove ended it, of the task itself or of a task above it, while it was starting or running; the state is then stopped. tether: the sealab-tether that carried the task was killed or failed, or never ran, or the network of a task that started detached ended while the task ran; the state is then failed, with no exit status. It is absent for running and removed."`
}

// WaitInput is the body of Wait.
type WaitInput struct {
	Cursor         string `json:"cursor,omitempty" jsonschema:"The cursor of the last answer of Wait, as it was given. Absent: from now."`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty" jsonschema:"How long to hold the call when no event is ready, in whole seconds, from 0 to 60. Absent or 0: answer at once."`
}

// WaitOutput is the answer of Wait.
type WaitOutput struct {
	Events  []Event `json:"events" jsonschema:"The changes of tasks in the scope of the call after the cursor, oldest first. It is empty when the hold time passed with none."`
	Cursor  string  `json:"cursor" jsonschema:"The cursor to give the next call. It is opaque, and valid only in the scope of this call."`
	Dropped int     `json:"dropped" jsonschema:"The number of changes in the scope after the cursor that no event here shows: the log no longer held them, or the Runner could not see them. When it is above 0, read every task again with List."`
}

// entry is one entry of the log. An entry with no state is a loss: a change
// of the task at path that the Runner could not see. A reader in whose scope a
// loss falls counts it as dropped.
type entry struct {
	seq      uint64
	path     service.RealmPath
	label    *string
	state    string
	exitCode *int
	reason   string
}

// tracked is what the Runner knows of one realm's task, from the signals and
// the listings. It lasts until systemd unloads the realm's slice, which is
// after its task's unit: a reconcile then still knows which end it reported.
type tracked struct {
	label *string
	// state is "", starting, running, exited, failed or stopped. "" is a
	// task that Start expects and of which systemd has said nothing yet.
	state string
	// seen says that a signal or a listing showed the task's unit itself
	// starting or running. A unit is inactive before its start job runs,
	// too, so an inactive unit has ended only when it was seen. A listing
	// of a task's slice with no unit gives the state starting, and shows
	// nothing of the unit: do not take that state for seen.
	seen bool
	// execCode and execStatus are the end of the main process, from the
	// signal that comes before the unit's new ActiveState.
	execCode, execStatus int32
	// marked says that a Stop or a Remove marked the task before it ended
	// it; the mark is also a file, which outlives a restart. reason is the
	// reason of the task's end once the log or an answer of Get or List has
	// given it, and endState and endCode are the state and the exit status
	// of that end. None of them changes after: the removal of a stopped task
	// removes the file of the mark, and a signal of the end that the log
	// applies after the removal must still give stopped.
	marked   bool
	reason   string
	endState string
	endCode  *int
}

func (t *tracked) live() bool {
	return t.state == "" || t.state == StateStarting || t.state == StateRunning
}

// events is the log, the knowledge of each realm's task, and the key of the
// cursors. One mutex guards all of it. No call to systemd happens under it,
// so neither a Wait nor the subscriber waits for the other beyond a copy. The
// one file operation under it is on the mark of a stop: its read, once for
// each end; its make, once for each task that a stop ends; the write and the
// read of the exit status of a stopped task's clean end; and its removal
// after a stop that systemd did not take.
type events struct {
	mu sync.Mutex
	// epoch names this log, and so this Runner process, in each cursor.
	epoch [epochSize]byte
	aead  cipher.AEAD

	ring  []entry
	first int // the index in ring of the oldest entry
	n     int
	// next is the seq of the next entry. The first entry has seq 1.
	next uint64
	// counts holds, for each realm path, the number of entries appended so
	// far whose path it contains. A cursor keeps the count of its scope,
	// so that dropped counts only the scope's own entries. inRing holds
	// the same count for the entries that the ring still holds. The counts
	// of a path go when nothing of the path is in the ring or tracked; see
	// pruneLocked.
	counts map[service.RealmPath]uint64
	inRing map[service.RealmPath]int

	realms map[service.RealmPath]*tracked
	// making counts, for each realm path, the Starts that are making its
	// task: from before its slice to after its unit, or, for a Start that
	// fails, to after the removal of its slice. A slice with no unit is
	// otherwise a task that exited with status 0, whose unit systemd has
	// unloaded; a reader must not take a task that is being made for one.
	making map[service.RealmPath]int
	// settled counts the Starts that ended. readers counts the readings of
	// systemd's units in progress, and while one is, settledAt holds, for
	// each path, the count at the end of its Start. A reading that began
	// before that end may have listed the slice and not the unit; see
	// startingLocked.
	settled   uint64
	readers   int
	settledAt map[service.RealmPath]uint64
	// reasonOf returns the reason of the end of the task of an id from the
	// file of its mark. The log calls it under mu, when it decides a reason,
	// and Runner.markStopped makes the mark under mu too.
	reasonOf func(id string, killed bool) string
	// keepCode writes the exit status of a stopped task's end into the
	// file of its mark, and codeOf reads it back; the log calls both under
	// mu, when it decides an end.
	keepCode func(id string, code *int) error
	codeOf   func(id string) *int
	// neverRan reports whether the task of an id, whose unit is gone, never
	// ran, from its files. The log calls it under mu, when it decides an end.
	neverRan func(id string) bool
	// names are the Runner's names, by which the log reads a unit's name.
	names names
	// ready is false until the first reconcile of a Runner that watches.
	ready bool
	// lost is true from a failure of the watch, at the end of a subscription
	// or of a listing, to the next reconcile: the log may then miss an end.
	lost bool
	// changed closes at each change of the log, at each task that the log
	// forgets and at each failure of the watch, and is then replaced.
	changed chan struct{}
	// done closes when the Runner closes.
	done chan struct{}
}

func newEvents(size int, ready bool) *events {
	if size <= 0 {
		size = defaultLogSize
	}
	e := &events{
		ring:      make([]entry, size),
		next:      1,
		counts:    map[service.RealmPath]uint64{},
		inRing:    map[service.RealmPath]int{},
		realms:    map[service.RealmPath]*tracked{},
		making:    map[service.RealmPath]int{},
		settledAt: map[service.RealmPath]uint64{},
		ready:     ready,
		changed:   make(chan struct{}),
		done:      make(chan struct{}),
	}
	key := make([]byte, 32)
	rand.Read(key)
	rand.Read(e.epoch[:])
	block, err := aes.NewCipher(key)
	if err != nil {
		panic(err)
	}
	if e.aead, err = cipher.NewGCM(block); err != nil {
		panic(err)
	}
	return e
}

// ev returns the Runner's event log, which it makes at the first use.
func (r *Runner) ev() *events {
	r.evOnce.Do(func() {
		r.evs = newEvents(r.logSize, r.Watcher == nil)
		r.evs.names = r.names
		o := r.outputs()
		r.evs.reasonOf, r.evs.keepCode, r.evs.codeOf, r.evs.neverRan = o.reason, o.keepCode, o.keptCode, o.neverRan
	})
	return r.evs
}

// Close answers every held Wait at once, as if its time had passed, and makes
// every later Wait answer at once. A server calls it when it shuts down, so
// that a held call does not delay the shutdown.
func (r *Runner) Close() {
	e := r.ev()
	e.mu.Lock()
	defer e.mu.Unlock()
	select {
	case <-e.done:
	default:
		close(e.done)
	}
}

// wakeLocked closes changed, and replaces it.
func (e *events) wakeLocked() {
	close(e.changed)
	e.changed = make(chan struct{})
}

// lose tells the log that the watch failed.
func (e *events) lose() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.lost = true
	e.wakeLocked()
}

// over reports whether the task at p has ended or is gone, as the log knows
// it, and returns the channel that closes at the next change. known is false
// while the log cannot tell: before the first reconcile of a Runner that
// watches, and while the watch is lost.
func (e *events) over(p service.RealmPath) (over, known bool, changed <-chan struct{}) {
	e.mu.Lock()
	defer e.mu.Unlock()
	t := e.realms[p]
	return t == nil || !t.live(), e.ready && !e.lost, e.changed
}

// ancestors returns p and every realm above it, the root included.
func ancestors(p service.RealmPath) []service.RealmPath {
	out := []service.RealmPath{p}
	for q, ok := p.Parent(); ok; q, ok = q.Parent() {
		out = append(out, q)
	}
	return out
}

// appendLocked appends an entry for the realm at p, and wakes every Wait. The
// task at p must be tracked: the eviction before the append then prunes no
// count of p or of a realm above it, which the new entry would start again
// from zero. The state of an end is the one that endLocked decided.
func (e *events) appendLocked(p service.RealmPath, label *string, state string, exitCode *int, reason string) {
	if e.n == len(e.ring) {
		old := e.ring[e.first]
		e.ring[e.first] = entry{}
		e.first = (e.first + 1) % len(e.ring)
		e.n--
		for _, q := range ancestors(old.path) {
			e.inRing[q]--
		}
		e.pruneLocked(old.path)
	}
	e.ring[(e.first+e.n)%len(e.ring)] = entry{seq: e.next, path: p, label: label, state: state, exitCode: exitCode, reason: reason}
	e.n++
	e.next++
	for _, q := range ancestors(p) {
		e.counts[q]++
		e.inRing[q]++
	}
	e.wakeLocked()
}

// reasonLocked decides the reason of the end of the task at p, which has
// ended, once: the first of the event of the end and an answer of Get or List
// decides, and each later one gives the same. A task that is not tracked has
// only the file of its mark.
func (e *events) reasonLocked(p service.RealmPath, killed bool) string {
	t := e.realms[p]
	if t != nil && t.reason != "" {
		return t.reason
	}
	reason := ReasonSelf
	switch {
	case t != nil && t.marked:
		reason = ReasonStopped
	case e.reasonOf != nil:
		reason = e.reasonOf(p.Last(), killed)
	}
	if t != nil {
		t.reason = reason
	}
	return reason
}

// endLocked decides the end of the task at p, which has ended, once, as
// reasonLocked decides its reason: the state and the exit status that it
// gives are those of the first of the event of the end and an answer of Get or
// List, and each later one gives the same. observed and code are what systemd
// shows of the end.
//
// A task that a stop ended is stopped, whatever its container's status. Its
// status is the container's when the unit failed with one, or when the log saw
// the status of a clean end; a unit that ended clean is unloaded at once, and
// a task that a stop ended before its container ran has none. The status of a
// clean end goes into the file of the mark when the end is decided, so that a
// Runner that starts later gives it too.
//
// A task with the reason tether is failed, with no status, and so is a task
// whose unit is gone and that never ran (see outputs.neverRan). Any other task
// that ended clean by itself is exited, with status 0: systemd unloads only a
// unit that it counts as clean, and the unit's main process, conmon or
// sealab-tether, gets no signal that it counts as clean but at a stop or from
// outside.
func (e *events) endLocked(p service.RealmPath, observed string, code *int) (string, *int, string) {
	t := e.realms[p]
	if t != nil && t.endState != "" {
		return t.endState, t.endCode, t.reason
	}
	// The main process did not exit: a signal ended it, which systemd counts
	// as clean for some signals, or it never ran.
	killed := observed == StateFailed && code == nil || t != nil && t.execCode != 0 && t.execCode != cldExited
	// A unit that is gone ended clean only when its monitor ran. Do not read
	// each slice with no unit as a clean end: a Runner that ends between the
	// slice and the unit of a Start leaves one.
	if observed == StateExited && e.neverRan != nil && e.neverRan(p.Last()) {
		killed = true
	}
	reason := e.reasonLocked(p, killed)
	state := observed
	if reason == ReasonTether {
		state, code = StateFailed, nil
	} else if reason == ReasonStopped {
		state = StateStopped
		if observed == StateExited {
			code = nil
			switch {
			case t != nil && t.execCode != 0:
				code = exitOf(t.execCode, t.execStatus)
				if e.keepCode != nil {
					// A failed write loses the status at the next
					// start, and nothing else.
					e.keepCode(p.Last(), code)
				}
			case e.codeOf != nil:
				code = e.codeOf(p.Last())
			}
		}
	} else if state == StateExited {
		code = exitZero()
	}
	if t != nil {
		t.endState, t.endCode = state, code
	}
	return state, code, reason
}

// end is endLocked for an answer of Get or List.
func (e *events) end(p service.RealmPath, observed string, code *int) (string, *int, string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.endLocked(p, observed, code)
}

// pruneLocked forgets the counts of p and of each realm above it that the ring
// holds no entry of and that holds no tracked task. No live realm loses its
// count: its own task is tracked. The root's count stays.
//
// A count that goes and comes back starts from zero, and a reader whose cursor
// kept the old count then reads no dropped events: the realm was unloaded
// entirely in between, and only an id used twice brings it back.
func (e *events) pruneLocked(p service.RealmPath) {
	for _, q := range ancestors(p) {
		if q.IsRoot() || e.inRing[q] > 0 || e.trackedWithinLocked(q) {
			continue
		}
		delete(e.counts, q)
		delete(e.inRing, q)
	}
}

func (e *events) trackedWithinLocked(q service.RealmPath) bool {
	for p := range e.realms {
		if q.Contains(p) {
			return true
		}
	}
	return false
}

// exitOf returns the exit status of a main process that exited.
func exitOf(code, status int32) *int {
	if code != cldExited {
		return nil
	}
	n := int(status)
	return &n
}

// expect tells the log of a task that Start is about to make, with its label.
// The signals do not carry a label.
func (e *events) expect(p service.RealmPath, label *string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.realms[p] = &tracked{label: label}
}

// forget drops a task that Start expected and that systemd did not start. It
// made no event: it was never seen to run.
func (e *events) forget(p service.RealmPath) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if t, ok := e.realms[p]; ok && (t.state == "" || t.state == StateStarting) {
		delete(e.realms, p)
		e.pruneLocked(p)
		e.wakeLocked()
	}
}

// begin tells the log that a Start makes the task at p, before it makes the
// task's slice. settle tells it that the Start has ended: the task's unit
// exists, or the Start failed and its slice is gone.
func (e *events) begin(p service.RealmPath) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.making[p]++
}

func (e *events) settle(p service.RealmPath) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.making[p]--; e.making[p] <= 0 {
		delete(e.making, p)
	}
	e.settled++
	if e.readers > 0 {
		e.settledAt[p] = e.settled
	}
}

// enter begins a reading of systemd's units, before its listing, and returns
// the count of the Starts that had ended; leave ends the reading.
func (e *events) enter() uint64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.readers++
	return e.settled
}

func (e *events) leave() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.readers--; e.readers == 0 {
		clear(e.settledAt)
	}
}

// startingLocked reports whether a reading that entered at since and that
// listed the slice of the task at p with no unit reads the task as starting:
// a Start makes the task now, or made it while the reading went on. The
// reading then answers as of a moment at which the task was starting, and
// that answer is true. It is not exited: the unit that the listing did not
// hold exists, or the Start failed and its slice goes.
func (e *events) startingLocked(p service.RealmPath, since uint64) bool {
	return e.making[p] > 0 || e.settledAt[p] > since
}

// apply turns one change of a unit into the events that it makes.
func (e *events) apply(c Change) {
	p, isSlice, ok := e.names.parseUnit(c.Unit)
	if !ok || p.IsRoot() {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	t := e.realms[p]
	if c.Removed {
		// The removal of the task's unit changes nothing: its slice holds
		// the realm until a Remove. The slice of a Start that failed goes
		// with no event; forget drops it.
		if isSlice && t != nil && e.making[p] == 0 {
			e.goneLocked(p, t)
		}
		return
	}
	if isSlice {
		return
	}
	if t != nil && c.ExecCode != 0 {
		t.execCode, t.execStatus = c.ExecCode, c.ExecStatus
	}
	switch c.Active {
	case "activating":
		if t == nil {
			t = &tracked{}
			e.realms[p] = t
		}
		t.seen = true
		if t.state == "" {
			t.state = StateStarting
		}
	case "active", "reloading":
		if t == nil {
			t = &tracked{}
			e.realms[p] = t
		}
		t.seen = true
		e.moveLocked(p, t, StateRunning, nil)
	case "failed":
		if t != nil {
			e.moveLocked(p, t, StateFailed, exitOf(t.execCode, t.execStatus))
		}
	case "inactive":
		// A unit is inactive before its start job runs, too. It ended only
		// when it was seen to start, or its main process ended.
		if t != nil && (t.seen || t.execCode != 0) {
			e.moveLocked(p, t, StateExited, exitOf(t.execCode, t.execStatus))
		}
	}
}

// goneLocked records that the slice of the tracked task at p is gone, and
// forgets the task. A task that the log saw makes the event removed. A task
// that the log knew to be live ended unseen first: its end is a loss.
func (e *events) goneLocked(p service.RealmPath, t *tracked) {
	if t.state != "" {
		if t.live() {
			e.appendLocked(p, t.label, "", nil, "")
		}
		e.appendLocked(p, t.label, StateRemoved, nil, "")
	}
	delete(e.realms, p)
	e.pruneLocked(p)
	e.wakeLocked()
}

// moveLocked moves the task of t to state and appends the event, if the move
// is one that a task makes: a task starts once, runs once, and ends once. The
// end that it appends is the one that endLocked decides.
func (e *events) moveLocked(p service.RealmPath, t *tracked, state string, exitCode *int) {
	switch state {
	case StateStarting:
		if t.state == "" {
			t.state = state
		}
		return
	case StateRunning:
		if t.state != "" && t.state != StateStarting {
			return
		}
		t.state = state
		e.appendLocked(p, t.label, state, nil, "")
		return
	}
	if !t.live() {
		return
	}
	state, exitCode, reason := e.endLocked(p, state, exitCode)
	t.state = state
	e.appendLocked(p, t.label, state, exitCode, reason)
}

// reconcileSince compares what the log knows of each realm's task with the
// units that systemd lists, and makes the events of what changed unseen. On the
// first reconcile of a Runner it makes none: nobody holds a cursor yet. Each
// task that the log knew and that is now gone with its slice was removed: it
// makes the event removed, and, when the log knew it to be live, a loss
// before it for its end, which is not known. A reader in whose scope a loss
// falls counts it as dropped.
//
// The units come from a listing that began after the reading entered at since.
// A slice with no unit that a Start made during the reading is a task that is
// starting; see startingLocked.
//
// It holds the lock throughout, so that a Wait sees all of it or none.
func (e *events) reconcileSince(units []Unit, first bool, since uint64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	listed := map[service.RealmPath]*realm{}
	for _, rm := range realmsIn(e.names, units, service.RootPath()) {
		// A realm with no task has no task to track, and makes no event.
		if !rm.noTask() {
			rm.starting = rm.service == nil && e.startingLocked(rm.path, since)
			listed[rm.path] = rm
		}
	}
	for p, t := range e.realms {
		rm, ok := listed[p]
		if !ok {
			// A Start that makes the task may not yet have made its
			// slice when the units were listed.
			if e.making[p] > 0 {
				continue
			}
			if first {
				if t.state != "" {
					delete(e.realms, p)
					e.pruneLocked(p)
				}
				continue
			}
			if t.state != "" {
				e.goneLocked(p, t)
			}
			continue
		}
		task := rm.task(service.RootPath())
		if t.label == nil {
			t.label = task.Label
		}
		t.seen = t.seen || rm.service != nil && rm.service.Active != "inactive"
		e.settleLocked(p, t, task, first)
	}
	for p, rm := range listed {
		if _, ok := e.realms[p]; ok {
			continue
		}
		task := rm.task(service.RootPath())
		t := &tracked{label: task.Label, seen: rm.service != nil && rm.service.Active != "inactive"}
		e.realms[p] = t
		e.settleLocked(p, t, task, first)
	}
	e.lost = false
	if first && !e.ready {
		e.ready = true
		e.wakeLocked()
	}
}

// settleLocked moves t to the state of the listed task. With quiet, it makes
// no event, and decides no end. A task that started and ended unseen gets
// only its end.
func (e *events) settleLocked(p service.RealmPath, t *tracked, task Task, quiet bool) {
	if quiet {
		if t.state == "" || t.live() {
			t.state = task.State
		}
		return
	}
	e.moveLocked(p, t, task.State, task.ExitCode)
}

// Watch subscribes to systemd's changes of units and keeps the log until ctx
// ends. After each subscription, and after each reload of systemd, it lists
// the realm units and reconciles. It does nothing when the Runner has no
// Watcher.
//
// A reload of systemd unloads every unit and loads it again, and systemd
// sends UnitRemoved for each. The Runner must not take one for a removal: the
// Linker would clear every task on the host, also the tasks that run. So it
// drops every change of a unit during a reload, and lists and reconciles at
// its end, which makes the events of what did change.
//
// systemd answers no call while it reloads, so a listing never lacks a unit
// because of a reload. The changes that come with a listing can still hold
// the UnitRemoved of a reload, and a subscription that begins inside a
// reload gets them with no Reloading true before them. So the Runner
// reconciles only against a listing that it confirms: after the listing, it
// calls Sync and reads the changes up to the mark. A signal Reloading among
// them, true or false, says that a reload overlapped the listing, also one
// that began before the subscription. The Runner then drops the listing and
// the changes that came with it, and lists again once the reload has ended;
// that listing makes the events of what changed. Otherwise it reconciles, and
// then applies the changes that came with the listing, in order. A task moves
// only forward, so nearly every change from before the listing makes no event.
// The exception is the state inactive of a unit before its start job runs: once
// the listing has shown the unit start, that state reads as an end. The Runner
// drops it; see beforeStart.
//
// The first listing that the Runner confirms also sweeps the output
// directory, once; see sweepOutputLocked. That listing is taken under the
// Runner's mu, so that no Start makes a file meanwhile, and the first
// reconcile follows it.
func (r *Runner) Watch(ctx context.Context) {
	if r.Watcher == nil {
		return
	}
	log := r.log()
	w := &watch{r: r, e: r.ev(), log: log, pause: resubscribePause, first: true, sweep: true}
	for ctx.Err() == nil {
		subCtx, cancel := context.WithCancel(ctx)
		sub, err := r.Watcher.Watch(subCtx, r.names.owns)
		if err != nil {
			cancel()
			w.e.lose()
			log.Warn("the Runner cannot subscribe to systemd's signals; it tries again", slog.Any("error", err))
			if !w.sleep(ctx) {
				return
			}
			continue
		}
		w.follow(subCtx, sub)
		cancel()
		w.e.lose()
		if ctx.Err() == nil {
			log.Warn("the subscription to systemd's signals ended; the Runner subscribes again")
		}
	}
}

// watch is the state of Runner.Watch across its subscriptions.
type watch struct {
	r     *Runner
	e     *events
	log   *slog.Logger
	pause time.Duration
	// first is true until the first reconcile, which makes no event.
	first bool
	// sweep is true until the sweep of the output directory has run.
	sweep bool
}

// sleep waits for the pause after a failure, and doubles it up to
// resubscribeMax. It reports false when ctx ends first.
func (w *watch) sleep(ctx context.Context) bool {
	t := time.NewTimer(w.pause)
	defer t.Stop()
	w.pause = min(2*w.pause, resubscribeMax)
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// follow keeps the log from one subscription until it ends or ctx ends.
func (w *watch) follow(ctx context.Context, sub Subscription) {
	// The subscription comes first, so that no change after the listing
	// is lost. A change that comes before the listing waits in the
	// channel.
	reloading := false
	after := "it subscribed"
	listed := false
	for ctx.Err() == nil {
		switch {
		case !listed && !reloading:
			ok, overlapped := w.reconcile(ctx, sub, after, &reloading)
			if !ok {
				return
			}
			if overlapped {
				w.log.Info("a reload of systemd overlapped the listing of the tasks; the Runner lists again after it")
				after = "a reload of systemd"
				continue
			}
			listed = true
			switch {
			case w.first:
				w.log.Info("the Runner watches the tasks")
			case after == "it subscribed":
				w.log.Info("the Runner subscribed again, listed the tasks and reconciled")
			default:
				w.log.Info("systemd reloaded; the Runner listed the tasks and reconciled")
			}
			w.first = false
			w.pause = resubscribePause
		default:
			var c Change
			var open bool
			select {
			case c, open = <-sub.Changes:
			case <-ctx.Done():
				return
			}
			switch {
			case !open:
				return
			case c.Reloading != nil && *c.Reloading:
				reloading = true
			case c.Reloading != nil:
				reloading = false
				listed, after = false, "a reload of systemd"
			case c.Synced:
			case !reloading:
				w.e.apply(c)
			}
		}
	}
}

// reconcile lists the realm units, confirms the listing, and reconciles. It
// reports false when the subscription or ctx ended, and overlapped when a
// reload overlapped the listing, which it then drops. It sets reloading to
// the state of the last signal Reloading that it read. Until the sweep of
// the output has run, it lists under the Runner's mu and sweeps with the
// listing.
func (w *watch) reconcile(ctx context.Context, sub Subscription, after string, reloading *bool) (ok, overlapped bool) {
	for {
		sweep := w.sweep
		if sweep {
			w.r.mu.Lock()
		}
		unlock := func() {
			if sweep {
				w.r.mu.Unlock()
			}
		}
		since := w.e.enter()
		units, err := w.list(ctx)
		if err != nil {
			w.e.leave()
			unlock()
			w.e.lose()
			w.log.Warn("the Runner cannot list the tasks after "+after+"; it tries again", slog.Any("error", err))
			if !w.sleep(ctx) {
				return false, false
			}
			continue
		}
		held, ok := w.confirm(ctx, sub)
		if !ok {
			w.e.leave()
			unlock()
			return false, false
		}
		if reloadIn(held, reloading) {
			w.e.leave()
			unlock()
			return true, true
		}
		if sweep {
			w.sweepOutput(units)
			w.sweep = false
		}
		unlock()
		w.e.reconcileSince(units, w.first, since)
		w.e.leave()
		for i, c := range held {
			if beforeStart(c, held[i+1:]) {
				continue
			}
			w.e.apply(c)
		}
		return true, false
	}
}

// beforeStart reports whether c is the state inactive of a unit that a change
// in later shows started. A unit of a name starts once, and inactive is its
// last state, so that c is the state before its start job ran.
//
// c is among the changes that came with a listing, and the Runner applies them
// after it. A listing that shows the unit starting or running makes the task
// seen, and the state inactive of a seen task is its end: applied, c would
// decide the end of a task that has not yet run, and its real end could not
// change it. systemd sends every state of a unit in order, and the listing
// came before the mark of Sync, so the change of the state that the listing
// showed is in later.
func beforeStart(c Change, later []Change) bool {
	if c.Active != "inactive" {
		return false
	}
	for _, l := range later {
		if l.Unit == c.Unit && l.Active != "" && l.Active != "inactive" {
			return true
		}
	}
	return false
}

// sweepOutput sweeps the output directory with units, a listing that no
// reload overlapped, taken under the Runner's mu, which the caller holds.
func (w *watch) sweepOutput(units []Unit) {
	n, err := w.r.sweepOutputLocked(units)
	switch {
	case err != nil:
		w.log.Warn("the Runner cannot remove the output of tasks that are gone", slog.Int("files", n), slog.Any("error", err))
	case n > 0:
		w.log.Info("the output of tasks that are gone, and the marks of stops that did not happen, removed", slog.Int("files", n))
	}
}

// list lists every realm unit, within listTimeout.
func (w *watch) list(ctx context.Context) ([]Unit, error) {
	listCtx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()
	return w.r.Manager.List(listCtx, w.r.names.patterns(service.RootPath())...)
}

// confirm calls Sync and returns the changes up to its mark. It reports
// false when the subscription ends, when ctx ends, or when Sync fails: a
// subscription whose order cannot be checked is given up, and the next one
// lists again.
func (w *watch) confirm(ctx context.Context, sub Subscription) ([]Change, bool) {
	syncCtx, cancel := context.WithTimeout(ctx, listTimeout)
	err := sub.Sync(syncCtx)
	cancel()
	if err != nil {
		w.log.Warn("the Runner cannot check the order of systemd's signals", slog.Any("error", err))
		return nil, false
	}
	var held []Change
	for {
		select {
		case c, open := <-sub.Changes:
			switch {
			case !open:
				return nil, false
			case c.Synced:
				return held, true
			}
			held = append(held, c)
		case <-ctx.Done():
			return nil, false
		}
	}
}

// reloadIn reports whether changes hold a signal Reloading, and sets
// reloading to the last one.
func reloadIn(changes []Change, reloading *bool) bool {
	found := false
	for _, c := range changes {
		if c.Reloading != nil {
			found, *reloading = true, *c.Reloading
		}
	}
	return found
}

// The cursor is sealed with AES-GCM under a key that each Runner process
// draws at start. It holds the seq up to which the reader has read and the
// count of its scope's entries up to there. Both are numbers of the whole
// host, so they must not reach the reader: the seal hides them, and its
// random nonce makes two cursors of one position differ, so that a reader
// cannot even tell whether anything happened elsewhere. The scope is the
// additional data of the seal, so a cursor opens only in its own scope.
//
// The epoch goes in the clear, before the nonce. A cursor of an earlier
// Runner cannot be checked, because its key is gone, so the epoch alone tells
// it from a cursor of this Runner, and it gets one dropped event and a fresh
// cursor. The epoch tells a reader when the Runner restarted, and nothing of
// other tasks.
const (
	cursorVersion = 1
	epochSize     = 8
	nonceSize     = 12
	sealedSize    = 16 + 16
	cursorSize    = 1 + epochSize + nonceSize + sealedSize
)

var errCursor = service.Errorf(service.InvalidArgument, "the cursor is not one that Wait gave in the scope of this call")

// position is a reader's place in the log: it has read every entry up to seq,
// and count is its scope's count of entries up to there.
type position struct {
	seq, count uint64
}

func (e *events) seal(scope service.RealmPath, pos position) string {
	b := make([]byte, 1+epochSize+nonceSize, cursorSize)
	b[0] = cursorVersion
	copy(b[1:], e.epoch[:])
	rand.Read(b[1+epochSize:])
	var plain [16]byte
	binary.BigEndian.PutUint64(plain[:8], pos.seq)
	binary.BigEndian.PutUint64(plain[8:], pos.count)
	b = e.aead.Seal(b, b[1+epochSize:], plain[:], []byte(scope.String()))
	return base64.RawURLEncoding.EncodeToString(b)
}

// open reads a cursor of scope. It reports stale for a cursor of another
// Runner process.
func (e *events) open(scope service.RealmPath, cursor string) (pos position, stale bool, err error) {
	b, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil || len(b) != cursorSize || b[0] != cursorVersion {
		return position{}, false, errCursor
	}
	if string(b[1:1+epochSize]) != string(e.epoch[:]) {
		return position{}, true, nil
	}
	nonce := b[1+epochSize : 1+epochSize+nonceSize]
	plain, err := e.aead.Open(nil, nonce, b[1+epochSize+nonceSize:], []byte(scope.String()))
	if err != nil {
		return position{}, false, errCursor
	}
	pos = position{binary.BigEndian.Uint64(plain[:8]), binary.BigEndian.Uint64(plain[8:])}
	if pos.seq >= e.next {
		return position{}, false, errCursor
	}
	return pos, false, nil
}

// nowLocked returns the position of a reader of scope that has read everything.
func (e *events) nowLocked(scope service.RealmPath) position {
	return position{e.next - 1, e.counts[scope]}
}

// readLocked returns the events of scope after pos, the number of the scope's
// entries after pos that no event shows, and the position after them.
func (e *events) readLocked(scope service.RealmPath, pos position) ([]Event, int, position) {
	evs := []Event{}
	dropped := 0
	var inScope, taken uint64
	end := pos
	for i := range e.n {
		en := &e.ring[(e.first+i)%len(e.ring)]
		if en.seq <= pos.seq || !scope.Contains(en.path) {
			continue
		}
		inScope++
		if len(evs) == maxAnswerEvents {
			continue
		}
		taken++
		end.seq = en.seq
		if en.state == "" {
			dropped++
			continue
		}
		ev := Event{ID: en.path.Last(), Label: en.label, State: en.state, ExitCode: en.exitCode, Reason: en.reason}
		if parent, ok := en.path.Parent(); ok && !parent.IsRoot() && scope.Contains(parent) {
			ev.Parent = parent.Last()
		}
		evs = append(evs, ev)
	}
	now := e.counts[scope]
	// The scope's entries after pos are now - pos.count, and the ring holds
	// inScope of them; the log lost the rest. A count that was pruned and
	// came back is below the cursor's, and then nothing is known lost.
	if now >= pos.count+inScope {
		dropped += int(now - pos.count - inScope)
	}
	if taken == inScope {
		end = e.nowLocked(scope)
	} else {
		end.count = now - (inScope - taken)
	}
	return evs, dropped, end
}

func (r *Runner) wait(ctx context.Context, in WaitInput) (WaitOutput, error) {
	scope, err := service.Scope(ctx)
	if err != nil {
		return WaitOutput{}, err
	}
	if in.TimeoutSeconds < 0 || in.TimeoutSeconds > MaxWaitSeconds {
		return WaitOutput{}, service.Errorf(service.InvalidArgument, "timeout_seconds is %d, and it must be from 0 to %d", in.TimeoutSeconds, MaxWaitSeconds)
	}
	e := r.ev()
	e.mu.Lock()
	if !e.ready {
		e.mu.Unlock()
		return WaitOutput{}, service.Errorf(service.Unavailable, "the Runner does not yet watch the tasks")
	}
	var pos position
	if in.Cursor == "" {
		pos = e.nowLocked(scope)
	} else {
		p, stale, err := e.open(scope, in.Cursor)
		switch {
		case err != nil:
			e.mu.Unlock()
			return WaitOutput{}, err
		case stale:
			out := WaitOutput{Events: []Event{}, Cursor: e.seal(scope, e.nowLocked(scope)), Dropped: 1}
			e.mu.Unlock()
			return out, nil
		}
		pos = p
	}
	e.mu.Unlock()

	timer := time.NewTimer(time.Duration(in.TimeoutSeconds) * time.Second)
	defer timer.Stop()
	for {
		e.mu.Lock()
		evs, dropped, next := e.readLocked(scope, pos)
		wake := e.changed
		out := WaitOutput{Events: evs, Cursor: e.seal(scope, next), Dropped: dropped}
		e.mu.Unlock()
		if len(evs) > 0 || dropped > 0 || in.TimeoutSeconds == 0 {
			return out, nil
		}
		// Nothing of the scope came: the entries up to next are read.
		pos = next
		select {
		case <-wake:
		case <-timer.C:
			return out, nil
		case <-e.done:
			return out, nil
		case <-ctx.Done():
			return WaitOutput{}, ctx.Err()
		}
	}
}

// bind returns ctx with the end of the Runner added: it ends when ctx ends or
// when the Runner closes.
func (e *events) bind(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		select {
		case <-e.done:
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}
