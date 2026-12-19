package label

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	k256ecdsa "github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
)

// signer is the signing key of an account, as its server holds it. multikey is
// the public half as a DID document has it.
type signer struct {
	alg, multikey string
	sign          func(msg []byte) []byte
}

func newK256(t testing.TB) signer {
	t.Helper()
	key, err := secp256k1.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	return signer{"ES256K", multikeyOf(0xe7, 0x01, key.PubKey().SerializeCompressed()), func(msg []byte) []byte {
		sum := sha256.Sum256(msg)
		sig := k256ecdsa.Sign(key, sum[:])
		r, s := sig.R(), sig.S()
		rb, sb := r.Bytes(), s.Bytes()
		return append(rb[:], sb[:]...)
	}}
}

func newP256(t testing.TB) signer {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return signer{"ES256", multikeyOf(0x80, 0x24, elliptic.MarshalCompressed(elliptic.P256(), key.X, key.Y)), func(msg []byte) []byte {
		sum := sha256.Sum256(msg)
		r, s, err := ecdsa.Sign(rand.Reader, key, sum[:])
		if err != nil {
			panic(err)
		}
		sig := make([]byte, 64)
		r.FillBytes(sig[:32])
		s.FillBytes(sig[32:])
		return sig
	}}
}

// multikeyOf writes a key in the form of a Multikey, digit by digit.
func multikeyOf(p0, p1 byte, point []byte) string {
	const alphabet = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"
	num := append([]byte{p0, p1}, point...)
	var out string
	for len(num) > 0 {
		rem := 0
		var next []byte
		for _, b := range num {
			v := rem<<8 | int(b)
			rem = v % 58
			if q := byte(v / 58); q != 0 || len(next) > 0 {
				next = append(next, q)
			}
		}
		out = string(alphabet[rem]) + out
		num = next
	}
	return "z" + out
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func jsonText(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// tokenOf signs a token with a header and claims that the caller gives.
func (s signer) tokenOf(header, claims any) string {
	signed := b64([]byte(jsonText(header))) + "." + b64([]byte(jsonText(claims)))
	return signed + "." + b64(s.sign([]byte(signed)))
}

type obj = map[string]any

// with returns a copy of m with the members of change. A nil takes one away.
func with(m, change obj) obj {
	out := obj{}
	for k, v := range m {
		out[k] = v
	}
	for k, v := range change {
		if out[k] = v; v == nil {
			delete(out, k)
		}
	}
	return out
}

// The signatures of the fixtures of atproto, interop-test-files/crypto,
// signature-fixtures.json. The fixtures call a high s invalid, and a token may
// have one, as the reference server takes it.
func TestTheSignaturesOfTheFixturesOfAtprotoVerify(t *testing.T) {
	const p256, k256 = "zDnaembgSGUhZULN2Caob4HLJPaxBh92N7rtH21TErzqf8HQo", "zQ3shqwJEJyMBsBXCWyCBpUBMqxcon9oHB7mCvx4sSpMdLJwc"
	msg, _ := base64.RawStdEncoding.DecodeString("oWVoZWxsb2V3b3JsZA")
	for _, c := range []struct {
		name, alg, key, sig string
		want                bool
	}{
		{"P-256", "ES256", p256, "2vZNsG3UKvvO/CDlrdvyZRISOFylinBh0Jupc6KcWoJWExHptCfduPleDbG3rko3YZnn9Lw0IjpixVmexJDegg", true},
		{"P-256, high s", "ES256", p256, "2vZNsG3UKvvO/CDlrdvyZRISOFylinBh0Jupc6KcWoKp7O4VS9giSAah8k5IUbXIW00SuOrjfEqQ9HEkN9JGzw", true},
		{"secp256k1", "ES256K", k256, "5WpdIuEUUfVUYaozsi8G0B3cWO09cgZbIIwg1t2YKdUn/FEznOndsz/qgiYb89zwxYCbB71f7yQK5Lr7NasfoA", true},
		{"secp256k1, high s", "ES256K", k256, "5WpdIuEUUfVUYaozsi8G0B3cWO09cgZbIIwg1t2YKdXYA67MYxYiTMAVfdnkDCMN9S5B3vHosRe07aORmoshoQ", true},
		{"P-256, DER", "ES256", "zDnaeT6hL2RnTdUhAPLij1QBkhYZnmuKyM7puQLW1tkF4Zkt8", "MEQCIFxYelWJ9lNcAVt+jK0y/T+DC/X4ohFZ+m8f9SEItkY1AiACX7eXz5sgtaRrz/SdPR8kprnbHMQVde0T2R8yOTBweA", false},
		{"secp256k1, DER", "ES256K", "zQ3shnriYMXc8wvkbJqfNWh5GXn2bVAeqTC92YuNbek4npqGF", "MEUCIQCWumUqJqOCqInXF7AzhIRg2MhwRz2rWZcOEsOjPmNItgIgXJH7RnqfYY6M0eg33wU0sFYDlprwdOcpRn78Sz5ePgk", false},
		{"the key of the other curve", "ES256", k256, "5WpdIuEUUfVUYaozsi8G0B3cWO09cgZbIIwg1t2YKdUn/FEznOndsz/qgiYb89zwxYCbB71f7yQK5Lr7NasfoA", false},
	} {
		key, err := parseMultikey(c.key)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		sig, err := base64.RawStdEncoding.DecodeString(c.sig)
		if err != nil {
			t.Fatal(err)
		}
		if got := key.verify(c.alg, msg, sig); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
		if key.verify(c.alg, append([]byte("x"), msg...), sig) {
			t.Errorf("%s: the signature holds for another text", c.name)
		}
	}
}

func TestASignatureOutOfItsRangeDoesNotVerifyAndDoesNotPanic(t *testing.T) {
	msg := []byte("text")
	k256N := secp256k1.S256().N
	for _, s := range []signer{newK256(t), newP256(t)} {
		key, err := parseMultikey(s.multikey)
		if err != nil {
			t.Fatal(err)
		}
		good := s.sign(msg)
		if !key.verify(s.alg, msg, good) {
			t.Fatalf("%s: a good signature does not verify", s.alg)
		}
		n := k256N
		if s.alg == "ES256" {
			n = elliptic.P256().Params().N
		}
		order, zero, ones := n.FillBytes(make([]byte, 32)), make([]byte, 32), []byte(strings.Repeat("\xff", 32))
		for _, part := range [][]byte{order, zero, ones} {
			for _, sig := range [][]byte{append(append([]byte{}, part...), good[32:]...), append(append([]byte{}, good[:32]...), part...), append(append([]byte{}, part...), part...)} {
				if key.verify(s.alg, msg, sig) {
					t.Errorf("%s: %x verifies", s.alg, sig)
				}
			}
		}
		for _, n := range []int{0, 1, 32, 63, 65, 128} {
			if key.verify(s.alg, msg, append(append([]byte{}, good...), good...)[:n]) {
				t.Errorf("%s: a signature of %d bytes verifies", s.alg, n)
			}
		}
		for _, alg := range []string{"", "none", "HS256", "es256", "ES256k"} {
			if key.verify(alg, msg, good) {
				t.Errorf("the alg %q verifies", alg)
			}
		}
	}
	// A signature with s = 1, from a key made for it, and the same with
	// s = 1 + the order, which is 1 again when a reader reduces it.
	var k, r, e, one, d secp256k1.ModNScalar
	k.SetInt(7)
	var point secp256k1.JacobianPoint
	secp256k1.ScalarBaseMultNonConst(&k, &point)
	point.ToAffine()
	r.SetByteSlice(point.X.Bytes()[:])
	sum := sha256.Sum256(msg)
	e.SetByteSlice(sum[:])
	one.SetInt(1)
	d.Set(&r).InverseNonConst().Mul(e.Negate().Add(&k)) // d = (k*s - e) / r
	low := signingKey{k256: secp256k1.NewPrivateKey(&d).PubKey()}
	rb, sb := r.Bytes(), one.Bytes()
	if !low.verify("ES256K", msg, append(rb[:], sb[:]...)) {
		t.Fatal("the signature with s = 1 does not verify")
	}
	above := new(big.Int).Add(k256N, big.NewInt(1)).FillBytes(make([]byte, 32))
	if low.verify("ES256K", msg, append(rb[:], above...)) {
		t.Error("an s above the order verifies")
	}
	if (signingKey{}).verify("ES256K", msg, make([]byte, 64)) || (signingKey{}).verify("ES256", msg, make([]byte, 64)) {
		t.Error("no key verifies a signature")
	}
}

func TestAMultikeyThatIsNoCompressedPointOfTheTwoCurvesIsRefused(t *testing.T) {
	k := secp256k1PrivateKey(t, 7).PubKey()
	good := k.SerializeCompressed()
	change := func(i int, b byte) []byte {
		out := append([]byte{}, good...)
		out[i] = b
		return out
	}
	// x = 5 is on neither curve: no y has the square.
	off := append([]byte{2}, big.NewInt(5).FillBytes(make([]byte, 32))...)
	p256, err := parseMultikey(multikeyOf(0x80, 0x24, elliptic.MarshalCompressed(elliptic.P256(), elliptic.P256().Params().Gx, elliptic.P256().Params().Gy)))
	if err != nil || p256.p256 == nil || p256.k256 != nil {
		t.Errorf("the base point of P-256: %+v %v", p256, err)
	}
	if key, err := parseMultikey(multikeyOf(0xe7, 0x01, good)); err != nil || key.k256 == nil || key.p256 != nil {
		t.Errorf("a point of secp256k1: %+v %v", key, err)
	}
	full := multikeyOf(0xe7, 0x01, good)
	for name, text := range map[string]string{
		"nothing":                         "",
		"the prefix alone":                "z",
		"another base":                    "f" + full[1:],
		"a digit that base58 lacks":       "z0" + full[2:],
		"a byte that is no ASCII":         "z\xff" + full[2:],
		"a zero byte before it":           "z1" + full[1:],
		"long":                            "z" + strings.Repeat("2", 1<<20),
		"another codec":                   multikeyOf(0xed, 0x01, good),
		"the second byte of the codec":    multikeyOf(0xe7, 0x24, good),
		"the uncompressed form":           multikeyOf(0xe7, 0x01, k.SerializeUncompressed()),
		"32 bytes":                        multikeyOf(0xe7, 0x01, good[:32]),
		"34 bytes":                        multikeyOf(0xe7, 0x01, append(append([]byte{}, good...), 1)),
		"the form 4 in 33 bytes":          multikeyOf(0xe7, 0x01, change(0, 4)),
		"the form 0 in 33 bytes":          multikeyOf(0xe7, 0x01, change(0, 0)),
		"off secp256k1":                   multikeyOf(0xe7, 0x01, off),
		"off P-256":                       multikeyOf(0x80, 0x24, append([]byte{2}, big.NewInt(1).FillBytes(make([]byte, 32))...)),
		"x above the field of secp256k1":  multikeyOf(0xe7, 0x01, append([]byte{2}, strings.Repeat("\xff", 32)...)),
		"x above the field of P-256":      multikeyOf(0x80, 0x24, append([]byte{3}, strings.Repeat("\xff", 32)...)),
		"the form 4 in 33 bytes of P-256": multikeyOf(0x80, 0x24, change(0, 4)),
	} {
		if key, err := parseMultikey(text); err == nil || key.k256 != nil || key.p256 != nil {
			t.Errorf("%s: %+v %v", name, key, err)
		}
	}
}

// FuzzNoInputPanics gives the parts that read a stranger's text odd input.
func FuzzNoInputPanics(f *testing.F) {
	s := newK256(f)
	now := time.Unix(1_800_000_000, 0)
	f.Add("Bearer "+s.tokenOf(obj{"alg": "ES256K"}, obj{"iss": didSubject, "aud": didLabeler, "lxm": "m", "exp": now.Unix() + 60}), s.multikey, []byte(`{"id":"`+didSubject+`","verificationMethod":[{"id":"#atproto","type":"Multikey","publicKeyMultibase":"`+s.multikey+`"}]}`))
	f.Add("Bearer bnVsbA.bnVsbA.", "z", []byte(`null`))
	f.Add("Bearer ..", "", []byte(`{"id":"`+didSubject+`","verificationMethod":[null,[],{"id":3}]}`))
	f.Fuzz(func(t *testing.T, auth, multikey string, doc []byte) {
		tok, no := readToken([]string{auth}, didLabeler, "m", now)
		if (tok == nil) == (no == nil) {
			t.Fatalf("a token is read or refused: %v %v", tok, no)
		}
		if no != nil && no.status != 401 {
			t.Fatalf("status %d", no.status)
		}
		for _, alg := range []string{"ES256", "ES256K"} {
			if key, err := parseMultikey(multikey); err == nil {
				key.verify(alg, doc, doc)
			}
		}
		if key, no := signingKeyOf(doc, didSubject); no == nil && key.k256 == nil && key.p256 == nil {
			t.Fatal("no key and no refusal")
		}
	})
}
