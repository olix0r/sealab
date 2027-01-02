{
  description = "sealab: systemd environments for agents";

  # go.mod names a version of Go that only the unstable channel holds.
  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixpkgs-unstable";

  # The test of NixOS takes the module of home-manager from here. A flake
  # that uses sealab gives its own home-manager.
  inputs.home-manager.url = "github:nix-community/home-manager";
  inputs.home-manager.inputs.nixpkgs.follows = "nixpkgs";

  outputs =
    {
      self,
      nixpkgs,
      home-manager,
    }:
    let
      lib = nixpkgs.lib;
      # sealab needs systemd, so it has no package for another kernel.
      systems = [
        "x86_64-linux"
        "aarch64-linux"
      ];
      date = self.lastModifiedDate or "19700101";
      # A part of the date, which has the form YYYYMMDDhhmmss, in UTC.
      part = start: length: lib.substring start length date;
      day = "${part 0 4}-${part 4 2}-${part 6 2}";
      build =
        pkgs:
        import ./nix/packages.nix {
          inherit
            pkgs
            lib
            systems
            day
            ;
          # A tree with changes has no `rev`, and its `dirtyRev` ends with
          # -dirty.
          revision = self.rev or self.dirtyRev or null;
          clean = self ? rev;
          date = if self ? lastModifiedDate then "${day}T${part 8 2}:${part 10 2}:${part 12 2}Z" else null;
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
        // lib.optionalAttrs (system == "x86_64-linux") (
          let
            machine = import ./nix/gate-machine.nix { pkgs = nixpkgs.legacyPackages.x86_64-linux; };
            checks = import ./nix/gate-nix.nix {
              inherit nixpkgs;
              pkgs = nixpkgs.legacyPackages.x86_64-linux;
            };
          in
          {
            sealab = named;
            # The virtual machine of `ci/gate`, its volume and the image of its
            # task (`nix/gate-machine.nix`).
            gate-machine = machine.driver;
            gate-machine-volume = machine.volume;
            gate-machine-image = machine.image;
            # The disk, the volume and the image of the Nix checks of
            # `ci/gate` (`nix/gate-nix.nix`).
            gate-nix-disk = checks.disk;
            gate-nix-volume = checks.volume;
            gate-nix-image = checks.image;
          }
        )
      );

      # `nix run .#work-env -- TRACK`, on the host, makes or changes the realm
      # of a track of work on sealab, below `sealab/team` (`nix/work-env.nix`).
      apps = lib.genAttrs systems (system: {
        work-env = {
          type = "app";
          program = lib.getExe (
            import ./nix/work-env.nix {
              pkgs = nixpkgs.legacyPackages.${system};
              image = self.packages.${system}.dev-image;
            }
          );
          meta.description = "Make or change the realm of a track of work on sealab";
        };
      });

      # A machine of NixOS that boots and makes a description
      # (`nix/nixos-test.nix`). No test runs on aarch64.
      checks.x86_64-linux.nixos = import ./nix/nixos-test.nix {
        inherit self home-manager;
        pkgs = nixpkgs.legacyPackages.x86_64-linux;
      };

      # The module refuses the option `attrs` of a realm, which is gone
      # (`nix/attrs-test.nix`). It needs no machine.
      checks.x86_64-linux.attrs-refused = import ./nix/attrs-test.nix {
        inherit self nixpkgs;
      };

      # Each fragment binds `/s/telemetry` for its server
      # (`nix/fragments-test.nix`). It needs no machine.
      checks.x86_64-linux.fragments = import ./nix/fragments-test.nix {
        inherit self nixpkgs;
      };

      # The option `runscPackage` gives the Runner's unit its flag
      # (`nix/runsc-test.nix`). It needs no machine.
      checks.x86_64-linux.runsc = import ./nix/runsc-test.nix {
        inherit self nixpkgs;
      };

      # Two machines, and a daemon with an `in` rule that the second one
      # calls (`nix/tether-test.nix`).
      checks.x86_64-linux.tethers = import ./nix/tether-test.nix {
        inherit self;
        pkgs = nixpkgs.legacyPackages.x86_64-linux;
      };

      # A machine with no module of sealab, where a user installs it with a
      # profile (`nix/profile-test.nix`).
      checks.x86_64-linux.profile = import ./nix/profile-test.nix {
        inherit self;
        pkgs = nixpkgs.legacyPackages.x86_64-linux;
      };

      # What `from` admits to a port of an `in` allowance of sealab-tether, from
      # a second machine (`tether/tests/vm/two-machines.nix`).
      checks.x86_64-linux.sealab-tether-two-machines = import ./tether/tests/vm/two-machines.nix {
        pkgs = nixpkgs.legacyPackages.x86_64-linux;
        tether = self.packages.x86_64-linux.sealab-tether;
      };

      # The tests of a debug build of sealab-tether: some of them are in no
      # other build. It needs no machine.
      checks.x86_64-linux.sealab-tether-debug =
        self.packages.x86_64-linux.sealab-tether.overrideAttrs
          (_: {
            cargoBuildType = "debug";
            cargoCheckType = "debug";
          });

      # The scripts of `tether/tests/host/` and the walk, in a machine with
      # rootless podman, with a second machine for each far host
      # (`tether/tests/vm/host-scripts.nix`).
      checks.x86_64-linux.sealab-tether-host = import ./tether/tests/vm/host-scripts.nix {
        pkgs = nixpkgs.legacyPackages.x86_64-linux;
        tether = self.packages.x86_64-linux.sealab-tether;
      };

      # The functions of the unit of a switch, with a program in place of
      # `sealab` (`nix/switch-test.sh`). It needs no machine.
      checks.x86_64-linux.switch =
        let
          pkgs = nixpkgs.legacyPackages.x86_64-linux;
        in
        pkgs.runCommand "sealab-switch-test" { nativeBuildInputs = [ pkgs.jq ]; } ''
          bash ${./nix/switch-test.sh} ${./nix/switch.sh}
          touch $out
        '';

      # The image for work on sealab, unpacked, with its tools run
      # (`nix/dev-image-test.nix`). It needs no machine.
      checks.x86_64-linux.dev-image = import ./nix/dev-image-test.nix {
        pkgs = nixpkgs.legacyPackages.x86_64-linux;
        image = self.packages.x86_64-linux.dev-image;
        source = self;
      };

      # The script of `work-env` with programs in place of `sealab` and
      # `podman`, and its texts of the team's realm and of a track's (`nix/work-env-test.sh`). It
      # needs no machine.
      checks.x86_64-linux.work-env =
        let
          pkgs = nixpkgs.legacyPackages.x86_64-linux;
        in
        pkgs.runCommand "sealab-work-env-test" { nativeBuildInputs = [ pkgs.jq ]; } ''
          bash ${./nix/work-env-test.sh} ${./nix/work-env.sh} ${./nix/work-env.json} ${./docs/team/driver.md}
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
