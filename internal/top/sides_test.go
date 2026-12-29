package top

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/connectclient"
	"tangled.org/olix0r.net/sealab/internal/linker"
	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// startedRunner is a Runner for a Linker that starts and stops nothing: each
// task that the Linker starts is open, and none ends.
type startedRunner struct{ linker.RunnerClient }

func (startedRunner) Start(context.Context, service.RealmPath, runner.StartInput) error { return nil }
func (startedRunner) Make(context.Context, service.RealmPath, runner.MakeInput) error   { return nil }
func (startedRunner) Limit(context.Context, service.RealmPath, runner.LimitInput) error {
	return nil
}
func (startedRunner) Stop(context.Context, service.RealmPath, string) (bool, error) { return true, nil }
func (startedRunner) Remove(context.Context, service.RealmPath, string) error       { return nil }
func (startedRunner) Get(_ context.Context, _ service.RealmPath, id string, _ bool) (runner.Task, error) {
	return runner.Task{ID: id, State: runner.StateRunning}, nil
}
func (startedRunner) List(context.Context, service.RealmPath, bool) ([]runner.Task, error) {
	return nil, nil
}
func (startedRunner) Wait(ctx context.Context, _ service.RealmPath, _ string, _ int) (runner.WaitOutput, error) {
	<-ctx.Done()
	return runner.WaitOutput{}, ctx.Err()
}
func (startedRunner) Volumes(context.Context) ([]string, map[string]string, error) {
	return nil, nil, nil
}

// oneService is a host with the service anthropic.
type oneService struct{}

func (oneService) Names() ([]string, error) { return []string{"anthropic"}, nil }
func (oneService) Has(name string) bool     { return name == "anthropic" }

func (oneService) Delivery(context.Context, string) (net.Conn, error) {
	return nil, errors.New("the service takes no delivery")
}

// realLinker is a Linker with its root on a socket, and its realm directory.
type realLinker struct {
	l           *linker.Linker
	root, realm string
}

