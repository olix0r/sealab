# The module `services.sealab` for home-manager: the command, the Linker and
# the Runner as units of the user, their images in the user's podman, and a
# description of the root (`nix/options.nix`).
#
# A switch places files and does no work. The unit `sealab-apply.service` of
# the user does the work (`nix/units.nix`): home-manager starts it when a
# switch changed it, and the user manager starts it at a boot.
#
# It installs no podman: `services.sealab.hostPrograms` names the directory
# of the host that holds it.
self:
{
  config,
  lib,
  pkgs,
  ...
}:
let
  cfg = config.services.sealab;
  units = import ./units.nix self { inherit lib pkgs cfg; };
in
{
  imports = [ (import ./options.nix self) ];

  config = lib.mkIf cfg.enable {
    inherit (units) assertions;

    home.packages = [ cfg.package ];

    services.sealab.images.base =
      lib.mkDefault
        self.packages.${pkgs.stdenv.hostPlatform.system}.base-image;

    xdg.configFile."containers/systemd/sealab-linker.container".source = units.linker;
    xdg.configFile."containers/systemd/sealab-runner.container".source = units.runner;

    systemd.user.services.sealab-apply = {
      Unit = {
        Description = "sealab loads its images, starts its two units and makes the description of the root";
      };
      Service = {
        Type = "oneshot";
        RemainAfterExit = true;
        # A first load of a large image takes longer than the default bound.
        TimeoutStartSec = "30min";
        ExecStart = "${units.apply} %S/sealab-nix";
      };
      Install.WantedBy = [ "default.target" ];
    };
  };
}
