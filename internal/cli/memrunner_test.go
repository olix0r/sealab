package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/linker"
	"tangled.org/olix0r.net/sealab/internal/printable"
	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/internal/version"
	"tangled.org/olix0r.net/sealab/service"
)

// The command line's tests run against the real Linker, in process, with a
// stand-in for the Runner, so that a change of the surface of sealab.realm
// or sealab.task breaks them.

// memRunner keeps tasks, realms, events and output in memory, as the
// Runner keeps them, and runs nothing. A task does what the test's plan for
// its image says: it ends at once with an exit status and an output, or it
// runs until a stop or an end that the test gives.
type memRunner struct {
	// realms is the directory of the realm directories of the Linker.
	realms  string
	mu      sync.Mutex
	tasks   map[string]*memTask
	events  []memEvent
	changed chan struct{}
	// plan says what a task of an image does at its start: it prints out,
	// and ends with exit when exit is not nil. Without a plan, a task runs.
	plan map[string]memPlan
	// commit is the commit of the build that Version answers.
	commit string
	// noRunsc makes Version answer that the Runner has no path for runsc.
	noRunsc bool
	// hold, when set, keeps each Start waiting until it is closed.
	hold chan struct{}
	// lag is how long a held Wait keeps the events that it found, as a Runner
	// whose event of an end comes after the tether's status.
	lag time.Duration
	// starts holds each start, in order.
	starts []runner.StartInput
	// limits holds each Limit, in order.
	limits []runner.LimitInput
	// volumes is what Volumes answers. owned holds the volumes that each
	// realm owns, by the realm's path.
	volumes []string
	owned   map[string][]string
	// directories is the directory of the host of each volume of volumes
	// that is made of one, by its name.
	directories map[string]string
	// limit is the bound of each stream, as the Runner's limit is: standard
	// output keeps its first bytes and counts the rest as dropped, and standard
	// error keeps its last bytes. 0 is no bound.
	limit int64
	// follows counts the followed calls of Output for standard output, and
	// cuts is the plan of the next ones: the first followed call is cut as
	// cuts[0] says, the second as cuts[1] says, and a call past the plan is
	// not cut. errCuts is the same plan for the followed calls for standard
	// error.
	follows int
	// lines is the lines of the last answer of Output that is not a follow.
	lines int64
	cuts  []memCut
	// shorten names the stream whose answer without follow promises more bytes
	// than it sends, and then breaks.
	shorten string
	errCuts []memCut
	// getErr is what Get answers when it is set, and afterOutput runs after
	// each answer of Output that is not a follow.
	getErr      error
	afterOutput func()
	// reads counts the calls of Output that are no follow, and readErr is what
	// they answer when it is set.
	reads   int
	readErr error
	// listErr is what List answers when it is set.
	listErr error
	// removeErr is what Remove answers when it is set.
	removeErr error
}

// memCut says where a followed call is cut. A call with head set is cut before
// it answers, as a Runner that is down is; any other is cut after its head, once
// the bytes before the offset at are sent: the offset counts from the start of
// the task's stream, as Output-Dropped does. then runs just before the cut.
type memCut struct {
	at   int64
	head bool
	then func()
}

func (m *memRunner) Volumes(context.Context) ([]string, map[string]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.volumes), maps.Clone(m.directories), nil
}

// MakeVolume adds the name to the volumes of the scope, and answers
// already_exists when it is there, as the Runner does. The root's volumes are
// volumes, and those of a realm are owned, by the realm's path.
func (m *memRunner) MakeVolume(_ context.Context, scope service.RealmPath, name string, directory *string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	list := m.volumes
	if !scope.IsRoot() {
		list = m.owned[scope.String()]
	}
	if slices.Contains(list, name) {
		return service.Errorf(service.AlreadyExists, "the scope offers a volume %s already", name)
	}
	list = append(list, name)
	if directory != nil {
		if m.directories == nil {
			m.directories = map[string]string{}
		}
		key := name
		if !scope.IsRoot() {
			key = scope.String() + "/" + name
		}
		m.directories[key] = *directory
	}
	if scope.IsRoot() {
		m.volumes = list
		return nil
	}
	if m.owned == nil {
		m.owned = map[string][]string{}
	}
	m.owned[scope.String()] = list
	return nil
}

