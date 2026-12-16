package label

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
)

// This file is the test client of Bluesky's side. It shares no code with the
// encoder and the signer of the package: it decodes CBOR into plain Go
// values, encodes them again by its own rules, and checks the signature
// against the public key that it reads from the multibase text.

// cborReader reads CBOR values one after the other.
type cborReader struct{ b []byte }

func (r *cborReader) take(n int) []byte {
	if len(r.b) < n {
		panic(errors.New("cbor: the data ends inside a value"))
	}
	p := r.b[:n]
	r.b = r.b[n:]
	return p
}

// value reads one value: a uint64, an int64 for a negative integer, a string,
// a []byte, a bool, a []any, or an *orderedMap.
func (r *cborReader) value() any {
	head := r.take(1)[0]
	if head == 0xf5 {
		return true
	}
	major, info := head>>5, head&31
	var n uint64
	switch {
	case info < 24:
		n = uint64(info)
	case info >= 24 && info <= 27:
		size := 1 << (info - 24)
		for _, c := range r.take(size) {
			n = n<<8 | uint64(c)
		}
		if size > 1 && n < 1<<(4*size) {
			panic(fmt.Errorf("cbor: %d is not in the shortest form", n))
		}
	default:
		panic(fmt.Errorf("cbor: the byte %#x is not in the small part that a label uses", head))
	}
	switch major {
	case 0:
		return n
	case 1:
		return -1 - int64(n)
	case 2:
		return slices.Clone(r.take(int(n)))
	case 3:
		return string(r.take(int(n)))
	case 4:
		out := []any{}
		for i := uint64(0); i < n; i++ {
			out = append(out, r.value())
		}
		return out
	case 5:
		m := &orderedMap{}
		for i := uint64(0); i < n; i++ {
			k, ok := r.value().(string)
			if !ok {
				panic(errors.New("cbor: a key is not text"))
			}
			m.keys = append(m.keys, k)
			m.vals = append(m.vals, r.value())
		}
		return m
	}
	panic(fmt.Errorf("cbor: the major type %d", major))
}

// orderedMap keeps the order of the keys as they stood on the wire.
type orderedMap struct {
	keys []string
	vals []any
}

func (m *orderedMap) get(k string) (any, bool) {
	i := slices.Index(m.keys, k)
	if i < 0 {
		return nil, false
	}
	return m.vals[i], true
}

// decode reads n values from b, and fails when anything is left.
func decode(t testing.TB, b []byte, n int) (out []any) {
	t.Helper()
	defer func() {
		if p := recover(); p != nil {
			t.Fatalf("%v in %x", p, b)
		}
	}()
	r := &cborReader{b}
	for i := 0; i < n; i++ {
		out = append(out, r.value())
	}
	if len(r.b) != 0 {
		t.Fatalf("%d bytes are left after %d values in %x", len(r.b), n, b)
	}
	return out
}

// encode writes a value in the canonical form, by its own rules.
func encode(v any) []byte {
	head := func(major byte, n uint64) []byte {
		switch {
		case n < 24:
			return []byte{major<<5 | byte(n)}
		case n < 256:
			return []byte{major<<5 | 24, byte(n)}
		case n < 65536:
			return []byte{major<<5 | 25, byte(n >> 8), byte(n)}
		}
		return append([]byte{major<<5 | 26}, byte(n>>24), byte(n>>16), byte(n>>8), byte(n))
	}
	switch v := v.(type) {
	case uint64:
		return head(0, v)
	case int64:
		return head(1, uint64(-1-v))
	case string:
		return append(head(3, uint64(len(v))), v...)
	case []byte:
		return append(head(2, uint64(len(v))), v...)
	case bool:
		return []byte{0xf5}
	case []any:
		out := head(4, uint64(len(v)))
		for _, e := range v {
			out = append(out, encode(e)...)
		}
		return out
	case *orderedMap:
		idx := make([]int, len(v.keys))
		for i := range idx {
			idx[i] = i
		}
		slices.SortFunc(idx, func(a, b int) int {
			ka, kb := v.keys[a], v.keys[b]
			if len(ka) != len(kb) {
				return len(ka) - len(kb)
			}
			return strings.Compare(ka, kb)
		})
		out := head(5, uint64(len(v.keys)))
		for _, i := range idx {
			out = append(append(out, encode(v.keys[i])...), encode(v.vals[i])...)
		}
		return out
	}
	panic(fmt.Sprintf("encode: %T", v))
}

