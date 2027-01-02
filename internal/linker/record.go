package linker

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"tangled.org/olix0r.net/sealab/internal/paths"
	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

const (
	// RestoreWait bounds the wait for the Runner when New has records to
	// check. The Runner's unit may start with the Linker's, and is ready
	// within seconds. A Linker that waits longer fails, leaves every
	// record, and lets systemd start it again. The bound is long enough
	// that those restarts stay under systemd's default start limit of five
	// in ten seconds.
	RestoreWait  = 30 * time.Second
	restoreRetry = time.Second

	recordSuffix = ".json"
	// rootRecordID is the ID of the root's record, and names its file. It has
	// not the form of an id, so no realm has it, and an earlier Linker takes
	// the file for no record and leaves it.
	//
	// Do not name it RootRealm: that has the form of an id, and each record
	// directly below the root names it as its parent, so an earlier Linker
	// would hold every realm with it.
	rootRecordID = "root-realm"
)

// record is what the Linker keeps of one realm or one task in its state
// directory, in a file named for its id. The state directory is on a disk, so
// a record outlives a reboot of the host, and a realm comes back from it (see
// restore). A record exists from before the Runner makes the realm or starts
// the task until a removal of it lands: the Runner has removed it, or has no
// such id. A record therefore names everything on the Runner's tree that the
// Linker still answers for, and a task that no record names is no one's.
//
// A record is read with encoding/json and not service.Decode, so that a
// member that a later Linker adds does not make an earlier one end it.
//
// This Linker restores no record of the form before the realm service and the
// task service. An install of it over a system of that form
// leaves that system's tasks to the operator, who stops them before the
// install: the Runner lists no unit of the earlier form, so no such record
// can lead to a live realm. Such a record is held, as every record that does
// not restore: see restore.
type record struct {
	ID string `json:"id"`
	// Parent is the id of the realm or the task that this one is directly
	// below, or RootRealm.
	Parent string `json:"parent"`
	// Name is a realm's own part of its name.
	Name string `json:"name,omitempty"`
	// Label is a task's label, or nil for none.
	Label *string `json:"label,omitempty"`
	// Image is the full name of a task's image, which Show gives. A realm
	// records its image choices in Images.
	Image string `json:"image,omitempty"`
	// Services are a realm's names, each bound to a name of its source, as
	// its maker wrote them at New and at each Bind. The record holds the
	// source's name and not the server that it reaches: a restore
	// checks that the source holds it, and each call resolves the chain
	// through the sources.
	//
	// A task has none: it holds the names of what it runs in.
	Services boundNames `json:"services"`
	// Own are a realm's inward names: each a name of the realm, bound to
	// REALM/.../NAME: the names of realms, each directly below the one before,
	// and a name that a daemon or a task of the last realm serves, or the name
	// of a realm below it. The realm holds the
	// name apart from Services: a source of its maker from above never replaces
	// it, and an exact Bind may give it another target. A record of an earlier
	// Linker has none. The record of the root holds these names, its Images,
	// Checked, Networks, Devices and Tethers, and its ID alone.
	Own ownNames `json:"own,omitempty"`
	// Serve are the names that a daemon or a task serves, each a name of the realm that
	// the daemon is in. The realm holds them apart from Services. A record of
	// an earlier Linker has none.
	Serve []string `json:"serve,omitempty"`
	// Local says that the names of Serve are local alone: the realm has no
	// bind of them, and reaches one by a bind that it or its maker makes.
	Local bool `json:"local,omitempty"`
	// Volumes are a realm's volumes, as its maker gave them at New and at
	// each Bind. A
	// restore resolves each source again through the realm above, and checks each
	// name: a volume that holds a path and no name fails the check, and its
	// realm is held.
	Volumes []volume `json:"volumes,omitempty"`
	// Images are a realm's images, each word with the source that its
	// maker gave at New and at each Bind: a full name for the root, a word
	// of the root after rootToken for a realm directly below it, and a word of
	// the realm above for any other. A realm directly below the root whose
	// record is from before the root held words has a full name: see
	// wordKind.resolve. A restore resolves each again through the realm above,
	// and a realm whose image fails is held, as for Volumes. A record of an
	// earlier Linker can have none.
	Images map[string]string `json:"images,omitempty"`
	// Checked holds, in the record of the root alone, what the Runner read of
	// the image of each word, by the word, and of each full name that a record
	// from before the root held words has, by the name: see image.go.
	Checked map[string]runner.ImageConfig `json:"checked,omitempty"`
	// Networks are a realm's networks, as Images, with a network of the host
	// in place of a full name. A record of an earlier Linker has none.
	Networks map[string]string `json:"networks,omitempty"`
	// Network is the word of the realm's networks that a task's caller or a
	// daemon's maker gave, and empty for none.
	Network string `json:"network,omitempty"`
	// Devices are a realm's devices, as Networks, and DeviceWords are the words
	// of them that a task's caller or a daemon's maker gave. A record of an
	// earlier Linker has neither.
	Devices     map[string]string `json:"devices,omitempty"`
	DeviceWords []string          `json:"device_words,omitempty"`
	// Tethers are a realm's tethers, as its maker gave them at New and at each
	// Bind: each path with a path of the realm above, and for the root each
	// path with its text. A restore resolves it again, as Images. A record of
	// an earlier Linker has none. An earlier Linker ignores it, and drops it
	// when it writes the record.
	//
	// For a task they are the tethers that the task started with, each path with
	// its text, and Show gives it: a restore reads it here, and never from the
	// realm, which can hold more by then.
	Tethers map[string]string `json:"tethers,omitempty"`
	// Word is the word that a task's caller gave; a record of an earlier
	// Linker can hold none. Image is the full name that it led to.
	Word string `json:"word,omitempty"`
	// Args are the arguments that a task's Run or Spawn gave, which Show
	// gives. A realm has none, and a record of an earlier Linker has none.
	Args []string `json:"args,omitempty"`
	// Env is a realm's environment, as its maker gave it at New and at each
	// Bind: each task
	// of the realm has it, under the task's own, and a realm below does not
	// inherit it. For a task, Env is its own, as its caller gave it, without
	// the realm's; Show gives it, and no task that it runs reads it. Every
	// reader of Env for a task's environment reads the record of a realm.
	Env map[string]string `json:"env,omitempty"`
	// Workdir is a realm's working directory, as its maker gave it at New and
	// at each Bind: each task of the realm starts in it, unless the task gives its own,
	// and a realm below does not inherit it. For a task, Workdir is its own,
	// as its caller gave it, without the realm's; Show gives it, and no task
	// that it runs reads it. Every reader of Workdir for a task's start
	// reads the record of a realm.
	Workdir string `json:"workdir,omitempty"`
	// Inherits says that a task holds the names of the realm or the task
	// that it runs in, as that one holds them now: so a Bind reaches it,
	// also across a restart. Every task that Run starts inherits, and a
	// task that does not is not restored.
	Inherits bool `json:"inherits,omitempty"`
	// MemoryMax and ProcessesMax are the limits that the Runner put on the
	// slice, at New and at each Bind that changes one. Zero is no limit of
	// its own. No decision of the Linker reads them: systemd holds the limit,
	// and the record says what the maker asked for, which Show gives.
	// CPUMax is the bound on CPU in thousandths of one core, the same in
	// form. The Linker reads it at each start (cpuBound), because each
	// task's container carries the least bound of its path.
	MemoryMax    uint64 `json:"memory_max,omitempty"`
	ProcessesMax uint64 `json:"processes_max,omitempty"`
	CPUMax       uint64 `json:"cpu_max,omitempty"`
	// LiveMax is a realm's bound on the live realms and tasks below it, the
	// same in form. The Linker reads it at each start (checkLiveLocked). The
	// Runner does not get it.
	LiveMax uint64 `json:"live_max,omitempty"`
	// Sandbox is a realm's own member sandbox, as its maker gave it at New and
	// at each Bind. A reader that asks whether a realm is under sandbox calls
	// underSandbox, which reads the realms above too; setGiven alone gives the
	// member itself. A task has none: it runs as its start said. A record of an
	// earlier Linker has none, and an earlier Linker drops it when it writes
	// the record.
	Sandbox bool `json:"sandbox,omitempty"`
	// Owned are the names of the volumes that a realm owns, sorted. The
	// Runner holds the volumes, and a restore asks it nothing of them. A
	// change puts a new slice in place, under Linker.mu, after the record
	// with it is written: a reader never sees a slice change.
	Owned []string `json:"owned,omitempty"`
	// Closing is the intent to remove. A removal writes it before it acts,
	// and what a record that holds it names is never served again: the
	// next Linker removes it in the Runner and then drops the records of it
	// and of everything below it.
	Closing bool `json:"closing,omitempty"`
	// StartedAt is when the Linker accepted a task, which is when the task
	// becomes starting. A realm and a record of an earlier Linker have none.
	StartedAt time.Time `json:"started_at,omitzero"`
	// Trace is the trace context of a task, in the form of
	// service.TraceHeader: the trace that the task is in, and the span that
	// its calls are below. It never changes. A call of the task that brings
	// no trace context of its own is in this trace (Realm.traceOf). A realm
	// has none, and a task of an earlier Linker has none: each call of such
	// a task with no context starts a trace.
	Trace string `json:"trace,omitempty"`
	// TraceBy says who chose the trace that Trace names: a value of
	// service.TraceByAttr. It is the maker's word when the task's
	// environment named the trace, and else the word of the call that
	// started the task, so the word goes down with the trace. The record
	// holds it because that call is gone when the task makes a call. A
	// record with a trace and no word gives no word.
	TraceBy string `json:"trace_by,omitempty"`
	// Span is the id of the span of the task's life, in the trace that
	// Trace names and below the span that Trace names. The task's calls
	// are below it, and the Linker sends it when the task ends. A record
	// with no Span is of a task with no such span: its calls are below
	// the span that Trace names.
	Span string `json:"span,omitempty"`
	// Ended says that a task ended, or that a stop of it began: it is never
	// served again, and the Linker stops in the Runner what still runs of
	// it. EndedAt is when, and orders the ended tasks of a realm and of the
	// host.
	Ended   bool      `json:"ended,omitempty"`
	EndedAt time.Time `json:"ended_at,omitzero"`
	// IsRealm says that this is a realm, which the Runner lists as open.
	// The member's name is older than the word "task": do not rename it,
	// or the records of a live system no longer restore as realms.
	IsRealm bool `json:"no_run,omitempty"`
	// IsDaemon says that this is a daemon, which the Runner lists as open,
	// as it lists a realm. A daemon records Name, Word, Image, Args, Env and
	// Workdir as the task that it starts is to have them, and its tasks have
	// it as their parent. The members below are a daemon's alone.
	IsDaemon bool `json:"daemon,omitempty"`
	// Stopped says that a `daemon stop` is in force: no task starts until
	// `daemon start`. The stop is written before anything is stopped.
	Stopped bool `json:"stopped,omitempty"`
	// Starts counts the tasks that the daemon started.
	Starts int `json:"starts,omitempty"`
	// LastState, LastExit and LastEndedAt say how the last run ended: the
	// task's state and exit status, and the time at which the Linker learned
	// of the end. A start that failed is a run that ended failed.
	LastState   string    `json:"last_state,omitempty"`
	LastExit    *int      `json:"last_exit,omitempty"`
	LastEndedAt time.Time `json:"last_ended_at,omitzero"`
	// Cron is the daemon's expression, in UTC, and empty for a daemon with
	// no schedule. CronSince is the time from which the next matching time
	// is counted: when the daemon was made, and then the time of each
	// scheduled start, and of a `daemon start` that ends a stop. A matching
	// time after it that the daemon has not served is a missed time.
	Cron      string    `json:"cron,omitempty"`
	CronSince time.Time `json:"cron_since,omitzero"`
	// Paths says that this Linker wrote the record, so each name in it is a
	// name and no path of the system. Only a record without it is read as one
	// from before: see rewriteBefore. An earlier Linker ignores it, and drops
	// it when it writes the record.
	Paths bool `json:"paths,omitempty"`
	// Secrets are the --secret options of a daemon or a task, each
	// NAME=SOURCE. A realm whose daemon or task has one is locked: see lock.go.
	Secrets []string `json:"secrets,omitempty"`
}