func newRealLinker(t *testing.T) *realLinker {
	t.Helper()
	// A unix socket binds at 107 bytes at most.
	dir, err := os.MkdirTemp("/tmp", "l")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	realms := filepath.Join(dir, "r")
	if err := os.Mkdir(realms, 0o700); err != nil {
		t.Fatal(err)
	}
	l, err := linker.New(linker.Config{Services: oneService{}, Read: http.NotFoundHandler(), Runner: startedRunner{}, RealmDir: realms, SocketDir: dir, StateDir: filepath.Join(dir, "s"), Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	socket := filepath.Join(dir, "root.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := linker.NewServer(l.Root(), slog.New(slog.DiscardHandler))
	go srv.Serve(l.Listener(ln))
	t.Cleanup(func() { srv.Close() })
	return &realLinker{l, socket, realms}
}

// post calls an endpoint on the root's socket, and gives the status 0 and the
// error when no answer comes.
func (f *realLinker) post(endpoint, body string) (int, []byte) {
	connect := connectclient.New(f.root, "")
	defer connect.Close()
	resp, err := (&http.Client{Transport: connect}).Post("http://sealab"+endpoint, "application/json", strings.NewReader(body))
	if err != nil {
		return 0, []byte(err.Error())
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, []byte(err.Error())
	}
	return resp.StatusCode, answer
}

// call calls the root, and fails the test unless the answer is a 200.
func (f *realLinker) call(t *testing.T, endpoint, body string) map[string]any {
	t.Helper()
	status, answer := f.post(endpoint, body)
	var out map[string]any
	if status != http.StatusOK || json.Unmarshal(answer, &out) != nil {
		t.Fatalf("%s %s: %d %s", endpoint, body, status, answer)
	}
	return out
}

// tree makes realms with each case of a holder: two paths to one server, a bind
// of a set above a server, a bind that goes on below a server, a name that a
// realm lends down, a service of the host, a local name and a name of a task.
func (f *realLinker) tree(t *testing.T) (realms []string) {
	t.Helper()
	f.call(t, "/sys/realm/Bind", `{"images":{"img":"localhost/img"}}`)
	for _, name := range []string{"svc", "atrt", "atrt/bsky", "peers"} {
		f.call(t, "/sys/realm/New", `{"name":"`+name+`","images":{"img":"img"}}`)
	}
	f.call(t, "/sys/task/NewDaemon", `{"name":"web","realm":"svc","image":"img","args":["run"],"serve":["notes"]}`)
	f.call(t, "/sys/task/NewDaemon", `{"name":"api","realm":"atrt/bsky","image":"img","args":["run"],"serve":["read"]}`)
	f.call(t, "/sys/task/NewDaemon", `{"name":"bridge","realm":"peers","image":"img","args":["run"],"serve":["apple"],"local":true}`)
	f.call(t, "/sys/realm/Bind", `{"bind":{"/a1":"./svc/notes","/a2":"./svc/notes","/atrt":"./atrt","/far":"./peers/apple"}}`)
	f.call(t, "/sys/realm/New", `{"name":"team","images":{"img":"img"},"bind":{"/one":"/a1","/two":"/a2","/bsky":"/atrt/bsky","/whole":"/atrt","/deep":"/a1/Call","/model":"/anthropic","/modeldeep":"/anthropic/v1","/far":"/far","/task":"/sys/task","/sys/realm":"/sys/realm","/sys/task":"/sys/task","/sys/service":"/sys/service"}}`)
	f.call(t, "/sys/realm/New", `{"name":"team/sub","bind":{"/in":"/one","/all":"/bsky","/part":"/deep","/m":"/model","/x":"/whole"}}`)
	// A name lent two realms down, a bind of the realm's own, and a name that
	// a task serves.
	f.call(t, "/sys/task/NewDaemon", `{"name":"box","realm":"team","image":"img","args":["run"],"serve":["box"]}`)
	f.call(t, "/sys/realm/Bind", `{"realm":"team","bind":{"/mine":"./box"}}`)
	f.call(t, "/sys/realm/Bind", `{"realm":"team/sub","bind":{"/box":"/box","/mine":"/mine"}}`)
	f.call(t, "/sys/realm/New", `{"name":"team/sub/leaf","bind":{"/b":"/box","/n":"/in"}}`)
	f.call(t, "/sys/task/Spawn", `{"realm":"svc","image":"img","serve":["job"]}`)
	f.call(t, "/sys/realm/Bind", `{"bind":{"/j":"./svc/job"}}`)
	f.call(t, "/sys/realm/Bind", `{"realm":"atrt","bind":{"/j":"/j"}}`)
	// A server that comes later, above a bind: the bind reaches nothing, and so
	// does a bind of a realm below to it.
	f.call(t, "/sys/realm/New", `{"name":"late","images":{"img":"img"},"bind":{"/p":"/atrt","/p/new/x":"/a1"}}`)
	f.call(t, "/sys/realm/New", `{"name":"late/below","bind":{"/y":"/p/new/x"}}`)
	// A longer bind that takes a path of a set to another server.
	f.call(t, "/sys/task/NewDaemon", `{"name":"plain","realm":"atrt","image":"img","args":["run"],"serve":["read"]}`)
	f.call(t, "/sys/realm/New", `{"name":"press","bind":{"/bsky":"/atrt","/bsky/read":"/anthropic"}}`)
	// A realm with the name of a name that its parent serves.
	f.call(t, "/sys/realm/New", `{"name":"peers/apple","images":{"img":"img"}}`)
	f.call(t, "/sys/task/NewDaemon", `{"name":"pen","realm":"peers/apple","image":"img","args":["run"],"serve":["notes"]}`)
	f.call(t, "/sys/realm/Bind", `{"bind":{"/an":"./peers/apple/notes"}}`)
	f.call(t, "/sys/task/NewDaemon", `{"name":"new","realm":"atrt","image":"img","args":["run"],"serve":["new"]}`)
	// A local name that a task serves.
	f.call(t, "/sys/task/Spawn", `{"realm":"svc","image":"img","serve":["hid"],"local":true}`)
	f.call(t, "/sys/realm/Bind", `{"bind":{"/h":"./svc/hid"}}`)
	f.call(t, "/sys/realm/Bind", `{"realm":"press","bind":{"/h":"/h"}}`)
	// A bind that goes on below a server, where a realm has the server's name
	// and a realm below that one has the next part.
	for _, name := range []string{"d", "d/b", "d/b/c"} {
		f.call(t, "/sys/realm/New", `{"name":"`+name+`","images":{"img":"img"}}`)
	}
	f.call(t, "/sys/task/NewDaemon", `{"name":"dee","realm":"d","image":"img","args":["run"],"serve":["b"]}`)
	f.call(t, "/sys/realm/Bind", `{"realm":"d","bind":{"/d/b":"./b"}}`)
	f.call(t, "/sys/realm/New", `{"name":"d/c","bind":{"/a":"/d/b/c/b"}}`)
	return []string{"", "svc", "atrt", "atrt/bsky", "peers", "team", "team/sub", "team/sub/leaf", "late", "late/below", "press", "peers/apple", "d", "d/b", "d/b/c", "d/c"}
}

// namesOf returns the names that Show of the realm gives at the root.
func (f *realLinker) namesOf(t *testing.T, realm string) []string {
	t.Helper()
	body := `{}`
	if realm != "" {
		body = `{"realm":"` + realm + `"}`
	}
	var out []string
	services, _ := f.call(t, "/sys/realm/Show", body)["services"].([]any)
	for _, s := range services {
		out = append(out, strings.TrimPrefix(s.(map[string]any)["name"].(string), "/"))
	}
	return out
}

// explained is what Explain says of the path of the realm: the server, as
// serverOf writes it, or "set", or "".
func (f *realLinker) explained(t *testing.T, realm, path string) string {
	t.Helper()
	in, _ := json.Marshal(map[string]string{"realm": realm, "path": "/" + path})
	status, answer := f.post("/sys/realm/Explain", string(in))
	var out struct{ End, Realm, Daemon, Task, Name string }
	if status != http.StatusOK || json.Unmarshal(answer, &out) != nil {
		return ""
	}
	switch {
	case out.End == "set":
		return "set"
	case out.End != "server":
		return ""
	case out.Daemon == "" && out.Task == "":
		return "^/" + out.Name
	case out.Realm == "":
		return "/" + out.Name
	}
	return "/" + out.Realm + "/" + out.Name
}

// Each bind of the tree that Explain takes to a server, by itself or with
// parts after it, is in "held by" of that server, and "held by" has no other.
func TestHeldByAgreesWithExplain(t *testing.T) {
	f := newRealLinker(t)
	realms := f.tree(t)
	want := map[string][]string{}
	var sets [][2]string
	for _, realm := range realms {
		for _, name := range f.namesOf(t, realm) {
			switch server := f.explained(t, realm, name); server {
			case "":
			case "set":
				sets = append(sets, [2]string{realm, name})
			default:
				want[server] = append(want[server], realm+" "+name)
			}
		}
	}
	// A bind of a set holds each server below the set.
	for server := range want {
		parts := strings.Split(strings.TrimLeft(server, "^/"), "/")
		for _, set := range sets {
			for i := range parts {
				path := set[1] + "/" + strings.Join(parts[i:], "/")
				if f.explained(t, set[0], path) == server {
					want[server] = append(want[server], set[0]+" "+path)
				}
			}
		}
	}
	for _, server := range []string{"/svc/notes", "/atrt/bsky/read", "/peers/apple", "^/anthropic", "/team/box", "/svc/job", "/atrt/read", "/peers/apple/notes", "/svc/hid", "/d/b"} {
		if len(want[server]) < 2 {
			t.Fatalf("Explain takes %q binds to %s: the tree has not the case", want[server], server)
		}
	}
	s, err := newClient(f.root).readSides(context.Background(), "", func(s *sides) []string { return slices.Collect(maps.Keys(want)) })
	if err != nil {
		t.Fatal(err)
	}
	if s.missing != 0 {
		t.Errorf("%d realms missing", s.missing)
	}
	for server, holders := range want {
		var got []string
		for _, h := range s.holders(server) {
			got = append(got, h.realm+" "+h.path)
		}
		slices.Sort(got)
		slices.Sort(holders)
		if holders = slices.Compact(holders); !slices.Equal(got, holders) {
			t.Errorf("%s is held by\n%q\nwant\n%q", server, got, holders)
		}
		// The server of each bind is the one that Explain gives.
		for _, h := range holders {
			realm, path, _ := strings.Cut(h, " ")
			if names := f.namesOf(t, realm); !slices.Contains(names, path) {
				continue
			}
			if got, ok := s.serverOf(realm, path); !ok || got != server {
				t.Errorf("the server of %q is %q, %t, want %q", h, got, ok, server)
			}
		}
	}
}

// At a task's socket, "held by" names the task's realm and the realms below it
// alone.
func TestHeldByAtATasksSocketNamesTheRealmsOfTheCaller(t *testing.T) {
	f := newRealLinker(t)
	f.tree(t)
	id := f.call(t, "/sys/task/Spawn", `{"realm":"team","image":"img"}`)["id"].(string)
	s, err := newClient(filepath.Join(f.realm, id, "sealab.sock")).readSides(context.Background(), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	server, ok := s.serverOf("", "one")
	if !ok {
		t.Fatal("the name one has no server")
	}
	var got []string
	for _, h := range s.holders(server) {
		got = append(got, h.realm+" "+h.path)
	}
	slices.Sort(got)
	if want := []string{" one", "sub in", "sub/leaf n"}; !slices.Equal(got, want) {
		t.Errorf("held by %q, want %q", got, want)
	}
	if got, want := s.note(), "of your realms alone"; got != want {
		t.Errorf("the note is %q, want %q", got, want)
	}
}

// At a task's socket, two paths through one set from above are two servers when
// their names differ.
func TestHeldByAtATasksSocketTellsTheNamesOfASetFromAbove(t *testing.T) {
	f := newRealLinker(t)
	f.tree(t)
	f.call(t, "/sys/task/NewDaemon", `{"name":"api2","realm":"atrt/bsky","image":"img","args":["run"],"serve":["write"]}`)
	f.call(t, "/sys/realm/New", `{"name":"team/reader","bind":{"/bsky/read":"/bsky/read"}}`)
	f.call(t, "/sys/realm/New", `{"name":"team/writer","bind":{"/bsky/write":"/bsky/write"}}`)
	id := f.call(t, "/sys/task/Spawn", `{"realm":"team","image":"img"}`)["id"].(string)
	s, err := newClient(filepath.Join(f.realm, id, "sealab.sock")).readSides(context.Background(), "", func(s *sides) []string {
		server, _ := s.serverOf("writer", "bsky/write")
		return []string{server}
	})
	if err != nil {
		t.Fatal(err)
	}
	server, ok := s.serverOf("writer", "bsky/write")
	if !ok {
		t.Fatal("the name bsky/write of writer has no server")
	}
	var got []string
	for _, h := range s.holders(server) {
		got = append(got, h.realm+" "+h.path)
	}
	slices.Sort(got)
	if want := []string{" bsky/write", "sub all/write", "writer bsky/write"}; !slices.Equal(got, want) {
		t.Errorf("held by %q, want %q", got, want)
	}
}

// At a task's socket, "held by" has the caller's own names of a server that the
// caller's realm serves, and leaves out a longer bind that leads above the
// caller.
func TestHeldByAtATasksSocketHasTheServersOfTheCallersRealm(t *testing.T) {
	f := newRealLinker(t)
	f.tree(t)
	f.call(t, "/sys/task/Spawn", `{"realm":"team","image":"img","serve":["work"]}`)
	f.call(t, "/sys/realm/Bind", `{"realm":"team/sub","bind":{"/w":"/work"}}`)
	f.call(t, "/sys/realm/New", `{"name":"team/kid","images":{"img":"img"}}`)
	f.call(t, "/sys/task/NewDaemon", `{"name":"pad","realm":"team/kid","image":"img","args":["run"],"serve":["n"]}`)
	f.call(t, "/sys/realm/Bind", `{"realm":"team","bind":{"/k":"./kid"}}`)
	f.call(t, "/sys/realm/New", `{"name":"team/far","bind":{"/b":"/k","/b/n":"/model"}}`)
	// A local name that a daemon of the caller's realm serves.
	f.call(t, "/sys/task/NewDaemon", `{"name":"guard","realm":"team","image":"img","args":["run"],"serve":["guard"],"local":true}`)
	f.call(t, "/sys/realm/Bind", `{"realm":"team","bind":{"/g":"./guard"}}`)
	f.call(t, "/sys/realm/New", `{"name":"team/girl","bind":{"/g":"/g"}}`)
	// A name from above that has the path of a name of a realm below.
	f.call(t, "/sys/realm/New", `{"name":"team/pen","images":{"img":"img"}}`)
	f.call(t, "/sys/task/NewDaemon", `{"name":"ink","realm":"team/pen","image":"img","args":["run"],"serve":["notes"]}`)
	f.call(t, "/sys/realm/Bind", `{"realm":"team","bind":{"/pn":"./pen/notes"}}`)
	f.call(t, "/sys/realm/Bind", `{"bind":{"/pennotes":"./svc/notes"}}`)
	f.call(t, "/sys/realm/Bind", `{"realm":"team","bind":{"/pen/notes":"/pennotes"}}`)
	id := f.call(t, "/sys/task/Spawn", `{"realm":"team","image":"img"}`)["id"].(string)
	servers := []string{"/box", "/work", "/kid/n", "/guard", "/pen/notes"}
	s, err := newClient(filepath.Join(f.realm, id, "sealab.sock")).readSides(context.Background(), "", func(*sides) []string { return servers })
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range [][]string{
		{" box", " mine", "sub box", "sub mine", "sub/leaf b"},
		{" work", "sub w"},
		{" k/n", "kid n"},
		{" g", "girl g"},
		{" pn", "pen notes"},
	} {
		var got []string
		for _, h := range s.holders(servers[i]) {
			got = append(got, h.realm+" "+h.path)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s is held by %q, want %q", servers[i], got, want)
		}
	}
	for name, want := range map[string]string{"box": "/box", "work": "/work"} {
		if got, _ := s.serverOf("", name); got != want {
			t.Errorf("the server of %s is %q, want %q", name, got, want)
		}
	}
}
