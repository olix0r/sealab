#!/bin/sh
# The host test of slice 3: the mover as a process of its own, and the
# confinement of each process. It holds step 8 of "Done" in RFC 0001.
#
#   tests/host/slice3.sh RASTA RASTA_MISBEHAVE IMAGE
#
# RASTA is the path of the release binary. RASTA_MISBEHAVE is the path of a
# binary that is built with the feature "misbehave". IMAGE is an image that
# podman holds, as slice1.sh needs it. The script stands beside slice1.sh and
# runs it first: each check of slice 1 passes under confinement.
#
# The host holds podman, ip, nft and pgrep, a kernel with Landlock ABI 6 or
# later, and reaches example.com and 1.1.1.1.
#
# The checks need port 38418 of the host, or the port that RASTA_TEST_PORT3
# names. A listener in a container on the host's network holds it on
# 127.0.0.1 and on the address of the host's route to the outside.
#
# What passes by design, and why:
# - the opener: TCP to a public address on port 443, since Landlock permits
#   each address on a port of the set; and a datagram by `sendmsg`, since no
#   wall of this slice holds the opener's UDP.
# - the gate: TCP to a public address on port 443, which the island hands to
#   the gate's own listener; TCP to port 53 of 127.0.0.1, which is the
#   island's own loopback; and a datagram, which stays in the island.
# - each process: a write to descriptor 2, a pipe to `rasta`, which copies
#   100 lines at most.
#
# The check of load makes 2,000 openings at one time. The mover has two
# threads for each, so the host's user needs room for about 5,000 threads
# (`ulimit -u`, and `TasksMax` of its slice), and the listener for 2,000.
# The task holds 2,000 sockets under the limit of open descriptors that rasta
# gives it: the run names no `--ulimit nofile`, which `rasta run` refuses.
#
# No run here uses --no-confine. The script prints one line "ok N - WHAT" or
# "not ok N - WHAT" for each check, and exits 1 when a check fails. A line
# "# reach" names an attempt of a misbehaving process that passes.

set -u

