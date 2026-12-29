package linker

import (
	"context"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/http2"
)

// rateEvery is the time of one call in a test of the bound on calls.
const rateEvery = time.Second

// rateLinker returns a Linker whose buckets hold burst calls and gain one
// each rateEvery of a clock that the test moves.
func rateLinker(t *testing.T, burst int) (l *Linker, dir string, clk *fakeClock) {
	t.Helper()
	clk = newFakeClock()
	l, dir = newTestLinker(t, newFakeRunner(), func(c *Config) {
		c.clock, c.callBurst, c.callEvery = clk, burst, rateEvery
	})
	return l, dir, clk
}

// callOn makes one request on socket in the background, and returns the channel
// of its answer. The request is no ask: the Linker counts it as it counts an ask,
// and refuses it. A call with no answer in time gives the status 0.
func callOn(socket, method, path, body string) <-chan answer {
	done := make(chan answer, 1)
	go func() {
		client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
			DisableKeepAlives: true,
			DialContext:       func(context.Context, string, string) (net.Conn, error) { return net.Dial("unix", socket) },
		}}
		var a answer
		if req, err := http.NewRequest(method, "http://sealab"+path, strings.NewReader(body)); err == nil {
			if resp, err := client.Do(req); err == nil {
				b, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				a = answer{resp.StatusCode, b, resp.Header}
			}
		}
		done <- a
	}()
	return done
}

// wantPasses fails the test when a call on socket waits for a turn.
func wantPasses(t *testing.T, clk *fakeClock, socket, method, path, body string) {
	t.Helper()
	before := clk.waiting()
	done := callOn(socket, method, path, body)
	var a answer
	waitFor(t, func() bool {
		select {
		case a = <-done:
			return true
		default:
		}
		if clk.waiting() > before {
			t.Fatalf("%s %s waits for a turn", method, path)
		}
		return false
	})
	if a.status == 0 {
		t.Fatalf("%s %s has no answer", method, path)
	}
}

// wantWaits makes a call on socket, fails the test when it does not wait for a
// turn, and returns the channel of its answer.
func wantWaits(t *testing.T, clk *fakeClock, socket string) <-chan answer {
	t.Helper()
	done := callOn(socket, "GET", "/x", "")
	waitFor(t, func() bool {
		select {
		case a := <-done:
			t.Fatalf("a call above the bound does not wait: %d %s", a.status, a.body)
		default:
		}
		return clk.waiting() == 1
	})
	return done
}

