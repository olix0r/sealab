package linker

import (
	"maps"
	"slices"
)

// maxImages bounds the images of a realm.
const maxImages = 64

// imageEntry is an image in GET / and in Show.
type imageEntry struct {
	Image  string `json:"image" jsonschema:"The realm's word for the image: a lower-case letter, then lower-case letters, digits or -. A task of the realm gives it to Run or Spawn."`
	Source string `json:"source" jsonschema:"The full name that the word leads to, through each realm above."`
	Given  string `json:"given,omitempty" jsonschema:"What the maker of the realm gave as the source of the word, a word of the maker's, in a form that New and Bind take again. Only an entry of an answer about a realm directly below the caller's realm has it, and no entry of realms. Absent when the record of the realm holds no word that New takes, as a record from before the root held words."`
}

// shownImages returns the images of h, sorted by word.
func shownImages(h *held) []imageEntry {
	var out []imageEntry
	for _, word := range slices.Sorted(maps.Keys(h.images)) {
		out = append(out, imageEntry{Image: word, Source: h.images[word]})
	}
	return out
}
