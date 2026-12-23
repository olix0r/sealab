package bsky

import (
	"context"
	"log/slog"
	"strings"

	"tangled.org/olix0r.net/sealab/internal/service"
)

type unfollowInput struct {
	DID string `json:"did" jsonschema:"The DID of the account to unfollow: did:plc: and 24 characters of base32 in lower case, or did:web:HOST."`
}

type unfollowAnswer struct {
	Removed []string `json:"removed" jsonschema:"The URIs of the follow records that the call deleted. Empty when the account followed nobody by that DID."`
}

// unfollow deletes each follow record of the account whose subject is the DID
// of the call. It reads the repository at each call and deletes what it finds,
// so a call that failed half way, or whose answer was lost, goes on when the
// caller sends it again.
func (a *actor) unfollow(ctx context.Context, in unfollowInput) (out unfollowAnswer, err error) {
	var on string
	defer func() {
		a.record(ctx, "unfollow", on, createdAnswer{}, err, slog.Int("removed", len(out.Removed)))
	}()
	if !didRE.MatchString(in.DID) {
		return out, service.Errorf(service.InvalidArgument, "did is %q, and it must be did:plc: and 24 characters of base32 in lower case, or did:web:HOST", in.DID)
	}
	on = in.DID
	if err := a.admit(ctx, &a.unfollows, a.c.MaxUnfollowsPerHour, "unfollow", "unfollows"); err != nil {
		return out, err
	}
	did, _, err := a.c.Session.Account(ctx)
	if err != nil {
		return out, err
	}
	collection := a.c.Network.id("graph.follow")
	var uris []string
	var writes []packWrite
	err = eachRecord(ctx, a, did, collection, func(uri string, r followRecord) {
		if r.Subject == in.DID {
			uris = append(uris, uri)
			writes = append(writes, packWrite{Type: "com.atproto.repo.applyWrites#delete", Collection: collection, RKey: uri[strings.LastIndexByte(uri, '/')+1:]})
		}
	})
	if err != nil {
		return out, err
	}
	out.Removed = []string{}
	for len(writes) > 0 {
		n := min(len(writes), maxWrites)
		if err := a.applyWrites(ctx, did, writes[:n], "deleted"); err != nil {
			return unfollowAnswer{}, err
		}
		out.Removed = append(out.Removed, uris[:n]...)
		writes, uris = writes[n:], uris[n:]
	}
	return out, nil
}
