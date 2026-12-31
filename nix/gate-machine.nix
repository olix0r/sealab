# The virtual machine of the gate (`ci/gate`), which runs the tests that the
# suite skips for want of podman, systemd or a program of an ordinary Linux.
# docs/reference/building.md, "The gate", says how the operator builds it and
# fills its volume.
#
# `driver` is the program of the NixOS test driver, which the gate runs with
# the script of the gate (`ci/gate/machine.py`). `volume` writes a tar of what
# the volume `machine` holds. `image` is the image of the task that runs the
# driver.
#
# The test binaries and the programs `sealab-tether` and `sealab-bridge` of a
# run are built in the image of `dev-image`, and name its C library by its path
# in the store. Build the machine and `dev-image` from one `flake.lock`, so that
# the machine holds that path.
{ pkgs }:
let
  test = pkgs.testers.runNixOSTest {
    name = "sealab-gate-machine";

    nodes.host =
      { config, lib, ... }:
      {
        # The task has at most 8 GiB, and qemu needs some of them.
        virtualisation.memorySize = 7168;
        virtualisation.cores = 4;
        virtualisation.diskSize = 16384;
        virtualisation.podman.enable = true;
        # The images that the operator saved, from the volume `machine`.
        virtualisation.sharedDirectories.images = {
          source = "/vol/machine/images";
          target = "/images";
        };
        virtualisation.additionalPaths = [
          pkgs.stdenv.cc.libc
          pkgs.stdenv.cc.cc.lib
        ];
        # A unit of Quadlet waits for this target, which nothing else of the
        # machine starts.
        systemd.targets.network-online.wantedBy = [ "multi-user.target" ];
        security.polkit.enable = true;
        users.users.tester = {
          isNormalUser = true;
          uid = 1000;
          linger = true;
        };
        # What the tests call, beside what each system of NixOS holds.
        environment.systemPackages = with pkgs; [
          curl
          gitMinimal
          go
          gvisor
          iproute2
          jq
          jujutsu
          nftables
          openssh
          openssl
          patch
          perl
          python3
          util-linux
        ];
        # The tests name programs in /usr/bin and /bin.
        system.activationScripts.gatePrograms = lib.stringAfter [ "binsh" "usrbinenv" ] ''
          mkdir -p /usr/bin /bin
          for program in ${config.system.path}/bin/*; do
            ln -sfn "$program" /usr/bin/
            ln -sfn "$program" /bin/
          done
        '';
      };

    # The gate gives its own script with `--test-script`.
    testScript = "start_all()";
  };

  # The volume `machine` holds the closure of the driver at `store`, the links
  # `driver` and `sh`, and the directory `images`.
  links = pkgs.runCommand "sealab-gate-machine-links" { } ''
    mkdir -p $out/images
    ln -s ${test.driver} $out/driver
    ln -s ${pkgs.bash}/bin/sh $out/sh
  '';
  closure = pkgs.closureInfo {
    rootPaths = [
      test.driver
      pkgs.bash
    ];
  };
in
{
  inherit (test) driver;

  # `driver` is the last member, so a fill that ends early leaves a volume that
  # holds no machine. The modes let the operator write `images` and empty the
  # volume.
  volume = pkgs.writeShellApplication {
    name = "sealab-gate-machine-volume";
    runtimeInputs = [
      pkgs.gnused
      pkgs.gnutar
    ];
    text = ''
      sed 's|^/nix/||' ${closure}/store-paths |
        tar -c --mode=u+w -C /nix -T - -C ${links} images sh driver
    '';
  };

  # The image holds no file of a program: the store is that of the volume, so
  # a new machine needs no new image. Its user is that of the dev image, which
  # writes the volume of the runs.
  image = pkgs.dockerTools.streamLayeredImage {
    name = "localhost/sealab-gate-machine";
    tag = "dev";
    includeStorePaths = false;
    extraCommands = ''
      mkdir -p nix bin etc tmp
      ln -s /vol/machine/store nix/store
      ln -s /vol/machine/sh bin/sh
      echo 'sealab:x:1000:1000::/tmp:/bin/sh' > etc/passwd
      echo 'sealab:x:1000:' > etc/group
    '';
    config = {
      User = "1000:1000";
      WorkingDir = "/";
    };
  };
}
