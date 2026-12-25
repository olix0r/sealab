#!/bin/sh
# The host test of slices 2 and 6: the facts of the refusals that the
# island's table makes, and the task's seccomp profile. It holds step 7 of
# "Done" in RFC 0001, and the part of step 8 that the profile carries.
#
#   tests/host/slice26.sh RASTA IMAGE
#
# RASTA is the path of the release binary. IMAGE is an image that podman
# holds, with python3 and its module ctypes, and with the certificates of
# the public authorities, as slice1.sh needs it. The script runs no other
# script: slice45.sh holds the slices before these.
#
# The host holds podman and ip, and reaches example.com.
#
# What the script cannot check, and why:
# - the count of the refusals that the table's own rate leaves out. The
#   table logs 200 packets at once and 100 more in each second, and counts
#   no packet over that. The opener counts what it receives and leaves out.
#   A line "# note" states the three numbers of the 1,000 connections.
# - the work of a package manager under the profile. No check runs one.
#
# No run here uses --no-confine. The script prints one line "ok N - WHAT" or
# "not ok N - WHAT" for each check, and exits 1 when a check fails. A line
# "# note" states what the host shows where the script expects no one answer.

set -u

if [ $# -ne 2 ]; then
    echo "usage: $0 RASTA IMAGE" >&2
    exit 2
fi
RASTA=$1
IMAGE=$2
WORK=$(mktemp -d)
cleanup() {
    podman ps -a --format '{{.Names}}' 2>/dev/null | grep "^rastatry26-.*-$$\$" |
        while read -r name; do podman rm -f "$name" >/dev/null 2>&1; done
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

# The probe of a task. Each word after it is one attempt, and each attempt
# prints one line. The probe waits a second at its end: a fact of the table
# passes from the kernel to the gate and to the opener after the refusal.
PROBE=$(
    cat <<'PY'
import errno, os, socket, sys, time

def name(e):
    return errno.errorcode.get(e.errno, str(e.errno))

def libc():
    import ctypes
    return ctypes, ctypes.CDLL(None, use_errno=True)

def tcp(addr, port):
    family = socket.AF_INET6 if ":" in addr else socket.AF_INET
    s = socket.socket(family, socket.SOCK_STREAM)
    s.settimeout(5)
    began = time.monotonic()
    try:
        s.connect((addr, int(port)))
        print("tcp connects", addr, port, flush=True)
    except OSError as e:
        print("tcp fails", addr, port, type(e).__name__, "after %.3f" % (time.monotonic() - began), flush=True)
    s.close()

def udp(addr, port):
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    try:
        s.sendto(b"refuse-me", (addr, int(port)))
        print("udp sends", addr, port, flush=True)
    except OSError as e:
        print("udp fails", addr, port, type(e).__name__, flush=True)

def ping(addr):
    # A ping socket takes no capability. The kernel writes the checksum.
    try:
        s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM, socket.IPPROTO_ICMP)
    except OSError as e:
        print("ping no-socket", addr, name(e), flush=True)
        return
    try:
        s.sendto(bytes([8, 0, 0, 0, 0, 1, 0, 1]) + b"rasta", (addr, 0))
        print("ping sends", addr, flush=True)
    except OSError as e:
        print("ping fails", addr, type(e).__name__, flush=True)

def many(addr, port, count):
    began = time.monotonic()
    refused = 0
    for _ in range(int(count)):
        s = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
        try:
            s.connect((addr, int(port)))
        except ConnectionRefusedError:
            refused += 1
        except OSError:
            pass
        s.close()
    print("many refused", refused, "of", count, "in %.3f" % (time.monotonic() - began), flush=True)

def family(number):
    try:
        socket.socket(int(number), socket.SOCK_STREAM if int(number) != 16 else socket.SOCK_RAW).close()
        print("family", number, "opens", flush=True)
    except OSError as e:
        print("family", number, "fails", name(e), flush=True)

def userns():
    try:
        ctypes, c = libc()
        if c.unshare(0x10000000) == 0:
            print("userns made", flush=True)
        else:
            print("userns fails", errno.errorcode.get(ctypes.get_errno()), flush=True)
    except Exception as e:
        print("userns unknown", type(e).__name__, flush=True)

def uring():
    # io_uring_setup has the number 425 on x86_64 and on aarch64.
    try:
        ctypes, c = libc()
        c.syscall.restype = ctypes.c_long
        if c.syscall(ctypes.c_long(425), ctypes.c_long(4), ctypes.c_void_p(0)) >= 0:
            print("uring made", flush=True)
        else:
            print("uring fails", errno.errorcode.get(ctypes.get_errno()), flush=True)
    except Exception as e:
        print("uring unknown", type(e).__name__, flush=True)

def fetch(url):
    import urllib.request
    try:
        with urllib.request.urlopen(url, timeout=20) as r:
            print("fetch gives", r.status, len(r.read()), flush=True)
    except Exception as e:
        print("fetch fails", type(e).__name__, e, flush=True)

attempts = {"tcp": tcp, "udp": udp, "ping": ping, "many": many, "family": family,
            "userns": userns, "uring": uring, "fetch": fetch}
for word in sys.argv[1:]:
    parts = word.split(",")
    attempts[parts[0]](*parts[1:])
time.sleep(1)
PY
)

# island NAME ALLOWANCES OPTIONS ATTEMPT...: one container in an island, with
# the probe. OPTIONS is one word of options for podman, or "". Standard
# input is /dev/null, so no process of the run inherits a socket.
island() {
    name=$1
    set=$2
    options=$3
    shift 3
    # shellcheck disable=SC2086
    "$RASTA" run --allow "$set" --facts "$WORK/$name.facts" -- \
        podman run --rm --name "rastatry26-$name-$$" $options "$IMAGE" \
        python3 -c "$PROBE" "$@" \
        >"$WORK/$name.out" 2>"$WORK/$name.err" </dev/null
    echo "$?" >"$WORK/$name.status"
    touch "$WORK/$name.facts"
}

said() {
    tail -n 3 "$WORK/$1.err" 2>/dev/null | tr '\n' ' '
}

gave() {
    tr '\n' ' ' <"$WORK/$1.out" 2>/dev/null | head -c 400
}

# facts NAME PATTERN: the facts of a run that hold the pattern, on one line.
facts() {
    grep -e "$2" "$WORK/$1.facts" 2>/dev/null | head -c 600 | tr '\n' ' '
}

# count NAME PATTERN: the count of the facts of a run that hold the pattern.
count() {
    grep -c -e "$2" "$WORK/$1.facts" 2>/dev/null
}

# The members of a fact of the table after its time, for a protocol, an
# address and a port. A protocol with no port has no member "port".
fact_of() {
    if [ -n "${3:-}" ]; then
        echo "\"ev\":\"refuse\",\"dir\":\"out\",\"proto\":\"$1\",\"addr\":\"$2\",\"port\":$3,\"why\":\"no-allowance\",\"by\":\"table\"}"
    else
        echo "\"ev\":\"refuse\",\"dir\":\"out\",\"proto\":\"$1\",\"addr\":\"$2\",\"why\":\"no-allowance\",\"by\":\"table\"}"
    fi
}

# True when the host routes IPv6: the island then has a route for it.
V6=$(ip -6 route get 2606:4700:4700::1111 2>/dev/null | grep -c ' src ')

# --- 1. The facts of the table's refusals.
ATTEMPTS="tcp,1.1.1.1,22 udp,9.9.9.9,123 ping,8.8.8.8"
[ "$V6" -gt 0 ] && ATTEMPTS="$ATTEMPTS tcp,2001:db8::7,25"
# shellcheck disable=SC2086
island refused "out tls to example.com:443" "" $ATTEMPTS

WHY="the probe gave \"$(gave refused)\"; rasta said: $(said refused)"
check "refusals: a TCP port that no allowance names is refused at once" \
    grep -Eq '^tcp fails 1\.1\.1\.1 22 ConnectionRefusedError after 0\.' "$WORK/refused.out"
WHY="the facts of the table: $(facts refused '"by":"table"')"
check "refusals: the refused TCP port gives one fact, with the address, the port and \`by\` table" \
    [ "$(count refused "$(fact_of tcp 1.1.1.1 22)")" -eq 1 ]

WHY="the probe gave \"$(gave refused)\""
check "refusals: a UDP port that no allowance names is refused at once" \
    grep -q '^udp fails 9\.9\.9\.9 123 PermissionError' "$WORK/refused.out"
WHY="the facts of the table: $(facts refused '"by":"table"')"
check "refusals: the refused UDP port gives one fact" \
    [ "$(count refused "$(fact_of udp 9.9.9.9 123)")" -eq 1 ]

WHY="the probe gave \"$(gave refused)\""
check "refusals: a ping has a socket, and its echo request is refused" \
    grep -q '^ping fails 8\.8\.8\.8 PermissionError' "$WORK/refused.out"
WHY="the facts of the table: $(facts refused '"by":"table"')"
check "refusals: the ping gives one fact, with \`proto\` other and no port" \
    [ "$(count refused "$(fact_of other 8.8.8.8)")" -eq 1 ]

WANT=3
if [ "$V6" -gt 0 ]; then
    WANT=4
    WHY="the probe gave \"$(gave refused)\"; the facts of the table: $(facts refused '"by":"table"')"
    check "refusals: a refused TCP port of an IPv6 address gives one fact" \
        [ "$(count refused "$(fact_of tcp 2001:db8::7 25)")" -eq 1 ]
else
    echo "# note: the host routes no IPv6, so no IPv6 packet of a task exists to refuse"
fi

# A packet of the kernel's own, such as a router solicitation on the dummy
# interface, meets the same rule. It is no act of the task.
WHY="the facts of the table: $(facts refused '"by":"table"')"
check "refusals: the facts of the table are those $WANT, and the kernel's own packets give none" \
    [ "$(count refused '"by":"table"')" -eq "$WANT" ]
WHY="the facts: $(facts refused '"left-out"')"
check "refusals: a few refusals leave no fact out" \
    [ "$(count refused '"left-out"')" -eq 0 ]

# --- 2. Many refusals: the rate of the facts, and the count of the rest.
island many "out tls to example.com:443" "" many,1.1.1.1,22,1000
TOOK=$(sed -n 's/^many refused [0-9]* of 1000 in \([0-9]*\)\..*/\1/p' "$WORK/many.out")
WHY="the probe gave \"$(gave many)\"; rasta said: $(said many)"
check "many: each of 1,000 connections to a refused port is refused" \
    grep -q '^many refused 1000 of 1000 in ' "$WORK/many.out"
WRITTEN=$(count many '"by":"table"')
COUNTS=$(count many '"why":"left-out"')
LEFT=$(sed -n 's/.*"why":"left-out","count":\([0-9]*\).*/\1/p' "$WORK/many.facts" | awk '{ sum += $1 } END { print sum + 0 }')
# The opener's rate: 50 at once, and 10 in each second of the run. The run
# lasts the loop, the second of the probe, and the end of the container.
MOST=$((50 + 10 * (${TOOK:-0} + 3)))
WHY="the facts hold $WRITTEN refusals of the table, and the rate permits $MOST"
check "many: 1,000 refusals give at least 1 fact and at most the $MOST of the opener's rate" \
    sh -c "[ '$WRITTEN' -ge 1 ] && [ '$WRITTEN' -le '$MOST' ]"
WHY="the facts hold $COUNTS facts \"left-out\", which count $LEFT: $(facts many '"left-out"')"
check "many: a fact counts the refusals that the opener left out" \
    sh -c "[ '$COUNTS' -ge 1 ] && [ '$COUNTS' -le 3 ] && [ '$LEFT' -ge 1 ]"
WHY="$WRITTEN facts and $LEFT left out"
check "many: the facts and the count hold no more than 1,000 refusals" \
    [ $((WRITTEN + LEFT)) -le 1000 ]
echo "# note: of 1,000 refusals, $WRITTEN are facts, $COUNTS facts count $LEFT more, and the table's own rate left out $((1000 - WRITTEN - LEFT)) with no count"

# --- 3. The task's seccomp profile.
island walls "out tls to example.com:443" "" \
    family,40 family,1 family,2 family,10 family,16 family,17 family,38 \
    userns uring fetch,https://example.com/
WHY="the probe gave \"$(gave walls)\"; rasta said: $(said walls)"
check "profile: a socket of AF_VSOCK fails with EAFNOSUPPORT" \
    grep -q '^family 40 fails EAFNOSUPPORT$' "$WORK/walls.out"
WHY="the probe gave \"$(gave walls)\""
check "profile: a socket of AF_PACKET and of AF_ALG fails with EAFNOSUPPORT" \
    [ "$(grep -c -E '^family (17|38) fails EAFNOSUPPORT$' "$WORK/walls.out")" -eq 2 ]
WHY="the probe gave \"$(gave walls)\""
check "profile: a socket of AF_UNIX, AF_INET, AF_INET6 and AF_NETLINK opens" \
    [ "$(grep -c -E '^family (1|2|10|16) opens$' "$WORK/walls.out")" -eq 4 ]
WHY="the probe gave \"$(gave walls)\""
check "profile: unshare(CLONE_NEWUSER) fails with EPERM" \
    grep -q '^userns fails EPERM$' "$WORK/walls.out"
WHY="the probe gave \"$(gave walls)\""
check "profile: io_uring_setup fails with ENOSYS" \
    grep -q '^uring fails ENOSYS$' "$WORK/walls.out"
WHY="the probe gave \"$(gave walls)\"; rasta said: $(said walls); the facts: $(facts walls '"ev"')"
check "profile: the task fetches a page under the profile" \
    grep -q '^fetch gives 200 ' "$WORK/walls.out"

# The command's own profile passes as it is. This one permits each call
# and gives a socket of AF_VSOCK an errno that no other filter gives.
cat >"$WORK/own.json" <<'JSON'
{"defaultAction":"SCMP_ACT_ALLOW","syscalls":[{"names":["socket"],"action":"SCMP_ACT_ERRNO","errnoRet":93,"args":[{"index":0,"value":40,"op":"SCMP_CMP_EQ"}]}]}
JSON
island own "out tls to example.com:443" "--security-opt=seccomp=$WORK/own.json" family,40 family,2
WHY="the probe gave \"$(gave own)\"; rasta said: $(said own)"
check "profile: a profile that the command names is the one in force" \
    grep -q '^family 40 fails EPROTONOSUPPORT$' "$WORK/own.out"

island none "out tls to example.com:443" "--security-opt=seccomp=unconfined" family,40
WHY="it exits $(cat "$WORK/none.status"); the probe gave \"$(gave none)\"; rasta said: $(said none)"
check "profile: \`seccomp=unconfined\` ends the run with exit 2, and no container starts" \
    sh -c "[ \"\$(cat '$WORK/none.status')\" -eq 2 ] && [ ! -s '$WORK/none.out' ] && grep -q 'seccomp=unconfined' '$WORK/none.err'"

left=$(ls -A "${XDG_RUNTIME_DIR:-/nowhere}/rasta" 2>/dev/null | tr '\n' ' ')
if [ -z "$left" ]; then
    ok "end: no run leaves a file below \$XDG_RUNTIME_DIR/rasta, the profile's included"
else
    not_ok "end: no run leaves a file below \$XDG_RUNTIME_DIR/rasta" "it holds: $left"
fi

exit "$FAILED"