// publicKey reads the key of a DID document's #atproto_label entry.
func publicKey(t testing.TB, multibase string) *secp256k1.PublicKey {
	t.Helper()
	if multibase[0] != 'z' {
		t.Fatalf("the key %q is not multibase base58btc", multibase)
	}
	raw := decodeBase58(t, multibase[1:])
	if len(raw) != 35 || raw[0] != 0xe7 || raw[1] != 0x01 {
		t.Fatalf("the key holds %x, want 0xe7 0x01 and 33 bytes", raw)
	}
	k, err := secp256k1.ParsePubKey(raw[2:])
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// checkSig checks the label that a stream or a query gave, as CBOR
// decoded to a map, against the key. It returns the members of the label as
// text for the test to compare.
func checkSig(t testing.TB, m *orderedMap, pub *secp256k1.PublicKey) {
	t.Helper()
	sig, ok := m.get("sig")
	if !ok {
		t.Fatalf("the label %v has no sig", m.keys)
	}
	raw, ok := sig.([]byte)
	if !ok || len(raw) != 64 {
		t.Fatalf("sig is %T of %d bytes, want 64 bytes", sig, len(raw))
	}
	bare := &orderedMap{}
	for i, k := range m.keys {
		if k != "sig" {
			bare.keys = append(bare.keys, k)
			bare.vals = append(bare.vals, m.vals[i])
		}
	}
	if !bytes.Equal(encode(m), encodeWithSig(bare, raw)) {
		t.Errorf("the label is not in the canonical form: %x", encode(m))
	}
	var r, s secp256k1.ModNScalar
	if r.SetByteSlice(raw[:32]) || s.SetByteSlice(raw[32:]) || s.IsOverHalfOrder() {
		t.Errorf("r or s is out of range, or s is high")
	}
	sum := sha256.Sum256(encode(bare))
	if !ecdsa.NewSignature(&r, &s).Verify(sum[:], pub) {
		t.Errorf("the signature of %v does not verify", bare.vals)
	}
}

func encodeWithSig(bare *orderedMap, sig []byte) []byte {
	m := &orderedMap{keys: append(slices.Clone(bare.keys), "sig"), vals: append(slices.Clone(bare.vals), sig)}
	return encode(m)
}

// seen is one label as a client sees it.
type seen struct {
	URI, Val, CTS string
	Neg           bool
}

func labelOf(t testing.TB, v any) (seen, *orderedMap) {
	t.Helper()
	m, ok := v.(*orderedMap)
	if !ok {
		t.Fatalf("a label is %T", v)
	}
	str := func(k string) string {
		v, _ := m.get(k)
		s, _ := v.(string)
		return s
	}
	neg, _ := m.get("neg")
	if ver, _ := m.get("ver"); ver != uint64(1) {
		t.Errorf("ver is %v", ver)
	}
	return seen{str("uri"), str("val"), str("cts"), neg == true}, m
}

// frame is one message of the stream as the client reads it.
type frame struct {
	Op     int64
	T      string
	Seq    uint64
	Labels []seen
	Error  string
	Msg    string
}

// readFrame decodes one binary message and checks each label in it.
func readFrame(t testing.TB, msg []byte, pub *secp256k1.PublicKey) frame {
	t.Helper()
	vs := decode(t, msg, 2)
	head, ok1 := vs[0].(*orderedMap)
	body, ok2 := vs[1].(*orderedMap)
	if !ok1 || !ok2 {
		t.Fatalf("a frame is two maps, and this one is %T and %T", vs[0], vs[1])
	}
	var f frame
	switch op, _ := head.get("op"); op {
	case uint64(1):
		f.Op = 1
		tt, _ := head.get("t")
		f.T, _ = tt.(string)
		seq, _ := body.get("seq")
		f.Seq, _ = seq.(uint64)
		list, _ := body.get("labels")
		for _, e := range list.([]any) {
			s, m := labelOf(t, e)
			checkSig(t, m, pub)
			f.Labels = append(f.Labels, s)
		}
	case int64(-1):
		f.Op = -1
		e, _ := body.get("error")
		f.Error, _ = e.(string)
		m, _ := body.get("message")
		f.Msg, _ = m.(string)
	default:
		t.Fatalf("op is %v", op)
	}
	return f
}

// jsonBytes reads {"$bytes": BASE64} with no padding.
func jsonBytes(t testing.TB, v any) []byte {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok || len(m) != 1 {
		t.Fatalf("a byte string is {\"$bytes\": …}, and this is %v", v)
	}
	s, _ := m["$bytes"].(string)
	b, err := base64.RawStdEncoding.DecodeString(s)
	if err != nil {
		t.Fatalf("$bytes %q: %v", s, err)
	}
	return b
}

func secp256k1PrivateKey(t testing.TB, n byte) *secp256k1.PrivateKey {
	t.Helper()
	b := make([]byte, 32)
	b[31] = n
	return secp256k1.PrivKeyFromBytes(b)
}
