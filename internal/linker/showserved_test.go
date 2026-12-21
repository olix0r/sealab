package linker

import (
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
