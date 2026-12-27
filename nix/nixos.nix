# The module `services.sealab` for NixOS: sealab for one account, from the
# configuration of the system. It gives the account what only root sets:
# podman, linger and a range of sub-ids. It places the same files as the
# module of home-manager (`nix/units.nix`), and the account's own user
# manager runs the units. sealab stays rootless: no unit of the system runs
# a part of it.
#
# The unit `sealab-apply.service` stands where every user manager reads it,
# with a condition on the account. It links the unit files of the Linker and
# the Runner in the home of the account, where the Quadlet of that user
# alone reads them, before it reloads systemd.
#
# Before a switch changes anything, `system.preSwitchChecks` asks the new
# `sealab` whether its Linker can start with the records of the account, and
# stops the switch when it cannot. A nixpkgs with no such option has no
# check.
#
# A switch of the system does not start a unit of a user again. The script
# of `system.userActivationScripts` does it, in the account's user manager:
# it starts the unit again when the script that ran last is not the script
# of this configuration.
self:
{
  config,
  lib,
  pkgs,
  ...
}:
let
  cfg = config.services.sealab;
  units = import ./units.nix self {
    inherit lib pkgs cfg;
    place = true;
  };
  account = config.users.users.${cfg.user};
  systemctl = "${config.systemd.package}/bin/systemctl";
in
{
  imports = [
    (import ./options.nix self)
    # A module of its own, so that the condition reads `options` alone.
    (
      { options, ... }:
      {
        config = lib.optionalAttrs (options.system ? preSwitchChecks) {
          # It runs as root, before the switch makes the account at a first
          # install. The places are those of the units of the account.
          system.preSwitchChecks = lib.mkIf cfg.enable {
            sealab = ''
              if entry=$(${pkgs.getent}/bin/getent passwd ${lib.escapeShellArg cfg.user}); then
                IFS=: read -r _ _ uid _ _ home _ <<<"$entry"
                ${cfg.package}/bin/sealab linker --check \
                  --state "$home/.local/state/sealab/state" \
                  --services "/run/user/$uid/sealab/services"
              fi
            '';
          };
        };
      }
    )
  ];

  options.services.sealab.user = lib.mkOption {
    type = lib.types.str;
    default = "sealab";
    description = ''
      The account that runs sealab. The module makes the account `sealab`,
      a regular user with its home in `/var/lib/sealab`. Another name is a
      regular user that the configuration states, and the module adds
      linger and a range of sub-ids to it.
    '';
  };

  config = lib.mkIf cfg.enable {
    assertions = units.assertions ++ [
      {
        assertion = account.isNormalUser;
        message = "services.sealab.user: the account is a regular user, because journald keeps no journal of its own for a system user.";
      }
    ];

    virtualisation.podman.enable = true;

    services.sealab.hostPrograms = lib.mkDefault "/run/current-system/sw/bin";
    services.sealab.images.base =
      lib.mkDefault
        self.packages.${pkgs.stdenv.hostPlatform.system}.base-image;

    users.groups = lib.mkIf (cfg.user == "sealab") { sealab = { }; };
    users.users.${cfg.user} = lib.mkMerge [
      {
        linger = true;
        autoSubUidGidRange = lib.mkDefault true;
        packages = [ cfg.package ];
      }
      # A regular user: journald keeps a journal of its own for a regular
      # user alone, and `journalctl --user` reads there what the units of sealab say.
      (lib.mkIf (cfg.user == "sealab") {
        isNormalUser = true;
        group = "sealab";
        home = "/var/lib/sealab";
      })
    ];

    systemd.user.services.sealab-apply = {
      description = "sealab loads its images, starts its two units and makes the description of the root";
      unitConfig.ConditionUser = cfg.user;
      wantedBy = [ "default.target" ];
      serviceConfig = {
        Type = "oneshot";
        RemainAfterExit = true;
        # A first load of a large image takes longer than the default bound.
        TimeoutStartSec = "30min";
        ExecStart = "${units.apply} %S/sealab-nix";
      };
    };

    # The unit writes the path of its script in the runtime directory when
    # it starts. With another path there, this configuration is new, and
    # the unit starts again, also while it runs. Else a start is enough: it
    # does nothing to a unit that runs or that ended well, and it tries a
    # failed one again.
    system.userActivationScripts.sealab.text = ''
      if [ "$(${pkgs.coreutils}/bin/id -un)" = ${lib.escapeShellArg cfg.user} ] && [ -n "''${XDG_RUNTIME_DIR:-}" ]; then
        ${systemctl} --user daemon-reload
        mark=$XDG_RUNTIME_DIR/sealab-apply.script
        if [ -e "$mark" ] && [ "$(${pkgs.coreutils}/bin/cat "$mark")" != ${units.apply} ]; then
          ${systemctl} --user --no-block restart sealab-apply.service
        else
          ${systemctl} --user --no-block start sealab-apply.service
        fi
      fi
    '';
  };
}
