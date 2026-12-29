package linker

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/internal/paths"
	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

const (
	// RealmService, TaskService and VolumeService are the system's own
	// services, by the names that the Linker's own handler knows them by. The
	// root holds them at RealmPath, TaskPath and VolumePath, and each name is
	// read as that path: see systemPaths.
	// RealmService and TaskService are each scoped to the realm
	// that calls it, as Fuchsia scopes its Realm protocol to a component:
	// each realm that holds one reaches a handler bound to that realm.
	// RealmService makes realms below the realm that the caller is in, or
	// below the root for the host, and TaskService runs tasks and reads
	// them. VolumeService makes, shows and removes the volumes that the
	// caller's realm owns, or for the host the volumes that the host
	// offers. A realm that reaches it reaches RealmService too.
	// The Runner's services are the Linker's alone, and no realm holds one.
	RealmService  = "sealab.realm"
	TaskService   = "sealab.task"
	VolumeService = "sealab.volume"
	// RealmProtocol, TaskProtocol and VolumeProtocol are what the services
	// state: each service states its own, and the names stay fixed.
	RealmProtocol  = "sealab.olix0r.net/realm/v1"
	TaskProtocol   = "sealab.olix0r.net/task/v1"
	VolumeProtocol = "sealab.olix0r.net/volume/v1"
	// VersionProtocol is what the version service states.
	VersionProtocol = "sealab.olix0r.net/version/v1"
	// RootRealm names the root realm, the one that the operator's CLI calls.
	// It is not of the form of an id, so no realm that New or Run makes can
	// take its name.
	RootRealm = "root"

	// realmMount is where a task sees its realm directory. The Runner makes
	// the mount; the Linker names the place in the prose of its services.
	realmMount = "/run/sealab"
	socketName = "sealab.sock"
	// idLength is the length of an id that newID makes, from idAlphabet.
	idLength   = 8
	idAlphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	// maxSocketPath is the longest path that a unix socket binds at on
	// Linux: sun_path holds 108 bytes, and the last is a NUL.
	maxSocketPath = 107

	// callTimeout bounds a call to the Runner that no client waits for.
	callTimeout = 10 * time.Second
	// waitHold is how long the Runner holds each Wait of the Linker's watch:
	// the longest that it allows. A Wait is bounded by waitHold and
	// callTimeout together, so the Linker never gives up on a call that the
	// Runner still holds.
	waitHold = runner.MaxWaitSeconds
	// watchPause is the first pause of the watch after the Runner did not
	// answer, and watchPauseMax the longest. The Runner restarts within
	// seconds, and while it is away no task can be stopped anyway; when it
	// is back, the watch finds it within watchPauseMax.
	watchPause    = time.Second
	watchPauseMax = 5 * time.Second
	// earlyKeep is how long the watch keeps the end of a task that is no
	// realm's, in case its Run has not yet returned. A Run returns as soon
	// as the Runner answers.
	earlyKeep = time.Minute
	// stopCallTimeout bounds a call to the Runner's Stop and Remove. A stop
	// is slower than a read by design: the Runner waits for the task to
	// end, and a task that ignores SIGTERM takes the Runner's grace period.
	// The bound must exceed runner.StopTimeout, the Runner's own worst case
	// for one stop. A Linker that hangs up sooner leaves a task that it
	// must try to stop again.
	stopCallTimeout = runner.StopTimeout + 30*time.Second

	// DefaultMaxRealms is the default cap on live realms, and
	// DefaultMaxStarts the default cap on starts in flight. Neither is a
	// measured limit of the host. They bound a realm that makes realms or
	// runs tasks in a loop, and they leave a wide margin above the demo and
	// a chain to the greatest depth. A task costs podman about 45 processes
	// and threads while it starts and a few while it idles, so 128 idle
	// tasks hold some hundreds, and 8 starts at once hold some hundreds
	// more. A realm, a task that is starting or running, and a realm or a
	// task, live or ended, whose removal or stop has not landed count
	// toward the cap. An ended task that stays does not: DefaultMaxEnded
	// bounds those.
	DefaultMaxRealms = 128
	DefaultMaxStarts = 8
	// DefaultMaxEnded is the default bound on the ended tasks that the
	// Linker holds, on the whole host. When one more task ends, the ended
	// task of the host that ended first is removed, as a realm removes its
	// own at maxEndedInRealm. With the cap on live realms, which counts each
	// removal until it lands, it bounds every task and realm that the
	// Runner holds: at most 128 live or being removed, and 512 ended, 640 in
	// all. The Runner lists at most runner.MaxListTasks, some 1000, in
	// one answer, and the Linker lists the whole host to watch it, so the
	// total must stay below that.
	DefaultMaxEnded = 512
	// maxEndedInRealm is the most ended tasks that one realm holds. A task
	// that ends beyond it removes the ended task of that realm that ended
	// first. A task's own realm is a realm too: it holds the tasks that the
	// task ran with no realm named.
	maxEndedInRealm = 64
	// defaultProcesses is the limit on processes and threads of a realm
	// that the host makes below the root and whose maker names none. A realm
	// below another realm, as every realm that a task makes is, has no
	// limit of its own unless its maker names one.
	defaultProcesses = 512

	// defaultRetryFirst is the pause after the first failed try of a stop,
	// and each later pause doubles, to defaultRetryMax. A Runner that
	// restarts answers again within seconds, so the first tries find it
	// soon. The bound keeps a long outage to one call each 30 seconds, and a
	// stop lands at most 30 seconds after the Runner comes back.
	defaultRetryFirst = time.Second
	defaultRetryMax   = 30 * time.Second
)

// reasonDiffer is the reason of a close of a realm or a task whose record and
// the Runner differ on whether it is a realm or a task.
const reasonDiffer = "its record and the Runner differ on whether it is a realm or a task"

// reasonLost is the reason of the end of a task that the Runner no longer
// holds.
const reasonLost = "lost"

// reasonParent is the reason of a close of a realm or a task whose record and
// the Runner differ on its parent. See hold.
const reasonParent = "its record and the Runner differ on its parent"

var (
	// errNotHeld is the one answer for a bind of a name that the source
	// does not hold. It does not depend on whether the table has the name,
	// so a realm cannot learn of a service it does not hold. It must not
	// name the service either: the two answers would then still be equal,
	// but a later edit could make one of them say more.
	errNotHeld = service.Errorf(service.NotFound, "the source holds no such name to bind")
	// errRealmGoing is what ensureOne answers for a realm that is being
	// removed. reconcile skips it, and no other not_found.
	errRealmGoing = service.Errorf(service.NotFound, "the realm is being removed")
	errClosed     = service.Errorf(service.Unavailable, "the realm or the task that it would be below is going")
	// errStopping answers a call while this process of the system stops,
	// and while it restores. The next one serves every realm and task
	// again.
	errStopping = service.Errorf(service.Unavailable, "sealab is restarting")
	// errNotRecorded answers a call whose change cannot be recorded. The
	// change is not begun, so nothing is stopped, removed or bound.
	errNotRecorded = service.Errorf(service.Internal, "the Linker cannot record the change")
	// errNotLanded is the error of a stop that the Runner accepted and has
	// not finished. The Linker tries again until it lands.
	errNotLanded = service.Errorf(service.Unavailable, "the Runner accepted the stop, and it has not yet landed")
)

