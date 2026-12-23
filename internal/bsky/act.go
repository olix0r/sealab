package bsky

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"tangled.org/olix0r.net/sealab/internal/service"
	"tangled.org/olix0r.net/sealab/internal/servicetoken"
)

// tidForm is the form of a record key that a call may name, without anchors.
// This is a belief that nobody checked against a real server: createRecord
// takes a key of the form tid, 13 characters of base32 in lower case, for a
// like and for a post.
const tidForm = `[a-z2-7]{13}`

// keyForm is the form of the member key of Like and Reply.
var keyForm = regexp.MustCompile(`^` + tidForm + `$`)

// didForm is the form of a DID that a call may name, without anchors. This is
// a belief that nobody checked against a real server, as for postForm. A
// did:web with a port does not match.
const didForm = `did:(` + servicetoken.PLC + `|web:[a-z0-9.-]{1,253})`

// maxText is the most bytes of the text of a reply. The service counts no
// graphemes, so this bound is above the server's own bound of 300 graphemes
// and it only keeps a body small.
const maxText = 3000

// actWindow is how long a call counts against its bound.
const actWindow = time.Hour

// createdAtLayout is the form of createdAt. This is a belief that nobody
// checked against a real server: the server takes this form.
const createdAtLayout = "2006-01-02T15:04:05.000Z"

type postRef struct {
	URI string `json:"uri" jsonschema:"The at:// URI of the post, in the form at://did:plc:IDENTIFIER/COLLECTION/KEY, where IDENTIFIER is 24 characters of base32 in lower case (or did:web:HOST), COLLECTION is the collection of posts that the endpoint names, and KEY is 13 such characters."`
	CID string `json:"cid" jsonschema:"The CID of the post: one or more ASCII letters and digits."`
}

type likeInput struct {
	postRef
	Key *string `json:"key,omitempty" jsonschema:"The record key, 13 characters of base32 in lower case. The caller picks it and sends the same key on each try of one act: when the record of the key exists and is the same act, the call succeeds with that record. Absent: the server picks the key, and a second call makes a second record."`
}

type replyInput struct {
	Root   postRef `json:"root" jsonschema:"The post that starts the thread."`
	Parent postRef `json:"parent" jsonschema:"The post that the reply answers."`
	Text   string  `json:"text" jsonschema:"The text of the reply: valid UTF-8 without U+FFFD, from 1 to 3000 bytes."`
	Key    *string `json:"key,omitempty" jsonschema:"The record key, 13 characters of base32 in lower case. The caller picks it and sends the same key on each try of one act: when the record of the key exists and is the same act, the call succeeds with that record. Absent: the server picks the key, and a second call makes a second record."`
}

type postInput struct {
	Text  string   `json:"text" jsonschema:"The text of the post: valid UTF-8 without U+FFFD, from 1 to 3000 bytes."`
	Links []string `json:"links,omitempty" jsonschema:"The parts of the text that are links. Each is an https URL in printable ASCII, with a host and no user name, that stands in the text exactly once, and no two overlap. Bluesky only."`
	Pack  *string  `json:"pack,omitempty" jsonschema:"The key of a starter pack of the account, which the post shows as a card. Bluesky only."`
	Key   *string  `json:"key,omitempty" jsonschema:"The record key, 13 characters of base32 in lower case. The caller picks it and sends the same key on each try of one act: when the record of the key exists and is the same act, the call succeeds with that record. Absent: the server picks the key, and a second call makes a second record."`
}

type followInput struct {
	DID string  `json:"did" jsonschema:"The DID of the account to follow: did:plc: and 24 characters of base32 in lower case, or did:web:HOST."`
	Key *string `json:"key,omitempty" jsonschema:"The record key, 13 characters of base32 in lower case. The caller picks it and sends the same key on each try of one act: when the record of the key exists and is the same act, the call succeeds with that record. Absent: the server picks the key, and a second call makes a second record."`
}

