// Package openai is OpenAI as a provider of the inference service: the
// Responses API at its origin, the headers that carry an API key or an account
// login, and the API's error format. Package inference holds the rest of the
// service, and the command sealab-svc-openai serves it.
//
// The key file of a service holds a credential of a kind, an API key or an
// account login: see Kind. The service sends a key as Authorization: Bearer
// to the Responses API. It sends a login to the backend of the Codex CLI, as
// that CLI does: the login's access token as Authorization: Bearer and its
// account id as chatgpt-account-id. The service reads the login and never
// takes part in it: it never refreshes a token and never writes. It puts no
// credential, and no member of a login, in its own log lines, errors or
// descriptions.
package openai

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"tangled.org/olix0r.net/sealab/internal/inference"
)

// Origin is the provider's address.
const Origin = "https://api.openai.com"

// EndpointName is the one endpoint of a service.
const EndpointName = "Responses"

// Protocol is the reference of the protocol that a service speaks to its
// clients, OpenAI's Responses API at the version of its path, /v1/responses:
// an owner, a name and a version.
const Protocol = "openai.com/responses/v1"

// path is the provider's path of the endpoint.
const path = "/v1/responses"

// AccountOrigin and accountPath are the address of the Codex CLI's backend,
// where a call with an account login goes, and no call with a key.
const (
	AccountOrigin = "https://chatgpt.com"
	accountPath   = "/backend-api/codex/responses"
)

// maxLoginFile bounds the file of a login. The Codex CLI's auth.json holds
// three tokens and is a few KiB, so 64 KiB leaves a margin of about ten.
const maxLoginFile = 64 << 10

// staleWindow is how long before the end of its access token a login counts
// as stale. A call that would reach the backend inside it can fail on the way.
const staleWindow = 60 * time.Second

// Kind is the kind of the credential that a service holds, or KindAuto,
// the setting by which the service reads the kind at each call.
type Kind string

const (
	// KindKey is an API key. The service sends it to the Responses API.
	KindKey Kind = "key"
	// KindAccount is the auth.json of the Codex CLI after a login with an
	// account. The service sends its access token to the backend of the CLI.
	KindAccount Kind = "account"
	// KindAuto reads the kind from the content of the file at each call: a
	// JSON object is a login, and anything else is a key.
	KindAuto Kind = "auto"
)

// ParseKind reads the setting of the kind: "auto", "key" or "account", and no
// other.
func ParseKind(s string) (Kind, error) {
	switch k := Kind(s); k {
	case KindAuto, KindKey, KindAccount:
		return k, nil
	}
	return "", fmt.Errorf("the kind %q is not %q, the kind by the content of the file, %q, an API key, or %q, a login of an account", s, KindAuto, KindKey, KindAccount)
}

// holds reports whether data is a credential of the kind account under the
// setting kind.
func (k Kind) holds(data []byte) bool {
	switch k {
	case KindAccount:
		return true
	case KindAuto:
		return strings.HasPrefix(strings.TrimSpace(string(data)), "{")
	}
	return false
}

// The bounds of time of an answer. A response that is not a stream can take
// minutes to begin, so the wait for the head of an answer, and the stillness
// within one, are as long as the anthropic service's. Package inference says
// the bound above them.
const (
	headTimeout = 11 * time.Minute
	stillness   = 11 * time.Minute
)

const serviceProse = "The inference service passes each call to the Responses API of OpenAI, a model provider, " +
	"with the credential that this service holds. A call carries no credential: the service removes every credential that a call carries, and sets its own. " +
	"Each service has a credential of its own, so that a realm draws on the account of the service that it holds. " +
	"The service writes one line for each call, with the caller's realm path, to a log that only the operator reads. " +
	"It reads the count of tokens from an answer of the provider and states it as facts of the call, in the span of the call. It keeps no budget."