func wantAnswered(t *testing.T, done <-chan answer) {
	t.Helper()
	select {
	case a := <-done:
		if a.status == 0 || a.status == http.StatusServiceUnavailable {
			t.Fatalf("the call that waited: %d %s", a.status, a.body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the call that waited has no answer after its turn")
	}
}

func TestACallAboveTheBoundWaitsForTheTimeOfOneCall(t *testing.T) {
	l, dir, clk := rateLinker(t, 3)
	socket := socketOf(dir, startTask(t, rootCaller(l), ""))
	for range 3 {
		wantPasses(t, clk, socket, "GET", "/", "")
	}
	done := wantWaits(t, clk, socket)
	clk.advance(rateEvery - time.Nanosecond)
	if clk.waiting() != 1 || len(done) != 0 {
		t.Fatal("the call passes before the time of one call")
	}
	clk.advance(time.Nanosecond)
	wantAnswered(t, done)
}

func TestABucketLeftAloneFillsToWhatItHoldsAndNoMore(t *testing.T) {
	l, dir, clk := rateLinker(t, 3)
	socket := socketOf(dir, startTask(t, rootCaller(l), ""))
	for range 3 {
		wantPasses(t, clk, socket, "GET", "/", "")
	}
	clk.advance(100 * rateEvery)
	for range 3 {
		wantPasses(t, clk, socket, "GET", "/", "")
	}
	done := wantWaits(t, clk, socket)
	clk.advance(rateEvery)
	wantAnswered(t, done)
}

func TestEveryCallOnATasksSocketTakesATurn(t *testing.T) {
	l, dir, clk := rateLinker(t, 4)
	socket := socketOf(dir, startTask(t, rootCaller(l), `["/`+serviceA+`","/sys/task"]`))
	// An ask takes one, and so does each call on a connection to a name below
	// /sys: List takes two.
	inside := socketCaller(socket)
	mustCall(t, inside, "POST", "/"+serviceA+"/Echo", "{}")
	mustCall(t, inside, "POST", taskSvc+"/List", "{}")
	mustCall(t, inside, "POST", "/no.Such/List", "{}")
	if clk.waiting() != 0 {
		t.Fatal("a call waits for a turn under the bound")
	}
	done := wantWaits(t, clk, socket)
	clk.advance(rateEvery)
	wantAnswered(t, done)
}

func TestTheTasksOfOneRealmShareTheBound(t *testing.T) {
	// share takes the two turns of a bucket on a and b, and wants each of
	// them to wait then.
	share := func(t *testing.T, clk *fakeClock, a, b string) {
		t.Helper()
		wantPasses(t, clk, a, "GET", "/", "")
		wantPasses(t, clk, b, "GET", "/", "")
		for _, socket := range []string{a, b} {
			before := clk.waiting()
			done := callOn(socket, "GET", "/", "")
			waitFor(t, func() bool { return clk.waiting() == before+1 })
			clk.advance(rateEvery)
			wantAnswered(t, done)
		}
	}
	t.Run("two tasks of a realm", func(t *testing.T) {
		l, dir, clk := rateLinker(t, 2)
		root := rootCaller(l)
		newNamed(t, root, `{"name":"a"}`)
		a := spawnIn(t, root, `{"realm":"a","image":"img"}`)
		b := spawnIn(t, root, `{"realm":"a","image":"img"}`)
		share(t, clk, socketOf(dir, a), socketOf(dir, b))
	})
	t.Run("a task and a task that it runs", func(t *testing.T) {
		// The ask for the Spawn and the Spawn take two turns.
		l, dir, clk := rateLinker(t, 4)
		a := startTask(t, rootCaller(l), `["/sys/task"]`)
		out := callOK(t, socketCaller(socketOf(dir, a)), taskSvc+"/Spawn", `{"image":"img"}`)
		share(t, clk, socketOf(dir, a), socketOf(dir, out["id"].(string)))
	})
	t.Run("after a restart of the Linker", func(t *testing.T) {
		fr, clk := newFakeRunner(), newFakeClock()
		dir, state := shortDir(t), filepath.Join(shortDir(t), "state")
		mod := func(c *Config) { c.clock, c.callBurst, c.callEvery = clk, 2, rateEvery }
		l, err := newLinkerAt(t, fr, dir, state, mod)
		if err != nil {
			t.Fatal(err)
		}
		root := rootCaller(l)
		newNamed(t, root, `{"name":"a"}`)
		a := spawnIn(t, root, `{"realm":"a","image":"img"}`)
		b := spawnIn(t, root, `{"realm":"a","image":"img"}`)
		l.Close()
		if _, err := newLinkerAt(t, fr, dir, state, mod); err != nil {
			t.Fatal(err)
		}
		share(t, clk, socketOf(dir, a), socketOf(dir, b))
	})
	t.Run("a task of a daemon and another task", func(t *testing.T) {
		d := newDaemonTest(t, func(c *Config) { c.callBurst, c.callEvery = 2, rateEvery })
		id := d.make("d", "")
		of := d.starts(1)[0]
		d.settleID(id)
		other := spawnIn(t, d.root, `{"realm":"a","image":"img"}`)
		share(t, d.clk, socketOf(d.dir, of), socketOf(d.dir, other))
	})
}

func TestAFullRealmDelaysNoCallOfAnotherRealmNorOfARealmBelowOrAboveIt(t *testing.T) {
	l, dir, clk := rateLinker(t, 1)
	root := rootCaller(l)
	sockets := map[string]string{}
	for _, name := range []string{"a", "a/b", "a/b/c", "x"} {
		newNamed(t, root, `{"name":"`+name+`"}`)
		sockets[name] = socketOf(dir, spawnIn(t, root, `{"realm":"`+name+`","image":"img"}`))
	}
	wantPasses(t, clk, sockets["a/b"], "GET", "/", "")
	done := wantWaits(t, clk, sockets["a/b"])
	for _, name := range []string{"a", "a/b/c", "x"} {
		wantPasses(t, clk, sockets[name], "GET", "/", "")
	}
	clk.advance(rateEvery)
	wantAnswered(t, done)
}

func TestACallOfTheHostDoesNotWait(t *testing.T) {
	l, _, clk := rateLinker(t, 1)
	socket := filepath.Join(shortDir(t), "root.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(l.Root(), nil)
	go srv.Serve(l.Listener(ln))
	t.Cleanup(func() { srv.Close() })
	for range 3 {
		wantPasses(t, clk, socket, "GET", "/", "")
	}
}

func TestACallThatWaitsIsAnOpenCallOfItsSocket(t *testing.T) {
	l, dir, clk := rateLinker(t, 1)
	socket := socketOf(dir, startTask(t, rootCaller(l), ""))
	wantPasses(t, clk, socket, "GET", "/", "")
	// 256 calls wait, on three connections of 100 calls each at most, and
	// one more is refused.
	refused := make(chan *h2stream, 257)
	var c *h2conn
	for i := range 257 {
		if i%90 == 0 {
			c = dialH2(t, socket, true)
		}
		id, err := c.open(h2req("GET", "/"), true)
		if err != nil {
			t.Fatal(err)
		}
		go func(c *h2conn) {
			s := c.wait(id, 3*time.Second)
			refused <- &s
		}(c)
	}
	select {
	case s := <-refused:
		if s.status != http.StatusServiceUnavailable {
			t.Fatalf("a call ends with %d %s, want 503 for the one above 256", s.status, s.body.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no call ends")
	}
}

func TestACallWhoseClientGoesAwayWhileItWaitsEndsAndTakesNoTurn(t *testing.T) {
	// setup returns the socket of a task whose bucket is empty.
	setup := func(t *testing.T) (socket string, clk *fakeClock, log *lockedBuffer) {
		log = &lockedBuffer{}
		clk = newFakeClock()
		l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) {
			c.clock, c.callBurst, c.callEvery = clk, 1, rateEvery
			logTo(log)(c)
		})
		socket = socketOf(dir, startTask(t, rootCaller(l), ""))
		wantPasses(t, clk, socket, "GET", "/", "")
		return socket, clk, log
	}
	// turnIsFree wants the next turn to go to a later call, and no line of
	// the call that went away: the two calls that passed have the only lines.
	turnIsFree := func(t *testing.T, clk *fakeClock, socket string, log *lockedBuffer) {
		t.Helper()
		wantPasses(t, clk, socket, "GET", "/", "")
		// The test makes the realm and the task with calls of the root.
		taskLines := func() []map[string]any {
			return slices.DeleteFunc(logLines(t, log, "connection"), func(l map[string]any) bool { return l["realm"] == "root" })
		}
		waitFor(t, func() bool { return len(taskLines()) >= 2 })
		if lines := taskLines(); len(lines) != 2 {
			t.Fatalf("%d lines \"connection\" of the task, want 2: %v", len(lines), lines)
		}
	}
	for name, request := range map[string]string{
		"HTTP/1.1": "GET / HTTP/1.1\r\nHost: sealab\r\n\r\n",
		// The server does not watch for the end of a connection while a
		// body is unread.
		"HTTP/1.1 with a body": "POST /sys/task/List HTTP/1.1\r\nHost: sealab\r\nContent-Length: 2\r\n\r\n{}",
	} {
		t.Run(name, func(t *testing.T) {
			socket, clk, log := setup(t)
			c := dialKept(t, socket)
			io.WriteString(c, request)
			waitFor(t, func() bool { return clk.waiting() == 1 })
			c.Close()
			clk.advance(rateEvery)
			turnIsFree(t, clk, socket, log)
		})
	}
	t.Run("a reset of HTTP/2", func(t *testing.T) {
		socket, clk, log := setup(t)
		c := dialH2(t, socket, true)
		id, err := c.open(h2req("POST", "/sys/task/List"), false)
		if err != nil {
			t.Fatal(err)
		}
		waitFor(t, func() bool { return clk.waiting() == 1 })
		if err := c.write(func() error { return c.fr.WriteRSTStream(id, http2.ErrCodeCancel) }); err != nil {
			t.Fatal(err)
		}
		waitFor(t, func() bool { return clk.waiting() == 0 })
		clk.advance(rateEvery)
		turnIsFree(t, clk, socket, log)
	})
}

func TestACallWhoseClientShutsItsWritesWhileItWaitsGetsNoAnswer(t *testing.T) {
	l, dir, clk := rateLinker(t, 1)
	socket := socketOf(dir, startTask(t, rootCaller(l), ""))
	wantPasses(t, clk, socket, "GET", "/", "")
	c := dialKept(t, socket)
	io.WriteString(c, "GET / HTTP/1.1\r\nHost: sealab\r\n\r\n")
	waitFor(t, func() bool { return clk.waiting() == 1 })
	if err := c.Conn.(*net.UnixConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	got, err := io.ReadAll(c.br)
	if err != nil || len(got) != 0 {
		t.Fatalf("the call gets %q %v, want the end of the connection and no byte", got, err)
	}
}

func TestACallBehindOthersEndsAtOnceWhenItsClientGoesAway(t *testing.T) {
	l, _, clk := rateLinker(t, 1)
	b := l.newTurns()
	socket, _, _ := boundRealmWith(t, http.NotFoundHandler(), 256, stillTimeout, func(bl *boundListener) { bl.turns = b })
	waiting := func() int {
		b.mu.Lock()
		defer b.mu.Unlock()
		return b.waiting
	}
	wantPasses(t, clk, socket, "GET", "/", "")
	first := wantWaits(t, clk, socket)
	c := dialKept(t, socket)
	io.WriteString(c, "GET / HTTP/1.1\r\nHost: sealab\r\n\r\n")
	waitFor(t, func() bool { return waiting() == 2 })
	c.Close()
	// The clock stands still, so the call ahead keeps its place.
	waitFor(t, func() bool { return waiting() == 1 })
	clk.advance(rateEvery)
	wantAnswered(t, first)
}

func TestTheBucketOfARealmHoldsTenThousandTurnsAndGainsAThousandASecond(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	b := l.newTurns()
	if b.burst != 10000 || b.every != time.Second/1000 {
		t.Fatalf("a bucket holds %d and gains one each %v, want 10000 and 1ms", b.burst, b.every)
	}
}

// A call that the bound on open calls refuses takes a turn, so that a later
// call finds one fewer.
func TestACallRefusedForTheOpenCallsTakesATurn(t *testing.T) {
	l, _, _ := rateLinker(t, 3)
	b := l.newTurns()
	arrived, release := make(chan struct{}, 1), make(chan struct{})
	upstream := serveUnix(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		arrived <- struct{}{}
		<-release
	}))
	socket, _, _ := boundRealmWith(t, Upstream(upstream), 256, stillTimeout, func(bl *boundListener) { bl.maxCalls, bl.turns = 1, b })
	held := callOn(socket, "GET", "/"+readService+"/Hold", "")
	<-arrived
	refused := <-callOn(socket, "GET", "/", "")
	if refused.status != http.StatusServiceUnavailable {
		t.Fatalf("the call above the bound: %d %s", refused.status, refused.body)
	}
	close(release)
	wantAnswered(t, held)
	// The held call and the refused one took two of the three turns.
	if !b.take() {
		t.Fatal("no turn is left")
	}
	if b.take() {
		t.Fatal("the refused call took no turn")
	}
}

// A turn that the bucket gains goes to the call that waits, and not to a call
// that comes before that one has taken it.
func TestALaterCallDoesNotTakeTheTurnOfACallThatWaits(t *testing.T) {
	l, _, clk := rateLinker(t, 1)
	b := l.newTurns()
	socket, _, _ := boundRealmWith(t, http.NotFoundHandler(), 256, stillTimeout, func(bl *boundListener) { bl.turns = b })
	wantPasses(t, clk, socket, "GET", "/", "")
	done := wantWaits(t, clk, socket)
	// Time passes, and the wait of the call has not ended yet.
	clk.mu.Lock()
	clk.now = clk.now.Add(rateEvery)
	clk.mu.Unlock()
	if b.take() {
		t.Fatal("a later call takes the turn")
	}
	clk.advance(0)
	wantAnswered(t, done)
}
