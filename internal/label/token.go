package label

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"strings"
	"time"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	k256ecdsa "github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"

	"sealab/internal/bsky"
)

// This file reads the token of an appeal and the key that must have signed it.
// Each text in it comes from a stranger or from the directory, so a refusal
// holds no part of them. docs/reference/label.md, "Appeals", gives the checks.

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

// maxTokenAhead is how far ahead exp may be. A token that an account's server
// makes ends after a minute.
const maxTokenAhead = time.Hour

// The two values of alg, one for each curve of an account's key.
const (
	algK256 = "ES256K"
	algP256 = "ES256"
)

// token is a token whose claims fit the call. Its signature is not checked yet.
type token struct {
	iss, alg string
	// signed is what the signature covers, as it was sent.
	signed, sig []byte
}

// objectOf returns the members of b when it is one JSON object and nothing
// else, and nil otherwise. A map keeps the names exact: a struct would also
// take ISS for iss.
func objectOf(b []byte) map[string]any {
	var m map[string]any
	if json.Unmarshal(b, &m) != nil {
		return nil
	}
	return m
}

// readToken reads the token from the values of the header Authorization, and
// checks each claim for a call of method at the labeler did. It checks no
// signature, so its iss is only what the caller says.
func readToken(authorization []string, did, method string, now time.Time) (*token, *refusal) {
	if len(authorization) != 1 {
		return nil, badToken("AuthenticationRequired", "the call needs one header Authorization, with a service token of the account")
	}
	scheme, text, _ := strings.Cut(authorization[0], " ")
	if !strings.EqualFold(scheme, "Bearer") || text == "" {
		return nil, badToken("AuthenticationRequired", "the header Authorization must be Bearer and a service token of the account")
	}
	malformed := badToken("BadJwt", "the token is not a JWT of three parts in base64url, with a header and claims that are JSON objects")
	parts := strings.Split(text, ".")
	if len(parts) != 3 {
		return nil, malformed
	}
	var raw [3][]byte
	for i, p := range parts {
		var err error
		if raw[i], err = base64.RawURLEncoding.Strict().DecodeString(p); err != nil {
			return nil, malformed
		}
	}
	header, claims := objectOf(raw[0]), objectOf(raw[1])
	if header == nil || claims == nil {
		return nil, malformed
	}

	alg, _ := header["alg"].(string)
	if alg != algK256 && alg != algP256 {
		return nil, badToken("BadJwt", "the alg of the token must be ES256K or ES256")
	}
	// These are tokens of OAuth and of a session: they are for another use,
	// and the account's key may sign them too.
	if typ, present := header["typ"]; present {
		s, ok := typ.(string)
		switch strings.TrimPrefix(strings.ToLower(s), "application/") {
		case "at+jwt", "refresh+jwt", "dpop+jwt":
			ok = false
		}
		if !ok {
			return nil, badToken("BadJwtType", "the typ of the token is not that of a service token")
		}
	}

	iss, _ := claims["iss"].(string)
	if strings.HasPrefix(iss, "did:web:") {
		return nil, badToken("BadJwtIss", "this labeler takes no appeal of a did:web account: the iss must be a did:plc")
	}
	if !strings.HasPrefix(iss, "did:plc:") || !bsky.ValidDID(iss) {
		return nil, badToken("BadJwtIss", "the iss of the token must be the did:plc of the account, with no fragment")
	}
	if aud, _ := claims["aud"].(string); aud != did && aud != did+"#atproto_labeler" {
		return nil, badToken("BadJwtAudience", "the aud of the token must be the DID of this labeler")
	}
	if lxm, _ := claims["lxm"].(string); lxm != method {
		return nil, badToken("BadJwtLexiconMethod", "the lxm of the token must be the method of the call")
	}
	exp, ok := claims["exp"].(float64)
	seconds := float64(now.UnixMilli()) / 1000
	switch {
	case !ok:
		return nil, badToken("BadJwt", "the exp of the token must be a number")
	case exp < seconds:
		return nil, badToken("JwtExpired", "the token is expired")
	case exp > seconds+maxTokenAhead.Seconds():
		return nil, badToken("BadJwt", "the exp of the token is more than an hour ahead")
	}
	return &token{iss: iss, alg: alg, signed: []byte(parts[0] + "." + parts[1]), sig: raw[2]}, nil
}