// UnmarshalJSON reads a record, whose names can be in the name form.
func (r *record) UnmarshalJSON(data []byte) error {
	type plain record
	in := struct {
		*plain
		Services recordNames `json:"services"`
	}{plain: (*plain)(r), Services: recordNames(r.Services)}
	err := json.Unmarshal(data, &in)
	r.Services = boundNames(in.Services)
	return err
}

// absState is the check of stateDir that reads no file: Check runs it too.
func absState(state string) error {
	if !filepath.IsAbs(state) {
		return fmt.Errorf("the state directory %q is not an absolute path", state)
	}
	return nil
}

// stateDir checks the state directory, makes it when it is absent, and sets
// its mode to 0700. A record names the services that a realm holds, and only
// the host user reads it.
func stateDir(state, realms string) (string, error) {
	if err := absState(state); err != nil {
		return "", err
	}
	state = filepath.Clean(state)
	// A task sees its realm directory, and restore removes a realm
	// directory by its id: neither may meet a record.
	if rel, err := filepath.Rel(realms, state); err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
		return "", fmt.Errorf("the state directory %s is in the realm directory %s", state, realms)
	}
	if err := os.MkdirAll(state, 0o700); err != nil {
		return "", fmt.Errorf("the state directory: %w", err)
	}
	if err := os.Chmod(state, 0o700); err != nil {
		return "", fmt.Errorf("the state directory: %w", err)
	}
	return state, nil
}

func (l *Linker) recordPath(id string) string {
	return filepath.Join(l.state, id+recordSuffix)
}

