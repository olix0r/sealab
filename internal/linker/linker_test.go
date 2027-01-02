package linker

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// fakeRunner stands in for the Runner. A task that Start makes is "running"
// until a test changes it.
type fakeRunner struct {
	mu sync.Mutex
	// calls lists each call as "<endpoint> <scope> <id>", in turn.
	calls      []string
	starts     []runner.StartInput
	stops      []string
	checks     [][]string
	checkFault func(text string) error
	// images holds the id of each image that a CheckImage read, by its full
	// name, and tags the ids that tag gave. A name of neither has an id of
	// its own. gone holds the names of images that the host does not have.
	// kept holds the ids of each KeepImages, and imageChecks the names of each
	// CheckImage.
	tags        map[string]string
	gone        map[string]bool
	kept        [][]string
	imageChecks []string
	// makes holds what Make was given, and makeErr, when set, is its
	// answer.
	makes   []runner.MakeInput
	makeErr error
	// limits holds what Limit was given, and limitErr, when set, is its
	// answer. A Limit that fails is recorded too.
	limits   []runner.LimitInput
	limitErr error
	// onLimit, when set, runs at the start of Limit, with no lock held.
	onLimit func(runner.LimitInput)
	// refused holds the ids whose Make the fake refuses, with
	// invalid_argument.
	refused map[string]bool
	// onMake, when set, runs inside Make, with no lock held, before the
	// realm is made.
	onMake func(runner.MakeInput)
	// onRemoveVolume, when set, runs inside RemoveVolume, with no lock held,
	// before the volume is removed.
	onRemoveVolume func(name string)
	// onStart runs inside Start. An error that it returns fails Start, and
	// no run is made.
	onStart func(runner.StartInput) error
	// admits makes Start answer not_found when the realm of its scope is
	// not listed, as the Runner does.
	admits bool
	// runs holds each run that List gives, by id: each whose answer is not
	// an error. An absent id is a run that is gone.
	runs map[string]runAnswer
	// paths holds the realm path of each run that Start made. Stop ends
	// the run and every run below it, as the Runner does.
	paths map[string]service.RealmPath
	// stopErr, when set, is the answer of Stop, and removeErr of Remove.
	// With notDone, Stop answers that the stop is accepted and has not
	// landed, and ends nothing.
	stopErr   error
	removeErr error
	notDone   bool
	// getErr, when set, is the answer of Get.
	getErr error
	// removes lists the ids that Remove cleared.
	removes []string
	// onRemove, when set, runs inside Remove, with the lock held. An error
	// that it returns is the answer of Remove, and nothing is cleared.
	onRemove func(id string) error
	// onStop, when set, runs inside Stop. An error that it returns is the
	// answer of Stop, and the run stays.
	onStop func(id string) error
	// beforeStop, when set, runs at the start of Stop, with no lock held.
	beforeStop func(id string)
	// stopDelay, when set, is how long Stop takes for an id, with no lock
	// held. A Stop whose context ends first fails with unavailable.
	stopDelay func(id string) time.Duration
	// stopCtxErrs holds the error of each Stop's context when it was called.
	stopCtxErrs []error
	// listErr, when set, is the answer of List.
	listErr error
	lists   int
	// events is the log of Wait. dropNext is the dropped count of the
	// next answer, and waitErr, when set, the answer of every Wait.
	// changed closes when any of them changes.
	events   []runner.Event
	dropNext int
	waitErr  error
	waits    int
	changed  chan struct{}
	// volumes is what Volumes answers. owned holds the volumes that each
	// realm owns, by the realm's path.
	volumes []string
	owned   map[string][]string
	// volumesErr, when set, is the answer of Volumes.
	volumesErr   error
	volumesAsked int
	// version is what Version answers: see fakeRunner.Version.
	version func(ctx context.Context) (runner.VersionOutput, error)
	// directories is the directory of the host of each volume of volumes
	// that is made of one, by its name.
	directories map[string]string
	// makeVolumeErr and removeVolumeErr, when set, are the answers of
	// MakeVolume and RemoveVolume, and nothing changes.
	makeVolumeErr   error
	removeVolumeErr error
	// dir is the directory of the realms, and pipes holds the connection that the
	// stand-in for the tether of each attached task took, by the task's id.
	dir   string
	pipes map[string]net.Conn
	// imageEnv is the ENV of each image that CheckImage answers.
	imageEnv []string
}

// tether binds the socket of the attached task id, as the Runner does, unless a
// test bound it, and takes one delivery there, as sealab-tether does. A test gets the
// connection of the caller with pipe.
func (f *fakeRunner) tether(id string) {
	f.mu.Lock()
	dir := f.dir
	f.mu.Unlock()
	ln, err := net.ListenUnix("unixpacket", &net.UnixAddr{Name: filepath.Join(dir, id, runner.TaskSocket), Net: "unixpacket"})
	if err != nil {
		return
	}
	go func() {
		defer ln.Close()
		conn, err := ln.AcceptUnix()
		if err != nil {
			return
		}
		defer conn.Close()
		d, err := takeDelivery(conn)
		if err != nil {
			return
		}
		conn.Write(append([]byte{2, 3, 0, byte(len(id))}, id...))
		if n, err := conn.Read(make([]byte, 8)); err != nil || n != 1 {
			d.client.Close()
			return
		}
		f.mu.Lock()
		if f.pipes == nil {
			f.pipes = map[string]net.Conn{}
		}
		f.pipes[id] = d.client
		f.mu.Unlock()
	}()
}

// pipe returns the connection that the stand-in for the tether of the task id took.
func (f *fakeRunner) pipe(t *testing.T, id string) net.Conn {
	t.Helper()
	var c net.Conn
	waitFor(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		c = f.pipes[id]
		return c != nil
	})
	return c
}

type runAnswer struct {
	run runner.Task
	err error
}

func newFakeRunner() *fakeRunner {
	return &fakeRunner{runs: map[string]runAnswer{}, paths: map[string]service.RealmPath{}, changed: make(chan struct{})}
}

func (f *fakeRunner) Start(_ context.Context, scope service.RealmPath, in runner.StartInput) error {
	f.mu.Lock()
	f.calls = append(f.calls, "Start "+scope.String()+" "+in.ID)
	f.starts = append(f.starts, in)
	onStart := f.onStart
	f.mu.Unlock()
	if onStart != nil {
		if err := onStart(in); err != nil {
			return err
		}
	}
	if in.Listen {
		f.tether(in.ID)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.runs[scope.Last()]; f.admits && !scope.IsRoot() && !ok {
		return service.Errorf(service.NotFound, "the caller's realm is not live")
	}
	f.runs[in.ID] = runAnswer{run: runner.Task{ID: in.ID, Parent: scope.Last(), Label: in.Label, State: "running"}}
	if p, err := scope.Child(in.ID); err == nil {
		f.paths[in.ID] = p
	}
	return nil
}

// Version answers as version says, and with no version it answers as a Runner
// from before Version does.
func (f *fakeRunner) Version(ctx context.Context) (runner.VersionOutput, error) {
	f.mu.Lock()
	answer := f.version
	f.mu.Unlock()
	if answer == nil {
		return runner.VersionOutput{}, service.Errorf(service.NotFound, "not found")
	}
	return answer(ctx)
}

// CheckTethers records the texts, and checkFault, when set, gives its
// answer for each, with no lock held.
func (f *fakeRunner) CheckTethers(_ context.Context, texts []string) error {
	f.mu.Lock()
	f.checks = append(f.checks, slices.Clone(texts))
	fault := f.checkFault
	f.mu.Unlock()
	for _, text := range texts {
		if fault != nil {
			if err := fault(text); err != nil {
				return err
			}
		}
	}
	return nil
}

// Make makes a realm with no run, which List gives as open, as the Runner
// does. It refuses a realm below one that it does not hold, as the Runner
// does.
func (f *fakeRunner) Make(_ context.Context, scope service.RealmPath, in runner.MakeInput) error {
	f.mu.Lock()
	onMake := f.onMake
	f.mu.Unlock()
	if onMake != nil {
		onMake(in)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "Make "+scope.String()+" "+in.ID)
	f.makes = append(f.makes, in)
	if f.makeErr != nil {
		return f.makeErr
	}
	for q, ok := scope, !scope.IsRoot(); ok; q, ok = q.Parent() {
		if a, has := f.runs[q.Last()]; !q.IsRoot() && (!has || a.err != nil) {
			return service.Errorf(service.NotFound, "the caller's realm is not live")
		}
	}
	if f.refused[in.ID] {
		return service.Errorf(service.InvalidArgument, "the fake refuses to make %s", in.ID)
	}
	f.runs[in.ID] = runAnswer{run: runner.Task{ID: in.ID, Parent: scope.Last(), Label: in.Label, State: runner.StateOpen}}
	if p, err := scope.Child(in.ID); err == nil {
		f.paths[in.ID] = p
	}
	return nil
}

// Limit records the limits that it was given.
func (f *fakeRunner) Limit(_ context.Context, scope service.RealmPath, in runner.LimitInput) error {
	f.mu.Lock()
	onLimit := f.onLimit
	f.mu.Unlock()
	if onLimit != nil {
		onLimit(in)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "Limit "+scope.String()+" "+in.ID)
	f.limits = append(f.limits, in)
	return f.limitErr
}

func (f *fakeRunner) limited() []runner.LimitInput {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.limits)
}

func (f *fakeRunner) made() []runner.MakeInput {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.makes)
}

