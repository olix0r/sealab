#!/bin/sh
# The first host test of the two namespaces and the pair: each kind of flow,
# once, with the real gate.
#
#   tests/host/first.sh TETHER IMAGE
#
# TETHER is the path of the built binary. IMAGE is an image that podman
# holds, with python3 and the certificates of the public authorities, as
# slice1.sh needs it. The host holds podman, ip and nft, and reaches
# example.com and its nameserver. The script run.sh beside this one starts
# the container, and needs XDG_RUNTIME_DIR.
#
# The checks need two ports of the host, from 28470 or from the port that
# TETHER_TEST_PORT_FIRST names. An echo in a container on the host's network
# holds the first for UDP, on 127.0.0.1 and on ::1. The task claims the
# second, for TCP and for UDP.
#
# The flows to the host and from the host run over both families on each
# host: they need the loopback of the host alone. The flows to example.com
# and the refusals over IPv6 run where the host has a route to
# 2606:4700:4700::1111, and a line says so where it has none.
#
# The script prints one line "ok N - WHAT" or "not ok N - WHAT" for each
# flow, and exits 1 when one fails.

set -u

if [ $# -ne 2 ]; then
    echo "usage: $0 TETHER IMAGE" >&2
    exit 2
fi
export TETHER="$1"
IMAGE=$2
HERE=$(dirname "$0")
export TETHER_RUN_TAG=first-$$
WORK=$(mktemp -d)
PORT=${TETHER_TEST_PORT_FIRST:-28470}
CLAIM=$((PORT + 1))
ECHO="tetherfirst-echo-$$"
TASK="tetherfirst-task-$$"
RUN=
cleanup() {
    # RUN is run.sh itself, which ends its container and `sealab-tether up`.
    [ -n "$RUN" ] && kill -TERM "$RUN" 2>/dev/null && wait "$RUN" 2>/dev/null
    podman rm -f "$ECHO" "$TASK" >/dev/null 2>&1
    rm -rf "$WORK"
}
trap cleanup EXIT
N=0
FAILED=0
ROUTES6=$(ip -6 route get 2606:4700:4700::1111 2>/dev/null | head -n 1)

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

# line FILE KEY: the line of a probe that starts with KEY.
line() {
    grep "^$2 " "$WORK/$1" 2>/dev/null | head -n 1
}

# shows FILE KEY WANT WHAT: one check. The line of KEY holds the text WANT.
shows() {
    found=$(line "$1" "$2")
    case $found in
        *"$3"*) ok "$4" ;;
        *) not_ok "$4" "the probe says \"${found:-nothing}\", and not \"$3\"" ;;
    esac
}

# The echo of the host: each datagram comes back.
podman run -d --rm --network=host --name "$ECHO" "$IMAGE" python3 -c '
import socket, sys, threading, time

def serve(family, addr, port):
    s = socket.socket(family, socket.SOCK_DGRAM)
    s.bind((addr, port))
    while True:
        data, peer = s.recvfrom(65535)
        s.sendto(b"echo:" + data, peer)

port = int(sys.argv[1])
for family, addr in ((socket.AF_INET, "127.0.0.1"), (socket.AF_INET6, "::1")):
    threading.Thread(target=serve, args=(family, addr, port), daemon=True).start()
time.sleep(0.5)
print("ready", flush=True)
while True:
    time.sleep(60)
' "$PORT" >/dev/null 2>"$WORK/echo.err"
tries=0
until podman logs "$ECHO" 2>/dev/null | grep -q ready || [ "$tries" -ge 50 ]; do
    tries=$((tries + 1))
    sleep 0.2
done

