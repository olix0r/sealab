package bsky

import (
	"context"
	"errors"
	"regexp"

	"tangled.org/olix0r.net/sealab/internal/service"
	"tangled.org/olix0r.net/sealab/internal/servicetoken"
)

// maxCallerLookups is the most lookups of a key by Caller at once. Whoever
// writes a token chooses its iss, so a stranger chooses whom the service asks
// the directory for.
const maxCallerLookups = 4

// nsidRE is the form of an NSID.
var nsidRE = regexp.MustCompile(`^[a-zA-Z]([a-zA-Z0-9-]{0,62})?(\.[a-zA-Z0-9-]{1,63})+\.[a-zA-Z][a-zA-Z0-9]{0,62}$`)

type callerInput struct {
	Token string `json:"token" jsonschema:"The inter-service JWT of the request, without the word Bearer."`
	Aud   string `json:"aud" jsonschema:"The DID of the service that the token must be for, did:plc:IDENTIFIER or did:web:HOST. The caller takes it from its own configuration, never from the token."`
	Lxm   string `json:"lxm" jsonschema:"The NSID of the method that the token must be for. The caller takes it from its own route, never from the token."`
}

type callerAnswer struct {
	DID string `json:"did" jsonschema:"The account that signed the token."`
}

// callerEndpoint is the endpoint Caller, which Bluesky alone has.
func (r *reader) callerEndpoint() service.Endpoint {
	return service.Endpoint{
		Name: "Caller",
		Description: "Says which account signed an inter-service JWT of atproto. It makes each check of the token that the label service makes for an appeal: alg, typ, iss, which is a did:plc, exp, at most an hour ahead, lxm, which is the lxm of the body, aud, which is the aud of the body, alone or with a fragment, and the signature by the key that SigningKey gives for iss. A token that passes each check but the signature makes one GET at the directory of accounts, with at most 4 such lookups at once for all realms together; the service bounds no rate over time, so the caller bounds what it passes on from strangers. The service remembers no token, so one token passes until its exp: a caller that minds keeps the jti, and refuses a token that has none, which this endpoint accepts." +
			" Errors: invalid_argument when the token fails a check, with a message that starts with the name of the check and a colon: BadJwt, BadJwtType, BadJwtIss, BadJwtAudience, BadJwtLexiconMethod, JwtExpired or BadJwtSignature, the last one also for an account that the directory does not have or whose document has no key of the two curves; invalid_argument with another message for a body that does not fit the input, or an aud or an lxm of another form; unavailable as for SigningKey, or when 4 lookups are in progress; internal as for SigningKey.",
		Examples: []service.Example{{
			Input:  `{"token":"HEADER.CLAIMS.SIGNATURE","aud":"did:web:api.example","lxm":"com.example.getThing"}`,
			Output: `{"did":"did:plc:aaaaaaaaaaaaaaaaaaaaaaaa"}`,
		}},
		Call: service.Typed(func(ctx context.Context, in callerInput) (callerAnswer, error) {
			if !didRE.MatchString(in.Aud) {
				return callerAnswer{}, service.Errorf(service.InvalidArgument, "aud must be a DID, did:plc:IDENTIFIER or did:web:HOST, with no fragment")
			}
			if !nsidRE.MatchString(in.Lxm) {
				return callerAnswer{}, service.Errorf(service.InvalidArgument, "lxm must be an NSID, such as com.example.getThing")
			}
			tok, bad := servicetoken.Read(in.Token, servicetoken.Want{
				Aud: in.Aud, Method: in.Lxm, Now: r.clock(),
				WebMessage: "this endpoint takes no token of a did:web account: the iss must be a did:plc",
				AudMessage: "the aud of the token must be the aud of the body, alone or with a fragment",
			})
			if bad != nil {
				return callerAnswer{}, failedCheck(bad)
			}
			key, err := r.callerKey(ctx, tok.Issuer)
			if err != nil {
				return callerAnswer{}, err
			}
			if bad := tok.Verify(key); bad != nil {
				return callerAnswer{}, failedCheck(bad)
			}
			return callerAnswer{tok.Issuer}, nil
		}),
	}
}

// failedCheck is the error of a token that fails a check. Its message starts
// with the name of the check, which no other message of the endpoint does.
func failedCheck(bad *servicetoken.Error) error {
	return service.Errorf(service.InvalidArgument, "%s", bad.Error())
}

// callerKey gets the key that signs for an account, in one of the places for a
// lookup. An account that has no key that the service reads fails the check of
// the signature.
func (r *reader) callerKey(ctx context.Context, did string) (servicetoken.Key, error) {
	select {
	case r.callerLookups <- struct{}{}:
		defer func() { <-r.callerLookups }()
	default:
		stateErrorType(ctx, errBound)
		return servicetoken.Key{}, service.Errorf(service.Unavailable, "the service makes %d lookups of a key for Caller at once: try again later", maxCallerLookups)
	}
	noKey := failedCheck(&servicetoken.Error{Name: "BadJwtSignature", Message: "the account has no signing key that the service reads"})
	text, err := r.signingKey(ctx, did)
	if e := new(service.Error); errors.As(err, &e) && e.Code == service.NotFound {
		return servicetoken.Key{}, noKey
	} else if err != nil {
		return servicetoken.Key{}, err
	}
	key, err := servicetoken.ParseKey(text)
	if err != nil {
		return servicetoken.Key{}, noKey
	}
	return key, nil
}
