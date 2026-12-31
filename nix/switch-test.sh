#!/usr/bin/env bash
# switch-test.sh SWITCH: tests of the queue of `nix/switch.sh`, the file
# SWITCH, and of its tethers, with a program in place of `sealab` that answers from files. It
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
      echo '{"services":[{"name":"/s","source":"/s"}]}'
    else
      echo '{"services":[]}'
    fi
    ;;
  "realm bind")
    echo "bind" >> "$state/calls"
    if [ -e "$state/refuse-bind" ]; then
      echo "sealab: not_found: the host holds no name /s to bind" >&2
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
      echo "sealab: not_found: the realm holds no image absent-$name; its images: base" >&2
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

# run NAME CALL...: runs the queue of each CALL, the arguments of one
# `sealab_later`, for the case in $work/NAME, with `sleep` as a count. It
# prints the status of `sealab_settle`, or 124 when the queue did not end in
# 20 seconds.
run() {
  local state=$work/$1 status=0
  shift
  SEALAB_TEST_STATE=$state timeout 20 bash -c '
    set -eu -o pipefail
    sealab=$1 sealabJq=jq sealabPodman=false sealabSystemctl=false sealabMarks=$2/marks
    source "$3"
    sleep() { echo sleep >> "$SEALAB_TEST_STATE/calls"; }
    for call in "${@:4}"; do
      eval "sealab_later $call"
    done
    sealab_settle
  ' bash "$work/sealab" "$state" "$switch" "$@" 2> "$state/messages" || status=$?
  echo "$status"
}

# The calls of the queues: the bind of the realm `stuck`, and its daemons.
bind="bind stuck /s"
one="daemon stuck one base -- sleep 3600"
two="daemon stuck two base -- sleep 3600"

fail() {
  echo "switch-test: $1" >&2
  shift
  for file in "$@"; do
    echo "--- $file" >&2
    cat "$file" >&2 || true
  done
  exit 1
}

# A bind of the realm waits for ever, and the Linker refuses each of its two
# daemons. No daemon can start, so the queue ends with an error and with each
# refusal, at the tenth round that lets a daemon start in vain. The two
# daemons take turns, five each. It waits a second between two such rounds.
state=$work/refused
mkdir -p "$state"
touch "$state/refuse-bind" "$state/refuse-daemon-one" "$state/refuse-daemon-two"
status=$(run refused "$bind" "$one" "$two")
[ "$status" = 1 ] || fail "refused: the queue ended with $status, and not with 1" "$state/messages"
grep -q "the description is not made in full" "$state/messages" || fail "refused: no message says that the description is not made" "$state/messages"
grep -q "the host holds no name /s to bind" "$state/messages" || fail "refused: the refusal of the bind is not printed" "$state/messages"
grep -q "the realm holds no image absent-one" "$state/messages" || fail "refused: the refusal of the first daemon is not printed" "$state/messages"
grep -q "the realm holds no image absent-two" "$state/messages" || fail "refused: the refusal of the second daemon is not printed" "$state/messages"
[ "$(grep -c '^sleep$' "$state/calls")" = 9 ] || fail "refused: the queue did not wait nine times" "$state/calls"
[ "$(grep -c '^daemon one$' "$state/calls")" = 5 ] || fail "refused: the queue did not try the first daemon five times" "$state/calls"
[ "$(grep -c '^daemon two$' "$state/calls")" = 5 ] || fail "refused: the queue did not try the second daemon five times" "$state/calls"

# A bind of the realm waits until the first daemon runs, as when two realms
# each serve a name that the other takes. The queue lets that daemon start,
# and then makes the bind and the second daemon.
state=$work/forced
mkdir -p "$state"
touch "$state/refuse-bind" "$state/bind-after-one"
status=$(run forced "$bind" "$one" "$two")
[ "$status" = 0 ] || fail "forced: the queue ended with $status, and not with 0" "$state/messages" "$state/calls"
[ -e "$state/bound" ] && [ -e "$state/daemon-one" ] && [ -e "$state/daemon-two" ] || fail "forced: the bind or a daemon is not made" "$state/calls"
# The calls in their order: a round in which the bind is refused and both
# daemons wait, a round that lets the first daemon start, and a round that
# makes the bind and then the second daemon. No round waits.
printf '%s\n' bind bind "daemon one" bind "daemon two" > "$state/want"
cmp -s "$state/want" "$state/calls" || fail "forced: the calls are not those of the three rounds" "$state/calls"
grep -q "the daemon one of the realm stuck starts before .*: bind\." "$state/messages" || fail "forced: no notice names the daemon and the call that waits" "$state/messages"

