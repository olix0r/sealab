#!/bin/sh
# The host test of what the other scripts leave out: a stranger that floods a
# claimed port, the seccomp profile and the words behind the image, keyctl and
# the protocols of a socket, the size of the facts, the fact of a flow of the
# task beside many flows of peers, the bound of the peers, the peers on the
# host, the end of a run by SIGHUP, SIGQUIT, a second SIGQUIT, a closed
# terminal and the kill of the inner process, and a run under nohup that
# outlives its terminal.
#
#   tests/host/slice7.sh RASTA IMAGE
#
# RASTA is the path of the release binary. IMAGE is an image that podman
# holds, with python3 and its module ctypes. The script runs no other script.
#
# The host holds podman, ip and script (of util-linux). No check reaches the
# outside.
#
# The checks need 102 ports of the host, from 28600 or from the port that
# RASTA_TEST_PORT7 names. The range lies below the local ports that the kernel
# gives out (32768 and up), so that no other program holds one by chance. An echo in a container on the host's network holds
# the first 100 for UDP on 127.0.0.1, and the first for TCP. The tasks claim
# the last one.
#
# What the script cannot check, and why:
# - a datagram from another machine with an address of the host as its source.
#   It needs a second machine on the link. The script shows the other half:
#   the host reaches the task at its own outside addresses.
# - a flow whose far end becomes an address of the host while the flow lives.
#   It needs root of the host to add the address.
# - a captured gate that fills the memory of the opener or passes a closed
#   stream, and the end of a thread at the moment of a new job. `cargo test`
#   holds the three.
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
PORT=${RASTA_TEST_PORT7:-28600}
LAST=$((PORT + 99))
CLAIM=$((PORT + 101))
FILES=${XDG_RUNTIME_DIR:-/nowhere}/rasta
ECHO="rastatry7-host-echo-$$"
FLOOD="rastatry7-host-flood-$$"
RUNS=
cleanup() {
    for pid in $RUNS; do
        kill -TERM "$pid" 2>/dev/null
    done
    podman ps -a --format '{{.Names}}' 2>/dev/null | grep "^rastatry7-.*-$$\$" |
        while read -r name; do podman rm -f "$name" >/dev/null 2>&1; done
    rm -rf "$WORK"
}
trap cleanup EXIT
N=0
FAILED=0

HOST_ADDR=$(ip -4 route get 1.1.1.1 2>/dev/null | sed -n 's/.* src \([0-9.]*\).*/\1/p' | head -n 1)
HOST_ADDR6=$(ip -6 route get 2606:4700::1111 2>/dev/null | sed -n 's/.* src \([0-9a-f:]*\).*/\1/p' | head -n 1)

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

# The echo of the host. It answers each datagram with the port that the
# datagram comes from, a space, and the datagram, and each connection with
# "pong".
podman run -d --rm --network=host --name "$ECHO" "$IMAGE" python3 -c '
import select, socket, sys, threading
first, last = int(sys.argv[1]), int(sys.argv[2])

def pong():
    s = socket.socket()
    s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    s.bind(("127.0.0.1", first))
    s.listen(64)
    print("ready", flush=True)
    while True:
        c, _ = s.accept()
        c.sendall(b"pong")
        c.close()

poll, held = select.epoll(), {}
for port in range(first, last + 1):
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    s.bind(("127.0.0.1", port))
    held[s.fileno()] = s
    poll.register(s, select.EPOLLIN)
threading.Thread(target=pong, daemon=True).start()
while True:
    for fd, _ in poll.poll():
        data, peer = held[fd].recvfrom(65535)
        held[fd].sendto(str(peer[1]).encode() + b" " + data, peer)
' "$PORT" "$LAST" >/dev/null 2>"$WORK/echo.err"
tries=0
until podman logs "$ECHO" 2>/dev/null | grep -q ready || [ "$tries" -ge 50 ]; do
    tries=$((tries + 1))
    sleep 0.2
done
if [ "$tries" -ge 50 ]; then
    not_ok "the echo of the host starts on the ports $PORT to $LAST" "podman said: $(tail -n 3 "$WORK/echo.err" | tr '\n' ' ')"
    exit 1
