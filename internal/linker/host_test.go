package linker

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/host"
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
			wantCodeOf(t, mustCall(t, c, "POST", realmSvc+"/New", `{"name":"x","bind":["`+svc+`"]}`), http.StatusNotFound, service.NotFound)
		}
	}
	if len(*seen) != 0 {
		t.Fatalf("a request reached the Runner: %v", *seen)
	}
}

// A host that lists a name of the system's, or a name that starts with
// sealab in any case, serves none of them: the Linker takes the host's names
// through host.ValidName, whatever the host says. So no host can give a
// realm the Runner's Write, or a name that reads as one of the system's.
func TestTheHostGivesNoNameOfTheSystem(t *testing.T) {
	read, seen := runnerLike()
	h := testTable()
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) { c.Read = read; c.Services = h })
	names := []string{RealmService, TaskService, readService, writeService, "Sealab.runner.Write", "SEALAB.realm", "sealab.linker.Realm", "sealab.other", "sealab", "sealabx", "no..name"}
	for _, name := range names {
		h.put(name, read)
	}
	root := rootCaller(l)
	if got := readRoot(t, mustCall(t, root, "GET", "/", "")).names(); !slices.Equal(got, rootShows) {
		t.Fatalf("a host that lists the system's names gives the root %v", got)
	}
	child := socketCaller(socketOf(dir, startTask(t, root, spawning)))
	for _, c := range []caller{root, child} {
		for _, name := range []string{readService, writeService, "Sealab.runner.Write", "SEALAB.realm", "sealab.linker.Realm", "sealab.other", "sealabx"} {
			wantCodeOf(t, mustCall(t, c, "POST", "/"+name+"/Stop", `{"id":"abcdefgh"}`), http.StatusNotFound, service.NotFound)
		}
	}
	for _, name := range []string{readService, writeService, "Sealab.runner.Write", "sealabx"} {
		wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/New", `{"name":"x","bind":["`+name+`"]}`), http.StatusNotFound, service.NotFound)
	}
	if len(*seen) != 0 {
		t.Fatalf("a request reached the Runner's socket through a name of the host: %v", *seen)
	}
}

// The host's socket holds every service of the host and the system's three
// names; a realm holds the names that it was granted, and a name stays held
// while its service comes and goes.
func TestAServiceAddedChangedAndRemovedWhileARealmLives(t *testing.T) {
	h := testTable()
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) { c.Services = h })
	root := rootCaller(l)
	id := startTask(t, root, `["`+serviceA+`"]`)
	child := socketCaller(socketOf(dir, id))
	answer := func(c caller) string {
		a := mustCall(t, c, "POST", "/"+serviceA+"/Call", `{}`)
		return string(a.body)
	}
	if got := answer(child); !strings.Contains(got, `"service":"`+serviceA+`"`) {
		t.Fatalf("the child's call answered %s", got)
	}

	// Added: the host's socket holds it at once, and the realm does not.
	const serviceB = "test.B"
	h.put(serviceB, answering(serviceB))
	if got := readRoot(t, mustCall(t, root, "GET", "/", "")).names(); !slices.Equal(got, []string{sysRealm, sysTask, sysVersion, sysVolume, serviceA, serviceB}) {
		t.Fatalf("after an add the root lists %v", got)
	}
	wantCodeOf(t, mustCall(t, child, "POST", "/"+serviceB+"/Call", `{}`), http.StatusNotFound, service.NotFound)
	if got := readRoot(t, mustCall(t, child, "GET", "/", "")).names(); !slices.Equal(got, []string{serviceA}) {
		t.Fatalf("after an add the child lists %v", got)
	}

	// Changed: the realm's next call reaches the new handler.
	changed := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			io.WriteString(w, description(serviceA))
			return
		}
		io.WriteString(w, `{"changed":true}`)
	})
	h.set(map[string]http.Handler{serviceA: changed})
	if got := answer(child); got != `{"changed":true}` {
		t.Fatalf("after a change the child's call answered %s", got)
	}

	// Removed: the realm keeps the name, and a call answers unavailable.
	h.set(nil)
	wantCodeOf(t, mustCall(t, child, "POST", "/"+serviceA+"/Call", `{}`), http.StatusServiceUnavailable, service.Unavailable)
	readRoot(t, mustCall(t, child, "GET", "/", "")).wantUnavailable(t, serviceA)
	// The host's socket no longer holds it: a name of the host is what the
	// host has now.
	wantCodeOf(t, mustCall(t, root, "POST", "/"+serviceA+"/Call", `{}`), http.StatusNotFound, service.NotFound)
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/New", `{"name":"x","bind":["`+serviceA+`"]}`), http.StatusNotFound, service.NotFound)
	// The realm still holds the name.
	h.set(map[string]http.Handler{serviceA: answering(serviceA)})
	if got := answer(child); !strings.Contains(got, `"service":"`+serviceA+`"`) {
		t.Fatalf("after the service came back the child's call answered %s", got)
	}
}

