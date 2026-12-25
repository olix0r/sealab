package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/find"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// followAnswers stands in for the Linker: the nth call of Output gets the nth
// answer, and each call after the last gets the last.
// A string that starts with "{" is an error; any other is a stream that is cut
// after its bytes. delay holds each call for that long before its headers.
func followAnswers(t *testing.T, delay time.Duration, answers ...string) (sock string, calls *atomic.Int32) {
	t.Helper()
	calls = new(atomic.Int32)
	sock = unixListen(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if stderrAsked(r) {
			return
		}
		n := int(calls.Add(1))
		a := answers[min(n, len(answers))-1]
		if n > 1 {
			time.Sleep(delay)
		}
		if strings.HasPrefix(a, "{") {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, a)
			return
		}
		w.Header().Set("Content-Length", "1000")
		fmt.Fprint(w, a)
	}))
	return sock, calls
}

// stderrAsked reports whether r is a call of Output for the standard error of
// a task. The stand-ins answer it with no byte, and count it with no call.
func stderrAsked(r *http.Request) bool {
	var in struct {
		Stream string `json:"stream"`
	}
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(body))
	if json.Unmarshal(body, &in) != nil || in.Stream != "stderr" {
		return false
	}
	return true
}

// runFollow runs the follow against sock and fails the test when it has not
// ended after the limit.
func runFollow(t *testing.T, sock string, limit time.Duration, calls *atomic.Int32, more ...string) (code int, out, errb string) {
	t.Helper()
	done := make(chan struct{})
	var o, e syncBuffer
	go func() {
		defer close(done)
		code = Run(append([]string{"task", "output", "--follow"}, append(more, "abcd1234")...), strings.NewReader(""), &o, &e, at(sock))
	}()
	select {
	case <-done:
	case <-time.After(limit):
		t.Fatalf("the follow has not ended after %v and %d calls", limit, calls.Load())
	}
	return code, o.String(), e.String()
}

// An error that is an answer ends a follow at once, with the code and the
// message that every other command gives for it, before a byte and after one.
// Only a cut and "unavailable" are asked again. A code that the client does not
// know is "internal", as errorOf gives it.
func TestAFollowEndsAtOnceOnAnErrorThatIsAnAnswer(t *testing.T) {
	quick(t)
	for _, e := range []struct{ code, msg string }{
		{"internal", "the disk is gone"},
		{"permission_denied", "the realm may not read it"},
		{"invalid_argument", "from is 9, and the output of the task is shorter: it has 3 bytes"},
		{"not_found", "the Runner has no such task"},
		{"invalid_argument", "the body is odd"},
	} {
		body := fmt.Sprintf(`{"code":%q,"message":%q}`, e.code, e.msg)
		for name, answers := range map[string][]string{"before a byte": {body}, "after a byte": {"abc", body}} {
			t.Run(name+" "+e.code, func(t *testing.T) {
				sock, calls := followAnswers(t, 0, answers...)
				code, out, errb := runFollow(t, sock, 3*time.Second, calls)
				want := "sealab: " + e.code + ": " + e.msg + "\n"
				if e.code == "permission_denied" {
					want = "sealab: internal: " + e.msg + " (code \"permission_denied\")\n"
				}
				if code != 1 || int(calls.Load()) != len(answers) || errb != want || out != strings.TrimSuffix(answers[0], body) {
					t.Errorf("exit %d after %d calls, stdout %q, stderr %q; want stderr %q", code, calls.Load(), out, errb, want)
				}
			})
		}
	}
}

// "unavailable" is asked again only within reconnectFor.
func TestAFollowAsksAgainAfterUnavailableOnlyWithinReconnectFor(t *testing.T) {
	quick(t)
	was := reconnectFor
	reconnectFor = 100 * time.Millisecond
	t.Cleanup(func() { reconnectFor = was })
	sock, calls := followAnswers(t, 0, `{"code":"unavailable","message":"the Runner does not answer"}`)
	code, _, errb := runFollow(t, sock, 3*time.Second, calls)
	if code == 0 || calls.Load() < 2 || !strings.Contains(errb, "the Runner does not answer") {
		t.Errorf("exit %d after %d calls, stderr %q", code, calls.Load(), errb)
	}
}

// A wait asks again after "unavailable" with no bound but --for, also past
// reconnectFor, and also when GET of the service's path gives it.
func TestAWaitAsksAgainAfterUnavailablePastReconnectFor(t *testing.T) {
	quick(t)
	was := reconnectFor
	reconnectFor = 50 * time.Millisecond
	t.Cleanup(func() { reconnectFor = was })
	for _, c := range []struct {
		name   string
		method string
		until  time.Duration
		args   []string
		code   int
		errb   string
	}{
		{"the GET", http.MethodGet, 300 * time.Millisecond, nil, 3, ""},
		{"the Wait", http.MethodPost, 300 * time.Millisecond, nil, 3, ""},
		{"the Wait past --for", http.MethodPost, time.Hour, []string{"--for", "200ms"}, 1, "deadline_exceeded"},
	} {
		t.Run(c.name, func(t *testing.T) {
			start := time.Now()
			sock := servicetest.Listen(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == c.method && time.Since(start) < c.until:
					w.WriteHeader(http.StatusServiceUnavailable)
					fmt.Fprint(w, `{"code":"unavailable","message":"sealab is restarting"}`)
				case r.Method == http.MethodGet:
					fmt.Fprintf(w, `{"protocol":%q}`, find.Task.Protocol)
				default:
					fmt.Fprint(w, `{"id":"abcd1234","state":"exited","exit_code":3}`)
				}
			}))
			code, _, errb := runAt(sock, append([]string{"task", "wait", "abcd1234"}, c.args...)...)
			if code != c.code || !strings.Contains(errb, c.errb) {
				t.Errorf("exit %d, stderr %q, want exit %d and %q", code, errb, c.code, c.errb)
			}
		})
	}
}

