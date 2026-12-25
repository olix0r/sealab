package top

import (
	"context"
	"net"
	"net/http"
	"net/http/httputil"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/rex"
)

// asksAtMost sets the bound of one read of the holders for the test. Call it
// before a view starts: the view ends before the bound goes back.
func asksAtMost(t *testing.T, n int) {
	t.Helper()
	old := maxAsks
	maxAsks = n
	t.Cleanup(func() { maxAsks = old })
}

// deepTree makes realms below t, one below the other, each with several names
// for one set, so that the paths below the sets grow with the depth.
func (f *realLinker) deepTree(t *testing.T) {
	t.Helper()
	f.call(t, "/sys/realm/Bind", `{"images":{"img":"localhost/img"}}`)
	const lent = `"/sys/realm":"/sys/realm","/sys/task":"/sys/task"`
	f.call(t, "/sys/realm/New", `{"name":"t","images":{"img":"img"},"bind":{`+lent+`}}`)
	f.call(t, "/sys/realm/New", `{"name":"t/s","images":{"img":"img"}}`)
	for _, n := range []string{"x", "y"} {
		f.call(t, "/sys/task/NewDaemon", `{"name":"`+n+`","realm":"t/s","image":"img","args":["run"],"serve":["`+n+`"]}`)
	}
	f.call(t, "/sys/realm/Bind", `{"realm":"t","bind":{"/set":"./s"}}`)
	from := "/set"
	for _, realm := range []string{"t/r", "t/r/r", "t/r/r/r", "t/r/r/r/r"} {
		f.call(t, "/sys/realm/New", `{"name":"`+realm+`","images":{"img":"img"},"bind":{"/a":"`+from+`","/b":"`+from+`","/c":"`+from+`",`+lent+`}}`)
		from = "/a"
	}
}

// explainsAt returns a socket that passes each call to socket, and the count of
// the calls of Explain.
func explainsAt(t *testing.T, socket string) (string, *atomic.Int64) {
	t.Helper()
	to := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) { r.Out.URL.Scheme, r.Out.URL.Host = "http", "sealab" },
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		}},
	}
	var n atomic.Int64
	at := filepath.Join(filepath.Dir(socket), "counted.sock")
	ln, err := net.Listen("unix", at)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/Explain") {
			n.Add(1)
		}
		to.ServeHTTP(w, r)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return at, &n
}

// One read asks Explain of at most maxAsks paths, and says that it is not
// whole when a path is left to ask. A read that asks the last path is whole.
func TestOneReadOfTheHoldersAsksAtMostItsBound(t *testing.T) {
	for _, at := range []string{"host", "task"} {
		t.Run(at, func(t *testing.T) {
			f := newRealLinker(t)
			f.deepTree(t)
			socket, server := f.root, "/t/s/x"
			if at == "task" {
				id := f.call(t, "/sys/task/Spawn", `{"realm":"t","image":"img"}`)["id"].(string)
				socket, server = filepath.Join(f.realm, id, "sealab.sock"), "/s/x"
			}
			socket, calls := explainsAt(t, socket)
			read := func(bound int) (asked int, note string) {
				t.Helper()
				asksAtMost(t, bound)
				before := calls.Load()
				s, err := newClient(socket).readSides(context.Background(), "", func(*sides) []string { return []string{server} })
				if err != nil {
					t.Fatal(err)
				}
				return int(calls.Load() - before), s.note()
			}
			all, _ := read(1 << 20)
			if all < 100 {
				t.Fatalf("the tree has %d paths: it is too small for the test", all)
			}
			t.Logf("%d paths", all)
			// A bound among the names of Show, one among the paths below the
			// sets, and the last path but one.
			for _, bound := range []int{4, 50, all - 1} {
				n, note := read(bound)
				if n != bound {
					t.Errorf("the bound %d: %d calls", bound, n)
				}
				if !strings.HasPrefix(note, "not whole: over ") {
					t.Errorf("the bound %d: the note is %q", bound, note)
				}
			}
			if n, note := read(all); n != all || strings.Contains(note, "not whole") {
				t.Errorf("the bound %d: %d calls, the note %q", all, n, note)
			}
		})
	}
}

// The paths of bridgeHost are three: /peers/apple of the root, /us/cider of
// peers/apple and /far of press.

// The view of a service says first that its list is not whole, and the count
// of the section shows that there can be more.
func TestTheViewOfAServiceSaysThatItsHoldersAreNotWhole(t *testing.T) {
	asksAtMost(t, 1)
	h := bridgeHost()
	h.self = "tttt0001"
	sim, _ := sizedView(t, serveHost(t, h), rex.View{Kind: rex.Service, ID: "peers/apple"}, 80, 30)
	wait(t, sim, "held by   not whole: over 1 paths; of your realms alone")
	wait(t, sim, "held by", "1+  /, …")
}

