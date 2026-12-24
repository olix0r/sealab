#!/bin/sh
# The host test of slice 1: steps 1, 2 and 3 of "Done" in RFC 0001.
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
trap 'rm -rf "$WORK"' EXIT
N=0
FAILED=0

# An address that the host holds: the source of its route to the outside.
HOST_ADDR=$(ip -4 route get 1.1.1.1 2>/dev/null | sed -n 's/.* src \([0-9.]*\).*/\1/p' | head -n 1)

# The probes. Each prints one line: its key, and what the program saw.
PROBE=$(cat <<'PY'
import socket, ssl, sys, time, urllib.request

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

def address_of(name):
    return socket.getaddrinfo(name, 443, family=socket.AF_INET, type=socket.SOCK_STREAM)[0][4][0]

scenario, host_addr = sys.argv[1], sys.argv[2]
if scenario == "none":
    lookup("lookup", "example.com")
    tcp("tcp443", "1.1.1.1", 443)
    tcp("tcp22", "1.1.1.1", 22)
    udp("udp", "1.1.1.1", 4433)
elif scenario == "https":
    fetch("fetch", "https://example.com/")
    tcp("tcp22", "1.1.1.1", 22)
    tcp("http", "1.1.1.1", 80, b"GET / HTTP/1.0\r\n\r\n")
    tcp("host-stand-in", "10.255.255.1", 443, b"\x16\x03\x01")
    tcp("host-address", host_addr, 443, b"\x16\x03\x01")
    tcp("no-hello", "1.1.1.1", 443, b"GET / HTTP/1.0\r\n\r\n")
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
        python3 -c "$PROBE" "$name" "${HOST_ADDR:-192.0.2.1}" \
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

# --- 2. out https: a page over HTTPS, and nothing else.
run_in_island https --allow 'out https'
expect "out https: a fetch of https://example.com/ gives 200" https fetch '^status 200$'
expect "out https: TCP to port 22 is refused" https tcp22 '^connect-fails ConnectionRefusedError'
ms=$(line https tcp22 | sed -n 's/.*ms=\([0-9]*\).*/\1/p')
if [ -n "$ms" ] && [ "$ms" -lt 500 ]; then
    ok "out https: the refusal of port 22 comes at once (${ms} ms)"
else
    not_ok "out https: the refusal of port 22 comes at once" "it took \"$ms\" ms"
fi
expect "out https: plain HTTP on port 80 fails" https http '^connect-fails'
expect "out https: a connection to 10.255.255.1:443 fails" https host-stand-in '^connect-fails|^connected (ConnectionResetError|closed)'
if [ -n "$HOST_ADDR" ]; then
    expect "out https: a connection to the host's address $HOST_ADDR fails" https host-address '^connect-fails|^connected (ConnectionResetError|closed)'
else
    not_ok "out https: a connection to the host's address fails" "the script found no address of the host"
fi
expect "out https: bytes that are no ClientHello get a reset" https no-hello '^connected ConnectionResetError'

# --- 3. out https to one name: that name, and no other at the same address.
run_in_island name --allow 'out https to example.com'
expect "out https to example.com: a fetch of https://example.com/ passes" name fetch '^status 200$'
expect "out https to example.com: a lookup of another name fails" name lookup-other '^fails'
expect "out https to example.com: TLS with the name example.com passes" name tls-same-name '^handshake$'
expect "out https to example.com: TLS to the same address with another name fails" name tls-other-name '^fails'

# --- 4. The facts: an open with the name, and a refuse.
if grep '"ev":"open"' "$WORK/name.facts" | grep -q '"name":"example.com"'; then
    ok "facts: an open for the fetch, with the name"
else
    not_ok "facts: an open for the fetch, with the name" "the facts: $(head -c 600 "$WORK/name.facts" | tr '\n' ' ')"
fi
if grep '"ev":"refuse"' "$WORK/name.facts" | grep -q '"why":"name-mismatch"'; then
    ok "facts: a refuse for the connection with another name"
else
    not_ok "facts: a refuse for the connection with another name" "the facts: $(grep -v '"ev":"open"' "$WORK/name.facts" | head -c 600 | tr '\n' ' ')"
fi

# --- 5. rasta within: three pairs of the RFCs, both outcomes.
within() {
    "$RASTA" within --set "$1" --of "$2"
    status=$?
    if [ "$status" -eq "$3" ]; then
        ok "within: \"$1\" of \"$2\" exits $3"
    else
        not_ok "within: \"$1\" of \"$2\" exits $3" "it exits $status"
    fi
}
within 'out https to api.example.com' 'out https' 0
within 'out https' 'out https to api.example.com' 1
within 'out https' 'out tcp to public:443' 0
within 'out tcp to public:443' 'out https' 1
within 'out tcp to 192.0.2.7:22' 'out tcp to 192.0.2.0/24:22' 0
within 'out tcp to host:22' 'out tcp to public:22' 1

exit "$FAILED"