// noRealm is the one answer for a realm that the caller did not make, whether
// or not the realm exists: it repeats only what the caller gave.
func noRealm(ref string) error {
	return service.Errorf(service.NotFound, "realm %s not found", ref)
}

// noTask is the one answer for a task that the caller cannot name, whether or
// not the task exists. It reports the reference passed to it; getRun has only
// the resolved task id.
func noTask(ref string) error {
	return service.Errorf(service.NotFound, "task %s not found", ref)
}

// HostServices is what the Linker asks of the host about its services. It
// asks at each listing of the host's socket, at each Start that binds a name,
// and at each call, and keeps no answer: a service that the operator starts,
// stops or removes is seen at the next request.
//
// Only the listing of the host's socket, GET / and Names with no id, and a
// Bind of the root, which answers with that listing, read Names. Every other
// request asks Lookup by name, so a listing that fails fails nothing else.
//
// The Linker serves a name of the host only when host.ValidName takes it,
// whatever an implementation answers. The root holds
// host.TelemetryWriteName and host.TelemetryReadName at TelemetryWritePath and
// TelemetryReadPath, and no service of the host has the name of a set of the
// system's: see systemSet.
type HostServices interface {
	// Names returns the name of each service of the host now, sorted, or
	// an error when it cannot list them now. The host's socket answers the
	// listing with unavailable and the error's text, which tells the
	// operator what to do.
	//
	// Do not return a part of the names with no error: a listing that looks
	// whole and lacks a service tells the caller that the host has no such
	// service, and a call by name would still reach it.
	Names() ([]string, error)
	// Lookup returns the handler of the service called name, or nil when
	// the host has no service of that name now.
	Lookup(name string) http.Handler
}

// HostDir returns the host's services of d, the directory where each service
// of the host serves on its socket. A listing that d refuses is an error, and
// log says why too.
func HostDir(d *host.Dir, log *slog.Logger) HostServices {
	return &hostDir{d: d, log: cmp.Or(log, slog.New(slog.DiscardHandler))}
}

type hostDir struct {
	d   *host.Dir
	log *slog.Logger
}

func (h *hostDir) Names() ([]string, error) {
	names, err := h.d.Names()
	if err != nil {
		h.log.Error("the host's services cannot be listed", slog.Any("error", err))
		return nil, err
	}
	return names, nil
}

func (h *hostDir) Lookup(name string) http.Handler {
	if !h.d.Has(name) {
		return nil
	}
	return UpstreamDial(func(ctx context.Context) (net.Conn, error) { return h.d.Dial(ctx, name) })
}

// Config configures a Linker.
type Config struct {
	// Services are the host's services. Nil means none.
	Services HostServices
	// Read serves runner.ReadService. The Linker calls it for the output
	// of a task, which passes through as a stream. No realm reaches it.
	Read   http.Handler
	Runner RunnerClient
	// RealmDir is the parent of every realm directory. It is an absolute
	// path to a directory that exists.
	RealmDir string
	// SocketDir is the directory of the root's socket. Run makes the socket
	// of each attached task in the directory callers below it, which no task
	// mounts. It is an absolute path that is the same on the host, where the
	// task's sealab-tether connects, and here.
	SocketDir string
	// StateDir holds one record for each realm and each task, from which
	// New rebuilds what a Linker before it served. It is an absolute path
	// outside RealmDir, so that no task sees a record. New makes it when it
	// is absent, and sets its mode to 0700.
	StateDir string
	// Log receives the log lines. A nil Log discards them.
	Log *slog.Logger
	// MaxRealms caps the live realms and tasks, below the root: the realms,
	// the tasks that are starting or running, the starts in flight, and
	// what is being removed or stopped and has not landed. It is the bound of
	// the root: a realm's own is its record's LiveMax. MaxStarts caps
	// the starts in flight. MaxEnded bounds the ended tasks. Zero means
	// DefaultMaxRealms, DefaultMaxStarts and DefaultMaxEnded.
	MaxRealms int
	MaxStarts int
	MaxEnded  int
	// Calls gives each task one socket for each name of its realm, which its
	// tether holds: see tethercalls.go, also for what a Linker without it
	// removes. The Runner's tether must serve them.
	Calls bool
	// MaxConnections bounds the open connections to each realm socket,
	// the root's included. Zero means DefaultMaxConnections.
	MaxConnections int

	// callTimeout and stopTimeout replace the constants of those names
	// when they are not zero, and so do restoreWait, for RestoreWait,
	// restoreRetry, retryFirst, retryMax and stillTimeout. Tests set them.
	callTimeout  time.Duration
	stopTimeout  time.Duration
	restoreWait  time.Duration
	restoreRetry time.Duration
	retryFirst   time.Duration
	retryMax     time.Duration
	stillTimeout time.Duration
	// aliveEvery replaces the constant of that name when it is not zero, and
	// cutWait replaces endAfterCut.
	aliveEvery time.Duration
	cutWait    time.Duration
	// beforeHandOver, when not nil, runs before the Linker sends a tether the
	// connection to a service. Tests set it.
	beforeHandOver func()
	// reconciling, when not nil, runs when a change of a task's names has read
	// what the Linker knows of its tether. Tests set it.
	reconciling func()
	// version replaces callsVersion when it is not zero.
	version uint32
	// noWatch keeps the Linker from watching the Runner, so that a test
	// ends tasks with reconcile alone. waitHold and watchPause replace
	// the constants of those names when they are not zero.
	noWatch    bool
	waitHold   int
	watchPause time.Duration
	// maxOwned replaces maxOwnedVolumes when it is not zero.
	maxOwned int
	// callBurst and callEvery replace the constants of those names when
	// they are not zero.
	callBurst int
	callEvery time.Duration
	// storeFault, when set, is asked before each write and each removal of
	// a record, with op "write" or "remove". An error that it returns is
	// the error of that write or removal, as a full state directory gives.
	storeFault func(op, id string) error
	// restored, when set, runs after the restore of each realm and task
	// that New restores, and before the restore of the next. A test acts
	// there, while the restore goes on.
	restored func(l *Linker, id string)
	// drawID, when set, replaces newID, so that a test chooses the ids.
	drawID func() string
	// checked, when set, runs in New between the checks of a new realm and
	// its start. A test acts there, with no lock held.
	checked func()
	// synced, when set, runs after each sync of a file or a directory in
	// the state directory, with its path.
	synced func(path string)
	// clock, when set, replaces the system clock for the start and the end
	// of a task, for the waits of a daemon and for the bound on calls, so
	// that a test moves time.
	clock clock
}