// RemoveVolume takes the name out of the volumes of the scope, and answers
// not_found when it is not there, as the Runner does.
func (m *memRunner) RemoveVolume(_ context.Context, scope service.RealmPath, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	list := m.volumes
	if !scope.IsRoot() {
		list = m.owned[scope.String()]
	}
	i := slices.Index(list, name)
	if i < 0 {
		return service.Errorf(service.NotFound, "the scope offers no volume %s", name)
	}
	list = slices.Delete(list, i, i+1)
	if scope.IsRoot() {
		m.volumes = list
	} else {
		m.owned[scope.String()] = list
	}
	return nil
}

type memPlan struct {
	out  string
	err  string
	exit *int
	// echo says that an attached task gives its input back as output.
	echo bool
	// drain says that an attached task reads its input and drops
	// it, and that its streams end when the task ends, with its input open or
	// not.
	drain bool
}

type memTask struct {
	task runner.Task
	path service.RealmPath
	// out is the kept bytes of standard output, its first bytes, and dropped
	// the count of bytes after them. errOut is the kept bytes of standard
	// error, its last bytes, and errDropped the count of bytes before them,
	// which the Runner does not show.
	out        []byte
	dropped    int64
	errOut     []byte
	errDropped int64
	// facts is what sealab-tether said of the task's tethers, the stream tether.
	facts []byte
}

// sync sets the counts of the task from its standard output.
func (t *memTask) sync() {
	t.task.OutputKept, t.task.OutputDropped = int64(len(t.out)), t.dropped
}

// stream returns the kept bytes of a stream, and the count of the bytes
// before them.
func (t *memTask) stream(stream string) ([]byte, int64) {
	if stream == runner.StreamStderr {
		return t.errOut, t.errDropped
	}
	if stream == runner.StreamTether {
		return t.facts, 0
	}
	return t.out, 0
}

// printOutLocked appends out to standard output of t, which keeps its first
// bytes up to the limit.
func (s *memRunner) printOutLocked(t *memTask, out string) {
	room := int64(len(out))
	if s.limit > 0 {
		room = max(0, min(room, s.limit-int64(len(t.out))))
	}
	t.out = append(t.out, out[:room]...)
	t.dropped += int64(len(out)) - room
	t.sync()
}

type memEvent struct {
	ev   runner.Event
	path service.RealmPath
}

func newMemRunner() *memRunner {
	return &memRunner{tasks: map[string]*memTask{}, changed: make(chan struct{}), plan: map[string]memPlan{}}
}

func exitCode(n int) *int { return &n }

func (s *memRunner) emitLocked(t *memTask, state string) {
	ev := runner.Event{ID: t.task.ID, Parent: t.task.Parent, Label: t.task.Label, State: state}
	if state != "removed" && state != runner.StateRunning {
		ev.ExitCode, ev.Reason = t.task.ExitCode, t.task.Reason
	}
	s.events = append(s.events, memEvent{ev, t.path})
	close(s.changed)
	s.changed = make(chan struct{})
}

func (s *memRunner) Start(_ context.Context, scope service.RealmPath, in runner.StartInput) error {
	s.mu.Lock()
	if hold := s.hold; hold != nil {
		s.mu.Unlock()
		<-hold
		s.mu.Lock()
	}
	defer s.mu.Unlock()
	s.starts = append(s.starts, in)
	path, err := scope.Child(in.ID)
	if err != nil {
		return err
	}
	t := &memTask{task: runner.Task{ID: in.ID, Parent: scope.Last(), Label: in.Label, State: runner.StateRunning}, path: path}
	s.tasks[in.ID] = t
	s.emitLocked(t, runner.StateRunning)
	if p, ok := s.plan[in.Image]; ok {
		s.printOutLocked(t, p.out)
		s.printErrLocked(t, p.err)
		// The task of an attached one does not run before its tether has
		// taken the caller.
		if p.exit != nil && !in.Listen {
			s.endLocked(t, *p.exit, "self")
		}
	}
	if in.Listen {
		ln, err := listenTether(filepath.Join(s.realms, in.ID, runner.TaskSocket))
		if err != nil {
			return err
		}
		plan := s.plan[in.Image]
		go func() {
			defer ln.Close()
			conn, err := takeCaller(ln, in.ID)
			if err != nil {
				return
			}
			if plan.exit != nil {
				s.mu.Lock()
				if t, ok := s.tasks[in.ID]; ok {
					s.endLocked(t, *plan.exit, "self")
				}
				s.mu.Unlock()
			}
			s.tether(conn, in.ID, plan)
		}()
	}
	return nil
}