type createdAnswer struct {
	URI string `json:"uri" jsonschema:"The URI of the new record."`
	CID string `json:"cid" jsonschema:"The CID of the new record."`
}

// The records that the service writes. They have fixed fields, so that no
// member of a call reaches the request except uri, cid, text and links.
type refRecord struct {
	URI string `json:"uri"`
	CID string `json:"cid"`
}

type likeRecord struct {
	Type      string    `json:"$type"`
	Subject   refRecord `json:"subject"`
	CreatedAt string    `json:"createdAt"`
}

type replyRef struct {
	Root   refRecord `json:"root"`
	Parent refRecord `json:"parent"`
}

type replyRecord struct {
	Type      string   `json:"$type"`
	Text      string   `json:"text"`
	Reply     replyRef `json:"reply"`
	CreatedAt string   `json:"createdAt"`
}

type threadRecord struct {
	Type      string     `json:"$type"`
	Text      string     `json:"text"`
	Facets    []facet    `json:"facets,omitempty"`
	Embed     *packEmbed `json:"embed,omitempty"`
	CreatedAt string     `json:"createdAt"`
}

type followRecord struct {
	Type      string `json:"$type"`
	Subject   string `json:"subject"`
	CreatedAt string `json:"createdAt"`
}

type createRecord struct {
	Repo       string `json:"repo"`
	Collection string `json:"collection"`
	RKey       string `json:"rkey,omitempty"`
	Record     any    `json:"record"`
}

// actor holds the times of the calls that passed a bound in the last hour.
type actor struct {
	c AccountConfig

	mu        sync.Mutex
	likes     []time.Time
	replies   []time.Time
	posts     []time.Time
	follows   []time.Time
	unfollows []time.Time
	labelers  []time.Time
	packs     []time.Time // one time for each record

	// packMu makes one call of StarterPack at a time: two calls that both read
	// a pack before either writes would both write the same member.
	packMu sync.Mutex
}

