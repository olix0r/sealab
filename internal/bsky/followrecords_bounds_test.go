package bsky

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/netip"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// raw puts a block of the bytes of data, of any form.
func (r *testRepo) raw(data []byte) link {
	c := cidOf(data)
	if r.blocks == nil {
		r.blocks = map[link][]byte{}
	}
	if r.blocks[c] == nil {
		r.blocks[c] = data
		r.order = append(r.order, c)
	}
	return c
}

// allocated returns the bytes that f allocates in all.
func allocated(f func()) uint64 {
	var a, b runtime.MemStats
	runtime.ReadMemStats(&a)
	f()
	runtime.ReadMemStats(&b)
	return b.TotalAlloc - a.TotalAlloc
}

// A value of CBOR can be a hundred times smaller than the same value in Go, so
// the service builds none for a block of a stranger.
func TestABlockOfManySmallValuesCostsNoMoreThanItsBytes(t *testing.T) {
	tiny := bytes.Repeat([]byte{0xa1, 0x60, 0xf6}, 1<<20)
	list := append(binary.BigEndian.AppendUint32([]byte{0x9a}, 1<<20), tiny...)
	for what, head := range map[string][]byte{
		"a record of another type": append([]byte{0xa2}, append(append(enc("$type"), enc("a.b.c")...), enc(followCollection)...)...),
		"a follow":                 append([]byte{0xa2}, append(append(enc("$type"), enc(followCollection)...), enc("x")...)...),
		"a node":                   append([]byte{0xa2}, append(enc("e"), append(enc([]any{}), enc("l")...)...)...),
	} {
		var r testRepo
		for i := range 4 {
			// One more byte in the list makes each block another one.
			r.raw(append(append(bytes.Clone(head), list...), byte(i)))
		}
		commit, _ := r.commit(keyDID, revA, account(1))
		file := r.car(commit, nil)
		got := allocated(func() {
			if p, err := readRepo(bytes.NewReader(file), false); err == nil {
				for _, b := range p.nodes {
					eachEntry(b, func([]byte) error { return nil }, func(_, _, _ []byte) error { return nil })
				}
			}
		})
		if got > 2*uint64(len(file)) {
			t.Errorf("%s: %d MiB for a file of %d MiB", what, got>>20, len(file)>>20)
		}
	}
}

func TestANodeOfLongKeysCostsNoMoreThanItsBound(t *testing.T) {
	for _, start := range []string{"app.bsky.feed.post/", followStart} {
		first := start + strings.Repeat("a", 500)
		var r testRepo
		rec := r.put(pairs{"$type", followCollection, "subject", someDID(1)})
		entries := []any{pairs{"k", []byte(first + "0000"), "p", 0, "t", nil, "v", rec}}
		for i := 1; i < 60_000; i++ {
			entries = append(entries, pairs{"k", binary.BigEndian.AppendUint32(nil, uint32(i)+0x30303030), "p", len(first), "t", nil, "v", rec})
		}
		head := binary.BigEndian.AppendUint16([]byte{0xa2, 0x61, 'e', 0x99}, uint16(len(entries)))
		for _, e := range entries {
			head = append(head, enc(e)...)
		}
		top := r.raw(append(head, 0x61, 'l', 0xf6))
		file := r.car(r.put(pairs{"did", keyDID, "rev", revA, "data", top}), nil)
		got := allocated(func() {
			if p, err := readRepo(bytes.NewReader(file), false); err == nil {
				p.answerFor(keyDID, false)
			}
		})
		if got > 24<<20 {
			t.Errorf("%s: %d MiB for a file of %d MiB", start, got>>20, len(file)>>20)
		}
	}
}

