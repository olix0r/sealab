package linker

// A task's calls through its tether: docs/reference/host.md, "The sockets of
// a task's calls". With
// Config.Calls, each task has one socket for each name that its realm holds and
// that is short enough for a socket, below call in its directory. The Linker
// makes them, and the task's tether holds their listening ends. They follow the
// names that the realm holds while the task runs: at each control connection
// the tether says each name that it holds, so a change that came with no
// control connection, also before a restart, reaches the tether at the next.
// The tether of a new task connects to the Linker at its start, and the Linker
// gives it the ends there, before the task runs. A Linker that starts later
// listens for the tether and connects once to its control socket. It connects
// there again when a control connection ends, but for a tether of another
// version, which it leaves. It waits in no send to a tether. The Linker hands
// over one open connection for each connection of the task:
//
//   - to a service that reads the first line, after the Linker wrote the line:
//     the Linker then reads no byte of it, and keeps a copy;
//   - to the Linker itself for each other name, which serves the connection as
//     it serves the task's one socket: the relay, its own services, and the
//     answer for a name that leads to nothing.
//
// A Linker without Config.Calls connects to no tether. At its restore it
// removes the sockets of each task of its records, and it removes the control
// sockets, so each of those tasks calls by sealab.sock with no new start. A
// connection that a service holds goes on until it ends, and this Linker keeps
// no copy of it. The server's library ends one with no call in progress after
// 30 s, and one with a call that stands still after 15 minutes.

import (
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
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

	"golang.org/x/sys/unix"

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/internal/paths"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	sealabservice "tangled.org/olix0r.net/sealab/service"
)

const (
	// callName is the directory of a task's sockets in its realm directory,
	// and callsDir that of the sockets between the Linker and the tethers
	// below Config.SocketDir, which no task mounts: ID.sock, the control
	// socket that the tether of the task ID listens at, and ID, at which the
	// Linker takes it at its start. ID.conns there holds the records of the
	// task's open connections.
	callName = "call"
	callsDir = "calls"
	// callsVersion is the version of the records of a control connection:
	// tether/src/wire.rs.
	callsVersion = 1
	// maxCallName is the most bytes of a name that has a socket: the task
	// connects at realmMount/call/NAME.sock, and an address holds that path
	// whole. A record holds more, and the tether ends the connection at a name
	// that no record holds: MAX_CALL_NAME of tether/src/wire.rs. A task
	// reaches a longer name by sealab.sock.
	maxCallName = maxSocketPath - len(realmMount+"/"+callName+"/"+".sock")
	// newSocket is the name under which the Linker makes a socket, before its
	// rename to the socket's own. No name's socket or directory is this one:
	// a part of a name starts with no dot.
	newSocket = ".new"
	// describeFirstLine bounds the read of a server's description.
	describeFirstLine = 2 * time.Second
)

// The kinds of the records of a control connection: those of the Linker, and
// then those of the tether.
const (
	recordVersion = 1
	recordName    = 2
	recordConn    = 3
	recordDone    = 4
	recordGone    = 5
	recordCaller  = 6

	recordOpen          = 1
	recordHave          = 2
	recordStart         = 3
	recordKept          = 4
	recordHeld          = 5
	recordTetherVersion = 6
	recordFailed        = 7
)

// maxHeldNames is the most names that a tether holds: MAX_NAMES of
// tether/src/calls.rs.
const maxHeldNames = 256

// sendWait is the bound of one send to a tether.
const sendWait = time.Second

// errOtherVersion is the end of a control connection of a tether that says
// another version than callsVersion.
var errOtherVersion = errors.New("the tether speaks another version")

// reconnectPause is the least time between two connections of a Linker to the
// control socket of one tether.
const reconnectPause = time.Second

// recordsPath is the file of the records of the open connections of the task
// id, which a restart of the Linker keeps.
func (l *Linker) recordsPath(id string) string { return filepath.Join(l.controls, id+".conns") }

// linkerPath is the path at which the Linker takes the tether of the task id
// at its start.
func (l *Linker) linkerPath(id string) string { return filepath.Join(l.controls, id) }

// controlPath is the path of the control socket of the task id.
func (l *Linker) controlPath(id string) string { return filepath.Join(l.controls, id+".sock") }

// makeCallDir makes the directory of the sockets of the task c. A task that
// is not the user of the Linker passes through it and lists nothing.
func (l *Linker) makeCallDir(c *child) error {
	dir := filepath.Join(c.dir, callName)
	if err := os.Mkdir(dir, realmDirMode); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return os.Chmod(dir, realmDirMode)
}

// checkTelemetryCalls reads the description of the host's read service, again
// until it answers or ctx ends, and warns when it has no endpoint Calls. A
// telemetry service counts a call on a connection from the version that has
// that endpoint.
func (l *Linker) checkTelemetryCalls(ctx context.Context) {
	for pause := l.retryFirst; ; pause = nextPause(pause, l.retryMax) {
		fetchCtx, cancel := context.WithTimeout(ctx, l.callTimeout)
		got := l.root.fetchDescription(fetchCtx, host.TelemetryReadName)
		cancel()
		var d describedService
		if got.failure == "" && json.Unmarshal(got.body, &d) == nil {
			if !slices.ContainsFunc(d.Endpoints, func(e describedEndpoint) bool { return e.Name == "Calls" }) {
				l.log.Warn("the telemetry service lacks an endpoint: the calls of a server that reads the first line count nothing until the telemetry service is of this version",
					slog.String("service", host.TelemetryReadName), slog.String("endpoint", "Calls"))
			}
			return
		}
		if !sleepIn(ctx, pause) {
			return
		}
	}
}

