package linker

import (
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// The longest label, of 63 bytes, with a hyphen.
var longestLabel = "a" + strings.Repeat("-", 61) + "b"

// A served name is a label, and each name of the earlier form stays one, with
// its bound of bytes.
func TestAServedNameIsALabelOrOfTheEarlierForm(t *testing.T) {
	for _, name := range []string{
		"apple-press", "a-b-c", "v1", longestLabel,
		"inbox", "Echo", "a_b", "web.api", "a", strings.Repeat("x", maxServeName),
	} {
		if err := checkServe([]string{name}, ""); err != nil {
			t.Errorf("%q: %v", name, err)
		}
	}
	for _, name := range []string{
		"a-" + strings.Repeat("b", 62), "a-", "-a", "1-a", "A-b", "a-B", "a_b-c", "a.b-c", "a--", "a/b",
		"sealab.task", strings.Repeat("x", maxServeName+1),
	} {
		var e *service.Error
		if err := checkServe([]string{name}, ""); !errors.As(err, &e) || e.Code != service.InvalidArgument {
			t.Errorf("%q: %v, want invalid_argument", name, err)
		}
	}
}

// The refusal of a served name states both forms, and names no dot as the way
// to join the parts of a new name.
func TestTheRefusalOfAServedNameStatesBothForms(t *testing.T) {
	err := checkServe([]string{"a-"}, "")
	const want = `serve gives "a-", which is not a service name: a served name is a label, which is a lower-case letter, then lower-case letters, digits or -, with a letter or a digit last, of at most 63 bytes, or a name of the earlier form, which is parts joined by dots, each a letter and then letters, digits and underscores`
	var e *service.Error
	if !errors.As(err, &e) || e.Message != want {
		t.Errorf("the refusal is %v, want %s", err, want)
	}
}

// NewDaemon and Spawn take each label, with local and without.
func TestADaemonAndATaskTakeALabelToServe(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	for i, name := range []string{"apple-press", "a-b-c", "v1", longestLabel} {
		for j, local := range []string{"false", "true"} {
			d := strings.Repeat("d", i*2+j+1)
			callOK(t, root, taskSvc+"/NewDaemon", `{"name":"`+d+`","realm":"a","image":"img","args":["run"],"serve":["`+name+`"],"local":`+local+`}`)
			callOK(t, root, taskSvc+"/RemoveDaemon", `{"daemon":"`+d+`","realm":"a"}`)
			id := spawnIn(t, root, `{"realm":"a","image":"img","serve":["`+name+`"],"local":`+local+`}`)
			callOK(t, root, taskSvc+"/Stop", `{"task":"`+id+`"}`)
		}
	}
}

// presses answers GET of the server with a description, and each call with
// answer.
func presses(answer string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"service":"apple-press","description":"Presses.","endpoints":[{"name":"Go","description":"Goes."}]}`)
			return
		}
		io.WriteString(w, answer+" "+r.URL.Path)
	})
}

// listen binds NAME.sock in the directory serve of the task, and answers with
// h.
func (f *serveFixture) listen(t *testing.T, task, name string, h http.Handler) {
	t.Helper()
	p := filepath.Join(f.dir, task, "serve", name+".sock")
	if err := os.MkdirAll(filepath.Dir(p), 0o777); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", p)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	if err := os.Chmod(p, 0o666); err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
}

// A daemon that serves a label answers each way to it: by its name, by a bind
// of its local path, by a bind of a parent and below a bind, and its listings
// name it. A restart of the Linker restores it.
func TestADaemonThatServesALabelAnswersEachWayToIt(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	id := callOK(t, root, taskSvc+"/NewDaemon", `{"name":"press","realm":"a/b","image":"img","args":["run"],"serve":["apple-press"]}`)["id"].(string)
	f.daemonLive(t, id)
	task := lastTaskOf(f.fr, id)
	f.listen(t, task, "apple-press", presses("pressed"))
	callOK(t, root, realmSvc+"/Bind", `{"realm":"a/b","bind":{"/press":"./apple-press","/go":"./apple-press/Go"}}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"a","bind":{"/x":"./b/apple-press"}}`)

	b := f.taskOf(t, "a/b")
	reaches(t, b, "/apple-press/Go", "pressed /apple-press/Go")
	reaches(t, b, "/press/Go", "pressed /apple-press/Go")
	reaches(t, b, "/go", "pressed /apple-press/Go")
	reaches(t, f.taskOf(t, "a"), "/x/Go", "pressed /apple-press/Go")

	for _, p := range []string{"/apple-press", "/press"} {
		if a := mustCall(t, b, "GET", p, ""); a.status != http.StatusOK || !strings.Contains(string(a.body), `"service":"`+p+`"`) {
			t.Errorf("GET %s: %d %s", p, a.status, a.body)
		}
	}
	if got := nameList(showOf(t, root, "a/b")); !slices.Contains(got, "apple-press") {
		t.Errorf("Show of a/b gives the names %v", got)
	}
	if got := sourceOfName(t, root, "a/b", "apple-press"); got != "daemon press" {
		t.Errorf("the source of apple-press is %q", got)
	}
	wantExplained(t, root, `{"path":"./a/b/apple-press"}`, `{"steps":[],"end":"server","realm":"a/b","daemon":"press","name":"apple-press"}`, "")
	list := callOK(t, root, taskSvc+"/ListDaemons", `{}`)["daemons"].([]any)
	if !strings.Contains(jsonOf(list), `"serve":["apple-press"]`) {
		t.Errorf("ListDaemons gives %v", list)
	}
	// The line of a call, which names apple-press, can come after its answer.
	waitFor(t, func() bool { return strings.Contains(f.log.String(), `"service":"apple-press"`) })

	f.restart(t, nil)
	reaches(t, f.taskOf(t, "a/b"), "/apple-press/Go", "pressed /apple-press/Go")
}

// A task that serves a label answers a call, and its span names the label.
func TestATaskThatServesALabelAnswersACall(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	id := spawnIn(t, root, servingBody("a", "apple-press"))
	waitFor(t, func() bool {
		return slices.ContainsFunc(f.fr.started(), func(s runner.StartInput) bool { return s.ID == id })
	})
	f.listen(t, id, "apple-press", answersOK)
	f.spanOfServerCall(t, f.taskOf(t, "a"), "apple-press")
}

// A bind writes a label as a path. A right side takes the bare name, and a
// left side is refused without "/". The root can bind a label, and the host
// and a realm below call it.
func TestABindWritesALabelAsAPath(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	id := callOK(t, root, taskSvc+"/NewDaemon", `{"name":"press","realm":"a","image":"img","args":["run"],"serve":["apple-press"]}`)["id"].(string)
	f.daemonLive(t, id)
	f.listen(t, lastTaskOf(f.fr, id), "apple-press", presses("pressed"))
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"a","bind":{"other-press":"test.B"}}`), http.StatusBadRequest, "invalid_argument")
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/apple-press":"./a/apple-press"}}`)
	reaches(t, root, "/apple-press/Go", "pressed /apple-press/Go")
	newNamed(t, root, `{"name":"c","bind":{"x":"apple-press"}}`)
	reaches(t, f.taskOf(t, "c"), "/x/Go", "pressed /apple-press/Go")
}
