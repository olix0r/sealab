package linker

import (
	"maps"
	"slices"
)

// maxDevices bounds the devices of a realm.
const maxDevices = 16

// deviceEntry is a device in GET /, in Show and in List.
type deviceEntry struct {
	Device string `json:"device" jsonschema:"The realm's word for the device: a lower-case letter, then lower-case letters, digits or -. A task of the realm gives it to Run or Spawn."`
	Source string `json:"source" jsonschema:"The CDI name, or the path /dev/kvm, of the host's device that the word leads to, through each realm above."`
	Given  string `json:"given,omitempty" jsonschema:"What the maker of the realm gave as the source of the word, a word of the maker's, in a form that New and Bind take again. Only an entry of an answer about a realm directly below the caller's realm has it, and no entry of realms. Absent when the record of the realm holds no word that New takes, as a record from before the root held words."`
}

// shownDevices returns the devices of h, sorted by word.
func shownDevices(h *held) []deviceEntry {
	var out []deviceEntry
	for _, word := range slices.Sorted(maps.Keys(h.devices)) {
		out = append(out, deviceEntry{Device: word, Source: h.devices[word]})
	}
	return out
}
