package sealab

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// The source of the Nix build holds each file that the top package embeds, or
// that build fails.
func TestTheNixSourceHoldsEachFileThatTheBinaryEmbeds(t *testing.T) {
	nix, err := os.ReadFile("nix/packages.nix")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"changes.go", "units.go"} {
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(nix), "../"+file+"\n") {
			t.Errorf("nix/packages.nix lacks %s", file)
		}
		for _, m := range regexp.MustCompile(`(?m)^\s*//go:embed (\S+)$`).FindAllStringSubmatch(string(src), -1) {
			if !strings.Contains(string(nix), "../"+m[1]+"\n") {
				t.Errorf("nix/packages.nix lacks %s", m[1])
			}
		}
	}
}

// The telemetry service bounds its store on the disk, and not its memory: a
// sort, a line of a reader and a waiting export are all in memory. So the unit
// sets the bound, and the service that passes it ends and starts again, in
// place of a host that has no memory left.
func TestTheTelemetryUnitBoundsItsMemory(t *testing.T) {
	_, service, found := strings.Cut(TelemetryUnit, "\n[Service]\n")
	if !found {
		t.Fatal("the telemetry unit has no part [Service]")
	}
	service, _, _ = strings.Cut(service, "\n[")
	if !strings.Contains(service, "\nMemoryMax=2G\n") {
		t.Errorf("the part [Service] of the telemetry unit lacks MemoryMax=2G:\n%s", service)
	}
}