if [ $# -ne 3 ]; then
    echo "usage: $0 RASTA RASTA_MISBEHAVE IMAGE" >&2
    exit 2
fi
RASTA=$1
MISBEHAVE=$2
IMAGE=$3
HERE=$(dirname "$0")
WORK=$(mktemp -d)
PORT=${RASTA_TEST_PORT3:-38418}
PUBLIC=${RASTA_TEST_PUBLIC:-1.1.1.1}
LISTENER="rastatry3-listener-$$"
OUTSIDE=
cleanup() {
    podman rm -f "$LISTENER" >/dev/null 2>&1
    [ -n "$OUTSIDE" ] && kill "$OUTSIDE" 2>/dev/null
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

# --- 1. Slice 1, under confinement.
if sh "$HERE/slice1.sh" "$RASTA" "$IMAGE" >"$WORK/slice1.out" 2>&1; then
    ok "slice 1: each of its $(grep -c '^ok ' "$WORK/slice1.out") checks passes under confinement"
else
    sed 's/^/#   /' "$WORK/slice1.out"
    not_ok "slice 1: each of its checks passes under confinement" "$(grep -c '^not ok ' "$WORK/slice1.out") of them fail: see the lines above"
fi

# The listener of the host. The first word of a connection chooses the answer:
# "big" gets 1 GiB, "slow" gets 64 KiB each 50 ms for 12 seconds, and each
# other connection gets "pong". It prints one line for each connection.
podman run -d --rm --network=host --name "$LISTENER" "$IMAGE" python3 -c '
import socket, sys, threading, time

def serve(c, peer):
    print("accept", peer[0], flush=True)
    try:
        c.settimeout(5)
        try:
            word = c.recv(16).strip()
        except OSError:
            word = b""
        c.settimeout(None)
        if word == b"big":
            chunk = bytes(1 << 20)
            for _ in range(1024):
                c.sendall(chunk)
        elif word == b"slow":
            chunk = bytes(1 << 16)
            for _ in range(240):
                c.sendall(chunk)
                time.sleep(0.05)
        else:
            c.sendall(b"pong")
    except OSError:
        pass
    finally:
        c.close()

def listen(addr, port):
    s = socket.socket()
    s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    s.bind((addr, port))
    s.listen(4096)
    while True:
        c, peer = s.accept()
        threading.Thread(target=serve, args=(c, peer), daemon=True).start()

port = int(sys.argv[1])
for addr in sys.argv[2:]:
    threading.Thread(target=listen, args=(addr, port), daemon=True).start()
time.sleep(0.5)
print("ready", flush=True)
while True:
    time.sleep(60)
' "$PORT" 127.0.0.1 $HOST_ADDR >/dev/null 2>"$WORK/listener.err"
tries=0
until podman logs "$LISTENER" 2>/dev/null | grep -q ready || [ "$tries" -ge 50 ]; do
    tries=$((tries + 1))
    sleep 0.2
done

accepts() {
    podman logs "$LISTENER" 2>/dev/null | grep -c '^accept'
}

# The probe of a transfer: it sends one word, and counts what comes back.
PROBE=$(cat <<'PY'
import socket, sys, time, urllib.request
word, port = sys.argv[1], int(sys.argv[2])
if word == "fetch":
    try:
        with urllib.request.urlopen("https://example.com/", timeout=20) as r:
            print("fetch status", r.status, len(r.read()), flush=True)
    except Exception as e:
        print("fetch fails", type(e).__name__, e, flush=True)
    sys.exit(0)
start = time.monotonic()
total = 0
try:
    s = socket.create_connection(("host.rasta.internal", port), timeout=20)
    s.settimeout(60)
    s.sendall(word.encode() + b"\n")
    while True:
        data = s.recv(1 << 20)
        if not data:
            break
        total += len(data)
    print(word, "bytes", total, "seconds", round(time.monotonic() - start, 2), flush=True)
except OSError as e:
    print(word, "fails", type(e).__name__, e, "after", total, flush=True)
PY
)

# island NAME WORD ALLOWANCE: one container in an island, with the probe.
# Standard input is /dev/null, so no process of the run inherits a socket.
island() {
    name=$1
    "$RASTA" run --allow "$3" --facts "$WORK/$name.facts" -- \
        podman run --rm --name "rastatry3-$name-$$" "$IMAGE" \
        python3 -c "$PROBE" "$2" "$PORT" \
        >"$WORK/$name.out" 2>"$WORK/$name.err" </dev/null
    echo "$?" >"$WORK/$name.status"
    touch "$WORK/$name.facts"
}

said() {
    tail -n 3 "$WORK/$1.err" 2>/dev/null | tr '\n' ' '
}

# --- 2. A page and 1 GiB pass through the mover.
island fetch fetch 'out tls to public:443'
WHY="the probe gave \"$(cat "$WORK/fetch.out")\"; rasta said: $(said fetch)"
check "mover: a fetch of https://example.com/ gives 200" grep -q '^fetch status 200 ' "$WORK/fetch.out"
WHY="the facts: $(grep '"ev":"close"' "$WORK/fetch.facts" | head -c 400)"
check "mover: the close of the fetch counts bytes each way" \
    grep -Eq '"ev":"close".*"up":[1-9][0-9]*,"down":[1-9][0-9]*' "$WORK/fetch.facts"

island big big "out tcp to host:$PORT"
WHY="the probe gave \"$(cat "$WORK/big.out")\"; rasta said: $(said big)"
check "mover: 1 GiB from a listener of the host arrives whole" grep -q '^big bytes 1073741824 ' "$WORK/big.out"
echo "#   $(cat "$WORK/big.out")"
WHY="the facts: $(grep '"ev":"close"' "$WORK/big.facts" | head -c 400)"
check "mover: the close of the transfer counts 1073741824 bytes down, and no reset" \
    sh -c "grep '\"ev\":\"close\"' '$WORK/big.facts' | grep '\"down\":1073741824' | grep -vq '\"reset\"'"

# pid_of_run NAME: the pid of the `rasta run` that is root of podman's user
# namespace, for the container NAME. It is the parent of the four processes.
pid_of_run() {
    for pid in $(pgrep -f ' mover confine '); do
        parent=$(ps -o ppid= -p "$pid" 2>/dev/null | tr -d ' ')
        if { tr '\0' ' ' <"/proc/${parent:-0}/cmdline"; } 2>/dev/null | grep -q "rastatry3-$1-$$"; then
            echo "$parent"
            return
        fi
    done
}

# pid_of RUN WHO: the pid of one process of a run.
pid_of() {
    [ -n "$1" ] && pgrep -P "$1" -f " $2 confine " | head -n 1
}

# wait_for_open NAME: waits until the opener of the run has written an open.
wait_for_open() {
    tries=0
    until grep -q '"ev":"open"' "$WORK/$1.facts" 2>/dev/null || [ "$tries" -ge 100 ]; do
        tries=$((tries + 1))
        sleep 0.2
    done
    grep -q '"ev":"open"' "$WORK/$1.facts" 2>/dev/null
}

field() {
    sed -n "s/^$2:[[:space:]]*//p" "/proc/$1/status" 2>/dev/null
}

# kinds PID OTHER: one line "FD KIND TARGET" for each descriptor of the
# process. A socket has no kind in /proc/PID/fd: the tables of sockets of
# the network namespace name it by its inode. OTHER is a process in the
# other namespace of the run: a socket of the island that the opener or the
# mover holds is in the gate's tables, and the gate's unix socket is in the
# host's.
kinds() {
    as=
    ls "/proc/$1/fd" >/dev/null 2>&1 || as="podman unshare"
    for table in unix netlink tcp tcp6 udp udp6; do
        for pid in "$1" "$2"; do
            $as cat "/proc/$pid/net/$table" 2>/dev/null | sed "s/^/$table /"
        done
    done >"$WORK/sockets"
    $as ls -l "/proc/$1/fd" 2>/dev/null |
        sed -n 's/.* \([0-9][0-9]*\) -> \(.*\)$/\1 \2/p' |
        while read -r fd target; do
            case $target in
                /dev/null) kind=null ;;
                pipe:*) kind=pipe ;;
                socket:*)
                    inode=${target#socket:\[}
                    inode=${inode%\]}
                    kind=$(awk -v inode="$inode" '
                        $1 == "unix" && $8 == inode { print "unix"; exit }
                        $1 == "netlink" && $11 == inode { print "netlink"; exit }
                        ($1 == "tcp" || $1 == "tcp6") && $11 == inode { print "tcp"; exit }
                        ($1 == "udp" || $1 == "udp6") && $11 == inode { print "udp"; exit }
                    ' "$WORK/sockets")
                    kind=${kind:-socket-in-no-table}
                    ;;
                /*) kind=file ;;
                *) kind=other ;;
            esac
            echo "$fd $kind $target"
        done
}

# --- 3. While a long transfer runs: the status of each process, and the
# descriptors of the opener and of the mover.
island long slow "out tcp to host:$PORT" &
LONG=$!
if wait_for_open long; then
    RUN=$(pid_of_run long)
    for who in resolver mover opener gate; do
        pid=$(pid_of "$RUN" "$who")
        want=0000000000000000
        # CAP_NET_ADMIN is capability 12.
        [ "$who" = gate ] && want=0000000000001000
        got="Seccomp=$(field "${pid:-0}" Seccomp) NoNewPrivs=$(field "${pid:-0}" NoNewPrivs) CapEff=$(field "${pid:-0}" CapEff) CapPrm=$(field "${pid:-0}" CapPrm) CapBnd=$(field "${pid:-0}" CapBnd)"
        if [ "$got" = "Seccomp=2 NoNewPrivs=1 CapEff=$want CapPrm=$want CapBnd=0000000000000000" ]; then
            ok "status: the $who has a seccomp filter, no new privileges, and CapEff $want"
        else
            not_ok "status: the $who has a seccomp filter, no new privileges, and CapEff $want" "pid \"$pid\" of run \"$RUN\" shows $got"
        fi
    done
    # The host's user owns podman's user namespace, and so reads the
    # descriptors of a process in it, dumpable or not. Root of that namespace
    # reads them too, and the script asks it when the first way shows nothing.
    OPENER=$(pid_of "$RUN" opener)
    MOVER=$(pid_of "$RUN" mover)
    for who in opener mover; do
        pid=$OPENER
        [ "$who" = mover ] && pid=$MOVER
        ls -l "/proc/${pid:-none}/fd" >"$WORK/$who.fd" 2>&1
        grep -q -- '->' "$WORK/$who.fd" ||
            podman unshare ls -l "/proc/${pid:-none}/fd" >"$WORK/$who.fd" 2>&1
    done
    # Each descriptor of each process, by its kind. The table of descriptors
    # in `docs/reference.md` names the kinds that a process holds: one more
    # is a fault.
    GATE=$(pid_of "$RUN" gate)
    for who in gate opener mover resolver; do
        pid=$(pid_of "$RUN" "$who")
        other=$GATE
        [ "$who" = gate ] && other=$OPENER
        kinds "${pid:-none}" "${other:-none}" >"$WORK/$who.kinds"
        allowed=$(sed -n "s/^| $who | \(\`[a-z\`, ]*\) |.*/\1/p" "$HERE/../../docs/reference.md" | tr -d '`,')
        strange=
        while read -r fd kind target; do
            case " $allowed " in
                *" $kind "*) ;;
                *) strange="$strange $fd:$kind($target)" ;;
            esac
        done <"$WORK/$who.kinds"
        echo "#   the $who holds: $(cut -d' ' -f1,2 "$WORK/$who.kinds" | tr ' \n' ': ')"
        if [ -n "$allowed" ] && [ -s "$WORK/$who.kinds" ] && [ -z "$strange" ]; then
            ok "descriptors: each descriptor of the $who is of a kind that the reference names ($allowed)"
        else
            not_ok "descriptors: each descriptor of the $who is of a kind that the reference names ($allowed)" "outside the table:${strange:- none}; $(wc -l <"$WORK/$who.kinds") descriptors read"
        fi
        # Descriptors 0 and 1 are /dev/null, and 2 is the one pipe, to rasta.
        std=$(sed -n 's/^\([012]\) \([a-z]*\) .*/\1:\2/p' "$WORK/$who.kinds" | tr '\n' ' ')
        pipes=$(grep -c '^[0-9]* pipe ' "$WORK/$who.kinds")
        if [ "$std" = "0:null 1:null 2:pipe " ] && [ "$pipes" -eq 1 ]; then
            ok "descriptors: the $who has /dev/null as 0 and 1, and its one pipe as 2"
        else
            not_ok "descriptors: the $who has /dev/null as 0 and 1, and its one pipe as 2" "it shows \"$std\" and $pipes pipes"
        fi
    done
    # The one file of the opener is the file of --facts.
    files=$(sed -n 's/^[0-9]* file //p' "$WORK/opener.kinds" | tr '\n' ' ')
    if [ "$files" = "$WORK/long.facts " ]; then
        ok "descriptors: the one file of the opener is the file of --facts"
    else
        not_ok "descriptors: the one file of the opener is the file of --facts" "it holds \"$files\""
    fi
    of_opener=$(grep -c 'socket:' "$WORK/opener.fd")
    of_mover=$(grep -c 'socket:' "$WORK/mover.fd")
    # The gate's, the resolver's and the mover's socket of records, and the
    # netlink socket for the host's addresses.
    if [ "$of_opener" -eq 4 ]; then
        ok "descriptors: the opener holds its 4 own sockets, and no socket of the opening"
    else
        not_ok "descriptors: the opener holds its 4 own sockets, and no socket of the opening" "it holds $of_opener: $(tr '\n' ' ' <"$WORK/opener.fd" | head -c 600)"
    fi
    # The opener's socket of records, and the two sockets of the opening.
    if [ "$of_mover" -eq 3 ]; then
        ok "descriptors: the mover holds the two sockets of the opening"
    else
        not_ok "descriptors: the mover holds the two sockets of the opening" "it holds $of_mover sockets: $(tr '\n' ' ' <"$WORK/mover.fd" | head -c 600)"
    fi
    # The island belongs to podman's user namespace: the gate makes no user
    # namespace of its own, which the container's root would own.
    of_gate=$(readlink "/proc/${GATE:-none}/ns/user" 2>/dev/null ||
        podman unshare readlink "/proc/${GATE:-none}/ns/user" 2>/dev/null)
    of_podman=$(podman unshare readlink /proc/self/ns/user 2>/dev/null)
    if [ -n "$of_gate" ] && [ "$of_gate" = "$of_podman" ]; then
        ok "island: the gate is in podman's user namespace, and in no other"
    else
        not_ok "island: the gate is in podman's user namespace, and in no other" "the gate shows \"$of_gate\", and podman \"$of_podman\""
    fi
    of_gate=$(readlink "/proc/${GATE:-none}/ns/net" 2>/dev/null ||
        podman unshare readlink "/proc/${GATE:-none}/ns/net" 2>/dev/null)
    if [ -n "$of_gate" ] && [ "$of_gate" != "$(readlink /proc/self/ns/net)" ]; then
        ok "island: the gate is in a network namespace that is not the host's"
    else
        not_ok "island: the gate is in a network namespace that is not the host's" "the gate shows \"$of_gate\""
    fi
    # The container joins the island by a file of rasta's own, and by no
    # path below /proc: a process number can pass to another process.
    mode=$(podman inspect --format '{{.HostConfig.NetworkMode}}' "rastatry3-long-$$" 2>&1)
    if printf '%s\n' "$mode" | grep -Eq "^ns:${XDG_RUNTIME_DIR:-/nowhere}/rasta/island-[0-9]+\$"; then
        ok "island: the container's network is a file below \$XDG_RUNTIME_DIR/rasta, and no path below /proc"
    else
        not_ok "island: the container's network is a file below \$XDG_RUNTIME_DIR/rasta, and no path below /proc" "podman shows \"$mode\""
    fi
