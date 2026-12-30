package cli

// The tests of the command line of one Linker that works on a second one,
// through a server in the middle.

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// link is the server in the middle. It takes each delivery of its socket, asks
// the far socket for the rest of the name, and copies the bytes of the two
// connections both ways, as a bridge does.
type link struct {
	mu    sync.Mutex
	ln    *net.UnixListener
	conns []net.Conn
	gone  bool
}

func (l *link) serve(far string) {
	for {
		d, err := l.ln.AcceptUnix()
		if err != nil {
			return
		}
		go l.take(d, far)
	}
}

// keep holds conn until the cut, and closes it when the cut has been.
func (l *link) keep(conn net.Conn) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.gone {
		conn.Close()
		return
	}
	l.conns = append(l.conns, conn)
}

// take passes the connection of the delivery d on to the far socket.
func (l *link) take(d *net.UnixConn, far string) {
	defer d.Close()
	in, record, err := readConnect(d)
	if err != nil {
		return
	}
	l.keep(in)
	out, err := net.Dial("unix", far)
	if err != nil {
		in.Close()
		return
	}
	l.keep(out)
	fmt.Fprintf(out, "GET %s HTTP/1.1\r\nHost: sealab\r\nConnection: Upgrade\r\nUpgrade: sealab-connect/1\r\nTraceparent: %s\r\n\r\n", "/"+record.name+record.rest, record.trace)
	// Each direction ends on its own, as the two halves of a socket do. What
	// the client sends goes before the answer: the start of a task is such.
	copyHalf := func(to net.Conn, from io.Reader) {
		io.Copy(to, from)
		to.(*net.UnixConn).CloseWrite()
	}
	go copyHalf(out, io.MultiReader(bytes.NewReader(record.early), in))
	br := bufio.NewReader(out)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		in.Close()
		return
	}
	str := func(b []byte, v string) []byte {
		return append(binary.BigEndian.AppendUint16(b, uint16(len(v))), v...)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		var e service.Error
		json.NewDecoder(resp.Body).Decode(&e)
		d.Write(str(str([]byte{3}, e.Code), e.Message))
		in.Close()
		return
	}
	wire := map[string]byte{"h2c": 1, "http/1.1": 2, "frames": 3}[resp.Header.Get("Sealab-Wire")]
	d.Write(str([]byte{2, wire}, resp.Header.Get("Task-Id")))
	if n, err := d.Read(make([]byte, 16)); err != nil || n != 1 {
		in.Close()
		return
	}
	go copyHalf(in, br)
}

// cut takes the server in the middle away.
func (l *link) cut() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.gone = true
	l.ln.Close()
	for _, c := range l.conns {
		c.Close()
	}
}

