package top

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"sealab/internal/rex"
)

// taskScreen runs the view of the task id on a simulation screen until the
// end of the test.
func taskScreen(t *testing.T, socket, id string) (tcell.SimulationScreen, <-chan error) {
	t.Helper()
	return viewScreen(t, socket, rex.View{Kind: rex.Task, ID: id})
}

// viewScreen runs the view v on a simulation screen of 140 by 30 until the
// end of the test.
func viewScreen(t *testing.T, socket string, v rex.View) (tcell.SimulationScreen, <-chan error) {
	t.Helper()
	return sizedView(t, socket, v, 140, 30)
}

// sizedView runs the view v on a simulation screen of width by height until
// the end of the test.
func sizedView(t *testing.T, socket string, v rex.View, width, height int, opts ...Option) (tcell.SimulationScreen, <-chan error) {
	t.Helper()
	sim := initialized(width, height)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	ended := make(chan struct{})
	go func() {
		done <- RunView(ctx, socket, sim, v, opts...)
		close(ended)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-ended:
		case <-time.After(5 * time.Second):
			t.Error("the view did not end")
		}
	})
	return sim, done
}

func running(id string) (int, string) {
	return 200, `{"id":"` + id + `","label":"lead","realm":"team","image":"docker.io/library/ubuntu:24.04","word":"base","state":"running","memory_bytes":16777216,"cpu_usec":2000000}`
}

// The view shows what Show gives, and the stream of the task's path. It
// reads the lists once, and Show again and again.
func TestTheViewOfATaskShowsTheTaskAndItsStream(t *testing.T) {
	h := teamHost()
	h.show = running
	socket := serveHost(t, h)
	sim, _ := taskScreen(t, socket, "tttt0001")
	wait(t, sim, "tttt0001")
	wait(t, sim, "lead")
	wait(t, sim, "team")
	wait(t, sim, "base=docker.io/library/ubuntu:24.04")
	wait(t, sim, "running")
	wait(t, sim, "memory 16.0 MiB, processor time 0:00:02")
	waitFor(t, "a Follow of the task's path", func() bool { return len(h.follows()) == 1 && h.follows()[0] == "/rrrr0001/tttt0001 traces" })
	h.feed <- exportLine("/rrrr0001/tttt0001", span("a call", 5, ""))
	wait(t, sim, "5ms", "a call")
	waitFor(t, "more than two reads of Show", func() bool { h.mu.Lock(); defer h.mu.Unlock(); return len(h.shows) > 2 })
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.taskLists != 1 {
		t.Errorf("the view read the list of the tasks %d times, want 1", h.taskLists)
	}
	for _, l := range text(sim) {
		if strings.Contains(l, "realms and tasks") {
			t.Errorf("the view of a task shows the tree: %q", l)
		}
	}
}

// A task that ended is read no more, and its stream goes on.
func TestTheViewOfATaskThatEndedReadsShowNoMore(t *testing.T) {
	h := teamHost()
	h.show = func(id string) (int, string) {
		return 200, `{"id":"` + id + `","realm":"team","image":"i","state":"failed","exit_code":3,"reason":"self"}`
	}
	socket := serveHost(t, h)
	sim, _ := taskScreen(t, socket, "tttt0001")
	wait(t, sim, "failed", "status 3", "by itself")
	time.Sleep(5 * pollEvery)
	h.mu.Lock()
	n := len(h.shows)
	h.mu.Unlock()
	if n != 1 {
		t.Errorf("the view read Show %d times for a task that had ended, want 1", n)
	}
	waitFor(t, "a Follow", func() bool { return len(h.follows()) == 1 })
	h.feed <- exportLine("/rrrr0001/tttt0001", span("late", 7, ""))
	wait(t, sim, "7ms", "late")
}

// A task that is removed keeps what the view shows, and the view says so and
// reads Show no more.
func TestTheViewOfARemovedTaskKeepsWhatItShowsAndSaysSo(t *testing.T) {
	h := teamHost()
	var gone bool
	h.show = func(id string) (int, string) {
		if gone {
			return 404, `{"code":"not_found","message":"no task"}`
		}
		return running(id)
	}
	socket := serveHost(t, h)
	sim, _ := taskScreen(t, socket, "tttt0001")
	wait(t, sim, "running")
	h.mu.Lock()
	gone = true
	h.mu.Unlock()
	wait(t, sim, "removed")
	wait(t, sim, "base=docker.io/library/ubuntu:24.04")
	wait(t, sim, "16.0 MiB")
	h.mu.Lock()
	n := len(h.shows)
	h.mu.Unlock()
	time.Sleep(5 * pollEvery)
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.shows) != n {
		t.Errorf("the view read Show %d more times after not_found", len(h.shows)-n)
	}
}

// With no read service the view says why it has no stream.
func TestTheViewOfATaskWithNoReadServiceSaysWhy(t *testing.T) {
	h := teamHost()
	h.read = ""
	h.show = running
	sim, _ := taskScreen(t, serveHost(t, h), "tttt0001")
	wait(t, sim, "no stream: no read service answers at this socket")
}

// Esc in the detail of a span goes back to the stream, and q ends the view.
func TestTheViewOfATaskTakesEnterEscAndQ(t *testing.T) {
	h := teamHost()
	h.show = running
	sim, done := taskScreen(t, serveHost(t, h), "tttt0001")
	wait(t, sim, "running")
	waitFor(t, "a Follow", func() bool { return len(h.follows()) == 1 })
	h.feed <- exportLine("/rrrr0001/tttt0001", span("claude_code.tool", 40, `"attributes":[{"key":"tool_name","value":{"stringValue":"Bash"}}]`))
	wait(t, sim, "claude_code.tool")
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "tool_name = Bash")
	key(sim, tcell.KeyEscape, 0)
	waitFor(t, "the detail goes", func() bool {
		for _, l := range text(sim) {
			if strings.Contains(l, "tool_name") {
				return false
			}
		}
		return true
	})
	key(sim, tcell.KeyRune, 'q')
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(5 * time.Second):
		t.Error("q does not end the view")
	}
}
