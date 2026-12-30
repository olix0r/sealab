#!/bin/sh
# The host test of `sealab-tether up` itself: what it refuses, what it says when it is
# ready, and what each end leaves. RFC 0002, "What `sealab-tether up` does", states
# the contract.
#
#   tests/host/up.sh TETHER IMAGE
#
# TETHER is the path of the built binary. IMAGE is an image that podman holds,
# with python3. The host holds podman, ss and pgrep. No check reaches the
# outside, and none needs it.
#
# The checks need two ports of the host, from 28710 or from the port that
# TETHER_TEST_PORT_UP names. A listener in a container on the host's network
# holds the first for TCP on 127.0.0.1. The tasks claim the second, for TCP
# and for UDP.
#
# The files at PATH stand in a directory sealab-tether-up.* below XDG_RUNTIME_DIR. The
# script starts `sealab-tether up` itself, since the checks need its number. The
# container that outlives its `sealab-tether up` starts without run.sh, which would
# remove it.
#
# The script prints one line "ok N - WHAT" or "not ok N - WHAT" for each check,
# and exits 1 when a check fails. A line "# note" states what the host lacks.

set -u

if [ $# -ne 2 ]; then
    echo "usage: $0 TETHER IMAGE" >&2
    exit 2
fi
export TETHER="$1"
IMAGE=$2
HERE=$(cd "$(dirname "$0")" && pwd)
WORK=$(mktemp -d)
DIR=$(mktemp -d "${XDG_RUNTIME_DIR:?names no directory}/sealab-tether-up.XXXXXX") || exit 1
PORT=${TETHER_TEST_PORT_UP:-28710}
CLAIM=$((PORT + 1))
CLAIMS="in tcp $CLAIM from host; in udp $CLAIM from host"
LISTENER="tethertryup-host-listener-$$"
READER="tethertryup-host-reader-$$"
unset NOTIFY_SOCKET

# is_up PID: true while the process runs TETHER. Each number that this script
# asks about is that of a `sealab-tether up` that it started.
is_up() {
    [ "$(readlink "/proc/${1:-none}/exe" 2>/dev/null)" = "$(readlink -f "$TETHER")" ]
}

cleanup() {
    for file in "$WORK"/*.pid; do
        pid=$(cat "$file" 2>/dev/null)
        is_up "$pid" && kill -TERM "$pid" 2>/dev/null
    done
    podman ps -a --format '{{.Names}}' 2>/dev/null | grep "^tethertryup-.*-$$\$" |
        while read -r name; do podman rm -f "$name" >/dev/null 2>&1; done
    rm -rf "$WORK" "$DIR"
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

# runs PID: true while the process runs. One that has ended keeps its number
# until its parent waits for it, with the state Z.
runs() {
    stat=$(cat "/proc/${1:-none}/stat" 2>/dev/null) || return 1
    case ${stat##*") "} in
        Z* | X*) return 1 ;;
    esac
}

# until_true TENTHS TEST...: waits until the test holds, with a bound.
until_true() {
    left=$1
    shift
    until "$@"; do
        [ "$left" -gt 0 ] || return 1
        left=$((left - 1))
        sleep 0.1
    done
}

ended() {
    ! runs "$1"
}

# up NAME ARGS...: `sealab-tether up` in the background, with the PATH $DIR/NAME, or
# $DIR/AT when AT is set. LEAD is a program that starts it, or nothing. The shell
# under `podman unshare` writes its number, and becomes `sealab-tether up`.
LEAD=
AT=
up() {
    name=$1
    shift
    : >"$WORK/$name.pid"
    # The words in single quotes are for the shell below.
    # shellcheck disable=SC2016
    $LEAD podman unshare sh -c 'echo "$$" >"$1"; shift; exec "$@"' sh "$WORK/$name.pid" \
        "$TETHER" up --at "$DIR/${AT:-$name}" --facts "$WORK/$name.facts" "$@" \
        >"$WORK/$name.out" 2>"$WORK/$name.err" </dev/null &
    STARTED=$!
}

says_ready() {
    grep -q '^ready$' "$WORK/$1.out" 2>/dev/null
}

ready_or_ended() {
    says_ready "$1" || ended "$STARTED"
}

# starts NAME ARGS...: the same, until it is ready. FOUR holds the numbers of
# its processes.
starts() {
    up "$@"
    until_true 200 ready_or_ended "$1"
    PID=$(cat "$WORK/$1.pid")
    FOUR=$(pgrep -P "${PID:-0}" | tr '\n' ' ')
    says_ready "$1"
}

# waits: the exit status of the last `up`, in STATUS.
waits() {
    if ! until_true 150 ended "$STARTED"; then
        echo "# note: sealab-tether up does not end in 15 seconds"
        is_up "${PID:-}" && kill -KILL "$PID"
        kill -KILL "$STARTED" 2>/dev/null
    fi
    wait "$STARTED" 2>/dev/null
    STATUS=$?
}

# full_pipe FILE: makes a FIFO that takes no byte more. This script holds it
# open as descriptor 8, and reads nothing.
full_pipe() {
    mkfifo "$1"
    exec 8<>"$1"
    dd if=/dev/zero of="$1" bs=4096 oflag=nonblock 2>/dev/null
    dd if=/dev/zero of="$1" bs=1 oflag=nonblock 2>/dev/null
}

said() {
    tail -n 3 "$WORK/$1.err" 2>/dev/null | tr '\n' ' '
}

# holders PORT: the sockets of the host that hold the port, TCP and UDP.
holders() {
    ss -Hltnu "sport = :$1" 2>/dev/null
}

# there NAME: what stands at $DIR/NAME, as the host sees it, and as
# podman's mount namespace sees it.
there() {
    ls -ld "$DIR/$1" 2>/dev/null
    podman unshare ls -ld "$DIR/$1" 2>/dev/null
    podman unshare grep -F "$DIR/$1 " /proc/self/mountinfo 2>/dev/null
}

four_ended() {
    for pid in $FOUR; do
        runs "$pid" && return 1
    done
    return 0
}

# nothing WHAT NAME: the checks after an end: no path, no lock, no port, no
# process.
nothing() {
    WHY="there is: $(there "$2" | tr '\n' ' ')"
    check "$1: no PATH is left, on the host and in podman's mount namespace" [ -z "$(there "$2")" ]
    WHY="the file $2.lock is there"
    check "$1: no PATH.lock is left" [ ! -e "$DIR/$2.lock" ]
    WHY="ss shows: $(holders "$CLAIM" | tr '\n' ' ')"
    check "$1: no socket of the host holds port $CLAIM" [ -z "$(holders "$CLAIM")" ]
    WHY="the processes were: $FOUR"
    check "$1: no process of sealab-tether is left" four_ended
}

# join NAME AT ARG...: a container in the task's namespace at $DIR/AT, with
# what the contract asks for. ARG... holds options of podman, the image and its command.
join() {
    name=$1
    at=$2
    shift 2
    podman run --rm --name "tethertryup-$name-$$" \
        --network="ns:$DIR/$at" --dns=10.255.255.1 --userns=host --pid=private \
        --cap-drop=NET_ADMIN,NET_RAW,SYS_ADMIN \
        --security-opt="seccomp=$HERE/../../examples/podman/seccomp.json" \
        --ulimit=nofile=1024:1024 "$@"
}

# --- 1. What `sealab-tether up` refuses.
"$TETHER" up --at "$DIR/plain" >"$WORK/plain.out" 2>"$WORK/plain.err"
STATUS=$?
WHY="it exits $STATUS and says: $(said plain)"
check "start: a plain user gets exit 2 and one line that names podman unshare" \
    sh -c "[ $STATUS -eq 2 ] && [ \"\$(wc -l <'$WORK/plain.err')\" -eq 1 ] && grep -q 'podman unshare' '$WORK/plain.err' && [ ! -e '$DIR/plain' ]"

# In podman's namespace, `unshare -Ur` makes one whose user 0 is user 0 above.
if command -v unshare >/dev/null 2>&1; then
    podman unshare unshare -Ur "$TETHER" up --at "$DIR/nested" >"$WORK/nested.out" 2>"$WORK/nested.err"
    STATUS=$?
    WHY="it exits $STATUS and says: $(said nested)"
    check "start: root whose user 0 is user 0 above gets exit 2 and one line that names podman unshare" \
        sh -c "[ $STATUS -eq 2 ] && [ \"\$(wc -l <'$WORK/nested.err')\" -eq 1 ] && grep -q 'podman unshare' '$WORK/nested.err' && [ ! -e '$DIR/nested' ]"
else
    echo "# note: the host has no program \"unshare\": the check of root above does not run"
fi

echo content >"$DIR/content"
up content
waits
WHY="it exits $STATUS and says: $(said content); the file holds \"$(cat "$DIR/content")\""
check "path: a file with content is refused with exit 3, and is unchanged" \
    sh -c "[ $STATUS -eq 3 ] && [ ! -s '$WORK/content.out' ] && [ \"\$(cat '$DIR/content')\" = content ]"

: >"$WORK/target"
ln -s "$WORK/target" "$DIR/link"
up link
waits
WHY="it exits $STATUS and says: $(said link); there is: $(there link | tr '\n' ' ')"
check "path: a symbolic link to an empty file is refused with exit 3, and is unchanged" \
    sh -c "[ $STATUS -eq 3 ] && [ \"\$(readlink '$DIR/link')\" = '$WORK/target' ] && [ -f '$WORK/target' ]"

# arguments PID: the arguments of a process, with a space between two.
arguments() {
    tr '\0' '\n' <"/proc/$1/cmdline" | grep . | paste -sd ' ' -
}

# --- The command line of `up` and of each of the four processes says what the
# tether serves, for a reader of a process list.
export SEALAB_TETHER_FOR='svc/git git'
if starts named; then
    rows=$(for pid in $FOUR; do arguments "$pid"; done)
    WHY="they are: $(echo "$rows" | tr '\n' ' ')"
    check "named: each of the four processes says what it serves" \
        [ "$(echo "$rows" | grep -cxE 'sealab-tether svc/git git: (resolver|mover|opener|gate)')" -eq 4 ]
    row=$(arguments "$PID")
    WHY="it is: $row"
    check "named: sealab-tether up says what it serves" \
        [ "$row" = 'sealab-tether svc/git git: network:' ]
    names=$(for pid in $PID $FOUR; do
        echo "$(tr '\0' '\n' <"/proc/$pid/cmdline" | head -n 1) $(cat "/proc/$pid/comm")"
    done)
    WHY="they are: $(echo "$names" | tr '\n' ' ')"
    check "named: each process has sealab-tether as its first argument and as its name" \
        [ "$(echo "$names" | grep -cx 'sealab-tether sealab-tether')" -eq 5 ]
    kill -TERM "$PID"
    waits
    nothing "named" named
else
    waits
    not_ok "named: sealab-tether up is ready" "it exits $STATUS and says: $(said named)"
fi
unset SEALAB_TETHER_FOR

# --- 2. The end at each signal. A shell without job control gives a program
# in the background SIGINT and SIGQUIT as ignored, and `sealab-tether up` takes them.
for signal in TERM INT QUIT HUP; do
    # An empty file of the caller's own is no obstacle.
    : >"$DIR/end-$signal"
    if starts "end-$signal" --allow "$CLAIMS"; then
        if [ "$signal" = TERM ]; then
            WHY="it wrote \"$(cat "$WORK/end-TERM.out")\""
            check "ready: standard output holds the line \"ready\" and no other" \
                [ "$(cat "$WORK/end-TERM.out")" = ready ]
            kind=$(podman unshare stat -f -c %T "$DIR/end-TERM" 2>&1)
            WHY="it is of the kind \"$kind\""
            check "ready: PATH is a namespace in podman's mount namespace" [ "$kind" = nsfs ]
            WHY="its processes are: $FOUR"
            check "ready: sealab-tether up has four processes" [ "$(echo "$FOUR" | wc -w)" -eq 4 ]
            # One for TCP and one for UDP, and the same for IPv6.
            WHY="ss shows: $(holders "$CLAIM" | tr '\n' ' ')"
            check "ready: the claimed port is held for TCP and for UDP" \
                [ "$(holders "$CLAIM" | cut -d' ' -f1 | sort -u | wc -l)" -eq 2 ]
        fi
        kill "-$signal" "$PID"
        waits
        WHY="it exits $STATUS and says: $(said "end-$signal")"
        check "SIG$signal: sealab-tether up exits 0" [ "$STATUS" -eq 0 ]
        nothing "SIG$signal" "end-$signal"
    else
        waits
        not_ok "SIG$signal: sealab-tether up is ready" "it exits $STATUS and says: $(said "end-$signal")"
    fi
done

# A signal to the whole process group, as a terminal or a service manager
# sends it. It ends `podman unshare` too, and the status is lost with that. A
# failure would have a line that names a process.
if command -v setsid >/dev/null 2>&1; then
    LEAD=setsid
    starts group --allow "$CLAIMS"
    started=$?
    LEAD=
    if [ "$started" -eq 0 ]; then
        kill -TERM "-$STARTED"
        until_true 100 ended "$PID"
        waits
        WHY="it says: $(said group)"
        check "a signal to the group: it is a good end, and no line names a process" \
            sh -c "! grep -q ' ends' '$WORK/group.err'"
        nothing "a signal to the group" group
    else
        waits
        not_ok "a signal to the group: sealab-tether up is ready" "it exits $STATUS and says: $(said group)"
    fi
else
    echo "# note: the host has no program \"setsid\": the check of a signal to the group does not run"
fi

# --- 3. The end of one process ends `sealab-tether up`.
for who in gate opener mover resolver; do
    if starts "kill-$who" --allow "$CLAIMS"; then
        victim=$(pgrep -P "$PID" -f ": $who\$")
        kill -KILL "${victim:-none}" 2>"$WORK/kill"
        # Without a number the kill fails, and nothing ends by itself.
        [ -n "$victim" ] || kill -TERM "$PID"
        waits
        WHY="the $who had the number \"$victim\"; it exits $STATUS and says: $(said "kill-$who")"
        check "a killed $who: sealab-tether up exits 3, and its line names the $who" \
            sh -c "[ $STATUS -eq 3 ] && grep -q '^sealab-tether: the $who ends' '$WORK/kill-$who.err'"
        nothing "a killed $who" "kill-$who"
    else
        waits
        not_ok "a killed $who: sealab-tether up is ready" "it exits $STATUS and says: $(said "kill-$who")"
    fi
done

# The same with a standard error that takes no byte more and has no reader:
# the pipe of a caller that never reads.
full_pipe "$WORK/full.err"
starts full --allow "$CLAIMS"
started=$?
kill -KILL "$(pgrep -P "${PID:-0}" -f ": mover\$")" 2>/dev/null
until_true 100 ended "$PID"
WHY="ready was $started (0 is yes), and the process $PID runs"
check "a full standard error: sealab-tether up is ready, and ends after its mover" \
    sh -c "[ $started -eq 0 ] && ! kill -0 '$PID' 2>/dev/null"
waits
nothing "a full standard error" full
exec 8<&-
rm -f "$WORK/full.err"

# A standard output that takes no byte more and has no reader. PATH says that
# the start came to the line "ready": it is bound just before.
bound() {
    [ "$(podman unshare stat -f -c %T "$DIR/$1" 2>/dev/null)" = nsfs ] || ended "$STARTED"
}
full_pipe "$WORK/mute.out"
up mute --allow "$CLAIMS"
until_true 200 bound mute
sleep 0.5
PID=$(cat "$WORK/mute.pid")
FOUR=$(pgrep -P "${PID:-0}" | tr '\n' ' ')
WHY="it is gone, and says: $(said mute); its processes were: $FOUR"
check "a full standard output: sealab-tether up holds the two namespaces with four processes" \
    sh -c "kill -0 '$PID' 2>/dev/null && [ $(echo "$FOUR" | wc -w) -eq 4 ]"
kill -TERM "$PID" 2>/dev/null
until_true 50 ended "$PID"
WHY="the process $PID runs 5 seconds after SIGTERM"
check "a full standard output: SIGTERM ends sealab-tether up" ended "$PID"
waits
WHY="it exits $STATUS and says: $(said mute)"
check "a full standard output: sealab-tether up exits 0" [ "$STATUS" -eq 0 ]
nothing "a full standard output" mute
exec 8<&-
rm -f "$WORK/mute.out"

# The same pipe with a reader that comes late.
full_pipe "$WORK/late.out"
up late --allow "$CLAIMS"
until_true 200 bound late
sleep 0.5
PID=$(cat "$WORK/late.pid")
FOUR=$(pgrep -P "${PID:-0}" | tr '\n' ' ')
# This script holds the pipe open, so the reader finds no end of it.
timeout 3 cat "$WORK/late.out" >"$WORK/late.got"
WHY="the reader got \"$(tr -d '\000' <"$WORK/late.got")\", and sealab-tether up says: $(said late)"
check "a full standard output: a reader that comes late gets the line \"ready\", and sealab-tether up lives" \
    sh -c "[ \"\$(tr -d '\\000' <'$WORK/late.got')\" = ready ] && kill -0 '$PID' 2>/dev/null"
kill -TERM "$PID" 2>/dev/null
waits
WHY="it exits $STATUS and says: $(said late)"
check "a full standard output with a late reader: sealab-tether up exits 0" [ "$STATUS" -eq 0 ]
nothing "a full standard output with a late reader" late
exec 8<&-
rm -f "$WORK/late.out"

# --- 4. A start that fails: a claimed port that another `sealab-tether up` holds.
if starts first --allow "$CLAIMS"; then
    first=$STARTED first_pid=$PID first_four=$FOUR
    : >"$DIR/second"
    up second --allow "in tcp $CLAIM from host"
    waits
    WHY="it exits $STATUS and says: $(said second); there is: $(there second | tr '\n' ' ')"
    check "a port in use: the second sealab-tether up exits 3, names the port, is not ready, and leaves the file at its PATH and no lock" \
        sh -c "[ $STATUS -eq 3 ] && grep -q 'port $CLAIM of the host (tcp) is in use' '$WORK/second.err' && [ ! -s '$WORK/second.out' ] && [ -f '$DIR/second' ] && [ ! -e '$DIR/second.lock' ]"
    STARTED=$first PID=$first_pid FOUR=$first_four
    WHY="the first is gone, and said: $(said first)"
    check "a port in use: the first sealab-tether up lives on" runs "$PID"
    kill -TERM "$PID" 2>/dev/null
    waits
else
    waits
    not_ok "a port in use: the first sealab-tether up is ready" "it exits $STATUS and says: $(said first)"
fi

# --- 4b. A signal at 20 moments of a start, from its first moment until a
# little after "ready". The first start gives the length of one.
milliseconds() {
    echo $(($(date +%s%N) / 1000000))
}
has_number() {
    [ -s "$WORK/moment.pid" ] || ended "$STARTED"
}
# number: waits for the number of the last `up moment`, in PID.
number() {
    left=1000
    until has_number || [ "$left" -eq 0 ]; do
        left=$((left - 1))
        sleep 0.01
    done
    PID=$(cat "$WORK/moment.pid")
}
up moment --allow "$CLAIMS"
number
begin=$(milliseconds)
until ready_or_ended moment; do
    sleep 0.01
done
length=$(($(milliseconds) - begin))
if says_ready moment; then
    kill -TERM "$PID"
    waits
    good=0 whole=0 bad=
    for moment in $(seq 0 19); do
        up moment --allow "$CLAIMS"
        number
        wait_ms=$((length * moment / 17))
        sleep "$((wait_ms / 1000)).$(printf %03d $((wait_ms % 1000)))"
        says_ready moment && whole=$((whole + 1))
        kill -TERM "$PID" 2>/dev/null
        # Each child that it has until its end.
        FOUR=
        left=1000
        while runs "$PID" && [ "$left" -gt 0 ]; do
            FOUR="$FOUR $(pgrep -P "$PID" | tr '\n' ' ')"
            left=$((left - 1))
            sleep 0.01
        done
        waits
        found=
        # Before `sealab-tether up` holds the signals back, SIGTERM kills it, and it
        # has touched nothing. Podman gives 255 for that, and a shell 143.
        case $STATUS in
            0 | 143 | 255) ;;
            *) found="exit $STATUS, $(said moment)" ;;
        esac
        [ -z "$(there moment)" ] || found="$found PATH"
        [ ! -e "$DIR/moment.lock" ] || found="$found PATH.lock"
        [ -z "$(holders "$CLAIM")" ] || found="$found a socket at port $CLAIM"
        four_ended || found="$found a process of $FOUR"
        if [ -z "$found" ]; then
            good=$((good + 1))
        else
            bad="$bad; after $wait_ms ms: $found"
        fi
    done
    echo "# note: a start takes $length ms, and $whole of the 20 signals came after \"ready\""
    WHY="$good of 20 are good$bad"
    check "a signal at 20 moments of a start: no process, port, PATH or lock is left" [ "$good" -eq 20 ]
else
    waits
    not_ok "a signal at 20 moments of a start: sealab-tether up is ready" "it exits $STATUS and says: $(said moment)"
fi

# --- 5. NOTIFY_SOCKET: a path, and an abstract name. The reader is a container
# on the host's network. It prints one line for each message.
mkdir "$WORK/notify"
podman run -d --rm --network=host --name "$READER" -v "$WORK/notify:/notify" "$IMAGE" python3 -c '
import select, socket, sys
held = {}
for kind, name in (("path", "/notify/socket"), ("abstract", "\0" + sys.argv[1])):
    s = socket.socket(socket.AF_UNIX, socket.SOCK_DGRAM)
    s.bind(name)
    held[s] = kind
print("bound", flush=True)
while True:
    for s in select.select(list(held), [], [])[0]:
        print(held[s], "got", s.recv(4096), flush=True)
' "tethertryup-$$" >/dev/null 2>"$WORK/reader.err"
heard() {
    podman logs "$READER" 2>/dev/null | grep -Fxq "$1"
}
if until_true 100 heard bound; then
    for kind in path abstract; do
        case $kind in
            path) NOTIFY_SOCKET="$WORK/notify/socket" ;;
            abstract) NOTIFY_SOCKET="@tethertryup-$$" ;;
        esac
        export NOTIFY_SOCKET
        starts "notify-$kind"
        started=$?
        unset NOTIFY_SOCKET
        until_true 20 heard "$kind got b'READY=1'"
        WHY="ready is $started (0 is yes); it says: $(said "notify-$kind"); the reader has: $(podman logs "$READER" 2>&1 | tail -n 3 | tr '\n' ' ')"
        check "notify: READY=1 arrives at a socket with a name of the kind \"$kind\", and \"ready\" on standard output" \
            sh -c "[ $started -eq 0 ] && podman logs '$READER' 2>/dev/null | grep -Fxq \"$kind got b'READY=1'\""
        kill -TERM "$PID" 2>/dev/null
        waits
    done
else
    not_ok "notify: the reader of the messages starts" "podman said: $(tail -n 3 "$WORK/reader.err" | tr '\n' ' ')"
fi
podman rm -f "$READER" >/dev/null 2>&1
export NOTIFY_SOCKET="$WORK/notify/nobody"
starts notify-none --allow "$CLAIMS"
unset NOTIFY_SOCKET
waits
WHY="it exits $STATUS, wrote \"$(cat "$WORK/notify-none.out")\", and says: $(said notify-none)"
check "notify: a message that nobody reads is a failed start: exit 3, and no line \"ready\"" \
    sh -c "[ $STATUS -eq 3 ] && [ ! -s '$WORK/notify-none.out' ] && grep -q NOTIFY_SOCKET '$WORK/notify-none.err'"
nothing "a failed start after the bind" notify-none

# --- 6. The listener of the host. It answers each connection with "pong",
# holds it, and prints one line for it.
podman run -d --rm --network=host --name "$LISTENER" "$IMAGE" python3 -c '
import socket, sys
s = socket.socket()
s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind(("127.0.0.1", int(sys.argv[1])))
s.listen(64)
print("ready", flush=True)
held = []
while True:
    c, _ = s.accept()
    print("accept", flush=True)
    held.append(c)
    try:
        c.sendall(b"pong")
    except OSError:
        pass
' "$PORT" >/dev/null 2>"$WORK/listener.err"
listens() {
    podman logs "$LISTENER" 2>/dev/null | grep -q '^ready$'
}
until_true 100 listens ||
    not_ok "the listener of the host starts on port $PORT" "podman said: $(tail -n 3 "$WORK/listener.err" | tr '\n' ' ')"
accepts() {
    podman logs "$LISTENER" 2>/dev/null | grep -c '^accept'
}

# A container that starts right after "ready" has its network with its first
# call, and tries nothing twice. Five starts give the race five chances.
passed=0
for round in 1 2 3 4 5; do
    if starts "once-$round" --allow "out tcp to host:$PORT"; then
        join "once-$round" "once-$round" "$IMAGE" python3 -c '
import socket, sys
s = socket.socket()
s.settimeout(5)
s.connect(("10.255.255.1", int(sys.argv[1])))
print("first", s.recv(16).decode(), flush=True)
' "$PORT" >"$WORK/once-$round.got" 2>&1
        grep -q '^first pong$' "$WORK/once-$round.got" && passed=$((passed + 1))
        kill -TERM "$PID" 2>/dev/null
    fi
    waits
done
WHY="$passed of 5 pass; the last gave: $(tail -n 2 "$WORK/once-5.got" 2>/dev/null | tr '\n' ' '); sealab-tether said: $(said once-5)"
check "ready: the first connection of a container that starts after \"ready\" passes, in 5 of 5 starts" \
    [ "$passed" -eq 5 ]

# A second `sealab-tether up` at the path of a living one. The container of the first
# connects, waits for a file, and connects again.
mkdir "$WORK/second"
if starts live --allow "out tcp to host:$PORT; $CLAIMS"; then
    first=$STARTED first_pid=$PID first_four=$FOUR
    join live live -v "$WORK/second:/word:ro" "$IMAGE" python3 -c '
import os, socket, sys, time
def fetch(name):
    s = socket.socket()
    s.settimeout(5)
    try:
        s.connect(("10.255.255.1", int(sys.argv[1])))
        print(name, s.recv(16).decode(), flush=True)
    except OSError as e:
        print(name, "fails", type(e).__name__, flush=True)
fetch("before")
until = time.monotonic() + 60
while not os.path.exists("/word/go") and time.monotonic() < until:
    time.sleep(0.05)
fetch("after")
' "$PORT" >"$WORK/live.got" 2>&1 &
    container=$!
    fetched() {
        grep -q '^before' "$WORK/live.got" || ended "$container"
    }
    until_true 300 fetched
    net=$(podman unshare stat -c '%d %i' "$DIR/live" 2>&1)
    # The first set claims nothing, and the second claims the port of the first.
    for round in free claimed; do
        # `waits` kills the process PID at its bound, and the first one stays.
        AT=live PID=
        case $round in
            free) up "live-$round" --allow "out tcp to public:443" ;;
            claimed) up "live-$round" --allow "$CLAIMS" ;;
        esac
        AT=
        waits
        now=$(podman unshare stat -c '%d %i' "$DIR/live" 2>&1)
        WHY="it exits $STATUS and says: $(said "live-$round"); PATH was \"$net\" and is \"$now\""
        check "a living PATH: a second sealab-tether up with a $round port exits 3 with one line, and leaves the PATH and the lock of the first" \
            sh -c "[ $STATUS -eq 3 ] && [ ! -s '$WORK/live-$round.out' ] && [ \"\$(wc -l <'$WORK/live-$round.err')\" -eq 1 ] && grep -q 'another \"sealab-tether up\" holds' '$WORK/live-$round.err' && [ '$now' = '$net' ] && [ -e '$DIR/live.lock' ]"
    done
    touch "$WORK/second/go"
    until_true 300 ended "$container" || podman rm -f "tethertryup-live-$$" >/dev/null 2>&1
    wait "$container" 2>/dev/null
    STARTED=$first PID=$first_pid FOUR=$first_four
    WHY="the container gave: $(tr '\n' ' ' <"$WORK/live.got")"
    check "a living PATH: the container of the first fetches before and after" \
        sh -c "grep -q '^before pong$' '$WORK/live.got' && grep -q '^after pong$' '$WORK/live.got'"
    kill -TERM "$PID" 2>/dev/null
    waits
    nothing "a living PATH, and the end of its sealab-tether up" live
else
    waits
    not_ok "a living PATH: sealab-tether up is ready" "it exits $STATUS and says: $(said live)"
fi

# --- 7. SIGKILL of `sealab-tether up` under a container that lives on. The container
# holds a connection to the host, waits for a file, and then tries each way
# out that the set gave it.
mkdir "$WORK/word"
if starts killed --allow "out tcp to host:$PORT; out tcp to public:1-65535; out udp to public:1-65535; $CLAIMS"; then
    join killed killed -v "$WORK/word:/word:ro" "$IMAGE" python3 -c '
import os, socket, sys, time
port = int(sys.argv[1])

def tcp(name, addr, port):
    s = socket.socket()
    s.settimeout(3)
    try:
        s.connect((addr, port))
        s.sendall(b"x")
        data = s.recv(16)
        print(name, "answers" if data else "closes", flush=True)
    except OSError as e:
        print(name, "fails", type(e).__name__, flush=True)
    return s

def udp(name, addr, port, data):
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    s.settimeout(3)
    try:
        s.sendto(data, (addr, port))
        s.recv(512)
        print(name, "answers", flush=True)
    except OSError as e:
        print(name, "fails", type(e).__name__, flush=True)

held = tcp("before", "10.255.255.1", port)
print("ready", flush=True)
until = time.monotonic() + 60
while not os.path.exists("/word/go") and time.monotonic() < until:
    time.sleep(0.05)
try:
    held.sendall(b"x")
    print("held", "answers" if held.recv(16) else "closes", flush=True)
except OSError as e:
    print("held fails", type(e).__name__, flush=True)
tcp("host", "10.255.255.1", port)
tcp("public", "1.1.1.1", 443)
question = b"\x12\x34\x01\0\0\x01\0\0\0\0\0\0\x07example\x03com\0\0\x01\0\x01"
udp("dns", "10.255.255.1", 53, question)
udp("udp", "1.1.1.1", 53, question)
udp("ntp", "162.159.200.1", 123, b"\x23" + bytes(47))
print("done", flush=True)
' "$PORT" >"$WORK/killed.got" 2>&1 &
    container=$!
    task_ready() {
        grep -q '^ready$' "$WORK/killed.got" || ended "$container"
    }
    until_true 300 task_ready
    before=$(accepts)
    kill -KILL "$PID"
    waits
    until_true 20 four_ended
    WHY="the processes were: $FOUR"
    check "SIGKILL: the four processes end with sealab-tether up" four_ended
    WHY="ss shows: $(holders "$CLAIM" | tr '\n' ' ')"
    check "SIGKILL: no socket of the host holds port $CLAIM" [ -z "$(holders "$CLAIM")" ]
    WHY="the container is gone; it gave: $(tr '\n' ' ' <"$WORK/killed.got")"
    check "SIGKILL: the container lives on" runs "$container"
    touch "$WORK/word/go"
    until_true 600 ended "$container" || podman rm -f "tethertryup-killed-$$" >/dev/null 2>&1
    wait "$container" 2>/dev/null
    WHY="the container gave: $(tr '\n' ' ' <"$WORK/killed.got")"
    check "SIGKILL: the container had a way out before, and each of its six ways fails after" \
        sh -c "grep -q '^before answers' '$WORK/killed.got' && grep -q '^done' '$WORK/killed.got' && [ \"\$(grep -c -E '^(held|host|public|dns|udp|ntp) (fails|closes)' '$WORK/killed.got')\" -eq 6 ]"
    WHY="it saw $before before and $(accepts) after"
    check "SIGKILL: the listener of the host sees no new connection" \
        sh -c "[ $before -ge 1 ] && [ $(accepts) -eq $before ]"
    WHY="there is: $(there killed | tr '\n' ' ')"
    check "SIGKILL: the file PATH stays" [ -e "$DIR/killed" ]
    # The next one takes the same path.
    if starts killed --allow "$CLAIMS"; then
        ok "SIGKILL: a later sealab-tether up with the same PATH is ready"
        kill -TERM "$PID"
        waits
        nothing "after a SIGKILL and a second sealab-tether up" killed
    else
        waits
        not_ok "SIGKILL: a later sealab-tether up with the same PATH is ready" "it exits $STATUS and says: $(said killed)"
    fi
else
    waits
    not_ok "SIGKILL: sealab-tether up is ready" "it exits $STATUS and says: $(said killed)"
fi

WHY="there is: $(cd "$DIR" && echo *.lock)"
check "no sealab-tether up of this script leaves a lock" sh -c "! ls '$DIR' | grep -q '\.lock\$'"

exit "$FAILED"
