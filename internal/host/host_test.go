package host

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/inference/anthropic"
)

func TestTheSystemsNamesAreNoServiceOfTheHost(t *testing.T) {
	for _, n := range []string{"sealab.linker.Realm", "sealab.runner.Read", "sealab.runner.Write", "sealab.x", "sealab"} {
		if ValidName(n) {
			t.Errorf("%s is a name of a service of the host", n)
		}
	}
	// A name that differs from the system's in case alone reads as the
	// system's in a listing, and a name that starts with sealab reads as one
	// of the system's family.
	for _, n := range []string{"Sealab.runner.Write", "SEALAB.linker.Realm", "sealab.RUNNER.read", "Sealab", "SEALAB.x", "sealabx.y", "sealabs.x", "SeaLab_two"} {
		if ValidName(n) {
			t.Errorf("%s, which starts with sealab, is a name of a service of the host", n)
		}
	}
	for _, n := range []string{"", ".", "a..b", "a.", ".a", "1a", "a-b", "a/b", "a b", "../a"} {
		if ValidName(n) {
			t.Errorf("%q, which is not a service name, is a name of a service of the host", n)
		}
	}
	for _, n := range []string{"main.anthropic", "a", "team.anthropic", "x.sealab", "seal.lab"} {
		if !ValidName(n) {
			t.Errorf("%s is refused", n)
		}
	}
	// Two names of the system's are services of the host: the telemetry
	// service and its read half, which a program outside the Linker serves.
	// No name near them is one.
	for _, n := range []string{TelemetryWriteName, TelemetryReadName} {
		if !ValidName(n) {
			t.Errorf("%s is refused", n)
		}
	}
	for _, n := range []string{"Sealab.telemetry", "sealab.Telemetry", "sealab.telemetry.Read", "sealab.telemetry.read.x", "sealab.telemetry.reads", "Sealab.telemetry.read", "sealab.telemetry_read", "sealab.telemetry", "sealab.telemetryx", "sealab.telemetr"} {
		if ValidName(n) {
			t.Errorf("%s, which is not %s or %s, is a name of a service of the host", n, TelemetryWriteName, TelemetryReadName)
		}
	}
}

// A name of the longest length gives a socket that binds, below the longest
// runtime directory that a uid gives, and a path of the platform's limit is
// the longest that binds.
func TestTheLongestNameGivesASocketThatBinds(t *testing.T) {
	name := strings.Repeat("a", MaxNameLength)
	if !ValidName(name) {
		t.Fatalf("a name of %d bytes is refused", MaxNameLength)
	}
	if ValidName(name + "a") {
		t.Fatalf("a name of %d bytes is taken", MaxNameLength+1)
	}
	worst := filepath.Join("/run/user/4294967295", ServicesDir, name, SocketName)
	if len(worst) > maxSocketPath-8 {
		t.Fatalf("the socket of the longest name, below the longest runtime directory, has %d bytes: that is within 8 of the limit %d", len(worst), maxSocketPath)
	}
	base, err := os.MkdirTemp("", "sk")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	bind := func(n int) error {
		p := filepath.Join(base, strings.Repeat("d", n-len(base)-1))
		l, err := net.Listen("unix", p)
		if err == nil {
			l.Close()
		}
		return err
	}
	if err := bind(maxSocketPath); err != nil {
		t.Fatalf("a path of %d bytes does not bind: %v", maxSocketPath, err)
	}
	if err := bind(maxSocketPath + 1); err == nil {
		t.Fatalf("a path of %d bytes binds: the limit is higher than %d", maxSocketPath+1, maxSocketPath)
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