// endpoints returns the endpoints Like, Reply, Post, Follow and Unfollow and,
// for Bluesky, Labeler and StarterPack.
func (a *actor) endpoints() []service.Endpoint {
	const failures = " Errors: invalid_argument for a body that does not fit the input, for a value of the form above that it does not have, or when the server refuses the record with status 400; unavailable when the service's bound in an hour is reached, when the session has no sign-in, because the key file cannot serve or the server refuses the sign-in, when the server answers with a status other than 200 and 400, or when it refuses the connection or does not answer within 30 seconds; internal when an answer of status 200 is above 1 MiB, is not one JSON object, or has no uri or no cid."
	const actFailures = " Errors: invalid_argument for a body that does not fit the input, for a value of the form above that it does not have, or when the server refuses the record with status 400 and the key names no record; already_exists when the key names another record; unavailable when the service's bound in an hour is reached, when the session has no sign-in, because the key file cannot serve or the server refuses the sign-in, or when the server refuses the connection, and nothing was sent; and, with key, when the read of the record of the key gets no answer or a status other than 200 and 400, and the caller may then send the same key again; unknown when the record may exist: the server does not answer within 30 seconds or not in full, or answers with a status other than 200 and 400, and the caller then sends the same key again; internal when an answer of status 200 is above 1 MiB, is not one JSON object, or has no uri or no cid, or when the answer of the read of the key has no uri, no cid or no value."
	const key = " With the member key, the service sends the key as the rkey of the record. When the server refuses the record with status 400, the service reads the record of the key: when it is the same act (for Like the same uri and cid, for Reply the same text, root and parent, for Post the same text, links and pack and no reply, for Follow the same account), the call succeeds with the uri and the cid of that record, and createdAt is not compared."
	const answer = " The answer holds the uri and the cid of the new record, and nothing else of the server's answer."
	like, post := a.c.Network.id("feed.like"), a.c.Network.id("feed.post")
	out := []service.Endpoint{
		{
			Name:        "Like",
			Description: "Likes one post with the record " + like + ". The uri must have the form at://did:plc:IDENTIFIER/" + post + "/KEY, where IDENTIFIER is 24 characters of base32 in lower case (or did:web:HOST) and KEY is 13 such characters; the cid is one or more ASCII letters and digits." + key + answer + " The service refuses the call when it has made the bound of likes in the last hour, and it counts each call that may send a record, whatever its end." + actFailures,
			Call:        service.Typed(a.like),
		},
		{
			Name:        "Reply",
			Description: "Replies to one post with the record " + post + ", which holds the text, the root and the parent, and no facet, embed, label or language. Each uri must have the form at://did:plc:IDENTIFIER/" + post + "/KEY, where IDENTIFIER is 24 characters of base32 in lower case (or did:web:HOST) and KEY is 13 such characters; each cid is one or more ASCII letters and digits. The text must be valid UTF-8 without U+FFFD, from 1 to 3000 bytes." + key + answer + " The service refuses the call when it has made the bound of replies in the last hour, and it counts each call that may send a record, whatever its end." + actFailures,
			Call:        service.Typed(a.reply),
		},
		{
			Name:        "Post",
			Description: "Writes one post that answers no other, with the record " + post + ", which holds the text, a facet for each link of the member links, a card of the starter pack of the member pack, and no reply, label or language. The text must be valid UTF-8 without U+FFFD, from 1 to 3000 bytes. The service finds each link in the text and computes its offsets. With pack, it first reads the pack: not_found when the account has none with that key, and the error of the read when the read fails, which is never unknown, because no post was sent." + key + answer + " The service refuses the call when it has made the bound of posts in the last hour, which is 0 unless the operator sets it, and it counts each call that may send a record, whatever its end." + actFailures,
			Call:        service.Typed(a.post),
		},
	}
	out = append(out, service.Endpoint{
		Name:        "Follow",
		Description: "Follows one account with the record " + a.c.Network.id("graph.follow") + ", which holds the account's DID. The did must be did:plc: and 24 characters of base32 in lower case, or did:web:HOST. The service does not know whom the account follows, so a second call with no key, or with another one, makes a second record." + key + answer + " The service refuses the call when it has made the bound of follows in the last hour, which is 0 unless the operator sets it, and it counts each call that may send a record, whatever its end." + actFailures,
		Call:        service.Typed(a.follow),
	}, service.Endpoint{
		Name:        "Unfollow",
		Description: "Takes back each follow of one account: it deletes each record " + a.c.Network.id("graph.follow") + " of the account's own repository whose subject is the did. The did must be did:plc: and 24 characters of base32 in lower case, or did:web:HOST. The service reads the records of that collection through com.atproto.repo.listRecords on the account's server, every page, and deletes the matching ones in batches. It deletes all of them, because Follow can make two records for one account. The answer is {\"removed\": [URI, ...]}, the records that it deleted. When the account follows nobody by that did, the list is empty, and that is no error. So a second call with the same body changes nothing, and after any failure the caller sends the same call again. The service refuses the call when it has made the bound of unfollows in the last hour, which is 0 unless the operator sets it, and with the bound 0 it refuses each call; it counts each call that may delete a record, whatever its end. Errors: invalid_argument for a body that does not fit the input, or when the server refuses the delete with status 400; unavailable when the bound is reached, when the session has no sign-in, when the server refuses the connection, or when a read gets no answer or a status other than 200; unknown when a delete was sent and its answer did not come in full, or came with a status other than 200 and 400, so a record may be gone; internal when the answer of a read is above 1 MiB or not in its form.",
		Call:        service.Typed(a.unfollow),
	})
	if a.c.Network.full {
		out = append(out, service.Endpoint{
			Name:        "Labeler",
			Description: "Sets the policies of the labeler in the record app.bsky.labeler.service with the key self, in the account's repository. The body holds policies, with labelValues and labelValueDefinitions. Each label value must match ^[a-z]([a-z-]{0,62}[a-z])?$ and appear once; each definition has an identifier that is one of labelValues and appears once, a severity (inform, alert or none), blurs (content, media or none), defaultSetting (ignore, warn or hide), adultOnly, and at least one locale with a lang that is not empty, a name of at most 64 bytes and a description of at most 10000 bytes. The service reads the current record, keeps each member other than policies as it is, and writes the record with the new policies and the cid of the old record as swapRecord; when the record does not exist, it writes a new one with createdAt." + answer + " The service refuses the call when it has made the bound of labeler writes in the last hour, and it counts each call that may send a record, whatever its end." + failures,
			Call:        service.Typed(a.labeler),
		}, service.Endpoint{
			Name:        "StarterPack",
			Description: "Makes one starter pack of the account hold what the body says: its name, its description and all its members. The pack has the records " + packCollection + " and " + packListCollection + ", both with the key of the body, and one record " + packItemCollection + " for each member. The key is 13 characters of base32 in lower case, the name has from 1 to 50 characters and at most 64 bytes, the description has at most 300, and members has from 1 to 500 DIDs, none twice, each did:plc: and 24 characters of base32 in lower case, or did:web:HOST. The service reads what the account's repository holds and writes the difference alone: it makes the pack when the key names none, and it takes out each member that is not in the body. It keeps the other members of the two records, such as the feeds. So a second call with the same body writes nothing, and after any failure the caller sends the same call again. With dry, the service writes nothing. The answer holds the uri of the pack, whether it existed, and the DIDs that the call added and removed, or with dry would add and remove. The service refuses the call when the records that it must write would pass its bound of starter pack records in the last hour, which is 0 unless the operator sets it, and with the bound 0 it refuses each call. Errors: invalid_argument for a body that does not fit the input, or when the server refuses the records with status 400; already_exists, with nothing written, when the key names a list that is not the list of a starter pack, or a starter pack of another list; unavailable when the bound is reached, when the session has no sign-in, when the server refuses the connection, or when a read gets no answer or a status other than 200 and 400; unknown when some of the records may exist; internal when the answer of a read is not in its form.",
			Call:        service.Typed(a.starterPack),
		})
	}
	return out
}