const endpointProse = "Passes one call to the provider's Responses API, at the address that suits the credential that the service holds. The call has no query: a call with one gets 400 invalid_request_error. " +
	"The body and the answer are those of the OpenAI Responses API, which https://platform.openai.com/docs/api-reference/responses defines, and in no format of sealab's. " +
	"The body is one JSON object of any size, and passes as it arrives. " +
	"The answer is one JSON response, or, for a body with \"stream\": true, a stream of server-sent events that passes as the provider sends it. " +
	"A client uses this endpoint through tooling that speaks that format, such as the Codex CLI behind a wrapper that maps its path to this one, and not by hand. " +
	"The provider's status, its headers, such as retry-after and x-request-id, its body and its error bodies pass. " +
	"The service removes the headers of one hop, trailers, each header of the call whose name starts with Sealab-, and Sealab-Realm of the answer, keeps the content length of an answer that is no 2xx and sends none for a 2xx, asks the provider for no encoding, and drops informational answers. " +
	"It answers 502 for a status 101 and for every redirect. " +
	"A failure inside the service's relay has the provider's error format: 429 rate_limit_error, with retry-after: 1, when the service or the caller's realm has as many calls at once as its bound allows, " +
	"500 server_error when the service cannot read its credential or the credential cannot serve, " +
	"401 invalid_request_error, with no call to the provider, when the credential is an account login whose access token has ended or ends within 60 seconds: the login is stale, and the service never refreshes it, " +
	"502 server_error when it cannot reach the provider, and 504 server_error when an answer does not begin within 11 minutes. " +
	"400 invalid_request_error when the body of the call breaks off. " +
	"A call that the service refuses before its relay, for its scope, its method or its path, gets sealab's own error form. " +
	"An answer that breaks off after its status ends without its end on the wire, and a client treats it as failed. " +
	"A stream can carry a failure after the status 200, which the service passes on. " +
	"The service serves a new response only: it does not serve the operations on a stored or a background response, the compaction path, or a count of tokens."

// Provider returns OpenAI as the provider of a service whose credential has
// the setting kind, with now as its clock. An empty kind is KindKey, and a nil
// now is time.Now.
//
// The rule of a credential, inference.IsCredential, decides which headers of
// the caller pass, and it needs no change for OpenAI. Of the request that
// Codex CLI 0.172.0 sends, only authorization is a credential, so the service
// removes it and sets its own. SetCredential also removes the headers by which
// a caller selects an account or the route of one, which that rule does not
// match. These pass:
// x-codex-beta-features, x-codex-window-id, x-codex-turn-metadata,
// x-client-request-id, session-id,
// thread-id, accept, content-type, originator and user-agent. The service sets
// accept-encoding to identity, so that the reader of the count sees no
// compression. The transport writes host and content-length itself, and
// the service drops sealab-realm and the headers of one hop. Every header of
// the provider's answer passes but the headers of one hop and the
// Content-Length of a 2xx answer, and the service decodes nothing.
func Provider(kind Kind, now func() time.Time) (inference.Provider, error) {
	if kind == "" {
		kind = KindKey
	}
	if _, err := ParseKind(string(kind)); err != nil {
		return inference.Provider{}, err
	}
	if now == nil {
		now = time.Now
	}
	return inference.Provider{
		Origin:      Origin,
		Protocol:    Protocol,
		Description: serviceProse,
		Endpoints: []inference.Endpoint{{
			Name: EndpointName, Description: endpointProse, Path: path, AccountPath: accountPath,
			Query: inference.NoQuery, Count: inference.CountResponses,
		}},
		RequestID:   "X-Request-Id",
		HeadTimeout: headTimeout,
		Stillness:   stillness,
		SetCredential: func(h http.Header, key []byte) *inference.Refusal {
			// A login is a JSON object. Under --kind key it must not go
			// out as a bearer key, which keyBytes allows for a one-line
			// object.
			if strings.HasPrefix(strings.TrimSpace(string(key)), "{") {
				return badKey("the key file holds a login, a JSON object, and the kind is key")
			}
			removeAccount(h)
			h.Set("Authorization", "Bearer "+string(key))
			return nil
		},
		WriteError: writeError,
		Account: &inference.Account{
			Origin:  AccountOrigin,
			MaxFile: maxLoginFile,
			Holds:   kind.holds,
			SetCredential: func(h http.Header, data []byte) (string, *inference.Refusal) {
				return setLogin(h, data, now())
			},
		},
	}, nil
}

// login is the part of the auth.json of the Codex CLI that the service reads.
// The members are any, so that a member of another type is told from a
// member that is missing.
type login struct {
	AuthMode json.RawMessage `json:"auth_mode"`
	Tokens   struct {
		AccessToken any `json:"access_token"`
		AccountID   any `json:"account_id"`
	} `json:"tokens"`
}

// member returns v as a value that a header can carry, or a refusal that names
// the member and never holds the value.
func member(name string, v any) (string, *inference.Refusal) {
	s, ok := v.(string)
	if !ok || s == "" {
		return "", badLogin("the login file lacks the member " + name + " as a string that is not empty")
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return "", badLogin("the member " + name + " of the login file holds a character that a header cannot carry")
		}
	}
	return s, nil
}

