package bsky

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"sealab/internal/service"
)

// postURI is the one form of a post that a call may name. This is a belief
// that nobody checked against a real server: a did:plc identifier is 24
// characters of base32 in lower case, and the lexicon of app.bsky.feed.post
// gives each record a key of the form tid, which is 13 such characters.
var postURI = regexp.MustCompile(`^at://` + didForm + `/app\.bsky\.feed\.post/[a-z2-7]{13}$`)

// didForm is the form of a DID that a call may name, without anchors. This is
// a belief that nobody checked against a real server, as for postURI. A
// did:web with a port does not match.
const didForm = `did:(plc:[a-z2-7]{24}|web:[a-z0-9.-]{1,253})`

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
	URI string `json:"uri" jsonschema:"The at:// URI of the post, in the form at://did:plc:IDENTIFIER/app.bsky.feed.post/KEY, where IDENTIFIER is 24 characters of base32 in lower case (or did:web:HOST) and KEY is 13 such characters."`
	CID string `json:"cid" jsonschema:"The CID of the post: one or more ASCII letters and digits."`
}

type likeInput struct {
	postRef
}

type replyInput struct {
	Root   postRef `json:"root" jsonschema:"The post that starts the thread."`
	Parent postRef `json:"parent" jsonschema:"The post that the reply answers."`
	Text   string  `json:"text" jsonschema:"The text of the reply: valid UTF-8 without U+FFFD, from 1 to 3000 bytes."`
}

type createdAnswer struct {
	URI string `json:"uri" jsonschema:"The URI of the new record."`
	CID string `json:"cid" jsonschema:"The CID of the new record."`
}

// The records that the service writes. They have fixed fields, so that no
// member of a call reaches the request except uri, cid and text.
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

type createRecord struct {
	Repo       string `json:"repo"`
	Collection string `json:"collection"`
	Record     any    `json:"record"`
}

// actor holds the times of the calls that passed a bound in the last hour.
type actor struct {
	c AccountConfig

	mu       sync.Mutex
	likes    []time.Time
	replies  []time.Time
	labelers []time.Time
}

// endpoints returns the endpoints Like, Reply and Labeler.
func (a *actor) endpoints() []service.Endpoint {
	const failures = " Errors: invalid_argument for a body that does not fit the input, for a value of the form above that it does not have, or when the server refuses the record with status 400; unavailable when the service's bound in an hour is reached, when the session has no sign-in, because the key file cannot serve or the server refuses the sign-in, when the server answers with a status other than 200 and 400, or when it refuses the connection or does not answer within 30 seconds; internal when an answer of status 200 is above 1 MiB, is not one JSON object, or has no uri or no cid."
	const answer = " The answer holds the uri and the cid of the new record, and nothing else of the server's answer."
	return []service.Endpoint{
		{
			Name:        "Like",
			Description: "Likes one post with the record app.bsky.feed.like. The uri must have the form at://did:plc:IDENTIFIER/app.bsky.feed.post/KEY, where IDENTIFIER is 24 characters of base32 in lower case (or did:web:HOST) and KEY is 13 such characters; the cid is one or more ASCII letters and digits." + answer + " The service refuses the call when it has made the bound of likes in the last hour, and it counts each call that may send a record, whatever its end." + failures,
			Call:        service.Typed(a.like),
		},
		{
			Name:        "Reply",
			Description: "Replies to one post with the record app.bsky.feed.post, which holds the text, the root and the parent, and no facet, embed, label or language. Each uri must have the form at://did:plc:IDENTIFIER/app.bsky.feed.post/KEY, where IDENTIFIER is 24 characters of base32 in lower case (or did:web:HOST) and KEY is 13 such characters; each cid is one or more ASCII letters and digits. The text must be valid UTF-8 without U+FFFD, from 1 to 3000 bytes." + answer + " The service refuses the call when it has made the bound of replies in the last hour, and it counts each call that may send a record, whatever its end." + failures,
			Call:        service.Typed(a.reply),
		},
		{
			Name:        "Labeler",
			Description: "Sets the policies of the labeler in the record app.bsky.labeler.service with the key self, in the account's repository. The body holds policies, with labelValues and labelValueDefinitions. Each label value must match ^[a-z]([a-z-]{0,62}[a-z])?$ and appear once; each definition has an identifier that is one of labelValues and appears once, a severity (inform, alert or none), blurs (content, media or none), defaultSetting (ignore, warn or hide), adultOnly, and at least one locale with a lang that is not empty, a name of at most 64 bytes and a description of at most 10000 bytes. The service reads the current record, keeps each member other than policies as it is, and writes the record with the new policies and the cid of the old record as swapRecord; when the record does not exist, it writes a new one with createdAt." + answer + " The service refuses the call when it has made the bound of labeler writes in the last hour, and it counts each call that may send a record, whatever its end." + failures,
			Call:        service.Typed(a.labeler),
		},
	}
}

