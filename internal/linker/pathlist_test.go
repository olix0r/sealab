package linker

import (
	"encoding/json"
	"os"
	"testing"
)

// The relay passes and refuses the paths of the one list that the libraries of
// a service read too, as they are on a handed connection: see
// service/testdata/paths.json. Here the name /a/b stands before each.
func TestTheRelayTakesThePathsOfTheList(t *testing.T) {
	data, err := os.ReadFile("../../service/testdata/paths.json")
	if err != nil {
		t.Fatal(err)
	}
	var paths []struct {
		Path   string
		Passes bool
	}
	if err := json.Unmarshal(data, &paths); err != nil {
		t.Fatal(err)
	}
	_, socket := restFixture(t)
	for _, c := range paths {
		got := postRaw(t, socket, "/a/b"+c.Path)
		if passed := got == "/git"+c.Path; passed != c.Passes {
			t.Errorf("%q: the call answers %q, and passes is %t", c.Path, got, c.Passes)
		}
	}
}