fi

# The probe of a task. Its first argument names what it does. A word after
# those that it reads changes nothing.
PROBE=$(
    cat <<'PY'
import ctypes, errno, os, select, signal, socket, sys, threading, time
HOST = "host.rasta.internal"
mode, args = sys.argv[1], sys.argv[2:]

def udp(port=0):
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    s.bind(("0.0.0.0", port))
    return s

def attempt(name, call):
    try:
        call()
        print(name, "passes", flush=True)
    except OSError as e:
        print(name, "fails", errno.errorcode.get(e.errno, str(e.errno)), flush=True)

def keyctl():
    # `keyctl(KEYCTL_GET_KEYRING_ID, KEY_SPEC_USER_KEYRING, 0)`.
    number = {"x86_64": 250, "aarch64": 219}[os.uname().machine]
    libc = ctypes.CDLL(None, use_errno=True)
    if libc.syscall(number, 0, -4, 0) < 0:
        raise OSError(ctypes.get_errno(), "keyctl")

if mode == "profile":
    attempt("keyctl", keyctl)
    for family, name in ((socket.AF_INET, "ip4"), (socket.AF_INET6, "ip6")):
        for kind, protocol in ((1, 0), (1, 6), (2, 17), (1, 132), (1, 256), (1, 262)):
            attempt("%s-%d" % (name, protocol), lambda: socket.socket(family, kind, protocol).close())
    attempt("vsock", lambda: socket.socket(40, 1, 0).close())
elif mode == "flows":
    # One socket at the claimed port sends to each port of a range, one flow
    # each, and reads each datagram that comes. It sends again to a port
    # that gives no answer: under a flood a first datagram may be lost.
    s = udp(int(args[0]))
    s.settimeout(0.3)
    to = socket.gethostbyname(HOST)
    answers, strange = set(), 0
    for port in range(int(args[1]), int(args[2]) + 1):
        until = time.monotonic() + 2
        while port not in answers and time.monotonic() < until:
            try:
                s.sendto(b"own", (to, port))
                while port not in answers:
                    data, peer = s.recvfrom(512)
                    if data.endswith(b" own") and peer[0] == to:
                        answers.add(peer[1])
                    else:
                        strange += 1
            except OSError:
                pass
    print("flows answers", len(answers), "strange", strange, flush=True)
elif mode == "many":
    # One datagram from each of many sockets: a flow each.
    to = (socket.gethostbyname(HOST), int(args[0]))
    sent = 0
    for i in range(int(args[1])):
        s = udp()
        try:
            s.sendto(b"x", to)
            sent += 1
        except OSError:
            pass
        s.close()
    print("many sent", sent, flush=True)
    time.sleep(1)
elif mode == "hold":
    # A listener at the claimed port that holds each peer. At the word "go"
    # it connects to the host, and answers with what it read.
    s = socket.socket()
    s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    s.bind(("0.0.0.0", int(args[0])))
    s.listen(1024)
    to = (socket.gethostbyname(HOST), int(args[1]))
    poll, held = select.epoll(), {}
    poll.register(s, select.EPOLLIN)
    print("ready", flush=True)
    while True:
        for fd, _ in poll.poll():
            if fd == s.fileno():
                c, _ = s.accept()
                held[c.fileno()] = c
                poll.register(c, select.EPOLLIN)
                continue
            try:
                word = held[fd].recv(64)
            except OSError:
                word = b""
            if word == b"go":
                try:
                    c = socket.create_connection(to, timeout=10)
                    held[fd].sendall(b"own " + c.recv(64))
                    c.close()
                except OSError as e:
                    held[fd].sendall(b"own fails " + type(e).__name__.encode())
            elif word == b"":
                poll.unregister(fd)
                held.pop(fd).close()
elif mode == "serve":
    # A socket at the claimed port that answers each peer with its word, and
    # a flow of the task's own. At the word "own" it answers with the port
    # that the echo sees of that flow. At the word "new" it starts one more
    # flow, to the port of the echo after that.
    port, echo = int(args[0]), int(args[1])
    to = (socket.gethostbyname(HOST), echo)
    own = udp()
    own.settimeout(5)

    def seen(own=own, to=to):
        try:
            own.sendto(b"own", to)
            return own.recvfrom(512)[0].split()[0]
        except OSError as e:
            return type(e).__name__.encode()

    print("own-port", seen().decode(), flush=True)

    def serve(family, addr):
        s = socket.socket(family, socket.SOCK_DGRAM)
        if family == socket.AF_INET6:
            s.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 1)
        s.bind((addr, port))
        while True:
            word, peer = s.recvfrom(512)
            if not word.startswith(b"quiet"):
                print("datagram from", peer[0], word.decode(), flush=True)
                if word == b"new":
                    new = udp()
                    new.settimeout(3)
                    answer = seen(new, (to[0], echo + 1))
                else:
                    answer = seen() if word == b"own" else b"task:" + word
                s.sendto(answer, peer)

    threading.Thread(target=serve, args=(socket.AF_INET, "0.0.0.0"), daemon=True).start()
    try:
        threading.Thread(target=serve, args=(socket.AF_INET6, "::"), daemon=True).start()
    except OSError:
        pass
    time.sleep(0.3)
    print("ready", flush=True)
    while True:
        time.sleep(60)
