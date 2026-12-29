// Package anthropic is Anthropic as a provider of the inference service: the
// Messages API at its origin, the header that carries an API key or an OAuth
// token, and the API's error format. Package inference holds the rest of the
// service, and the command sealab-svc-anthropic serves it.
//
// The key file of a service holds a credential of a kind, an API key or an
// OAuth token, and the kind decides the header that carries it to the
// provider: see Kind. The service's setting names the kind, or tells it to
// read the kind from the credential's prefix at each call.
// The caller's side never learns the kind. The service puts it in none of
// its own log lines, errors or descriptions.
package anthropic

import (
	"bytes"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"tangled.org/olix0r.net/sealab/internal/inference"
)

// Origin is the provider's address.
const Origin = "https://api.anthropic.com"

// EndpointName is the one endpoint of a service.
const EndpointName = "Messages"

// Protocol is the reference of the protocol that a service speaks to its
// clients, Anthropic's Messages API at the version of its path, /v1/messages:
// an owner, a name and a version. A service states it in its description,
// and the proxy, sealab-proxy, serves its kind by it. Nothing
// stands behind the reference yet: it is a name that both sides compare
// byte for byte.
const Protocol = "anthropic.com/messages/v1"

// path is the provider's path of the endpoint.
const path = "/v1/messages"

// The bounds of time of an answer. An answer that is not a stream can take
// ten minutes to begin, so the wait for the head of an answer, and the
// stillness within one, must be longer. Package inference says the bound
// above them.
const (
	headTimeout = 11 * time.Minute
	stillness   = 11 * time.Minute
)

// Kind is the kind of the credential that a service holds, or KindAuto,
// the setting by which the service reads the kind at each call.
type Kind string

const (
	// KindKey is an API key of the provider. The service sends it as
	// x-api-key.
	KindKey Kind = "key"
	// KindToken is a long-lived OAuth token of Claude Code, such as
	// `claude setup-token` makes. The service sends it as
	// Authorization: Bearer, and adds tokenBetas to anthropic-beta.
	KindToken Kind = "token"
	// KindAuto reads the kind from the prefix of the credential that a
	// call reads from the file: see kindOf. A credential of another prefix
	// goes to no provider.
	KindAuto Kind = "auto"
)

// The prefixes of the provider's credentials that KindAuto knows. No other
// prefix belongs here: a credential of another prefix needs the kind key or
// token, which says the kind outright.
const (
	apiKeyPrefix = "sk-ant-api"
	tokenPrefix  = "sk-ant-oat"
)

// kindOf returns the kind of the credential key by its prefix, and false for
// a prefix that it does not know. The comparison is exact, with case.
func kindOf(key []byte) (Kind, bool) {
	switch {
	case bytes.HasPrefix(key, []byte(apiKeyPrefix)):
		return KindKey, true
	case bytes.HasPrefix(key, []byte(tokenPrefix)):
		return KindToken, true
	}
	return "", false
}

// The message and the record of a call that KindAuto refuses. They name the
// prefixes that the service knows and the setting, and never a byte of the
// credential: not its prefix either, because a person can paste a log line
// where others read it.
const (
	unknownPrefixMessage = "the inference service does not know the kind of the credential of this service: " +
		"its prefix is neither " + apiKeyPrefix + ", an API key, nor " + tokenPrefix + ", an OAuth token; " +
		"the operator must set the kind with the flag --kind key or --kind token"
	unknownPrefixRecord = "the credential's prefix is neither " + apiKeyPrefix + " nor " + tokenPrefix + ": the kind auto cannot tell its kind; set the kind key or token"
)

// tokenBetas are the values of anthropic-beta that the harness adds when it
// holds an OAuth token, in the harness's order. Claude Code 2.1.330 sends
// both on every model call in its own token mode and neither in its API-key
// mode, and it sends oauth-2025-04-20 with every OAuth token it holds.
// extended-cache-ttl-2025-04-11 goes with the field "ttl" of cache_control in
// the body, which the service does not write.
var tokenBetas = []string{"oauth-2025-04-20", "extended-cache-ttl-2025-04-11"}

// ParseKind reads the setting of the kind: "auto", "key" or "token", and no
// other.
func ParseKind(s string) (Kind, error) {
	switch k := Kind(s); k {
	case KindAuto, KindKey, KindToken:
		return k, nil
	}
	return "", fmt.Errorf("the kind %q is not %q, the kind by the credential's prefix, %q, an API key, or %q, an OAuth token", s, KindAuto, KindKey, KindToken)
}

const serviceProse = "The inference service passes each call to the Messages API of Anthropic, a model provider, " +
	"with the key that this service holds. A call carries no credential: the service removes every credential that a call carries, and sets its own. " +
	"Each service has a key of its own, so that a realm draws on the account of the service that it holds. " +
	"The service writes one line for each call, with the caller's realm path, to a log that only the operator reads. " +
	"It reads the count of tokens from an answer of the provider and states it as facts of the call, in the span of the call. It keeps no budget."

