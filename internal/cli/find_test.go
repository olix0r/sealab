package cli

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"tangled.org/olix0r.net/sealab/internal/find/findtest"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// A verb of realm, task or volume calls its service by its path when the path
// describes the protocol, and by today's name otherwise. It asks GET of the
// path once, and with a path it reads no GET /.
func TestAVerbFindsItsServiceByItsPathFirst(t *testing.T) {
	for _, l := range findtest.Layouts {
		for _, c := range []struct {
			name, path, endpoint string
			args                 []string
		}{
			{"sealab.volume", "/sys/volume", "List", []string{"volume", "list", "--json"}},
			{"sealab.task", "/sys/task", "List", []string{"task", "list", "--json"}},
			{"sealab.realm", "/sys/realm", "List", []string{"realm", "list", "--json"}},
		} {
			t.Run(l.Says+" "+c.name, func(t *testing.T) {
				s := &findtest.Stand{Layout: l.Layout, Refuse: l.Layout == findtest.Paths}
				code, _, errb := runAt(servicetest.Listen(t, s), c.args...)
				if code != 0 {
					t.Fatalf("exit %d: %s; saw %v", code, errb, s.Seen())
				}
				want := "POST " + s.Target(c.name) + "/" + c.endpoint
				if s.Count(want) != 1 || s.Count("GET "+c.path) != 1 || s.Count("GET /") != 0 {
					t.Errorf("saw %v, want one GET %s, one %s and no GET /", s.Seen(), c.path, want)
				}
			})
		}
	}
}

// A command that calls a service twice asks GET of the path once.
func TestACommandDecidesOnceForAService(t *testing.T) {
	answers := map[string]string{}
	for _, service := range []string{"/sys/task", "/sealab.task"} {
		answers[service+"/Show"] = `{"id":"abcd1234","state":"running"}`
		answers[service+"/Wait"] = `{"id":"abcd1234","state":"exited","exit_code":0}`
	}
	s := &findtest.Stand{Layout: findtest.Paths, Answers: answers}
	code, _, errb := runAt(servicetest.Listen(t, s), "task", "wait", "abcd1234")
	if code != 0 || s.Count("GET /sys/task") != 1 {
		t.Errorf("exit %d %s: saw %v", code, errb, s.Seen())
	}
}

// The command line finds the read service by its path, and else in GET / as
// today.
func TestTheReadServiceIsFoundByItsPathFirst(t *testing.T) {
	for _, l := range findtest.Layouts {
		t.Run(l.Says, func(t *testing.T) {
			s := &findtest.Stand{Layout: l.Layout, Refuse: l.Layout == findtest.Paths}
			c := &client{ctx: context.Background(), getenv: at(servicetest.Listen(t, s))}
			got, err := readerOf(c)
			want := strings.TrimPrefix(s.Target("sealab.telemetry.read"), "/")
			if l.Layout == findtest.Paths {
				want = "/telemetry/read"
			}
			if err != nil || got != want {
				t.Errorf("readerOf = %q, %v, want %q; saw %v", got, err, want, s.Seen())
			}
		})
	}
}

// service describe and service call take a path as well as a name.
func TestServiceVerbsTakeAPath(t *testing.T) {
	s := &findtest.Stand{Layout: findtest.Paths}
	sock := servicetest.Listen(t, s)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"service", "describe", "/sys/task"}, "/sys/task\n"},
		{[]string{"service", "describe", "/sys/task/List"}, "== /sys/task/List"},
		{[]string{"service", "call", "/sys/task/List"}, ""},
	} {
		code, out, errb := runAt(sock, c.args...)
		if code != 0 || !strings.Contains(out, c.want) {
			t.Errorf("%v: exit %d, %q %q", c.args, code, out, errb)
		}
	}
	if s.Count("POST /sys/task/List") != 1 {
		t.Errorf("saw %v", s.Seen())
	}
	// The path of a system service is refused with --realm as its name is.
	code, _, errb := runAt(sock, "service", "call", "/sys/task/List", "--realm", "x")
	if code != 2 || !strings.Contains(errb, "cannot call /sys/task") {
		t.Errorf("--realm: exit %d, %q", code, errb)
	}
	for _, bad := range []string{"/", "/sys//List", "/sys/task/"} {
		if code, _, errb := runAt(sock, "service", "describe", bad); code != 2 {
			t.Errorf("describe %q: exit %d, %q", bad, code, errb)
		}
	}
}

// task run and task output call the task service by its path too.
func TestRunAndOutputCallTheTaskServiceByItsPath(t *testing.T) {
	for endpoint, args := range map[string][]string{
		"Run":    {"task", "run", "base"},
		"Output": {"task", "output", "abcd1234"},
	} {
		s := &findtest.Stand{Layout: findtest.Paths}
		// task run speaks HTTP/2, which the Linker's server takes.
		dir := t.TempDir()
		sock := filepath.Join(dir, "r.sock")
		serveFor(t, sock, s)
		runAt(sock, args...)
		if s.Count("POST /sys/task/"+endpoint) == 0 {
			t.Errorf("%v: saw %v", args, s.Seen())
		}
	}
}