# A daemon `zero` of a realm that waits for nothing stands before the daemon
# that frees the bind, and the Linker refuses it for ever. It takes no turn
# from the daemon that waits.
state=$work/free
mkdir -p "$state"
touch "$state/refuse-bind" "$state/refuse-daemon-zero" "$state/bind-after-two"
status=$(run free "$bind" "daemon free zero base -- sleep 3600" "$two")
[ "$status" = 1 ] || fail "free: the queue ended with $status, and not with 1" "$state/messages" "$state/calls"
[ -e "$state/bound" ] && [ -e "$state/daemon-two" ] || fail "free: the bind or the second daemon is not made" "$state/calls"
[ ! -e "$state/daemon-zero" ] || fail "free: the refused daemon started" "$state/calls"
grep -q "the realm holds no image absent-zero" "$state/messages" || fail "free: the refusal of the daemon is not printed" "$state/messages"
! grep -q "the daemon zero of" "$state/messages" || fail "free: a notice names a daemon that waits for nothing" "$state/messages"
# A round in which `two` waits, a round that lets it start, a round that
# makes the bind, and ten rounds that try `zero` alone.
{
  printf '%s\n' bind "daemon zero" bind "daemon zero" "daemon two" bind "daemon zero"
  for _ in 1 2 3 4 5 6 7 8 9; do printf '%s\n' "daemon zero" sleep; done
  echo "daemon zero"
} > "$state/want"
cmp -s "$state/want" "$state/calls" || fail "free: the calls are not those of the thirteen rounds" "$state/calls"

# The first waiting daemon is one that the Linker refuses for ever, and the
# second frees the bind. The second gets the next turn.
state=$work/turn
mkdir -p "$state"
touch "$state/refuse-bind" "$state/refuse-daemon-one" "$state/bind-after-two"
status=$(run turn "$bind" "$one" "$two")
[ "$status" = 1 ] || fail "turn: the queue ended with $status, and not with 1" "$state/messages" "$state/calls"
[ -e "$state/bound" ] && [ -e "$state/daemon-two" ] || fail "turn: the bind or the second daemon is not made" "$state/calls"
[ ! -e "$state/daemon-one" ] || fail "turn: the refused daemon started" "$state/calls"
grep -q "the realm holds no image absent-one" "$state/messages" || fail "turn: the refusal of the daemon is not printed" "$state/messages"
# A round in which both daemons wait, a turn of `one`, a round in which both
# wait, a turn of `two`, a round that makes the bind and tries `one`, and ten
# rounds that try `one` alone.
{
  printf '%s\n' bind bind "daemon one" sleep bind bind "daemon two" bind "daemon one"
  for _ in 1 2 3 4 5 6 7 8 9; do printf '%s\n' "daemon one" sleep; done
  echo "daemon one"
} > "$state/want"
cmp -s "$state/want" "$state/calls" || fail "turn: the calls are not those of the fifteen rounds" "$state/calls"

# A bind and a service of the realm wait until the second daemon runs. The
# daemon waits for both, and one turn lets it start.
state=$work/both
mkdir -p "$state"
touch "$state/refuse-bind" "$state/bind-after-two"
status=$(run both "$bind" "service /api two/api stuck" "$two")
[ "$status" = 0 ] || fail "both: the queue ended with $status, and not with 0" "$state/messages" "$state/calls"
[ -e "$state/daemon-two" ] || fail "both: the daemon did not start" "$state/calls"
# A round in which the bind and the service are refused and the daemon waits,
# a round that lets the daemon start, and a round that makes the bind and the
# service. The stand-in writes each of the two as `bind`.
printf '%s\n' bind bind bind bind "daemon two" bind bind > "$state/want"
cmp -s "$state/want" "$state/calls" || fail "both: the calls are not those of the three rounds" "$state/calls"
grep -q "the daemon two of the realm stuck starts before .*[:,] bind[,.]" "$state/messages" || fail "both: the notice does not name the bind" "$state/messages"
grep -q "the daemon two of the realm stuck starts before .*[:,] service /api[,.]" "$state/messages" || fail "both: the notice does not name the service" "$state/messages"

