package bsky

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"tangled.org/olix0r.net/sealab/internal/service"
)

// The limits of the endpoint StarterPack. The lexicon of the starter pack
// allows a name of 50 graphemes and a description of 300, and the service
// counts characters, which are at least as many as graphemes. The list of the
// pack has the same name, and its lexicon allows 64 bytes. Bluesky's app shows
// and follows at most 500 members.
const (
	maxPackName        = 50
	maxPackNameBytes   = 64
	maxPackDescription = 300
	maxPackMembers     = 500
)

const (
	packCollection     = "app.bsky.graph.starterpack"
	packListCollection = "app.bsky.graph.list"
	packItemCollection = "app.bsky.graph.listitem"
	packListPurpose    = "app.bsky.graph.defs#referencelist"
)

// maxWrites is the most writes that the server takes in one applyWrites.
const maxWrites = 200

// maxItemPages bounds the read of the account's records of one collection, so
// that a server that always gives a cursor cannot hold a call. The server gives a cursor with
// each page that holds a record, so the last page is an empty one. The read
// of the list items holds those of every list of the account, and not of the
// pack alone.
const maxItemPages = 500

type packInput struct {
	Key         string   `json:"key" jsonschema:"The record key of the starter pack and of its list, 13 characters of base32 in lower case. The same key names the same pack at each call."`
	Name        string   `json:"name" jsonschema:"The name of the pack: from 1 to 50 characters, and at most 64 bytes."`
	Description string   `json:"description" jsonschema:"The description of the pack: at most 300 characters."`
	Members     []string `json:"members" jsonschema:"The DIDs of all members of the pack, from 1 to 500, and none twice. The service takes out each member that is not here."`
	Dry         bool     `json:"dry,omitempty" jsonschema:"True writes nothing, and the answer says what a call without it would write."`
}

type packAnswer struct {
	URI     string   `json:"uri" jsonschema:"The URI of the starter pack."`
	Exists  bool     `json:"exists" jsonschema:"Whether the pack existed before the call."`
	Added   []string `json:"added" jsonschema:"The DIDs that the call put into the pack, or would put."`
	Removed []string `json:"removed" jsonschema:"The DIDs that the call took out of the pack, or would take."`
}

// packWrite is one write of applyWrites.
type packWrite struct {
	Type       string          `json:"$type"`
	Collection string          `json:"collection"`
	RKey       string          `json:"rkey,omitempty"`
	Value      json.RawMessage `json:"value,omitempty"`
}

type packItem struct {
	Type      string `json:"$type"`
	Subject   string `json:"subject"`
	List      string `json:"list"`
	CreatedAt string `json:"createdAt"`
}

func checkPack(in packInput) error {
	if !keyForm.MatchString(in.Key) {
		return service.Errorf(service.InvalidArgument, "key is %q, and it must be 13 characters of base32 in lower case", in.Key)
	}
	for _, t := range []struct {
		name, text string
		least, max int
	}{{"name", in.Name, 1, maxPackName}, {"description", in.Description, 0, maxPackDescription}} {
		if !utf8.ValidString(t.text) || strings.ContainsRune(t.text, utf8.RuneError) {
			return service.Errorf(service.InvalidArgument, "%s is not valid UTF-8 or holds U+FFFD", t.name)
		}
		if n := utf8.RuneCountInString(t.text); n < t.least || n > t.max {
			return service.Errorf(service.InvalidArgument, "%s has %d characters, and it must have from %d to %d", t.name, n, t.least, t.max)
		}
	}
	if n := len(in.Name); n > maxPackNameBytes {
		return service.Errorf(service.InvalidArgument, "name has %d bytes, and it must have at most %d", n, maxPackNameBytes)
	}
	if n := len(in.Members); n < 1 || n > maxPackMembers {
		return service.Errorf(service.InvalidArgument, "members has %d entries, and it must have from 1 to %d", n, maxPackMembers)
	}
	seen := map[string]bool{}
	for _, did := range in.Members {
		if !didRE.MatchString(did) {
			return service.Errorf(service.InvalidArgument, "members has %q, and a member must be did:plc: and 24 characters of base32 in lower case, or did:web:HOST", did)
		}
		if seen[did] {
			return service.Errorf(service.InvalidArgument, "members has %q twice", did)
		}
		seen[did] = true
	}
	return nil
}