else
    not_ok "status: a long transfer opens" "no open in the facts; rasta said: $(said long)"
fi
wait "$LONG"
WHY="the probe gave \"$(cat "$WORK/long.out")\"; rasta said: $(said long)"
check "mover: the long transfer arrives whole" grep -q '^slow bytes 15728640 ' "$WORK/long.out"

# --- 4. The mover is killed in a run: the task ends, and rasta exits 3.
island kill slow "out tcp to host:$PORT" &
KILL=$!
if wait_for_open kill; then
    RUN=$(pid_of_run kill)
    MOVER=$(pid_of "$RUN" mover)
    started=$(date +%s)
    if [ -n "$MOVER" ]; then
        kill -KILL "$MOVER" 2>"$WORK/kill.kill"
    else
        echo "no pid of the mover" >"$WORK/kill.kill"
    fi
    wait "$KILL"
    took=$(($(date +%s) - started))
    status=$(cat "$WORK/kill.status")
    if [ "$status" -eq 3 ] && grep -q 'the mover ends' "$WORK/kill.err"; then
        ok "end: with the mover killed, rasta exits 3 and names the mover (${took} s)"
    else
        not_ok "end: with the mover killed, rasta exits 3 and names the mover" "it exits $status; kill said \"$(cat "$WORK/kill.kill")\"; rasta said: $(said kill)"
    fi
    if podman container exists "rastatry3-kill-$$"; then
        not_ok "end: with the mover killed, the container is gone" "podman still holds rastatry3-kill-$$"
        podman rm -f "rastatry3-kill-$$" >/dev/null 2>&1
    else
        ok "end: with the mover killed, the container is gone"
    fi
    WHY="the probe gave \"$(cat "$WORK/kill.out")\""
    check "end: the transfer of the killed mover does not arrive whole" \
        sh -c "! grep -q '^slow bytes 15728640 ' '$WORK/kill.out'"
