package cli

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"syscall"
	"testing"
)

// A realm with no name prints "-", and a table of services with no row is its
// header row alone, with a third column only when the realm is not the
// caller's own.
func TestPrintRealmGivesTheEmptyServicesTable(t *testing.T) {
	var b bytes.Buffer
	if err := printRealm(&b, &realmOut{Task: "t1"}, true, nil); err != nil {
		t.Fatal(err)
	}
	if want := "realm   -\ntask    t1\nlimits  memory -, processes -, cpus -\n\nSERVICE  PROTOCOL\n"; b.String() != want {
		t.Errorf("own, unnamed:\n%q\nwant\n%q", b.String(), want)
	}
	b.Reset()
	if err := printRealm(&b, &realmOut{Name: "x", ID: "i1"}, false, nil); err != nil {
		t.Fatal(err)
	}
	if want := "realm   x\nid      i1\nlimits  memory -, processes -, cpus -\n\nSERVICE  PROTOCOL  SOURCE\n"; b.String() != want {
		t.Errorf("of a maker:\n%q\nwant\n%q", b.String(), want)
	}
}

// The table of tasks of a realm with no task is its header row alone.
func TestPrintRealmTasksGivesTheEmptyTaskTable(t *testing.T) {
	var b bytes.Buffer
	if err := printRealmTasks(&b, &realmOut{Name: "x"}); err != nil {
		t.Fatal(err)
	}
	if want := "\nTASK  LABEL  IMAGE  STATE  STATUS\n"; b.String() != want {
		t.Errorf("%q, want %q", b.String(), want)
	}
}

// The tasks that ended are a count, and not rows: a realm holds each of them
// until it is removed. One that a running task is below keeps its row, so the
// tree has the place of that task.
func TestPrintRealmCountsTheEndedTasksAndListsTheOthers(t *testing.T) {
	r := &realmOut{Name: "x", ID: "i1", Tasks: []taskOut{
		{ID: "done1", State: "exited", Word: "base"},
		{ID: "below1", State: "stopped", Word: "base", Below: "done1"},
		{ID: "gone2", State: "failed", Word: "base"},
		{ID: "still2", State: "running", Word: "base", Below: "gone2"},
		{ID: "start3", State: "starting", Word: "base"},
	}}
	var b bytes.Buffer
	if err := printRealm(&b, r, false, nil); err != nil {
		t.Fatal(err)
	}
	if want := "\ntasks   2 running, 3 ended\n"; !strings.Contains(b.String(), want) {
		t.Errorf("%q does not hold %q", b.String(), want)
	}
	b.Reset()
	if err := printRealmTasks(&b, r); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, row := range strings.Split(strings.TrimSpace(b.String()), "\n")[1:] {
		ids = append(ids, strings.TrimRight(row[:10], " "))
	}
	if got, want := strings.Join(ids, "|"), "gone2|  still2|start3"; got != want {
		t.Errorf("the rows are %q, want %q:\n%s", got, want, b.String())
	}
}

