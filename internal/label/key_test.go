package label

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func keyFile(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "secret")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "key")
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestTheKeyFileHolds64HexDigitsAndFollowsTheRulesOfTheOtherKeyFiles(t *testing.T) {
	k, err := ReadKey(keyFile(t, testKeyHex+"\n", 0o600))
	if err != nil {
		t.Fatal(err)
	}
	if got := k.PubKey(); got == nil || !got.IsEqual(testKey(t).PubKey()) {
		t.Error("the key is not the key of the file")
	}
	const n = "fffffffffffffffffffffffffffffffebaaedce6af48a03bbfd25e8cd0364141"
	const nBelow = "fffffffffffffffffffffffffffffffebaaedce6af48a03bbfd25e8cd0364140"
	cases := []struct {
		name, content string
		mode          os.FileMode
		want          string
	}{
		{"zero", strings.Repeat("0", 64), 0o600, "zero or not below"},
		{"the order", n, 0o600, "zero or not below"},
		{"above the order", strings.Repeat("f", 64), 0o600, "zero or not below"},
		{"short", testKeyHex[:62], 0o600, "64 hexadecimal digits"},
		{"long", testKeyHex + "00", 0o600, "64 hexadecimal digits"},
		{"not hex", strings.Repeat("g", 64), 0o600, "64 hexadecimal digits"},
		{"open to the group", testKeyHex, 0o640, "mode"},
	}
	for _, c := range cases {
		_, err := ReadKey(keyFile(t, c.content, c.mode))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %v, want one with %q", c.name, err, c.want)
			continue
		}
		if strings.Contains(err.Error(), c.content) && len(c.content) > 8 {
			t.Errorf("%s: the error holds the content", c.name)
		}
	}
	if _, err := ReadKey(keyFile(t, nBelow, 0o600)); err != nil {
		t.Errorf("the order minus 1 is a key: %v", err)
	}
}
