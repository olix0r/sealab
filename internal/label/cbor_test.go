package label

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
)

// testKeyHex is the key that stands in for the labeler's key in every test.
const testKeyHex = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func testKey(t testing.TB) *secp256k1.PrivateKey {
	t.Helper()
	b, err := hex.DecodeString(testKeyHex)
	if err != nil {
		t.Fatal(err)
	}
	return secp256k1.PrivKeyFromBytes(b)
}

const (
	didLabeler = "did:plc:aaaaaaaaaaaaaaaaaaaaaaaa"
	didSubject = "did:plc:bbbbbbbbbbbbbbbbbbbbbbbb"
)

// text returns the CBOR of a text of fewer than 256 bytes, as the standard
// says it: the major type 3, and the length in the shortest form.
func text(s string) string {
	if len(s) < 24 {
		return hex.EncodeToString([]byte{0x60 | byte(len(s))}) + hex.EncodeToString([]byte(s))
	}
	return "78" + hex.EncodeToString([]byte{byte(len(s))}) + hex.EncodeToString([]byte(s))
}

// TestALabelIsDeterministicDagCborWithTheKeysByLengthThenBytes holds the bytes
// of one label as a literal, written from the standard and not from the
// encoder, and the bytes of the same label signed.
func TestALabelIsDeterministicDagCborWithTheKeysByLengthThenBytes(t *testing.T) {
	l := Label{Src: didLabeler, URI: didSubject, Val: "spam", CTS: "2026-01-02T03:04:05.006Z"}
	// a5: a map of 5 pairs. The keys are of 3 bytes each, so their bytes order them: cts, src, uri, val, ver.
	want := "a5" +
		text("cts") + text(l.CTS) +
		text("src") + text(l.Src) +
		text("uri") + text(l.URI) +
		text("val") + text(l.Val) +
		text("ver") + "01"
	if got := hex.EncodeToString(l.cbor(false)); got != want {
		t.Errorf("the label without sig is\n%s\nwant\n%s", got, want)
	}
	l.Neg = true
	want = "a6" + text("cts") + text(l.CTS) + text("neg") + "f5" + want[2+len(text("cts")+text(l.CTS)):]
	if got := hex.EncodeToString(l.cbor(false)); got != want {
		t.Errorf("a removal is\n%s\nwant\n%s", got, want)
	}
}

func TestASignedLabelHasTheBytesOfALiteral(t *testing.T) {
	l := Label{Src: didLabeler, URI: didSubject, Val: "spam", CTS: "2026-01-02T03:04:05.006Z"}
	l.sign(testKey(t))
	if got := hex.EncodeToString(l.cbor(true)); got != literalSigned {
		t.Errorf("the signed label is\n%s\nwant\n%s", got, literalSigned)
	}
	if len(l.Sig) != 64 {
		t.Fatalf("sig has %d bytes, want 64", len(l.Sig))
	}
	if l.Sig[32] >= 0x80 {
		t.Errorf("s starts with %#x: it is not low", l.Sig[32])
	}
}

func TestTheSignatureVerifiesOverSha256OfTheLabelWithoutSig(t *testing.T) {
	key := testKey(t)
	l := Label{Src: didLabeler, URI: didSubject, Val: "spam", CTS: "2026-01-02T03:04:05.006Z", Neg: true}
	l.sign(key)
	var r, s secp256k1.ModNScalar
	if r.SetByteSlice(l.Sig[:32]) || s.SetByteSlice(l.Sig[32:]) {
		t.Fatal("r or s is not below the order")
	}
	sum := sha256.Sum256(l.cbor(false))
	if !ecdsa.NewSignature(&r, &s).Verify(sum[:], key.PubKey()) {
		t.Error("the signature does not verify")
	}
	if s.IsOverHalfOrder() {
		t.Error("s is high")
	}
}

func TestTheFramesAreTwoCborValues(t *testing.T) {
	l := Label{Src: didLabeler, URI: didSubject, Val: "spam", CTS: "2026-01-02T03:04:05.006Z", Sig: bytes.Repeat([]byte{7}, 64)}
	// "t" is shorter than "op", so it comes first.
	head := "a2" + text("t") + text("#labels") + text("op") + "01"
	body := "a2" + text("seq") + "1819" + text("labels") + "81" + hex.EncodeToString(l.cbor(true))
	if got := hex.EncodeToString(labelsFrame(25, []Label{l})); got != head+body {
		t.Errorf("the frame is\n%s\nwant\n%s", got, head+body)
	}
	// op -1 is 0x20, the major type 1 with 0.
	head = "a1" + text("op") + "20"
	body = "a2" + text("error") + text("FutureCursor") + text("message") + text("m")
	if got := hex.EncodeToString(errorFrame("FutureCursor", "m")); got != head+body {
		t.Errorf("the error frame is\n%s\nwant\n%s", got, head+body)
	}
}

func TestTheIntegersTakeTheShortestForm(t *testing.T) {
	for n, want := range map[uint64]string{0: "00", 23: "17", 24: "1818", 255: "18ff", 256: "190100", 65535: "19ffff", 65536: "1a00010000", 1 << 32: "1b0000000100000000"} {
		if got := hex.EncodeToString(appendUint(nil, n)); got != want {
			t.Errorf("%d is %s, want %s", n, got, want)
		}
	}
}

func TestThePublicKeyIsMultibaseOfTheMulticodecAndTheCompressedKey(t *testing.T) {
	got := publicKeyMultibase(testKey(t).PubKey())
	if !strings.HasPrefix(got, "zQ3s") {
		t.Errorf("the key is %s; a compressed secp256k1 key in this form starts with zQ3s", got)
	}
	b := decodeBase58(t, got[1:])
	want := append([]byte{0xe7, 0x01}, testKey(t).PubKey().SerializeCompressed()...)
	if !bytes.Equal(b, want) {
		t.Errorf("the key holds %x, want %x", b, want)
	}
}

// decodeBase58 is written apart from the encoder: it reads digit by digit.
func decodeBase58(t testing.TB, s string) []byte {
	t.Helper()
	const alphabet = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"
	var out []byte // big-endian
	for _, c := range s {
		d := strings.IndexRune(alphabet, c)
		if d < 0 {
			t.Fatalf("%q is no base58 digit", c)
		}
		carry := d
		for i := len(out) - 1; i >= 0; i-- {
			carry += int(out[i]) * 58
			out[i] = byte(carry)
			carry >>= 8
		}
		for carry > 0 {
			out = append([]byte{byte(carry)}, out...)
			carry >>= 8
		}
	}
	return out
}