# tethers NAME CALL: runs CALL, a function of SWITCH with its arguments, with a
# stand-in for `sealab` that holds the root and the realm `svc` as the case
# states them in `root.json` and `svc.json`. It writes each bind as a line of
# `calls`. While `refusals` holds a line, a bind takes one and is refused
# with it. It prints the status of the call.
printf '#!%s\n' "$BASH" > "$work/sealab-tethers"
cat >> "$work/sealab-tethers" <<'EOF'
state=$SEALAB_TEST_STATE
case "$1 $2 ${3:-}" in
  "realm show svc") cat "$state/svc.json" ;;
  "daemon show "*) cat "$state/daemon.json" ;;
  "version --json ") cat "$state/version.json" ;;
  "service call /sys/version/Get")
    if [ ! -e "$state/linker.json" ]; then
      echo '{"code":"not_found","message":"no such service"}'
      exit 1
    fi
    cat "$state/linker.json"
    ;;
  "realm show "*) cat "$state/root.json" ;;
  "realm new "*)
    # With `--json` a refusal is on standard output.
    cat "$state/new.json"
    exit 1
    ;;
  "realm bind "*)
    shift 2
    echo "$*" >> "$state/calls"
    if [ -s "$state/refusals" ]; then
      head -n 1 "$state/refusals" >&2
      sed -i 1d "$state/refusals"
      exit 1
    fi
    ;;
  *)
    echo "the stand-in knows no call: $*" >&2
    exit 2
    ;;
esac
EOF
chmod +x "$work/sealab-tethers"
tethers() {
  local state=$work/$1 status=0
  SEALAB_TEST_STATE=$state timeout 20 bash -c '
    set -eu -o pipefail
    sealab=$1 sealabJq=jq sealabPodman=false sealabSystemctl=false sealabMarks=$2/marks
    source "$3"
    sleep() { echo sleep >> "$SEALAB_TEST_STATE/calls"; }
    sealab_note realm-svc r1
    eval "sealab_$4"
  ' bash "$work/sealab-tethers" "$state" "$switch" "$2" 2> "$state/messages" || status=$?
  echo "$status"
}
rules="out tls to a.example:443; out tls to b.example:443"

# case_of NAME ROOT SVC: the directory of a case, with no call yet.
case_of() {
  state=$work/$1
  mkdir -p "$state/marks"
  printf %s "$2" > "$state/root.json"
  printf %s "$3" > "$state/svc.json"
  : > "$state/calls"
}

# The root lacks the tether, and gets it whole. The Runner does not answer at
# the first call.
case_of tether-new '{"tethers":[{"name":"/net/other","text":"out tls to c.example:443"}]}' '{}'
echo "sealab: unavailable: the Runner does not answer" > "$state/refusals"
[ "$(tethers tether-new "tether /net/git '$rules'")" = 0 ] || fail "tether-new: the call failed" "$state/messages"
printf '%s\n' "--tether=/net/git=$rules" sleep "--tether=/net/git=$rules" > "$state/want"
cmp -s "$state/want" "$state/calls" || fail "tether-new: the calls are others" "$state/calls"

# A Runner that never answers ends the call at the tenth try.
case_of tether-silent '{}' '{}'
for _ in 1 2 3 4 5 6 7 8 9 10 11 12; do echo "sealab: unavailable: the Runner does not answer"; done > "$state/refusals"
[ "$(tethers tether-silent "tether /net/git '$rules'")" = 1 ] || fail "tether-silent: the call did not fail" "$state/messages"
[ "$(grep -c '^--tether=' "$state/calls")" = 10 ] || fail "tether-silent: the call was not made ten times" "$state/calls"

# Rules that sealab-tether refuses end the call at once, with the refusal.
case_of tether-refused '{}' '{}'
echo "sealab: invalid_argument: sealab-tether refuses it" > "$state/refusals"
[ "$(tethers tether-refused "tether /net/git '$rules'")" = 1 ] || fail "tether-refused: the call did not fail" "$state/messages"
grep -q "sealab-tether refuses it" "$state/messages" || fail "tether-refused: the refusal is not printed" "$state/messages"
[ "$(wc -l < "$state/calls")" = 1 ] || fail "tether-refused: the call was made again" "$state/calls"

# The root holds the tether: with these rules in silence, and with others with
# a line. It stays in both.
case_of tether-held "{\"tethers\":[{\"name\":\"/net/git\",\"text\":\"$rules\"}]}" '{}'
[ "$(tethers tether-held "tether /net/git '$rules'")" = 0 ] || fail "tether-held: the call failed" "$state/messages"
[ ! -s "$state/calls" ] && [ ! -s "$state/messages" ] || fail "tether-held: a call or a message" "$state/calls" "$state/messages"
[ "$(tethers tether-held "tether /net/git 'out tls to c.example:443'")" = 0 ] || fail "tether-held: the call with other rules failed" "$state/messages"
[ ! -s "$state/calls" ] || fail "tether-held: the root got other rules" "$state/calls"
grep -q "the root holds the tether /net/git .* it stays" "$state/messages" || fail "tether-held: no message names the difference" "$state/messages"

