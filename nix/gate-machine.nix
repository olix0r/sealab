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
        # The task of the machine has no network. Two tests of a tether need
        # three names that lead to a host other than this one, so a network
        # namespace serves them: one address for each name, a name server and
        # a server of HTTP. The addresses are public ones, because a tether
        # opens no connection to a name that leads to any other.
        networking.nameservers = lib.mkForce [ "198.18.0.1" ];
        systemd.services.example-hosts = {
          wantedBy = [ "multi-user.target" ];
          before = [ "multi-user.target" ];
          path = [ pkgs.iproute2 ];
          serviceConfig = {
            Type = "oneshot";
            RemainAfterExit = true;
          };
          script = ''
            ip netns add example
            ip link add example0 type veth peer name eth0 netns example
            ip addr add 198.18.0.254/24 dev example0
            ip link set example0 up
            ip -n example link set lo up
            ip -n example addr add 198.18.0.1/24 dev eth0
            for last in 1 2 3; do ip -n example addr add 93.184.216.$last/32 dev eth0; done
            ip -n example link set eth0 up
            ip route add 93.184.216.0/24 via 198.18.0.1 dev example0
          '';
        };
        systemd.services.example-names = {
          wantedBy = [ "multi-user.target" ];
          requires = [ "example-hosts.service" ];
          after = [ "example-hosts.service" ];
          serviceConfig = {
            NetworkNamespacePath = "/run/netns/example";
            ExecStart = "${pkgs.dnsmasq}/bin/dnsmasq --keep-in-foreground --conf-file=/dev/null --user=root --no-resolv --no-hosts --listen-address=198.18.0.1 --bind-interfaces --local=/example.com/example.org/example.net/ --address=/example.com/93.184.216.1 --address=/example.org/93.184.216.2 --address=/example.net/93.184.216.3";
          };
        };
        systemd.services.example-pages = {
          wantedBy = [ "multi-user.target" ];
          requires = [ "example-hosts.service" ];
          after = [ "example-hosts.service" ];
          serviceConfig = {
            NetworkNamespacePath = "/run/netns/example";
            ExecStart = "${pkgs.python3}/bin/python3 -m http.server --directory /var/empty 80";
          };
        };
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