// signingKey is the public key of an account, on one of the two curves.
type signingKey struct {
	k256 *secp256k1.PublicKey
	p256 *ecdsa.PublicKey
}

// verify reports whether sig is the 64 bytes of r and s of a signature of the
// key over the SHA-256 of msg. The alg must be that of the key's curve. A high
// s is valid, as the reference server takes it in a token.
func (k signingKey) verify(alg string, msg, sig []byte) bool {
	if len(sig) != 64 {
		return false
	}
	sum := sha256.Sum256(msg)
	switch {
	case alg == algK256 && k.k256 != nil:
		var r, s secp256k1.ModNScalar
		if r.SetByteSlice(sig[:32]) || s.SetByteSlice(sig[32:]) {
			return false
		}
		return k256ecdsa.NewSignature(&r, &s).Verify(sum[:], k.k256)
	case alg == algP256 && k.p256 != nil:
		return ecdsa.Verify(k.p256, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:]))
	}
	return false
}

// multikeyDigits is the length in base58 of each Multikey of the two curves:
// the two bytes of its multicodec and the 33 bytes of a compressed point. The
// first byte is 0x80 or more, so no such text is shorter. The check keeps a
// long text from a slow conversion, and refuses a digit for a zero in front.
const multikeyDigits = 48

// parseMultikey reads the publicKeyMultibase of a Multikey.
func parseMultikey(s string) (signingKey, error) {
	digits, ok := strings.CutPrefix(s, "z")
	if !ok || len(digits) != multikeyDigits {
		return signingKey{}, errors.New("the key is not 48 digits in base58btc")
	}
	n, d := new(big.Int), new(big.Int)
	for i := range len(digits) {
		v := strings.IndexByte(base58, digits[i])
		if v < 0 {
			return signingKey{}, errors.New("the key has a character that base58btc lacks")
		}
		n.Add(n.Mul(n, big.NewInt(58)), d.SetInt64(int64(v)))
	}
	raw := n.Bytes()
	if len(raw) != 2+33 {
		return signingKey{}, errors.New("the key does not hold 35 bytes")
	}
	point := raw[2:]
	switch [2]byte(raw) {
	case [2]byte{0xe7, 0x01}:
		pub, err := secp256k1.ParsePubKey(point)
		if err != nil {
			return signingKey{}, errors.New("the key is no point of secp256k1")
		}
		return signingKey{k256: pub}, nil
	case [2]byte{0x80, 0x24}:
		x, y := elliptic.UnmarshalCompressed(elliptic.P256(), point)
		if x == nil {
			return signingKey{}, errors.New("the key is no point of P-256")
		}
		return signingKey{p256: &ecdsa.PublicKey{Curve: elliptic.P256(), X: x, Y: y}}, nil
	}
	return signingKey{}, errors.New("the key is of another kind")
}

// signingKeyOf returns the key that signs for the account did, from its DID
// document: the entry #atproto. The entry #atproto_label signs labels alone.
func signingKeyOf(doc []byte, did string) (signingKey, *refusal) {
	m := objectOf(doc)
	if id, _ := m["id"].(string); id != did {
		return signingKey{}, badDirectory
	}
	methods, _ := m["verificationMethod"].([]any)
	for _, e := range methods {
		entry, _ := e.(map[string]any)
		if id, _ := entry["id"].(string); id != "#atproto" && id != did+"#atproto" {
			continue
		}
		// The first entry of the name decides, as in the reference server.
		typ, _ := entry["type"].(string)
		text, _ := entry["publicKeyMultibase"].(string)
		if key, err := parseMultikey(text); err == nil && typ == "Multikey" {
			return key, nil
		}
		break
	}
	return signingKey{}, badToken("BadJwtSignature", "the DID document of the account has no signing key that this labeler reads")
}

// badDirectory is the refusal when the directory gives no DID document of the
// account.
var badDirectory = &refusal{http.StatusBadGateway, "UpstreamFailure", "the directory of accounts gave no document of the account: try again later"}
