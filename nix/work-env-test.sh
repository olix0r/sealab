#!/usr/bin/env bash
# The script of `nix run .#work-env`, with programs in place of `sealab` and
# `podman`, and the text of a track's realm. It needs no machine.
#
#   work-env-test.sh SCRIPT TEXT DRIVER
#
# SCRIPT is work-env.sh, TEXT is work-env.json, and DRIVER is
# docs/team/driver.md, which states the variables of telemetry.
set -euo pipefail

script=$1 text=$2 driver=$3
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
log=$dir/log
mkdir "$dir/bin"

fail() {
  echo "FAIL: $*" >&2
  exit 1
}

# The stand-ins write each call to $log. A file of $dir says what the host has.
cat >"$dir/bin/sealab" <<END
#!$BASH
dir='$dir'
END
cat >>"$dir/bin/sealab" <<'END'
echo "sealab $*" >>"$dir/log"
case "$*" in
  "realm show --json") cat "$dir/root.json" 2>/dev/null || echo '{}' ;;
  "realm show sealab --json") cat "$dir/sealab.json" 2>/dev/null || echo '{}' ;;
  "realm show sealab/"*) test -e "$dir/track" ;;
  "volume show "*) test -e "$dir/volume" ;;
  "realm bind --image "*) test ! -e "$dir/refuse" || { echo "sealab: invalid_argument: a task runs" >&2; exit 1; } ;;
  *"git clone"*)
    printf '%s\n' "${@: -1}" >"$dir/clone.sh"
    test ! -e "$dir/noclone"
    ;;
  *" realm apply --json -")
    cat >"$dir/applied"
    test ! -e "$dir/noapply" || { echo "sealab: not_found: a name of the text" >&2; exit 1; }
    cat "$dir/answer.json" 2>/dev/null || { echo '{"differences":[]}'; exit 0; }
    exit 3
    ;;
esac
END
cat >"$dir/bin/podman" <<END
#!$BASH
dir='$dir'
END
cat >>"$dir/bin/podman" <<'END'
echo "podman $*" >>"$dir/log"
case "$*" in
  "image exists "*) test -e "$dir/loaded" ;;
  load) cat >/dev/null ;;
esac
END
printf '#!%s\necho image\n' "$BASH" >"$dir/bin/stream"
chmod +x "$dir/bin/"*

run() {
  : >"$log"
  status=0
  PATH="$dir/bin:$PATH" WORK_ENV_TEXT=$text WORK_ENV_IMAGE=$dir/bin/stream WORK_ENV_HASH=abc123 \
    bash "$script" "$@" >"$dir/out" 2>"$dir/err" || status=$?
}
called() { grep -qxF -- "$1" "$log" || fail "no call: $1"; }
uncalled() { ! grep -qF -- "$1" "$log" || fail "a call: $1"; }

# The text of a track.
run --text demo
test "$status" = 0 || fail "--text: status $status: $(cat "$dir/err")"
test ! -s "$log" || fail "--text calls a program"
jq -e . "$dir/out" >/dev/null || fail "the text does not parse"
holds() { jq -e "$1" "$dir/out" >/dev/null || fail "the text lacks: $1"; }
holds '.protocol == "sealab.olix0r.net/realm/v1"'
holds '.volumes == ["src.demo"]'
holds '.realms | keys == ["demo"]'
r='.realms.demo'
holds "$r.bind == [\"/git\", \"/s/agy\", \"/s/antigravity\", \"/s/git\", \"/s/messages\", \"/s/telemetry\", \"/sys/realm\", \"/sys/service\", \"/sys/task\", \"/telemetry/write\"]"
holds "$r.images == {dev: \"dev\"}"
holds "$r.tethers == {\"/deps/crates\": \"/deps/crates\", \"/deps/go\": \"/deps/go\"}"
holds "$r.volumes == [\"src.demo:src\", \"trace/demo:trace\"]"
holds "$r.workdir == \"/vol/src\""
holds "$r.memory_max == 17179869184 and $r.processes_max == 1024 and $r.cpu_max == 8000"
# The variables of telemetry are those that the driver gives a worker.
telemetry=$(grep -F 'these twelve variables' "$driver" | sed 's/.*these twelve variables//; s/The last one is for.*//' |
  grep -oE '`[A-Z_]+=[^`]+`' | tr -d '`')
test "$(wc -l <<<"$telemetry")" = 12 || fail "the driver's twelve variables are not found"
want=$({
  echo "$telemetry"
  echo GOCACHE=/vol/src/gocache
  echo GOMODCACHE=/vol/src/gomodcache
  echo CARGO_HOME=/vol/src/cargo
  echo CARGO_TARGET_DIR=/vol/src/target
} | LC_ALL=C sort)
have=$(jq -r "$r.env | to_entries[] | \"\(.key)=\(.value)\"" "$dir/out" | LC_ALL=C sort)
test "$have" = "$want" || fail "the variables differ: $(diff <(echo "$want") <(echo "$have"))"
holds "$r | keys == [\"bind\", \"cpu_max\", \"env\", \"images\", \"memory_max\", \"processes_max\", \"tethers\", \"volumes\", \"workdir\"]"
cp "$dir/out" "$dir/demo.json"

full=localhost/sealab-dev:abc123