// taskCalls is the Linker's part in the calls of one task.
type taskCalls struct {
	l    *Linker
	c    *child
	ctx  context.Context
	stop context.CancelFunc
	done chan struct{}
	// ln takes the tether of a new task, once. For a task of the records it
	// is nil until run listens there, before it connects to the tether. mu
	// guards it then.
	ln *net.UnixListener

	// sending is held for one write of control, whose deadline is that
	// write's.
	sending sync.Mutex

	// mu guards what follows.
	mu      sync.Mutex
	control *net.UnixConn
	// copies holds, by the cookie of its socket, the Linker's copy of each
	// connection that it handed to a service.
	copies map[uint64]*handed
	// pending holds, by cookie, each record of a Linker before this one that
	// has no copy yet.
	pending map[uint64]connRecord
	// relays holds, by name, what serves the connections that the Linker
	// serves itself.
	relays  map[string]selfServed
	stopped bool
	// holds holds each name whose listening end the tether of control has. It
	// is nil until that tether has said its names, or has its sockets.
	holds map[string]bool
	// changed wakes follow after a change of the held names, or of holds.
	// followed closes when follow returns. names is held while the sockets of
	// the names change.
	// hand gives the tether of an attached task the caller's end. mu guards
	// it.
	hand     *handoff
	changed  chan struct{}
	followed chan struct{}
	names    sync.Mutex
}

// selfServed serves the connections to one name that the Linker serves itself.
type selfServed struct {
	ln  *pipeListener
	srv *http.Server
}

// handed is one connection that the Linker handed to a service.
type handed struct {
	fd      int
	release func()
	// record is the record of the connection, whose Cookie is that of fd. A
	// copy that a tether gave and no record names has one with no Server.
	record connRecord
}

// connRecord is the Linker's record of an open connection: what a later Linker
// needs to state its end and to count it. The kernel names the socket by
// Cookie, which each descriptor of it gives, and its far end by Peer.
type connRecord struct {
	Cookie uint64 `json:"cookie"`
	Peer   string `json:"peer"`
	// Served and Caller are what the bounds on open connections count.
	ServedRealm string `json:"served_realm"`
	ServedName  string `json:"served_name"`
	Caller      string `json:"caller"`
	// Below is the part of the name below the server, as the first line
	// gives it.
	Below string `json:"below,omitempty"`
	// The members of the Linker's span of the connection.
	Path    string                    `json:"path"`
	Trace   sealabservice.TraceParent `json:"trace"`
	Parent  string                    `json:"parent,omitempty"`
	TraceBy string                    `json:"trace_by,omitempty"`
	Service string                    `json:"service"`
	// Host is the name of the host that Service leads to, as the span of a
	// call that the Linker relays gives it, or "".
	Host   string    `json:"host,omitempty"`
	Server string    `json:"server"`
	Began  time.Time `json:"began"`
}

// span returns the Linker's span of the connection, with no end.
func (r connRecord) span() callSpan {
	return callSpan{
		path: r.Path, trace: r.Trace, parent: r.Parent, traceBy: r.TraceBy,
		service: r.Service, target: r.Host, server: r.Server, began: r.Began,
	}
}

// readConnRecords returns the records in the file at path, and none when there is
// no file.
func (l *Linker) readConnRecords(path string) []connRecord {
	data, err := os.ReadFile(path)
	var out []connRecord
	if err == nil {
		err = json.Unmarshal(data, &out)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		l.log.Error("the records of the open connections of a task cannot be read", slog.String("path", path), slog.Any("error", err))
	}
	return out
}

// saveLocked writes the record of each open connection, or removes the file
// when there is none. The caller holds t.mu.
func (t *taskCalls) saveLocked() {
	records := slices.Collect(maps.Values(t.pending))
	for _, h := range t.copies {
		if h.record.Server != "" {
			records = append(records, h.record)
		}
	}
	path := t.l.recordsPath(t.c.id)
	var err error
	if len(records) == 0 {
		if err = os.Remove(path); errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
	} else {
		var data []byte
		if data, err = json.Marshal(records); err == nil {
			err = os.WriteFile(path+newSocket, data, 0o600)
		}
		if err == nil {
			err = os.Rename(path+newSocket, path)
		}
	}
	if err != nil {
		t.l.log.Error("the records of the open connections of a task cannot be written", slog.String("realm", t.c.id), slog.Any("error", err))
	}
}

// state states the end of the connection of r, when the Linker has its record.
func (t *taskCalls) state(r connRecord) {
	if r.Server == "" {
		return
	}
	sp := r.span()
	sp.duration = time.Since(sp.began)
	t.l.spans.add(sp)
}

// endRecords states the end of each connection that the file of the task id
// names, and removes the file.
func (l *Linker) endRecords(id string) {
	path := l.recordsPath(id)
	t := &taskCalls{l: l}
	for _, r := range l.readConnRecords(path) {
		t.state(r)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		l.log.Error("the records of a task did not go", slog.String("realm", id), slog.Any("error", err))
	}
}

// listenCalls makes the directory of the sockets of the new task c, and takes
// its tether once at linkerPath. The caller calls it before the Runner gets
// the start, and holds no lock.
func (l *Linker) listenCalls(c *child) error {
	if err := l.makeCallDir(c); err != nil {
		return err
	}
	ln, err := l.listenTether(c.id)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.serveTether(c, ln)
	return nil
}