func (a *actor) like(ctx context.Context, in likeInput) (out createdAnswer, err error) {
	var on string
	var found bool
	defer func() { a.record(ctx, "like", on, out, err, existing(found)...) }()
	if a.c.Network.postURI.MatchString(in.URI) {
		on = in.URI
	}
	if err := a.checkRef("", in.postRef); err != nil {
		return out, err
	}
	key, err := checkKey(in.Key)
	if err != nil {
		return out, err
	}
	if err := a.admit(ctx, &a.likes, a.c.MaxLikesPerHour, "like", "likes"); err != nil {
		return out, err
	}
	out, found, err = a.create(ctx, a.c.Network.id("feed.like"), key, func(now string) any {
		return likeRecord{Type: a.c.Network.id("feed.like"), Subject: refRecord(in.postRef), CreatedAt: now}
	}, func(raw []byte) bool {
		var r likeRecord
		return json.Unmarshal(raw, &r) == nil && r.Subject == refRecord(in.postRef)
	})
	return out, err
}

func (a *actor) reply(ctx context.Context, in replyInput) (out createdAnswer, err error) {
	var on string
	var found bool
	defer func() { a.record(ctx, "reply", on, out, err, existing(found)...) }()
	if a.c.Network.postURI.MatchString(in.Parent.URI) {
		on = in.Parent.URI
	}
	if err := a.checkRef("root.", in.Root); err != nil {
		return out, err
	}
	if err := a.checkRef("parent.", in.Parent); err != nil {
		return out, err
	}
	if err := checkText(in.Text); err != nil {
		return out, err
	}
	key, err := checkKey(in.Key)
	if err != nil {
		return out, err
	}
	if err := a.admit(ctx, &a.replies, a.c.MaxRepliesPerHour, "reply", "replies"); err != nil {
		return out, err
	}
	want := replyRecord{Text: in.Text, Reply: replyRef{Root: refRecord(in.Root), Parent: refRecord(in.Parent)}}
	out, found, err = a.create(ctx, a.c.Network.id("feed.post"), key, func(now string) any {
		want.Type, want.CreatedAt = a.c.Network.id("feed.post"), now
		return want
	}, func(raw []byte) bool {
		var r replyRecord
		return json.Unmarshal(raw, &r) == nil && r.Text == want.Text && r.Reply == want.Reply
	})
	return out, err
}