# A host with nothing of the track.
run demo
test "$status" = 0 || fail "a first run: status $status: $(cat "$dir/err")"
called "podman load"
called "podman tag localhost/sealab-dev:dev $full"
called "podman tag $full localhost/sealab-dev:dev"
called "sealab realm bind --image dev=localhost/sealab-dev:dev"
called "sealab realm bind sealab --image dev"
called "sealab volume new --realm sealab src.demo"
called "sealab realm new sealab/demo-setup --volume trace:trace --image dev"
called "sealab task run --realm sealab/demo-setup dev -- mkdir -p /vol/trace/demo"
called "sealab realm remove sealab/demo-setup"
called "sealab task run -i --realm sealab dev -- sealab realm apply --json -"
cmp -s "$dir/applied" "$dir/demo.json" || fail "apply reads another text than --text prints"
grep -qF "task run --realm sealab/demo dev -- bash -c" "$log" || fail "no task for the clone"
grep -qF "git clone sealab::s/git sealab" "$log" || fail "no clone"

# The script of the clone's task, with programs in place of `git` and `jj`.
mkdir "$dir/task-bin" "$dir/src"
printf '#!%s\necho "git $*" >>"%s"\nmkdir -p "${!#}/.git"\n' "$BASH" "$log" >"$dir/task-bin/git"
printf '#!%s\necho "jj $*" >>"%s"\nmkdir .jj\n' "$BASH" "$log" >"$dir/task-bin/jj"
chmod +x "$dir/task-bin/"*
grep -qF "cd /vol/src" "$dir/clone.sh" || fail "the clone is not made in /vol/src"
sed "s|/vol/src|$dir/src|" "$dir/clone.sh" >"$dir/clone-here.sh"
clone() {
  : >"$log"
  PATH="$dir/task-bin:$PATH" bash "$dir/clone-here.sh" || fail "the clone's script: status $?"
}
clone
called "git clone sealab::s/git sealab"
called "jj git init --colocate"
test -d "$dir/src/sealab/.jj" || fail "jj is not in the clone"
clone
uncalled "git clone"
uncalled "jj git init"
# A clone that has no jj gets it, and is not cloned again.
rmdir "$dir/src/sealab/.jj"
clone
uncalled "git clone"
called "jj git init --colocate"

# A host that has all of it changes nothing but the tag, and binds the word of
# the root again, so that the root reads the tag.
touch "$dir/loaded" "$dir/volume" "$dir/track"
echo "{\"images\":[{\"image\":\"dev\",\"source\":\"localhost/sealab-dev:dev\"}]}" >"$dir/root.json"
echo "{\"images\":[{\"image\":\"dev\",\"source\":\"localhost/sealab-dev:dev\",\"given\":\"dev\"}]}" >"$dir/sealab.json"
run demo
test "$status" = 0 || fail "a second run: status $status: $(cat "$dir/err")"
uncalled "podman load"
called "sealab realm bind --image dev=localhost/sealab-dev:dev"
uncalled "realm bind sealab"
uncalled "volume new"
uncalled "realm new"

# What differs in other realms of sealab is no business of this track.
cat >"$dir/answer.json" <<'END'
{"differences":[{"kind":"realm","name":"other","status":"not stated"},
{"kind":"volume","name":"src.other","status":"not stated"},
{"kind":"daemon","realm":"demo","name":"mine","status":"not stated"}]}
END
run demo
test "$status" = 0 || fail "other realms: status $status: $(cat "$dir/out" "$dir/err")"
test ! -s "$dir/out" || fail "other realms are written: $(cat "$dir/out")"

# What stays different in the track is written, and ends with 3.
cat >"$dir/answer.json" <<'END'
{"changes":[{"kind":"env","realm":"demo","name":"GOCACHE","status":"changed"}],
"differences":[{"kind":"image","realm":"demo","name":"agent","status":"not stated"},
{"kind":"realm","name":"other","status":"not stated"}]}
END
run demo
test "$status" = 3 || fail "a difference: status $status"
grep -qF "image demo agent: not stated" "$dir/out" || fail "the difference is not written: $(cat "$dir/out")"
grep -qF "env demo GOCACHE: changed" "$dir/out" || fail "the change is not written: $(cat "$dir/out")"
! grep -qF other "$dir/out" || fail "another realm is written"
rm "$dir/answer.json"

# An `apply` that fails ends the command with its status, and starts no clone.
touch "$dir/noapply"
run demo
test "$status" = 1 || fail "a failed apply: status $status"
uncalled "git clone"
rm "$dir/noapply"

# A word that the Linker does not move leaves the rest to be done.
touch "$dir/refuse"
run demo
test "$status" = 3 || fail "a refused word: status $status"
grep -qF "a task runs" "$dir/err" || fail "the refusal is not written"
grep -qF "the root did not bind the word dev" "$dir/err" || fail "the root's word is not named: $(cat "$dir/err")"
called "sealab task run -i --realm sealab dev -- sealab realm apply --json -"

# An existing realm that could not take the word starts no task for the clone.
touch "$dir/noclone"
rm "$dir/refuse"
run demo
test "$status" = 3 || fail "no clone: status $status"
grep -qF "the clone in sealab/demo is not checked" "$dir/err" || fail "the clone is not named: $(cat "$dir/err")"

# A name that no volume can have is refused before a call.
for name in work-env Demo '' 'a/b'; do
  run "$name"
  test "$status" = 2 || fail "name '$name': status $status"
  test ! -s "$log" || fail "name '$name' calls a program"
done

echo ok
