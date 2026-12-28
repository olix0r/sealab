package linker

// What a task's calls do when a Linker starts, when a control connection ends
// and when a bind changes: tethercalls_test.go has the fixtures.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"tangled.org/olix0r.net/sealab/internal/runner"
)

// eventually waits until done reports true, and fails with what at its bound.
func eventually(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !done(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("not within 5 s: %s", what)
		}
	}
}

// ended counts the spans of connections that ended.
func (x *callsFixture) ended() int {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.ends
}

// kept returns the records of the open connections of the task, as the next
// Linker reads them.
func (x *callsFixture) kept(t *testing.T) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(x.l.controls, x.task+".conns"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	var out []map[string]any
	if err == nil {
		err = json.Unmarshal(data, &out)
	}
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// callsOf returns the Linker's part in the calls of the task id.
func callsOf(l *Linker, id string) *taskCalls {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.realms[id].calls
}

// cutControl ends the control connection of the task, for both sides.
func cutControl(t *testing.T, l *Linker, id string) {
	t.Helper()
	c := callsOf(l, id)
	var control *net.UnixConn
	eventually(t, "a control connection", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		control = c.control
		return control != nil
	})
	if err := withFD(control, func(fd int) { unix.Shutdown(fd, unix.SHUT_RDWR) }); err != nil {
		t.Fatal(err)
	}
}

// open connections of the Linker's copies of the task.
func copiesOf(l *Linker, id string) int {
	c := callsOf(l, id)
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.copies)
}

// With the switch off, a task has no control socket and its seat connects to no
// Linker: the start names no path, the task's directory has no directory of
// sockets, and the seat holds no socket of records.
func TestWithTheSwitchOffATaskHasNoSocketOfItsCallsThroughTheTether(t *testing.T) {
	bin := theTether(t)
	sockets := shortDir(t)
	f := &serveFixture{fr: newFakeRunner(), log: &lockedBuffer{}}
	f.more = func(c *Config) { c.SocketDir = sockets }
	f.l, f.dir = newTestLinker(t, f.fr, f.config)
	var in runner.StartInput
	f.fr.mu.Lock()
	f.fr.onStart = func(got runner.StartInput) (err error) {
		in = got
		err = startTether(t, bin, got, filepath.Join(f.dir, got.ID, callName))
		return err
	}
	f.fr.mu.Unlock()
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"svc","bind":{"/`+serviceA+`":"/`+serviceA+`"}}`)
	// A socket of records that is not of the task is no concern of this test.
	other, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.ListenUnix("unixpacket", &net.UnixAddr{Name: filepath.Join(sockets, "probe"), Net: "unixpacket"})
	if err != nil {
		t.Fatal(err)
	}
	if n := recordSockets(t, sockets, f.dir); n != 1 {
		t.Fatalf("the sockets of records below the Linker's directories are %d, want the probe", n)
	}
	ln.Close()
	t.Cleanup(func() {
		unix.Close(other[0])
		unix.Close(other[1])
	})
	task := spawnIn(t, root, `{"realm":"svc","image":"img"}`)
	check := func(when string) {
		t.Helper()
		if in.Calls != "" || in.CallsLinker != "" {
			t.Errorf("%s: the start names the sockets %q and %q", when, in.Calls, in.CallsLinker)
		}
		if left, err := os.ReadDir(filepath.Join(sockets, callsDir)); len(left) != 0 || err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: the directory of the control sockets holds %v, %v", when, left, err)
		}
		if _, err := os.Stat(filepath.Join(f.dir, task, callName)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: the task has a directory of sockets: %v", when, err)
		}
		if n := recordSockets(t, sockets, f.dir); n != 0 {
			t.Errorf("%s: the task has %d sockets of records", when, n)
		}
	}
	check("at the start")
	f.restart(t, nil)
	check("after a restart")
}

// recordSockets counts the unix sockets of records, SOCK_SEQPACKET, with a
// path below one of dirs, which are the Linker's own: a control socket is one,
// and each accepted end of a control connection. The seat lets no one read its
// descriptors.
func recordSockets(t *testing.T, dirs ...string) (n int) {
	t.Helper()
	data, err := os.ReadFile("/proc/net/unix")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) == 8 && f[4] == "0005" && slices.ContainsFunc(dirs, func(dir string) bool { return strings.HasPrefix(f[7], dir+"/") }) {
			n++
		}
	}
	return n
}

// A Linker can start while a tether has not yet bound its control socket. It
// listens for the tether before it connects, and the tether connects again.
func TestALinkerThatStartsBeforeATetherDoesTakesItThroughTheTether(t *testing.T) {
	bin := theTether(t)
	sockets := shortDir(t)
	f := &serveFixture{fr: newFakeRunner(), log: &lockedBuffer{}}
	f.more = func(c *Config) { c.Calls, c.SocketDir = true, sockets }
	f.l, f.dir = newTestLinker(t, f.fr, f.config)
	var in runner.StartInput
	f.fr.mu.Lock()
	f.fr.onStart = func(got runner.StartInput) error { in = got; return nil }
	f.fr.mu.Unlock()
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"svc","bind":{"/`+serviceA+`":"/`+serviceA+`"}}`)
	task := spawnIn(t, root, `{"realm":"svc","image":"img"}`)
	f.restart(t, nil)
	time.Sleep(200 * time.Millisecond)
	dir := filepath.Join(f.dir, task, callName)
	if err := startTether(t, bin, in, dir); err != nil {
		t.Fatal(err)
	}
	got := mustCall(t, socketCaller(filepath.Join(dir, serviceA+".sock")), "POST", "/Echo", `{"a":1}`)
	if got.status != http.StatusOK {
		t.Errorf("the name's socket answers %d %s", got.status, got.body)
	}
}

