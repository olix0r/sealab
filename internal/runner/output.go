package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// What a task printed. A task is one unit, in which sealab-tether, in the seat
// of podman's monitor, takes both streams from pipes and writes them to <id>,
// the result, and <id>.log, the log, which the Runner made (seat.go). With
// tethers it writes the facts to <id>.facts too. The Runner writes none of
// these bytes and takes no byte of a task.
//
// The limit binds <id>: the result is its first limit bytes. sealab-tether
// writes no byte of it past the bound that it got, the limit rounded up to a
// block, so the file has a hole from there, and the Runner counts and sends its
// own limit of it. The file's size counts the bytes printed on standard output.
// No order between the two streams is kept. The same limit bounds the bytes that
// the end of a log holds.
//
// The Runner keeps nothing of this in memory that a restart would lose: the
// size, the kept bytes and the dropped count all come from the file. A task
// never waits for the Runner, so a Runner that is down for a while costs no
// byte of either stream.
//
// A follow of Output of stdout reads the file as it grows. It sends no byte at
// or past the limit, still waits for the end of the task, and ends after its
// last look at the file. A follow of stderr reads the file of the log as it grows.
// Both share one check of the task's end per task. The Runner keeps no state
// for a follow beyond that check, so a stop or a restart of the Runner ends
// it, and a new follow of stdout starts where its caller's from says. A file
// that shrinks where the follow sees it cuts the follow, and a file that
// shrinks and grows again between two looks is not seen.
//
// The directory must be on a disk. On a tmpfs, the pages of the file are
// charged to the memory of the task that writes them, and a task with a memory
// limit is killed by its own output.
//
// The file <id>.stopped beside it is the mark of a stop: the Runner makes it
// before it stops a live task, and the reason of the task's end is "stopped"
// when it exists. It lives in the same directory so that it outlives a
// restart of the Runner and goes with the output when the task is removed.
// The event log keeps the reason in memory too, once it is decided; see
// events.reasonLocked.
//
// The files of an id go with its task. The file of an id lives from the Start of its task to the removal of the
// task, on one inode: create makes a fresh inode and refuses an id whose file
// or mark is still there. Each reader opens the file once, without following a
// link, and then reads and counts through that descriptor. An id is
// unique on the host, so this matters only if an id came back; then no
// answer or count of an earlier task reaches the file of a later one.
//
// The directory belongs to the Runner's user and has mode 0700; see
// CheckOutput. No task mounts it, and the container holds pipes to
// sealab-tether and no file of the directory, so each file stays the host
// user's. Whoever can write into the directory as the host user can already do
// all that the Runner can, so the Runner checks the directory once, at its
// start, and trusts it after that.

const (
	// DefaultOutputLimit is the number of bytes of each of a task's streams
	// that the Runner keeps when no limit is given: the first bytes of
	// standard output, and the bound of an answer with the end of the log.
	DefaultOutputLimit = 1 << 20

	// outputChunk is the part of a file that Output reads and sends at once.
	outputChunk = 32 << 10
	// followPoll is the pause of a follow that has sent every byte of its
	// file: after it, the follow looks at the file again, and at the check of
	// the task's end.
	followPoll = 100 * time.Millisecond
	// maxOutputBody bounds the body of a call of Output.
	maxOutputBody = 4 << 10

	stoppedSuffix = ".stopped"
	// The file where the task's monitor leaves its pid, and the empty mark that
	// says that sealab-tether is the main process of the task's unit.
	pidSuffix = ".pid"
	runSuffix = ".run"

	// The values of the member stream of Output.
	StreamStdout = "stdout"
	StreamStderr = "stderr"
	StreamTether = "tether"

	// OutputDroppedHeader is the header of an answer of Output of stdout that
	// gives the number of bytes that the task printed before the first byte of
	// the answer. It and Content-Length come from one look at the file.
	OutputDroppedHeader = "Output-Dropped"

	// The flags of fallocate(2), and the whence of lseek(2) that finds the
	// next data and the next hole. The package syscall names none.
	fallocKeepSize  = 0x01
	fallocPunchHole = 0x02
	seekData        = 3
	seekHole        = 4

	// The values of the member reason.
	ReasonSelf    = "self"
	ReasonStopped = "stopped"
	ReasonTether  = "tether"
)

