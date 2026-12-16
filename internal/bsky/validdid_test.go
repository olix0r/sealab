package bsky

import "testing"

func TestValidDIDIsTheFormOfAnAccount(t *testing.T) {
	for s, want := range map[string]bool{
		"did:plc:aaaaaaaaaaaaaaaaaaaaaaaa":      true,
		"did:web:example.com":                   true,
		"did:plc:aaaaaaaaaaaaaaaaaaaaaaaaa":     false,
		"did:plc:AAAAAAAAAAAAAAAAAAAAAAAA":      false,
		"did:web:example.com:8080":              false,
		"at://did:plc:aaaaaaaaaaaaaaaaaaaaaaaa": false,
		"did:plc:aaaaaaaaaaaaaaaaaaaaaaaa\n":    false,
		"":                                      false,
	} {
		if got := ValidDID(s); got != want {
			t.Errorf("ValidDID(%q) = %v, want %v", s, got, want)
		}
	}
}
