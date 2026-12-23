package bsky

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"tangled.org/olix0r.net/sealab/internal/service"
)

// DefaultDirectoryOrigin is the directory of the accounts of the form did:plc.
const DefaultDirectoryOrigin = "https://plc.directory"

const (
	// maxDocument is the most bytes of the head and of the body of the
	// directory's answer.
	maxDocument = 64 << 10
	// defaultDirectoryTimeout bounds one request to the directory.
	defaultDirectoryTimeout = 10 * time.Second
)

// signingKeyForm is a Multikey in base58btc. The bound is above each key of
// the two curves that atproto uses, so no long text of the directory passes.
var signingKeyForm = regexp.MustCompile(`^z[1-9A-HJ-NP-Za-km-z]{1,128}$`)

type signingKeyInput struct {
	DID string `json:"did" jsonschema:"The DID of the account, in the form did:plc:IDENTIFIER, where IDENTIFIER is 24 characters of base32 in lower case."`
}

type signingKeyAnswer struct {
	Key string `json:"key" jsonschema:"The public key that signs for the account, a Multikey in base58btc: the prefix z, and the digits of the codec and of the compressed key, as the DID document has it."`
}

// signingKeyEndpoint is the endpoint SigningKey, which Bluesky alone has.
func (r *reader) signingKeyEndpoint() service.Endpoint {
	return service.Endpoint{
		Name: "SigningKey",
		Description: "Gets the public key that signs for one account: one GET of the DID document of the account at the directory of accounts of the form did:plc. The key is the publicKeyMultibase of the first entry of verificationMethod whose id is #atproto, alone or after the DID, and whose type is Multikey. The service does not check that the key is a point of a curve, and it keeps no key, so each call makes one request and gives the key of that moment. The service bounds no rate of it." +
			" Errors: invalid_argument for a body that does not fit the input, or a did of another form, such as did:web, and the service makes no call; not_found when the directory answers with status 404, and with another message when the document has no such key; unavailable for another status than 200 and 404, a redirect included, or while the service waits after a 429, or a 503 with Retry-After, by the same rule as for the AppView and with a wait of its own for the directory, or when the directory refuses the connection or does not answer in full within 10 seconds; internal when an answer of status 200 is above 64 KiB, is not one JSON object, or is the document of another account.",
		Examples: []service.Example{{
			Input:  `{"did":"did:plc:aaaaaaaaaaaaaaaaaaaaaaaa"}`,
			Output: `{"key":"zQ3shqwJEJyMBsBXCWyCBpUBMqxcon9oHB7mCvx4sSpMdLJwc"}`,
		}},
		Call: service.Typed(func(ctx context.Context, in signingKeyInput) (signingKeyAnswer, error) {
			if !strings.HasPrefix(in.DID, "did:plc:") || !didRE.MatchString(in.DID) {
				return signingKeyAnswer{}, service.Errorf(service.InvalidArgument, "did must have the form did:plc:IDENTIFIER, with 24 characters of base32 in lower case for IDENTIFIER")
			}
			key, err := r.signingKey(ctx, in.DID)
			return signingKeyAnswer{key}, err
		}),
	}
}

// newDirectoryClient returns the client of the directory. It takes no proxy
// from the environment and follows no redirect, so it calls one origin alone.
func newDirectoryClient(timeout time.Duration) *http.Client {
	if timeout == 0 {
		timeout = defaultDirectoryTimeout
	}
	return &http.Client{
		Timeout:       timeout,
		Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true, MaxResponseHeaderBytes: maxDocument},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// signingKey returns the key in the DID document of an account. It keeps none:
// a key that the account changed or took back must not count for a caller.
func (r *reader) signingKey(ctx context.Context, did string) (string, error) {
	doc, err := r.document(ctx, did)
	if err != nil {
		return "", err
	}
	stateStatus(ctx, http.StatusOK)
	return signingKeyOf(doc, did)
}

// document makes one GET of the DID document of an account of the form did:plc
// at the directory. No error holds text of the directory. It states the status
// 200 only with an error: without one, the caller knows if this request decides
// the call.
func (r *reader) document(ctx context.Context, did string) ([]byte, error) {
	const who = "the directory of accounts"
	u := *r.directoryOrigin
	u.Path = "/" + did
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, service.Errorf(service.Internal, "the request is not valid")
	}
	req.Header.Set("Accept", "application/did+ld+json,application/json")
	if err := r.refusal(ctx, &r.directoryWait, who); err != nil {
		return nil, err
	}
	resp, err := r.directory.Do(req)
	if err != nil {
		stateErrorType(ctx, errUpstream)
		return nil, service.Errorf(service.Unavailable, "%s did not answer", who)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		stateStatus(ctx, resp.StatusCode)
	}
	if err := r.asked(ctx, &r.directoryWait, who, resp); err != nil {
		return nil, err
	}
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, service.Errorf(service.NotFound, "%s has no such account", who)
	case resp.StatusCode != http.StatusOK:
		stateErrorType(ctx, errUpstream)
		return nil, service.Errorf(service.Unavailable, "%s answered with the status %d", who, resp.StatusCode)
	}
	doc, err := io.ReadAll(io.LimitReader(resp.Body, maxDocument+1))
	if err != nil {
		stateStatus(ctx, http.StatusOK)
		stateErrorType(ctx, errUpstream)
		return nil, service.Errorf(service.Unavailable, "%s did not answer in full", who)
	}
	if len(doc) > maxDocument {
		stateStatus(ctx, http.StatusOK)
		return nil, service.Errorf(service.Internal, "the answer of %s is above 64 KiB", who)
	}
	return doc, nil
}

// signingKeyOf returns the key that signs for the account did, from its DID
// document: the entry #atproto. The entry #atproto_label signs labels alone.
func signingKeyOf(doc []byte, did string) (string, error) {
	// A map keeps the names exact: a struct would also take ID for id.
	var m map[string]any
	if json.Unmarshal(doc, &m) != nil {
		m = nil
	}
	if id, _ := m["id"].(string); id != did {
		return "", service.Errorf(service.Internal, "the answer of the directory of accounts is no document of the account")
	}
	methods, _ := m["verificationMethod"].([]any)
	for _, e := range methods {
		entry, _ := e.(map[string]any)
		if id, _ := entry["id"].(string); id != "#atproto" && id != did+"#atproto" {
			continue
		}
		// The first entry of the name decides, as in the reference server.
		typ, _ := entry["type"].(string)
		if key, _ := entry["publicKeyMultibase"].(string); typ == "Multikey" && signingKeyForm.MatchString(key) {
			return key, nil
		}
		break
	}
	return "", service.Errorf(service.NotFound, "the DID document of the account has no signing key: no first entry #atproto that is a Multikey")
}