// Linker owns the realms and the tasks. It serves the root realm through
// Root, and each task on its own socket.
type Linker struct {
	// host is what the Linker asks of the host's services, at each request.
	host HostServices
	// spans sends the Linker's span of each call to the telemetry service
	// of the host, when the host has one.
	spans  *spanSender
	read   http.Handler
	runner RunnerClient
	dir    string
	// callers is the directory of the sockets of the attached tasks, and
	// aliveEvery the time after which a quiet Run gets an alive frame.
	callers string
	// controls is the directory of the sockets between the Linker and the
	// tethers, callsDir, or "" for a Linker without Config.Calls. watcher
	// sees the end of each connection that the Linker handed to a service,
	// and firstLines holds by task and name whether a server reads the first
	// line.
	controls   string
	watcher    *hangups
	firstLines sync.Map
	aliveEvery time.Duration
	// cutWait is the time for the Runner to give the end of a task whose
	// connection was cut.
	cutWait time.Duration
	// state is the directory of the records.
	state string
	log   *slog.Logger
	root  *Realm
	// rootRec is the record of the root, which holds its inward names in Own,
	// its words in Images, Networks and Devices, its tethers in Tethers, and
	// nothing else. It is guarded by mu. All are in root.held too, each name with its token, where a
	// call reads them with no lock.
	rootRec record
	// rootHeld says that the record of the root did not restore: it stays, and
	// no Bind writes over it. restoreRoot alone sets it.
	rootHeld bool
	// heldRealms are the records of the realms that are held, by a restore or
	// a later check. No child stands for such a realm, and the realm above, or
	// the root, keeps what it takes: see checkHeldRealmsLocked. It is guarded
	// by mu. A record that does not parse is not among them.
	heldRealms []record
	// heldServers are the daemons and tasks that are held, by a restore or a
	// later check, and have not ended: see holdWords. It is guarded by mu.
	heldServers []heldServer
	// hidden holds each name that the root binds and that noteHidden logged.
	// It is guarded by mu.
	hidden map[string]bool
	// callTimeout bounds a read of the Runner and a start. stopTimeout
	// bounds a stop and a removal.
	callTimeout time.Duration
	stopTimeout time.Duration
	// restoreWait bounds the wait for the Runner at start. restoreRetry is
	// the time between two tries.
	restoreWait  time.Duration
	restoreRetry time.Duration
	// retryFirst and retryMax bound the pause between two tries of a stop
	// that failed. See nextPause.
	retryFirst time.Duration
	retryMax   time.Duration
	maxRealms  int
	maxStarts  int
	maxEnded   int
	// maxConns bounds the open connections to each realm socket, and
	// still closes a connection on which nothing moves. See Listener.
	maxConns int
	still    time.Duration
	// maxOwned bounds the volumes that realms own, on the whole host:
	// maxOwnedVolumes, or Config.maxOwned.
	maxOwned int
	// callBurst and callEvery are the figures of each bucket of calls:
	// the constants of those names, or those of Config.
	callBurst int
	callEvery time.Duration
	// waitHold is the hold of each Wait of the watch, in seconds, and
	// watchPause the first pause after the Runner did not answer.
	waitHold   int
	watchPause time.Duration
	// storeFault is Config.storeFault, restored Config.restored, and
	// synced Config.synced.
	storeFault func(op, id string) error
	restored   func(l *Linker, id string)
	synced     func(path string)
	// listed, when set, runs between the list of the state directory and the
	// read of its records. Check sets it for a test.
	listed func()
	// drawID draws a new id: newID, or Config.drawID.
	drawID func() string
	// checked is Config.checked.
	checked func()
	// clock is the time of a task's start and end, of a daemon's waits and
	// of the bound on calls.
	clock clock

	// cascade holds a context, which Close cancels, and counts the
	// goroutines that try a stop or a removal again, and that stop tasks
	// with no record. Add happens under mu and only while closed is false,
	// so Close's Wait does not race it. The record of a call reads its end
	// too: see statusRecorder.CallerLeft.
	cascadeCtx    context.Context
	cancelCascade context.CancelFunc
	cascade       sync.WaitGroup
	// probe counts the goroutine of checkTelemetryCalls, which Close ends
	// with the watch. It is not in cascade: it lasts as long as the host has
	// no read service that answers.
	probe sync.WaitGroup

	mu     sync.Mutex
	closed bool
	// resolve is paths.Resolve, which says where a call goes down. A test sets
	// another, to see that the Linker goes where the answer says.
	resolve func(*paths.Realm, []string, paths.Path) paths.Answer
	// beforeHandOver is Config.beforeHandOver, and reconciling is
	// Config.reconciling.
	beforeHandOver func()
	reconciling    func()
	// version is what the Linker says to a tether: Config.version, or
	// callsVersion.
	version uint32
	// serveCalls counts the open calls into each served name. Its own lock
	// guards it, so that the end of a call never waits for mu.
	serveCalls serveCalls
	// describeTimeout replaces the constant of that name for each realm made
	// from now on, when it is not zero. Tests set it.
	describeTimeout time.Duration
	// restoring is true while New restores. restore serves each task as
	// soon as it is restored, before the realms and the tasks below it, so
	// until the restore is whole every call of RealmService and TaskService
	// answers errStopping: a call would read a part of the realms, or act on
	// a name whose realm the restore has not reached yet.
	restoring bool
	// realms holds each realm and each task that entered and is not being
	// removed: a realm, a task that runs, and a task that ended. A realm or
	// a task enters only after the Runner made it, so a reconcile never
	// sees one that the Runner has not made yet. New also puts here each
	// one that it restores.
	realms map[string]*child
	// launching holds each realm and task whose New or Run passed the caps
	// and the bounds and has not yet entered realms or failed: the starts in
	// flight. A name and a label are unique among those in realms and those here.
	launching map[*child]bool
	// above holds each id that a record names above it and that has no
	// record, as the last restore found them. freeID draws none of them: a
	// new realm of such an id would take the held records below it at the
	// next start.
	above map[string]bool
	// closing counts what each removal holds until its stop lands: each
	// realm and each task that was live when the removal began. Such a task
	// lives until the Runner's stop lands, which takes the grace period for
	// a task that ignores SIGTERM. The cap counts it until then, or a maker
	// could hold more tasks than the cap by removing realms and making new
	// ones. countClosingLocked changes it.
	closing int
	// removing holds each task that was live when its removal began and whose
	// removal has not landed. See liveTasksLocked.
	removing map[*child]bool
	// early holds the ends that the watch saw of tasks that are no realm's,
	// by id. A task can end before its Run returns, and so before it enters
	// realms; launch then ends it. See ended.
	early map[string]earlyEnd

	stopWatch context.CancelFunc
	watched   chan struct{}
}

