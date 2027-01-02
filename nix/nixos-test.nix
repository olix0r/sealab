# A test that boots two machines of NixOS. On the first, a user takes the
# module of home-manager as a part of the system's configuration. On the
# second, the module of NixOS states sealab for an account of its own. On
# each, with no program at `/usr/bin` and no step in the account:
#
# - a boot makes the description, its unit says the build of the Linker, and
#   the log of a task comes back from its file;
# - podman finds the init that its flag `--init` gives a container;
# - a switch is refused, and starts nothing again, when the new Linker cannot
#   start on the host;
# - telemetry, the third unit of the system, answers with a span of the Linker;
# - a switch to a configuration with one more realm makes the realm and
#   starts neither the Linker nor the Runner nor the telemetry service
#   again;
# - a switch to a configuration with another text of a unit file starts the
#   Runner again from that text;
# - a switch to a configuration with another image for the two units starts
#   both again with it, and a step back gives them the first image;
# - a switch removes the image that it replaced, at a later run when a
#   container holds the image, and not when a person gave it a name; it
#   removes no image that a person put under a stated name;
# - after a reboot the realm and the daemon are the ones from before.
#
# On the first machine, the home of the user holds the skill with the
# paragraph on Nix. On the second, a switch while the unit runs is not lost,
# and another user who lingers has no Linker and no Runner.
#
# On the second machine also, which has a TPM of the emulator, a secret that
# the host stores reaches a task after a start of the Linker.
#
# On the second machine also, the module gives no `runsc` at first, and sealab
# refuses `sandbox`. After a switch to a configuration with `runscPackage` and
# the image sealab, a task of a realm under `sandbox` runs on gVisor's kernel,
# a task with a part of a volume reads and writes it, and no mount of the image
# sealab stays when the tasks have ended.
#
# On the second machine also, with a remote that the machine itself serves
# over SSH: a switch to a configuration with the fragment of the git
# service makes the service, and a task of a realm clones through it,
# pushes a ref that the service allows, and is refused another.
#
# On the second machine also, with a stand-in for the provider on the
# machine's loopback: a switch to a configuration with the fragment of the
# OpenAI service and the fragment of the Antigravity service makes the two
# services and gives the image of the agents the harnesses Codex and agy,
# and not Claude Code. The front of `codex` in a task of a realm sends its
# task to the stand-in with the key of the service, and the front of `agy`
# with the token of the login. The daemon that renews the login of agy runs
# the program on the login, and a task of its realm can write the login's
# directory.
#
# Last, the two machines join over a bridge, with the image of the bridge
# and with no relay: the second machine lends a service, and a task of the
# first machine calls it by a path.
#
# `nix build .#checks.x86_64-linux.nixos.driver` builds the program of the
# test, and `result/bin/nixos-test-driver` runs it with KVM for a user that
# may use it. A machine reaches the other machine alone, so no task runs
# with a model.
#
# On a slow machine, such as one with no KVM, `SEALAB_TEST_SLOW=4` before
# `result/bin/nixos-test-driver` makes `made()` and `until()` wait four times
# as long.
{
  self,
  pkgs,
  home-manager,
}:
let
  packages = self.packages.${pkgs.stdenv.hostPlatform.system};
  # The version of the Codex CLI that the image must hold.
  codexVersion = pkgs.lib.removePrefix "ARG CODEX_VERSION=" (
    pkgs.lib.findFirst (pkgs.lib.hasPrefix "ARG CODEX_VERSION=") "" (
      pkgs.lib.splitString "\n" (builtins.readFile ../images/agent/Containerfile)
    )
  );

  description = {
    enable = true;
    images.bridge-image = packages.bridge-image;
    realms.first = {
      # The first run of the unit makes this bind.
      bind = [ "/s/telemetry=/sys/telemetry/write" ];
      images = [ "base" ];
      daemons.tick = {
        image = "base";
        args = [
          "sleep"
          "3600"
        ];
      };
    };
  };

  # Three next configurations, each with one change: one more realm,
  # another text of the Runner's unit file, which names the same programs by
  # another spelling of their directory and has the flags of the image sealab
  # and of the certificates, and another build of the image of the two units.
  next = {
    realm.realms.second = {
      # A path of more than one part, as a bind under itself and as the two
      # sides of a bind.
      bind = [
        "/s/telemetry=/sys/telemetry/write"
        "/intake/spans=/sys/telemetry/write"
      ];
      images = [ "base" ];
    };
    text.hostPrograms = pkgs.lib.mkForce "/run/current-system/sw/bin/.";
    text.sealabImage = true;
    text.caFile = "";
    image.image = packages.sealab-image.override (old: {
      config = (old.config or { }) // {
        Labels.generation = "next";
      };
    });
  };

  # A stand-in for the provider of the OpenAI service and of the
  # Antigravity service. It writes the path, the credential and the body of
  # each call to a file. It answers a model call with 400, so that the
  # harness ends at its first one, and the calls of agy for the facts of its
  # account as `standInRealm` of `images/agent/built_test.go` does.
  standin = pkgs.writeText "standin.py" ''
    import http.server, json

    class Handler(http.server.BaseHTTPRequestHandler):
        def body(self):
            if "chunked" not in self.headers.get("transfer-encoding", ""):
                return self.rfile.read(int(self.headers.get("content-length", 0)))
            data = b""
            while True:
                size = int(self.rfile.readline().split(b";")[0], 16)
                data += self.rfile.read(size)
                self.rfile.readline()
                if size == 0:
                    return data

        def do_POST(self):
            call = {
                "path": self.path,
                "authorization": self.headers.get("authorization", ""),
                "body": self.body().decode("utf-8", "replace"),
            }
            with open("/var/log/standin.jsonl", "a") as record:
                record.write(json.dumps(call) + "\n")
            status = 200
            if self.path.endswith(":loadCodeAssist"):
                answer = {"currentTier": {"id": "free-tier"}, "cloudaicompanionProject": "p"}
            elif self.path.endswith(":fetchAvailableModels"):
                answer = {
                    "defaultAgentModelId": "m",
                    "agentModelSorts": [{"displayName": "Recommended", "groups": [{"modelIds": ["m"]}]}],
                    "models": {"m": {"displayName": "M", "model": "MODEL_PLACEHOLDER_M7", "maxTokens": 100000, "maxOutputTokens": 1000}},
                }
            elif self.path.startswith("/v1internal:streamGenerateContent"):
                status = 400
                answer = {"error": {"code": 400, "message": "stand-in: no model", "status": "INVALID_ARGUMENT"}}
            elif self.path.startswith("/v1internal:"):
                answer = {}
            else:
                status = 400
                answer = {"error": {"message": "stand-in: no model", "type": "invalid_request_error", "param": None, "code": None}}
            answer = json.dumps(answer).encode()
            self.send_response(status)
            self.send_header("content-type", "application/json")
            self.send_header("content-length", str(len(answer)))
            self.end_headers()
            self.wfile.write(answer)

    http.server.HTTPServer(("127.0.0.1", 18080), Handler).serve_forever()
  '';

  # The two ends of a bridge between the machines, by commands of the form
  # of `docs/reference/bridge.md`, "The image of a bridge". Each script
  # makes its realms and prints the public key of its end, and with the key
  # of the other end it starts its daemon.
  #
  # The machine `system` lends from a realm `lend`, so that the test holds a
  # name there that the realm of the bridge lacks: `lend` holds `cider` and
  # `perry`, and `lend/user`, the realm of the bridge, binds `cider` alone.
  # `lend/taster` binds `perry`, which shows that the name is there. The
  # service runs in `lend/orchard`, which holds no volume: the bridge alone
  # mounts the volume of the key.
  cider = pkgs.writeText "cider.py" ''
    import sealab

    def press(body):
        return {"cider": "pressed %d apples" % body.get("apples", 0), "caller": sealab.caller()}

    sealab.serve("cider", "presses apples", {"Press": sealab.Endpoint(press, "press apples")})
  '';
  lend = pkgs.writeShellScript "lend" ''
    set -eu
    if [ $# = 0 ]; then
      sealab volume new bridge >/dev/null
      sealab realm bind --network bridge=pasta:--map-guest-addr,none,-u,47842 >/dev/null
      sealab realm new lend --image base --image bridge-image --network bridge --volume bridge:bridge >/dev/null
      sealab realm new lend/orchard --image base >/dev/null
      sealab daemon new cider --realm lend/orchard --serve cider base -- python3 -I -c "$(cat ${cider})" >/dev/null
      sealab realm bind lend --bind /system/cider=./orchard/cider --bind /system/perry=./orchard/cider >/dev/null
      sealab realm new lend/taster --bind /system/perry=/system/perry --image base >/dev/null
      sealab realm new lend/user --bind /cider=/system/cider --image bridge-image --network bridge --volume bridge:bridge >/dev/null
      sealab task run --realm lend/user bridge-image -- key --key /vol/bridge/system.key
    else
      sealab daemon new bridge --realm lend/user --network bridge bridge-image -- \
        --key /vol/bridge/system.key --peer "$1" --connect /run/sealab/sealab.sock --port 47842 >/dev/null
    fi
  '';
  borrow = pkgs.writeShellScript "borrow" ''
    set -eu
    if [ $# = 0 ]; then
      sealab volume new bridge >/dev/null
      sealab realm bind --network bridge=pasta:--map-guest-addr,none >/dev/null
      sealab realm new peers --image bridge-image --network bridge --volume bridge:bridge >/dev/null
      sealab task run --realm peers bridge-image -- key --key /vol/bridge/user.key
    else
      sealab daemon new system --realm peers --serve system --local --network bridge bridge-image -- \
        --key /vol/bridge/user.key --peer "$1" --serve /run/sealab/serve/system.sock --peer-addr "$2:47842" >/dev/null
      sealab realm bind --bind /peers=./peers >/dev/null
      sealab realm new borrow --bind /peers=/peers --image base >/dev/null
    fi
  '';

  machine = {
    virtualisation.memorySize = 4096;
    virtualisation.diskSize = 8192;
    virtualisation.cores = 4;
    virtualisation.podman.enable = true;
    environment.systemPackages = [ pkgs.jq ];
    # A unit of Quadlet waits for this target, which nothing else of the
    # machine starts.
    systemd.targets.network-online.wantedBy = [ "multi-user.target" ];
    # A task with a network waits until the host has a default route.
    networking.defaultGateway = {
      address = "192.168.1.254";
      interface = "eth1";
    };
  };
in
pkgs.testers.runNixOSTest {
  name = "sealab";

  nodes.user = {
    imports = [
      machine
      home-manager.nixosModules.home-manager
    ];
    users.users.alice = {
      isNormalUser = true;
      uid = 1000;
      linger = true;
    };
    # At the first boot of a machine, home-manager places the units of a
    # user while the user manager of a user that lingers starts. A user
    # manager that starts first does not see the units, and home-manager
    # starts no unit in a user manager that is still starting.
    systemd.services."user@1000" = {
      overrideStrategy = "asDropin";
      after = [ "home-manager-alice.service" ];
    };
    home-manager.useGlobalPkgs = true;
    home-manager.useUserPackages = true;
    home-manager.users.alice = {
      imports = [ self.homeModules.default ];
      home.stateVersion = "25.11";
      services.sealab = description // {
        hostPrograms = "/run/current-system/sw/bin";
        skill = {
          description = "/etc/nixos/alice.nix";
          switch = "nixos-rebuild switch --flake /etc/nixos#user";
        };
      };
    };
    specialisation.realm.configuration.home-manager.users.alice.services.sealab = next.realm;
    specialisation.text.configuration.home-manager.users.alice.services.sealab = next.text;
    specialisation.image.configuration.home-manager.users.alice.services.sealab = next.image;
  };

  nodes.system = {
    imports = [
      machine
      self.nixosModules.default
    ];
    # A TPM of the emulator, which seals the key of the store of secrets.
    virtualisation.tpm.enable = true;
    services.sealab = description;
    specialisation.realm.configuration.services.sealab = next.realm;
    specialisation.text.configuration.services.sealab = next.text;
    specialisation.image.configuration.services.sealab = next.image;
    # With the image sealab, a task under `sandbox` has a mount of it, which
    # the end of the task must take away.
    specialisation.sandbox.configuration.services.sealab = {
      runscPackage = pkgs.gvisor;
      sealabImage = true;
    };
    users.users.bob = {
      isNormalUser = true;
      linger = true;
    };

    # The remote of the git service: an account of this machine, over SSH.
    services.openssh.enable = true;
    users.users.git.isNormalUser = true;
    environment.systemPackages = [ pkgs.git ];
    # The port of the bridge that the other machine dials.
    networking.firewall.allowedUDPPorts = [ 47842 ];
    specialisation.git.configuration = {
      imports = [
        (self.lib.fragments.git {
          remote = "git@localhost:repo.git";
          secret = "/var/lib/sealab/secrets/git";
          state = "/var/lib/sealab/git-state";
          allow = [ "refs/heads/dev/*" ];
          network = "lan";
        })
      ];
      # Port 22 of the task's own `localhost` is that of the machine.
      services.sealab.networks.lan = "pasta:--map-guest-addr,none,-T,22";
      services.sealab.realms.code = {
        bind = [ "/s/git=/svc/git" ];
        images = [ "work" ];
      };
    };

    specialisation.harnesses.configuration = {
      imports = [
        (self.lib.fragments.openai { secret = "/var/lib/sealab/secrets/openai"; })
        (self.lib.fragments.antigravity { secret = "/var/lib/sealab/secrets/antigravity"; })
      ];
      # With `sealab-tether`, each service has a tether of its own and no network. The
      # provider is the stand-in on the machine's `localhost`, which a task
      # with a tether finds at 10.255.255.1.
      # The earlier name of `tetherPackage`, which goes on working.
      services.sealab.rasta = packages.sealab-tether;
      services.sealab.tethers."/net/openai" = "out tcp to host:18080";
      services.sealab.tethers."/net/antigravity" = "out tcp to host:18080";
      services.sealab.realms.svc.realms.openai.daemons.openai.args = pkgs.lib.mkAfter [
        "--insecure-upstream"
        "http://10.255.255.1:18080"
      ];
      services.sealab.realms.svc.realms.antigravity.daemons.antigravity.args = pkgs.lib.mkAfter [
        "--insecure-upstream"
        "http://10.255.255.1:18080"
      ];
      # The renewal of the fragment starts each second minute. Here it starts
      # each minute, so that the test waits less for its first task.
      services.sealab.realms.svc.realms.antigravity-login.daemons.renew.cron = pkgs.lib.mkForce "* * * * *";
      services.sealab.realms.pair = {
        bind = [
          "/s/responses=/svc/openai"
          "/s/agy=/svc/antigravity"
        ];
        images = [ "agent" ];
      };
      systemd.services.standin = {
        wantedBy = [ "multi-user.target" ];
        serviceConfig.ExecStart = "${pkgs.python3}/bin/python3 ${standin}";
      };
    };
  };

  testScript = ''
    import concurrent.futures
    import datetime
    import json
    import os

    # What made() and until() wait at most. A run of the driver on a slow
    # machine raises both with SEALAB_TEST_SLOW.
    slow = int(os.environ.get("SEALAB_TEST_SLOW", "1"))
    made_limit = datetime.timedelta(minutes=5 * slow)
    until_limit = datetime.timedelta(minutes=3 * slow)

    def walk(machine, account, paused):
        uid = machine.succeed(f"id -u {account}").strip()

        def user(command):
            return f"su - {account} -c 'export XDG_RUNTIME_DIR=/run/user/{uid}; {command}'"

        def show():
            print(machine.execute(user("systemctl --user status --no-pager \"sealab-*\"; journalctl --user --no-pager -n 80; podman ps -a; podman images") + " 2>&1")[1])

        def made():
            machine.wait_for_unit("multi-user.target")
            machine.wait_for_unit(f"user@{uid}.service")
            status, _ = machine.execute(
                user("until systemctl --user is-active sealab-apply.service; do systemctl --user is-failed sealab-apply.service && exit 1; sleep 1; done"),
                timeout=made_limit,
            )
            if status != 0:
                show()
                raise Exception("the description is not made")

        def until(command):
            status, _ = machine.execute(user(f"until {command}; do sleep 1; done"), timeout=until_limit)
            if status != 0:
                show()
                raise Exception(f"not so: {command}")

        def image():
            return machine.succeed(user("podman image inspect --format {{.Id}} localhost/sealab:dev")).strip()

        # The images with no name, the first image before the others.
        def unnamed():
            found = machine.succeed(user("podman images --all --no-trunc --quiet --filter dangling=true")).replace("sha256:", "").split()
            return sorted(found, key=lambda found: found != first)

        def container():
            return machine.succeed(user("podman container inspect --format {{.Id}} systemd-sealab-runner systemd-sealab-linker")).split()

        def telemetry():
            return machine.succeed(user("podman container inspect --format {{.Id}} systemd-sealab-telemetry")).strip()

        def ids():
            return machine.succeed(user("sealab realm show first --json | jq -r .id; sealab daemon show --realm first tick --json | jq -r .id")).split()

        def spelling(there):
            until(("" if there else "! ") + "podman container inspect --format {{.Config.Cmd}} systemd-sealab-runner | grep -q bin/./podman")
            until(("" if there else "! ") + "podman container inspect --format {{.Config.Cmd}} systemd-sealab-runner | grep -q -e \"--sealab-image localhost/sealab:dev --ca-file= \"")
            made()

        # The newest export that the telemetry service holds has a span.
        follow = 'sealab service call /sys/telemetry/read/Follow "{\\"once\\":true,\\"last\\":1}" | grep -q traceId'

        # When the telemetry service took the oldest export that it holds.
        oldest = 'sealab service call /sys/telemetry/read/Follow "{\\"once\\":true}" | head -n 1 | jq -r .at'

        def switch(configuration):
            machine.succeed(f"/run/booted-system{configuration}/bin/switch-to-configuration test >&2")

        def runs(want):
            until(f"[ \"$(podman container inspect --format {{{{.Image}}}} systemd-sealab-runner)\" = {want} ]")
            until(f"[ \"$(podman container inspect --format {{{{.Image}}}} systemd-sealab-linker)\" = {want} ]")
            made()

        with subtest(f"{account}: a boot makes the description"):
            machine.succeed("for program in podman systemctl journalctl systemd-cat cat mkdir rm timeout systemd-creds; do test ! -e /usr/bin/$program || exit 1; done")
            made()
            until("journalctl --user -b | grep -q \"the Linker that runs has the build\"")
            assert "hello" in machine.succeed(user("sealab task run --realm first base -- echo hello"))
            # The log of a task goes through `sealab-tether`, at the path that
            # the Runner was given, and comes back from its file.
            machine.succeed(user("sealab task run --detach --label noisy --realm first base -- sh -c \"echo oops >&2\""))
            machine.succeed(user("sealab task wait --realm first noisy"))
            until("sealab task output --realm first noisy 2>&1 | grep -q oops")
            first = image()
            runs(first)
            before = ids()
            assert len(before) == 2, before

        # Podman's flag --init needs an init of the host, which is catatonit.
        with subtest(f"{account}: podman finds its init"):
            first_process = machine.succeed(user("podman run --rm --init --pull=never --network=none --entrypoint= localhost/sealab-base:dev cat /proc/1/cmdline"))
            assert first_process.startswith("/run/podman-init"), first_process

        with subtest(f"{account}: the telemetry service takes the span of a call"):
            # The root holds the two paths of the service, and the read
            # service answers with what the Linker sent of the calls above.
            until("sealab service list | grep -q /sys/telemetry/write")
            until("sealab service list | grep -q /sys/telemetry/read")
            until(follow)

        if paused:
            # The unit stops at its start, as a unit does that still loads
            # an image, and a switch to another configuration comes then.
            with subtest(f"{account}: a switch while the unit runs is not lost"):
                mark = "$XDG_RUNTIME_DIR/sealab-apply.script"
                machine.succeed(user(f"rm {mark}; systemctl --user --no-block restart sealab-apply.service; until [ -e {mark} ]; do sleep 0.05; done; systemctl --user kill --signal=SIGSTOP sealab-apply.service"))
                assert "activating" in machine.execute(user("systemctl --user is-active sealab-apply.service"))[1]
                switch("/specialisation/text")
                spelling(True)
                switch("")
                spelling(False)

        # A record of the root that binds a path below /sys is one thing that
        # a start of the Linker refuses. The Linker that runs reads no record
        # again, and keeps the one that comes back.
        with subtest(f"{account}: a switch is refused when the new Linker cannot start"):
            record = machine.succeed(user("echo $HOME/.local/state/sealab/state/root-realm.json")).strip()
            kept = machine.succeed(f"cat {record}")
            other = json.loads(kept)
            other.setdefault("own", {})["/sys/other"] = "first/x"
            write = lambda text: machine.succeed(f"cat > {record} <<'EOF'\n{text}\nEOF")
            started = container()
            write(json.dumps(other))
            status, out = machine.execute("/run/booted-system/specialisation/text/bin/switch-to-configuration test 2>&1")
            assert status != 0, out
            # The line is in the output of the switch, or in the journal of
            # home-manager's unit.
            assert "the record of the root binds /sys/other" in out + machine.succeed("journalctl -b --no-pager"), out
            assert container() == started, "the Linker or the Runner started again"
            spelling(False)
            write(kept)

        with subtest(f"{account}: one more realm starts no unit again"):
            started = container()
            served = telemetry()
            switch("/specialisation/realm")
            until("sealab realm show second >/dev/null 2>&1")
            made()
            assert container() == started, "the Linker or the Runner started again"
            assert telemetry() == served, "the telemetry service started again"
            # The new realm holds its two binds of more than one part, and
            # a task of it reaches the service by each.
            held = json.loads(machine.succeed(user("sealab realm show second --json")))["services"]
            assert sorted(s["name"] for s in held) == ["/intake/spans", "/s/telemetry"], held
            first_held = json.loads(machine.succeed(user("sealab realm show first --json")))["services"]
            assert [s["name"] for s in first_held] == ["/s/telemetry"], first_held
            for path in ["/s/telemetry", "/intake/spans"]:
                machine.succeed(user(f"sealab task run --realm second base -- sealab service describe {path} | grep -q opentelemetry.io/otlp/v1"))
            assert image() == first

        with subtest(f"{account}: another text of a unit file starts the Runner again from it"):
            served = telemetry()
            switch("/specialisation/text")
            spelling(True)
            assert image() == first
            # The unit file of the telemetry service names the same
            # directory, so the service starts again too.
            assert telemetry() != served, "the telemetry service did not start again"
            switch("")
            spelling(False)
            assert ids() == before

        with subtest(f"{account}: another image starts the two units again with it"):
            # An image with no name that no switch loaded, and a container
            # that holds the first image.
            machine.succeed(user("tar -c -C /var/empty . | podman import --quiet - >/dev/null"))
            (other,) = unnamed()
            machine.succeed(user("podman create --name hold localhost/sealab:dev >/dev/null"))
            switch("/specialisation/image")
            until(f"[ \"$(podman image inspect --format {{{{.Id}}}} localhost/sealab:dev)\" != {first} ]")
            runs(image())
            assert ids() == before

        with subtest(f"{account}: a switch removes the image that it replaced, when no container holds it"):
            # The container holds the first image, so it stays, and the
            # unit says so.
            until("journalctl --user -b | grep -q \"the old image .* stays\"")
            made()
            assert unnamed() == [first, other], unnamed()
            # The next run of the unit removes it, and not the image that
            # no switch loaded.
            machine.succeed(user("podman rm hold >/dev/null"))
            machine.succeed(user("systemctl --user restart sealab-apply.service"))
            assert unnamed() == [other], unnamed()

        with subtest(f"{account}: a step back gives the image of the generation before"):
            second = image()
            # A name that a person gave the second image.
            machine.succeed(user(f"podman tag {second} localhost/kept:dev"))
            switch("")
            until(f"[ \"$(podman image inspect --format {{{{.Id}}}} localhost/sealab:dev)\" = {first} ]")
            runs(first)
            assert "back" in machine.succeed(user("sealab task run --realm first base -- echo back"))

        with subtest(f"{account}: a switch removes no image that has a name, and none that it did not load"):
            # The second image lost the stated name and has the person's
            # name, so it stays and leaves the list.
            until("! test -e $HOME/.local/state/sealab-nix/old-images")
            machine.succeed(user(f"podman image exists {second}"))
            assert unnamed() == [other], unnamed()
            machine.succeed(user("podman rmi localhost/kept:dev >/dev/null"))
            # A person puts another image under the stated name. The unit
            # loads its own image again, and the person's image stays.
            machine.succeed(user(f"podman tag {other} localhost/sealab:dev"))
            machine.succeed(user("systemctl --user restart sealab-apply.service"))
            assert image() == first
            assert unnamed() == [other], unnamed()

        with subtest(f"{account}: the realm and the daemon are the same after a reboot"):
            kept = machine.succeed(user(oldest)).strip()
            assert kept != "", "the telemetry service holds no export"
            machine.shutdown()
            machine.start()
            made()
            runs(first)
            assert ids() == before
            # The unit starts none of the three again at a boot.
            for unit in ["sealab-runner", "sealab-linker", "sealab-telemetry"]:
                assert machine.succeed(user(f"journalctl --user --boot --unit {unit}.service --output cat | grep -c ^Started")).strip() == "1", unit
            assert "again" in machine.succeed(user("sealab task run --realm first base -- echo again"))
            # The store of the telemetry is on the disk: the oldest export
            # is the one from before the boot.
            until(follow)
            assert machine.succeed(user(oldest)).strip() == kept

    start_all()
    # Each walk uses its own machine alone, so the two go at the same time.
    with concurrent.futures.ThreadPoolExecutor() as both:
        walks = [both.submit(walk, user, "alice", False), both.submit(walk, system, "sealab", True)]
    for done in walks:
        done.result()

    with subtest("the home of a user holds the skill with the paragraph on Nix"):
        skill = "/home/alice/.claude/skills/sealab/SKILL.md"
        # The file begins with each line that the installed binary writes,
        # but the comment that names `sealab skill setup`.
        user.succeed("su - alice -c 'HOME=/tmp/plain sealab skill setup'")
        user.succeed("grep -v '^<!--' /tmp/plain/.claude/skills/sealab/SKILL.md > /tmp/want; test -s /tmp/want")
        user.succeed(f"grep -v '^<!--' {skill} | cmp -n $(stat -c %s /tmp/want) /tmp/want -")
        user.fail(f"grep -F 'Remove it with' {skill}")
        user.succeed(f"grep -F 'The file `/etc/nixos/alice.nix`' {skill}")
        user.succeed(f"grep -F 'run `nixos-rebuild switch --flake /etc/nixos#user`' {skill}")
        # The paragraph names the unit that an agent reads after a switch,
        # and the function that states an image of tools.
        user.succeed(f"grep -F 'is-active sealab-apply' {skill}")
        user.succeed(f"grep -F 'sealab.lib.shellImage' {skill}")
        # The commands of the binary refuse the file of the module.
        user.fail("su - alice -c 'sealab skill setup'")
        user.fail("su - alice -c 'sealab skill remove'")
        user.succeed(f"test -L {skill}")

    with subtest("an administrator reaches the account"):
        system.succeed("sudo -iu sealab sh -c 'export XDG_RUNTIME_DIR=/run/user/$(id -u); sealab realm show first'")
        # The module of NixOS places no skill. The account places the one
        # of the package itself, which holds no paragraph on Nix.
        system.succeed("sudo -iu sealab sealab skill setup")
        system.succeed("grep -q 'sealab skill' /var/lib/sealab/.claude/skills/sealab/SKILL.md")
        system.fail("grep -q 'stated in Nix' /var/lib/sealab/.claude/skills/sealab/SKILL.md")

    with subtest("another user who lingers has no Linker and no Runner"):
        bob = "su - bob -c 'export XDG_RUNTIME_DIR=/run/user/$(id -u); "
        system.wait_until_succeeds(bob + "systemctl --user is-system-running'")
        system.fail(bob + "systemctl --user cat sealab-linker.service'")
        system.fail(bob + "systemctl --user cat sealab-runner.service'")
        system.fail(bob + "systemctl --user is-active sealab-apply.service'")

    sealab = "su - sealab -c 'export XDG_RUNTIME_DIR=/run/user/$(id -u); "

    # The step before the start of the Linker finds its programs in the
    # PATH of no user unit, and opens the store all the same. The value is
    # made up.
    with subtest("a task reads a secret of the store after a start of the Linker"):
        system.succeed(sealab + "printf %s MADE-UP-SECRET-nixos | sealab secret set nixos/test'")
        system.succeed(sealab + "systemctl --user restart sealab-linker.service'")
        value = system.succeed(sealab + "sealab task run --realm first --secret key=nixos/test base -- cat /secrets/key'")
        assert "MADE-UP-SECRET-nixos" in value, value

    with subtest("a task under sandbox runs under the runsc of the module"):
        refused = system.fail(sealab + "sealab realm new box --sandbox --image base 2>&1'")
        assert "without the path of runsc" in refused, refused
        system.succeed("/run/booted-system/specialisation/sandbox/bin/switch-to-configuration test >&2")
        system.wait_until_succeeds(sealab + "podman container inspect --format {{.Config.Cmd}} systemd-sealab-runner | grep -q -e --sealab-runsc'", timeout=300)
        system.wait_until_succeeds(sealab + "systemctl --user is-active sealab-apply.service'", timeout=300)
        system.succeed(sealab + "sealab volume new data >/dev/null'")
        system.succeed(sealab + "sealab realm new box --sandbox --image base --volume data:data >/dev/null'")
        kernel = system.succeed(sealab + "sealab task run --realm box base -- uname -r'")
        assert "gvisor" in kernel, kernel

        # A rootless podman lists its mounts of images in its user namespace
        # alone. The list shows the mount of a task that runs, so an empty
        # list says that no mount stays.
        mounts = sealab + "podman unshare podman image mount'"
        system.succeed(sealab + "sealab task run --detach --label held --realm box base -- sleep 60'")
        system.wait_until_succeeds(mounts + " | grep -q .", timeout=60)
        system.succeed(sealab + "sealab task stop --realm box held'")

        # The first task of the realm owns the fresh volume and makes the
        # directory that the realm below takes as a part.
        system.succeed(sealab + "sealab task run --realm box base -- sh -c \"mkdir /vol/data/part && echo seed > /vol/data/part/seed\"'")
        system.succeed(sealab + "sealab realm new box/part --image base --volume data/part:part >/dev/null'")
        read = system.succeed(sealab + "sealab task run --realm box/part base -- sh -c \"cat /vol/part/seed && echo back > /vol/part/new\"'")
        assert read.strip() == "seed", read
        back = system.succeed(sealab + "sealab task run --realm box base -- cat /vol/data/part/new'")
        assert back.strip() == "back", back

        # The unit of a task releases its mounts after its processes end.
        system.wait_until_succeeds(f"test -z \"$({mounts})\"", timeout=60)
        system.succeed("/run/booted-system/bin/switch-to-configuration test >&2")
        system.wait_until_fails(sealab + "podman container inspect --format {{.Config.Cmd}} systemd-sealab-runner | grep -q -e --sealab-runsc'", timeout=300)
        system.wait_until_succeeds(sealab + "systemctl --user is-active sealab-apply.service'", timeout=300)

    with subtest("a realm clones and pushes through the git service"):
        commit = "git -c user.name=test -c user.email=test@localhost commit -q --allow-empty -m"
        system.wait_for_open_port(22)
        system.succeed(f"su - git -c 'git init -q --bare -b main repo.git && git clone -q repo.git work && cd work && {commit} first && git push -q origin HEAD:main && mkdir -m 700 ~/.ssh'")
        # The key of the service, the host key of the remote, and the
        # directory of the copy, each in a directory of the account.
        system.succeed("su - sealab -c 'install -d -m 700 secrets secrets/git git-state && ssh-keygen -q -t ed25519 -N \"\" -f secrets/git/key && ssh-keyscan -t ed25519 localhost > secrets/git/known_hosts'")
        system.succeed("install -o git -m 600 /var/lib/sealab/secrets/git/key.pub /home/git/.ssh/authorized_keys")
        system.succeed("/run/booted-system/specialisation/git/bin/switch-to-configuration test >&2")
        system.wait_until_succeeds(sealab + "sealab service list | grep -Eq \"^/?git \"'", timeout=300)
        system.wait_until_succeeds(sealab + "sealab realm show code >/dev/null 2>&1'", timeout=300)
        # A task commits with the identity of the image, as git and as jj.
        task = sealab + "sealab task run --realm code work -- sh -c \"cd /tmp && git clone -q sealab::s/git r && cd r && git commit -q --allow-empty -m second && "
        subjects = system.succeed(task + "git log --format=%s && git push -q origin HEAD:refs/heads/dev/x\"'")
        assert "first" in subjects, subjects
        system.succeed("su - git -c 'git --git-dir repo.git log --format=%s dev/x | grep -qx second'")
        system.succeed(sealab + "sealab task run --realm code work -- sh -c \"cd /tmp && jj git clone sealab::s/git j && cd j && jj new main@origin -m third && jj bookmark create dev/y -r @ && jj git push --bookmark dev/y\"' >&2")
        system.succeed("su - git -c 'git --git-dir repo.git log --format=%s dev/y | grep -qx third'")
        # The service allows no push to another ref: the clone and the
        # commit pass, the push fails, and its message names the patterns.
        system.succeed(task + "if git push -q origin HEAD:refs/heads/main 2>/tmp/refusal; then exit 1; fi; grep -F refs/heads/dev/ /tmp/refusal\"'")
        system.succeed("su - git -c 'test \"$(git --git-dir repo.git log --format=%s main)\" = first'")

    with subtest("the front of codex sends its task through the OpenAI service"):
        # A made-up key: the stand-in is the provider.
        system.succeed("su - sealab -c 'install -d -m 700 secrets/openai && echo sk-made-up-for-the-test > secrets/openai/key && chmod 600 secrets/openai/key'")
        # A made-up login of agy that ends in 3 minutes, so that the first
        # task of the daemon of the renewal takes it up.
        login = '{"token":{"access_token":"ya29.made-up-for-the-test","token_type":"Bearer","refresh_token":"made-up","expiry":"%s"},"auth_method":"consumer","id_token_email":"nobody@example.invalid"}'
        soon = system.succeed("date -u -d '+3 minutes' +%Y-%m-%dT%H:%M:%SZ").strip()
        system.succeed("su - sealab -c 'install -d -m 700 secrets/antigravity'")
        system.succeed(f"install -o sealab -g sealab -m 600 /dev/stdin /var/lib/sealab/secrets/antigravity/antigravity-oauth-token <<'EOF'\n{login % soon}\nEOF")
        # The login by SSH of the test before leaves the user manager of
        # `git`, which stops some seconds later. A switch ends with the
        # status 4 when a user manager stops during it.
        system.wait_until_succeeds("test $(systemctl show -p ActiveState --value user@$(id -u git).service) = inactive")
        system.succeed("/run/booted-system/specialisation/harnesses/bin/switch-to-configuration test >&2")
        system.wait_for_unit("standin.service")
        system.wait_until_succeeds(sealab + "sealab service list | grep -Eq \"^/?openai \"'", timeout=300)
        system.wait_until_succeeds(sealab + "sealab realm show pair >/dev/null 2>&1'", timeout=300)
        # The image of the agents holds the harness of the fragment, the
        # release that the Containerfile names, with the programs that Codex
        # finds beside itself, and no other harness.
        agent = sealab + "sealab task run --realm pair agent -- "
        version = system.succeed(agent + "codex --version'").strip()
        assert version == "codex-cli ${codexVersion}", version
        system.succeed(agent + "sh -c \"test -x /opt/codex/bin/codex-code-mode-host && command -v agy && ! command -v claude && ! test -e /usr/local/libexec/sealab/claude\"'")
        # The task has no variable of a harness, so the front gives Codex its
        # credential. The stand-in answers 400, so the task fails.
        system.fail(agent + "codex \"Say the word sealabtask.\"' >&2")
        calls = system.succeed("cat /var/log/standin.jsonl")
        assert "/v1/responses" in calls and "sealabtask" in calls, calls
        assert "Bearer sk-made-up-for-the-test" in calls, calls

    with subtest("a fragment gives its service a tether when the description has sealab-tether"):
        # Each of the three daemons has the tether of its own realm alone.
        # `svc` was there before, for the git service, which keeps its network.
        rules = {"openai": "out tcp to host:18080", "antigravity": "out tcp to host:18080", "antigravity-login": "out tls to oauth2.googleapis.com:443"}
        for name, text in rules.items():
            realm = json.loads(system.succeed(sealab + f"sealab realm show svc/{name} --json'"))
            assert realm["tethers"] == [{"name": f"/net/{name}", "text": text}], realm
            assert "networks" not in realm, realm
        daemons = json.loads(system.succeed(sealab + "sealab daemon list --json'"))["daemons"]
        networks = {d["realm"]: d.get("network") for d in daemons if d["realm"].startswith("svc/")}
        assert networks == {"svc/git": "lan"} | {f"svc/{name}": None for name in rules}, networks

    with subtest("the front of agy sends its task through the Antigravity service, and a daemon renews the login"):
        system.wait_until_succeeds(sealab + "sealab service list | grep -Eq \"^/?antigravity \"'", timeout=300)
        # The image of the login holds what the program runs: `agy` with
        # its loader, and the certificates for a call to Google. The
        # program prints the same line when one of them is missing as when
        # no address answers, so the step looks at each.
        login_task = sealab + "sealab task run --realm svc/antigravity-login agy-login -- "
        system.succeed(login_task + "sh -c \"/usr/local/libexec/sealab/agy --version && jq --version && timeout 5 true && cmp /bin/sh /bin/sh && test -s /etc/ssl/certs/ca-certificates.crt\"'")
        # A task of the realm writes the directory of the login, as the
        # program must when a renewal succeeds.
        system.succeed(login_task + "sh -c \"touch /vol/key/probe && rm /vol/key/probe\"'")
        # The daemon of the renewal starts a task each minute here,
        # which runs the program on the login. The login is within the
        # margin, and no address of Google answers here, so the renewal
        # fails, and the program says so and keeps the login.
        system.wait_until_succeeds(sealab + "sealab task list --realm svc/antigravity-login | grep -q \"sealab-agy-login: the login did not renew\"'", timeout=300)
        system.succeed("grep -q ya29.made-up-for-the-test /var/lib/sealab/secrets/antigravity/antigravity-oauth-token")
        # A login that lasts, in place of the first by a rename, as the
        # program puts one. The service reads the file at each call.
        system.succeed(f"install -o sealab -g sealab -m 600 /dev/stdin /var/lib/sealab/secrets/antigravity/next <<'EOF'\n{login % '2099-01-01T00:00:00Z'}\nEOF")
        system.succeed("mv /var/lib/sealab/secrets/antigravity/next /var/lib/sealab/secrets/antigravity/antigravity-oauth-token")
        system.succeed(agent + "agy --version'")
        system.succeed("rm /var/log/standin.jsonl")
        system.execute(agent + "agy \"Say the word sealabtask.\"' >&2")
        calls = system.succeed("cat /var/log/standin.jsonl")
        model = [call for call in calls.splitlines() if ":streamGenerateContent?alt=sse" in call]
        assert model and "sealabtask" in model[0], calls
        assert "Bearer ya29.made-up-for-the-test" in model[0], calls

    with subtest("a task of one machine calls a service of the other machine over a bridge"):
        lender = "su - sealab -c 'export XDG_RUNTIME_DIR=/run/user/$(id -u); "
        borrower = "su - alice -c 'export XDG_RUNTIME_DIR=/run/user/$(id -u); "
        address = system.succeed("ip -4 -o addr show dev eth1").split()[3].split("/")[0]
        # Each end makes its key file in its volume, and gives its public key.
        key_system = system.succeed(lender + "${lend}'").split()[-1]
        key_user = user.succeed(borrower + "${borrow}'").split()[-1]
        system.succeed(lender + f"${lend} {key_user}'")
        user.succeed(borrower + f"${borrow} {key_system} {address}'")
        # The link comes up some seconds after the two daemons start.
        call = borrower + "sealab task run --realm borrow base -- sealab service call /peers/system/"
        user.wait_until_succeeds(call + "cider/Press \"{\\\"apples\\\": 3}\"' | grep -q \"pressed 3 apples\"", timeout=180)
        # The service saw one caller: the task of the daemon `bridge`, in the
        # realm that its own machine made for the other machine.
        answer = json.loads(user.succeed(call + "cider/Press \"{}\"'"))
        realm = system.succeed(lender + "sealab realm show lend/user --json' | jq -r .id").strip()
        daemons = json.loads(system.succeed(lender + "sealab task list --realm lend/user --json'")).get("daemons", [])
        assert [daemon["name"] for daemon in daemons] == ["bridge"], daemons
        assert answer["caller"] == f"/{realm}/{daemons[0]['id']}/{daemons[0]['task']}", answer
        # The bridge takes datagrams from any sender, so it is not the root of
        # its container: its process is not the account's on the machine.
        system.succeed("pgrep -x sealab-bridge")
        system.fail("pgrep -u sealab -x sealab-bridge")
        user.succeed("pgrep -x sealab-bridge")
        user.fail("pgrep -u alice -x sealab-bridge")
        # Its user is the one of the base image: a task of `base` with the
        # volume owns the key file that the bridge made.
        user.succeed(borrower + "sealab realm new peek --image base --volume bridge:bridge'")
        user.succeed(borrower + "sealab task run --realm peek base -- test -O /vol/bridge/user.key'")
        # The realm `lend` holds `perry` beside `cider`, and a task of
        # `lend/taster` reaches it. The realm of the bridge does not bind it.
        system.succeed(lender + "sealab task run --realm lend/taster base -- sealab service call /system/perry/Press \"{}\"' | grep -q pressed")
        refused = user.fail(call + "perry/Press \"{}\" 2>&1'")
        assert "not_found" in refused, refused
        # A realm of the borrowing machine takes one service of a peer: a bind
        # goes on below the name that the bridge serves.
        user.succeed(borrower + "sealab realm new below --bind /cider=/peers/system/cider --image base'")
        user.succeed(borrower + "sealab task run --realm below base -- sealab service call /cider/Press \"{}\"' | grep -q pressed")
        user.succeed(borrower + "sealab realm new whole --bind /system=/peers/system --image base'")
        user.succeed(borrower + "sealab task run --realm whole base -- sealab service call /system/cider/Press \"{}\"' | grep -q pressed")
  '';
}
