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

// The package `dev-image` of the flake is the image for work on sealab's code.
// The check `dev-image` of the flake builds it and runs its tools, on a host
// with Nix. This test holds what a task, which has no Nix, can hold: that the
// package and the check name each tool and each variable.
func TestTheDevelopmentImageOfNixHoldsTheToolsOfTheWork(t *testing.T) {
	read := func(name string) string {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	_, after, _ := strings.Cut(read("nix/packages.nix"), "\n    dev-image = agentImage {\n")
	image, _, ok := strings.Cut(after, "\n    };\n")
	if !ok {
		t.Fatal("nix/packages.nix has no package dev-image")
	}
	for _, s := range []string{
		`name = "sealab-dev";`,
		`harnesses = [ "claude" "codex" "agy" ];`,
		"pkgs.go\n",
		"pkgs.govulncheck\n",
		"pkgs.rustc\n",
		"pkgs.cargo\n",
		"pkgs.rustfmt\n",
		"pkgs.clippy\n",
		"pkgs.stdenv.cc\n",
		"pkgs.stdenv.cc.bintools\n",
		"pkgs.pkg-config\n",
		"pkgs.gnumake\n",
		"pkgs.util-linux\n",
		"pkgs.gitMinimal\n",
		"pkgs.jujutsu\n",
		"pkgs.patch\n",
		"pkgs.openssh\n",
		"pkgs.openssl\n",
		`"GOMODCACHE=${devModCache}"`,
		`"GOFLAGS=-mod=mod"`,
		`"GOPROXY=off"`,
		`"GOSUMDB=off"`,
		`"GOTOOLCHAIN=local"`,
		// The home is read-only in a task, and Go and Cargo write below
		// these.
		`"GOCACHE=/tmp/go-build"`,
		`"CARGO_HOME=/tmp/cargo"`,
	} {
		if !strings.Contains(image, s) {
			t.Errorf("the package dev-image lacks %q", s)
		}
	}

	if !strings.Contains(read("flake.nix"), "checks.x86_64-linux.dev-image = import ./nix/dev-image-test.nix {") {
		t.Error("flake.nix has no check dev-image")
	}
	check := read("nix/dev-image-test.nix")
	for _, s := range []string{
		"go version",
		"cargo --version",
		"rustfmt --version",
		"cargo clippy --version",
		"jj --version",
		"setsid --version",
	} {
		if !strings.Contains(check, "run "+s+"\n") {
			t.Errorf("nix/dev-image-test.nix does not run %q", s)
		}
	}
}

// The package `dev-image` is an image of the agents, so the harnesses that a
// description states take the place of its three. Each text that lists the
// images of that rule names it.
func TestTheTextsOnHarnessesNameTheDevelopmentImage(t *testing.T) {
	// Each text begins after its heading line and ends before its end.
	for _, c := range []struct{ file, start, end, want string }{
		{"nix/options.nix", "    harnesses = mkOption {\n", "\n    };\n", "`dev-image`"},
		{"docs/reference/install.md", "A fragment of an inference service brings its harness.\n", "```", "`dev-image`"},
		{"docs/reference/agents.md", "## The image for the work\n", "```", "states harnesses"},
	} {
		b, err := os.ReadFile(c.file)
		if err != nil {
			t.Fatal(err)
		}
		_, after, ok := strings.Cut(string(b), c.start)
		if !ok {
			t.Fatalf("%s has no %q", c.file, c.start)
		}
		if text, _, _ := strings.Cut(after, c.end); !strings.Contains(text, c.want) {
			t.Errorf("%s: the text on harnesses lacks %q", c.file, c.want)
		}
	}
}

// `shellImage` writes its name as `localhost/NAME:dev`, so an example with
// the name of a package's image takes that image's place on a host.
func TestTheExampleOfAProjectImageTakesNoNameOfSealab(t *testing.T) {
	read := func(name string) string {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	_, after, ok := strings.Cut(read("docs/reference/install.md"), "sealab.lib.shellImage {\n  name = \"")
	if !ok {
		t.Fatal("docs/reference/install.md has no example of shellImage")
	}
	name, _, _ := strings.Cut(after, "\"")
	if strings.Contains(read("nix/packages.nix"), "name = \""+name+"\";") {
		t.Errorf("the example of docs/reference/install.md takes the name %q of a package's image", name)
	}
}