func (a *actor) like(ctx context.Context, in likeInput) (out createdAnswer, err error) {
	var on string
	defer func() { a.record(ctx, "like", on, out, err) }()
	if postURI.MatchString(in.URI) {
		on = in.URI
	}
	if err := checkRef("", in.postRef); err != nil {
		return out, err
	}
	if err := a.admit(ctx, &a.likes, a.c.MaxLikesPerHour, "like", "likes"); err != nil {
		return out, err
	}
	return a.create(ctx, "app.bsky.feed.like", func(now string) any {
		return likeRecord{Type: "app.bsky.feed.like", Subject: refRecord(in.postRef), CreatedAt: now}
	})
}

func (a *actor) reply(ctx context.Context, in replyInput) (out createdAnswer, err error) {
	var on string
	defer func() { a.record(ctx, "reply", on, out, err) }()
	if postURI.MatchString(in.Parent.URI) {
		on = in.Parent.URI
	}
	if err := checkRef("root.", in.Root); err != nil {
		return out, err
	}
	if err := checkRef("parent.", in.Parent); err != nil {
		return out, err
	}
	if err := checkText(in.Text); err != nil {
		return out, err
	}
	if err := a.admit(ctx, &a.replies, a.c.MaxRepliesPerHour, "reply", "replies"); err != nil {
		return out, err
	}
	return a.create(ctx, "app.bsky.feed.post", func(now string) any {
		return replyRecord{
			Type:      "app.bsky.feed.post",
			Text:      in.Text,
			Reply:     replyRef{Root: refRecord(in.Root), Parent: refRecord(in.Parent)},
			CreatedAt: now,
		}
	})
}

func checkRef(prefix string, r postRef) error {
	if !postURI.MatchString(r.URI) {
		return service.Errorf(service.InvalidArgument, "%suri is %q, and it must have the form at://did:plc:IDENTIFIER/app.bsky.feed.post/KEY, with 24 characters of base32 in lower case for IDENTIFIER (or did:web:HOST) and 13 for KEY", prefix, r.URI)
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
	if len(kept) >= bound {
		n := fmt.Sprintf("%d %s", bound, many)
		if bound == 1 {
			n = "1 " + one
		}
		stateErrorType(ctx, errBound)
		return service.Errorf(service.Unavailable, "the service's bound of %s in an hour is reached", n)
	}
	*times = append(*times, now)
	return nil
}

// create sends the record to the server and reads its answer.
func (a *actor) create(ctx context.Context, collection string, record func(now string) any) (createdAnswer, error) {
	did, _, err := a.c.Session.Account(ctx)
	if err != nil {
		return createdAnswer{}, err
	}
	body, err := json.Marshal(createRecord{Repo: did, Collection: collection, Record: record(time.Now().UTC().Format(createdAtLayout))})
	if err != nil {
		return createdAnswer{}, service.Errorf(service.Internal, "the service cannot encode the record")
	}
	status, ans, err := a.c.Session.Call(ctx, http.MethodPost, "com.atproto.repo.createRecord", nil, body)
	if err != nil {
		return createdAnswer{}, err
	}
	return createdOf(ctx, status, ans)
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
	} else {
		attrs = append(attrs, slog.String("record", out.URI))
	}
	a.c.Log.Info("act", attrs...)
}

// ValidDID reports whether s is a DID in the form that a call of this package
// takes for an account: a did:plc identifier of 24 characters of base32 in
// lower case, or a did:web host. The label service takes the same form.
func ValidDID(s string) bool { return didRE.MatchString(s) }
