#!/bin/sh
# Starts one container behind `sealab-tether up`, for the host tests and for the walk.
# It is no tool for a person: it checks no option of the caller. An option of
# podman that gives the container a second network, a capability or another
# namespace takes the walls away, and nothing here says so.
#
#   TETHER=PROGRAM tests/host/run.sh [--allow A]... [--facts FILE] -- podman run ARG...
#
# With TETHER_RUN_HOLDS_NET set, the container holds NET_ADMIN and NET_RAW,
# against the contract: namespaces.sh shows what such a task reaches.
#
# PROGRAM is the path of the built binary. The words before "--" go to
# `sealab-tether up` as they are, and ARG... follows the options that the contract of
# RFC 0002, "What the container must be", asks for.
#
# The exit status is that of podman, with three exceptions. When `sealab-tether up`
# does not start, it is that of `sealab-tether up`. When a process of sealab-tether ends by
# itself, it is 3. At a signal it is 128 and the number of the signal.
#
# The files of a run stand in a directory sealab-tether-run.TAG.* below XDG_RUNTIME_DIR.
# TAG is TETHER_RUN_TAG, or "x". A test names its own, and so finds what its runs
# left beside the runs of another test.
# The script removes the files that it makes, and then the directory. A file
# that `sealab-tether up` leaves there stays, and a line names it.

set -u

fail() {
    echo "run.sh: $1" >&2
    exit "$2"
}

# WORDS counts the words before "--".
WORDS=0
for word; do
    [ "$word" = "--" ] && break
    WORDS=$((WORDS + 1))
