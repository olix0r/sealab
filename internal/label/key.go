package label

import (
	"encoding/hex"
	"errors"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"

	"tangled.org/olix0r.net/sealab/internal/inference"
)

// ReadKey reads the signing key from the file at path: 64 hexadecimal digits,
// which are 32 bytes, below the order of the curve and not zero. The file
// follows the rules of the other key files (see inference.ReadKey). No error
// names the path or the content.
func ReadKey(path string) (*secp256k1.PrivateKey, error) {
	text, err := inference.ReadKey(path)
	if err != nil {
		return nil, err
	}
	raw, err := hex.DecodeString(string(text))
	if err != nil || len(raw) != 32 {
		return nil, errors.New("the key file does not hold 64 hexadecimal digits")
	}
	var k secp256k1.ModNScalar
	if k.SetByteSlice(raw) || k.IsZero() {
		return nil, errors.New("the key is zero or not below the order of the curve")
	}
	return secp256k1.NewPrivateKey(&k), nil
}
