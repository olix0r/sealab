# The module `services.sealab` for home-manager: the command, the images in the
# user's podman, the Linker and the Runner as units of the user, and a
# description of the root: its words, its volumes of directories, its
# services, and the realms below it with their daemons.
#
# The module names no service. A service is a daemon in a realm, and the
# description gives it as values: `nix/fragments.nix` holds some.
#
# A switch makes what the description states and the host lacks. It changes
# nothing that is there and removes nothing: the root has no text that
# `sealab realm apply` reads, so the module cannot compare.
#
# It installs no podman. Rootless podman needs `newuidmap` of the host with its
# file capabilities, which no package of a user holds. The units of `units/`
# and the Runner name the host's programs below `/usr/bin`, so this module is
# for a host that has them there, and NixOS is not one.
self:
{
  config,
  lib,
  pkgs,
  ...
}:
let
  inherit (lib) types mkOption;
  cfg = config.services.sealab;
  packages = self.packages.${pkgs.stdenv.hostPlatform.system};
  podman = "/usr/bin/podman";
  systemctl = "/usr/bin/systemctl";
  esc = lib.escapeShellArg;
  args = lib.concatMapStringsSep " " esc;
  fullName = image: "${image.imageName}:${image.imageTag}";

  # A service is written as the design of the service paths writes it: `/NAME`
  # is a name that a realm is given, and `./REALM/NAME` is a local name, which
  # leads down to a daemon. The commands of this version take a given name of
  # one part with no `/` before it, and a local name with no `./`.
  given =
    path:
    let
      name = lib.removePrefix "/" path;
    in
    if !lib.hasPrefix "/" path || name == "" || lib.hasInfix "/" name then
      throw "services.sealab: ${path}: a given name is `/NAME`, with one part"
    else
      name;
  local =
    path:
    if !lib.hasPrefix "./" path then
      throw "services.sealab: ${path}: a local name is `./REALM/NAME`"
    else
      lib.removePrefix "./" path;
  # A bind of a realm: `/NAME`, or `/NAME=/SOURCE` for a name of the maker
  # under another name.
  bound = entry: lib.concatMapStringsSep "=" given (lib.splitString "=" entry);

  listOfStr =
    description:
    mkOption {
      type = types.listOf types.str;
      default = [ ];
      inherit description;
    };

  daemonType = types.submodule {
    options = {
      image = mkOption {
        type = types.str;
        description = "The word of the realm for the image of each task.";
      };
      network = mkOption {
        type = types.nullOr types.str;
        default = null;
        description = "The word of the realm for the network of each task, or none.";
      };
      serve = listOfStr "The names that the daemon serves.";
      args = listOfStr "What the image runs.";
      cron = mkOption {
        type = types.nullOr types.str;
        default = null;
        description = "The times at which the daemon starts a task, as `sealab daemon new --cron` reads them.";
      };
    };
  };

  # The members of `sealab realm new`, each as that command reads it.
  realmType = types.submodule {
    options = {
      bind = listOfStr "Services that the maker lends, each as `/NAME` or `/NAME=/SOURCE`.";
      images = listOfStr "Words of images, each as `WORD` or `WORD=SOURCE`.";
      networks = listOfStr "Words of networks, each as `WORD` or `WORD=SOURCE`.";
      volumes = listOfStr "Volumes, each as `SOURCE:NAME` or `SOURCE:NAME:ro`.";
      memory = mkOption {
        type = types.nullOr types.str;
        default = null;
        description = "The memory limit of the realm, such as `2G`.";
      };
      directories = mkOption {
        type = types.attrsOf types.str;
        default = { };
        description = "Volumes that the realm owns, each of a directory of the host.";
      };
      services = mkOption {
        type = types.attrsOf types.str;
        default = { };
        description = "Services that the realm takes from below itself, each as `/NAME` with a local name, `./REALM/NAME`.";
      };
      daemons = mkOption {
        type = types.attrsOf daemonType;
        default = { };
        description = "The daemons of the realm.";
      };
      realms = mkOption {
        type = types.attrsOf realmType;
        default = { };
        description = "The realms directly below.";
      };
    };
  };

  # The calls for one realm, in the order that they need: the realm, the
  # volumes that it owns, its daemons, the realms below, and then its
  # services, which lead to what a realm below serves.
  realmCalls =
    path: realm:
    [
      "realm ${esc path} ${
        toString (
          lib.length (
            lib.unique (
              map (v: "--bind=${bound v}") realm.bind
              ++ map (v: "--image=${v}") realm.images
              ++ map (v: "--network=${v}") realm.networks
            )
          )
        )
      } ${
        args (
          lib.unique (
            map (v: "--bind=${bound v}") realm.bind
            ++ map (v: "--image=${v}") realm.images
            ++ map (v: "--network=${v}") realm.networks
            ++ map (v: "--volume=${v}") realm.volumes
          )
          ++ lib.optional (realm.memory != null) "--memory=${realm.memory}"
        )
      }"
    ]
    ++ lib.mapAttrsToList (name: dir: "directory ${esc name} ${esc dir} ${esc path}") realm.directories
    ++ lib.mapAttrsToList (
      name: daemon:
      "daemon ${esc path} ${esc name} ${
        args (
          lib.optional (daemon.network != null) "--network=${daemon.network}"
          ++ lib.optional (daemon.cron != null) "--cron=${daemon.cron}"
          ++ map (v: "--serve=${v}") daemon.serve
          ++ [ daemon.image ]
          ++ lib.optionals (daemon.args != [ ]) ([ "--" ] ++ daemon.args)
        )
      }"
    ) realm.daemons
    ++ lib.concatLists (
      lib.mapAttrsToList (name: below: realmCalls "${path}/${name}" below) realm.realms
    )
    ++ lib.mapAttrsToList (
      name: target: "service ${esc (given name)} ${esc (local target)} ${esc path}"
    ) realm.services;

  calls =
    lib.unique (
      map (image: "load ${fullName image} ${image}") ([ cfg.image ] ++ lib.attrValues cfg.images)
    )
    ++ [ "units" ]
    ++
      lib.optional (cfg.images != { } || cfg.networks != { })
        "words ${
          args (
            lib.mapAttrsToList (word: image: "--image=${word}=${fullName image}") cfg.images
            ++ lib.mapAttrsToList (word: source: "--network=${word}=${source}") cfg.networks
          )
        }"
    ++ lib.mapAttrsToList (name: dir: "directory ${esc name} ${esc dir}") cfg.directories
    ++ lib.concatLists (lib.mapAttrsToList realmCalls cfg.realms)
    ++ lib.mapAttrsToList (
      name: target: "service ${esc (given name)} ${esc (local target)}"
    ) cfg.services;
