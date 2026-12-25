#!/bin/sh
# The host test of slices 4 and 5: UDP out, and the claim of a port of the
# host. It holds steps 4 and 5 of "Done" in RFC 0001.
#
#   tests/host/slice45.sh RASTA IMAGE [RASTA_MISBEHAVE]
#
# RASTA is the path of the release binary. IMAGE is an image that podman
# holds, with python3, as slice1.sh needs it. The script stands beside
# slice1.sh and slice3.sh. It runs slice1.sh first. With RASTA_MISBEHAVE, the
# path of a binary that is built with the feature "misbehave", it runs
# slice3.sh first, and slice3.sh runs slice1.sh. RASTA_TEST_ALONE=1 runs
# neither.
#
# The host holds podman, ip, ss and pgrep, and reaches example.com and
# time.cloudflare.com.
#
# The checks need three ports of the host, from 38445 or from the port that
# RASTA_TEST_PORT45 names. An echo in a container on the host's network holds
# the first two for UDP, on 127.0.0.1 and on the address of the host's route
# to the outside. The tasks claim the third, for TCP and for UDP.
#
# The echo answers each datagram with the port that the datagram comes from,
# a space, and the datagram. It answers no datagram that starts with "quiet".
# It also listens for TCP at the first port of 127.0.0.1, and answers each
# connection with "pong".
#
# What the script cannot check, and why:
# - `in tcp PORT from HOST_ADDR/32` admits no peer. A peer with an address of
#   the host is on the host, and only `from host` names the host. The script
#   shows the refusal, and uses `from host`.
# - a stranger from another machine. The stranger here is the host itself,
#   under an allowance that names 192.0.2.0/24 alone.
#
# The check of load makes 500 flows and 200 connections. The mover has one
# thread for each flow and two for each connection.
#
# The check of two tasks holds descriptors in flight up to the limit of
# descriptors of a task, which is 65,536 on most hosts. They cost the
# host's user that much kernel memory for the time of the check. The task
# beside it starts first: the runtime starts no container of that limit
# while the first task is full, with or without rasta. That task reads a
# directory of the host, which podman binds for it, and waits for a file.
#
# No run here uses --no-confine. The script prints one line "ok N - WHAT" or
# "not ok N - WHAT" for each check, and exits 1 when a check fails. A line
# "# note" states what the host shows where the script expects no one answer.

set -u

