package bsky

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"time"

	"tangled.org/olix0r.net/sealab/internal/service"
)

// LabelValueForm is the form of a label value that the label service and the
// endpoint Labeler take. Belief: this is inside what Bluesky takes for the
// value of a labeler, which allows at most 128 bytes and makes no label of a
// value that starts with "!" or has a character other than a-z and -. Nobody
// checked this against Bluesky.
var LabelValueForm = regexp.MustCompile(`^[a-z]([a-z-]{0,62}[a-z])?$`)

// The limits of the endpoint Labeler. Belief: Bluesky allows a name of 64
// graphemes and a description of 10,000 graphemes in a label value definition,
// and a lang in the form of a language tag. The service counts bytes, which
// are at least as many as graphemes, so each limit is inside what Bluesky
// takes. Nobody checked this against Bluesky.
const (
	maxLocaleName        = 64
	maxLocaleDescription = 10000
)

const (
	labelerCollection = "app.bsky.labeler.service"
	labelerKey        = "self"
)

type labelerLocale struct {
	Lang        string `json:"lang" jsonschema:"The language tag of the text, not empty."`
	Name        string `json:"name" jsonschema:"The name of the label value: at most 64 bytes."`
	Description string `json:"description" jsonschema:"The description of the label value: at most 10000 bytes."`
}

type labelerDefinition struct {
	Identifier     string          `json:"identifier" jsonschema:"The label value: one of labelValues, and not twice in the definitions."`
	Severity       string          `json:"severity" jsonschema:"inform, alert or none."`
	Blurs          string          `json:"blurs" jsonschema:"content, media or none."`
	DefaultSetting string          `json:"defaultSetting" jsonschema:"ignore, warn or hide."`
	AdultOnly      bool            `json:"adultOnly" jsonschema:"Whether the label value is for adults only."`
	Locales        []labelerLocale `json:"locales" jsonschema:"The texts of the label value, at least one."`
}

type labelerPolicies struct {
	LabelValues           []string            `json:"labelValues" jsonschema:"The label values that the labeler declares, each in the form of a label value and none twice."`
	LabelValueDefinitions []labelerDefinition `json:"labelValueDefinitions" jsonschema:"The definitions of the label values."`
}

type labelerInput struct {
	Policies labelerPolicies `json:"policies" jsonschema:"The policies of the labeler."`
}

func oneOf(s string, set ...string) bool {
	for _, v := range set {
		if s == v {
			return true
		}
	}
	return false
}

func checkPolicies(p labelerPolicies) error {
	values := map[string]bool{}
	for _, v := range p.LabelValues {
		if !LabelValueForm.MatchString(v) {
			return service.Errorf(service.InvalidArgument, "labelValues has %q, and a value must match %s", v, LabelValueForm)
		}
		if values[v] {
			return service.Errorf(service.InvalidArgument, "labelValues has %q twice", v)
		}
		values[v] = true
	}
	seen := map[string]bool{}
	for _, d := range p.LabelValueDefinitions {
		switch {
		case !LabelValueForm.MatchString(d.Identifier):
			return service.Errorf(service.InvalidArgument, "identifier is %q, and it must match %s", d.Identifier, LabelValueForm)
		case !values[d.Identifier]:
			return service.Errorf(service.InvalidArgument, "identifier %q is not one of labelValues", d.Identifier)
		case seen[d.Identifier]:
			return service.Errorf(service.InvalidArgument, "identifier %q appears twice", d.Identifier)
		case !oneOf(d.Severity, "inform", "alert", "none"):
			return service.Errorf(service.InvalidArgument, "severity of %q is %q, and it must be inform, alert or none", d.Identifier, d.Severity)
		case !oneOf(d.Blurs, "content", "media", "none"):
			return service.Errorf(service.InvalidArgument, "blurs of %q is %q, and it must be content, media or none", d.Identifier, d.Blurs)
		case !oneOf(d.DefaultSetting, "ignore", "warn", "hide"):
			return service.Errorf(service.InvalidArgument, "defaultSetting of %q is %q, and it must be ignore, warn or hide", d.Identifier, d.DefaultSetting)
		case len(d.Locales) == 0:
			return service.Errorf(service.InvalidArgument, "locales of %q is empty, and it needs at least one entry", d.Identifier)
		}
		seen[d.Identifier] = true
		for _, l := range d.Locales {
			switch {
			case l.Lang == "":
				return service.Errorf(service.InvalidArgument, "a lang of %q is empty", d.Identifier)
			case len(l.Name) > maxLocaleName:
				return service.Errorf(service.InvalidArgument, "a name of %q has %d bytes, and it must have at most %d", d.Identifier, len(l.Name), maxLocaleName)
			case len(l.Description) > maxLocaleDescription:
				return service.Errorf(service.InvalidArgument, "a description of %q has %d bytes, and it must have at most %d", d.Identifier, len(l.Description), maxLocaleDescription)
			}
		}
	}
	return nil
}