// starterPack makes the pack of a key hold what the call says. It reads what
// the repository holds at each call and writes the difference, so a call that
// failed half way, or whose answer was lost, goes on when the caller sends it
// again, and it makes no record twice.
func (a *actor) starterPack(ctx context.Context, in packInput) (out packAnswer, err error) {
	defer func() {
		a.record(ctx, "starter-pack", "", createdAnswer{URI: out.URI}, err, slog.Bool("dry", in.Dry), slog.Int("members", len(in.Members)), slog.Int("added", len(out.Added)), slog.Int("removed", len(out.Removed)))
	}()
	if err := checkPack(in); err != nil {
		return out, err
	}
	if a.c.MaxPackRecordsPerHour == 0 {
		return out, a.admit(ctx, &a.packs, 0, "starter pack record", "starter pack records")
	}
	a.packMu.Lock()
	defer a.packMu.Unlock()
	did, _, err := a.c.Session.Account(ctx)
	if err != nil {
		return out, err
	}
	writes, plan, err := a.planPack(ctx, did, in)
	if err != nil || in.Dry {
		return plan, err
	}
	if err := a.admitN(ctx, &a.packs, a.c.MaxPackRecordsPerHour, len(writes), "starter pack record", "starter pack records"); err != nil {
		return out, err
	}
	for len(writes) > 0 {
		n := min(len(writes), maxWrites)
		if err := a.applyWrites(ctx, did, writes[:n], "made"); err != nil {
			return out, err
		}
		writes = writes[n:]
	}
	return plan, nil
}

// planPack reads the pack of a call and gives the writes that make it hold
// what the call says: first its list and the pack, then the members that go,
// then those that come.
func (a *actor) planPack(ctx context.Context, did string, in packInput) ([]packWrite, packAnswer, error) {
	list := "at://" + did + "/" + packListCollection + "/" + in.Key
	out := packAnswer{URI: "at://" + did + "/" + packCollection + "/" + in.Key, Added: []string{}, Removed: []string{}}
	now := time.Now().UTC().Format(createdAtLayout)
	var writes []packWrite
	for _, r := range []struct {
		collection string
		set        map[string]string
		own        string // the member that tells the record of a pack from another of the owner's
	}{
		{packListCollection, map[string]string{"purpose": packListPurpose}, "purpose"},
		{packCollection, map[string]string{"list": list}, "list"},
	} {
		old, _, err := a.currentRecord(ctx, did, r.collection, in.Key)
		if err != nil {
			return nil, packAnswer{}, err
		}
		if old != nil {
			// A list that the owner made in the app, such as a modlist, must
			// not become the list of a pack, which would empty it.
			var held string
			if json.Unmarshal(old[r.own], &held) != nil || held != r.set[r.own] {
				return nil, packAnswer{}, service.Errorf(service.AlreadyExists, "the key %q names another record in %s, whose %s is not that of this pack", in.Key, r.collection, r.own)
			}
		}
		r.set["$type"], r.set["name"], r.set["description"] = r.collection, in.Name, in.Description
		kind := "update"
		if old == nil {
			kind, old = "create", map[string]json.RawMessage{"createdAt": quoted(now)}
		} else if r.collection == packCollection {
			out.Exists = true
		}
		changed := kind == "create"
		for k, v := range r.set {
			var held string
			if json.Unmarshal(old[k], &held) != nil || held != v {
				old[k], changed = quoted(v), true
			}
		}
		if !changed {
			continue
		}
		value, err := rawObject(old)
		if err != nil {
			return nil, packAnswer{}, service.Errorf(service.Internal, "the service cannot encode the record")
		}
		writes = append(writes, packWrite{Type: "com.atproto.repo.applyWrites#" + kind, Collection: r.collection, RKey: in.Key, Value: value})
	}
	want := map[string]bool{}
	for _, m := range in.Members {
		want[m] = true
	}
	held, gone := map[string]bool{}, map[string]bool{}
	err := eachRecord(ctx, a, did, packItemCollection, func(uri string, item packItem) {
		key := uri[strings.LastIndexByte(uri, '/')+1:]
		if item.List != list {
			return
		}
		if want[item.Subject] && !held[item.Subject] {
			held[item.Subject] = true
			return
		}
		if !want[item.Subject] && !gone[item.Subject] {
			gone[item.Subject] = true
			out.Removed = append(out.Removed, item.Subject)
		}
		writes = append(writes, packWrite{Type: "com.atproto.repo.applyWrites#delete", Collection: packItemCollection, RKey: key})
	})
	if err != nil {
		return nil, packAnswer{}, err
	}
	for _, m := range in.Members {
		if held[m] {
			continue
		}
		value, err := json.Marshal(packItem{Type: packItemCollection, Subject: m, List: list, CreatedAt: now})
		if err != nil {
			return nil, packAnswer{}, service.Errorf(service.Internal, "the service cannot encode the record")
		}
		out.Added = append(out.Added, m)
		writes = append(writes, packWrite{Type: "com.atproto.repo.applyWrites#create", Collection: packItemCollection, Value: value})
	}
	return writes, out, nil
}

