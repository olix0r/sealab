package linker

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// protocolOf returns the protocol that Show of realm gives for name, or "".
func protocolOf(t *testing.T, f *serveFixture, realm, name string) string {
	t.Helper()
	p, _ := nameEntryOf(t, showOf(t, rootCaller(f.l), realm), name)["protocol"].(string)
	return p
}

// Show of a realm whose daemon is live and has bound no socket logs the name
// that the realm holds, and never the Linker's own form of it.
func TestAShowOfAServedNameWithNoSocketLogsTheHeldName(t *testing.T) {
	f := newServeFixture(t)
	f.wired(t)
	f.daemonLive(t, f.daemon)
	for _, c := range []struct{ realm, name string }{{"a/b", "inbox"}, {"a", "bot"}} {
		if p := protocolOf(t, f, c.realm, c.name); p != "" {
			t.Errorf("Show of %s gives the protocol %q for %s, want none", c.realm, p, c.name)
		}
	}
	leaks(t, "the log", f.log.String())
	var reasons []string
	for _, line := range logLines(t, f.log, "no description") {
		reasons = append(reasons, line["reason"].(string))
	}
	if want := "the program that serves inbox does not answer"; !strings.Contains(strings.Join(reasons, "\n"), want) {
		t.Errorf("the log gives the reasons %q, want %q", reasons, want)
	}
}

// Show keeps the description that it fetched while the task of the daemon is
// the same task, and dials again when the task changes.
func TestAShowKeepsTheDescriptionOfAServedNameWhileTheTaskStays(t *testing.T) {
	f := newServeFixture(t)
	f.wired(t)
	s := f.bind(t, f.daemon, "inbox", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, describes)
	}))
	for i := range 3 {
		if p := protocolOf(t, f, "a/b", "inbox"); p != "x.example/inbox/v1" {
			t.Fatalf("Show %d gives the protocol %q", i, p)
		}
	}
	if n := s.accepts.Load(); n != 1 {
		t.Errorf("three Show calls made %d dials, want 1", n)
	}
	// The task ends, and the daemon starts another after its first wait.
	starts := func() int { return strings.Count(strings.Join(f.fr.callLog(), "\n"), "Start ") }
	before := starts()
	f.fr.mu.Lock()
	var old string
	for id, a := range f.fr.runs {
		if strings.HasSuffix(a.run.Parent, f.daemon) || a.run.Parent == f.daemon {
			old = id
		}
	}
	f.fr.mu.Unlock()
	if old == "" {
		t.Fatal("the Runner holds no task of the daemon")
	}
	endRun(f.fr, old, "exited", nil)
	if err := f.l.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return starts() > before })
	s2 := f.bind(t, f.daemon, "inbox", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, describes)
	}))
	if p := protocolOf(t, f, "a/b", "inbox"); p != "x.example/inbox/v1" {
		t.Errorf("Show after the task changed gives the protocol %q", p)
	}
	if n := s2.accepts.Load(); n != 1 {
		t.Errorf("the next Show after the task changed made %d dials, want 1", n)
	}
}

// After a fetch that failed, Show answers at once with no protocol and dials
// no more for 30 seconds.
func TestAShowDialsNoMoreSoonAfterAFailedFetch(t *testing.T) {
	f := newServeFixture(t)
	f.wired(t)
	f.daemonLive(t, f.daemon)
	clk := newFakeClock()
	f.l.root.clock = clk
	if p := protocolOf(t, f, "a/b", "inbox"); p != "" {
		t.Fatalf("Show with no socket gives the protocol %q", p)
	}
	s := f.bind(t, f.daemon, "inbox", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, describes)
	}))
	start := time.Now()
	if p := protocolOf(t, f, "a/b", "inbox"); p != "" {
		t.Errorf("the second Show gives the protocol %q, want none", p)
	}
	if d := time.Since(start); d > 100*time.Millisecond {
		t.Errorf("the second Show took %v", d)
	}
	if n := s.accepts.Load(); n != 0 {
		t.Errorf("the second Show made %d dials, want none", n)
	}
	clk.advance(31 * time.Second)
	if p := protocolOf(t, f, "a/b", "inbox"); p != "x.example/inbox/v1" {
		t.Errorf("Show 31 seconds after the failure gives the protocol %q", p)
	}
}

// While a fetch of a served name is under way, Show answers at once with no
// protocol for that name and starts no second fetch.
func TestAShowStartsNoSecondFetchWhileOneIsUnderWay(t *testing.T) {
	f := newServeFixture(t)
	f.wired(t)
	release := make(chan struct{})
	var hung atomic.Bool
	hung.Store(true)
	s := f.bind(t, f.daemon, "inbox", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hung.Load() {
			<-release
		}
		io.WriteString(w, describes)
	}))
	t.Cleanup(func() { close(release) })
	f.l.describeTimeout = 2 * time.Second
	f.l.root.describeTimeout = 2 * time.Second
	first := make(chan string, 1)
	go func() { first <- protocolOf(t, f, "a/b", "inbox") }()
	waitFor(t, func() bool { return s.accepts.Load() == 1 })
	start := time.Now()
	if p := protocolOf(t, f, "a/b", "inbox"); p != "" {
		t.Errorf("Show during the fetch gives the protocol %q, want none", p)
	}
	if d := time.Since(start); d > 100*time.Millisecond {
		t.Errorf("Show during the fetch took %v", d)
	}
	if n := s.accepts.Load(); n != 1 {
		t.Errorf("Show during the fetch made %d dials in all, want 1", n)
	}
	hung.Store(false)
	<-first
}

