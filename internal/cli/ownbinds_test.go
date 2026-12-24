package cli

import (
	"strings"
	"testing"
)

// daemon new and task run take --local with --serve: the realm then has no bind
// of the name, and the commands show it as ./NAME.
func TestServeLocalIsShownAsALocalName(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "new", "team", "--image", "runs")
	h.must(t, "daemon", "new", "mail", "--realm", "team", "--serve", "inbox", "--local", "runs", "--", "serve")
	wantLines(t, "daemon show", h.must(t, "daemon", "show", "mail", "--realm", "team"), `serve   \./inbox`)
	wantLines(t, "daemon list", h.must(t, "daemon", "list"), `mail +.*\./inbox`)
	h.must(t, "task", "run", "--detach", "--label", "one", "--realm", "team", "--serve", "other", "--local", "runs")
	wantLines(t, "task show", h.must(t, "task", "show", "one", "--realm", "team"), `serve   \./other`)
	wantAbsent(t, "realm show", h.must(t, "realm", "show", "team"), "/inbox", "/other")
	for _, args := range [][]string{
		{"daemon", "new", "two", "--realm", "team", "--local", "runs"},
		{"task", "run", "--realm", "team", "--local", "runs"},
	} {
		if code, _, errb := h.sealab(args...); code != 2 || !strings.Contains(errb, "--local goes with --serve") {
			t.Errorf("%v: exit %d, %q", args, code, errb)
		}
	}
}

// realm explain prints each step from a path to its server.
func TestRealmExplainPrintsEachStep(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "new", "daftpunk", "--bind", "sealab.realm", "--bind", "sealab.task", "--image", "runs")
	h.must(t, "realm", "new", "daftpunk/nest", "--image", "runs=runs")
	h.must(t, "daemon", "new", "mail", "--realm", "daftpunk/nest", "--serve", "inbox", "runs", "--", "serve")
	id := h.task(t, "daftpunk")
	if code, _, errb := h.in(id, "realm", "bind", "--bind", "/bot=./nest/inbox"); code != 0 {
		t.Fatal(errb)
	}
	code, out, errb := h.in(id, "realm", "explain", "/bot/Send")
	if code != 0 {
		t.Fatalf("realm explain: exit %d, %s", code, errb)
	}
	wantLines(t, "realm explain", out, `step +/bot=\./nest/inbox`, `end +server`, `realm +nest`, `daemon +mail`, `name +inbox`, `rest +Send`)
	wantLines(t, "realm explain on the host", h.must(t, "realm", "explain", "/bot", "--realm", "daftpunk"),
		`step +/bot=\./nest/inbox  \(realm daftpunk\)`, `end +server`, `realm +daftpunk/nest`)
	code, out, errb = h.in(id, "realm", "explain", "/sealab.task")
	if code != 0 {
		t.Fatalf("realm explain: exit %d, %s", code, errb)
	}
	wantLines(t, "realm explain above", out, `step +/sealab\.task`, `end +above`)
	if code, out, _ := h.in(id, "realm", "explain", "/bot", "--json"); code != 0 || !strings.Contains(out, `"end":"server"`) {
		t.Errorf("realm explain --json: exit %d, %q", code, out)
	}
	if code, _, _ := h.in(id, "realm", "explain"); code != 2 {
		t.Errorf("realm explain with no PATH: exit %d, want 2", code)
	}
}

// The help of realm bind says that what no option names stays, and that a bind
// that changes where a path leads waits.
func TestTheHelpOfRealmBindSaysWhatStaysAndWhatWaits(t *testing.T) {
	h := newTestHost(t)
	help := strings.Join(strings.Fields(h.must(t, "realm", "bind", "--help")), " ")
	for _, want := range []string{
		"not name goes; without it, the rest stays",
		"A bind above or below another bind of the realm changes where a path leads, and waits as another change does",
	} {
		if !strings.Contains(help, want) {
			t.Errorf("the help of realm bind lacks %q:\n%s", want, help)
		}
	}
}

// realm apply writes and prints a local daemon as one, and names a daemon that
// differs in it.
func TestApplyKeepsALocalDaemonLocal(t *testing.T) {
	t.Parallel()
	h, id := emptyBlog(t)
	w := front(t, h, id, "")
	text := func(local string) string {
		return `{` + protocolOf + `,"realms":{"r":{"images":{"base":"base"},"daemons":{"d":{"image":"base","serve":["inbox"]` + local + `}}}}}`
	}
	if code, _, errb := w.apply(text(`,"local":true`)); code != 0 {
		t.Fatal(errb)
	}
	wantLines(t, "daemon show", h.must(t, "daemon", "show", "d", "--realm", "blog/r"), `serve   \./inbox`)
	code, out, errb := applyAt(w.socket, "", "--print")
	if code != 0 || !strings.Contains(out, `"local": true`) {
		t.Errorf("--print: exit %d, stderr %q, stdout:\n%s", code, errb, out)
	}
	if code, out, errb := applyAt(w.socket, text(""), "--check", "-"); code != differsStatus || !strings.Contains(out, "local") {
		t.Errorf("--check of a daemon that is not local: exit %d, stdout %q, stderr %q", code, out, errb)
	}
}
