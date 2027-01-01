# Fragments: values for the module `services.sealab` that state one service
# each. A fragment is a module of home-manager that sets only options of
# `services.sealab`. Two fragments may state one realm, such as `svc`: their
# words and the realms below it are joined. Each fragment names its own realm
# and daemon below it, so that two uses of one fragment do not meet. Another
# flake can hold fragments of its own in the same form.
self:
let
  # A name of a service is parts joined by dots, each a letter and then
  # letters, digits and `_`. A name of a realm is a lower-case letter and
  # then lower-case letters, digits and `-`. A fragment uses its `name` as
  # both unless it is given a `realm`, and in the names of its volumes, which
  # are names of a service. So it takes no label with a `-` as `name`, though
  # a daemon serves one. It refuses here what would fail at a switch, when the
  # switch ends the unit before the daemons.
  part = "[A-Za-z][A-Za-z0-9_]*";
  named =
    fragment: name: realm: value:
    if builtins.match "${part}(\\.${part})*" name == null then
      throw "sealab.lib.fragments.${fragment}: ${name} is no name of a service: parts joined by dots, each a letter and then letters, digits and `_`"
    else if builtins.match "[a-z][a-z0-9-]*" realm == null || builtins.stringLength realm > 63 then
      throw "sealab.lib.fragments.${fragment}: ${realm} is no name of a realm: a lower-case letter and then lower-case letters, digits and `-`; give `realm` beside `name`"
    else
      value;
  # A server sends the span of each call to the `/s/telemetry` that its own
  # realm holds, so each realm of a server states the bind, and `svc` above it.
  # `svc` takes it from `/sys/telemetry/write`, which the root holds whether or
  # not the operator binds `/s/telemetry` in the root. A host with no telemetry
  # service has nothing to bind.
  spans = from: config: lib: lib.optional config.services.sealab.telemetry.enable "/s/telemetry${from}";
  # The root has the service at `/svc/NAME`, the source that a realm's
  # `/s/JOB` leads to, and at `/NAME`, which an earlier description binds.
  rootServices = name: realm: {
    "/${name}" = "./svc/${realm}/${name}";
    "/svc/${name}" = "./svc/${realm}/${name}";
  };
  # Two uses with one realm would join their flags into one daemon: of the
  # git service, one that serves the last remote with the patterns of both.
  single = fragment: realm: config: lib: [
    {
      assertion =
        lib.count (arg: arg == "--name") config.services.sealab.realms.svc.realms.${realm}.daemons.${realm}.args
        == 1;
      message = "sealab.lib.fragments.${fragment}: two uses state the realm svc/${realm}; give each a `name`, or a `realm`, of its own";
    }
  ];
  # How a service reaches its provider. With `rules`, it is the tether
  # `/net/NAME` of the root, and the service reaches what they lead to and
  # nothing else. With none, it is the word `network`. The word `inet` is the
  # whole connection of the host: `--map-guest-addr,none` closes one address of the
  # host to a task, and no network is a wall against the host
  # (`docs/realm-contract.md`, "A realm's networks").
  #
  # `root`, `realm` and `daemon` are what each of the three states. `root`
  # holds `mkIf` and no `if`: the names of its options must not hang on an
  # option of the same module.
  outward =
    {
      lib,
      name,
      rules,
      network ? "inet",
    }:
    let
      closed = rules != null;
    in
    {
      root = {
        tethers = lib.mkIf closed { "/net/${name}" = lib.mkDefault rules; };
        networks = lib.mkIf (!closed && network == "inet") {
          inet = lib.mkDefault "pasta:--map-guest-addr,none";
        };
      };
      realm = {
        tethers = lib.optional closed "/net/${name}";
        networks = lib.optional (!closed) network;
      };
      daemon.network = if closed then null else network;
    };