done
[ $((WORDS + 3)) -le $# ] ||
    fail "usage: TETHER=PROGRAM $0 [--allow A]... [--facts FILE] -- podman run ARG..." 2
[ -n "${TETHER:-}" ] || fail "TETHER names no program" 2
[ -n "${XDG_RUNTIME_DIR:-}" ] || fail "XDG_RUNTIME_DIR names no directory" 2
ROOT=$(cd "$(dirname "$0")/../.." && pwd)
DIR=$(mktemp -d "$XDG_RUNTIME_DIR/sealab-tether-run.${TETHER_RUN_TAG:-x}.XXXXXX") || exit 3
UP=
UP_STATUS=0
CLIENT=

# runs PID: true while this child of the script runs. A child that has ended
# keeps its number until the shell waits for it, with the state Z.
runs() {
    stat=$(cat "/proc/$1/stat" 2>/dev/null) || return 1
    case ${stat##*") "} in
        Z* | X*) return 1 ;;
    esac
}

# ended PID TENTHS: waits for the end of a child, with a bound.
ended() {
    left=$2
    while runs "$1"; do
        [ "$left" -gt 0 ] || return 1
        left=$((left - 1))
        sleep 0.1
    done
}

# Removes the container by its id, when podman has written one. The client of
# podman is not the container: a container whose client is gone runs on. A
# first process that ignores SIGTERM has 2 seconds.
remove() {
    [ -s "$DIR/cid" ] || return 0
    podman rm --force --ignore --time 2 "$(cat "$DIR/cid")" >/dev/null 2>&1 ||
        echo "run.sh: podman does not remove the container $(cat "$DIR/cid")" >&2
}

# Ends the container, then `sealab-tether up`, and removes the files.
finish() {
    trap '' TERM INT HUP QUIT
    if [ -n "$CLIENT" ]; then
        if runs "$CLIENT"; then
            kill -TERM "$CLIENT" 2>/dev/null
            remove
            ended "$CLIENT" 10 || kill -KILL "$CLIENT" 2>/dev/null
        fi
        wait "$CLIENT" 2>/dev/null
        # The client can write the id at the last moment.
        remove
    fi
    if [ -n "$UP" ]; then
        # `podman unshare` passes no signal on, so the signal goes to
        # `sealab-tether up` itself. Its number is in a file a moment after the start.
        left=50
        until [ -s "$DIR/pid" ] || [ "$left" -eq 0 ] || ! runs "$UP"; do
            left=$((left - 1))
            sleep 0.1
        done
        if runs "$UP"; then
            [ -s "$DIR/pid" ] && kill -TERM "$(cat "$DIR/pid")" 2>/dev/null
            if ! ended "$UP" 100; then
                echo "run.sh: sealab-tether up does not end at SIGTERM" >&2
                [ -s "$DIR/pid" ] && kill -KILL "$(cat "$DIR/pid")" 2>/dev/null
                ended "$UP" 10 || kill -KILL "$UP" 2>/dev/null
            fi
        fi
        wait "$UP" 2>/dev/null
        UP_STATUS=$?
    fi
    rm -f "$DIR/out" "$DIR/pid" "$DIR/cid"
    rmdir "$DIR" 2>/dev/null ||
        echo "run.sh: $DIR still holds: $(ls -A "$DIR" | tr '\n' ' ')" >&2
}

end() {
    finish
    exit "$1"
}
trap 'end 143' TERM
trap 'end 130' INT
trap 'end 129' HUP
trap 'end 131' QUIT

# --- The island. The shell under `podman unshare` writes its number, and
# becomes `sealab-tether up`. Standard input is /dev/null, so no process of sealab-tether
# holds the caller's.
(
    at=0
    total=$#
    while [ "$at" -lt "$total" ]; do
        word=$1
        shift
        [ "$at" -lt "$WORDS" ] && set -- "$@" "$word"
        at=$((at + 1))
    done
    # The words in single quotes are for the shell below.
    # shellcheck disable=SC2016
    exec podman unshare sh -c 'echo "$$" >"$1"; shift; exec "$@"' sh "$DIR/pid" \
        "$TETHER" up --at "$DIR/island" "$@"
) >"$DIR/out" </dev/null &
UP=$!
left=300
until grep -q '^ready$' "$DIR/out" 2>/dev/null; do
    if ! runs "$UP"; then
        finish
        # An end with 0 and no "ready" is a fault too.
        [ "$UP_STATUS" -ne 0 ] || UP_STATUS=3
        exit "$UP_STATUS"
    fi
    if [ "$left" -eq 0 ]; then
        echo "run.sh: sealab-tether up is not ready after 30 seconds" >&2
        end 3
    fi
    left=$((left - 1))
    sleep 0.1
done

# --- The container. Its limit of open descriptors is a quarter of the hard
# limit, and 65,536 at most.
shift $((WORDS + 3))
LIMIT=$(ulimit -Hn)
[ "$LIMIT" != unlimited ] && [ "$LIMIT" -lt 262144 ] || LIMIT=262144
LIMIT=$((LIMIT / 4))
CAPS="--cap-drop=NET_ADMIN,NET_RAW,SYS_ADMIN"
[ -z "${TETHER_RUN_HOLDS_NET:-}" ] || CAPS="--cap-drop=SYS_ADMIN --cap-add=NET_ADMIN,NET_RAW"
# Without a word for it, a shell gives a program in the background no input.
exec 3<&0
# CAPS holds two options, split at the space.
# shellcheck disable=SC2086
podman run \
    --network="ns:$DIR/island" \
    --dns=10.255.255.1 \
    --dns-search=. \
    --hosts-file=none \
    --add-host=host.sealab.internal:10.255.255.1 \
    --userns=host \
    --pid=private \
    --ipc=private \
    --security-opt=no-new-privileges \
    $CAPS \
    --security-opt="seccomp=$ROOT/examples/podman/seccomp.json" \
    --ulimit="nofile=$LIMIT:$LIMIT" \
    --rm \
    --cidfile="$DIR/cid" \
    "$@" <&3 3<&- &
CLIENT=$!
exec 3<&-
while runs "$CLIENT" && runs "$UP"; do
    sleep 0.1
done
if runs "$CLIENT"; then
    # The container has no way out now, and it counts as failed.
    end 3
fi
wait "$CLIENT"
status=$?
finish
# The container can end a moment before `sealab-tether up` reports that one of its
# processes is gone.
[ "$UP_STATUS" -eq 0 ] || status=3
exit "$status"