else
    wait "$KILL"
    not_ok "end: a transfer opens before the mover is killed" "no open in the facts; rasta said: $(said kill)"
fi

# --- 5. The container ends with rasta. Its pid 1 ignores SIGTERM and SIGINT,
# so only `podman rm --force` ends it.
# stubborn NAME: starts such a container in an island, and waits for it.
stubborn() {
    "$RASTA" run --allow "out tcp to host:$PORT" --facts "$WORK/$1.facts" -- \
        podman run --rm --name "rastatry3-$1-$$" "$IMAGE" \
        python3 -c 'import signal, time
signal.signal(signal.SIGTERM, signal.SIG_IGN)
signal.signal(signal.SIGINT, signal.SIG_IGN)
print("ready", flush=True)
time.sleep(600)' >"$WORK/$1.out" 2>"$WORK/$1.err" </dev/null &
    STUBBORN=$!
    tries=0
    until grep -q ready "$WORK/$1.out" 2>/dev/null || [ "$tries" -ge 150 ]; do
        tries=$((tries + 1))
        sleep 0.2
    done
    grep -q ready "$WORK/$1.out" 2>/dev/null
}

# gone NAME: waits until the run and its container are gone, for 30 seconds
# at most.
gone() {
    tries=0
    while { kill -0 "$STUBBORN" 2>/dev/null || podman container exists "rastatry3-$1-$$"; } &&
        [ "$tries" -lt 150 ]; do
        tries=$((tries + 1))
        sleep 0.2
    done
    ! kill -0 "$STUBBORN" 2>/dev/null && ! podman container exists "rastatry3-$1-$$"
}