// With --json, a follow writes the bytes as they come, and an error that ends
// it is one JSON object on stdout after them.
func TestAFollowWithJSONWritesTheBytesThenTheErrorObject(t *testing.T) {
	quick(t)
	sock, calls := followAnswers(t, 0, "abc", `{"code":"internal","message":"the disk is gone"}`)
	code, out, errb := runFollow(t, sock, 3*time.Second, calls, "--json")
	rest, ok := strings.CutPrefix(out, "abc")
	var e struct{ Code, Message string }
	if code != 1 || !ok || json.Unmarshal([]byte(rest), &e) != nil || e.Code != "internal" || e.Message != "the disk is gone" || errb != "" {
		t.Errorf("exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

// An interrupt ends a follow of a task that runs with the status 130 and names
// the task, and the task goes on.
func TestAnInterruptEndsAFollowAndLeavesTheTaskRunning(t *testing.T) {
	h := newTaskHost(t)
	id := h.task(t, "daftpunk", "--label", "build")
	h.runner.print(id, "first\n")
	f := h.background("task", "output", "--follow", "--realm", "daftpunk", "build")
	waitUntilCLI(t, func() bool { return f.out.String() == "first\n" })
	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	code := <-f.done
	want := "sealab: canceled: the follow of task build in realm daftpunk was interrupted\n"
	if code != 130 || f.errb.String() != want || !strings.Contains(h.must(t, "task", "show", id), "running") {
		t.Errorf("exit %d, stderr %q, want %q", code, f.errb.String(), want)
	}
}

// An interrupt ends a wait for a task that runs with the status 130 and names
// the task, and the task goes on.
func TestAnInterruptEndsAWaitAndLeavesTheTaskRunning(t *testing.T) {
	h := newTaskHost(t)
	id := h.task(t, "daftpunk", "--label", "build")
	// A signal that comes before the wait has its handler must not end the test.
	keep := make(chan os.Signal, 1)
	signal.Notify(keep, syscall.SIGINT)
	defer signal.Stop(keep)
	f := h.background("task", "wait", "--realm", "daftpunk", "build")
	// A signal that comes before the handler stands is lost, so it repeats.
	var code int
	for sent := false; !sent; {
		select {
		case code = <-f.done:
			sent = true
		case <-time.After(100 * time.Millisecond):
			if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
				t.Fatal(err)
			}
		}
	}
	want := "sealab: canceled: the wait for task build in realm daftpunk was interrupted\n"
	if code != 130 || f.errb.String() != want || !strings.Contains(h.must(t, "task", "show", id), "running") {
		t.Errorf("exit %d, stderr %q, want %q", code, f.errb.String(), want)
	}
}

// A call without --follow has no clock inside it: a first connection that
// closes before its head, then an answer that comes later than reconnectFor,
// prints the answer and ends with status 0.
func TestTaskOutputWithNoFollowWaitsForAnAnswerPastReconnectFor(t *testing.T) {
	quick(t)
	was := reconnectFor
	reconnectFor = 50 * time.Millisecond
	t.Cleanup(func() { reconnectFor = was })
	var calls atomic.Int32
	sock := unixListen(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if stderrAsked(r) {
			return
		}
		if strings.HasSuffix(r.URL.Path, "/Show") {
			fmt.Fprint(w, `{"id":"abcd1234","state":"exited","exit_code":0,"output_kept":0,"output_dropped":0}`)
			return
		}
		if calls.Add(1) == 1 {
			if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				conn.Close()
			}
			return
		}
		time.Sleep(300 * time.Millisecond)
		w.Header().Set("Content-Length", "4")
		fmt.Fprint(w, "late")
	}))
	var o, e syncBuffer
	code := Run([]string{"task", "output", "abcd1234"}, strings.NewReader(""), &o, &e, at(sock))
	if code != 0 || o.String() != "late" || calls.Load() != 2 {
		t.Fatalf("exit %d after %d calls, stdout %q, stderr %q", code, calls.Load(), o.String(), e.String())
	}
}