if [ $# -lt 2 ] || [ $# -gt 3 ]; then
    echo "usage: $0 RASTA IMAGE [RASTA_MISBEHAVE]" >&2
    exit 2
fi
RASTA=$1
IMAGE=$2
MISBEHAVE=${3:-}
HERE=$(dirname "$0")
WORK=$(mktemp -d)
PORT=${RASTA_TEST_PORT45:-38445}
PORT2=$((PORT + 1))
CLAIM=$((PORT + 2))
# No run has the label "host-echo": a run NAME is the container
# rastatry45-NAME-$$, and two containers share no name.
ECHO="rastatry45-host-echo-$$"
RUNS=
cleanup() {
    for pid in $RUNS; do
        pkill -TERM -P "$pid" 2>/dev/null
    done
    podman rm -f "$ECHO" >/dev/null 2>&1
    podman ps -a --format '{{.Names}}' 2>/dev/null | grep "^rastatry45-.*-$$\$" |
        while read -r name; do podman rm -f "$name" >/dev/null 2>&1; done
    rm -rf "$WORK"
}
trap cleanup EXIT
N=0
FAILED=0

# An address that the host holds: the source of its route to the outside.
HOST_ADDR=$(ip -4 route get 1.1.1.1 2>/dev/null | sed -n 's/.* src \([0-9.]*\).*/\1/p' | head -n 1)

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

# --- 1. The slices before this one.
if [ -n "${RASTA_TEST_ALONE:-}" ]; then
    echo "# the slices before this one do not run: RASTA_TEST_ALONE is set"
elif [ -n "$MISBEHAVE" ]; then
    if sh "$HERE/slice3.sh" "$RASTA" "$MISBEHAVE" "$IMAGE" >"$WORK/slice3.out" 2>&1; then
        ok "slices 1 and 3: each of the $(grep -c '^ok ' "$WORK/slice3.out") checks of slice3.sh passes"
    else
        sed 's/^/#   /' "$WORK/slice3.out"
        not_ok "slices 1 and 3: each of the checks of slice3.sh passes" "$(grep -c '^not ok ' "$WORK/slice3.out") of them fail: see the lines above"
    fi
else
    if sh "$HERE/slice1.sh" "$RASTA" "$IMAGE" >"$WORK/slice1.out" 2>&1; then
        ok "slice 1: each of its $(grep -c '^ok ' "$WORK/slice1.out") checks passes"
    else
        sed 's/^/#   /' "$WORK/slice1.out"
        not_ok "slice 1: each of its checks passes" "$(grep -c '^not ok ' "$WORK/slice1.out") of them fail: see the lines above"
    fi
fi

# The echo of the host. It prints one line for each datagram.
podman run -d --rm --network=host --name "$ECHO" "$IMAGE" python3 -c '
import socket, sys, threading, time

def serve(addr, port):
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    s.bind((addr, port))
    while True:
        data, peer = s.recvfrom(65535)
        word = data[:40].decode("ascii", "replace")
        print("datagram at", addr, port, "from", peer[0], peer[1], word, flush=True)
        if not data.startswith(b"quiet"):
            s.sendto(str(peer[1]).encode() + b" " + data, peer)

def pong(port):
    s = socket.socket()
    s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    s.bind(("127.0.0.1", port))
    s.listen(128)
    while True:
        c, peer = s.accept()
        try:
            c.recv(64)
            c.sendall(b"pong")
        except OSError:
            pass
        c.close()

ports = [int(sys.argv[1]), int(sys.argv[2])]
for addr in sys.argv[3:]:
    for port in ports:
        threading.Thread(target=serve, args=(addr, port), daemon=True).start()
threading.Thread(target=pong, args=(ports[0],), daemon=True).start()
time.sleep(0.5)
print("ready", flush=True)
while True:
    time.sleep(60)
' "$PORT" "$PORT2" 127.0.0.1 $HOST_ADDR >/dev/null 2>"$WORK/echo.err"
tries=0
until podman logs "$ECHO" 2>/dev/null | grep -q ready || [ "$tries" -ge 50 ]; do
    tries=$((tries + 1))
    sleep 0.2
done
heard() {
    podman logs "$ECHO" 2>/dev/null | grep -c "^datagram .* $1\$"
}

# The probe of a task. Its first argument names what it does.
PROBE=$(cat <<'PY'
import array, errno, os, signal, socket, sys, threading, time, urllib.request
HOST = "host.rasta.internal"
mode, args = sys.argv[1], sys.argv[2:]

def fetch():
    try:
        with urllib.request.urlopen("https://example.com/", timeout=20) as r:
            return "fetch status %d %d" % (r.status, len(r.read()))
    except Exception as e:
        return "fetch fails %s %s" % (type(e).__name__, e)

def udp():
    return socket.socket(socket.AF_INET, socket.SOCK_DGRAM)

def ntp():
    try:
        addr = socket.getaddrinfo("time.cloudflare.com", 123, socket.AF_INET, socket.SOCK_DGRAM)[0][4]
        s = udp()
        s.settimeout(5)
        s.sendto(b"\x23" + bytes(47), addr)
        data, peer = s.recvfrom(512)
        return "ntp answer %d bytes from-same %s" % (len(data), peer == addr)
    except Exception as e:
        return "ntp fails %s %s" % (type(e).__name__, e)

if mode == "fetch":
    print(fetch(), flush=True)
elif mode == "ntp":
    print(ntp(), flush=True)
    print(fetch(), flush=True)
elif mode == "echo":
    # Three datagrams to the host, from one socket with no fixed peer.
    port = int(args[0])
    to = (socket.gethostbyname(HOST), port)
    s = udp()
    s.settimeout(5)
    answers = same = 0
    for i in range(3):
        try:
            s.sendto(b"ping-%d" % i, to)
            data, peer = s.recvfrom(512)
            answers += data.endswith(b" ping-%d" % i)
            same += peer == to
        except OSError as e:
            print("echo fails", i, type(e).__name__, e, flush=True)
    print("echo answers", answers, "from-same", same, "peer", to[0], flush=True)
elif mode == "one":
    # One datagram to one address, from a socket with a fixed peer.
    s = udp()
    s.settimeout(4)
    started = time.monotonic()
    try:
        s.connect((args[0], int(args[1])))
        s.send(args[2].encode())
        print("one answer", s.recv(512).decode(), flush=True)
    except OSError as e:
        print("one fails", type(e).__name__, "after", round(time.monotonic() - started, 2), flush=True)
elif mode == "pair":
    # Two sockets of one local port, each with its own peer.
    to = socket.gethostbyname(HOST)
    a, b = udp(), udp()
    for s in (a, b):
        s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEPORT, 1)
        s.settimeout(5)
    a.bind(("0.0.0.0", 0))
    b.bind(("0.0.0.0", a.getsockname()[1]))
    try:
        a.connect((to, int(args[0])))
        b.connect((to, int(args[1])))
        a.send(b"pair-a")
        b.send(b"pair-b")
        one = a.recv(512).split()
        two = b.recv(512).split()
        print("pair ports", one[0].decode(), two[0].decode(), "words", one[1].decode(), two[1].decode(), flush=True)
    except OSError as e:
        print("pair fails", type(e).__name__, e, flush=True)
elif mode == "tcpin":
    # A listener at the claimed port. It answers each peer with its word.
    port = int(args[0])
    s = socket.socket()
    s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    s.bind(("0.0.0.0", port))
    s.listen(64)
    print("ready", flush=True)
    while True:
        c, peer = s.accept()
        try:
            word = c.recv(64)
            print("peer", peer[0], word.decode(), flush=True)
            c.sendall(b"task:" + word)
        except OSError as e:
            print("peer fails", type(e).__name__, flush=True)
        c.close()
elif mode == "udpin":
    # A socket at the claimed port. It answers each peer with its word. On
    # the word "out", it first sends a datagram of its own to the echo, from
    # the same socket, and answers with the port that the echo saw.
    port, echo = int(args[0]), int(args[1])
    to = (socket.gethostbyname(HOST), echo)
    s = udp()
    s.bind(("0.0.0.0", port))
    print("ready", flush=True)
    while True:
        word, peer = s.recvfrom(512)
        print("datagram from", peer[0], word.decode(), flush=True)
        if word == b"out":
            s.sendto(b"own", to)
            s.settimeout(5)
            try:
                data, back = s.recvfrom(512)
                word = b"own-port " + data.split()[0] + (b" same" if back == to else b" other")
            except OSError as e:
                word = b"own fails " + type(e).__name__.encode()
            s.settimeout(None)
            print(word.decode(), flush=True)
        s.sendto(b"task:" + word, peer)
elif mode == "deaf":
    # A listener at the claimed port, in a first process that ignores SIGTERM.
    signal.signal(signal.SIGTERM, signal.SIG_IGN)
    s = socket.socket()
    s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    s.bind(("0.0.0.0", int(args[0])))
    s.listen(8)
    print("ready", flush=True)
    while True:
        time.sleep(60)
elif mode == "serial":
    # Connections to a listener of the host, one after the other.
    to = (socket.gethostbyname(HOST), int(args[0]))
    count, passed, slowest, total = int(args[1]), 0, 0.0, 0.0
    for i in range(count):
        started = time.monotonic()
        try:
            c = socket.create_connection(to, timeout=10)
            c.sendall(b"ping")
            passed += c.recv(64) == b"pong"
            c.close()
        except OSError as e:
            print("serial fails", i, type(e).__name__, e, flush=True)
        took = time.monotonic() - started
        slowest = max(slowest, took)
        total += took
    print("serial passed %d of %d slowest-ms %d mean-us %d" % (passed, count, slowest * 1000, total / count * 1e6), flush=True)
elif mode == "inflight":
    # Descriptors in flight, up to the limit: the task sends its own
    # descriptors over its own unix sockets, and reads none.
    sent, why, pairs = 0, "no error", []
    while why == "no error" and len(pairs) < 64:
        a, b = socket.socketpair()
        pairs.append((a, b))
        rights = [(socket.SOL_SOCKET, socket.SCM_RIGHTS, array.array("i", [a.fileno()] * 250))]
        while True:
            try:
                a.sendmsg([b"x"], rights, socket.MSG_DONTWAIT)
                sent += 250
            except BlockingIOError:
                break
            except OSError as e:
                why = errno.errorcode.get(e.errno, str(e.errno))
                break
    print("inflight", sent, "stopped by", why, flush=True)
    print("ready", flush=True)
    while True:
        time.sleep(60)
elif mode == "beside":
    # A task that waits for a file of the host, at most 5 minutes. It then
    # fetches a page and resolves a second name.
    print("ready", flush=True)
    until = time.monotonic() + 300
    while not os.path.exists(args[0]) and time.monotonic() < until:
        time.sleep(0.1)
    print("beside file", os.path.exists(args[0]), flush=True)
    print(fetch(), flush=True)
    try:
        found = socket.getaddrinfo("example.org", 443, socket.AF_INET, socket.SOCK_STREAM)
        print("lookup answers", len(found), flush=True)
    except OSError as e:
        print("lookup fails", type(e).__name__, e, flush=True)
    print("done", flush=True)
elif mode == "load":
    # A listener at the claimed port. The word "go" makes 500 flows that get
    # no answer, and the word "fetch" fetches a page.
    port, echo = int(args[0]), int(args[1])
    to = (socket.gethostbyname(HOST), echo)
    held = []
    def serve(c):
        try:
            word = c.recv(64)
            if word == b"go":
                for i in range(500):
                    try:
                        f = udp()
                        f.sendto(b"quiet-%d" % i, to)
                        held.append(f)
                    except OSError:
                        pass
                    if i % 50 == 49:
                        time.sleep(0.05)
                c.sendall(b"sent %d" % len(held))
            elif word == b"fetch":
                c.sendall(fetch().encode())
            else:
                c.sendall(b"pong")
        except OSError:
            pass
        c.close()
    s = socket.socket()
    s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    s.bind(("0.0.0.0", port))
    s.listen(1024)
    print("ready", flush=True)
    while True:
        c, peer = s.accept()
        threading.Thread(target=serve, args=(c,), daemon=True).start()
PY
)

