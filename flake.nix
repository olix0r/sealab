{
  description = "sealab: systemd environments for agents";

  # go.mod names a version of Go that only the unstable channel holds.
  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixpkgs-unstable";

  # The test of NixOS takes the module of home-manager from here. A flake
  # that uses sealab gives its own home-manager.
  inputs.home-manager.url = "github:nix-community/home-manager";
  inputs.home-manager.inputs.nixpkgs.follows = "nixpkgs";

  # The program that makes a task's island (`services.sealab.rasta`).
  inputs.rasta.url = "git+https://tangled.org/olix0r.net/rasta";
  inputs.rasta.inputs.nixpkgs.follows = "nixpkgs";

  outputs =
    {
      self,
      nixpkgs,
      home-manager,
      rasta,
    }:
    let
      lib = nixpkgs.lib;
      # sealab needs systemd, so it has no package for another kernel.
      systems = [
        "x86_64-linux"
        "aarch64-linux"
      ];
      date = self.lastModifiedDate or "19700101";
      version = "0-unstable-${lib.substring 0 4 date}-${lib.substring 4 2 date}-${lib.substring 6 2 date}";
      build =
        pkgs:
        import ./nix/packages.nix {
          inherit
            pkgs
            lib
            version
            systems
            ;
        };
    in
    {
      # The binaries and the images (`nix/packages.nix`).
      # On x86_64 the package `sealab` names its test, as a package of
      # nixpkgs does.
      packages = lib.genAttrs systems (
        system:
        let
          packages = (build nixpkgs.legacyPackages.${system}).packages;
          named = packages.sealab.overrideAttrs (old: {
            passthru = (old.passthru or { }) // {
              tests.nixos = self.checks.x86_64-linux.nixos;
            };
          });
        in
        packages
        // {
          # rasta with the `nft` and the `ip` that it runs, so that the host
          # needs neither.
          rasta =
            let
              pkgs = nixpkgs.legacyPackages.${system};
            in
            pkgs.runCommand "sealab-rasta"
              {
                nativeBuildInputs = [ pkgs.makeWrapper ];
                meta.mainProgram = "rasta";
              }
              ''
                makeWrapper ${rasta.packages.${system}.default}/bin/rasta $out/bin/rasta \
                  --prefix PATH : ${
                    lib.makeBinPath [
                      pkgs.nftables
                      pkgs.iproute2
                    ]
                  }
              '';
        }
        // lib.optionalAttrs (system == "x86_64-linux") {
          sealab = named;
          default = named;
        }
      );

      # A machine of NixOS that boots and makes a description
      # (`nix/nixos-test.nix`). No test runs on aarch64.
      checks.x86_64-linux.nixos = import ./nix/nixos-test.nix {
        inherit self home-manager;
        pkgs = nixpkgs.legacyPackages.x86_64-linux;
      };

      # The queue of the unit of a switch, with a program in place of
      # `sealab` (`nix/switch-test.sh`). It needs no machine.
      checks.x86_64-linux.switch =
        let
          pkgs = nixpkgs.legacyPackages.x86_64-linux;
        in
        pkgs.runCommand "sealab-switch-test" { nativeBuildInputs = [ pkgs.jq ]; } ''
          bash ${./nix/switch-test.sh} ${./nix/switch.sh}
          touch $out
        '';

      # The module `services.sealab` for NixOS: sealab for one account of the
      # system.
      nixosModules.default = import ./nix/nixos.nix self;

      # The module `services.sealab` for home-manager. `nix flake check`
      # knows the name `homeModules`, and older flakes use the other name.
      homeModules.default = import ./nix/home-manager.nix self;
      homeManagerModules.default = self.homeModules.default;

      # Values for the module that state one service each (`nix/fragments.nix`).
      lib.fragments = import ./nix/fragments.nix self;

      # The image of the agent with the tools of one shell of `mkShell`, for
      # the option `services.sealab.images`: `shellImage { shell, name }`.
      # The shell's packages come from the nixpkgs of the shell. sealab and
      # the tools of the base come from the nixpkgs of this flake, which
      # holds the Go that `go.mod` names.
      lib.shellImage =
        {
          shell,
          name ? "sealab-shell",
          harnesses ? [ "claude" ],
        }:
        (build nixpkgs.legacyPackages.${shell.stdenv.hostPlatform.system}).images.shellImage {
          inherit shell name harnesses;
        };
    };
}