in
{
  # The git service for one remote, as a daemon in the realm `svc/REALM`.
  # The root has it as `/svc/NAME` and `/NAME`, and it has the words `git`, for the image of
  # the service, and `work`, for the image of the agents with git and jj.
  #
  # `remote` is the URL of the remote, as git takes it. `state` is a
  # directory of the host that is there, for the service's copy of the
  # remote. `secret` is the directory of the host that holds the private key
  # of SSH in the file `key` and the remote's host key in the file
  # `known_hosts`; a remote that needs no key has none. `allow` holds the
  # patterns of the refs that a caller may push: with none, the service
  # pushes no ref. `tether` holds the rules that reach the remote, with `;`
  # between two. The fragment does not read them from `remote`, because a
  # remote can redirect git to another host. Without `tether`, the service has
  # `network`, the word of the root for a network that reaches the remote.
  #
  # The realm of the daemon holds the key, so it has no other name and no
  # other task.
  git =
    {
      remote,
      state,
      secret ? null,
      allow ? [ ],
      tether ? null,
      network ? "inet",
      name ? "git",
      realm ? name,
    }:
    # A pattern is a ref's full name with at most one `*`, as the service
    # takes it: a daemon whose flags the service refuses ends again and
    # again, and no switch sees it. A credential in the URL would be in the
    # store, in the arguments of the task and in the journal.
    assert builtins.all (
      pattern:
      builtins.match "refs/[^*[:space:]]+(\\*[^*[:space:]]*)?" pattern != null
      || throw "sealab.lib.fragments.git: ${pattern} is no pattern of a ref: a full name that starts with refs/, with at most one * and no white space"
    ) allow;
    assert
      builtins.match "[a-z+]+://[^/@]*:[^/@]*@.*" remote == null
      || throw "sealab.lib.fragments.git: the remote holds a password, and each value of the description is in the store";
    # Over HTTP a token is often the user part alone. A remote over SSH
    # names its user there, which is no secret.
    assert
      builtins.match "https?://[^/@]*@.*" remote == null
      || throw "sealab.lib.fragments.git: the remote names a user in a URL of HTTP, which may be a token, and each value of the description is in the store";
    assert
      secret != null
      || builtins.match "(ssh://.*|[^/:]+@[^/:]+:.*)" remote == null
      || throw "sealab.lib.fragments.git: the remote ${remote} is over SSH, and the service has no key for it: give `secret`";
    named "git" name realm (
    {
      config,
      pkgs,
      lib,
      ...
    }:
    let
      packages = self.packages.${pkgs.stdenv.hostPlatform.system};
      keyed = secret != null;
      out = outward {
        inherit
          lib
          name
          network
          ;
        rules = tether;
      };
    in
    {
      assertions = single "git" realm config lib;
      services.sealab = {
        images.git = lib.mkDefault packages.svc-git-image;
        images.work = lib.mkDefault packages.work-image;
        inherit (out.root) tethers networks;
        services = rootServices name realm;
        realms.svc = {
          bind = spans "=/sys/telemetry/write" config lib;
          images = [ "git" ];
          inherit (out.realm) tethers networks;
          directories = {
            "${name}.state" = state;
          }
          // lib.optionalAttrs keyed { "${name}.key" = secret; };
          realms.${realm} = {
            bind = spans "" config lib;
            images = [ "git" ];
            inherit (out.realm) tethers networks;
            volumes = [ "${name}.state:state" ] ++ lib.optional keyed "${name}.key:key:ro";
            daemons.${realm} = {
              image = "git";
              inherit (out.daemon) network;
              serve = [ name ];
              args = [
                "--name"
                name
                "--state"
                "/vol/state"
                "--remote"
                remote
              ]
              ++ lib.optionals keyed [
                "--key"
                "/vol/key/key"
              ]
              ++ lib.concatMap (pattern: [
                "--allow"
                pattern
              ]) allow;
            };
          };
        };
      };
    }
    );

  # The inference service for Anthropic, as a daemon in the realm `svc/REALM`.
  # The root has it as `/svc/NAME` and `/NAME`, and it has the word `agent`,
  # for the image of the agents. `secret` is the directory of the
  # host that holds the key in the file `key`. The images of the agents of
  # the description hold the harness `claude`.
  anthropic =
    {
      secret,
      name ? "anthropic",
      realm ? name,
    }:
    named "anthropic" name realm (
    {
      config,
      pkgs,
      lib,
      ...
    }:
    let
      packages = self.packages.${pkgs.stdenv.hostPlatform.system};
      out = outward {
        inherit lib name;
        rules = "out tls to api.anthropic.com:443";
      };
    in
    {
      assertions = single "anthropic" realm config lib;
      services.sealab = {
        images.ant = lib.mkDefault packages.svc-anthropic-image;
        images.agent = lib.mkDefault packages.agent-image;
        harnesses = [ "claude" ];
        inherit (out.root) tethers networks;
        services = rootServices name realm;
        realms.svc = {
          bind = spans "=/sys/telemetry/write" config lib;
          images = [ "ant" ];
          inherit (out.realm) tethers networks;
          directories."${name}.key" = secret;
          realms.${realm} = {
            bind = spans "" config lib;
            images = [ "ant" ];
            inherit (out.realm) tethers networks;
            volumes = [ "${name}.key:key:ro" ];
            daemons.${realm} = {
              image = "ant";
              inherit (out.daemon) network;
              serve = [ name ];
              args = [
                "--name"
                name
                "--key"
                "/vol/key/key"
              ];
            };
          };
        };
      };
    }
    );

  # The inference service for OpenAI, as a daemon in the realm `svc/REALM`,
  # in the form of `anthropic`, with the same word `agent`. The
  # images of the agents of the description hold the harness `codex`.
  #
  # `secret` is the directory of the host that holds the credential. It is an
  # API key in the file `key`, or, with `login`, the file `auth.json` of a
  # login of the Codex CLI with an account. The service reads a login and
  # never makes it fresh: only a use of the CLI of the host with that
  # directory does, and a login that goes stale gets 401
  # (`docs/reference/inference.md`, "An account login"). The service is
  # told which of the two it serves, so that a file of the one kind is
  # never sent in the form of the other.
  openai =
    {
      secret,
      login ? false,
      name ? "openai",
      realm ? name,
    }:
    named "openai" name realm (
    {
      config,
      pkgs,
      lib,
      ...
    }:
    let
      packages = self.packages.${pkgs.stdenv.hostPlatform.system};
      out = outward {
        inherit lib name;
        rules = if login then "out tls to chatgpt.com:443" else "out tls to api.openai.com:443";
      };
    in
    {
      assertions = single "openai" realm config lib;
      services.sealab = {
        images.oai = lib.mkDefault packages.svc-openai-image;
        images.agent = lib.mkDefault packages.agent-image;
        harnesses = [ "codex" ];
        inherit (out.root) tethers networks;
        services = rootServices name realm;
        realms.svc = {
          bind = spans "=/sys/telemetry/write" config lib;
          images = [ "oai" ];
          inherit (out.realm) tethers networks;
          directories."${name}.key" = secret;
          realms.${realm} = {
            bind = spans "" config lib;
            images = [ "oai" ];
            inherit (out.realm) tethers networks;
            volumes = [ "${name}.key:key:ro" ];
            daemons.${realm} = {
              image = "oai";
              inherit (out.daemon) network;
              serve = [ name ];
              args = [
                "--name"
                name
                "--key"
                (if login then "/vol/key/auth.json" else "/vol/key/key")
                "--kind"
                (if login then "account" else "key")
              ];
            };
          };
        };
      };
    }
    );

  # The inference service for the Antigravity CLI `agy`, as a daemon in the
  # realm `svc/REALM`, in the form of `anthropic`, with the same word
  # `agent`. The images of the agents of the description hold the
  # harness `agy`.
  #
  # `secret` is the directory of the host that holds the login of a Google
  # account in the file `antigravity-oauth-token`. The service reads it and
  # never renews it, and a login ends within the hour. So a second realm,
  # `svc/REALM-login`, holds the directory writable, and its daemon starts
  # a task every two minutes that renews a login within its margin, with
  # the image of the word `agy-login`. A person makes the first login with that
  # image (`docs/reference/install.md`, "A fragment").
  #
  # `access` is a second directory of the host, for the access file, which
  # holds no token that renews the login. With it, the daemon of the renewal
  # writes that file, and the service has this directory and not `secret`.
  antigravity =
    {
      secret,
      access ? null,
      name ? "antigravity",
      realm ? name,
    }:
    assert
      builtins.stringLength realm <= 57
      || throw "sealab.lib.fragments.antigravity: the realm ${realm}-login has a name of more than 63 bytes";
    named "antigravity" name realm (
    {
      config,
      pkgs,
      lib,
      ...
    }:
    let
      packages = self.packages.${pkgs.stdenv.hostPlatform.system};
      out = outward {
        inherit lib name;
        rules = "out tls to daily-cloudcode-pa.googleapis.com:443";
      };
      outLogin = outward {
        inherit lib;
        name = "${name}-login";
        rules = "out tls to oauth2.googleapis.com:443";
      };
    in
    {
      assertions = single "antigravity" realm config lib;
      services.sealab = {
        images.antigravity = lib.mkDefault packages.svc-antigravity-image;
        images.agy-login = lib.mkDefault packages.agy-login-image;
        images.agent = lib.mkDefault packages.agent-image;
        harnesses = [ "agy" ];
        inherit (out.root) networks;
        tethers = lib.mkMerge [
          out.root.tethers
          outLogin.root.tethers
        ];
        services = rootServices name realm;
        realms.svc = {
          bind = spans "=/sys/telemetry/write" config lib;
          images = [
            "antigravity"
            "agy-login"
          ];
          inherit (out.realm) networks;
          tethers = out.realm.tethers ++ outLogin.realm.tethers;
          directories = {
            "${name}.key" = secret;
          }
          // lib.optionalAttrs (access != null) { "${name}.access" = access; };
          realms.${realm} = {
            bind = spans "" config lib;
            images = [ "antigravity" ];
            inherit (out.realm) tethers networks;
            volumes = [ "${name}.${if access == null then "key" else "access"}:key:ro" ];
            daemons.${realm} = {
              image = "antigravity";
              inherit (out.daemon) network;
              serve = [ name ];
              args = [
                "--name"
                name
                "--key"
                "/vol/key/antigravity-oauth-token"
              ];
            };
          };
          realms."${realm}-login" = {
            images = [ "agy-login" ];
            inherit (outLogin.realm) tethers networks;
            volumes = [ "${name}.key:key" ] ++ lib.optional (access != null) "${name}.access:access";
            daemons.renew = {
              image = "agy-login";
              inherit (outLogin.daemon) network;
              cron = "*/2 * * * *";
              env = {
                SEALAB_AGY_LOGIN_DIR = "/vol/key";
              }
              // lib.optionalAttrs (access != null) { SEALAB_AGY_ACCESS_DIR = "/vol/access"; };
              args = [
                "sealab-agy-login"
                "--renew"
              ];
            };
          };
        };
      };
    }
    );
}