# The probe of the task. It prints one line for each flow: its key, and what
# the program saw. Then it serves the claimed port until the script ends it.
PROBE=$(cat <<'PY'
import socket, ssl, struct, sys, threading, time
echo, claim, routes6 = int(sys.argv[1]), int(sys.argv[2]), sys.argv[3] == "6"
V4, V6 = socket.AF_INET, socket.AF_INET6
HOST = {V4: "10.255.255.1", V6: "fd00:7261::1"}

def say(key, *what):
    print(key, *what, flush=True)

def lookup(key, family):
    try:
        found = socket.getaddrinfo("example.com", 443, family, socket.SOCK_STREAM)
        say(key, "found", found[0][4][0])
        return found[0][4][0]
    except OSError as e:
        say(key, "fails", type(e).__name__, e)

# A TLS handshake with example.com at one address, which verifies the name.
# The wrap detaches `s`, so the peer comes from `t`.
def tls(key, addr):
    try:
        with socket.create_connection((addr, 443), timeout=15) as s:
            with ssl.create_default_context().wrap_socket(s, server_hostname="example.com") as t:
                say(key, "handshake", t.version(), "peer", t.getpeername()[0])
    except Exception as e:
        say(key, "fails", type(e).__name__, e)

# One datagram to the echo of the host, from a socket with no fixed peer.
def udp(key, family):
    to = (HOST[family], echo)
    s = socket.socket(family, socket.SOCK_DGRAM)
    s.settimeout(5)
    try:
        s.sendto(b"first", to)
        data, peer = s.recvfrom(512)
        say(key, "answer", data.decode(), "from-same", peer[:2] == to)
    except OSError as e:
        say(key, "fails", type(e).__name__, e)

# A port that no allowance names.
def refused_tcp(key, family, addr):
    s = socket.socket(family, socket.SOCK_STREAM)
    s.settimeout(8)
    try:
        s.connect((addr, 81))
        say(key, "connected")
    except OSError as e:
        say(key, "fails", type(e).__name__)

# Two datagrams to a port that no allowance names, from a socket with a
# fixed peer. The first send succeeds, and a later call reads the error.
def refused_udp(key, family, addr):
    s = socket.socket(family, socket.SOCK_DGRAM)
    s.settimeout(3)
    try:
        s.connect((addr, 9))
        s.send(b"first")
        say(key + "-send", "succeeds")
    except OSError as e:
        say(key + "-send", "fails", type(e).__name__, e.strerror)
    try:
        s.recv(512)
        say(key, "answered")
    except socket.timeout:
        say(key, "silent")
    except OSError as e:
        say(key, "fails", type(e).__name__, e.strerror)

# An echo request from a ping socket. The task's namespace gives one to
# group 0 alone, so the container of the task joins that group.
def ping(key):
    try:
        s = socket.socket(V4, socket.SOCK_DGRAM, socket.IPPROTO_ICMP)
        s.settimeout(3)
        s.sendto(struct.pack("!BBHHH", 8, 0, 0, 0, 1), ("1.1.1.1", 0))
        say(key + "-send", "succeeds")
        s.recvfrom(512)
        say(key, "answered")
    except socket.timeout:
        say(key, "silent")
    except OSError as e:
        say(key, "fails", type(e).__name__, e.strerror)

# The claimed port, for both families. Each peer gets its word back.
def tcp_in(family, addr):
    s = socket.socket(family, socket.SOCK_STREAM)
    s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    if family == V6:
        s.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 1)
    s.bind((addr, claim))
    s.listen(16)
    while True:
        c, peer = s.accept()
        word = c.recv(64)
        say("tcp-peer", peer[0], word.decode())
        c.sendall(b"task:" + word)
        c.close()

def udp_in(family, addr):
    s = socket.socket(family, socket.SOCK_DGRAM)
    if family == V6:
        s.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 1)
    s.bind((addr, claim))
    while True:
        word, peer = s.recvfrom(512)
        say("udp-peer", peer[0], word.decode())
        s.sendto(b"task:" + word, peer)

four = lookup("lookup4", V4)
six = lookup("lookup6", V6)
if four:
    tls("tls4", four)
if six and routes6:
    tls("tls6", six)
udp("udp4", V4)
udp("udp6", V6)
refused_tcp("refused-tcp4", V4, "1.1.1.1")
refused_udp("refused-udp4", V4, "1.1.1.1")
# Without a route of the host, the task has no default route of IPv6, and
# no packet comes to the table.
if routes6:
    refused_tcp("refused-tcp6", V6, "2606:4700:4700::1111")
    refused_udp("refused-udp6", V6, "2606:4700:4700::1111")
ping("ping")
for serve in (tcp_in, udp_in):
    for family, addr in ((V4, "0.0.0.0"), (V6, "::")):
        threading.Thread(target=serve, args=(family, addr), daemon=True).start()
time.sleep(0.5)
say("ready")
while True:
    time.sleep(60)
PY
)

# The peer of the host: one word to the claimed port, by TCP or by UDP.
PEER=$(cat <<'PY'
import socket, sys
proto, addr, port, word = sys.argv[1], sys.argv[2], int(sys.argv[3]), sys.argv[4]
family = socket.AF_INET6 if ":" in addr else socket.AF_INET
try:
    if proto == "tcp":
        s = socket.create_connection((addr, port), timeout=10)
        s.sendall(word.encode())
        print(word, "answer", s.recv(512).decode(), flush=True)
    else:
        s = socket.socket(family, socket.SOCK_DGRAM)
        s.settimeout(10)
        s.sendto(word.encode(), (addr, port))
        print(word, "answer", s.recvfrom(512)[0].decode(), flush=True)
except OSError as e:
    print(word, "fails", type(e).__name__, e, flush=True)
PY
)