// A control connection that ends while both sides live has a successor. An open
// connection goes on and has one record, and a new one is served within a
// second.
func TestAControlConnectionThatEndsHasASuccessorThroughTheTether(t *testing.T) {
	x := newCallsFixture(t, nil)
	socket := x.socket(t, "model")
	_, body := ask(t, socket, "/Messages")
	x.waitRecords(t, 1)
	cutControl(t, x.l, x.task)
	began := time.Now()
	_, second := ask(t, socket, "/Messages")
	if waited := time.Since(began); waited > 1500*time.Millisecond {
		t.Errorf("a new connection waited %v after the control connection ended", waited)
	}
	x.waitRecords(t, 2)
	if n, kept := copiesOf(x.l, x.task), len(x.kept(t)); n != 2 || kept != 2 {
		t.Errorf("the Linker holds %d copies and %d records of 2 open connections", n, kept)
	}
	close(x.rest)
	for _, r := range []*bufio.Reader{body, second} {
		if rest, err := io.ReadAll(r); err != nil || !strings.HasSuffix(string(rest), "data: {\"type\":\"message_stop\"}\n\n") {
			t.Errorf("a stream ends with %q, %v", rest, err)
		}
	}
	eventually(t, "two ends of connections", func() bool { return x.ended() == 2 })
	x.mu.Lock()
	records := x.records
	x.mu.Unlock()
	if records != 2 {
		t.Errorf("the telemetry service holds %d records of 2 connections", records)
	}
}