// badKey is the refusal of a key file that holds a login.
func badKey(reason string) *inference.Refusal {
	return &inference.Refusal{Record: reason, Message: "the inference service cannot use the key of this service: " + reason + "; the operator must repair it"}
}

// badLogin is the refusal of a login that cannot serve, as for a key file that
// cannot serve.
func badLogin(reason string) *inference.Refusal {
	return &inference.Refusal{Record: reason, Message: "the inference service cannot use the login of this service: " + reason + "; the operator must repair it"}
}

// accountMode is the auth_mode of a login with an account. A file of an older
// Codex CLI has no auth_mode, and serves.
const accountMode = "chatgpt"

// setLogin sets the credentials of the login that data holds in h, and returns
// the account id, which no line may hold. It refuses a login whose auth_mode
// is not accountMode, and a login whose access token ends within staleWindow
// of now: such a call would reach the backend with a token that the backend
// refuses, and the service cannot make a token fresh.
func setLogin(h http.Header, data []byte, now time.Time) (string, *inference.Refusal) {
	var l login
	if err := json.Unmarshal(data, &l); err != nil {
		// The error of the decoder can quote a byte of the file.
		return "", badLogin("the login file is not a JSON object with the object tokens")
	}
	if l.AuthMode != nil {
		var mode string
		if json.Unmarshal(l.AuthMode, &mode) != nil || mode != accountMode {
			return "", badLogin("the member auth_mode of the login file is not " + accountMode + ", the mode of a login with an account")
		}
	}
	token, refused := member("tokens.access_token", l.Tokens.AccessToken)
	if refused != nil {
		return "", refused
	}
	account, refused := member("tokens.account_id", l.Tokens.AccountID)
	if refused != nil {
		return "", refused
	}
	if exp, ok := expiry(token); ok && !exp.After(now.Add(staleWindow)) {
		return "", &inference.Refusal{
			Status: http.StatusUnauthorized,
			Record: "the login is stale: its access token has ended or ends within 60 seconds",
			Message: "the login of this service is stale: its access token has ended or ends within 60 seconds; " +
				"a refresh by the Codex CLI that succeeds, or a new login, makes it fresh",
		}
	}
	removeAccount(h)
	h.Set("Authorization", "Bearer "+token)
	h.Set("Chatgpt-Account-Id", account)
	return account, nil
}

// expiry returns the exp claim of the JWT token, which the service reads with
// no check of the signature, and false for a token that is no JWT or has no
// usable exp. An exp before 1970 is a time that is past.
func expiry(token string) (time.Time, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return time.Time{}, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return time.Time{}, false
	}
	var claims struct {
		Exp *float64 `json:"exp"`
	}
	if json.Unmarshal(payload, &claims) != nil || claims.Exp == nil || *claims.Exp > 1e15 {
		return time.Time{}, false
	}
	if *claims.Exp < 0 {
		return time.Unix(0, 0), true
	}
	return time.Unix(int64(*claims.Exp), 0), true
}

// apiError is an error in the provider's format.
type apiError struct {
	Error struct {
		Message string  `json:"message"`
		Type    string  `json:"type"`
		Param   *string `json:"param"`
		Code    *string `json:"code"`
	} `json:"error"`
}

// errorType is the provider's type of an error of the status. A 4xx other than
// a 429 is invalid_request_error, also a 401. The choice follows what the
// provider's API is understood to answer, and no document that the repository
// holds gives it.
func errorType(status int) string {
	switch {
	case status == http.StatusTooManyRequests:
		return "rate_limit_error"
	case status >= 500:
		return "server_error"
	}
	return "invalid_request_error"
}

// ErrorBody returns the body of an error in the provider's format. An empty
// code is null.
func ErrorBody(status int, code, message string) any {
	var e apiError
	e.Error.Message = message
	e.Error.Type = errorType(status)
	if code != "" {
		e.Error.Code = &code
	}
	return e
}

// writeError answers with f in the provider's format. Codex does not read
// x-should-retry, so the answer carries none: it decides by the status.
func writeError(w http.ResponseWriter, f inference.Failure) int64 {
	return inference.WriteJSON(w, f.Status, ErrorBody(f.Status, "", f.Message))
}

// accountHeaders are the headers by which a caller selects the account that a
// credential is used with, or the route of that account. inference.IsCredential
// does not match them, so the
// provider removes them.
var accountHeaders = []string{"openai-organization", "openai-project", "chatgpt-account-id", "x-openai-account-routing-override", "x-openai-fedramp"}

// removeAccount removes each header of accountHeaders from h.
func removeAccount(h http.Header) { inference.RemoveNamed(h, accountHeaders) }