func TestTheBoundOfTheBlocksCountsWhatTheyCost(t *testing.T) {
	if testing.Short() {
		t.Skip("it makes a file of many blocks")
	}
	for what, block := range map[string]func(i int) []byte{
		"small nodes": func(i int) []byte { return binary.BigEndian.AppendUint32([]byte{0xa2, 0x61, 'e'}, uint32(i)) },
		"small leaves": func(i int) []byte {
			return enc(pairs{"e", []any{pairs{"k", binary.BigEndian.AppendUint32(nil, uint32(i)), "p", 0, "t", nil, "v", cidOf(nil)}}, "l", nil})
		},
		"small blocks":  func(i int) []byte { return enc(pairs{"$type", blockCollection, "a", fmt.Sprint(i)}) },
		"small follows": func(i int) []byte { return enc(pairs{"$type", followCollection, "a", fmt.Sprint(i)}) },
	} {
		var file bytes.Buffer
		head := enc(pairs{"roots", []any{cidOf(nil)}, "version", 1})
		file.Write(append(varint(len(head)), head...))
		for i := range 1_200_000 {
			b := block(i)
			file.Write(varint(cidSize + len(b)))
			file.WriteString(string(cidOf(b)))
			file.Write(b)
		}
		var a, b runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&a)
		p, err := readRepo(bytes.NewReader(file.Bytes()), true)
		runtime.GC()
		runtime.ReadMemStats(&b)
		if got := int64(b.HeapAlloc) - int64(a.HeapAlloc); !errors.Is(err, errSize) || got > maxKept {
			t.Errorf("%s: %d MiB stay, and the error is %v", what, got>>20, err)
		}
		runtime.KeepAlive(p)
		runtime.KeepAlive(&file)
	}
	var r testRepo
	commit := r.put(pairs{"did", keyDID, "x", make([]byte, 3<<20)})
	if p, err := readRepo(bytes.NewReader(r.car(commit, nil)), false); err == nil && len(p.commit) > 1<<20 {
		t.Errorf("a commit of %d bytes is kept", len(p.commit))
	}
}

// The server leaves out a record that the repository had at since, also when it
// is under another key now. The entry names the record, so a caller does not
// take the account that the key had.
func TestAnEntryNamesItsRecord(t *testing.T) {
	var r testRepo
	before := map[string]string{followKey(1): someDID(1), followKey(2): someDID(2)}
	r.commit(keyDID, revA, before)
	old := map[link]bool{}
	for c := range r.blocks {
		old[c] = true
	}
	second, _ := r.commit(keyDID, revB, map[string]string{followKey(1): someDID(2), followKey(2): someDID(2)})
	h, _ := recordsService(t, sendsFile(r.car(second, func(c link) bool { return !old[c] })))
	w := call(h, "FollowRecords", `{"did":"`+keyDID+`","since":"`+revA+`"}`)
	bob := cidOf(enc(pairs{"$type", followCollection, "subject", someDID(2), "createdAt", "2026-01-01T00:00:00Z"}))
	want := `{"key":"` + strings.TrimPrefix(followKey(1), followStart) + `","record":"` + bob.name() + `"}`
	if !strings.Contains(w.Body.String(), want) {
		t.Errorf("the answer is %s, want the entry %s", w.Body, want)
	}
}

// A record under the key of a follow that is no follow has no did in the
// answer, so a caller does not keep the account that the key had.
func TestARecordThatIsNoFollowHasNoAccount(t *testing.T) {
	for what, rec := range map[string][]byte{
		"another type": enc(pairs{"$type", "app.bsky.graph.block", "subject", someDID(1)}),
		"no CBOR":      append(enc(pairs{"$type", followCollection, "subject", someDID(1)}), 1),
		"too long":     enc(pairs{"$type", followCollection, "subject", someDID(1), "x", make([]byte, maxUsed)}),
	} {
		var r testRepo
		c := r.raw(rec)
		top := r.put(pairs{"e", []any{pairs{"k", []byte(followKey(1)), "p", 0, "t", nil, "v", c}}, "l", nil})
		p, err := readRepo(bytes.NewReader(r.car(r.put(pairs{"did", keyDID, "rev", revA, "data", top}), nil)), false)
		if err != nil {
			t.Fatal(err)
		}
		lines, _, err := p.answerFor(keyDID, false)
		if err != nil || len(lines) != 1 || strings.Contains(string(lines[0]), `"did"`) || !strings.Contains(string(lines[0]), c.name()) {
			t.Errorf("%s: %s %v", what, lines, err)
		}
		if _, _, err := p.answerFor(keyDID, true); !errors.Is(err, errForm) {
			t.Errorf("%s with no since: %v", what, err)
		}
	}
}

func TestTheStatusIsOfTheRequestThatDecides(t *testing.T) {
	h, _ := recordsService(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) })
	wantFacts(t, "the server fails", call(h, "FollowRecords", keyIn), "upstream.status_code=500", "error.type=upstream")
	h = keyService(t, newAppView(t, ok(`{"id":"`+keyDID+`"}`)), nil)
	wantFacts(t, "the document names no server", call(h, "FollowRecords", keyIn), "upstream.status_code=200")
	web, _ := recordsService(t, func(w http.ResponseWriter, q *http.Request) {
		if q.URL.Path == "/.well-known/did.json" {
			w.Write([]byte(accountDoc(webDID, "https://"+pdsHost)))
			return
		}
		w.WriteHeader(404)
	})
	wantFacts(t, "the server of a did:web refuses", call(web, "FollowRecords", `{"did":"`+webDID+`"}`), "upstream.status_code=404")
}

