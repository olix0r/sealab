package linker

// What the Linker does with a tether that the test stands for: the records of a
// control connection that the real one sends at times that no test can choose,
// or never.

import (
	"encoding/binary"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// tetherEnd is the tether's end of one control connection of a task.
type tetherEnd struct{ *net.UnixConn }

// greeted reads the Linker's version from conn, the first record.
func greeted(t *testing.T, conn *net.UnixConn) tetherEnd {
	t.Helper()
	t.Cleanup(func() { conn.Close() })
	s := tetherEnd{conn}
	if kind, _, _ := s.record(t); kind != recordVersion {
		t.Fatalf("the first record is of kind %d", kind)
	}
	return s
}

// record reads one record within 5 s: its kind, what follows, and the
// descriptor that came with it, or -1.
func (s tetherEnd) record(t *testing.T) (kind byte, rest string, fd int) {
	t.Helper()
	s.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf, oob := make([]byte, 512), make([]byte, unix.CmsgSpace(4))
	n, oobn, _, _, err := s.ReadMsgUnix(buf, oob)
	if err != nil || n == 0 {
		t.Fatalf("no record of the Linker: %d bytes, %v", n, err)
	}
	fd = -1
	if msgs, err := unix.ParseSocketControlMessage(oob[:oobn]); err == nil && len(msgs) == 1 {
		if fds, err := unix.ParseUnixRights(&msgs[0]); err == nil && len(fds) == 1 {
			fd = fds[0]
			t.Cleanup(func() { unix.Close(fd) })
		}
	}
	return buf[0], string(buf[1:n]), fd
}

// quiet fails when a record comes within 300 ms.
func (s tetherEnd) quiet(t *testing.T) {
	t.Helper()
	s.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	buf := make([]byte, 512)
	if n, err := s.Read(buf); err == nil && n > 0 {
		t.Errorf("the Linker sends the record %q", buf[:n])
	}
}

// say sends one record, with fd when it is not negative.
func (s tetherEnd) say(t *testing.T, fd int, record ...byte) {
	t.Helper()
	var oob []byte
	if fd >= 0 {
		oob = unix.UnixRights(fd)
	}
	if _, _, err := s.WriteMsgUnix(record, oob, nil); err != nil {
		t.Fatal(err)
	}
}

// named is a record of the tether with an id and a name.
func named(kind byte, id uint32, name string) []byte {
	return append(binary.BigEndian.AppendUint32([]byte{kind}, id), name...)
}

// start asks for the sockets, and returns the names that the Linker gives.
func (s tetherEnd) start(t *testing.T) []string {
	t.Helper()
	s.say(t, -1, recordStart)
	var names []string
	for {
		kind, name, _ := s.record(t)
		if kind == recordDone {
			return names
		}
		names = append(names, name)
	}
}

// standInTether is the tether of one task, which the test stands for.
type standInTether struct {
	task string
	// ln is the tether's control socket, where the Linker connects again.
	ln *net.UnixListener
}

// newStandInTether starts a task of the realm ref with no tether, and returns
// the stand-in and its first control connection, which it makes to the Linker.
func newStandInTether(t *testing.T, f *serveFixture, ref string) (standInTether, tetherEnd) {
	t.Helper()
	f.fr.mu.Lock()
	f.fr.onStart = nil
	f.fr.mu.Unlock()
	task := spawnIn(t, rootCaller(f.l), `{"realm":"`+ref+`","image":"img"}`)
	ln, err := net.ListenUnix("unixpacket", &net.UnixAddr{Name: f.l.controlPath(task), Net: "unixpacket"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	conn, err := net.DialUnix("unixpacket", nil, &net.UnixAddr{Name: f.l.linkerPath(task), Net: "unixpacket"})
	if err != nil {
		t.Fatal(err)
	}
	return standInTether{task, ln}, greeted(t, conn)
}

// next is the Linker's next control connection to the control socket.
func (s standInTether) next(t *testing.T) tetherEnd {
	t.Helper()
	s.ln.SetDeadline(time.Now().Add(5 * time.Second))
	conn, err := s.ln.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	return greeted(t, conn)
}

// newStandInFixture makes a Linker with calls and the realm svc, which holds
// serviceA. mods change the Linker's Config.
func newStandInFixture(t *testing.T, mods ...func(*Config)) *serveFixture {
	t.Helper()
	sockets := shortDir(t)
	f := &serveFixture{fr: newFakeRunner(), log: &lockedBuffer{}}
	f.more = func(c *Config) {
		c.Calls, c.SocketDir = true, sockets
		for _, mod := range mods {
			mod(c)
		}
	}
	f.l, f.dir = newTestLinker(t, f.fr, f.config)
	newNamed(t, rootCaller(f.l), `{"name":"svc","bind":{"/`+serviceA+`":"/`+serviceA+`"}}`)
	return f
}

// At each control connection the tether says each name that it holds. The
// Linker makes each socket that the realm holds and the tether lacks, and tells
// the tether to drop each that the realm has lost, also one that went while no
// control connection was there.
func TestTheLinkerBringsATethersNamesIntoLineAtEachControlConnectionThroughTheTether(t *testing.T) {
	f := newStandInFixture(t)
	tether, first := newStandInTether(t, f, "svc")
	given := first.start(t)
	if !slices.Contains(given, serviceA) {
		t.Fatalf("the Linker gave %v", given)
	}
	first.Close()
	second := tether.next(t)
	callOK(t, rootCaller(f.l), realmSvc+"/Bind", `{"realm":"svc","bind":{"/late":"/`+serviceA+`"}}`)
	for _, name := range given {
		second.say(t, -1, append([]byte{recordHeld}, name...)...)
	}
	second.say(t, -1, append([]byte{recordHeld}, "gone/name"...)...)
	second.say(t, -1, recordKept)
	if kind, name, _ := second.record(t); kind != recordGone || name != "gone/name" {
		t.Errorf("the Linker sends a record %d %q, want gone/name dropped", kind, name)
	}
	if kind, name, fd := second.record(t); kind != recordName || name != "late" || fd < 0 {
		t.Errorf("the Linker sends a record %d %q %d, want the socket of late", kind, name, fd)
	}
	second.quiet(t)
}

// A tether that asks for the sockets of its start can hold a name that an
// earlier Linker gave it. The Linker tells it to drop one that the realm has
// lost.
func TestANameThatATetherHoldsBeforeItsStartIsDroppedThroughTheTether(t *testing.T) {
	f := newStandInFixture(t)
	_, tether := newStandInTether(t, f, "svc")
	tether.say(t, -1, append([]byte{recordHeld}, "gone/name"...)...)
	tether.start(t)
	if kind, name, _ := tether.record(t); kind != recordGone || name != "gone/name" {
		t.Errorf("the Linker sends a record %d %q, want gone/name dropped", kind, name)
	}
	tether.quiet(t)
}

// A change of names that is under way when the tether has said its names is
// followed by another, which sends what the change could not.
func TestAChangeThatMeetsTheEndOfTheTethersNamesIsNotLostThroughTheTether(t *testing.T) {
	entered, release := make(chan struct{}, 8), make(chan struct{})
	var held atomic.Bool
	f := newStandInFixture(t, func(c *Config) {
		c.reconciling = func() {
			if held.CompareAndSwap(true, false) {
				entered <- struct{}{}
				<-release
			}
		}
	})
	tether, first := newStandInTether(t, f, "svc")
	first.start(t)
	first.Close()
	second := tether.next(t)
	held.Store(true)
	callOK(t, rootCaller(f.l), realmSvc+"/Bind", `{"realm":"svc","bind":{"/late":"/`+serviceA+`"}}`)
	<-entered
	second.say(t, -1, recordKept)
	// The Linker has read the record.
	time.Sleep(200 * time.Millisecond)
	close(release)
	for {
		if _, name, _ := second.record(t); name == "late" {
			return
		}
	}
}

// A tether of another version says so. The Linker connects to it once, says it
// once, and leaves it.
func TestTheLinkerLeavesATetherOfAnotherVersionThroughTheTether(t *testing.T) {
	f := newStandInFixture(t)
	tether, first := newStandInTether(t, f, "svc")
	first.say(t, -1, binary.BigEndian.AppendUint32([]byte{recordTetherVersion}, callsVersion+1)...)
	first.Close()
	tether.ln.SetDeadline(time.Now().Add(2500 * time.Millisecond))
	if conn, err := tether.ln.Accept(); err == nil {
		conn.Close()
		t.Error("the Linker connected to the tether again")
	}
	log := f.log.String()
	if strings.Count(log, "a tether speaks another version") != 1 || strings.Contains(log, "the connection to a tether ended") {
		t.Errorf("the log is:\n%.2000s", log)
	}
}

// filled gives a tether that reads nothing more connections than the line of
// its control connection holds, about 278.
func filled(t *testing.T) (*serveFixture, tetherEnd) {
	t.Helper()
	f := newStandInFixture(t, func(c *Config) { c.MaxConnections = 1000 })
	_, control := newStandInTether(t, f, "svc")
	control.start(t)
	for id := range uint32(400) {
		control.say(t, -1, named(recordOpen, id, serviceA)...)
	}
	return f, control
}

// The Linker waits in no send to a tether: one that does not go within a
// second ends that control connection.
func TestTheLinkerEndsAControlConnectionThatTakesNoSendThroughTheTether(t *testing.T) {
	_, control := filled(t)
	began := time.Now()
	var events int16
	if err := withFD(control.UnixConn, func(fd int) {
		poll := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLRDHUP}}
		unix.Poll(poll, 4000)
		events = poll[0].Revents
	}); err != nil {
		t.Fatal(err)
	}
	if events&(unix.POLLRDHUP|unix.POLLHUP) == 0 {
		t.Errorf("after %v the control connection stands", time.Since(began))
	}
}

// No lock that a removal needs is held while a send waits.
func TestARemovalEndsWhileATetherReadsNothingThroughTheTether(t *testing.T) {
	f, _ := filled(t)
	// The line is full, and the bound of the send has not passed.
	time.Sleep(300 * time.Millisecond)
	removed := make(chan answer, 1)
	root := rootCaller(f.l)
	go func() { removed <- mustCall(t, root, "POST", realmSvc+"/Remove", `{"realm":"svc"}`) }()
	select {
	case a := <-removed:
		if a.status != http.StatusOK {
			t.Errorf("the removal answers %d %s", a.status, a.body)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("the removal of the realm waits for the tether")
	}
}

// serviceConnection is a connection that the Linker gave a stand-in tether for
// its task's connection 1 to the name alias, which leads to a server that reads
// the first line.
func serviceConnection(t *testing.T) (*callsFixture, standInTether, tetherEnd, int) {
	t.Helper()
	x := newCallsFixture(t, nil)
	firstLineStandIn(t, x, x.daemon, "model")
	callOK(t, rootCaller(x.l), realmSvc+"/Bind", `{"bind":{"/one":"./svc/model"}}`)
	x.bindSvc(t, `"bind":{"/alias":"/one"}`)
	tether, control := newStandInTether(t, x.serveFixture, "svc")
	control.start(t)
	control.say(t, -1, named(recordOpen, 1, "alias")...)
	kind, _, fd := control.record(t)
	if kind != recordConn || fd < 0 {
		t.Fatalf("the Linker sends a record %d with the descriptor %d", kind, fd)
	}
	eventually(t, "the Linker's copy", func() bool { return copiesOf(x.l, tether.task) == 1 })
	return x, tether, control, fd
}

// cutSoon fails unless the socket of fd, which does not wait at a read, ends
// within 3 s.
func cutSoon(t *testing.T, fd int, what string) {
	t.Helper()
	poll := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLRDHUP}}
	if _, err := unix.Poll(poll, 3000); err != nil || poll[0].Revents&unix.POLLRDHUP == 0 {
		t.Errorf("%s: the connection did not end: %v", what, err)
	}
}

