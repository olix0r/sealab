# The options `services.sealab`, which the module of home-manager and the
# module of NixOS both read: the package, the images, and a description of
# the root with its words, its volumes of directories, its services, and the
# realms below it with their daemons.
#
# The description names no service. A service is a daemon in a realm, and the
# description gives it as values: `nix/fragments.nix` holds some.
self:
{
  config,
  lib,
  pkgs,
  ...
}:
let
  inherit (lib) types mkOption;
  packages = self.packages.${pkgs.stdenv.hostPlatform.system};
  harnesses = config.services.sealab.harnesses;

  listOfStr =
    description:
    mkOption {
      type = types.listOf types.str;
      default = [ ];
      inherit description;
    };
  strOrNone =
    description:
    mkOption {
      type = types.nullOr types.str;
      default = null;
      inherit description;
    };
  variables = mkOption {
    type = types.attrsOf types.str;
    default = { };
    description = "Environment variables. A value is in the store, which every user of the host reads.";
  };

  daemonType = types.submodule {
    options = {
      image = mkOption {
        type = types.str;
        description = "The word of the realm for the image of each task.";
      };
      network = strOrNone "The word of the realm for the network of each task. With none, a task has the tethers of its realm, or no network when the realm holds none.";
      devices = listOfStr "The words of the realm for the devices of each task.";
      serve = listOfStr "The names that the daemon serves, each of one part.";
      args = listOfStr "What the image runs. An argument is in the store, which every user of the host reads.";
      env = variables;
      workdir = strOrNone "The directory where each task starts.";
      cron = strOrNone "The times at which the daemon starts a task, as `sealab daemon new --cron` reads them.";
    };
  };

  # The members of `sealab realm new`. A word and a volume are as that
  # command reads them, and a service is a path.
  realmType = types.submodule {
    options = {
      bind = listOfStr "Services that the maker lends, each as `/PATH` or `/PATH=/SOURCE`, where a path has one part or more, such as `/sys/task`.";
      images = listOfStr "Words of images, each as `WORD` or `WORD=SOURCE`.";
      networks = listOfStr "Words of networks, each as `WORD` or `WORD=SOURCE`.";
      devices = listOfStr "Words of devices, each as `WORD` or `WORD=SOURCE`.";
      tethers = listOfStr "Tethers of the maker, each as `/PATH` or `/PATH=/SOURCE`. A task of the realm whose start names no network reaches what they lead to, and nothing else.";
      volumes = listOfStr "Volumes, each as `SOURCE:NAME` or `SOURCE:NAME:ro`.";
      # A realm has no attributes. The option is here so that a description
      # that sets it gets the assertion of `units.nix`, which says why.
      # Its type merges each definition to one value, so that two modules
      # that set it on one realm get the assertion too, and no error of the
      # merge.
      attrs = mkOption {
        type = types.nullOr (
          lib.mkOptionType {
            name = "removed";
            merge = _: _: true;
          }
        );
        default = null;
        visible = false;
      };
      env = variables;
      workdir = strOrNone "The directory where a task of the realm starts.";
      memory = strOrNone "The memory limit of the realm, such as `2G`.";
      processes = mkOption {
        type = types.nullOr types.ints.positive;
        default = null;
        description = "The limit on processes and threads of the realm.";
      };
      cpus = strOrNone "The bound on CPU of the realm, in cores, such as `0.5`.";
      directories = mkOption {
        type = types.attrsOf types.str;
        default = { };
        description = "Volumes that the realm owns, each of a directory of the host.";
      };
      services = mkOption {
        type = types.attrsOf types.str;
        default = { };
        description = "Services that the realm takes from below itself, each as `/PATH` with a local path of two parts or more, `./REALM/NAME`.";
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
in
{
  imports = [
    (lib.mkRenamedOptionModule [ "services" "sealab" "rasta" ] [ "services" "sealab" "tetherPackage" ])
  ];

  options.services.sealab = {
    enable = lib.mkEnableOption "sealab, with the Linker and the Runner as units of a user";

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

    sealabImage = mkOption {
      type = types.bool;
      default = false;
      description = ''
        Whether the Runner has the flag `--sealab-image` with the image of
        `image`, `localhost/sealab:dev`. Each task then gets that image at
        `/run/sealab-bin`, and the proxy there starts the program of the
        task's own image, which needs no part of sealab.
      '';
    };

    caFile = strOrNone ''
      The host's bundle of certificate authorities, which a task with a network or with tethers gets: the Runner's flag `--ca-file`.
      With null, the Runner has no such flag and takes `/etc/ssl/certs/ca-certificates.crt`. With `""`, no task gets a bundle.
    '';

    telemetry.enable = mkOption {
      type = types.bool;
      default = true;
      description = ''
        Whether the host runs telemetry, the third unit of the system beside
        the Linker and the Runner. It takes the Linker's span of each
        connection and the servers' spans of their calls, and `sealab top`
        reads the tokens of the model calls from it. Without it, the root
        holds no `/telemetry`.
      '';
    };

    telemetry.image = mkOption {
      type = types.package;
      default = packages.svc-telemetry-image;
      defaultText = lib.literalExpression "sealab.packages.\${system}.svc-telemetry-image";
      description = ''
        The image of the telemetry service, as a program that writes the
        image to its standard output. Its unit names it
        `localhost/sealab-svc-telemetry:dev`.
      '';
    };

    tetherPackage = mkOption {
      type = types.package;
      default = packages.sealab-tether;
      defaultText = lib.literalExpression "sealab.packages.\${system}.sealab-tether";
      description = ''
        The package of `sealab-tether`, with `bin/sealab-tether`, which writes
        the log of each task and makes the network of a task with tethers.
        The package holds the `nft` and the `ip` that `sealab-tether` runs.
      '';
    };

    runscPackage = mkOption {
      type = types.nullOr types.package;
      default = null;
      example = lib.literalExpression "pkgs.gvisor";
      description = ''
        The package of gVisor's `runsc`, with `bin/runsc`, under which each
        task under `sandbox` runs. With null, the Runner has no `runsc`, and
        sealab refuses `sandbox`.
      '';
    };

    hostPrograms = mkOption {
      type = types.str;
      default = "/usr/bin";
      example = "/run/current-system/sw/bin";
      description = ''
        The directory of the host that holds `podman`, `systemctl`,
        `systemd-cat`, `mkdir`, `rm`, `timeout` and `systemd-creds`. The units
        name each program there by its full path. Rootless podman needs `newuidmap` of the host, so
        podman is a program of the host and no package of this module.
      '';
    };

    images = mkOption {
      # Two fragments, or two uses of one, may state one word with one
      # package: equal values are one value. Nix compares two packages by
      # their path in the store alone, and the module reads the name and
      # the tag of an image, so those are compared too.
      type = types.attrsOf (
        types.package
        // {
          merge =
            loc: defs:
            let
              first = (lib.head defs).value;
              same =
                def:
                def.value == first
                && (def.value.imageName or null) == (first.imageName or null)
                && (def.value.imageTag or null) == (first.imageTag or null);
            in
            if lib.all same defs then
              first
            else
              throw "The option `${lib.showOption loc}` has values that differ, in ${lib.showFiles (map (def: def.file) defs)}.";
        }
      );
      default = { };
      # An image of the agents holds the harnesses that the description
      # states. With none stated, it is as its package builds it.
      apply = lib.mapAttrs (
        word: image:
        if harnesses != [ ] && image ? withHarnesses then image.withHarnesses harnesses else image
      );
      description = ''
        The words of the root for images. Each value is a program that writes
        an image to its standard output, as `dockerTools.streamLayeredImage`
        makes one, with a name that begins with a host and with a stated
        `tag`. With no tag, each build has a new name, and the word stays at
        the old one. The module gives the word `base`.
      '';
    };

    harnesses = mkOption {
      type = types.listOf (
        types.enum [
          "claude"
          "codex"
          "agy"
        ]
      );
      default = [ ];
      description = ''
        The harnesses that each image of the agents of the description holds:
        the package `agent-image`, the package `work-image`, the package
        `dev-image`, and an image of `sealab.lib.shellImage`. A fragment of
        an inference service states its own, so the images follow the
        services: `claude` with `anthropic`, `codex` with `openai`, and `agy`
        with `antigravity`. With none stated, an image holds what its package
        builds: all three for `dev-image`, and `claude` for each other image
        unless its call of `sealab.lib.shellImage` names others.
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

    tethers = mkOption {
      type = types.attrsOf types.str;
      default = { };
      example = {
        "/net/api" = "out tls to api.example.com:443";
      };
      description = ''
        The tethers of the root, each a path with its rules, with `;` between
        two rules.
      '';
    };

    devices = mkOption {
      type = types.attrsOf types.str;
      default = { };
      example = {
        gpu = "nvidia.com/gpu=0";
      };
      description = "The words of the root for devices, each with a source of the host.";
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
        "/svc/anthropic" = "./svc/anthropic/anthropic";
      };
      description = "Services of the root, each as `/PATH` with a local path, `./REALM/NAME`, which leads down to the daemon that serves it.";
    };

    realms = mkOption {
      type = types.attrsOf realmType;
      default = { };
      description = "The realms directly below the root.";
    };
  };
}
