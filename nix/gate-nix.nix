# The disk, the volume and the image of the Nix checks of `ci/gate`.
# docs/reference/building.md, "The gate", says how the operator makes them.
#
# `disk` is the clean disk of the machine in which the gate builds with Nix.
# `volume` writes a tar of what the volume `tools` holds: qemu and a shell.
# `image` is the image of the tasks of the build and of the test drivers. It
# holds no file of a program: its store is the volume at /vol/nix, which is
# `tools` in the realm of the build, and the closure of the drivers of a run in
# the realm of the drivers.
{ pkgs, nixpkgs }:
let
  guest = nixpkgs.lib.nixosSystem {
    system = pkgs.stdenv.hostPlatform.system;
    modules = [
      (
        {
          config,
          lib,
          pkgs,
          modulesPath,
          ...
        }:
        {
          imports = [ (modulesPath + "/profiles/qemu-guest.nix") ];
          fileSystems."/" = {
            device = "/dev/disk/by-label/nixos";
            fsType = "ext4";
            autoResize = true;
          };
          boot.growPartition = true;
          boot.loader.grub.device = "/dev/vda";
          # The gate reads the console.
          boot.kernelParams = [ "console=ttyS0" ];
          networking.useDHCP = true;
          # A build of the commit runs in the sandbox, and the commit gives
          # the daemon no setting.
          nix.settings = {
            experimental-features = [
              "nix-command"
              "flakes"
            ];
            sandbox = true;
            sandbox-fallback = false;
            accept-flake-config = false;
            max-jobs = 3;
            cores = 4;
            # The garbage collector keeps what the kept results were built
            # with.
            keep-outputs = true;
            keep-derivations = true;
          };
          # The job is on the first disk of the gate, which gives it at each
          # boot. The machine powers off at its end.
          systemd.services.gate-job = {
            wantedBy = [ "multi-user.target" ];
            wants = [ "network-online.target" ];
            after = [ "network-online.target" ];
            path = [
              config.nix.package
              pkgs.bash
              pkgs.coreutils
              pkgs.gnused
              pkgs.gnutar
              pkgs.util-linux
            ];
            environment.HOME = "/root";
            unitConfig = {
              SuccessAction = "poweroff";
              FailureAction = "poweroff";
            };
            serviceConfig = {
              Type = "oneshot";
              StandardOutput = "journal+console";
              StandardError = "journal+console";
            };
            script = ''
              mkdir -p /run/job
              tar -xf /dev/disk/by-id/virtio-in -C /run/job
              exec bash /run/job/job.sh
            '';
          };
          system.stateVersion = lib.trivial.release;
        }
      )
    ];
  };

  # The program that fills the disk has 100 MB of memory, which is too little
  # for a file system of 64 GiB. So the disk is made small, and the machine grows
  # its partition and its file system at the first boot. The disk is sparse: its
  # file holds what the system wrote.
  disk = import (nixpkgs + "/nixos/lib/make-disk-image.nix") {
    inherit pkgs;
    inherit (pkgs) lib;
    inherit (guest) config;
    format = "qcow2";
    partitionTableType = "legacy";
    label = "nixos";
    additionalSpace = "1G";
    copyChannel = false;
    postVM = "${pkgs.qemu_kvm}/bin/qemu-img resize $diskImage 64G";
  };

  links = pkgs.runCommand "sealab-gate-nix-links" { } ''
    mkdir -p $out
    ln -s ${pkgs.qemu_kvm} $out/qemu
    ln -s ${pkgs.bash}/bin/sh $out/sh
  '';
  closure = pkgs.closureInfo {
    rootPaths = [
      pkgs.qemu_kvm
      pkgs.bash
    ];
  };
in
{
  inherit disk;

  volume = pkgs.writeShellApplication {
    name = "sealab-gate-nix-volume";
    runtimeInputs = [
      pkgs.gnused
      pkgs.gnutar
    ];
    text = ''
      sed 's|^/nix/||' ${closure}/store-paths |
        tar -c --mode=u+w -C /nix -T - -C ${links} sh qemu
    '';
  };

  image = pkgs.dockerTools.streamLayeredImage {
    name = "localhost/sealab-gate-nix";
    tag = "dev";
    includeStorePaths = false;
    extraCommands = ''
      mkdir -p nix bin etc tmp
      ln -s /vol/nix/store nix/store
      ln -s /vol/nix/sh bin/sh
      echo 'sealab:x:1000:1000::/tmp:/bin/sh' > etc/passwd
      echo 'sealab:x:1000:' > etc/group
    '';
    config = {
      User = "1000:1000";
      WorkingDir = "/";
    };
  };
}
