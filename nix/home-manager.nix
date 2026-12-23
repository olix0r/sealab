# The module `services.sealab` for home-manager: the command, the images in the
# user's podman, the Linker and the Runner as units of the user, the words of
# the root's images, and the inference service of a provider.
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
  cfg = config.services.sealab;
  packages = self.packages.${pkgs.stdenv.hostPlatform.system};
  podman = "/usr/bin/podman";
  systemctl = "/usr/bin/systemctl";
  fullName = image: "${image.imageName}:${image.imageTag}";
  anthropic = cfg.models.anthropic;
  anthropicImage = packages.svc-anthropic-image;
  # The unit of the service, as `sealab host unit` prints it.
  anthropicUnit = pkgs.runCommand "sealab-svc-anthropic.container" { } ''
    ${cfg.package}/bin/sealab host unit anthropic --image ${fullName anthropicImage} \
      --secret ${lib.escapeShellArg anthropic.secret} --network > $out
  '';
  # Each line: the full name of an image and the program that writes it.
  loads = lib.concatMapStringsSep "\n" (image: "load ${fullName image} ${image}") (
    [ cfg.image ] ++ lib.optional anthropic.enable anthropicImage ++ lib.attrValues cfg.images
  );
  binds = lib.concatStringsSep " " (
    lib.mapAttrsToList (word: image: "--image ${word}=${fullName image}") cfg.images
  );
in
{
  options.services.sealab = {
    enable = lib.mkEnableOption "sealab, with the Linker and the Runner as units of the user";

    package = lib.mkOption {
      type = lib.types.package;
      default = packages.sealab;
      defaultText = lib.literalExpression "sealab.packages.\${system}.sealab";
      description = "The package of the command `sealab`.";
    };

    image = lib.mkOption {
      type = lib.types.package;
      default = packages.sealab-image;
      defaultText = lib.literalExpression "sealab.packages.\${system}.sealab-image";
      description = ''
        The image of the Linker and the Runner, as a program that writes the
        image to its standard output. The units name it `localhost/sealab:dev`.
      '';
    };

    images = lib.mkOption {
      type = lib.types.attrsOf lib.types.package;
      default = { };
      description = ''
        The images that the root holds. Each name is the word of the root, and
        each value is a program that writes an image to its standard output,
        as `dockerTools.streamLayeredImage` makes one. The module gives the
        word `base`, and with the service `anthropic` the word `claude`.
      '';
    };

    models.anthropic = {
      enable = lib.mkEnableOption "the inference service `anthropic`, a unit of the user that holds the key";

      secret = lib.mkOption {
        type = lib.types.str;
        example = "/home/me/.config/sealab/secrets/anthropic";
        description = ''
          The directory that holds the key in the file `key`, with the mode
          0700 and the file 0600. It is a path of the host and no path of the
          store: every user of the host reads the store.
        '';
      };
    };
  };

  config = lib.mkIf cfg.enable {
    home.packages = [ cfg.package ];

    services.sealab.images = {
      base = lib.mkDefault packages.base-image;
    }
    // lib.optionalAttrs anthropic.enable {
      claude = lib.mkDefault packages.claude-image;
    };

    xdg.configFile."containers/systemd/sealab-svc-anthropic.container" = lib.mkIf anthropic.enable {
      source = anthropicUnit;
    };

    xdg.configFile."containers/systemd/sealab-linker.container".source =
      ../units/sealab-linker.container;
    xdg.configFile."containers/systemd/sealab-runner.container".source =
      ../units/sealab-runner.container;

    home.activation.sealab = lib.hm.dag.entryAfter [ "reloadSystemd" ] ''
      sealabMarks="''${XDG_STATE_HOME:-$HOME/.local/state}/sealab-nix"
      sealabNew=
      # A mark holds the store path that an image came from, so that a switch
      # with no new image loads nothing and restarts nothing.
      load() {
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
      ${loads}

      # systemd makes the two units from the files of Quadlet at a reload.
      run ${systemctl} --user daemon-reload
      # A unit whose image is new starts again, and another unit only starts.
      # A restart of the Runner ends each task that a caller is attached to.
      startOrRestart() {
        image=$1
        shift
        case "$sealabNew" in
          *" $image "*) run ${systemctl} --user restart "$@" ;;
          *) run ${systemctl} --user start "$@" ;;
        esac
      }
      startOrRestart ${fullName cfg.image} sealab-runner.service sealab-linker.service
      ${lib.optionalString anthropic.enable "startOrRestart ${fullName anthropicImage} sealab-svc-anthropic.service"}
      ${lib.optionalString (cfg.images != { }) ''
        run ${cfg.package}/bin/sealab realm bind ${binds} >/dev/null
      ''}
    '';
  };
}