elif mode == "deaf":
    # A first process that ignores each signal of an end that it can ignore.
    for number in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP, signal.SIGQUIT):
        signal.signal(number, signal.SIG_IGN)
    print("ready", flush=True)
    while True:
        time.sleep(60)
PY
)

# The client of the host. It runs in a container on the host's network.
CLIENT=$(
    cat <<'PY'
import socket, sys, threading, time
mode, addr, port = sys.argv[1], sys.argv[2], int(sys.argv[3])
family = socket.AF_INET6 if ":" in addr else socket.AF_INET

def udp(source, number=0):
    s = socket.socket(family, socket.SOCK_DGRAM)
    s.bind((source, number))
    s.settimeout(4)
    return s

def ask(s, word):
    try:
        s.sendto(word.encode(), (addr, port))
        return s.recvfrom(512)[0].decode()
    except OSError as e:
        return "fails " + type(e).__name__

if mode == "flood":
    # A stranger: datagrams from 32 sockets, for a time.
    until = time.monotonic() + int(sys.argv[4])
    held = [udp(addr) for _ in range(32)]
    print("ready", flush=True)
    while time.monotonic() < until:
        for s in held:
            try:
                s.sendto(b"evil", (addr, port))
            except OSError:
                pass
elif mode == "udp":
    # Each word from one socket that is bound to the address it sends to.
    s = udp(addr)
    for word in sys.argv[4:]:
        print("udp", ask(s, word), flush=True)
elif mode == "peers":
    # Many peers, one datagram each. Then the word "own" of one more peer.
    held = []
    for i in range(int(sys.argv[4])):
        held.append(udp(addr))
        held[-1].sendto(b"quiet", (addr, port))
        time.sleep(0.003)
    time.sleep(1)
    print("own-port", ask(udp(addr), "own"), flush=True)
elif mode == "crowd":
    # Many peers, one datagram each, and more of them while one more peer
    # sends the word "new": the rate of the facts gets no rest before the
    # task's new flow.
    held, done = [], threading.Event()

    def knock():
        held.append(udp(addr))
        held[-1].sendto(b"quiet", (addr, port))
        time.sleep(0.003)

    def more():
        while not done.is_set() and len(held) < 900:
            knock()

    for i in range(int(sys.argv[4])):
        knock()
    thread = threading.Thread(target=more)
    thread.start()
    print("new-port", ask(udp(addr), "new"), flush=True)
    done.set()
    thread.join()
elif mode == "twins":
    # Two peers of the host with one source port.
    a = udp("127.0.0.1")
    print("first", ask(a, "one"), flush=True)
    b = udp("127.0.0.2", a.getsockname()[1])
    b.settimeout(2)
    print("second", ask(b, "two"), flush=True)
    print("first", ask(a, "three"), flush=True)
elif mode == "idle":
    # Idle connections, and the word "go" on the first.
    held, live = [], 0
    for i in range(int(sys.argv[4])):
        try:
            s = socket.create_connection((addr, port), timeout=10)
        except ConnectionResetError:
            continue
        held.append(s)
        if i == 0:
            time.sleep(0.5)
    time.sleep(2)
    for s in held[1:]:
        s.setblocking(False)
        try:
            s.recv(1)
        except BlockingIOError:
            live += 1
        except OSError:
            pass
    try:
        held[0].settimeout(20)
        held[0].sendall(b"go")
        answer = held[0].recv(64).decode()
    except (IndexError, OSError) as e:
        answer = "fails " + type(e).__name__
    print("idle live", live + 1, "of", sys.argv[4], "task", answer, flush=True)
PY
)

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
    tr '\n' ' ' <"$WORK/$1.out" 2>/dev/null | head -c 600
}

