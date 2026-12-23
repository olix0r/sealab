package gitservice

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/service"
)

func TestAPushAboveTheBoundIsRefusedAndLeavesNothing(t *testing.T) {
	w := newWorldOf(t, Config{Allow: []string{"refs/heads/*"}, MaxPush: 64 << 10})
	one := w.at("refs/heads/main")
	big := make([]byte, 3<<20)
	rand.Read(big)
	os.WriteFile(filepath.Join(w.outside, "big"), big, 0o644)
	sh(t, w.env, w.outside, "add", "big")
	sh(t, w.env, w.outside, "commit", "--quiet", "-m", "big")
	id := sh(t, w.env, w.outside, "rev-parse", "HEAD")
	w.post("/r", "Refs", strings.NewReader("{}"))
	e := w.refused("Push", w.pushBody([]update{{zeroID, id, "refs/heads/big"}}, one), http.StatusBadRequest)
	if e.Code != service.InvalidArgument || !strings.Contains(e.Message, "65536 bytes") || !strings.Contains(e.Message, "--max-push") {
		t.Errorf("the refusal does not name the bound: %+v", e)
	}
	if w.at("refs/heads/big") != "" || w.holds(id) || len(w.quarantines()) != 0 {
		t.Errorf("the push left something: the remote's big %q, the copy holds it %v, quarantines %q", w.at("refs/heads/big"), w.holds(id), w.quarantines())
	}
}

