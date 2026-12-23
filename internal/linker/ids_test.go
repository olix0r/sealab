package linker

import (
	"net/http"
	"sync"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/service"
)

// letterID makes realms below the root with names from name, until one has an
// id that has the form of a name, and returns that id. An id that starts with
// a digit cannot be a name.
func letterID(t *testing.T, c caller, prefix string) string {
	t.Helper()
	for i := 0; i < 64; i++ {
		id, _ := callOK(t, c, realmSvc+"/New", `{"name":"`+prefix+string(rune('a'+i%26))+string(rune('a'+i/26))+`"}`)["id"].(string)
		if validNamePart(id) {
			return id
		}
	}
	t.Fatal("no id of the form of a name")
	return ""
}

// The host cannot give a new realm directly below the root the id of an
// existing realm as its name, so that the id still names the existing realm.
func TestANameThatIsAnIDIsRefused(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	id := letterID(t, root, "r")
	r := mustCall(t, root, "POST", realmSvc+"/New", `{"name":"`+id+`"}`)
	wantCodeOf(t, r, http.StatusBadRequest, service.InvalidArgument)
	// The realm of that id is the one that the id names.
	if shown := callOK(t, root, realmSvc+"/Show", `{"realm":"`+id+`"}`); shown["id"] != id {
		t.Fatalf("the id names %v", shown)
	}
}

// A task's label that is the id of a realm or a task at or below the task's parent is refused.
func TestALabelThatIsAnIDIsRefused(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"a"}`)
	var id string
	for i := 0; i < 64 && !validNamePart(id); i++ {
		id = spawnIn(t, root, `{"realm":"a","image":"img"}`)
	}
	if !validNamePart(id) {
		t.Fatal("no id of the form of a label")
	}
	r := mustCall(t, root, "POST", taskSvc+"/Spawn", `{"realm":"a","image":"img","label":"`+id+`"}`)
	wantCodeOf(t, r, http.StatusBadRequest, service.InvalidArgument)
}

// A new id that equals a realm's name or a task's label is drawn again.
func TestANewIDThatIsANameOrALabelIsDrawnAgain(t *testing.T) {
	var mu sync.Mutex
	draws := []string{"d1000000", "x", "t1000000", "build", "q1000000"}
	l, _ := newTestLinker(t, newFakeRunner(), func(c *Config) {
		c.drawID = func() string {
			mu.Lock()
			defer mu.Unlock()
			id := draws[0]
			draws = draws[1:]
			return id
		}
	})
	root := rootCaller(l)
	if id := newNamed(t, root, `{"name":"x"}`); id != "d1000000" {
		t.Fatalf("the realm has id %s", id)
	}
	// "x" is the realm's name.
	if id := spawnIn(t, root, `{"realm":"x","image":"img","label":"build"}`); id != "t1000000" {
		t.Fatalf("the task has id %s, want the draw after the name", id)
	}
	// "build" is the task's label.
	if id := spawnIn(t, root, `{"realm":"x","image":"img"}`); id != "q1000000" {
		t.Fatalf("the second task has id %s, want the draw after the label", id)
	}
}
