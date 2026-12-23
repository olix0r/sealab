package bsky

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/service"
)

const packList = "at://did:plc:bot/app.bsky.graph.list/" + keyA

// packRepo is a stand-in for the repository of an account: it holds records by
// collection and key, and it takes batches as the server does.
type packRepo struct {
	records map[string]map[string]json.RawMessage
	batches [][]packWrite
	answer  func(batch int) int // the status of a batch, after the records are made; nil for 200
	n       int
}

func packPDS(t *testing.T) (*pds, *packRepo) {
	p, r := newPDS(t), &packRepo{records: map[string]map[string]json.RawMessage{}}
	p.other = func(w http.ResponseWriter, q *http.Request) {
		c := q.URL.Query().Get("collection")
		switch q.URL.Path {
		case "/xrpc/com.atproto.repo.getRecord":
			v, ok := r.records[c][q.URL.Query().Get("rkey")]
			if !ok {
				w.WriteHeader(400)
				io.WriteString(w, `{"error":"RecordNotFound","message":"Could not locate record"}`)
				return
			}
			fmt.Fprintf(w, `{"uri":"at://x","cid":"bafyOLD","value":%s}`, v)
		case "/xrpc/com.atproto.repo.listRecords":
			keys := []string{}
			for k := range r.records[c] {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			at, _ := strconv.Atoi(q.URL.Query().Get("cursor"))
			end := min(at+100, len(keys))
			out := []string{}
			for _, k := range keys[at:end] {
				out = append(out, fmt.Sprintf(`{"uri":"at://did:plc:bot/%s/%s","cid":"c","value":%s}`, c, k, r.records[c][k]))
			}
			cursor := ""
			if end > at { // the real server gives a cursor with the last page too
				cursor = fmt.Sprintf(`"cursor":"%d",`, end)
			}
			fmt.Fprintf(w, `{%s"records":[%s]}`, cursor, strings.Join(out, ","))
		case "/xrpc/com.atproto.repo.applyWrites":
			var in struct {
				Repo   string
				Writes []packWrite
			}
			json.NewDecoder(q.Body).Decode(&in)
			if in.Repo != "did:plc:bot" || len(in.Writes) > 200 {
				w.WriteHeader(400)
				return
			}
			r.batches = append(r.batches, in.Writes)
			for _, x := range in.Writes {
				if r.records[x.Collection] == nil {
					r.records[x.Collection] = map[string]json.RawMessage{}
				}
				if x.RKey == "" {
					r.n++
					x.RKey = fmt.Sprintf("item%05d", r.n)
				}
				if strings.HasSuffix(x.Type, "#delete") {
					delete(r.records[x.Collection], x.RKey)
				} else {
					r.records[x.Collection][x.RKey] = x.Value
				}
			}
			if r.answer != nil {
				w.WriteHeader(r.answer(len(r.batches)))
			}
			io.WriteString(w, `{"results":[]}`)
		default:
			w.WriteHeader(404)
		}
	}
	return p, r
}

func (r *packRepo) members(list string) []string {
	out := []string{}
	for _, v := range r.records[packItemCollection] {
		var i packItem
		json.Unmarshal(v, &i)
		if i.List == list {
			out = append(out, i.Subject)
		}
	}
	sort.Strings(out)
	return out
}

func packHandler(t *testing.T, p *pds, log *slog.Logger, bound int) http.Handler {
	return service.Handler(NewAccount(AccountConfig{Name: "bsky.test", Session: newTestSession(t, p, nil), Log: log, MaxPackRecordsPerHour: bound}))
}

func dids(from, to int) []string {
	out := []string{}
	for i := from; i < to; i++ {
		out = append(out, "did:plc:"+strings.Repeat("a", 21)+string([]byte{'a' + byte(i/676), 'a' + byte(i/26%26), 'a' + byte(i%26)}))
	}
	return out
}

func packBody(name string, members []string, dry bool) string {
	b, _ := json.Marshal(packInput{Key: keyA, Name: name, Description: "Who they are.", Members: members, Dry: dry})
	return string(b)
}

func packCall(t *testing.T, h http.Handler, body string) packAnswer {
	t.Helper()
	code, ans := actCall(h, "StarterPack", body)
	var out packAnswer
	if code != 200 || json.Unmarshal([]byte(ans), &out) != nil {
		t.Fatalf("%d %s", code, ans)
	}
	return out
}

func TestAStarterPackIsMadeOnceAndThenHoldsWhatTheCallSays(t *testing.T) {
	p, r := packPDS(t)
	var logs bytes.Buffer
	h := packHandler(t, p, slog.New(slog.NewTextHandler(&logs, nil)), 5000)
	all := dids(0, 450)
	out := packCall(t, h, packBody("The pack", all, false))
	if out.URI != "at://did:plc:bot/app.bsky.graph.starterpack/"+keyA || out.Exists || len(out.Added) != 450 || len(out.Removed) != 0 {
		t.Fatalf("%+v", out)
	}
	if len(r.batches) != 3 || len(r.members(packList)) != 450 {
		t.Errorf("%d batches, %d members", len(r.batches), len(r.members(packList)))
	}
	pack := members(t, r.records[packCollection][keyA], "$type", "name", "description", "list", "createdAt")
	list := members(t, r.records[packListCollection][keyA], "$type", "name", "description", "purpose", "createdAt")
	if str(t, pack["list"]) != packList || str(t, pack["$type"]) != packCollection || str(t, list["purpose"]) != packListPurpose || str(t, list["name"]) != "The pack" {
		t.Errorf("pack %s, list %s", r.records[packCollection][keyA], r.records[packListCollection][keyA])
	}
	checkCreatedAt(t, pack["createdAt"])
	for _, w := range []string{"act=starter-pack", "added=450", "removed=0", "dry=false"} {
		if !strings.Contains(logs.String(), w) {
			t.Errorf("the log lacks %q: %s", w, logs.String())
		}
	}

	// The same call again writes nothing.
	if out = packCall(t, h, packBody("The pack", all, false)); !out.Exists || len(out.Added)+len(out.Removed) != 0 || len(r.batches) != 3 {
		t.Errorf("a second call: %+v, %d batches", out, len(r.batches))
	}

	// A change of members writes those alone, and a dry call writes none.
	next := append(dids(2, 450), dids(600, 601)...)
	for _, dry := range []bool{true, false} {
		out = packCall(t, h, packBody("The pack", next, dry))
		if fmt.Sprint(out.Added) != fmt.Sprint(dids(600, 601)) || fmt.Sprint(out.Removed) != fmt.Sprint(dids(0, 2)) {
			t.Errorf("dry %v: %+v", dry, out)
		}
		if want := map[bool]int{true: 3, false: 4}[dry]; len(r.batches) != want {
			t.Errorf("dry %v: %d batches, want %d", dry, len(r.batches), want)
		}
	}
	if len(r.batches[3]) != 3 || len(r.members(packList)) != 449 {
		t.Errorf("%d writes, %d members", len(r.batches[3]), len(r.members(packList)))
	}
}

// TestAStarterPackLeavesTheOtherListsAndMembersOfTheRecords holds that the
// call touches no item of another list, keeps the feeds of the pack, and takes
// out each item of an account that goes and a second item of one that stays.
func TestAStarterPackLeavesTheOtherListsAndMembersOfTheRecords(t *testing.T) {
	p, r := packPDS(t)
	h := packHandler(t, p, nil, 5000)
	m := dids(0, 2)
	packCall(t, h, packBody("The pack", m, false))
	other := "at://did:plc:bot/app.bsky.graph.list/" + keyB
	for k, v := range map[string]packItem{"other": {packItemCollection, m[0], other, "x"}, "twice": {packItemCollection, m[1], packList, "x"}, "gone1": {packItemCollection, dids(5, 6)[0], packList, "x"}, "gone2": {packItemCollection, dids(5, 6)[0], packList, "x"}} {
		r.records[packItemCollection][k], _ = json.Marshal(v)
	}
	r.records[packCollection][keyA] = json.RawMessage(`{"$type":"app.bsky.graph.starterpack","name":"The pack","description":"Who they are.","list":"` + packList + `","createdAt":"2025-01-02T03:04:05.000Z","feeds":[{"uri":"at://f"}]}`)
	out := packCall(t, h, packBody("Another name", m, false))
	if len(out.Added) != 0 || len(out.Removed) != 1 || fmt.Sprint(r.members(packList)) != fmt.Sprint(m) || len(r.members(other)) != 1 {
		t.Errorf("%+v, %v, %v", out, r.members(packList), r.members(other))
	}
	pack := members(t, r.records[packCollection][keyA], "$type", "name", "description", "list", "createdAt", "feeds")
	if str(t, pack["name"]) != "Another name" || str(t, pack["createdAt"]) != "2025-01-02T03:04:05.000Z" || string(pack["feeds"]) != `[{"uri":"at://f"}]` {
		t.Errorf("%s", r.records[packCollection][keyA])
	}
}

// TestALostAnswerOfABatchMakesNoMemberTwice holds that the same call goes on
// after a batch that the server made and whose answer is an error.
func TestALostAnswerOfABatchMakesNoMemberTwice(t *testing.T) {
	p, r := packPDS(t)
	h := packHandler(t, p, nil, 5000)
	r.answer = func(batch int) int { return map[bool]int{true: 502, false: 200}[batch == 2] }
	body := packBody("The pack", dids(0, 450), false)
	if code, ans := actCall(h, "StarterPack", body); code != 500 || codeOf(t, ans) != "unknown" {
		t.Fatalf("%d %s", code, ans)
	}
	if out := packCall(t, h, body); len(out.Added) != 52 || len(r.records[packItemCollection]) != 450 {
		t.Errorf("%d added, %d items", len(out.Added), len(r.records[packItemCollection]))
	}
	r.answer = func(int) int { return 400 }
	if code, ans := actCall(h, "StarterPack", packBody("The pack", dids(0, 449), false)); code != 400 || codeOf(t, ans) != "invalid_argument" {
		t.Errorf("%d %s", code, ans)
	}
}

func TestTheBoundOfStarterPacksCountsRecordsAndZeroRefusesEachCall(t *testing.T) {
	p, r := packPDS(t)
	if code, ans := actCall(packHandler(t, p, nil, 0), "StarterPack", packBody("The pack", dids(0, 1), true)); code != 503 || !strings.Contains(ans, "bound of 0 starter pack records") || len(p.requests()) != 0 {
		t.Errorf("%d %s, %d requests", code, ans, len(p.requests()))
	}
	h := packHandler(t, p, nil, 12)
	if code, ans := actCall(h, "StarterPack", packBody("The pack", dids(0, 11), false)); code != 503 || !strings.Contains(ans, "bound of 12") || len(r.batches) != 0 {
		t.Errorf("%d %s, %d batches", code, ans, len(r.batches))
	}
	packCall(t, h, packBody("The pack", dids(0, 10), false)) // ten members and the two records
	if code, _ := actCall(h, "StarterPack", packBody("The pack", dids(0, 9), false)); code != 503 {
		t.Errorf("a record above the bound: %d", code)
	}
	packCall(t, h, packBody("The pack", dids(0, 10), false)) // nothing to write, so nothing to count
}

func TestAStarterPackRefusesABodyThatDoesNotFit(t *testing.T) {
	p, _ := packPDS(t)
	h := packHandler(t, p, nil, 5000)
	one := dids(0, 1)
	for name, in := range map[string]packInput{
		"key":         {Key: "self", Name: "a", Members: one},
		"no name":     {Key: keyA, Members: one},
		"long name":   {Key: keyA, Name: strings.Repeat("a", 51), Members: one},
		"65 bytes":    {Key: keyA, Name: strings.Repeat("é", 32) + "a", Members: one},
		"description": {Key: keyA, Name: "a", Description: strings.Repeat("a", 301), Members: one},
		"no members":  {Key: keyA, Name: "a"},
		"501 members": {Key: keyA, Name: "a", Members: dids(0, 501)},
		"twice":       {Key: keyA, Name: "a", Members: append(dids(0, 1), one...)},
		"a handle":    {Key: keyA, Name: "a", Members: []string{"alice.example"}},
	} {
		b, _ := json.Marshal(in)
		if code, ans := actCall(h, "StarterPack", string(b)); code != 400 || codeOf(t, ans) != "invalid_argument" {
			t.Errorf("%s: %d %s", name, code, ans)
		}
	}
	if n := len(p.requests()); n != 0 {
		t.Errorf("the service made %d requests", n)
	}
	if out := packCall(t, h, packBody(strings.Repeat("a", 36)+strings.Repeat("é", 14), dids(0, 500), true)); len(out.Added) != 500 {
		t.Errorf("%d added", len(out.Added))
	}
}

// TestAReadOfAStarterPackThatFailsWritesNothing holds that a list that came
// in part does not count as a pack with few members.
func TestAReadOfAStarterPackThatFailsWritesNothing(t *testing.T) {
	p, r := packPDS(t)
	h := packHandler(t, p, nil, 5000)
	packCall(t, h, packBody("The pack", dids(0, 150), false))
	whole, batches := p.other, len(r.batches)
	for _, status := range []int{400, 429, 500} {
		p.other = func(w http.ResponseWriter, q *http.Request) {
			if q.URL.Query().Get("cursor") != "" {
				w.WriteHeader(status)
				return
			}
			whole(w, q)
		}
		if code, ans := actCall(h, "StarterPack", packBody("The pack", dids(0, 150), false)); code != 503 {
			t.Errorf("%d: %d %s", status, code, ans)
		}
	}
	if len(r.batches) != batches {
		t.Errorf("the service wrote %d batches", len(r.batches)-batches)
	}
}

// TestAStarterPackTakesNoRecordThatIsNotItsOwn holds that a key which names a
// list of another kind, or a pack of another list, is refused, so that no call
// turns a list of the owner into a pack and empties it.
func TestAStarterPackTakesNoRecordThatIsNotItsOwn(t *testing.T) {
	listOf := func(purpose string) string {
		return `{"$type":"app.bsky.graph.list","name":"Mine","createdAt":"2025-01-02T03:04:05.000Z"` + purpose + `}`
	}
	packOf := func(list string) string {
		return `{"$type":"app.bsky.graph.starterpack","name":"Mine","createdAt":"2025-01-02T03:04:05.000Z"` + list + `}`
	}
	const good = `,"purpose":"app.bsky.graph.defs#referencelist"`
	for name, c := range map[string]struct{ list, pack string }{
		"a modlist":                    {listOf(`,"purpose":"app.bsky.graph.defs#modlist"`), ""},
		"a curatelist":                 {listOf(`,"purpose":"app.bsky.graph.defs#curatelist"`), ""},
		"a list with no purpose":       {listOf(""), ""},
		"a purpose that is no text":    {listOf(`,"purpose":7`), ""},
		"a pack of another list":       {listOf(good), packOf(`,"list":"at://did:plc:bot/app.bsky.graph.list/` + keyB + `"`)},
		"that pack with no list":       {"", packOf(`,"list":"at://did:plc:bot/app.bsky.graph.list/` + keyB + `"`)},
		"a pack that names no list":    {listOf(good), packOf("")},
		"a modlist below its own pack": {listOf(`,"purpose":"app.bsky.graph.defs#modlist"`), packOf(`,"list":"` + packList + `"`)},
	} {
		p, r := packPDS(t)
		r.records[packListCollection], r.records[packCollection] = map[string]json.RawMessage{}, map[string]json.RawMessage{}
		if c.list != "" {
			r.records[packListCollection][keyA] = json.RawMessage(c.list)
		}
		if c.pack != "" {
			r.records[packCollection][keyA] = json.RawMessage(c.pack)
		}
		item, _ := json.Marshal(packItem{packItemCollection, dids(9, 10)[0], packList, "x"})
		r.records[packItemCollection] = map[string]json.RawMessage{"mine": item}
		h := packHandler(t, p, nil, 5000)
		for _, dry := range []bool{true, false} {
			code, ans := actCall(h, "StarterPack", packBody("The pack", dids(0, 2), dry))
			if code == 200 || codeOf(t, ans) != "already_exists" {
				t.Errorf("%s, dry %v: %d %s", name, dry, code, ans)
			}
		}
		if len(r.batches) != 0 || len(r.records[packItemCollection]) != 1 {
			t.Errorf("%s: %d batches, %d items", name, len(r.batches), len(r.records[packItemCollection]))
		}
	}
}
