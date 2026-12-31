// Package antigravity is the Antigravity CLI's backend as a provider of the
// inference service: six of the calls that agy makes of Google's Cloud Code
// endpoint, with the access token of a login of a consumer account. Package
// inference holds the rest of the service, and the command
// sealab-svc-antigravity serves it.
//
// The key file of a service holds the login that agy writes, or the access
// file of it that sealab-agy-login writes, which holds the three members that
// the service reads and no other. The service
// sends its access token as Authorization: Bearer. It reads the login and
// never takes part in it: it never renews a token and never writes. It reads
// three members, auth_method, token.access_token and token.expiry, at each
// call. It reads no other member, the address of the person among them, so a
// login of another account serves from the next call. It puts no member of
// the login in its own log lines, errors or descriptions.
package antigravity

import (
	"encoding/json"
	"net/http"
	"time"

	"tangled.org/olix0r.net/sealab/internal/inference"
)

// Origin is the provider's address, which agy dials with a consumer login.
const Origin = "https://daily-cloudcode-pa.googleapis.com"

// The names of the service's endpoints. Each is a call of agy.
const (
	LoadCodeAssist        = "LoadCodeAssist"
	FetchAvailableModels  = "FetchAvailableModels"
	FetchAdminControls    = "FetchAdminControls"
	FetchUserInfo         = "FetchUserInfo"
	StreamGenerateContent = "StreamGenerateContent"
	GenerateContent       = "GenerateContent"
)

// Protocol is the reference of the protocol that a service speaks to its
// clients: an owner, a name and a version. The version is that of the
// protocol of sealab's service, and not the provider's path, v1internal.
const Protocol = "google.com/antigravity/v1"

// maxLoginFile bounds the file of a login, which is about 1 KiB.
const maxLoginFile = 64 << 10

// staleWindow is how long before its end an access token counts as stale. A
// call that would reach the provider inside it can fail on the way.
const staleWindow = 60 * time.Second

// consumer is the auth_method of a login of a consumer account.
const consumer = "consumer"

// The bounds of time of an answer. A model call can take minutes to begin, so
// the wait for the head of an answer, and the stillness within one, are as long
// as the other services'. Package inference says the bound above them.
const (
	headTimeout = 11 * time.Minute
	stillness   = 11 * time.Minute
)

const serviceProse = "The inference service passes six of the calls of the Antigravity CLI, agy, to the Cloud Code endpoint of Google, a model provider, " +
	"with the access token of the login that this service holds. A call carries no credential: the service removes every credential that a call carries, and sets its own. " +
	"Each service has a login of its own, so that a realm draws on the account of the service that it holds. " +
	"Google was seen to answer 403 to a call that agy did not make, such as a call by hand of FetchAvailableModels, and an answer of LoadCodeAssist named the reason GOOGLE_TOS_NOT_SUPPORTED_BY_CLIENT. " +
	"The service writes one line for each call, with the caller's realm path, to a log that only the operator reads. " +
	"It reads the count of tokens from the answers of StreamGenerateContent and GenerateContent and states it as facts of the call, in the span of the call. It keeps no budget."

// common is the text that every endpoint states.
const common = "The body and the answer are those of the provider, which publishes no definition of them, and in no format of sealab's. " +
	"The body is one JSON object of any size, and passes as it arrives, unread: the service does not stop a tool of the provider's own that a body asks for. " +
	"A client uses this endpoint through tooling that speaks that format, such as agy behind a wrapper that maps its path to this one, and not by hand. " +
	"The provider's status, its headers, its body and its error bodies pass. " +
	"The service removes the headers of one hop, trailers, each header of the call whose name starts with Sealab-, and Sealab-Realm of the answer, keeps the content length of an answer that is no 2xx and sends none for a 2xx, asks the provider for no encoding, and drops informational answers. " +
	"It answers 502 for a status 101 and for every redirect. " +
	"A failure inside the service's relay has the provider's error format, with the canonical status of its code: 429 RESOURCE_EXHAUSTED, with retry-after: 1, when the service or the caller's realm has as many calls at once as its bound allows, " +
	"500 INTERNAL when the service cannot read its login or the login cannot serve, " +
	"401 UNAUTHENTICATED, with no call to the provider, when the login's access token has ended or ends within 60 seconds: the login is stale, and the service never renews it, " +
	"502 UNAVAILABLE when it cannot reach the provider, 504 DEADLINE_EXCEEDED when an answer does not begin within 11 minutes, " +
	"and 400 INVALID_ARGUMENT when the body of the call breaks off or the call has a query that the endpoint does not take. " +
	"A call that the service refuses before its relay, for its scope, its method or its path, gets sealab's own error form. " +
	"An answer that breaks off after its status ends without its end on the wire, and a client treats it as failed. "

