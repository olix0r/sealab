package linker

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/service"
)

// runnerLike answers every path of both of the Runner's services on one
// handler, as the Runner's socket does: whatever reaches it can call Write.
func runnerLike() (http.Handler, *[]string) {
	var seen []string
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.EscapedPath())
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			io.WriteString(w, description(strings.TrimPrefix(r.URL.EscapedPath(), "/")))
			return
		}
		io.WriteString(w, `{}`)
	}), &seen
}

// The Runner's services are the Linker's own. No realm reaches them: not the
// host's socket, not a task, and not through the tree.
func TestNoRealmReachesTheRunner(t *testing.T) {
	read, seen := runnerLike()
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) { c.Read = read })
	root := rootCaller(l)
	child := socketCaller(socketOf(dir, startTask(t, root, spawning)))
	for name, c := range map[string]caller{"the host's socket": root, "a task": child} {
		for _, path := range []string{"/" + writeService, "/" + writeService + "/Stop", "/" + writeService + "/Start", "/" + readService, "/" + readService + "/List", "/" + readService + "/Output"} {
			for _, method := range []string{"GET", "POST"} {
				if method == "GET" && strings.Count(path, "/") > 1 {
					continue
				}
				wantCodeOf(t, mustCall(t, c, method, path, `{"id":"abcdefgh"}`), http.StatusNotFound, service.NotFound)
			}
		}
		r := readRoot(t, mustCall(t, c, "GET", "/", ""))
		if slices.Contains(r.names(), writeService) || slices.Contains(r.names(), readService) {
			t.Errorf("%s lists %v", name, r.names())
		}
		for _, svc := range []string{writeService, readService} {
			wantCodeOf(t, mustCall(t, c, "POST", realmSvc+"/New", `{"name":"x","bind":["/`+svc+`"]}`), http.StatusNotFound, service.NotFound)
		}
	}
	if len(*seen) != 0 {
		t.Fatalf("a request reached the Runner: %v", *seen)
	}
}

func TestARestartKeepsARealmWhoseServiceIsGone(t *testing.T) {
	fr := newFakeRunner()
	l1, dir := newTestLinker(t, fr, nil)
	a := startTask(t, rootCaller(l1), `["/`+RealmService+`","/`+TaskService+`","/`+serviceA+`"]`)
	b := startTaskBelow(t, socketCaller(socketOf(dir, a)), `["/`+serviceA+`"]`)
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	relink(t, fr, l1, func(c *Config) { c.system = hostOf(nil) })
	for _, id := range []string{a, b} {
		wantOpen(t, dir, id)
		c := socketCaller(socketOf(dir, id))
		if got := readRoot(t, mustCall(t, c, "GET", "/", "")).names(); slices.Contains(got, serviceA) {
			t.Fatalf("a bind with no server has an entry: %v", got)
		}
		wantCodeOf(t, mustCall(t, c, "POST", "/"+serviceA+"/Call", `{}`), http.StatusServiceUnavailable, service.Unavailable)
	}
	if got := fr.stopped(); len(got) != 0 {
		t.Fatalf("the Runner stopped %v", got)
	}
}

// No realm is bound the Runner's Write. A record that names it anyway
// restores, and the name leads to nothing: no service of the system has a name
// that starts with sealab, and the Runner's services are in no table.
func TestARecordThatNamesTheRunnersWriteRestoresAndTheNameLeadsToNothing(t *testing.T) {
	fr := newFakeRunner()
	l1, dir := newTestLinker(t, fr, nil)
	tk := startTask(t, rootCaller(l1), `["/`+serviceA+`"]`)
	a := realmOfTask(t, l1, tk)
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(recordFile(l1, a))
	if err != nil {
		t.Fatal(err)
	}
	rec, err := parseRecord(data, a)
	if err != nil {
		t.Fatal(err)
	}
	rec.Services[writeService] = writeService
	if err := l1.writeRecord(rec); err != nil {
		t.Fatal(err)
	}
	l2 := relink(t, fr, l1, nil)
	l2.cascade.Wait()
	wantOpen(t, dir, tk)
	wantCodeOf(t, mustCall(t, socketCaller(socketOf(dir, tk)), "POST", "/"+writeService+"/Stop", `{"id":"abcdefgh"}`), http.StatusServiceUnavailable, service.Unavailable)
}

// A service of the system states its protocol in its own description, and the
// listing carries it, and so does the listing of each of the system's
// services. A description whose protocol is a string that is no reference, a
// null or a number is refused, and its entry has an error and no protocol.
func TestTheListingCarriesTheProtocolThatAServiceOfTheHostStates(t *testing.T) {
	const proto = "example.org/echo/v1"
	withProtocol := func(name, p string) string {
		return `{"service":"` + name + `","protocol":` + p + `,"description":"x","endpoints":[]}`
	}
	h := hostOf(map[string]http.Handler{
		serviceA:      stating(serviceA, proto),
		"test.None":   answering("test.None"),
		"test.Bad":    describing("test.Bad", withProtocol("test.Bad", `"not a protocol"`)),
		"test.Null":   describing("test.Null", withProtocol("test.Null", `null`)),
		"test.Number": describing("test.Number", withProtocol("test.Number", `1`)),
	})
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) { c.system = h })
	r := readRoot(t, mustCall(t, rootCaller(l), "GET", "/", ""))
	var got string
	if err := json.Unmarshal(r.entry(t, serviceA)["protocol"], &got); err != nil || got != proto {
		t.Fatalf("the entry of %s has the protocol %q, want %q", serviceA, got, proto)
	}
	if _, ok := r.entry(t, "test.None")["protocol"]; ok {
		t.Fatalf("a service that states no protocol has one: %v", r.entry(t, "test.None"))
	}
	for _, name := range []string{"test.Bad", "test.Null", "test.Number"} {
		e := r.entry(t, name)
		if _, ok := e["error"]; !ok {
			t.Errorf("the entry of %s is %v, want an error", name, e)
		}
		if _, ok := e["protocol"]; ok {
			t.Errorf("the entry of %s has a protocol: %v", name, e)
		}
	}
	for name, want := range map[string]string{sysRealm: "sealab.olix0r.net/realm/v1", sysTask: "sealab.olix0r.net/task/v1"} {
		if err := json.Unmarshal(r.entry(t, name)["protocol"], &got); err != nil || got != want {
			t.Errorf("the entry of %s has the protocol %q, want %q", name, got, want)
		}
	}

	// A realm's listing carries it too, and a name that is gone has none.
	id := startTask(t, rootCaller(l), `{"/anthropic":"/`+serviceA+`"}`)
	child := socketCaller(socketOf(dir, id))
	if err := json.Unmarshal(readRoot(t, mustCall(t, child, "GET", "/", "")).entry(t, "anthropic")["protocol"], &got); err != nil || got != proto {
		t.Fatalf("the child's entry has the protocol %q", got)
	}
	h.set(nil)
	if got := readRoot(t, mustCall(t, child, "GET", "/", "")).names(); slices.Contains(got, "anthropic") {
		t.Fatalf("a name whose service is gone has an entry: %v", got)
	}
}

// serveSocket serves h at path until the returned function or the end of the
// test. The socket goes when it stops.
func serveSocket(t *testing.T, path string, h http.Handler) func() {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	ln := listenPacket(t, path)
	go packetServer(ln, h, nil)
	stop := func() {
		ln.Close()
		os.Remove(path)
	}
	t.Cleanup(stop)
	return stop
}