// A follow that ends on an answered error gives the message as the answer sent
// it, in the JSON form too: no space is collapsed. The code that the client
// does not know is added at the end, as in every command.
func TestAFollowKeepsTheMessageOfAnAnsweredErrorInJSON(t *testing.T) {
	quick(t)
	const msg = "  line  one\nline two  "
	sock, calls := followAnswers(t, 0, fmt.Sprintf(`{"code":"permission_denied","message":%q}`, msg))
	code, out, _ := runFollow(t, sock, 3*time.Second, calls, "--json")
	var e struct{ Code, Message string }
	if code != 1 || json.Unmarshal([]byte(out), &e) != nil || e.Code != "internal" || e.Message != msg+` (code "permission_denied")` {
		t.Errorf("exit %d, stdout %q", code, out)
	}
}

// The bound of reconnectFor starts anew at each answer's head: a call that got
// its head and was cut after the old interval does not count against the later
// failures, and the fourth call prints.
func TestAFollowCountsTheBoundFromTheLastHead(t *testing.T) {
	quick(t)
	was := reconnectFor
	reconnectFor = 150 * time.Millisecond
	t.Cleanup(func() { reconnectFor = was })
	var calls atomic.Int32
	sock := unixListen(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if stderrAsked(r) {
			return
		}
		if strings.HasSuffix(r.URL.Path, "/Show") {
			fmt.Fprint(w, `{"id":"abcd1234","state":"exited","exit_code":0,"output_kept":0,"output_dropped":0}`)
			return
		}
		switch calls.Add(1) {
		case 1:
			if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				conn.Close()
			}
		case 2:
			time.Sleep(250 * time.Millisecond)
			w.Header().Set("Content-Length", "1000")
			fmt.Fprint(w, "ab")
		case 3:
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"code":"unavailable","message":"not yet"}`)
		default:
			fmt.Fprint(w, "cd")
		}
	}))
	var o, e syncBuffer
	code := Run([]string{"task", "output", "--follow", "abcd1234"}, strings.NewReader(""), &o, &e, at(sock))
	if code != 0 || o.String() != "abcd" || calls.Load() != 4 {
		t.Errorf("exit %d after %d calls, stdout %q, stderr %q", code, calls.Load(), o.String(), e.String())
	}
}

// When the calls fail in different ways, the follow that gives up returns the
// error of the last call.
func TestAFollowThatGivesUpReturnsTheLastError(t *testing.T) {
	quick(t)
	was := reconnectFor
	reconnectFor = 100 * time.Millisecond
	t.Cleanup(func() { reconnectFor = was })
	var calls atomic.Int32
	sock := unixListen(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				conn.Close()
			}
			return
		}
		time.Sleep(150 * time.Millisecond)
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"code":"unavailable","message":"latest"}`)
	}))
	var o, e syncBuffer
	code := Run([]string{"task", "output", "--follow", "abcd1234"}, strings.NewReader(""), &o, &e, at(sock))
	if code != 1 || !strings.Contains(e.String(), "latest") {
		t.Errorf("exit %d after %d calls, stderr %q", code, calls.Load(), e.String())
	}
}

// A code that the client does not know is "internal", and the message holds the
// code that the service sent. A follow and another command give the same form.
func TestAnUnknownCodeStaysInTheMessageOfAFollowAndOfAnotherCommand(t *testing.T) {
	quick(t)
	const answer = `{"code":"permission_denied","message":"the realm may not read it"}`
	const want = "sealab: internal: the realm may not read it (code \"permission_denied\")\n"
	sock, calls := followAnswers(t, 0, answer)
	if code, _, errb := runFollow(t, sock, 3*time.Second, calls); code != 1 || errb != want {
		t.Errorf("follow: exit %d, stderr %q; want %q", code, errb, want)
	}
	sock = unixListen(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, answer)
	}))
	var o, e syncBuffer
	if code := Run([]string{"task", "show", "abcd1234"}, strings.NewReader(""), &o, &e, at(sock)); code != 1 || e.String() != want {
		t.Errorf("task show: exit %d, stderr %q; want %q", code, e.String(), want)
	}
}

// A read of the whole output asks Show again after "unavailable", as it asks
// Output again, and ends with 0 when a later Show answers. A Show that stays
// unavailable is the command's error, after the bytes.
func TestTaskOutputAsksShowAgainAfterUnavailable(t *testing.T) {
	quick(t)
	for _, c := range []struct {
		name        string
		unavailable int32
		code        int
	}{
		{"a Show that heals", 3, 0},
		{"a Show that stays unavailable", 1 << 20, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			var shows atomic.Int32
			sock := unixListen(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/Output") {
					fmt.Fprint(w, "abc")
					return
				}
				if shows.Add(1) <= c.unavailable {
					w.WriteHeader(http.StatusServiceUnavailable)
					fmt.Fprint(w, `{"code":"unavailable","message":"the Linker restores its state"}`)
					return
				}
				fmt.Fprint(w, `{"id":"abcd1234","state":"exited"}`)
			}))
			code := Run([]string{"task", "output", "abcd1234"}, strings.NewReader(""), &syncBuffer{}, &syncBuffer{}, at(sock))
			if code != c.code || (c.code == 1 && shows.Load() != outputTries) || (c.code == 0 && shows.Load() != 4) {
				t.Errorf("exit %d after %d Show calls, want exit %d", code, shows.Load(), c.code)
			}
		})
	}
}
