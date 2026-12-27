package sealab

import (
	"os"
	"strings"
	"testing"
)

// The default package of the flake holds what "sealab host install" needs,
// at the paths where that command looks for it. The command finds the
// images by the real path of its binary, so the binary is a file of the
// package and no link to another path of the store.
func TestTheDefaultPackageOfNixHoldsAWholeInstall(t *testing.T) {
	read := func(name string) string {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	nix := read("nix/packages.nix")
	for _, s := range []string{
		"    default = pkgs.runCommand \"sealab-install-",
		"install -D -m 0755 ${sealab}/bin/sealab $out/bin/sealab\n",
		"ln -s sealab $out/bin/git-remote-sealab\n",
		"ln -s ${sealab-tether}/bin/sealab-tether $out/bin/sealab-tether\n",
		"ln -s ${bridge}/bin/sealab-bridge $out/bin/sealab-bridge\n",
		`ln -s ${ociArchive "localhost/sealab" sealab-image} $out/share/sealab/${stamp}/sealab.oci.tar` + "\n",
		`ln -s ${ociArchive "localhost/sealab-svc-telemetry" svc-telemetry-image} $out/share/sealab/${stamp}/telemetry.oci.tar` + "\n",
		// The command reads the digest in index.json, which an archive of
		// Docker lacks.
		"copy docker-archive:image.tar oci-archive:$out:${name}:${stamp}\n",
	} {
		if !strings.Contains(nix, s) {
			t.Errorf("nix/packages.nix lacks %q", s)
		}
	}
	for _, s := range []string{" default = named;", " default = packages.sealab;"} {
		if strings.Contains(read("flake.nix"), s) {
			t.Errorf("flake.nix has %q: the default package is the program alone", s)
		}
	}
}