// Stop ends the task id and every task below it that runs, as the Runner
// does, and leaves each listed as stopped.
func (f *fakeRunner) Stop(ctx context.Context, scope service.RealmPath, id string) (bool, error) {
	f.mu.Lock()
	f.calls = append(f.calls, "Stop "+scope.String()+" "+id)
	beforeStop, stopDelay := f.beforeStop, f.stopDelay
	f.mu.Unlock()
	if beforeStop != nil {
		beforeStop(id)
	}
	if stopDelay != nil {
		if d := stopDelay(id); d > 0 {
			select {
			case <-time.After(d):
			case <-ctx.Done():
				return false, service.Errorf(service.Unavailable, "the Runner cannot be reached")
			}
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stops = append(f.stops, id)
	f.stopCtxErrs = append(f.stopCtxErrs, ctx.Err())
	if f.stopErr != nil {
		return false, f.stopErr
	}
	if f.onStop != nil {
		if err := f.onStop(id); err != nil {
			return false, err
		}
	}
	if _, ok := f.runs[id]; !ok || !f.inScopeLocked(scope, id) {
		return false, service.Errorf(service.NotFound, "no task %s", id)
	}
	if f.notDone {
		return false, nil
	}
	top, ok := f.paths[id]
	for other, a := range f.runs {
		p, has := f.paths[other]
		if other != id && (!ok || !has || !top.Contains(p)) {
			continue
		}
		if st := a.run.State; st == runner.StateStarting || st == runner.StateRunning {
			a.run.State, a.run.Reason, a.run.ExitCode = runner.StateStopped, "stopped", ptr(137)
			f.runs[other] = a
		}
	}
	return true, nil
}

// Remove clears id and everything below it, as the Runner does. It refuses a
// task that runs.
func (f *fakeRunner) Remove(ctx context.Context, scope service.RealmPath, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "Remove "+scope.String()+" "+id)
	if f.removeErr != nil {
		return f.removeErr
	}
	if f.onRemove != nil {
		if err := f.onRemove(id); err != nil {
			return err
		}
	}
	a, ok := f.runs[id]
	if !ok || !f.inScopeLocked(scope, id) {
		return service.Errorf(service.NotFound, "no task %s", id)
	}
	if st := a.run.State; st == runner.StateStarting || st == runner.StateRunning {
		return service.Errorf(service.InvalidArgument, "the task %s is %s", id, st)
	}
	f.removes = append(f.removes, id)
	delete(f.runs, id)
	if top, ok := f.paths[id]; ok {
		for other, p := range f.paths {
			if top.Contains(p) {
				delete(f.runs, other)
				delete(f.paths, other)
			}
		}
	}
	return nil
}

// Get answers with the task id when the fake holds it.
// asked returns run as the Runner answers a call that asks for usage or
// not: with no figures unless it asks.
func asked(run runner.Task, usage bool) runner.Task {
	if !usage {
		run.MemoryBytes, run.CPUUsec = nil, nil
	}
	return run
}

func (f *fakeRunner) Get(_ context.Context, scope service.RealmPath, id string, usage bool) (runner.Task, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "Get "+scope.String()+" "+id)
	if f.getErr != nil {
		return runner.Task{}, f.getErr
	}
	a, ok := f.runs[id]
	if !ok || a.err != nil || !f.inScopeLocked(scope, id) {
		return runner.Task{}, service.Errorf(service.NotFound, "no task %s", id)
	}
	return asked(a.run, usage), nil
}

// inScopeLocked reports whether the run id is in scope, as the Runner
// checks for each call. A run that the fake made with no path, which a test
// set, is in every scope. The caller holds f.mu.
func (f *fakeRunner) inScopeLocked(scope service.RealmPath, id string) bool {
	p, ok := f.paths[id]
	return !ok || scope.Contains(p)
}

func (f *fakeRunner) removed() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.removes)
}

// Wait answers from the fake's events. A cursor is the number of events
// read, as text; no cursor is from now.
func (f *fakeRunner) Wait(ctx context.Context, scope service.RealmPath, cursor string, hold int) (runner.WaitOutput, error) {
	f.mu.Lock()
	f.calls = append(f.calls, fmt.Sprintf("Wait %s %d", scope, hold))
	f.waits++
	f.mu.Unlock()
	timer := time.NewTimer(time.Duration(hold) * time.Second)
	defer timer.Stop()
	for {
		f.mu.Lock()
		if f.waitErr != nil {
			err := f.waitErr
			f.mu.Unlock()
			return runner.WaitOutput{}, err
		}
		from := len(f.events)
		if cursor != "" {
			n, err := strconv.Atoi(cursor)
			if err != nil || n > len(f.events) {
				f.mu.Unlock()
				return runner.WaitOutput{}, service.Errorf(service.InvalidArgument, "bad cursor")
			}
			from = n
		}
		out := runner.WaitOutput{Events: slices.Clone(f.events[from:]), Cursor: strconv.Itoa(len(f.events)), Dropped: f.dropNext}
		f.dropNext = 0
		wake := f.changed
		f.mu.Unlock()
		if len(out.Events) > 0 || out.Dropped > 0 || hold == 0 {
			return out, nil
		}
		select {
		case <-wake:
		case <-timer.C:
			return out, nil
		case <-ctx.Done():
			return runner.WaitOutput{}, service.Errorf(service.Unavailable, "the Runner cannot be reached")
		}
	}
}

// emit appends an event of the fake's Wait and wakes every held Wait.
func (f *fakeRunner) emit(ev runner.Event) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, ev)
	f.wakeLocked()
}

// drop makes the next Wait answer one dropped event.
func (f *fakeRunner) drop() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dropNext = 1
	f.wakeLocked()
}

// failWaits makes every Wait answer err, or answer again for a nil err.
func (f *fakeRunner) failWaits(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.waitErr = err
	f.wakeLocked()
}

func (f *fakeRunner) wakeLocked() {
	if f.changed == nil {
		f.changed = make(chan struct{})
	}
	close(f.changed)
	f.changed = make(chan struct{})
}

func (f *fakeRunner) waitCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.waits
}

// List answers with each run whose answer is not an error.
func (f *fakeRunner) List(_ context.Context, scope service.RealmPath, usage bool) ([]runner.Task, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "List "+scope.String())
	f.lists++
	if f.listErr != nil {
		return nil, f.listErr
	}
	runs := []runner.Task{}
	for id, a := range f.runs {
		if a.err == nil && f.inScopeLocked(scope, id) {
			runs = append(runs, asked(a.run, usage))
		}
	}
	slices.SortFunc(runs, func(a, b runner.Task) int { return strings.Compare(a.ID, b.ID) })
	return runs, nil
}

func (f *fakeRunner) Volumes(context.Context) ([]string, map[string]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.volumesAsked++
	if f.volumesErr != nil {
		return nil, nil, f.volumesErr
	}
	return slices.Clone(f.volumes), maps.Clone(f.directories), nil
}

// volumesLocked returns the volumes of the scope: the root's are volumes, and
// a realm's are owned, by the realm's path. The caller holds f.mu.
func (f *fakeRunner) volumesLocked(scope service.RealmPath) []string {
	if scope.IsRoot() {
		return f.volumes
	}
	return f.owned[scope.String()]
}

func (f *fakeRunner) setVolumesLocked(scope service.RealmPath, list []string) {
	if scope.IsRoot() {
		f.volumes = list
		return
	}
	if f.owned == nil {
		f.owned = map[string][]string{}
	}
	f.owned[scope.String()] = list
}

// directoryKey is the key of the directory of a volume in the answer of the
// Runner's Volumes: the name, below the realm's path for one that a realm owns.
func directoryKey(scope service.RealmPath, name string) string {
	if scope.IsRoot() {
		return name
	}
	return scope.String() + "/" + name
}

// MakeVolume adds the name to the volumes of the scope, and answers
// already_exists when it is there, as the Runner does. It answers
// makeVolumeErr, when that is set, and changes nothing.
func (f *fakeRunner) MakeVolume(_ context.Context, scope service.RealmPath, name string, directory *string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	call := "MakeVolume " + scope.String() + " " + name
	if directory != nil {
		call += " of " + *directory
	}
	f.calls = append(f.calls, call)
	if f.makeVolumeErr != nil {
		return f.makeVolumeErr
	}
	list := f.volumesLocked(scope)
	if slices.Contains(list, name) {
		return service.Errorf(service.AlreadyExists, "the scope offers a volume %s already", name)
	}
	f.setVolumesLocked(scope, append(list, name))
	if directory != nil {
		if f.directories == nil {
			f.directories = map[string]string{}
		}
		f.directories[directoryKey(scope, name)] = *directory
	}
	return nil
}

// RemoveVolume takes the name out of the volumes of the scope, and answers
// not_found when it is not there, as the Runner does. It answers
// removeVolumeErr, when that is set, and changes nothing.
func (f *fakeRunner) RemoveVolume(_ context.Context, scope service.RealmPath, name string) error {
	f.mu.Lock()
	onRemove := f.onRemoveVolume
	f.mu.Unlock()
	if onRemove != nil {
		onRemove(name)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "RemoveVolume "+scope.String()+" "+name)
	if f.removeVolumeErr != nil {
		return f.removeVolumeErr
	}
	list := f.volumesLocked(scope)
	i := slices.Index(list, name)
	if i < 0 {
		return service.Errorf(service.NotFound, "the scope offers no volume %s", name)
	}
	f.setVolumesLocked(scope, slices.Delete(list, i, i+1))
	return nil
}

// ownedIn returns the volumes that the realm at scope owns in the Runner.
func (f *fakeRunner) ownedIn(scope string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.owned[scope])
}

func (f *fakeRunner) set(id string, a runAnswer) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs[id] = a
}

func (f *fakeRunner) forget(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.runs, id)
}

// lose forgets the realm id, as forget does, and refuses to make it again,
// so that it goes as a realm that the Runner lost and cannot make again.
func (f *fakeRunner) lose(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.runs, id)
	if f.refused == nil {
		f.refused = map[string]bool{}
	}
	f.refused[id] = true
}

