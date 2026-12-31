//go:build cgo

package telemetry

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// serveIntake serves the service of f on a socket of deliveries, and returns a client
// for each caller. A client's calls share one connection of HTTP/2.
func serveIntake(t *testing.T, f *fixture) func(caller string, speaker bool) *http.Client {
	t.Helper()
	socket := socketIn(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- service.ServeAt(ctx, socket, service.NewServer(service.Handler(f.s.Services()...)), svcName)
	}()
	t.Cleanup(func() { cancel(); <-done })
	return func(caller string, speaker bool) *http.Client {
		return servicetest.H2Client(servicetest.Delivered(t, socket, servicetest.Delivery{Caller: caller, Name: svcName, Speaker: speaker}))
	}
}

// stall begins n exports that never end their bodies, and returns when
// the service holds them.
func stall(t *testing.T, f *fixture, c *http.Client, n int) {
	t.Helper()
	held := func() int {
		f.s.intake.mu.Lock()
		defer f.s.intake.mu.Unlock()
		return f.s.intake.all
	}
	// The first call makes the connection, which the others share.
	post(t, c)
	want := held() + n
	stalled(t, c, n)
	for end := time.Now().Add(2 * time.Second); held() != want; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the service holds %d exports, want %d", held(), want)
		}
	}
}

// stalled begins n exports that never end their bodies, and returns the status of
// each answer, or 0 for none.
func stalled(t *testing.T, c *http.Client, n int) <-chan int {
	t.Helper()
	got := make(chan int, n)
	for range n {
		r, w := io.Pipe()
		t.Cleanup(func() { w.Close() })
		go func() {
			resp, err := c.Post("http://sealab/Traces", "application/json", r)
			if err != nil {
				got <- 0
				return
			}
			resp.Body.Close()
			got <- resp.StatusCode
		}()
	}
	return got
}

