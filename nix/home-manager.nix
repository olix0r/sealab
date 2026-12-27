# The module `services.sealab` for home-manager: the command, the Linker and
# the Runner as units of the user, their images in the user's podman, and a
# description of the root (`nix/options.nix`).
#
# A switch places files and does no work. The unit `sealab-apply.service` of
# the user does the work (`nix/units.nix`): home-manager starts it when a
# switch changed it, and the user manager starts it at a boot.
#
# Before a switch changes anything, it asks the new `sealab` whether its
# Linker can start on this host, and stops when it cannot.
#
# It installs no podman: `services.sealab.hostPrograms` names the directory
# of the host that holds it.
#
# With `services.sealab.skill`, it also places the skill of Claude Code in
# the home, with a paragraph on this install. The guide of `sealab skill`
# is the same for each install, so an agent of the host has no other way
# to know that Nix states this one.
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

  textOrNone =
    example: description:
    lib.mkOption {
      type = lib.types.nullOr lib.types.str;
      default = null;
      inherit example description;
    };

  # The skill holds each line that `sealab skill setup` of the package
  # writes, but the comment that names that command, so its front matter
  # and its pointer to the guide are those of the installed binary. The
  # paragraph follows. Each of its sentences keeps an agent from an act
  # that a switch does not do, or that ends its unit with an error
  # (`docs/reference/install.md`, "What a switch does, and what it leaves").
  paragraph = pkgs.writeText "sealab-skill-nix.md" ''
    <!-- Placed by the module `services.sealab` of home-manager. "sealab skill setup" and "sealab skill remove" refuse this file: the options `services.sealab.skill` place and remove it. -->

    ## This sealab is stated in Nix

    home-manager installs this sealab.
    The file `${cfg.skill.description}`, or a file that it imports, states it under `services.sealab`: realms, daemons, services and images.
    You are on the host, where a person reads you: say what you changed in that file.

    - For a change that must stay, change that file, and then run `${cfg.skill.switch}`.
    - The switch ends with the status 0 also when its work failed. After each switch, `systemctl --user is-active sealab-apply` must print `active`; else `journalctl --user -u sealab-apply -n 40` holds the cause.
    - A switch makes what the host lacks. It removes nothing that the file no longer states, and a realm, a daemon or a volume that is there stays as it is: no new limit, mount or argument reaches it. For one that is there, state the change and also make it by a command where one can, as `sealab realm bind REALM --memory 4G` sets a limit.
    - Make by a `sealab` command alone what need not stay. Do not state a realm that a command made: a switch ends with an error at a stated realm that it did not make.
    - Do not install a program in a task, and do not give a realm a network to fetch one. A tool is a package of nixpkgs in an image.
    - For a tool, state an image under a new word, add the word to the `images` of the realm, and switch: `services.sealab.images.WORD = sealab.lib.shellImage { name = "sealab-WORD"; shell = pkgs.mkShell { packages = [ pkgs.ffmpeg ]; }; };`. Or add the package to the shell of an image that the file already states so. Do not state another image for a word that is there, such as `base` or `agent`: the word keeps its old source.
    - Such an image holds the programs of the packages that the shell names, and not the shell's variables, its hook or a C compiler. A task of it runs one of the programs, or an agent that has them.
    - On the host, a `sealab task` or `sealab daemon` command names its realm with `--realm NAME`, and `sealab realm list` names the realms.
  '';
  skill = pkgs.runCommand "sealab-skill" { } ''
    HOME=$PWD ${cfg.package}/bin/sealab skill setup >/dev/null
    grep -v '^<!--' .claude/skills/sealab/SKILL.md > $out
    echo >> $out
    cat ${paragraph} >> $out
  '';

  # A value stands between backticks in the skill.
  plain = value: value == null || (!lib.hasInfix "`" value && !lib.hasInfix "\n" value);
in
{
  imports = [ (import ./options.nix self) ];

  options.services.sealab.skill = {
    description = textOrNone "/home/me/home/flake.nix" ''
      The file of the host that states this sealab, as an agent of the host
      opens it: an absolute path, and no path of the store. With it and
      `switch`, the module places the skill
      `~/.claude/skills/sealab/SKILL.md`: what `sealab skill setup` writes,
      and a paragraph that names this file and the command.
    '';
    switch = textOrNone "home-manager switch --flake /home/me/home#me" ''
      The command that an agent of the host runs after a change of
      `description`, so that the host has the change.
    '';
  };

  config = lib.mkIf cfg.enable {
    assertions = units.assertions ++ [
      {
        assertion = (cfg.skill.description == null) == (cfg.skill.switch == null);
        message = "services.sealab.skill: state `description` and `switch` together, or neither.";
      }
      {
        assertion =
          cfg.skill.description == null
          || (
            lib.hasPrefix "/" cfg.skill.description
            && !lib.hasPrefix "${builtins.storeDir}/" cfg.skill.description
          );
        message = "services.sealab.skill.description: the file is an absolute path of the host, and no path of the store, which no agent can change.";
      }
      {
        assertion = plain cfg.skill.description && plain cfg.skill.switch;
        message = "services.sealab.skill: a value holds no backtick and no new line.";
      }
    ];

    home.file.".claude/skills/sealab/SKILL.md" = lib.mkIf (cfg.skill.description != null) {
      source = skill;
    };

    home.packages = [ cfg.package ];

    # Before "writeBoundary", after which the switch changes things. A check
    # that only reads, so a dry run runs it too. An activation can lack
    # XDG_RUNTIME_DIR, as that of home-manager as a module of NixOS does.
    home.activation.sealabCheck = lib.hm.dag.entryBefore [ "writeBoundary" ] ''
      ${cfg.package}/bin/sealab linker --check \
        --state ${lib.escapeShellArg "${config.xdg.stateHome}/sealab/state"} \
        --services "''${XDG_RUNTIME_DIR:-/run/user/$(${pkgs.coreutils}/bin/id -u)}/sealab/services"
    '';

    services.sealab.images.base =
      lib.mkDefault
        self.packages.${pkgs.stdenv.hostPlatform.system}.base-image;

    xdg.configFile."containers/systemd/sealab-linker.container".source = units.linker;
    xdg.configFile."containers/systemd/sealab-runner.container".source = units.runner;
    xdg.configFile."containers/systemd/${units.telemetryUnit}.container" = lib.mkIf cfg.telemetry.enable {
      source = units.telemetry;
    };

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