facts() {
    grep "$2" "$WORK/$1.facts" 2>/dev/null | head -c 500 | tr '\n' ' '
}

# launch NAME ALLOWANCES ARGS...: one container in an island, with the probe,
# in the background. STARTED is the number of `rasta` itself. OPTIONS holds
# more options of podman, split at spaces. NOFILE is the hard limit of open
# descriptors of the run, or nothing. LEAD is a program that starts `rasta`,
# or nothing.
OPTIONS=
NOFILE=
LEAD=
launch() {
    name=$1
    set=$2
    shift 2
    touch "$WORK/$name.facts"
    (
        if [ -n "$NOFILE" ]; then
            ulimit -n "$NOFILE" || exit 125
        fi
        # shellcheck disable=SC2086
        exec $LEAD "$RASTA" run --allow "$set" --facts "$WORK/$name.facts" -- \
            podman run --rm $OPTIONS --name "rastatry7-$name-$$" "$IMAGE" \
            python3 -c "$PROBE" "$@"
    ) >"$WORK/$name.out" 2>"$WORK/$name.err" </dev/null &
    STARTED=$!
    STARTED_NAME=$name
    RUNS="$RUNS $STARTED"
}

island() {
    launch "$@"
    wait "$STARTED"
    STATUS=$?
}

ready() {
    tries=0
    until grep -q '^ready' "$WORK/$1.out" 2>/dev/null || [ "$tries" -ge 100 ]; do
        tries=$((tries + 1))
        sleep 0.2
    done
    grep -q '^ready' "$WORK/$1.out" 2>/dev/null
}

# starts NAME ALLOWANCES ARGS...: a task that serves. It waits until the task
# says "ready".
starts() {
    launch "$@"
    ready "$1"
}

ends() {
    kill -TERM "$STARTED" 2>/dev/null
    wait "$STARTED" 2>/dev/null
}

# gone WHAT NAME: the checks after the end of a run.
gone() {
    WHY="podman still holds the container; rasta said: $(said "$2")"
    check "$1: at the exit of rasta, the container is gone" \
        sh -c "! podman container exists 'rastatry7-$2-$$'"
    WHY="it holds: $(ls -A "$FILES" 2>/dev/null | tr '\n' ' ')"
    check "$1: at the exit of rasta, no file is below \$XDG_RUNTIME_DIR/rasta" \
        sh -c "[ -z \"\$(ls -A '$FILES' 2>/dev/null)\" ]"
}

left=$(ls -A "$FILES" 2>/dev/null | tr '\n' ' ')
if [ -n "$left" ]; then
    echo "# note: before the first run, $FILES holds: $left. The checks of its files fail with it"
fi

# --- 1. A stranger floods a claimed port while flows of the task start. The
# host is the stranger: the set admits another prefix alone.
podman run -d --rm --network=host --name "$FLOOD" "$IMAGE" python3 -c "$CLIENT" \
    flood 127.0.0.1 "$CLAIM" 40 >/dev/null 2>"$WORK/flood.err"
tries=0
until podman logs "$FLOOD" 2>/dev/null | grep -q ready || [ "$tries" -ge 50 ]; do
    tries=$((tries + 1))
    sleep 0.2
