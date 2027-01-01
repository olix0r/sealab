package linker

import (
	"context"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"

	"tangled.org/olix0r.net/sealab/internal/runner"
)

// maxImages bounds the images of a realm.
const maxImages = 64

// imageEntry is an image in List of /sys/service and in Show.
type imageEntry struct {
	Image  string `json:"image" jsonschema:"The realm's word for the image: a lower-case letter, then lower-case letters, digits or -. A task of the realm gives it to Run or Spawn."`
	Source string `json:"source" jsonschema:"The full name that the word leads to, through each realm above."`
	Given  string `json:"given,omitempty" jsonschema:"What the maker of the realm gave as the source of the word, a word of the maker's, in a form that New and Bind take again. Only an entry of an answer about a realm directly below the caller's realm has it, and no entry of realms. Absent when the record of the realm holds no word that New takes, as a record from before the root held words."`
}

// shownImages returns the images of h, sorted by word.
func shownImages(h *held) []imageEntry {
	return entriesByKey(h.images, func(word, source string) imageEntry { return imageEntry{Image: word, Source: source} })
}

// The record of the root holds in Checked what the Runner read of each image
// that a realm can start. The key of a word of the root is the word. The key of
// a name that a realm directly below the root holds from before the root held
// words is the name, which holds "/", as no word does. A start of a task takes
// the image of its key, and a Bind of the word of the root reads it again.
//
// l.imagesMu is held from a CheckImage to the write of the record that holds
// its answer, and across each KeepImages, so that no KeepImages takes away the
// name of an image that is not yet in the record. It comes before l.mu.

// checkImages has the Runner read the image of each word of images, and returns
// the answers by word, or the first refusal. The caller holds l.imagesMu.
func (l *Linker) checkImages(ctx context.Context, images map[string]string) (map[string]runner.ImageConfig, error) {
	out := map[string]runner.ImageConfig{}
	for _, word := range slices.Sorted(maps.Keys(images)) {
		c, err := l.checkImage(ctx, images[word])
		if err != nil {
			return nil, err
		}
		out[word] = c
	}
	return out, nil
}

func (l *Linker) checkImage(ctx context.Context, name string) (runner.ImageConfig, error) {
	ctx, cancel := context.WithTimeout(ctx, l.callTimeout)
	defer cancel()
	c, err := l.runner.CheckImage(ctx, name)
	c.Name = name
	return c, err
}

// keptChecks returns what the record of a root with the words images keeps of
// old, its Checked before the change, and of read, what the change read by word.
func keptChecks(old map[string]runner.ImageConfig, images map[string]string, read map[string]runner.ImageConfig) map[string]runner.ImageConfig {
	out := map[string]runner.ImageConfig{}
	for word, name := range images {
		if c, ok := read[word]; ok {
			out[word] = c
		} else if c, ok := old[word]; ok && c.Name == name {
			out[word] = c
		}
	}
	for key, c := range old {
		if strings.Contains(key, "/") {
			out[key] = c
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func equalChecks(a, b map[string]runner.ImageConfig) bool {
	return maps.EqualFunc(a, b, func(x, y runner.ImageConfig) bool { return reflect.DeepEqual(x, y) })
}

// imageKey returns the key in Checked of the word of the realm x: the word of
// the root that it leads to, or a full name from before the root held words.
// With changed, it answers for the words images of that realm. The caller holds
// l.mu.
func imageKey(x *child, word string, changed *child, images map[string]string) string {
	from := x.rec.Images[word]
	if x == changed {
		from = images[word]
	}
	for p := x.parent; p != nil; p = p.parent {
		if p == changed {
			from = images[from]
		} else {
			from = p.rec.Images[from]
		}
	}
	return strings.TrimPrefix(from, rootToken)
}

// imageOfStart returns what a task of the word of the realm x starts, whose
// full name is name. A record from before the images were checked can lack it,
// when the check at the start of the Linker failed: it is then read now, and
// kept.
func (l *Linker) imageOfStart(ctx context.Context, x *child, word, name string) (runner.ImageConfig, error) {
	l.mu.Lock()
	key := imageKey(x, word, nil, nil)
	c, ok := l.rootRec.Checked[key]
	l.mu.Unlock()
	if ok && c.Name == name {
		return c, nil
	}
	l.imagesMu.Lock()
	defer l.imagesMu.Unlock()
	l.mu.Lock()
	checked := maps.Clone(l.rootRec.Checked)
	l.mu.Unlock()
	if c, ok := checked[key]; ok && c.Name == name {
		return c, nil
	}
	c, err := l.checkImage(ctx, name)
	if err != nil {
		return c, err
	}
	if checked == nil {
		checked = map[string]runner.ImageConfig{}
	}
	checked[key] = c
	return c, l.storeChecks(checked)
}

// storeChecks puts checked in the record of the root. A held record of the root
// is not written: the checks are then in memory alone. The caller holds
// l.imagesMu.
func (l *Linker) storeChecks(checked map[string]runner.ImageConfig) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	rec := l.rootRec
	rec.ID, rec.Checked = rootRecordID, checked
	if !l.rootHeld {
		if err := l.writeRecord(rec); err != nil {
			l.log.Error("a check of an image cannot be recorded", slog.Any("error", err))
			return errNotRecorded
		}
	}
	l.rootRec = rec
	return nil
}

// keepImages has the Runner keep the images of the record of the root, and no
// other. A held record of the root says nothing of what to keep, so the Runner
// then keeps what it has. The caller holds l.imagesMu.
func (l *Linker) keepImages(ctx context.Context) {
	l.mu.Lock()
	held, ids := l.rootHeld, []string{}
	for _, c := range l.rootRec.Checked {
		ids = append(ids, c.ID)
	}
	l.mu.Unlock()
	if held {
		return
	}
	slices.Sort(ids)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), l.callTimeout)
	defer cancel()
	if err := l.runner.KeepImages(ctx, slices.Compact(ids)); err != nil {
		l.log.Warn("the Runner did not keep the images of the root; the next change of the root asks again", slog.Any("error", err))
	}
}

// restoreImages brings the records of a restore forward. It reads each image
// that the record of the root lacks: for its words, and for the names that the
// records recs of realms directly below the root hold from before the root held
// words. It drops the check of each such name that no record holds, and has the
// Runner keep the images. An image that cannot be read now is read by the next
// start of a task of it.
func (l *Linker) restoreImages(ctx context.Context, recs map[string]record) {
	l.imagesMu.Lock()
	defer l.imagesMu.Unlock()
	l.mu.Lock()
	want := maps.Clone(l.rootRec.Images)
	old := l.rootRec.Checked
	l.mu.Unlock()
	if want == nil {
		want = map[string]string{}
	}
	for _, r := range recs {
		if !r.IsRealm || r.Parent != RootRealm {
			continue
		}
		for _, from := range r.Images {
			if strings.Contains(from, "/") {
				want[from] = from
			}
		}
	}
	checked := map[string]runner.ImageConfig{}
	for _, key := range slices.Sorted(maps.Keys(want)) {
		if c, ok := old[key]; ok && c.Name == want[key] {
			checked[key] = c
			continue
		}
		c, err := l.checkImage(ctx, want[key])
		if err != nil {
			l.log.Warn("an image of the root is not checked; a start of a task of it checks it", slog.String("image", want[key]), slog.Any("error", err))
			continue
		}
		checked[key] = c
	}
	if !equalChecks(old, checked) {
		// storeChecks logs a write that fails, and a start checks again.
		l.storeChecks(checked)
	}
	l.keepImages(ctx)
}
