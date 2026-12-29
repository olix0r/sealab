package linker

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// A Bind that is recorded answers with no error when the Runner cannot list
// the tasks: the answer holds the new name and no task.
func TestABindThatIsRecordedAnswersWhenTheTasksCannotBeRead(t *testing.T) {
	fr := newFakeRunner()
	var log lockedBuffer
	l, _ := newTestLinker(t, fr, logTo(&log))
	root := rootCaller(l)
	newNamed(t, root, `{"name":"a"}`)
	spawnIn(t, root, `{"realm":"a","image":"img"}`)
	fr.mu.Lock()
	fr.listErr = service.Errorf(service.Unavailable, "the Runner cannot be reached")
	fr.mu.Unlock()
	a := mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"a","bind":["/`+serviceA+`"]}`)
	if a.status != http.StatusOK {
		t.Fatalf("Bind answered %d %s", a.status, a.body)
	}
	var out realmOutput
	if err := json.Unmarshal(a.body, &out); err != nil {
		t.Fatal(err)
	}
	if err := bareEntries(out.Services); err != nil {
		t.Fatal(err)
	}
	if len(out.Services) != 1 || out.Services[0].Name != serviceA {
		t.Fatalf("the answer holds the names %+v", out.Services)
	}
	if len(out.Tasks) != 0 {
		t.Fatalf("the answer holds the tasks %+v", out.Tasks)
	}
	if len(logLines(t, &log, "the answer of a change lacks what could not be read")) != 1 {
		t.Fatalf("the log is %s", log.String())
	}
}

// A New from the host answers with no error when no place for descriptions is
// free: the answer holds the names and no protocol, and the realm exists.
func TestANewThatMakesTheRealmAnswersWhenNoProtocolCanBeRead(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	l.root.describeTimeout = 50 * time.Millisecond
	for range maxDescribing {
		l.root.describing <- struct{}{}
	}
	root := rootCaller(l)
	a := mustCall(t, root, "POST", realmSvc+"/New", `{"name":"a","bind":["/`+serviceA+`"],"images":{"img":"img"}}`)
	if a.status != http.StatusOK {
		t.Fatalf("New answered %d %s", a.status, a.body)
	}
	var out realmOutput
	if err := json.Unmarshal(a.body, &out); err != nil {
		t.Fatal(err)
	}
	if err := bareEntries(out.Services); err != nil {
		t.Fatal(err)
	}
	if len(out.Services) != 1 || out.Services[0].Name != serviceA || out.Services[0].Protocol != "" {
		t.Fatalf("the answer holds the names %+v", out.Services)
	}
	if got := callOK(t, root, realmSvc+"/List", ``); len(got["realms"].([]any)) != 1 {
		t.Fatalf("List shows %v", got)
	}
}