done
island flood "in udp $CLAIM from 192.0.2.0/24, out udp to host:$PORT-$LAST" flows "$CLAIM" "$PORT" "$LAST"
WHY="the facts: $(facts flood '"dir":"in"')"
check "flood: the stranger's datagrams come to the claimed port, and a fact refuses one" \
    grep -q '"ev":"refuse","dir":"in","proto":"udp".*"why":"no-allowance"' "$WORK/flood.facts"
podman rm -f "$FLOOD" >/dev/null 2>&1
WHY="the probe gave \"$(gave flood)\"; rasta said: $(said flood)"
check "flood: beside the flood, at least 50 of 100 flows of the task start and get their answer" \
    grep -Eq '^flows answers ([5-9][0-9]|100) ' "$WORK/flood.out"
WHY="the probe gave \"$(gave flood)\""
check "flood: the task reads no byte of the stranger" \
    grep -Eq '^flows answers [0-9]+ strange 0$' "$WORK/flood.out"

# --- 2. The profile, and a word behind the image that reads as one.
outcome() {
    sed -n "s/^$2 //p" "$WORK/$1.out" | tr '\n' ' ' | sed 's/ $//'
}
island behind "out tls to public:443" profile --security-opt seccomp=x --security-opt=seccomp=/nowhere
WHY="the probe gave \"$(gave behind)\"; rasta said: $(said behind)"
check "profile: with \`--security-opt seccomp=x\` behind the image, AF_VSOCK still fails with EAFNOSUPPORT, and keyctl with EPERM" \
    [ "$(outcome behind vsock), $(outcome behind keyctl)" = "fails EAFNOSUPPORT, fails EPERM" ]
for family in ip4 ip6; do
    for protocol in 132 256 262; do
        WHY="the probe gave \"$(gave behind)\""
        check "profile: a socket of $family with protocol $protocol fails with EPROTONOSUPPORT" \
            [ "$(outcome behind "$family-$protocol")" = "fails EPROTONOSUPPORT" ]
    done
    WHY="the probe gave \"$(gave behind)\""
    check "profile: sockets of $family with the protocols 0, 6 and 17 open" \
        [ "$(outcome behind "$family-0") $(outcome behind "$family-6") $(outcome behind "$family-17")" = "passes passes passes" ]
done

# A profile of the command among podman's options. It permits keyctl, which
# rasta's profile refuses. The mark is a call that passes, and not an errno:
# crun keeps the filters that it has compiled, and the key of that cache
# leaves out the errno of a rule, so a profile can fail a call with the errno
# of an earlier profile of the same form.
cat >"$WORK/own.json" <<'JSON'
{"defaultAction": "SCMP_ACT_ALLOW", "syscalls": [{"names": ["swapon"], "action": "SCMP_ACT_ERRNO", "errnoRet": 1}]}
JSON
OPTIONS="--security-opt seccomp=$WORK/own.json"
island own "out tls to public:443" profile
OPTIONS=
WHY="keyctl $(outcome own keyctl): it fails under rasta's profile, and passes under that of the command; rasta said: $(said own)"
check "profile: of rasta's profile and one among podman's options, podman takes the one of the command" \
    [ "$(outcome own keyctl)" = "passes" ]
OPTIONS="--security-opt seccomp="
island empty "out tls to public:443" profile
OPTIONS=
WHY="it exits $STATUS; rasta said: $(said empty)"
check "profile: \`--security-opt seccomp=\` with no name is refused with exit 2" [ "$STATUS" -eq 2 ]

# --- 3. The size of the facts: 3,000 flows, of one datagram each. Without a
# rate, their opens alone take more than 500,000 bytes.
island many "out udp to host:$PORT" many "$PORT" 3000
size=$(wc -c <"$WORK/many.facts" | tr -d ' ')
echo "# note: the facts of 3,000 flows take $size bytes"
WHY="the probe gave \"$(gave many)\"; the file has $size bytes; rasta said: $(said many)"
check "facts: 3,000 flows of a task write less than 300,000 bytes" \
    sh -c "grep -q '^many sent [23]' '$WORK/many.out' && [ '$size' -gt 0 ] && [ '$size' -lt 300000 ]"
WHY="the facts: $(facts many 'left-out')"
check "facts: a fact counts the opens and closes of flows that the rate left out" \
    grep -Eq '"ev":"left-out","dir":"out","proto":"udp","count":[1-9]' "$WORK/many.facts"