# A realm that is there gets each stated tether that it lacks. It holds one
# itself, and it holds one below the path of another.
case_of tether-realm '{}' '{"id":"r1","tethers":[{"name":"/net/git","text":"x"},{"name":"/some/deep","text":"x"},{"name":"/held","text":"x"}]}'
[ "$(tethers tether-realm "realm svc --tether=/net/git --tether=/some --tether=/som --tether=/held=/net/held --tether=/api=/net/api")" = 0 ] || fail "tether-realm: the call failed" "$state/messages"
printf '%s\n' "--tether=/som svc" "--tether=/api=/net/api svc" > "$state/want"
cmp -s "$state/want" "$state/calls" || fail "tether-realm: the realm got others" "$state/calls"

# A refusal of a bind of the realm ends the call.
case_of tether-realm-refused '{}' '{"id":"r1"}'
echo "sealab: not_found: the root holds no tether /net/git" > "$state/refusals"
[ "$(tethers tether-realm-refused "realm svc --tether=/net/git")" = 1 ] || fail "tether-realm-refused: the call did not fail" "$state/messages"

# A daemon that is there keeps its network. A line names it when the
# description states another, and an argument of the program is no flag.
case_of daemon-network '{}' '{}'
echo '{"name":"one","network":"inet"}' > "$state/daemon.json"
[ "$(tethers daemon-network "daemon svc one --serve=one base -- --network=inet")" = 0 ] || fail "daemon-network: the call failed" "$state/messages"
grep -q 'the daemon one of the realm svc has the network `inet`, and the description states `none`; it stays' "$state/messages" || fail "daemon-network: no message names the network" "$state/messages"
[ "$(tethers daemon-network "daemon svc one --network=inet --serve=one base")" = 0 ] || fail "daemon-network: the call with the same network failed" "$state/messages"
[ ! -s "$state/messages" ] || fail "daemon-network: a message for the same network" "$state/messages"

# A refusal of a new realm is printed, and ends the call.
case_of realm-new-refused '{}' ''
echo '{"code":"not_found","message":"no image absent"}' > "$state/new.json"
[ "$(tethers realm-new-refused "realm svc --image=absent")" = 1 ] || fail "realm-new-refused: the call did not fail" "$state/messages"
grep -q "no image absent" "$state/messages" || fail "realm-new-refused: no message gives the refusal" "$state/messages"

# A word of an image that the root holds from the stated name is bound again,
# so that the root takes the build that the unit loaded. A word of a network
# stays, and so does a word from another source, with a line.
case_of word-again '{"images":[{"image":"base","source":"localhost/base:dev"},{"image":"other","source":"localhost/old:dev"}],"networks":[{"network":"inet","source":"pasta"}]}' '{}'
[ "$(tethers word-again "word image base localhost/base:dev; sealab_word image other localhost/new:dev; sealab_word network inet pasta")" = 0 ] || fail "word-again: the call failed" "$state/messages"
printf '%s\n' "--image=base=localhost/base:dev" > "$state/want"
cmp -s "$state/want" "$state/calls" || fail "word-again: the calls are others" "$state/calls"
grep -q "the root holds the image other from localhost/old:dev" "$state/messages" || fail "word-again: no message names the difference" "$state/messages"

# An old image that the Runner names, and no other does, stays on the list, so
# that a run after the root let go of it removes it. One with no name goes.
case_of old-bound '{}' '{}'
printf '%s\n' bbbb cccc > "$state/marks/old-images"
printf '#!%s\n' "$BASH" > "$work/podman-old"
cat >> "$work/podman-old" <<'EOF'
case "$1 $2" in
  "image exists") ;;
  "image inspect") [ "$5" != bbbb ] || echo localhost/sealab-bound:bbbb ;;
  "image rm") echo "${@: -1}" >> "$SEALAB_TEST_STATE/calls" ;;
esac
EOF
chmod +x "$work/podman-old"
SEALAB_TEST_STATE=$state timeout 20 bash -c 'set -eu -o pipefail
  sealabPodman=$1 sealabMarks=$2/marks
  source "$3"
  sealab_old_images' bash "$work/podman-old" "$state" "$switch" 2> "$state/messages" || fail "old-bound: the call failed" "$state/messages"
[ "$(cat "$state/calls")" = cccc ] || fail "old-bound: the removals are others" "$state/calls"
[ "$(cat "$state/marks/old-images")" = bbbb ] || fail "old-bound: the list holds others" "$state/marks/old-images"