// A copy that the tether does not give back at a new control connection is of a
// connection that its task has lost: the Linker cuts it.
func TestACopyThatTheTetherDoesNotGiveBackIsCutThroughTheTether(t *testing.T) {
	x, tether, control, fd := serviceConnection(t)
	control.Close()
	second := tether.next(t)
	second.say(t, -1, recordKept)
	cutSoon(t, fd, "a copy that was not given back")
	eventually(t, "no copy", func() bool { return copiesOf(x.l, tether.task) == 0 })
}

// A copy that a tether gives is judged when it comes: the end of the copies can
// come late, or never.
func TestACopyOfANameThatLeadsElsewhereIsCutWhenItComesThroughTheTether(t *testing.T) {
	x, tether, _, fd := serviceConnection(t)
	id := svcID(t, x)
	if err := x.l.Close(); err != nil {
		t.Fatal(err)
	}
	// The realm's bind is gone when the next Linker restores it.
	rec := readRecordMap(t, x.l, id)
	delete(rec["services"].(map[string]any), "alias")
	writeRecordMap(t, x.l, id, rec)
	x.l = relink(t, x.fr, x.l, x.config)
	second := tether.next(t)
	second.say(t, fd, named(recordHave, 1, "alias")...)
	cutSoon(t, fd, "a copy of a name that leads elsewhere")
}

