package linker

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// stopWithin bounds a stop in which drainGrace is no part of the case.
const stopWithin = 3 * time.Second

// stoppable serves l's root as the command linker does. It returns a client of
// the socket, and a function that stops the server and gives what the program
// exits by.
func stoppable(t *testing.T, l *Linker) (*http.Client, func() error) {
	t.Helper()
	sock := filepath.Join(shortDir(t), "root.sock")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- service.ServeUnixWith(ctx, sock, NewServer(l.Root(), slog.New(slog.DiscardHandler)), l.Listener)
	}()
	t.Cleanup(cancel)
	waitFor(t, func() bool {
		c, err := net.Dial("unix", sock)
		if err != nil {
			return false
		}
		c.Close()
		return true
	})
	client := askingClient(sock)
	client.Timeout = 20 * time.Second
	return client, func() error {
		cancel()
		select {
		case err := <-done:
			return err
		case <-time.After(stopWithin):
			t.Fatalf("the stop did not end within %v", stopWithin)
			return nil
		}
	}
}

// stopPost sends a call and returns its answer once the head has come.
func stopPost(t *testing.T, c *http.Client, path, body string) *http.Response {
	t.Helper()
	resp, err := c.Post("http://sealab"+path, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

// endless writes one byte and then waits for its caller to go.
func endless(w http.ResponseWriter, r *http.Request) {
	io.Copy(io.Discard, r.Body)
	io.WriteString(w, "a")
	w.(http.Flusher).Flush()
	<-r.Context().Done()
}

// wantLine fails unless the line "call" of the call of endpoint comes, with
// status and with aborted as they are given.
func wantLine(t *testing.T, log *lockedBuffer, endpoint string, status int, aborted bool) {
	t.Helper()
	var line map[string]any
	waitFor(t, func() bool {
		for _, l := range logLines(t, log, "call") {
			if l["endpoint"] == endpoint {
				line = l
			}
		}
		return line != nil
	})
	if line["status"] != float64(status) || (line["aborted"] == true) != aborted {
		t.Errorf("the line of the call is %v, want the status %d and aborted %v", line, status, aborted)
	}
}

// wantCut fails unless the rest of the answer is cut.
func wantCut(t *testing.T, resp *http.Response) {
	t.Helper()
	if rest, err := io.ReadAll(resp.Body); err == nil {
		t.Errorf("after the stop the answer read as whole: %d %q", resp.StatusCode, rest)
	}
}

func wantFirstByte(t *testing.T, resp *http.Response) {
	t.Helper()
	if _, err := io.ReadFull(resp.Body, make([]byte, 1)); err != nil {
		t.Fatalf("the first byte: %d, %v", resp.StatusCode, err)
	}
}

// spawnAbove spawns a task labeled o in a realm above of the root.
func spawnAbove(t *testing.T, l *Linker) {
	t.Helper()
	root := rootCaller(l)
	newWords(t, root, `{"name":"above"}`, "img")
	spawnIn(t, root, `{"realm":"above","image":"img","label":"o"}`)
}

func TestAStopCutsAFollowOfOutputAtOnce(t *testing.T) {
	read := serveUnix(t, http.HandlerFunc(endless))
	l, _ := newTestLinker(t, newFakeRunner(), func(c *Config) { c.Read = Upstream(read) })
	spawnAbove(t, l)
	c, stop := stoppable(t, l)
	resp := stopPost(t, c, taskSvc+"/Output", `{"realm":"above","task":"o","follow":true}`)
	wantFirstByte(t, resp)
	if err := stop(); err != nil {
		t.Errorf("ServeUnix: %v", err)
	}
	wantCut(t, resp)
}

// A call of Output without follow has an end of its own, so the stop waits for it.
func TestAStopLetsAnOutputWithoutFollowEnd(t *testing.T) {
	read := serveUnix(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		io.WriteString(w, "a")
		w.(http.Flusher).Flush()
		time.Sleep(time.Second)
		io.WriteString(w, "b")
	}))
	l, _ := newTestLinker(t, newFakeRunner(), func(c *Config) { c.Read = Upstream(read) })
	spawnAbove(t, l)
	c, stop := stoppable(t, l)
	resp := stopPost(t, c, taskSvc+"/Output", `{"realm":"above","task":"o"}`)
	wantFirstByte(t, resp)
	got := make(chan string, 1)
	go func() {
		rest, err := io.ReadAll(resp.Body)
		if err != nil {
			rest = []byte(err.Error())
		}
		got <- string(rest)
	}()
	if err := stop(); err != nil {
		t.Errorf("ServeUnix: %v", err)
	}
	if rest := <-got; rest != "b" {
		t.Errorf("the rest of the output is %q, want %q", rest, "b")
	}
}

