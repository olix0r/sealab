# What the two modules place for one user, from the options of
# `nix/options.nix`: the unit files of the Linker, the Runner and the
# telemetry service for Quadlet, and the script of the unit
# `sealab-apply.service`, which does the work.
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
# - It loads the image of the telemetry service and starts the service by
#   the same rule, with its own unit file. A failure of this step does not
#   end the unit there: the unit goes on, and ends with an error after all
#   else.
# - It gives the root its words and its tethers, and makes what the description states. It
#   does not bring a realm, a daemon or a volume that is there to the
#   description, and it removes none of them. A realm of a stated name that it
#   did not make ends it with an error.
# - It removes each image that a load of its own replaced, when no
#   container uses it.
# - At its end it says that the Linker which runs has the build that it
#   loaded, or fails.
#
# The step that makes the description does by calls of the host what
# `sealab realm apply` does for the inside of a realm from a text, because
# the host has no text for its root.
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
  packages = self.packages.${pkgs.stdenv.hostPlatform.system};
  hostProgram = program: "${cfg.hostPrograms}/${program}";

  # A service is written as a path, and the commands take it as it is
  # written: `/PART/...` is a path that a realm is given, and `./REALM/NAME` is
  # a local path, which leads down to a daemon. The check is the form of a
  # part, so that a description with a wrong one fails when it is built. The
  # Linker makes every other check when the unit runs.
  part = "[A-Za-z][A-Za-z0-9._-]*";
  given =
    path:
    if builtins.match "(/${part})+" path == null then
      throw "services.sealab: ${path}: a given path is `/NAME` or `/NAME/NAME`, of one part or more, each a letter and then letters, digits, `.`, `_` or `-`"
    else
      path;
  # A local path has two parts or more here: the module states a bind to a
  # name that a realm below serves, and no other.
  local =
    path:
    if builtins.match "[.](/${part})(/${part})+" path == null then
      throw "services.sealab: ${path}: a local path is `./REALM/NAME`, of two parts or more"
    else
      path;
  # A bind or a tether of a realm: `/PATH`, or `/PATH=/SOURCE` for a path of the maker
  # under another path.
  bound =
    entry:
    let
      sides = lib.splitString "=" entry;
    in
    if lib.length sides > 2 then
      throw "services.sealab: ${entry}: a bind or a tether is `/PATH` or `/PATH=/SOURCE`"
    else
      lib.concatMapStringsSep "=" given sides;

  # The rules as the Linker stores them, so that `nix/switch.sh` compares
  # equal texts: "; " between two, no white space around one, and each once.
  rules =
    text:
    lib.concatStringsSep "; " (
      lib.unique (lib.filter (rule: rule != "") (map lib.trim (lib.splitString ";" text)))
    );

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
            ++ map (v: "--tether=${bound v}") realm.tethers
            ++ map (v: "--volume=${v}") realm.volumes
          )
          ++ lib.mapAttrsToList (key: value: "--attr=${key}=${value}") realm.attrs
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
    ++ lib.optional place ''place ${quadlet} sealab-linker.container ${linker} sealab-runner.container ${runner}${
      lib.optionalString cfg.telemetry.enable " ${telemetryUnit}.container ${telemetry}"
    }''
    ++ [ "units ${esc (fullName cfg.image)} ${unitsKey}" ]
    # Here, so that a later call that fails does not keep the old images.
    ++ [ "old_images" ]
    # The telemetry service starts before the description, because the Linker
    # makes a bind of `/telemetry/write` only while the host has the service.
    # A load or a start of it that fails is an `attempt`: the unit goes on,
    # and ends with an error after all else. On a host that never ran the
    # service, the binds of a realm that states `/telemetry/write` then fail,
    # all of them, because a realm gets its binds in one call.
    ++ (
      if cfg.telemetry.enable then
        [
          "attempt load ${esc (fullName telemetryImage)} ${telemetryImage}"
          "attempt host_service ${telemetryUnit} ${esc (fullName telemetryImage)} ${telemetry} sealab.telemetry.read"
        ]
      else
        [ "no_host_service ${telemetryUnit}${lib.optionalString place " ${quadlet}"}" ]
    )
    ++ lib.mapAttrsToList (word: image: "word image ${esc word} ${esc (fullName image)}") cfg.images
    ++ lib.mapAttrsToList (word: source: "word network ${esc word} ${esc source}") cfg.networks
    ++ lib.mapAttrsToList (word: source: "word device ${esc word} ${esc source}") cfg.devices
    ++ lib.mapAttrsToList (path: text: "tether ${esc (given path)} ${esc (rules text)}") cfg.tethers
    ++ lib.mapAttrsToList (name: dir: "directory ${esc name} ${esc dir}") cfg.directories
    ++ lib.concatMap make stated
    ++ lib.concatMap take (lib.reverseList stated)
    ++ lib.mapAttrsToList (
      name: target: "later service ${esc (given name)} ${esc (local target)}"
    ) cfg.services
    ++ lib.concatMap lend stated
    ++ lib.concatMap daemons stated
    ++ [ "settle" ]
    # Again, for the image of the telemetry service.
    ++ [ "old_images" ]
    ++ [ "attempt build" ]
    ++ [ "attempted" ];

  # The directory of the user where Quadlet reads unit files, as the script
  # of the unit writes it.
  quadlet = ''"''${XDG_CONFIG_HOME:-$HOME/.config}/containers/systemd"'';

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
  runnerFlags =
    lib.optionalString (cfg.hostPrograms != "/usr/bin") (
      lib.concatMapStrings (program: "--${program} ${hostProgram program} ") [
        "podman"
        "systemd-cat"
        "cat"
        "journalctl"
      ]
    )
    # sealab-tether is no program of the host: its package is in the store.
    + lib.optionalString (cfg.tetherPackage != null) "--sealab-tether ${cfg.tetherPackage}/bin/sealab-tether "
    # The unit loads this image before it starts the Runner, and starts the
    # Runner again when the image is new.
    + lib.optionalString cfg.sealabImage "--sealab-image ${fullName cfg.image} "
    # "=" keeps an empty path in the one word of its flag.
    + lib.optionalString (cfg.caFile != null) "--ca-file=${cfg.caFile} ";

  linkerText = unitText "sealab-linker.container" { };
  runnerText = unitText "sealab-runner.container" {
    "Exec=runner " = "Exec=runner ${runnerFlags}";
  };
  # The two units start again when this changes, and not when a path of the
  # store changes that holds the same text.
  unitsKey = builtins.hashString "sha256" (linkerText + runnerText);
  linker = pkgs.writeText "sealab-linker.container" linkerText;
  runner = pkgs.writeText "sealab-runner.container" runnerText;

  # The telemetry service is a service of the host, with a unit of its own:
  # its two names are the system's, which no daemon serves. `sealab host
  # unit` of the package prints the unit, as for a host that an operator
  # installs by hand (`docs/reference/telemetry.md`, "The image and the
  # unit"). As for the two units above, no target wants it, and it names
  # `mkdir` at the path of the host.
  telemetryImage = cfg.telemetry.image;
  hostImages = lib.optional cfg.telemetry.enable telemetryImage;
  telemetryUnit = "sealab-svc-sealab.telemetry.write";
  telemetry = pkgs.runCommand "${telemetryUnit}.container" { } ''
    refuse() {
      echo "sealab: the unit that sealab host unit prints $1" >&2
      exit 1
    }
    ${cfg.package}/bin/sealab host unit sealab.telemetry.write --also sealab.telemetry.read \
      --image ${fullName telemetryImage} --state -- --read-name sealab.telemetry.read > unit
    [ "$(sed -n '/^\[Install\]$/,$p' unit)" = "$(printf '[Install]\nWantedBy=default.target')" ] \
      || refuse "does not end with the one target that this module takes away"
    {
      echo "# The module services.sealab of Nix placed this unit, without its target:"
      echo "# the unit sealab-apply.service alone starts it, after it loaded the image."
      sed -e '/^\[Install\]$/,$d' -e 's|^ExecStartPre=/usr/bin/mkdir |ExecStartPre=${hostProgram "mkdir"} |' unit
    } > $out
    # Each program that the unit names is at the path of the host.
    if grep '^Exec[A-Za-z]*=' $out | grep -v '^Exec=' | grep -qv '^ExecStartPre=${hostProgram "mkdir"} '; then
      refuse "names a program that this module does not know"
    fi
  '';
