# A test that boots one machine of NixOS with no module of sealab: the
# configuration turns podman on and states a user, and the user installs sealab
# with a profile. No program of the host is at `/usr/bin`, and the units that
# the commands write and print name those of the system's profile.
#
# `nix build .#checks.x86_64-linux.profile` runs it, and needs KVM.
{ self, pkgs }:
let
  package = self.packages.${pkgs.stdenv.hostPlatform.system}.default;
in
pkgs.testers.runNixOSTest {
  name = "sealab-profile";

  nodes.host = {
    virtualisation.memorySize = 4096;
    virtualisation.diskSize = 8192;
    virtualisation.cores = 4;
    virtualisation.podman.enable = true;
    # The package is in the store of the machine, so the test needs no network.
    virtualisation.additionalPaths = [ package ];
    nix.settings.experimental-features = [
      "nix-command"
      "flakes"
    ];
    nix.settings.substituters = pkgs.lib.mkForce [ ];
    # A unit of Quadlet waits for this target, which nothing else of the
    # machine starts.
    systemd.targets.network-online.wantedBy = [ "multi-user.target" ];
    # It lets a user turn their own linger on.
    security.polkit.enable = true;
    users.users.alice = {
      isNormalUser = true;
      uid = 1000;
    };
  };

  testScript = ''
    import shlex

    # A session of a login, as a user has one: "loginctl enable-linger" of a
    # user's own needs it, and "su" makes none here.
    def user(command):
        return (
            "systemd-run --quiet --pipe --wait --uid=alice -p PAMName=login -p WorkingDirectory=/home/alice "
            "-E HOME=/home/alice -E USER=alice -E XDG_RUNTIME_DIR=/run/user/1000 /run/current-system/sw/bin/bash -lc "
            + shlex.quote(command)
        )

    host.wait_for_unit("multi-user.target")
    units = "sealab-runner sealab-linker sealab-svc-sealab.telemetry.write"
    quadlet = "/home/alice/.config/containers/systemd"

    with subtest("a profile installs sealab"):
        host.succeed("for program in podman systemd-cat mkdir; do test ! -e /usr/bin/$program || exit 1; done")
        host.succeed(user("nix profile add ${package}"))
        host.succeed(user("loginctl enable-linger"))
        host.wait_for_unit("user@1000.service")
        host.succeed(user("sealab host install"))

    with subtest("a task runs"):
        host.succeed(user("sealab realm new first --bind /sys/service --image sealab"))
        host.succeed(user("sealab task run --realm first sealab -- service list"))

    # The two directories are those that the ExecStartPre= programs make. The
    # image is no service's, so the unit does not stay up.
    with subtest("a unit of sealab host unit starts its programs"):
        probe = f"{quadlet}/sealab-svc-probe.container"
        host.succeed(user(f"sealab host unit probe --image localhost/sealab:installed --state > {probe}"))
        host.succeed(user("systemctl --user daemon-reload && systemctl --user --no-block start sealab-svc-probe"))
        host.wait_until_succeeds("test -d /run/user/1000/sealab/services/probe && test -d /home/alice/.local/state/sealab/services/probe", timeout=60)
        host.succeed(user(f"systemctl --user stop sealab-svc-probe && rm {probe} && systemctl --user daemon-reload"))

    with subtest("a second install restarts nothing"):
        ids = user(f"systemctl --user show --property=InvocationID --value {units}")
        before = host.succeed(ids)
        assert len(before.split()) == 3, before
        said = host.succeed(user("sealab host install"))
        assert "restart" not in said, said
        assert host.succeed(ids) == before

    with subtest("an uninstall leaves no unit file"):
        host.succeed(user("sealab host uninstall"))
        left = host.succeed(f"ls -A {quadlet}")
        assert left == "", left
  '';
}