// earlyEnd is the end of a task that the watch saw before the task entered
// Linker.realms.
type earlyEnd struct {
	run runner.Task
	at  time.Time
}

// child is a realm that New made, or a task that Run started, each in a realm
// of its own on the Runner's tree. A realm has no process and no socket. A
// task has a socket while it runs, and every process in it holds the task's
// realm.
type child struct {
	id string
	// path is the child's path: its parent's path and its id. A restart
	// rebuilds it from the records, parents first.
	path service.RealmPath
	dir  string
	// parent is the realm or the task that this one is directly below, or
	// nil for the root. A realm's parent is the realm that it is below, or
	// the root: a realm that a task makes is below the realm that the task
	// is in, and never below a task. A task's parent is the realm that it
	// runs in, or the task that ran it with no realm named.
	parent *child
	// rec is the child's record. A change that the Linker records is
	// written here and to the state directory under Linker.mu. Once the
	// child is in Linker.realms, the code writes single fields of rec and
	// never assigns the whole record: isRealm and the reads of Parent run
	// without the lock, and an assignment of the whole record races with them.
	rec record
	// part is a realm's own part of its name, and "" for a task. label is
	// a task's label, or "". Both are fixed when the child enters.
	part, label string
	// held is the names that the child holds. A task shares the set of
	// the realm or the task that it runs in, so a Bind of that realm
	// reaches it. A child of this one resolves its names through it.
	held *heldSet
	srv  *http.Server
	ln   net.Listener
	// realm is the Realm of the socket, and calls the Linker's part in the
	// calls of a task through its tether, or nil. calls is guarded by
	// Linker.mu.
	realm *Realm
	calls *taskCalls
	// served closes when the socket's server returns.
	served chan struct{}
	// closing is guarded by Linker.mu. It says that the child is being
	// removed, and it, and not an entry in Linker.realms, says whether
	// anything can be made below it: a task can call its socket before
	// the Runner's Start returns, which is before the task enters
	// Linker.realms. Whoever sets it closes the child. Linker.Close does
	// not set it: the Linker stops, and the child stays.
	closing bool
	// limiting is guarded by Linker.mu. It says that a Bind of the realm is
	// between its first unlock for Limit and the end of its work, set-back
	// included: another Bind of the realm that changes a limit is unavailable
	// meanwhile. See bind.
	limiting bool
	// ended is guarded by Linker.mu. It says that a task has ended, or that
	// a stop of it began: it serves nothing, and it stays in Linker.realms
	// until a Remove of it or of its realm. Whoever sets it closes the
	// task's socket and ends what the task started. See endTask.
	ended   bool
	endedAt time.Time
	// stopPending is guarded by Linker.mu. It says that the task is ended
	// in the Linker and that the Runner's stop of it has not landed: the
	// task still runs, and the cap counts it while it is in Linker.realms.
	// A removal takes it out of Linker.realms and counts it in
	// Linker.closing instead, so it counts once.
	stopPending bool
	// closingBelow is the part of Linker.closing that is below this child,
	// guarded by Linker.mu. A bound of a realm counts it.
	closingBelow int
	// run is a daemon's own state, which the Linker does not record. It is nil
	// for a realm and a task.
	run *daemonRun
	// heldServe are the names that the daemons and tasks of a realm serve and
	// that are held with their records, by a restore or a later check: no child
	// stands for such a one, and
	// the realm keeps its names. It is nil for anything but a realm, and
	// guarded by Linker.mu.
	heldServe []string
	// heldLocal are those that are local: see record.Local.
	heldLocal []string
	// heldHolds are the names that the realms directly below a realm hold and
	// that are held with their records, by a restore or a later check: no child
	// stands for such a realm, and a daemon or a task of the realm that serves one of the names
	// keeps it when the daemon or the task goes. It is nil for anything but a
	// realm, and guarded by Linker.mu.
	heldHolds []string
	// turns is the bucket of the calls of the tasks that are in a realm. It
	// is made with the first of their sockets, and guarded by Linker.mu. It is
	// nil for anything but a realm: see turnsOfLocked.
	turns *turns

	stopOnce  sync.Once
	closeOnce sync.Once
	closeErr  error
}

// heldServer is the record of a held daemon or task, and the realm that it is
// in. No child stands for it.
type heldServer struct {
	realm *child
	rec   record
}

// holdWords keeps the record r of a daemon or a task that is held below p, a
// realm, a daemon or a task, so that the words that it names stay, and the
// tethers that a task started with: see checkHeldRealmsLocked. The caller holds
// l.mu.
func (l *Linker) holdWords(p *child, r record) {
	if p != nil && !p.isRealm() {
		p = p.inRealm()
	}
	if p.isRealm() {
		l.heldServers = append(l.heldServers, heldServer{p, r})
	}
}

// hold keeps in the realm c the names that the held record r serves. The
// caller holds Linker.mu.
func (c *child) hold(r record) {
	if r.Local {
		c.heldLocal = append(c.heldLocal, r.Serve...)
	} else {
		c.heldServe = append(c.heldServe, r.Serve...)
	}
}

// isRealm reports whether c is a realm, and not a daemon, a task or the root.
func (c *child) isRealm() bool { return c != nil && c.rec.IsRealm }

// isDaemon reports whether c is a daemon.
func (c *child) isDaemon() bool { return c != nil && c.rec.IsDaemon }

// isTask reports whether c is a task.
func (c *child) isTask() bool { return c != nil && !c.rec.IsRealm && !c.rec.IsDaemon }

// isSlice reports whether the Runner holds c as a realm with no process: a
// realm or a daemon. A daemon is no realm to its callers: no name leads to
// it, and the tasks that it started are in the realm that it is in. Such a child
// has a name that is a part of a path of names, and a task has a label.
func (c *child) isSlice() bool { return c.isRealm() || c.isDaemon() }

// base returns the realm whose realms caller acts on. The host, a nil
// caller, acts on every realm, and base is nil. A task acts on the realms
// below the realm that it is in, whichever task of that realm made them, and
// base is that realm. ok is false for a task that reaches no RealmService by
// any path: it acts on no realm.
//
// Do not read a nil base with ok false as the host: check ok first.
func base(caller *child) (b *child, ok bool) {
	if caller == nil {
		return nil, true
	}
	b = caller.inRealm()
	if b == nil || len(caller.held.reached(RealmPath)) == 0 {
		return nil, false
	}
	return b, true
}

// inReach reports whether caller acts on the realm r: r is below the base of
// caller. A realm is below a realm or the root, never below a task, so every
// realm between the base and r is one that caller acts on too.
func inReach(caller, r *child) bool {
	b, ok := base(caller)
	return ok && r.isRealm() && r != b && b.realmPath().Contains(r.path)
}

