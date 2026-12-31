# The packages of the flake: the binaries, and the images as programs that
# write themselves to standard output (`dockerTools.streamLayeredImage`), so
# that no copy of an image is in the store. The package `default` alone holds
# the archives of two images, for a host with no module.
{
  pkgs,
  lib,
  systems,
  # The day of the tree, as 2026-12-26, or null, and whether the tree is known
  # to have no changes: `version.nix` makes the version of them.
  day ? null,
  clean ? false,
  # The commit of the tree, which ends with -dirty when the tree had changes,
  # and its date, as 2026-12-26T19:17:46Z. `sealab version` prints them, and
  # "unknown" for null. `/sys/version/Get` gives them too, and leaves a null
  # one out.
  revision ? null,
  date ? null,
}:
let
  inherit
    (import ./version.nix {
      text = builtins.readFile ../CHANGES.md;
      inherit day clean;
    })
    version
    stamp
    ;

  # One binary of `cmd/`. The images copy it to a root with no C library.
  binary =
    name: extra:
    pkgs.buildGoModule (
      {
        pname = name;
        inherit version;

        # The source is the Go tree and CHANGES.md, which the binary carries,
        # so that a change of another document or of an image builds no binary
        # of a service again while `version` stays the same: `version` holds no
        # more of the tree than the day and whether the tree has changes.
        # `sealab` also holds the commit, so each new commit builds it again.
        src = lib.fileset.toSource {
          root = ../.;
          fileset = lib.fileset.unions [
            ../go.mod
            ../go.sum
            ../changes.go
            ../CHANGES.md
            ../units.go
            ../units/sealab-linker.container
            ../units/sealab-runner.container
            ../units/sealab-telemetry.container
            ../cmd
            ../internal
            ../service
          ];
        };

        vendorHash = "sha256-oH/Qe84EjgFYW6s/jHYUgHFdRSTONJ1PQpAC+9rWMds=";

        subPackages = [ "cmd/${name}" ];

        env.CGO_ENABLED = 0;
        # The values of the build (`internal/version`) go to `sealab` alone,
        # so that the commit in them builds no service again.
        ldflags = [
          "-s"
          "-w"
        ]
        ++ lib.optionals (name == "sealab") (
          [ "-X tangled.org/olix0r.net/sealab/internal/version.BuildVersion=${stamp}" ]
          ++ lib.optional (revision != null) "-X tangled.org/olix0r.net/sealab/internal/version.BuildCommit=${revision}"
          ++ lib.optional (date != null) "-X tangled.org/olix0r.net/sealab/internal/version.BuildDate=${date}"
          ++ [ "-X tangled.org/olix0r.net/sealab/internal/version.BuildBy=nix" ]
        );

        meta = {
          description = "Systemd environments for agents";
          homepage = "https://tangled.org/olix0r.net/sealab";
          license = lib.licenses.unlicense;
          mainProgram = name;
          platforms = systems;
        };
      }
      // extra
    );

  sealab = binary "sealab" {
    # Two tests give the proxy `PATH=/usr/bin:/bin` and run `sleep` and
    # `cat`. A build of Nix has only `sh` there, so the two cannot pass.
    checkFlags = [
      "-skip=^(TestAStopOfACommandThatSleepsEndsAtOnce|TestACommandHasTheStandardInputOfTheRun)$"
    ];

    # Under this name the binary is git's helper for a remote `sealab::NAME`.
    postInstall = ''
      ln -s sealab $out/bin/git-remote-sealab
    '';
  };

  # The image of a service that is one binary with the certificate
  # authorities, as `images/svc-anthropic/Containerfile` builds one. The
  # authorities are those of nixpkgs at the revision of `flake.lock`.
  serviceImage =
    name:
    let
      program = binary "sealab-svc-${name}" { };
    in
    pkgs.dockerTools.streamLayeredImage {
      name = "localhost/sealab-svc-${name}";
      tag = "dev";
      contents = [ pkgs.dockerTools.caCertificates ];
      config.Entrypoint = [ "${program}/bin/sealab-svc-${name}" ];
    };

  # The OCI archive of an image of this file, with the name NAME:VERSION in its
  # index.json, where `sealab host install` reads the digest and `podman load`
  # the name. An image of `dockerTools` is a program that writes an archive of
  # Docker, so skopeo turns that archive into an OCI one. The build has no
  # /var/tmp and no policy of the host, so skopeo is told of both.
  ociArchive =
    name: image:
    pkgs.runCommand "${baseNameOf name}.oci.tar"
      {
        nativeBuildInputs = [ pkgs.skopeo ];
      }
      ''
        export HOME=$TMPDIR
        ${image} > image.tar
        skopeo --insecure-policy --tmpdir "$TMPDIR" copy docker-archive:image.tar oci-archive:$out:${name}:${stamp}
      '';

  # The module `sealab` of Python is in the interpreter's own packages, so
  # `python3 -I` finds it too.
  pythonModule = pkgs.runCommand "sealab-python-module" { } ''
    install -D -m 0644 ${../images/sealab/sealab.py} $out/${pkgs.python3.sitePackages}/sealab.py
  '';
  python = pkgs.python3.withPackages (packages: [ (packages.toPythonModule pythonModule) ]);
  names = pkgs.runCommand "sealab-names" { } ''
    mkdir -p $out/bin
    ln -s ${sealab}/bin/sealab $out/bin/sealab
    ln -s ${sealab}/bin/sealab $out/bin/sealab-proxy
    ln -s ${sealab}/bin/sealab $out/bin/git-remote-sealab
  '';

  # An image of a task: the tools of `images/base/Containerfile` and the
  # common tools of a Debian image, from nixpkgs, with a user that is not
  # root, and what the arguments add. Each program is in `/bin`, which is the
  # whole `PATH`, and `sh` is bash.
  taskImage =
    {
      name,
      contents ? [ ],
      commands ? "",
      env ? [ ],
      entrypoint ? [
        "/bin/sealab-proxy"
        "--"
      ],
    }:
    pkgs.dockerTools.streamLayeredImage {
      name = "localhost/${name}";
      tag = "dev";
      # The first file of a name wins, so what the caller adds stands before
      # the tools of the base.
      contents = [
        names
      ]
      ++ contents
      ++ [
        pkgs.bashInteractive
        pkgs.coreutils
        pkgs.findutils
        pkgs.gnugrep
        pkgs.gnused
        pkgs.gawk
        pkgs.gnutar
        pkgs.gzip
        pkgs.diffutils
        pkgs.hostname
        pkgs.curl
        pkgs.jq
        python
        pkgs.dockerTools.binSh
        pkgs.dockerTools.usrBinEnv
        pkgs.dockerTools.caCertificates
      ];
      # A home and a working directory that the user owns.
      fakeRootCommands = ''
        mkdir -p etc home/sealab work tmp
        echo 'root:x:0:0:root:/root:/bin/sh' > etc/passwd
        echo 'sealab:x:1000:1000:sealab:/home/sealab:/bin/bash' >> etc/passwd
        printf 'root:x:0:\nsealab:x:1000:\n' > etc/group
        chmod 1777 tmp
        ${commands}
        chown -R 1000:1000 home/sealab work
      '';
      config = {
        User = "1000:1000";
        Env = [
          "HOME=/home/sealab"
          "TMPDIR=/tmp"
          "PATH=/bin"
          # For a Python that the caller adds in place of that of the base.
          "PYTHONPATH=${pythonModule}/${pkgs.python3.sitePackages}"
        ]
        ++ env;
        WorkingDir = "/work";
        Entrypoint = entrypoint;
      };
    };

  # Claude Code, the build that `images/agent/Containerfile` names. The
  # version and the two sums are read from the lines `ARG NAME=VALUE` of that
  # file, so the two images hold one build and the file is the one place to
  # change it.
  containerfile = lib.splitString "\n" (builtins.readFile ../images/agent/Containerfile);
  containerArg =
    name:
    let
      line = lib.findFirst (lib.hasPrefix "ARG ${name}=") null containerfile;
    in
    if line == null then
      throw "images/agent/Containerfile has no line `ARG ${name}=`"
    else
      lib.removePrefix "ARG ${name}=" line;
  claudeRelease =
    {
      x86_64-linux = {
        platform = "linux-x64";
        sha256 = containerArg "CLAUDE_SHA256_AMD64";
        loader = "lib64/ld-linux-x86-64.so.2";
      };
      aarch64-linux = {
        platform = "linux-arm64";
        sha256 = containerArg "CLAUDE_SHA256_ARM64";
        loader = "lib/ld-linux-aarch64.so.1";
      };
    }
    .${pkgs.stdenv.hostPlatform.system};
  claude = pkgs.fetchurl {
    url = "https://downloads.claude.ai/claude-code-releases/${containerArg "CLAUDE_VERSION"}/${claudeRelease.platform}/claude";
    inherit (claudeRelease) sha256;
  };
  # The Codex CLI, the release whose version `images/agent/Containerfile`
  # names. That file holds no sum of the package, so the two sums are here,
  # and a new version there fails this fetch until they follow. The fetch
  # has the version in its name for that: Nix finds a fetched file by its
  # name and its sum, and the file's name at the vendor holds no version,
  # so without it a store with the old file would give the old release
  # under the new version. The package
  # is whole but for `codex-resources/voice`, which a task cannot use:
  # `codex` finds the other programs beside itself, and the default model
  # runs each tool call through one of them. The programs are statically
  # linked, so they need no library of the image.
  codexRelease =
    {
      x86_64-linux = {
        target = "x86_64-unknown-linux-musl";
        hash = "sha256-QOFauXgwtxpkKktzKMpMMBvwteD6r+aKqm4alLBP8V8=";
      };
      aarch64-linux = {
        target = "aarch64-unknown-linux-musl";
        hash = "sha256-62JbYTaQjp5fcN4z70FmmM77cEP0n9WuFUxbpZQ9NOo=";
      };
    }
    .${pkgs.stdenv.hostPlatform.system};
  codexVersion = containerArg "CODEX_VERSION";
  codex =
    pkgs.runCommand "codex-package-${codexVersion}"
      {
        nativeBuildInputs = [ pkgs.zstd ];
        package = pkgs.fetchurl {
          name = "codex-package-${codexVersion}-${codexRelease.target}.tar.zst";
          url = "https://github.com/openai/codex/releases/download/rust-v${codexVersion}/codex-package-${codexRelease.target}.tar.zst";
          inherit (codexRelease) hash;
        };
      }
      ''
        mkdir $out
        zstd -dc $package | tar -x -C $out
        rm -rf $out/codex-resources/voice
        for program in bin/codex bin/codex-code-mode-host bin/codex-exec-server codex-path/rg; do
          test -x $out/$program || { echo "the package lacks $program" >&2; exit 1; }
        done
      '';

  # The Antigravity CLI `agy`, the release that
  # `images/agent/Containerfile` names with its two sums. The archive holds
  # one file, `antigravity`, which is `agy`. The fetch has the version in
  # its name, as that of Codex has.
  agyVersion = containerArg "AGY_VERSION";
  agyRelease =
    {
      x86_64-linux = {
        platform = "linux-x64";
        archive = "cli_linux_x64.tar.gz";
        sha512 = containerArg "AGY_SHA512_AMD64";
      };
      aarch64-linux = {
        platform = "linux-arm";
        archive = "cli_linux_arm64.tar.gz";
        sha512 = containerArg "AGY_SHA512_ARM64";
      };
    }
    .${pkgs.stdenv.hostPlatform.system};
  agy =
    pkgs.runCommand "agy-${agyVersion}"
      {
        archive = pkgs.fetchurl {
          name = "agy-${agyVersion}-${agyRelease.archive}";
          url = "https://storage.googleapis.com/antigravity-public/antigravity-cli/${agyVersion}/${agyRelease.platform}/${agyRelease.archive}";
          inherit (agyRelease) sha512;
        };
      }
      ''
        mkdir $out
        tar -xzf $archive -C $out
        test "$(ls $out)" = antigravity || { echo "the archive holds more or less than antigravity" >&2; ls -R $out >&2; exit 1; }
      '';
  # Claude Code and `agy` are programs that name the C library's loader at
  # its usual path, so an image with either holds a link there, and each
  # program is the file as it was fetched.
  loader = ''
    mkdir -p ${dirOf claudeRelease.loader}
    ln -sfn ${pkgs.stdenv.cc.bintools.dynamicLinker} ${claudeRelease.loader}
  '';
  # `agy` at the path where its front and the program of its login start it,
  # as a path of the store, so that an image holds it as a layer of its own.
  agyProgram = ''
    mkdir -p usr/local/libexec/sealab
    ln -s ${agy}/antigravity usr/local/libexec/sealab/agy
    ${loader}
  '';

  # What each harness is in the image of the agents
  # (`docs/reference/agents.md`, "The fronts"): the names under which the
  # binary is its front, and the program of its vendor at the path where the
  # front starts it, which is not in `PATH`.
  harnessParts = {
    # The second name is the command of the hooks of Claude Code.
    claude = {
      names = ''
        ln -s ${sealab}/bin/sealab $out/bin/claude
        ln -s ${sealab}/bin/sealab $out/bin/sealab-claude-inbox
      '';
      commands = ''
        install -D -m 0755 ${claude} usr/local/libexec/sealab/claude
        ${loader}
      '';
    };
    # The package is at `/opt/codex`, as in the image of the Containerfile,
    # and stays a path of the store: the image holds it as a layer of its
    # own and not as a copy.
    codex = {
      names = ''
        ln -s ${sealab}/bin/sealab $out/bin/codex
      '';
      commands = ''
        mkdir -p opt usr/local/libexec/sealab
        ln -s ${codex} opt/codex
        ln -s /opt/codex/bin/codex usr/local/libexec/sealab/codex
      '';
    };
    # The image of the agents holds no program of the login of `agy`: the
    # image of the renewal does (`agy-login-image`).
    agy = {
      names = ''
        ln -s ${sealab}/bin/sealab $out/bin/agy
      '';
      commands = agyProgram;
    };
  };

  # The program of the login of `agy`, that of `images/sealab`: it makes a
  # login on a terminal and, with `--renew`, renews one that ends within
  # its margin.
  agyLogin = pkgs.runCommand "sealab-agy-login" { } ''
    install -D -m 0755 ${../images/sealab/sealab-agy-login} $out/bin/sealab-agy-login
  '';
  # The modules that `go.mod` names, as a proxy of files. This is not the
  # fetch of the `vendorHash` of a binary: that one holds a directory
  # `vendor`, and `go` needs a module cache where it builds with `-mod=mod`.
  # A change of `go.mod` or `go.sum` needs a new hash. The old hash gives the
  # old modules, and the build of `devModCache` then lacks one.
  devModules =
    (pkgs.buildGoModule {
      pname = "sealab-dev";
      version = "modules";
      src = lib.fileset.toSource {
        root = ../.;
        fileset = lib.fileset.unions [
          ../go.mod
          ../go.sum
        ];
      };
      proxyVendor = true;
      vendorHash = "sha256-nLCtWKhwwGcRaN1CB07t/ETqO0gS7hnOs7YLib5eg3Q=";
    }).goModules;
  # A module cache of those modules. Its `cache/download` is the proxy of
  # files that the image gives `go`.
  devModCache = pkgs.runCommand "sealab-dev-gomodcache" { nativeBuildInputs = [ pkgs.go ]; } ''
    export HOME=$TMPDIR GOPATH=$TMPDIR/go GOCACHE=$TMPDIR/go-cache
    export GOMODCACHE=$out GOPROXY=file://${devModules} GOSUMDB=off GOTOOLCHAIN=local
    # Go ignores a go.mod at the root of the temporary directory.
    mkdir src && cd src
    install -m 0644 ${../go.mod} go.mod
    install -m 0644 ${../go.sum} go.sum
    go mod download
  '';

  # The image of the agents with the harnesses that the caller names. Its
  # entry point is the proxy, as in the base image, so a task names the
  # program that it runs: `claude 'TASK'` starts an agent, and any other
  # program of the image runs as it is.
  #
  # `withHarnesses` gives the same image with other harnesses. A description
  # that states harnesses puts them in each image of the agents that it
  # names (`nix/options.nix`, `images`), so an image of a user's own tools
  # follows the inference services of the description. An image that a
  # caller changed with `override` has no `withHarnesses`, and stays as it
  # is.
  agentImage =
    {
      name ? "sealab-agent",
      contents ? [ ],
      harnesses ? [ "claude" ],
      env ? [ ],
    }@args:
    let
      parts = map (
        harness:
        harnessParts.${harness}
          or (throw "sealab: ${harness} is no harness of the image of the agents: ${lib.concatStringsSep ", " (lib.attrNames harnessParts)}")
      ) (lib.sort lib.lessThan (lib.unique harnesses));
      fronts = pkgs.runCommand "sealab-fronts" { } ''
        mkdir -p $out/bin
        ${lib.concatMapStrings (part: part.names) parts}
      '';
    in
    taskImage {
      inherit name;
      contents = [ fronts ] ++ contents;
      # The skill is the one that this binary writes. It is in the managed
      # place of Claude Code, which Claude Code reads whatever HOME and
      # CLAUDE_CONFIG_DIR are.
      commands = ''
        ${lib.concatMapStrings (part: part.commands) parts}
        CLAUDE_CONFIG_DIR=$PWD/etc/claude-code/.claude ${sealab}/bin/sealab skill setup
        printf '[user]\n\tname = sealab work\n\temail = work@sealab.invalid\n' > etc/gitconfig
      '';
      # A task has no identity of a person and a home that it cannot write.
      # git and jj of an image with them, such as that of a shell, commit
      # as this identity, which `images/work/Containerfile` gives too, and
      # jj keeps its settings of a repository below `/tmp`.
      env = [
        "JJ_USER=sealab work"
        "JJ_EMAIL=work@sealab.invalid"
        "XDG_CONFIG_HOME=/tmp/config"
      ]
      ++ env;
    }
    // {
      withHarnesses = harnesses: agentImage (args // { inherit harnesses; });
    };

  # The program of a bridge (`docs/reference/bridge.md`), from the lock
  # file of `bridge/`. It is a static binary, so it runs in an image with
  # no library. The static packages of nixpkgs link musl, where the build
  # of `docs/reference/building.md`, "The bridge", links the GNU C library.
  # The build runs the tests of the package: two ends over the loopback.
  bridge = pkgs.pkgsStatic.rustPlatform.buildRustPackage {
    pname = "sealab-bridge";
    version = (lib.importTOML ../bridge/Cargo.toml).package.version;
    src = lib.fileset.toSource {
      root = ../bridge;
      fileset = lib.fileset.unions [
        ../bridge/Cargo.toml
        ../bridge/Cargo.lock
        ../bridge/src
      ];
    };
    cargoLock.lockFile = ../bridge/Cargo.lock;
    meta.mainProgram = "sealab-bridge";
  };

  # The program that makes the network of a task with tethers, from the
  # lock file of `tether/`. It is a dynamic binary of `pkgs`. The build runs
  # the tests of the package. The source is `tether/` alone: this build and
  # its tests hold that nothing in `tether/` reads a file outside it.
  tetherManifest = (lib.importTOML ../tether/Cargo.toml).package;
  sealab-tether = pkgs.rustPlatform.buildRustPackage {
    pname = tetherManifest.name;
    version = tetherManifest.version;
    src = lib.fileset.toSource {
      root = ../tether;
      fileset = lib.fileset.unions [
        ../tether/Cargo.toml
        ../tether/Cargo.lock
        ../tether/docs/reference.md
        ../tether/examples/podman/seccomp.json
        ../tether/src
        (lib.fileset.difference ../tether/tests ../tether/tests/vm)
      ];
    };
    cargoLock.lockFile = ../tether/Cargo.lock;
    nativeBuildInputs = [ pkgs.makeWrapper ];
    # The tests of `run` and of the seat start a process in a session of its
    # own with `setsid`.
    nativeCheckInputs = [ pkgs.util-linux ];
    # sealab-tether makes the two namespaces and the pair with `ip` and `nft`.
    # The wrapper puts
    # these two first on PATH, so a host needs neither. podman stays the
    # host's: sealab-tether joins the host's containers, and builds none.
    # The program keeps its own name in `libexec`, which the kernel shows:
    # `wrapProgram` would make it `.sealab-tether-wrapped`.
    postInstall = ''
      mkdir $out/libexec
      mv $out/bin/sealab-tether $out/libexec/sealab-tether
      makeWrapper $out/libexec/sealab-tether $out/bin/sealab-tether --prefix PATH : ${
        lib.makeBinPath [
          pkgs.iproute2
          pkgs.nftables
        ]
      }
    '';
    meta = {
      description = "A default-deny network for a rootless container, with allowances that add up";
      homepage = "https://tangled.org/olix0r.net/sealab";
      platforms = systems;
      mainProgram = "sealab-tether";
    };
  };

  # The tools of a shell of `mkShell`: the programs of the packages that it
  # names. `mkShell` puts the output `dev` in place of a package that has
  # one, and the programs are in `bin`, or in `out`. Another named output
  # stays as the shell names it. `lib.getBin` gives back each named output,
  # so it does not serve here. The image has no variable and no hook of the
  # shell, no package that another package asks for, and not the C compiler
  # that `mkShell` adds to a shell by itself.
  programsOf =
    package: if (package.outputName or "") == "dev" then package.bin or package.out else package;
  toolsOf =
    shell:
    let
      tools = lib.unique (
        map programsOf (
          lib.concatMap (member: shell.${member} or [ ]) [
            "nativeBuildInputs"
            "buildInputs"
            "propagatedNativeBuildInputs"
            "propagatedBuildInputs"
          ]
        )
      );
    in
    if tools == [ ] then throw "sealab.lib.shellImage: the shell names no package" else tools;
