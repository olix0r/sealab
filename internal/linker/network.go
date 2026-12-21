package linker

import (
	"maps"
	"slices"
)

// maxNetworks bounds the networks of a realm.
const maxNetworks = 16

// networkEntry is a network in GET /, in Show and in List.
type networkEntry struct {
	Network string `json:"network" jsonschema:"The realm's word for the network: a lower-case letter, then lower-case letters, digits or -. A task of the realm gives it to Run or Spawn."`
	Source  string `json:"source" jsonschema:"The network of the host that the word leads to, through each realm above."`
}

// shownNetworks returns the networks of h, sorted by word.
func shownNetworks(h *held) []networkEntry {
	var out []networkEntry
	for _, word := range slices.Sorted(maps.Keys(h.networks)) {
		out = append(out, networkEntry{Network: word, Source: h.networks[word]})
	}
	return out
}
