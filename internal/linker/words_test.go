package linker

import (
	"reflect"
	"strings"
	"testing"
)

// Show gives the protocol that a server states, so the description of the
// member does not say that a name of a server has none.
func TestTheDescriptionOfAProtocolLeavesOutNoServer(t *testing.T) {
	f, _ := reflect.TypeFor[nameEntry]().FieldByName("Protocol")
	d := f.Tag.Get("jsonschema")
	if want := "Absent when its description states none, and when it cannot be read now."; !strings.HasSuffix(d, want) {
		t.Errorf("the description of protocol does not end with %q: %s", want, d)
	}
}