# The facts of the peers' flows have a rate of their own.
if starts crowd "in udp $CLAIM from host, out udp to host:$PORT-$LAST" serve "$CLAIM" "$PORT"; then
    client crowd-peers crowd 127.0.0.1 "$CLAIM" 300
    WHY="the client gave \"$(gave crowd-peers)\"; rasta said: $(said crowd)"
    check "facts: after 300 flows of peers, a new flow of the task starts and gets its answer" \
        grep -Eq '^new-port [0-9]+$' "$WORK/crowd-peers.out"
    WHY="the facts: $(facts crowd '"dir":"out"')"
    check "facts: after 300 flows of peers, the \`open\` of the task's new flow is in the facts" \
        grep -q "\"ev\":\"open\",\"dir\":\"out\",\"proto\":\"udp\".*\"port\":$((PORT + 1))," "$WORK/crowd.facts"
else
    not_ok "facts: a task with \`in udp $CLAIM from host\` starts" "the task gave \"$(gave crowd)\"; rasta said: $(said crowd)"
fi
ends
WHY="the facts: $(facts crowd 'left-out')"
check "facts: a fact with \`dir\` in counts the opens and closes of peers that the rate left out" \
    grep -Eq '"ev":"left-out","dir":"in","proto":"udp","count":[1-9]' "$WORK/crowd.facts"

# --- 4. The bound of the peers. A hard limit of 1,024 descriptors gives a
# bound of 352 openings, and 176 of them to peers.
NOFILE=1024
if starts idle "in tcp $CLAIM from host, out tcp to host:$PORT" hold "$CLAIM" "$PORT"; then
    client idle-peers idle 127.0.0.1 "$CLAIM" 400
    WHY="the client gave \"$(gave idle-peers)\"; rasta said: $(said idle)"
    check "bound: of 400 idle connections of peers, 176 live" \
        grep -q '^idle live 176 of 400 ' "$WORK/idle-peers.out"
    WHY="the client gave \"$(gave idle-peers)\"; rasta said: $(said idle)"
    check "bound: beside them, the task's own connection to the host opens and reads" \
        grep -q ' task own pong$' "$WORK/idle-peers.out"
    WHY="the facts: $(facts idle '"refuse"')"
    check "bound: the fact of a peer above the bound has \`dir\` in and \`why\` full" \
        grep -q '"ev":"refuse","dir":"in","proto":"tcp".*"why":"full"' "$WORK/idle.facts"
else
    not_ok "bound: a task with a listener starts under a limit of 1,024 descriptors" "the task gave \"$(gave idle)\"; rasta said: $(said idle)"
fi
ends
if starts peers "in udp $CLAIM from host, out udp to host:$PORT" serve "$CLAIM" "$PORT"; then
    client udp-peers peers 127.0.0.1 "$CLAIM" 500
    before=$(sed -n 's/^own-port //p' "$WORK/peers.out" | head -n 1)
    after=$(sed -n 's/^own-port //p' "$WORK/udp-peers.out" | head -n 1)
    WHY="its port of the host is \"$before\" before and \"$after\" after; rasta said: $(said peers)"
    check "bound: after 500 UDP peers, the flow that the task opened before them still lives, at one port of the host" \
        sh -c "[ '$before' -gt 0 ] && [ '$before' = '$after' ]"
else
    not_ok "bound: a task with a UDP socket starts under a limit of 1,024 descriptors" "the task gave \"$(gave peers)\"; rasta said: $(said peers)"
fi
ends
NOFILE=