// startCalls serves the calls of the task c of the records, until stopCalls:
// it listens for its tether and connects once to the control socket of it. The
// caller holds l.mu.
func (l *Linker) startCalls(c *child) {
	if l.controls == "" || c.realm == nil || c.calls != nil {
		return
	}
	l.serveTether(c, nil)
}

// listenTether listens at linkerPath for the tether of the task id.
func (l *Linker) listenTether(id string) (*net.UnixListener, error) {
	path := l.linkerPath(id)
	os.Remove(path)
	ln, err := net.ListenUnix("unixpacket", &net.UnixAddr{Name: path, Net: "unixpacket"})
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

// serveTether serves the calls of c, with the tether that it takes at ln, or
// that it connects to when ln is nil. The caller holds l.mu.
func (l *Linker) serveTether(c *child, ln *net.UnixListener) {
	ctx, stop := context.WithCancel(context.Background())
	t := &taskCalls{l: l, c: c, ctx: ctx, stop: stop, done: make(chan struct{}), ln: ln, copies: map[uint64]*handed{}, pending: map[uint64]connRecord{}, relays: map[string]selfServed{}, changed: make(chan struct{}, 1), followed: make(chan struct{})}
	c.calls = t
	if ln == nil {
		for _, r := range l.readConnRecords(l.recordsPath(c.id)) {
			t.pending[r.Cookie] = r
		}
	}
	go t.run()
	go t.follow()
}

// stopCalls ends the Linker's part in the calls of a task. cut also ends each
// connection that the Linker handed to a service, which a Linker that stops
// does not: those go on, and the next Linker gets a copy of each.
func (t *taskCalls) stopCalls(cut bool) {
	t.stop()
	t.mu.Lock()
	t.stopped = true
	if t.ln != nil {
		t.ln.Close()
	}
	if t.control != nil {
		t.control.Close()
	}
	relays := slices.Collect(maps.Values(t.relays))
	t.mu.Unlock()
	for _, r := range relays {
		r.close()
	}
	<-t.done
	<-t.followed
	t.drop(cut)
}

func (r selfServed) close() {
	r.ln.Close()
	r.srv.Close()
}

// namesChangedLocked tells each task with calls that the names that a realm
// holds, or what one leads to, can have changed. The caller holds l.mu.
func (l *Linker) namesChangedLocked() {
	if l.controls == "" {
		return
	}
	for _, c := range l.realms {
		if c.calls != nil {
			c.calls.change()
		}
	}
	for c := range l.launching {
		if c.calls != nil {
			c.calls.change()
		}
	}
}

// change wakes follow. It does not wait.
func (t *taskCalls) change() {
	select {
	case t.changed <- struct{}{}:
	default:
	}
}

// follow brings the sockets and the connections of the task into line with the
// names that it holds, after each change, until the task's calls stop.
func (t *taskCalls) follow() {
	defer close(t.followed)
	for {
		select {
		case <-t.ctx.Done():
			return
		case <-t.changed:
			t.reconcile()
		}
	}
}

// reconcile cuts each connection that the Linker handed to a server that its
// name leads to no more. It removes the socket of each name that the task holds
// no more, and ends the connections that it serves for it. When the tether of
// the control connection has said what it holds, it tells the tether to drop
// each name that the task holds no more, and makes the socket of each name that
// the tether or the directory lacks.
func (t *taskCalls) reconcile() {
	t.names.Lock()
	defer t.names.Unlock()
	t.mu.Lock()
	control, holds := t.control, maps.Clone(t.holds)
	copies := slices.Collect(maps.Values(t.copies))
	t.mu.Unlock()
	if t.l.reconciling != nil {
		t.l.reconciling()
	}
	for _, h := range copies {
		if h.record.Server != "" && !t.leads(h.record) {
			t.cut(h)
		}
	}
	held := map[string]bool{}
	for _, name := range t.c.held.load().names {
		if len(name) <= maxCallName {
			held[name] = true
		}
	}
	dir := filepath.Join(t.c.dir, callName)
	have := socketNames(dir)
	for name := range have {
		if held[name] {
			continue
		}
		os.Remove(filepath.Join(dir, name+".sock"))
		t.mu.Lock()
		r, ok := t.relays[name]
		delete(t.relays, name)
		t.mu.Unlock()
		if ok {
			r.close()
		}
	}
	// The tether's word of what it holds wakes follow again.
	if holds == nil {
		return
	}
	for name := range holds {
		if held[name] {
			continue
		}
		if t.send(control, append([]byte{recordGone}, name...), -1) != nil {
			return
		}
		delete(holds, name)
	}
	for name := range held {
		if holds[name] && have[name] {
			continue
		}
		fd, err := listenName(dir, name)
		if err != nil {
			t.l.log.Error("the socket of a name cannot be made", slog.String("realm", t.c.id), slog.String("service", name), slog.Any("error", err))
			continue
		}
		err = t.send(control, append([]byte{recordName}, name...), fd)
		unix.Close(fd)
		if err != nil {
			os.Remove(filepath.Join(dir, name+".sock"))
			return
		}
		holds[name] = true
	}
	t.mu.Lock()
	if t.control == control {
		t.holds = holds
	}
	t.mu.Unlock()
}

// removeSockets removes the file of each socket below dir, the directory of the
// sockets of a task, so that a caller that finds none calls by sealab.sock.
func removeSockets(dir string) {
	for name := range socketNames(dir) {
		os.Remove(filepath.Join(dir, name+".sock"))
	}
}

// socketNames returns the name of each socket below dir, the directory of the
// sockets of a task.
func socketNames(dir string) map[string]bool {
	names := map[string]bool{}
	filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.Type() == fs.ModeSocket {
			if name, ok := strings.CutSuffix(path[len(dir)+1:], ".sock"); ok {
				names[name] = true
			}
		}
		return nil
	})
	return names
}