// writeRecord writes r in place of any record of its id. A reader sees the old
// file or the new one, never part of one: the data goes to a temporary file
// whose name starts with a dot, which a rename then puts in place.
//
// It syncs the file before the rename and the state directory after it. A
// record outlives the host, and a crash of the host must leave either record
// whole: a record that cannot be read holds its realm, and a lost rename
// loses a realm whose New answered.
//
// The rename is the write. From it on, the new record is what the next
// Linker reads, so writeRecord returns nil, and the caller acts as the record
// says. A sync of the directory that fails after it is only logged: an error
// there would refuse a change that the record in place holds, as a Remove
// whose intent the next Linker then finishes.
func (l *Linker) writeRecord(r record) error {
	if l.storeFault != nil {
		if err := l.storeFault("write", r.ID); err != nil {
			return err
		}
	}
	r.Paths = true
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	// os.CreateTemp makes the file with mode 0600.
	f, err := os.CreateTemp(l.state, "."+r.ID+recordSuffix+".*")
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = l.sync(f)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), l.recordPath(r.ID))
	}
	if err != nil {
		os.Remove(f.Name())
		return err
	}
	if err := l.syncState(); err != nil {
		l.log.Error("a record is written and the state directory did not sync; a crash of the host can bring back the record before it", slog.String("realm", r.ID), slog.Any("error", err))
	}
	return nil
}

// sync syncs the open file f to the disk.
func (l *Linker) sync(f *os.File) error {
	if err := f.Sync(); err != nil {
		return err
	}
	if l.synced != nil {
		l.synced(f.Name())
	}
	return nil
}

// syncState syncs the state directory, so that a rename or a removal in it is
// on the disk.
func (l *Linker) syncState() error {
	d, err := os.Open(l.state)
	if err != nil {
		return err
	}
	err = l.sync(d)
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	return err
}

// dropRecord removes the record of id, if there is one, and logs a removal
// that fails.
func (l *Linker) dropRecord(id string) {
	if err := l.removeRecord(id); err != nil {
		l.log.Error("a realm record cannot be removed", slog.String("realm", id), slog.Any("error", err))
	}
}

// removeRecord removes the record of id. A record that is not there is
// removed already. It syncs the state directory: a record that a crash of
// the host brings back makes its realm again.
func (l *Linker) removeRecord(id string) error {
	if l.storeFault != nil {
		if err := l.storeFault("remove", id); err != nil {
			return err
		}
	}
	if err := os.Remove(l.recordPath(id)); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	return l.syncState()
}

// readRecords reads the state directory. It returns the records that it can
// read, by id, and the ids of the records that do not parse, in order. An
// error of I/O fails it, and the start with it, so that systemd starts the
// Linker again: the error may pass, and the record is not changed. With
// tidy, it removes the temporary files of writes that a crash cut short. Only
// the Linker that owns the directory tidies: in another process, such a file
// can be the write of the Linker that runs. It leaves any file that is not a
// record.
func (l *Linker) readRecords(tidy bool) (map[string]record, []string, error) {
	entries, err := os.ReadDir(l.state)
	if err != nil {
		return nil, nil, fmt.Errorf("the state directory: %w", err)
	}
	if l.listed != nil {
		l.listed()
	}
	recs := map[string]record{}
	var unreadable []string
	for _, e := range entries {
		name := e.Name()
		if name == rootRecordID+recordSuffix {
			// restoreRoot reads it.
			continue
		}
		if name == secretStoreDir {
			continue
		}
		if strings.HasPrefix(name, ".") {
			// The write did not reach its rename, so its New or Run never
			// called the Runner.
			if tidy {
				os.Remove(filepath.Join(l.state, name))
			}
			continue
		}
		id, ok := strings.CutSuffix(name, recordSuffix)
		if !ok || !validID(id) {
			l.log.Warn("the state directory holds a file that is not a record", slog.String("file", name))
			continue
		}
		data, err := os.ReadFile(filepath.Join(l.state, name))
		if err != nil {
			return nil, nil, fmt.Errorf("the record %s cannot be read, and every record stays: %w", name, err)
		}
		r, err := parseRecord(data, id)
		if err != nil {
			l.log.Error("a realm record cannot be read", slog.String("realm", id), slog.Any("error", err))
			unreadable = append(unreadable, id)
			continue
		}
		recs[id] = r
	}
	slices.Sort(unreadable)
	return recs, unreadable, nil
}

// parseRecord reads the record of id from data.
func parseRecord(data []byte, id string) (record, error) {
	var r record
	if err := json.Unmarshal(data, &r); err != nil {
		return record{}, err
	}
	switch {
	case r.ID != id:
		return record{}, fmt.Errorf("the record names realm %q", r.ID)
	case r.Parent != RootRealm && !validID(r.Parent):
		return record{}, fmt.Errorf("the parent %q is not a realm", r.Parent)
	}
	// Services reads both forms as one, so this reads the form. A list has no
	// member to read.
	var written struct {
		Services map[string]string `json:"services"`
	}
	if json.Unmarshal(data, &written) == nil && written.Services[oldFactsName] == oldFactsName {
		delete(r.Services, oldFactsName)
	}
	return r, nil
}

// oldFactsName is a name that a record from before attributes can bind to
// itself in a realm, written bare. It stood for a grant and named no service:
// parseRecord drops it. A restore that kept it would hold a realm below whose
// source does not have it. A bind of two paths is one of today, also of this
// name, and stays.
const oldFactsName = "sealab.telemetry.facts"