// A realm with no service prints the header row alone.
func TestServiceListOfARealmWithNoServiceIsTheHeaderAlone(t *testing.T) {
	sock := unixListen(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"realm":{"name":"x"},"services":[]}`)
	}))
	code, out, errb := runAt(sock, "service", "list")
	if code != 0 || errb != "" || out != "SERVICE  PROTOCOL  ENDPOINTS\n" {
		t.Errorf("exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

// A stopped task with no exit status has the line "task ID stopped", and
// "task wait" exits 1 with nothing on standard error.
func TestTaskWaitOfAStoppedTaskWithNoStatusPrintsTheLineAlone(t *testing.T) {
	sock := unixListen(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"id":"abcd1234","state":"stopped","reason":"lost"}`)
	}))
	code, out, errb := runAt(sock, "task", "wait", "abcd1234")
	if code != 1 || errb != "" || out != "task abcd1234 stopped\n" {
		t.Errorf("exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

// A stop and a removal that have not landed print "stopping" and "removing".
func TestAStopAndARemovalThatHaveNotLandedSayStoppingAndRemoving(t *testing.T) {
	sock := unixListen(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"done":false,"realms":1}`)
	}))
	for _, c := range []struct {
		want string
		args []string
	}{
		{"task abcd1234 stopping\n", []string{"task", "stop", "abcd1234"}},
		{"realm daftpunk removing\n", []string{"realm", "remove", "daftpunk"}},
	} {
		code, out, errb := runAt(sock, c.args...)
		if code != 0 || errb != "" || out != c.want {
			t.Errorf("%v: exit %d, stdout %q, stderr %q, want %q", c.args, code, out, errb, c.want)
		}
	}
	for help, line := range map[string]string{taskStopHelp: "task TASK stopping", realmRemoveHelp: "realm NAME removing"} {
		if !strings.Contains(strings.Join(strings.Fields(help), " "), line) {
			t.Errorf("a help lacks the line %q", line)
		}
	}
}

// A removal that is done exits 0 though its line cannot be written, as it
// always did; one that goes on reports the write error.
func TestRealmRemoveDoneIgnoresAFailedWrite(t *testing.T) {
	for _, c := range []struct {
		reply string
		code  int
	}{{`{"done":true,"realms":1}`, 0}, {`{"done":false,"realms":1}`, 141}} {
		sock := unixListen(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, c.reply) }))
		var e bytes.Buffer
		code := Run([]string{"realm", "remove", "daftpunk"}, strings.NewReader(""), failWriter{syscall.EPIPE}, &e, at(sock))
		if code != c.code {
			t.Errorf("%s: exit %d, stderr %q, want %d", c.reply, code, e.String(), c.code)
		}
	}
}

// The help says that "realm remove --json" gives the counts, and it does:
// the line of the text holds none.
func TestTheCountsOfARemovalBelongToJSON(t *testing.T) {
	text := strings.Join(strings.Fields(realmRemoveHelp), " ")
	if !strings.Contains(text, "--json gives how many of each it removed") || strings.Contains(text, "it says how many") {
		t.Error("the help of realm remove does not say that --json gives the counts")
	}
	h := newTestHost(t)
	h.must(t, "realm", "new", "daftpunk")
	out := h.must(t, "realm", "remove", "daftpunk", "--json")
	for _, k := range []string{`"tasks_stopped"`, `"tasks_removed"`, `"realms"`, `"done":true`} {
		if !strings.Contains(out, k) {
			t.Errorf("realm remove --json lacks %s: %s", k, out)
		}
	}
	h.must(t, "realm", "new", "daftpunk")
	if out := h.must(t, "realm", "remove", "daftpunk"); out != "realm daftpunk removed\n" {
		t.Errorf("realm remove: %q", out)
	}
}

// A task whose record holds no word, as a record of an earlier Linker, shows
// the full name alone in the list, in the table of tasks of realm show and in
// task show.
func TestATaskWithNoWordShowsTheFullNameAlone(t *testing.T) {
	const task = `{"id":"abcd1234","realm":"x","image":"localhost/codex:dev","state":"running"}`
	sock := unixListen(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/List"):
			io.WriteString(w, `{"tasks":[`+task+`]}`)
		case strings.HasSuffix(r.URL.Path, "/Show") && strings.Contains(r.URL.Path, "realm"):
			io.WriteString(w, `{"name":"x","tasks":[`+task+`]}`)
		default:
			io.WriteString(w, task)
		}
	}))
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"task", "list"}, `abcd1234 +- +x +localhost/codex:dev +running +- +- +.*`},
		{[]string{"realm", "show", "x"}, `abcd1234 +- +localhost/codex:dev +running +-`},
		{[]string{"task", "show", "abcd1234"}, `image   localhost/codex:dev`},
	} {
		code, out, errb := runAt(sock, c.args...)
		if code != 0 || errb != "" {
			t.Errorf("%v: exit %d, stderr %q", c.args, code, errb)
		}
		wantLines(t, strings.Join(c.args, " "), out, c.want)
		wantAbsent(t, strings.Join(c.args, " "), out, "=localhost/codex:dev")
	}
}