const noQueryProse = "The call takes no query: a call with one gets 400, because the provider can read a credential from a query. "

const (
	loadCodeAssistProse = "Passes one call of the provider's loadCodeAssist, which agy makes to learn the account's tier and project. " +
		noQueryProse + common + "The service states no count for this call."
	fetchAvailableModelsProse = "Passes one call of the provider's fetchAvailableModels, which agy makes to learn the models that the account has. " +
		noQueryProse + common + "The service states no count for this call."
	fetchAdminControlsProse = "Passes one call of the provider's fetchAdminControls, which agy makes to learn the controls of the account's administrator. " +
		noQueryProse + common + "The service states no count for this call."
	fetchUserInfoProse = "Passes one call of the provider's fetchUserInfo, which agy makes for a check of the account, and sends with the body {\"project\":\"NAME\"}. " +
		"The service serves the call because a refusal of it ended the turn of agy with \"Eligibility check failed\": in offline runs of agy 1.5.31 and 1.5.32 through the proxy and this service, 14 of 48 runs failed when the call got a 404, and 0 of 48 failed when it got the status 200 and {}. " +
		"The call passes to the provider, as the other calls do, so that the provider sees what agy sends by itself. " +
		"A task can read the answer of the provider, which may hold facts of the account. Nobody has seen a real answer. " +
		noQueryProse + common + "The service states no count for this call."
	streamGenerateContentProse = "Passes one call of the provider's streamGenerateContent, the call of the model. " +
		"The call has exactly the query alt=sse: a call with another query, or none, gets 400. " +
		"The answer is a stream of server-sent events that passes as the provider sends it, and each event states the usage so far. " + common +
		"The service states the count of tokens from the last value of each member of response.usageMetadata, and the model from response.modelVersion."
	generateContentProse = "Passes one call of the provider's generateContent, which agy makes for its tool generate_image. " +
		"The answer is one JSON object and no stream. " +
		noQueryProse + common +
		"The service states the count of tokens from response.usageMetadata, and the model from response.modelVersion."
)

// Provider returns the Antigravity backend as the provider of a service, with
// now as its clock. A nil now is time.Now.
//
// The rule of a credential, inference.IsCredential, decides which headers of
// the caller pass. Of the request that agy 1.5.31 sends, only authorization is
// a credential, so the service removes it and sets its own. The header
// X-Goog-User-Project selects the project that a call is billed to, and the
// rule does not match it, so the service removes it too. These pass:
// content-type, user-agent and x-aicode-account-track. The service sets
// accept-encoding to identity, so that the reader of the count sees no
// compression.
//
// RequestID names a header that the service never reads, because a call with
// a login takes no request id from the provider.
func Provider(now func() time.Time) inference.Provider {
	if now == nil {
		now = time.Now
	}
	call := func(name, path, prose string, query func(string) bool, count inference.CountForm) inference.Endpoint {
		return inference.Endpoint{Name: name, Description: prose, Path: path, Query: query, Count: count}
	}
	return inference.Provider{
		Origin:      Origin,
		Protocol:    Protocol,
		Description: serviceProse,
		Endpoints: []inference.Endpoint{
			call(LoadCodeAssist, "/v1internal:loadCodeAssist", loadCodeAssistProse, inference.NoQuery, 0),
			call(FetchAvailableModels, "/v1internal:fetchAvailableModels", fetchAvailableModelsProse, inference.NoQuery, 0),
			call(FetchAdminControls, "/v1internal:fetchAdminControls", fetchAdminControlsProse, inference.NoQuery, 0),
			call(FetchUserInfo, "/v1internal:fetchUserInfo", fetchUserInfoProse, inference.NoQuery, 0),
			call(StreamGenerateContent, "/v1internal:streamGenerateContent", streamGenerateContentProse,
				func(raw string) bool { return raw == "alt=sse" }, inference.CountGemini),
			call(GenerateContent, "/v1internal:generateContent", generateContentProse, inference.NoQuery, inference.CountGemini),
		},
		RequestID:   "X-Goog-Request-Id",
		HeadTimeout: headTimeout,
		Stillness:   stillness,
		WriteError:  writeError,
		Account: &inference.Account{
			Origin:  Origin,
			MaxFile: maxLoginFile,
			// The login is the one kind of credential.
			Holds: func([]byte) bool { return true },
			SetCredential: func(h http.Header, data []byte) (string, *inference.Refusal) {
				return "", setLogin(h, data, now())
			},
		},
	}
}