# The client of the host. It runs in a container on the host's network.
CLIENT=$(cat <<'PY'
import socket, sys, threading
mode, addr, port = sys.argv[1], sys.argv[2], int(sys.argv[3])

def tcp(word, wait=30):
    try:
        s = socket.create_connection((addr, port), timeout=wait)
        s.sendall(word.encode())
        data = s.recv(4096)
        s.close()
        return "tcp answer " + data.decode() if data else "tcp closed"
    except OSError as e:
        return "tcp fails " + type(e).__name__

if mode == "tcp":
    print(tcp(sys.argv[4], 60), flush=True)
elif mode == "many":
    count = int(sys.argv[4])
    passed = []
    def work(share):
        for _ in range(share):
            if tcp("ping") == "tcp answer pong":
                passed.append(1)
    threads = [threading.Thread(target=work, args=(count // 20,)) for _ in range(20)]
    for t in threads:
        t.start()
    for t in threads:
        t.join()
    print("many passed", len(passed), "of", count, flush=True)
elif mode == "udp":
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    s.bind((addr, 0))
    s.settimeout(8)
    for word in sys.argv[4:]:
        try:
            s.sendto(word.encode(), (addr, port))
            data, peer = s.recvfrom(512)
            print("udp answer from", peer[0], peer[1], data.decode(), flush=True)
        except OSError as e:
            print("udp fails", word, type(e).__name__, flush=True)
elif mode == "share":
    # A program of the host's user that asks to share the port.
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEPORT, 1)
    try:
        s.bind((addr, port))
        print("share binds", flush=True)
    except OSError as e:
        print("share fails", type(e).__name__, flush=True)
PY
)

# island NAME ALLOWANCES ARGS...: one container in an island, with the probe.
# Standard input is /dev/null, so no process of the run inherits a socket.
# OPTIONS holds more options of podman for the run, split at spaces.
OPTIONS=
island() {
    name=$1
    set=$2
    shift 2
    # shellcheck disable=SC2086
    "$RASTA" run --allow "$set" --facts "$WORK/$name.facts" -- \
        podman run --rm $OPTIONS --name "rastatry45-$name-$$" "$IMAGE" \
        python3 -c "$PROBE" "$@" \
        >"$WORK/$name.out" 2>"$WORK/$name.err" </dev/null
    echo "$?" >"$WORK/$name.status"
    touch "$WORK/$name.facts"
}

# client NAME ARGS...: one run of the client of the host.
client() {
    name=$1
    shift
    podman run --rm --network=host "$IMAGE" python3 -c "$CLIENT" "$@" \
        >"$WORK/$name.out" 2>"$WORK/$name.err" </dev/null
}

said() {
    tail -n 3 "$WORK/$1.err" 2>/dev/null | tr '\n' ' '
}

gave() {
    tr '\n' ' ' <"$WORK/$1.out" 2>/dev/null | head -c 400
}

facts() {
    grep "$2" "$WORK/$1.facts" 2>/dev/null | head -c 500 | tr '\n' ' '
}

# starts NAME ALLOWANCES ARGS...: a task that serves, in the background. It
# waits until the task says "ready".
starts() {
    island "$@" &
    STARTED=$!
    STARTED_NAME=$1
    RUNS="$RUNS $STARTED"
    tries=0
    until grep -q '^ready' "$WORK/$1.out" 2>/dev/null || [ "$tries" -ge 150 ]; do
        tries=$((tries + 1))
        sleep 0.2
    done
    grep -q '^ready' "$WORK/$1.out" 2>/dev/null
}

# holders PORT: the sockets of the host that hold the port, TCP and UDP.
holders() {
    ss -Hltnu "sport = :$1" 2>/dev/null
}

# ends: ends the task that `starts` started, and waits for the end of its
# run: `rasta` exits, and then the container and each holder of the claimed
# port are gone. The next run claims the same port. `starts` holds the
# number of a shell, and the run is the child of that shell.
ends() {
    pkill -TERM -P "$STARTED" 2>/dev/null
    wait "$STARTED" 2>/dev/null
    tries=0
    while { podman container exists "rastatry45-$STARTED_NAME-$$" || [ -n "$(holders "$CLAIM")" ]; } &&
        [ "$tries" -lt 100 ]; do
        tries=$((tries + 1))
        sleep 0.2
    done
    if [ "$tries" -ge 100 ]; then
        echo "# note: 20 s after the end of the run $STARTED_NAME, its container or a holder of port $CLAIM is still there: $(holders "$CLAIM" | tr '\n' ' ')"
    fi
}

# claims_again NAME PROTO: a second run that claims the port of a run that
# lives. It names what the run shows when it does not exit 3 with the port.
claims_again() {
    "$RASTA" run --allow "in $2 $CLAIM from host" -- \
        podman run --rm --name "rastatry45-$1-$$" "$IMAGE" true \
        >"$WORK/$1.out" 2>"$WORK/$1.err" </dev/null
    status=$?
    WHY="it exits $status; rasta said: $(said "$1")"
    [ "$status" -eq 3 ] && grep -q "port $CLAIM of the host ($2) is in use" "$WORK/$1.err"
}

# pid_of_run NAME: the pid of the `rasta run` that is root of podman's user
# namespace, for the container NAME. It is the parent of the four processes.
pid_of_run() {
    for pid in $(pgrep -f ' mover confine '); do
        parent=$(ps -o ppid= -p "$pid" 2>/dev/null | tr -d ' ')
        if { tr '\0' ' ' <"/proc/${parent:-0}/cmdline"; } 2>/dev/null | grep -q "rastatry45-$1-$$"; then
            echo "$parent"
            return
        fi
    done
}

# sockets_of PID: the count of sockets that a process holds.
sockets_of() {
    ls -l "/proc/${1:-none}/fd" >"$WORK/fd" 2>&1
    grep -q -- '->' "$WORK/fd" ||
        podman unshare ls -l "/proc/${1:-none}/fd" >"$WORK/fd" 2>&1
    grep -c 'socket:' "$WORK/fd"
}

# --- 2. UDP out to the host.
island echo "out udp to host:$PORT" echo "$PORT"
WHY="the probe gave \"$(gave echo)\"; rasta said: $(said echo)"
check "udp out: 3 datagrams to an echo of the host's loopback get 3 answers" \
    grep -q '^echo answers 3 ' "$WORK/echo.out"
WHY="the probe gave \"$(gave echo)\""
check "udp out: each answer comes from the address and port that the task sent to" \
    grep -q '^echo answers 3 from-same 3 peer 10\.255\.255\.1$' "$WORK/echo.out"
WHY="the echo heard $(heard 'ping-[012]') datagrams"
check "udp out: the echo hears the 3 datagrams, each once" [ "$(heard 'ping-[012]')" -eq 3 ]
WHY="the facts: $(facts echo '"ev"')"
check "udp out: the 3 datagrams are one flow, and the fact of its open names the allowance" \
    sh -c "[ \"\$(grep -c '\"ev\":\"open\"' '$WORK/echo.facts')\" -eq 1 ] && grep -q '\"ev\":\"open\",\"dir\":\"out\",\"proto\":\"udp\".*\"port\":$PORT.*\"allowance\":\"out udp to host:$PORT\"' '$WORK/echo.facts'"

# A port that no allowance names: the island rejects it at once. The task
# reads the rejection as `ConnectionRefusedError` or, on a host whose kernel
# reports it at the send, as `PermissionError`.
island other "out udp to host:$PORT" one host.rasta.internal "$PORT2" other-port
WHY="the probe gave \"$(gave other)\"; the echo heard $(heard other-port)"
check "udp out: a datagram to a port that no allowance names is refused at once, and does not arrive" \
    sh -c "grep -Eq '^one fails (ConnectionRefusedError|PermissionError) after [01]\\.' '$WORK/other.out' && [ \"\$(podman logs '$ECHO' 2>/dev/null | grep -c 'other-port\$')\" -eq 0 ]"

# An address of the host, under an allowance that names the address and not
# `host`. The island lets the port pass, and the opener refuses.
if [ -n "$HOST_ADDR" ]; then
    island outside "out udp to $HOST_ADDR:$PORT" one "$HOST_ADDR" "$PORT" outside-addr
    WHY="the probe gave \"$(gave outside)\"; the echo heard $(heard outside-addr)"
    check "udp out: a datagram to the host's outside address gets no answer without \`out udp to host\`, and does not arrive" \
        sh -c "grep -q '^one fails ' '$WORK/outside.out' && [ \"\$(podman logs '$ECHO' 2>/dev/null | grep -c 'outside-addr\$')\" -eq 0 ]"
    WHY="the facts: $(facts outside '"ev"')"
    check "udp out: the fact of this refusal has \`proto\` udp and \`why\` host-address" \
        grep -q '"ev":"refuse".*"proto":"udp".*"why":"host-address"' "$WORK/outside.facts"
else
    not_ok "udp out: a datagram to the host's outside address gets no answer without \`out udp to host\`" "the host has no route to the outside"
fi

# --- 3. UDP out to the outside, alone and beside TLS (step 4 of "Done").
island ntp 'out udp to time.cloudflare.com:123' ntp
WHY="the probe gave \"$(gave ntp)\"; rasta said: $(said ntp)"
check "udp out: with the UDP allowance alone, time.cloudflare.com:123 gives one answer" \
    grep -q '^ntp answer 48 bytes from-same True$' "$WORK/ntp.out"
WHY="the probe gave \"$(gave ntp)\""
check "udp out: with the UDP allowance alone, the task fetches no page" \
    grep -q '^fetch fails ' "$WORK/ntp.out"
island both 'out tls to public:443, out udp to time.cloudflare.com:123' ntp
WHY="the probe gave \"$(gave both)\"; rasta said: $(said both)"
check "udp out: with \`out tls to public:443\` beside it, the task gets the answer and the page" \
    sh -c "grep -q '^ntp answer 48 bytes' '$WORK/both.out' && grep -q '^fetch status 200 ' '$WORK/both.out'"
island quic 'out tls to public:443' one 1.1.1.1 443 quic
WHY="the probe gave \"$(gave quic)\""
check "udp out: with \`out tls to public:443\` alone, a datagram to port 443 is refused at once" \
    grep -Eq '^one fails (ConnectionRefusedError|PermissionError) after [01]\.' "$WORK/quic.out"

# --- 4. One port of the task is one port of the host.
island pair "out udp to host:$PORT, out udp to host:$PORT2" pair "$PORT" "$PORT2"
WHY="the probe gave \"$(gave pair)\"; rasta said: $(said pair)"
check "udp out: two sockets of one local port, to two destinations, leave from one port of the host" \
    sh -c "sed -n 's/^pair ports \\([0-9]*\\) \\([0-9]*\\) words pair-a pair-b\$/\\1 \\2/p' '$WORK/pair.out' | { read -r a b && [ -n \"\$a\" ] && [ \"\$a\" = \"\$b\" ]; }"

# --- 5. TCP in (step 5 of "Done").
if starts tcpin "in tcp $CLAIM from host" tcpin "$CLAIM"; then
    client tcp-host tcp 127.0.0.1 "$CLAIM" hello
    WHY="the client gave \"$(gave tcp-host)\"; the task gave \"$(gave tcpin)\"; rasta said: $(said tcpin)"
    check "tcp in: a client of the host connects to 127.0.0.1:$CLAIM, and bytes pass each way" \
        grep -q '^tcp answer task:hello$' "$WORK/tcp-host.out"
    WHY="the task gave \"$(gave tcpin)\""
    check "tcp in: the task sees the peer as 10.255.255.1" grep -q '^peer 10\.255\.255\.1 hello$' "$WORK/tcpin.out"
    if [ -n "$HOST_ADDR" ]; then
        client tcp-addr tcp "$HOST_ADDR" "$CLAIM" outside
        WHY="the client gave \"$(gave tcp-addr)\"; the task gave \"$(gave tcpin)\""
        check "tcp in: a client of the host that connects to the host's outside address is a peer of \`host\`, and shows as 10.255.255.1" \
            sh -c "grep -q '^tcp answer task:outside\$' '$WORK/tcp-addr.out' && grep -q '^peer 10\\.255\\.255\\.1 outside\$' '$WORK/tcpin.out'"
    fi
    check "tcp in: a second run that claims TCP port $CLAIM exits 3 and names the port, while the first runs" \
        claims_again tcp-again tcp
    client tcp-after tcp 127.0.0.1 "$CLAIM" after
    WHY="the client gave \"$(gave tcp-after)\""
    check "tcp in: the first task still answers after the second run fails" \
        grep -q '^tcp answer task:after$' "$WORK/tcp-after.out"
    sleep 1
    WHY="the facts: $(facts tcpin '"ev"')"
    check "tcp in: the facts hold an open with \`dir\` in and the allowance, and a close that counts bytes each way" \
        sh -c "grep -q '\"ev\":\"open\",\"dir\":\"in\",\"proto\":\"tcp\",\"addr\":\"127.0.0.1\",\"port\":$CLAIM,\"allowance\":\"in tcp $CLAIM from host\"' '$WORK/tcpin.facts' && grep -Eq '\"ev\":\"close\",\"dir\":\"in\".*\"up\":[1-9][0-9]*,\"down\":[1-9][0-9]*' '$WORK/tcpin.facts'"
else
    not_ok "tcp in: a task with \`in tcp $CLAIM from host\` starts and listens" "the task gave \"$(gave tcpin)\"; rasta said: $(said tcpin)"
fi
ends

# A stranger: the same client, under an allowance that names another source.
if starts stranger "in tcp $CLAIM from 192.0.2.0/24" tcpin "$CLAIM"; then
    client tcp-stranger tcp 127.0.0.1 "$CLAIM" hello
    WHY="the client gave \"$(gave tcp-stranger)\"; the task gave \"$(gave stranger)\""
    check "tcp in: with \`from 192.0.2.0/24\` alone, the same client is reset, and the task sees no peer" \
        sh -c "grep -q '^tcp fails ConnectionResetError\$' '$WORK/tcp-stranger.out' && ! grep -q '^peer' '$WORK/stranger.out'"
    WHY="the facts: $(facts stranger '"ev"')"
    check "tcp in: the fact of this refusal has \`dir\` in, and the facts hold no open" \
        sh -c "grep -q '\"ev\":\"refuse\",\"dir\":\"in\",\"proto\":\"tcp\",\"addr\":\"127.0.0.1\",\"port\":$CLAIM' '$WORK/stranger.facts' && ! grep -q '\"ev\":\"open\"' '$WORK/stranger.facts'"
else
    not_ok "tcp in: a task with \`in tcp $CLAIM from 192.0.2.0/24\` starts and listens" "the task gave \"$(gave stranger)\"; rasta said: $(said stranger)"
fi
ends

# A prefix that holds the host's own address admits no peer: a peer with that
# address is on the host, and only `from host` names the host.
if [ -n "$HOST_ADDR" ]; then
    if starts own "in tcp $CLAIM from $HOST_ADDR/32" tcpin "$CLAIM"; then
        client tcp-own tcp "$HOST_ADDR" "$CLAIM" hello
        WHY="the client gave \"$(gave tcp-own)\"; the facts: $(facts own '"ev"')"
        check "tcp in: \`from $HOST_ADDR/32\` does not admit the host itself: the client is reset, with a fact" \
            sh -c "grep -q '^tcp fails ConnectionResetError\$' '$WORK/tcp-own.out' && grep -q '\"ev\":\"refuse\",\"dir\":\"in\"' '$WORK/own.facts'"
    else
        not_ok "tcp in: a task with \`in tcp $CLAIM from $HOST_ADDR/32\` starts and listens" "the task gave \"$(gave own)\"; rasta said: $(said own)"
    fi
    ends
fi

# --- 6. UDP in.
if starts udpin "in udp $CLAIM from host, out udp to host:$PORT" udpin "$CLAIM" "$PORT"; then
    client udp-host udp 127.0.0.1 "$CLAIM" hello again out
    WHY="the client gave \"$(gave udp-host)\"; the task gave \"$(gave udpin)\"; rasta said: $(said udpin)"
    check "udp in: a datagram of the host to 127.0.0.1:$CLAIM reaches the task, and the answer comes back from port $CLAIM" \
        grep -q "^udp answer from 127\\.0\\.0\\.1 $CLAIM task:hello\$" "$WORK/udp-host.out"
    WHY="the client gave \"$(gave udp-host)\""
    check "udp in: a second datagram of the same peer gets its answer from port $CLAIM" \
        grep -q "^udp answer from 127\\.0\\.0\\.1 $CLAIM task:again\$" "$WORK/udp-host.out"
    WHY="the task gave \"$(gave udpin)\""
    check "udp in: the task sees the peer as 10.255.255.1" grep -q '^datagram from 10\.255\.255\.1 hello$' "$WORK/udpin.out"
    WHY="the client gave \"$(gave udp-host)\"; the task gave \"$(gave udpin)\""
    check "udp in: the task's own datagram from the claimed port leaves the host from port $CLAIM, and its answer comes back" \
        grep -q "^udp answer from 127\\.0\\.0\\.1 $CLAIM task:own-port $CLAIM same\$" "$WORK/udp-host.out"
    # The flows of the claimed port live now, and each shares the port with
    # the claimed socket by SO_REUSEPORT.
    check "udp in: a second run that claims UDP port $CLAIM exits 3 and names the port, while the flows of the first live" \
        claims_again udp-again udp
    client udp-share share 0.0.0.0 "$CLAIM"
    echo "# note: a program of the host's user that sets SO_REUSEPORT and binds UDP port $CLAIM: $(gave udp-share)"
    WHY="the facts: $(facts udpin '"ev"')"
    check "udp in: the facts hold an open with \`dir\` in and the allowance" \
        grep -q "\"ev\":\"open\",\"dir\":\"in\",\"proto\":\"udp\",\"addr\":\"127.0.0.1\",\"port\":$CLAIM,\"allowance\":\"in udp $CLAIM from host\"" "$WORK/udpin.facts"
else
    not_ok "udp in: a task with \`in udp $CLAIM from host\` starts" "the task gave \"$(gave udpin)\"; rasta said: $(said udpin)"
fi
ends

if starts udp-stranger "in udp $CLAIM from 192.0.2.0/24" udpin "$CLAIM" "$PORT"; then
    client udp-none udp 127.0.0.1 "$CLAIM" hello
    WHY="the client gave \"$(gave udp-none)\"; the task gave \"$(gave udp-stranger)\"; the facts: $(facts udp-stranger '"ev"')"
    check "udp in: with \`from 192.0.2.0/24\` alone, the datagram does not reach the task, and a fact with \`dir\` in says so" \
        sh -c "grep -q '^udp fails hello' '$WORK/udp-none.out' && ! grep -q '^datagram' '$WORK/udp-stranger.out' && grep -q '\"ev\":\"refuse\",\"dir\":\"in\",\"proto\":\"udp\"' '$WORK/udp-stranger.facts'"
else
    not_ok "udp in: a task with \`in udp $CLAIM from 192.0.2.0/24\` starts" "the task gave \"$(gave udp-stranger)\"; rasta said: $(said udp-stranger)"
fi
ends

# flow_facts NAME EV: how many facts EV of UDP flows the facts of a run hold.
flow_facts() {
    grep -c "\"ev\":\"$2\",\"dir\":\"[a-z]*\",\"proto\":\"udp\"" "$WORK/$1.facts"
}

# flows_counted NAME: the opens and closes of UDP flows of a run: those that
# the facts state, and those that a fact counts as left out.
flows_counted() {
    left=$(sed -n 's/.*"ev":"left-out","dir":"[a-z]*","proto":"udp","count":\([0-9]*\).*/\1/p' "$WORK/$1.facts" |
        awk '{ sum += $1 } END { print sum + 0 }')
    echo $(($(flow_facts "$1" open) + $(flow_facts "$1" close) + left))
}

# --- 7. Load: 500 flows and 200 inbound connections. No flow gets an
# answer, so each ends 30 seconds after its datagram. The facts of flows have
# a rate: 100 at once, then 20 each second, and a fact counts the rest.
if starts load "in tcp $CLAIM from host, out udp to host:$PORT, out tls to public:443" load "$CLAIM" "$PORT"; then
    RUN=$(pid_of_run load)
    MOVER=$(pgrep -P "${RUN:-0}" -f ' mover confine ' | head -n 1)
    at_start=$(sockets_of "$MOVER")
    client load-go tcp 127.0.0.1 "$CLAIM" go
    WHY="the client gave \"$(gave load-go)\"; the echo heard $(heard 'quiet-[0-9]*'); rasta said: $(said load)"
    check "load: the task sends 500 datagrams from 500 sockets, and the echo hears 500" \
        sh -c "grep -q '^tcp answer sent 500\$' '$WORK/load-go.out' && [ \"\$(podman logs '$ECHO' 2>/dev/null | grep -c ' quiet-[0-9]*\$')\" -eq 500 ]"
    opens=$(flow_facts load open)
    WHY="the facts hold $opens opens of flows"
    check "load: the facts hold the opens of 100 flows and more, and not of each of the 500" \
        [ "$opens" -ge 100 -a "$opens" -lt 500 ]
    # Each flow has a socket of the island of its own, which takes the
    # datagrams of its one source: no flow takes the datagram of another.
    ports=$(podman logs "$ECHO" 2>/dev/null | sed -n 's/^datagram at .* from [0-9.]* \([0-9]*\) quiet-[0-9]*$/\1/p' | sort -u | wc -l)
    WHY="the echo saw $ports different source ports"
    check "load: the echo saw 500 different source ports" [ "$ports" -eq 500 ]
    under_load=$(sockets_of "$MOVER")
    client load-many many 127.0.0.1 "$CLAIM" 200
    WHY="the client gave \"$(gave load-many)\"; the facts hold $(grep -c '"ev":"refuse"' "$WORK/load.facts") refusals; rasta said: $(said load)"
    check "load: 200 inbound connections pass beside the 500 flows" \
        grep -q '^many passed 200 of 200$' "$WORK/load-many.out"
    sleep 40
    client load-fetch tcp 127.0.0.1 "$CLAIM" fetch
    WHY="the client gave \"$(gave load-fetch)\"; rasta said: $(said load)"
    check "load: after the load, a fetch of https://example.com/ gives 200" \
        grep -q '^tcp answer fetch status 200 ' "$WORK/load-fetch.out"
    tries=0
    until [ "$(sockets_of "$MOVER")" -eq "$at_start" ] || [ "$tries" -ge 50 ]; do
        tries=$((tries + 1))
        sleep 0.2
    done
    at_end=$(sockets_of "$MOVER")
    if [ -n "$MOVER" ] && [ "$at_start" -gt 0 ] && [ "$at_end" -eq "$at_start" ]; then
        ok "load: the mover holds $at_start socket at the start, $under_load under the flows, and $at_start after them"
    else
        not_ok "load: the mover's count of sockets returns to its start" "pid \"$MOVER\" holds $at_start at the start, $under_load under the flows, and $at_end after them"
    fi
    counted=$(flows_counted load)
    WHY="the facts state or count $counted opens and closes of flows"
    check "load: the facts state or count the open and the close of each of the 500 flows" \
        [ "$counted" -eq 1000 ]
else
    not_ok "load: a task with three allowances starts and listens" "the task gave \"$(gave load)\"; rasta said: $(said load)"
fi
ends

# --- 8. The cost of a connection: 2,000 to a listener of the host, one
# after the other.
island serial "out tcp to host:$PORT" serial "$PORT" 2000
echo "#   $(gave serial)"
WHY="the probe gave \"$(gave serial)\"; rasta said: $(said serial)"
check "cost: 2,000 connections to a listener of the host pass, one after the other, and none takes 100 ms" \
    sh -c "sed -n 's/^serial passed 2000 of 2000 slowest-ms \\([0-9]*\\) .*/\\1/p' '$WORK/serial.out' | { read -r ms && [ \"\$ms\" -lt 100 ]; }"

# --- 9. Two tasks at one time. The second starts first, and waits for a
# file of the host. The first then holds descriptors in flight up to its
# limit. The kernel counts them for the host's user, who owns the processes
# of each run. The second still fetches a page and resolves a name: each
# process of rasta passes its sockets under a limit above the task's.
mkdir "$WORK/word"
OPTIONS="-v $WORK/word:/word:ro"
if starts beside 'out tls to public:443' beside /word/go; then
    OPTIONS=
    BESIDE=$STARTED
    if starts inflight 'out tls to public:443' inflight; then
        echo "#   the first task: $(grep '^inflight' "$WORK/inflight.out")"
        WHY="the first task gave \"$(gave inflight)\""
        check "two tasks: the first holds descriptors in flight until the kernel refuses one more" \
            grep -Eq '^inflight [1-9][0-9]* stopped by ETOOMANYREFS$' "$WORK/inflight.out"
        touch "$WORK/word/go"
        tries=0
        until grep -q '^done' "$WORK/beside.out" 2>/dev/null || [ "$tries" -ge 300 ]; do
            tries=$((tries + 1))
            sleep 0.2
        done
        WHY="the second task gave \"$(gave beside)\"; rasta said: $(said beside)"
        check "two tasks: beside the full first, a second task that runs fetches https://example.com/ and resolves a name" \
            sh -c "grep -q '^fetch status 200 ' '$WORK/beside.out' && grep -q '^lookup answers [1-9]' '$WORK/beside.out'"
        # The limit, which rasta does not repair. The runtime passes a
        # descriptor to a new container under that container's limit of
        # open descriptors. Each task has the limit of the first, which the
        # host's user already holds in flight. The check passes either way.
        island third 'out tls to public:443' fetch
        if grep -q '^fetch status 200 ' "$WORK/third.out"; then
            echo "# note: a third container beside the full first one: it starts, and fetches the page"
        else
            echo "# note: a third container beside the full first one: it does not start, or fetches no page: it gave \"$(gave third)\"; rasta exits $(cat "$WORK/third.status") and said: $(said third)"
        fi
        ok "two tasks: the start of a third container beside the full first one ends, well or with a refusal of the runtime"
    else
        not_ok "two tasks: a task that holds descriptors in flight starts" "the task gave \"$(gave inflight)\"; rasta said: $(said inflight)"
    fi
    ends
    STARTED=$BESIDE
    STARTED_NAME=beside
else
    OPTIONS=
    not_ok "two tasks: a task that waits for a file of the host starts" "the task gave \"$(gave beside)\"; rasta said: $(said beside)"
fi
ends

# --- 10. The end of a run whose first process ignores SIGTERM. The
# signal goes to the process that the caller started. It exits within 5
# seconds, and then nothing of the run is left.
if starts deaf "in tcp $CLAIM from host" deaf "$CLAIM"; then
    started=$(date +%s)
    pkill -TERM -P "$STARTED" 2>/dev/null
    wait "$STARTED" 2>/dev/null
    took=$(($(date +%s) - started))
    WHY="it took $took s; rasta said: $(said deaf)"
    check "end: rasta exits within 5 s of SIGTERM, with a first process that ignores the signal" [ "$took" -le 5 ]
    WHY="podman still holds the container"
    check "end: at the exit of rasta, the container is gone" \
        sh -c "! podman container exists 'rastatry45-deaf-$$'"
    WHY="it holds: $(ls -A "${XDG_RUNTIME_DIR:-/nowhere}/rasta" 2>/dev/null | tr '\n' ' ')"
    check "end: at the exit of rasta, no file is below \$XDG_RUNTIME_DIR/rasta" \
        sh -c "[ -z \"\$(ls -A '${XDG_RUNTIME_DIR:-/nowhere}/rasta' 2>/dev/null)\" ]"
    WHY="ss shows: $(holders "$CLAIM" | tr '\n' ' ')"
    check "end: at the exit of rasta, no socket of the host holds port $CLAIM" \
        sh -c "[ -z \"\$(ss -Hltnu 'sport = :$CLAIM' 2>/dev/null)\" ]"
else
    not_ok "end: a task whose first process ignores SIGTERM starts and listens" "the task gave \"$(gave deaf)\"; rasta said: $(said deaf)"
    ends
fi

left=$(ls -A "${XDG_RUNTIME_DIR:-/nowhere}/rasta" 2>/dev/null | tr '\n' ' ')
if [ -z "$left" ]; then
    ok "end: no run leaves a file below \$XDG_RUNTIME_DIR/rasta"
else
    not_ok "end: no run leaves a file below \$XDG_RUNTIME_DIR/rasta" "it holds: $left"
fi

exit "$FAILED"
