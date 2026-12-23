//go:build cgo

package label

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"

	"tangled.org/olix0r.net/sealab/internal/bsky"
	"tangled.org/olix0r.net/sealab/internal/service"
)

// Protocol is what the label service speaks: the endpoints Apply, Remove,
// List and Exclude, with the bodies, answers and errors that their
// descriptions state.
const Protocol = "sealab.olix0r.net/bluesky/label/v1"

// The bounds of List.
const (
	maxListLimit     = 1000
	defaultListLimit = 100
)

// MaxFirstSeq is the highest first number of a log: it leaves room below 2^53,
// the largest whole number that a client of JSON reads exactly.
const MaxFirstSeq = 1<<53 - 1<<32

// refusalLogEvery is the shortest time between two lines that say that a
// bound refused a call, and between two that say that an appeal was refused.
const refusalLogEvery = time.Minute

// Config is the configuration of a label service.
type Config struct {
	// Name is the service's name, such as bsky.label.
	Name string
	// Dir is the directory of the database, which exists.
	Dir string
	// DID is the DID of the labeler. Key is its signing key.
	DID string
	Key *secp256k1.PrivateKey
	// Values are the label values that Apply and Remove take.
	Values []string
	// MaxPerHour and MaxPerSecond bound the changes in an hour and in a
	// second. A bound of 0 refuses each change.
	MaxPerHour, MaxPerSecond int
	// FirstSeq is the number of the first entry of an empty log, from 1 to
	// MaxFirstSeq. 0 means 1. A log with entries ignores it.
	FirstSeq int64
	// MaxStreams bounds the streams of subscribeLabels at once, and it is at least 1.
	MaxStreams int
	// Log receives the lines of the service. It may be nil.
	Log *slog.Logger
	// Now is the clock. It defaults to time.Now.
	Now func() time.Time
	// PingEvery is the time between two pings of a stream, and WriteTimeout
	// bounds one write to a stream and one wait for a pong. They default to
	// 20 and 10 seconds.
	PingEvery, WriteTimeout, HeadTimeout time.Duration
	// KeyService is the name of the service that gives the key that signs for
	// an account, with the endpoint SigningKey, and DialKeys opens a
	// connection on which that service answers under its name. With them,
	// the public side takes appeals. An empty name means no appeal, and then
	// the service calls nobody.
	KeyService string
	DialKeys   func(context.Context) (net.Conn, error)
	// BodyTimeout bounds the time to read the body of an appeal, and
	// LookupTimeout a call of KeyService. They default to 10 seconds.
	BodyTimeout, LookupTimeout time.Duration
}

// Labeler is a label service.
type Labeler struct {
	c      Config
	store  *store
	pubkey string

	mu                             sync.Mutex
	lastRefusal, lastAppealRefusal time.Time

	streams streams

	// keys makes the calls of c.KeyService, and lookups holds one element for
	// each that is in progress.
	keys    *http.Client
	lookups chan struct{}
}

// New opens the log of c.Dir, and makes it when it is not there.
func New(c Config) (*Labeler, error) {
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.FirstSeq == 0 {
		c.FirstSeq = 1
	}
	if c.FirstSeq < 1 || c.FirstSeq > MaxFirstSeq {
		return nil, fmt.Errorf("label: the first number is %d, and it must be from 1 to %d", c.FirstSeq, int64(MaxFirstSeq))
	}
	if c.PingEvery == 0 {
		c.PingEvery = 20 * time.Second
	}
	if c.WriteTimeout == 0 {
		c.WriteTimeout = 10 * time.Second
	}
	if c.BodyTimeout == 0 {
		c.BodyTimeout = defaultBodyTimeout
	}
	if c.LookupTimeout == 0 {
		c.LookupTimeout = defaultLookupTimeout
	}
	if (c.KeyService == "") != (c.DialKeys == nil) {
		return nil, errors.New("label: the name of the service of the keys and the dial of it go together")
	}
	if c.Key == nil || !bsky.ValidDID(c.DID) || len(c.Values) == 0 || c.MaxStreams < 1 {
		return nil, errors.New("label: a service needs a key, a DID, a value and at least one stream")
	}
	l := &Labeler{c: c, pubkey: publicKeyMultibase(c.Key.PubKey()),
		keys: newKeyClient(c.DialKeys, c.LookupTimeout), lookups: make(chan struct{}, maxLookups)}
	s, err := openStore(c.Dir, c.DID, l.pubkey, c.Now, c.Key, c.FirstSeq)
	if err != nil {
		return nil, err
	}
	l.store = s
	l.streams.init()
	return l, nil
}

