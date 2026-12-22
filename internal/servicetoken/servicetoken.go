// Package servicetoken checks the inter-service JWT of atproto, which the
// server of an account signs with the key of the account. The label service
// takes it for an appeal, and the endpoint Caller of the Bluesky service for a
// program. docs/reference/label.md, "The checks", gives the checks.
//
// Each text of a token comes from a stranger, and each key from the document of
// an account, so no error holds a part of them.
package servicetoken

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"regexp"
	"strings"
	"time"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	k256ecdsa "github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
)

// PLC is the form of a did:plc after "did:".
const PLC = `plc:[a-z2-7]{24}`

var plcRE = regexp.MustCompile(`^did:` + PLC + `$`)

// maxAhead is how far ahead exp may be. A token that an account's server makes
// ends after a minute.
const maxAhead = time.Hour

// The two values of alg, one for each curve of an account's key.
const (
	algK256 = "ES256K"
	algP256 = "ES256"
)

// Error is the check that a token fails. Name is the name of the error in
// XRPC, and both members are constants of the program or of the caller.
type Error struct{ Name, Message string }

func (e *Error) Error() string { return e.Name + ": " + e.Message }

func failed(name, message string) *Error { return &Error{name, message} }

// Want is what a token must say to fit a call.
type Want struct {
	// Aud is the DID that the token is for. Its aud is this DID, alone or with
	// a fragment: the one that Fragment names, or any when Fragment is "".
	Aud, Fragment string
	// Method is the lxm of the token.
	Method string
	Now    time.Time
	// WebMessage and AudMessage are the messages of a did:web iss and of
	// another aud, which name the one that checks.
	WebMessage, AudMessage string
}

// Object returns the members of b when it is one JSON object and nothing else,
// and nil otherwise. A map keeps the names exact: a struct would also take ISS
// for iss.
func Object(b []byte) map[string]any {
	var m map[string]any
	if json.Unmarshal(b, &m) != nil {
		return nil
	}
	return m
}

// Token is a token whose claims fit the call. Its signature is not checked
// yet, so Issuer is only what the sender says until Verify returns nil.
type Token struct {
	Issuer, alg string
	// signed is what the signature covers, as it was sent.
	signed, sig []byte
}

// Read reads the token text and makes each check of it but that of the
// signature, which Verify makes.
func Read(text string, w Want) (*Token, *Error) {
	malformed := failed("BadJwt", "the token is not a JWT of three parts in base64url, with a header and claims that are JSON objects")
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
	header, claims := Object(raw[0]), Object(raw[1])
	if header == nil || claims == nil {
		return nil, malformed
	}

	alg, _ := header["alg"].(string)
	if alg != algK256 && alg != algP256 {
		return nil, failed("BadJwt", "the alg of the token must be ES256K or ES256")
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
			return nil, failed("BadJwtType", "the typ of the token is not that of a service token")
		}
	}

	iss, _ := claims["iss"].(string)
	if strings.HasPrefix(iss, "did:web:") {
		return nil, failed("BadJwtIss", w.WebMessage)
	}
	if !plcRE.MatchString(iss) {
		return nil, failed("BadJwtIss", "the iss of the token must be the did:plc of the account, with no fragment")
	}
	aud, _ := claims["aud"].(string)
	did, fragment, hasFragment := strings.Cut(aud, "#")
	if did != w.Aud || hasFragment && (fragment == "" || w.Fragment != "" && fragment != w.Fragment) {
		return nil, failed("BadJwtAudience", w.AudMessage)
	}
	if lxm, _ := claims["lxm"].(string); lxm != w.Method {
		return nil, failed("BadJwtLexiconMethod", "the lxm of the token must be the method of the call")
	}
	exp, ok := claims["exp"].(float64)
	seconds := float64(w.Now.UnixMilli()) / 1000
	switch {
	case !ok:
		return nil, failed("BadJwt", "the exp of the token must be a number")
	case exp < seconds:
		return nil, failed("JwtExpired", "the token is expired")
	case exp > seconds+maxAhead.Seconds():
		return nil, failed("BadJwt", "the exp of the token is more than an hour ahead")
	}

	return &Token{Issuer: iss, alg: alg, signed: []byte(parts[0] + "." + parts[1]), sig: raw[2]}, nil
}

// Verify checks that key made the signature of the token.
func (t *Token) Verify(key Key) *Error {
	if !key.Verify(t.alg, t.signed, t.sig) {
		return failed("BadJwtSignature", "the signature of the token is not one of the account's signing key")
	}
	return nil
}

// Key is the public key of an account, on one of the two curves.
type Key struct {
	K256 *secp256k1.PublicKey
	P256 *ecdsa.PublicKey
}

// Verify reports whether sig is the 64 bytes of r and s of a signature of the
// key over the SHA-256 of msg. The alg must be that of the key's curve. A high
// s is valid, as the reference server takes it in a token.
func (k Key) Verify(alg string, msg, sig []byte) bool {
	if len(sig) != 64 {
		return false
	}
	sum := sha256.Sum256(msg)
	switch {
	case alg == algK256 && k.K256 != nil:
		var r, s secp256k1.ModNScalar
		if r.SetByteSlice(sig[:32]) || s.SetByteSlice(sig[32:]) {
			return false
		}
		return k256ecdsa.NewSignature(&r, &s).Verify(sum[:], k.K256)
	case alg == algP256 && k.P256 != nil:
		return ecdsa.Verify(k.P256, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:]))
	}
	return false
}

// Base58 is the alphabet of base58btc.
const Base58 = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"

// multikeyDigits is the length in base58 of each Multikey of the two curves:
// the two bytes of its multicodec and the 33 bytes of a compressed point. The
// first byte is 0x80 or more, so no such text is shorter. The check keeps a
// long text from a slow conversion, and refuses a digit for a zero in front.
const multikeyDigits = 48

// ParseKey reads the publicKeyMultibase of a Multikey.
func ParseKey(s string) (Key, error) {
	digits, ok := strings.CutPrefix(s, "z")
	if !ok || len(digits) != multikeyDigits {
		return Key{}, errors.New("the key is not 48 digits in base58btc")
	}
	n, d := new(big.Int), new(big.Int)
	for i := range len(digits) {
		v := strings.IndexByte(Base58, digits[i])
		if v < 0 {
			return Key{}, errors.New("the key has a character that base58btc lacks")
		}
		n.Add(n.Mul(n, big.NewInt(58)), d.SetInt64(int64(v)))
	}
	raw := n.Bytes()
	if len(raw) != 2+33 {
		return Key{}, errors.New("the key does not hold 35 bytes")
	}
	point := raw[2:]
	switch [2]byte(raw) {
	case [2]byte{0xe7, 0x01}:
		pub, err := secp256k1.ParsePubKey(point)
		if err != nil {
			return Key{}, errors.New("the key is no point of secp256k1")
		}
		return Key{K256: pub}, nil
	case [2]byte{0x80, 0x24}:
		x, y := elliptic.UnmarshalCompressed(elliptic.P256(), point)
		if x == nil {
			return Key{}, errors.New("the key is no point of P-256")
		}
		return Key{P256: &ecdsa.PublicKey{Curve: elliptic.P256(), X: x, Y: y}}, nil
	}
	return Key{}, errors.New("the key is of another kind")
}