func (a *actor) post(ctx context.Context, in postInput) (out createdAnswer, err error) {
	var found bool
	defer func() { a.record(ctx, "post", "", out, err, existing(found)...) }()
	if err := checkText(in.Text); err != nil {
		return out, err
	}
	if (len(in.Links) > 0 || in.Pack != nil) && !a.c.Network.full {
		return out, service.Errorf(service.InvalidArgument, "the service knows no links and no pack of %s", a.c.Network.name)
	}
	facets, err := linkFacets(in.Text, in.Links)
	if err != nil {
		return out, err
	}
	if in.Pack != nil && !keyForm.MatchString(*in.Pack) {
		return out, service.Errorf(service.InvalidArgument, "pack is %q, and it must be 13 characters of base32 in lower case", *in.Pack)
	}
	key, err := checkKey(in.Key)
	if err != nil {
		return out, err
	}
	if err := a.admit(ctx, &a.posts, a.c.MaxPostsPerHour, "post", "posts"); err != nil {
		return out, err
	}
	embed, err := a.packEmbed(ctx, in.Pack)
	if err != nil {
		return out, err
	}
	collection := a.c.Network.id("feed.post")
	out, found, err = a.create(ctx, collection, key, func(now string) any {
		return threadRecord{Type: collection, Text: in.Text, Facets: facets, Embed: embed, CreatedAt: now}
	}, func(raw []byte) bool {
		var r struct {
			threadRecord
			Reply json.RawMessage `json:"reply"`
		}
		return json.Unmarshal(raw, &r) == nil && r.Text == in.Text && r.Reply == nil && slices.EqualFunc(r.Facets, facets, facet.equal) && r.Embed.same(embed)
	})
	return out, err
}

func (a *actor) follow(ctx context.Context, in followInput) (out createdAnswer, err error) {
	var on string
	var found bool
	defer func() { a.record(ctx, "follow", on, out, err, existing(found)...) }()
	if !didRE.MatchString(in.DID) {
		return out, service.Errorf(service.InvalidArgument, "did is %q, and it must be did:plc: and 24 characters of base32 in lower case, or did:web:HOST", in.DID)
	}
	on = in.DID
	key, err := checkKey(in.Key)
	if err != nil {
		return out, err
	}
	if err := a.admit(ctx, &a.follows, a.c.MaxFollowsPerHour, "follow", "follows"); err != nil {
		return out, err
	}
	collection := a.c.Network.id("graph.follow")
	out, found, err = a.create(ctx, collection, key, func(now string) any {
		return followRecord{Type: collection, Subject: in.DID, CreatedAt: now}
	}, func(raw []byte) bool {
		var r followRecord
		return json.Unmarshal(raw, &r) == nil && r.Subject == in.DID
	})
	return out, err
}

// checkKey returns the key of a call, or "" for a call without one.
func checkKey(k *string) (string, error) {
	if k == nil {
		return "", nil
	}
	if !keyForm.MatchString(*k) {
		return "", service.Errorf(service.InvalidArgument, "key is %q, and it must be 13 characters of base32 in lower case", *k)
	}
	return *k, nil
}

// existing is the extra attribute of the line act for a call that found its
// record already made.
func existing(found bool) []any {
	if !found {
		return nil
	}
	return []any{slog.Bool("existing", true)}
}

