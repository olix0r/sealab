// Package jev is TypeSafe's Jev, a model of judgments, as a provider of the
// inference service: the one call SystemOne at the provider's origin, and the
// bearer header of its key. Package inference holds the rest of the service,
// and the command sealab-svc-jev serves it.
package jev

import (
	"encoding/json"
	"net/http"
	"time"

	"tangled.org/olix0r.net/sealab/internal/inference"
)

// Origin is the provider's address.
const Origin = "https://api.typesafe.ai"

// EndpointName is the one endpoint of a service.
const EndpointName = "SystemOne"

// Protocol is the reference of the protocol that a service speaks to its
// clients: the provider's call at the version of its path, /v1/systemone.
const Protocol = "typesafe.ai/systemone/v1"

// path is the provider's path of the endpoint.
const path = "/v1/systemone"

// The bounds of time of an answer. The provider documents none, so they are
// those of the other providers, below the Linker's 15 minutes of stillness, as
// package inference requires.
const (
	headTimeout = 11 * time.Minute
	stillness   = 11 * time.Minute
)

const serviceProse = "The inference service passes each call to the SystemOne API of TypeSafe, a model provider, " +
	"with the key that this service holds. A call carries no credential: the service removes every credential that a call carries, and sets its own. " +
	"The service writes one line for each call, with the caller's realm path, to a log that only the operator reads. " +
	"It reads the count of tokens from an answer of the provider and states it in the trailer Sealab-Facts for the Linker. It keeps no budget."

const endpointProse = "Passes one call to the provider's POST /v1/systemone, with the query of this call. " +
	"The body and the answer are those of the SystemOne API, which https://docs.typesafe.ai defines, and in no format of sealab's. " +
	"The body is one JSON object, or a multipart body with the part request and one part for each image, and passes as it arrives. " +
	"The answer is one JSON object, with no stream. " +
	"The provider's status, its headers, such as retry-after, and its body pass, error bodies too. " +
	"The service removes the headers of one hop, trailers, each header of the call whose name starts with Sealab-, and Sealab-Realm of the answer, keeps the content length of an answer that is no 2xx and sends none for a 2xx, asks the provider for no encoding, and drops informational answers. " +
	"It answers 502 for a status 101 and for every redirect. " +
	"A failure inside the service's relay has the provider's form of an error, {\"detail\":\"...\"}: 429, with retry-after: 1, when the service or the caller's realm has as many calls at once as its bound allows, " +
	"500 when the service cannot read its key, 502 when it cannot reach the provider or the provider redirects, 504 when an answer does not begin within 11 minutes, and 400 when the body of the call breaks off. " +
	"A call that the service refuses before its relay, for its scope, its method or its path, gets sealab's own error form."

// Provider returns TypeSafe as the provider of a service.
func Provider() inference.Provider {
	return inference.Provider{
		Origin:      Origin,
		Protocol:    Protocol,
		Description: serviceProse,
		Endpoints:   []inference.Endpoint{{Name: EndpointName, Description: endpointProse, Path: path, Count: inference.CountMessages}},
		// The provider documents no header that names a call; a real answer
		// had this one.
		RequestID:   "X-Typesafe-Request-Id",
		HeadTimeout: headTimeout,
		Stillness:   stillness,
		SetCredential: func(h http.Header, key []byte) *inference.Refusal {
			h.Set("Authorization", "Bearer "+string(key))
			return nil
		},
		WriteError: writeError,
	}
}

// writeError answers with f in the provider's form of an error, which its
// documents give for 400 and 422: one object whose member detail holds the
// message.
func writeError(w http.ResponseWriter, f inference.Failure) int64 {
	var e struct {
		Detail string `json:"detail"`
	}
	e.Detail = f.Message
	body, _ := json.Marshal(e)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(f.Status)
	n, _ := w.Write(append(body, '\n'))
	return int64(n)
}