// restore rebuilds the realms and the tasks that the records hold, before the
// Linker serves the root realm. Each is restored, parents first, when its
// record can be read and holds no intent to remove, its parent is the root or
// was restored before it and is not being removed, the Runner lists it, as
// open for a realm and as a task for a task, and its names pass the checks of
// New: each name on the right is a name that its source holds, and no name of
// the system's is bound under another name. A name of the host need not
// exist: a realm keeps a name whose service is gone.
//
// A realm that the Runner does not list, as after a reboot of the host, is
// made again in the Runner once its names pass the checks, with its id, its
// name and its limits, below its parent, and is then restored: see
// makeAgain. A Runner that says that the realm cannot exist, with
// invalid_argument, holds the realm. Any other error of the make leaves it
// restored, with its record, and the next Run in it makes its slice again:
// see ensure.
//
// A task that the Runner does not list restores ended and lost (see
// lostRun): it stays, with its record, until a Remove, and nothing starts it
// again. So after a reboot every realm comes back, and no task does. One with a
// secret is stopped too, and locks its realm until that stop lands.
//
// A task restores ended when its record or the Runner says so, or when its
// parent is a task that ended: it stays, with no socket, until a Remove, and
// the Linker stops in the Runner what of it still runs. A realm whose parent
// is a task is held: a realm is below a realm or the root, and a record of an
// earlier form, in which a realm that a task made was below the task, names
// a realm that no one can name now.
//
// A realm restores with its name, and a realm whose name does not have the
// form of a name, or that another realm below the same parent has, is held.
// A task restores when it inherits its names, with its label as its handle
// when the label has the form of a label and no other task of the same parent
// has it.
//
// A start removes only what a record states the removal of. A record that
// holds the intent to remove resumes its removal: the Linker removes it in
// the Runner, which removes everything below it, and tries again until the
// removal lands. Everything below it by the records goes with it, and the
// records go when the removal lands. A record whose parent's removal begins
// during the restore goes with it.
//
// Every other record that does not restore is held, with everything below it
// by the records: a record that does not parse, a record whose parent has no
// record, a record whose task or realm the Runner lists below another parent
// than the record names (see Linker.hold), and a record that fails a check
// above. None of them is served, nothing of them is stopped or removed in the
// Runner, each record stays, and the journal says why. The next start holds
// them again, and the operator decides. What is held that has a secret stays
// locked: see holdSecretLocked. A start that holds a record removes
// nothing that no record names, and the journal says so: see sweep.
//
// An error of I/O, as of a record that cannot be read or of a realm directory
// that cannot be made again, fails the start and removes nothing: the error
// may pass, and systemd starts the Linker again.
//
// Each task is served as soon as it is restored, before what is below it is.
// Until the restore is whole, every call of RealmService and TaskService
// answers errStopping (see Linker.restoring): a call in that gap would read a
// part of the realms, and a New could take the name of a realm that the
// restore has not reached yet, which the restore would then hold. What is
// below a parent that ended or went meanwhile is not restored: it ends, or it
// goes, as the removal would have taken it. See restoreRealm and restoreTask.
//
// restore waits for the Runner's list only when there are records. When the
// Runner cannot list within restoreWait, restore returns an error and changes
// nothing, so that the next start can try again. With no records it asks
// once, and a search in the background asks again; see sweep.
func (l *Linker) restore() error {
	recs, unreadable, err := l.readRecords(true)
	if err != nil {
		return err
	}
	// Before any task is served: a realm that holds a name of the root finds it
	// bound, and not a name that the host lacks. A realm directly below the root
	// resolves its words through the root's.
	rootRecorded, err := l.restoreRoot()
	if err != nil {
		return err
	}
	// See sweep.
	unrecorded := len(recs) == 0 && len(unreadable) == 0 && !rootRecorded
	var runs map[string]runner.Task
	if len(recs) > 0 || len(unreadable) > 0 {
		if runs, err = l.listRuns(); err != nil {
			return err
		}
	} else {
		runs = l.tryList()
	}
	if err := l.rewriteBefore(recs); err != nil {
		return err
	}
	// The Runner has answered, so it can read an image.
	l.restoreImages(l.cascadeCtx, recs)

	children := map[string][]record{}
	for _, id := range slices.Sorted(maps.Keys(recs)) {
		r := recs[id]
		children[r.Parent] = append(children[r.Parent], r)
	}
	decided := map[string]bool{}
	held := false
	// resumed are the removals that the records state. Each starts when the
	// lock has what it takes: see holdSecretLocked.
	var resumed []*closeJob
	// keeps are the records that hold holds: a removal takes none of them.
	keeps := map[string]bool{}
	var (
		below func(id string) []string
		end   func(r record, parent *child, reason string)
		hold  func(r record, reason string, attrs ...any)
	)
	// disputed returns the Runner's task of r when it lists it below
	// another parent than r names.
	disputed := func(r record) (runner.Task, bool) {
		run, ok := runs[r.ID]
		return run, ok && parentDiffers(r.Parent, run)
	}
	// below removes what is below id by the records, and returns it, each
	// after everything below it. One below that is disputed is held, and is
	// not in the list: the removal of id must not be what removes it.
	below = func(id string) []string {
		var out []string
		for _, r := range children[id] {
			if decided[r.ID] {
				continue
			}
			if run, ok := disputed(r); ok {
				hold(r, reasonParent, slog.String("runner_parent", run.Parent))
				continue
			}
			decided[r.ID] = true
			out = append(out, below(r.ID)...)
			l.removeRealmDir(r.ID, r.Label, "realm "+id+" is removed")
			out = append(out, r.ID)
		}
		return out
	}
	// hold holds the realm or the task of r, and everything below it by the
	// records: none is served, nothing of them is stopped or removed in the
	// Runner, and each record stays, so that the next start holds them
	// again. The operator decides. Only their directories go, with any
	// socket in them.
	hold = func(r record, reason string, attrs ...any) {
		l.log.Error("held: the Linker serves it and what is below it no more, and stops and removes nothing of them; their records stay",
			append([]any{slog.String("realm", r.ID), labelAttr(r.Label), slog.String("parent", r.Parent), slog.String("reason", reason)}, attrs...)...)
		held = true
		var walk func(id string)
		walk = func(id string) {
			decided[id], keeps[id] = true, true
			// A realm that is held holds its names still, as a daemon that is
			// held serves its names. A task that ends later in the restore
			// reads them.
			if k := recs[id]; k.IsRealm && !k.Closing {
				l.mu.Lock()
				l.heldRealms = append(l.heldRealms, k)
				if p := l.realms[k.Parent]; p.isRealm() {
					for _, to := range k.Services {
						p.heldHolds = append(p.heldHolds, to)
					}
				}
				l.mu.Unlock()
			}
			removeDir(filepath.Join(l.dir, id))
			for _, k := range children[id] {
				if !decided[k.ID] {
					walk(k.ID)
				}
			}
		}
		walk(r.ID)
	}
	// end removes the realm or the task of r, which a record states the
	// removal of, its own or one above it, and everything below it. One
	// that is disputed is held instead.
	end = func(r record, parent *child, reason string) {
		if run, ok := disputed(r); ok {
			hold(r, reasonParent, slog.String("runner_parent", run.Parent))
			return
		}
		decided[r.ID] = true
		job := &closeJob{id: r.ID, label: r.Label, parent: parent, below: below(r.ID)}
		if r.Closing {
			if err := removeDir(filepath.Join(l.dir, r.ID)); err != nil {
				l.log.Error("a realm directory did not close", slog.String("realm", r.ID), slog.Any("error", err))
			}
			l.log.Info("removal resumed", slog.String("realm", r.ID), labelAttr(r.Label))
		} else {
			// A removal that cannot be recorded goes on: the next start
			// reaches the same end from the record above.
			l.recordClose(r, job.below)
			l.removeRealmDir(r.ID, r.Label, reason)
		}
		// Each counts toward the cap until the removal lands, an ended
		// task too.
		job.counted = 1 + len(job.below)
		l.mu.Lock()
		l.countClosingLocked(job.parent, job.counted)
		l.mu.Unlock()
		resumed = append(resumed, job)
	}

	for _, id := range unreadable {
		hold(record{ID: id}, "its record does not parse")
	}
	// Each comes after its parent, so its parent's path is known.
	type item struct {
		rec    record
		parent *child
	}
	var queue []item
	for _, r := range children[RootRealm] {
		queue = append(queue, item{r, nil})
	}
	for len(queue) > 0 {
		it := queue[0]
		queue = queue[1:]
		r := it.rec
		if decided[r.ID] {
			continue
		}
		if run, ok := disputed(r); ok {
			hold(r, reasonParent, slog.String("runner_parent", run.Parent))
			continue
		}
		if r.Closing {
			end(r, it.parent, "")
			continue
		}
		run, listed := runs[r.ID]
		var (
			c      *child
			reason string
			err    error
		)
		switch {
		case !listed && r.IsRealm:
			c, reason, err = l.restoreRealm(r, serveNames(children[r.ID]), it.parent, true)
		case !listed && r.IsDaemon:
			c, reason, err = l.restoreDaemon(r, it.parent, true)
		case !listed:
			c, reason, err = l.restoreTask(r, it.parent, lostRun(r.ID))
		case (r.IsRealm || r.IsDaemon) != (run.State == runner.StateOpen):
			reason = reasonDiffer
		case r.IsRealm:
			c, reason, err = l.restoreRealm(r, serveNames(children[r.ID]), it.parent, false)
		case r.IsDaemon:
			c, reason, err = l.restoreDaemon(r, it.parent, false)
		default:
			c, reason, err = l.restoreTask(r, it.parent, run)
		}
		if err != nil {
			return fmt.Errorf("the realm %s cannot be restored, and every record stays: %w", r.ID, err)
		}
		l.mu.Lock()
		removed := it.parent != nil && it.parent.closing
		l.mu.Unlock()
		switch {
		case c == nil && removed:
			end(r, it.parent, reason)
			continue
		case c == nil:
			hold(r, reason)
			continue
		}
		decided[r.ID] = true
		l.afterRestore(r.ID)
		// The realms below come before the tasks: a task that ended keeps
		// the names that they hold.
		for _, realms := range []bool{true, false} {
			for _, k := range children[r.ID] {
				if k.IsRealm == realms {
					queue = append(queue, item{k, c})
				}
			}
		}
	}
	// What is left has a parent with no record, or parents that lead to
	// one another and never to the root. No Linker writes the second.
	for _, id := range slices.Sorted(maps.Keys(recs)) {
		if decided[id] {
			continue
		}
		r := recs[id]
		reason := "its parents do not lead to the root"
		if _, ok := recs[r.Parent]; !ok {
			reason = "its parent has no record"
		}
		hold(r, reason)
	}
	// A daemon or a task that is held keeps its names in its realm, and the
	// words that it names, and a task its tethers: no child stands for it,
	// servedIn reads the names from here, and checkHeldRealmsLocked the words
	// and the tethers.
	l.mu.Lock()
	for _, r := range recs {
		l.holdSecretLocked(recs, runs, r)
		if r.IsRealm || r.Closing || r.Ended || l.realms[r.ID] != nil {
			continue
		}
		if p := l.realms[r.Parent]; p.isRealm() {
			p.hold(r)
		}
		if !keeps[r.ID] {
			continue
		}
		// The realm of r is above every task and daemon above it. A held one
		// is not in l.realms, so the records name the way. The bound ends a way
		// of parents that lead to one another.
		above := r.Parent
		for range recs {
			k, ok := recs[above]
			if !ok || k.IsRealm {
				break
			}
			above = k.Parent
		}
		l.holdWords(l.realms[above], r)
	}
	l.mu.Unlock()
	for _, job := range resumed {
		l.retry(job, 0)
	}
	l.mu.Lock()
	// A realm was restored with the names of a task that ended while no Linker
	// ran. Its names go now, when everything that serves in the realm is here.
	for _, c := range l.realms {
		if c.isTask() && c.ended && len(c.rec.Serve) > 0 {
			l.refreshHeldLocked(c.parent)
		}
	}
	l.mu.Unlock()
	// A task that ended while no Linker ran ends here, and no end trimmed
	// its realm. A Linker that starts with a lower bound of ended tasks than
	// the last one drops the oldest of the host at once.
	l.mu.Lock()
	holders := map[*child]bool{}
	for _, d := range l.realms {
		if d.ended {
			holders[d.parent] = true
		}
	}
	l.mu.Unlock()
	for h := range holders {
		l.trimEnded(h)
	}
	l.trimHost()
	known := maps.Clone(decided)
	for _, id := range unreadable {
		known[id] = true
	}
	// An id above a record that has no record, by the records or by the
	// Runner's list, is reserved before the first call is served: a New
	// in between could draw it.
	above := map[string]bool{}
	var up func(id string)
	up = func(id string) {
		for _, p := range []string{recs[id].Parent, runs[id].Parent} {
			if _, ok := recs[p]; !ok && p != "" && p != RootRealm && !above[p] {
				above[p] = true
				up(p)
			}
		}
	}
	for id := range known {
		up(id)
	}
	l.mu.Lock()
	l.above, l.restoring = above, false
	// Before the return for a held record, and with every realm and daemon
	// there: a daemon that is not yet restored would look like no server.
	l.logMetLocked()
	l.mu.Unlock()
	// A start that holds a record removes nothing that no record names.
	// Neither the records nor the Runner's list need link a held record to
	// the realm above it: when the records between them are gone and so is
	// the slice below, the Runner's removal of the realm above would take
	// the volumes that the held realm owns by their label.
	//
	// The line names by path what the sweep would remove, so that the
	// operator can finish its retirement. It names no volume that a realm
	// owns: the Runner's Volumes does not list them.
	if held {
		named, rest := namedStrays(runs, l.strays(runs, known))
		l.log.Warn("a record is held, so the start removes nothing that no record names", slog.Any("strays", named), slog.Int("rest", rest))
		return nil
	}
	l.sweep(runs, known, unrecorded)
	return nil
}