// A service that the caller reaches by its path is held, and a command line
// that shows a call of it names no realm, as for today's name.
func TestAServiceAtItsPathIsASystemService(t *testing.T) {
	s := &findtest.Stand{Layout: findtest.Paths}
	c := &client{ctx: context.Background(), getenv: at(servicetest.Listen(t, s))}
	if !c.holds(&rootInfo{}, volumeService) || c.named(volumeService) != "/sys/volume" {
		t.Errorf("holds and named; saw %v", s.Seen())
	}
	var b strings.Builder
	if err := renderEndpoint(&b, "/sys/task", &endpoint{Name: "List"}, "helper", 80); err != nil || strings.Contains(b.String(), "--realm") {
		t.Errorf("%v: %s", err, b.String())
	}
}

// The last part of a path can be a service's own: a parent that is a set has no
// member endpoints, and so the path names the service whole.
func TestAPathBelowASetIsDescribedWhole(t *testing.T) {
	s := &findtest.Stand{Layout: findtest.Paths}
	set := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/telemetry" {
			io.WriteString(w, `{"entries":[]}`)
			return
		}
		s.ServeHTTP(w, r)
	})
	code, out, errb := runAt(servicetest.Listen(t, set), "service", "describe", "/telemetry/read")
	if code != 0 || !strings.HasPrefix(out, "/telemetry/read\n") {
		t.Errorf("exit %d, %q %q; saw %v", code, out, errb, s.Seen())
	}
}

// The last line of a task's log comes from Output at the path of the task
// service.
func TestTheLastLineOfATaskIsReadByThePath(t *testing.T) {
	s := &findtest.Stand{Layout: findtest.Paths}
	c := &client{ctx: context.Background(), getenv: at(servicetest.Listen(t, s))}
	if _, err := c.lastLineOf("abcd1234"); err != nil || s.Count("POST /sys/task/Output") != 1 {
		t.Errorf("%v: saw %v", err, s.Seen())
	}
}

// A realm that holds the services at their paths alone lacks none of them for
// an apply.
func TestApplyLacksNoServiceThatItHoldsAtItsPath(t *testing.T) {
	s := &findtest.Stand{Layout: findtest.Paths}
	c := &client{ctx: context.Background(), getenv: at(servicetest.Listen(t, s))}
	text := &realmText{Volumes: []string{"v"}, Realms: map[string]statedRealm{
		"r": {Daemons: map[string]daemonMembers{"d": {}}},
	}}
	if got := c.lacked(reach{}, &rootInfo{Realm: &selfInfo{}}, text, &realmText{}, nil, false); len(got) != 0 {
		t.Errorf("lacked = %q; saw %v", got, s.Seen())
	}
}

// A view that the command line opens after a call of its own takes the
// command line's decision: the command asks GET of the path once.
func TestAViewSharesTheDecisionOfItsCommand(t *testing.T) {
	for _, c := range []struct {
		path string
		args []string
	}{
		{"/sys/realm", []string{"view", "usage", "/", "--json"}},
		{"/sys/task", []string{"view", "task", "abcd1234", "--json"}},
	} {
		s := &findtest.Stand{Layout: findtest.Paths}
		_, _, errb := runAt(servicetest.Listen(t, s), c.args...)
		// The command line calls Show, and the view calls List.
		if s.Count("POST "+c.path+"/Show") == 0 || s.Count("POST "+c.path+"/List") == 0 || s.Count("GET "+c.path) != 1 {
			t.Errorf("%v: %s: saw %v, want one GET %s", c.args, errb, s.Seen(), c.path)
		}
	}
}

// sealab top with a REALM finds the realm and then reads the view, and asks
// GET of the path of the realm service once.
func TestTopSharesTheDecisionOfItsCommand(t *testing.T) {
	// With no handler of its own, SIGHUP would end the test's process.
	guard := make(chan os.Signal, 1)
	signal.Notify(guard, syscall.SIGHUP)
	t.Cleanup(func() { signal.Stop(guard) })
	s := &findtest.Stand{Layout: findtest.Paths}
	sock := servicetest.Listen(t, s)
	useScreen(t, tcell.NewSimulationScreen(""))
	pts := ptyOf(t)
	done := make(chan int, 1)
	var stderr bytes.Buffer
	go func() { done <- Run([]string{"top", "work"}, pts, pts, &stderr, at(sock)) }()
	for deadline := time.Now().Add(30 * time.Second); s.Count("POST /sys/realm/List") == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the view read no list: saw %v", s.Seen())
		}
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != 0 || s.Count("POST /sys/realm/Show") == 0 || s.Count("GET /sys/realm") != 1 {
			t.Errorf("exit %d %s: saw %v, want one GET /sys/realm", code, stderr.String(), s.Seen())
		}
	case <-time.After(30 * time.Second):
		t.Fatal("SIGHUP did not end sealab top")
	}
}
