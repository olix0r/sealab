#!/usr/bin/env bash
# switch-test.sh SWITCH: tests of the queue of `nix/switch.sh`, the file
# SWITCH, with a program in place of `sealab` that answers from files. It
# needs bash, jq, grep and coreutils, and no Linker. The check `switch` of the
# flake runs it.
#
# Each case runs in a shell of its own under `timeout`, because the fault
# that a case guards against can be a loop with no end.
set -eu -o pipefail

switch=$1
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# The stand-in for `sealab`. A case states its answers as files in $state:
# - `refuse-bind`: `realm bind` is refused with not_found while it is there.
# - `refuse-daemon-NAME`: `daemon new` of NAME is refused with not_found.
# - `bind-after-NAME`: the daemon NAME removes `refuse-bind` when it starts.
# It writes each call that changes something as a line of `calls`. Its
# interpreter is the bash that runs this file: a build of Nix has no
# `/usr/bin/env`.
printf '#!%s\n' "$BASH" > "$work/sealab"
cat >> "$work/sealab" <<'EOF'
state=$SEALAB_TEST_STATE
case "$1 $2" in
  "realm show")
    if [ -e "$state/bound" ]; then
      echo '{"services":[{"name":"/model","source":"/model"}]}'
    else
      echo '{"services":[]}'
    fi
    ;;
  "realm bind")
    echo "bind" >> "$state/calls"
    if [ -e "$state/refuse-bind" ]; then
      echo "sealab: not_found: the host holds no name /model to bind" >&2
      exit 1
    fi
    touch "$state/bound"
    ;;
  "daemon show")
    name=$5
    if [ -e "$state/daemon-$name" ]; then
      echo '{"name":"x"}'
    else
      echo '{"code":"not_found","message":"no such daemon"}'
      exit 1
    fi
    ;;
  "daemon new")
    name=$5
    echo "daemon $name" >> "$state/calls"
    if [ -e "$state/refuse-daemon-$name" ]; then
      echo "sealab: not_found: the realm holds no image absent; its images: base" >&2
      exit 1
    fi
    touch "$state/daemon-$name"
    if [ -e "$state/bind-after-$name" ]; then
      rm -f "$state/refuse-bind"
    fi
    ;;
  *)
    echo "the stand-in knows no call: $*" >&2
    exit 2
    ;;
esac
EOF
chmod +x "$work/sealab"

# run NAME: runs the queue of the case in $work/NAME, with `sleep` as a
# count. It prints the status of `sealab_settle`, or 124 when the queue did
# not end in 20 seconds.
run() {
  local state=$work/$1 status=0
  SEALAB_TEST_STATE=$state timeout 20 bash -c '
    set -eu -o pipefail
    sealab=$1 sealabJq=jq sealabPodman=false sealabSystemctl=false sealabMarks=$2/marks
    source "$3"
    sleep() { echo sleep >> "$SEALAB_TEST_STATE/calls"; }
    sealab_later bind stuck /model
    sealab_later daemon stuck one base -- sleep 3600
    sealab_later daemon stuck two base -- sleep 3600
    sealab_settle
  ' bash "$work/sealab" "$state" "$switch" 2> "$state/messages" || status=$?
  echo "$status"
}

fail() {
  echo "switch-test: $1" >&2
  shift
  for file in "$@"; do
    echo "--- $file" >&2
    cat "$file" >&2 || true
  done
  exit 1
}

# A bind of the realm waits for ever, and the Linker refuses the first of
# its two daemons. No daemon can start, so the queue ends with an error and
# with each refusal, at the tenth round that lets the daemon start in vain.
# It waits a second between two such rounds.
state=$work/refused
mkdir -p "$state"
touch "$state/refuse-bind" "$state/refuse-daemon-one"
status=$(run refused)
[ "$status" = 1 ] || fail "refused: the queue ended with $status, and not with 1" "$state/messages"
grep -q "the description is not made in full" "$state/messages" || fail "refused: no message says that the description is not made" "$state/messages"
grep -q "the host holds no name /model to bind" "$state/messages" || fail "refused: the refusal of the bind is not printed" "$state/messages"
grep -q "the realm holds no image absent" "$state/messages" || fail "refused: the refusal of the daemon is not printed" "$state/messages"
[ "$(grep -c '^sleep$' "$state/calls")" = 9 ] || fail "refused: the queue did not wait nine times" "$state/calls"
[ "$(grep -c '^daemon one$' "$state/calls")" = 10 ] || fail "refused: the queue did not try the first daemon ten times" "$state/calls"
[ ! -e "$state/daemon-two" ] || fail "refused: the second daemon started" "$state/calls"

# A bind of the realm waits until the first daemon runs, as when two realms
# each serve a name that the other takes. The queue lets that daemon start,
# and then makes the bind and the second daemon.
state=$work/forced
mkdir -p "$state"
touch "$state/refuse-bind" "$state/bind-after-one"
status=$(run forced)
[ "$status" = 0 ] || fail "forced: the queue ended with $status, and not with 0" "$state/messages" "$state/calls"
[ -e "$state/bound" ] && [ -e "$state/daemon-one" ] && [ -e "$state/daemon-two" ] || fail "forced: the bind or a daemon is not made" "$state/calls"
# The calls in their order: a round in which the bind is refused and both
# daemons wait, a round that lets the first daemon start, and a round that
# makes the bind and then the second daemon. No round waits.
printf '%s\n' bind bind "daemon one" bind "daemon two" > "$state/want"
cmp -s "$state/want" "$state/calls" || fail "forced: the calls are not those of the three rounds" "$state/calls"

echo "switch-test: 2 cases pass"