// A task of a realm that holds a served name from above reads the protocol of
// the name in Show of its own realm and of a realm below that it lent the name
// to. No answer and no log line holds the token.
func TestAShowOfANameThatTheBaseHoldsFromAboveGivesTheProtocol(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	c := newNamed(t, root, `{"name":"a/b/c"}`)
	d := newNamed(t, root, `{"name":"a/b/c/d"}`)
	with := func(id, name string, set map[string]string) map[string]any {
		rec := readRecordMap(t, f.l, id)
		services, _ := rec["services"].(map[string]any)
		out := map[string]any{name: name}
		for k, v := range services {
			out[k] = v
		}
		for k, v := range set {
			out[k] = v
		}
		return map[string]any{"services": out}
	}
	f.restart(t, map[string]map[string]any{
		f.daemon: {"serve": []string{"inbox"}},
		f.a:      with(f.a, RealmService, nil),
		f.b:      with(f.b, RealmService, nil),
		c:        with(c, RealmService, map[string]string{"inbox": "inbox"}),
		d:        {"services": map[string]string{"inbox": "inbox"}},
	})
	s := f.bind(t, f.daemon, "inbox", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, describes)
	}))
	task := socketCaller(socketOf(f.dir, spawnIn(t, rootCaller(f.l), `{"realm":"a/b/c","image":"img"}`)))
	for _, ref := range []string{"", "d"} {
		shown := callOK(t, task, realmSvc+"/Show", `{"realm":"`+ref+`"}`)
		if p, _ := nameEntryOf(t, shown, "inbox")["protocol"].(string); p != "x.example/inbox/v1" {
			t.Errorf("Show of %q gives the protocol %q for inbox", ref, p)
		}
		leaks(t, "the answer of Show of "+ref, fmt.Sprint(shown))
	}
	if s.accepts.Load() == 0 {
		t.Error("no dial reached the server")
	}
	leaks(t, "the log", f.log.String())
}

// servingTask names the newest live task of the daemon, whichever id sorts
// first: an old task that is stopping and a new one that has started do not
// swap the pick.
func TestTheServingTaskIsTheNewestLiveTaskWhateverTheIds(t *testing.T) {
	for _, id := range []string{"00000000", "zzzzzzzz"} {
		t.Run(id, func(t *testing.T) {
			f := newServeFixture(t)
			f.wired(t)
			f.daemonLive(t, f.daemon)
			token := "@" + f.b + ":inbox"
			f.l.mu.Lock()
			old := f.l.liveTasksLocked(f.l.realms[f.daemon])[0]
			old.rec.StartedAt = time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
			f.l.realms[id] = &child{id: id, path: old.path, parent: old.parent, held: old.held, rec: record{ID: id, StartedAt: old.rec.StartedAt.Add(time.Second)}}
			f.l.mu.Unlock()
			if got, _ := servingTask(f.l, token); got != id {
				t.Errorf("servingTask gives %q, want the newer task %q", got, id)
			}
		})
	}
}

// A task that the daemon's task runs does not become the serving task, even
// when it is newer.
func TestTheServingTaskIsATaskOfTheDaemonAndNotOneBelowIt(t *testing.T) {
	f := newServeFixture(t)
	f.wired(t)
	f.daemonLive(t, f.daemon)
	token := "@" + f.b + ":inbox"
	f.l.mu.Lock()
	old := f.l.liveTasksLocked(f.l.realms[f.daemon])[0]
	old.rec.StartedAt = time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	below, err := old.path.Child("helper01")
	if err != nil {
		t.Fatal(err)
	}
	f.l.realms["helper01"] = &child{id: "helper01", path: below, parent: old, held: old.held, rec: record{ID: "helper01", StartedAt: old.rec.StartedAt.Add(time.Second)}}
	f.l.mu.Unlock()
	if got, _ := servingTask(f.l, token); got != old.id {
		t.Errorf("servingTask gives %q, want the daemon's task %q", got, old.id)
	}
}

// A change of the daemon's task makes a fetch at once, though a fetch of the
// task before it failed less than 30 seconds ago.
func TestAShowDialsAgainWhenTheTaskChangesAfterAFailedFetch(t *testing.T) {
	f := newServeFixture(t)
	f.wired(t)
	f.daemonLive(t, f.daemon)
	f.l.root.clock = newFakeClock()
	if p := protocolOf(t, f, "a/b", "inbox"); p != "" {
		t.Fatalf("Show with no socket gives the protocol %q", p)
	}
	starts := func() int { return strings.Count(strings.Join(f.fr.callLog(), "\n"), "Start ") }
	before := starts()
	f.fr.mu.Lock()
	var old string
	for id, a := range f.fr.runs {
		if a.run.Parent == f.daemon || strings.HasSuffix(a.run.Parent, f.daemon) {
			old = id
		}
	}
	f.fr.mu.Unlock()
	if old == "" {
		t.Fatal("the Runner holds no task of the daemon")
	}
	endRun(f.fr, old, "exited", nil)
	if err := f.l.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return starts() > before })
	s := f.bind(t, f.daemon, "inbox", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, describes)
	}))
	if p := protocolOf(t, f, "a/b", "inbox"); p != "x.example/inbox/v1" {
		t.Errorf("Show after the task changed gives the protocol %q", p)
	}
	if n := s.accepts.Load(); n != 1 {
		t.Errorf("Show after the task changed made %d dials, want 1", n)
	}
}