func TestOnlyTheGlobalRangeOfIPv6IsPublic(t *testing.T) {
	for _, a := range []string{"::ffff:0:7f00:1", "::ffff:0:a00:1", "5f00::1", "fe00::1", "1000::1", "4000::1", "::ffff:8.8.8.8%eth0", "2606:4700::1111%eth0"} {
		if publicAddress(netip.MustParseAddr(a)) {
			t.Errorf("%s is not public", a)
		}
	}
}

func TestTheWaitsOfTheServersAreBounded(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	var waits hostWaits
	for i := range 5000 {
		host := fmt.Sprintf("h%d.example.com", i)
		w := waits.of(host)
		w.extend(now, time.Minute)
		waits.keep(host, w, now)
	}
	if len(waits.m) > maxHostWaits {
		t.Errorf("%d waits", len(waits.m))
	}
	a, _ := hostOf("https://example.com")
	b, good := hostOf("https://Example.com.")
	if !good || a.Host != b.Host {
		t.Errorf("a dot at the end makes another host: %v", b)
	}
	if _, good := hostOf("https://example.com.."); good {
		t.Error("two dots at the end are a host")
	}
}

func TestANodeThatIsNotThereIsNamedOnce(t *testing.T) {
	var r testRepo
	gone := cidOf([]byte("gone"))
	rec := r.put(pairs{"$type", followCollection, "subject", someDID(1)})
	top := r.put(pairs{"e", []any{pairs{"k", []byte(followKey(1)), "p", 0, "t", gone, "v", rec}}, "l", gone})
	p, err := readRepo(bytes.NewReader(r.car(r.put(pairs{"did", keyDID, "rev", revA, "data", top}), nil)), false)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.answerFor(keyDID, false); !errors.Is(err, errForm) {
		t.Errorf("a node twice: %v", err)
	}
	for what, bad := range map[string]link{"a short link": gone[:2], "another kind of CID": "\x01\x55" + gone[2:]} {
		var r testRepo
		top := r.put(pairs{"e", []any{pairs{"k", []byte(followKey(1)), "p", 0, "t", nil, "v", bad}}, "l", nil})
		for _, data := range []link{top, bad} {
			p, err := readRepo(bytes.NewReader(r.car(r.put(pairs{"did", keyDID, "rev", revA, "data", data}), nil)), false)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := p.answerFor(keyDID, false); !errors.Is(err, errForm) {
				t.Errorf("%s: %v", what, err)
			}
		}
	}
}

// Most nodes of a repository are leaves that hold posts alone. An account with
// many posts must not reach the bound of a call for them.
func TestALeafWithNoFollowIsNotKept(t *testing.T) {
	keys := account(30)
	for i := range 3000 {
		keys[fmt.Sprintf("app.bsky.feed.post/3m%011d", i)] = "a post"
		keys[fmt.Sprintf("app.bsky.graph.verification/3m%011d", i)] = "a post"
	}
	var r testRepo
	commit, _ := r.commit(keyDID, revA, keys)
	file := r.car(commit, nil)
	p, err := readRepo(bytes.NewReader(file), false)
	if err != nil {
		t.Fatal(err)
	}
	all := 0
	for _, b := range r.blocks {
		if bytes.HasPrefix(b, []byte{0xa2, 0x61, 'e'}) {
			all++
		}
	}
	if len(p.nodes) > all/2 {
		t.Errorf("%d nodes of %d stay", len(p.nodes), all)
	}
}