// A follower that reads nothing blocks the write of the Linker, and the stop ends
// that write.
func TestAStopLetsGoOfAFollowOfOutputThatNobodyReads(t *testing.T) {
	read := serveUnix(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		part := make([]byte, 64<<10)
		for {
			if _, err := w.Write(part); err != nil {
				return
			}
		}
	}))
	l, _ := newTestLinker(t, newFakeRunner(), func(c *Config) { c.Read = Upstream(read) })
	spawnAbove(t, l)
	c, stop := stoppable(t, l)
	stopPost(t, c, taskSvc+"/Output", `{"realm":"above","task":"o","follow":true}`)
	// The bytes fill the buffers of the connection, and the write blocks.
	time.Sleep(200 * time.Millisecond)
	if err := stop(); err != nil {
		t.Errorf("ServeUnix: %v", err)
	}
}

func TestAStopCutsAHeldWait(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	spawnAbove(t, l)
	c, stop := stoppable(t, l)
	before := fr.waitCount()
	got := make(chan string, 1)
	go func() {
		resp, err := c.Post("http://sealab"+taskSvc+"/Wait", "application/json", strings.NewReader(`{"realm":"above","task":"o","timeout_seconds":60}`))
		if err != nil {
			got <- ""
			return
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		got <- resp.Status + " " + string(b)
	}()
	// The first Wait of the Runner takes the cursor, and the second holds.
	waitFor(t, func() bool { return fr.waitCount() >= before+2 })
	if err := stop(); err != nil {
		t.Errorf("ServeUnix: %v", err)
	}
	if answer := <-got; answer != "" {
		t.Errorf("the caller got an answer: %s", answer)
	}
}

// A second stop of a task, while the first is in the Runner, says done when the
// Runner does. What waits for the task and the tasks below it is free then,
// though the first stop has not returned.
func TestAStopThatLandsBeforeAnEarlierOneLeavesNoTaskToStop(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newBareLinker(t, fr, nil)
	root := rootCaller(l)
	giveRoot(t, root, `"images":{"img":"localhost/img"}`)
	callOK(t, root, realmSvc+"/New", `{"name":"svc","bind":["/sys/task"],"images":{"img":"img"}}`)
	task := spawnIn(t, root, `{"realm":"svc","image":"img"}`)
	spawnIn(t, socketCaller(socketOf(dir, task)), `{"image":"img"}`)
	held, release := make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	fr.mu.Lock()
	fr.beforeStop = func(string) {
		if first.CompareAndSwap(false, true) {
			close(held)
			<-release
		}
	}
	fr.mu.Unlock()
	stop := `{"realm":"svc","task":"` + task + `"}`
	earlier := make(chan struct{})
	go func() {
		defer close(earlier)
		mustCall(t, root, "POST", taskSvc+"/Stop", stop)
	}()
	defer func() {
		close(release)
		<-earlier
	}()
	await(t, held, "stop in the Runner")
	if out := callOK(t, root, taskSvc+"/Stop", stop); out["done"] != true {
		t.Fatalf("the second stop says %v, want done", out)
	}
	unbound(t, root, "svc", `{"images":["img"]}`)
}
