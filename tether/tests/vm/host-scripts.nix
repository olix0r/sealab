# Two machines: `host` runs the scripts of `tests/host/` and the walk as a
# plain user with rootless podman, and `far` stands for each far host that a
# script names.
#
# A machine of a test has no network but its own. So `far` holds the public
# addresses that the scripts dial, answers the names that they look up,
# serves TLS at port 443 for those names under an authority of this test,
# and answers a datagram at port 123 with 48 bytes from the address that the
# datagram went to. `host` routes each
# address through `far`, and the image of the tasks trusts that authority.
#
# `host` also runs the tests of the crate that need such a user or an IPv4
# route, which `cargo test` leaves out.
#
# `host` has `net.ipv4.conf.all.src_valid_mark` 1, so each script also holds
# that a host with that setting works.
{
  pkgs,
  tether,
}:
let
  lib = pkgs.lib;
  # The tree of `tether/`: run.sh reads `examples/podman/seccomp.json` beside
  # its own directory.
  src = ../..;
  # The build that misbehaves on purpose, for slice3.sh and the walk.
  misbehave = tether.overrideAttrs (_: {
    cargoBuildFeatures = [ "misbehave" ];
    doCheck = false;
  });
  # The tests that the build leaves out: those of `tests/cli.rs` that need
  # root of a user namespace, and the one of the opener that needs an IPv4
  # route. A test names the program by the path of its build, so the target
  # directory is in the store.
  ignored = tether.overrideAttrs (_: {
    pname = "sealab-tether-ignored-tests";
    buildPhase = ''
      runHook preBuild
      export CARGO_TARGET_DIR=$out/target
      cargo test --release --locked --offline --no-run --bins --test cli --message-format json >built.json
      runHook postBuild
    '';
    doCheck = false;
    installPhase = ''
      mkdir -p $out/tests
      ${pkgs.jq}/bin/jq -r 'select(.profile.test == true and .executable != null) | "\(.target.name) \(.target.kind[0]) \(.executable)"' built.json |
        while read -r name kind file; do cp "$file" "$out/tests/$name-$kind"; done
      find $out/target -type f ! -path "$out/target/release/sealab-tether" -delete
      find $out/target -type d -empty -delete
      test -x $out/target/release/sealab-tether
      test -x $out/tests/cli-test
      test -x $out/tests/sealab-tether-bin
    '';
    postInstall = "";
  });
  names = [
    "example.com"
    "example.org"
    "one.one.one.one"
  ];
  certs = pkgs.runCommand "sealab-tether-far-certs" { nativeBuildInputs = [ pkgs.openssl ]; } ''
    mkdir $out
    # The default context of Python refuses an authority with no key usage.
    openssl req -x509 -newkey rsa:2048 -nodes -days 3650 -subj "/CN=authority of the test" \
      -addext "keyUsage=critical,keyCertSign,cRLSign" \
      -keyout ca.key -out $out/ca.pem
    openssl req -newkey rsa:2048 -nodes -subj "/CN=example.com" -keyout $out/key.pem -out leaf.csr
    echo "subjectAltName=${lib.concatMapStringsSep "," (name: "DNS:${name}") names}" > ext
    openssl x509 -req -in leaf.csr -CA $out/ca.pem -CAkey ca.key -CAcreateserial -days 3650 \
      -extfile ext -out $out/cert.pem
  '';
  image = pkgs.dockerTools.buildLayeredImage {
    name = "tether-test";
    tag = "latest";
    contents = [
      pkgs.python3
      pkgs.curl
      pkgs.busybox
      pkgs.getent
    ];
    extraCommands = "mkdir -p tmp etc";
    config.Env = [
      "PATH=/bin"
      "SSL_CERT_FILE=${certs}/ca.pem"
      "CURL_CA_BUNDLE=${certs}/ca.pem"
    ];
  };
  # The addresses of `far` that a script dials or a name gives.
  far4 = "192.168.1.2";
  far6 = "fd77::2";
  public4 = [
    "1.1.1.1"
    "8.8.8.8"
    "9.9.9.9"
    "9.9.9.10"
    "93.184.216.34"
    "162.159.200.1"
  ];
  public6 = [
    "2606:4700:4700::1111"
    "2606:2800:220:1::34"
    "2001:db8::7"
  ];
  serve = pkgs.writeText "far.py" ''
    import http.server, socket, ssl, threading

    class Page(http.server.BaseHTTPRequestHandler):
        def do_GET(self):
            body = b"far\n"
            self.send_response(200)
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
        def log_message(self, *args):
            pass

    class Server(http.server.ThreadingHTTPServer):
        address_family = socket.AF_INET6

    # A socket for each address. The answer of a socket at "::" has the source
    # that the route picks, and the sender asked another address.
    def time(address):
        family = socket.AF_INET6 if ":" in address else socket.AF_INET
        s = socket.socket(family, socket.SOCK_DGRAM)
        # IP_FREEBIND: the machine can hold the address only later.
        s.setsockopt(socket.SOL_IP, 15, 1)
        s.bind((address, 123))
        while True:
            _, peer = s.recvfrom(512)
            s.sendto(b"\x24" + bytes(47), peer)

    for address in ${builtins.toJSON (public4 ++ public6)}:
        threading.Thread(target=time, args=(address,), daemon=True).start()
    server = Server(("::", 443), Page)
    context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    context.load_cert_chain("${certs}/cert.pem", "${certs}/key.pem")
    # The handshake runs in the thread of its connection.
    server.socket = context.wrap_socket(server.socket, server_side=True, do_handshake_on_connect=False)
    server.serve_forever()
  '';
  machine = ip4: ip6: {
    virtualisation.memorySize = 4096;
    virtualisation.cores = 4;
    networking.firewall.enable = false;
    # The test framework gives each node an address of 192.168.1.0/24 by the
    # order of the node names, and a list here joins that one. `mkForce`
    # leaves each machine the addresses of this file alone, so that no
    # machine holds the address of the other.
    networking.interfaces.eth1.ipv4.addresses = lib.mkForce ip4;
    networking.interfaces.eth1.ipv6.addresses = ip6;
    environment.systemPackages = [ pkgs.python3 ];
  };
  address = prefixLength: address: { inherit address prefixLength; };