func (a *actor) labeler(ctx context.Context, in labelerInput) (out createdAnswer, err error) {
	defer func() { a.record(ctx, "labeler", "", out, err, slog.Int("values", len(in.Policies.LabelValues))) }()
	if err := checkPolicies(in.Policies); err != nil {
		return out, err
	}
	if err := a.admit(ctx, &a.labelers, a.c.MaxLabelerPerHour, "labeler write", "labeler writes"); err != nil {
		return out, err
	}
	did, _, err := a.c.Session.Account(ctx)
	if err != nil {
		return out, err
	}
	old, cid, err := a.currentRecord(ctx, did, labelerCollection, labelerKey)
	if err != nil {
		return out, err
	}
	if old == nil {
		old = map[string]json.RawMessage{}
		old["createdAt"] = quoted(time.Now().UTC().Format(createdAtLayout))
	}
	pol, err := json.Marshal(in.Policies)
	if err != nil {
		return out, service.Errorf(service.Internal, "the service cannot encode the record")
	}
	old["policies"] = pol
	old["$type"] = quoted(labelerCollection)
	record, err := rawObject(old)
	if err != nil {
		return out, service.Errorf(service.Internal, "the service cannot encode the record")
	}
	put := map[string]json.RawMessage{"repo": quoted(did), "collection": quoted(labelerCollection), "rkey": quoted(labelerKey), "record": record}
	if cid != "" {
		put["swapRecord"] = quoted(cid)
	}
	body, err := rawObject(put)
	if err != nil {
		return out, service.Errorf(service.Internal, "the service cannot encode the record")
	}
	status, ans, err := a.c.Session.Call(ctx, http.MethodPost, "com.atproto.repo.putRecord", nil, body)
	if err != nil {
		return out, err
	}
	return createdOf(ctx, status, ans)
}

// currentRecord reads one record of the account's repository. It returns the
// members of the record and its cid, or nil members when the server says that
// the record does not exist. Belief: the server answers a missing record with status 400
// and the member error equal to RecordNotFound. Nobody checked this against a
// real server.
func (a *actor) currentRecord(ctx context.Context, did, collection, key string) (map[string]json.RawMessage, string, error) {
	q := url.Values{"repo": {did}, "collection": {collection}, "rkey": {key}}
	status, ans, err := a.c.Session.Call(ctx, http.MethodGet, "com.atproto.repo.getRecord", q, nil)
	if err != nil {
		return nil, "", err
	}
	var e struct{ Error string }
	if status == http.StatusBadRequest && json.Unmarshal(ans, &e) == nil && e.Error == "RecordNotFound" {
		return nil, "", nil
	}
	if status != http.StatusOK {
		_, err := createdOf(ctx, status, ans)
		return nil, "", err
	}
	if len(ans) > maxAnswer {
		return nil, "", service.Errorf(service.Internal, "the server's answer is above 1 MiB")
	}
	var r struct {
		CID   string                     `json:"cid"`
		Value map[string]json.RawMessage `json:"value"`
	}
	if json.Unmarshal(ans, &r) != nil || r.CID == "" || r.Value == nil {
		return nil, "", service.Errorf(service.Internal, "the server's answer has no cid or no value")
	}
	return r.Value, r.CID, nil
}

func quoted(s string) json.RawMessage {
	b, _ := json.Marshal(s)
	return b
}

// rawObject writes an object with its keys in order and each value as it is.
// json.Marshal would compact a raw value, and it would escape "<", ">" and
// "&" in it: the members that the service keeps must stay as the server sent
// them.
func rawObject(m map[string]json.RawMessage) ([]byte, error) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b []byte
	for i, k := range keys {
		if i == 0 {
			b = append(b, '{')
		} else {
			b = append(b, ',')
		}
		kb, err := json.Marshal(k)
		if err != nil {
			return nil, err
		}
		b = append(append(append(b, kb...), ':'), m[k]...)
	}
	return append(b, '}'), nil
}