// peered makes two hosts. The far host has the realm us, which holds its
// /sys/realm and /sys/task under /far, with a task whose socket the link
// reaches. The near host serves the link as far, by the daemon far of the realm
// peers, and has the realm me, which binds its /sys/realm and /sys/task below
// the peer. It returns the two hosts, a task of me, and the link.
func peered(t *testing.T) (near, far *testHost, me string, l *link) {
	t.Helper()
	far, near = newTestHost(t), newTestHost(t)
	far.runner.plan["localhost/echo:dev"] = memPlan{out: "from far\n", err: "to the log\n", exit: exitCode(7), echo: true}
	far.runner.plan["localhost/stays:dev"] = memPlan{out: "here\n", echo: true}
	far.must(t, "realm", "bind", "--image", "echo=localhost/echo:dev", "--image", "stays=localhost/stays:dev")
	far.must(t, "realm", "new", "us", "--bind", "/far/sys/realm=/sys/realm", "--bind", "/far/sys/task=/sys/task",
		"--bind", "/sys/service", "--image", "runs", "--image", "echo", "--image", "stays", "--memory", "1G", "--processes", "100")
	far.must(t, "realm", "new", "other", "--image", "echo")
	socket := filepath.Join(far.realms, far.task(t, "us"), "sealab.sock")

	near.must(t, "realm", "new", "peers", "--image", "runs")
	out := near.must(t, "daemon", "new", "far", "--realm", "peers", "--serve", "far", "runs")
	daemon := regexp.MustCompile(`id      ([a-z0-9]{8})`).FindStringSubmatch(out)
	if daemon == nil {
		t.Fatalf("daemon new gives no id:\n%s", out)
	}
	task := near.runner.started(t, daemon[1])
	near.eventually(t, `state   running`, "daemon", "show", "far", "--realm", "peers")
	path := filepath.Join(near.realms, task, "serve", "far.sock")
	ln, err := net.ListenUnix("unixpacket", &net.UnixAddr{Name: path, Net: "unixpacket"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o666); err != nil {
		t.Fatal(err)
	}
	l = &link{ln: ln}
	go l.serve(socket)
	t.Cleanup(l.cut)
	near.must(t, "realm", "bind", "--bind", "/peers=./peers")
	near.must(t, "realm", "new", "me", "--bind", "/sys/service", "--bind", "/sys/realm=/peers/far/sys/realm", "--bind", "/sys/task=/peers/far/sys/task", "--image", "runs")
	return near, far, near.task(t, "me"), l
}

// A realm that binds /sys/realm and /sys/task below a peer works with the far
// Linker by the plain command line, within the realm that the far host gave.
func TestTheCommandLineWorksThroughAServer(t *testing.T) {
	near, far, me, _ := peered(t)
	must := func(args ...string) string {
		t.Helper()
		code, out, errb := near.in(me, args...)
		if code != 0 {
			t.Fatalf("sealab %s: exit %d\nstdout: %s\nstderr: %s", quoteArgs(args), code, out, errb)
		}
		return out
	}
	must("realm", "new", "sub", "--bind", "/sys/service", "--image", "echo", "--image", "stays", "--bind", "/sys/task=/far/sys/task")
	// The far host's --json says what the far realm gave.
	wantContains := func(what, out string, parts ...string) {
		t.Helper()
		for _, part := range parts {
			if !strings.Contains(out, part) {
				t.Errorf("%s lacks %s:\n%s", what, part, out)
			}
		}
	}
	// A source below a peer is no name of GET /, and the name that leads there
	// is not marked as one that does not answer.
	wantAbsent(t, "realm show sub", must("realm", "show", "sub"), "does not answer")
	wantContains("realm show sub --json", must("realm", "show", "sub", "--json"), `"name":"sub"`, `"name":"/sys/task"`, `"to":"/far/sys/task"`)
	code, out, errb := runInAt(filepath.Join(near.realms, me, "sealab.sock"), "ping\n", "task", "run", "-i", "--realm", "sub", "echo")
	if code != 7 || out != "from far\nping\n" || !strings.Contains(errb, "to the log\n") || !strings.Contains(errb, "exit 7") {
		t.Fatalf("task run: exit %d, stdout %q, stderr %q", code, out, errb)
	}

	// A realm outside the one that the far host gave is not there.
	for _, args := range [][]string{{"realm", "show", "other"}, {"task", "run", "--realm", "other", "echo"}, {"task", "list", "--realm", "other"}} {
		code, out, errb := near.in(me, args...)
		if code != 1 || !strings.Contains(errb, "not_found: realm other not found") {
			t.Errorf("sealab %s: exit %d\nstdout: %s\nstderr: %s", quoteArgs(args), code, out, errb)
		}
	}
	id := strings.TrimSpace(must("task", "run", "--detach", "--realm", "sub", "--label", "stay", "stays"))
	wantLines(t, "task list", must("task", "list", "--realm", "sub"), `.*stay +sub +.*running.*`)
	// The limits of the realm that the far host gave bind the task.
	code, out, errb = runInAt(filepath.Join(far.realms, id, "sealab.sock"), "", "realm", "show")
	if code != 0 {
		t.Errorf("realm show in the far task: exit %d\n%s", code, errb)
	}
	wantLines(t, "realm show in the far task", out, `limits  memory 1G, processes 100, cpus -, live -`)
	if out := must("task", "output", "--realm", "sub", id); out != "here\n" {
		t.Errorf("task output gives %q", out)
	}
	must("task", "stop", "--realm", "sub", id)
	if code, out, errb := near.in(me, "task", "wait", "--realm", "sub", id); !strings.Contains(out+errb, "stopped") {
		t.Errorf("task wait: exit %d\n%s%s", code, out, errb)
	}
}

// An attached task and its caller end when the server in the middle goes away.
func TestAnAttachedTaskEndsWhenTheServerInTheMiddleGoes(t *testing.T) {
	near, far, me, l := peered(t)
	if code, out, errb := near.in(me, "realm", "new", "sub", "--image", "stays"); code != 0 {
		t.Fatalf("realm new: exit %d\n%s%s", code, out, errb)
	}
	in, stdin := io.Pipe()
	defer stdin.Close()
	f := &followRun{done: make(chan int, 1)}
	go func() {
		f.done <- Run([]string{"task", "run", "-i", "--realm", "sub", "stays"}, in, &f.out, &f.errb, at(filepath.Join(near.realms, me, "sealab.sock")))
	}()
	waitUntilCLI(t, func() bool { return f.out.String() == "here\n" })
	io.WriteString(stdin, "ping\n")
	waitUntilCLI(t, func() bool { return f.out.String() == "here\nping\n" })
	l.cut()
	select {
	case code := <-f.done:
		if code == 0 || !strings.Contains(f.errb.String(), "sealab:") {
			t.Errorf("task run: exit %d, stderr %q", code, f.errb.String())
		}
		t.Logf("task run: exit %d, stderr %q", code, f.errb.String())
	// The command asks Show for startGrace, and no call reaches the far host.
	case <-time.After(startGrace + 10*time.Second):
		t.Fatal("task run did not end")
	}
	far.eventually(t, `.*us/sub .*stopped.*`, "task", "list", "--realm", "us/sub")
}

// An attached task and its caller end when the task ends, with the task's exit
// status, while the caller's standard input stays open.
func TestAnAttachedTaskThroughAServerEndsWithItsTask(t *testing.T) {
	near, far, me, _ := peered(t)
	far.runner.mu.Lock()
	far.runner.plan["localhost/stays:dev"] = memPlan{out: "here\n", drain: true}
	far.runner.mu.Unlock()
	if code, out, errb := near.in(me, "realm", "new", "sub", "--image", "stays"); code != 0 {
		t.Fatalf("realm new: exit %d\n%s%s", code, out, errb)
	}
	in, stdin := io.Pipe()
	defer stdin.Close()
	f := &followRun{done: make(chan int, 1)}
	go func() {
		f.done <- Run([]string{"task", "run", "-i", "--realm", "sub", "--label", "ends", "stays"}, in, &f.out, &f.errb, at(filepath.Join(near.realms, me, "sealab.sock")))
	}()
	waitUntilCLI(t, func() bool { return f.out.String() == "here\n" })
	io.WriteString(stdin, "ping\n")
	far.runner.mu.Lock()
	for _, task := range far.runner.tasks {
		if task.task.Label != nil && *task.task.Label == "ends" {
			far.runner.endLocked(task, 7, "self")
		}
	}
	far.runner.mu.Unlock()
	select {
	case code := <-f.done:
		if code != 7 || f.out.String() != "here\n" || !strings.Contains(f.errb.String(), "exit 7") {
			t.Errorf("task run: exit %d, stdout %q, stderr %q", code, f.out.String(), f.errb.String())
		}
	case <-time.After(20 * time.Second):
		t.Fatal("task run did not end")
	}
}

// Two hosts with a server in between see each other's version: the far host
// lends /sys/version, and a task of the near host reads it under another path.
func TestAHostReadsTheVersionOfAnotherThroughAServer(t *testing.T) {
	near, far, _, _ := peered(t)
	near.runner.commit, far.runner.commit = "nearc", "farc"
	far.must(t, "realm", "bind", "us", "--bind", "/far/sys/version=/sys/version")
	near.must(t, "realm", "new", "v", "--bind", "/nix=/peers/far/sys/version", "--image", "runs")
	code, out, errb := near.in(near.task(t, "v"), "service", "call", "/nix/Get")
	if code != 0 || !strings.Contains(out, `"farc"`) || strings.Contains(out, "nearc") {
		t.Errorf("Get of the far host: exit %d\nstdout: %s\nstderr: %s", code, out, errb)
	}
}

// A path below a peer that the peer does not give is the peer's to refuse. The
// refusal names the name of the caller that leads to the peer, and no other
// name of the caller's realm: those are not what the path lacks.
func TestANameThatAPeerRefusesIsNotANameThatTheHostLacks(t *testing.T) {
	near, _, _, _ := peered(t)
	for _, args := range [][]string{
		{"service", "call", "/peers/far/nothing/Get"},
		{"service", "call", "/peers/far/nothing/deeper/Get"},
	} {
		code, out, errb := near.sealab(args...)
		t.Logf("sealab %s: %s", quoteArgs(args), errb)
		if code != 1 || out != "" || !strings.HasPrefix(errb, "sealab: not_found: ") {
			t.Errorf("sealab %s: exit %d, stdout %q, stderr %q", quoteArgs(args), code, out, errb)
		}
		if strings.Contains(errb, "the host holds no service") || strings.Contains(errb, "/sys/") || strings.Contains(errb, "it holds") {
			t.Errorf("sealab %s names what the host holds: %s", quoteArgs(args), errb)
		}
		if !strings.Contains(errb, "/peers/far") || !strings.Contains(errb, "refuses") {
			t.Errorf("sealab %s does not say that the server of /peers/far refuses: %s", quoteArgs(args), errb)
		}
	}
}