in
pkgs.testers.runNixOSTest {
  name = "sealab-tether-host";
  nodes = {
    host = {
      imports = [ (machine [ (address 24 "192.168.1.1") ] [ (address 64 "fd77::1") ]) ];
      virtualisation.diskSize = 8192;
      virtualisation.podman.enable = true;
      users.users.alice = {
        isNormalUser = true;
        uid = 1000;
        linger = true;
      };
      environment.systemPackages = [
        pkgs.iproute2
        pkgs.nftables
        pkgs.util-linux
        pkgs.procps
      ];
      # Two routes for each family hold every address, and stand before a
      # default route of the machine's own.
      networking.interfaces.eth1.ipv4.routes = map (to: {
        address = to;
        prefixLength = 1;
        via = far4;
      }) [ "0.0.0.0" "128.0.0.0" ];
      networking.interfaces.eth1.ipv6.routes = map (to: {
        address = to;
        prefixLength = 1;
        via = far6;
      }) [ "::" "8000::" ];
      networking.nameservers = [ far4 ];
      boot.kernel.sysctl = {
        "net.ipv4.conf.all.src_valid_mark" = 1;
        "net.ipv4.conf.default.src_valid_mark" = 1;
      };
    };
    far = {
      imports = [
        (machine ([ (address 24 far4) ] ++ map (address 32) public4) (
          [ (address 64 far6) ] ++ map (address 128) public6
        ))
      ];
      services.dnsmasq = {
        enable = true;
        settings = {
          no-resolv = true;
          address = [
            "/example.com/93.184.216.34"
            "/example.com/2606:2800:220:1::34"
            "/example.org/93.184.216.34"
            "/one.one.one.one/1.1.1.1"
            "/time.cloudflare.com/162.159.200.1"
          ];
        };
      };
      systemd.services.far = {
        wantedBy = [ "multi-user.target" ];
        serviceConfig.ExecStart = "${pkgs.python3}/bin/python3 ${serve}";
      };
    };
  };

  testScript = ''
    DIR = "/run/user/1000"
    TETHER = "${tether}/libexec/sealab-tether"
    MISBEHAVE = "${misbehave}/libexec/sealab-tether"
    IMAGE = "localhost/tether-test:latest"
    HOST = "${src}/tests/host"
    IGNORED = "${ignored}/tests"

    def alice(cmd):
        return f"su - alice -c 'export XDG_RUNTIME_DIR={DIR} DBUS_SESSION_BUS_ADDRESS=unix:path={DIR}/bus; {cmd}'"

    start_all()
    far.wait_for_unit("far.service")
    far.wait_for_unit("dnsmasq.service")
    host.wait_for_unit("user@1000.service")
    host.wait_until_succeeds("python3 -c \"import socket; socket.create_connection((\\\"example.com\\\", 443), 2)\"", timeout=60)
    host.wait_until_succeeds("ping -c1 -W1 2606:4700:4700::1111", timeout=30)
    host.succeed("test $(cat /proc/sys/net/ipv4/conf/all/src_valid_mark) = 1")
    host.succeed(alice("podman load -i ${image}"))

    # Each script runs, and the test fails at the end when one of them failed.
    runs = [
        ("first", f"sh {HOST}/first.sh {TETHER} {IMAGE}"),
        ("namespaces", f"sh {HOST}/namespaces.sh {TETHER} {IMAGE}"),
        ("slice45", f"sh {HOST}/slice45.sh {TETHER} {IMAGE} {MISBEHAVE}"),
        ("slice26", f"sh {HOST}/slice26.sh {TETHER} {IMAGE}"),
        ("slice7", f"sh {HOST}/slice7.sh {TETHER} {IMAGE}"),
        ("up", f"sh {HOST}/up.sh {TETHER} {IMAGE}"),
        ("walk", f"TETHER_MISBEHAVE={MISBEHAVE} sh ${src}/demo/walk.sh {TETHER} {IMAGE}"),
        ("cost", f"sh {HOST}/cost.sh {TETHER} {IMAGE}"),
        ("root of a user namespace", f"podman unshare {IGNORED}/cli-test --ignored"),
        ("root with no capability", f"podman unshare setpriv --bounding-set=-all --inh-caps=-all {IGNORED}/cli-test --ignored --nocapture"),
        ("an IPv4 route", "out=$(%s/sealab-tether-bin --ignored --nocapture a_flow_ends_when_its_far_end 2>&1); echo \"$out\"; "
            "case $out in *skip:*) exit 1 ;; *\"1 passed\"*) ;; *) exit 1 ;; esac" % IGNORED),
    ]
    failed = []
    for name, command in runs:
        with subtest(name):
            status, out = host.execute(alice(command) + " 2>&1", timeout=3600)
            print(out)
            if status != 0:
                failed.append(name)
    assert not failed, f"these fail: {failed}"
  '';
}