// The answer is the one of a service that keeps each node, for each order of
// the blocks, with and without since, and with leaves that are in no tree.
func TestADroppedLeafChangesNoAnswer(t *testing.T) {
	rnd := rand.New(rand.NewPCG(1, 2))
	collections := []string{"app.bsky.feed.post/", "app.bsky.graph.block/", "app.bsky.graph.block/", "app.bsky.graph.blocl/", "app.bsky.graph.follow./", followStart, followStart, "app.bsky.graph.follow0/", "app.bsky.graph.verification/"}
	for n := range 1200 {
		blocks := n%4 >= 2
		keys := map[string]string{}
		for range rnd.IntN(40) {
			c := collections[rnd.IntN(len(collections))]
			keys[fmt.Sprintf("%s3k%011d", c, rnd.IntN(50))] = someDID(rnd.IntN(50))
		}
		var r testRepo
		commit, _ := r.commit(keyDID, revA, keys)
		if n%2 == 1 {
			old := map[link]bool{}
			for c := range r.blocks {
				old[c] = true
			}
			for range 3 {
				keys[fmt.Sprintf("%s3k%011d", collections[rnd.IntN(len(collections))], rnd.IntN(50))] = someDID(rnd.IntN(50))
			}
			commit, _ = r.commit(keyDID, revB, keys)
			r.order = slices.DeleteFunc(r.order, func(c link) bool { return old[c] })
		}
		for _, k := range []string{"app.bsky.graph.block/zzz", "app.bsky.graph.follow./zzz", "app.bsky.graph.follow0/", "app.bsky.graph.follow1/a"} {
			if rnd.IntN(2) == 0 {
				r.put(pairs{"e", []any{pairs{"k", []byte(k), "p", 0, "t", nil, "v", commit}}, "l", nil})
			}
		}
		rnd.Shuffle(len(r.order), func(i, j int) { r.order[i], r.order[j] = r.order[j], r.order[i] })
		p, err := readRepo(bytes.NewReader(r.car(commit, nil)), blocks)
		if err != nil {
			t.Fatal(err)
		}
		all := &followRepo{root: p.root, commit: p.commit, follows: p.follows, blocks: blocks, blocked: p.blocked, nodes: map[link][]byte{}}
		for _, c := range r.order {
			if bytes.HasPrefix(r.blocks[c], []byte{0xa2, 0x61, 'e'}) {
				all.nodes[c] = r.blocks[c]
			}
		}
		got, end, err1 := p.answerFor(keyDID, n%2 == 0)
		want, wantEnd, err2 := all.answerFor(keyDID, n%2 == 0)
		if err1 != nil || err2 != nil || end != wantEnd || !slices.EqualFunc(got, want, func(a, b json.RawMessage) bool { return string(a) == string(b) }) {
			t.Fatalf("case %d: %v %v\ngot  %s\nwant %s", n, err1, err2, got, want)
		}
	}
}

// A caller that does not ask for blocks gets the answer that it got before
// there were any. One that asks gets each block, and only of a block record.
func TestBlocksComeWhenTheCallerAsks(t *testing.T) {
	keys := account(3)
	keys[blockStart+"3m00000000001"] = someDID(7)
	keys[blockStart+"3m00000000002"] = "no account"
	var r testRepo
	commit, _ := r.commit(keyDID, revA, keys)
	h, _ := recordsService(t, sendsFile(r.car(commit, nil)))
	plain := call(h, "FollowRecords", keyIn).Body.String()
	if strings.Contains(plain, "block") || strings.Count(plain, `"key"`) != 3 {
		t.Errorf("with no blocks: %s", plain)
	}
	both := call(h, "FollowRecords", `{"did":"`+keyDID+`","blocks":true}`).Body.String()
	for _, want := range []string{`{"key":"3m00000000001","record":"`, `","did":"` + someDID(7) + `","block":true}`, `{"key":"3m00000000002","record":"`, `","did":"","block":true}`} {
		if !strings.Contains(both, want) {
			t.Errorf("with blocks, the answer lacks %s: %s", want, both)
		}
	}
	if strings.Count(both, `"key"`) != 3+2+40 {
		t.Errorf("with blocks: %d keys", strings.Count(both, `"key"`))
	}
	// A follow record under the key of a block is no block.
	var odd testRepo
	rec := odd.put(pairs{"$type", followCollection, "subject", someDID(1)})
	top := odd.put(pairs{"e", []any{pairs{"k", []byte(blockStart + "3k00000000001"), "p", 0, "t", nil, "v", rec}}, "l", nil})
	p, err := readRepo(bytes.NewReader(odd.car(odd.put(pairs{"did", keyDID, "rev", revA, "data", top}), nil)), true)
	if err != nil {
		t.Fatal(err)
	}
	if lines, _, err := p.answerFor(keyDID, false); err != nil || strings.Contains(string(lines[0]), `"did"`) {
		t.Errorf("a follow record under a block key: %s %v", lines, err)
	}
	if _, _, err := p.answerFor(keyDID, true); !errors.Is(err, errForm) {
		t.Errorf("with no since: %v", err)
	}
}
