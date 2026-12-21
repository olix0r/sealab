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
	Source string `json:"source" jsonschema:"The CDI name of the host's device that the word leads to, through each realm above."`
}

// shownDevices returns the devices of h, sorted by word.
func shownDevices(h *held) []deviceEntry {
	var out []deviceEntry
	for _, word := range slices.Sorted(maps.Keys(h.devices)) {
		out = append(out, deviceEntry{Device: word, Source: h.devices[word]})
	}
	return out
}