// outputs is the output directory. A zero dir is no directory: the Runner then
// gives a task no file, and every count is 0.
type outputs struct {
	dir   string
	limit int64
	// tethers is the directory of the files of the tasks' tethers, which go
	// with their tasks' output.
	tethers string
	// logs is the directory of the files of the logs: dir, and the directory
	// of the seccomp profile for a Runner with no dir.
	logs string

	// mu guards pending and ends.
	mu sync.Mutex
	// pending holds the ids of removed tasks whose file or mark could not be
	// removed. Each later removal tries again, and the sweep of the next
	// Runner removes what is left. The id has no unit, and create
	// refuses it while either name is there, so no later task's file can be
	// removed by a try.
	pending map[string]struct{}
	// ends holds the check of the end of each task that a follow waits for,
	// by the task's id and the inode of its file <id>, whichever stream
	// follows; see watchEnd.
	ends map[endKey]*ending
}

// punch frees the bytes of the open file fd from off to off+n. Tests replace
// it with a file system that cannot.
var punch = func(fd int, off, n int64) error {
	return syscall.Fallocate(fd, fallocKeepSize|fallocPunchHole, off, n)
}

// outputs returns the Runner's output directory, which it makes at the first
// use.
func (r *Runner) outputs() *outputs {
	r.outOnce.Do(func() {
		limit := r.OutputLimit
		if limit <= 0 {
			limit = DefaultOutputLimit
		}
		limit = min(limit, maxKeep)
		var logs string
		if r.Output != "" || r.Realms != "" {
			logs = filepath.Dir(r.seccompPath())
		}
		r.out = &outputs{dir: r.Output, tethers: r.tethersDir(), logs: logs, limit: limit, pending: map[string]struct{}{}, ends: map[endKey]*ending{}}
	})
	return r.out
}

// path returns the file of the task id. It is built from a checked id alone.
func (o *outputs) path(id string) (string, bool) {
	if o.dir == "" || !service.ValidID(id) {
		return "", false
	}
	return filepath.Join(o.dir, id), true
}

// errLeftOver refuses a Start whose id still has the file or the mark of an
// earlier task.
var errLeftOver = errors.New("the output of an earlier task of the id is still there")

// openFile opens a file of the directory without following a link and
// without waiting on a FIFO, and refuses anything but a regular file.
func openFile(p string, flag int) (*os.File, error) {
	f, err := os.OpenFile(p, flag|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("%s is not a regular file", p)
	}
	return f, nil
}

// tetherNames returns the paths of the files of the tethers of the task id.
func (o *outputs) tetherNames(id string) []string {
	if o.tethers == "" || !service.ValidID(id) {
		return nil
	}
	p := filepath.Join(o.tethers, id)
	return []string{p, p + tetherLock}
}

// create makes the empty file of a new task, mode 0600, on a fresh inode. It
// returns errLeftOver when the id still has a file or a mark: Start has checked
// that no unit has the id, so the file is of a task that was removed and whose
// removal failed or has not yet happened, and the file must not be given to a
// new task while an answer or a removal may still act on it.
func (o *outputs) create(id string) (string, error) {
	// A removal of the files of a task's tethers or logs that failed is tried
	// again, and must not reach those of a later task. sealab-tether would
	// also write into a file that it finds.
	for _, name := range slices.Concat(o.tetherNames(id), o.logNames(id), o.runNames(id)) {
		if _, err := os.Lstat(name); err == nil {
			return "", errLeftOver
		}
	}
	p, ok := o.path(id)
	if !ok {
		return "", nil
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY|syscall.O_NOFOLLOW, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return "", errLeftOver
	}
	if err != nil {
		return "", err
	}
	f.Close()
	if _, err := os.Lstat(p + stoppedSuffix); !errors.Is(err, fs.ErrNotExist) {
		os.Remove(p)
		if err == nil {
			err = errLeftOver
		}
		return "", err
	}
	return p, nil
}

// remove removes the file of a removed task and its mark. A name that cannot be
// removed is tried again by each later removal.
func (o *outputs) remove(id string) error {
	o.retryRemoves()
	err := o.removeNow(id)
	if err != nil {
		o.mu.Lock()
		o.pending[id] = struct{}{}
		o.mu.Unlock()
	}
	return err
}