func (f *fakeRunner) started() []runner.StartInput {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.starts)
}

func (f *fakeRunner) callLog() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// running returns the ids of the tasks that run.
func (f *fakeRunner) running() map[string]bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	ids := map[string]bool{}
	for id, a := range f.runs {
		if a.run.State == "running" {
			ids[id] = true
		}
	}
	return ids
}

func (f *fakeRunner) stopped() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.stops)
}

const (
	serviceA = "test.A"
	realmSvc = "/" + RealmService
	taskSvc  = "/" + TaskService
	// spawning binds the system's two services, so that a task in the realm
	// makes realms and runs tasks.
	spawning = `["/` + RealmService + `","/` + TaskService + `"]`
)

// rootHolds is what the root realm holds in these tests, as a bind names it:
// the system's five services and the one service of the system's table.
var rootHolds = []string{RealmService, ServicePath, TaskService, VersionPath, VolumeService, serviceA}

// rootShows is rootHolds as GET / of the root lists it, in order.
var rootShows = []string{sysRealm, sysService, sysTask, sysVersion, sysVolume, serviceA}

// answering is a stand-in upstream service that names itself in its answer.
// It answers GET /<name> with a description.
func answering(name string) http.Handler { return answeringWith(name, description(name)) }

// stating is answering for a service whose description states protocol.
func stating(name, protocol string) http.Handler {
	return answeringWith(name, strings.Replace(description(name), `,"description"`, `,"protocol":"`+protocol+`","description"`, 1))
}

func answeringWith(name, desc string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.EscapedPath() == "/"+name {
			fmt.Fprint(w, desc)
			return
		}
		fmt.Fprintf(w, `{"service":%q,"path":%q}`, name, r.URL.EscapedPath())
	})
}

// fakeHost is servers like those of the realm sys, which a test sets while the
// Linker serves. The root holds the name of each, as it holds /telemetry, and
// the names below telemetry/ are those of the unit of the telemetry service.
type fakeHost struct {
	mu sync.Mutex
	s  map[string]http.Handler
	// sockets holds the socket of each server that delivery set.
	sockets map[string]string
	// faults are the values with which the next deliveries panic.
	faults []any
	l      *Linker
	// made are the children of sys of the last change, and own the binds of the
	// root that the Linker has with no fakeHost.
	made []*child
	own  map[string]string
}

func hostOf(s map[string]http.Handler) *fakeHost {
	s = maps.Clone(s)
	if s == nil {
		s = map[string]http.Handler{}
	}
	return &fakeHost{s: s}
}

// hosts holds the fakeHost of each Linker of the tests.
var hosts sync.Map

func hostIn(l *Linker) *fakeHost {
	h, _ := hosts.Load(l)
	return h.(*fakeHost)
}

func (f *fakeHost) addTo(l *Linker) {
	hosts.Store(l, f)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.l, f.made, f.own = l, nil, l.rootBinds
	f.change()
	if f.s[TelemetryWritePath] != nil {
		l.spans.dial = f.Delivery
	}
}

// change puts the names of f in sys and in the root. The caller holds f.mu.
func (f *fakeHost) change() {
	l := f.l
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.system = slices.DeleteFunc(slices.Clone(l.system), func(c *child) bool { return slices.Contains(f.made, c) })
	kept := len(l.system)
	bound := maps.Clone(l.root.held.load().bound)
	for left := range l.rootBinds {
		delete(bound, left)
	}
	l.rootBinds = maps.Clone(f.own)
	var names, telemetry []string
	for _, name := range slices.Sorted(maps.Keys(f.s)) {
		if f.s[name] == nil {
			continue
		}
		if half, ok := strings.CutPrefix(name, "telemetry/"); ok {
			telemetry = append(telemetry, half)
			l.rootBinds["telemetry"] = systemBinds["telemetry"]
			continue
		}
		names = append(names, name)
		l.rootBinds[name] = "zztests/" + name
	}
	sys := l.system[0]
	// The servers of the tests are beside those of sys, so that no listing of sys
	// has them.
	beside := l.systemChild(nil, "zztests", nil)
	beside.path = sys.path
	l.systemChild(beside, "tests", &systemServer{dial: f.Delivery}, names...)
	if len(telemetry) > 0 {
		l.systemChild(l.systemChild(sys, "telemetry", nil), "unit", &systemServer{dial: f.Delivery}, telemetry...)
	}
	f.made = slices.Clone(l.system[kept:])
	l.bindSystem(bound)
	l.root.held.store(bound, l.root.held.load().heldWords)
}

// set replaces the servers.
func (f *fakeHost) set(s map[string]http.Handler) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.s = maps.Clone(s)
	f.change()
}

func (f *fakeHost) put(name string, h http.Handler) {
	f.mu.Lock()
	defer f.mu.Unlock()
	had := f.s[name] != nil
	f.s[name] = h
	if had != (h != nil) {
		f.change()
	}
}

func testTable() *fakeHost {
	return hostOf(map[string]http.Handler{serviceA: answering(serviceA)})
}

// rootRecord is the record of the root of newLinkerAt: the root holds the
// words that the realms of newNamed, newImgs and newI take.
const rootRecord = `{"id":"root-realm","services":null,"images":{"i":"localhost/i","img":"localhost/img","img2":"localhost/img2"}}`

// writeRootRecord writes the record of the root in the state directory, which
// it makes when it is absent.
func writeRootRecord(state, record string) error {
	if err := os.MkdirAll(state, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(state, rootRecordID+".json"), []byte(record), 0o600)
}

func newTestLinker(t *testing.T, fr *fakeRunner, mod func(*Config)) (*Linker, string) {
	t.Helper()
	dir := shortDir(t)
	l, err := newLinkerAt(t, fr, dir, filepath.Join(shortDir(t), "state"), mod)
	if err != nil {
		t.Fatal(err)
	}
	return l, dir
}

// newLinkerAt makes a Linker on the given realm and state directories. In a
// state directory with no record, the root holds the words of rootRecord. Close
// runs at the end of the test.
func newLinkerAt(t *testing.T, fr *fakeRunner, dir, state string, mod func(*Config)) (*Linker, error) {
	t.Helper()
	if es, _ := os.ReadDir(state); len(es) == 0 {
		if err := writeRootRecord(state, rootRecord); err != nil {
			t.Fatal(err)
		}
	}
	cfg := Config{
		system:    testTable(),
		Read:      outputStandIn(),
		Runner:    fr,
		RealmDir:  dir,
		SocketDir: shortDir(t),
		StateDir:  state,
		// The tests close realms with reconcile, and the tests of the
		// watch turn it on.
		noWatch: true,
	}
	if mod != nil {
		mod(&cfg)
	}
	l, err := New(cfg)
	if err != nil {
		return nil, err
	}
	linkers.Store(dir, l)
	fr.mu.Lock()
	fr.dir = dir
	fr.mu.Unlock()
	t.Cleanup(func() {
		// A Close that comes twice must not wait for the drains while the
		// server of the host's socket ends and adds one.
		if l.cascadeCtx.Err() != nil {
			awaitRoot(l)
		}
		l.Close()
		rootServers.Delete(l)
	})
	return l, nil
}

// answer is one HTTP answer.
type answer struct {
	status int
	body   []byte
	header http.Header
}

// caller makes a request of one realm.
type caller func(method, path, body string) (answer, error)

func rootCaller(l *Linker) caller { return rootCallerWith(l, nil) }

// rootCallerWith is rootCaller with the headers of h on each ask and each call.
func rootCallerWith(l *Linker, h http.Header) caller {
	return func(method, path, body string) (answer, error) {
		if id, name, ok := strings.Cut(strings.TrimPrefix(path, "/@"), ":"); ok && strings.HasPrefix(path, "/@") {
			// The description of a name as the realm with the id holds it.
			path, body, method = "/"+ServicePath+"/Describe", jsonOf(describeServiceInput{Service: "/" + name, Realm: id}), http.MethodPost
		}
		if method == http.MethodGet {
			return told(l.root, path)
		}
		return roundTrip(context.Background(), dialRoot(l), method, path, body, h)
	}
}

func socketOf(dir, id string) string { return filepath.Join(dir, id, "sealab.sock") }

func socketCaller(socket string) caller {
	return socketCallerWithin(socket, 10*time.Second)
}

// socketCallerWithin is socketCaller with the time limit of a call.
func socketCallerWithin(socket string, limit time.Duration) caller {
	return func(method, path, body string) (answer, error) {
		// A realm that accepts and never answers fails a test, and does
		// not hang it.
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		defer cancel()
		if method != http.MethodGet {
			return roundTrip(ctx, dialAt(socket), method, path, body, nil)
		}
		conn, err := dialAt(socket)()
		if err != nil {
			return answer{}, err
		}
		conn.Close()
		m := realmAt(socket)
		if m == nil {
			return answer{}, fmt.Errorf("no Linker of the test serves %s", socket)
		}
		return told(m, path)
	}
}

func mustCall(t *testing.T, c caller, method, path, body string) answer {
	t.Helper()
	a, err := c(method, path, body)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return a
}

var idForm = regexp.MustCompile(`^[a-z0-9]{8}$`)

// nameSeq numbers the realms that startTask makes.
var nameSeq atomic.Int64

// startTask makes a realm of a fresh name for c that holds bind, a JSON list
// or object of names or "" for none, runs a task in it, and returns the task's
// id. The task's socket holds the realm's names.
func startTask(t *testing.T, c caller, bind string) string {
	t.Helper()
	return startTaskAs(t, c, bind, newWords)
}

