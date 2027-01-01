package cli

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/connectclient/connecttest"
	"tangled.org/olix0r.net/sealab/internal/find"
	"tangled.org/olix0r.net/sealab/internal/find/findtest"
)

// findListen serves h as a whole realm, so that h answers the descriptions too,
// and returns the path of its socket.
func findListen(t *testing.T, h http.Handler) string {
	t.Helper()
	l := connecttest.New(t)
	l.Realm(h)
	return l.Socket
}

// A verb of realm, task or volume calls its service by its path, also at a
// socket that serves an earlier Linker's name alone, and asks for no description first.
func TestAVerbCallsItsServiceByItsPathAlone(t *testing.T) {
	for _, l := range findtest.Layouts {
		for _, c := range []struct {
			path string
			args []string
		}{
			{"/sys/volume", []string{"volume", "list", "--json"}},
			{"/sys/task", []string{"task", "list", "--json"}},
			{"/sys/realm", []string{"realm", "list", "--json"}},
		} {
			t.Run(l.Says+" "+c.path, func(t *testing.T) {
				s := &findtest.Stand{Layout: l.Layout, Refuse: l.Layout == findtest.Paths}
				code, _, errb := runAt(findListen(t, s), c.args...)
				if want := []string{"POST " + c.path + "/List"}; code != 0 || !slices.Equal(s.Seen(), want) {
					t.Errorf("exit %d: %s; saw %v, want %v", code, errb, s.Seen(), want)
				}
			})
		}
	}
}

// The command line finds the read service at its path, when the path describes
// its protocol, and nowhere else.
func TestTheReadServiceIsFoundAtItsPathAlone(t *testing.T) {
	for _, l := range findtest.Layouts {
		t.Run(l.Says, func(t *testing.T) {
			s := &findtest.Stand{Layout: l.Layout}
			c := &client{ctx: context.Background(), getenv: at(findListen(t, s))}
			got, err := readerOf(c)
			want := ""
			if l.Layout == findtest.Paths {
				want = "/sys/telemetry/read"
			}
			if got != want || (err == nil) != (want != "") || s.Count("GET /") != 0 {
				t.Errorf("readerOf = %q, %v, want %q and no GET /; saw %v", got, err, want, s.Seen())
			}
		})
	}
}

// service describe and service call take a path as well as a name.
func TestServiceVerbsTakeAPath(t *testing.T) {
	s := &findtest.Stand{Layout: findtest.Paths}
	sock := findListen(t, s)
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
		l := connecttest.New(t)
		l.Realm(s)
		l.Frames("/sys/task/Run", "t0000001", func(string, io.Reader, io.Writer) {})
		runAt(l.Socket, args...)
		if s.Count("POST /sys/task/"+endpoint) == 0 && !slices.Contains(l.Paths(), "/sys/task/"+endpoint) {
			t.Errorf("%v: saw %v, asks %v", args, s.Seen(), l.Paths())
		}
	}
}

// A service that the caller reaches by its path is held, and a command line
// that shows a call of it names no realm.
func TestAServiceAtItsPathIsASystemService(t *testing.T) {
	s := &findtest.Stand{Layout: findtest.Paths}
	c := &client{ctx: context.Background(), getenv: at(findListen(t, s))}
	if !c.holds(&rootInfo{}, find.Volume) {
		t.Errorf("holds; saw %v", s.Seen())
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
		if r.URL.Path == "/sys/telemetry" {
			io.WriteString(w, `{"entries":[]}`)
			return
		}
		s.ServeHTTP(w, r)
	})
	code, out, errb := runAt(findListen(t, set), "service", "describe", "/sys/telemetry/read")
	if code != 0 || !strings.HasPrefix(out, "/sys/telemetry/read\n") {
		t.Errorf("exit %d, %q %q; saw %v", code, out, errb, s.Seen())
	}
}

// The last line of a task's log comes from Output at the path of the task
// service.
func TestTheLastLineOfATaskIsReadByThePath(t *testing.T) {
	s := &findtest.Stand{Layout: findtest.Paths}
	c := &client{ctx: context.Background(), getenv: at(findListen(t, s))}
	if _, err := c.lastLineOf("abcd1234"); err != nil || s.Count("POST /sys/task/Output") != 1 {
		t.Errorf("%v: saw %v", err, s.Seen())
	}
}

// A realm that holds the services at their paths alone lacks none of them for
// an apply.
func TestApplyLacksNoServiceThatItHoldsAtItsPath(t *testing.T) {
	s := &findtest.Stand{Layout: findtest.Paths}
	c := &client{ctx: context.Background(), getenv: at(findListen(t, s))}
	text := &realmText{Volumes: []string{"v"}, Realms: map[string]statedRealm{
		"r": {Daemons: map[string]daemonMembers{"d": {}}},
	}}
	if got := c.lacked(reach{}, &rootInfo{Realm: &selfInfo{}}, text, &realmText{}, nil, false); len(got) != 0 {
		t.Errorf("lacked = %q; saw %v", got, s.Seen())
	}
}

// A view that the command line opens after a call of its own calls the same
// path, and asks for no description of it.
func TestAViewSharesTheDecisionOfItsCommand(t *testing.T) {
	for _, c := range []struct {
		path string
		args []string
	}{
		{"/sys/realm", []string{"view", "usage", "/", "--json"}},
		{"/sys/task", []string{"view", "task", "abcd1234", "--json"}},
	} {
		s := &findtest.Stand{Layout: findtest.Paths}
		_, _, errb := runAt(findListen(t, s), c.args...)
		// The command line calls Show, and the view calls List.
		if s.Count("POST "+c.path+"/Show") == 0 || s.Count("POST "+c.path+"/List") == 0 || s.Count("GET "+c.path) != 0 {
			t.Errorf("%v: %s: saw %v, want no GET %s", c.args, errb, s.Seen(), c.path)
		}
	}
}
