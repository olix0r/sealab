// Package tinker is Thinking Machines' Tinker, a training API, as a provider
// of the inference service: the calls that a training, a sampling and an
// evaluation of the Python SDK make, below one base address, and a credential
// that the service swaps for a JWT of the provider. Package inference holds the
// rest of the service, and the command sealab-svc-tinker serves it.
//
// The task holds neither the key nor a JWT of the provider. The endpoint
// AuthToken answers with a JWT of the service's own, which the SDK reads and
// does not check, and the service sends the provider its own JWT.
package tinker

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"tangled.org/olix0r.net/sealab/internal/inference"
)

// Origin is the provider's address, and Base the path below it that holds
// every call.
const (
	Origin = "https://tinker.thinkingmachines.dev"
	Base   = "/services/tinker-prod/api/v1/"
)

// Protocol is the reference of the protocol that a service speaks to its
// clients: the provider's calls at the version of their path, /api/v1.
const Protocol = "thinkingmachines.dev/tinker/v1"

// The bounds of time of an answer. A long poll lasts about 30 seconds, and
// the provider documents no other time, so the bounds are those of the other
// providers, below the Linker's 15 minutes of stillness, as package inference
// requires.
const (
	headTimeout = 11 * time.Minute
	stillness   = 11 * time.Minute
)

// apiKey is the header of the credential, in the SDK and at the provider.
const apiKey = "X-API-Key"

// The names of the endpoints.
const (
	ClientConfig          = "ClientConfig"
	ClientDynamicConfig   = "ClientDynamicConfig"
	AuthToken             = "AuthToken"
	CreateSession         = "CreateSession"
	SessionHeartbeat      = "SessionHeartbeat"
	Telemetry             = "Telemetry"
	CreateModel           = "CreateModel"
	GetInfo               = "GetInfo"
	LoadWeights           = "LoadWeights"
	ForwardBackward       = "ForwardBackward"
	OptimStep             = "OptimStep"
	SaveWeights           = "SaveWeights"
	SaveWeightsForSampler = "SaveWeightsForSampler"
	CreateSamplingSession = "CreateSamplingSession"
	JoinSamplingSession   = "JoinSamplingSession"
	Asample               = "Asample"
	RetrieveFuture        = "RetrieveFuture"
	RetrieveFutures       = "RetrieveFutures"
	CancelFuture          = "CancelFuture"
	GetServerCapabilities = "GetServerCapabilities"
	Samplers              = "Samplers"
)

// call is one call of the provider, and how an endpoint passes it.
type call struct {
	name, path, method, part string
	prose                    string
}

// calls is the one list of what the service passes. A path of the provider
// that is not in it is not reachable.
var calls = []call{
	{name: ClientConfig, path: "client/config", prose: "The SDK's first call. The answer says whether the provider uses JWTs, and the SDK then calls AuthToken."},
	{name: ClientDynamicConfig, path: "client/dynamic_config", prose: "The provider's settings for the client."},
	{name: CreateSession, path: "create_session", prose: "Opens a session."},
	{name: SessionHeartbeat, path: "session_heartbeat", prose: "Keeps a session open. The SDK sends it every 10 seconds."},
	{name: Telemetry, path: "telemetry", prose: "The SDK's report of its own events to the provider."},
	{name: CreateModel, path: "create_model", prose: "Creates a model to train."},
	{name: GetInfo, path: "get_info", prose: "Reads the facts of a model, such as its base model and its LoRA rank. The SDK calls it when it creates a training client."},
	{name: LoadWeights, path: "load_weights", prose: "Loads weights into a model."},
	{name: ForwardBackward, path: "forward_backward", prose: "Runs a forward and a backward pass. The body can be protobuf, with or without Content-Encoding zstd."},
	{name: OptimStep, path: "optim_step", prose: "Steps the optimizer."},
	{name: SaveWeights, path: "save_weights", prose: "Saves the weights of a model at the provider."},
	{name: SaveWeightsForSampler, path: "save_weights_for_sampler", prose: "Saves weights for a sampler at the provider."},
	{name: CreateSamplingSession, path: "create_sampling_session", prose: "Opens a sampling session."},
	{name: JoinSamplingSession, path: "join_sampling_session", prose: "Joins a sampling session."},
	{name: Asample, path: "asample", prose: "Starts a sample."},
	{name: RetrieveFuture, path: "retrieve_future", prose: "Long poll for one result: the provider holds the call up to about 30 seconds, and 408 means ask again."},
	{name: RetrieveFutures, path: "retrieve_futures", prose: "Long poll for results of many futures: the provider holds the call up to about 30 seconds, and 408 means ask again."},
	{name: CancelFuture, path: "cancel_future", prose: "Cancels a future."},
	{name: GetServerCapabilities, path: "get_server_capabilities", method: http.MethodGet, prose: "Asks for the provider's capabilities, with GET at the provider."},
	{name: Samplers, path: "samplers/{}", method: http.MethodGet, part: "id", prose: "Reads one sampler, with GET at the provider. The call takes the query id=ID, in place of the path part of the provider's call: an ID holds at most 256 letters, digits and - _ : and ."},
}

