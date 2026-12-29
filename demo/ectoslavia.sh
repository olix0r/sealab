#!/bin/sh
# The demo of epoch Ectoslavia: a realm persists across a reboot of the host,
# with its names, its limits, its volumes and its environment, and a task does
# not. docs/epochs/2026-11-23-ectoslavia.md, "The Demo", gives its aim, and
# docs/reference/volumes.md, "Volumes", docs/reference/realms.md, "A realm's
# environment", and docs/reference/tasks.md, "A reboot", give the rules.
#
#   sh demo/ectoslavia.sh               paced, with 3 seconds between the steps
#   PAUSE=0 sh demo/ectoslavia.sh       with no pauses
#   SEALAB=/path/to/sealab              the sealab binary (default: bin/sealab
#                                       of this repository when it is there,
#                                       else sealab)
#
# It makes the realm ecto, with realms below it, the operator's volumes
# ecto.src and ecto.gocache, and the volume ecto.memory, which the host makes
# and removes with sealab volume. It simulates one reboot of the host. The
# reboot stops every realm of the host, so the demo refuses to start, and to
# reboot, when a realm exists that is not its own.
#
# Each check prints one line that starts with "ok" or "FAIL", and the last line
# counts them. The demo exits with status 1 when a check failed and with status
# 2 when a step of the set-up failed. A trap starts the Runner and the Linker
# when the demo stopped them, and removes the realm, the volume ecto.memory, the
# .volume files and the volumes by their names, also after a failure or an
# interrupt.
#
# It needs jq, git, the images localhost/sealab-base:dev and
# localhost/sealab-work:dev, which the root holds under the words base and work,
# and the bare repository ~/.local/state/sealab/repo/sealab.git.

HERE=$(cd "$(dirname "$0")" && pwd)
REPO=$(cd "$HERE/.." && pwd)
if [ -n "$SEALAB" ]; then S=$SEALAB
elif [ -x "$REPO/bin/sealab" ]; then S=$REPO/bin/sealab
else S=sealab
fi
# The commands that the demo shows say sealab, and run this binary.
sealab() { command "$S" "$@"; }
P=${PAUSE:-3}
WORK=localhost/sealab-work:dev
# The base image holds the sealab binary of this build, which a task runs to
# read its realm and to make and remove a realm below.
BASE=localhost/sealab-base:dev
BARE=${XDG_STATE_HOME:-$HOME/.local/state}/sealab/repo/sealab.git
STATE=${XDG_STATE_HOME:-$HOME/.local/state}/sealab/state
: "${XDG_RUNTIME_DIR:?}"
QUADLET=$HOME/.config/containers/systemd
VOLS="src gocache"
START_TIME=$(date +%s)
PASS=0 FAILED=0 STOPPED=no

# The output helpers have the form of those of demo/demo.sh.
if [ -t 1 ]; then
  cHEAD='\033[1;36m' cCMD='\033[1;33m' cDIM='\033[2m' cEND='\033[1;32m' cOFF='\033[0m'
else
  cHEAD='' cCMD='' cDIM='' cEND='' cOFF=''
fi
head_() { printf "\n${cHEAD}━━ %s${cOFF}\n" "$*"; sleep "$P"; }
note() { printf "${cDIM}%s${cOFF}\n" "$*"; }
cmd() { printf "${cCMD}\$ %s${cOFF}\n" "$*"; }
pause() { sleep "$P"; }
indent() { sed 's/^/    /'; }
ok() { PASS=$((PASS + 1)); printf 'ok   %s\n' "$*"; }
bad() { FAILED=$((FAILED + 1)); printf 'FAIL %s\n' "$*"; }
check() { msg=$1; shift; if "$@" >/dev/null 2>&1; then ok "$msg"; else bad "$msg"; fi; }
eq() { if [ "$2" = "$3" ]; then ok "$1"; else bad "$1 (got '$2', want '$3')"; fi; }
not() { ! "$@"; }
halt() { echo "ectoslavia.sh: $*" >&2; exit 2; }
# x COMMAND   shows the command as a person types it, runs it, and shows what it
# printed. OUT and $T/out hold its standard output, and x gives its status.
x() {
  cmd "$1"
  eval "$1" < /dev/null > "$T/out" 2> "$T/err"
  x_status=$?
  indent < "$T/out"
  sed 's/^/    stderr: /' "$T/err"
  OUT=$(cat "$T/out")
  return "$x_status"
}