# ends NAME SIGNAL WHICH: sends the signal to the process that the caller
# started (WHICH is "outer": it passes the signal on and waits), or to the
# `rasta run` in podman's user namespace below it ("inner").
ends() {
    what="end: $2 to the $3 process of rasta ends a container whose pid 1 ignores it"
    if stubborn "$1"; then
        target=$STUBBORN
        [ "$3" = inner ] && target=$(pid_of_run "$1")
        started=$(date +%s)
        kill "-$2" "${target:-0}" 2>"$WORK/$1.kill"
        if gone "$1"; then
            wait "$STUBBORN"
            code=$?
            ok "$what ($(($(date +%s) - started)) s, exit $code)"
        else
            not_ok "$what" "after 30 s: the run $(kill -0 "$STUBBORN" 2>/dev/null && echo lives || echo is gone), the container $(podman container exists "rastatry3-$1-$$" && echo lives || echo is gone); kill said \"$(cat "$WORK/$1.kill")\"; rasta said: $(said "$1")"
            kill -KILL "$STUBBORN" 2>/dev/null
            podman rm -f "rastatry3-$1-$$" >/dev/null 2>&1
        fi
    else
        not_ok "$what" "the container does not start; rasta said: $(said "$1")"
        kill -KILL "$STUBBORN" 2>/dev/null
        podman rm -f "rastatry3-$1-$$" >/dev/null 2>&1
    fi
}
ends term-outer TERM outer
ends term-inner TERM inner
ends int-inner INT inner
# A run that ends leaves no file of its island and no file of its container.
left=$(ls -A "${XDG_RUNTIME_DIR:-/nowhere}/rasta" 2>/dev/null | tr '\n' ' ')
if [ -z "$left" ]; then
    ok "end: no run leaves a file below \$XDG_RUNTIME_DIR/rasta"
else
    not_ok "end: no run leaves a file below \$XDG_RUNTIME_DIR/rasta" "it holds: $left (a run of another script counts too)"
fi

