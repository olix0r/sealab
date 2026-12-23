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
      # The module `services.sealab` for home-manager.
      homeManagerModules.default = import ./nix/home-manager.nix self;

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

        # The image of the Linker and the Runner, as `images/sealab/Containerfile`
        # builds it. The package is a program that writes the image to its
        # standard output: `$(nix build --print-out-paths .#sealab-image) | podman load`.
        sealab-image = pkgs.dockerTools.streamLayeredImage {
          name = "localhost/sealab";
          tag = "dev";
          config.Entrypoint = [ "${sealab}/bin/sealab" ];
        };

        # The base image of a task, with the tools of `images/base/Containerfile`
        # from nixpkgs in place of Debian. Its entry point is the proxy.
        base-image =
          let
            python = pkgs.python3;
            module = pkgs.runCommand "sealab-python-module" { } ''
              install -D -m 0644 ${./images/base/sealab.py} $out/${python.sitePackages}/sealab.py
            '';
            names = pkgs.runCommand "sealab-names" { } ''
              mkdir -p $out/bin
              ln -s ${sealab}/bin/sealab $out/bin/sealab
              ln -s ${sealab}/bin/sealab $out/bin/sealab-proxy
              ln -s ${sealab}/bin/sealab $out/bin/git-remote-sealab
            '';
          in
          pkgs.dockerTools.streamLayeredImage {
            name = "localhost/sealab-base";
            tag = "dev";
            contents = [
              names
              pkgs.bashInteractive
              pkgs.coreutils
              pkgs.curl
              pkgs.jq
              python
              pkgs.dockerTools.binSh
              pkgs.dockerTools.usrBinEnv
              pkgs.dockerTools.caCertificates
            ];
            # A user that is not root, with a home and a working directory that it owns.
            fakeRootCommands = ''
              mkdir -p etc home/sealab work tmp
              echo 'root:x:0:0:root:/root:/bin/sh' > etc/passwd
              echo 'sealab:x:1000:1000:sealab:/home/sealab:/bin/bash' >> etc/passwd
              printf 'root:x:0:\nsealab:x:1000:\n' > etc/group
              chown 1000:1000 home/sealab work
              chmod 1777 tmp
            '';
            enableFakechroot = false;
            config = {
              User = "1000:1000";
              Env = [
                "HOME=/home/sealab"
                "TMPDIR=/tmp"
                "PATH=/bin"
                "PYTHONPATH=${module}/${python.sitePackages}"
              ];
              WorkingDir = "/work";
              Entrypoint = [
                "/bin/sealab-proxy"
                "--"
              ];
            };
          };
      });
    };
}