// tetherHolds records the names that the tether of the control connection
// holds, and has follow bring them into line with the realm's.
func (t *taskCalls) tetherHolds(names map[string]bool) {
	t.mu.Lock()
	t.holds = names
	t.mu.Unlock()
	t.change()
}

// drop forgets each copy, after it cuts each connection when cut is set. A
// Linker that cuts none keeps the records for the next.
func (t *taskCalls) drop(cut bool) {
	t.mu.Lock()
	copies := t.copies
	t.copies = map[uint64]*handed{}
	if cut {
		t.saveLocked()
	}
	t.mu.Unlock()
	for _, h := range copies {
		if cut {
			unix.Shutdown(h.fd, unix.SHUT_RDWR)
		}
		t.end(h, cut)
	}
}

// end releases one connection that is no longer in t.copies. stated states
// the end of the connection to the telemetry service.
func (t *taskCalls) end(h *handed, stated bool) {
	t.l.watcher.remove(h.fd)
	unix.Close(h.fd)
	h.release()
	if stated {
		t.state(h.record)
	}
}

// run serves this Linker's connections with the tether, one at a time. When a
// connection ends, it connects to the tether again, once for each end, and no
// more often than once in reconnectPause, until the task's calls stop. It
// leaves a tether of another version, whose task keeps its one socket.
func (t *taskCalls) run() {
	defer close(t.done)
	control, err := t.connect()
	for err == nil {
		began := time.Now()
		err = t.serve(control)
		control.Close()
		if t.ctx.Err() != nil {
			return
		}
		if errors.Is(err, errOtherVersion) {
			t.l.log.Warn("a tether speaks another version, and the Linker leaves it", slog.String("realm", t.c.id))
			// Nobody serves the sockets. The tether closes its listening
			// ends by itself.
			t.names.Lock()
			removeSockets(filepath.Join(t.c.dir, callName))
			t.names.Unlock()
			return
		}
		t.l.log.Warn("the connection to a tether ended", slog.String("realm", t.c.id), slog.Any("error", err))
		select {
		case <-t.ctx.Done():
			return
		case <-time.After(time.Until(began.Add(reconnectPause))):
		}
		control, err = t.dial()
	}
	// A task of the records can be one with no tether that serves calls.
	if t.ctx.Err() == nil {
		t.l.log.Debug("no connection to a tether", slog.String("realm", t.c.id), slog.Any("error", err))
	}
}

// dial connects to the control socket of the tether.
func (t *taskCalls) dial() (*net.UnixConn, error) {
	conn, err := (&net.Dialer{}).DialContext(t.ctx, "unixpacket", t.l.controlPath(t.c.id))
	if err != nil {
		return nil, err
	}
	return conn.(*net.UnixConn), nil
}

// connect takes the tether of a new task at t.ln. For a task of the records it
// listens there first, and then connects to the tether. A tether that has no
// control socket yet is one that will connect.
func (t *taskCalls) connect() (*net.UnixConn, error) {
	t.mu.Lock()
	ln := t.ln
	t.mu.Unlock()
	if ln == nil {
		var err error
		if ln, err = t.l.listenTether(t.c.id); err != nil {
			t.l.log.Error("the Linker cannot listen for a tether", slog.String("realm", t.c.id), slog.Any("error", err))
			return t.dial()
		}
		t.mu.Lock()
		t.ln = ln
		stopped := t.stopped
		t.mu.Unlock()
		if control, err := t.dial(); err == nil || stopped {
			ln.Close()
			return control, err
		}
	}
	// One connection for a socket: the close removes it.
	defer ln.Close()
	return ln.AcceptUnix()
}

