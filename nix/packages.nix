# The packages of the flake: the binaries, and the images as programs that
# write themselves to standard output (`dockerTools.streamLayeredImage`), so
# that no copy of an image is in the store.
{
  pkgs,
  lib,
  version,
  systems,
}:
let
  # One binary of `cmd/`. The images copy it to a root with no C library.
  binary =
    name: extra:
    pkgs.buildGoModule (
      {
        pname = name;
        inherit version;

        # The source is the Go tree alone, so that a change of a document
        # or of an image builds nothing again.
        src = lib.fileset.toSource {
          root = ../.;
          fileset = lib.fileset.unions [
            ../go.mod
            ../go.sum
            ../cmd
            ../internal
            ../service
          ];
        };

        vendorHash = "sha256-oH/Qe84EjgFYW6s/jHYUgHFdRSTONJ1PQpAC+9rWMds=";

        subPackages = [ "cmd/${name}" ];

        env.CGO_ENABLED = 0;
        ldflags = [
          "-s"
          "-w"
        ];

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

  # The module `sealab` of Python is in the interpreter's own packages, so
  # `python3 -I` finds it too.
  pythonModule = pkgs.runCommand "sealab-python-module" { } ''
    install -D -m 0644 ${../images/base/sealab.py} $out/${pkgs.python3.sitePackages}/sealab.py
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

  # What each harness is in the image of the agents
  # (`docs/reference/agents.md`, "The fronts"): the names under which the
  # binary is its front, the program of its vendor at the path where the
  # front starts it, which is not in `PATH`, and the variables that the
  # harness reads, as the `ENV` lines of `images/agent/Containerfile` give
  # them.
  harnessParts = {
    # The second name is the command of the hooks of Claude Code. The
    # release is a program that names the C library's loader at its usual
    # path, so the image holds a link there, and the program is the file as
    # it was fetched.
    claude = {
      names = ''
        ln -s ${sealab}/bin/sealab $out/bin/claude
        ln -s ${sealab}/bin/sealab $out/bin/sealab-claude-inbox
      '';
      commands = ''
        install -D -m 0755 ${claude} usr/local/libexec/sealab/claude
        mkdir -p ${dirOf claudeRelease.loader}
        ln -s ${pkgs.stdenv.cc.bintools.dynamicLinker} ${claudeRelease.loader}
      '';
      env = [
        "ANTHROPIC_BASE_URL=http://localhost"
        "ANTHROPIC_UNIX_SOCKET=/tmp/sealab-proxy/anthropic.sock"
        "ANTHROPIC_API_KEY=sealab-placeholder-not-a-key"
        "CLAUDE_CODE_MAX_RETRIES=4"
        "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1"
        "DISABLE_TELEMETRY=1"
        "DISABLE_ERROR_REPORTING=1"
        "DISABLE_AUTOUPDATER=1"
        "DISABLE_UPDATES=1"
        "DISABLE_GROWTHBOOK=1"
        "CLAUDE_CODE_DISABLE_FEATURE_FLAGS=1"
        "DISABLE_INSTALLATION_CHECKS=1"
        "CLAUDE_CODE_SKIP_FAST_MODE_ORG_CHECK=1"
        "DISABLE_COST_WARNINGS=1"
      ];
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
      env = [
        "SEALAB_KEY=sealab-placeholder-not-a-key"
        "CODEX_MAX_RETRIES=4"
      ];
    };
  };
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
      # The skill is the one that this binary writes.
      commands = ''
        ${lib.concatMapStrings (part: part.commands) parts}
        HOME=$PWD/home/sealab ${sealab}/bin/sealab skill setup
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
      ++ lib.concatMap (part: part.env) parts;
    }
    // {
      withHarnesses = harnesses: agentImage (args // { inherit harnesses; });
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

  packages = {
    inherit sealab;
    default = sealab;

    # The image of the Linker and the Runner, as `images/sealab/Containerfile` builds it.
    sealab-image = pkgs.dockerTools.streamLayeredImage {
      name = "localhost/sealab";
      tag = "dev";
      config.Entrypoint = [ "${sealab}/bin/sealab" ];
    };

    # The base image of a task. Its entry point is the proxy.
    base-image = taskImage { name = "sealab-base"; };

    agent-image = agentImage { };

    # The image of the inference service for Anthropic.
    svc-anthropic-image = serviceImage "anthropic";
    svc-openai-image = serviceImage "openai";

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