func (a *actor) checkRef(prefix string, r postRef) error {
	if !a.c.Network.postURI.MatchString(r.URI) {
		return service.Errorf(service.InvalidArgument, "%suri is %q, and it must have the form at://did:plc:IDENTIFIER/%s/KEY, with 24 characters of base32 in lower case for IDENTIFIER (or did:web:HOST) and 13 for KEY", prefix, r.URI, a.c.Network.id("feed.post"))
	}
	if r.CID == "" || strings.IndexFunc(r.CID, func(c rune) bool {
		return !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9')
	}) >= 0 {
		return service.Errorf(service.InvalidArgument, "%scid is %q, and it must be one or more ASCII letters and digits", prefix, r.CID)
	}
	return nil
}

func checkText(s string) error {
	switch {
	case s == "":
		return service.Errorf(service.InvalidArgument, "text is empty, and it must have from 1 to %d bytes", maxText)
	case len(s) > maxText:
		return service.Errorf(service.InvalidArgument, "text has %d bytes, and it must have from 1 to %d", len(s), maxText)
	case !utf8.ValidString(s) || strings.ContainsRune(s, utf8.RuneError):
		return service.Errorf(service.InvalidArgument, "text is not valid UTF-8 or holds U+FFFD")
	}
	return nil
}

// admit counts one call against a bound, or refuses it. It holds the mutex
// from the check to the count, so that two calls cannot both pass the last
// place.
func (a *actor) admit(ctx context.Context, times *[]time.Time, bound int, one, many string) error {
	return a.admitN(ctx, times, bound, 1, one, many)
}

// admitN counts count acts against a bound, or refuses them all.
func (a *actor) admitN(ctx context.Context, times *[]time.Time, bound, count int, one, many string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	kept := (*times)[:0]
	for _, t := range *times {
		if now.Sub(t) < actWindow {
			kept = append(kept, t)
		}
	}
	*times = kept
	if len(kept)+count > bound {
		n := fmt.Sprintf("%d %s", bound, many)
		if bound == 1 {
			n = "1 " + one
		}
		stateErrorType(ctx, errBound)
		return service.Errorf(service.Unavailable, "the service's bound of %s in an hour is reached", n)
	}
	for range count {
		*times = append(*times, now)
	}
	return nil
}

// create sends the record to the server and reads its answer. With a key, it
// sends the key as the rkey, and a status 400 sends it to found, which reads
// the record of the key. same tells whether the record that found reads is the
// act of the call. existed is true when the answer is that record.
//
// A request that may have reached the server and has no usable answer is
// unknown here, and unavailable only where nothing was sent. Labeler does not
// call create, and keeps unavailable.
func (a *actor) create(ctx context.Context, collection, key string, record func(now string) any, same func(raw []byte) bool) (out createdAnswer, existed bool, err error) {
	did, _, err := a.c.Session.Account(ctx)
	if err != nil {
		return out, false, err
	}
	body, err := json.Marshal(createRecord{Repo: did, Collection: collection, RKey: key, Record: record(time.Now().UTC().Format(createdAtLayout))})
	if err != nil {
		return out, false, service.Errorf(service.Internal, "the service cannot encode the record")
	}
	status, ans, err := a.c.Session.Call(ctx, http.MethodPost, "com.atproto.repo.createRecord", nil, body)
	var sent sentError
	switch {
	case errors.As(err, &sent):
		return out, false, service.Errorf(service.Unknown, "%s, and the server may have made the record", sent.cause.Message)
	case err != nil:
		return out, false, err
	case status == http.StatusBadRequest && key != "":
		return a.found(ctx, did, collection, key, same, ans)
	case status != http.StatusOK && status != http.StatusBadRequest:
		stateErrorType(ctx, errUpstream)
		return out, false, service.Errorf(service.Unknown, "the server answered with the status %d, and it may have made the record", status)
	}
	out, err = createdOf(ctx, status, ans)
	return out, false, err
}