in
rec {
  assertions = [
    {
      assertion = cfg.tetherPackage != null || (cfg.tethers == { } && lib.all (r: r.realm.tethers == [ ]) stated);
      message = "services.sealab: the description states a tether, and `sealab-tether` makes its network: set `services.sealab.tetherPackage`.";
    }
    {
      assertion = lib.all (text: rules text != "") (lib.attrValues cfg.tethers);
      message = "services.sealab.tethers: a tether holds one rule or more.";
    }
    {
      # The path is a word of the line `Exec` of the Runner's unit file, and a
      # part of a --volume of podman.
      # The Runner refuses a path with a part "." or "..".
      assertion =
        cfg.caFile == null
        || cfg.caFile == ""
        || (
          builtins.match "(/[A-Za-z0-9._+-]+)+" cfg.caFile != null
          && builtins.match ".*/[.][.]?(/.*)?" cfg.caFile == null
        );
      message = "services.sealab.caFile: the file is a clean absolute path of the host, of letters, digits, `.`, `_`, `+`, `-` and `/`, or empty.";
    }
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
        lib.length (lib.unique (map fullName (rootImages ++ hostImages)))
        == lib.length (lib.unique (map toString (rootImages ++ hostImages)));
      message = "services.sealab: two images of the description have one name.";
    }
    {
      # The unit of the telemetry service names this image.
      assertion = !cfg.telemetry.enable || fullName telemetryImage == "localhost/sealab-svc-telemetry:dev";
      message = "services.sealab.telemetry.image: the unit runs the image `localhost/sealab-svc-telemetry:dev`, and this package has another name.";
    }
    {
      # A maker lends an attribute that it holds, and the root holds each.
      assertion = lib.all (
        { path, realm }:
        let
          above = lib.concatStringsSep "/" (lib.init (lib.splitString "/" path));
          held = (lib.findFirst (r: r.path == above) { realm.attrs = realm.attrs; } stated).realm.attrs;
        in
        lib.all (key: (held.${key} or null) == realm.attrs.${key}) (lib.attrNames realm.attrs)
      ) stated;
      message = "services.sealab.realms: a realm states an attribute that the stated realm above it lacks.";
    }
  ];

  inherit linker runner telemetry telemetryUnit;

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