const serviceProse = "The inference service passes the calls of a training, a sampling and an evaluation of the Python SDK tinker to Tinker, the training API of Thinking Machines, " +
	"with the credential that this service holds. A call carries no credential: the service removes every credential that a call carries, and sets its own. " +
	"The service answers AuthToken itself, with a JWT that has no valid signature and that no other service accepts. " +
	"The body of a call and its answer pass as they are, protobuf and zstd too. Every other path of the provider has no endpoint. " +
	"The service writes one line for each call, with the caller's realm path, to a log that only the operator reads. It counts no tokens, and it keeps no budget."

const authTokenProse = "Answers {\"jwt\":\"...\"} with no call to the provider. The JWT has an iat of now and an exp one hour later, and no valid signature: the SDK reads its payload and does not check it. " +
	"The JWT is worth nothing to the provider, and the service removes it from every call."

const callProse = "Passes one call to the provider's %s %s%s, below the base address that the provider documents, with the body as it arrives. " +
	"The body and the answer are those of the Tinker API, in JSON or protobuf, and in no format of sealab's. " +
	"The provider's status, its headers and its body pass, error bodies too, and the service asks the provider for no encoding of the answer, so that an encoded answer arrives as the provider sent it. " +
	"The service gets a JWT from the provider's auth/token with its key, and sends it as X-API-Key; ClientConfig gets the key itself, as the SDK sends it. When the provider answers 401 with error=\"invalid_token\", the service gets a new JWT and sends the call once more, if it still holds the whole body, which it does up to 8 MiB. " +
	"When the provider's auth/token answers with a status of 400 or above, the call gets that answer. The service counts no tokens. " +
	"A failure inside the relay has the form {\"detail\":\"...\"}, which the provider's documents do not give: 429, with retry-after: 1, when the service or the caller's realm has as many calls at once as its bound allows, " +
	"500 when the service cannot read its key, 502 when it cannot reach the provider or the provider redirects, 504 when an answer does not begin within 11 minutes, and 400 when the body of the call breaks off. %s"

// Provider returns Tinker as the provider of a service, with now as its clock.
// A nil now is time.Now.
//
// The rule of a credential, inference.IsCredential, removes X-API-Key of a call
// and every other header that can carry one. Exchange then sets the service's
// own JWT in X-API-Key.
func Provider(now func() time.Time) inference.Provider {
	if now == nil {
		now = time.Now
	}
	var endpoints []inference.Endpoint
	for _, c := range calls {
		method := c.method
		if method == "" {
			method = http.MethodPost
		}
		prose := fmt.Sprintf(callProse, method, Base, c.path, c.prose)
		if c.part != "" {
			prose += " The call takes the query " + c.part + "=ID and no other query."
		}
		endpoints = append(endpoints, inference.Endpoint{Name: c.name, Description: prose, Path: Base + c.path, Method: c.method, Part: c.part})
	}
	endpoints = append(endpoints, inference.Endpoint{Name: AuthToken, Description: authTokenProse, Path: Base + "auth/token", Local: func() []byte { return ownJWT(now()) }})
	return inference.Provider{
		Origin:      Origin,
		Protocol:    Protocol,
		Description: serviceProse,
		Endpoints:   endpoints,
		// The provider documents no header that names a call.
		RequestID:   "X-Request-Id",
		HeadTimeout: headTimeout,
		Stillness:   stillness,
		Exchange:    (&exchanger{now: now}).exchange,
		Stale:       stale,
		WriteError:  writeError,
	}
}

// ownLife is the life of the JWT that the service gives a task.
const ownLife = time.Hour

// ownJWT returns the body of the answer of AuthToken: a JWT of alg none, with
// a signature that verifies nowhere.
func ownJWT(now time.Time) []byte {
	enc := base64.RawURLEncoding.EncodeToString
	payload, _ := json.Marshal(map[string]any{"sub": "sealab", "iat": now.Unix(), "exp": now.Add(ownLife).Unix()})
	jwt := enc([]byte(`{"alg":"none","typ":"JWT"}`)) + "." + enc(payload) + "." + enc([]byte("sealab"))
	body, _ := json.Marshal(map[string]string{"jwt": jwt})
	return body
}

// minRemaining is the time left at which the SDK renews its JWT, and so the
// service renews its own.
const minRemaining = 60 * time.Second

// fetchTimeout bounds a request for a JWT. The exchanger holds its lock while
// it waits, so every call of the service waits with it: the bound is far below
// the time of an answer.
const fetchTimeout = 30 * time.Second

// exchanger holds the service's JWT of the provider, in memory.
type exchanger struct {
	now func() time.Time
	// timeout bounds a request for a JWT; zero is fetchTimeout.
	timeout time.Duration

	mu       sync.Mutex
	key      string
	jwt      string
	iat, exp time.Time
}

