package bsky

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
)

// walkAnswers walks the tree of the last answer as a caller does, with the
// nodes and the records of each answer before it, and gives each record that
// it reaches by its whole key, as the account and "block" for a block. It
// reports false when it lacks a part: the caller then asks with no since.
func walkAnswers(t *testing.T, answers ...[]json.RawMessage) (map[string]string, bool) {
	t.Helper()
	nodes, dids := map[string]followNode{}, map[string]string{}
	for _, lines := range answers {
		for _, l := range lines {
			var n followNode
			if err := json.Unmarshal(l, &n); err != nil {
				t.Fatal(err)
			}
			nodes[n.Node] = n
			for _, e := range n.Entries {
				if e.DID != nil {
					dids[e.Record] = *e.DID
				}
			}
		}
	}
	out := map[string]string{}
	var walk func(string) bool
	walk = func(at string) bool {
		n, ok := nodes[at]
		if !ok {
			return false
		}
		for _, e := range n.Entries {
			if e.Node != "" {
				if !walk(e.Node) {
					return false
				}
				continue
			}
			did, ok := dids[e.Record]
			if !ok {
				return false
			}
			if e.Block {
				out[blockStart+e.Key] = "block " + did
			} else {
				out[followStart+e.Key] = did
			}
		}
		return true
	}
	var first followNode
	json.Unmarshal(answers[len(answers)-1][0], &first)
	return out, walk(first.Node)
}

// wanted gives what a caller must get from the keys that a test put in a
// repository: the follows, and with blocks the blocks. It does not use the
// code of the service.
func wanted(keys map[string]string, blocks bool) map[string]string {
	out := map[string]string{}
	for k, v := range keys {
		switch {
		case strings.HasPrefix(k, followStart):
			out[k] = v
		case blocks && strings.HasPrefix(k, blockStart):
			out[k] = "block " + v
		}
	}
	return out
}

func sameMaps(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

// The answer holds each follow and each block that the test put in the tree,
// and no other record, with and without since. The keys are near the bounds of
// the two collections.
func TestTheAnswerHoldsEachRecordThatTheTreeHolds(t *testing.T) {
	rnd := rand.New(rand.NewPCG(3, 4))
	collections := []string{"app.bsky.feed.post/", "app.bsky.graph.blocj/", "app.bsky.graph.block/", "app.bsky.graph.block./", "app.bsky.graph.block0/",
		"app.bsky.graph.blockz/", "app.bsky.graph.follov/", followStart, "app.bsky.graph.follow./", "app.bsky.graph.follow0/", "app.bsky.graph.list/"}
	random := func(keys map[string]string, n int) {
		for range n {
			c := collections[rnd.IntN(len(collections))]
			keys[fmt.Sprintf("%s3k%011d", c, rnd.IntN(60))] = someDID(rnd.IntN(60))
		}
	}
	again := 0
	for n := range 800 {
		blocks := n%2 == 0
		keys := map[string]string{}
		random(keys, rnd.IntN(60))
		var r testRepo
		first, _ := r.commit(keyDID, revA, keys)
		answer := func(commit link, keep func(link) bool, whole bool) []json.RawMessage {
			p, err := readRepo(bytes.NewReader(r.car(commit, keep)), blocks)
			if err != nil {
				t.Fatal(err)
			}
			lines, _, err := p.answerFor(keyDID, whole)
			if err != nil {
				t.Fatalf("case %d: %v", n, err)
			}
			return lines
		}
		then := answer(first, nil, true)
		if got, ok := walkAnswers(t, then); !ok || !sameMaps(got, wanted(keys, blocks)) {
			t.Fatalf("case %d, whole: got %v\nwant %v", n, got, wanted(keys, blocks))
		}
		old := map[link]bool{}
		for c := range r.blocks {
			old[c] = true
		}
		for k := range keys {
			if rnd.IntN(4) == 0 {
				delete(keys, k)
			}
		}
		random(keys, rnd.IntN(10))
		second, _ := r.commit(keyDID, revB, keys)
		now := answer(second, func(c link) bool { return !old[c] }, false)
		if len(now) == 0 {
			if got, _ := walkAnswers(t, then); !sameMaps(wanted(keys, blocks), got) {
				t.Fatalf("case %d: no node is new, and the records changed", n)
			}
			continue
		}
		got, ok := walkAnswers(t, then, now)
		if !ok {
			// An old node that the first answer did not need can now be in the
			// part of the tree that can hold a record.
			again++
			got, ok = walkAnswers(t, answer(second, nil, true))
		}
		if !ok || !sameMaps(got, wanted(keys, blocks)) {
			t.Fatalf("case %d, since: got %v\nwant %v", n, got, wanted(keys, blocks))
		}
	}
	if again > 80 {
		t.Errorf("%d of 800 calls with since lack a part", again)
	}
	t.Logf("%d of 800 calls with since lack a part", again)
}

// A record under the key of the other collection has no account in the answer,
// and with no since the answer is refused.
func TestARecordOfTheOtherCollectionHasNoAccount(t *testing.T) {
	for what, c := range map[string]struct{ key, typ string }{
		"a block under a follow key": {followStart + "3k00000000001", blockCollection},
		"a follow under a block key": {blockStart + "3k00000000001", followCollection},
		"a list under a follow key":  {followStart + "3k00000000001", "app.bsky.graph.listblock"},
	} {
		var r testRepo
		rec := r.put(pairs{"$type", c.typ, "subject", someDID(1)})
		top := r.put(pairs{"e", []any{pairs{"k", []byte(c.key), "p", 0, "t", nil, "v", rec}}, "l", nil})
		p, err := readRepo(bytes.NewReader(r.car(r.put(pairs{"did", keyDID, "rev", revA, "data", top}), nil)), true)
		if err != nil {
			t.Fatal(err)
		}
		if lines, _, err := p.answerFor(keyDID, false); err != nil || len(lines) != 1 || strings.Contains(string(lines[0]), `"did"`) {
			t.Errorf("%s: %s %v", what, lines, err)
		}
		if _, _, err := p.answerFor(keyDID, true); !errors.Is(err, errForm) {
			t.Errorf("%s with no since: %v", what, err)
		}
	}
}