# host NAME CALL: runs one call that starts or stops a unit, with a podman whose
# image has the id in `image` and whose container runs the one in `runs`, and a
# systemctl that writes each call as a line of `calls`, for the case in
# $work/NAME.
printf '#!%s\n' "$BASH" | tee "$work/podman" > "$work/systemctl"
cat >> "$work/podman" <<'EOF'
case "$1" in
  image) cat "$SEALAB_TEST_STATE/image" ;;
  container) [ "$5" = systemd-sealab-telemetry ] && cat "$SEALAB_TEST_STATE/runs" ;;
esac
EOF
echo '[ "$2" = reset-failed ] || echo "${*:2}" >> "$SEALAB_TEST_STATE/calls"' >> "$work/systemctl"
chmod +x "$work/podman" "$work/systemctl"
host() {
  local state=$work/$1 status=0
  : > "$state/calls"
  SEALAB_TEST_STATE=$state timeout 20 bash -c '
    set -eu -o pipefail
    sealab=false sealabPodman=$1/podman sealabSystemctl=$1/systemctl sealabMarks=$2/marks
    source "$3"
    eval "sealab_$4"
  ' bash "$work" "$state" "$switch" "$2" 2> "$state/messages" || status=$?
  [ "$status" = 0 ] || fail "$1: the call $2 ended with $status" "$state/messages"
}
# calls NAME LINE...: the calls of systemctl were these.
calls() {
  local state=$work/$1
  printf '%s\n' "${@:2}" > "$state/want"
  cmp -s "$state/want" "$state/calls" || fail "$1: the calls are others than ${*:2}" "$state/calls"
}

# Telemetry restarts at its first run, at another unit file and at another
# image, and else it only starts.
case_of telemetry '{}' '{}'
echo one > "$state/image"
echo text > "$state/unit"
host telemetry "telemetry IMAGE $state/unit"
calls telemetry daemon-reload "restart sealab-telemetry.service"
echo one > "$state/runs"
host telemetry "telemetry IMAGE $state/unit"
calls telemetry "start sealab-telemetry.service"
echo two > "$state/image"
host telemetry "telemetry IMAGE $state/unit"
calls telemetry daemon-reload "restart sealab-telemetry.service"
echo two > "$state/runs"
echo other > "$state/unit"
host telemetry "telemetry IMAGE $state/unit"
calls telemetry daemon-reload "restart sealab-telemetry.service"

# A unit of telemetry that this module started stops and goes, once, and one
# that an operator placed stays.
case_of no-unit '{}' '{}'
ln -s /absent "$state/old.container"
host no-unit "no_unit old $state"
[ ! -s "$state/calls" ] && [ -L "$state/old.container" ] || fail "no-unit: the unit of an operator went" "$state/calls"
touch "$state/marks/service-old"
host no-unit "no_unit old $state"
calls no-unit "stop old.service" daemon-reload
[ ! -L "$state/old.container" ] || fail "no-unit: the unit file stays"
host no-unit "no_unit old $state"
[ ! -s "$state/calls" ] || fail "no-unit: a second run calls systemd" "$state/calls"

# A step that failed ends the unit after all else. It can be a step after the
# description, so the line says nothing of the order.
case_of attempted '{}' '{}'
[ "$(tethers attempted "attempt absent; sealab_attempted")" = 1 ] || fail "attempted: the call did not fail" "$state/messages"
grep -qx "sealab: the description is made, and another step of this unit failed: its message is above" "$state/messages" || fail "attempted: the line is another" "$state/messages"

# The Linker that runs has the build of the program, whatever it says of the
# Runner; another build, and a Linker with no /sys/version, fail the call.
case_of build '{}' '{}'
echo '{"version":"v1","commit":"aaaa","built_by":"nix"}' > "$state/version.json"
echo '{"built_by":"nix","commit":"aaaa","version":"v1","runner":{"commit":"cccc"},"tethers":true}' > "$state/linker.json"
[ "$(tethers build build)" = 0 ] || fail "build: the same build failed" "$state/messages"
grep -q "the Linker that runs has the build .*aaaa" "$state/messages" || fail "build: no message says the build" "$state/messages"
echo '{"version":"v1","commit":"bbbb","built_by":"nix"}' > "$state/linker.json"
[ "$(tethers build build)" = 1 ] || fail "build: another build passed" "$state/messages"
grep -q "bbbb.*and this unit loaded.*aaaa" "$state/messages" || fail "build: no message names the two builds" "$state/messages"
rm "$state/linker.json"
[ "$(tethers build build)" = 1 ] || fail "build: a Linker with no /sys/version passed" "$state/messages"
grep -q "has no /sys/version" "$state/messages" || fail "build: no message says why" "$state/messages"

echo "switch-test: 21 cases pass"