// Close ends the streams and closes the log.
func (l *Labeler) Close() error {
	l.streams.close()
	return l.store.close()
}

// PublicKey returns the key as an #atproto_label entry of a DID document has
// it.
func (l *Labeler) PublicKey() string { return l.pubkey }

// Newest returns the number of the newest entry of the log. An empty log has
// the number below its first one: 0 unless the first number is set.
func (l *Labeler) Newest() (int64, error) { return l.store.newest() }

func (l *Labeler) entries(after int64, limit int) ([]entry, error) {
	return l.store.entries(after, limit)
}

type changeInput struct {
	Subject string `json:"subject" jsonschema:"The DID of the account: did:plc: and 24 characters of base32 in lower case, or did:web: and a host."`
	Value   string `json:"value" jsonschema:"The label value. It is one of the values that the operator allows."`
}

type changeAnswer struct {
	Changed bool `json:"changed" jsonschema:"True when the call wrote an entry in the log, and false when the account was as the call wished."`
}

type excludeInput struct {
	changeInput
	Undo bool `json:"undo,omitempty" jsonschema:"True ends the exclusion of the pair and applies nothing. Absent or false excludes the pair."`
}

type listInput struct {
	Value  *string `json:"value,omitempty" jsonschema:"Gives the labels of this value alone. Absent: each value."`
	Cursor *string `json:"cursor,omitempty" jsonschema:"The cursor of an earlier answer, to read the next part. Absent: the first part."`
	Limit  *int    `json:"limit,omitempty" jsonschema:"How many labels at most, from 1 to 1000. Absent: 100."`
}

type listed struct {
	Subject string `json:"subject" jsonschema:"The DID of the account that has the label."`
	Value   string `json:"value" jsonschema:"The label value."`
	CTS     string `json:"cts" jsonschema:"The time of the label in UTC, as 2006-01-02T15:04:05.000Z."`
}

type listAnswer struct {
	Labels []listed `json:"labels" jsonschema:"The labels that hold, by the order in which they were applied."`
	Cursor string   `json:"cursor,omitempty" jsonschema:"Present when more labels follow: pass it as cursor to read them."`
}