# --- 5. The peers on the host.
if starts host "in udp $CLAIM from host, out udp to host:$PORT" serve "$CLAIM" "$PORT"; then
    for addr in 127.0.0.1 ::1 $HOST_ADDR $HOST_ADDR6; do
        client "host-$addr" udp "$addr" "$CLAIM" "at-$addr"
        WHY="the client gave \"$(gave "host-$addr")\"; the facts: $(facts host '"refuse"'); rasta said: $(said host)"
        check "peers: with \`from host\`, a datagram of the host to its own address $addr gets its answer" \
            grep -Fxq "udp task:at-$addr" "$WORK/host-$addr.out"
    done
    [ -n "$HOST_ADDR" ] || echo "# note: the host has no route to the outside over IPv4: no outside address is tried"
    [ -n "$HOST_ADDR6" ] || echo "# note: the host has no route to the outside over IPv6: no outside address is tried"
    client twins twins 127.0.0.1 "$CLAIM"
    WHY="the client gave \"$(gave twins)\"; the task gave \"$(gave host)\""
    check "peers: 127.0.0.2 with the source port of a living peer 127.0.0.1 gets no answer, and the first still does" \
        [ "$(gave twins)" = "first task:one second fails TimeoutError first task:three " ]
    WHY="the facts: $(facts host '"refuse"')"
    check "peers: the fact of this refusal has \`why\` peer-taken" \
        grep -q '"dir":"in","proto":"udp","addr":"127.0.0.2".*"why":"peer-taken"' "$WORK/host.facts"
else
    not_ok "peers: a task with \`in udp $CLAIM from host\` starts" "the task gave \"$(gave host)\"; rasta said: $(said host)"
fi
ends

# --- 6. The end of a run. The first process of each task ignores the signals.
# A caller that ignores SIGHUP gives that to rasta, which then runs on.
ignored=$(sed -n 's/^SigIgn:[[:space:]]*//p' /proc/self/status)
case $ignored in
*[13579bdf]) HUP= ;;
*) HUP=1 ;;
esac
[ -n "$HUP" ] || echo "# note: this script ignores SIGHUP, as under nohup: the checks of SIGHUP and of a closed terminal do not run"
for signal in ${HUP:+HUP:129} QUIT:131; do
    word=${signal%:*}
    if starts "end-$word" "in tcp $CLAIM from host" deaf; then
        kill "-$word" "$STARTED"
        wait "$STARTED"
        STATUS=$?
        WHY="it exits $STATUS; rasta said: $(said "end-$word")"
        check "end: SIG$word ends rasta with exit ${signal#*:}" [ "$STATUS" -eq "${signal#*:}" ]
        gone "SIG$word" "end-$word"
    else
        not_ok "end: a task starts for SIG$word" "the task gave \"$(gave "end-$word")\"; rasta said: $(said "end-$word")"
        ends
    fi
done

# A second SIGQUIT to the whole process group, as Ctrl-\ in a terminal sends
# it. `setsid` makes the run a group of its own, whose number is that of
# `rasta`. The first process of the task ignores the signal, so the removal
# of the container takes 2 seconds, and the second signal comes within them.
if command -v setsid >/dev/null 2>&1; then
    LEAD=setsid
    starts quit-twice "in tcp $CLAIM from host" deaf
    started=$?
    LEAD=
    if [ "$started" -eq 0 ]; then
        kill -QUIT "-$STARTED"
        sleep 0.1
        kill -QUIT "-$STARTED" 2>/dev/null
        wait "$STARTED"
        STATUS=$?
        echo "# note: after two SIGQUIT to its group, rasta exits $STATUS and says: $(said quit-twice)"
        gone "a second SIGQUIT" quit-twice
    else
        not_ok "end: a task starts for two SIGQUIT" "the task gave \"$(gave quit-twice)\"; rasta said: $(said quit-twice)"
        ends
    fi
else
    echo "# note: the host has no program \"setsid\": the check of a second SIGQUIT does not run"
fi

# A closed terminal: `script` gives the run a terminal of its own, and its
# kill closes that terminal.
if [ -n "$HUP" ] && command -v script >/dev/null 2>&1; then
    cat >"$WORK/terminal.sh" <<SH
echo \$\$ >"$WORK/terminal.pid"
exec "$RASTA" run -- podman run --rm --name "rastatry7-terminal-$$" "$IMAGE" \
    python3 -c "\$(cat "$WORK/probe.py")" deaf
