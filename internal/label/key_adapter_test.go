package label

import (
	"crypto/ecdsa"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"

	"tangled.org/olix0r.net/sealab/internal/servicetoken"
)

// The tests of the keys and of their signatures name a key of this package.
// These are the names, over the code of package servicetoken.
type signingKey struct {
	k256 *secp256k1.PublicKey
	p256 *ecdsa.PublicKey
}

func (k signingKey) verify(alg string, msg, sig []byte) bool {
	return servicetoken.Key{K256: k.k256, P256: k.p256}.Verify(alg, msg, sig)
}

func parseMultikey(s string) (signingKey, error) {
	k, err := servicetoken.ParseKey(s)
	return signingKey{k.K256, k.P256}, err
}