// serve speaks with the tether on control until it ends.
func (t *taskCalls) serve(control *net.UnixConn) error {
	t.mu.Lock()
	if t.stopped {
		t.mu.Unlock()
		return nil
	}
	t.control = control
	// before holds each connection that the Linker knows of when this control
	// connection begins, until the tether gives its copy.
	before := map[uint64]bool{}
	for cookie := range t.copies {
		before[cookie] = true
	}
	for cookie := range t.pending {
		before[cookie] = true
	}
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		t.control, t.holds = nil, nil
		t.mu.Unlock()
	}()
	version := binary.BigEndian.AppendUint32([]byte{recordVersion}, t.l.version)
	if err := t.send(control, version, -1); err != nil {
		return err
	}
	// The sockets go to a tether that asks for them, once. said holds each
	// name that the tether says it holds.
	given, said := false, map[string]bool{}
	// hand is the handoff whose end this control connection gave.
	var hand *handoff
	defer func() {
		if hand != nil {
			close(hand.gone)
		}
	}()
	buf := make([]byte, 512)
	oob := make([]byte, unix.CmsgSpace(4))
	for {
		n, oobn, _, _, err := control.ReadMsgUnix(buf, oob)
		if err != nil {
			return err
		}
		fd := -1
		if msgs, err := unix.ParseSocketControlMessage(oob[:oobn]); err == nil && len(msgs) == 1 {
			if fds, err := unix.ParseUnixRights(&msgs[0]); err == nil && len(fds) == 1 {
				fd = fds[0]
			}
		}
		if n == 1 && buf[0] == recordStart && fd < 0 && !given {
			given = true
			t.mu.Lock()
			hand, t.hand = t.hand, nil
			t.mu.Unlock()
			var end callerEnd
			if hand != nil {
				end = hand.ask(t.ctx)
			}
			names, err := t.give(control, end)
			if end.sent != nil {
				end.sent()
			}
			if err != nil {
				return err
			}
			maps.Copy(names, said)
			t.tetherHolds(names)
			continue
		}
		if n == 1 && buf[0] == recordKept && fd < 0 {
			t.kept(before)
			t.tetherHolds(maps.Clone(said))
			continue
		}
		if n > 1 && buf[0] == recordHeld && fd < 0 && len(said) < maxHeldNames {
			said[string(buf[1:n])] = true
			continue
		}
		if n == 5 && buf[0] == recordTetherVersion && fd < 0 && binary.BigEndian.Uint32(buf[1:5]) != t.l.version {
			return errOtherVersion
		}
		if n == 2 && buf[0] == recordFailed && fd < 0 && hand != nil {
			select {
			case hand.failed <- buf[1]:
			default:
			}
			continue
		}
		if n < 5 {
			if fd >= 0 {
				unix.Close(fd)
			}
			return io.ErrUnexpectedEOF
		}
		id, name := binary.BigEndian.Uint32(buf[1:5]), string(buf[5:n])
		switch {
		case buf[0] == recordOpen && fd < 0:
			go t.open(control, id, name)
		case buf[0] == recordHave && fd >= 0:
			delete(before, t.have(name, fd))
		default:
			if fd >= 0 {
				unix.Close(fd)
			}
			return errors.New("the tether sent a record that the Linker does not take")
		}
	}
}

// give makes the socket of each name that the task's realm holds, and hands the
// tether its listening end, and the caller's end of an attached task. A socket
// that was there under a name is replaced: the tether that asks takes the new
// end. A name with no socket is left out. It returns the names that it gave.
func (t *taskCalls) give(control *net.UnixConn, end callerEnd) (map[string]bool, error) {
	t.names.Lock()
	defer t.names.Unlock()
	dir := filepath.Join(t.c.dir, callName)
	given := map[string]bool{}
	for _, name := range t.c.held.load().names {
		if len(name) > maxCallName {
			t.l.log.Warn("a name is too long for a socket of its own", slog.String("realm", t.c.id), slog.String("service", name))
			continue
		}
		fd, err := listenName(dir, name)
		if err != nil {
			t.l.log.Error("the socket of a name cannot be made", slog.String("realm", t.c.id), slog.String("service", name), slog.Any("error", err))
			continue
		}
		err = t.send(control, append([]byte{recordName}, name...), fd)
		unix.Close(fd)
		if err != nil {
			return nil, err
		}
		given[name] = true
	}
	if end.conn != nil {
		var sendErr error
		err := withFD(end.conn, func(fd int) {
			sendErr = t.send(control, append([]byte{recordCaller}, end.early...), fd)
		})
		if err := cmp.Or(err, sendErr); err != nil {
			return nil, err
		}
	}
	return given, t.send(control, []byte{recordDone}, -1)
}

// listenName makes the socket NAME.sock of name below dir, with a directory for
// each part above the last, and returns its listening end, which does not wait
// at an accept. A task that is not the user of the Linker connects to it. The
// socket has its name once it listens with the mode 0666. Each step is below
// the descriptor of its directory, so a long path of dir takes no byte of the
// socket's address.
func listenName(dir, name string) (int, error) {
	at, err := unix.Open(dir, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	defer func() { unix.Close(at) }()
	parts := strings.Split(name, "/")
	for _, part := range parts[:len(parts)-1] {
		if err := unix.Mkdirat(at, part, uint32(realmDirMode)); err != nil && !errors.Is(err, unix.EEXIST) {
			return -1, err
		}
		// The umask of the Linker does not decide the mode.
		if err := unix.Fchmodat(at, part, uint32(realmDirMode), 0); err != nil {
			return -1, err
		}
		next, err := unix.Openat(at, part, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return -1, err
		}
		unix.Close(at)
		at = next
	}
	fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, 0)
	if err != nil {
		return -1, err
	}
	err = func() error {
		if err := unix.Unlinkat(at, newSocket, 0); err != nil && !errors.Is(err, unix.ENOENT) {
			return err
		}
		if err := unix.Bind(fd, &unix.SockaddrUnix{Name: fmt.Sprintf("/proc/self/fd/%d/%s", at, newSocket)}); err != nil {
			return err
		}
		if err := unix.Fchmodat(at, newSocket, 0o666, 0); err != nil {
			return err
		}
		if err := unix.Listen(fd, 64); err != nil {
			return err
		}
		return unix.Renameat(at, newSocket, at, parts[len(parts)-1]+".sock")
	}()
	if err != nil {
		unix.Close(fd)
		return -1, err
	}
	return fd, nil
}