// startTaskBelow is startTask for a caller that is a task, whose realm holds
// the realm that it makes.
func startTaskBelow(t *testing.T, c caller, bind string) string {
	t.Helper()
	return startTaskAs(t, c, bind, newWordsBelow)
}

func startTaskAs(t *testing.T, c caller, bind string, newRealm func(*testing.T, caller, string, ...string) string) string {
	t.Helper()
	name := fmt.Sprintf("r%d", nameSeq.Add(1))
	body := `{"name":"` + name + `"`
	if bind != "" {
		body += `,"bind":` + bind
	}
	newRealm(t, c, body+`}`, "img", "img2")
	return spawnIn(t, c, `{"realm":"`+name+`","image":"img"}`)
}

// realmOfTask returns the id of the realm that the task id runs in.
func realmOfTask(t *testing.T, l *Linker, id string) string {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	c := l.realms[id]
	if c == nil || c.parent == nil {
		t.Fatalf("no task %s in a realm", id)
	}
	return c.parent.id
}

// removeTasksRealm removes the realm of the task id, as c, which made it, and
// returns the answer.
func removeTasksRealm(t *testing.T, l *Linker, c caller, id string) answer {
	t.Helper()
	return mustCall(t, c, "POST", realmSvc+"/Remove", `{"realm":"`+realmOfTask(t, l, id)+`"}`)
}

// callOK calls path with body and returns the answer as a map. Any answer but
// 200 fails the test.
func callOK(t *testing.T, c caller, path, body string) map[string]any {
	t.Helper()
	a := mustCall(t, c, "POST", path, body)
	if a.status != http.StatusOK {
		t.Fatalf("%s %s: answer %d %s", path, body, a.status, a.body)
	}
	var out map[string]any
	if err := json.Unmarshal(a.body, &out); err != nil {
		t.Fatalf("%s: %v: %s", path, err, a.body)
	}
	bareShow(t, out)
	return out
}

// When the body omits images, newNamed gives the realm the word img. It returns
// the realm's id.
func newNamed(t *testing.T, c caller, body string) string {
	t.Helper()
	return newWords(t, c, body, "img")
}

// When the body omits images, newBelow gives the child realm its parent's word
// img. It returns the realm's id.
func newBelow(t *testing.T, c caller, body string) string {
	t.Helper()
	return newWordsBelow(t, c, body, "img")
}

// newWords makes a realm that the host makes, with New, and returns its id. A
// body with no images gets each word from the realm above, or from the root:
// see rootRecord.
func newWords(t *testing.T, c caller, body string, words ...string) string {
	t.Helper()
	return makeRealm(t, c, body, words)
}

// newWordsBelow is newWords for a realm that a task makes: it is below the
// task's realm, and takes the words of that realm.
func newWordsBelow(t *testing.T, c caller, body string, words ...string) string {
	t.Helper()
	return makeRealm(t, c, body, words)
}

func makeRealm(t *testing.T, c caller, body string, words []string) string {
	t.Helper()
	if !strings.Contains(body, `"images"`) {
		var images []string
		for _, w := range words {
			images = append(images, `"`+w+`":"`+w+`"`)
		}
		body = strings.TrimSuffix(body, "}") + `,"images":{` + strings.Join(images, ",") + `}}`
	}
	a := mustCall(t, c, "POST", realmSvc+"/New", body)
	var out map[string]any
	if a.status != http.StatusOK || json.Unmarshal(a.body, &out) != nil {
		t.Fatalf("New %s: answer %d %s", body, a.status, a.body)
	}
	id, _ := out["id"].(string)
	if !idForm.MatchString(id) {
		t.Fatalf("New %s: the id %q is not 8 lower-case letters and digits", body, id)
	}
	return id
}

// spawnIn runs a task with Spawn and returns its id.
func spawnIn(t *testing.T, c caller, body string) string {
	t.Helper()
	out := callOK(t, c, taskSvc+"/Spawn", body)
	id, _ := out["id"].(string)
	if !idForm.MatchString(id) {
		t.Fatalf("Spawn %s: the id %q is not 8 lower-case letters and digits", body, id)
	}
	return id
}

// heldNames returns the names of GET / of c.
func heldNames(t *testing.T, c caller) []string {
	t.Helper()
	return readRoot(t, mustCall(t, c, "GET", "/", "")).names()
}

func wantCodeOf(t *testing.T, a answer, status int, code string) {
	t.Helper()
	var e service.Error
	json.Unmarshal(a.body, &e)
	if a.status != status || e.Code != code {
		t.Fatalf("answer %d %s, want %d %s", a.status, a.body, status, code)
	}
}

func wantMessage(t *testing.T, a answer, msg string) {
	t.Helper()
	var e service.Error
	json.Unmarshal(a.body, &e)
	if e.Message != msg {
		t.Fatalf("answer %d %s, want the message %q", a.status, a.body, msg)
	}
}

var notFoundRef = regexp.MustCompile(`(realm|task) \S+ not found`)

// wantAlike is wantIdentical for two answers that differ only in the
// reference that each repeats: "realm REF not found", "task REF not found".
func wantAlike(t *testing.T, a, b answer) {
	t.Helper()
	for _, x := range []*answer{&a, &b} {
		x.body = notFoundRef.ReplaceAll(x.body, []byte("$1 REF not found"))
		x.header = x.header.Clone()
		x.header.Del("Content-Length")
	}
	wantIdentical(t, a, b)
}

func wantIdentical(t *testing.T, a, b answer) {
	t.Helper()
	if a.status != b.status || !bytes.Equal(a.body, b.body) {
		t.Fatalf("answers differ: %d %q and %d %q", a.status, a.body, b.status, b.body)
	}
	for _, h := range []http.Header{a.header, b.header} {
		h.Del("Date")
	}
	if !reflect.DeepEqual(a.header, b.header) {
		t.Fatalf("headers differ: %v and %v", a.header, b.header)
	}
}

// entries returns the names of the files of dir, without the record of the root.
func entries(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range es {
		if e.Name() != rootRecordID+".json" {
			names = append(names, e.Name())
		}
	}
	return names
}

func wantClosed(t *testing.T, dir, id string) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(dir, id)); !os.IsNotExist(err) {
		t.Fatalf("the directory of %s is still there: %v", id, err)
	}
	if conn, err := net.Dial("unix", socketOf(dir, id)); err == nil {
		conn.Close()
		t.Fatalf("the socket of %s still accepts connections", id)
	}
}

func wantOpen(t *testing.T, dir, id string) {
	t.Helper()
	a := mustCall(t, socketCaller(socketOf(dir, id)), "GET", "/", "")
	if a.status != http.StatusOK {
		t.Fatalf("task %s: GET / answers %d %s", id, a.status, a.body)
	}
}

func TestATasksSocketAcceptsBeforeTheTaskStarts(t *testing.T) {
	fr := newFakeRunner()
	var seen answer
	var dialErr error
	var dir string
	fr.onStart = func(in runner.StartInput) error {
		seen, dialErr = socketCaller(socketOf(dir, in.ID))("POST", "/"+serviceA+"/Echo", `{}`)
		return nil
	}
	l, dir := newTestLinker(t, fr, nil)
	startTask(t, rootCaller(l), `["/`+serviceA+`"]`)
	if dialErr != nil {
		t.Fatalf("the task's socket did not answer when the Runner started the task: %v", dialErr)
	}
	if seen.status != http.StatusOK {
		t.Fatalf("a call at the start answers %d %s", seen.status, seen.body)
	}
}

// The Runner derives the one mount from the id, so the Linker names no host
// path. It makes the task's directory before the start.
func TestSpawnGivesTheRunnerTheInputAndNoMount(t *testing.T) {
	fr := newFakeRunner()
	var dir string
	var made error
	fr.onStart = func(in runner.StartInput) error {
		_, made = os.Lstat(filepath.Join(dir, in.ID))
		return nil
	}
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"a"}`)
	id := spawnIn(t, root, `{"realm":"a","image":"img","args":["sh","-c","x"],"env":{"K":"V"},"label":"one"}`)
	got := fr.started()
	if len(got) != 1 {
		t.Fatalf("the Runner received %d starts, want 1", len(got))
	}
	// The trace context of the call is the Linker's own variable, and
	// differs at each call.
	trace := got[0].Env[service.TraceEnv]
	if _, ok := service.ParseTraceParent([]string{trace}); !ok {
		t.Fatalf("the Runner received %s %q, want a trace context", service.TraceEnv, trace)
	}
	want := runner.StartInput{ID: id, Image: "localhost/img", Args: []string{"sh", "-c", "x"}, Env: map[string]string{"K": "V", service.TraceEnv: trace}, Label: ptr("one"), TetherFor: "a one", Config: &runner.ImageConfig{Name: "localhost/img", ID: idOf("localhost/img"), Layers: 1}}
	if !reflect.DeepEqual(got[0], want) {
		t.Fatalf("the Runner received %+v, want %+v", got[0], want)
	}
	if made != nil {
		t.Fatalf("the task's directory did not exist at the start: %v", made)
	}
	if calls := fr.callLog(); !slices.Contains(calls, "Start /"+realmOfTask(t, l, id)+" "+id) {
		t.Fatalf("the task is not started below its realm: %v", calls)
	}
}

func TestATaskReachesOnlyWhatItsRealmHolds(t *testing.T) {
	l, dir := newTestLinker(t, newFakeRunner(), nil)
	id := startTask(t, rootCaller(l), `["/`+serviceA+`"]`)
	task := socketCaller(socketOf(dir, id))
	a := mustCall(t, task, "POST", "/"+serviceA+"/Call", `{}`)
	if a.status != http.StatusOK || !strings.Contains(string(a.body), `"service":"`+serviceA+`"`) {
		t.Fatalf("a held name answered %d %s", a.status, a.body)
	}
	for _, path := range []string{realmSvc + "/New", taskSvc + "/Spawn", "/" + runner.ReadService + "/List", "/" + runner.WriteService + "/Start"} {
		wantCodeOf(t, mustCall(t, task, "POST", path, `{}`), http.StatusNotFound, service.NotFound)
	}
	if got := heldNames(t, task); !slices.Equal(got, []string{serviceA}) {
		t.Fatalf("GET / lists %v", got)
	}
}

func TestSpawnRefusesMountsAndEveryMemberThatItDoesNotTake(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"a"}`)
	for _, member := range []string{
		`"mounts":[{"source":"/","target":"/host","read_only":false}]`,
		`"networks":{"x":"host"}`,
		`"services":["/` + serviceA + `"]`,
		`"memory_max":1073741824`,
		`"keep":true`,
	} {
		wantCodeOf(t, mustCall(t, root, "POST", taskSvc+"/Spawn", `{"realm":"a","image":"img",`+member+`}`), http.StatusBadRequest, service.InvalidArgument)
	}
	if n := len(fr.started()); n != 0 {
		t.Fatalf("the Runner received %d starts", n)
	}
}

