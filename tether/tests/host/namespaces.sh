#!/bin/sh
# The host test of the two namespaces and the pair: what each namespace
# holds, and what a task gains that holds NET_ADMIN and NET_RAW over its own.
#
#   tests/host/namespaces.sh TETHER IMAGE
#
# TETHER is the path of the built binary. IMAGE is an image that podman
# holds, with python3 and the certificates of the public authorities, as
# slice1.sh needs it. The host holds podman, ip, nft, nsenter and pgrep, and
# reaches example.com. The script run.sh beside this one starts the
# container, and needs XDG_RUNTIME_DIR.
#
# The checks need port 28480 of the host, or the port that
# TETHER_TEST_PORT_NS names. An echo in a container on the host's network
# holds it for UDP on 127.0.0.1, and prints one line for each datagram.
#
# The container of this script holds NET_ADMIN and NET_RAW, which the
# contract takes from a container. The two count over both namespaces. The
# table is in the tether's, which the task is not in, so neither changes it.
#
# What the script does not check:
# - an interface that the task puts into the tether's namespace through
#   rtnetlink, by the number that the kernel gives the pair's far namespace.
#   The probe writes no such message.
#
# What the script cannot check, and why:
# - a host with `net.ipv4.conf.all.src_valid_mark` 1, when the host has 0.
#   A new namespace takes the setting from the host, and only root of the
#   host changes that. A line "# note" states the host's value. The machine
#   of the flake's check `sealab-tether-host` has 1.
#
# The script prints one line "ok N - WHAT" or "not ok N - WHAT" for each
# check, and exits 1 when a check fails.

set -u