SH
    printf '%s\n' "$PROBE" >"$WORK/probe.py"
    script -qefc "sh '$WORK/terminal.sh'" "$WORK/terminal.log" >"$WORK/terminal.out" 2>"$WORK/terminal.err" </dev/null &
    terminal=$!
    if ready terminal; then
        rasta=$(cat "$WORK/terminal.pid")
        kill -KILL "$terminal"
        tries=0
        while [ -d "/proc/$rasta" ] && [ "$tries" -lt 50 ]; do
            tries=$((tries + 1))
            sleep 0.2
        done
        WHY="process $rasta still lives after 10 s"
        check "end: rasta exits when its terminal closes" [ ! -d "/proc/$rasta" ]
        gone "closed terminal" terminal
    else
        kill -TERM "$terminal" 2>/dev/null
        not_ok "end: a task starts in a terminal of its own" "it gave \"$(gave terminal)\""
    fi
    wait "$terminal" 2>/dev/null
elif [ -n "$HUP" ]; then
    echo "# note: the host has no program \"script\": the check of a closed terminal does not run"
fi

# The same under `nohup`: the run and its container outlive the terminal. The
# outputs are files, since `nohup` writes to a file of its own otherwise.
if command -v script >/dev/null 2>&1 && command -v nohup >/dev/null 2>&1; then
    printf '%s\n' "$PROBE" >"$WORK/probe.py"
    cat >"$WORK/nohup.sh" <<SH
echo \$\$ >"$WORK/nohup.pid"
exec nohup "$RASTA" run -- podman run --rm --name "rastatry7-nohup-$$" "$IMAGE" \
    python3 -c "\$(cat "$WORK/probe.py")" deaf >"$WORK/nohup.out" 2>"$WORK/nohup.err"
SH
    script -qefc "sh '$WORK/nohup.sh'" "$WORK/nohup.log" >/dev/null 2>&1 </dev/null &
    terminal=$!
    ready nohup
    started=$?
    rasta=$(cat "$WORK/nohup.pid" 2>/dev/null)
    RUNS="$RUNS $rasta"
    if [ "$started" -eq 0 ]; then
        kill -KILL "$terminal"
        wait "$terminal" 2>/dev/null
        # An end at SIGHUP takes 2 seconds for the container, and a moment more.
        sleep 5
        WHY="process $rasta is gone; rasta said: $(said nohup)"
        check "nohup: rasta goes on when its terminal closes" [ -d "/proc/$rasta" ]
        WHY="podman says: $(podman container inspect --format '{{.State.Status}}' "rastatry7-nohup-$$" 2>&1 | tr '\n' ' '); rasta said: $(said nohup)"
        check "nohup: its container still runs" \
            [ "$(podman container inspect --format '{{.State.Running}}' "rastatry7-nohup-$$" 2>/dev/null)" = true ]
        kill -TERM "$rasta" 2>/dev/null
        tries=0
        while [ -d "/proc/$rasta" ] && [ "$tries" -lt 50 ]; do
            tries=$((tries + 1))
            sleep 0.2
        done
        gone "SIGTERM under nohup" nohup
    else
        kill -TERM ${rasta:+"$rasta"} "$terminal" 2>/dev/null
        wait "$terminal" 2>/dev/null
        not_ok "nohup: a task starts under nohup in a terminal of its own" "it gave \"$(gave nohup)\"; rasta said: $(said nohup)"
    fi
else
    echo "# note: the host has no program \"script\" or \"nohup\": the check of a run under nohup does not run"
fi

# The kill of the inner process, whose number stands in a file of the run.
if starts killed "in tcp $CLAIM from host" deaf; then
    inner=$(cat "$FILES/run-$STARTED" 2>/dev/null)
    kill -KILL "${inner:-none}" 2>/dev/null
    WHY="the file run-$STARTED holds \"$inner\""
    check "end: the inner process of the run takes a SIGKILL" [ -n "$inner" ]
    [ -n "$inner" ] || kill -TERM "$STARTED"
    wait "$STARTED"
    STATUS=$?
    WHY="it exits $STATUS"
    check "end: rasta exits with a failure when its inner process is killed" [ "$STATUS" -ne 0 ]
    gone "killed inner process" killed
else
    not_ok "end: a task starts for the kill of the inner process" "the task gave \"$(gave killed)\"; rasta said: $(said killed)"
    ends
fi

exit "$FAILED"