// send writes one record to the tether on control, with fd when it is not
// negative. A control connection that has ended takes none, and one that does
// not take the record within sendWait ends. It holds no lock that stopCalls
// takes, whose close of control ends the wait.
func (t *taskCalls) send(control *net.UnixConn, record []byte, fd int) error {
	t.mu.Lock()
	current := control != nil && t.control == control
	t.mu.Unlock()
	if !current {
		return net.ErrClosed
	}
	var oob []byte
	if fd >= 0 {
		oob = unix.UnixRights(fd)
	}
	t.sending.Lock()
	defer t.sending.Unlock()
	err := control.SetWriteDeadline(time.Now().Add(sendWait))
	if err == nil {
		_, _, err = control.WriteMsgUnix(record, oob, nil)
	}
	if err != nil {
		control.Close()
	}
	return err
}

// server returns what the name leads to now, when that is a server that reads
// the first line, with that server's call.
func (t *taskCalls) server(name string) (*serverCall, found, bool) {
	parts, ok := splitPath("/" + name)
	if !ok {
		return nil, found{}, false
	}
	f := t.c.realm.find(parts)
	call, ok := f.h.(*serverCall)
	if f.kind != paths.Server || !ok || call.task == "" || !t.l.readsFirstLine(t.ctx, call, t.c.realm.path) {
		return nil, found{}, false
	}
	return call, f, true
}

// readsFirstLine reports whether the server of call says in its own
// description that it reads the first line. A server that is the socket of
// another realm passes on the description of a service there, as that realm's
// Linker gives it: its service is a path, which starts with "/", and the name
// of a service does not. That first_line is not the server's, which reads HTTP.
// The answer of a task holds for its life.
func (l *Linker) readsFirstLine(ctx context.Context, call *serverCall, caller sealabservice.RealmPath) bool {
	key := call.task + " " + call.key.name
	if v, ok := l.firstLines.Load(key); ok {
		return v.(bool)
	}
	ctx, cancel := context.WithTimeout(ctx, describeFirstLine)
	defer cancel()
	client := &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return host.DialBelow(ctx, l.dir, call.task, serveName, call.key.name+".sock")
		},
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+upstreamHost+"/"+call.key.name, nil)
	if err != nil {
		return false
	}
	req.Header.Set(sealabservice.ScopeHeader, caller.From(call.realm).String())
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	// A map takes a member name byte for byte, as checkDescription does.
	var d map[string]json.RawMessage
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&d) != nil {
		return false
	}
	var service string
	// A service that is no string leaves "", and the server's word stands.
	_ = json.Unmarshal(d["service"], &service)
	says := saysFirstLine(d["first_line"]) && !strings.HasPrefix(service, "/")
	l.firstLines.Store(key, says)
	return says
}

// open hands the tether one connection for the task's connection id to name,
// which the tether asked for on control.
func (t *taskCalls) open(control *net.UnixConn, id uint32, name string) {
	if call, f, ok := t.server(name); ok && t.handToService(control, id, name, call, f) {
		return
	}
	if err := t.handToSelf(control, id, name); err != nil && t.ctx.Err() == nil {
		t.l.log.Warn("no connection for a task", slog.String("realm", t.c.id), slog.String("service", name), slog.Any("error", err))
	}
}

// taskPath returns the path of the task id, which can be one whose start has
// not returned: a server binds its socket before that.
func (l *Linker) taskPath(id string) sealabservice.RealmPath {
	l.mu.Lock()
	defer l.mu.Unlock()
	if c := l.realms[id]; c != nil {
		return c.path
	}
	for c := range l.launching {
		if c.id == id {
			return c.path
		}
	}
	return sealabservice.RealmPath{}
}

// handToService connects to the server, writes the first line, and hands the
// connection to the tether. It reports false when it did not, and the Linker
// then serves the connection itself, which gives the reason as an answer.
func (t *taskCalls) handToService(control *net.UnixConn, id uint32, name string, call *serverCall, at found) bool {
	l, m := t.l, t.c.realm
	release, ok := l.takeServeCall(call.key, call.caller)
	if !ok {
		return false
	}
	conn, err := host.DialBelow(t.ctx, l.dir, call.task, serveName, call.key.name+".sock")
	if err != nil {
		release()
		return false
	}
	defer conn.Close()
	server := l.taskPath(call.task)

	// The span of the connection is below the span of the task's life, in the
	// task's trace.
	trace := sealabservice.TraceParent{TraceID: sealabservice.NewTraceID(), SpanID: sealabservice.NewSpanID(), Flags: "01"}
	parent, by := "", sealabservice.TraceByLinker
	if m.traced {
		trace.TraceID, trace.Flags, parent, by = m.trace.TraceID, m.trace.Flags, m.trace.SpanID, m.traceBy
	}
	record := connRecord{
		ServedRealm: call.key.realm, ServedName: call.key.name, Caller: call.caller, Below: strings.Join(at.below, "/"),
		Path: m.path.String(), Trace: trace, Parent: parent, TraceBy: by,
		Service: name, Host: at.host, Server: server.String(), Began: l.clock.Now(),
	}
	// The record of the begin is queued: no connection waits for the telemetry
	// service.
	sp := record.span()
	sp.start = true
	l.spans.add(sp)
	line := sealabservice.Connection{
		Caller: m.path.From(call.realm), Service: call.key.name, Below: record.Below, Trace: trace,
	}.Line()
	if _, err := io.WriteString(conn, line); err != nil {
		release()
		return false
	}
	copied, err := dupConn(conn)
	if err != nil {
		release()
		return false
	}
	record.Cookie, record.Peer, err = identify(copied)
	if err != nil {
		t.l.log.Error("a connection cannot be identified", slog.String("realm", t.c.id), slog.Any("error", err))
		unix.Close(copied)
		release()
		return false
	}
	h := &handed{fd: copied, release: release, record: record}
	if !t.keep(h) {
		unix.Close(copied)
		release()
		return false
	}
	// A change of a bind since the name was resolved, which reconcile did not
	// see: this connection is not to the server that the name leads to.
	if !t.leads(record) {
		t.cut(h)
		return false
	}
	if l.beforeHandOver != nil {
		l.beforeHandOver()
	}
	// The tether gets the descriptor of conn, which stays open until this
	// returns. The watcher can close copied at any time from keep on, and the
	// number can then name another file.
	var sendErr error
	err = withFD(conn, func(fd int) {
		sendErr = t.send(control, binary.BigEndian.AppendUint32([]byte{recordConn}, id), fd)
	})
	if cmp.Or(err, sendErr) != nil {
		// The tether did not get it: the Linker's copy is the last one.
		t.forget(h)
		return false
	}
	return true
}

