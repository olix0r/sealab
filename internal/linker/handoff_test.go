package linker

// What the asked call of Run does with no sealab-tether: a tether that never
// takes the caller's connection, a forwarded call, and the description's attach.

import (
	"context"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// askedWithNoTether sends an asked call of Run to a Linker with Config.Calls,
// and returns when the Linker waits for the task's tether, with the task's id.
func askedWithNoTether(t *testing.T) (*fakeRunner, net.Conn, string) {
	t.Helper()
	fr := newFakeRunner()
	sockets := shortDir(t)
	l, dir := newTestLinker(t, fr, func(c *Config) { c.Calls, c.SocketDir = true, sockets })
	socket := socketOf(dir, startTask(t, rootCaller(l), spawning))
	fr.mu.Lock()
	fr.noTether = true
	fr.mu.Unlock()
	before := len(fr.started())
	conn := sendAsked(t, socket, taskSvc+"/Run", nil)
	waitFor(t, func() bool { return len(fr.started()) > before })
	id := fr.started()[before].ID
	// The wait for the task's end reads the task.
	waitFor(t, func() bool {
		return slices.ContainsFunc(fr.callLog(), func(call string) bool {
			return strings.HasPrefix(call, "Get ") && strings.HasSuffix(call, " "+id)
		})
	})
	return fr, conn, id
}

func TestAnAskedRunWhoseCallerLeavesBeforeTheTetherStopsTheTask(t *testing.T) {
	fr, conn, id := askedWithNoTether(t)
	conn.Close()
	waitFor(t, func() bool { return slices.Contains(fr.stopped(), id) })
}

// A task that failed before its tether asked gets, after the 101, its log, both
// empty frames and its status.
func TestAnAskedRunOfATaskThatFailsBeforeItsTetherAsks(t *testing.T) {
	fr, conn, id := askedWithNoTether(t)
	endRun(fr, id, "failed", ptr(125))
	fr.emit(runner.Event{ID: id})
	c := askedAnswer(t, conn)
	if got := c.switched(t); got != id {
		t.Errorf("the 101 names %q, want %q", got, id)
	}
	// outputStandIn answers the request that it got.
	for _, want := range []struct {
		kind   byte
		prefix string
	}{{service.FrameLog, "/" + runner.ReadService + "/Output "}, {service.FrameOutput, ""}, {service.FrameLog, ""}} {
		kind, payload, err := service.ReadFrame(c.br)
		if err != nil || kind != want.kind || !strings.HasPrefix(string(payload), want.prefix) || want.prefix == "" && len(payload) != 0 {
			t.Fatalf("frame %d %q %v, want %d %q", kind, payload, err, want.kind, want.prefix)
		}
	}
	_, _, status := c.rest(t)
	wantTaskEnd(t, status, "failed", 125)
	if status.ID != id {
		t.Errorf("status of %q, want %q", status.ID, id)
	}
}

// A task that exited before its tether asked gave no byte to its caller, so the
// answer is an error frame and no status.
func TestAnAskedRunOfATaskThatExitsWithNoTetherEndsInAnErrorFrame(t *testing.T) {
	fr, conn, id := askedWithNoTether(t)
	endRun(fr, id, "exited", ptr(0))
	fr.emit(runner.Event{ID: id})
	c := askedAnswer(t, conn)
	c.switched(t)
	wantErrorFrame(t, &http.Response{Body: io.NopCloser(c.br)})
}

// With Config.Calls, a call of HTTP/1.1 is taken as asked with the header's one
// value and a body with its Content-Length. Each other is refused, and no task
// starts. An asked call that cannot start gets the error as JSON, and no 101.
func TestAnAskedRunThatIsNotTakenStartsNoTask(t *testing.T) {
	fr := newFakeRunner()
	sockets := shortDir(t)
	l, dir := newTestLinker(t, fr, func(c *Config) { c.Calls, c.SocketDir = true, sockets })
	socket := socketOf(dir, startTask(t, rootCaller(l), spawning))
	line := runBody + "\n"
	sized := func(line string) string {
		return "Content-Length: " + strconv.Itoa(len(line)) + "\r\n\r\n" + line
	}
	asked := attachHeader + ": " + attachValue + "\r\n"
	lacking := `{"image":"nope"}` + "\n"
	for _, tc := range []struct {
		name, rest    string
		status        int
		code, message string
	}{
		{"no header", sized(line), http.StatusBadRequest, "invalid_argument", "HTTP/2"},
		{"another value", attachHeader + ": yes\r\n" + sized(line), http.StatusBadRequest, "invalid_argument", "HTTP/2"},
		{"a chunked body", asked + "Transfer-Encoding: chunked\r\n\r\n" + strconv.FormatInt(int64(len(line)), 16) + "\r\n" + line + "\r\n0\r\n\r\n", http.StatusBadRequest, "invalid_argument", "HTTP/2"},
		{"an image that the realm lacks", asked + sized(lacking), http.StatusNotFound, "not_found", "no image nope"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(fr.started())
			conn, err := net.Dial("unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			conn.SetDeadline(time.Now().Add(20 * time.Second))
			if _, err := io.WriteString(conn, "POST "+taskSvc+"/Run HTTP/1.1\r\nHost: sealab\r\n"+tc.rest); err != nil {
				t.Fatal(err)
			}
			c := askedAnswer(t, conn)
			if c.resp.StatusCode == http.StatusSwitchingProtocols {
				t.Fatalf("answer 101 of task %q", c.resp.Header.Get(TaskHeader))
			}
			body, _ := io.ReadAll(c.resp.Body)
			if c.resp.StatusCode != tc.status || !strings.Contains(string(body), `"`+tc.code+`"`) || !strings.Contains(string(body), tc.message) {
				t.Errorf("answer %d %s, want %d %s", c.resp.StatusCode, body, tc.status, tc.code)
			}
			if got := c.resp.Header.Get(TaskHeader); got != "" {
				t.Errorf("the answer names the task %q", got)
			}
			if got := len(fr.started()); got != before {
				t.Errorf("%d starts, want %d", got, before)
			}
		})
	}
}

// An asking caller asks the Linker that it calls. A call that the Linker forwards
// to a server does not ask, so that a second Linker behind a server never
// answers it with a 101.
func TestAForwardedCallCarriesNoSealabAttach(t *testing.T) {
	f := newServeFixture(t)
	_, inB, _ := f.wired(t)
	s := f.bind(t, f.daemon, "inbox", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	req, err := http.NewRequest(http.MethodPost, "http://sealab/inbox/Run", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(attachHeader, attachValue)
	resp, err := (&http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socketOf(f.dir, inB))
		},
		DisableKeepAlives: true,
	}}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	calls := s.calls()
	if resp.StatusCode != http.StatusOK || len(calls) != 1 {
		t.Fatalf("answer %d, and the server got %d calls", resp.StatusCode, len(calls))
	}
	if got := calls[0].header.Get(attachHeader); got != "" {
		t.Errorf("the server got %s: %s", attachHeader, got)
	}
}

// An attach that is not the number 1 fails the check, and the error names the
// member.
func TestADescriptionWithAnotherAttachIsRefusedByName(t *testing.T) {
	for _, value := range []string{"0", "2", "1.0", `"1"`, "true", "null", "[1]", "{}"} {
		t.Run(value, func(t *testing.T) {
			body := strings.Replace(description("x.Liar"), `"endpoints"`, `"attach":`+value+`,"endpoints"`, 1)
			r := rootOf(t, Services{"x.Liar": describing("x.Liar", body)}, nil)
			r.wantUnavailable(t, "x.Liar")
			if got := string(r.entry(t, "x.Liar")["error"]); !strings.Contains(got, "attach is not the number 1") {
				t.Errorf("the error is %s", got)
			}
		})
	}
}
