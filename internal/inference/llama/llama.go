// Package llama is a llama.cpp server as a provider of the inference
// service: a pass-through to its POST /v1/messages on a unix socket. The
// service runs the server as its child (the flag --server), or passes calls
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

const serviceProse = "The inference service passes each call to POST /v1/messages of a llama.cpp server, on a unix socket. " +
	"The service runs that server as its child, or passes calls to a server that the host's operator runs. The host's operator chooses the model. " +
	"The service holds no key and has no network: it removes every credential that a call carries, and sets none. " +
	"The service writes one line for each call, with the caller's realm path, to a log that only the operator reads. " +
	"It reads the count of tokens from an answer of the server and states it in the trailer Sealab-Facts for the Linker. It keeps no budget."

const endpointProse = "Passes one call to POST /v1/messages of the server, with the query of this call. " +
	"The body and the answer are those of the Anthropic Messages API, which https://docs.anthropic.com/en/api/messages defines, and in no format of sealab's. " +
	"The body is one JSON object of any size, and passes as it arrives. " +
	"The answer is one JSON message, or, for a body with \"stream\": true, a stream of server-sent events that passes as the server sends it. " +
	"A client uses this endpoint through tooling that speaks that format, such as a harness behind a wrapper that maps its path to this one, and not by hand. " +
	"The server's status, its headers, its body and its error bodies pass. " +
	"The service removes the headers of one hop, Sealab-Realm and trailers, keeps the content length of an answer that is no 2xx and sends none for a 2xx, asks the server for no encoding, and drops informational answers. " +
	"It answers 502 for a status 101 and for every redirect. " +
	"A failure inside the service's relay has the Messages API's error format: 429 rate_limit_error, with retry-after: 1, when the service or the caller's realm has as many calls at once as its bound allows, " +
	"502 api_error when it cannot reach the server, or the server redirects, 504 api_error when an answer does not begin within 11 minutes, and 400 invalid_request_error when the body of the call breaks off. " +
	"A call that the service refuses before its relay, for its scope, its method or its path, gets sealab's own error form. " +
	"An answer that breaks off after its status ends without its end on the wire, and a client treats it as failed."

// Provider returns the llama.cpp server as the provider of a service. It is
// the Messages API of Anthropic with no rule of a credential. Its origin is
// an address that no call leaves the host for: the service dials the socket
// that Dial names, whatever address it asks for.
func Provider() inference.Provider {
	// KindKey cannot fail ParseKind.
	p, _ := anthropic.Provider(anthropic.KindKey)
	p.Origin = "http://localhost"
	p.Description = serviceProse
	p.Endpoints[0].Description = endpointProse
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