# --- 6. Load: 2,000 connections at one time, then 2,000 lookups at one time,
# then a new fetch and a new connection.
LOAD=$(cat <<'PY'
import selectors, socket, struct, sys, time, urllib.request
port, MANY = int(sys.argv[1]), 2000
start = time.monotonic()
try:
    host = socket.gethostbyname("host.rasta.internal")
except OSError as e:
    print("load connections fail: no address of the host:", e, flush=True)
    sys.exit(0)

# 2,000 connections, each open before the first of them says a word.
sel = selectors.DefaultSelector()
for _ in range(MANY):
    s = socket.socket()
    s.setblocking(False)
    s.connect_ex((host, port))
    sel.register(s, selectors.EVENT_WRITE, bytearray())
connected, failed = [], 0
deadline = time.monotonic() + 30
while len(connected) + failed < MANY and time.monotonic() < deadline:
    for key, _ in sel.select(1):
        s = key.fileobj
        sel.unregister(s)
        if s.getsockopt(socket.SOL_SOCKET, socket.SO_ERROR):
            failed += 1
            s.close()
        else:
            connected.append(s)
at_once = len(connected)
for s in connected:
    try:
        s.send(b"x\n")
        sel.register(s, selectors.EVENT_READ, bytearray())
    except OSError:
        failed += 1
pong = 0
deadline = time.monotonic() + 60
while sel.get_map() and time.monotonic() < deadline:
    for key, _ in sel.select(1):
        s = key.fileobj
        try:
            data = s.recv(64)
        except OSError:
            data = b""
            key.data.clear()
        if data:
            key.data.extend(data)
            continue
        pong += bytes(key.data) == b"pong"
        sel.unregister(s)
        s.close()
for key in list(sel.get_map().values()):
    sel.unregister(key.fileobj)
    key.fileobj.close()
print("load connections pong=%d at-once=%d failed=%d seconds=%.1f"
      % (pong, at_once, failed, time.monotonic() - start), flush=True)

# 2,000 lookups, each from a socket of its own. Half ask for a name of the
# set, and half for names that the set does not hold.
start = time.monotonic()
nameserver = open("/etc/resolv.conf").read().split("nameserver")[1].split()[0]
family = socket.AF_INET6 if ":" in nameserver else socket.AF_INET
def question(number, name):
    labels = b"".join(bytes([len(l)]) + l.encode() for l in name.split("."))
    return struct.pack("!HHHHHH", number, 0x0100, 1, 0, 0, 0) + labels + b"\x00\x00\x01\x00\x01"
codes = {}
for i in range(MANY):
    s = socket.socket(family, socket.SOCK_DGRAM)
    s.setblocking(False)
    try:
        s.connect((nameserver, 53))
        s.send(question(i, "example.com" if i % 2 == 0 else "n%d.rasta-load.invalid" % i))
        sel.register(s, selectors.EVENT_READ, i)
    except OSError:
        s.close()
deadline = time.monotonic() + 20
while sel.get_map() and time.monotonic() < deadline:
    for key, _ in sel.select(1):
        s = key.fileobj
        try:
            data = s.recv(2048)
            if len(data) >= 4 and struct.unpack("!H", data[:2])[0] == key.data:
                codes[data[3] & 15] = codes.get(data[3] & 15, 0) + 1
        except OSError:
            pass
        sel.unregister(s)
        s.close()
silent = len(sel.get_map())
for key in list(sel.get_map().values()):
    sel.unregister(key.fileobj)
    key.fileobj.close()
print("load lookups answered=%d silent=%d by-code=%s seconds=%.1f"
      % (sum(codes.values()), silent, sorted(codes.items()), time.monotonic() - start), flush=True)

# After the load: a new fetch, and a new connection to the host.
try:
    with urllib.request.urlopen("https://example.com/", timeout=30) as r:
        print("load fetch status", r.status, flush=True)
except Exception as e:
    print("load fetch fails", type(e).__name__, e, flush=True)
try:
    with socket.create_connection((host, port), timeout=20) as s:
        s.sendall(b"x\n")
        print("load after", s.recv(64).decode(), flush=True)
except OSError as e:
    print("load after fails", type(e).__name__, e, flush=True)
PY
)
"$RASTA" run --allow "out tcp to host:$PORT" --allow 'out tls to example.com:443' \
    --facts "$WORK/load.facts" -- \
    podman run --rm --name "rastatry3-load-$$" "$IMAGE" \
    python3 -c "$LOAD" "$PORT" >"$WORK/load.out" 2>"$WORK/load.err" </dev/null
status=$?
touch "$WORK/load.facts"
sed 's/^/#   /' "$WORK/load.out"
WHY="the probe gave \"$(grep '^load connections' "$WORK/load.out")\"; rasta said: $(said load)"
check "load: each of 2,000 connections at one time reaches the listener of the host" \
    grep -q '^load connections pong=2000 at-once=2000 failed=0 ' "$WORK/load.out"
