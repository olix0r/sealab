package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// realmStub stands in for a socket with sealab.realm. It records each call as
// "Endpoint realm" and each body, and it answers as the Linker does.
type realmStub struct {
	sock string
	mu   sync.Mutex
	// calls and bodies are the calls of POST, in order.
	calls, bodies []string
	// fail is the refusal of the call "Endpoint realm".
	fail map[string]apiError
	// full is the name that Show answers for a realm that a call names
	// otherwise.
	full map[string]string
	// going marks the call "Remove realm" of a removal that goes on.
	going map[string]bool
}

func newRealmStub(t *testing.T) *realmStub {
	t.Helper()
	// A short directory: a socket's path is at most 107 bytes.
	dir, err := os.MkdirTemp("", "dpx-many")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	s := &realmStub{sock: filepath.Join(dir, "s.sock"), fail: map[string]apiError{}, full: map[string]string{}, going: map[string]bool{}}
	serveFor(t, s.sock, s)
	return s
}

func (s *realmStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodGet {
		io.WriteString(w, `{"services":[]}`)
		return
	}
	body, _ := io.ReadAll(r.Body)
	var in struct {
		Realm string `json:"realm"`
	}
	json.Unmarshal(body, &in)
	endpoint := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	call := endpoint + " " + in.Realm
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls, s.bodies = append(s.calls, call), append(s.bodies, string(body))
	if e, ok := s.fail[call]; ok {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(e)
		return
	}
	name := in.Realm
	if full, ok := s.full[name]; ok {
		name = full
	}
	if endpoint == "Remove" {
		fmt.Fprintf(w, `{"tasks_stopped":1,"tasks_removed":2,"realms":1,"done":%t}`, !s.going[call])
		return
	}
	json.NewEncoder(w).Encode(map[string]any{"name": name, "services": []any{}})
}

func (s *realmStub) run(args ...string) (int, string, string) { return runAt(s.sock, args...) }

// wantCalls fails the test unless the calls of s are exactly calls.
func (s *realmStub) wantCalls(t *testing.T, what string, calls ...string) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !slices.Equal(s.calls, calls) {
		t.Errorf("%s made the calls %q, want %q", what, s.calls, calls)
	}
	s.calls, s.bodies = nil, nil
}

// want fails the test unless a command gave the status, the standard output
// and the standard error.
func want(t *testing.T, what string, code int, out, errb string, wantCode int, wantOut, wantErr string) {
	t.Helper()
	if code != wantCode || out != wantOut || errb != wantErr {
		t.Errorf("%s: exit %d, want %d\nstdout: %q\nwant:   %q\nstderr: %q\nwant:   %q", what, code, wantCode, out, wantOut, errb, wantErr)
	}
}

var gone = apiError{Code: "not_found", Message: "realm b not found"}

func TestRemoveOfSeveralRealms(t *testing.T) {
	s := newRealmStub(t)
	code, out, errb := s.run("realm", "remove", "c", "a", "c", "b")
	want(t, "remove", code, out, errb, 0, "realm c removed\nrealm a removed\nrealm b removed\n", "")
	s.wantCalls(t, "remove", "Show c", "Show a", "Show b", "Remove c", "Remove a", "Remove b")

	code, out, errb = s.run("realm", "remove", "a", "a")
	want(t, "remove of one NAME twice", code, out, errb, 0, "realm a removed\n", "")
	s.wantCalls(t, "remove of one NAME twice", "Remove a")
}

// A NAME that is not there, or whose check fails, keeps each realm.
func TestRemoveOfSeveralRealmsChecksEachFirst(t *testing.T) {
	s := newRealmStub(t)
	s.fail["Show b"] = gone
	s.fail["Show c"] = apiError{Code: "unavailable", Message: "later"}
	code, out, errb := s.run("realm", "remove", "a", "b", "c")
	want(t, "remove", code, out, errb, 1, "",
		"sealab: not_found: realm b: realm b not found\nsealab: unavailable: realm c: later\n")
	s.wantCalls(t, "remove", "Show a", "Show b", "Show c")

	code, out, errb = s.run("realm", "remove", "a", "b", "--json")
	want(t, "remove --json", code, out, errb, 1,
		`{"realms":[{"name":"a","error":{"code":"invalid_argument","message":"not removed: the check of another NAME failed"}},{"name":"b","error":{"code":"not_found","message":"realm b not found"}}]}`+"\n", "")
	s.wantCalls(t, "remove --json", "Show a", "Show b")
}