// A connection that a Linker before this one gave counts toward the bound of
// its server.
func TestARestoredConnectionCountsTowardItsServersBoundThroughTheTether(t *testing.T) {
	x, tether, _, fd := serviceConnection(t)
	x.restart(t, nil)
	second := tether.next(t)
	second.say(t, fd, named(recordHave, 1, "alias")...)
	second.say(t, -1, recordKept)
	eventually(t, "the Linker's copy", func() bool { return copiesOf(x.l, tether.task) == 1 })
	open := func() (n int) {
		x.l.serveCalls.mu.Lock()
		defer x.l.serveCalls.mu.Unlock()
		for _, o := range x.l.serveCalls.open {
			n += o.total
		}
		return n
	}
	// The fixture's own task has no connection.
	if n := open(); n != 1 {
		t.Errorf("the servers count %d open connections, want 1", n)
	}
	// The count goes with the connection.
	if err := unix.Shutdown(fd, unix.SHUT_RDWR); err != nil {
		t.Fatal(err)
	}
	eventually(t, "no open connection", func() bool { return open() == 0 })
}

// A change of a bind between the reading of a name and the keeping of the copy
// is one that no change of names sees: the tether gets no connection to the
// server that the name led to.
func TestAConnectionOfANameThatMovedUnderItIsNotHandedOverThroughTheTether(t *testing.T) {
	x, tether, control, _ := serviceConnection(t)
	c := callsOf(x.l, tether.task)
	call, below, ok := c.server("alias")
	if !ok {
		t.Fatal("the name leads to no server that reads the first line")
	}
	// The name that alias leads to goes.
	callOK(t, rootCaller(x.l), realmSvc+"/Bind", `{"unbind":{"bind":["/one"]}}`)
	// The change has had its turn: it cut the first connection.
	eventually(t, "no copy", func() bool { return copiesOf(x.l, tether.task) == 0 })
	c.mu.Lock()
	current := c.control
	c.mu.Unlock()
	if c.handToService(current, 2, "alias", call, below) {
		t.Error("the Linker handed over a connection to the server that the name led to")
	}
	control.quiet(t)
}

// svcID returns the id of the realm svc.
func svcID(t *testing.T, x *callsFixture) string {
	t.Helper()
	return callOK(t, rootCaller(x.l), realmSvc+"/Show", `{"realm":"svc"}`)["id"].(string)
}