// Service returns the service that the first socket serves.
func (l *Labeler) Service() service.Service {
	const failures = " Errors: invalid_argument for a body that does not fit the input, for a subject that is no DID, and for a value that the operator does not allow, with a message that names the allowed values; unavailable when the service's bound of changes in an hour or in a second is reached, and then nothing changes."
	const changed = " The answer is changed, true when the call wrote an entry in the log, and a call that changes nothing writes nothing and counts against no bound."
	return service.Service{
		Name:        l.c.Name,
		Protocol:    Protocol,
		Description: "Puts labels of a Bluesky labeler on accounts. The service holds the labeler's signing key, which a caller never sees: it signs each label, keeps the log of labels, and serves them to Bluesky on a second socket that no task reaches. A caller names a subject, which is a DID, and a value, which is one of the values that the operator allows. The service states the cause of an unavailable, error.type bound, in the trailer Sealab-Facts for the Linker.",
		Endpoints: []service.Endpoint{
			{
				Name:        "Apply",
				Description: "Makes the account have the label of the value." + changed + " An account that the operator excluded for the value, or that appealed to the labeler itself, is refused with invalid_argument." + failures,
				Examples: []service.Example{{
					Input:  `{"subject":"did:plc:aaaaaaaaaaaaaaaaaaaaaaaa","value":"spam"}`,
					Output: `{"changed":true}`,
				}},
				Call: service.Typed(l.apply),
			},
			{
				Name:        "Remove",
				Description: "Makes the account not have the label of the value. The service signs a negation and keeps the label in the log." + changed + failures,
				Examples: []service.Example{{
					Input:  `{"subject":"did:plc:aaaaaaaaaaaaaaaaaaaaaaaa","value":"spam"}`,
					Output: `{"changed":true}`,
				}},
				Call: service.Typed(l.remove),
			},
			{
				Name:        "List",
				Description: "Gives the labels that hold now, in parts, by the order in which they were applied. limit is from 1 to 1000, and 100 when absent. An answer with more to give has a cursor, and a label that changes between two parts does not make the list skip or repeat another. Errors: invalid_argument for a limit out of its range, a cursor that is not a whole number of 0 or more, and a value that the operator does not allow.",
				Examples: []service.Example{{
					Input:  `{"value":"spam","limit":2}`,
					Output: `{"labels":[{"subject":"did:plc:aaaaaaaaaaaaaaaaaaaaaaaa","value":"spam","cts":"2026-01-02T03:04:05.006Z"}]}`,
				}},
				Call: service.Typed(l.list),
			},
			{
				Name:        "Exclude",
				Description: "For the operator: the caller's scope must be the root, and any other caller gets invalid_argument and changes nothing. Removes the label when it holds, and from then on Apply of the pair is invalid_argument, with a message that says that the pair is excluded. With undo true, it ends the exclusion, also one that an appeal of the account made, and applies nothing. The bounds do not hold it back. The answer is changed, true when the call removed a label, and an exclusion that removes none is false.",
				Examples: []service.Example{{
					Input:  `{"subject":"did:plc:aaaaaaaaaaaaaaaaaaaaaaaa","value":"spam"}`,
					Output: `{"changed":true}`,
				}},
				Call: service.Typed(l.exclude),
			},
		},
	}
}

func (l *Labeler) checkPair(in changeInput) error {
	if !bsky.ValidDID(in.Subject) {
		return service.Errorf(service.InvalidArgument, "subject is %q, and it must be a DID: did:plc: and 24 characters of base32 in lower case, or did:web: and a host", in.Subject)
	}
	return l.checkValue(in.Value)
}

func (l *Labeler) checkValue(v string) error {
	for _, a := range l.c.Values {
		if a == v {
			return nil
		}
	}
	quoted := make([]string, len(l.c.Values))
	for i, a := range l.c.Values {
		quoted[i] = strconv.Quote(a)
	}
	return service.Errorf(service.InvalidArgument, "value is %q, and the allowed values are %s", v, strings.Join(quoted, ", "))
}

func (l *Labeler) apply(ctx context.Context, in changeInput) (changeAnswer, error) {
	return l.change(ctx, in, false)
}

func (l *Labeler) remove(ctx context.Context, in changeInput) (changeAnswer, error) {
	return l.change(ctx, in, true)
}

func (l *Labeler) change(ctx context.Context, in changeInput, neg bool) (changeAnswer, error) {
	if err := l.checkPair(in); err != nil {
		return changeAnswer{}, err
	}
	e, err := l.store.set(ctx, in.Subject, in.Value, neg, &limits{l.c.MaxPerHour, l.c.MaxPerSecond})
	var b *bound
	switch {
	case errors.Is(err, errExcluded):
		return changeAnswer{}, service.Errorf(service.InvalidArgument, "the operator excluded the value %q for this subject, or the account appealed, and Apply refuses the pair", in.Value)
	case errors.As(err, &b):
		service.FactsOf(ctx).Add("error.type", "bound")
		l.logRefusal(ctx, in.Value, neg, b.per)
		noun := "changes"
		if b.max == 1 {
			noun = "change"
		}
		return changeAnswer{}, service.Errorf(service.Unavailable, "the service's bound of %d %s in %s is reached", b.max, noun, b.in())
	case err != nil:
		return changeAnswer{}, internal(err)
	}
	l.logChange(ctx, e, in.Value)
	return changeAnswer{Changed: e != nil}, nil
}

