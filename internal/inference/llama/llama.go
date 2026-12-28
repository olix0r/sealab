// Package llama is a llama.cpp server as a provider of the inference
// service: a pass-through to its POST /v1/messages and POST /v1/decide on a
// unix socket. The service runs the server as its child (the flag --server), or passes calls
// to a server that runs elsewhere on the host. The service holds no key and
// has no network.
// docs/reference/inference.md, "The llama service", says what it does.
// Package inference holds the rest of the service, and the command
// sealab-svc-llama serves it.
package llama

import (
	"context"
	"net"
	"time"

	"tangled.org/olix0r.net/sealab/internal/inference"
	"tangled.org/olix0r.net/sealab/internal/inference/anthropic"
)

// dialTimeout bounds the dial of the socket, as package inference bounds the
// dial of a provider.
const dialTimeout = 10 * time.Second

const serviceProse = "The inference service passes each call to a model server on a unix socket: Messages to its POST /v1/messages, and Decide to its POST /v1/decide. " +
	"The service runs that server as its child, or passes calls to a server that the host's operator runs. The host's operator chooses the model. " +
	"The service holds no key and has no network: it removes every credential that a call carries, and sets none. " +
	"The service writes one line for each call, with the caller's realm path, to a log that only the operator reads. " +
	"It reads the count of tokens from an answer of Messages. For a call that the Linker relays, it states the count in the trailer Sealab-Facts. " +
	"For a call on a connection with a first line, it states the count in a span that it sends to the telemetry service. It keeps no budget."

const endpointProse = "Passes one call to POST /v1/messages of the server, with the query of this call. " +
	"The body and the answer are those of the Anthropic Messages API, which https://docs.anthropic.com/en/api/messages defines, and in no format of sealab's. " +
	"The body is one JSON object of any size, and passes as it arrives. " +
	"The answer is one JSON message, or, for a body with \"stream\": true, a stream of server-sent events that passes as the server sends it. " +
	"A client uses this endpoint through tooling that speaks that format, such as a harness behind a wrapper that maps its path to this one, and not by hand. " +
	"The server's status, its headers, its body and its error bodies pass. " +
	"The service removes the headers of one hop, trailers, each header of the call whose name starts with Sealab-, and Sealab-Realm of the answer, keeps the content length of an answer that is no 2xx and sends none for a 2xx, asks the server for no encoding, and drops informational answers. " +
	"It answers 502 for a status 101 and for every redirect. " +
	"A failure inside the service's relay has the Messages API's error format: 429 rate_limit_error, with retry-after: 1, when the service or the caller's realm has as many calls at once as its bound allows, " +
	"502 api_error when it cannot reach the server, or the server redirects, 504 api_error when an answer does not begin within 11 minutes, and 400 invalid_request_error when the body of the call breaks off. " +
	"A call that the service refuses before its relay, for its scope, its method or its path, gets sealab's own error form. " +
	"An answer that breaks off after its status ends without its end on the wire, and a client treats it as failed."

// decideProse is all that a caller in a realm learns of Decide: the protocol that
// the service states is that of Messages, and says nothing of this call.
const decideProse = "Passes one call to POST /v1/decide of the server: questions about one text, answered with a probability for each option, and no token written. " +
	"The call has no query: a call with one gets 400 invalid_request_error from the service, and goes to no server. " +
	"The body is one JSON object: {\"text\": the text that the questions are about, bounded by the server's context, " +
	"\"head\": the name of a decision head that the server loaded at its start, " +
	"\"questions\": 1 to 64 objects {\"id\": a string, not empty and unique in the call, \"question\": a string, \"options\": 2 to 8 strings}}. " +
	"A question with its options and the server's markers holds at most 512 tokens. " +
	"A question can hold \"readout\", the name of one value that a head was fitted to. " +
	"The answer is one JSON object, never a stream: {\"answers\": {ID: {\"probs\": one number from 0 to 1 for each option, in the order of options, " +
	"\"selected\": the index of the largest, and \"score\", a number, for a question with a readout}}, " +
	"\"usage\": {\"text_tokens\", \"probes\": the number of questions answered, \"probe_tokens\"}}. " +
	"A question that the server refuses by itself, such as one with too few options or one that is too long, has {\"error\": {\"type\", \"message\"}} " +
	"in the place of its answer, and the status is still 200. " +
	"A call takes about 0.5 seconds for 1,000 tokens of text and about 0.12 to 0.4 seconds for each question, and the server answers the questions of all callers one after another. " +
	"The server's errors pass, in the Messages API's error format: 400 invalid_request_error for a body of a wrong shape, such as no text, no head, no question, more than 64, a repeated id or an unknown member; " +
	"404 not_found_error for a head that the server does not have; 404 with the message unknown route for a server that has no such route or no head, which a caller reads as \"this model has no decisions\"; " +
	"429 for a full queue, too many texts or no memory for this text; 5xx for a fault of the server. " +
	"The service relays the call as it relays Messages, with the same bounds on calls at once and on time, and its own errors are those of Messages and the 400 for a query. " +
	"It reads no count of tokens from the answer."

// Provider returns the llama.cpp server as the provider of a service. It is
// the Messages API of Anthropic with no rule of a credential, and the endpoint
// Decide. Its origin is
// an address that no call leaves the host for: the service dials the socket
// that Dial names, whatever address it asks for.
func Provider() inference.Provider {
	// KindKey cannot fail ParseKind.
	p, _ := anthropic.Provider(anthropic.KindKey)
	p.Origin = "http://localhost"
	p.Description = serviceProse
	p.Endpoints[0].Description = endpointProse
	// Decide has no Count, so no fact of tokens comes from its answer.
	p.Endpoints = append(p.Endpoints, inference.Endpoint{Name: "Decide", Description: decideProse, Path: "/v1/decide", Query: inference.NoQuery})
	p.SetCredential = nil
	return p
}

// Dial returns a Config.Dial that dials the unix socket at path and ignores
// its address.
func Dial(path string) func(ctx context.Context, address string) (net.Conn, error) {
	return func(ctx context.Context, _ string) (net.Conn, error) {
		d := net.Dialer{Timeout: dialTimeout}
		return d.DialContext(ctx, "unix", path)
	}
}