// leads reports whether the name of the connection of r leads to the server,
// and the part below it, that the connection was handed to.
func (t *taskCalls) leads(r connRecord) bool {
	parts, ok := splitPath("/" + r.Service)
	if !ok {
		return false
	}
	f := t.c.realm.find(parts)
	call, ok := f.h.(*serverCall)
	return ok && f.kind == paths.Server && call.key == serveKey{r.ServedRealm, r.ServedName} && strings.Join(f.below, "/") == r.Below
}

// identify returns the cookie by which the kernel names the socket of fd, and
// the name of its peer.
func identify(fd int) (cookie uint64, peer string, err error) {
	if cookie, err = unix.GetsockoptUint64(fd, unix.SOL_SOCKET, unix.SO_COOKIE); err != nil {
		return 0, "", err
	}
	sa, err := unix.Getpeername(fd)
	if err != nil {
		return 0, "", err
	}
	if u, ok := sa.(*unix.SockaddrUnix); ok {
		peer = u.Name
	}
	return cookie, peer, nil
}

// keep records the copy h and watches for the service's end of it. It reports
// false when the task's calls have stopped.
func (t *taskCalls) keep(h *handed) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.stopped {
		return false
	}
	t.copies[h.record.Cookie] = h
	t.saveLocked()
	if err := t.l.watcher.add(h.fd, func() { t.forget(h) }); err != nil {
		t.l.log.Error("a connection cannot be watched", slog.String("realm", t.c.id), slog.Any("error", err))
	}
	return true
}

// forget ends the count of the connection whose copy is h.
func (t *taskCalls) forget(h *handed) {
	t.mu.Lock()
	ok := t.copies[h.record.Cookie] == h
	if ok {
		delete(t.copies, h.record.Cookie)
		t.saveLocked()
	}
	t.mu.Unlock()
	if ok {
		t.end(h, true)
	}
}

// have takes the copy of a connection that was open before this control
// connection, and returns the cookie of its socket. A copy that the Linker
// holds already stays the one. The record of a Linker before this one goes to
// the copy that has its cookie and its peer.
func (t *taskCalls) have(name string, fd int) uint64 {
	cookie, peer, err := identify(fd)
	// The Linker's own pairs have no name, and it serves their other ends: a
	// Linker before this one is gone, and its pairs with it.
	if err != nil || peer == "" || peer == "@" {
		unix.Close(fd)
		return cookie
	}
	t.mu.Lock()
	held := t.copies[cookie] != nil
	record, ok := t.pending[cookie]
	delete(t.pending, cookie)
	t.mu.Unlock()
	if held {
		unix.Close(fd)
		return cookie
	}
	// A record of another peer is of no copy.
	if ok && record.Peer != peer {
		t.state(record)
		ok = false
	}
	release := func() {}
	if ok {
		if r, ok := t.l.takeServeCall(serveKey{record.ServedRealm, record.ServedName}, record.Caller); ok {
			release = r
		}
	} else {
		record = connRecord{Cookie: cookie, Peer: peer}
		if call, _, ok := t.server(name); ok {
			if r, ok := t.l.takeServeCall(call.key, call.caller); ok {
				release = r
			}
		}
	}
	h := &handed{fd: fd, release: release, record: record}
	switch {
	case !t.keep(h):
		unix.Close(fd)
		release()
	case record.Server != "" && !t.leads(record):
		t.cut(h)
	}
	return cookie
}

// kept takes the tether's word that it has given each copy: each connection of
// before that it gave none of is cut, when the Linker holds a copy, and ends.
func (t *taskCalls) kept(before map[uint64]bool) {
	for cookie := range before {
		t.mu.Lock()
		h := t.copies[cookie]
		record, ok := t.pending[cookie]
		t.mu.Unlock()
		if h != nil {
			t.cut(h)
		} else if ok {
			t.endPending(record)
		}
	}
}

// cut ends the connection whose copy is h, for both of its holders.
func (t *taskCalls) cut(h *handed) {
	unix.Shutdown(h.fd, unix.SHUT_RDWR)
	t.forget(h)
}

// endPending ends the record r, which has no copy.
func (t *taskCalls) endPending(r connRecord) {
	t.mu.Lock()
	_, ok := t.pending[r.Cookie]
	if ok {
		delete(t.pending, r.Cookie)
		t.saveLocked()
	}
	t.mu.Unlock()
	if ok {
		t.state(r)
	}
}