// The Linker connects again once for each end, and no more often than once in a
// second.
func TestTheLinkerConnectsAgainNoMoreThanOnceASecondThroughTheTether(t *testing.T) {
	sockets := shortDir(t)
	f := &serveFixture{fr: newFakeRunner(), log: &lockedBuffer{}}
	f.more = func(c *Config) { c.Calls, c.SocketDir = true, sockets }
	f.l, f.dir = newTestLinker(t, f.fr, f.config)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"svc"}`)
	task := spawnIn(t, root, `{"realm":"svc","image":"img"}`)
	ln, err := net.ListenUnix("unixpacket", &net.UnixAddr{Name: f.l.controlPath(task), Net: "unixpacket"})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	f.restart(t, nil)
	accept := func(wait time.Duration) bool {
		ln.SetDeadline(time.Now().Add(wait))
		conn, err := ln.Accept()
		if err != nil {
			return false
		}
		conn.Close()
		return true
	}
	if !accept(5 * time.Second) {
		t.Fatal("the Linker did not connect")
	}
	last := time.Now()
	for range 2 {
		if !accept(5 * time.Second) {
			t.Fatal("the Linker did not connect again")
		}
		if waited := time.Since(last); waited < 900*time.Millisecond {
			t.Errorf("the Linker connected again after %v", waited)
		}
		last = time.Now()
	}
}

// The record of an open connection outlives a restart of the Linker, which
// states its end.
func TestARestartedLinkerEndsTheRecordOfAConnectionThroughTheTether(t *testing.T) {
	x := newCallsFixture(t, nil)
	_, body := ask(t, x.socket(t, "model"), "/Messages")
	x.waitRecords(t, 1)
	x.restart(t, nil)
	eventually(t, "the copy of the connection", func() bool { return copiesOf(x.l, x.task) == 1 })
	if x.ended() != 0 || len(x.kept(t)) != 1 {
		t.Errorf("with the connection open, %d have ended and %d records are kept", x.ended(), len(x.kept(t)))
	}
	close(x.rest)
	io.ReadAll(body)
	eventually(t, "the end of the connection", func() bool { return x.ended() == 1 && len(x.kept(t)) == 0 })
}

// A connection that ended while no Linker ran has no copy at the next: its
// record ends when the tether has given each copy.
func TestARestartedLinkerEndsTheRecordWithNoCopyThroughTheTether(t *testing.T) {
	x := newCallsFixture(t, nil)
	_, body := ask(t, x.socket(t, "model"), "/Messages")
	x.waitRecords(t, 1)
	if err := x.l.Close(); err != nil {
		t.Fatal(err)
	}
	close(x.rest)
	if _, err := io.ReadAll(body); err != nil {
		t.Fatal(err)
	}
	// The tether learns of both ends and lets the connection go.
	time.Sleep(200 * time.Millisecond)
	x.l = relink(t, x.fr, x.l, x.config)
	eventually(t, "the end of the connection", func() bool { return x.ended() == 1 && len(x.kept(t)) == 0 })
}

// A copy is matched by the cookie and by the peer's name: a record of another
// peer has no copy.
func TestARecordOfAnotherPeerHasNoCopyThroughTheTether(t *testing.T) {
	x := newCallsFixture(t, nil)
	_, body := ask(t, x.socket(t, "model"), "/Messages")
	x.waitRecords(t, 1)
	if err := x.l.Close(); err != nil {
		t.Fatal(err)
	}
	records := x.kept(t)
	if len(records) != 1 {
		t.Fatalf("the Linker keeps %v", records)
	}
	records[0]["peer"] = "/another"
	data, err := json.Marshal(records)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(x.l.controls, x.task+".conns"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	x.l = relink(t, x.fr, x.l, x.config)
	eventually(t, "the end of the record", func() bool { return x.ended() == 1 })
	close(x.rest)
	if _, err := io.ReadAll(body); err != nil {
		t.Fatal(err)
	}
}

// A task whose record says at a restore that it ended has no open connection:
// each record ends.
func TestARestoreOfAnEndedTaskEndsItsRecordsThroughTheTether(t *testing.T) {
	x := newCallsFixture(t, nil)
	ask(t, x.socket(t, "model"), "/Messages")
	x.waitRecords(t, 1)
	x.restart(t, map[string]map[string]any{x.task: {"ended": true}})
	eventually(t, "the end of the connection", func() bool { return x.ended() == 1 })
	if _, err := os.Stat(filepath.Join(x.l.controls, x.task+".conns")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the records of the ended task stay: %v", err)
	}
}

// A server can bind its socket before the Runner's Start of its task returns. A
// connection to it has the server's path in its record all the same.
func TestAServerWhoseStartHasNotReturnedTakesAConnectionThroughTheTether(t *testing.T) {
	x := newCallsFixture(t, nil)
	// The start of the next task waits, and no tether starts for it.
	started, release := make(chan string, 1), make(chan struct{})
	t.Cleanup(func() { close(release) })
	x.fr.mu.Lock()
	x.fr.onStart = func(in runner.StartInput) error {
		started <- in.ID
		<-release
		return nil
	}
	x.fr.mu.Unlock()
	daemon := callOK(t, rootCaller(x.l), taskSvc+"/NewDaemon", `{"name":"two","realm":"svc","image":"img","args":["run"],"serve":["early"]}`)["id"].(string)
	task := <-started
	socket := filepath.Join(x.dir, task, serveName, "early.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("the daemon %s: %v", daemon, err)
	}
	t.Cleanup(func() { ln.Close() })
	if err := os.Chmod(socket, 0o666); err != nil {
		t.Fatal(err)
	}
	served := make(chan net.Conn, 1)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			r := bufio.NewReader(conn)
			line, err := r.ReadString('\n')
			if !strings.HasPrefix(line, "GET ") {
				served <- conn
				return
			}
			for line != "\r\n" && err == nil {
				line, err = r.ReadString('\n')
			}
			io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 16\r\nConnection: close\r\n\r\n{\"first_line\":1}")
			conn.Close()
		}
	}()
	c := callsOf(x.l, x.task)
	eventually(t, "the name of the daemon", func() bool { return c.c.held.has("early") })
	// The test asks as the tether does.
	if call, below, ok := c.server("early"); !ok {
		t.Fatal("the name leads to no server that reads the first line")
	} else {
		c.handToService(nil, 1, "early", call, below)
	}
	select {
	case conn := <-served:
		conn.Close()
	case <-time.After(5 * time.Second):
		t.Fatal("the server got no connection")
	}
	x.waitRecords(t, 1)
}

// bindSvc changes the realm svc of the task by the members of a Bind.
func (x *callsFixture) bindSvc(t *testing.T, members string) {
	t.Helper()
	callOK(t, rootCaller(x.l), realmSvc+"/Bind", `{"realm":"svc",`+members+`}`)
}

// endsSoon fails unless the far end of conn ends within 3 s.
func endsSoon(t *testing.T, conn net.Conn, what string) {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := io.Copy(io.Discard, conn); err != nil {
		t.Errorf("%s: the connection did not end: %v", what, err)
	}
}

// isGone reports whether no file is at path.
func isGone(path string) bool {
	_, err := os.Lstat(path)
	return errors.Is(err, fs.ErrNotExist)
}

// daemon makes a daemon in svc that serves name, and returns its id.
func (x *callsFixture) daemonOf(t *testing.T, label, name string) string {
	t.Helper()
	return callOK(t, rootCaller(x.l), taskSvc+"/NewDaemon", `{"name":"`+label+`","realm":"svc","image":"img","args":["run"],"serve":["`+name+`"]}`)["id"].(string)
}

// A name that comes while the task runs has its socket, and the tether serves
// it: one that a Bind adds, and one that a daemon serves. A name that goes has
// none, and each connection that the Linker gave for it ends, to a service or
// to the Linker itself.
func TestANameThatComesOrGoesAddsOrTakesItsSocketThroughTheTether(t *testing.T) {
	x := newCallsFixture(t, nil)
	x.socket(t, "model")
	x.bindSvc(t, `"bind":{"/more/name":"/`+serviceA+`"}`)
	more := x.socket(t, "more/name")
	if got := mustCall(t, socketCaller(more), "POST", "/Echo", `{"a":1}`); got.status != http.StatusOK {
		t.Fatalf("the new name's socket answers %d %s", got.status, got.body)
	}
	two := x.daemonOf(t, "two", "moved")
	firstLineStandIn(t, x, two, "moved")
	moved := hold(t, x.socket(t, "moved"), "moved")
	// Nothing serves this one, so the Linker answers for it itself.
	x.daemonOf(t, "three", "relayed")
	relayed, err := net.Dial("unix", x.socket(t, "relayed"))
	if err != nil {
		t.Fatal(err)
	}
	defer relayed.Close()
	io.WriteString(relayed, "GET / HTTP/1.1\r\nHost: sealab\r\n\r\n")
	if _, err := bufio.NewReader(relayed).ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	for _, label := range []string{"two", "three"} {
		callOK(t, rootCaller(x.l), taskSvc+"/RemoveDaemon", `{"daemon":"`+label+`","realm":"svc"}`)
	}
	endsSoon(t, moved, "a service's name that went")
	endsSoon(t, relayed, "a name of the Linker's that went")
	for _, name := range []string{"moved", "relayed"} {
		path := filepath.Join(x.dir, x.task, callName, name+".sock")
		eventually(t, "no socket of "+name, func() bool { return isGone(path) })
	}
	// The others stay.
	if got := mustCall(t, socketCaller(more), "POST", "/Echo", `{"a":1}`); got.status != http.StatusOK {
		t.Errorf("the name that stays answers %d %s", got.status, got.body)
	}
}

// firstLineStandIn serves name of the daemon in place of its service: it describes
// itself as one that reads the first line, and it holds each connection after
// the line.
func firstLineStandIn(t *testing.T, x *callsFixture, daemon, name string) {
	t.Helper()
	describingStandIn(t, x, daemon, name, `{"first_line":1}`)
}

// describingStandIn is a firstLineStandIn that describes itself as answer.
func describingStandIn(t *testing.T, x *callsFixture, daemon, name, answer string) {
	t.Helper()
	socket := filepath.Join(x.serveDir(t, daemon), name+".sock")
	os.Remove(socket)
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	if err := os.Chmod(socket, 0o666); err != nil {
		t.Fatal(err)
	}
	go func() {
		var held []net.Conn
		defer func() {
			for _, c := range held {
				c.Close()
			}
		}()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			held = append(held, conn)
			go func() {
				r := bufio.NewReader(conn)
				line, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if !strings.HasPrefix(line, "GET ") {
					io.WriteString(conn, name+"\n")
					return
				}
				for line != "\r\n" && err == nil {
					line, err = r.ReadString('\n')
				}
				fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(answer), answer)
				conn.Close()
			}()
		}
	}()
}

// hold opens a connection on socket and reads the word of the server that it
// reaches.
func hold(t *testing.T, socket, server string) net.Conn {
	t.Helper()
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	word := make([]byte, len(server)+1)
	if _, err := io.ReadFull(conn, word); err != nil || string(word) != server+"\n" {
		t.Fatalf("the connection gives %q, %v, want %q", word, err, server)
	}
	return conn
}

// The Linker cuts each connection that it handed to a service under a name
// that leads elsewhere now, and no other.
func TestANameThatLeadsElsewhereCutsItsConnectionsThroughTheTether(t *testing.T) {
	x := newCallsFixture(t, nil)
	root := rootCaller(x.l)
	other := x.daemonOf(t, "two", "other")
	firstLineStandIn(t, x, x.daemon, "model")
	firstLineStandIn(t, x, other, "other")
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/one":"./svc/model","/two":"./svc/model"}}`)
	x.bindSvc(t, `"bind":{"/alias":"/one","/kept":"/two"}`)
	alias := hold(t, x.socket(t, "alias"), "model")
	kept := hold(t, x.socket(t, "kept"), "model")
	made, err := os.Stat(x.socket(t, "alias"))
	if err != nil {
		t.Fatal(err)
	}
	// The root's name goes, and comes back with another target.
	callOK(t, root, realmSvc+"/Bind", `{"unbind":{"bind":["/one"]}}`)
	endsSoon(t, alias, "a name that leads elsewhere")
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/one":"./svc/other"}}`)
	// The socket of the name is the same, and leads to the new server.
	if now, err := os.Stat(x.socket(t, "alias")); err != nil || !os.SameFile(made, now) {
		t.Errorf("the socket of the name is another file: %v", err)
	}
	hold(t, x.socket(t, "alias"), "other")
	kept.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	if _, err := kept.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("the connection of a name that did not change ends with %v", err)
	}
	eventually(t, "the end of one connection", func() bool { return x.ended() == 1 })
}