// restoreRoot gives the root the inward names, the words and the tethers of its
// record, or none when it has no record. A record that does not parse, or whose
// names, words or tethers fail the checks of a Bind, is held: the root binds no
// name and holds no word and no tether, the record stays, and the operator decides:
// see heldRoot for the change that repairs it. An error of I/O fails the
// start. The root holds the binds that lead to sys in each case. recorded says
// whether the root has a record, held or not.
func (l *Linker) restoreRoot() (recorded bool, err error) {
	r, bound, w, err := l.readRoot()
	if err != nil {
		return false, err
	}
	if r != nil {
		l.rootRec = *r
	} else {
		bound = map[string]paths.Bind{}
	}
	l.bindSystem(bound)
	l.root.held.store(bound, w)
	return r != nil || l.rootHeld, nil
}

// readRoot is what restoreRoot reads and checks, and it changes nothing on the
// disk: Check runs it too. It returns a nil record when there is no record,
// or one that is held.
func (l *Linker) readRoot() (*record, map[string]paths.Bind, heldWords, error) {
	var none heldWords
	fail := func(err error) (*record, map[string]paths.Bind, heldWords, error) { return nil, nil, none, err }
	data, err := os.ReadFile(l.recordPath(rootRecordID))
	if errors.Is(err, fs.ErrNotExist) {
		return fail(nil)
	} else if err != nil {
		return fail(fmt.Errorf("the record of the root cannot be read, and every record stays: %w", err))
	}
	var r record
	var bound map[string]paths.Bind
	if err = json.Unmarshal(data, &r); err == nil && r.ID != rootRecordID {
		err = fmt.Errorf("the record names realm %q", r.ID)
	}
	if !r.Paths {
		r.Own = r.Own.ownInPaths()
	}
	for _, name := range slices.Sorted(maps.Keys(r.Own)) {
		// A record of a Linker from before the system's paths can hold such
		// a bind, and a realm can hold it from the root. Whichever of the two
		// services the path then led to, that realm would reach the wrong
		// one, so the start fails and no record changes.
		if key, meets := meetsSystem(name); err == nil && meets {
			return fail(fmt.Errorf("the record of the root binds /%s, which meets /%s: this Linker holds that path for the system, and every record stays; with the Linker from before the update running, run \"sealab realm unbind --bind /%s\", and then update again", name, key, name))
		}
	}
	parsed := err == nil
	var w heldWords
	if parsed {
		bound, w, err = checkRoot(r)
	}
	if err != nil {
		l.log.Error("held: the record of the root does not restore, so the root binds no name and holds no word and no tether; the record stays", slog.Any("error", err))
		l.rootHeld = true
		if parsed {
			l.rootBad = &r
		}
		return fail(nil)
	}
	r.Tethers = w.tethers
	return &r, bound, w, nil
}

