# What the two modules place for one user, from the options of
# `nix/options.nix`: the unit files of the Linker and the Runner for Quadlet,
# and the script of the unit `sealab-apply.service`, which does the work.
#
# A module does no work at a switch. It places these files, and the unit
# does the work when the user manager starts it: at a boot, and when a
# switch changed its script. In this order, by the functions of
# `nix/switch.sh`:
#
# - It loads each image whose package changed. A load that fails ends the
#   unit, and the Linker and the Runner that run stay.
# - It starts the Linker and the Runner, or starts them again when their
#   image or the text of a unit file is new. Nothing else starts the two.
# - It gives the root its words, and makes what the description states. It
#   does not bring a realm, a daemon or a volume that is there to the
#   description, and it removes nothing. A realm of a stated name that it
#   did not make ends it with an error.
#
# The last step does by calls of the host what `sealab realm apply` does for
# the inside of a realm from a text, because the host has no text for its
# root.
#
# Each value of the description is in a script of the store, and every user
# of the host reads the store. A secret goes in a directory of the host, and
# never in an argument or a variable.
self:
{
  lib,
  pkgs,
  cfg,
  # Whether the unit places the unit files of Quadlet in the user's home
  # itself. A module that places them by other means says no.
  place ? false,
}:
let
  esc = lib.escapeShellArg;
  args = lib.concatMapStringsSep " " esc;
  fullName = image: "${image.imageName}:${image.imageTag}";
  rootImages = [ cfg.image ] ++ lib.attrValues cfg.images;
  hostProgram = program: "${cfg.hostPrograms}/${program}";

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

  # A realm is made with what it holds but the services of its maker, and
  # then the volumes that it owns.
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
    ++ lib.mapAttrsToList (name: dir: "directory ${esc name} ${esc dir} ${esc path}") realm.directories;

  # The calls of the queue (`nix/switch.sh`, `sealab_settle`). The binds
  # and the services of every realm stand before the daemons, because a
  # daemon waits only for a call that the queue has tried.
  lend =
    { path, realm }:
    lib.optional (
      realm.bind != [ ]
    ) "later bind ${esc path} ${args (lib.unique (map bound realm.bind))}";
  daemons =
    { path, realm }:
    lib.mapAttrsToList (
      name: daemon:
      "later daemon ${esc path} ${esc name} ${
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
  take =
    { path, realm }:
    lib.mapAttrsToList (
      name: target: "later service ${esc (given name)} ${esc (local target)} ${esc path}"
    ) realm.services;

  # The calls of the unit. Each image is loaded before the two units start
  # again, so a load that fails changes nothing that runs.
  calls =
    lib.unique (map (image: "load ${esc (fullName image)} ${image}") rootImages)
    ++ lib.optional place ''place "''${XDG_CONFIG_HOME:-$HOME/.config}/containers/systemd" sealab-linker.container ${linker} sealab-runner.container ${runner}''
    ++ [ "units ${esc (fullName cfg.image)} ${unitsKey}" ]
    ++ lib.mapAttrsToList (word: image: "word image ${esc word} ${esc (fullName image)}") cfg.images
    ++ lib.mapAttrsToList (word: source: "word network ${esc word} ${esc source}") cfg.networks
    ++ lib.mapAttrsToList (word: source: "word device ${esc word} ${esc source}") cfg.devices
    ++ lib.mapAttrsToList (name: dir: "directory ${esc name} ${esc dir}") cfg.directories
    ++ lib.concatMap make stated
    ++ lib.concatMap take (lib.reverseList stated)
    ++ lib.mapAttrsToList (
      name: target: "later service ${esc (given name)} ${esc (local target)}"
    ) cfg.services
    ++ lib.concatMap lend stated
    ++ lib.concatMap daemons stated
    ++ [ "settle" ];

  directories =
    lib.attrValues cfg.directories ++ lib.concatMap (r: lib.attrValues r.realm.directories) stated;

  # The text of a unit file of `units/`, with the programs of the host at
  # their paths, and with no target that wants the unit: the unit
  # `sealab-apply.service` alone starts it, after it loaded its image. A
  # unit that a boot starts first has no image at a first boot, and it then
  # fails again and again while podman looks for the image elsewhere.
  unitText =
    name: changes:
    let
      text = builtins.readFile (../units + "/${name}");
      from = [
        "/usr/bin/mkdir "
        "\n[Install]\nWantedBy=default.target\n"
      ]
      ++ lib.attrNames changes;
      to = [
        "${hostProgram "mkdir"} "
        ""
      ]
      ++ lib.attrValues changes;
      changed = lib.replaceStrings from to text;
    in
    assert lib.all (part: lib.hasInfix part text) from;
    # A program that a unit file names at another path would not be there.
    assert cfg.hostPrograms == "/usr/bin" || !lib.hasInfix "/usr/bin/" changed;
    changed;

  # A host with its programs in `/usr/bin` has the Runner's own defaults.
  runnerFlags = lib.optionalString (cfg.hostPrograms != "/usr/bin") (
    lib.concatMapStrings (program: "--${program} ${hostProgram program} ") [
      "podman"
      "systemd-cat"
      "cat"
      "journalctl"
    ]
  );

  linkerText = unitText "sealab-linker.container" { };
  runnerText = unitText "sealab-runner.container" {
    "Exec=runner " = "Exec=runner ${runnerFlags}";
  };
  # The two units start again when this changes, and not when a path of the
  # store changes that holds the same text.
  unitsKey = builtins.hashString "sha256" (linkerText + runnerText);
  linker = pkgs.writeText "sealab-linker.container" linkerText;
  runner = pkgs.writeText "sealab-runner.container" runnerText;
in
rec {
  assertions = [
    {
      assertion = lib.hasPrefix "/" cfg.hostPrograms;
      message = "services.sealab.hostPrograms: the directory is an absolute path of the host.";
    }
    {
      assertion = lib.all (
        dir: lib.hasPrefix "/" dir && !lib.hasPrefix "${builtins.storeDir}/" dir
      ) directories;
      message = "services.sealab: a directory of a volume is an absolute path of the host, and no path of the store.";
    }
    {
      # The units name this image, and no option changes them.
      assertion = fullName cfg.image == "localhost/sealab:dev";
      message = "services.sealab.image: the units run the image `localhost/sealab:dev`, and this package has another name.";
    }
    {
      # The Linker takes a full name of an image, with its host.
      assertion = lib.all (
        image:
        let
          host = lib.head (lib.splitString "/" image.imageName);
        in
        lib.hasInfix "/" image.imageName
        && (host == "localhost" || lib.hasInfix "." host || lib.hasInfix ":" host)
      ) rootImages;
      message = "services.sealab.images: the name of an image begins with a host, as in `localhost/NAME`.";
    }
    {
      # Two packages under one name would each replace the other at a switch.
      assertion =
        lib.length (lib.unique (map fullName rootImages))
        == lib.length (lib.unique (map toString rootImages));
      message = "services.sealab: two images of the description have one name.";
    }
  ];

  inherit linker runner;

  # At its start the script writes its own path in the runtime directory.
  # The module of NixOS reads it to know which script ran last: another path
  # there than that of the configuration means that the unit must start
  # again, also while it runs.
  apply = pkgs.writeShellScript "sealab-apply" ''
    set -eu -o pipefail
    export PATH=${lib.makeBinPath [ pkgs.coreutils ]}:$PATH
    printf %s "$0" > "$XDG_RUNTIME_DIR/sealab-apply.script"
    sealab=${cfg.package}/bin/sealab
    sealabPodman=${hostProgram "podman"}
    sealabSystemctl=${hostProgram "systemctl"}
    sealabJq=${pkgs.jq}/bin/jq
    sealabMarks=$1
    source ${./switch.sh}

    ${lib.concatMapStringsSep "\n    " (call: "sealab_${call}") calls}
  '';
}
