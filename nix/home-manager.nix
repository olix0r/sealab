# The module `services.sealab` for home-manager: the command, the images in the
# user's podman, the Linker and the Runner as units of the user, and a
# description of the root: its words, its volumes of directories, its
# services, and the realms below it with their daemons.
#
# The module names no service. A service is a daemon in a realm, and the
# description gives it as values: `nix/fragments.nix` holds some.
#
# A switch makes what the description states and the host lacks, by the
# functions of `nix/activate.sh`. It does not compare a realm, a daemon or a
# volume that is there with the description, and it removes nothing. A realm
# of a stated name that the module did not make ends the switch.
#
# Each value of the description is in the activation script, which is in the
# store, and every user of the host reads the store. A secret goes in a
# directory of the host, and never in an argument or a variable.
#
# It installs no podman. Rootless podman needs `newuidmap` of the host with its
# file capabilities, which no package of a user holds. The units of `units/`
# and the Runner name programs of the host below `/usr/bin`, so this module is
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
  esc = lib.escapeShellArg;
  args = lib.concatMapStringsSep " " esc;
  fullName = image: "${image.imageName}:${image.imageTag}";
  rootImages = [ cfg.image ] ++ lib.attrValues cfg.images;

  # A service is written as the design of the service paths writes it: `/NAME`
  # is a name that a realm is given, and `./REALM/NAME` is a local name, which
  # leads down to a daemon. The commands of this version take a given name of
  # one part with no `/` before it, and a local name with no `./`. They read a
  # source with no `/` as a name of the maker, so a local name has two parts
  # or more here.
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
    let
      name = lib.removePrefix "./" path;
    in
    if !lib.hasPrefix "./" path || !lib.hasInfix "/" name then
      throw "services.sealab: ${path}: a local name is `./REALM/NAME`, with two parts or more"
    else
      name;
  # A bind of a realm: `/NAME`, or `/NAME=/SOURCE` for a service of the maker
  # under another name.
  bound =
    entry:
    let
      sides = lib.splitString "=" entry;
    in
    if lib.length sides > 2 then
      throw "services.sealab: ${entry}: a bind is `/NAME` or `/NAME=/SOURCE`"
    else
      lib.concatMapStringsSep "=" given sides;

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
      network = strOrNone "The word of the realm for the network of each task, or none.";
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
      bind = listOfStr "Services that the maker lends, each as `/NAME` or `/NAME=/SOURCE`.";
      images = listOfStr "Words of images, each as `WORD` or `WORD=SOURCE`.";
      networks = listOfStr "Words of networks, each as `WORD` or `WORD=SOURCE`.";
      devices = listOfStr "Words of devices, each as `WORD` or `WORD=SOURCE`.";
      volumes = listOfStr "Volumes, each as `SOURCE:NAME` or `SOURCE:NAME:ro`.";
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

  # Every stated realm with its path, parents first.
  realmsBelow =
    prefix: realms:
    lib.concatLists (
      lib.mapAttrsToList (
        name: realm:
        let
          path = prefix + name;
        in
        [
          {
            inherit path realm;
          }
        ]
        ++ realmsBelow "${path}/" realm.realms
      ) realms
    );
  stated = realmsBelow "" cfg.realms;

  # The first pass makes each realm with what it holds but the services of
  # its maker, then the volumes that it owns, then its daemons.
  make =
    { path, realm }:
    [
      "realm ${esc path} ${
        args (
          lib.unique (
            map (v: "--image=${v}") realm.images
            ++ map (v: "--network=${v}") realm.networks
            ++ map (v: "--device=${v}") realm.devices
            ++ map (v: "--volume=${v}") realm.volumes
          )
          ++ lib.mapAttrsToList (key: value: "--env=${key}=${value}") realm.env
          ++ lib.optional (realm.workdir != null) "--workdir=${realm.workdir}"
          ++ lib.optional (realm.memory != null) "--memory=${realm.memory}"
          ++ lib.optional (realm.processes != null) "--processes=${toString realm.processes}"
          ++ lib.optional (realm.cpus != null) "--cpus=${realm.cpus}"
        )
      }"
    ]
    ++ lib.mapAttrsToList (name: dir: "directory ${esc name} ${esc dir} ${esc path}") realm.directories
    ++ lib.mapAttrsToList (
      name: daemon:
      "daemon ${esc path} ${esc name} ${
        args (
          lib.optional (daemon.network != null) "--network=${daemon.network}"
          ++ map (v: "--device=${v}") daemon.devices
          ++ lib.optional (daemon.cron != null) "--cron=${daemon.cron}"
          ++ map (v: "--serve=${v}") daemon.serve
          ++ lib.mapAttrsToList (key: value: "--env=${key}=${value}") daemon.env
          ++ lib.optional (daemon.workdir != null) "--workdir=${daemon.workdir}"
          ++ [ daemon.image ]
          ++ lib.optionals (daemon.args != [ ]) ([ "--" ] ++ daemon.args)
        )
      }"
    ) realm.daemons;

  # The second pass gives each realm the services from below it, the lowest
  # realm first, because a path may lead through a service of a realm below.
  take =
    { path, realm }:
    lib.mapAttrsToList (
      name: target: "service ${esc (given name)} ${esc (local target)} ${esc path}"
    ) realm.services;

  # The third pass gives each realm the services of its maker, parents first.
  # They come last, because a maker has a service only after the second pass.
  lend =
    { path, realm }:
    lib.optional (realm.bind != [ ]) "bind ${esc path} ${args (lib.unique (map bound realm.bind))}";

  calls =
    lib.unique (map (image: "load ${esc (fullName image)} ${image}") rootImages)
    ++ [
      "units ${esc (fullName cfg.image)} ${../units/sealab-linker.container} ${../units/sealab-runner.container}"
    ]
    ++ lib.mapAttrsToList (word: image: "word image ${esc word} ${esc (fullName image)}") cfg.images
    ++ lib.mapAttrsToList (word: source: "word network ${esc word} ${esc source}") cfg.networks
    ++ lib.mapAttrsToList (word: source: "word device ${esc word} ${esc source}") cfg.devices
    ++ lib.mapAttrsToList (name: dir: "directory ${esc name} ${esc dir}") cfg.directories
    ++ lib.concatMap make stated
    ++ lib.concatMap take (lib.reverseList stated)
    ++ lib.mapAttrsToList (
      name: target: "service ${esc (given name)} ${esc (local target)}"
    ) cfg.services
    ++ lib.concatMap lend stated;

  directories =
    lib.attrValues cfg.directories ++ lib.concatMap (r: lib.attrValues r.realm.directories) stated;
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
        "/anthropic" = "./svc/anthropic/anthropic";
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
    assertions = [
      {
        assertion = lib.all (
          dir: lib.hasPrefix "/" dir && !lib.hasPrefix builtins.storeDir dir
        ) directories;
        message = "services.sealab: a directory of a volume is an absolute path of the host, and no path of the store.";
      }
      {
        # Two packages under one name would each replace the other at a switch.
        assertion =
          lib.length (lib.unique (map fullName rootImages))
          == lib.length (lib.unique (map toString rootImages));
        message = "services.sealab: two images of the description have one name.";
      }
    ];

    home.packages = [ cfg.package ];

    services.sealab.images.base = lib.mkDefault packages.base-image;

    xdg.configFile."containers/systemd/sealab-linker.container".source =
      ../units/sealab-linker.container;
    xdg.configFile."containers/systemd/sealab-runner.container".source =
      ../units/sealab-runner.container;

    home.activation.sealab = lib.hm.dag.entryAfter [ "reloadSystemd" ] ''
      sealab=${cfg.package}/bin/sealab
      sealabPodman=/usr/bin/podman
      sealabSystemctl=/usr/bin/systemctl
      sealabJq=${pkgs.jq}/bin/jq
      source ${./activate.sh}

      ${lib.concatMapStringsSep "\n      " (call: "sealab_${call}") calls}
    '';
  };
}