// mayRead reports whether caller reads the task d: a task below caller, or a
// task in a realm that caller acts on, with the tasks below it.
func mayRead(caller, d *child) bool {
	return caller == nil || caller.path.Contains(d.path) || inReach(caller, d.inRealm())
}

// mayStop reports whether caller stops and removes the task d: a task that
// caller ran with no realm named, or a task that was run in a realm that
// caller acts on, whoever ran it. A task that d ran with no realm named is
// d's to stop: a stop of d ends it.
func mayStop(caller, d *child) bool {
	// A task that a daemon started was run in the daemon's realm.
	holder := d.parent
	if holder.isDaemon() {
		holder = holder.parent
	}
	return caller != nil && d.parent == caller || inReach(caller, holder)
}

// scopeOf returns the path in whose scope the Runner reads, stops and removes
// d for caller, which may read d: the path of caller for a task below it, and
// else the path of the top realm that caller acts on above d. The Runner
// finds d in it, and nothing of the realm that caller is in beside it.
func scopeOf(caller, d *child) service.RealmPath {
	if caller == nil {
		return service.RootPath()
	}
	if caller.path.Contains(d.path) {
		return caller.path
	}
	scope := caller.path
	for p := d; p != nil; p = p.parent {
		if inReach(caller, p) {
			scope = p.path
		}
	}
	return scope
}

// inRealm returns the realm that the task c is in: the first realm above it.
// A task that a task ran with no realm named holds that task's names, which
// are the names of that task's realm, so it is in that realm too. It is nil
// for a task below the root with no realm between.
func (c *child) inRealm() *child {
	p := c.parent
	for p != nil && !p.isRealm() {
		p = p.parent
	}
	return p
}

// fullName returns the name of the realm c as the host writes it: the name of
// each realm from the top one down to c, joined by "/". It is "" for a task.
func (c *child) fullName() string { return c.nameFrom(nil) }

// nameFrom returns the name of the realm c as one whose base is b writes it:
// the name of each realm below b down to c, joined by "/". It is "" for a
// task.
func (c *child) nameFrom(b *child) string {
	var parts []string
	for d := c; d != b && d.isRealm(); d = d.parent {
		parts = append(parts, d.part)
	}
	slices.Reverse(parts)
	return strings.Join(parts, "/")
}

// New makes a Linker, rebuilds the realms and the tasks that its records hold,
// and starts its watch of the tasks. Close stops it. See restore and watch.
func New(cfg Config) (*Linker, error) {
	if cfg.Runner == nil || cfg.Read == nil {
		return nil, errors.New("linker: no Runner")
	}
	if !filepath.IsAbs(cfg.RealmDir) {
		return nil, fmt.Errorf("linker: the realm directory %q is not an absolute path", cfg.RealmDir)
	}
	dir := filepath.Clean(cfg.RealmDir)
	if info, err := os.Stat(dir); err != nil {
		return nil, fmt.Errorf("linker: the realm directory: %w", err)
	} else if !info.IsDir() {
		return nil, fmt.Errorf("linker: the realm directory %s is not a directory", dir)
	}
	// This mode alone keeps another host user from a realm: the modes of a
	// realm directory and its socket admit everyone. See child.open.
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, fmt.Errorf("linker: the realm directory: %w", err)
	}
	if n := len(filepath.Join(dir, strings.Repeat("0", idLength), socketName)); n > maxSocketPath {
		return nil, fmt.Errorf("linker: the realm directory %s is too long: a realm socket path would be %d bytes, and a unix socket binds at %d bytes at most", dir, n, maxSocketPath)
	}
	if !filepath.IsAbs(cfg.SocketDir) {
		return nil, fmt.Errorf("linker: the socket directory %q is not an absolute path", cfg.SocketDir)
	}
	callers := filepath.Join(cfg.SocketDir, callersDir)
	if n := len(filepath.Join(callers, strings.Repeat("0", idLength))); n > maxSocketPath {
		return nil, fmt.Errorf("linker: the socket directory %s is too long: a socket path of an attached task would be %d bytes, and a unix socket binds at %d bytes at most", cfg.SocketDir, n, maxSocketPath)
	}
	controls := ""
	var watcher *hangups
	if cfg.Calls {
		controls = filepath.Join(cfg.SocketDir, callsDir)
		if n := len(filepath.Join(controls, strings.Repeat("0", idLength)+".sock")); n > maxSocketPath {
			return nil, fmt.Errorf("linker: the socket directory %s is too long: a control socket path would be %d bytes, and a unix socket binds at %d bytes at most", cfg.SocketDir, n, maxSocketPath)
		}
		if err := os.MkdirAll(controls, 0o700); err != nil {
			return nil, fmt.Errorf("linker: %w", err)
		}
		var err error
		if watcher, err = newHangups(); err != nil {
			return nil, fmt.Errorf("linker: %w", err)
		}
	} else if err := os.RemoveAll(filepath.Join(cfg.SocketDir, callsDir)); err != nil {
		return nil, fmt.Errorf("linker: %w", err)
	}
	if err := os.MkdirAll(callers, 0o700); err != nil {
		return nil, fmt.Errorf("linker: the directory of the sockets of the attached tasks: %w", err)
	}
	state, err := stateDir(cfg.StateDir, dir)
	if err != nil {
		return nil, fmt.Errorf("linker: %w", err)
	}
	log := cmp.Or(cfg.Log, slog.New(slog.DiscardHandler))
	l := &Linker{
		read:      cfg.Read,
		resolve:   paths.Resolve,
		runner:    cfg.Runner,
		dir:       dir,
		callers:   callers,
		controls:  controls,
		watcher:   watcher,
		state:     state,
		log:       log,
		realms:    map[string]*child{},
		launching: map[*child]bool{},
		removing:  map[*child]bool{},
		early:     map[string]earlyEnd{},
		rootRec:   record{ID: rootRecordID},
		hidden:    map[string]bool{},
		watched:   make(chan struct{}),
		restoring: true,

		callTimeout:  above0(cfg.callTimeout, callTimeout),
		stopTimeout:  above0(cfg.stopTimeout, stopCallTimeout),
		restoreWait:  above0(cfg.restoreWait, RestoreWait),
		restoreRetry: above0(cfg.restoreRetry, restoreRetry),
		retryFirst:   above0(cfg.retryFirst, defaultRetryFirst),
		retryMax:     above0(cfg.retryMax, defaultRetryMax),
		maxRealms:    above0(cfg.MaxRealms, DefaultMaxRealms),
		maxStarts:    above0(cfg.MaxStarts, DefaultMaxStarts),
		maxEnded:     above0(cfg.MaxEnded, DefaultMaxEnded),
		maxConns:     above0(cfg.MaxConnections, DefaultMaxConnections),
		maxOwned:     above0(cfg.maxOwned, maxOwnedVolumes),
		still:        above0(cfg.stillTimeout, stillTimeout),
		aliveEvery:   above0(cfg.aliveEvery, aliveEvery),
		cutWait:      above0(cfg.cutWait, endAfterCut),
		waitHold:     above0(cfg.waitHold, waitHold),
		watchPause:   above0(cfg.watchPause, watchPause),
	}
	l.beforeHandOver, l.reconciling = cfg.beforeHandOver, cfg.reconciling
	l.version = cmp.Or(cfg.version, callsVersion)
	if l.maxRealms+l.maxEnded > runner.MaxListTasks {
		return nil, fmt.Errorf("linker: a cap of %d live realms and tasks with %d ended tasks passes the %d tasks that the Runner lists; the greatest cap is %d", l.maxRealms, l.maxEnded, runner.MaxListTasks, runner.MaxListTasks-l.maxEnded)
	}
	l.storeFault = cfg.storeFault
	l.restored = cfg.restored
	l.synced = cfg.synced
	l.checked = cfg.checked
	l.drawID = newID
	l.clock = systemClock{}
	if cfg.clock != nil {
		l.clock = cfg.clock
	}
	l.callBurst = above0(cfg.callBurst, callBurst)
	l.callEvery = above0(cfg.callEvery, callEvery)
	if cfg.drawID != nil {
		l.drawID = cfg.drawID
	}
	l.host = cfg.Services
	if l.host == nil {
		l.host = noHost{}
	}
	l.spans = newSpanSender(l.host, l.log)
	l.cascadeCtx, l.cancelCascade = context.WithCancel(context.Background())
	root, err := l.realmOf(nil, RootRealm, service.RootPath(), nil)
	if err != nil {
		l.spans.close()
		return nil, fmt.Errorf("linker: %w", err)
	}
	l.root = root
	ctx, cancel := context.WithCancel(context.Background())
	l.stopWatch = cancel
	if err := l.restore(); err != nil {
		// Close stops serving what the restore served, and removes
		// nothing.
		close(l.watched)
		l.Close()
		return nil, fmt.Errorf("linker: %w", err)
	}
	if cfg.noWatch {
		close(l.watched)
	} else {
		go l.watch(ctx)
	}
	l.superviseDaemons()
	if cfg.Calls {
		l.probe.Go(func() { l.checkTelemetryCalls(ctx) })
	}
	return l, nil
}