func TestSpawnRequiresAnImageAndRefusesNull(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"a"}`)
	wantCodeOf(t, mustCall(t, root, "POST", taskSvc+"/Spawn", `{"realm":"a"}`), http.StatusBadRequest, service.InvalidArgument)
	for _, member := range []string{"args", "env"} {
		body := `{"realm":"a","image":"img","` + member + `":null}`
		wantCodeOf(t, mustCall(t, root, "POST", taskSvc+"/Spawn", body), http.StatusBadRequest, service.InvalidArgument)
	}
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/New", `{"name":"b","bind":null}`), http.StatusBadRequest, service.InvalidArgument)
	if n := len(fr.started()); n != 0 {
		t.Fatalf("the Runner received %d starts", n)
	}
}

func TestATaskBindsOnlyWhatItHolds(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	parentID := startTask(t, rootCaller(l), `["/`+RealmService+`","/`+TaskService+`","/`+serviceA+`"]`)
	parent := socketCaller(socketOf(dir, parentID))

	childID := startTaskBelow(t, parent, `["/`+serviceA+`"]`)
	child := socketCaller(socketOf(dir, childID))
	if got := heldNames(t, child); !slices.Equal(got, []string{serviceA}) {
		t.Fatalf("the task's task lists %v", got)
	}
	if a := mustCall(t, child, "POST", "/"+serviceA+"/Call", `{}`); a.status != http.StatusOK {
		t.Fatalf("the task's task's held name answered %d %s", a.status, a.body)
	}
	// The host holds every service of the system, and the task does not.
	fr.mu.Lock()
	n := len(fr.makes)
	fr.mu.Unlock()
	hostIn(l).put("test.B", answering("test.B"))
	notHeld := mustCall(t, parent, "POST", realmSvc+"/New", `{"name":"x","bind":["/test.B"]}`)
	missing := mustCall(t, parent, "POST", realmSvc+"/New", `{"name":"x","bind":["/no.such.Service"]}`)
	wantCodeOf(t, notHeld, http.StatusNotFound, service.NotFound)
	wantIdentical(t, notHeld, missing)
	if got := len(fr.made()); got != n {
		t.Fatalf("the Runner received %d Makes, want %d", got, n)
	}
}

func TestStopEndsATaskThatStaysAndRemoveClearsIt(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	id := startTask(t, root, "")
	wantOpen(t, dir, id)
	if out := callOK(t, root, taskSvc+"/Stop", `{"task":"`+id+`"}`); out["done"] != true {
		t.Fatalf("Stop answered %v", out)
	}
	wantClosed(t, dir, id)
	if got := fr.stopped(); !slices.Equal(got, []string{id}) {
		t.Fatalf("the Runner stopped %v, want [%s]", got, id)
	}
	if shown := callOK(t, root, taskSvc+"/Show", `{"task":"`+id+`"}`); shown["state"] != runner.StateStopped {
		t.Fatalf("the stopped task shows %v", shown)
	}
	// A second Stop answers at once.
	if out := callOK(t, root, taskSvc+"/Stop", `{"task":"`+id+`"}`); out["done"] != true {
		t.Fatalf("a second Stop answered %v", out)
	}
	callOK(t, root, taskSvc+"/Remove", `{"task":"`+id+`"}`)
	if got := fr.removed(); !slices.Equal(got, []string{id}) {
		t.Fatalf("the Runner removed %v, want [%s]", got, id)
	}
	wantCodeOf(t, mustCall(t, root, "POST", taskSvc+"/Remove", `{"task":"`+id+`"}`), http.StatusNotFound, service.NotFound)
	if _, err := os.Lstat(recordFile(l, id)); !os.IsNotExist(err) {
		t.Fatalf("the record of the removed task: %v", err)
	}
}

func TestRemoveRefusesATaskThatRuns(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	id := startTask(t, root, "")
	wantCodeOf(t, mustCall(t, root, "POST", taskSvc+"/Remove", `{"task":"`+id+`"}`), http.StatusBadRequest, service.InvalidArgument)
	wantOpen(t, dir, id)
	if got := fr.removed(); len(got) != 0 {
		t.Fatalf("the Runner removed %v", got)
	}
}

// The watch can learn the end of a task after Wait gives it. Remove reads the
// Runner, as Wait does, and not what the watch has learned.
func TestRemoveLandsOnATaskWhoseEndTheWatchHasNotLearned(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	id := startTask(t, root, "")
	fr.mu.Lock()
	a := fr.runs[id]
	a.run.State, a.run.ExitCode = runner.StateExited, ptr(0)
	fr.runs[id] = a
	fr.mu.Unlock()
	callOK(t, root, taskSvc+"/Remove", `{"task":"`+id+`"}`)
	if got := fr.removed(); !slices.Contains(got, id) {
		t.Fatalf("the Runner removed %v, and not %s", got, id)
	}
	wantClosed(t, dir, id)
	wantCodeOf(t, mustCall(t, root, "POST", taskSvc+"/Remove", `{"task":"`+id+`"}`), http.StatusNotFound, service.NotFound)
}

// A Runner that cannot answer leaves the task as it is: Remove gives the
// Runner's error, and cleanup never starts.
func TestRemoveGivesTheErrorOfARunnerThatCannotAnswer(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	id := startTask(t, root, "")
	fr.mu.Lock()
	fr.getErr = service.Errorf(service.Unavailable, "the Runner is down")
	fr.mu.Unlock()
	a := mustCall(t, root, "POST", taskSvc+"/Remove", `{"task":"`+id+`"}`)
	wantCodeOf(t, a, http.StatusServiceUnavailable, service.Unavailable)
	if !bytes.Contains(a.body, []byte("the Runner is down")) {
		t.Fatalf("the answer is %s", a.body)
	}
	wantOpen(t, dir, id)
	fr.mu.Lock()
	defer fr.mu.Unlock()
	if len(fr.removes) != 0 || len(fr.stops) != 0 {
		t.Fatalf("cleanup began: stops %v, removes %v", fr.stops, fr.removes)
	}
}

// A task that the Runner does not hold has nothing to refuse: the removal lands.
func TestRemoveLandsOnATaskThatTheRunnerNoLongerHolds(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	id := startTask(t, root, "")
	fr.mu.Lock()
	delete(fr.runs, id)
	fr.mu.Unlock()
	callOK(t, root, taskSvc+"/Remove", `{"task":"`+id+`"}`)
	wantClosed(t, dir, id)
}

// A task whose stop is accepted and has not landed still runs: Show gives
// running, and Remove refuses it as it refuses any task that runs.
func TestRemoveRefusesATaskWhoseStopHasNotLanded(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, quickRetries)
	root := rootCaller(l)
	id := startTask(t, root, "")
	fr.mu.Lock()
	fr.notDone = true
	fr.mu.Unlock()
	if out := callOK(t, root, taskSvc+"/Stop", `{"task":"`+id+`"}`); out["done"] != false {
		t.Fatalf("Stop answered %v", out)
	}
	if shown := callOK(t, root, taskSvc+"/Show", `{"task":"`+id+`"}`); shown["state"] != runner.StateRunning {
		t.Fatalf("the task shows %v", shown)
	}
	wantCodeOf(t, mustCall(t, root, "POST", taskSvc+"/Remove", `{"task":"`+id+`"}`), http.StatusBadRequest, service.InvalidArgument)
	if got := fr.removed(); len(got) != 0 {
		t.Fatalf("the Runner removed %v", got)
	}
	// When the stop lands, Remove clears the task.
	fr.mu.Lock()
	fr.notDone = false
	fr.mu.Unlock()
	for deadline := time.Now().Add(5 * time.Second); ; {
		if shown := callOK(t, root, taskSvc+"/Show", `{"task":"`+id+`"}`); shown["state"] == runner.StateStopped {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the stop never landed")
		}
		time.Sleep(10 * time.Millisecond)
	}
	callOK(t, root, taskSvc+"/Remove", `{"task":"`+id+`"}`)
	wantCodeOf(t, mustCall(t, root, "POST", taskSvc+"/Show", `{"task":"`+id+`"}`), http.StatusNotFound, service.NotFound)
}

// A caller acts only on what it made, or, in a task, on the realms of the
// realm that it is in, and every other id answers exactly as an id that
// nothing has.
func TestACallerActsOnlyOnWhatItMade(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"top","bind":`+spawning+`}`)
	newNamed(t, root, `{"name":"apart","bind":`+spawning+`}`)
	apart := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"apart","image":"img"}`)))
	childID := spawnIn(t, root, `{"realm":"top","image":"img"}`)
	siblingID := spawnIn(t, root, `{"realm":"top","image":"img"}`)
	child := socketCaller(socketOf(dir, childID))
	sibling := socketCaller(socketOf(dir, siblingID))
	grandID := spawnIn(t, child, `{"image":"img"}`)
	childRealm := newBelow(t, child, `{"name":"mine"}`)
	top := realmOfTask(t, l, childID)

	unknownTask := mustCall(t, root, "POST", taskSvc+"/Stop", `{"task":"000000000000"}`)
	wantCodeOf(t, unknownTask, http.StatusNotFound, service.NotFound)
	unknownRealm := mustCall(t, root, "POST", realmSvc+"/Remove", `{"realm":"000000000000"}`)
	wantCodeOf(t, unknownRealm, http.StatusNotFound, service.NotFound)
	for _, c := range []struct {
		name string
		from caller
		path string
		body string
		want answer
	}{
		{"the host stops a task that its task ran", root, taskSvc + "/Stop", `{"task":"` + grandID + `"}`, unknownTask},
		{"a sibling stops the task", sibling, taskSvc + "/Stop", `{"task":"` + childID + `"}`, unknownTask},
		{"a sibling stops the task's task", sibling, taskSvc + "/Stop", `{"task":"` + grandID + `"}`, unknownTask},
		{"a task stops itself", child, taskSvc + "/Stop", `{"task":"` + childID + `"}`, unknownTask},
		{"a task removes its realm", child, realmSvc + "/Remove", `{"realm":"` + top + `"}`, unknownRealm},
		{"a task names its realm", child, realmSvc + "/Remove", `{"realm":"top"}`, unknownRealm},
		{"a task of another realm removes the task's realm", apart, realmSvc + "/Remove", `{"realm":"` + childRealm + `"}`, unknownRealm},
		{"a task of another realm runs in the task's realm", apart, taskSvc + "/Spawn", `{"realm":"` + childRealm + `","image":"img"}`, unknownRealm},
		{"a task of another realm binds the task's realm", apart, realmSvc + "/Bind", `{"realm":"` + childRealm + `","bind":["/` + TaskService + `"]}`, unknownRealm},
		{"a task of another realm shows the task's realm", apart, realmSvc + "/Show", `{"realm":"` + childRealm + `"}`, unknownRealm},
		{"a task of another realm names the task's realm", apart, realmSvc + "/Show", `{"realm":"mine"}`, unknownRealm},
		{"a sibling reads the task", sibling, taskSvc + "/Show", `{"task":"` + childID + `"}`, mustCall(t, root, "POST", taskSvc+"/Show", `{"task":"000000000000"}`)},
	} {
		a := mustCall(t, c.from, "POST", c.path, c.body)
		got, want := a, c.want
		for _, x := range []*answer{&got, &want} {
			x.body = notFoundRef.ReplaceAll(x.body, []byte("$1 REF not found"))
		}
		if got.status != want.status || !bytes.Equal(got.body, want.body) {
			t.Errorf("%s: answer %d %s, want the answer for an unknown id, %d %s", c.name, a.status, a.body, c.want.status, c.want.body)
		}
	}
	if got := fr.stopped(); len(got) != 0 {
		t.Fatalf("the Runner stopped %v", got)
	}
	for _, id := range []string{childID, siblingID, grandID} {
		wantOpen(t, dir, id)
	}
	// The host reads every task below it.
	if shown := callOK(t, root, taskSvc+"/Show", `{"task":"`+grandID+`"}`); shown["state"] != "running" {
		t.Fatalf("the host reads %v", shown)
	}
}

func TestARunnerFailureInSpawnLeavesNothing(t *testing.T) {
	for _, c := range []struct {
		name       string
		err        error
		status     int
		code, body string
	}{
		{"a service error", service.Errorf(service.InvalidArgument, "bad image"), http.StatusBadRequest, service.InvalidArgument, "bad image"},
		{"another error", fmt.Errorf("secret detail"), http.StatusInternalServerError, service.Internal, "the service failed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fr := newFakeRunner()
			fr.onStart = func(runner.StartInput) error { return c.err }
			l, dir := newTestLinker(t, fr, nil)
			root := rootCaller(l)
			realm := newNamed(t, root, `{"name":"a"}`)
			a := mustCall(t, root, "POST", taskSvc+"/Spawn", `{"realm":"a","image":"img"}`)
			wantCodeOf(t, a, c.status, c.code)
			var e service.Error
			json.Unmarshal(a.body, &e)
			if e.Message != c.body {
				t.Fatalf("message %q, want %q", e.Message, c.body)
			}
			if es := entries(t, dir); !slices.Equal(es, []string{realm}) {
				t.Fatalf("the realm directory holds %v", es)
			}
			id := fr.started()[0].ID
			wantClosed(t, dir, id)
			wantCodeOf(t, mustCall(t, root, "POST", taskSvc+"/Show", `{"task":"`+id+`"}`), http.StatusNotFound, service.NotFound)
			l.mu.Lock()
			n := len(l.realms)
			l.mu.Unlock()
			if n != 1 {
				t.Fatalf("the Linker holds %d, want the realm alone", n)
			}
		})
	}
}

func TestAReconcileEndsATaskWhoseEndTheRunnerGives(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"a"}`)
	ids := map[string]string{}
	for _, name := range []string{"gone", "exited", "failed", "stopped", "running", "starting"} {
		ids[name] = spawnIn(t, root, `{"realm":"a","image":"img","label":"`+name+`"}`)
	}
	fr.forget(ids["gone"])
	endRun(fr, ids["exited"], "exited", ptr(0))
	endRun(fr, ids["failed"], "failed", ptr(1))
	endRun(fr, ids["stopped"], "stopped", ptr(137))
	endRun(fr, ids["starting"], "starting", nil)

	// A List that fails changes nothing: the Runner may only be
	// restarting.
	fr.mu.Lock()
	fr.listErr = service.Errorf(service.Unavailable, "the Runner cannot be reached")
	fr.mu.Unlock()
	if err := l.reconcile(context.Background()); err == nil {
		t.Fatal("a reconcile with no list succeeded")
	}
	for _, id := range ids {
		wantOpen(t, dir, id)
	}
	fr.mu.Lock()
	fr.listErr = nil
	fr.mu.Unlock()

	if err := l.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	l.cascade.Wait()
	for _, name := range []string{"gone", "exited", "failed", "stopped"} {
		wantClosed(t, dir, ids[name])
	}
	for _, name := range []string{"exited", "failed", "stopped"} {
		if shown := callOK(t, root, taskSvc+"/Show", `{"realm":"a","task":"`+name+`"}`); shown["state"] != name {
			t.Fatalf("%s shows %v", name, shown)
		}
	}
	// The task that the Runner no longer holds stays, ended and lost.
	wantLost(t, l, root, ids["gone"])
	for _, name := range []string{"running", "starting"} {
		wantOpen(t, dir, ids[name])
	}
	// An end stops nothing in the Runner when nothing runs below the task.
	// The end of the lost task is a stop: a listing can lack a task that
	// runs.
	if got := fr.stopped(); !slices.Equal(got, []string{ids["gone"]}) {
		t.Fatalf("the reconcile asked the Runner to stop %v; want only the lost task", got)
	}
}

