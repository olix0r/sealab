// Package label is the label service of a Bluesky labeler: it holds the
// signing key, signs each label, keeps the log of labels in SQLite, and serves
// the labels to Bluesky on a second socket. docs/reference/label.md, "The
// label service", says what it does.
package label

import (
	"bytes"
	"crypto/sha256"
	"math/big"
	"slices"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"

	"tangled.org/olix0r.net/sealab/internal/servicetoken"
)

// Label is one label as Bluesky has it: the members of com.atproto.label.defs
// that the service sets. A removal is a label with Neg true.
type Label struct {
	Src, URI, Val, CTS string
	Neg                bool
	Sig                []byte
}

// The small part of CBOR that a label and a frame need: maps with text keys,
// text, integers, true, byte strings and lists, each in the shortest form.
// The standard is RFC 8949, and DAG-CBOR adds that a map's keys stand by
// length and then by bytes.
const (
	majorUint  = 0
	majorNeg   = 1
	majorBytes = 2
	majorText  = 3
	majorList  = 4
	majorMap   = 5
	cborTrue   = 0xf5
)

func appendHead(b []byte, major byte, n uint64) []byte {
	m := major << 5
	switch {
	case n < 24:
		return append(b, m|byte(n))
	case n < 1<<8:
		return append(b, m|24, byte(n))
	case n < 1<<16:
		return append(b, m|25, byte(n>>8), byte(n))
	case n < 1<<32:
		return append(b, m|26, byte(n>>24), byte(n>>16), byte(n>>8), byte(n))
	}
	return append(b, m|27, byte(n>>56), byte(n>>48), byte(n>>40), byte(n>>32), byte(n>>24), byte(n>>16), byte(n>>8), byte(n))
}

func appendUint(b []byte, n uint64) []byte { return appendHead(b, majorUint, n) }

func appendInt(b []byte, n int64) []byte {
	if n >= 0 {
		return appendHead(b, majorUint, uint64(n))
	}
	return appendHead(b, majorNeg, uint64(-1-n))
}

func appendText(b []byte, s string) []byte {
	return append(appendHead(b, majorText, uint64(len(s))), s...)
}

func appendBytes(b, v []byte) []byte {
	return append(appendHead(b, majorBytes, uint64(len(v))), v...)
}

// field is one pair of a map: a key, and a value that is already encoded.
type field struct {
	key string
	val []byte
}

// appendMap appends a map with its keys by length and then by bytes.
func appendMap(b []byte, fields ...field) []byte {
	slices.SortFunc(fields, func(x, y field) int {
		if len(x.key) != len(y.key) {
			return len(x.key) - len(y.key)
		}
		return bytes.Compare([]byte(x.key), []byte(y.key))
	})
	b = appendHead(b, majorMap, uint64(len(fields)))
	for _, f := range fields {
		b = append(appendText(b, f.key), f.val...)
	}
	return b
}

// cbor returns the label as DAG-CBOR, with sig when withSig is true.
func (l Label) cbor(withSig bool) []byte {
	f := []field{
		{"ver", appendUint(nil, 1)},
		{"src", appendText(nil, l.Src)},
		{"uri", appendText(nil, l.URI)},
		{"val", appendText(nil, l.Val)},
		{"cts", appendText(nil, l.CTS)},
	}
	if l.Neg {
		f = append(f, field{"neg", []byte{cborTrue}})
	}
	if withSig {
		f = append(f, field{"sig", appendBytes(nil, l.Sig)})
	}
	return appendMap(nil, f...)
}

// sign sets Sig to the 64 bytes of r and s of an ECDSA signature on
// secp256k1, over the SHA-256 of the label's DAG-CBOR without sig. The
// signature is deterministic (RFC 6979) and its s is low.
func (l *Label) sign(key *secp256k1.PrivateKey) {
	sum := sha256.Sum256(l.cbor(false))
	sig := ecdsa.Sign(key, sum[:])
	r, s := sig.R(), sig.S()
	rb, sb := r.Bytes(), s.Bytes()
	l.Sig = append(rb[:], sb[:]...)
}

// labelsFrame is one message of subscribeLabels: the header and the body,
// two CBOR values one after the other.
func labelsFrame(seq int64, labels []Label) []byte {
	b := appendMap(nil, field{"op", appendInt(nil, 1)}, field{"t", appendText(nil, "#labels")})
	list := appendHead(nil, majorList, uint64(len(labels)))
	for _, l := range labels {
		list = append(list, l.cbor(true)...)
	}
	return appendMap(b, field{"seq", appendInt(nil, seq)}, field{"labels", list})
}

// errorFrame is the one message that ends a stream with an error.
func errorFrame(name, message string) []byte {
	b := appendMap(nil, field{"op", appendInt(nil, -1)})
	return appendMap(b, field{"error", appendText(nil, name)}, field{"message", appendText(nil, message)})
}

// base58 is the alphabet of base58btc.
const base58 = servicetoken.Base58

// publicKeyMultibase gives the key as an #atproto_label entry of a DID
// document has it: multibase base58btc, "z", over the multicodec of a
// compressed secp256k1 key, 0xe7 0x01, and the 33 bytes of the key.
func publicKeyMultibase(pub *secp256k1.PublicKey) string {
	raw := append([]byte{0xe7, 0x01}, pub.SerializeCompressed()...)
	n := new(big.Int).SetBytes(raw)
	var digits []byte
	for m, r := big.NewInt(58), new(big.Int); n.Sign() > 0; {
		n.DivMod(n, m, r)
		digits = append(digits, base58[r.Int64()])
	}
	for _, c := range raw {
		if c != 0 {
			break
		}
		digits = append(digits, base58[0])
	}
	slices.Reverse(digits)
	return "z" + string(digits)
}