// One removal takes a realm and the realms below it. The names that Show
// gives are compared, by whole parts.
func TestRemoveOfARealmAndOneBelowIt(t *testing.T) {
	s := newRealmStub(t)
	s.full["k7m2p9qd"] = "team/a"
	for _, c := range []struct {
		names   []string
		out     string
		removes []string
	}{
		{[]string{"team", "team/a"}, "realm team removed\nrealm team/a removed\n", []string{"Remove team"}},
		{[]string{"team/a/b", "team/a", "team"}, "realm team/a/b removed\nrealm team/a removed\nrealm team removed\n", []string{"Remove team"}},
		{[]string{"team", "team2"}, "realm team removed\nrealm team2 removed\n", []string{"Remove team", "Remove team2"}},
		{[]string{"team2/a", "team"}, "realm team2/a removed\nrealm team removed\n", []string{"Remove team2/a", "Remove team"}},
		{[]string{"k7m2p9qd", "team"}, "realm k7m2p9qd removed\nrealm team removed\n", []string{"Remove team"}},
		{[]string{"team/a", "k7m2p9qd"}, "realm team/a removed\nrealm k7m2p9qd removed\n", []string{"Remove team/a"}},
	} {
		code, out, errb := s.run(append([]string{"realm", "remove"}, c.names...)...)
		want(t, strings.Join(c.names, " "), code, out, errb, 0, c.out, "")
		var calls []string
		for _, n := range c.names {
			calls = append(calls, "Show "+n)
		}
		s.wantCalls(t, strings.Join(c.names, " "), append(calls, c.removes...)...)
	}
}

func TestRemoveOfSeveralRealmsGoesOnAfterAFailure(t *testing.T) {
	s := newRealmStub(t)
	s.fail["Remove b"] = apiError{Code: "internal", Message: "no record"}
	code, out, errb := s.run("realm", "remove", "a", "b/x", "b", "c")
	want(t, "remove", code, out, errb, 1, "realm a removed\nrealm c removed\n",
		"sealab: internal: realm b/x: not removed with realm b: no record\nsealab: internal: realm b: no record\n")
	s.wantCalls(t, "remove", "Show a", "Show b/x", "Show b", "Show c", "Remove a", "Remove b", "Remove c")
}

func TestRemoveOfSeveralRealmsAsJSON(t *testing.T) {
	s := newRealmStub(t)
	code, out, errb := s.run("realm", "remove", "a", "--json")
	want(t, "one", code, out, errb, 0, `{"tasks_stopped":1,"tasks_removed":2,"realms":1,"done":true}`+"\n", "")

	s.fail["Remove b"] = gone
	code, out, errb = s.run("realm", "remove", "a", "a/x", "b", "--json")
	want(t, "several", code, out, errb, 1, `{"realms":[`+
		`{"done":true,"name":"a","realms":1,"tasks_removed":2,"tasks_stopped":1},`+
		`{"name":"a/x","tasks_stopped":0,"tasks_removed":0,"realms":0,"done":true},`+
		`{"name":"b","error":{"code":"not_found","message":"realm b not found"}}]}`+"\n", "")
}

// A removal that goes on says so for its realm and for each realm below it.
func TestRemoveOfSeveralRealmsThatGoesOn(t *testing.T) {
	s := newRealmStub(t)
	s.going["Remove t"] = true
	code, out, errb := s.run("realm", "remove", "t", "t/a")
	want(t, "remove", code, out, errb, 0, "realm t removing\nrealm t/a removing\n", "")
	s.wantCalls(t, "remove", "Show t", "Show t/a", "Remove t")

	code, out, errb = s.run("realm", "remove", "t", "t/a", "--json")
	want(t, "remove --json", code, out, errb, 0, `{"realms":[`+
		`{"done":false,"name":"t","realms":1,"tasks_removed":2,"tasks_stopped":1},`+
		`{"name":"t/a","tasks_stopped":0,"tasks_removed":0,"realms":0,"done":false}]}`+"\n", "")
}