is_id() { case $1 in *[!0-9a-z]* | '') return 1 ;; esac; [ ${#1} -le 32 ]; }
# shape prints what must come back of the realm $1.
shape() { sealab realm show "$1" --json | jq -c '{id, name, services: [.services[] | {name, to}], memory_max, processes_max, volumes, env}'; }
# The list leaves "volumes" out when the host offers none.
offered() { sealab service list --json | jq -c '[(.volumes // [])[].source | select(startswith("ecto."))]'; }
# await_linker waits until the Linker answers: until its restore is whole, every
# call answers unavailable.
await_linker() {
  i=0
  until sealab realm list >/dev/null 2>&1 || [ "$i" -ge 60 ]; do sleep 1; i=$((i + 1)); done
}

cleanup() {
  trap '' INT TERM HUP
  if [ "$STOPPED" = yes ]; then
    systemctl --user start sealab-runner.service sealab-linker.service ||
      echo "ectoslavia.sh: start them: systemctl --user start sealab-runner sealab-linker" >&2
    await_linker
  fi
  if sealab realm show ecto >/dev/null 2>&1; then
    sealab realm remove ecto >/dev/null || echo "ectoslavia.sh: the realm ecto stays. Remove it with: sealab realm remove ecto" >&2
  fi
  sealab volume remove ecto.memory >/dev/null 2>&1
  for v in $VOLS; do
    systemctl --user stop "sealab-vol-ecto-$v-volume.service" 2>/dev/null
    rm -f "$QUADLET/sealab-vol-ecto-$v.volume"
  done
  systemctl --user daemon-reload
  for v in $VOLS; do podman volume rm --force "sealab-vol-ecto-$v" >/dev/null 2>&1; done
  rm -rf "$T"
}

# The preflight changes nothing.
for tool in jq git podman systemctl; do command -v "$tool" >/dev/null || halt "it needs $tool"; done
for image in "$WORK" "$BASE"; do podman image exists "$image" || halt "it needs the image $image"; done
for word in "base=$BASE" "work=$WORK"; do
  sealab realm show --json 2>/dev/null | jq -e --arg w "$word" 'any(.images[]?; "\(.image)=\(.source)" == $w)' >/dev/null ||
    halt "the root does not hold the image $word: give it with sealab realm bind --image $word"
done
[ -d "$BARE" ] || halt "it needs the bare repository $BARE"
N=$(sealab realm list --json | jq '.realms | length') || halt "sealab realm list failed: is sealab installed and running?"
[ "$N" = 0 ] || halt "$N realms exist, and the simulated reboot would stop their tasks: remove them first"
sealab volume show ecto.memory >/dev/null 2>&1 && halt "the host offers the volume ecto.memory"
for v in $VOLS; do
  [ -e "$QUADLET/sealab-vol-ecto-$v.volume" ] && halt "$QUADLET/sealab-vol-ecto-$v.volume exists"
  podman volume exists "sealab-vol-ecto-$v" && halt "the volume sealab-vol-ecto-$v exists"
done
T=$(mktemp -d) || halt "no scratch directory"
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

note "Ectoslavia: a realm persists across a reboot of the host, with what it holds, and a task does not."
note "The demo works in one realm, ecto, and the realms below it. The reboot is simulated: the host itself stays up."

head_ "1. The operator declares two volumes."
note "A volume of the operator is a Quadlet .volume file, which systemd runs. sealab offers it under the name that its label sealab.volume gives."
for v in $VOLS; do
  cat > "$QUADLET/sealab-vol-ecto-$v.volume" <<EOF
# The volume ecto.$v, which sealab offers to realms.
[Volume]
VolumeName=sealab-vol-ecto-$v
Label=sealab.volume=ecto.$v
User=1000
Group=1000
EOF
done
x "cat $QUADLET/sealab-vol-ecto-src.volume"
x "systemctl --user daemon-reload" || halt "daemon-reload failed"
x "systemctl --user start sealab-vol-ecto-src-volume.service sealab-vol-ecto-gocache-volume.service" || halt "the volumes were not made"
x "sealab volume list"
eq "the host lists the volumes that it offers, apart from its services" "$(offered)" '["ecto.gocache","ecto.src"]'

head_ "2. The operator fills ecto.src once, with a clone of sealab."
note "This is podman by hand, with no part of sealab. It runs as uid 1000, the user of a task, and tells git that the host user's repository is safe."
x "podman run --rm --network=none --pull=never --entrypoint= --user 1000:1000 \\
    -v sealab-vol-ecto-src:/src -v $BARE:/repo.git:ro $WORK \\
    sh -c 'git config --global --add safe.directory /repo.git && git clone -q /repo.git /src/sealab'" || halt "the clone failed"

head_ "3. A realm with three volumes and a variable."
note "The host makes the volume ecto.memory with sealab volume new. ecto gets it and the operator's two volumes, and GOCACHE. Each of its tasks has each volume at /vol/NAME."
x "sealab volume new ecto.memory" || halt "sealab volume new ecto.memory failed"
x "sealab realm new ecto --bind /sys/realm --bind /sys/service --bind /sys/task \\
    --volume ecto.src:src --volume ecto.gocache:gocache --volume ecto.memory:memory \\
    --env GOCACHE=/vol/gocache --memory 6G --processes 600 \\
    --image base --image work" || halt "sealab realm new ecto failed"
ID=$(sealab realm show ecto --json | jq -r .id)
is_id "$ID" || halt "realm show gave the id '$ID'"
eq "realm show gives the volumes apart from the names, each by its name" \
  "$(sealab realm show ecto --json | jq -c '[.volumes[] | [.name, .path, .mode, .source]]')" \
  '[["gocache","/vol/gocache","rw","ecto.gocache"],["memory","/vol/memory","rw","ecto.memory"],["src","/vol/src","rw","ecto.src"]]'
eq "realm show gives the realm's environment" "$(sealab realm show ecto --json | jq -c .env)" '{"GOCACHE":"/vol/gocache"}'
pause
note "A task asks the realm what it holds: as a person reads it, and as /sys/service gives it to a program."
x "sealab task run --realm ecto base -- sealab realm show"
x "sealab task run --realm ecto base -- sealab service call /sys/service/List |
    jq -c '[[.services[].service], [.volumes[] | [.name, .path, .mode]]]'"
eq "/sys/service gives a task its realm's volumes apart from its services, each with where it is" "$OUT" \
  '[["/sys/realm","/sys/service","/sys/task"],[["gocache","/vol/gocache","rw"],["memory","/vol/memory","rw"],["src","/vol/src","rw"]]]'

head_ "4. Source: one task commits, and the next task sees the commit."
note "Each task is a new container. What one leaves in a volume, the next finds."
x "sealab task run --realm ecto work -- sh -c '
    cd /vol/src/sealab && echo \"A line from a task.\" >> README.md &&
    git -c user.name=task -c user.email=task@sealab.invalid commit -qam \"docs: a line from a task\" &&
    git rev-parse HEAD'" || halt "the commit failed"
COMMIT=$OUT
x "sealab task run --realm ecto work -- git -C /vol/src/sealab log -1 --format=%H"
eq "the next task of the realm sees the commit" "$OUT" "$COMMIT"

head_ "5. Go's build cache: the realm's environment says where it is."
note "The work image sets GOCACHE=/tmp/go-build. The realm's variable passes over it, and a task's own --env passes over the realm's."
x "sealab task run --realm ecto work -- go env GOCACHE"
eq "Go looks for its cache at /vol/gocache, with no variable of the task's" "$OUT" /vol/gocache
x "sealab task run --realm ecto --env GOCACHE=/tmp/own work -- go env GOCACHE"
eq "a task's own --env wins over the realm's" "$OUT" /tmp/own
pause
note "Two builds of sealab, each in a new task. Each prints the time that go build took, and only when it succeeds."
# shellcheck disable=SC2016,SC2034
BUILD='cd /vol/src/sealab && t=$(date +%s%N) && go build -o /dev/null ./cmd/sealab && echo "$(( ($(date +%s%N) - t) / 1000000 )) ms"'
cmd "BUILD='$BUILD'"
x "sealab task run --realm ecto work -- sh -c \"\$BUILD\""
FIRST=$OUT
x "sealab task run --realm ecto work -- sh -c \"\$BUILD\""
check "the second build is faster than the first" test "${OUT% ms}" -lt "${FIRST% ms}"

head_ "6. A task makes a realm below, which has the volumes read-only."
note "A maker gives a volume that its realm holds, by the name that it has there, and never more than it has. The realm below gets none of the environment."
x "sealab task run --realm ecto base -- sealab realm new low --bind /sys/task \\
    --volume src:src:ro --volume gocache:gocache:ro --volume memory:memory:ro --memory 4G \\
    --image base --image work" || halt "the task made no realm below"
note "A task there names the cache itself, and builds from what ecto filled."
x "sealab task run --realm ecto/low --env GOCACHE=/vol/gocache work -- sh -c \"\$BUILD\""

head_ "7. A volume that ecto owns, lent to a realm below."
note "The host makes the volume scratch for ecto with --realm, and ecto owns it. ecto lends it to the realm below by its name. A task of ecto may remove the realm all the same, and the volume stays until an act removes it."
x "sealab volume new --realm ecto scratch" || halt "sealab volume new --realm ecto scratch failed"
x "sealab realm new ecto/kid --volume scratch:scratch" || halt "sealab realm new ecto/kid failed"
x "sealab task run --realm ecto base -- sealab realm remove kid"
x "sealab volume list --realm ecto"
eq "the removal of kid leaves the volume that ecto owns" "$(sealab volume list --realm ecto --json | jq -c '[.volumes[].name]')" '["scratch"]'
x "sealab volume remove --realm ecto scratch"
eq "the volume that ecto owned is removed by an act" "$(sealab volume list --realm ecto --json | jq -c '[.volumes[].name]')" '[]'

head_ "8. A note in a volume that ecto holds, and a task in each realm that runs."
note "The note is what the realm remembers. The two tasks run until they are stopped, so the reboot finds them at work."
x "sealab task run --realm ecto work -- sh -c 'echo \"remember the volumes\" > /vol/memory/note'" || halt "the note was not written"
# A real reboot leaves no unit of a task. A stop of the slices leaves the unit
# of a task that failed loaded, so these tasks end with status 0 at SIGTERM,
# and their units go with their slices, as at a reboot.
LONG='trap "exit 0" TERM; sleep 3600 & wait'
x "sealab task run --detach --realm ecto work -- sh -c '$LONG'"
TOP_TASK=$OUT
x "sealab task run --detach --realm ecto/low work -- sh -c '$LONG'"
LOW_TASK=$OUT
is_id "$TOP_TASK" && is_id "$LOW_TASK" || halt "a task did not start"
for k in "$TOP_TASK" "$LOW_TASK"; do
  i=0
  until [ "$(sealab task show "$k" --json | jq -r .state)" = running ] || [ "$i" -ge 60 ]; do sleep 1; i=$((i + 1)); done
done
x "sealab task list"
eq "the task of ecto runs" "$(sealab task show "$TOP_TASK" --json | jq -r .state)" running
eq "the task of ecto/low runs" "$(sealab task show "$LOW_TASK" --json | jq -r .state)" running
shape ecto > "$T/ecto.before"
shape ecto/low > "$T/low.before"
[ -s "$T/ecto.before" ] && [ -s "$T/low.before" ] || halt "sealab realm show failed"

head_ "9. A reboot of the host, simulated."
note "The Linker, the Runner and every realm's slice stop, and the sockets go, which are on a tmpfs. The records and the volumes are on the disk, and stay."
OTHERS=$(sealab realm list --json | jq '[.realms[] | select(.name | test("^ecto(/|$)") | not)] | length')
[ "$OTHERS" = 0 ] || halt "a realm exists that the demo did not make, and the reboot would stop its tasks"
STOPPED=yes
x "systemctl --user stop sealab-linker.service sealab-runner.service" || halt "the Linker and the Runner do not stop"
x "systemctl --user stop sealab-realm.slice" || halt "sealab-realm.slice does not stop"
x "rm -rf \"\${XDG_RUNTIME_DIR:?}\"/sealab/realms/*"
pause
x "systemctl --user start sealab-runner.service sealab-linker.service" || halt "the Runner and the Linker do not start"
await_linker
STOPPED=no

head_ "10. The realms are back as they were, and no task is."
note "The Linker made each realm again from its record. A task from before the reboot stays as a record that says stopped."
x "sealab realm list"
x "sealab realm show ecto"
eq "ecto is back, with its id, its name, its names, its limits, its volumes and its environment" "$(shape ecto)" "$(cat "$T/ecto.before")"
eq "ecto/low is back, with all of these as they were" "$(shape ecto/low)" "$(cat "$T/low.before")"
eq "no other realm is back: ecto/kid, which was removed before the reboot, is not" \
  "$(sealab realm list --json | jq -c '[.realms[].name]')" '["ecto","ecto/low"]'
x "sealab task list"
eq "no task runs" "$(sealab task list --json | jq '[.tasks[] | select(.state == "starting" or .state == "running")] | length')" 0
for k in "$TOP_TASK" "$LOW_TASK"; do
  eq "the record of task $k says that it ended" "$(jq -r .ended "$STATE/$k.json")" true
  eq "task $k is stopped, with the reason lost, and no exit status" \
    "$(sealab task show "$k" --json | jq -c '[.state, .reason, .exit_code]')" '["stopped","lost",null]'
done

head_ "11. New tasks run, and find the note."
note "A task of ecto reads the note. A task of ecto/low reads it too, prints its own GOCACHE, and tries to write."
x "sealab task run --realm ecto work -- cat /vol/memory/note"
eq "a new task of ecto reads the note" "$OUT" "remember the volumes"
x "sealab task run --realm ecto/low work -- sh -c '
    cat /vol/memory/note; echo gocache=\$GOCACHE; echo more >> /vol/memory/note'"
check "a new task of ecto/low reads the note" grep -qx "remember the volumes" "$T/out"
check "and fails to write" grep -q "Read-only file system" "$T/err"
check "and has no GOCACHE of the realm above" eval 'grep -q "^gocache=" "$T/out" && ! grep -qx "gocache=/vol/gocache" "$T/out"'

head_ "12. A removal of the realm below leaves the volumes from above."
note "ecto/low goes. Its volumes are ecto's, so they stay."
x "sealab task run --realm ecto base -- sealab realm remove low"
x "sealab task run --realm ecto work -- cat /vol/memory/note"
eq "the removal of the realm below leaves the volume that it got from above" "$OUT" "remember the volumes"

head_ "13. A volume that is gone is missing."
note "The operator removes ecto.gocache. podman would make an empty volume at the next run, so the Runner checks first, and starts no task."
x "systemctl --user stop sealab-vol-ecto-gocache-volume.service; podman volume rm sealab-vol-ecto-gocache" || halt "the volume was not removed"
x "sealab task run --detach --realm ecto --json work -- true"
eq "a Run in ecto answers unavailable" "$(jq -r .code "$T/out")" unavailable
check "the message names the volume's path, /vol/gocache" eval 'jq -r .message "$T/out" | grep -q /vol/gocache'
check "podman made no volume sealab-vol-ecto-gocache" not podman volume exists sealab-vol-ecto-gocache

head_ "14. The removal of ecto leaves its volumes."
note "One command removes the realm, with its tasks and its records. The volumes stay: the note of step 8 is in ecto.memory, and the commit of step 4 is in ecto.src, where the operator reads it."
x "sealab realm remove ecto"
eq "no realm exists" "$(sealab realm list --json | jq '.realms | length')" 0
eq "the state directory holds no record" "$(find "$STATE" -name '*.json' | wc -l)" 0
eq "the volume ecto.memory stays" "$(sealab volume show ecto.memory --json | jq -r .name)" ecto.memory
MOUNT=$(podman volume inspect --format '{{.Mountpoint}}' sealab-vol-ecto-src)
x "podman unshare git -c safe.directory='*' -C $MOUNT/sealab log -1 --format=%H"
eq "the volume ecto.src stays, and the clone in it with the commit" "$OUT" "$COMMIT"

head_ "15. The volumes are removed by acts."
note "The host made ecto.memory with sealab volume, and removes it with sealab volume. The operator made the other two, so the operator removes them: the units, their files, and the volume that is left."
x "sealab volume remove ecto.memory"
x "systemctl --user stop sealab-vol-ecto-src-volume.service"
x "rm $QUADLET/sealab-vol-ecto-src.volume $QUADLET/sealab-vol-ecto-gocache.volume"
x "systemctl --user daemon-reload; podman volume rm sealab-vol-ecto-src"
x "sealab volume list"
eq "the host offers no volume of the demo" "$(offered)" '[]'

head_ "What this demo does not prove."
note "- A real reboot of the host: the demo stops and starts the units of sealab, and the host stays up."
note "- A volume that goes between the Runner's check and podman's run: podman makes it again, empty."
note "- A bound on the size of a volume."

printf "\n${cEND}━━ End.${cOFF} %s checks: %s ok, %s FAIL, in %s seconds.\n" "$((PASS + FAILED))" "$PASS" "$FAILED" "$(($(date +%s) - START_TIME))"
if [ "$FAILED" -ne 0 ]; then exit 1; fi