// handToSelf hands the tether one end of a pair, and serves the other as the
// task's one socket is served, with name before each path.
func (t *taskCalls) handToSelf(control *net.UnixConn, id uint32, name string) error {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fds[0])
	f := os.NewFile(uintptr(fds[1]), "relay")
	own, err := net.FileConn(f)
	f.Close()
	if err != nil {
		return err
	}
	p := t.relay(name)
	if p == nil || !p.give(own) {
		own.Close()
		return net.ErrClosed
	}
	return t.send(control, binary.BigEndian.AppendUint32([]byte{recordConn}, id), fds[0])
}

// relay returns the listener of the connections to name that the Linker serves
// itself, and nil when the task's calls have stopped.
func (t *taskCalls) relay(name string) *pipeListener {
	l := t.l
	l.mu.Lock()
	turns := l.turnsOfLocked(t.c)
	l.mu.Unlock()
	t.mu.Lock()
	defer t.mu.Unlock()
	if r, ok := t.relays[name]; ok || t.stopped {
		return r.ln
	}
	p := &pipeListener{conns: make(chan net.Conn), closed: make(chan struct{})}
	srv := NewServer(prefixed("/"+name, t.c.realm), l.log)
	t.relays[name] = selfServed{ln: p, srv: srv}
	ln := l.bound(t.c.id, turns)(p)
	go srv.Serve(ln)
	return p
}

// prefixed serves h with prefix before the path of each request.
func prefixed(prefix string, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		join := func(path string) string {
			if path == "/" {
				return prefix
			}
			return prefix + path
		}
		out := r.Clone(r.Context())
		out.URL.Path = join(r.URL.Path)
		if r.URL.RawPath != "" {
			out.URL.RawPath = join(r.URL.RawPath)
		}
		h.ServeHTTP(w, out)
	})
}

// pipeListener is a listener of connections that the Linker makes itself.
type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func (p *pipeListener) give(c net.Conn) bool {
	select {
	case p.conns <- c:
		return true
	case <-p.closed:
		return false
	}
}

func (p *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-p.conns:
		return c, nil
	case <-p.closed:
		return nil, net.ErrClosed
	}
}

func (p *pipeListener) Close() error {
	p.once.Do(func() { close(p.closed) })
	return nil
}

func (p *pipeListener) Addr() net.Addr { return &net.UnixAddr{Name: "relay", Net: "unix"} }

// withFD calls f with the descriptor of c, which stays open until f returns.
func withFD(c net.Conn, f func(fd int)) error {
	u, ok := c.(*net.UnixConn)
	if !ok {
		return errors.New("the connection is no unix socket")
	}
	raw, err := u.SyscallConn()
	if err != nil {
		return err
	}
	return raw.Control(func(s uintptr) { f(int(s)) })
}

// dupConn returns a second descriptor of the socket of c.
func dupConn(c net.Conn) (int, error) {
	fd := -1
	var dupErr error
	if err := withFD(c, func(s int) {
		fd, dupErr = unix.FcntlInt(uintptr(s), unix.F_DUPFD_CLOEXEC, 0)
	}); err != nil {
		return -1, err
	}
	return fd, dupErr
}

// hangups waits for the far end of each watched socket to end. It asks for
// that alone, so a byte that arrives wakes nothing.
type hangups struct {
	epoll, wake int
	done        chan struct{}

	mu   sync.Mutex
	then map[int]func()
}

func newHangups() (*hangups, error) {
	epoll, err := unix.EpollCreate1(unix.EPOLL_CLOEXEC)
	if err != nil {
		return nil, err
	}
	wake, err := unix.Eventfd(0, unix.EFD_CLOEXEC)
	if err == nil {
		err = unix.EpollCtl(epoll, unix.EPOLL_CTL_ADD, wake, &unix.EpollEvent{Events: unix.EPOLLIN, Fd: int32(wake)})
	}
	if err != nil {
		unix.Close(epoll)
		return nil, err
	}
	h := &hangups{epoll: epoll, wake: wake, done: make(chan struct{}), then: map[int]func(){}}
	go h.run()
	return h, nil
}

// add calls then, once, when the far end of fd ends.
func (h *hangups) add(fd int, then func()) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.then[fd] = then
	return unix.EpollCtl(h.epoll, unix.EPOLL_CTL_ADD, fd, &unix.EpollEvent{Events: unix.EPOLLRDHUP | unix.EPOLLONESHOT, Fd: int32(fd)})
}

func (h *hangups) remove(fd int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.then[fd]; ok {
		delete(h.then, fd)
		unix.EpollCtl(h.epoll, unix.EPOLL_CTL_DEL, fd, nil)
	}
}

func (h *hangups) run() {
	defer close(h.done)
	events := make([]unix.EpollEvent, 32)
	for {
		n, err := unix.EpollWait(h.epoll, events, -1)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return
		}
		for _, e := range events[:n] {
			if int(e.Fd) == h.wake {
				return
			}
			h.mu.Lock()
			then := h.then[int(e.Fd)]
			h.mu.Unlock()
			if then != nil {
				then()
			}
		}
	}
}

func (h *hangups) close() {
	unix.Write(h.wake, []byte{1, 0, 0, 0, 0, 0, 0, 0})
	<-h.done
	unix.Close(h.epoll)
	unix.Close(h.wake)
}

// connectionAttrs are the attributes of the Linker's record and span of a
// connection.
func connectionAttrs(sp callSpan) []any {
	attrs := []any{strAttr("sealab.service", sp.service), strAttr(otlp.ServerPathAttr, sp.server)}
	if sp.target != "" {
		attrs = append(attrs, strAttr("sealab.host_service", sp.target))
	}
	return attrs
}