// login is the part of the login file of agy that the service reads. The
// members are any, so that a member of another type is told from a member that
// is missing.
type login struct {
	AuthMethod any `json:"auth_method"`
	Token      any `json:"token"`
}

// member returns v as a string that a header can carry, or a refusal that names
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

// badLogin is the refusal of a login that cannot serve, as for a key file that
// cannot serve.
func badLogin(reason string) *inference.Refusal {
	return &inference.Refusal{Record: reason, Message: "the inference service cannot use the login of this service: " + reason + "; the operator must repair it"}
}

// accountHeaders are the headers by which a caller selects the project that a
// credential is used with. inference.IsCredential does not match them, so the
// provider removes them.
var accountHeaders = []string{"x-goog-user-project"}

// setLogin sets the access token of the login that data holds in h. It refuses
// a login whose auth_method is not consumer, and a login whose token ends within
// staleWindow of now: such a call would reach the provider with a token that
// the provider refuses, and the service cannot make a token fresh.
func setLogin(h http.Header, data []byte, now time.Time) *inference.Refusal {
	var l login
	if err := json.Unmarshal(data, &l); err != nil {
		// The error of the decoder can quote a byte of the file.
		return badLogin("the login file is not a JSON object")
	}
	method, refused := member("auth_method", l.AuthMethod)
	if refused != nil {
		return refused
	}
	if method != consumer {
		return badLogin("the member auth_method of the login file is not " + consumer + ", the method of a login of a consumer account")
	}
	// A token that is no object lacks each member, and member names the first.
	fields, _ := l.Token.(map[string]any)
	token, refused := member("token.access_token", fields["access_token"])
	if refused != nil {
		return refused
	}
	text, refused := member("token.expiry", fields["expiry"])
	if refused != nil {
		return refused
	}
	expiry, err := time.Parse(time.RFC3339, text)
	if err != nil {
		return badLogin("the member token.expiry of the login file is not a time of RFC 3339")
	}
	if !expiry.After(now.Add(staleWindow)) {
		return &inference.Refusal{
			Status: http.StatusUnauthorized,
			Record: "the login is stale: its access token has ended or ends within 60 seconds",
			Message: "the login of this service is stale: its access token has ended or ends within 60 seconds; " +
				"a run of agy that renews it, or a new login, makes it fresh",
		}
	}
	inference.RemoveNamed(h, accountHeaders)
	h.Set("Authorization", "Bearer "+token)
	return nil
}

// apiError is an error in the provider's format.
type apiError struct {
	Error struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Status  string `json:"status"`
	} `json:"error"`
}

// Status is the canonical status of Google's error for an HTTP status, as
// google.rpc.Code and its mapping to HTTP give it. A status that the mapping
// does not name is UNKNOWN, or INVALID_ARGUMENT for a 4xx.
func Status(code int) string {
	switch code {
	case http.StatusBadRequest:
		return "INVALID_ARGUMENT"
	case http.StatusUnauthorized:
		return "UNAUTHENTICATED"
	case http.StatusForbidden:
		return "PERMISSION_DENIED"
	case http.StatusNotFound:
		return "NOT_FOUND"
	case http.StatusConflict:
		return "ABORTED"
	case http.StatusTooManyRequests:
		return "RESOURCE_EXHAUSTED"
	case 499:
		return "CANCELLED"
	case http.StatusInternalServerError:
		return "INTERNAL"
	case http.StatusNotImplemented:
		return "UNIMPLEMENTED"
	case http.StatusBadGateway, http.StatusServiceUnavailable:
		return "UNAVAILABLE"
	case http.StatusGatewayTimeout:
		return "DEADLINE_EXCEEDED"
	}
	if code >= 400 && code < 500 {
		return "INVALID_ARGUMENT"
	}
	return "UNKNOWN"
}

// ErrorBody returns the body of an error in the provider's format.
func ErrorBody(status int, message string) any {
	var e apiError
	e.Error.Code, e.Error.Message, e.Error.Status = status, message, Status(status)
	return e
}

// writeError answers with f in the provider's format.
func writeError(w http.ResponseWriter, f inference.Failure) int64 {
	body, _ := json.Marshal(ErrorBody(f.Status, f.Message))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(f.Status)
	n, _ := w.Write(append(body, '\n'))
	return int64(n)
}
