package host

import (
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/inference/anthropic"
)

func TestTheNameOfAVolumeIsNoneOfTheSystems(t *testing.T) {
	for _, n := range []string{"sealab.x", "sealab", "Sealab.runner.Write", "SEALAB.x", "sealabx.y", TelemetryWriteName, TelemetryReadName, "", ".", "a..b", "a.", ".a", "1a", "a-b", "a/b", "a b", "../a", strings.Repeat("a", MaxVolumeName+1)} {
		if ValidVolumeName(n) {
			t.Errorf("%q is taken", n)
		}
	}
	for _, n := range []string{"main.src", "a", "x.sealab", "seal.lab", strings.Repeat("a", MaxVolumeName)} {
		if !ValidVolumeName(n) {
			t.Errorf("%q is refused", n)
		}
	}
}

func TestValidProtocol(t *testing.T) {
	for _, p := range []string{anthropic.Protocol, "openai.com/responses/v1", "example.org/a/b-c/v12"} {
		if !ValidProtocol(p) {
			t.Errorf("%s is refused", p)
		}
	}
	for _, p := range []string{"", "anthropic.com", "anthropic.com/v1", "anthropic/messages/v1", "Anthropic.com/messages/v1", "anthropic.com/messages/1", "anthropic.com//v1", "anthropic.com/messages/v1/", " anthropic.com/messages/v1", "https://anthropic.com/messages/v1"} {
		if ValidProtocol(p) {
			t.Errorf("%q is taken", p)
		}
	}
}