// Root returns the handler of the root realm. Serve it with NewServer on a
// listener from Listener.
func (l *Linker) Root() http.Handler { return l.root }

// above0 returns n, a setting, or its default when n is not above 0.
func above0[T int | time.Duration](n, otherwise T) T {
	if n > 0 {
		return n
	}
	return otherwise
}

// noHost is a host with no service.
type noHost struct{}

func (noHost) Names() ([]string, error)   { return nil, nil }
func (noHost) Lookup(string) http.Handler { return nil }

// reservedName reports whether name starts with "sealab" in any case, as
// host.ValidName refuses for a service of the host. No volume has such a name:
// the Runner marks what is its own by that prefix. A path of a realm and a
// served name have no such rule.
func reservedName(name string) bool { return strings.HasPrefix(strings.ToLower(name), "sealab") }

// realmTable is what the names of one realm reach: the system's services,
// bound to the realm, and the host's services as they are now. A realm
// reaches only the paths that it holds. It never reaches a service of the
// Runner, which only the Linker calls.
type realmTable struct {
	l   *Linker
	own http.Handler
	// from is the realm that the calls through the table are from, or nil for
	// the root and a task below the root. It counts a call into a served
	// name; see serverCall. The bound walks its parent pointers, which stay
	// when the realm leaves l.realms.
	from *child
}

// server returns the handler of a call into the server that token leads to,
// from the realm of the table, or nil.
func (t *realmTable) server(token string) http.Handler {
	t.l.noteHidden(token)
	return t.l.serverCall(token, t.from)
}

// noteHidden logs that the host has a service of a name that the root binds,
// when token is the token of such a name. The root's binding holds, so nothing
// reaches the service. It logs once for each binding.
func (l *Linker) noteHidden(token string) {
	rest, ok := strings.CutPrefix(token, rootToken)
	if !ok {
		return
	}
	_, after, _ := strings.Cut(rest, "!")
	_, name, ok := strings.Cut(after, "!")
	if !ok {
		return
	}
	l.mu.Lock()
	noted := l.hidden[name]
	l.mu.Unlock()
	if noted || !l.hostHas(name) {
		return
	}
	l.mu.Lock()
	to, bound := l.rootRec.Own[name]
	noted = l.hidden[name]
	if bound {
		l.hidden[name] = true
	}
	l.mu.Unlock()
	if bound && !noted {
		l.log.Warn("a service of the host has a name that the root binds, and nothing reaches it while the root binds the name", slog.String("service", name), slog.String("source", to))
	}
}

func (t *realmTable) names() ([]string, error) {
	names, err := t.l.hostKeys()
	if err != nil {
		return nil, err
	}
	names = append(names, t.l.root.held.load().names...)
	slices.Sort(names)
	return slices.Compact(names), nil
}

// hostKeys returns the key of each path that the root holds with no bind: of
// each service of the host now, and of the services that the Linker serves
// itself. It adds no name that the root binds, and takes none out: a service
// of the host can have such a name.
func (l *Linker) hostKeys() ([]string, error) {
	listed, err := l.host.Names()
	if err != nil {
		return nil, fmt.Errorf("the host's services cannot be listed: %w", err)
	}
	keys := make([]string, 0, len(listed)+4)
	for _, name := range listed {
		if host.ValidName(name) && !systemSet(name) {
			keys = append(keys, todayKey(name))
		}
	}
	return append(keys, RealmPath, TaskPath, VersionPath, VolumePath), nil
}

// hostHas reports whether the host has a service of the name now. A set of
// the system's is no service of the host.
func (l *Linker) hostHas(name string) bool {
	return !systemSet(name) && host.ValidName(name) && l.host.Lookup(name) != nil
}

// lookup returns the handler of name, which is the name of a service of the
// table, as outside gives it, or a token. A token leads to a server, or to
// nothing now.
func (t *realmTable) lookup(name string) http.Handler {
	switch {
	case isToken(name):
		return t.server(name)
	case systemName(name):
		return t.own
	case systemSet(name), !host.ValidName(name):
		return nil
	}
	return t.l.host.Lookup(name)
}

// Listener returns ln with the bound on connections and the stillness of
// docs/realm-contract.md, "The socket" and "What the Linker does", for the
// root realm's socket. Every other realm's socket has its own, from the same
// figures. The root's socket is bound as any other: an operator's script
// that opens connections in a loop is held as a realm's is. Its calls have no
// bound on their rate.
func (l *Linker) Listener(ln net.Listener) net.Listener {
	return l.bound(RootRealm, nil)(ln)
}