// trickle is a body that sends 16 KiB of the byte c every 50ms, until its
// end is closed. A client of net/http sends a body in parts of 4 KiB, and a
// server of net/http reads up to 256 KiB of a body that a handler left
// before it sends the answer.
func trickle(c byte) (io.Reader, func()) {
	pr, pw := io.Pipe()
	go func() {
		for {
			if _, err := pw.Write(bytes.Repeat([]byte{c}, 16<<10)); err != nil {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
	return pr, func() { pw.CloseWithError(io.ErrUnexpectedEOF) }
}

func TestACallEndsAfterItsTimeAlsoWhenItsBodyMoves(t *testing.T) {
	w := newWorldOf(t, Config{Allow: []string{"refs/heads/*"}, Timeout: time.Second})
	body, end := trickle('0')
	defer end()
	began := time.Now()
	socket := listen(t, w.h)
	done := make(chan service.Error, 1)
	go func() {
		var e service.Error
		resp, err := postErr(socket, "/r", "/git.test/Push", body)
		if err != nil {
			e.Message = err.Error()
		} else {
			json.NewDecoder(resp.Body).Decode(&e)
			resp.Body.Close()
		}
		done <- e
	}()
	select {
	case e := <-done:
		if e.Code != service.Unavailable || !strings.Contains(e.Message, "1s") || !strings.Contains(e.Message, "--timeout") {
			t.Errorf("the answer does not name the bound: %+v", e)
		}
		if d := time.Since(began); d > 5*time.Second {
			t.Errorf("the call ended after %v", d)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the call did not end in 15s, and its bound is 1s")
	}
}

func TestOneCallMoreThanTheBoundIsUnavailable(t *testing.T) {
	w := newWorldOf(t, Config{Allow: []string{"refs/heads/*"}, MaxCalls: 1})
	socket := listen(t, w.h)
	body, end := trickle('0')
	held := make(chan struct{})
	go func() {
		if resp, err := postErr(socket, "/r", "/git.test/Push", body); err == nil {
			resp.Body.Close()
		}
		close(held)
	}()
	// The push holds the one place once its body moves.
	for i := 0; len(w.svc.calls) == 0; i++ {
		if i == 500 {
			t.Fatal("the push did not start in 5s")
		}
		time.Sleep(10 * time.Millisecond)
	}
	var e service.Error
	resp := postTo(t, socket, "/r", "/git.test/Refs", strings.NewReader("{}"))
	decode(t, resp, &e)
	if resp.StatusCode != http.StatusServiceUnavailable || e.Code != service.Unavailable || !strings.Contains(e.Message, "1 call") || !strings.Contains(e.Message, "--max-calls") {
		t.Fatalf("a call beside the one that the bound allows: %d %+v", resp.StatusCode, e)
	}
	// The client can see its body fail before the service sees it, so the
	// test waits for the place itself.
	end()
	<-held
	for i := 0; len(w.svc.calls) != 0; i++ {
		if i == 500 {
			t.Fatal("the push did not give its place back in 5s")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if code := postTo(t, socket, "/r", "/git.test/Refs", strings.NewReader("{}")).StatusCode; code != 200 {
		t.Errorf("Refs after the push ended: %d", code)
	}
}

func TestPushRefusesANewThatTheBundleDoesNotName(t *testing.T) {
	w := newWorld(t, "refs/heads/*")
	one := w.at("refs/heads/main")
	two := w.commit("two")
	w.post("/r", "Refs", strings.NewReader("{}"))
	// The copy holds one, and the bundle names two alone.
	var b bytes.Buffer
	writeUpdates(&b, []update{{zeroID, one, "refs/heads/x"}})
	writeBundle(t.Context(), w.env, filepath.Join(w.outside, ".git"), &b, []head{{two, "refs/heads/x"}}, []string{one})
	e := w.refused("Push", &b, http.StatusBadRequest)
	if !strings.Contains(e.Message, one) || w.at("refs/heads/x") != "" {
		t.Errorf("a push of a NEW that the bundle does not name: %+v, the remote's x %q", e, w.at("refs/heads/x"))
	}
}

func TestPushRefusesAnObjectThatGitsCheckRefuses(t *testing.T) {
	w := newWorld(t, "refs/heads/*")
	one := w.at("refs/heads/main")
	tree := sh(t, w.env, w.outside, "rev-parse", "HEAD^{tree}")
	// A commit whose author has no address, which git fsck refuses.
	cmd := fmt.Sprintf("printf 'tree %s\\nparent %s\\nauthor nobody\\ncommitter t <t@t.invalid> 1 +0000\\n\\nbad\\n' | git hash-object -t commit -w --literally --stdin", tree, one)
	bad := strings.TrimSpace(shOut(t, w.env, w.outside, cmd))
	w.post("/r", "Refs", strings.NewReader("{}"))
	e := w.refused("Push", w.pushBody([]update{{zeroID, bad, "refs/heads/bad"}}, one), http.StatusBadRequest)
	if !strings.Contains(e.Message, "fsck") || w.at("refs/heads/bad") != "" || w.holds(bad) {
		t.Errorf("a push of a commit that fsck refuses: %+v, the remote's bad %q, the copy holds it %v", e, w.at("refs/heads/bad"), w.holds(bad))
	}
}

func TestPushRefusesABundleHeaderAboveTheBound(t *testing.T) {
	w := newWorld(t, "refs/heads/*")
	one := w.at("refs/heads/main")
	two := w.commit("two")
	w.post("/r", "Refs", strings.NewReader("{}"))
	var b bytes.Buffer
	writeUpdates(&b, []update{{zeroID, two, "refs/heads/x"}})
	heads := []head{{two, "refs/heads/x"}}
	for i := range maxHead / 50 {
		heads = append(heads, head{two, fmt.Sprintf("refs/heads/many/%d", i)})
	}
	writeBundle(t.Context(), w.env, filepath.Join(w.outside, ".git"), &b, heads, []string{one})
	e := w.refused("Push", &b, http.StatusBadRequest)
	if !strings.Contains(e.Message, fmt.Sprint(maxHead)) || w.at("refs/heads/x") != "" {
		t.Errorf("a bundle whose header passes %d bytes: %+v", maxHead, e)
	}
}

// shOut runs the shell's command line in dir, and returns its standard
// output.
func shOut(t *testing.T, env []string, dir, line string) string {
	t.Helper()
	cmd := exec.Command("sh", "-c", line)
	cmd.Dir, cmd.Env = dir, env
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s: %v", line, err)
	}
	return string(out)
}

func TestAPushThatTheRemoteRefusesLeavesNothing(t *testing.T) {
	w := newWorld(t, "refs/heads/*")
	one := w.at("refs/heads/main")
	two := w.commit("two")
	// The caller expects two at main, and the remote holds one.
	out := w.pushOf([]update{{two, two, "refs/heads/main"}}, one)
	if out.Refs[0].Landed || w.holds(two) || len(w.quarantines()) != 0 {
		t.Errorf("a push that the remote refused: %+v; the copy holds it %v, quarantines %q", out.Refs, w.holds(two), w.quarantines())
	}
}

// A call is admitted before the service reads its body: with no place free,
// Refs answers unavailable while its body still moves.
func TestACallIsAdmittedBeforeItsBodyIsRead(t *testing.T) {
	w := newWorldOf(t, Config{Allow: []string{"refs/heads/*"}, MaxCalls: 1})
	socket := listen(t, w.h)
	held, endHeld := trickle('0')
	defer endHeld()
	go func() {
		if resp, err := postErr(socket, "/r", "/git.test/Push", held); err == nil {
			resp.Body.Close()
		}
	}()
	for i := 0; len(w.svc.calls) == 0; i++ {
		if i == 500 {
			t.Fatal("the push did not start in 5s")
		}
		time.Sleep(10 * time.Millisecond)
	}
	body, end := trickle(' ')
	defer end()
	answered := make(chan int, 1)
	go func() {
		resp, err := postErr(socket, "/r", "/git.test/Refs", body)
		if err != nil {
			answered <- 0
			return
		}
		resp.Body.Close()
		answered <- resp.StatusCode
	}()
	select {
	case code := <-answered:
		if code != http.StatusServiceUnavailable {
			t.Errorf("Refs with no place free: %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Refs with no place free did not answer in 5s while its body moved")
	}
}

// A push whose body goes on after the pack of its bundle is refused, and
// the remote gets nothing.
func TestPushRefusesABodyThatGoesOnAfterItsPack(t *testing.T) {
	w := newWorld(t, "refs/heads/*")
	one := w.at("refs/heads/main")
	two := w.commit("two")
	w.post("/r", "Refs", strings.NewReader("{}"))
	for _, more := range []int{1, 100, 1 << 20} {
		var b bytes.Buffer
		io.Copy(&b, w.pushBody([]update{{zeroID, two, "refs/heads/x"}}, one))
		b.Write(bytes.Repeat([]byte("x"), more))
		w.refused("Push", &b, http.StatusBadRequest)
		if w.at("refs/heads/x") != "" {
			t.Fatalf("a push with %d bytes after its pack landed", more)
		}
	}
}
