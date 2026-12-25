{
  description = "rasta: a default-deny network for a rootless container";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixpkgs-unstable";

  outputs =
    { self, nixpkgs }:
    let
      lib = nixpkgs.lib;
      # rasta needs Linux's network namespaces, nftables and Landlock.
      systems = [
        "x86_64-linux"
        "aarch64-linux"
      ];
      each = f: lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});
      manifest = (lib.importTOML ./Cargo.toml).package;
    in
    {
      packages = each (pkgs: rec {
        default = rasta;
        rasta = pkgs.rustPlatform.buildRustPackage {
          pname = manifest.name;
          version = manifest.version;
          src = lib.fileset.toSource {
            root = ./.;
            fileset = lib.fileset.unions [
              ./Cargo.toml
              ./Cargo.lock
              ./src
              ./tests
            ];
          };
          cargoLock.lockFile = ./Cargo.lock;
          # The build's sandbox has no capability to drop from the bounding
          # set and no routing table with local routes. So the check leaves
          # out the tests that confine a process (`tests/confined.rs` and one
          # unit test) and the one that asks for a route. `cargo test` outside
          # the sandbox runs them all.
          cargoTestFlags = [
            "--bin"
            "rasta"
            "--test"
            "cli"
          ];
          checkFlags = [
            "--skip=confine::tests::landlock_holds_files_signals_and_tcp_ports"
            "--skip=netlink::tests::the_kernel_holds_an_address_by_a_route_alone"
          ];
          nativeBuildInputs = [ pkgs.makeWrapper ];
          # rasta makes the island with `ip` and `nft`. The wrapper puts these
          # two first on PATH, so a host needs neither. podman stays the
          # host's: rasta joins the host's containers, and builds none.
          postInstall = ''
            wrapProgram $out/bin/rasta --prefix PATH : ${
              lib.makeBinPath [
                pkgs.iproute2
                pkgs.nftables
              ]
            }
          '';
          meta = {
            description = "A default-deny network for a rootless container, with allowances that add up";
            homepage = "https://tangled.org/olix0r.net/rasta";
            platforms = systems;
            mainProgram = "rasta";
          };
        };
      });

      devShells = each (pkgs: {
        default = pkgs.mkShell {
          inputsFrom = [ self.packages.${pkgs.stdenv.hostPlatform.system}.rasta ];
          packages = [
            pkgs.clippy
            pkgs.rustfmt
            pkgs.iproute2
            pkgs.nftables
          ];
        };
      });

      checks = each (pkgs: {
        rasta = self.packages.${pkgs.stdenv.hostPlatform.system}.rasta;
      });
    };
}