// A closed standard output keeps no realm from its call. The pipe is a real
// one: it takes the empty write between two lines of remove, and failWriter
// does not.
func TestSeveralRealmsWithAClosedPipe(t *testing.T) {
	s := newRealmStub(t)
	read, closed, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	read.Close()
	defer closed.Close()
	for _, c := range []struct {
		args  []string
		code  int
		calls []string
	}{
		{[]string{"bind", "a", "b", "c", "--cpus", "1"}, 141, []string{"Bind a", "Bind b", "Bind c"}},
		{[]string{"remove", "a", "b", "c"}, 0, []string{"Show a", "Show b", "Show c", "Remove a", "Remove b", "Remove c"}},
	} {
		var errb strings.Builder
		code := Run(append([]string{"realm"}, c.args...), strings.NewReader(""), closed, &errb, at(s.sock))
		if code != c.code || errb.String() != "" {
			t.Errorf("%s: exit %d, stderr %q, want %d", c.args[0], code, errb.String(), c.code)
		}
		s.wantCalls(t, c.args[0], c.calls...)
	}
}

func TestShowOfSeveralRealms(t *testing.T) {
	s := newRealmStub(t)
	_, one, _ := s.run("realm", "show", "a")
	_, other, _ := s.run("realm", "show", "c")
	_, oneJSON, _ := s.run("realm", "show", "a", "--json")
	_, otherJSON, _ := s.run("realm", "show", "c", "--json")
	s.wantCalls(t, "show of one", "Show a", "Show c", "Show a", "Show c")

	s.fail["Show b"] = gone
	code, out, errb := s.run("realm", "show", "a", "b", "c", "a")
	want(t, "show", code, out, errb, 1, one+"\n"+other, "sealab: not_found: realm b: realm b not found\n")
	s.wantCalls(t, "show", "Show a", "Show b", "Show c")

	code, out, errb = s.run("realm", "show", "a", "b", "c", "--json")
	want(t, "show --json", code, out, errb, 1, `{"realms":[`+strings.TrimSpace(oneJSON)+
		`,{"name":"b","error":{"code":"not_found","message":"realm b not found"}},`+strings.TrimSpace(otherJSON)+`]}`+"\n", "")
}

func TestBindOfSeveralRealms(t *testing.T) {
	s := newRealmStub(t)
	_, one, _ := s.run("realm", "bind", "a", "--cpus", "2")
	_, oneJSON, _ := s.run("realm", "bind", "a", "--cpus", "2", "--json")
	s.wantCalls(t, "bind of one", "Bind a", "Bind a")

	// The refusal of one realm leaves the change of the next one whole: the
	// message of a not_found takes the inward source out of its own copy.
	s.fail["Bind b"] = apiError{Code: "not_found", Message: "no such source"}
	code, out, errb := s.run("realm", "bind", "b", "a", "--bind", "x=in/x", "--cpus", "2")
	want(t, "bind", code, out, errb, 1, one, "sealab: not_found: realm b: no such source\n")
	s.mu.Lock()
	for i, call := range s.calls {
		if strings.HasPrefix(call, "Bind ") && !strings.Contains(s.bodies[i], `"x":"in/x"`) {
			t.Errorf("%s has the body %s", call, s.bodies[i])
		}
	}
	s.mu.Unlock()
	s.wantCalls(t, "bind", "Bind b", "Show b", "Bind a")

	code, out, errb = s.run("realm", "bind", "a", "b", "c", "--cpus", "2", "--json")
	want(t, "bind --json", code, out, errb, 1, `{"realms":[`+strings.TrimSpace(oneJSON)+
		`,{"name":"b","error":{"code":"not_found","message":"no such source"}},{"name":"c","services":[]}]}`+"\n", "")
	s.wantCalls(t, "bind --json", "Bind a", "Bind b", "Show b", "Bind c")

	delete(s.fail, "Bind b")
	code, out, errb = s.run("realm", "bind", "a", "c", "--cpus", "2")
	want(t, "bind of two", code, out, errb, 0, one+"\n"+strings.Replace(one, "realm   a", "realm   c", 1), "")
}