// listenTether binds the socket of a task, as the Runner does for a start with
// listen.
func listenTether(path string) (*net.UnixListener, error) {
	ln, err := net.ListenUnix("unixpacket", &net.UnixAddr{Name: path, Net: "unixpacket"})
	if err != nil {
		return nil, err
	}
	ln.SetUnlinkOnClose(false)
	return ln, nil
}

// takeCaller takes the delivery of the connection of the task id, as its
// sealab-tether does, and returns the connection of the caller. A read of it
// gives first the bytes that the Linker read before the delivery.
func takeCaller(ln *net.UnixListener, id string) (net.Conn, error) {
	ln.SetDeadline(time.Now().Add(10 * time.Second))
	d, err := ln.AcceptUnix()
	if err != nil {
		return nil, err
	}
	defer d.Close()
	d.SetDeadline(time.Now().Add(10 * time.Second))
	conn, record, err := readConnect(d)
	if err != nil {
		return nil, err
	}
	// ACCEPT for frames, with the task's id, and then SWITCHED.
	if _, err := d.Write(append([]byte{2, 3, 0, byte(len(id))}, id...)); err != nil {
		conn.Close()
		return nil, err
	}
	if n, err := d.Read(make([]byte, 16)); err != nil || n != 1 {
		conn.Close()
		return nil, errors.Join(errors.New("the Linker did not switch"), err)
	}
	return &earlyConn{Conn: conn, r: io.MultiReader(bytes.NewReader(record.early), conn)}, nil
}

// connectRecord is what a stand-in of a server reads of a CONNECT.
type connectRecord struct {
	trace, name, rest string
	early             []byte
}

// readConnect reads the CONNECT of the delivery d, and returns the client's
// connection that came with it.
func readConnect(d *net.UnixConn) (net.Conn, connectRecord, error) {
	var record connectRecord
	buf, oob := make([]byte, 1<<14), make([]byte, syscall.CmsgSpace(4))
	n, oobn, _, _, err := d.ReadMsgUnix(buf, oob)
	if err != nil || n < 73 || buf[0] != 1 {
		return nil, record, errors.Join(errors.New("no CONNECT"), err)
	}
	msgs, err := syscall.ParseSocketControlMessage(oob[:oobn])
	if err != nil || len(msgs) != 1 {
		return nil, record, errors.Join(errors.New("CONNECT has no descriptor"), err)
	}
	fds, err := syscall.ParseUnixRights(&msgs[0])
	if err != nil || len(fds) != 1 {
		return nil, record, errors.Join(errors.New("CONNECT has no descriptor"), err)
	}
	f := os.NewFile(uintptr(fds[0]), "caller")
	defer f.Close()
	record.trace = string(buf[17:72])
	// The strings are caller, name, rest, label and early.
	rest := buf[73:n]
	var fields [5][]byte
	for i := range fields {
		size := int(rest[0])<<8 | int(rest[1])
		fields[i], rest = bytes.Clone(rest[2:2+size]), rest[2+size:]
	}
	record.name, record.rest, record.early = string(fields[1]), string(fields[2]), fields[4]
	conn, err := net.FileConn(f)
	return conn, record, err
}

// earlyConn is a connection whose reads give the bytes of r, which begin with
// those that the Linker read before the delivery.
type earlyConn struct {
	net.Conn
	r io.Reader
}

func (c *earlyConn) Read(b []byte) (int, error) { return c.r.Read(b) }

