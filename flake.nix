{
  description = "sealab: systemd environments for agents";

  # go.mod names a version of Go that only the unstable channel holds.
  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixpkgs-unstable";

  outputs =
    { self, nixpkgs }:
    let
      lib = nixpkgs.lib;
      # sealab needs systemd, so it has no package for another kernel.
      systems = [
        "x86_64-linux"
        "aarch64-linux"
      ];
      forEachSystem = f: lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});
      date = self.lastModifiedDate or "19700101";
      version = "0-unstable-${lib.substring 0 4 date}-${lib.substring 4 2 date}-${lib.substring 6 2 date}";
    in
    {
      packages = forEachSystem (pkgs: rec {
        # The binary `sealab`: the command line, the Linker and the Runner.
        sealab = pkgs.buildGoModule {
          pname = "sealab";
          inherit version;

          # The source is the Go tree alone, so that a change of a document
          # or of an image builds nothing again.
          src = lib.fileset.toSource {
            root = ./.;
            fileset = lib.fileset.unions [
              ./go.mod
              ./go.sum
              ./cmd
              ./internal
              ./service
            ];
          };

          vendorHash = "sha256-oH/Qe84EjgFYW6s/jHYUgHFdRSTONJ1PQpAC+9rWMds=";

          subPackages = [ "cmd/sealab" ];

          # The images copy this binary to a root with no C library.
          env.CGO_ENABLED = 0;
          ldflags = [
            "-s"
            "-w"
          ];

          # Two tests give the proxy `PATH=/usr/bin:/bin` and run `sleep` and
          # `cat`. A build of Nix has only `sh` there, so the two cannot pass.
          checkFlags = [
            "-skip=^(TestAStopOfACommandThatSleepsEndsAtOnce|TestACommandHasTheStandardInputOfTheRun)$"
          ];

          # Under this name the binary is git's helper for a remote `sealab::NAME`.
          postInstall = ''
            ln -s sealab $out/bin/git-remote-sealab
          '';

          meta = {
            description = "Systemd environments for agents";
            homepage = "https://tangled.org/olix0r.net/sealab";
            license = lib.licenses.unlicense;
            mainProgram = "sealab";
            platforms = systems;
          };
        };
        default = sealab;
      });
    };
}