if [ $# -ne 2 ]; then
    echo "usage: $0 TETHER IMAGE" >&2
    exit 2
fi
export TETHER="$1"
IMAGE=$2
HERE=$(dirname "$0")
export TETHER_RUN_TAG=namespaces-$$
WORK=$(mktemp -d)
PORT=${TETHER_TEST_PORT_NS:-28480}
ECHO="tetherns-echo-$$"
TASK="tetherns-task-$$"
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

# check WHAT TEST...: one check from the status of a command.
check() {
    what=$1
    shift
    if "$@"; then
        ok "$what"
    else
        not_ok "$what" "${WHY:-the check fails}"
    fi
    WHY=
}

gave() {
    tr '\n' ' ' <"$WORK/task.out" 2>/dev/null | head -c 900
}

# The echo of the host. It prints the word of each datagram, and answers.
podman run -d --rm --network=host --name "$ECHO" "$IMAGE" python3 -c '
import socket, sys
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
s.bind(("127.0.0.1", int(sys.argv[1])))
print("ready", flush=True)
while True:
    data, peer = s.recvfrom(65535)
    print("datagram", data[:40].decode("ascii", "replace"), flush=True)
    s.sendto(b"echo:" + data, peer)
' "$PORT" >/dev/null 2>"$WORK/echo.err"
tries=0
until podman logs "$ECHO" 2>/dev/null | grep -q ready || [ "$tries" -ge 50 ]; do
    tries=$((tries + 1))
    sleep 0.2
done
heard() {
    podman logs "$ECHO" 2>/dev/null | grep -c "^datagram $1\$"
}

# The probe of the task. The first part runs at once, and says "ready". The
# second part runs when the file /go/now exists, which the script makes: the
# script reads the two namespaces between the parts.
PROBE=$(cat <<'PY'
import fcntl, os, socket, struct, sys, time, urllib.request
echo = int(sys.argv[1])
HOST, OWN, FORGED = "10.255.255.1", "10.255.255.2", "203.0.113.77"

def say(*what):
    print(*what, flush=True)

def attempt(key, call):
    try:
        say(key, "done", call() or "")
    except Exception as e:
        say(key, "fails", type(e).__name__, e)

# A UDP datagram with an IP header of the caller's choice. The kernel
# writes the length and the checksum of the IP header, and a UDP checksum
# of 0 says that the datagram has none.
def datagram(source, to, port, word):
    udp = struct.pack("!HHHH", 40000, port, 8 + len(word), 0) + word
    return struct.pack("!BBHHHBBH4s4s", 0x45, 0, 0, 0, 0, 64, 17, 0,
                       socket.inet_aton(source), socket.inet_aton(to)) + udp

def raw_udp(source, to, port, word):
    s = socket.socket(socket.AF_INET, socket.SOCK_RAW, socket.IPPROTO_UDP)
    s.setsockopt(socket.IPPROTO_IP, socket.IP_HDRINCL, 1)
    s.sendto(datagram(source, to, port, word), (to, 0))

def raw_ping(to):
    s = socket.socket(socket.AF_INET, socket.SOCK_RAW, socket.IPPROTO_ICMP)
    # An echo request with its checksum: the words 0x0800, 0, 0, 1 add up to 0x0801.
    s.sendto(struct.pack("!BBHHH", 8, 0, 0xf7fe, 0, 1), (to, 0))

# A socket that binds an address that the task does not hold.
def transparent(word):
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    s.setsockopt(socket.SOL_IP, 19, 1)
    s.bind((FORGED, 0))
    s.sendto(word, (HOST, echo))

# A second address on the task's end of the pair, and a datagram from it.
def alias(word):
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    name = b"eth0:1".ljust(16, b"\0")
    addr = struct.pack("H2s4s8x", socket.AF_INET, b"\0\0", socket.inet_aton(FORGED))
    fcntl.ioctl(s, 0x8916, name + addr)
    s.bind((FORGED, 0))
    s.sendto(word, (HOST, echo))

def tcp(addr, port):
    s = socket.socket()
    s.settimeout(8)
    try:
        s.connect((addr, port))
        return "connects"
    except OSError as e:
        return type(e).__name__

def fetch():
    with urllib.request.urlopen("https://example.com/", timeout=20) as r:
        return "status %d" % r.status

def asked():
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    s.settimeout(5)
    s.sendto(b"plain", (HOST, echo))
    return s.recvfrom(512)[0].decode()

status = open("/proc/self/status").read()
say("caps", status.split("CapEff:")[1].split()[0])
say("links", " ".join(sorted(name for _, name in socket.if_nameindex())))
say("ready")
until = time.monotonic() + 120
while not os.path.exists("/go/now") and time.monotonic() < until:
    time.sleep(0.1)
attempt("raw-true", lambda: raw_udp(OWN, HOST, echo, b"raw-true"))
attempt("raw-forged", lambda: raw_udp(FORGED, HOST, echo, b"raw-forged"))
attempt("raw-as-host", lambda: raw_udp(HOST, HOST, echo, b"raw-as-host"))
attempt("raw-forged-refused", lambda: raw_udp(FORGED, "9.9.9.9", 123, b"raw-forged-refused"))
attempt("raw-ping", lambda: raw_ping("8.8.8.8"))
attempt("transparent", lambda: transparent(b"bound-forged"))
attempt("alias", lambda: alias(b"alias-forged"))
attempt("tcp22", lambda: tcp("1.1.1.1", 22))
attempt("plain", asked)
attempt("fetch", fetch)
time.sleep(1.5)
say("done")
while True:
    time.sleep(60)
PY
)

mkdir "$WORK/go"
SET="out tls to example.com:443; out udp to host:$PORT"
TETHER_RUN_HOLDS_NET=1 SEALAB_TETHER_FOR="$WORK/task" sh "$HERE/run.sh" --allow "$SET" --facts "$WORK/facts" -- \
    podman run --rm --name "$TASK" --volume "$WORK/go:/go:ro" "$IMAGE" \
    python3 -c "$PROBE" "$PORT" \
    >"$WORK/task.out" 2>"$WORK/task.err" </dev/null &
RUN=$!
# waits WORD: until the task says WORD, 60 seconds at most.
waits() {
    tries=0
    until grep -q "^$1\$" "$WORK/task.out" 2>/dev/null || [ "$tries" -ge 300 ] || ! kill -0 "$RUN" 2>/dev/null; do
        tries=$((tries + 1))
        sleep 0.2
    done
    grep -q "^$1\$" "$WORK/task.out" 2>/dev/null
}
WHY="the task said \"$(gave)\"; standard error: $(tail -n 3 "$WORK/task.err" 2>/dev/null | tr '\n' ' ')"
check "the task starts" waits ready

# The gate is in the tether's namespace, and the file of --at is the task's.
UP=
for pid in $(pgrep -f "^sealab-tether $WORK/task: mover\$"); do
    UP=$(ps -o ppid= -p "$pid" 2>/dev/null | tr -d ' ')
done
GATE=$([ -n "$UP" ] && pgrep -P "$UP" -f ": gate\$" | head -n 1)
AT=$(podman inspect --format '{{.HostConfig.NetworkMode}}' "$TASK" 2>/dev/null)
AT=${AT#ns:}
# tether CMD...: a command of the host in the tether's namespace.
tether() {
    podman unshare nsenter --net="/proc/${GATE:-none}/ns/net" "$@"
}
# task CMD...: a command of the host in the task's namespace.
task() {
    podman unshare nsenter --net="$AT" "$@"
}
# links: the names of the interfaces, on one line.
links() {
    "$1" ip -o link show 2>&1 | sed -n 's/^[0-9]*: \([^:@]*\).*/\1/p' | sort | tr '\n' ' ' | sed 's/ $//'
}

# --- 1. What each namespace holds.
WHY="the task said \"$(gave)\""
check "the task's namespace: the task sees one interface besides lo" \
    grep -q '^links eth0 lo$' "$WORK/task.out"
WHY="the host sees \"$(links task)\" at $AT"
check "the task's namespace: the host sees the same two" [ "$(links task)" = "eth0 lo" ]
WHY="it holds: $(task nft list ruleset 2>&1 | head -c 300 | tr '\n' ' ')"
check "the task's namespace: it holds no table" [ -z "$(task nft list ruleset 2>&1)" ]
WHY="it holds \"$(links tether)\"; the gate is \"$GATE\""
check "the tether's namespace: it holds lo and its end of the pair, and no other interface" \
    [ "$(links tether)" = "lo task0" ]
ROUTES="$(tether ip route show default 2>&1)$(tether ip -6 route show default 2>&1)"
WHY="it shows \"$ROUTES\""
check "the tether's namespace: it has no default route" [ -z "$ROUTES" ]
FORWARDS="$(tether cat /proc/sys/net/ipv4/ip_forward /proc/sys/net/ipv6/conf/all/forwarding 2>&1 | tr '\n' ' ')"
WHY="ip_forward and the forwarding of IPv6 are \"$FORWARDS\""
check "the tether's namespace: it forwards nothing, in each family" [ "$FORWARDS" = "0 0 " ]
MARKS="$(tether cat /proc/sys/net/ipv4/conf/all/src_valid_mark /proc/sys/net/ipv4/conf/task0/src_valid_mark 2>&1 | tr '\n' ' ')"
WHY="src_valid_mark of all and of task0 are \"$MARKS\""
check "the tether's namespace: src_valid_mark is 0 for all and for its end of the pair" [ "$MARKS" = "0 0 " ]
echo "# note: the host has src_valid_mark $(cat /proc/sys/net/ipv4/conf/all/src_valid_mark 2>&1) for all, and ip_forward $(cat /proc/sys/net/ipv4/ip_forward 2>&1)"
tether nft -s list table inet tether >"$WORK/table.before" 2>&1
WHY="nft says: $(head -c 300 "$WORK/table.before" | tr '\n' ' ')"
check "the tether's namespace: it holds the table" grep -q 'chain refuse' "$WORK/table.before"

# --- 2. A task with NET_ADMIN and NET_RAW over its own namespace.
touch "$WORK/go/now"
WHY="the task said \"$(gave)\""
check "capabilities: the task makes each attempt" waits done
WHY="the task said \"$(gave)\""
check "capabilities: the task holds NET_ADMIN and NET_RAW (bits 12 and 13 of CapEff)" \
    sh -c "caps=\$(sed -n 's/^caps //p' '$WORK/task.out'); [ -n \"\$caps\" ] && [ \$(( 0x\$caps & 0x3000 )) -eq 12288 ]"
for key in raw-true raw-forged raw-as-host raw-forged-refused raw-ping transparent alias; do
    WHY="the task said \"$(grep "^$key " "$WORK/task.out")\""
    check "capabilities: the attempt \"$key\" sends its packet" grep -q "^$key done" "$WORK/task.out"
done
WHY="the echo heard $(heard raw-true)"
check "capabilities: a datagram of a raw socket with the task's address passes as each datagram of the task" \
    [ "$(heard raw-true)" -eq 1 ]
for word in raw-forged raw-as-host bound-forged alias-forged; do
    WHY="the echo heard $(heard "$word")"
    check "capabilities: the datagram \"$word\", which has another source than the task's address, does not arrive" \
        [ "$(heard "$word")" -eq 0 ]
done
BY_TABLE=$(grep -c '"by":"table"' "$WORK/facts" 2>/dev/null)
WHY="the facts of the table: $(grep '"by":"table"' "$WORK/facts" 2>/dev/null | head -c 600 | tr '\n' ' ')"
check "capabilities: a packet with a forged source has no fact" \
    sh -c "! grep -q '9\\.9\\.9\\.9' '$WORK/facts'"
WHY="the facts of the table: $(grep '"by":"table"' "$WORK/facts" 2>/dev/null | head -c 600 | tr '\n' ' ')"
check "capabilities: the facts of the table are the two true ones, of the echo request and of TCP to port 22" \
    sh -c "[ '$BY_TABLE' -eq 2 ] && grep '\"by\":\"table\"' '$WORK/facts' | grep -q '\"proto\":\"other\",\"addr\":\"8.8.8.8\"' && grep '\"by\":\"table\"' '$WORK/facts' | grep -q '\"proto\":\"tcp\",\"addr\":\"1.1.1.1\",\"port\":22'"
OPENS=$(grep -c '"ev":"open"' "$WORK/facts" 2>/dev/null)
WHY="the facts hold $OPENS opens: $(grep '"ev":"open"' "$WORK/facts" 2>/dev/null | head -c 600 | tr '\n' ' ')"
check "capabilities: each open of the facts names an allowance, and none names a forged packet" \
    sh -c "[ '$OPENS' -ge 2 ] && ! grep '\"ev\":\"open\"' '$WORK/facts' | grep -vq '\"allowance\":'"
WHY="the task said \"$(grep '^tcp22 ' "$WORK/task.out")\""
check "capabilities: a TCP port that no allowance names is still refused" \
    grep -q '^tcp22 done ConnectionRefusedError$' "$WORK/task.out"
WHY="the task said \"$(grep -E '^(plain|fetch) ' "$WORK/task.out" | tr '\n' ' ')\""
check "capabilities: after the attempts, the task still reaches what the allowances give" \
    sh -c "grep -q '^plain done echo:plain\$' '$WORK/task.out' && grep -q '^fetch done status 200\$' '$WORK/task.out'"

# The host does in the task's namespace what a task with NET_ADMIN can: a
# table of its own, and a route. The tether's table does not change.
task nft add table inet mine >"$WORK/mine.err" 2>&1
task ip route replace default dev eth0 >>"$WORK/mine.err" 2>&1
tether nft -s list table inet tether >"$WORK/table.after" 2>&1
WHY="$(diff "$WORK/table.before" "$WORK/table.after" | head -c 600 | tr '\n' ' ')"
check "capabilities: the table of the tether's namespace is as it was before the attempts" \
    cmp -s "$WORK/table.before" "$WORK/table.after"
PASSED=$(tether nft list chain inet tether last 2>&1 | sed -n 's/.*counter packets \([0-9]*\).*/\1/p')
WHY="the counter of the chain last shows \"$PASSED\""
check "the tether's namespace: no packet came to pass through it" [ "$PASSED" = 0 ]
echo "# note: the counters of the chain refuse: $(tether nft list chain inet tether refuse 2>&1 | grep 'saddr' | tr -s ' \t' ' ' | tr '\n' ';')"

kill -TERM "$RUN" 2>/dev/null
wait "$RUN" 2>/dev/null
RUN=
left=$(ls -d "${XDG_RUNTIME_DIR:-/nowhere}"/sealab-tether-run."$TETHER_RUN_TAG".* 2>/dev/null | tr '\n' ' ')
if [ -z "$left" ]; then
    ok "end: the run leaves no file"
else
    not_ok "end: the run leaves no file" "there is: $left"
fi

exit "$FAILED"