in
{
  options.services.sealab = {
    enable = lib.mkEnableOption "sealab, with the Linker and the Runner as units of the user";

    package = mkOption {
      type = types.package;
      default = packages.sealab;
      defaultText = lib.literalExpression "sealab.packages.\${system}.sealab";
      description = "The package of the command `sealab`.";
    };

    image = mkOption {
      type = types.package;
      default = packages.sealab-image;
      defaultText = lib.literalExpression "sealab.packages.\${system}.sealab-image";
      description = ''
        The image of the Linker and the Runner, as a program that writes the
        image to its standard output. The units name it `localhost/sealab:dev`.
      '';
    };

    images = mkOption {
      type = types.attrsOf types.package;
      default = { };
      description = ''
        The words of the root for images. Each value is a program that writes
        an image to its standard output, as `dockerTools.streamLayeredImage`
        makes one. The module gives the word `base`.
      '';
    };

    networks = mkOption {
      type = types.attrsOf types.str;
      default = { };
      example = {
        inet = "pasta:--map-guest-addr,none";
      };
      description = "The words of the root for networks, each with a source of the host.";
    };

    directories = mkOption {
      type = types.attrsOf types.str;
      default = { };
      description = ''
        Volumes that the host offers, each of a directory of the host. A
        directory is a path of the host and no path of the store: every user
        of the host reads the store, so no secret belongs there.
      '';
    };

    services = mkOption {
      type = types.attrsOf types.str;
      default = { };
      example = {
        "/anthropic" = "./svc/ant/anthropic";
      };
      description = "Services of the root, each as `/NAME` with a local name, `./REALM/NAME`, which leads down to the daemon that serves it.";
    };

    realms = mkOption {
      type = types.attrsOf realmType;
      default = { };
      description = "The realms directly below the root.";
    };
  };

  config = lib.mkIf cfg.enable {
    home.packages = [ cfg.package ];

    services.sealab.images.base = lib.mkDefault packages.base-image;

    xdg.configFile."containers/systemd/sealab-linker.container".source =
      ../units/sealab-linker.container;
    xdg.configFile."containers/systemd/sealab-runner.container".source =
      ../units/sealab-runner.container;

    home.activation.sealab = lib.hm.dag.entryAfter [ "reloadSystemd" ] ''
      sealab=${cfg.package}/bin/sealab
      sealabMarks="''${XDG_STATE_HOME:-$HOME/.local/state}/sealab-nix"
      sealabNew=

      # A mark holds the store path that an image came from, so that a switch
      # with no new image loads nothing and restarts nothing.
      sealab_load() {
        mark="$sealabMarks/$(printf %s "$1" | tr '/:' '__')"
        if [ "$(cat "$mark" 2>/dev/null)" = "$2" ] && ${podman} image exists "$1"; then
          return
        fi
        verboseEcho "sealab: loading $1"
        if [ -z "''${DRY_RUN:-}" ]; then
          "$2" 2>/dev/null | ${podman} load --quiet >/dev/null
          mkdir -p "$sealabMarks"
          printf %s "$2" > "$mark"
        fi
        sealabNew="$sealabNew $1 "
      }

      # systemd makes the two units from the files of Quadlet at a reload.
      # With a new image they start again, and a restart of the Runner ends
      # each task that a caller is attached to.
      sealab_units() {
        run ${systemctl} --user daemon-reload
        case "$sealabNew" in
          *" ${fullName cfg.image} "*) run ${systemctl} --user restart sealab-runner.service sealab-linker.service ;;
          *) run ${systemctl} --user start sealab-runner.service sealab-linker.service ;;
        esac
      }

      sealab_words() { run $sealab realm bind "$@" >/dev/null; }

      # directory NAME DIR [REALM]: a volume of a directory, which the host
      # offers, or which REALM owns.
      sealab_directory() {
        name=$1 dir=$2
        if [ -n "''${3:-}" ]; then set -- --realm "$3"; else set --; fi
        $sealab volume show "$@" "$name" >/dev/null 2>&1 || run $sealab volume new "$@" --dir "$dir" "$name" >/dev/null
      }

      # realm PATH N FLAG...: the first N flags only add names and words. A
      # realm that is there takes those alone, which the Linker accepts while
      # tasks run, and keeps its volumes and its limits as they are.
      sealab_realm() {
        path=$1 adds=$2
        shift 2
        if $sealab realm show "$path" >/dev/null 2>&1; then
          if [ "$adds" -gt 0 ]; then
            run $sealab realm bind "''${@:1:$adds}" "$path" >/dev/null
          fi
        else
          run $sealab realm new "$@" "$path" >/dev/null
        fi
      }

      sealab_daemon() {
        path=$1 name=$2
        shift 2
        $sealab daemon show --realm "$path" "$name" >/dev/null 2>&1 || run $sealab daemon new --realm "$path" "$name" "$@" >/dev/null
      }

      # service NAME TARGET [REALM]: a path leads nowhere until the daemon at
      # its end is made, so the call has ten tries, a second apart. A realm
      # that holds the name already keeps it, whatever its path.
      sealab_service() {
        if [ -n "''${DRY_RUN:-}" ]; then
          run $sealab realm bind --bind "$1=$2" ''${3:+"$3"}
          return
        fi
        tries=0
        while :; do
          if refusal=$($sealab realm bind --bind "$1=$2" ''${3:+"$3"} 2>&1 >/dev/null); then
            return
          fi
          case "$refusal" in
            *already_exists*) return ;;
          esac
          tries=$((tries + 1))
          if [ "$tries" -ge 10 ]; then
            errorEcho "$refusal"
            return 1
          fi
          sleep 1
        done
      }

      ${lib.concatMapStringsSep "\n      " (call: "sealab_${call}") calls}
    '';
  };
}