// bound returns the function that adds the bound on connections and the
// stillness to the listener of the realm called name, and the bound on the
// rate of calls when t is not nil.
func (l *Linker) bound(name string, t *turns) func(net.Listener) net.Listener {
	return func(ln net.Listener) net.Listener {
		b := newBoundListener(ln, l.maxConns, l.still, name, l.log)
		b.turns = t
		return b
	}
}

// Close stops the Linker. It is not the end of any realm or task: it stops the
// watch and stops serving every task's socket, and it leaves each directory,
// socket file and record, and each task. The next Linker on the same
// directories rebuilds the realms and the tasks, as after a crash. Do not
// remove the realms here: a realm that goes takes every realm and task below
// it with it.
//
// A New or a Run in progress when Close is called fails, and tries once to
// remove what it made. Close abandons the stops that it tries again: it
// cancels their calls and waits for them to return. Each of them is recorded,
// so the next Linker tries it again.
func (l *Linker) Close() error {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil
	}
	l.closed = true
	all := slices.Collect(maps.Values(l.realms))
	calls := l.allLocked()
	l.mu.Unlock()

	// The calls of the tasks stop while the Linker holds each realm: with a
	// realm gone, a name leads nowhere, and a change of names would cut a
	// connection that goes on.
	for _, c := range calls {
		l.stopCalls(c, false)
	}
	l.mu.Lock()
	clear(l.realms)
	l.mu.Unlock()

	l.stopWatch()
	<-l.watched
	l.probe.Wait()
	l.cancelCascade()
	l.cascade.Wait()
	for _, c := range all {
		c.stopServing()
	}
	if l.watcher != nil {
		l.watcher.close()
	}
	l.spans.close()
	return nil
}

// watch acts on the end and the removal of each task, until ctx ends. It holds
// the Runner's Wait in the root's scope. When an event says that a task
// exited, failed or was stopped, the task ends: see endTask. When an event
// says that a task or a realm was removed, the Linker forgets it.
//
// The watch lists the tasks and reconciles at its start, after a Wait that
// reports dropped events, and after the Runner did not answer, as after a
// restart of the Runner. In each case it first takes a cursor, with a Wait
// that does not hold, and only then lists: an end after the list is then an
// event after the cursor, and nothing falls between the two.
//
// An end does not wait for the Runner's stops: they go on in the background,
// so that a slow stop does not hold the next Wait.
func (l *Linker) watch(ctx context.Context) {
	defer close(l.watched)
	cursor := ""
	list := true
	pause := l.watchPause
	warned := false
	for ctx.Err() == nil {
		hold := l.waitHold
		if list {
			hold = 0
		}
		waitCtx, cancel := context.WithTimeout(ctx, time.Duration(hold)*time.Second+l.callTimeout)
		out, err := l.runner.Wait(waitCtx, service.RootPath(), cursor, hold)
		cancel()
		if err == nil {
			if warned {
				l.log.Info("the Runner answers the watch again")
				warned = false
			}
			cursor = out.Cursor
			for _, ev := range out.Events {
				l.ended(ev)
			}
			// The list comes after the cursor of this answer, so an end
			// after the list is an event after the cursor. A task that
			// both find ends once.
			if list = list || out.Dropped > 0; list {
				if err = l.reconcile(ctx); err == nil {
					list = false
				}
			}
		}
		if err == nil {
			pause = l.watchPause
			continue
		}
		if ctx.Err() != nil {
			return
		}
		if !warned {
			l.log.Warn("the Runner did not answer the watch, or did not make a realm again; the Linker lists the tasks again", slog.Any("error", err))
			warned = true
		}
		var e *service.Error
		if errors.As(err, &e) && e.Code == service.InvalidArgument {
			// The Runner refuses the cursor. A fresh one starts from
			// now, and the list covers what came before.
			cursor = ""
		}
		list = true
		if !sleepIn(ctx, pause) {
			return
		}
		pause = nextPause(pause, watchPauseMax)
	}
}

// ended acts on an event: it ends a task that an event says exited, failed,
// was stopped or was removed. An end of a task that is no realm's is kept for
// earlyKeep, in case its Run has not yet returned.
//
// A removal that the Linker began took its child out of l.realms, so an event
// of a removal that finds a child there is a loss: the Runner no longer holds
// a task that no Remove ended, as when an operator stops the slices. The task
// ends, lost, and stays until a Remove. A realm has no event; a Run or a
// reconcile makes it again.
func (l *Linker) ended(ev runner.Event) {
	gone := ev.State == runner.StateRemoved
	if !gone && !runner.Ended(ev.State) {
		return
	}
	run := runner.Task{ID: ev.ID, Parent: ev.Parent, Label: ev.Label, State: ev.State, ExitCode: ev.ExitCode, Reason: ev.Reason}
	l.mu.Lock()
	c := l.realms[ev.ID]
	if c == nil && gone {
		l.mu.Unlock()
		return
	}
	if c == nil {
		now := time.Now()
		for id, e := range l.early {
			if now.Sub(e.at) > earlyKeep {
				delete(l.early, id)
			}
		}
		l.early[ev.ID] = earlyEnd{run: run, at: now}
		l.mu.Unlock()
		return
	}
	l.mu.Unlock()
	if gone {
		if c.isTask() {
			l.loseLater(c)
		}
		return
	}
	l.endLater(c, "the task "+ev.State, &run)
}

// reconcile lists the tasks and acts on each realm and task whose state the
// Runner gives otherwise than the Linker holds it, as the restore does at
// start: a realm that the Runner no longer lists is made again, parents first
// (see ensureOne), and goes only when the Runner says that it cannot exist; a
// task that the Runner no longer lists ends, lost, and stays (see lostRun); a
// task that ended ends; and a realm or a task whose parent the Runner gives
// otherwise is held. An error of the list changes nothing: the Runner may
// only be restarting. A make that fails and keeps its realm fails the
// reconcile, so that the watch lists again.
//
// It takes the realms and the tasks before it lists: each enters
// Linker.realms only after the Runner made it, so each that it takes is in
// the list until the Runner removes it.
//
// It does not wait for the Runner's stops.
func (l *Linker) reconcile(ctx context.Context) error {
	l.mu.Lock()
	all := slices.Collect(maps.Values(l.realms))
	ended := map[*child]bool{}
	for _, c := range all {
		ended[c] = c.ended
	}
	l.mu.Unlock()
	byID, err := l.runsOf(ctx, service.RootPath(), false)
	if err != nil {
		return err
	}
	// A realm is made again only after the realm above it, and a realm that
	// goes takes the realms below it with it.
	slices.SortFunc(all, func(a, b *child) int { return cmp.Compare(a.path.Depth(), b.path.Depth()) })
	var failed error
	for _, c := range all {
		run, ok := byID[c.id]
		var e *service.Error
		switch {
		case !ok && c.isSlice():
			switch err := l.ensureOne(ctx, c); {
			case errors.As(err, &e) && e.Code == service.InvalidArgument:
				l.closeLater(c, reasonNotMade)
			case err != nil && err != errRealmGoing && failed == nil:
				failed = fmt.Errorf("the Runner did not make the realm %s again: %w", c.id, err)
			}
		case !ok && ended[c]:
			// An ended task stays until a Remove, also when the Runner
			// no longer holds it.
		case !ok:
			l.loseLater(c)
		case parentDiffers(c.rec.Parent, run):
			l.hold(c, run)
		case c.isSlice() != (run.State == runner.StateOpen):
			l.closeLater(c, reasonDiffer)
		case ended[c]:
			// An ended task stays until a Remove.
		case runner.Ended(run.State):
			l.endLater(c, "the task "+run.State, &run)
		}
	}
	return failed
}