func (o *outputs) removeNow(id string) error {
	// The result goes last: while it is there, no later task of the id has
	// files, which openLog relies on.
	names := slices.Concat(o.tetherNames(id), o.logNames(id), o.runNames(id))
	if p, ok := o.path(id); ok {
		names = append(names, p, p+stoppedSuffix)
	}
	var errs []error
	for _, name := range names {
		if err := os.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// retryRemoves tries again each removal that failed.
func (o *outputs) retryRemoves() {
	o.mu.Lock()
	ids := make([]string, 0, len(o.pending))
	for id := range o.pending {
		ids = append(ids, id)
	}
	o.mu.Unlock()
	for _, id := range ids {
		if o.removeNow(id) != nil {
			continue
		}
		o.mu.Lock()
		delete(o.pending, id)
		o.mu.Unlock()
	}
}

// look returns, from one look at the open file f of standard output, its size
// and the range of the kept bytes, from 0 to min(size, limit), and never a byte
// of a hole: a Runner with a smaller limit may have freed the file from its own
// limit on, and a hole is no kept byte. A task's file is written only by
// appends, so it has no other hole. A task that truncates its own file harms
// only its own output: the kept bytes stay inside the size.
func (o *outputs) look(f *os.File) (size, to int64, err error) {
	info, err := f.Stat()
	if err != nil {
		return 0, 0, err
	}
	size = info.Size()
	to = min(size, o.limit)
	if to == 0 {
		return size, 0, nil
	}
	switch hole, err := syscall.Seek(int(f.Fd()), 0, seekHole); {
	case err == nil:
		to = min(to, hole)
	case errors.Is(err, syscall.ENXIO):
	default:
		return 0, 0, fmt.Errorf("cannot find the kept bytes of %s: %w", f.Name(), err)
	}
	return size, to, nil
}

// counts returns the bytes of a task's standard output that the Runner keeps,
// and the bytes that it dropped after them, from one look at the file. A task
// with no file has printed nothing. Any other failure is an error, and not a
// count of 0.
func (o *outputs) counts(id string) (kept, dropped int64, err error) {
	p, ok := o.path(id)
	if !ok {
		return 0, 0, nil
	}
	f, err := openFile(p, os.O_RDONLY)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, err
	}
	defer f.Close()
	size, to, err := o.look(f)
	if err != nil {
		return 0, 0, err
	}
	return to, size - to, nil
}

// mark makes the mark of a stop of the task id.
func (o *outputs) mark(id string) error {
	p, ok := o.path(id)
	if !ok {
		return nil
	}
	f, err := os.OpenFile(p+stoppedSuffix, os.O_CREATE|os.O_WRONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return err
	}
	return f.Close()
}

// unmark removes the mark of a stop of the task id.
func (o *outputs) unmark(id string) error {
	p, ok := o.path(id)
	if !ok {
		return nil
	}
	if err := os.Remove(p + stoppedSuffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// keepCode writes into the mark of a stop of the task id the exit status of
// its end, which the log decided. A task that a stop ended and that exited
// clean is unloaded at once, so only the Runner saw its status, and the next
// Runner reads it here. A mark that holds nothing gives no status. It writes
// nothing when there is no mark.
func (o *outputs) keepCode(id string, code *int) error {
	p, ok := o.path(id)
	if !ok || code == nil {
		return nil
	}
	f, err := os.OpenFile(p+stoppedSuffix, os.O_WRONLY|os.O_TRUNC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = f.WriteString(strconv.Itoa(*code))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// keptCode returns the exit status that keepCode wrote into the mark of the
// task id, or nil.
func (o *outputs) keptCode(id string) *int {
	p, ok := o.path(id)
	if !ok {
		return nil
	}
	f, err := os.OpenFile(p+stoppedSuffix, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 16))
	if err != nil {
		return nil
	}
	n, err := strconv.Atoi(string(b))
	if err != nil {
		return nil
	}
	return &n
}

// reason returns the reason of the end of the task id, which has ended. killed
// says that the main process of its unit did not exit.
func (o *outputs) reason(id string, killed bool) string {
	p, ok := o.path(id)
	if !ok {
		return ReasonSelf
	}
	if _, err := os.Lstat(p + stoppedSuffix); err == nil {
		return ReasonStopped
	}
	if _, err := os.Lstat(p + runSuffix); killed && err == nil {
		return ReasonTether
	}
	return ReasonSelf
}

// neverRan reports whether the task id, whose unit systemd does not hold, never
// ran: the Runner made its mark <id>.run, and no monitor left its pid. The
// monitor writes the pid before it starts the task, and the file stays until
// the removal of the task, so a unit that ended clean, which systemd unloads,
// has it. A task with no mark is of another form, and is not judged.
func (o *outputs) neverRan(id string) bool {
	p, ok := o.path(id)
	if !ok {
		return false
	}
	if _, err := os.Lstat(p + runSuffix); err != nil {
		return false
	}
	_, err := os.Lstat(p + pidSuffix)
	return errors.Is(err, fs.ErrNotExist)
}

// CheckOutput checks the output directory before the Runner serves. The
// directory must be a directory and not a link, belong to the Runner's user,
// and have mode 0700, so that no other user can read a task's output or put a
// file in it; "mkdir -p -m 0700" keeps the mode of a directory that exists,
// so the unit alone does not ensure it. Its file system must free a range of
// a file with FALLOC_FL_PUNCH_HOLE: without that, each log would hold every
// byte that its task printed. It must show the range as a hole to SEEK_DATA:
// without that, the Runner cannot find where a log starts.
func CheckOutput(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("the output directory: %w", err)
	}
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		return fmt.Errorf("the output directory %s is a link; give the directory itself", dir)
	case !info.IsDir():
		return fmt.Errorf("the output directory %s is not a directory", dir)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != os.Geteuid() {
		return fmt.Errorf("the output directory %s does not belong to the Runner's user, uid %d", dir, os.Geteuid())
	}
	if perm := info.Mode().Perm(); perm != 0o700 {
		return fmt.Errorf("the output directory %s has mode %04o, and it must have 0700", dir, perm)
	}
	return probePunch(dir)
}

// probePunch writes two blocks to a file of dir, frees the first and looks for
// the second. The file's name is not an id, so no sweep sees it.
func probePunch(dir string) error {
	f, err := os.CreateTemp(dir, ".probe-")
	if err != nil {
		return fmt.Errorf("the output directory %s: cannot make a file: %w", dir, err)
	}
	defer os.Remove(f.Name())
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	bs := int64(4096)
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Blksize > 0 {
		bs = int64(st.Blksize)
	}
	if _, err := f.Write(make([]byte, 2*bs)); err != nil {
		return fmt.Errorf("the output directory %s: cannot write a file: %w", dir, err)
	}
	if err := punch(int(f.Fd()), 0, bs); err != nil {
		return fmt.Errorf("the file system of the output directory %s cannot free the start of a file with FALLOC_FL_PUNCH_HOLE, so each task's output would grow without bound: %w; put the directory on a disk file system that can, such as ext4, xfs or btrfs", dir, err)
	}
	if at, err := syscall.Seek(int(f.Fd()), 0, seekData); err != nil || at != bs {
		return fmt.Errorf("the file system of the output directory %s does not show a freed block as a hole: SEEK_DATA gives %d and %v, not %d; put the directory on a disk file system that does, such as ext4, xfs or btrfs", dir, at, err, bs)
	}
	return nil
}

// sweepOutputLocked clears what the Runner finds of what it did not leave
// itself, by units, a listing of every realm unit that no reload of systemd
// overlapped, taken under mu. It returns the number of files that it removed.
// Watch calls it once, with its first listing that no reload overlapped.
//
// It removes each file of the output directory whose task has no unit, with
// its mark and its logs, and each file of tethers whose task has no unit, and each mark of
// a task that is live with no stop pending: a task
// that was removed while no Runner ran left its file, and a Runner that ended
// between the mark of a stop and the stop left a mark on a task that goes on,
// which a later end by itself must not read. A task whose stop systemd took
// has a stop job, or has ended, and keeps its mark.
//
// Do not sweep from a listing that a reload may overlap, as one at the
// Runner's start may be: a reload unloads every unit for a while, and the
// sweep would unlink the file of a task that lives, which goes on writing to
// an inode that no Output can open and no pass can free.
func (r *Runner) sweepOutputLocked(units []Unit) (int, error) {
	o := r.outputs()
	// Every realm that systemd lists keeps its file, also a foreign one
	// whose stop failed: its task may still write to it. No Start is in
	// flight under mu, so no realm is starting.
	byID := allRealmsIn(r.names, units, service.RootPath())
	n, tethersErr := o.sweepTethers(byID)
	removed, sandboxErr := sweepSandbox(r.sandboxDir(""), byID)
	n, tethersErr = n+removed, errors.Join(tethersErr, sandboxErr)
	if o.dir == "" {
		return n, tethersErr
	}
	entries, err := os.ReadDir(o.dir)
	if err != nil {
		return n, errors.Join(tethersErr, err)
	}
	errs := []error{tethersErr}
	for _, e := range entries {
		id, mark := strings.CutSuffix(e.Name(), stoppedSuffix)
		for _, suffix := range []string{logSuffix, factsSuffix, pidSuffix, runSuffix} {
			id = strings.TrimSuffix(id, suffix)
		}
		if !service.ValidID(id) {
			continue
		}
		if rm := byID[id]; rm != nil && !(mark && rm.live()) {
			continue
		}
		p := filepath.Join(o.dir, e.Name())
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
			continue
		}
		n++
	}
	return n, errors.Join(errs...)
}

// sweepTethers removes the files of the tethers of no task of byID, and
// returns the number of files that it removed. A host that never had a tether
// has no directory of them.
func (o *outputs) sweepTethers(byID map[string]*realm) (int, error) {
	if o.tethers == "" {
		return 0, nil
	}
	entries, err := os.ReadDir(o.tethers)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var errs []error
	n := 0
	for _, e := range entries {
		id := strings.TrimSuffix(e.Name(), tetherLock)
		if !service.ValidID(id) || byID[id] != nil {
			continue
		}
		if err := os.Remove(filepath.Join(o.tethers, e.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
			continue
		}
		n++
	}
	return n, errors.Join(errs...)
}

// sweepSandbox removes the directory of the mounts of each task that byID does
// not hold, below dir, and returns the number of directories that it removed.
// Do not remove with os.RemoveAll: a part that is bound in the directory has
// the files of a volume, and os.Remove takes a directory only when it is
// empty.
func sweepSandbox(dir string, byID map[string]*realm) (int, error) {
	entries, err := os.ReadDir(dir)
	if dir == "" || errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var errs []error
	n := 0
	for _, e := range entries {
		if !service.ValidID(e.Name()) || byID[e.Name()] != nil {
			continue
		}
		own := filepath.Join(dir, e.Name())
		in, err := os.ReadDir(own)
		errs = append(errs, err)
		for _, f := range in {
			// A directory that stays fails the removal of own.
			os.Remove(filepath.Join(own, f.Name()))
		}
		if err := os.Remove(own); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
			continue
		}
		n++
	}
	return n, errors.Join(errs...)
}

// errShrunk ends a follow that sees its file smaller than it was.
var errShrunk = errors.New("the file shrank while it was followed")

// errNoEnd ends a follow whose task's end could not be checked.
var errNoEnd = errors.New("the end of the task could not be checked")

// outputInput is the body of Output.
type outputInput struct {
	ID     string          `json:"id"`
	From   int64           `json:"from,omitempty"`
	Lines  int64           `json:"lines,omitempty"`
	Follow bool            `json:"follow,omitempty"`
	Stream json.RawMessage `json:"stream,omitempty"`
}

// ParseStream returns the stream that the member stream of Output names, from
// its JSON text: stdout when the member is absent, and stdout, stderr or tether
// when it is present. A member that is present and holds any other value, an
// empty string or null too, is invalid_argument.
func ParseStream(raw json.RawMessage) (string, error) {
	if len(raw) == 0 {
		return StreamStdout, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil || s != StreamStdout && s != StreamStderr && s != StreamTether {
		return "", service.Errorf(service.InvalidArgument, "stream is %s, and it is %q, %q or %q", raw, StreamStdout, StreamStderr, StreamTether)
	}
	return s, nil
}

// output serves Output: the kept bytes of a task in the scope of the call, as
// they are at the start of the call, with their length. For stdout, with from,
// the answer starts at that byte of the stream. With follow, it sends the
// bytes and then each byte that the task prints, with no length, and ends when
// the task has ended and the follow has read the stream to its limit. For
// stderr and for tether, it serves the end of a log from its file; see
// outputLog.
func (r *Runner) output(w http.ResponseWriter, req *http.Request) {
	scope, err := service.Scope(req.Context())
	if err != nil {
		service.WriteError(w, err)
		return
	}
	body, err := io.ReadAll(io.LimitReader(req.Body, maxOutputBody+1))
	if err != nil {
		service.WriteError(w, service.Errorf(service.InvalidArgument, "the body cannot be read: %v", err))
		return
	}
	if len(body) > maxOutputBody {
		service.WriteError(w, service.Errorf(service.InvalidArgument, "the body is larger than %d bytes; it is one JSON object, {\"id\":\"<task id>\"}", maxOutputBody))
		return
	}
	var in outputInput
	if err := service.Decode(body, &in); err != nil {
		service.WriteError(w, service.Errorf(service.InvalidArgument, "the body must be one JSON object, {\"id\":\"<task id>\"}: %v", err))
		return
	}
	if !service.ValidID(in.ID) {
		service.WriteError(w, service.Errorf(service.InvalidArgument, "%q is not a task id", in.ID))
		return
	}
	if in.From < 0 {
		service.WriteError(w, service.Errorf(service.InvalidArgument, "from is %d, and it is a count of bytes, 0 or more", in.From))
		return
	}
	if in.Lines < 0 {
		service.WriteError(w, service.Errorf(service.InvalidArgument, "lines is %d, and it is a count of lines, 0 or more", in.Lines))
		return
	}
	stream, err := ParseStream(in.Stream)
	if err != nil {
		service.WriteError(w, err)
		return
	}
	if stream == StreamStdout && in.Lines > 0 {
		service.WriteError(w, service.Errorf(service.InvalidArgument, "lines is %d, and it counts the lines of stderr and of tether alone: a call for stdout takes no lines", in.Lines))
		return
	}
	if stream != StreamStdout && in.From > 0 {
		service.WriteError(w, service.Errorf(service.InvalidArgument, "from is %d, and it counts the bytes of stdout alone: a call for %s takes no from", in.From, stream))
		return
	}
	// The file is opened before the listing, and the listing is checked
	// against it after: the path still names the opened inode, so the inode
	// was the file of the id across the listing, and is the file of the task
	// that the listing found. Opened after the listing, it could be the file
	// of a later task of the id, in another scope.
	o := r.outputs()
	a, err := o.open(in.ID)
	if err != nil {
		service.WriteError(w, err)
		return
	}
	defer o.release(a)
	byID, err := r.realms(req.Context(), scope)
	if err != nil {
		service.WriteError(w, err)
		return
	}
	if byID[in.ID] == nil || !a.current() {
		service.WriteError(w, errNoTask)
		return
	}
	if in.From > a.end {
		service.WriteError(w, service.Errorf(service.InvalidArgument, "from is %d, and the output of the task is shorter: it has %d bytes", in.From, a.end))
		return
	}
	if stream != StreamStdout {
		r.outputLog(w, req, a, r.logOf(in.ID, stream), byID[in.ID].path, in.Follow, in.Lines)
		return
	}
	a.off = max(a.off, in.From)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set(OutputDroppedHeader, strconv.FormatInt(a.off, 10))
	if in.Follow {
		w.WriteHeader(http.StatusOK)
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		// The stop of the Runner ends the follow, as the end of its caller does.
		ctx, stop := r.ev().bind(req.Context())
		defer stop()
		end := r.watchEnd(byID[in.ID].path, a)
		defer end.release()
		defer letGoOfWrite(ctx, w)()
		if err := a.follow(ctx, w, end.ended); err != nil {
			// A clean end of the chunks says that the task ended and
			// that every byte was sent. Any other end cuts the
			// connection, so that the client sees the answer cut.
			panic(http.ErrAbortHandler)
		}
		return
	}
	w.Header().Set("Content-Length", strconv.FormatInt(max(0, min(a.end, a.stop)-a.off), 10))
	w.WriteHeader(http.StatusOK)
	// An error here comes after the status. The answer is then shorter than
	// its Content-Length, and the client sees it cut.
	a.send(w)
}

// outputLog serves Output of stderr and of tether: the end of the log l, as
// logFile.tail gives it. a is the open file <id>, which checks the scope as for
// stdout and keys the check of the task's end, and no byte of it is sent.
// Without follow, the answer is the tail with its length. With follow, it is
// the tail and then each byte that the log gains, with no length, until the task
// has ended.
func (r *Runner) outputLog(w http.ResponseWriter, req *http.Request, a *answer, l logFile, path service.RealmPath, follow bool, lines int64) {
	ctx, stop := r.ev().bind(req.Context())
	defer stop()
	f, err := a.openLog(l)
	var data []byte
	var off int64
	if f != nil {
		data, off, err = l.tail(f, r.outputs().limit, lines)
	}
	if err != nil {
		if f != nil {
			f.Close()
		}
		r.logFailure(w, a.id, err)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	if !follow {
		if f != nil {
			f.Close()
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.WriteHeader(http.StatusOK)
		w.Write(data)
		return
	}
	w.WriteHeader(http.StatusOK)
	end := r.watchEnd(path, a)
	defer end.release()
	defer letGoOfWrite(ctx, w)()
	if len(data) > 0 {
		// An error here ends the follow at its next write.
		w.Write(data)
	}
	http.NewResponseController(w).Flush()
	if err := a.followLog(ctx, w, l, f, off, end.ended); err != nil {
		// As for stdout, any end but the log's own cuts the answer.
		panic(http.ErrAbortHandler)
	}
}

// logFailure answers a call whose log cannot be read. A nil w says that the
// answer has begun, so that only the log has the reason.
func (r *Runner) logFailure(w http.ResponseWriter, id string, err error) {
	r.log().Warn("the log of a task cannot be read", slog.String("task", id), slog.Any("error", err))
	if w != nil {
		service.WriteError(w, service.Errorf(service.Internal, "the log of the task %s cannot be read", id))
	}
}

// letGoOfWrite ends a write of w that blocks when ctx ends, by a deadline in
// the past, and returns the function that stops it. The stop of the Runner ends
// ctx, and a follower that reads nothing would hold the stop for the whole
// grace of a shutdown.
func letGoOfWrite(ctx context.Context, w http.ResponseWriter) (stop func()) {
	done, exited := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(exited)
		select {
		case <-ctx.Done():
			http.NewResponseController(w).SetWriteDeadline(time.Now())
		case <-done:
		}
	}()
	return func() { close(done); <-exited }
}

// endKey names a task's file <id>: the id alone does not, for an id that a
// removed task had comes back with a new file while a follower of the old file
// holds on. A follower of stderr is keyed by the file <id>, so that both
// streams of one task share one check.
type endKey struct {
	id       string
	dev, ino uint64
}

// ending is the one check of a task's end that the followers of the task
// share.
type ending struct {
	o    *outputs
	key  endKey
	refs int
	stop context.CancelFunc
	// over says that the task has ended, and failed that the check could not
	// tell.
	over, failed atomic.Bool
}

// watchEnd returns the check of the end of the task id at path, which it starts
// for the first follower and stops after the last release. The check ends with
// the Runner too. It sleeps until the Runner's log changes or its watch fails,
// and then reads the log. Only while the log cannot tell of an end does it ask
// systemd, once each time that it wakes.
func (r *Runner) watchEnd(path service.RealmPath, a *answer) *ending {
	o := r.outputs()
	o.mu.Lock()
	defer o.mu.Unlock()
	key := a.key()
	id := key.id
	g := o.ends[key]
	if g == nil {
		ctx, stop := r.ev().bind(context.Background())
		g = &ending{o: o, key: key, stop: stop}
		o.ends[key] = g
		go func() {
			for {
				over, known, changed := r.ev().over(path)
				if !known {
					var err error
					if over, err = r.taskEnded(ctx, path, id); err != nil {
						g.failed.Store(true)
						return
					}
				}
				if over {
					g.over.Store(true)
					return
				}
				select {
				case <-ctx.Done():
					return
				case <-changed:
				}
			}
		}()
	}
	g.refs++
	return g
}

// ended reports what the check knows: whether the task has ended.
func (g *ending) ended() (bool, error) {
	if g.failed.Load() {
		return false, errNoEnd
	}
	return g.over.Load(), nil
}

// release ends a follower's use of the check.
func (g *ending) release() {
	g.o.mu.Lock()
	defer g.o.mu.Unlock()
	if g.refs--; g.refs == 0 {
		g.stop()
		delete(g.o.ends, g.key)
	}
}

// taskEnded reports whether the task id in scope is no longer starting or
// running, or is gone.
func (r *Runner) taskEnded(ctx context.Context, scope service.RealmPath, id string) (bool, error) {
	byID, err := r.realms(ctx, scope)
	if err != nil {
		return false, err
	}
	rm := byID[id]
	if rm == nil {
		return true, nil
	}
	state := rm.task(scope).State
	return state != StateStarting && state != StateRunning, nil
}

// answer is one answer of Output that is being sent: the bytes of f from off
// to end, and never a byte at or past stop.
type answer struct {
	id string
	// f is the open file <id>; nil when the task has no file.
	f    *os.File
	path string
	off  int64
	end  int64
	stop int64
}

// open opens the file of the task id, and looks at it once. A task with no
// file has printed nothing, and its answer is empty. For stderr the file is no
// source of bytes: it names the task's generation, and a.current checks it
// against the scope's listing.
func (o *outputs) open(id string) (*answer, error) {
	a := &answer{id: id, stop: math.MaxInt64}
	p, ok := o.path(id)
	if !ok {
		return a, nil
	}
	f, err := openFile(p, os.O_RDONLY)
	if errors.Is(err, fs.ErrNotExist) {
		return a, nil
	}
	if err != nil {
		return nil, err
	}
	size, to, err := o.look(f)
	if err != nil {
		f.Close()
		return nil, err
	}
	a.f, a.path, a.end = f, p, size
	// A hole before the limit is the end of what a Runner with a smaller
	// limit kept.
	a.stop = o.limit
	if to < min(size, o.limit) {
		a.stop = to
	}
	return a, nil
}

// key returns the key of the check of the end of the answer's task: the inode
// of the file <id>, so that an id that comes back gives a later task another
// key. An answer with no file has no inode.
func (a *answer) key() endKey {
	k := endKey{id: a.id}
	if a.f == nil {
		return k
	}
	if info, err := a.f.Stat(); err == nil {
		if st, ok := info.Sys().(*syscall.Stat_t); ok {
			k.dev, k.ino = uint64(st.Dev), st.Ino
		}
	}
	return k
}

// current reports whether the path of the answer's id still names the file
// that open opened. An answer with no file is current.
func (a *answer) current() bool {
	if a.f == nil {
		return true
	}
	opened, err := a.f.Stat()
	if err != nil {
		return false
	}
	now, err := os.Lstat(a.path)
	return err == nil && os.SameFile(opened, now)
}

// release closes the answer's file.
func (o *outputs) release(a *answer) {
	if a.f != nil {
		a.f.Close()
	}
}

// send writes the bytes to w, one chunk at a time. It holds at most one chunk.
func (a *answer) send(w io.Writer) error {
	if a.f == nil {
		return nil
	}
	buf := make([]byte, outputChunk)
	end := min(a.end, a.stop)
	for a.off < end {
		if err := a.sendChunk(w, buf, end); err != nil {
			return err
		}
	}
	return nil
}

// follow writes the bytes to w as send does, and then each byte that the file
// gains, until ended says that the task has ended and the follow has read the
// file to its size or its limit, or until ctx ends. It stops copying at the
// limit and still waits for the task's end. A task that ended has written every
// byte before ended says so, so follow reads the size once more after it. A
// file that shrinks cuts the follow with errShrunk.
func (a *answer) follow(ctx context.Context, w io.Writer, ended func() (bool, error)) error {
	buf := make([]byte, outputChunk)
	over := false
	// seen is the greatest size that the follow has known: the end that the
	// answer promised, then each size that it saw. The task only appends, so a
	// file below it was cut by the task, as the Runner counts a cut elsewhere.
	seen := a.end
	for {
		// The stop of the Runner ends the follow between two parts, and
		// before a clean end: a clean end says that the task ended.
		if err := ctx.Err(); err != nil {
			return err
		}
		size := int64(0)
		if a.f != nil {
			info, err := a.f.Stat()
			if err != nil {
				return err
			}
			size = info.Size()
		}
		if size < seen {
			return errShrunk
		}
		seen = size
		// A hole is no kept byte. sealab-tether writes none past the
		// bound that it got, which is below the limit of a Runner that
		// restarted with a larger one. It can make the hole at any time, so
		// each look asks for it.
		if a.f != nil && a.off < size {
			if hole, err := syscall.Seek(int(a.f.Fd()), a.off, seekHole); err == nil && hole < size {
				a.stop = min(a.stop, hole)
			}
		}
		if a.off < min(size, a.stop) {
			if err := a.sendChunk(w, buf, min(size, a.stop)); err != nil {
				return err
			}
			continue
		}
		if over {
			return nil
		}
		var err error
		if over, err = ended(); err != nil {
			return err
		}
		if over {
			continue
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(followPoll):
		}
	}
}

// sendChunk writes to w the bytes of the file from the answer's offset, at most
// one chunk and not past end, and moves the offset past them.
func (a *answer) sendChunk(w io.Writer, buf []byte, end int64) error {
	n := int(min(int64(len(buf)), end-a.off))
	m, err := a.f.ReadAt(buf[:n], a.off)
	if m < n {
		if err == nil {
			err = io.ErrUnexpectedEOF
		}
		return err
	}
	if _, err := w.Write(buf[:n]); err != nil {
		return err
	}
	if fl, ok := w.(http.Flusher); ok {
		fl.Flush()
	}
	a.off += int64(n)
	return nil
}
