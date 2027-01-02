# A test that boots two machines of NixOS: `host` has sealab with `sealab-tether`, and
# `peer` is another machine on its network. It holds what an `in` rule
# admits to a daemon of a realm when the peer comes from outside the host.
# `sealab-tether` has a test of its own for each source and each family; this
# one holds that sealab gives `sealab-tether` the text, and that the firewall of the
# machine stays the operator's. It also runs `bridge/try.sh` on the host: a bridge
# between two realms through two tethers, and an outage of the far end.
#
# `nix build .#checks.x86_64-linux.tethers` runs it, and needs KVM.
{ self, pkgs }:
let
  packages = self.packages.${pkgs.stdenv.hostPlatform.system};
  # Answers each peer on port 8080 with the address that it sees.
  echo = pkgs.writeText "echo.py" ''
    import socket, threading
    udp = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    udp.bind(("0.0.0.0", 8080))
    def answer():
        while True:
            _, peer = udp.recvfrom(2000)
            udp.sendto(peer[0].encode(), peer)
    threading.Thread(target=answer, daemon=True).start()
    tcp = socket.create_server(("0.0.0.0", 8080))
    while True:
        conn, peer = tcp.accept()
        with conn:
            conn.sendall(peer[0].encode())
  '';
  # ask.py PROTO SOURCE DEST prints the answer, `refused` or `silent`.
  ask = pkgs.writeText "ask.py" ''
    import socket, sys
    kind = {"tcp": socket.SOCK_STREAM, "udp": socket.SOCK_DGRAM}[sys.argv[1]]
    s = socket.socket(socket.AF_INET, kind)
    s.settimeout(2)
    try:
        s.bind((sys.argv[2], 0))
        s.connect((sys.argv[3], 8080))
        if sys.argv[1] == "udp":
            s.send(b"hello")
        print(s.recv(99).decode() or "refused")
    except ConnectionError:
        print("refused")
    except TimeoutError:
        print("silent")
  '';
  machine = addresses: {
    environment.systemPackages = [ pkgs.python3 ];
    networking.interfaces.eth1.ipv4.addresses = map (address: {
      inherit address;
      prefixLength = 24;
    }) addresses;
  };
in
pkgs.testers.runNixOSTest {
  name = "sealab-tethers";

  nodes.host = {
    imports = [
      (machine [ "8.8.4.1" ])
      self.nixosModules.default
    ];
    virtualisation.memorySize = 4096;
    virtualisation.diskSize = 8192;
    virtualisation.cores = 4;
    virtualisation.podman.enable = true;
    # A unit of Quadlet waits for this target, which nothing else of the
    # machine starts.
    systemd.targets.network-online.wantedBy = [ "multi-user.target" ];
    services.sealab.enable = true;
    services.sealab.tetherPackage = packages.sealab-tether;
    services.sealab.realms.first.images = [ "base" ];
  };
  # Two private addresses, and one that is `public`.
  nodes.peer = machine [
    "192.168.1.77"
    "8.8.4.2"
  ];

  testScript = ''
    import json
    import shlex

    def sealab(args, check=True):
        cmd = "su - sealab -c " + shlex.quote("export XDG_RUNTIME_DIR=/run/user/$(id -u); sealab " + args)
        return host.succeed(cmd) if check else host.fail(cmd + " 2>&1")

    def daemon(text):
        """The realm `door` anew, with one daemon and the tether `text`."""
        sealab("realm remove door || true")
        sealab(f"realm bind --tether /door='{text}'")
        sealab("realm new door --image base --tether /door")
        sealab("daemon new echo --realm door base -- python3 -I -u -c " + shlex.quote(open("${echo}").read()))
        host.wait_until_succeeds(f"ss -Hln{'t' if ' tcp ' in text else 'u'} sport = :8080 | grep .", timeout=60)

    def answers(machine, proto, source, dest, want):
        cmd = f"python3 ${ask} {proto} {source} {dest}"
        machine.wait_until_succeeds(f"{cmd} | grep -qxF {want}", timeout=30)

    start_all()
    host.wait_for_unit("multi-user.target")
    peer.wait_for_unit("multi-user.target")
    host.wait_until_succeeds("su - sealab -c 'export XDG_RUNTIME_DIR=/run/user/$(id -u); sealab realm show first'", timeout=180)
    for address in ("192.168.1.77", "8.8.4.2"):
        host.wait_until_succeeds(f"ping -c1 -W1 {address}", timeout=30)

    with subtest("the firewall of the machine stays closed for a tether"):
        daemon("in tcp 8080 from 192.168.1.77/32")
        answers(host, "tcp", "192.168.1.1", "192.168.1.1", "refused")
        answers(peer, "tcp", "192.168.1.77", "192.168.1.1", "silent")
        host.succeed("nixos-firewall-tool open tcp 8080 && nixos-firewall-tool open udp 8080")

    for proto in ("tcp", "udp"):
        no = {"tcp": "refused", "udp": "silent"}[proto]
        with subtest(f"a daemon answers a prefix of the network over {proto}, and no one else"):
            daemon(f"in {proto} 8080 from 192.168.1.77/32")
            answers(peer, proto, "192.168.1.77", "192.168.1.1", "192.168.1.77")
            answers(peer, proto, "192.168.1.2", "192.168.1.1", no)
            answers(peer, proto, "8.8.4.2", "8.8.4.1", no)
        with subtest(f"a daemon answers public addresses over {proto}, and no private one"):
            daemon(f"in {proto} 8080 from public")
            answers(peer, proto, "8.8.4.2", "8.8.4.1", "8.8.4.2")
            answers(peer, proto, "192.168.1.77", "192.168.1.1", no)

    with subtest("the facts of the task name the peer that was refused"):
        tasks = json.loads(sealab("task list --realm door --json"))["tasks"]
        task = next(t["id"] for t in tasks if t["state"] == "running")
        facts = sealab(f"task output --tether --realm door {task}")
        assert '"addr":"192.168.1.77"' in facts and '"ev":"refuse"' in facts, facts

    with subtest("a text that sealab-tether refuses is refused, with its path"):
        refused = sealab("realm bind --tether /bad='in tcp 8081 from any'", check=False)
        assert "/bad" in refused and "sealab-tether" in refused, refused

    with subtest("a bridge through two tethers carries a call, and comes back after an outage"):
        sealab("volume new bridge")
        sealab("realm bind --tether /iroh-in='in udp 47842 from host' --tether /iroh-out='out udp to host:47842'")
        sealab("realm new fill --image base --volume bridge:bridge")
        sealab("task run -i --realm fill base -- sh -c 'cat > /vol/bridge/sealab-bridge && chmod 755 /vol/bridge/sealab-bridge' < ${packages.sealab-bridge}/bin/sealab-bridge")
        sealab("realm remove fill")
        said = host.succeed("su - sealab -c 'export XDG_RUNTIME_DIR=/run/user/$(id -u); sh ${../bridge/try.sh} bridge' 2>&1")
        print(said)
        assert said.rstrip().endswith("PASS"), said

    with subtest("after a boot, the daemon answers the same peer"):
        daemon("in tcp 8080 from 192.168.1.0/24")
        answers(peer, "tcp", "192.168.1.77", "192.168.1.1", "192.168.1.77")
        host.succeed("sync")
        host.shutdown()
        host.start()
        host.wait_for_unit("multi-user.target")
        host.succeed("nixos-firewall-tool open tcp 8080")
        peer.wait_until_succeeds("python3 ${ask} tcp 192.168.1.77 192.168.1.1 | grep -qx 192.168.1.77", timeout=180)
  '';
}