// A name that a Bind adds while no control connection is there has its socket
// when the next one is.
func TestABindDuringAReconnectAddsItsSocketAfterThroughTheTether(t *testing.T) {
	x := newCallsFixture(t, nil)
	x.socket(t, "model")
	cutControl(t, x.l, x.task)
	x.bindSvc(t, `"bind":{"/late":"/`+serviceA+`"}`)
	if got := mustCall(t, socketCaller(x.socket(t, "late")), "POST", "/Echo", `{"a":1}`); got.status != http.StatusOK {
		t.Errorf("the new name's socket answers %d %s", got.status, got.body)
	}
}

// A task whose tether has no control socket, as one that a Linker without
// Config.Calls started, has the socket of today alone, also after a change of
// its names. So the first install of the switch starts no task again.
func TestATaskOfATetherWithNoControlSocketKeepsTheSocketOfTodayThroughTheTether(t *testing.T) {
	bin := theTether(t)
	sockets := shortDir(t)
	f := &serveFixture{fr: newFakeRunner(), log: &lockedBuffer{}}
	calls := false
	f.more = func(c *Config) { c.Calls, c.SocketDir = calls, sockets }
	f.l, f.dir = newTestLinker(t, f.fr, f.config)
	f.fr.mu.Lock()
	f.fr.onStart = func(in runner.StartInput) error {
		return startTether(t, bin, in, filepath.Join(f.dir, in.ID, callName))
	}
	f.fr.mu.Unlock()
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"svc","bind":{"/`+serviceA+`":"/`+serviceA+`"}}`)
	task := spawnIn(t, root, `{"realm":"svc","image":"img"}`)
	calls = true
	f.restart(t, nil)
	callOK(t, rootCaller(f.l), realmSvc+"/Bind", `{"realm":"svc","bind":{"/later":"/`+serviceA+`"}}`)
	// The change has its turn.
	time.Sleep(200 * time.Millisecond)
	if names := socketNames(filepath.Join(f.dir, task, callName)); len(names) != 0 {
		t.Errorf("the task has the sockets %v", names)
	}
	if log := f.log.String(); strings.Contains(log, "the socket of a name cannot be made") {
		t.Errorf("the Linker tried to make a socket for the task:\n%.2000s", log)
	}
	got := mustCall(t, socketCaller(socketOf(f.dir, task)), "POST", "/"+serviceA+"/Echo", `{"a":1}`)
	if got.status != http.StatusOK {
		t.Errorf("the socket of today answers %d %s", got.status, got.body)
	}
}

// A Linker without Config.Calls removes the sockets that an earlier Linker
// gave a running task, so the command and sealab.py call by sealab.sock at
// once. Its control sockets go too, so a later Linker with calls gives that
// task no socket.
func TestWithTheSwitchOffTheNextCallOfARunningTaskGoesByTheRelayThroughTheTether(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is missing")
	}
	bin := filepath.Join(t.TempDir(), "sealab")
	if out, err := exec.Command("go", "build", "-buildvcs=false", "-o", bin, "../../cmd/sealab").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	x := newCallsFixture(t, nil)
	x.socket(t, serviceA)
	controls := x.l.controls
	off := func(c *Config) {
		x.config(c)
		c.Calls = false
	}
	if err := x.l.Close(); err != nil {
		t.Fatal(err)
	}
	x.l = relink(t, x.fr, x.l, off)
	socket := socketOf(x.dir, x.task)
	for what, argv := range map[string][]string{
		"sealab service call": {bin, "service", "call", serviceA + "/Call", `{"a":1}`},
		"sealab.py":           {py, "-c", "import sys; sys.path.insert(0, sys.argv[1]); import sealab; print(sealab.call(sys.argv[2], 'Call', {'a': 1}))", "../../images/sealab", serviceA},
	} {
		// A call to a tether with no Linker ends after 10 s.
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		cmd.Env = append(os.Environ(), "SEALAB_SOCKET="+socket)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s: %v\n%s", what, err, out)
		}
		cancel()
	}
	if names := socketNames(filepath.Join(x.dir, x.task, callName)); len(names) != 0 {
		t.Errorf("the task has the sockets %v", names)
	}
	if !isGone(controls) {
		t.Errorf("the directory of the control sockets %s is there", controls)
	}
	if err := x.l.Close(); err != nil {
		t.Fatal(err)
	}
	x.l = relink(t, x.fr, x.l, x.config)
	// The calls of the task have their turn.
	time.Sleep(200 * time.Millisecond)
	if names := socketNames(filepath.Join(x.dir, x.task, callName)); len(names) != 0 {
		t.Errorf("a Linker with calls again gives the task the sockets %v", names)
	}
	if got := mustCall(t, socketCaller(socket), "POST", "/"+serviceA+"/Echo", `{"a":1}`); got.status != http.StatusOK {
		t.Errorf("the socket of today answers %d %s", got.status, got.body)
	}
}

// A task whose record the Linker holds runs on, and its tether listens. A
// Linker without Config.Calls removes its sockets too.
func TestWithTheSwitchOffAHeldTaskLosesItsSocketsThroughTheTether(t *testing.T) {
	f := newStandInFixture(t)
	_, tether := newStandInTether(t, f, "svc")
	tether.start(t)
	_, held := newStandInTether(t, f, "svc")
	held.start(t)
	tasks, err := filepath.Glob(filepath.Join(f.dir, "*", callName))
	if err != nil || len(tasks) != 2 {
		t.Fatalf("the directories of sockets: %v, %v", tasks, err)
	}
	for _, dir := range tasks {
		if len(socketNames(dir)) == 0 {
			t.Fatalf("no socket in %s", dir)
		}
	}
	if err := f.l.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recordFile(f.l, filepath.Base(filepath.Dir(tasks[0]))), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.l = relink(t, f.fr, f.l, func(c *Config) {
		f.config(c)
		c.Calls = false
	})
	for _, dir := range tasks {
		if names := socketNames(dir); len(names) != 0 {
			t.Errorf("%s has the sockets %v", dir, names)
		}
	}
}

// A name that a daemon or a task serves joins its realm when its record is
// restored. So a Linker speaks with no tether before it has restored each
// record: a copy that came earlier could be of a name that leads nowhere yet.
func TestALinkerSpeaksWithNoTetherBeforeEachRecordIsRestoredThroughTheTether(t *testing.T) {
	x := newCallsFixture(t, nil)
	x.socket(t, "model")
	if err := x.l.Close(); err != nil {
		t.Fatal(err)
	}
	restored := 0
	x.l = relink(t, x.fr, x.l, func(c *Config) {
		x.config(c)
		c.restored = func(l *Linker, id string) {
			restored++
			l.mu.Lock()
			defer l.mu.Unlock()
			if task := l.realms[x.task]; task != nil && task.calls != nil {
				t.Errorf("the calls of the task are served while %s is restored", id)
			}
		}
	})
	if restored < 3 {
		t.Errorf("the restore restored %d records", restored)
	}
	eventually(t, "the calls of the task after the restore", func() bool { return callsOf(x.l, x.task) != nil })
}

// A Linker that starts again tells each tether the names that the realm holds
// now: a name that came has its socket, and a name that went has none.
func TestARestartedLinkerFollowsTheNamesThatChangedThroughTheTether(t *testing.T) {
	x := newCallsFixture(t, map[string]string{"/drop": "/" + serviceA})
	x.socket(t, "drop")
	id := svcID(t, x)
	if err := x.l.Close(); err != nil {
		t.Fatal(err)
	}
	rec := readRecordMap(t, x.l, id)
	bound := rec["services"].(map[string]any)
	bound["late"] = bound["drop"]
	delete(bound, "drop")
	writeRecordMap(t, x.l, id, rec)
	x.l = relink(t, x.fr, x.l, x.config)
	dir := filepath.Join(x.dir, x.task, callName)
	eventually(t, "the socket of the name that came", func() bool { return !isGone(filepath.Join(dir, "late.sock")) })
	eventually(t, "no socket of the name that went", func() bool { return isGone(filepath.Join(dir, "drop.sock")) })
	if got := mustCall(t, socketCaller(filepath.Join(dir, "late.sock")), "POST", "/Echo", `{"a":1}`); got.status != http.StatusOK {
		t.Errorf("the new name's socket answers %d %s", got.status, got.body)
	}
}

// A Linker that closes stops its part in each task's calls while it still
// holds the realms: a change of names that it takes then cuts no connection.
func TestALinkerThatClosesCutsNoConnectionThroughTheTether(t *testing.T) {
	x := newCallsFixture(t, nil)
	_, body := ask(t, x.socket(t, "model"), "/Messages")
	x.waitRecords(t, 1)
	c := callsOf(x.l, x.task)
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			default:
				c.change()
			}
		}
	}()
	x.restart(t, nil)
	close(stop)
	<-stopped
	close(x.rest)
	rest, err := io.ReadAll(body)
	if err != nil || !strings.HasSuffix(string(rest), "data: {\"type\":\"message_stop\"}\n\n") {
		t.Errorf("after the restart the stream ends with %q, %v", rest, err)
	}
}

// A task can hold more connections than the line of a control connection, about
// 278 records. Its tether hands each to a Linker that starts again, also when
// the Linker does not read for a time.
func TestATaskWithMoreConnectionsThanTheLineHoldsOutlivesARestartThroughTheTether(t *testing.T) {
	x := newCallsFixture(t, nil, func(c *Config) { c.MaxConnections = 1000 })
	socket, idle := x.socket(t, "model"), x.socket(t, serviceA)
	// The tether gives its copies in the order of the task's connections.
	_, first := ask(t, socket, "/Messages")
	for range 400 {
		var conn net.Conn
		// The queue of the socket can be full for a moment.
		eventually(t, "a connection", func() bool {
			var err error
			conn, err = net.Dial("unix", idle)
			return err == nil
		})
		t.Cleanup(func() { conn.Close() })
	}
	_, last := ask(t, socket, "/Messages")
	x.waitRecords(t, 2)
	// The next Linker waits at the first copy of a connection to a service,
	// which it counts, while the tether gives the rest.
	var once sync.Once
	if err := x.l.Close(); err != nil {
		t.Fatal(err)
	}
	x.l = relink(t, x.fr, x.l, func(c *Config) {
		x.config(c)
		c.restored = func(l *Linker, _ string) {
			once.Do(func() {
				l.serveCalls.mu.Lock()
				time.AfterFunc(time.Second, l.serveCalls.mu.Unlock)
			})
		}
	})
	eventually(t, "the copies of the two connections", func() bool { return copiesOf(x.l, x.task) == 2 })
	close(x.rest)
	for _, r := range []*bufio.Reader{first, last} {
		if rest, err := io.ReadAll(r); err != nil || !strings.HasSuffix(string(rest), "data: {\"type\":\"message_stop\"}\n\n") {
			t.Errorf("after the restart a stream ends with %q, %v", rest, err)
		}
	}
	if got := mustCall(t, socketCaller(idle), "POST", "/Echo", `{"a":1}`); got.status != http.StatusOK {
		t.Errorf("a new connection answers %d %s", got.status, got.body)
	}
	if n := strings.Count(x.log.String(), "the connection to a tether ended"); n != 0 {
		t.Errorf("the connection to the tether ended %d times", n)
	}
}

// A Linker that finds a tether of another version removes the socket files of
// the task, and the tether closes its listening ends. The task then calls each
// name by sealab.sock.
func TestALinkerOfAnotherVersionLeavesATaskItsRealmSocketThroughTheTether(t *testing.T) {
	x := newCallsFixture(t, nil)
	socket := x.socket(t, "model")
	// A second name of the file of the socket, which no Linker removes: it
	// answers a connect while the tether listens.
	link := filepath.Join(shortDir(t), "model.sock")
	if err := os.Link(socket, link); err != nil {
		t.Fatal(err)
	}
	old := x.more
	x.more = func(c *Config) {
		old(c)
		c.version = callsVersion + 1
	}
	x.restart(t, nil)
	eventually(t, "no socket of the name", func() bool { return isGone(socket) })
	eventually(t, "the tether's listening end to close", func() bool {
		conn, err := net.Dial("unix", link)
		if err == nil {
			conn.Close()
		}
		return errors.Is(err, unix.ECONNREFUSED)
	})
	_, body := ask(t, socketOf(x.dir, x.task), "/model/Messages")
	close(x.rest)
	if _, err := io.ReadAll(body); err != nil {
		t.Fatal(err)
	}
}

// The Linker hands a connection only to a server whose description states the
// member first_line, spelled so, as the number 1.
func TestOnlyFirstLineAsTheNumberOneTakesAConnection(t *testing.T) {
	x := newCallsFixture(t, nil)
	c := callsOf(x.l, x.task)
	for i, answer := range []string{`{"first_line":1}`, `{"First_Line":1}`, `{"first_line":"1"}`, `{"first_line":1.0}`, `{"first_line":2}`, `{}`} {
		name := fmt.Sprintf("s%d", i)
		describingStandIn(t, x, x.daemonOf(t, name, name), name, answer)
		eventually(t, "the name "+name, func() bool { return c.c.held.has(name) })
		if _, _, ok := c.server(name); ok != (i == 0) {
			t.Errorf("a server that describes itself as %s takes a connection: %v", answer, ok)
		}
	}
}

// A server can be the socket of another realm. It passes on the description of a
// service there, first_line included, and its Linker reads HTTP and no first
// line. So a call by the socket of the name is relayed.
func TestACallThroughTheSocketOfAnotherRealmIsRelayedThroughTheTether(t *testing.T) {
	x := newCallsFixture(t, nil)
	root := rootCaller(x.l)
	newNamed(t, root, `{"name":"far","bind":{"/near":"./svc/model"}}`)
	far := socketOf(x.dir, spawnIn(t, root, `{"realm":"far","image":"img"}`))
	socket := filepath.Join(x.serveDir(t, x.daemonOf(t, "two", "near")), "near.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	if err := os.Chmod(socket, 0o666); err != nil {
		t.Fatal(err)
	}
	// The server copies the bytes of each connection, as a bridge does.
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				to, err := net.Dial("unix", far)
				if err != nil {
					return
				}
				defer to.Close()
				go io.Copy(to, conn)
				io.Copy(conn, to)
			}()
		}
	}()
	// The description that the server passes on says first_line.
	described := mustCall(t, socketCaller(far), "GET", "/near", "")
	if !strings.Contains(string(described.body), `"first_line":1`) {
		t.Fatalf("the far realm describes near as %d %s", described.status, described.body)
	}
	_, body := ask(t, x.socket(t, "near"), "/Messages")
	close(x.rest)
	if _, err := io.ReadAll(body); err != nil {
		t.Fatal(err)
	}
}