// post sends one whole export and returns the status.
func post(t *testing.T, c *http.Client) int {
	t.Helper()
	resp, err := c.Post("http://sealab/Traces", "application/json", strings.NewReader(`{"resourceSpans":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// The intake holds a bounded count of exports for each path, and refuses one more
// before it reads the body. Another path still sends.
func TestTheExportsOfOnePathHaveABound(t *testing.T) {
	f := newFixture(t, nil)
	client := serveIntake(t, f)
	stall(t, f, client("/ab/t1", false), maxPathExports)
	// The body never ends, so only a refusal before the read of it answers.
	r, w := io.Pipe()
	defer w.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", "http://sealab/Traces", r)
	req.Header.Set("Content-Type", "application/json")
	// A second connection of the path counts with the first.
	resp, err := client("/ab/t1", false).Do(req)
	if err != nil {
		t.Fatalf("an export above the bound of its path gets no answer: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("an export above the bound of its path gets %d, want 503", resp.StatusCode)
	}
	if status := post(t, client("/ab/t2", false)); status != http.StatusOK {
		t.Errorf("an export of another path gets %d, want 200", status)
	}
}

// The exports of all paths have a bound too, and the system's own have places that
// no task takes.
func TestTheExportsOfAllPathsHaveABound(t *testing.T) {
	f := newFixture(t, nil)
	client := serveIntake(t, f)
	for i := range maxExports / maxPathExports {
		stall(t, f, client("/ab/t"+string(rune('a'+i)), false), maxPathExports)
	}
	if status := post(t, client("/cd/t1", false)); status != http.StatusServiceUnavailable {
		t.Errorf("an export above the bound of the service gets %d, want 503", status)
	}
	if status := post(t, client("/cd/t1", true)); status != http.StatusOK {
		t.Errorf("an export of the system gets %d, want 200", status)
	}
}

// A body that does not come in time gives its place back. The test does not wait
// to see every place taken: at this bound the first export can end before the last
// one starts.
func TestABodyThatStallsHasABoundOfTime(t *testing.T) {
	f := newFixture(t, nil)
	f.s.bodyTimeout = 200 * time.Millisecond
	client := serveIntake(t, f)
	c := client("/ab/t1", false)
	c.Timeout = 20 * time.Second
	// The first call makes the connection, which the others share.
	post(t, c)
	got := stalled(t, c, maxPathExports)
	for range maxPathExports {
		if status := <-got; status != http.StatusBadRequest {
			t.Fatalf("an export whose body stalls gets %d, want 400", status)
		}
	}
	for end := time.Now().Add(2 * time.Second); post(t, c) != http.StatusOK; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the exports that stall keep their places")
		}
	}
}

// An answer of the intake that its caller gives no window ends within the bound,
// of an export that is taken and of one that is refused: the head of its request
// stays in memory until it does.
func TestAnAnswerOfTheIntakeThatNobodyReadsEnds(t *testing.T) {
	for name, contentType := range map[string]string{"taken": "application/json", "refused": "text/plain"} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, nil)
			f.s.bodyTimeout = 500 * time.Millisecond
			c := serveIntake(t, f)("/ab/t1", false)
			c.Transport.(*http.Transport).HTTP2 = &http.HTTP2Config{MaxReceiveBufferPerStream: 1}
			c.Timeout = 10 * time.Second
			resp, err := c.Post("http://sealab/Traces", contentType, strings.NewReader("{}"))
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			time.Sleep(time.Second)
			if b, err := io.ReadAll(resp.Body); err == nil {
				t.Errorf("the answer %q still waited for its reader", b)
			}
		})
	}
}

// Over HTTP/1.1, a refusal of the intake reaches a caller whose body stalls.
func TestARefusalOfTheIntakeReachesACallerWhoseBodyStallsOverHTTP1(t *testing.T) {
	for name, c := range map[string]struct {
		places, status int
		head           string
	}{
		"no place":       {maxPathExports, http.StatusServiceUnavailable, ""},
		"a content type": {0, http.StatusBadRequest, "Content-Type: text/plain\r\n"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, nil)
			f.s.bodyTimeout = 500 * time.Millisecond
			socket := socketIn(t)
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() {
				done <- service.ServeAt(ctx, socket, service.NewServer(service.Handler(f.s.Services()...)), svcName)
			}()
			t.Cleanup(func() { cancel(); <-done })
			for range c.places {
				leave, err := f.s.intake.enter("/ab/t1", false)
				if err != nil {
					t.Fatal(err)
				}
				defer leave()
			}
			conn := servicetest.Delivered(t, socket, servicetest.Delivery{Caller: "/ab/t1", Name: svcName})
			defer conn.Close()
			if _, err := io.WriteString(conn, "POST /Traces HTTP/1.1\r\nHost: sealab\r\n"+c.head+"Content-Length: 20\r\n\r\n{"); err != nil {
				t.Fatal(err)
			}
			if got := answered(t, conn); got != c.status {
				t.Errorf("the refusal is %d, want %d", got, c.status)
			}
		})
	}
}

// A sender that has one export under way at a time is never above the bound of
// its path: the place of an export is free when its answer comes.
func TestASenderWithOneExportAtATimeIsNeverRefused(t *testing.T) {
	f := newFixture(t, nil)
	client := serveIntake(t, f)
	c := client("/ab/t1", false)
	// The first call makes the connection, which the others share.
	post(t, c)
	var refused atomic.Int32
	var senders sync.WaitGroup
	for range maxPathExports {
		senders.Add(1)
		go func() {
			defer senders.Done()
			for range 200 {
				// The answer is closed unread, as service.spanSender does.
				resp, err := c.Post("http://sealab/Traces", "application/json", strings.NewReader(`{"resourceSpans":[]}`))
				if err != nil {
					t.Error(err)
					return
				}
				resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					refused.Add(1)
				}
			}
		}()
	}
	senders.Wait()
	if n := refused.Load(); n != 0 {
		t.Errorf("%d exports are refused", n)
	}
}

// Over HTTP/1.1, an export whose body stalls is answered and gives its place
// back when the bound of the body ends, and not at the end of a second bound.
func TestAnExportWhoseBodyStallsOverHTTP1HasOneBoundOfTime(t *testing.T) {
	f := newFixture(t, nil)
	f.s.bodyTimeout = 2 * time.Second
	socket := socketIn(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- service.ServeAt(ctx, socket, service.NewServer(service.Handler(f.s.Services()...)), svcName)
	}()
	t.Cleanup(func() { cancel(); <-done })
	conn := servicetest.Delivered(t, socket, servicetest.Delivery{Caller: "/ab/t1", Name: svcName})
	defer conn.Close()
	began := time.Now()
	if _, err := io.WriteString(conn, "POST /Traces HTTP/1.1\r\nHost: sealab\r\nContent-Type: application/json\r\nContent-Length: 2000\r\n\r\n{"); err != nil {
		t.Fatal(err)
	}
	if got := answered(t, conn); got != http.StatusBadRequest {
		t.Errorf("an export whose body stalls gets %d, want 400", got)
	}
	f.s.intake.mu.Lock()
	held := f.s.intake.all
	f.s.intake.mu.Unlock()
	if took, most := time.Since(began), f.s.bodyTimeout*5/4; took > most || held != 0 {
		t.Errorf("after %v the service holds %d exports, want 0 within %v", took, held, most)
	}
}