// Explain was not asked of the name of the view: the view does not say that
// Explain names no server of it.
func TestAViewThatDidNotAskOfItsNameSaysThatTheReadStopped(t *testing.T) {
	asksAtMost(t, 0)
	sim, _ := sizedView(t, serveHost(t, bridgeHost()), rex.View{Kind: rex.Service, ID: "peers/apple"}, 80, 30)
	wait(t, sim, "held by   not whole: over 0 paths; the read stopped at its bound")
	screenLacks(t, sim, "Explain names no server")
}

// A line of serves ends its holders with "…", and gives no reason from a path
// that the read did not find.
func TestServesSaysThatItsHoldersAreNotWhole(t *testing.T) {
	for _, c := range []struct {
		bound int
		line  string
	}{
		{1, "./apple  daemon bridge  a set  held by /, …"},
		{0, "./apple  daemon bridge  -  held by …  the read stopped at its bound"},
	} {
		for _, local := range []bool{true, false} {
			asksAtMost(t, c.bound)
			h := bridgeHost()
			if !local {
				h.tasks = strings.Replace(h.tasks, `"local":true`, `"local":false`, 1)
			}
			sim, _ := sizedView(t, serveHost(t, h), appleRealm, 80, 30)
			wait(t, sim, "held by not whole: over")
			openServes(t, sim)
			wait(t, sim, c.line)
			screenLacks(t, sim, "leads to it")
		}
	}
}

// A read that asks the last path is whole, and a view marks nothing. The marks
// of a read that was not whole go away with a later one that is.
func TestTheMarksGoAwayWithAWholeRead(t *testing.T) {
	old := holdersEvery
	holdersEvery = 20 * time.Millisecond
	t.Cleanup(func() { holdersEvery = old })
	asksAtMost(t, 3)
	h := bridgeHost()
	shows := h.realmShow
	var less atomic.Bool
	h.realmShow = func(id string) (int, string) {
		if id == "rrrr0006" && !less.Load() {
			return 200, `{"id":"rrrr0006","name":"press","services":[{"name":"/far","source":"/peers/apple/apple"},{"name":"/zed","source":"/x"}]}`
		}
		return shows(id)
	}
	sim, _ := sizedView(t, serveHost(t, h), rex.View{Kind: rex.Service, ID: "peers/apple"}, 80, 30)
	wait(t, sim, "held by   not whole: over 3 paths")
	wait(t, sim, "held by", "2+  /, press, …")
	less.Store(true)
	wait(t, sim, "held by", "2  /, press")
	screenLacks(t, sim, "not whole")
	screenLacks(t, sim, "2+")
	screenLacks(t, sim, "press, …")
}

// A line that goes on below a server is no holder when a shorter path leads
// into the server. A read that did not ask that shorter path does not name the
// longer one.
func TestAReadThatIsNotWholeNamesNoPathThatOnlyFollowsAnUnaskedOne(t *testing.T) {
	h := bridgeHost()
	shows, explain := h.realmShow, h.explain
	h.realmShow = func(id string) (int, string) {
		if id == "rrrr0001" {
			return 200, `{"id":"rrrr0001","name":"team","services":[{"name":"/all","source":"/peers"},{"name":"/all/apple/pear","source":"/peers/apple/pear"}]}`
		}
		return shows(id)
	}
	h.explain = func(realm, path string) string {
		const apple = `{"steps":[],"end":"server","realm":"peers/apple","name":"apple","daemon":"bridge"`
		switch realm + " " + path {
		case "team /all/apple":
			return apple + `}`
		case "team /all/apple/pear":
			return apple + `,"rest":"pear"}`
		}
		return explain(realm, path)
	}
	socket := serveHost(t, h)
	// The bound of 5 takes each name of Show and no path below the set.
	for bound, want := range map[int][]string{5: {" peers/apple", "press far"}, 1000: {" peers/apple", "press far", "team all/apple", "team all/apple/apple"}} {
		asksAtMost(t, bound)
		s, err := newClient(socket).readSides(context.Background(), "", func(*sides) []string { return []string{"/peers/apple/apple"} })
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, h := range s.holders("/peers/apple/apple") {
			got = append(got, h.realm+" "+h.path)
		}
		if !slices.Equal(got, want) {
			t.Errorf("the bound %d: held by %q, want %q", bound, got, want)
		}
	}
}