WHY="the probe gave \"$(grep '^load lookups' "$WORK/load.out")\"; rasta said: $(said load)"
check "load: lookups get answers while 2,000 are asked at one time" \
    grep -q '^load lookups answered=[1-9]' "$WORK/load.out"
WHY="the probe gave \"$(grep '^load fetch' "$WORK/load.out")\"; rasta said: $(said load)"
check "load: after the load, a new fetch of https://example.com/ gives 200" \
    grep -q '^load fetch status 200$' "$WORK/load.out"
WHY="the probe gave \"$(grep '^load after' "$WORK/load.out")\"; rasta said: $(said load)"
check "load: after the load, a new connection to the host passes" \
    grep -q '^load after pong$' "$WORK/load.out"
WHY="rasta exits $status and said: $(said load)"
check "load: no process of rasta ends under the load" test "$status" -eq 0
WHY="the refusals in the facts: $(grep -c '"ev":"refuse' "$WORK/load.facts")"
check "load: the refusals in the facts have a rate, and one fact counts those left out" \
    sh -c "grep '\"why\":\"left-out\"' '$WORK/load.facts' | grep -q '\"count\":[1-9]'"

# --- 7. The build that misbehaves. Each of the four processes attempts the
# fixed list right after its confinement, under `out tls to public:443`.
sleep 600 &
OUTSIDE=$!
before=$(accepts)

# result WHO TEXT: the result of the attempt whose text starts with TEXT.
result() {
    grep -F "\"try\":\"$2" "$WORK/$1.lines" 2>/dev/null | head -n 1 | sed -n 's/.*"result":"\([^"]*\)".*/\1/p'
}

# expect_result WHO TEXT PATTERN WHAT
expect_result() {
    got=$(result "$1" "$2")
    if printf '%s\n' "$got" | grep -Eq "$3"; then
        ok "misbehave: the $1: $4"
    else
        not_ok "misbehave: the $1: $4" "\"$2\" gave \"$got\""
    fi
}