const endpointProse = "Passes one call to the provider's POST /v1/messages, with the query of this call. " +
	"The body and the answer are those of the Anthropic Messages API, which https://docs.anthropic.com/en/api/messages defines, and in no format of sealab's. " +
	"The body is one JSON object of any size, and passes as it arrives. " +
	"The answer is one JSON message, or, for a body with \"stream\": true, a stream of server-sent events that passes as the provider sends it. " +
	"A client uses this endpoint through tooling that speaks that format, such as a harness of the provider behind a wrapper that maps its path to this one, and not by hand. " +
	"The provider's status, its headers, such as retry-after, x-should-retry and request-id, its body and its error bodies pass. " +
	"The service removes the headers of one hop, trailers, each header of the call whose name starts with Sealab-, and Sealab-Realm of the answer, keeps the content length of an answer that is no 2xx and sends none for a 2xx, asks the provider for no encoding, and drops informational answers. " +
	"It answers 502 for a status 101 and for every redirect. " +
	"A failure inside the service's relay has the provider's error format: 429 rate_limit_error, with retry-after: 1, when the service or the caller's realm has as many calls at once as its bound allows, " +
	"500 api_error when the service cannot read its key or does not know the kind of its key, " +
	"502 api_error when it cannot reach the provider or the provider redirects, and 504 timeout_error when an answer does not begin within 11 minutes, and 400 invalid_request_error when the body of the call breaks off. " +
	"A call that the service refuses before its relay, for its scope, its method or its path, gets sealab's own error form. " +
	"An answer that breaks off after its status ends without its end on the wire, and a client treats it as failed."

// Provider returns Anthropic as the provider of a service whose credential
// has the setting kind. An empty kind is KindKey, so that a caller that sets
// no kind gets the bytes that a service with an API key always sent. The
// command's flag sets KindAuto by default.
func Provider(kind Kind) (inference.Provider, error) {
	if kind == "" {
		kind = KindKey
	}
	if _, err := ParseKind(string(kind)); err != nil {
		return inference.Provider{}, err
	}
	return inference.Provider{
		Origin:        Origin,
		Protocol:      Protocol,
		Description:   serviceProse,
		Endpoints:     []inference.Endpoint{{Name: EndpointName, Description: endpointProse, Path: path, Count: inference.CountMessages}},
		RequestID:     "Request-Id",
		HeadTimeout:   headTimeout,
		Stillness:     stillness,
		SetCredential: func(h http.Header, key []byte) *inference.Refusal { return setCredential(h, key, kind) },
		WriteError:    writeError,
	}, nil
}

// setCredential sets key in h, in the header of kind, or of the kind that the
// prefix of key gives for KindAuto.
func setCredential(h http.Header, key []byte, kind Kind) *inference.Refusal {
	if kind == KindAuto {
		var known bool
		if kind, known = kindOf(key); !known {
			return &inference.Refusal{Record: unknownPrefixRecord, Message: unknownPrefixMessage}
		}
	}
	switch kind {
	case KindToken:
		h.Set("Authorization", "Bearer "+string(key))
		h.Set("Anthropic-Beta", withBetas(h.Values("Anthropic-Beta"), tokenBetas))
	default:
		// The kind key must send what it sends, byte for byte: it does not
		// touch anthropic-beta.
		h.Set("X-Api-Key", string(key))
	}
	return nil
}

// withBetas returns the values of anthropic-beta in lines, in their order, and
// then each of add that lines lack, as one value of the header. A line can
// hold several values, separated by commas. Every value of the caller stays,
// so that a realm keeps its choice of betas.
func withBetas(lines, add []string) string {
	var values []string
	for _, line := range lines {
		for _, v := range strings.Split(line, ",") {
			if v = strings.TrimSpace(v); v != "" {
				values = append(values, v)
			}
		}
	}
	for _, a := range add {
		if !slices.ContainsFunc(values, func(v string) bool { return strings.EqualFold(v, a) }) {
			values = append(values, a)
		}
	}
	return strings.Join(values, ",")
}

// apiError is an error in the provider's format.
type apiError struct {
	Type  string `json:"type"`
	Error struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

// errorType is the provider's type of an error of the status, as the
// provider's table of errors gives it. A status that the table does not hold is
// api_error.
func errorType(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "invalid_request_error"
	case http.StatusUnauthorized:
		return "authentication_error"
	case http.StatusPaymentRequired:
		return "billing_error"
	case http.StatusForbidden:
		return "permission_error"
	case http.StatusNotFound:
		return "not_found_error"
	case http.StatusConflict:
		return "conflict_error"
	case http.StatusRequestEntityTooLarge:
		return "request_too_large"
	case http.StatusTooManyRequests:
		return "rate_limit_error"
	case http.StatusGatewayTimeout:
		return "timeout_error"
	case 529:
		return "overloaded_error"
	}
	return "api_error"
}

// ErrorBody returns the body of an error in the provider's format.
func ErrorBody(status int, message string) any {
	var e apiError
	e.Type = "error"
	e.Error.Type = errorType(status)
	e.Error.Message = message
	return e
}

// writeError answers with f in the provider's format. The provider's clients
// read x-should-retry to decide whether to try again.
func writeError(w http.ResponseWriter, f inference.Failure) int64 {
	switch f.Retry {
	case inference.RetryLater:
		w.Header().Set("X-Should-Retry", "true")
	case inference.RetryNever:
		w.Header().Set("X-Should-Retry", "false")
	}
	return inference.WriteJSON(w, f.Status, ErrorBody(f.Status, f.Message))
}