func TestCloseStopsServingAndRemovesNothing(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, watching)
	root := rootCaller(l)
	childID := startTask(t, root, spawning)
	grandID := spawnIn(t, socketCaller(socketOf(dir, childID)), `{"image":"img"}`)
	realm := realmOfTask(t, l, childID)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{childID, grandID} {
		info, err := os.Lstat(socketOf(dir, id))
		if err != nil || info.Mode().Type() != os.ModeSocket {
			t.Fatalf("the socket file of task %s: %v %v; Close must leave it", id, info, err)
		}
		if conn, err := net.Dial("unix", socketOf(dir, id)); err == nil {
			conn.Close()
			t.Fatalf("the socket of task %s still accepts connections after Close", id)
		}
	}
	if got, want := entries(t, dir), []string{realm, childID, grandID}; !sameSet(got, want) {
		t.Fatalf("the realm directory holds %v, want %v", got, want)
	}
	if got, want := entries(t, l.state), []string{realm + ".json", childID + ".json", grandID + ".json"}; !sameSet(got, want) {
		t.Fatalf("the state directory holds %v, want %v", got, want)
	}
	// The stop ends each connection to a service of the system.
	if a, err := root("POST", taskSvc+"/Spawn", `{"realm":"`+realm+`","image":"img"}`); err == nil {
		wantCodeOf(t, a, http.StatusServiceUnavailable, service.Unavailable)
	}
	if n := len(fr.started()); n != 2 {
		t.Fatalf("the Runner received %d starts after Close, want 2 before it", n)
	}
	if got := fr.stopped(); len(got) != 0 {
		t.Fatalf("Close stopped the tasks %v; a restart of the Linker must not end work", got)
	}
	calls := len(fr.callLog())
	fr.drop()
	time.Sleep(50 * time.Millisecond)
	if got := fr.callLog()[calls:]; len(got) != 0 {
		t.Fatalf("the Linker called the Runner after Close: %q", got)
	}
	if err := l.Close(); err != nil {
		t.Fatalf("a second Close: %v", err)
	}
}

