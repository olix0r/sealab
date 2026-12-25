#!/bin/sh
# An end-to-end run of sealab-bridge between two realms that stand for two
# hosts, apple and us. apple lends its service cider, and a task of us calls
# /peers/apple/cider/Press.
#
# usage: bridge/try.sh VOLUME[/PATH]
#
# Run it in a realm that holds sealab.realm, sealab.task, the image base, and
# two network words: IN forwards the UDP port PORT of the host to a task, and
# OUT forwards the UDP port PORT of a task's loopback to the host's loopback.
# VOLUME[/PATH] is a directory of a volume of that realm. It holds the static
# binary sealab-bridge, and the script writes the two keys there.
# The script makes and removes the realms try-apple and try-us. With KEEP=1
# it leaves them.
set -eu
src=${1:?usage: bridge/try.sh VOLUME[/PATH]}
IN=${IN:-iroh-in} OUT=${OUT:-iroh-out} PORT=${PORT:-47842}
bridge=/vol/bridge/sealab-bridge

remove() {
  sealab realm remove try-apple >/dev/null 2>&1 || true
  sealab realm remove try-us >/dev/null 2>&1 || true
}
fail() {
  echo "FAIL: $*"
  for realm in try-apple/us try-us/peers; do
    echo "the tasks of $realm:"
    sealab task list --realm "$realm" 2>&1 | sed 's/^/  /'
  done
  [ -n "${KEEP:-}" ] || remove
  exit 1
}
step() { echo "\$ $*" >&2; "$@"; }
# The log of the last task of a realm.
log() { sealab task output --realm "$1" "$(sealab task list --realm "$1" | awk 'END {print $1}')" 2>&1 >/dev/null || true; }
# Calls the path from a task of us, again while the link comes up.
call() {
  n=0
  until out=$(sealab task run --realm try-us base -- sealab service call "$@" 2>&1); do
    n=$((n + 1))
    [ $n -lt 15 ] || return 1
    sleep 2
  done
}

remove

# The host apple: a daemon serves cider, and the realm us of the peer holds it
# under the name that the bridge has on the other host.
step sealab realm new try-apple --image base --network bridge="$IN" --volume "$src":bridge >/dev/null
step sealab daemon new cider --realm try-apple --serve cider base -- python3 -I -c '
import sealab
def press(body):
    return {"cider": "pressed %d apples" % body.get("apples", 0), "caller": sealab.caller()}
sealab.serve("cider", "presses apples", {"Press": sealab.Endpoint(press, "press apples")})' >/dev/null
step sealab realm new try-apple/us --bind /apple/cider=/cider --image base --network bridge --volume bridge:bridge >/dev/null
key_apple=$(step sealab task run --realm try-apple/us base -- $bridge key --key /vol/bridge/apple.key)

# The host us: the realm peers holds the bridge, and the host binds it.
step sealab realm new try-us --image base --network bridge="$OUT" --volume "$src":bridge >/dev/null
step sealab realm new try-us/peers --image base --network bridge --volume bridge:bridge >/dev/null
key_us=$(step sealab task run --realm try-us/peers base -- $bridge key --key /vol/bridge/us.key)

step sealab daemon new bridge --realm try-apple/us --network bridge base -- \
  $bridge --key /vol/bridge/apple.key --peer "$key_us" --connect /run/sealab/sealab.sock --port "$PORT" >/dev/null
step sealab daemon new apple --realm try-us/peers --serve apple --local --network bridge base -- \
  $bridge --key /vol/bridge/us.key --peer "$key_apple" --listen /run/sealab/serve/apple.sock --peer-addr 127.0.0.1:"$PORT" >/dev/null
step sealab realm bind try-us --bind /peers=./peers >/dev/null

call /peers/apple/cider/Press '{"apples": 3}' || fail "the call of /peers/apple/cider/Press: $out"
echo "$out"
case $out in *'pressed 3 apples'*) ;; *) fail "the answer of /peers/apple/cider/Press: $out" ;; esac

# apple lends cider alone: the Linker of apple refuses any other path of the peer.
out=$(sealab task run --realm try-us base -- curl -sS --unix-socket /run/sealab/sealab.sock \
  -d '{}' -w ' [http %{http_code}]' http://sealab/peers/apple/sealab.task/List 2>&1) || true
echo "/peers/apple/sealab.task/List: $out"
case $out in *not_found*'[http 404]') ;; *) fail "a name that apple does not lend is not refused: $out" ;; esac

# An outage: with the far bridge stopped the path answers unavailable, and
# it works again after the start.
step sealab daemon stop bridge --realm try-apple/us >/dev/null
if out=$(sealab task run --realm try-us base -- sealab service call /peers/apple/cider/Press '{}' 2>&1); then
  fail "the call answers with the far bridge stopped: $out"
fi
echo "with the far bridge stopped: $out"
case $out in *unavailable*) ;; *) fail "the outage is not unavailable: $out" ;; esac
step sealab daemon start bridge --realm try-apple/us >/dev/null
call /peers/apple/cider/Press '{"apples": 5}' || fail "the call after the outage: $out"
echo "$out"

echo "the log of the bridge of us:"
log try-us/peers | sed 's/^/  /'
[ -n "${KEEP:-}" ] || remove
echo PASS
