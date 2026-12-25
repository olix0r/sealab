package cli

import (
	"slices"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/runner"
)

// task run --serve reaches the call, attached and detached: the task has a
// directory serve, realm show gives it as the source of each name, and task
// show gives the names.
func TestTaskRunWithServeServesTheNames(t *testing.T) {
	h := newTaskHost(t)
	id := h.task(t, "daftpunk", "--serve", "inbox", "--serve", "admin")
	h.must(t, "task", "run", "--realm", "daftpunk", "--serve", "attached", "hello")
	if got := h.runner.starts; len(got) != 2 || slices.ContainsFunc(got, func(s runner.StartInput) bool { return !s.Serve }) {
		t.Errorf("the starts are %+v, want two with serve", got)
	}
	wantLines(t, "realm show", h.must(t, "realm", "show", "daftpunk"), `/inbox +\S+ +task `+id, `/admin +\S+ +task `+id)
	wantLines(t, "task show", h.must(t, "task", "show", id), `serve +inbox, admin`)
}

// --serve with no --realm is refused in plain words, and starts nothing.
func TestTaskRunWithServeAndNoRealmIsRefused(t *testing.T) {
	h := newTaskHost(t)
	id := h.task(t, "daftpunk")
	code, out, errb := h.in(id, "task", "run", "--serve", "inbox", "runs")
	if code != 2 || out != "" || !strings.Contains(errb, `--serve goes with --realm: only the maker of a realm starts a task there that serves names`) {
		t.Errorf("exit %d, %q %q", code, out, errb)
	}
	if n := len(h.runner.starts); n != 1 {
		t.Errorf("the refusal started a task: %d starts", n)
	}
}

// The help of task run says what --serve does and who may use it.
func TestTheTaskRunHelpSaysWhatServeDoes(t *testing.T) {
	h := newTestHost(t)
	out := strings.Join(strings.Fields(h.must(t, "task", "run", "--help")), " ")
	for _, want := range []string{
		"--serve NAME serve NAME while the task runs:",
		"Only the maker of the realm may use it, with --realm.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the help lacks %q:\n%s", want, out)
		}
	}
}

func TestTheViewServiceHelpSaysWhatDOpensForATask(t *testing.T) {
	help := strings.Join(strings.Fields(viewServiceHelp), " ")
	for _, want := range []string{"the daemon or the task that serves the name", "d the task that serves the name, for a daemon its task that starts or runs"} {
		if !strings.Contains(help, want) {
			t.Errorf("the help lacks %q:\n%s", want, help)
		}
	}
}
