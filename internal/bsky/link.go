package bsky

import (
	"context"
	"net/url"
	"slices"
	"strings"

	"tangled.org/olix0r.net/sealab/internal/service"
)

// A facet marks a part of a post's text, by the offsets of its bytes in UTF-8.
type facet struct {
	Index    byteSlice `json:"index"`
	Features []feature `json:"features"`
}

type byteSlice struct {
	Start int `json:"byteStart"`
	End   int `json:"byteEnd"`
}

type feature struct {
	Type string `json:"$type"`
	URI  string `json:"uri"`
}

func (f facet) equal(g facet) bool {
	return f.Index == g.Index && slices.Equal(f.Features, g.Features)
}

// packEmbed is the embed of a starter pack, which the app shows as a card.
type packEmbed struct {
	Type   string    `json:"$type"`
	Record refRecord `json:"record"`
}

// same reports that two posts show the same pack. A pack gets another cid with
// each change of its record, so the cid does not count.
func (e *packEmbed) same(f *packEmbed) bool {
	return e == nil && f == nil || e != nil && f != nil && e.Type == f.Type && e.Record.URI == f.Record.URI
}

// linkFacets finds each link in the text. A link stands there once, so that the
// caller needs no offset, and no reader sees a link other than the one that the
// text shows.
func linkFacets(text string, links []string) ([]facet, error) {
	var out []facet
	for _, l := range links {
		u, err := url.Parse(l)
		if err != nil || !strings.HasPrefix(l, "https://") || u.Hostname() == "" || u.User != nil || strings.IndexFunc(l, func(c rune) bool { return c <= ' ' || c > '~' }) >= 0 {
			return nil, service.Errorf(service.InvalidArgument, "a link is %q, and it must be an https URL in printable ASCII, with a host and no user name", l)
		}
		at := strings.Index(text, l)
		if at < 0 || strings.Contains(text[at+1:], l) {
			return nil, service.Errorf(service.InvalidArgument, "the link %q must stand in the text exactly once", l)
		}
		out = append(out, facet{byteSlice{at, at + len(l)}, []feature{{"app.bsky.richtext.facet#link", l}}})
	}
	slices.SortFunc(out, func(a, b facet) int { return a.Index.Start - b.Index.Start })
	for i := 1; i < len(out); i++ {
		if out[i].Index.Start < out[i-1].Index.End {
			return nil, service.Errorf(service.InvalidArgument, "the links %q and %q overlap in the text", out[i-1].Features[0].URI, out[i].Features[0].URI)
		}
	}
	return out, nil
}

// packEmbed reads the starter pack of a key, whose cid the embed holds. No key
// gives no embed and makes no request.
func (a *actor) packEmbed(ctx context.Context, key *string) (*packEmbed, error) {
	if key == nil {
		return nil, nil
	}
	did, _, err := a.c.Session.Account(ctx)
	if err != nil {
		return nil, err
	}
	pack, cid, err := a.currentRecord(ctx, did, packCollection, *key)
	if err != nil {
		return nil, unsent(err)
	}
	if pack == nil {
		return nil, service.Errorf(service.NotFound, "the account has no starter pack with the key %q", *key)
	}
	return &packEmbed{"app.bsky.embed.record", refRecord{"at://" + did + "/" + packCollection + "/" + *key, cid}}, nil
}