// tether stands in for the sealab-tether of an attached task, over the
// connection to its caller: the out of the image's plan as output, its err as
// log, and the input again as output when the plan echoes it; and, when the task
// has ended, the two empty frames and the end.
func (s *memRunner) tether(conn net.Conn, id string, p memPlan) {
	defer conn.Close()
	write := func(kind byte, payload []byte) { service.WriteFrame(conn, kind, payload) }
	if p.out != "" {
		write(service.FrameOutput, []byte(p.out))
	}
	if p.err != "" {
		write(service.FrameLog, []byte(p.err))
	}
	input := func(each func([]byte)) {
		for {
			_, b, err := service.ReadFrame(conn)
			if err != nil {
				// A cut: the tether ends the task.
				s.mu.Lock()
				var path service.RealmPath
				if t, ok := s.tasks[id]; ok {
					path = t.path
				}
				s.mu.Unlock()
				// The task can be gone already.
				s.Stop(context.Background(), path, id)
				return
			}
			if len(b) == 0 {
				return
			}
			each(b)
		}
	}
	if p.echo {
		input(func(b []byte) {
			write(service.FrameOutput, b)
			s.mu.Lock()
			if t, ok := s.tasks[id]; ok {
				s.printOutLocked(t, string(b))
			}
			s.mu.Unlock()
		})
	} else if p.drain {
		go input(func([]byte) {})
	}
	for {
		s.mu.Lock()
		t, ok := s.tasks[id]
		ended := !ok || runner.Ended(t.task.State)
		wake := s.changed
		s.mu.Unlock()
		if ended {
			break
		}
		<-wake
	}
	write(service.FrameOutput, nil)
	write(service.FrameLog, nil)
	// The tether sends the status of a task that ran. The Linker reads none of
	// it for a caller whose connection it relays.
	s.mu.Lock()
	var status []byte
	if t, ok := s.tasks[id]; ok {
		status, _ = json.Marshal(struct {
			State    string `json:"state"`
			ExitCode *int   `json:"exit_code,omitempty"`
		}{t.task.State, t.task.ExitCode})
	}
	s.mu.Unlock()
	write(service.FrameStatus, status)
}

func (s *memRunner) endLocked(t *memTask, code int, reason string) {
	t.task.State, t.task.ExitCode, t.task.Reason = runner.StateExited, exitCode(code), reason
	switch {
	case reason == "stopped":
		t.task.State = runner.StateStopped
	case code != 0:
		t.task.State = runner.StateFailed
	}
	s.emitLocked(t, t.task.State)
}

// end ends the task id with code, as if it exited by itself.
func (s *memRunner) end(id string, code int, out string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tasks[id]
	s.printOutLocked(t, out)
	s.endLocked(t, code, "self")
}

func (s *memRunner) CheckTethers(context.Context, []string) error { return nil }

// Version answers the build of a Runner that is not this process.
func (s *memRunner) Version(context.Context) (runner.VersionOutput, error) {
	return runner.VersionOutput{Build: version.Build{Commit: s.commit, Platform: "linux/amd64", BuiltBy: "go"}, Tethers: true, Sandbox: !s.noRunsc}, nil
}

func (s *memRunner) Make(_ context.Context, scope service.RealmPath, in runner.MakeInput) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	path, err := scope.Child(in.ID)
	if err != nil {
		return err
	}
	s.tasks[in.ID] = &memTask{task: runner.Task{ID: in.ID, Parent: scope.Last(), Label: in.Label, State: runner.StateOpen}, path: path}
	return nil
}

// Limit records the limits that it was given.
func (s *memRunner) Limit(_ context.Context, _ service.RealmPath, in runner.LimitInput) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.limits = append(s.limits, in)
	return nil
}

func (s *memRunner) find(scope service.RealmPath, id string) (*memTask, error) {
	t, ok := s.tasks[id]
	if !ok || !scope.Contains(t.path) {
		return nil, service.Errorf(service.NotFound, "no task %s", id)
	}
	return t, nil
}

func (s *memRunner) Stop(_ context.Context, scope service.RealmPath, id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	top, err := s.find(scope, id)
	if err != nil {
		return false, err
	}
	for _, t := range s.tasks {
		if top.path.Contains(t.path) && (t.task.State == runner.StateRunning || t.task.State == runner.StateStarting) {
			s.endLocked(t, 137, "stopped")
		}
	}
	return true, nil
}

