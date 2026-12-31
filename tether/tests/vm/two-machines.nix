# Two machines: `host` runs `sealab-tether up` for a plain user, and `peer` is another
# machine on its network. The test holds what `from` admits to a port that an
# `in` allowance claims, from outside the host.
#
# The peer has two private addresses, one address that is `public`, and the
# same for IPv6. `host` has no firewall here: sealab-tether is the wall under test.
{ pkgs, tether }:
pkgs.testers.runNixOSTest {
  name = "sealab-tether-two-machines";
  nodes =
    let
      machine = ip4: ip6: {
        virtualisation.memorySize = 2048;
        virtualisation.cores = 2;
        networking.firewall.enable = false;
        networking.interfaces.eth1.ipv4.addresses = map (address: {
          inherit address;
          prefixLength = 24;
        }) ip4;
        networking.interfaces.eth1.ipv6.addresses = map (address: {
          inherit address;
          prefixLength = 64;
        }) ip6;
        environment.systemPackages = [ pkgs.python3 ];
      };
    in
    {
      host = {
        imports = [ (machine [ "8.8.4.1" ] [ "2a01:4f8:1:1::1" "fd77::1" ]) ];
        virtualisation.podman.enable = true;
        users.users.alice = {
          isNormalUser = true;
          uid = 1000;
          linger = true;
        };
        environment.systemPackages = [ tether ];
      };
      peer = machine [ "192.168.1.77" "8.8.4.2" ] [ "2a01:4f8:1:1::2" "fd77::2" ];
    };

  testScript = ''
    import json

    ECHO = "${./echo.py}"
    PEER = "python3 ${./peer.py}"
    DIR = "/run/user/1000"

    def alice(cmd):
        return f"su - alice -c 'export XDG_RUNTIME_DIR={DIR} DBUS_SESSION_BUS_ADDRESS=unix:path={DIR}/bus; {cmd}'"

    def start(allow):
        """`sealab-tether up` with the set `allow`, and a task on port 8080 in its namespace."""
        host.succeed(alice(f"rm -f {DIR}/facts; systemd-run --user --collect --unit=tether --property=Type=notify --property=NotifyAccess=all --setenv=PATH=/run/wrappers/bin:/run/current-system/sw/bin podman unshare sealab-tether up --allow \"{allow}\" --facts {DIR}/facts --at {DIR}/net"))
        host.succeed(alice(f"systemd-run --user --collect --unit=task --setenv=PATH=/run/wrappers/bin:/run/current-system/sw/bin podman unshare nsenter --net={DIR}/net python3 {ECHO} 8080"))
        host.wait_until_succeeds("journalctl --no-pager _SYSTEMD_USER_UNIT=task.service | grep -c listening | grep -qx $(cat /tmp/n)", timeout=20)

    def stop():
        host.succeed(alice("systemctl --user stop task tether"))
        host.wait_until_fails("ss -Hltun sport = :8080 | grep .", timeout=10)

    def facts(**want):
        lines = [json.loads(l) for l in host.succeed(f"cat {DIR}/facts").splitlines()]
        return [f for f in lines if all(f.get(k) == v for k, v in want.items())]

    def ask(machine, proto, source, dest, want):
        got = machine.succeed(f"{PEER} {proto} {source} {dest} 8080").strip()
        assert got.startswith(want), f"{proto} {source} to {dest}: {got!r}, and not {want!r}"

    count = 0
    def run_task(allow):
        global count
        count += 1
        host.succeed(f"echo {count} > /tmp/n")
        start(allow)

    # What a peer that the set does not admit gets: a reset, or no answer.
    NO = {"tcp": "refused", "udp": "silent"}

    start_all()
    host.wait_for_unit("user@1000.service")
    peer.wait_for_unit("multi-user.target")
    host.wait_for_unit("multi-user.target")
    for a in ("192.168.1.2", "192.168.1.77", "8.8.4.2", "2a01:4f8:1:1::2", "fd77::2"):
        host.wait_until_succeeds(f"ping -c1 -W1 {a}", timeout=30)

    for proto in ("tcp", "udp"):
        with subtest(f"in {proto} from a prefix admits that prefix alone"):
            run_task(f"in {proto} 8080 from 192.168.1.2/32")
            ask(peer, proto, "192.168.1.2", "192.168.1.1", f"{proto} 192.168.1.2")
            ask(peer, proto, "192.168.1.77", "192.168.1.1", NO[proto])
            ask(peer, proto, "8.8.4.2", "8.8.4.1", NO[proto])
            ask(peer, proto, "2a01:4f8:1:1::2", "2a01:4f8:1:1::1", NO[proto])
            other = "udp" if proto == "tcp" else "tcp"
            assert not host.execute(f"ss -Hl{other[0]}n sport = :8080 | grep .")[1], "the other protocol is claimed"
            opened = facts(ev="open", dir="in", proto=proto)
            assert [f["addr"] for f in opened] == ["192.168.1.2"], opened
            assert "192.168.1.77" in [f.get("addr") for f in facts(ev="refuse", dir="in")], facts()
            stop()

        with subtest(f"in {proto} from a wide prefix admits no address of the host"):
            run_task(f"in {proto} 8080 from 192.168.1.0/24")
            ask(peer, proto, "192.168.1.2", "192.168.1.1", f"{proto} 192.168.1.2")
            ask(peer, proto, "192.168.1.77", "192.168.1.1", f"{proto} 192.168.1.77")
            ask(host, proto, "192.168.1.1", "192.168.1.1", NO[proto])
            ask(host, proto, "127.0.0.1", "127.0.0.1", NO[proto])
            stop()

        with subtest(f"in {proto} from public admits no private address"):
            run_task(f"in {proto} 8080 from public")
            ask(peer, proto, "8.8.4.2", "8.8.4.1", f"{proto} 8.8.4.2")
            ask(peer, proto, "2a01:4f8:1:1::2", "2a01:4f8:1:1::1", f"{proto} 2a01:4f8:1:1::2")
            ask(peer, proto, "192.168.1.2", "192.168.1.1", NO[proto])
            ask(peer, proto, "fd77::2", "fd77::1", NO[proto])
            ask(host, proto, "8.8.4.1", "8.8.4.1", NO[proto])
            stop()

        with subtest(f"in {proto} from an IPv6 prefix"):
            run_task(f"in {proto} 8080 from [fd77::]/64")
            ask(peer, proto, "fd77::2", "fd77::1", f"{proto} fd77::2")
            ask(peer, proto, "2a01:4f8:1:1::2", "2a01:4f8:1:1::1", NO[proto])
            stop()

        with subtest(f"in {proto} from host admits no other machine"):
            run_task(f"in {proto} 8080 from host")
            ask(host, proto, "127.0.0.1", "127.0.0.1", f"{proto} 10.255.255.1")
            ask(host, proto, "192.168.1.1", "192.168.1.1", f"{proto} 10.255.255.1")
            for source, dest in (("192.168.1.2", "192.168.1.1"), ("8.8.4.2", "8.8.4.1"), ("fd77::2", "fd77::1")):
                ask(peer, proto, source, dest, NO[proto])
            stop()

    with subtest("another machine that writes the host's address as its source reaches no task"):
        run_task("in udp 8080 from host")
        host.succeed("sysctl -w net.ipv4.conf.all.rp_filter=0 net.ipv4.conf.eth1.rp_filter=0 net.ipv4.conf.all.accept_local=1 net.ipv4.conf.eth1.accept_local=1")
        # A plain socket of the host takes the same datagrams, so they arrive.
        host.succeed("systemd-run --unit=plain python3 -c 'import socket; s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); s.bind((\"0.0.0.0\", 8081)); [open(\"/tmp/plain\", \"a\").write(s.recvfrom(99)[1][0] + \"\\n\") for _ in iter(int, 1)]'")
        host.wait_until_succeeds("ss -Hlun sport = :8081 | grep .", timeout=10)
        for source in ("192.168.1.1", "8.8.4.1"):
            for port in (8081, 8080):
                peer.succeed(f"{PEER} forge {source} 192.168.1.1 {port}")
        host.wait_until_succeeds("grep -qx 192.168.1.1 /tmp/plain && grep -qx 8.8.4.1 /tmp/plain", timeout=10)
        host.sleep(2)
        assert not facts(ev="open"), facts()
        ask(host, "udp", "127.0.0.1", "127.0.0.1", "udp 10.255.255.1")
        stop()

    with subtest("300 connections at once, and 256 MiB there and back, from another machine"):
        run_task("in tcp 8080 from 192.168.1.0/24")
        ask(peer, "many", "192.168.1.2", "192.168.1.1", "many 300")
        ask(peer, "bulk", "192.168.1.2", "192.168.1.1", "bulk same")
        stop()

    with subtest("an `in` allowance opens nothing outward"):
        run_task("in tcp 8080 from 192.168.1.0/24; in udp 8080 from 192.168.1.0/24")
        peer.succeed("systemd-run --unit=web python3 -m http.server 9000")
        host.wait_until_succeeds("python3 -c \"import socket; socket.create_connection((\\\"192.168.1.2\\\", 9000), 2)\"", timeout=20)
        host.fail(alice(f"podman unshare nsenter --net={DIR}/net python3 -c \"import socket; socket.create_connection((\\\"192.168.1.2\\\", 9000), 5)\""))
        stop()

    with subtest("nothing is left"):
        host.succeed(f"test ! -e {DIR}/net -a ! -e {DIR}/net.lock")
        host.fail("pgrep -f '^sealab-tether.*: network:'")
  '';
}