// checkRoot checks the record r of the root, and returns the names that it
// binds and its words and tethers, with each text of a tether in its stored
// form.
func checkRoot(r record) (map[string]paths.Bind, heldWords, error) {
	for _, name := range slices.Sorted(maps.Keys(r.Own)) {
		// The empty target stands for a daemon of the realm, and the root has none.
		if r.Own[name] == "" {
			return nil, heldWords{}, fmt.Errorf("the root holds the name %q with no target", name)
		}
	}
	bound, err := realmHeldNames(RootRealm, record{Own: r.Own}, nil, nil)
	if err != nil {
		return nil, heldWords{}, err
	}
	w := heldWords{r.Images, r.Networks, r.Devices, r.Tethers}
	if err := w.checkOffer(); err != nil {
		return nil, heldWords{}, err
	}
	return bound, w, nil
}

// afterRestore runs the hook of Config.restored, if a test set one.
func (l *Linker) afterRestore(id string) {
	if l.restored != nil {
		l.restored(l, id)
	}
}

// restoreRealm restores the realm of r below parent. It returns the realm, or
// nil and the reason that the realm is not restored, or an error of I/O, which
// fails the start.
//
// served are the names that the daemons and tasks of the realm serve, from
// their records.
//
// With again, the Runner does not list the realm, as after a reboot of the
// host, and restoreRealm makes it again in the Runner, after the checks of its
// names and before it serves it: see makeAgain. Without it, restoreRealm sets
// the limits of the record on the slice. A Linker that ended between the Limit
// of a Bind and the write of the record left others there.
func (l *Linker) restoreRealm(r record, served []string, parent *child, again bool) (*child, string, error) {
	if parent != nil && !parent.isRealm() {
		l.log.Error("a realm cannot be restored", slog.String("realm", r.ID), slog.String("error", "it is below a task, and a realm is below a realm or the root"))
		return nil, "it is below a task", nil
	}
	path, err := parent.realmPath().Child(r.ID)
	if err != nil {
		l.log.Error("a realm cannot be restored", slog.String("realm", r.ID), slog.Any("error", err))
		return nil, "it cannot be restored", nil
	}
	if err = r.Services.check(); err == nil {
		err = checkRealmDepth(path.Depth())
	}
	var bound map[string]paths.Bind
	var volumes []runner.Volume
	var w heldWords
	if err == nil {
		bound, err = realmHeldNames(r.ID, r, served, heldOf(parent))
	}
	if err == nil {
		volumes, err = l.resolveVolumes(parent, r.Volumes)
	}
	if err == nil {
		w, err = resolveWords(l.wordSource(parent), parent == nil, r)
	}
	if err != nil {
		l.log.Error("a realm cannot be restored", slog.String("realm", r.ID), slog.Any("error", err))
		return nil, "it cannot be restored", nil
	}
	if again {
		var e *service.Error
		if err := l.makeAgain(l.cascadeCtx, r, parent); errors.As(err, &e) && e.Code == service.InvalidArgument {
			l.log.Error("the Runner cannot make a realm again", slog.String("realm", r.ID), slog.Any("error", err))
			return nil, reasonNotMade, nil
		} else if err != nil {
			l.log.Warn("the Runner did not make a realm again; it is restored with its record, and a Run in it makes it again", slog.String("realm", r.ID), slog.Any("error", err))
		}
	}
	c := &child{id: r.ID, path: path, dir: filepath.Join(l.dir, r.ID), parent: parent, rec: r, held: newHeldSet(bound, w, volumes...).of(r.ID, l.heldSetOf(parent)), served: make(chan struct{})}
	// The check of the parent, the directory and the entry in l.realms are
	// one step under l.mu. No call acts while the restore runs, but an end
	// or a removal of the parent that the Linker makes itself walks
	// l.realms under the same lock: it finds c there, or c finds the parent
	// gone here.
	//
	// Do not take the parent's state from the Runner's list that restore
	// read: the list is from before anything was served, and a removal
	// after it does not show in it.
	l.mu.Lock()
	if gone := l.parentGoneLocked(parent); gone != "" {
		l.mu.Unlock()
		return nil, gone, nil
	}
	c.part = r.Name
	if !validNamePart(c.part) || c.taken(l.allLocked()) {
		l.mu.Unlock()
		l.log.Error("a realm cannot be restored", slog.String("realm", r.ID), slog.String("name", r.Name), slog.String("error", "its name is no name, or another realm of its maker has it"))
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
	// A realm that the Runner made again has them. A Limit that fails keeps
	// the realm: the Runner may be away, or a stop by hand took the slice.
	if !again {
		if err := l.setLimits(l.cascadeCtx, c, r); err != nil {
			l.log.Warn("the Runner did not set the limits of a realm at its restore; its slice can have others than its record", slog.String("realm", r.ID), slog.Any("error", err))
		}
	}
	l.log.Info("realm restored",
		slog.String("realm", r.ID),
		slog.String("name", c.part),
		slog.String("parent", parent.name()),
		slog.Any("names", r.Services.logValue()),
		slog.Uint64("memory_max", r.MemoryMax),
		slog.Uint64("processes_max", r.ProcessesMax),
		slog.Uint64("cpu_max", r.CPUMax),
		slog.Uint64("live_max", r.LiveMax),
		sandboxAttr(r.Sandbox))
	return c, "", nil
}

// reasonNotMade is the reason that a realm is held at a restore, and goes at a
// reconcile, when the Runner says that it cannot exist.
const reasonNotMade = "the Runner cannot make it again"

// makeAgain asks the Runner to make the realm of r below parent, with the id,
// the name and the limits of the record, and returns the Runner's error. A
// Make of a realm that exists at its place is done (see make in
// internal/runner), so makeAgain is the one way in which the Linker makes
// sure that a recorded realm's slice exists, at a restore, at a reconcile and
// at a Run.
//
// The record is what is true, and the slice follows it. The Linker cannot
// tell a reboot of the host from a slice that an operator stopped, and it
// does not try: both give a realm with no slice, which comes back with no
// task. The way to end a realm is a Remove. Do not retire a realm on an error
// of a make other than invalid_argument: a Runner that is restarting, or a
// systemd that is stopping, refuses a make that a later try passes.
func (l *Linker) makeAgain(ctx context.Context, r record, parent *child) error {
	ctx, cancel := context.WithTimeout(ctx, l.callTimeout)
	defer cancel()
	err := l.runner.Make(ctx, parent.realmPath(), runner.MakeInput{ID: r.ID, Label: &r.Name, MemoryMax: r.MemoryMax, ProcessesMax: r.ProcessesMax, CPUMax: r.CPUMax})
	if err == nil {
		l.log.Info("realm made again",
			slog.String("realm", r.ID),
			slog.String("name", r.Name),
			slog.String("parent", parent.name()),
			slog.Uint64("memory_max", r.MemoryMax),
			slog.Uint64("processes_max", r.ProcessesMax),
			slog.Uint64("cpu_max", r.CPUMax))
	}
	return err
}

// ensure makes sure that the slice of each realm on the path of c exists,
// from the top down, by makeAgain: c when it is a realm, and each realm above
// it. Run calls it when the Runner does not hold the path of a new task live,
// as after a stop of the slices by hand, or after a make that failed at a
// restore. It returns the first error of a make, and errRealmGoing for a realm
// that is being removed.
func (l *Linker) ensure(ctx context.Context, c *child) error {
	var realms []*child
	for d := c; d != nil; d = d.parent {
		if d.isSlice() {
			realms = append(realms, d)
		}
	}
	for _, d := range slices.Backward(realms) {
		if err := l.ensureOne(ctx, d); err != nil {
			return err
		}
	}
	return nil
}

// ensureOne makes sure that the slice of the realm c exists, by makeAgain,
// when c is not being removed. The realm above c has its slice.
//
// A removal of c may land in the Runner during the make: ensureOne then
// removes in the Runner what it made, which no record names.
func (l *Linker) ensureOne(ctx context.Context, c *child) error {
	l.mu.Lock()
	gone, rec := c.closing, c.rec
	l.mu.Unlock()
	if gone {
		return errRealmGoing
	}
	if err := l.makeAgain(ctx, rec, c.parent); err != nil {
		return err
	}
	l.mu.Lock()
	gone = c.closing
	l.mu.Unlock()
	if gone {
		if err := l.removeInRunner(ctx, service.RootPath(), c.id); err != nil {
			l.log.Error("a realm that was removed while the Runner made it again stays in the Runner", slog.String("realm", c.id), slog.Any("error", err))
		}
		return errRealmGoing
	}
	return nil
}

// lostRun is the Linker's answer about the task id when the task ended and
// the Runner no longer holds it, as after a reboot of the host: stopped, for
// the reason lost, with no exit status and no output. The Runner's own end
// of it is gone with its unit.
func lostRun(id string) runner.Task {
	return runner.Task{ID: id, State: runner.StateStopped, Reason: reasonLost}
}

// restoreTask restores the task of r below parent, which the Runner lists as
// run, or which it does not list, with run of lostRun. It returns the task,
// or nil and the reason that the task is not restored, or an error of I/O,
// which fails the start.
func (l *Linker) restoreTask(r record, parent *child, run runner.Task) (*child, string, error) {
	path, err := parent.realmPath().Child(r.ID)
	if err != nil {
		l.log.Error("a task cannot be restored", slog.String("realm", r.ID), slog.Any("error", err))
		return nil, "it cannot be restored", nil
	}
	if parent == nil || !r.Inherits {
		l.log.Error("a task cannot be restored", slog.String("realm", r.ID), slog.String("error", "it holds names of its own, as no task of this Linker does"))
		return nil, "it cannot be restored", nil
	}
	c := &child{id: r.ID, path: path, dir: filepath.Join(l.dir, r.ID), parent: parent, rec: r, held: parent.held, served: make(chan struct{})}
	ended := r.Ended || runner.Ended(run.State)
	var realm *Realm
	if !ended {
		if realm, err = l.realmOf(c, r.ID, path, c.held); err != nil {
			l.log.Error("a task cannot be restored", slog.String("realm", r.ID), slog.Any("error", err))
			return nil, "it cannot be restored", nil
		}
	}
	// The check of the parent, the socket and the entry in l.realms are one
	// step under l.mu, as in restoreRealm. A task whose parent is a task
	// that ended ends with it: it is not served.
	l.mu.Lock()
	if parent != nil && parent.closing || l.closed {
		gone := l.parentGoneLocked(parent)
		l.mu.Unlock()
		return nil, gone, nil
	}
	if parent != nil && parent.ended {
		ended = true
	}
	c.label = l.restoreLabelLocked(c, r.Label)
	var job *stopJob
	var lives []callSpan
	if ended {
		newly := !c.rec.Ended
		c.rec.Ended = true
		if newly {
			c.rec.EndedAt = l.clock.Now()
			// The task ended while no Linker ran, or with its parent:
			// its life has its span now, with the end that the Linker
			// learned and the time at which it learned it.
			var end *runner.Task
			if runner.Ended(run.State) {
				end = &run
			}
			lives = append(lives, lifeOf(c, c.rec, c.rec.EndedAt, end))
			// A keep that fails is logged, and the task has ended anyway.
			l.keepServedLocked(c)
			// Under the lock, for the reason that endTask gives. A
			// failed write is only logged: the next restore reads the
			// end from the Runner or from the parent again.
			if err := l.writeRecord(c.rec); err != nil {
				l.log.Error("the end of a task cannot be written", slog.String("realm", r.ID), slog.Any("error", err))
			}
			if parent.isDaemon() {
				l.noteRunEndLocked(parent, c, end, c.rec.EndedAt, true)
			}
		}
		c.ended, c.endedAt = true, c.rec.EndedAt
		// A task that ended has no directory: a Linker that stopped
		// between the record and the removal of the directory leaves it.
		err = removeDir(c.dir)
		l.realms[r.ID] = c
		// A list can lack a task that runs, so one with a secret that the
		// list does not give is stopped too.
		if !runner.Ended(run.State) || len(r.Secrets) > 0 && run.Reason == reasonLost {
			// The end is recorded, and the Runner may still run the task:
			// a stop began and did not land, the parent ended, or the
			// list does not give it.
			job = &stopJob{c: c, pending: []*child{c}}
			c.stopPending = true
		}
	} else if err = c.reopen(realm, l.bound(r.ID, l.turnsOfLocked(c)), l.log); err == nil {
		l.realms[r.ID] = c
	}
	l.mu.Unlock()
	l.spans.addLives(lives)
	if err != nil && !ended {
		return nil, "", err
	}
	if err != nil {
		l.log.Error("the directory of a task that ended cannot be removed", slog.String("realm", r.ID), slog.Any("error", err))
	}
	if job != nil {
		l.retryStop(job, 0)
	}
	l.log.Info("task restored",
		slog.String("realm", r.ID),
		slog.String("label", c.label),
		slog.String("parent", parent.name()),
		slog.String("image", r.Image),
		slog.Bool("ended", ended),
		slog.String("state", run.State))
	return c, "", nil
}

// parentGoneLocked returns the reason that something below parent goes when
// parent can hold nothing new, because it is being removed or it is a task
// that ended, and "" when it can. The caller holds l.mu.
func (l *Linker) parentGoneLocked(parent *child) string {
	switch {
	case l.liveLocked(parent):
		return ""
	case parent != nil && parent.ended && !parent.closing:
		return "task " + parent.id + " ended"
	}
	return parent.name() + " is removed"
}

// restoreLabelLocked returns the label of the restored task c: label, when it
// has the form of a label and no other task of the same parent has it. The
// caller holds l.mu.
func (l *Linker) restoreLabelLocked(c *child, label *string) string {
	if label == nil || !validNamePart(*label) {
		return ""
	}
	c.label = *label
	if c.taken(l.allLocked()) {
		return ""
	}
	return *label
}

// removeRealmDir removes the directory of id, which has nothing in memory, and
// logs its removal.
func (l *Linker) removeRealmDir(id string, label *string, reason string, attrs ...any) {
	if err := removeDir(filepath.Join(l.dir, id)); err != nil {
		l.log.Error("a realm directory did not close", slog.String("realm", id), slog.Any("error", err))
		return
	}
	l.log.Info("removed", append([]any{slog.String("realm", id), labelAttr(label), slog.String("reason", reason)}, attrs...)...)
}

// sweep removes, in the background, each task or realm of runs that no
// record names, the top-most first. runs is the Runner's list at start; when
// it is nil, sweep asks the Runner until it answers. Each removal is tried
// until it lands, with the pause of a removal that is tried again.
//
// known holds the ids of the records that restore read. sweep stops none of
// them: restore restored the realm or stops it, and its record may go before
// sweep looks. restore does not call sweep when it holds a record.
//
// A record is written before the Runner starts its task, and a record goes
// only after the Runner removed it. So a task that the Runner lists and that
// has no record when sweep looks is no one's, also while a New or a Run goes
// on: sweep reads the state directory after the list.
//
// A removal ends and clears everything below it, and a task below then answers
// not_found, which counts as a stop that landed.
//
// With unrecorded, the start found no record, of a realm or of the root. Then
// sweep removes nothing, and names what the Runner holds: a state directory
// that is not the one of the Linker before, as after a change of --state or a
// mount that is missing, holds no record either, and the removal of a realm
// takes the volumes that it owns. A Linker that never made a realm finds an
// empty list. Do not sweep here because the directory is empty: the records
// are the only proof that a task is no one's.
func (l *Linker) sweep(runs map[string]runner.Task, known map[string]bool, unrecorded bool) {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	l.cascade.Add(1)
	l.mu.Unlock()
	go func() {
		defer l.cascade.Done()
		pause := l.retryFirst
		for runs == nil {
			if !l.sleep(pause) {
				return
			}
			pause = nextPause(pause, l.retryMax)
			runs = l.tryList()
		}
		strays := l.strays(runs, known)
		if unrecorded {
			if named, rest := namedStrays(runs, strays); len(named) > 0 {
				l.log.Error("the state directory holds no record, and the Runner holds realms or tasks: the start removes none of them", slog.String("state", l.state), slog.Any("found", named), slog.Int("rest", rest),
					slog.String("do", "stop the Linker, put the records of these realms back or give their directory with --state, and start it; a start that finds a record removes what no record names"))
			}
			return
		}
		for _, run := range strays {
			pause := l.retryFirst
			for {
				err := l.removeInRunner(l.cascadeCtx, service.RootPath(), run.ID)
				if err == nil {
					// A task that a direct call to the Runner started
					// has a realm directory, which the Runner needs,
					// and nothing else removes it.
					if err := removeDir(filepath.Join(l.dir, run.ID)); err != nil {
						l.log.Error("a realm directory cannot be removed", slog.String("realm", run.ID), slog.Any("error", err))
					}
					l.log.Info("removed what no record names", slog.String("realm", run.ID), labelAttr(run.Label), slog.String("state", run.State))
					break
				}
				if l.cascadeCtx.Err() != nil {
					return
				}
				l.log.Warn("the Runner did not remove what no record names; the Linker tries again", slog.String("realm", run.ID), slog.Any("error", err))
				if !l.sleep(pause) {
					return
				}
				pause = nextPause(pause, l.retryMax)
			}
		}
	}()
}

// maxNamedStrays bounds the strays that the line of a start that removes none
// of them names.
const maxNamedStrays = 10

// namedStrays returns the path of ids of each of the first maxNamedStrays of
// strays, and the number of the others.
func namedStrays(runs map[string]runner.Task, strays []runner.Task) (named []string, rest int) {
	named = make([]string, min(len(strays), maxNamedStrays))
	for i := range named {
		named[i] = strayPath(runs, strays[i])
	}
	return named, len(strays) - len(named)
}

// strayPath returns the path of ids of r, by the parents in runs. A list of
// the root's scope names each parent. The bound stops a loop that no Runner
// gives.
func strayPath(runs map[string]runner.Task, r runner.Task) string {
	path := "/" + r.ID
	for p, d := r.Parent, 0; p != "" && d < len(runs); p, d = runs[p].Parent, d+1 {
		path = "/" + p + path
	}
	return path
}

// strays returns the tasks and realms of runs that are not known and that no record
// names, the top-most first.
func (l *Linker) strays(runs map[string]runner.Task, known map[string]bool) []runner.Task {
	depth := func(r runner.Task) int { return strings.Count(strayPath(runs, r), "/") }
	var out []runner.Task
	for _, r := range runs {
		// An id names a directory that sweep removes, so it must have the
		// form of an id, also when the Runner gives it.
		if known[r.ID] || !validID(r.ID) {
			continue
		}
		if _, err := os.Lstat(l.recordPath(r.ID)); errors.Is(err, fs.ErrNotExist) {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b runner.Task) int {
		return cmp.Or(cmp.Compare(depth(a), depth(b)), strings.Compare(a.ID, b.ID))
	})
	return out
}

// tryList asks the Runner once for its tasks, by id. It returns nil when the
// Runner does not answer.
func (l *Linker) tryList() map[string]runner.Task {
	ctx, cancel := context.WithTimeout(l.cascadeCtx, l.callTimeout)
	defer cancel()
	runs, err := l.runner.List(ctx, service.RootPath(), false)
	if err != nil {
		return nil
	}
	byID := make(map[string]runner.Task, len(runs))
	for _, r := range runs {
		byID[r.ID] = r
	}
	return byID
}

// listRuns returns the Runner's tasks by id. It tries every restoreRetry, and
// once more when restoreWait has passed.
func (l *Linker) listRuns() (map[string]runner.Task, error) {
	deadline := time.Now().Add(l.restoreWait)
	warned := false
	for {
		ctx, cancel := context.WithTimeout(context.Background(), l.callTimeout)
		runs, err := l.runner.List(ctx, service.RootPath(), false)
		cancel()
		if err == nil {
			byID := make(map[string]runner.Task, len(runs))
			for _, r := range runs {
				byID[r.ID] = r
			}
			return byID, nil
		}
		left := time.Until(deadline)
		if left <= 0 {
			return nil, fmt.Errorf("the Runner did not list the tasks within %v, so the realms cannot be checked; every record stays: %w", l.restoreWait, err)
		}
		if !warned {
			l.log.Warn("the Runner did not list the tasks; the Linker waits for it to check the realms", slog.Any("error", err))
			warned = true
		}
		time.Sleep(min(l.restoreRetry, left))
	}
}

// validID reports whether s has the form of a realm id, as
// docs/realm-contract.md, "Names", gives it. newID makes a shorter one; a
// record of a longer id is read, so that its realm can be ended.
func validID(s string) bool { return service.ValidID(s) }