// found reads the record of a key after the server refused createRecord with
// status 400, and refused is the body of that refusal. A record that same accepts is the
// call's success, and another record is already_exists. A status 400 of the
// read means that the server has no record to give, and the call gives the
// refusal of createRecord. The read sends no record, so a failure of it is
// unavailable, and the caller may send the same key again.
func (a *actor) found(ctx context.Context, did, collection, key string, same func(raw []byte) bool, refused []byte) (out createdAnswer, existed bool, err error) {
	q := url.Values{"repo": {did}, "collection": {collection}, "rkey": {key}}
	status, ans, err := a.c.Session.Call(ctx, http.MethodGet, "com.atproto.repo.getRecord", q, nil)
	var sent sentError
	if errors.As(err, &sent) {
		return out, false, sent.cause
	}
	switch {
	case err != nil:
		return out, false, err
	case status == http.StatusBadRequest:
		_, err = createdOf(ctx, http.StatusBadRequest, refused)
		return out, false, err
	case status != http.StatusOK:
		stateErrorType(ctx, errUpstream)
		return out, false, service.Errorf(service.Unavailable, "the server answered the read of the key with the status %d", status)
	case len(ans) > maxAnswer:
		return out, false, service.Errorf(service.Internal, "the server's answer is above 1 MiB")
	}
	var r struct {
		createdAnswer
		Value json.RawMessage `json:"value"`
	}
	if json.Unmarshal(ans, &r) != nil || r.URI == "" || r.CID == "" || r.Value == nil {
		return out, false, service.Errorf(service.Internal, "the server's answer has no uri, no cid or no value")
	}
	if !same(r.Value) {
		return out, false, service.Errorf(service.AlreadyExists, "the key %q names another record", key)
	}
	return r.createdAnswer, true, nil
}

// createdOf maps the server's answer to createRecord. It differs from
// answerOf: a status of 400 is the caller's fault here, and the answer keeps
// only uri and cid.
func createdOf(ctx context.Context, status int, body []byte) (createdAnswer, error) {
	switch {
	case status == http.StatusBadRequest:
		return createdAnswer{}, service.Errorf(service.InvalidArgument, "the server refused the record with status 400%s", quoteError(body))
	case status != http.StatusOK:
		stateErrorType(ctx, errUpstream)
		return createdAnswer{}, service.Errorf(service.Unavailable, "the server answered with the status %d", status)
	case len(body) > maxAnswer:
		return createdAnswer{}, service.Errorf(service.Internal, "the server's answer is above 1 MiB")
	}
	obj, err := oneObject(body)
	if err != nil {
		return createdAnswer{}, service.Errorf(service.Internal, "the server's answer is not one JSON object")
	}
	var out createdAnswer
	if json.Unmarshal(obj, &out) != nil || out.URI == "" || out.CID == "" {
		return createdAnswer{}, service.Errorf(service.Internal, "the server's answer has no uri or no cid")
	}
	return out, nil
}

// record logs one call. It holds no text. It holds the trace id and the
// parent span id of a call that brought a valid trace context.
func (a *actor) record(ctx context.Context, act, on string, out createdAnswer, err error, extra ...any) {
	if a.c.Log == nil {
		return
	}
	var realm string
	if p, perr := service.Scope(ctx); perr == nil {
		realm = p.String()
	}
	attrs := []any{slog.String("realm", realm), slog.String("act", act)}
	if tp, ok := service.TraceOf(ctx); ok {
		attrs = append(attrs, slog.String("trace_id", tp.TraceID), slog.String("parent_span_id", tp.SpanID))
	}
	if on != "" {
		attrs = append(attrs, slog.String("on", on))
	}
	attrs = append(attrs, extra...)
	if err != nil {
		code := service.Internal
		var e *service.Error
		if errors.As(err, &e) {
			code = e.Code
		}
		attrs = append(attrs, slog.String("error", code))
	} else if out.URI != "" {
		attrs = append(attrs, slog.String("record", out.URI))
	}
	a.c.Log.Info("act", attrs...)
}

// ValidDID reports whether s is a DID in the form that a call of this package
// takes for an account: a did:plc identifier of 24 characters of base32 in
// lower case, or a did:web host. The label service takes the same form.
func ValidDID(s string) bool { return didRE.MatchString(s) }