func (s *memRunner) Remove(_ context.Context, scope service.RealmPath, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.removeErr != nil {
		return s.removeErr
	}
	top, err := s.find(scope, id)
	if err != nil {
		return err
	}
	if st := top.task.State; st == runner.StateRunning || st == runner.StateStarting {
		return service.Errorf(service.InvalidArgument, "the task %s is %s", id, st)
	}
	for other, t := range s.tasks {
		if top.path.Contains(t.path) {
			delete(s.tasks, other)
			if t.task.State != runner.StateOpen {
				s.emitLocked(t, "removed")
			}
		}
	}
	return nil
}

func (s *memRunner) Get(_ context.Context, scope service.RealmPath, id string, usage bool) (runner.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.getErr != nil {
		return runner.Task{}, s.getErr
	}
	t, err := s.find(scope, id)
	if err != nil {
		return runner.Task{}, err
	}
	return withUsage(t.task, usage), nil
}

// withUsage returns task as the Runner answers a call that asks for usage
// or not: with no figures unless it asks.
func withUsage(task runner.Task, usage bool) runner.Task {
	if !usage {
		task.MemoryBytes, task.CPUUsec = nil, nil
	}
	return task
}

func (s *memRunner) List(_ context.Context, scope service.RealmPath, usage bool) ([]runner.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listErr != nil {
		return nil, s.listErr
	}
	out := []runner.Task{}
	for _, t := range s.tasks {
		if scope.Contains(t.path) {
			out = append(out, withUsage(t.task, usage))
		}
	}
	slices.SortFunc(out, func(a, b runner.Task) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

// Wait answers the events in scope after cursor, which is the number of
// events read, as text; no cursor is from now.
func (s *memRunner) Wait(ctx context.Context, scope service.RealmPath, cursor string, hold int) (runner.WaitOutput, error) {
	timer := time.NewTimer(time.Duration(hold) * time.Second)
	defer timer.Stop()
	for {
		s.mu.Lock()
		from := len(s.events)
		if cursor != "" {
			n, err := strconv.Atoi(cursor)
			if err != nil || n > len(s.events) {
				s.mu.Unlock()
				return runner.WaitOutput{}, service.Errorf(service.InvalidArgument, "bad cursor")
			}
			from = n
		}
		out := runner.WaitOutput{Events: []runner.Event{}, Cursor: strconv.Itoa(len(s.events))}
		for _, e := range s.events[from:] {
			if scope.Contains(e.path) {
				out.Events = append(out.Events, e.ev)
			}
		}
		wake, lag := s.changed, s.lag
		s.mu.Unlock()
		if len(out.Events) > 0 && hold > 0 {
			time.Sleep(lag)
		}
		if len(out.Events) > 0 || hold == 0 {
			return out, nil
		}
		cursor = out.Cursor
		select {
		case <-wake:
		case <-timer.C:
			return out, nil
		case <-ctx.Done():
			return runner.WaitOutput{}, service.Errorf(service.Unavailable, "the Runner cannot be reached")
		}
	}
}

// read serves the Runner's Output, which is the one call of its Read that
// the Linker passes through.
func (s *memRunner) read() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scope, err := service.ParseRealmPath(r.Header.Get(service.ScopeHeader))
		var in struct {
			ID     string `json:"id"`
			From   int64  `json:"from"`
			Lines  int64  `json:"lines"`
			Follow bool   `json:"follow"`
			Stream string `json:"stream"`
		}
		body, _ := io.ReadAll(r.Body)
		if err != nil || r.URL.Path != "/"+runner.ReadService+"/Output" || json.Unmarshal(body, &in) != nil {
			service.WriteError(w, service.Errorf(service.InvalidArgument, "a stand-in serves Output alone"))
			return
		}
		if in.Follow {
			s.follow(w, r, scope, in.ID, in.From, in.Stream)
			return
		}
		s.mu.Lock()
		s.reads++
		s.lines = in.Lines
		t, err := s.find(scope, in.ID)
		if s.readErr != nil {
			err = s.readErr
		}
		var out []byte
		var dropped int64
		if err == nil {
			out, dropped, err = t.from(in.Stream, in.From, in.Lines)
		}
		s.mu.Unlock()
		if err != nil {
			service.WriteError(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		if in.Stream == runner.StreamStdout {
			w.Header().Set(runner.OutputDroppedHeader, strconv.FormatInt(dropped, 10))
		}
		short := 0
		if in.Stream == s.shorten && s.shorten != "" {
			short = 5
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(out)+short))
		w.Write(out)
		if short > 0 {
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}
		if s.afterOutput != nil {
			s.afterOutput()
		}
	})
}