SET="out tls to example.com:443; out udp to host:$PORT; in tcp $CLAIM from host; in udp $CLAIM from host"
sh "$HERE/run.sh" --allow "$SET" --facts "$WORK/facts" -- \
    podman run --rm --name "$TASK" --group-add 0 "$IMAGE" \
    python3 -c "$PROBE" "$PORT" "$CLAIM" "${ROUTES6:+6}" \
    >"$WORK/task" 2>"$WORK/task.err" </dev/null &
RUN=$!
tries=0
until grep -q '^ready' "$WORK/task" 2>/dev/null || [ "$tries" -ge 450 ] || ! kill -0 "$RUN" 2>/dev/null; do
    tries=$((tries + 1))
    sleep 0.2
done
if ! grep -q '^ready' "$WORK/task" 2>/dev/null; then
    echo "# the task does not come to serve. It said: $(tr '\n' ' ' <"$WORK/task" | head -c 600)"
    echo "# standard error: $(tail -n 5 "$WORK/task.err" | tr '\n' ' ')"
fi

# --- Outward.
shows task lookup4 "found" "a lookup of example.com gives an address of IPv4"
shows task lookup6 "found" "a lookup of example.com gives an address of IPv6"
shows task tls4 "handshake" "tls by name: a handshake with example.com over IPv4"
if [ -n "$ROUTES6" ]; then
    shows task tls6 "handshake" "tls by name: a handshake with example.com over IPv6"
else
    echo "# the host routes no IPv6: no handshake with example.com over IPv6"
fi
shows task udp4 "answer echo:first from-same True" "an outward UDP flow over IPv4: the echo of the host answers from the address that the task sent to"
shows task udp6 "answer echo:first from-same True" "an outward UDP flow over IPv6: the echo of the host answers from the address that the task sent to"

# --- Inward. The peer is on the host, so the task sees the address that
# stands for the host.
for peer in "tcp 127.0.0.1 tcp4" "tcp ::1 tcp6" "udp 127.0.0.1 udp4" "udp ::1 udp6"; do
    # shellcheck disable=SC2086
    set -- $peer
    podman run --rm --network=host "$IMAGE" python3 -c "$PEER" "$1" "$2" "$CLAIM" "$3" \
        >>"$WORK/peers" 2>>"$WORK/peers.err" </dev/null
done
sleep 0.5
shows peers tcp4 "answer task:tcp4" "an inward TCP peer over IPv4 gets the task's answer"
shows peers tcp6 "answer task:tcp6" "an inward TCP peer over IPv6 gets the task's answer"
shows peers udp4 "answer task:udp4" "an inward UDP peer over IPv4 gets the task's answer"
shows peers udp6 "answer task:udp6" "an inward UDP peer over IPv6 gets the task's answer"
for seen in "tcp-peer 10.255.255.1 tcp4" "tcp-peer fd00:7261::1 tcp6" "udp-peer 10.255.255.1 udp4" "udp-peer fd00:7261::1 udp6"; do
    if grep -q "^$seen\$" "$WORK/task"; then
        ok "the task reads the peer as \"$seen\""
    else
        not_ok "the task reads the peer as \"$seen\"" "the task said: $(grep -e '-peer ' "$WORK/task" | tr '\n' ' ')"
    fi
done

# --- Refusals by the table.
shows task refused-tcp4 "fails ConnectionRefusedError" "a TCP port that no allowance names is refused at once over IPv4"
shows task refused-udp4-send "succeeds" "the send of a refused datagram succeeds over IPv4"
shows task refused-udp4 "fails" "a connected socket reads the refusal of a datagram over IPv4"
if [ -n "$ROUTES6" ]; then
    shows task refused-tcp6 "fails ConnectionRefusedError" "a TCP port that no allowance names is refused at once over IPv6"
    shows task refused-udp6-send "succeeds" "the send of a refused datagram succeeds over IPv6"
    shows task refused-udp6 "fails" "a connected socket reads the refusal of a datagram over IPv6"
else
    echo "# the host routes no IPv6: no refusal over IPv6"
fi
echo "# the errors of the refused datagrams: $(line task refused-udp4); $(line task refused-udp6)"
shows task ping-send "succeeds" "the send of an echo request succeeds"
shows task ping "silent" "an echo request gets no answer"
sleep 1
for fact in '"proto":"tcp".*"port":81' '"proto":"udp".*"port":9' '"proto":"other"'; do
    if grep '"by":"table"' "$WORK/facts" 2>/dev/null | grep -q "$fact"; then
        ok "a fact of the table holds $fact"
    else
        not_ok "a fact of the table holds $fact" "the facts of the table: $(grep '"by":"table"' "$WORK/facts" 2>/dev/null | head -c 600 | tr '\n' ' ')"
    fi
done

echo "1..$N"
[ "$FAILED" -eq 0 ] && echo "# each flow passes" || echo "# a flow fails"
exit "$FAILED"