// eachRecord calls f for each record of a collection of the account's
// repository. The AppView can be behind the repository, so a plan from the
// AppView could write a record twice or miss one.
func eachRecord[V any](ctx context.Context, a *actor, did, collection string, f func(uri string, value V)) error {
	q := url.Values{"repo": {did}, "collection": {collection}, "limit": {"100"}}
	for range maxItemPages {
		status, ans, err := a.c.Session.Call(ctx, http.MethodGet, "com.atproto.repo.listRecords", q, nil)
		if err != nil {
			return unsent(err)
		}
		if status != http.StatusOK {
			stateErrorType(ctx, errUpstream)
			return service.Errorf(service.Unavailable, "the server answered the read of %s with the status %d", collection, status)
		}
		var page struct {
			Cursor  string
			Records []struct {
				URI   string
				Value V
			}
		}
		if len(ans) > maxAnswer || json.Unmarshal(ans, &page) != nil {
			return service.Errorf(service.Internal, "the server's list of records is above 1 MiB or not in its form")
		}
		for _, r := range page.Records {
			f(r.URI, r.Value)
		}
		if page.Cursor == "" || len(page.Records) == 0 {
			return nil
		}
		q.Set("cursor", page.Cursor)
	}
	return service.Errorf(service.Internal, "the account's records of %s have more than %d pages", collection, maxItemPages)
}

// applyWrites sends one batch, which the server makes whole or not at all.
// The caller names the effect that is not known after a failure: "made" or "deleted".
func (a *actor) applyWrites(ctx context.Context, did string, writes []packWrite, effect string) error {
	body, err := json.Marshal(struct {
		Repo   string      `json:"repo"`
		Writes []packWrite `json:"writes"`
	}{did, writes})
	if err != nil {
		return service.Errorf(service.Internal, "the service cannot encode the records")
	}
	status, ans, err := a.c.Session.Call(ctx, http.MethodPost, "com.atproto.repo.applyWrites", nil, body)
	var sent sentError
	switch {
	case errors.As(err, &sent):
		return service.Errorf(service.Unknown, "%s, and the server may have %s the records", sent.cause.Message, effect)
	case err != nil:
		return err
	case status == http.StatusBadRequest:
		return service.Errorf(service.InvalidArgument, "the server refused the records with status 400%s", quoteError(ans))
	case status != http.StatusOK:
		stateErrorType(ctx, errUpstream)
		return service.Errorf(service.Unknown, "the server answered with the status %d, and it may have %s the records", status, effect)
	}
	return nil
}

// unsent gives the cause of a read that failed: a read changes nothing, so its
// failure is unavailable also when the server may have got it.
func unsent(err error) error {
	var sent sentError
	if errors.As(err, &sent) {
		return sent.cause
	}
	return err
}
