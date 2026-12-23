package label

import (
	"net/http"
	"strings"
	"time"

	"tangled.org/olix0r.net/sealab/internal/servicetoken"
)

// This file reads the token of an appeal from its header. Package servicetoken
// checks it. docs/reference/label.md, "Appeals", gives the checks.

// refusal is why an appeal is refused: the status, and the name and the
// message of the error of XRPC. Each is a constant of the program, so the name
// can stand in the log.
type refusal struct {
	status        int
	name, message string
}

func badToken(name, message string) *refusal {
	return &refusal{http.StatusUnauthorized, name, message}
}

// readToken reads the token from the values of the header Authorization, and
// checks each claim for a call of method at the labeler did. It checks no
// signature.
func readToken(authorization []string, did, method string, now time.Time) (*servicetoken.Token, *refusal) {
	if len(authorization) != 1 {
		return nil, badToken("AuthenticationRequired", "the call needs one header Authorization, with a service token of the account")
	}
	scheme, text, _ := strings.Cut(authorization[0], " ")
	if !strings.EqualFold(scheme, "Bearer") || text == "" {
		return nil, badToken("AuthenticationRequired", "the header Authorization must be Bearer and a service token of the account")
	}
	tok, bad := servicetoken.Read(text, servicetoken.Want{
		Aud: did, Fragment: "atproto_labeler", Method: method, Now: now,
		WebMessage: "this labeler takes no appeal of a did:web account: the iss must be a did:plc",
		AudMessage: "the aud of the token must be the DID of this labeler",
	})
	if bad != nil {
		return nil, badToken(bad.Name, bad.Message)
	}
	return tok, nil
}