func TestARestartKeepsARealmWhoseServiceIsGone(t *testing.T) {
	fr := newFakeRunner()
	l1, dir := newTestLinker(t, fr, nil)
	a := startTask(t, rootCaller(l1), `["`+RealmService+`","`+TaskService+`","`+serviceA+`"]`)
	b := startTaskBelow(t, socketCaller(socketOf(dir, a)), `["`+serviceA+`"]`)
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	relink(t, fr, l1, func(c *Config) { c.Services = hostOf(nil) })
	for _, id := range []string{a, b} {
		wantOpen(t, dir, id)
		c := socketCaller(socketOf(dir, id))
		readRoot(t, mustCall(t, c, "GET", "/", "")).wantUnavailable(t, serviceA)
		wantCodeOf(t, mustCall(t, c, "POST", "/"+serviceA+"/Call", `{}`), http.StatusServiceUnavailable, service.Unavailable)
	}
	if got := fr.stopped(); len(got) != 0 {
		t.Fatalf("the Runner stopped %v", got)
	}
}

// No realm is bound the Runner's Write. A record that names it anyway
// restores, and the name leads to nothing: no service of the host has a name
// that starts with sealab, and the Runner's services are in no table.
func TestARecordThatNamesTheRunnersWriteRestoresAndTheNameLeadsToNothing(t *testing.T) {
	fr := newFakeRunner()
	l1, dir := newTestLinker(t, fr, nil)
	tk := startTask(t, rootCaller(l1), `["`+serviceA+`"]`)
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

// A service of the host states its protocol in its own description, and the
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
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) { c.Services = h })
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
	id := startTask(t, rootCaller(l), `{"anthropic":"`+serviceA+`"}`)
	child := socketCaller(socketOf(dir, id))
	if err := json.Unmarshal(readRoot(t, mustCall(t, child, "GET", "/", "")).entry(t, "anthropic")["protocol"], &got); err != nil || got != proto {
		t.Fatalf("the child's entry has the protocol %q", got)
	}
	h.set(nil)
	e := readRoot(t, mustCall(t, child, "GET", "/", "")).entry(t, "anthropic")
	if _, ok := e["protocol"]; ok {
		t.Fatalf("the entry of a name whose service is gone has a protocol: %v", e)
	}
}

// serveSocket serves h at path until the returned function or the end of the
// test. The socket goes when it stops.
func serveSocket(t *testing.T, path string, h http.Handler) func() {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- service.ServeUnix(ctx, path, &http.Server{Handler: h}) }()
	stopped := false
	stop := func() {
		if !stopped {
			stopped = true
			cancel()
			<-done
		}
	}
	t.Cleanup(stop)
	for range 200 {
		if _, err := os.Stat(path); err == nil {
			return stop
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("no socket at %s", path)
	return nil
}

// The Linker finds a service of the host in its directory at each request,
// and keeps nothing of it: a service that appears is held by the host's
// socket at once, one whose program stops answers unavailable to a realm
// that holds its name, and one that returns answers that realm again.
func TestAServiceOfTheDirectoryAppearsGoesAndReturnsWhileARealmLives(t *testing.T) {
	services := filepath.Join(shortDir(t), "s")
	if err := os.Mkdir(services, 0o700); err != nil {
		t.Fatal(err)
	}
	d, err := host.OpenDir(services)
	if err != nil {
		t.Fatal(err)
	}
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) { c.Services = HostDir(d, nil) })
	root := rootCaller(l)
	const name = "team.anthropic"
	sock := filepath.Join(services, name, host.SocketName)
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/New", `{"name":"x","bind":{"anthropic":"`+name+`"}}`), http.StatusNotFound, service.NotFound)

	stop := serveSocket(t, sock, stating(name, "example.org/first/v1"))
	id := startTask(t, root, `{"anthropic":"`+name+`"}`)
	child := socketCaller(socketOf(dir, id))
	if got := pathSeen(t, mustCall(t, child, "POST", "/anthropic/Call", `{}`)); got != "/"+name+"/Call" {
		t.Fatalf("the service saw the path %s", got)
	}
	var protocol string
	json.Unmarshal(readRoot(t, mustCall(t, child, "GET", "/", "")).entry(t, "anthropic")["protocol"], &protocol)
	if protocol != "example.org/first/v1" {
		t.Fatalf("the protocol is %q", protocol)
	}

	// The program stops; its directory stays.
	stop()
	wantCodeOf(t, mustCall(t, child, "POST", "/anthropic/Call", `{}`), http.StatusServiceUnavailable, service.Unavailable)
	readRoot(t, mustCall(t, child, "GET", "/", "")).wantUnavailable(t, "anthropic")
	if got := readRoot(t, mustCall(t, root, "GET", "/", "")).names(); !slices.Contains(got, name) {
		t.Fatalf("the root lists %v, and not the service whose program stopped", got)
	}
	// Its directory goes: the realm keeps the name, and the root holds no such name.
	if err := os.Remove(filepath.Dir(sock)); err != nil {
		t.Fatal(err)
	}
	wantCodeOf(t, mustCall(t, child, "POST", "/anthropic/Call", `{}`), http.StatusServiceUnavailable, service.Unavailable)
	wantCodeOf(t, mustCall(t, root, "POST", "/"+name+"/Call", `{}`), http.StatusNotFound, service.NotFound)

	// It returns, as another program with another protocol.
	serveSocket(t, sock, stating(name, "example.org/second/v1"))
	if got := pathSeen(t, mustCall(t, child, "POST", "/anthropic/Call", `{}`)); got != "/"+name+"/Call" {
		t.Fatalf("after the return the service saw the path %s", got)
	}
	json.Unmarshal(readRoot(t, mustCall(t, child, "GET", "/", "")).entry(t, "anthropic")["protocol"], &protocol)
	if protocol != "example.org/second/v1" {
		t.Fatalf("after the return the protocol is %q", protocol)
	}
}