func TestSeveralRealmsMisused(t *testing.T) {
	s := newRealmStub(t)
	const show, bind, remove = "  sealab realm show [options] [NAME]...\n", "  sealab realm bind [options] [NAME]...\n", "  sealab realm remove [options] [NAME]...\n"
	for _, c := range []struct {
		args        []string
		line, usage string
	}{
		{[]string{"show", "a", "b", "--realm", "a"}, `--realm gives one realm, and there are 2 NAMEs`, show},
		{[]string{"bind", "a", "b", "--realm", "c", "--cpus", "1"}, `--realm gives one realm, and there are 2 NAMEs`, bind},
		{[]string{"remove", "a", "b", "--realm", "a"}, `--realm gives one realm, and there are 2 NAMEs`, remove},
		{[]string{"remove", "a", "b", "--", "c"}, `"sealab realm remove" takes no arguments after --`, remove},
		{[]string{"show", "a", ""}, `a NAME is empty`, show},
		{[]string{"bind", "a", "", "--cpus", "1"}, `a NAME is empty`, bind},
		{[]string{"bind", "a", "b", "--exact"}, `"sealab realm bind --exact" takes one NAME: it takes away what the options do not name`, bind},
		{[]string{"bind", "a", "b"}, `"sealab realm bind" needs at least one option: --bind, --attr, --image, --network, --device, --tether, --volume, --env, --workdir, --memory, --processes, --cpus or --exact`, bind},
		{[]string{"bind", "a", "b", "--cpus", "x"}, `--cpus "x" is not a number of cores such as 4 or 0.5, at least 0.01`, bind},
	} {
		code, out, errb := s.run(append([]string{"realm"}, c.args...)...)
		wantRefusal(t, strings.Join(c.args, " "), code, out, errb, 2, "invalid_argument: "+c.line, c.usage)
	}
	s.wantCalls(t, "a misuse")

	code, _, errb := s.run("realm", "bind", "a", "a", "--exact")
	if code != 0 {
		t.Errorf("bind --exact of one NAME twice: exit %d, %s", code, errb)
	}
	s.wantCalls(t, "bind --exact of one NAME twice", "Bind a")
}

// The Linker answers Show of an id and of a name with one name, on the host
// and in a task, so remove finds a realm below another by either.
func TestRemoveOfSeveralRealmsOnAHost(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "new", "team", "--bind", "sealab.realm", "--bind", "sealab.task", "--image", "runs")
	h.must(t, "realm", "new", "team/a")
	h.must(t, "realm", "new", "team/a/b")
	h.must(t, "realm", "new", "team2")
	var shown realmOut
	if err := json.Unmarshal([]byte(h.must(t, "realm", "show", "team/a", "--json")), &shown); err != nil {
		t.Fatal(err)
	}
	id := h.task(t, "team")
	code, out, errb := h.in(id, "realm", "remove", "a/b", shown.ID)
	want(t, "in a task", code, out, errb, 0, "realm a/b removed\nrealm "+shown.ID+" removed\n", "")

	code, out, errb = h.sealab("realm", "remove", "/team", "team2")
	if code != 1 || out != "" || !strings.HasPrefix(errb, `sealab: invalid_argument: realm /team: "/team" is not a realm's name`) {
		t.Errorf("remove with a leading /: exit %d, %q%q", code, out, errb)
	}
	h.must(t, "realm", "remove", "team", "team2")
	if out := h.must(t, "realm", "list"); out != realmHeader {
		t.Errorf("after remove:\n%s", out)
	}
}

// The helps state what several realms do.
func TestTheHelpsStateSeveralRealms(t *testing.T) {
	for _, c := range []struct{ name, text, want string }{
		{"realm show", realmShowHelp, "sealab realm show team team/helper"},
		{"realm show", realmShowHelp, "Several realms print one after another."},
		{"realm bind", realmBindHelp, "sealab realm bind team blog --cpus 2"},
		{"realm bind", realmBindHelp, "Several realms take the change in order: one keeps it when a later one fails. --exact takes one NAME."},
		{"realm remove", realmRemoveHelp, "sealab realm remove team blog"},
		{"realm remove", realmRemoveHelp, "With several NAMEs, it removes nothing when one of them is not there."},
		{"realm remove", realmRemoveHelp, "One removal takes a realm and the realms below it."},
	} {
		if !strings.Contains(strings.Join(strings.Fields(c.text), " "), c.want) {
			t.Errorf("%s does not say %q", c.name, c.want)
		}
	}
}
