package top

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"tangled.org/olix0r.net/sealab/internal/rex"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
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

// The view shows what Show gives, and the tree of the task's spans. It reads
// Show again and again, and the lists with each read of its traces.
func TestTheViewOfATaskShowsTheTaskAndItsSpans(t *testing.T) {
	h := tracesHost(map[string][]readapi.Span{traceA: agentTrace(leadPath, 0, 1, true)})
	h.tasks = strings.Replace(fourTasks, `"id":"tttt0001"`, `"id":"tttt0001","trace_id":"`+traceA+`"`, 1)
	socket := serveHost(t, h)
	sim, _ := taskScreen(t, socket, "tttt0001")
	wait(t, sim, "tttt0001")
	wait(t, sim, "lead")
	wait(t, sim, "team")
	wait(t, sim, "base=docker.io/library/ubuntu:24.04")
	wait(t, sim, "running")
	wait(t, sim, "memory 16.0 MiB, processor time 0:00:02")
	wait(t, sim, "claude_code.tool", "0.3s")
	waitFor(t, "more than two reads of Show", func() bool { h.mu.Lock(); defer h.mu.Unlock(); return len(h.shows) > 2 })
	for _, l := range text(sim) {
		if strings.Contains(l, "realms and tasks") {
			t.Errorf("the view of a task shows the tree: %q", l)
		}
	}
}

// A task that ended is read no more.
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

// With no read service the view says why it has no spans.
func TestTheViewOfATaskWithNoReadServiceSaysWhy(t *testing.T) {
	h := teamHost()
	h.read = ""
	h.show = running
	sim, _ := taskScreen(t, serveHost(t, h), "tttt0001")
	wait(t, sim, "no read service")
}

// Enter on a line of a task takes the screen with the view of the span, with
// no Rex, Esc gives the tree back, and q ends the view.
func TestTheViewOfATaskTakesEnterEscAndQ(t *testing.T) {
	h := tracesHost(map[string][]readapi.Span{traceA: agentTrace(leadPath, 0, 1, true)})
	h.tasks = strings.Replace(fourTasks, `"id":"tttt0001"`, `"id":"tttt0001","trace_id":"`+traceA+`"`, 1)
	h.byPath = map[string][]string{leadPath: {toolExport(leadPath, traceA, 12, "Bash", "go vet ./...")}}
	sim, done := taskScreen(t, serveHost(t, h), "tttt0001")
	wait(t, sim, "Bash: go vet ./...")
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "←→ Step")
	wait(t, sim, "span claude_code.tool")
	key(sim, tcell.KeyEscape, 0)
	wait(t, sim, "⏎ Span  Tab Detail")
	wait(t, sim, "Bash: go vet ./...")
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