// from returns the bytes of a stream of the task from the offset from, and the
// offset of the first byte that it returns. Standard output gives no byte from
// its end of kept bytes on. Standard error takes no from above 0, and gives its
// kept bytes, or the last lines of them when lines is above 0.
func (t *memTask) from(stream string, from, lines int64) ([]byte, int64, error) {
	if stream != runner.StreamStdout && from > 0 {
		return nil, 0, service.Errorf(service.InvalidArgument, "from is %d, and it counts the bytes of stdout alone: a call for %s takes no from", from, stream)
	}
	kept, before := t.stream(stream)
	size := int64(len(kept)) + before
	if stream == runner.StreamStdout {
		size += t.dropped
	}
	if from > size {
		return nil, 0, service.Errorf(service.InvalidArgument, "from is %d, and the output of the task is shorter: it has %d bytes", from, size)
	}
	if stream == runner.StreamStdout {
		if from >= int64(len(kept)) {
			return nil, from, nil
		}
		return slices.Clone(kept[from:]), from, nil
	}
	if lines > 0 {
		// The kept bytes end with a newline, or are empty.
		rows := bytes.SplitAfter(kept, []byte("\n"))
		if n := int64(len(rows)) - 1; n > lines {
			cut := bytes.Join(rows[n-lines:], nil)
			return slices.Clone(cut), before + int64(len(kept)-len(cut)), nil
		}
	}
	return slices.Clone(kept), before, nil
}

// drop drops the first n kept bytes of the standard error of the task id, as
// the Runner does when it passes its limit.
func (s *memRunner) drop(id string, n int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tasks[id]
	t.errOut = t.errOut[n:]
	t.errDropped += n
	t.sync()
}

// truncate cuts the standard output of the task id to its first n bytes, as a
// task does that truncates its own file.
func (s *memRunner) truncate(id string, n int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tasks[id]
	t.out = t.out[:n]
	t.sync()
}

// say appends out to the facts of the tethers of the task id.
func (s *memRunner) say(id, out string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tasks[id].facts = append(s.tasks[id].facts, out...)
}

// print appends out to the standard output of the task id, which goes on
// running.
func (s *memRunner) print(id, out string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.printOutLocked(s.tasks[id], out)
}

// printErr appends out to the standard error of the task id, which keeps its
// last bytes up to the limit.
func (s *memRunner) printErr(id, out string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.printErrLocked(s.tasks[id], out)
}

func (s *memRunner) printErrLocked(t *memTask, out string) {
	t.errOut = append(t.errOut, out...)
	if over := int64(len(t.errOut)) - s.limit; s.limit > 0 && over > 0 {
		t.errOut = t.errOut[over:]
		t.errDropped += over
	}
	t.sync()
}