func TestASpawnThatOutlivesTheLinkerRemovesItsTask(t *testing.T) {
	fr := newFakeRunner()
	entered, release := make(chan struct{}), make(chan struct{})
	l, dir := newTestLinker(t, fr, nil)
	newNamed(t, rootCaller(l), `{"name":"a"}`)
	fr.mu.Lock()
	fr.onStart = func(runner.StartInput) error {
		close(entered)
		<-release
		return nil
	}
	fr.mu.Unlock()
	done := make(chan answer, 1)
	go func() {
		// The stop ends the connection, or the caller gets the refusal first.
		a, _ := rootCaller(l)("POST", taskSvc+"/Spawn", `{"realm":"a","image":"img"}`)
		done <- a
	}()
	<-entered
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	close(release)
	if a := <-done; a.status == http.StatusOK {
		t.Fatalf("the caller learned the id: %s", a.body)
	}
	id := fr.started()[0].ID
	waitFor(t, func() bool { return len(fr.removed()) > 0 })
	wantClosed(t, dir, id)
	if got := fr.removed(); !slices.Equal(got, []string{id}) {
		t.Fatalf("the Runner removed %v, want [%s]: the caller never learned the id", got, id)
	}
	waitFor(t, func() bool { _, err := os.Lstat(recordFile(l, id)); return os.IsNotExist(err) })
}