in
{
  # What the flake gives as `lib`, for an image of a user's own.
  images = {
    inherit taskImage agentImage;
    # The image of the agents with the tools of one shell.
    shellImage =
      {
        shell,
        name ? "sealab-shell",
        harnesses ? [ "claude" ],
      }:
      agentImage {
        inherit name harnesses;
        contents = toolsOf shell;
      };
  };

  packages = rec {
    inherit sealab sealab-tether;
    rasta = lib.warn "sealab: the package `rasta` has the name `sealab-tether` now" sealab-tether;
    sealab-bridge = bridge;
    # A whole install, for `sealab host install`: the programs, and
    # the images that `sealab host install` loads, in share/sealab/VERSION.
    # The command finds that directory by the real path of its binary, so
    # `bin/sealab` is a file of this package and no link to another one.
    default = pkgs.runCommand "sealab-install-${version}" { inherit (sealab) meta; } ''
      install -D -m 0755 ${sealab}/bin/sealab $out/bin/sealab
      ln -s sealab $out/bin/git-remote-sealab
      ln -s ${sealab-tether}/bin/sealab-tether $out/bin/sealab-tether
      ln -s ${bridge}/bin/sealab-bridge $out/bin/sealab-bridge
      mkdir -p $out/share/sealab/${stamp}
      ln -s ${ociArchive "localhost/sealab" sealab-image} $out/share/sealab/${stamp}/sealab.oci.tar
      ln -s ${ociArchive "localhost/sealab-svc-telemetry" svc-telemetry-image} $out/share/sealab/${stamp}/telemetry.oci.tar
    '';

    # The image of the Linker and the Runner, as `images/sealab/Containerfile` builds it.
    # Its files are copies and not links into the store, so that a container
    # that mounts the image can run them.
    sealab-image = pkgs.dockerTools.streamLayeredImage {
      name = "localhost/sealab";
      tag = "dev";
      extraCommands = ''
        install -m 0755 ${sealab}/bin/sealab sealab
        install -m 0755 ${../images/sealab/sealab-agy-login} sealab-agy-login
        install -D -m 0644 ${../images/sealab/sealab.py} python/sealab.py
        for name in sealab-proxy git-remote-sealab claude codex agy sealab-claude-inbox; do
          ln -s sealab $name
        done
      '';
      config.Entrypoint = [ "/sealab" ];
    };

    # The base image of a task. Its entry point is the proxy.
    base-image = taskImage { name = "sealab-base"; };

    agent-image = agentImage { };

    # The image of a bridge, as `images/bridge/Containerfile` builds it: the
    # static binary and no other file, with the binary as its entry point,
    # so the command of a daemon is the flags of the binary. Its user is
    # the one of the base image, and not the root of the container: the
    # program takes datagrams from any sender. It holds no key: the bridge
    # makes its key file in a volume of its realm.
    bridge-image = pkgs.dockerTools.streamLayeredImage {
      name = "localhost/sealab-bridge";
      tag = "dev";
      extraCommands = "cp ${bridge}/bin/sealab-bridge sealab-bridge";
      config.User = "1000:1000";
      config.Entrypoint = [ "/sealab-bridge" ];
    };

    # The image of the inference service for Anthropic.
    svc-anthropic-image = serviceImage "anthropic";
    svc-openai-image = serviceImage "openai";
    svc-antigravity-image = serviceImage "antigravity";

    # The image of the login of `agy`: `agy`, the program
    # `sealab-agy-login`, and what that program runs. It has no user, so
    # its task is the root of the container, which is the owner of the
    # directory of the login; the images of the agents run as a user that
    # cannot write there. It has no entry point: a daemon runs
    # `sealab-agy-login --renew` at times of cron
    # (`docs/reference/inference.md`, "The renewal"), and a person runs `sealab-agy-login` once with podman.
    # `agy` here holds the token that renews the login, so it fetches no
    # release of itself: this image and `sealab-agy-login` set the switch.
    agy-login-image = pkgs.dockerTools.streamLayeredImage {
      name = "localhost/sealab-agy-login";
      tag = "dev";
      contents = [
        agyLogin
        pkgs.coreutils
        pkgs.jq
        pkgs.diffutils
        pkgs.dockerTools.binSh
        pkgs.dockerTools.caCertificates
      ];
      fakeRootCommands = ''
        mkdir -p etc tmp var/tmp
        echo 'root:x:0:0:root:/root:/bin/sh' > etc/passwd
        echo 'root:x:0:' > etc/group
        chmod 1777 tmp var/tmp
        ${agyProgram}
      '';
      config.Env = [
        "PATH=/bin"
        "AGY_CLI_DISABLE_AUTO_UPDATE=true"
      ];
    };

    # The image of the git service: the binary, git, and OpenSSH for its client,
    # as `images/svc-git/Containerfile` builds it. git runs `ssh` for a
    # remote over SSH, and SSH refuses a user that has no entry, so the
    # image has one for its root. The build runs the tests of the service,
    # which run real git.
    svc-git-image =
      let
        program = binary "sealab-svc-git" {
          subPackages = [
            "cmd/sealab-svc-git"
            "internal/gitservice"
          ];
          nativeCheckInputs = [ pkgs.gitMinimal ];
        };
      in
      pkgs.dockerTools.streamLayeredImage {
        name = "localhost/sealab-svc-git";
        tag = "dev";
        contents = [
          pkgs.gitMinimal
          pkgs.openssh
          pkgs.dockerTools.caCertificates
        ];
        fakeRootCommands = ''
          mkdir -p etc tmp
          echo 'root:x:0:0:root:/root:/bin/sh' > etc/passwd
          echo 'root:x:0:' > etc/group
          chmod 1777 tmp
        '';
        config = {
          Entrypoint = [ "${program}/bin/sealab-svc-git" ];
          Env = [
            "PATH=/bin"
            "TMPDIR=/tmp"
          ];
        };
      };

    # The image of the items service, as `images/svc-items/Containerfile`
    # builds it: the binary and no other file. The build runs the tests of the
    # service.
    svc-items-image =
      let
        program = binary "sealab-svc-items" {
          subPackages = [
            "cmd/sealab-svc-items"
            "internal/itemservice"
          ];
        };
      in
      pkgs.dockerTools.streamLayeredImage {
        name = "localhost/sealab-svc-items";
        tag = "dev";
        config.Entrypoint = [ "${program}/bin/sealab-svc-items" ];
      };

    # The image for work on a repository: the image of the agents with git,
    # jj and patch. git finds the helper `git-remote-sealab` in `/bin`, and
    # so reaches the git service of its realm. Its name is not that of the
    # image that `images/agent` builds on the base for the work, which
    # holds Go: a host may have both.
    work-image = agentImage {
      name = "sealab-git-agent";
      contents = [
        pkgs.gitMinimal
        pkgs.jujutsu
        pkgs.patch
      ];
    };

    # The image for work on sealab's code in a realm
    # (`docs/reference/agents.md`, "The image for the work"), with each
    # harness, so that an agent and a plain command use one image. Its tools
    # are what the builds and the tests of this repository call. It holds no
    # podman, so the tests that need it skip. Its user is that of the base
    # image and of `images/work`: the images that write one volume need one
    # uid.
    dev-image = agentImage {
      name = "sealab-dev";
      harnesses = [
        "claude"
        "codex"
        "agy"
      ];
      contents = [
        pkgs.go
        pkgs.govulncheck
        pkgs.rustc
        pkgs.cargo
        pkgs.rustfmt
        pkgs.clippy
        # The C compiler and the linker, for cgo and for Cargo.
        pkgs.stdenv.cc
        pkgs.stdenv.cc.bintools
        pkgs.pkg-config
        pkgs.gnumake
        # `setsid`, which tests of `tether/` run.
        pkgs.util-linux
        pkgs.gitMinimal
        pkgs.jujutsu
        pkgs.patch
        # `ssh`, which a test of the git service runs, and `openssl`, which a
        # test of `tether/` runs. Each test skips without its program.
        pkgs.openssh
        pkgs.openssl
      ];
      env = [
        # A fetch needs the realm's tether `/net/deps`. Without it, the proxy
        # refuses at once, and "|" then leads `go` to the modules of the
        # image. The public proxy is first: `go` takes the answer of the first
        # that gives one, and the image knows one version of each module.
        "GOPROXY=https://proxy.golang.org|file://${devModCache}/cache/download"
        "GOSUMDB=sum.golang.org"
        "GOFLAGS=-mod=mod"
        "GOTOOLCHAIN=local"
        # `go` writes the module cache and the tree head of the checksum
        # database below GOPATH. A realm with a volume for the modules names it
        # with `--env GOMODCACHE`.
        "GOPATH=/tmp/go"
        # The home is read-only in a task, and /tmp is memory. A realm with a
        # volume names another directory with `--env`.
        "GOCACHE=/tmp/go-build"
        "CARGO_HOME=/tmp/cargo"
      ];
    };

    # The image of the telemetry service. Its store is SQLite, which is C,
    # so this one binary is built with cgo, and the image holds the C
    # library that it links. The service has no network, so the image holds
    # no certificate authorities.
    svc-telemetry-image =
      let
        program = binary "sealab-svc-telemetry" {
          # The tests of the store run with the build, as it needs cgo too.
          subPackages = [
            "cmd/sealab-svc-telemetry"
            "internal/telemetry"
          ];
          env.CGO_ENABLED = 1;
          tags = [
            "sqlite_omit_load_extension"
            "netgo"
            "osusergo"
          ];
        };
      in
      pkgs.dockerTools.streamLayeredImage {
        name = "localhost/sealab-svc-telemetry";
        tag = "dev";
        config.Entrypoint = [ "${program}/bin/sealab-svc-telemetry" ];
      };
  };
}