func (l *Labeler) exclude(ctx context.Context, in excludeInput) (changeAnswer, error) {
	p, err := service.Scope(ctx)
	if err != nil {
		return changeAnswer{}, err
	}
	if !p.IsRoot() {
		return changeAnswer{}, service.Errorf(service.InvalidArgument, "Exclude is for the operator: the caller's scope must be the root")
	}
	if err := l.checkPair(in.changeInput); err != nil {
		return changeAnswer{}, err
	}
	e, err := l.store.exclude(ctx, in.Subject, in.Value, in.Undo)
	if err != nil {
		return changeAnswer{}, internal(err)
	}
	l.logChange(ctx, e, in.Value)
	return changeAnswer{Changed: e != nil}, nil
}

func (l *Labeler) list(ctx context.Context, in listInput) (listAnswer, error) {
	limit := defaultListLimit
	if in.Limit != nil {
		limit = *in.Limit
	}
	if limit < 1 || limit > maxListLimit {
		return listAnswer{}, service.Errorf(service.InvalidArgument, "limit is %d, and it must be from 1 to %d", limit, maxListLimit)
	}
	var after int64
	if in.Cursor != nil {
		var err error
		if after, err = strconv.ParseInt(*in.Cursor, 10, 64); err != nil || after < 0 {
			return listAnswer{}, service.Errorf(service.InvalidArgument, "cursor is %q, and it must be one that an answer gave", *in.Cursor)
		}
	}
	var value string
	if in.Value != nil {
		if err := l.checkValue(*in.Value); err != nil {
			return listAnswer{}, err
		}
		value = *in.Value
	}
	es, err := l.store.held(after, limit+1, value, nil, nil)
	if err != nil {
		return listAnswer{}, internal(err)
	}
	out := listAnswer{Labels: []listed{}}
	if len(es) > limit {
		es = es[:limit]
		out.Cursor = strconv.FormatInt(es[limit-1].seq, 10)
	}
	for _, e := range es {
		out.Labels = append(out.Labels, listed{e.label.URI, e.label.Val, e.label.CTS})
	}
	return out, nil
}

// internal is an error that the caller cannot mend. It holds no text of the
// database.
func internal(err error) error {
	return service.Errorf(service.Internal, "the service cannot read or write its log")
}

// callAttrs are the members of a line of a call that every line has: the
// caller's realm, and the trace context when the call brought a valid one.
func callAttrs(ctx context.Context) []any {
	var realm string
	if p, err := service.Scope(ctx); err == nil {
		realm = p.String()
	}
	attrs := []any{slog.String("realm", realm)}
	if tp, ok := service.TraceOf(ctx); ok {
		attrs = append(attrs, slog.String("trace_id", tp.TraceID), slog.String("parent_span_id", tp.SpanID))
	}
	return attrs
}

// logChange writes the line of an entry. It names no subject.
func (l *Labeler) logChange(ctx context.Context, e *entry, value string) {
	if l.c.Log == nil || e == nil {
		return
	}
	l.c.Log.Info("label", append(callAttrs(ctx), slog.String("value", value), slog.Bool("neg", e.label.Neg), slog.Int64("seq", e.seq))...)
}

// logRefusal writes the line of a refusal for a bound, at most one in a
// minute.
func (l *Labeler) logRefusal(ctx context.Context, value string, neg bool, per string) {
	if l.c.Log == nil || !l.due(&l.lastRefusal) {
		return
	}
	l.c.Log.Info("label refused", append(callAttrs(ctx), slog.String("value", value), slog.Bool("neg", neg), slog.String("bound", per))...)
}

// due reports whether a line that comes at most once in refusalLogEvery may be
// written now, and then sets its last time.
func (l *Labeler) due(last *time.Time) bool {
	now := l.c.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if !last.IsZero() && now.Sub(*last) < refusalLogEvery && !now.Before(*last) {
		return false
	}
	*last = now
	return true
}