// follow serves a followed Output from the offset from: the bytes of the task
// as it prints them, and an end when the task has ended and every byte is
// sent. It is cut as the plan of cuts says.
func (s *memRunner) follow(w http.ResponseWriter, r *http.Request, scope service.RealmPath, id string, from int64, stream string) {
	s.mu.Lock()
	t, err := s.find(scope, id)
	cuts := &s.cuts
	if stream != runner.StreamStdout {
		cuts = &s.errCuts
	} else {
		s.follows++
	}
	var cut *memCut
	if len(*cuts) > 0 {
		cut, *cuts = &(*cuts)[0], (*cuts)[1:]
	}
	var start int64
	if err == nil {
		_, start, err = t.from(stream, from, 0)
	}
	s.mu.Unlock()
	if err != nil {
		service.WriteError(w, err)
		return
	}
	if cut != nil && cut.head {
		if cut.then != nil {
			cut.then()
		}
		panic(http.ErrAbortHandler)
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	if stream == runner.StreamStdout {
		w.Header().Set(runner.OutputDroppedHeader, strconv.FormatInt(start, 10))
	}
	w.WriteHeader(http.StatusOK)
	w.(http.Flusher).Flush()
	// sent is the offset of the next byte to send.
	sent := start
	for {
		s.mu.Lock()
		t := s.tasks[id]
		kept, base := t.stream(stream)
		out, ended := slices.Clone(kept), runner.Ended(t.task.State)
		top := base + int64(len(out))
		s.mu.Unlock()
		if cut != nil {
			top = min(top, cut.at)
		}
		switch {
		case sent < base:
			// The task dropped bytes that this reader had not read: a cut that it resumes.
			panic(http.ErrAbortHandler)
		case top > sent:
			w.Write(out[sent-base : top-base])
			w.(http.Flusher).Flush()
			sent = top
		case cut != nil && sent >= cut.at:
			if cut.then != nil {
				cut.then()
			}
			panic(http.ErrAbortHandler)
		case ended:
			return
		default:
			select {
			case <-r.Context().Done():
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
	}
}

// host is a real Linker with a stand-in Runner and the host's socket, at which
// the command line runs as the host does.
type testHost struct {
	runner *memRunner
	realms string
	root   string
	// telemetry is the socket of the telemetry service that the Linker has, or "".
	telemetry string
	// servers counts the daemons of serveAt.
	servers int
}

// newTestHost starts a testHost, whose root holds the image runs.
func newTestHost(t *testing.T) *testHost {
	t.Helper()
	return startTestHost(t, false)
}

// startTestHost is newTestHost, and with telemetry the Linker has the socket of
// a telemetry service.
func startTestHost(t *testing.T, telemetry bool) *testHost {
	t.Helper()
	// A short directory: a socket's path is at most 107 bytes.
	dir, err := os.MkdirTemp("", "dpx-cli")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	h := &testHost{runner: newMemRunner(), realms: filepath.Join(dir, "r"), root: filepath.Join(dir, "root.sock")}
	if telemetry {
		h.telemetry = filepath.Join(dir, "t.sock")
	}
	h.runner.realms = h.realms
	if err := os.MkdirAll(h.realms, 0o700); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	l, err := linker.New(linker.Config{
		Telemetry: h.telemetry,
		Read:      h.runner.read(),
		Runner:    h.runner,
		SocketDir: filepath.Dir(h.root),
		RealmDir:  h.realms,
		StateDir:  filepath.Join(dir, "state"),
		SecretKey: filepath.Join(dir, "store.key"),
		Log:       log,
	})
	if err != nil {
		t.Fatal(err)
	}
	stop := serveRoot(t, h.root, l)
	t.Cleanup(func() { stop(); l.Close() })
	h.must(t, "realm", "bind", "--image", "runs=localhost/runs:dev")
	return h
}

// standIns is the realm of the servers of serveAt.
const standIns = "zz"

// serveAt serves h as the server of the name of the root called name, by a
// daemon of the realm standIns, or as the telemetry service for one of its two
// names, and returns a function that stops the server.
func (h *testHost) serveAt(t *testing.T, name string, handler http.Handler) func() {
	t.Helper()
	if name == linker.TelemetryWritePath || name == linker.TelemetryReadPath {
		return serveNames(t, h.telemetry, handler, name)
	}
	if h.servers++; h.servers == 1 {
		h.must(t, "realm", "new", standIns, "--image", "runs")
	}
	out := h.must(t, "daemon", "new", fmt.Sprintf("d%d", h.servers), "--realm", standIns, "--serve", name, "runs", "--", "serve")
	daemon := regexp.MustCompile(`id +([a-z0-9]{8})`).FindStringSubmatch(out)
	if daemon == nil {
		t.Fatalf("daemon new gives no id:\n%s", out)
	}
	// The Runner's Start comes after the Linker made the directory serve.
	task := h.runner.started(t, daemon[1])
	stop := serveFor(t, filepath.Join(h.realms, task, "serve", name+".sock"), handler)
	h.must(t, "realm", "bind", "--bind", "/"+name+"=./"+standIns+"/"+name)
	return stop
}

// serve is serveAt of a server that states protocol and answers each call with
// {"from":name}.
func (h *testHost) serve(t *testing.T, name, protocol string) func() {
	t.Helper()
	desc := `{"service":"` + name + `","protocol":"` + protocol + `","description":"A service for the tests.","endpoints":[` +
		`{"name":"Ask","description":"Answers where it is from.","inputSchema":{"type":"object","properties":{"text":{"type":"string","description":"The question."}},"required":["text"]},` +
		`"outputSchema":{"type":"object"},"examples":[{"input":{"text":"hi"},"output":{"from":"` + name + `"}}]}]}`
	return h.serveAt(t, name, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path != "/"+name {
			service.WriteError(w, service.Errorf(service.NotFound, "no such path"))
			return
		}
		if r.Method == http.MethodGet {
			io.WriteString(w, desc)
			return
		}
		io.WriteString(w, `{"from":"`+name+`"}`)
	}))
}

// at returns the environment of a command line at socket.
func at(socket string) Getenv {
	return lookup(map[string]string{"SEALAB_SOCKET": socket})
}

// sealab runs the command line as the host.
func (h *testHost) sealab(args ...string) (int, string, string) {
	return sealabAt(h.root, args...)
}

// in runs the command line inside the task id, at its socket.
func (h *testHost) in(id string, args ...string) (int, string, string) {
	return sealabAt(filepath.Join(h.realms, id, "sealab.sock"), args...)
}

func sealabAt(socket string, args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := Run(args, strings.NewReader(""), &out, &errb, at(socket))
	return code, out.String(), errb.String()
}

// must runs the command line as the host and fails the test unless it exits 0.
func (h *testHost) must(t *testing.T, args ...string) string {
	t.Helper()
	code, out, errb := h.sealab(args...)
	if code != 0 {
		t.Fatalf("sealab %s: exit %d\nstdout: %s\nstderr: %s", quoteArgs(args), code, out, errb)
	}
	return out
}

// task runs a task that runs until the test ends it, in realm, as the host,
// and returns its id.
func (h *testHost) task(t *testing.T, realm string, more ...string) string {
	t.Helper()
	return strings.TrimSpace(h.must(t, append([]string{"task", "run", "--detach", "--realm", realm, "runs"}, more...)...))
}

// image gives the root the image word, which leads to localhost/WORD:dev, and
// lends it to the realm.
func (h *testHost) image(t *testing.T, realm, word string) {
	t.Helper()
	h.must(t, "realm", "bind", "--image", word+"=localhost/"+word+":dev")
	h.must(t, "realm", "bind", realm, "--image", word)
}

// started waits for the Start of a task directly below parent, and returns the
// task's id.
func (s *memRunner) started(t *testing.T, parent string) string {
	t.Helper()
	over := time.After(10 * time.Second)
	for {
		s.mu.Lock()
		i := slices.IndexFunc(s.events, func(e memEvent) bool { return e.ev.Parent == parent && e.ev.State == runner.StateRunning })
		var id string
		if i >= 0 {
			id = s.events[i].ev.ID
		}
		wake := s.changed
		s.mu.Unlock()
		if i >= 0 {
			return id
		}
		select {
		case <-wake:
		case <-over:
			t.Fatalf("no task below %s started", parent)
		}
	}
}

// followCount is the number of followed calls of Output so far.
func (s *memRunner) followCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.follows
}

// readCount is the number of calls of Output so far that are no follow.
func (s *memRunner) readCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reads
}

// failReads makes each later call of Output that is no follow fail with err.
func (s *memRunner) failReads(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.readErr = err
}

// failLists makes each later call of List fail with err.
func (s *memRunner) failLists(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listErr = err
}

// quoteArgs writes args as a shell reads them.
func quoteArgs(args []string) string {
	q := make([]string, len(args))
	for i, a := range args {
		q[i] = printable.Quote(a)
	}
	return strings.Join(q, " ")
}

// CheckImage gives each image the one id, and one layer.
func (m *memRunner) CheckImage(_ context.Context, name string) (runner.ImageConfig, error) {
	return runner.ImageConfig{Name: name, ID: strings.Repeat("a", 64), Layers: 1}, nil
}

func (m *memRunner) KeepImages(context.Context, []string) error { return nil }