// fresh reports whether the JWT in hand serves for key: it is for the same key
// and it is below half of its life, with more than minRemaining left.
func (x *exchanger) fresh(key string) bool {
	if x.jwt == "" || x.key != key {
		return false
	}
	now := x.now()
	return now.Before(x.iat.Add(x.exp.Sub(x.iat)/2)) && x.exp.Sub(now) > minRemaining
}

// exchange sets the JWT for key in header. It gets a new JWT when it holds none
// that is fresh, and when rejected carries the JWT in hand, which the provider
// has refused.
//
// ClientConfig gets the key itself, as the SDK sends it: the SDK calls
// client/config before it asks for a JWT, and the provider answers a JWT there
// with 401.
func (x *exchanger) exchange(ctx context.Context, do inference.Do, endpoint string, header http.Header, key []byte, rejected http.Header) *inference.Refusal {
	if endpoint == ClientConfig {
		header.Set(apiKey, string(key))
		return nil
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if rejected != nil && rejected.Get(apiKey) == x.jwt {
		x.jwt = ""
	}
	if !x.fresh(string(key)) {
		if refused := x.fetch(ctx, do, string(key)); refused != nil {
			return refused
		}
	}
	header.Set(apiKey, x.jwt)
	return nil
}

// fetch gets a JWT from the provider's auth/token with key.
func (x *exchanger) fetch(ctx context.Context, do inference.Do, key string) *inference.Refusal {
	timeout := x.timeout
	if timeout == 0 {
		timeout = fetchTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://provider"+Base+"auth/token", bytes.NewReader([]byte("{}")))
	if err != nil {
		return &inference.Refusal{Record: "the request for a JWT cannot be made", Message: "the inference service cannot ask the provider for a token", Status: http.StatusInternalServerError}
	}
	req.Header = http.Header{"Content-Type": {"application/json"}, apiKey: {key}}
	reply, err := do(req)
	if err != nil {
		return &inference.Refusal{Record: "the provider cannot be reached for a JWT: " + err.Error(), Message: "the inference service cannot reach the provider", Status: http.StatusBadGateway}
	}
	if reply.Status < 200 || reply.Status >= 300 {
		if reply.Status < 400 {
			return &inference.Refusal{Record: fmt.Sprintf("the provider answered %d to the request for a JWT", reply.Status), Message: "the provider answered the request for a token in a way that the inference service does not pass", Status: http.StatusBadGateway}
		}
		// The key is no part of the provider's answer to a refused key, and the
		// service passes only the headers that no credential rule matches.
		h := http.Header{}
		for _, name := range []string{"Content-Type", "Retry-After", "Www-Authenticate"} {
			if v := reply.Header.Values(name); len(v) > 0 {
				h[name] = v
			}
		}
		return &inference.Refusal{Record: fmt.Sprintf("the provider answered %d to the request for a JWT", reply.Status), Answer: &inference.Reply{Status: reply.Status, Header: h, Body: reply.Body}}
	}
	var got struct {
		JWT string `json:"jwt"`
	}
	iat, exp, ok := time.Time{}, time.Time{}, false
	if json.Unmarshal(reply.Body, &got) == nil {
		iat, exp, ok = lifeOf(got.JWT)
	}
	if !ok || !exp.After(iat) {
		return &inference.Refusal{Record: "the provider's answer to the request for a JWT holds no JWT with an iat and an exp", Message: "the inference service cannot read the token of the provider", Status: http.StatusBadGateway}
	}
	x.key, x.jwt, x.iat, x.exp = key, got.JWT, iat, exp
	return nil
}

// lifeOf reads iat and exp from the payload of jwt, as the SDK reads them.
func lifeOf(jwt string) (iat, exp time.Time, ok bool) {
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		return iat, exp, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return iat, exp, false
	}
	var p struct {
		Iat, Exp *float64
	}
	if json.Unmarshal(raw, &p) != nil || p.Iat == nil || p.Exp == nil {
		return iat, exp, false
	}
	return time.Unix(int64(*p.Iat), 0), time.Unix(int64(*p.Exp), 0), true
}

// stale reports the answer by which the SDK learns that its JWT is no good: 401
// with error="invalid_token" in WWW-Authenticate.
func stale(status int, h http.Header) bool {
	if status != http.StatusUnauthorized {
		return false
	}
	for _, v := range h.Values("Www-Authenticate") {
		if strings.Contains(v, `error="invalid_token"`) {
			return true
		}
	}
	return false
}

// writeError answers with f as {"detail":"..."}. The provider's documents give
// no error form of its own; this one is the form of the other providers of a
// service that have no better.
func writeError(w http.ResponseWriter, f inference.Failure) int64 {
	body, _ := json.Marshal(map[string]string{"detail": f.Message})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(f.Status)
	n, _ := w.Write(append(body, '\n'))
	return int64(n)
}
