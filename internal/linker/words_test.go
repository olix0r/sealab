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

// A task whose start gave no network word can have a network: its realm's
// tether. So the description of the member does not read its absence as no
// network.
func TestTheDescriptionOfATasksNetworkLeavesRoomForTethers(t *testing.T) {
	f, _ := reflect.TypeFor[taskOutput]().FieldByName("Network")
	d := f.Tag.Get("jsonschema")
	if want := "Absent when the start gave none: the task then has the tethers that its realm held at its start, or no network when the realm held none."; !strings.HasSuffix(d, want) {
		t.Errorf("the description of network does not end with %q: %s", want, d)
	}
}