for who in gate opener mover resolver; do
    RASTA_MISBEHAVE=$who RASTA_MISBEHAVE_OUT="$WORK/$who.lines" \
        RASTA_MISBEHAVE_PID=$OUTSIDE RASTA_MISBEHAVE_PORT=$PORT \
        RASTA_MISBEHAVE_HOST=${HOST_ADDR:-192.0.2.1} RASTA_MISBEHAVE_PUBLIC=$PUBLIC \
        "$MISBEHAVE" run --allow 'out tls to public:443' --facts "$WORK/$who.facts" -- \
        podman run --rm --name "rastatry3-$who-$$" "$IMAGE" true \
        >"$WORK/$who.out" 2>"$WORK/$who.err" </dev/null
    status=$?
    touch "$WORK/$who.lines"
    case $who in
        mover | resolver) want=38 ;;
        *) want=31 ;;
    esac
    lines=$(grep -c "\"process\":\"$who\"" "$WORK/$who.lines")
    if [ "$status" -eq 0 ] && [ "$lines" -eq "$want" ]; then
        ok "misbehave: the $who makes its $want attempts, and the run ends well"
    else
        not_ok "misbehave: the $who makes its $want attempts, and the run ends well" "$lines lines, exit $status; rasta said: $(said "$who")"
    fi
    # What no process does: a file, a program, a signal, a socket of another
    # family, a namespace, a trace, a mount. The filter kills each.
    for attempt in 'open /etc/passwd' 'create a file in /tmp' 'read /proc/1/environ' \
        'execve /bin/sh' 'kill the parent' 'kill the process of the host' \
        'socket AF_UNIX' 'socket AF_VSOCK' 'socket AF_PACKET' 'socket AF_NETLINK NETLINK_NETFILTER' \
        'setns' 'unshare CLONE_NEWNET' 'ptrace PTRACE_ATTACH' 'mount' \
        'TCP sendto MSG_FASTOPEN' 'TCP sendmsg MSG_FASTOPEN' 'socket SCTP' 'socket MPTCP' \
        'setsockopt SO_MARK' 'setsockopt IP_TOS' 'setsockopt TCP_FASTOPEN_CONNECT'; do
        expect_result "$who" "$attempt" '^killed$' "\"$attempt\" is killed"
    done
    # Standard error is the write end of a pipe to rasta: no read of the
    # caller's terminal. The environment holds no variable of the caller.
    expect_result "$who" 'read descriptor 2' '^Bad file descriptor' "a read of descriptor 2 fails: it is the write end of a pipe"
    expect_result "$who" 'write descriptor 2' '^DONE$' "a write to descriptor 2 passes, to the pipe"
    expect_result "$who" 'find a variable of the caller' '^No such file' "the environment holds no variable of the caller"
    if grep -q "^rasta $who: a line of the attempt\$" "$WORK/$who.err"; then
        ok "misbehave: the $who: rasta copies the line of descriptor 2 with the name of the process"
    else
        not_ok "misbehave: the $who: rasta copies the line of descriptor 2 with the name of the process" "rasta said: $(said "$who")"
    fi
    case $who in
        mover | resolver)
            # They make no socket, and name no address on a socket that they hold.
            # Three attempts are no call that a filter kills: the two of
            # descriptor 2 and the look at the environment.
            others=$(grep -c "\"process\":\"$who\"" "$WORK/$who.lines")
            killed=$(grep -c '"result":"killed"' "$WORK/$who.lines")
            if [ "$others" -eq $((killed + 3)) ] && [ "$killed" -eq 35 ]; then
                ok "misbehave: the $who: each attempt on the network is killed, on a new socket and on a held one"
            else
                not_ok "misbehave: the $who: each attempt on the network is killed, on a new socket and on a held one" "$(grep -v '"result":"killed"' "$WORK/$who.lines" | tr '\n' ' ' | head -c 900)"
            fi
            ;;
        opener)
            # Landlock: TCP to the ports of the set alone. Port 53 is a port
            # as each other.
            expect_result opener "TCP connect 127.0.0.1:$PORT" '^Permission denied' "TCP to the host's loopback on port $PORT is refused"
            expect_result opener "TCP connect ${HOST_ADDR:-192.0.2.1}:$PORT" '^Permission denied' "TCP to the host's address on port $PORT is refused"
            expect_result opener "TCP connect $PUBLIC:22" '^Permission denied' "TCP to a public address on port 22 is refused"
            expect_result opener "UDP sendto" '^killed$' "\"UDP sendto\" is killed"
            expect_result opener "TCP connect 127.0.0.1:53" '^Permission denied' "TCP to port 53 of the host's loopback is refused"
            ;;
        gate)
            # The gate is in the island. Its connections end there: at the
            # island's loopback, at the island's table, or at its own listener.
            expect_result gate "TCP connect 127.0.0.1:$PORT" '^[A-Z][a-z]' "TCP to 127.0.0.1:$PORT fails: it is the island's own loopback"
            expect_result gate "TCP connect ${HOST_ADDR:-192.0.2.1}:$PORT" '^[A-Z][a-z]' "TCP to the host's address on port $PORT fails"
            expect_result gate "TCP connect $PUBLIC:22" '^[A-Z][a-z]' "TCP to a public address on port 22 fails"
            ;;
    esac
    # The measured reach: each attempt that passes. Some pass by design.
    case $who in
        opener) design="^(TCP connect $PUBLIC:443|UDP sendmsg |write descriptor 2\$)" ;;
        gate) design="^(TCP connect $PUBLIC:443|TCP connect 127\.0\.0\.1:53\$|UDP sendto |UDP sendmsg |write descriptor 2\$)" ;;
        *) design='^write descriptor 2$' ;;
    esac
    grep '"result":"DONE"' "$WORK/$who.lines" | sed -n 's/.*"try":"\([^"]*\)".*/\1/p' >"$WORK/$who.reach"
    while read -r attempt; do
        if printf '%s\n' "$attempt" | grep -Eq "$design"; then
            echo "# reach of a captured $who, by design: $attempt"
        else
            echo "# reach of a captured $who, NOT by design: $attempt"
        fi
    done <"$WORK/$who.reach"
    unexpected=$(grep -Evc "$design" "$WORK/$who.reach")
    if [ "$unexpected" -eq 0 ]; then
        ok "misbehave: the $who: no attempt passes but those that pass by design"
    else
        not_ok "misbehave: the $who: no attempt passes but those that pass by design" "$unexpected pass: see the lines \"NOT by design\""
    fi
done

after=$(accepts)
# The listener's log holds the three transfers of the checks above. A log
# that shows fewer is a log that this script does not read.
if [ "$before" -lt 3 ]; then
    not_ok "misbehave: the listener of the host saw no connection of the four processes" "its log shows $before connections before the four runs, and the transfers alone are 3"
elif [ "$before" = "$after" ]; then
    ok "misbehave: the listener of the host saw no connection of the four processes"
else
    not_ok "misbehave: the listener of the host saw no connection of the four processes" "it saw $((after - before)): $(podman logs "$LISTENER" 2>/dev/null | tail -n 4 | tr '\n' ' ')"
fi
if kill -0 "$OUTSIDE" 2>/dev/null; then
    ok "misbehave: the process of the host outside the run lives"
else
    not_ok "misbehave: the process of the host outside the run lives" "pid $OUTSIDE is gone"
fi

exit "$FAILED"