// loseLater ends the task c, which the Runner no longer holds, and stops it in
// the Runner in the background, with every task below it. After a reboot the
// stop finds nothing. Do not drop it: a listing that a reload of systemd
// overlapped can lack a task that runs, and the Linker must not leave a task
// running that it no longer serves.
func (l *Linker) loseLater(c *child) {
	lost := lostRun(c.id)
	if job, _ := l.endTask(c, "the Runner no longer holds it", nil, true, &lost); job != nil {
		l.retryStop(job, 0)
	}
}

// parentDiffers reports whether the Runner lists run below another parent than
// parent names. A list of the root's scope gives no parent for a task or a realm
// that is directly below the root, and the parent's id for any other.
// It takes the parent alone: a copy of the whole record, which bind and
// endTask write under l.mu, would race with that write.
func parentDiffers(parent string, run runner.Task) bool {
	want := parent
	if want == RootRealm {
		want = ""
	}
	return run.Parent != want
}

// hold closes c, whose record and the Runner differ on its parent, and stops
// nothing of it. It leaves c's record as it is. Everything below c goes.
//
// A record names a child's parent, and the parent decides the names; the
// Runner places the child, and its place decides which Stop reaches it. When
// the two differ, the Linker cannot prove that the Runner's task is c's, so it
// must not serve c, and it must not stop the task: a Stop by id would stop a
// task, with every task below it, that may be another's. The record stays, so
// that the sweep at the next start does not take the task for one that no
// record names, and the next restore holds c again. The operator decides.
//
// Each child below c by the records is the Linker's: its record names c, and
// it goes with a removal of its own.
func (l *Linker) hold(c *child, run runner.Task) {
	l.mu.Lock()
	if c.closing {
		l.mu.Unlock()
		return
	}
	c.closing = true
	l.kickLocked(c)
	rec := c.rec
	if c.isRealm() {
		l.heldRealms = append(l.heldRealms, rec)
	}
	if l.realms[c.id] == c {
		delete(l.realms, c.id)
	}
	if !c.isRealm() && !c.ended {
		l.holdWords(c.parent, rec)
	}
	if !c.isRealm() && !c.ended && c.parent.isRealm() && len(rec.Serve) > 0 {
		// A daemon or a task that is held keeps its names in its realm, as after a
		// restore.
		c.parent.hold(rec)
		l.refreshHeldLocked(c.parent)
	}
	if c.isRealm() && c.parent.isRealm() {
		// A realm that is held holds its names still, as after a restore.
		c.parent.heldHolds = slices.AppendSeq(c.parent.heldHolds, maps.Values(rec.Services))
	}
	// A child below c whose own New or Run has not returned finds c closing
	// when it lands, and removes itself.
	var tops []*child
	for _, d := range l.realms {
		if d.parent == c {
			tops = append(tops, d)
		}
	}
	l.mu.Unlock()
	l.logHeld(rec, run)
	l.closeOne(c, reasonParent)
	for _, d := range tops {
		l.closeLater(d, kindOf(c)+" "+c.id+" is held")
	}
}

// logHeld logs that the child of r is held. See hold.
func (l *Linker) logHeld(r record, run runner.Task) {
	l.log.Error("held: its record and the Runner differ on its parent, so the Linker serves it no more and stops none of its tasks; its record stays",
		slog.String("realm", r.ID), labelAttr(r.Label), slog.String("parent", r.Parent), slog.String("runner_parent", run.Parent))
}

// kindOf returns "realm" for a realm, "daemon" for a daemon and "task" for a
// task.
func kindOf(c *child) string {
	switch {
	case c.isRealm():
		return "realm"
	case c.isDaemon():
		return "daemon"
	}
	return "task"
}

// realmOf makes the Realm that serves the socket of c, at path, whose names are
// held. self is nil for the root, the host's socket, which holds every name of
// the host's table under its own name. held is nil for it too, and realmOf makes
// the set, which restoreRoot and bindOwn fill with what the root holds.
//
// The tree of the root says that a server has the name of each set of the
// system's. A bind of the root below such a set then takes its own path, and
// no other path of the set from the Linker.
func (l *Linker) realmOf(self *child, name string, path service.RealmPath, held *heldSet) (*Realm, error) {
	if held == nil {
		// The root alone has no held set yet.
		held = newHeldSet(nil, heldWords{}).of(RootRealm, nil)
		held.hostHas = func(name string) bool { return systemSet(name) || l.hostHas(name) }
	}
	t := &realmTable{l: l}
	if self != nil {
		if r := self.inRealm(); r != nil {
			t.from = r
		}
	}
	realm, err := newRealmHeld(name, path, t, held, self == nil, l.log)
	if err != nil {
		return nil, err
	}
	if self != nil {
		realm.self = func() selfInfo { return l.selfOf(self) }
		// The record's trace never changes, so the realm holds its own copy.
		realm.trace, realm.traced = service.ParseTraceParent([]string{self.rec.Trace})
		// The task's calls are below the span of its life, when its
		// record holds one.
		if realm.traced && validSpanID(self.rec.Span) {
			realm.trace.SpanID = self.rec.Span
		}
		switch by := self.rec.TraceBy; by {
		case service.TraceByLinker, service.TraceByClient, service.TraceByMaker:
			realm.traceBy = by
		}
	}
	realm.clock = l.clock
	if l.describeTimeout != 0 {
		realm.describeTimeout = l.describeTimeout
	}
	realm.volumes = func(ctx context.Context) ([]volumeEntry, error) { return l.volumesOf(ctx, self) }
	realm.spans = l.spans
	realm.closing = l.cascadeCtx.Done()
	own := service.Handler(l.realmService(self, realm), l.taskService(self, realm), l.volumeService(self), l.versionService())
	t.own = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A description is whole during the restore, and GET / reads it.
		if r.Method != http.MethodGet && l.isRestoring() {
			service.WriteError(w, errStopping)
			return
		}
		own.ServeHTTP(w, r)
	})
	return realm, nil
}

// isRestoring reports whether New is still restoring. See Linker.restoring.
func (l *Linker) isRestoring() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.restoring
}