// The Runner's Start returns once systemd has the unit, so a task can call its
// socket before the Linker has recorded it.
func TestATaskCanSpawnATaskBeforeItsOwnSpawnReturns(t *testing.T) {
	fr := newFakeRunner()
	var inner answer
	var innerErr error
	// The inner Spawn calls onStart again, so a sync.Once here would wait for
	// itself.
	var first atomic.Bool
	var dir string
	fr.onStart = func(in runner.StartInput) error {
		if first.Swap(false) {
			inner, innerErr = socketCaller(socketOf(dir, in.ID))("POST", taskSvc+"/Spawn", `{"image":"img"}`)
		}
		return nil
	}
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"a","bind":`+spawning+`}`)
	first.Store(true)
	childID := spawnIn(t, root, `{"realm":"a","image":"img"}`)
	if innerErr != nil {
		t.Fatal(innerErr)
	}
	if inner.status != http.StatusOK {
		t.Fatalf("Spawn from inside the task answered %d %s", inner.status, inner.body)
	}
	var out struct{ ID string }
	json.Unmarshal(inner.body, &out)
	wantOpen(t, dir, out.ID)
	// The task ran the task, so the task can stop it.
	child := socketCaller(socketOf(dir, childID))
	if got := callOK(t, child, taskSvc+"/Stop", `{"task":"`+out.ID+`"}`); got["done"] != true {
		t.Fatalf("Stop answered %v", got)
	}
}

func TestConcurrentSpawnsAndRemovals(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, func(c *Config) { c.MaxStarts = 32 })
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for i := range 16 {
		wg.Go(func() {
			root := rootCaller(l)
			name := fmt.Sprintf("c%d", i)
			if a, _ := root("POST", realmSvc+"/New", `{"name":"`+name+`","bind":["/`+serviceA+`"],"images":{"img":"img"}}`); a.status != http.StatusOK {
				errs <- fmt.Errorf("New: %d %s", a.status, a.body)
				return
			}
			if a, _ := root("POST", taskSvc+"/Spawn", `{"realm":"`+name+`","image":"img"}`); a.status != http.StatusOK {
				errs <- fmt.Errorf("Spawn: %d %s", a.status, a.body)
				return
			}
			l.reconcile(context.Background())
			if a, _ := root("POST", realmSvc+"/Remove", `{"realm":"`+name+`"}`); a.status != http.StatusOK {
				errs <- fmt.Errorf("Remove: %d %s", a.status, a.body)
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if es := entries(t, dir); len(es) != 0 {
		t.Fatalf("the realm directory holds %v", es)
	}
}

// syncBuffer is a buffer that several goroutines write.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestATaskLogsItsCallsUnderItsID(t *testing.T) {
	var buf syncBuffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) { c.Log = log })
	id := startTask(t, rootCaller(l), `["/`+serviceA+`"]`)
	mustCall(t, socketCaller(socketOf(dir, id)), "POST", "/"+serviceA+"/Call", `{}`)

	var calls []string
	for _, line := range waitForLines(t, &buf, 2) {
		calls = append(calls, line.Realm+" "+line.Service+"/"+line.Endpoint)
	}
	waitFor(t, func() bool { return len(logLines(t, &buf, "connection")) >= 3 })
	for _, line := range logLines(t, &buf, "connection")[2:] {
		calls = append(calls, fmt.Sprint(line["realm"], " ", line["service"]))
	}
	want := []string{RootRealm + " " + keyShown(RealmService) + "/New", RootRealm + " " + keyShown(TaskService) + "/Spawn", id + " " + serviceA}
	if !slices.Equal(calls, want) {
		t.Fatalf("call lines %v, want %v", calls, want)
	}
}

func TestNewRefusesABadConfiguration(t *testing.T) {
	dir := shortDir(t)
	good := func() Config {
		return Config{system: testTable(), Read: outputStandIn(), Runner: newFakeRunner(), RealmDir: dir, SocketDir: shortDir(t), StateDir: filepath.Join(shortDir(t), "state")}
	}
	for _, c := range []struct {
		name string
		mod  func(*Config)
	}{
		{"no Runner", func(c *Config) { c.Runner = nil }},
		{"no handler of the Runner's Read", func(c *Config) { c.Read = nil }},
		{"a relative realm directory", func(c *Config) { c.RealmDir = "realms" }},
		{"an absent realm directory", func(c *Config) { c.RealmDir = filepath.Join(dir, "absent") }},
		{"no state directory", func(c *Config) { c.StateDir = "" }},
		{"no socket directory", func(c *Config) { c.SocketDir = "" }},
		{"a relative socket of telemetry", func(c *Config) { c.Telemetry = "telemetry.sock" }},
		{"a relative state directory", func(c *Config) { c.StateDir = "state" }},
		{"the state directory is the realm directory", func(c *Config) { c.StateDir = dir }},
		{"the state directory is in the realm directory", func(c *Config) { c.StateDir = filepath.Join(dir, "state") }},
		{"a socket path that is too long", func(c *Config) {
			long := filepath.Join(dir, strings.Repeat("d", 107-len(dir)-len("/01234567/sealab.sock")))
			if err := os.Mkdir(long, 0o700); err != nil {
				t.Fatal(err)
			}
			c.RealmDir = long
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := good()
			c.mod(&cfg)
			l, err := New(cfg)
			if err == nil {
				l.Close()
				t.Fatal("New accepted the configuration")
			}
		})
	}
	// The longest realm directory that fits is accepted.
	fits := filepath.Join(dir, strings.Repeat("f", 107-len(dir)-len("//01234567/sealab.sock")))
	if err := os.Mkdir(fits, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := good()
	cfg.RealmDir = fits
	cfg.noWatch = true
	if err := writeRootRecord(cfg.StateDir, rootRecord); err != nil {
		t.Fatal(err)
	}
	l, err := New(cfg)
	if err != nil {
		t.Fatalf("New refused a realm directory of %d bytes: %v", len(fits), err)
	}
	linkers.Store(fits, l)
	defer l.Close()
	id := startTask(t, rootCaller(l), "")
	if n := len(socketOf(fits, id)); n != 107 {
		t.Fatalf("the socket path is %d bytes, want 107", n)
	}
	wantOpen(t, fits, id)
}

func TestATasksSocketIsServedAsTheRootIs(t *testing.T) {
	l, dir := newTestLinker(t, newFakeRunner(), nil)
	id := startTask(t, rootCaller(l), `["/`+serviceA+`"]`)
	got := exchange(t, socketOf(dir, id), "OPTIONS * HTTP/1.1\r\nHost: sealab\r\n\r\n", 1, "OPTIONS")
	if len(got) != 1 {
		t.Fatalf("%d responses, want 1", len(got))
	}
	wantRawCode(t, got[0], http.StatusBadRequest, service.InvalidArgument)
}

func sameSet(got, want []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want)))
}

func TestASpawnThatFailsAmbiguouslyRemovesItsTask(t *testing.T) {
	for _, c := range []struct {
		name   string
		err    error
		remove bool
	}{
		{"the Runner cannot be reached", service.Errorf(service.Unavailable, "the Runner cannot be reached"), true},
		{"the context ended", context.Canceled, true},
		{"the Runner failed", service.Errorf(service.Internal, "the service failed"), true},
		{"an answer without an error body", fmt.Errorf("the Runner answered 502"), true},
		{"the id is taken", service.Errorf(service.AlreadyExists, "task exists"), false},
		{"the input is wrong", service.Errorf(service.InvalidArgument, "bad image"), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			fr := newFakeRunner()
			l, dir := newTestLinker(t, fr, nil)
			realm := newNamed(t, rootCaller(l), `{"name":"a"}`)
			// A start that may have made the task leaves it running.
			fr.onStart = func(in runner.StartInput) error {
				if c.remove {
					fr.mu.Lock()
					fr.runs[in.ID] = runAnswer{run: runner.Task{ID: in.ID, Parent: realm, State: "running"}}
					fr.paths[in.ID] = mustPath("/" + realm + "/" + in.ID)
					fr.mu.Unlock()
				}
				return c.err
			}
			l.mu.Lock()
			x := l.realms[realm]
			l.mu.Unlock()
			// The caller's context is over, as after a client hangs up.
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if _, err := l.spawn(ctx, nil, runInput{Realm: "a", Image: "img"}); err == nil {
				t.Fatal("Spawn succeeded")
			}
			_ = x
			id := fr.started()[0].ID
			wantClosed(t, dir, id)
			fr.mu.Lock()
			stops, ctxErrs := slices.Clone(fr.stops), slices.Clone(fr.stopCtxErrs)
			fr.mu.Unlock()
			if !c.remove {
				if len(stops) != 0 {
					t.Fatalf("the Runner was asked to stop %v; a task with this id is not this Spawn's", stops)
				}
				return
			}
			if !slices.Equal(stops, []string{id}) || !slices.Equal(fr.removed(), []string{id}) {
				t.Fatalf("the Runner was asked to stop %v and to remove %v, want [%s]", stops, fr.removed(), id)
			}
			if ctxErrs[0] != nil {
				t.Fatalf("Stop got a context that was over: %v", ctxErrs[0])
			}
		})
	}
}

// lockedBuffer is a log sink that tests read while the Linker writes.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func TestTheStopBoundExceedsTheRunnersWorstStop(t *testing.T) {
	if stopCallTimeout <= runner.StopTimeout {
		t.Fatalf("stopCallTimeout %v does not exceed the Runner's StopTimeout %v", stopCallTimeout, runner.StopTimeout)
	}
	if stopCallTimeout <= callTimeout {
		t.Fatalf("stopCallTimeout %v does not exceed callTimeout %v", stopCallTimeout, callTimeout)
	}
}

// slowStops makes the Linker give a read or a start 50 ms, and a stop 5 s.
func slowStops(c *Config) {
	c.callTimeout = 50 * time.Millisecond
	c.stopTimeout = 5 * time.Second
}

func TestAStopThatTakesLongerThanACallSucceeds(t *testing.T) {
	fr := newFakeRunner()
	fr.stopDelay = func(string) time.Duration { return 300 * time.Millisecond }
	l, dir := newTestLinker(t, fr, slowStops)
	id := startTask(t, rootCaller(l), "")
	if out := callOK(t, rootCaller(l), realmSvc+"/Remove", `{"realm":"`+realmOfTask(t, l, id)+`"}`); out["done"] != true {
		t.Fatalf("Remove answered %v", out)
	}
	wantClosed(t, dir, id)
}

func TestAReconcileDoesNotWaitForAStop(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, slowStops)
	a := startTask(t, rootCaller(l), "")
	// The realm of a is gone and is not made again, so the reconcile removes
	// it, and its removal is a stop.
	x := realmOfTask(t, l, a)
	stopping := make(chan struct{})
	fr.mu.Lock()
	fr.beforeStop = func(id string) {
		if id == x {
			close(stopping)
		}
	}
	fr.stopDelay = func(id string) time.Duration { return time.Minute }
	fr.mu.Unlock()
	fr.lose(x)

	start := time.Now()
	l.reconcile(context.Background())
	if took := time.Since(start); took > 500*time.Millisecond {
		t.Fatalf("a reconcile took %v while a stop was pending", took)
	}
	wantClosed(t, dir, a)
	select {
	case <-stopping:
	case <-time.After(5 * time.Second):
		t.Fatal("the Runner never began the removal of the realm")
	}
	// Close abandons the pending removal at once, and the intent stays.
	start = time.Now()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("Close took %v with a stop pending", took)
	}
	if m := readRecordMap(t, l, x); m["closing"] != true {
		t.Fatalf("the record of %s is %v, want the intent to close", x, m)
	}
}

// echoScope is a stand-in service that answers with the scope headers that
// it received.
func echoScope() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			fmt.Fprint(w, description(serviceA))
			return
		}
		json.NewEncoder(w).Encode(r.Header.Values(service.ScopeHeader))
	})
}

func scopeSeen(t *testing.T, c caller) []string {
	t.Helper()
	a := mustCall(t, c, "POST", "/"+serviceA+"/Call", `{}`)
	var got []string
	if err := json.Unmarshal(a.body, &got); err != nil {
		t.Fatalf("answer %d %s: %v", a.status, a.body, err)
	}
	return got
}

// A task's path is its parent's path and its id, and the root's is /. A realm
// that a task makes is below the realm that the task is in. A restart
// rebuilds each path from the records, parents first.
func TestEachTaskStatesItsPathAndARestartRebuildsIt(t *testing.T) {
	fr := newFakeRunner()
	echo := func(c *Config) { c.system.(*fakeHost).put(serviceA, echoScope()) }
	l1, dir := newTestLinker(t, fr, echo)
	holds := `["/` + RealmService + `","/` + TaskService + `","/` + serviceA + `"]`
	a := startTask(t, rootCaller(l1), holds)
	b := startTaskBelow(t, socketCaller(socketOf(dir, a)), holds)
	c := spawnIn(t, socketCaller(socketOf(dir, b)), `{"image":"img"}`)
	ra, rb := realmOfTask(t, l1, a), realmOfTask(t, l1, b)
	want := map[string]string{
		a: "/" + ra + "/" + a,
		b: "/" + ra + "/" + rb + "/" + b,
		c: "/" + ra + "/" + rb + "/" + b + "/" + c,
	}
	check := func(l *Linker) {
		t.Helper()
		if got := scopeSeen(t, rootCaller(l)); !slices.Equal(got, []string{"/"}) {
			t.Errorf("the root states %q", got)
		}
		for id, path := range want {
			if got := scopeSeen(t, socketCaller(socketOf(dir, id))); !slices.Equal(got, []string{path}) {
				t.Errorf("task %s states %q, want %q", id, got, path)
			}
		}
	}
	check(l1)
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	check(relink(t, fr, l1, echo))
}

func TestEachCallToTheRunnerCarriesTheRightScope(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	top := newNamed(t, root, `{"name":"top","bind":`+spawning+`}`)
	a := spawnIn(t, root, `{"realm":"top","image":"img"}`)
	inside := socketCaller(socketOf(dir, a))
	mine := newBelow(t, inside, `{"name":"mine"}`)
	b := spawnIn(t, inside, `{"realm":"mine","image":"img"}`)
	c := spawnIn(t, inside, `{"image":"img"}`)
	callOK(t, inside, taskSvc+"/Stop", `{"task":"`+b+`"}`)
	callOK(t, inside, taskSvc+"/Show", `{"task":"`+c+`"}`)
	pa, pm := "/"+top+"/"+a, "/"+top+"/"+mine
	// The first List is the search for tasks with no record, at start. A
	// task reads and stops a task in a realm that it acts on in the scope
	// of that realm, and a task below it in its own.
	want := []string{"List /", "Make / " + top, "Start /" + top + " " + a, "Make /" + top + " " + mine,
		"Start " + pm + " " + b, "Start " + pa + " " + c, "Stop " + pm + " " + b, "Get " + pa + " " + c}
	if got := fr.callLog(); !slices.Equal(got, want) {
		t.Fatalf("calls\n got %q\nwant %q", got, want)
	}

	// A reconcile ends a, and the end of a stops what runs below it as the
	// Linker's own work. The realm that a made stays.
	endRun(fr, a, "exited", ptr(0))
	l.reconcile(context.Background())
	l.cascade.Wait()
	if got, want := fr.callLog()[len(want):], []string{"List /", "Stop / " + a}; !sameSet(got, want) {
		t.Fatalf("the reconcile's calls\n got %q\nwant %q", got, want)
	}

	// A cleanup after a Spawn that failed. A Stop that finds nothing is
	// followed by a Remove.
	n := len(fr.callLog())
	fr.onStart = func(runner.StartInput) error { return service.Errorf(service.Unavailable, "down") }
	a2 := mustCall(t, root, "POST", taskSvc+"/Spawn", `{"realm":"top","image":"img"}`)
	wantCodeOf(t, a2, http.StatusServiceUnavailable, service.Unavailable)
	got := fr.callLog()[n:]
	if id := strings.TrimPrefix(got[0], "Start /"+top+" "); len(got) != 3 || id == got[0] || got[1] != "Stop / "+id || got[2] != "Remove / "+id {
		t.Fatalf("the calls of a failed Spawn: %q", got)
	}
	fr.onStart = nil

	// The restore.
	l.Close()
	n = len(fr.callLog())
	relink(t, fr, l, nil)
	// The restore sets the limits of each realm that the Runner lists.
	if got, want := fr.callLog()[n:], []string{"List /", "Limit / " + top, "Limit /" + top + " " + mine}; !slices.Equal(got, want) {
		t.Fatalf("the restore's calls\n got %q\nwant %q", got, want)
	}
}

// waitFor polls cond until it holds, or fails the test after five seconds.
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("the condition did not come to hold")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// outputStandIn stands in for the Runner's Read: it answers Output with the
// scope and the body that it received.
func outputStandIn() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set(runner.OutputDroppedHeader, "0")
		fmt.Fprintf(w, "%s %s %s", r.URL.Path, r.Header.Get(service.ScopeHeader), body)
	})
}

// idOf is the id that the fake gives the image of name before any tag.
func idOf(name string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(name))) }

// tag moves the name to the image of id.
func (f *fakeRunner) tag(name, id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tags == nil {
		f.tags = map[string]string{}
	}
	f.tags[name] = id
}

// hold gives the host the image of name, and with there false takes it
// away.
func (f *fakeRunner) hold(name string, there bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.gone == nil {
		f.gone = map[string]bool{}
	}
	f.gone[name] = !there
}

func (f *fakeRunner) CheckImage(_ context.Context, name string) (runner.ImageConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.imageChecks = append(f.imageChecks, name)
	if f.gone[name] {
		return runner.ImageConfig{}, service.Errorf(service.InvalidArgument, "the host has no image %s", name)
	}
	return runner.ImageConfig{Name: name, ID: cmp.Or(f.tags[name], idOf(name)), Layers: 1, Env: f.imageEnv}, nil
}

func (f *fakeRunner) KeepImages(_ context.Context, ids []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.kept = append(f.kept, slices.Clone(ids))
	return nil
}

// lastKept is the ids of the last KeepImages, sorted.
func (f *fakeRunner) lastKept() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.kept) == 0 {
		return nil
	}
	return slices.Sorted(slices.Values(f.kept[len(f.kept)-1]))
}
