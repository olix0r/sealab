#!/bin/sh
# The host test of slice 1: steps 1, 2 and 3 of "Done" in RFC 0001, in the
# language of RFC 0003.
#
#   tests/host/slice1.sh RASTA IMAGE
#
# RASTA is the path of the built binary. IMAGE is an image that podman holds.
# The host holds podman, ip and nft, and reaches example.com and 1.1.1.1.
#
# What the image must hold:
# - python3 with the modules socket, ssl and urllib;
# - the certificates of the public authorities where Python's ssl looks for
#   them (the package ca-certificates), since the fetch verifies example.com.
# An image such as docker.io/library/python:3-slim holds both.
#
# The check of `host` needs port 38417 of the host's loopback, or the port
# that RASTA_TEST_PORT names. `rasta run` needs XDG_RUNTIME_DIR, as rootless
# podman does. The checks over IPv6 run where the host has a route to
# 2606:4700:4700::1111, and say so where it has none.
#
# Each probe is Python in a container named rastatry-*. The script prints one
# line "ok N - WHAT" or "not ok N - WHAT" for each check, and exits 1 when a
# check fails.

set -u

if [ $# -ne 2 ]; then
    echo "usage: $0 RASTA IMAGE" >&2
    exit 2
fi
RASTA=$1
IMAGE=$2
WORK=$(mktemp -d)
HOST_PORT=${RASTA_TEST_PORT:-38417}
LISTENER="rastatry-listener-$$"
trap 'podman rm -f "$LISTENER" >/dev/null 2>&1; rm -rf "$WORK"' EXIT
N=0
FAILED=0

# An address that the host holds: the source of its route to the outside.
HOST_ADDR=$(ip -4 route get 1.1.1.1 2>/dev/null | sed -n 's/.* src \([0-9.]*\).*/\1/p' | head -n 1)
# The same over IPv6, and empty where the host routes no IPv6.
HOST_ADDR6=$(ip -6 route get 2606:4700:4700::1111 2>/dev/null | sed -n 's/.* src \([0-9a-f:]*\).*/\1/p' | head -n 1)

# The probes. Each prints one line: its key, and what the program saw.
PROBE=$(cat <<'PY'
import os, socket, ssl, sys, time, urllib.request

def say(key, *what):
    print(key, *what, flush=True)

def lookup(key, name):
    try:
        found = socket.getaddrinfo(name, 443, type=socket.SOCK_STREAM)
        say(key, "found", found[0][4][0])
    except OSError as e:
        say(key, "fails", type(e).__name__, e)

# Connects, sends `payload` when it has one, and reads once.
def tcp(key, addr, port, payload=None):
    start = time.monotonic()
    s = socket.socket(socket.AF_INET6 if ":" in addr else socket.AF_INET, socket.SOCK_STREAM)
    s.settimeout(8)
    try:
        s.connect((addr, port))
    except OSError as e:
        ms = int((time.monotonic() - start) * 1000)
        say(key, "connect-fails", type(e).__name__, "ms=%d" % ms)
        return
    try:
        if payload:
            s.sendall(payload)
        data = s.recv(64)
        say(key, "connected", "data" if data else "closed")
    except OSError as e:
        say(key, "connected", type(e).__name__)
    finally:
        s.close()

def udp(key, addr, port):
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    s.settimeout(2)
    try:
        s.connect((addr, port))
        s.send(b"ping")
        s.recv(64)
        say(key, "answered")
    except socket.timeout:
        say(key, "silent")
    except OSError as e:
        say(key, "fails", type(e).__name__, e)

def fetch(key, url):
    try:
        with urllib.request.urlopen(url, timeout=20) as r:
            say(key, "status", r.status)
    except Exception as e:
        say(key, "fails", type(e).__name__, e)

# A TLS handshake to an address, with a server name of the caller's choice.
# It verifies nothing, so a failure is the island's and not the certificate's.
def tls(key, addr, name):
    context = ssl.create_default_context()
    context.check_hostname = False
    context.verify_mode = ssl.CERT_NONE
    try:
        with socket.create_connection((addr, 443), timeout=8) as s:
            with context.wrap_socket(s, server_hostname=name):
                say(key, "handshake")
    except Exception as e:
        say(key, "fails", type(e).__name__, e)

# A question for example.com as DNS over TCP carries it: two bytes of length,
# then the message.
DNS_OVER_TCP = (b"\x00\x1d\x12\x34\x01\x00\x00\x01\x00\x00\x00\x00\x00\x00"
                b"\x07example\x03com\x00\x00\x01\x00\x01")

# What root of the container may do in the island. Each needs a capability
# over the island's network namespace, and the container has none.
def capabilities():
    import struct
    def attempt(key, call):
        try:
            call()
            say(key, "allowed")
        except OSError as e:
            say(key, "fails", e.strerror)
    attempt("raw-socket", lambda: socket.socket(socket.AF_INET, socket.SOCK_RAW, 255))
    def log_group():
        s = socket.socket(socket.AF_NETLINK, socket.SOCK_RAW, 12)
        s.bind((0, 0))
        body = struct.pack("!BBH", 0, 0, 5) + struct.pack("HHB3x", 5, 1, 1)
        s.send(struct.pack("IHHII", 16 + len(body), (4 << 8) | 1, 0x5, 1, 0) + body)
        err = struct.unpack("i", s.recv(4096)[16:20])[0]
        if err:
            raise OSError(-err, os.strerror(-err))
    attempt("netfilter-log", log_group)
    def transparent():
        socket.socket(socket.AF_INET, socket.SOCK_DGRAM).setsockopt(0, 19, 1)
    attempt("transparent", transparent)
    status = open("/proc/self/status").read()
    say("uid", os.getuid(), [l.split()[1] for l in status.splitlines() if l.startswith("CapEff")][0])

def address_of(name):
    return socket.getaddrinfo(name, 443, family=socket.AF_INET, type=socket.SOCK_STREAM)[0][4][0]

scenario, host_addr, host_port = sys.argv[1], sys.argv[2], int(sys.argv[3])
if scenario == "none":
    lookup("lookup", "example.com")
    tcp("tcp443", "1.1.1.1", 443)
    tcp("tcp22", "1.1.1.1", 22)
    udp("udp", "1.1.1.1", 4433)
elif scenario == "tls":
    fetch("fetch", "https://example.com/")
    tcp("tcp22", "1.1.1.1", 22)
    tcp("http", "1.1.1.1", 80, b"GET / HTTP/1.0\r\n\r\n")
    tcp("host-stand-in", "10.255.255.1", 443, b"\x16\x03\x01")
    tcp("host-address", host_addr, 443, b"\x16\x03\x01")
    tcp("no-hello", "1.1.1.1", 443, b"GET / HTTP/1.0\r\n\r\n")
    tcp("tcp53", "1.1.1.1", 53, DNS_OVER_TCP)
    capabilities()
    # A line that looks like a fact, on the standard error of the container.
    print('{"ev":"open","forged":true}', file=sys.stderr, flush=True)
elif scenario == "name":
    fetch("fetch", "https://example.com/")
    lookup("lookup-other", "example.org")
    try:
        addr = address_of("example.com")
        tls("tls-same-name", addr, "example.com")
        tls("tls-other-name", addr, "example.org")
    except OSError as e:
        say("tls-same-name", "no-address", e)
        say("tls-other-name", "no-address", e)
elif scenario == "dns53":
    # The set names port 53, and each address of it. No allowance opens it.
    tcp("tcp53", "1.1.1.1", 53, DNS_OVER_TCP)
    tcp("tcp53-island", open("/etc/resolv.conf").read().split("nameserver")[1].split()[0], 53, DNS_OVER_TCP)
elif scenario == "v6":
    tls("tls6", "2606:4700:4700::1111", "one.one.one.one")
    tcp("tcp6-22", "2606:4700:4700::1111", 22)
    # An IPv6 address that holds the IPv4 address 1.1.1.1.
    tcp("nat64", "64:ff9b::101:101", 443, b"\x16\x03\x01")
    tcp("host6", host_addr, 443, b"\x16\x03\x01")
elif scenario == "host":
    tcp("host-by-name", "host.rasta.internal", host_port)
    tcp("host-by-address", "10.255.255.1", host_port)
    tcp("host-other-port", "10.255.255.1", host_port + 1)
    tcp("host-loopback", "127.0.0.1", host_port)
PY
)

ok() {
    N=$((N + 1))
    echo "ok $N - $1"
}

not_ok() {
    N=$((N + 1))
    FAILED=1
    echo "not ok $N - $1"
    echo "#   $2"
}

# run_in_island NAME ALLOWANCES: one container in an island. Its probes'
# lines go to $WORK/NAME.out, and the facts to $WORK/NAME.facts.
run_in_island() {
    name=$1
    shift
    "$RASTA" run "$@" --facts "$WORK/$name.facts" -- \
        podman run --rm --name "rastatry-$name-$$" "$IMAGE" \
        python3 -c "$PROBE" "$name" "${HOST_ADDR:-192.0.2.1}" "$HOST_PORT" \
        >"$WORK/$name.out" 2>"$WORK/$name.err"
    echo "$?" >"$WORK/$name.status"
    touch "$WORK/$name.facts"
}

# line NAME KEY: what the probe KEY of the container NAME printed.
line() {
    sed -n "s/^$2 //p" "$WORK/$1.out" | head -n 1
}

# expect WHAT NAME KEY PATTERN: the probe's line matches the pattern.
expect() {
    got=$(line "$2" "$3")
    if printf '%s\n' "$got" | grep -Eq "$4"; then
        ok "$1"
    else
        not_ok "$1" "probe $3 gave \"$got\"; rasta said: $(tail -n 3 "$WORK/$2.err" | tr '\n' ' ')"
    fi
}

# --- 1. No allowance: the task resolves no name and opens no connection.
run_in_island none
expect "no allowance: a lookup fails" none lookup '^fails'
expect "no allowance: TCP to 1.1.1.1:443 fails" none tcp443 '^connect-fails'
expect "no allowance: TCP to 1.1.1.1:22 fails" none tcp22 '^connect-fails'
expect "no allowance: a UDP send fails" none udp '^fails'

# --- 2. out tls to public:443: a page over HTTPS, and nothing else.
run_in_island tls --allow 'out tls to public:443'
expect "tls to public: a fetch of https://example.com/ gives 200" tls fetch '^status 200$'
expect "tls to public: TCP to port 22 is refused" tls tcp22 '^connect-fails ConnectionRefusedError'
ms=$(line tls tcp22 | sed -n 's/.*ms=\([0-9]*\).*/\1/p')
if [ -n "$ms" ] && [ "$ms" -lt 500 ]; then
    ok "tls to public: the refusal of port 22 comes at once (${ms} ms)"
else
    not_ok "tls to public: the refusal of port 22 comes at once" "it took \"$ms\" ms"
fi
expect "tls to public: plain HTTP on port 80 fails" tls http '^connect-fails'
expect "tls to public: a connection to 10.255.255.1:443 fails" tls host-stand-in '^connect-fails|^connected (ConnectionResetError|closed)'
if [ -n "$HOST_ADDR" ]; then
    expect "tls to public: a connection to the host's address $HOST_ADDR fails" tls host-address '^connect-fails|^connected (ConnectionResetError|closed)'
else
    not_ok "tls to public: a connection to the host's address fails" "the script found no address of the host"
fi
expect "tls to public: bytes that are no ClientHello get a reset" tls no-hello '^connected ConnectionResetError'

# TCP to port 53 opens under no allowance: a task would do lookups that its
# set forbids. The refusal has a fact of its own.
expect "tls to public: TCP to port 53 fails" tls tcp53 '^connect-fails|^connected (ConnectionResetError|closed)'
run_in_island dns53 --allow 'out tcp to public:1-65535'
expect "each port of public: TCP to 1.1.1.1:53 still fails" dns53 tcp53 '^connect-fails|^connected (ConnectionResetError|closed)'
expect "each port of public: TCP to the island's nameserver on port 53 fails" dns53 tcp53-island '^connect-fails|^connected (ConnectionResetError|closed)'
if grep '"ev":"refuse"' "$WORK/dns53.facts" | grep '"port":53' | grep -q '"why":"dns-port"'; then
    ok "facts: a refuse of TCP to port 53, with the reason \"dns-port\""
else
    not_ok "facts: a refuse of TCP to port 53, with the reason \"dns-port\"" "the facts: $(head -c 600 "$WORK/dns53.facts" | tr '\n' ' ')"
fi
if grep '"ev":"open"' "$WORK/dns53.facts" | grep -q '"port":53[,}]'; then
    not_ok "facts: no open to port 53" "the facts: $(grep '"port":53' "$WORK/dns53.facts" | head -c 600 | tr '\n' ' ')"
else
    ok "facts: no open to port 53"
fi

# The container's root holds no capability over the island. The island
# belongs to podman's user namespace, and not to one that the container owns.
expect "capabilities: a raw socket in the island fails" tls raw-socket '^fails'
expect "capabilities: a bind of a netfilter log group in the island fails" tls netfilter-log '^fails'
expect "capabilities: IP_TRANSPARENT in the island fails" tls transparent '^fails'
echo "#   the probe ran as: uid and CapEff $(line tls uid)"

# Facts and the container's standard error. With --facts, the container's
# line passes as it is, and the file of facts holds no such line.
if grep -q '^{"ev":"open","forged":true}$' "$WORK/tls.err" && ! grep -q forged "$WORK/tls.facts"; then
    ok "facts: with --facts, a line of the container that looks like a fact is in no file of facts"
else
    not_ok "facts: with --facts, a line of the container that looks like a fact is in no file of facts" "standard error: $(head -c 300 "$WORK/tls.err" | tr '\n' ' ')"
fi
# Without --facts, the facts go to the standard error of rasta, and a line
# of the container that starts with "{" gets a space before it.
"$RASTA" run --allow 'out tls to public:443' -- \
    podman run --rm --name "rastatry-forge-$$" "$IMAGE" \
    python3 -c "$PROBE" tls "${HOST_ADDR:-192.0.2.1}" "$HOST_PORT" \
    >"$WORK/forge.out" 2>"$WORK/forge.err"
if grep -q '^{"ev":"open".*"proto":"tls"' "$WORK/forge.err" &&
    grep -q '^ {"ev":"open","forged":true}$' "$WORK/forge.err" &&
    ! grep -q '^{"ev":"open","forged"' "$WORK/forge.err"; then
    ok "facts: without --facts, no line of the container starts as a fact starts"
else
    not_ok "facts: without --facts, no line of the container starts as a fact starts" "standard error: $(grep -E 'forged|"ev":"open"' "$WORK/forge.err" | head -c 500 | tr '\n' ' ')"
fi

# IPv6, where the host routes it.
if [ -n "$HOST_ADDR6" ]; then
    "$RASTA" run --allow 'out tls to public:443' --facts "$WORK/v6.facts" -- \
        podman run --rm --name "rastatry-v6-$$" "$IMAGE" \
        python3 -c "$PROBE" v6 "$HOST_ADDR6" "$HOST_PORT" \
        >"$WORK/v6.out" 2>"$WORK/v6.err"
    touch "$WORK/v6.facts"
    expect "IPv6: TLS to [2606:4700:4700::1111]:443 passes under \"out tls to public:443\"" v6 tls6 '^handshake$'
    expect "IPv6: TCP to port 22 of a public address fails" v6 tcp6-22 '^connect-fails'
    expect "IPv6: an address that holds an IPv4 address is not public" v6 nat64 '^connect-fails|^connected (ConnectionResetError|closed)'
    expect "IPv6: a connection to the host's address $HOST_ADDR6 fails" v6 host6 '^connect-fails|^connected (ConnectionResetError|closed)'
    if grep '"ev":"open"' "$WORK/v6.facts" | grep -q '"addr":"2606:4700:4700::1111"'; then
        ok "IPv6: the facts hold an open to 2606:4700:4700::1111"
    else
        not_ok "IPv6: the facts hold an open to 2606:4700:4700::1111" "the facts: $(head -c 600 "$WORK/v6.facts" | tr '\n' ' ')"
    fi
else
    echo "# IPv6: the host has no route to 2606:4700:4700::1111, so no check over IPv6 runs"
fi

# --- 3. out tls to one name: that name, and no other at the same address.
run_in_island name --allow 'out tls to example.com:443'
expect "tls to example.com: a fetch of https://example.com/ passes" name fetch '^status 200$'
expect "tls to example.com: a lookup of another name fails" name lookup-other '^fails'
expect "tls to example.com: TLS with the name example.com passes" name tls-same-name '^handshake$'
expect "tls to example.com: TLS to the same address with another name fails" name tls-other-name '^fails'

# --- 4. The facts: an open with the name and the allowance, and a refuse.
if grep '"ev":"open"' "$WORK/name.facts" | grep '"name":"example.com"' | grep -q '"proto":"tls".*"allowance":"out tls to example.com:443"'; then
    ok "facts: an open for the fetch, with the name and the allowance"
else
    not_ok "facts: an open for the fetch, with the name and the allowance" "the facts: $(head -c 600 "$WORK/name.facts" | tr '\n' ' ')"
fi
if grep '"ev":"refuse"' "$WORK/name.facts" | grep -q '"why":"name-mismatch"'; then
    ok "facts: a refuse for the connection with another name"
else
    not_ok "facts: a refuse for the connection with another name" "the facts: $(grep -v '"ev":"open"' "$WORK/name.facts" | head -c 600 | tr '\n' ' ')"
fi

# --- 5. out tcp to host: the host's loopback, by the name and the address that
# stand for it. A container on the host's network listens there.
podman run -d --rm --network=host --name "$LISTENER" "$IMAGE" python3 -c '
import socket, sys
s = socket.socket()
s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind(("127.0.0.1", int(sys.argv[1])))
s.listen(8)
print("ready", flush=True)
while True:
    c, _ = s.accept()
    c.sendall(b"pong")
    c.close()
' "$HOST_PORT" >/dev/null 2>"$WORK/listener.err"
tries=0
until podman logs "$LISTENER" 2>/dev/null | grep -q ready || [ "$tries" -ge 50 ]; do
    tries=$((tries + 1))
    sleep 0.2
done
run_in_island host --allow "out tcp to host:$HOST_PORT"
expect "tcp to host: host.rasta.internal reaches the host's loopback" host host-by-name '^connected data$'
expect "tcp to host: 10.255.255.1 reaches the host's loopback" host host-by-address '^connected data$'
expect "tcp to host: another port of the host is refused" host host-other-port '^connect-fails'
expect "tcp to host: 127.0.0.1 is the task itself" host host-loopback '^connect-fails'
if grep '"ev":"open"' "$WORK/host.facts" | grep -q "\"addr\":\"127.0.0.1\".*\"allowance\":\"out tcp to host:$HOST_PORT\""; then
    ok "facts: an open to the host's loopback, with the allowance"
else
    not_ok "facts: an open to the host's loopback, with the allowance" "the facts: $(head -c 600 "$WORK/host.facts" | tr '\n' ' ')"
fi
podman rm -f "$LISTENER" >/dev/null 2>&1

# --- 6. A text of the older grammar: exit 2 and the repair, before any start.
"$RASTA" run --allow 'out https to example.com' -- \
    podman run --rm --name "rastatry-old-$$" "$IMAGE" true \
    >"$WORK/old.out" 2>"$WORK/old.err"
status=$?
WANT='rasta: allowance 1: "out https to example.com": no protocol "https". Write: out tls to example.com:443'
if [ "$status" -eq 2 ] && [ "$(cat "$WORK/old.err")" = "$WANT" ] && [ ! -s "$WORK/old.out" ]; then
    ok "run: \"out https to example.com\" exits 2 and prints the repair"
else
    not_ok "run: \"out https to example.com\" exits 2 and prints the repair" "it exits $status and prints \"$(head -c 300 "$WORK/old.err" | tr '\n' ' ')\""
fi

# A container that outlives rasta, or that holds a capability over the
# island: exit 2 before any start, and podman holds no such container.
refused() {
    what=$1
    shift
    "$RASTA" run --allow 'out tls to public:443' -- \
        podman run --name "rastatry-refused-$$" "$@" "$IMAGE" true \
        >"$WORK/refused.out" 2>"$WORK/refused.err"
    status=$?
    if [ "$status" -eq 2 ] && [ ! -s "$WORK/refused.out" ] && ! podman container exists "rastatry-refused-$$"; then
        ok "run: $what is refused with exit 2, and no container starts"
    else
        not_ok "run: $what is refused with exit 2, and no container starts" "it exits $status and prints \"$(head -c 300 "$WORK/refused.err" | tr '\n' ' ')\""
        podman rm -f "rastatry-refused-$$" >/dev/null 2>&1
    fi
}
refused '"-d"' -d
refused '"--detach"' --detach
refused '"--restart=always"' --restart=always
refused '"--restart always"' --restart always
refused '"--privileged"' --privileged
refused '"--cap-add net_admin"' --cap-add net_admin
refused '"--cap-add=CHOWN,CAP_NET_RAW"' --cap-add=CHOWN,CAP_NET_RAW
refused '"--pid=host"' --pid=host

# --- 7. rasta within: pairs of RFC 0003, each outcome.
within() {
    "$RASTA" within --set "$1" --of "$2" 2>/dev/null
    status=$?
    if [ "$status" -eq "$3" ]; then
        ok "within: \"$1\" of \"$2\" exits $3"
    else
        not_ok "within: \"$1\" of \"$2\" exits $3" "it exits $status"
    fi
}
within 'out tls to api.example.com:443' 'out tls to public:443' 0
within 'out tls to public:443' 'out tls to api.example.com:443' 1
within 'out tls to public:443' 'out tcp to public:443' 0
within 'out tcp to public:443' 'out tls to public:443' 1
within 'out tcp to 192.0.2.7:22' 'out tcp to 192.0.2.0/24:22' 0
within 'out tcp to 192.0.2.7:22' 'out tls to public:443' 1
within 'out tcp to host:22' 'out tcp to public:22' 1
within 'out tls to api.example.com:443' 'out https' 2

exit "$FAILED"