// A directory of the host's services that holds more entries than a listing
// reads gives no listing. The host's socket must say so, with an error that
// tells the operator what to do, and not answer with a listing that looks
// whole and lacks every service of the host. A call by name, GET /<service>
// and the listing of a realm below the root read no listing, and still work.
func TestAListingAboveTheBoundAnswersUnavailableAndACallByNameStillWorks(t *testing.T) {
	services := filepath.Join(shortDir(t), "s")
	if err := os.Mkdir(services, 0o700); err != nil {
		t.Fatal(err)
	}
	d, err := host.OpenDir(services)
	if err != nil {
		t.Fatal(err)
	}
	const name = "team.anthropic"
	serveSocket(t, filepath.Join(services, name, host.SocketName), stating(name, "example.org/first/v1"))
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) { c.Services = HostDir(d, nil) })
	root := rootCaller(l)
	id := startTask(t, root, `{"anthropic":"`+name+`"}`)
	for i := range host.MaxEntries {
		if err := os.WriteFile(filepath.Join(services, fmt.Sprintf("f%d", i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	for _, a := range []answer{
		mustCall(t, root, "GET", "/", ""),
		mustCall(t, root, "POST", realmSvc+"/Show", `{}`),
	} {
		wantCodeOf(t, a, http.StatusServiceUnavailable, service.Unavailable)
		var e struct{ Message string }
		json.Unmarshal(a.body, &e)
		for _, want := range []string{"more than 64 entries", services, "remove", "a call by name still reaches its service"} {
			if !strings.Contains(e.Message, want) {
				t.Errorf("the message %q does not say %q", e.Message, want)
			}
		}
	}

	if got := pathSeen(t, mustCall(t, root, "POST", "/"+name+"/Call", `{}`)); got != "/"+name+"/Call" {
		t.Fatalf("a call by name saw the path %s", got)
	}
	if a := mustCall(t, root, "GET", "/"+name, ""); a.status != http.StatusOK {
		t.Fatalf("GET /%s answered %d %s", name, a.status, a.body)
	}
	startTask(t, root, `{"anthropic":"`+name+`"}`)
	if got := callOK(t, root, realmSvc+"/Show", `{"realm":"`+realmOfTask(t, l, id)+`"}`)["services"].([]any); len(got) != 1 || got[0].(map[string]any)["to"] != name {
		t.Fatalf("Show of the realm: %v", got)
	}
	child := socketCaller(socketOf(dir, id))
	if got := readRoot(t, mustCall(t, child, "GET", "/", "")).names(); !slices.Equal(got, []string{"anthropic"}) {
		t.Fatalf("the child lists %v", got)
	}

	if err := os.Remove(filepath.Join(services, "f0")); err != nil {
		t.Fatal(err)
	}
	if got := readRoot(t, mustCall(t, root, "GET", "/", "")).names(); !slices.Contains(got, name) {
		t.Fatalf("at the bound the root lists %v", got)
	}
}
