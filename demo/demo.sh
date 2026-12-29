#!/bin/sh
# The demo of sealab: from an empty host to one removed realm.
# docs/reference/demo.md, "The demo", says what it needs, what each act shows, and what
# it changes on the host. The last screen says what it does not prove.
#
#   sh demo/demo.sh               paced, with 3 seconds between the steps
#   PAUSE=0 sh demo/demo.sh       with no pauses
#   SEALAB=/path/to/sealab        the sealab binary (default: bin/sealab of this
#                                 repository when it is there, else sealab)
#   PROVIDER=/path/to/provider    a built stand-in, demo/provider (default: the
#                                 script builds it with go)
#   KEY_FILE=~/.config/sealab/secrets/NAME/key
#                                 a real credential and the real provider, in
#                                 place of the stand-in and its made-up keys
#   KEY_KIND=auto|key|token       the kind of KEY_FILE (default: auto, the kind
#                                 by the prefix sk-ant-api or sk-ant-oat)
#
# Each check prints one line that starts with "ok", "FAIL" or "skip". A check
# reads an exit status, a member of --json, or the state of the host. Act 6
# checks that the refusal names the missing service.
# The script goes on after a failed check and
# exits with status 1 if a check failed. A failed step of the set-up stops it
# with status 2.
#
# Every model call goes through the proxy of the image of the agents, as a task of
# that image. A call by hand is only one that the Linker answers by itself,
# which never reaches the provider.
#
# The demo makes only things that carry the name demo: the realm demo, with
# everything in it and below it; the units sealab-svc-demo.main and
# sealab-svc-demo.team, with their files in the user's Quadlet directory;
# their directories below the host's services; and, with the stand-in, their
# secrets. It refuses to start when one of them exists. A trap removes each
# by its exact name, also after an interrupt. It restarts sealab-linker in
# act 10, reloads systemd where it installs a unit, and changes nothing else
# of the installed system.
#
# The script never prints a key and never puts a key into an argument or a
# variable. To search for a key, it gives the key file to grep and prints a
# count.

HERE=$(cd "$(dirname "$0")" && pwd)
REPO=$(cd "$HERE/.." && pwd)
if [ -n "$SEALAB" ]; then S=$SEALAB
elif [ -x "$REPO/bin/sealab" ]; then S=$REPO/bin/sealab
else S=sealab
fi
P=${PAUSE:-3}
BASE=localhost/sealab-base:dev
AGENT=localhost/sealab-agent:dev
PIMAGE=localhost/sealab-svc-anthropic:dev
PROTOCOL=anthropic.com/messages/v1
SERVICE_PROTOCOL=sealab.olix0r.net/service/v1
PLACEHOLDER=sealab-placeholder-not-a-key
RT=/run/user/$(id -u)
CONF=${XDG_CONFIG_HOME:-$HOME/.config}
CG=/sys/fs/cgroup
SERVICES=$RT/sealab/services
REALMS=$RT/sealab/realms
LSTATE=${XDG_STATE_HOME:-$HOME/.local/state}/sealab/state
OUTDIR=${XDG_STATE_HOME:-$HOME/.local/state}/sealab/output
UNITS=$CONF/containers/systemd
SECRETS=$HOME/.config/sealab/secrets
STANDIN_PORT=${STANDIN_PORT:-18090}
STANDIN_ADDR=${STANDIN_ADDR:-$(ip -4 route get 1.1.1.1 2>/dev/null | sed -n 's/.* src \([0-9.]*\).*/\1/p')}
UPSTREAM=http://host.containers.internal:$STANDIN_PORT
# A path that a unit names takes only these characters: systemd splits a
# value at white space and expands % and $.
SAFE='A-Za-z0-9._/@+-'

# The demo's names. CTR_ is the container and the Quadlet file, UNIT_ the
# unit of systemd.
R=demo
SVC_main=demo.main SVC_team=demo.team
CTR_main=sealab-svc-demo.main CTR_team=sealab-svc-demo.team
UNIT_main=$CTR_main.service UNIT_team=$CTR_team.service
# The agent's task of a model call. Every model call of the demo goes through
# the proxy of the image of the agents: a call by hand sends no header anthropic-version, and
# the provider refuses it. The stand-in's script demo/provider/ping.json plays
# this task.
PONG='demo: say pong'
# A body in the provider's format, for a call by hand that the Linker answers
# by itself: a name that the realm does not hold, or a service that is down.
# Such a call never reaches the provider.
BODY='{"model":"claude-sonnet-5-6","max_tokens":64,"messages":[{"role":"user","content":"demo: say pong"}]}'
# The agent's task in act 8. The stand-in's script demo/provider/agent.json
# plays it; a real model reads the same words.
TASK_AGENT='Your tools are the commands of sealab: `sealab realm show` shows your realm and what it holds, and `sealab --help` lists the rest.
Run a helper as a tool, of the base image, that works for 15 seconds and then prints, on one line, the word helper, its host name and the word done.
End your answer with one line in exactly this form, and write nothing after it:
WORKED <the line that the helper printed>'

PASS=0
FAILED=0
SKIPPED=0

# ---- the state that the trap reads ------------------------------------------
# Every variable that restore_host reads gets its value here, before the trap,
# so that no value of the environment names what the trap removes or stops.

T=''
STATE_CAPTURED=no
RESTORED=no
RESTORE_FAILED=no
BGS=''
STANDIN_PID=''
MADE_REALM=no
MADE_SECRETS=no
MADE_SECRET_main=no MADE_SECRET_team=no
MADE_UNIT_main=no MADE_UNIT_team=no
STARTED_main=no STARTED_team=no

# ---- output ------------------------------------------------------------------

if [ -t 1 ]; then
  cBOLD='\033[1m' cHEAD='\033[1;36m' cCMD='\033[1;33m' cDIM='\033[2m' cEND='\033[1;32m' cOFF='\033[0m'
else
  cBOLD='' cHEAD='' cCMD='' cDIM='' cEND='' cOFF=''
fi

head_() { printf "\n${cHEAD}━━ %s${cOFF}\n" "$*"; sleep "$P"; }
note() { printf "${cDIM}%s${cOFF}\n" "$*"; }
cmd() { printf "${cCMD}\$ %s${cOFF}\n" "$*"; }
pause() { sleep "$P"; }
indent() { sed 's/^/    /'; }
# show FILE [MAX]   prints the file, indented; past MAX lines it says how many it cut.
show() {
  sw_n=$(wc -l < "$1" | tr -d ' ')
  sw_m=${2:-1000}
  head -n "$sw_m" "$1" | cut -c1-240 | indent
  if [ "$sw_n" -gt "$sw_m" ]; then note "    … (cut: $((sw_n - sw_m)) more lines)"; fi
}

ok() { PASS=$((PASS + 1)); printf 'ok   %s\n' "$*"; }
bad() { FAILED=$((FAILED + 1)); printf 'FAIL %s\n' "$*"; }
skip() { SKIPPED=$((SKIPPED + 1)); printf 'skip %s\n' "$*"; }
# check MESSAGE COMMAND...   ok when the command succeeds.
check() { msg=$1; shift; if "$@" >/dev/null 2>&1; then ok "$msg"; else bad "$msg"; fi; }
# eq MESSAGE GOT WANT   ok when the two are the same string.
eq() { if [ "$2" = "$3" ]; then ok "$1"; else bad "$1 (got '$2', want '$3')"; fi; }
not() { ! "$@"; }
# halt STATUS MESSAGE   a step failed that the rest stands on: the script stops.
halt() {
  FAILED=$((FAILED + 1))
  printf 'FAIL %s\n' "$2"
  printf 'The demo stops here. The trap removes what this run made.\n'
  exit "$1"
}
wait_for() {
  wf_n=$(($1 * 4)); shift
  while [ "$wf_n" -gt 0 ]; do
    "$@" >/dev/null 2>&1 && return 0
    sleep 0.25
    wf_n=$((wf_n - 1))
  done
  "$@" >/dev/null 2>&1
}
need() { nd_s=$1 nd_m=$2; shift 2; wait_for "$nd_s" "$@" || halt 2 "$nd_m, within $nd_s seconds"; }
# standin_only MESSAGE COMMAND...   a check that reads the stand-in's record:
# with a real key there is no record, and the check prints skip.
standin_only() {
  so_m=$1; shift
  if [ "$WAY" = standin ]; then "$@"; else skip "$so_m (needs the stand-in's record)"; fi
}

# ---- the command line, from the host ---------------------------------------------

# sl NAME LIMIT ARG...   runs "sealab ARG..." from the host, with a time limit.
# NAME.out holds its standard output, NAME.err its standard error, and
# NAME.status its exit status.
sl() {
  sl_n=$1 sl_l=$2; shift 2
  timeout "$sl_l" "$S" "$@" < /dev/null > "$T/$sl_n.out" 2> "$T/$sl_n.err"
  echo $? > "$T/$sl_n.status"
  [ "$(cat "$T/$sl_n.status")" = 124 ] && bad "sealab $1 $2 passed its time limit of $sl_l seconds"
  return 0
}
status_of() { cat "$T/$1.status" 2>/dev/null; }
# code_of NAME   the member code of the error that NAME printed with --json.
code_of() { jq -r '.code // "none"' "$T/$1.out" 2>/dev/null; }
# shows NAME   what the command printed on standard output, then on standard error.
shows() {
  show "$T/$1.out" "${2:-1000}"
  sed 's/^/    stderr: /' "$T/$1.err"
}
listj() { "$S" task list --realm "$R" --json; }
state_of() { listj | jq -r --arg i "$1" '[.tasks[] | select(.id == $i) | .state][0] // "gone"'; }
is_running() { [ "$(state_of "$1")" = running ]; }
# task_id REALM LABEL   the id of the task with that label in that realm.
task_id() { "$S" task show --realm "$1" "$2" --json 2>/dev/null | jq -r '.id // empty'; }
# end_of ID   the end of a task: its state, its exit status and its reason. It
# waits for the end first: task run can return before task show holds it.
end_of() {
  "$S" task wait --for 30s "$1" >/dev/null 2>&1
  "$S" task show "$1" --json 2>/dev/null | jq -r '"\(.state) \(.exit_code // "none") \(.reason // "none")"'
}
# pong NAME LABEL   runs the agent's task PONG through the proxy, as a task
# of the realm with the label LABEL, and shows what it printed. PONG_J is the
# journal's cursor and PONG_R the record's count of lines before it, and
# PONG_ID the task's id.
pong() {
  PONG_J=$(jcur) PONG_R=$(rec_lines)
  cmd "sealab task run --realm $R --label $2 agent -- claude '$PONG'"
  sl "$1" "$LIMIT" task run --realm "$R" --label "$2" agent -- claude "$PONG"
  shows "$1"
  PONG_ID=$(task_id "$R" "$2")
}
# pong_call   the Linker's line of a connection of the task PONG_ID, with
# status 101, that the service of the host SVC_team took.
pong_call() { jhas "$PONG_J" sealab-linker 'msg=connection' "realm=$PONG_ID " "service=model/anthropic status=101 " "host_service=$SVC_team"; }
# pong_keys   the key and the check of each call of ping.json since PONG_R.
pong_keys() { rec_since "$PONG_R" | jq -r 'select(.script == "ping.json") | "\(.auth.key) \(.auth.passed)"' | sort -u; }

# ---- systemd, the kernel, the journal and the stand-in's record -------------------

loaded() { systemctl --user show -p LoadState --value "$1" 2>/dev/null; }
invocation() { systemctl --user show -p InvocationID --value "$1" 2>/dev/null; }
slice_of() { echo "sealab-realm-$1.slice"; }
cgroup_of() { systemctl --user show -p ControlGroup --value "$1"; }
oom_kills() { awk '$1 == "oom_kill" {print $2}' "$CG$(cgroup_of "$1")/memory.events"; }
jcur() { journalctl --user -n 0 --show-cursor --no-pager 2>/dev/null | sed -n 's/^-- cursor: //p'; }
# jlines CURSOR UNIT TEXT...   the unit's lines after the cursor that hold every TEXT.
jlines() {
  jl_c=$1 jl_u=$2; shift 2
  journalctl --user -u "$jl_u" --after-cursor "$jl_c" -o cat --no-pager 2>/dev/null > "$T/jl" || return 1
  for jl_t in "$@"; do grep -F -- "$jl_t" "$T/jl" > "$T/jl.next"; mv "$T/jl.next" "$T/jl"; done
  sed 's/^time=[^ ]* level=[A-Z]* //' "$T/jl"
}
jhas() { [ -n "$(jlines "$@")" ]; }
rec_lines() { if [ -f "$T/record.jsonl" ]; then wc -l < "$T/record.jsonl" | tr -d ' '; else echo 0; fi; }
rec_since() { tail -n "+$(($1 + 1))" "$T/record.jsonl" 2>/dev/null; }
standin_up() { [ "$(curl -s -o /dev/null -w '%{http_code}' "http://$STANDIN_ADDR:$STANDIN_PORT/")" = 404 ]; }

# The state of the host, to compare at the end. The services, the secrets and
# the Quadlet files show names, types and modes, and never a key.
services_state() { find "$SERVICES" -printf '%P %y %m\n' 2>/dev/null | sort; }
units_state() { find "$UNITS" -maxdepth 1 -type f -exec sha256sum {} + 2>/dev/null | sort; }
secrets_state() { find "$SECRETS" -printf '%P %y %m\n' 2>/dev/null | sort; }
our_units() { systemctl --user list-units --all --plain --no-legend 'sealab-svc-demo.*' 2>/dev/null; }
our_realm() { "$S" realm show "$R" >/dev/null 2>&1; }

# ---- the keys ------------------------------------------------------------------
# keycount KEYFILE COMMAND...   prints "N of M": the lines of the command's
# output that hold the key, and all its lines, or "failed S" when the command
# exits with status S. grep reads the key from the file itself, on its
# descriptor 4, so the key is in no argument and no variable. The command runs
# with descriptor 4 closed, so it cannot read the key. sed strips the white
# space around the key, as the inference service does.
keycount() {
  kc_key=$1; shift
  rm -f "$T/kc.status" "$T/kc.lines"
  sed -e 's/^[[:space:]]*//' -e 's/[[:space:]]*$//' -e '/^$/d' "$kc_key" | {
    exec 4<&0
    { "$@" < /dev/null 4<&- 2>/dev/null; echo $? > "$T/kc.status"; } | tr '\000' '\n' 4<&- |
      awk -v f="$T/kc.lines" '{print} END {print NR > f}' 4<&- |
      grep -a -c -F -f /dev/fd/4
  } > "$T/kc.hits"
  kc_s=$(cat "$T/kc.status" 2>/dev/null)
  if [ "$kc_s" != 0 ]; then echo "failed ${kc_s:-?}"; return; fi
  printf '%s of %s\n' "$(cat "$T/kc.hits")" "$(cat "$T/kc.lines")"
}
# nokey MESSAGE COMMAND...   for each key: ok when the command succeeds,
# prints at least one line, and no line holds the key.
nokey() {
  nk_msg=$1; shift
  for nk_key in $KEYS; do
    nk_got=$(keycount "$nk_key" "$@")
    case $nk_got in
      failed*) bad "$nk_msg: the search could not read its source (status ${nk_got#failed })" ;;
      "0 of 0") bad "$nk_msg: the search read nothing" ;;
      "0 of "*) ok "$nk_msg: $nk_got lines hold the key of ${nk_key%/key}" ;;
      *) bad "$nk_msg: $nk_got lines hold the key of ${nk_key%/key}" ;;
    esac
  done
}
# inside CONTAINER   the environment and the arguments of every process in it.
inside() {
  podman exec "$1" sh -c 'n=0
    for p in /proc/[0-9]*; do
      if cat $p/environ $p/cmdline 2>/dev/null; then n=$((n + 1)); echo
      elif [ -d $p ]; then exit 3; fi
    done
    [ $n -gt 0 ]'
}
# stream_of STREAM ID   what the Runner kept of one stream of a task: out or
# err. It reads the stream by itself from /sys/task/Output, whose body holds
# that stream alone, with no notice of the command. The body names the task by
# its id alone: with realm, Output takes only a task that runs directly in that
# realm, and the ids come from a list of the tree, which also holds the tasks
# that a task ran and the tasks of the realms below.
stream_of() {
  case $1 in
    out) so_stream=stdout ;;
    *) so_stream=stderr ;;
  esac
  "$S" service call /sys/task/Output "$(jq -nc --arg t "$2" --arg s "$so_stream" '{task: $t, stream: $s}')"
}
# nokey_streams MESSAGE IDS   for each key: ok when each search of one stream of
# one task succeeds, the searches read at least one line together, and no line
# holds the key. A stream is searched by itself, so that a key that one stream
# holds whole is not missed.
nokey_streams() {
  ns_msg=$1
  for ns_key in $KEYS; do
    ns_hits=0 ns_lines=0 ns_failed=''
    for ns_id in $2; do
      for ns_stream in out err; do
        ns_got=$(keycount "$ns_key" stream_of "$ns_stream" "$ns_id")
        case $ns_got in
          failed*) ns_failed=${ns_got#failed } ;;
          *) ns_hits=$((ns_hits + ${ns_got%% of *})); ns_lines=$((ns_lines + ${ns_got##* of })) ;;
        esac
      done
    done
    if [ -n "$ns_failed" ]; then
      bad "$ns_msg: the search could not read its source (status $ns_failed)"
    elif [ "$ns_lines" = 0 ]; then
      bad "$ns_msg: the search read nothing"
    elif [ "$ns_hits" = 0 ]; then
      ok "$ns_msg: $ns_hits of $ns_lines lines hold the key of ${ns_key%/key}"
    else
      bad "$ns_msg: $ns_hits of $ns_lines lines hold the key of ${ns_key%/key}"
    fi
  done
}

# ---- the trap: remove what this run made, by exact name --------------------------

remove_ours() {
  [ "$MADE_REALM" = yes ] || return 0
  ro_n=0
  while our_realm; do
    ro_out=$("$S" realm remove "$R" 2>&1) && return 0
    ro_n=$((ro_n + 1))
    if [ "$ro_n" -ge 40 ]; then
      echo "demo.sh: the realm $R stays: $ro_out. Remove it with: sealab realm remove $R" >&2
      RESTORE_FAILED=yes; return 1
    fi
    sleep 0.5
  done
}
restore_host() {
  if [ "$RESTORED" = yes ]; then [ -n "$T" ] && rm -rf "$T"; return 0; fi
  RESTORED=yes
  trap '' INT TERM HUP
  if [ "$STATE_CAPTURED" != yes ]; then [ -n "$T" ] && rm -rf "$T"; return 0; fi
  for rh_p in $BGS; do kill "$rh_p" 2>/dev/null; done
  remove_ours
  for rh_p in $BGS; do wait "$rh_p" 2>/dev/null; done
  BGS=''
  if [ -n "$STANDIN_PID" ]; then kill "$STANDIN_PID" 2>/dev/null; wait "$STANDIN_PID" 2>/dev/null; STANDIN_PID=''; fi
  rh_reload=no
  for rh_i in main team; do
    eval "rh_st=\$STARTED_$rh_i rh_mu=\$MADE_UNIT_$rh_i rh_u=\$UNIT_$rh_i rh_c=\$CTR_$rh_i rh_s=\$SVC_$rh_i"
    if [ "$rh_st" = yes ] && [ "$(loaded "$rh_u")" != not-found ] && ! systemctl --user stop "$rh_u" 2>/dev/null; then
      echo "demo.sh: systemctl --user stop $rh_u failed: stop it, and remove $UNITS/$rh_c.container." >&2
      RESTORE_FAILED=yes
    fi
    if [ "$rh_mu" = yes ]; then rm -f "$UNITS/$rh_c.container"; rh_reload=yes; fi
    # The unit made the directory, and the preflight saw none: it is this run's.
    if [ "$rh_st" = yes ] && [ -d "$SERVICES/$rh_s" ] && [ ! -L "$SERVICES/$rh_s" ]; then
      rm -f "$SERVICES/$rh_s/service.sock"
      rmdir "$SERVICES/$rh_s" 2>/dev/null || { echo "demo.sh: $SERVICES/$rh_s holds a file that the demo did not make, and stays." >&2; RESTORE_FAILED=yes; }
    fi
  done
  if [ "$rh_reload" = yes ]; then
    systemctl --user daemon-reload || { echo "demo.sh: systemctl --user daemon-reload failed: run it." >&2; RESTORE_FAILED=yes; }
    systemctl --user reset-failed "$UNIT_main" 2>/dev/null
    systemctl --user reset-failed "$UNIT_team" 2>/dev/null
  fi
  for rh_i in main team; do
    eval "rh_m=\$MADE_SECRET_$rh_i rh_s=\$SVC_$rh_i"
    if [ "$rh_m" = yes ]; then
      rm -f "$SECRETS/$rh_s/key"
      rmdir "$SECRETS/$rh_s" 2>/dev/null || { echo "demo.sh: $SECRETS/$rh_s holds a file that the demo did not make, and stays." >&2; RESTORE_FAILED=yes; }
    fi
  done
  [ "$MADE_SECRETS" = yes ] && rmdir "$SECRETS" 2>/dev/null
  remove_ours
  [ "$RESTORE_FAILED" = yes ] && echo "demo.sh: the host is not wholly restored; see the lines above." >&2
  [ -n "$T" ] && rm -rf "$T"
}
trap restore_host EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

# ---- preflight: it changes nothing ------------------------------------------------

for tool in jq curl podman systemctl journalctl timeout sha256sum; do
  command -v "$tool" >/dev/null 2>&1 || { echo "demo.sh needs $tool on the PATH." >&2; exit 2; }
done
command -v "$S" >/dev/null 2>&1 || [ -x "$S" ] || { echo "demo.sh cannot find '$S'. Build it (CGO_ENABLED=0 go build -o bin/sealab ./cmd/sealab), or set SEALAB." >&2; exit 2; }
"$S" realm --help >/dev/null 2>&1 || { echo "demo.sh: '$S' has no command realm: it is older than the command line of nouns and verbs. Build it, or set SEALAB." >&2; exit 2; }
"$S" realm list >/dev/null 2>&1 || { echo "The host's socket does not answer: $S realm list" >&2; exit 2; }
for img in "$BASE" "$AGENT" "$PIMAGE"; do
  podman image exists "$img" || { echo "demo.sh: the image $img is missing. docs/reference/install.md, \"Install\", builds it." >&2; exit 2; }
done
# The realm of the demo takes the words base and agent of the root.
for word in "base=$BASE" "agent=$AGENT"; do
  "$S" realm show --json 2>/dev/null | jq -e --arg w "$word" 'any(.images[]?; "\(.image)=\(.source)" == $w)' >/dev/null ||
    { echo "demo.sh: the root does not hold the image $word. Give it with: sealab realm bind --image $word" >&2; exit 2; }
done
[ "${XDG_RUNTIME_DIR:-$RT}" = "$RT" ] || { echo "demo.sh needs XDG_RUNTIME_DIR to be $RT, where the installed units keep their sockets." >&2; exit 2; }
case $SECRETS in
  /*[!$SAFE]*|[!/]*) echo "HOME must be an absolute path of letters, digits and . _ / @ + -: a unit names the secrets below it." >&2; exit 2 ;;
esac
if [ -n "$KEY_FILE" ]; then
  # The way of a real key: both services name the secret of KEY_FILE, and
  # call the provider. The script neither reads nor copies the key.
  WAY=key
  KIND=${KEY_KIND:-auto}
  case $KIND in
    auto|key|token) ;;
    *) echo "KEY_KIND must be auto, the kind by the prefix sk-ant-api or sk-ant-oat; key, for an API key; or token, for a token of claude setup-token." >&2; exit 2 ;;
  esac
  case $KEY_FILE in
    "$SECRETS"/*/key) ;;
    *) echo "KEY_FILE must be the file key of a secret, $SECRETS/<name>/key: a unit names the secret's directory, and the program reads the file key in it." >&2; exit 2 ;;
  esac
  KEYDIR=${KEY_FILE%/key}
  case ${KEYDIR#"$SECRETS"/} in
    ''|*[!A-Za-z0-9_.]*|.*|*.|*..*) echo "KEY_FILE names a secret whose name is not the name of a service: parts of letters, digits and underscores, joined by dots." >&2; exit 2 ;;
    demo.main|demo.team) echo "KEY_FILE is in the secret ${KEYDIR#"$SECRETS"/}, which the demo makes with the stand-in. Place the key in a secret of another name." >&2; exit 2 ;;
  esac
  if [ -L "$KEY_FILE" ] || [ ! -f "$KEY_FILE" ]; then echo "KEY_FILE is not a regular file: the program refuses a link and anything that is not a file." >&2; exit 2; fi
  case $(stat -c %a "$KEY_FILE") in 600|400) ;; *) echo "KEY_FILE has mode $(stat -c %a "$KEY_FILE"); the program takes only 0600 or 0400." >&2; exit 2 ;; esac
  if [ -L "$KEYDIR" ]; then echo "The directory of KEY_FILE is a link: the program refuses it." >&2; exit 2; fi
  case $(stat -c %a "$KEYDIR") in 700|500) ;; *) echo "The directory of KEY_FILE has mode $(stat -c %a "$KEYDIR"); the program takes only 0700 or 0500." >&2; exit 2 ;; esac
  LIMIT=600
else
  WAY=standin
  [ -n "$KEY_KIND" ] && { echo "KEY_KIND needs KEY_FILE." >&2; exit 2; }
  [ -n "$STANDIN_ADDR" ] || { echo "demo.sh cannot find the host's address. Set STANDIN_ADDR." >&2; exit 2; }
  command -v go >/dev/null 2>&1 || [ -x "$PROVIDER" ] || { echo "demo.sh needs go, or PROVIDER naming a built stand-in." >&2; exit 2; }
  standin_up && { echo "demo.sh: something answers on $STANDIN_ADDR:$STANDIN_PORT already. Set STANDIN_PORT." >&2; exit 2; }
  LIMIT=180
fi
# A check that a real model can fail says so.
MARK=''
[ "$WAY" = key ] && MARK=' [depends on the model]'
[ -d "$SERVICES" ] && [ ! -L "$SERVICES" ] || { echo "demo.sh: $SERVICES is not a directory: install the Linker's unit (docs/reference/install.md, \"Install\")." >&2; exit 2; }
[ -d "$UNITS" ] && [ ! -L "$UNITS" ] || { echo "demo.sh: $UNITS, the user's Quadlet directory, is not a directory." >&2; exit 2; }
for pf_i in main team; do
  eval "pf_c=\$CTR_$pf_i pf_s=\$SVC_$pf_i"
  if [ -e "$UNITS/$pf_c.container" ] || [ -L "$UNITS/$pf_c.container" ]; then
    echo "$UNITS/$pf_c.container exists: the demo writes that file itself, and does not change one that it did not write." >&2; exit 2
  fi
  if [ "$(loaded "$pf_c.service")" != not-found ]; then
    echo "systemd has a unit $pf_c.service: the demo starts a unit of that name, and does not change one that it did not write." >&2; exit 2
  fi
  if podman container exists "$pf_c" 2>/dev/null; then
    echo "A container $pf_c exists: the demo's unit runs a container of that name." >&2; exit 2
  fi
  if [ -e "$SERVICES/$pf_s" ] || [ -L "$SERVICES/$pf_s" ]; then
    echo "$SERVICES/$pf_s exists: the demo's service makes that directory." >&2; exit 2
  fi
  if [ -e "$SECRETS/$pf_s" ] || [ -L "$SECRETS/$pf_s" ]; then
    echo "$SECRETS/$pf_s exists: the demo makes that secret itself, with a made-up key." >&2; exit 2
  fi
done
if [ -n "$(our_units)" ]; then
  echo "systemd has a unit sealab-svc-demo.*: the demo makes only units of that name, and a run before it may have left one." >&2; exit 2
fi
if our_realm; then
  echo "A realm $R exists: the demo makes the realm $R and removes it at its end. Remove it first with: sealab realm remove $R" >&2; exit 2
fi
START_TIME=$(date +%s)
SERVICES_BEFORE=$(services_state)
UNITS_BEFORE=$(units_state)
SECRETS_BEFORE=$(secrets_state)
STATE_CAPTURED=yes
T=$(mktemp -d "${TMPDIR:-/tmp}/sealab-demo.XXXXXX") || exit 2
chmod 700 "$T"

printf "${cBOLD}sealab: closed sets of capabilities for work to happen in${cOFF}\n"
note "A realm is a closed set of names: it reaches exactly what its maker bound into it, and nothing else."
note "A task is a program that runs in a realm, in a container with no network by default. The operator, a person or an agent, decides what each realm holds."
note "The demo starts from a host that runs the Linker and the Runner, and nothing of the demo. It works in one realm, $R, and one command removes it at the end."
if [ "$WAY" = standin ]; then
  note "The program behind each service of the host is the inference service, sealab-svc-anthropic. It calls a stand-in for the provider, demo/provider, on this host: no real key and no real model take part."
else
  note "KEY_FILE: the program behind each service of the host calls the provider with the credential of ${KEY_FILE%/key}, as KEY_KIND=$KIND. The script never reads the key. A check that depends on what the model does says so."
fi
note "sealab here is $S. Each line that starts with ok, FAIL or skip is one check."
pause

# ---- 1. the host level is systemd's --------------------------------------------

head_ "1. The host level is systemd's."
note "A service of the host is a unit of systemd that the operator owns. sealab prints the unit and keeps nothing: systemd starts the program, supervises it and restarts it."
note "The demo's two services, $SVC_main and $SVC_team, run the same program, each with a key of its own."
if [ "$WAY" = standin ]; then
  note "First the keys: two made-up keys, each in a secret of its own, a directory of mode 0700."
  if [ ! -d "$SECRETS" ]; then
    mkdir -p -m 0700 "$SECRETS" || halt 2 "the demo cannot make $SECRETS"
    MADE_SECRETS=yes
  fi
  for mk in main team; do
    eval "mk_s=\$SVC_$mk"
    mkdir -m 0700 "$SECRETS/$mk_s" || halt 2 "the demo cannot make the secret $mk_s"
    eval "MADE_SECRET_$mk=yes"
    (umask 077; printf 'sk-ant-api03-made-up-demo-%s-%s\n' "$mk" "$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n')" > "$SECRETS/$mk_s/key") || halt 2 "the demo cannot write the made-up key of $mk_s"
  done
  KEYDIR_main=$SECRETS/$SVC_main KEYDIR_team=$SECRETS/$SVC_team
  KEY_main=$KEYDIR_main/key KEY_team=$KEYDIR_team/key
  KEYS="$KEY_main $KEY_team"
  cmd "ls -l $KEYDIR_main $KEYDIR_team   (each key is made up, and the demo never prints one)"
  ls -l "$KEYDIR_main" "$KEYDIR_team" | indent
  note "The stand-in for the provider listens on the host. It knows both keys, and records each call that reaches it."
  PROVIDER=${PROVIDER:-$T/provider}
  if [ ! -x "$PROVIDER" ]; then
    (cd "$REPO" && go build -o "$PROVIDER" ./demo/provider) || halt 2 "the stand-in does not build"
  fi
  cmd "provider --listen $STANDIN_ADDR:$STANDIN_PORT --script ping.json --script agent.json --record <record> --auto $KEY_main --auto $KEY_team"
  (cd "$HERE/provider" && exec "$PROVIDER" --listen "$STANDIN_ADDR:$STANDIN_PORT" \
    --script ping.json --script agent.json --record "$T/record.jsonl" \
    --auto "$KEY_main" --auto "$KEY_team") > "$T/standin.log" 2>&1 &
  STANDIN_PID=$!
  need 10 "the stand-in answers on $STANDIN_ADDR:$STANDIN_PORT" standin_up
  head -n 1 "$T/standin.log" | indent
  PROGARGS="--insecure-upstream $UPSTREAM"
else
  note "Both name the secret of KEY_FILE, ${KEY_FILE%/key}, which the demo neither reads nor copies."
  KEYDIR_main=$KEYDIR KEYDIR_team=$KEYDIR
  KEY_main=$KEY_FILE KEY_team=$KEY_FILE
  KEYS=$KEY_FILE
  PROGARGS="--kind $KIND"
fi
pause

note "sealab host unit prints a unit from a few arguments: the name, the image, the secret's directory, the network, and the program's own arguments after --."
UNITARGS_main="$SVC_main --image $PIMAGE --secret $KEYDIR_main --network -- $PROGARGS"
UNITARGS_team="$SVC_team --image $PIMAGE --secret $KEYDIR_team --network -- $PROGARGS"
cmd "sealab host unit $UNITARGS_main"
# shellcheck disable=SC2086
"$S" host unit $UNITARGS_main > "$T/unit.main" 2> "$T/unit.err" || halt 2 "sealab host unit refused the unit of $SVC_main: $(cat "$T/unit.err")"
show "$T/unit.main"
eq "systemd knows no unit $UNIT_main yet: to print a unit starts nothing" "$(loaded "$UNIT_main")" not-found
pause
note "The unit of $SVC_team is the same command with its own name and its own secret. The difference between the two units:"
cmd "sealab host unit $UNITARGS_team"
# shellcheck disable=SC2086
"$S" host unit $UNITARGS_team > "$T/unit.team" 2> "$T/unit.err" || halt 2 "sealab host unit refused the unit of $SVC_team: $(cat "$T/unit.err")"
cmd "diff <the unit of $SVC_main> <the unit of $SVC_team>"
diff "$T/unit.main" "$T/unit.team" | indent
pause

note "The operator puts each unit where systemd reads units, and uses systemctl."
for pi in main team; do
  eval "pi_c=\$CTR_$pi pi_a=\$UNITARGS_$pi"
  cmd "sealab host unit $pi_a > $UNITS/$pi_c.container"
  (set -C; cat "$T/unit.$pi" > "$UNITS/$pi_c.container") 2>/dev/null || halt 2 "the demo cannot write $UNITS/$pi_c.container, or it exists now"
  eval "MADE_UNIT_$pi=yes"
done
cmd "systemctl --user daemon-reload"
systemctl --user daemon-reload || halt 2 "systemctl --user daemon-reload failed"
cmd "systemctl --user start $UNIT_main $UNIT_team"
STARTED_main=yes STARTED_team=yes
systemctl --user start "$UNIT_main" "$UNIT_team" || halt 2 "systemctl --user start failed: journalctl --user -u $UNIT_main says why"
cmd "systemctl --user status $UNIT_main"
systemctl --user status "$UNIT_main" --no-pager --lines=0 > "$T/status" 2>&1
sed -n '1,/CGroup:/p' "$T/status" | cut -c1-200 | indent
note "    … (cut: the processes)"
pause
for ci in main team; do
  eval "ci_u=\$UNIT_$ci ci_c=\$CTR_$ci ci_k=\$KEYDIR_$ci"
  eq "systemd runs $ci_u, from the printed file" "$(systemctl --user is-active "$ci_u") $(systemctl --user show -p SourcePath --value "$ci_u")" "active $UNITS/$ci_c.container"
  podman inspect "$ci_c" > "$T/inspect.$ci" 2>/dev/null
  eq "its container mounts its secret read-only, and has a read-only root, no capability and no new privileges" \
    "$(jq -r '.[0] | [([.Mounts[] | select(.Destination == "/run/sealab/secret") | "\(.Source) rw=\(.RW)"] | join(",")),
      "ro=\(.HostConfig.ReadonlyRootfs)", "caps=\(.EffectiveCaps // [] | length)", "nnp=\(any(.HostConfig.SecurityOpt[]?; . == "no-new-privileges"))"] | join(" ")' "$T/inspect.$ci" 2>/dev/null)" \
    "$ci_k rw=false ro=true caps=0 nnp=true"
done
pause

# ---- 2. the Linker discovers a service by its socket -------------------------------

head_ "2. The Linker discovers a service by its socket."
note "Nothing registers a service. Its program serves on a socket in the directory of the host's services, and the directory's name is the service's name."
LINKER_INV=$(invocation sealab-linker)
need 15 "the program of $SVC_main serves on its socket" test -S "$SERVICES/$SVC_main/service.sock"
need 15 "the program of $SVC_team serves on its socket" test -S "$SERVICES/$SVC_team/service.sock"
cmd "ls -l $SERVICES $SERVICES/*"
ls -l "$SERVICES" "$SERVICES/$SVC_main" "$SERVICES/$SVC_team" | indent
note "The Linker reads the directory when someone asks. sealab service list asks each service for its description, with the protocol that the service states."
proto() { "$S" service list --json 2>/dev/null | jq -r --arg s "$1" '[.services[] | select(.service == "/" + $s) | .protocol // .error.code // "none"] | join(" ")'; }
listed() { [ "$(proto "$1")" = "$PROTOCOL" ]; }
wait_for 15 listed "$SVC_main"
wait_for 15 listed "$SVC_team"
cmd "sealab service list"
"$S" service list 2>&1 | indent
eq "the host lists both services with the protocol that each states" "$(proto "$SVC_main") $(proto "$SVC_team")" "$PROTOCOL $PROTOCOL"
pause
note "The operator stops $SVC_main with systemctl. Its directory stays with no socket, and the listing shows that the service does not answer."
cmd "systemctl --user stop $UNIT_main"
systemctl --user stop "$UNIT_main" || bad "systemctl --user stop $UNIT_main"
cmd "sealab service list"
"$S" service list 2>&1 | cut -c1-160 | indent
eq "the host lists $SVC_main as unavailable" "$(proto "$SVC_main")" unavailable
pause
cmd "systemctl --user start $UNIT_main"
systemctl --user start "$UNIT_main" || bad "systemctl --user start $UNIT_main"
wait_for 15 listed "$SVC_main"
cmd "sealab service list"
"$S" service list 2>&1 | indent
eq "the host lists $SVC_main again, with its protocol" "$(proto "$SVC_main")" "$PROTOCOL"
eq "the Linker did not restart for it: its invocation of systemd is the one before the act" "$(invocation sealab-linker)" "$LINKER_INV"
pause

# ---- 3. a realm with a name --------------------------------------------------------

head_ "3. A realm named $R, which holds /model/anthropic."
note "The operator makes the realm $R. It holds two names: /model/anthropic, which leads to the host's $SVC_team, and /sys/service, which says what the realm holds. It has no process: nothing runs in it until a task runs."
note "Its limits bind all of its tasks together: 512 MiB of memory, and 256 processes and threads."
cmd "sealab realm new $R --bind /model/anthropic=/$SVC_team --bind /sys/service --memory 512M --processes 256 --image base --image agent"
sl new3 15 realm new "$R" --bind "/model/anthropic=/$SVC_team" --bind /sys/service --memory 512M --processes 256 --image base --image agent
[ "$(status_of new3)" = 0 ] && MADE_REALM=yes
shows new3
[ "$MADE_REALM" = yes ] || halt 2 "sealab realm new $R failed"
"$S" realm show "$R" --json > "$T/realm3.json"
R1=$(jq -r .id "$T/realm3.json")
eq "the realm holds /model/anthropic, which leads to $SVC_team, and /sys/service, each with its protocol" \
  "$(jq -r '[.services[] | "\(.name)=\(.to) \(.protocol)"] | join(", ")' "$T/realm3.json")" "/model/anthropic=/$SVC_team $PROTOCOL, /sys/service=/sys/service $SERVICE_PROTOCOL"
pause
note "The realm is a slice of systemd's, and its limits are the slice's. The kernel holds them."
cmd "systemctl --user show -p MemoryMax -p MemorySwapMax -p TasksMax $(slice_of "$R1")"
systemctl --user show -p MemoryMax -p MemorySwapMax -p TasksMax "$(slice_of "$R1")" | indent
CG_R1=$CG$(cgroup_of "$(slice_of "$R1")")
eq "the kernel holds the realm's limits: memory.max 512 MiB, memory.swap.max 0, pids.max 256" \
  "$(cat "$CG_R1/memory.max") $(cat "$CG_R1/memory.swap.max") $(cat "$CG_R1/pids.max")" "536870912 0 256"
pause

# ---- 4. tasks --------------------------------------------------------------------

head_ "4. Tasks: cheap, with a label, several at once."
note "A task names its realm, an image and its own arguments after --. It holds what its realm holds, under the same names."
note "The base image runs what follows -- as a command. Two tasks sleep 20 seconds. With --detach, the command prints the task's id and returns."
cmd "sealab task run --detach --realm $R --label a base -- sleep 20"
sl runa 15 task run --detach --realm "$R" --label a base -- sleep 20
shows runa
cmd "sealab task run --detach --realm $R --label b base -- sleep 20"
sl runb 15 task run --detach --realm "$R" --label b base -- sleep 20
shows runb
TA=$(head -n 1 "$T/runa.out") TB=$(head -n 1 "$T/runb.out")
wait_for 30 eval 'is_running "$TA" && is_running "$TB"'
eq "both tasks run at once" "$(status_of runa) $(status_of runb) $(state_of "$TA") $(state_of "$TB")" "0 0 running running"
check "each task that runs has a socket of its own" eval 'test -S "$REALMS/$TA/sealab.sock" && test -S "$REALMS/$TB/sealab.sock"'
CG_TA=$(cgroup_of "sealab-realm-$R1-$TA.service")
case $CG_TA in
  "${CG_R1#$CG}"/*) ok "the cgroup of a task is inside the realm's slice, so the realm's limits bind it" ;;
  *) bad "the cgroup of a task is inside the realm's slice (realm '${CG_R1#$CG}', task '$CG_TA')" ;;
esac
pause
note "A third task runs as a tool: the command prints what the task printed, and exits with its status. It prints every process that it can see."
LISTPROCS='for p in /proc/[0-9]*; do printf "%s %s\n" ${p#/proc/} "$(tr "\0" " " < $p/cmdline)"; done'
cmd "sealab task run --realm $R --label c base -- sh -c '$LISTPROCS'"
T0=$(date +%s.%N)
sl runc 60 task run --realm "$R" --label c base -- sh -c "$LISTPROCS"
note "    (the task took $(awk -v a="$T0" -v b="$(date +%s.%N)" 'BEGIN {printf "%.1f", b - a}') seconds, from the command to its end)"
shows runc
eq "the task ends with status 0, and the command exits with it" "$(status_of runc)" 0
check "it sees only its own processes: no 'sleep 20' of the two tasks beside it" not grep -q 'sleep 20' "$T/runc.out"
pause

note "A task that fails: it prints a line on each stream, and exits with status 3."
cmd "sealab task run --realm $R --label fails base -- sh -c 'echo working; echo \"no such file: /data\" >&2; exit 3'"
sl fails 60 task run --realm "$R" --label fails base -- sh -c 'echo working; echo "no such file: /data" >&2; exit 3'
shows fails
TF=$(task_id "$R" fails)
# The list and the show below print the end.
"$S" task wait --realm "$R" --for 30s fails >/dev/null 2>&1
eq "the command exits with the task's status, 3" "$(status_of fails)" 3
pause
note "The tasks of the realm. The two that sleep still run; the two that ended stay, with their status."
cmd "sealab task list --realm $R"
"$S" task list --realm "$R" | indent
pause
note "After its end the failed task stays, with what it printed, until someone removes it, or until a bound drops it. Its label names it in its realm."
cmd "sealab task show --realm $R fails"
"$S" task show --realm "$R" fails | indent
cmd "sealab task output --realm $R fails"
"$S" task output --realm "$R" fails > "$T/fails.output" 2> "$T/fails.errput"
show "$T/fails.output"
show "$T/fails.errput"
eq "task show reads its end: failed, status 3, by itself" "$(end_of "$TF")" "failed 3 self"
eq "task output gives working on standard output and no such file: /data on standard error" "$(cat "$T/fails.output") | $(cat "$T/fails.errput")" "working | no such file: /data"
pause

note "The two tasks that sleep end by themselves. sealab task wait reads the end of each, by its label; an ended task stays, so a wait that begins after the end reads it too."
cmd "sealab task wait --realm $R a; sealab task wait --realm $R b"
sl waita 60 task wait --realm "$R" a
sl waitb 60 task wait --realm "$R" b
cat "$T/waita.out" "$T/waitb.out" | indent
eq "both waits exit 0, and both tasks exited 0 by themselves" "$(status_of waita) $(status_of waitb) $(end_of "$TA") $(end_of "$TB")" "0 0 exited 0 self exited 0 self"
pause

note "One that is stopped. task stop ends a task that runs; the task stays, as stopped, with what it printed. task remove clears a task that ended, and refuses one that runs."
cmd "sealab task run --detach --realm $R --label long base -- sh -c 'echo started; sleep 600'"
sl runlong 15 task run --detach --realm "$R" --label long base -- sh -c 'echo started; sleep 600'
shows runlong
TL=$(head -n 1 "$T/runlong.out")
need 30 "the task long runs" is_running "$TL"
cmd "sealab task remove --realm $R long"
"$S" task remove --realm "$R" long 2>&1 | indent
sl rmlong1 15 task remove --realm "$R" long --json
eq "task remove refuses a task that runs: status 1, invalid_argument, and the task still runs" "$(status_of rmlong1) $(code_of rmlong1) $(state_of "$TL")" "1 invalid_argument running"
cmd "sealab task stop --realm $R long"
sl stoplong 30 task stop --realm "$R" long
shows stoplong
cmd "sealab task output --realm $R long"
"$S" task output --realm "$R" long > "$T/long.output" 2>&1
show "$T/long.output"
eq "after the stop, the task stays, as stopped, and what it printed stays readable" "$(status_of stoplong) $(state_of "$TL") $(cat "$T/long.output")" "0 stopped started"
cmd "sealab task remove --realm $R long"
sl rmlong2 15 task remove --realm "$R" long
shows rmlong2
eq "task remove clears it: the realm lists it no more" "$(status_of rmlong2) $(state_of "$TL")" "0 gone"
pause

# ---- 5. a task asks the realm how to interact ------------------------------------

head_ "5. A task asks the realm how to interact."
note "Inside a task, sealab acts in the realm that the task is in, with no --realm. This is what an agent reads, whole."
note "The base image runs what follows -- as a command, even a command of one word."
cmd "sealab task run --realm $R base -- sealab"
sl top5 60 task run --realm "$R" base -- sealab
shows top5
pause
cmd "sealab task run --realm $R base -- sealab realm show"
sl show5 60 task run --realm "$R" base -- sealab realm show
shows show5
pause
cmd "sealab task run --realm $R base -- sealab service list"
sl list5 60 task run --realm "$R" base -- sealab service list
shows list5
cmd "sealab task run --realm $R base -- sealab service describe /model/anthropic"
sl desc5 60 task run --realm "$R" base -- sealab service describe /model/anthropic
shows desc5
pause
cmd "sealab task run --realm $R base -- sealab service describe /model/anthropic/Messages"
sl ep5 60 task run --realm "$R" base -- sealab service describe /model/anthropic/Messages
shows ep5
pause
note "The same, as a program reads it: --json."
cmd "sealab task run --realm $R --label asks-json base -- sealab realm show --json"
sl json5 60 task run --realm "$R" --label asks-json base -- sealab realm show --json
shows json5
eq "each command exits 0" "$(status_of top5) $(status_of show5) $(status_of list5) $(status_of desc5) $(status_of ep5) $(status_of json5)" "0 0 0 0 0 0"
eq "the task learns its realm, $R, its own id, and its two names, each with its protocol" \
  "$(jq -r '"\(.name) \(.task) \([.services[] | "\(.name) \(.protocol)"] | join(","))"' "$T/json5.out" 2>/dev/null)" "$R $(task_id "$R" asks-json) /model/anthropic $PROTOCOL,/sys/service $SERVICE_PROTOCOL"
eq "nothing that the task read names $SVC_team: it knows the service as /model/anthropic" "$(cat "$T/show5.out" "$T/show5.err" "$T/list5.out" "$T/list5.err" "$T/desc5.out" "$T/desc5.err" "$T/ep5.out" "$T/ep5.err" "$T/json5.out" "$T/json5.err" | grep -c -F "$SVC_team")" 0
pause

# ---- 6. the walls ------------------------------------------------------------------

head_ "6. The walls are where the operator put them."
note "$R holds /model/anthropic, and not /sys/task. A task of $R tries to run a task of its own, and reads the refusal: once as a person reads it, and once as --json, as a program reads it."
note "Then it waits until a call of /sys/task succeeds, and tries again: a name that its maker binds reaches a task that runs, at its next call."
WALLS='sealab task run base -- sh -c "echo helper \$(hostname)"; echo "status $?"
sealab task run --detach --json base -- sh -c "echo helper \$(hostname)"; echo
i=0; until sealab task list >/dev/null 2>&1; do i=$((i + 1)); [ $i -gt 480 ] && exit 9; sleep 0.25; done
echo "--- the realm holds /sys/task now"
sealab task run --label helper base -- sh -c "echo helper \$(hostname)"; echo "status $?"'
printf '%s\n' "$WALLS" | sed 's/^/    | /'
cmd "sealab task run --detach --realm $R --label walls base -- sh -c '<the script above>'"
sl walls 15 task run --detach --realm "$R" --label walls base -- sh -c "$WALLS"
shows walls
TW=$(head -n 1 "$T/walls.out")
refused() { "$S" task output --realm "$R" walls > "$T/walls.so-far" 2> "$T/walls.so-far.err" && [ -s "$T/walls.so-far.err" ] && grep -q '^{' "$T/walls.so-far"; }
need 30 "the task walls reads its refusal" refused
cmd "sealab task output --realm $R walls   (the task still runs)"
{ grep -v '^{' "$T/walls.so-far"; cat "$T/walls.so-far.err"; } | indent
note "    (cut: the line of --json)"
grep '^{' "$T/walls.so-far" | head -n 1 > "$T/refusal.json"
eq "the refusal is not_found, the task's first try exited 1, and the task still runs" \
  "$(jq -r .code "$T/refusal.json" 2>/dev/null) $(grep '^status ' "$T/walls.so-far" | head -n 1) $(state_of "$TW")" "not_found status 1 running"
eq "the refusal names the missing service" \
  "$(jq -r '.message' "$T/refusal.json" 2>/dev/null | grep -cF 'does not hold /sys/task')" "1"
pause

note "While the task waits, the operator looks at its container from the host, with podman. The task has no such door."
C6=sealab-task-$TW
cmd "podman inspect $C6"
podman inspect "$C6" > "$T/inspect6" 2>/dev/null
jq -r '.[0] | "network=\(.HostConfig.NetworkMode) read-only-root=\(.HostConfig.ReadonlyRootfs) capabilities=\(.EffectiveCaps // [] | length) user=\(.Config.User)", (.Mounts[] | "mount \(.Source) -> \(.Destination) rw=\(.RW)")' "$T/inspect6" | indent
eq "the task's container has no network, a read-only root and no capability" \
  "$(jq -r '.[0] | "\(.HostConfig.NetworkMode) \(.HostConfig.ReadonlyRootfs) \(.EffectiveCaps // [] | length)"' "$T/inspect6" 2>/dev/null)" "none true 0"
eq "its one mount is its own directory, at /run/sealab, read-only" \
  "$(jq -r '[.[0].Mounts[] | "\(.Source) \(.Destination) \(.RW)"] | join(";")' "$T/inspect6" 2>/dev/null)" "$REALMS/$TW /run/sealab false"
cmd "podman exec $C6 sh -c 'tail -n +3 /proc/net/dev | cut -d: -f1; grep -H -E \"^(Uid|CapEff)\" /proc/[0-9]*/status'"
podman exec "$C6" sh -c 'tail -n +3 /proc/net/dev | cut -d: -f1; grep -H -E "^(Uid|CapEff)" /proc/[0-9]*/status' > "$T/exec6" 2>/dev/null
show "$T/exec6"
eq "its only network interface is lo" "$(grep -v '/proc/' "$T/exec6" | tr -d ' ' | tr '\n' ' ')" "lo "
eq "every process in it runs as user 1000, not root, with no effective capability" \
  "$(awk '$1 ~ /Uid:$/ {print "uid=" $2} $1 ~ /CapEff:$/ {print "caps=" $2}' "$T/exec6" | sort -u | tr '\n' ' ')" "caps=0000000000000000 uid=1000 "
if [ "$WAY" = standin ]; then
  TARGET=http://$STANDIN_ADDR:$STANDIN_PORT/
  check "the host reaches the stand-in at $TARGET (the control)" standin_up
else
  TARGET=https://api.anthropic.com/
fi
cmd "podman exec $C6 curl -sS -m 5 $TARGET"
# curl's own status tells a connection that fails from a container that is
# gone: with no network, curl gives 6 (no name) or 7 (no route). An exec that
# cannot run gives no status of curl at all.
podman exec "$C6" curl -sS -m 5 -o /dev/null "$TARGET" 2>&1 | indent
CURL6=$(podman exec "$C6" sh -c 'curl -s -m 5 -o /dev/null "$1"; echo "curl=$?"' _ "$TARGET" 2>/dev/null | sed -n 's/^curl=\([0-9]*\)$/\1/p')
case $CURL6 in
  6|7) ok "from inside, a connection to $TARGET fails: curl's status $CURL6, no name or no route" ;;
  '') bad "from inside, a connection to $TARGET fails (the probe did not run: the container is gone)" ;;
  *) bad "from inside, a connection to $TARGET fails (curl's status $CURL6)" ;;
esac
eq "the task's container still ran at the end of the look" "$(podman inspect "$C6" --format '{{.State.Running}}' 2>/dev/null)" true
pause

note "The refusal names the missing service. The operator runs \`sealab realm bind $R --bind /sys/task\`."
cmd "sealab realm bind $R --bind /sys/task"
sl bind6 15 realm bind "$R" --bind /sys/task
shows bind6
cmd "sealab task wait --realm $R walls; sealab task output --realm $R walls"
sl wait6 60 task wait --realm "$R" walls
show "$T/wait6.out"
"$S" task output --realm "$R" walls 2>&1 | grep -v '^{' | indent
note "    (cut: the line of --json)"
TWH=$(listj | jq -r --arg p "$TW" '[.tasks[] | select(.below == $p and .label == "helper") | .id][0] // empty')
eq "the command exits 0, and the same task, with no restart, ran its helper: both exited 0" \
  "$(status_of bind6) $(end_of "$TW") $(end_of "$TWH")" "0 exited 0 self exited 0 self"
pause

note "A task of $R calls /model/anthropic, which it holds, through the proxy: a task of the image agent, which runs claude with the agent's task."
note "The harness speaks the provider's format, and the proxy gives it the name /model/anthropic. A call by hand lacks what the provider requires, such as the header anthropic-version."
pong pong6 pong
TP6=$PONG_ID J6P=$PONG_J R6=$PONG_R
eq "the agent's task ends with status 0$MARK" "$(status_of pong6) $(end_of "$TP6")" "0 exited 0 self"
pause
note "Then a task asks for both services of the host by their own names, and a service of the Runner: it holds none of them."
note "The control is a name that exists nowhere. A wall must answer as the control does, byte for byte, so that a task learns nothing from it. The Linker answers the ask of each of these names by itself, and no server sees it."
J6=$(jcur)
WALL='for s in demo.main demo.team sealab.runner.Write no.such.Service; do r=$(curl -s -m 5 -w " %{http_code}" --unix-socket /run/sealab/sealab.sock -H "Connection: Upgrade" -H "Upgrade: sealab-connect/1" http://sealab/$s); printf "%s -> %s\n" $s "$(printf %s "$r" | tr -d "\n")"; done'
cmd "sealab task run --realm $R --label wall base -- sh -c '$WALL'"
sl wall6 60 task run --realm "$R" --label wall base -- sh -c "$WALL"
show "$T/wall6.out"
T6=$(task_id "$R" wall)
answer6() { grep -F "$1 -> " "$T/wall6.out" | sed 's/^[^>]*-> //'; }
CONTROL=$(answer6 no.such.Service)
eq "the control answers 404, not_found" "$(printf '%s' "$CONTROL" | sed 's/.* //') $(printf '%s' "${CONTROL% *}" | jq -r .code 2>/dev/null)" "404 not_found"
eq "$SVC_main, $SVC_team and sealab.runner.Write each answer as the control, byte for byte" \
  "$(for w in "$SVC_main" "$SVC_team" sealab.runner.Write; do [ "$(answer6 "$w")" = "$CONTROL" ] && echo same || echo "$w differs"; done | sort -u)" same
note "sealab service call of $SVC_main says what the realm holds:"
cmd "sealab task run --realm $R base -- sealab service call $SVC_main/Messages '$BODY'"
"$S" task run --realm "$R" base -- sealab service call "$SVC_main/Messages" "$BODY" 2>&1 | indent
sl wallj 60 task run --realm "$R" base -- sealab service call --json "$SVC_main/Messages" "$BODY"
eq "it exits 1 with not_found" "$(status_of wallj) $(code_of wallj)" "1 not_found"
pause
note "The operator's log, the Linker's, says which service of the host took each connection. No realm can read it."
cmd "journalctl --user -u sealab-linker   (the connections of /model/anthropic)"
{ jlines "$J6P" sealab-linker 'msg=connection' "realm=$TP6 " 'service=model/anthropic '
  jlines "$J6" sealab-linker 'msg=connection' "realm=$T6 "; } > "$T/l6"
show "$T/l6"
check "the agent's connection: service=model/anthropic, status 101, host_service=$SVC_team" pong_call
check "the task's asks: status 404, and no service of the host took one" eval 'jhas "$J6" sealab-linker "realm=$T6 " "status=404" && ! jhas "$J6" sealab-linker "realm=$T6 " host_service'
if [ "$WAY" = standin ]; then
  note "What reached the stand-in for the provider. The task sent no credential; the program behind $SVC_team set its key, which the record names by its file."
  cmd "the stand-in's record of the calls (the members that matter)"
  rec_since "$R6" | jq -c 'select(.script == "ping.json") | {uri, auth, "anthropic-version": .headers["anthropic-version"], "sealab-realm": .headers["sealab-realm"]}' > "$T/rec6"
  show "$T/rec6"
fi
standin_only "each call reached the provider at /v1/messages, with the key of $SVC_team as x-api-key, with anthropic-version, and no Sealab-Realm" eq \
  "each call reached the provider at /v1/messages, with the key of $SVC_team as x-api-key, with anthropic-version, and no Sealab-Realm" \
  "$(jq -r '"\(.uri | split("?")[0]) \(.auth.header) \(.auth.key) \(.auth.passed) \(."anthropic-version" != null) \(."sealab-realm" != null)"' "$T/rec6" 2>/dev/null | sort -u)" "/v1/messages x-api-key $KEY_team true true false"
pause

# ---- 7. realms below a realm -----------------------------------------------------------

head_ "7. A realm below another, and one that a task makes."
note "A realm below another holds nothing until its maker binds a name, and binds only names that the realm above holds. $R/helper holds /sys/service and /sys/task, and not /model/anthropic."
cmd "sealab realm new $R/helper --bind /sys/service --bind /sys/task --image base"
sl new7 15 realm new "$R/helper" --bind /sys/service --bind /sys/task --image base
shows new7
R7=$("$S" realm show "$R/helper" --json | jq -r .id)
note "A task of $R/helper reads its realm, and calls /model/anthropic."
cmd "sealab task run --realm $R/helper base -- sh -c 'sealab realm show; sealab service call /model/anthropic/Messages \"\$1\"' sh '$BODY'"
"$S" task run --realm "$R/helper" base -- sh -c 'sealab realm show; sealab service call /model/anthropic/Messages "$1"' sh "$BODY" 2>&1 | indent
sl in7 60 task run --realm "$R/helper" base -- sh -c 'sealab realm show --json; echo; sealab service call --json /model/anthropic/Messages "$1"; echo "status $?"' sh "$BODY"
eq "The child holds /sys/service and /sys/task alone, its image is base, and the limits of $R bind it." \
  "$(head -n 1 "$T/in7.out" | jq -r '"\([.services[].name] | join(",")) \([.images[].image] | join(",")) \(.memory_max) \(.processes_max)"' 2>/dev/null)" "/sys/service,/sys/task base 536870912 256"
eq "its call of /model/anthropic exits 1 with not_found" "$(grep '^status ' "$T/in7.out") $(grep '^{"code"' "$T/in7.out" | jq -r .code 2>/dev/null)" "status 1 not_found"
pause

note "The memory limit of $R binds the realms below it. A task of $R/helper takes 700 MiB, more than the 512 MiB of $R. The kernel kills it."
KILLS0=$(oom_kills "$(slice_of "$R1")")
cmd "sealab task run --realm $R/helper --label hog base -- sh -c 'x=\$(head -c 700M /dev/zero | tr \"\\0\" x); echo \${#x}'"
sl hog7 60 task run --realm "$R/helper" --label hog base -- sh -c 'x=$(head -c 700M /dev/zero | tr "\0" x); echo ${#x}'
shows hog7
KILLS1=$(oom_kills "$(slice_of "$R1")")
cmd "grep oom_kill $CG_R1/memory.events"
note "    oom_kill $KILLS0 before the task, $KILLS1 after it"
eq "the command exits 137, and the task failed with status 137" "$(status_of hog7) $(end_of "$(task_id "$R/helper" hog)")" "137 failed 137 self"
check "the kernel counted the kill on the slice of $R ($KILLS0 to $KILLS1)" test "$KILLS1" -gt "$KILLS0"
pause

note "What $R/helper cannot be given: a name that $R does not hold, such as the host's $SVC_main, or /sys/realm."
cmd "sealab realm new $R/more --bind /model/anthropic=/$SVC_main"
"$S" realm new "$R/more" --bind "/model/anthropic=/$SVC_main" 2>&1 | indent
sl new7b 15 realm new "$R/more" --bind "/model/anthropic=/$SVC_main" --json
cmd "sealab realm bind $R/helper --bind /sys/realm"
"$S" realm bind "$R/helper" --bind /sys/realm 2>&1 | indent
sl bind7 15 realm bind "$R/helper" --bind /sys/realm --json
eq "both exit 1 with not_found: $R holds neither" "$(status_of new7b) $(code_of new7b) $(status_of bind7) $(code_of bind7)" "1 not_found 1 not_found"
check "no realm $R/more exists" not "$S" realm show "$R/more"
pause

note "A task makes a realm from the inside when its realm holds /sys/realm. The operator binds it into $R."
cmd "sealab realm bind $R --bind /sys/realm"
sl bind7b 15 realm bind "$R" --bind /sys/realm
shows bind7b
note "A task of $R makes the realm nest, which holds /model/anthropic, and ends. The realm belongs to $R, and not to the task: it stays."
cmd "sealab task run --realm $R --label maker base -- sealab realm new nest --bind /model/anthropic"
sl maker7 60 task run --realm "$R" --label maker base -- sealab realm new nest --bind /model/anthropic
shows maker7
cmd "sealab realm show $R/nest"
sl nest7 15 realm show "$R/nest"
shows nest7
eq "the task exited 0; after its end the host reads $R/nest, whose /model/anthropic leads, through /model/anthropic of $R, to $SVC_team" \
  "$(status_of maker7) $(end_of "$(task_id "$R" maker)") $("$S" realm show "$R/nest" --json 2>/dev/null | jq -r '[.services[] | "\(.name)=\(.to)"] | join(",")')" "0 exited 0 self /model/anthropic=/$SVC_team"
pause

# ---- 8. an agent as a task -------------------------------------------------------------

head_ "8. An agent works as a task, and runs a helper of its own."
note "The agent is a task of $R, of the image agent, which runs claude with its task. It runs its helper with sealab task run, and names no service: the helper holds what $R holds."
if [ "$WAY" = standin ]; then
  note "The agent's task. Its model is the stand-in, which plays demo/provider/agent.json:"
else
  note "The agent's task, which the real model reads:"
fi
printf '%s\n' "$TASK_AGENT" | sed 's/^/    | /'
R8=$(rec_lines)
cmd "sealab task run --realm $R --label agent agent -- claude \"<the task>\""
( timeout "$LIMIT" "$S" task run --realm "$R" --label agent agent -- claude "$TASK_AGENT" < /dev/null > "$T/agent.out" 2> "$T/agent.err"
  echo $? > "$T/agent.status" ) &
BGS="$BGS $!"
AGENT_BG=$!
need 60 "the agent's task runs" eval 'TAG=$(task_id "$R" agent) && [ -n "$TAG" ] && is_running "$TAG"'
helper_live() { listj | jq -e --arg p "$TAG" 'any(.tasks[]; .below == $p and .state == "running")' >/dev/null; }
if [ "$WAY" = standin ]; then
  need 120 "the agent runs a helper of its own" helper_live
else
  wait_for "$LIMIT" eval 'helper_live || ! is_running "$TAG"'
fi
note "The tasks of $R while the agent works:"
cmd "sealab task list --realm $R"
"$S" task list --realm "$R" | indent
pause
note "The operator looks into the agent's container. The harness holds a placeholder in place of a key; the key is in the program behind $SVC_team, and in no task."
C8=sealab-task-$TAG
cmd "podman exec $C8 sh -c 'tr \"\\0\" \"\\n\" < /proc/[0-9]*/environ | grep ^ANTHROPIC_API_KEY='"
# The probe compares each value inside the container and gives back two
# counts: the processes that have the variable, and those whose value is not
# the placeholder. No value leaves the container.
PH=$(podman exec "$C8" sh -c 'n=0 other=0
  for p in /proc/[0-9]*; do
    v=$(tr "\0" "\n" < $p/environ 2>/dev/null | grep "^ANTHROPIC_API_KEY=") || continue
    n=$((n + 1))
    [ "$v" = "ANTHROPIC_API_KEY=$1" ] || other=$((other + 1))
  done
  echo "$n $other"' _ "$PLACEHOLDER" 2>/dev/null | grep -E '^[0-9]+ [0-9]+$')
note "    processes with ANTHROPIC_API_KEY, and with a value other than $PLACEHOLDER: ${PH:-no answer}"
case $PH in
  "0 "*|'') bad "ANTHROPIC_API_KEY is the placeholder in every process of the agent that has it (got '${PH:-no answer}')" ;;
  *" 0") ok "ANTHROPIC_API_KEY is the placeholder in every process of the agent that has it (${PH% *} processes)" ;;
  *) bad "ANTHROPIC_API_KEY is the placeholder in every process of the agent that has it (got '$PH')" ;;
esac
nokey "the environment and the arguments of every process in the agent's container" inside "$C8"
nokey "podman inspect of the agent's container" podman inspect "$C8"
eq "the agent's container still ran at the end of the look" "$(podman inspect "$C8" --format '{{.State.Running}}' 2>/dev/null)" true
pause
note "Meanwhile a second task of $R lists the tasks that it can see. Two tasks in one realm see neither each other nor each other's tasks; they share the realms below their realm, and the tasks in those."
TH=$(listj | jq -r --arg p "$TAG" '[.tasks[] | select(.below == $p) | .id][0] // empty')
cmd "sealab task run --realm $R base -- sealab task list"
"$S" task run --realm "$R" base -- sealab task list 2>&1 | indent
sl sees8 60 task run --realm "$R" base -- sealab task list --json
eq "it sees neither the agent beside it nor the agent's helper, and only tasks of the realm below $R, helper" \
  "$(status_of sees8) $(jq -r --arg a "$TAG" --arg h "$TH" '"\([.tasks[] | select(.id == $a or .id == $h)] | length) \([.tasks[].realm] | unique | join(","))"' "$T/sees8.out" 2>/dev/null)" "0 0 helper"
wait "$AGENT_BG" 2>/dev/null
BGS=''
note "The agent's answer:"
shows agent
if [ "$WAY" = standin ]; then
  note "What the agent did, from the stand-in's record: what came back to the model at each call, and the step that the model then asked for."
  cmd "the stand-in's record of the agent's calls"
  rec_since "$R8" | jq -s -r --slurpfile sc "$HERE/provider/agent.json" '[.[] | select(.script == "agent.json")] | group_by(.step) | map(.[-1])[]
    | "result: \((.last_tool_result // "(none: this is the first call)") | gsub("\n+$"; "") | gsub("\n"; " | ") | .[0:110])",
      (if .answer == "bash" then "step \(.step): $ \($sc[0].steps[.step].bash)" else "step \(.step): the final text" end)' > "$T/steps8"
  show "$T/steps8"
fi
pause
eq "the agent's task ends with status 0$MARK" "$(status_of agent) $(end_of "$TAG")" "0 exited 0 self"
eq "its helper stays below it, ended: exited, status 0$MARK" "$(end_of "$TH")" "exited 0 self"
standin_only "every model call of the agent reached the provider with the key of $SVC_team" eq \
  "every model call of the agent reached the provider with the key of $SVC_team" \
  "$(rec_since "$R8" | jq -r 'select(.script == "agent.json") | "\(.auth.key) \(.auth.passed)"' | sort -u)" "$KEY_team true"
ALL8=$(listj | jq -r '.tasks[].id' | tr '\n' ' ')
nokey_streams "what every task of $R printed" "$ALL8"
pause

# ---- 9. what the operator can change under a live realm -------------------------------------

head_ "9. What the operator can change under a live realm."
note "A realm holds a name. The operator decides which program serves behind it, and can change that while the realm lives."
note "Ver accepted this tradeoff for now: \"agree on the authority tradeoff for now (we could rely on an opaque id but limited benefit now)\"."
note "First the operator stops $SVC_team, and a task of $R calls /model/anthropic."
"$S" realm show "$R" --json | jq -c .services > "$T/names9.before"
cmd "systemctl --user stop $UNIT_team"
systemctl --user stop "$UNIT_team" || bad "systemctl --user stop $UNIT_team"
J9=$(jcur)
DOWN='sealab service list; sealab service call /model/anthropic/Messages "$1"; echo "status $?"; sealab service call --json /model/anthropic/Messages "$1"; echo'
cmd "sealab task run --realm $R --label down base -- sh -c 'sealab service list; sealab service call /model/anthropic/Messages \"\$1\"' sh '$BODY'"
sl down9 60 task run --realm "$R" --label down base -- sh -c "$DOWN" sh "$BODY"
{ sed '/^{"code"/d' "$T/down9.out"; cat "$T/down9.err"; } | indent
T9=$(task_id "$R" down)
eq "the realm keeps /model/anthropic, and its call exits 1 with unavailable" "$(grep '^status ' "$T/down9.out") $(grep '^{"code"' "$T/down9.out" | jq -r .code 2>/dev/null)" "status 1 unavailable"
check "the Linker logged the task's requests of /model/anthropic with status 503, and host_service=$SVC_team" jhas "$J9" sealab-linker "realm=$T9 " "service=model/anthropic status=503 " "host_service=$SVC_team"
pause
note "Now the operator puts the other key, $SVC_main's, behind the name $SVC_team: one more printed unit, in place of the old file."
UNITARGS_swap="$SVC_team --image $PIMAGE --secret $KEYDIR_main --network -- $PROGARGS"
cmd "sealab host unit $UNITARGS_swap > $UNITS/$CTR_team.container"
# shellcheck disable=SC2086
"$S" host unit $UNITARGS_swap > "$T/unit.swap" 2> "$T/unit.err" || halt 2 "sealab host unit refused the new unit of $SVC_team"
cat "$T/unit.swap" > "$UNITS/$CTR_team.container" || halt 2 "the demo cannot write $UNITS/$CTR_team.container"
cmd "diff <the old unit> <the new unit>"
diff "$T/unit.team" "$T/unit.swap" | indent
note "systemd reloads every unit, the units of the realm's tasks too. The tasks of $R, those that run and those that ended, must stay as they are."
"$S" task list --realm "$R" --json | jq -c '[.tasks[] | {id, state, exit_code}]' > "$T/tasks9.before"
cmd "systemctl --user daemon-reload"
systemctl --user daemon-reload || halt 2 "systemctl --user daemon-reload failed"
sleep 1
"$S" task list --realm "$R" --json | jq -c '[.tasks[] | {id, state, exit_code}]' > "$T/tasks9.after"
N9=$(jq length "$T/tasks9.before")
eq "the reload left every task of $R as it was: the same id, state and status" \
  "$(jq -n --slurpfile a "$T/tasks9.before" --slurpfile b "$T/tasks9.after" '[$a[0][] | select(. as $x | $b[0] | index([$x]))] | length') of $N9, $(jq length "$T/tasks9.after") listed" "$N9 of $N9, $N9 listed"
cmd "systemctl --user start $UNIT_team"
systemctl --user start "$UNIT_team" || halt 2 "systemctl --user start $UNIT_team failed"
need 15 "the program of $SVC_team serves again" test -S "$SERVICES/$SVC_team/service.sock"
note "The same realm's agent calls /model/anthropic again, through the proxy."
pong swap9 swap
eq "the agent's task ends with status 0$MARK" "$(status_of swap9) $(end_of "$PONG_ID")" "0 exited 0 self"
check "the Linker's line of its connection: status 101, host_service=$SVC_team" pong_call
standin_only "it reached the provider with $SVC_main's key, through the name $SVC_team" eq \
  "it reached the provider with $SVC_main's key, through the name $SVC_team" "$(pong_keys)" "$KEY_main true"
eq "with nothing bound anew: the realm's names are as before, byte for byte" "$("$S" realm show "$R" --json | jq -c .services)" "$(cat "$T/names9.before")"
pause

# ---- 10. a restart of the Linker ----------------------------------------------------------

head_ "10. A restart of the Linker."
note "The Linker keeps a record of each realm and each task, and a new Linker restores them: the realms, their names, the tasks that ended and what they printed."
note "A task that sleeps 600 seconds lives across the restart."
cmd "sealab task run --detach --realm $R --label across base -- sleep 600"
sl runx 15 task run --detach --realm "$R" --label across base -- sleep 600
shows runx
TX=$(head -n 1 "$T/runx.out")
need 30 "the task across runs" is_running "$TX"
OURREALMS='[.realms[] | select(.name == "demo" or (.name | startswith("demo/")))]'
"$S" realm list --json | jq -c "$OURREALMS" > "$T/realms10.before"
"$S" task output "$TF" > "$T/fails10.before" 2> "$T/fails10.errbefore"
"$S" task list --realm "$R" --json | jq -c '[.tasks[] | select(.state != "running" and .state != "starting")]' > "$T/ended10.before"
LINKER_INV=$(invocation sealab-linker)
cmd "systemctl --user restart sealab-linker"
systemctl --user restart sealab-linker || halt 2 "the Linker does not restart"
need 30 "the host's socket answers after the restart of the Linker" "$S" realm list
check "the Linker restarted: its invocation of systemd is a new one" not test "$(invocation sealab-linker)" = "$LINKER_INV"
cmd "sealab realm list"
"$S" realm list | indent
cmd "sealab task list --realm $R"
"$S" task list --realm "$R" | indent
eq "the realms $R, $R/helper and $R/nest are there, with their names, ids and counts as before" \
  "$("$S" realm list --json | jq -c "$OURREALMS")" "$(cat "$T/realms10.before")"
eq "the tasks that ended are there, as before" "$("$S" task list --realm "$R" --json | jq -c '[.tasks[] | select(.state != "running" and .state != "starting")]')" "$(cat "$T/ended10.before")"
"$S" task output "$TF" > "$T/fails10.after" 2> "$T/fails10.errafter"
check "what the failed task printed on standard output is there, byte for byte" cmp -s "$T/fails10.before" "$T/fails10.after"
check "what the failed task printed on standard error is there, byte for byte" cmp -s "$T/fails10.errbefore" "$T/fails10.errafter"
eq "the task that lived across the restart still runs" "$(state_of "$TX")" running
note "A new agent in the same realm calls /model/anthropic, through the proxy:"
pong after10 after
eq "after the restart, an agent runs in the realm, and its task ends with status 0$MARK" "$(status_of after10) $(end_of "$PONG_ID")" "0 exited 0 self"
check "the new Linker's line of its connection: status 101, host_service=$SVC_team" pong_call
standin_only "it reached the provider with $SVC_main's key, as after the change of act 9" eq \
  "it reached the provider with $SVC_main's key, as after the change of act 9" "$(pong_keys)" "$KEY_main true"
pause

# ---- 11. the end -----------------------------------------------------------------------

head_ "11. The end: one command removes the realm $R, with everything in it and below it."
note "The task across still sleeps in $R. The removal stops it, waits for it, and removes the realms with every ended task and what it printed."
OURS="$("$S" task list --realm "$R" --json | jq -r '.tasks[].id' | tr '\n' ' ') $R1 $R7 $("$S" realm show "$R/nest" --json 2>/dev/null | jq -r .id) $TL"
cmd "sealab realm remove $R"
sl remove11 60 realm remove "$R"
shows remove11
[ "$(status_of remove11)" = 0 ] && MADE_REALM=no
eq "the removal exits 0, and the host holds no realm $R and no realm below it" \
  "$(status_of remove11) $("$S" realm list --json | jq -r --arg n "$R" '[.realms[] | select(.name == $n or (.name | startswith($n + "/")))] | length')" "0 0"
sl show11 15 task show "$TX" --json
eq "the task across is gone: not_found" "$(status_of show11) $(code_of show11)" "1 not_found"
no_task_left() {
  podman ps -a --format '{{.Names}}' > "$T/ctrs" || return 1
  for nc in $OURS; do grep -q -x -F "sealab-task-$nc" "$T/ctrs" && return 1; done
  for nd in $OURS; do [ -e "$REALMS/$nd" ] || [ -e "$LSTATE/$nd.json" ] || [ -e "$OUTDIR/$nd" ] || [ -e "$OUTDIR/$nd.stderr" ] && return 1; done
  for nu in $OURS; do systemctl --user list-units --all --plain --no-legend "sealab-realm-*$nu*" | grep -q . && return 1; done
  return 0
}
wait_for 15 no_task_left
check "no container, unit, record, directory or output of the demo's realms and tasks is left" no_task_left
pause
note "The operator removes the two services: stop each unit, remove its file, reload systemd, and remove its directory."
if [ -n "$STANDIN_PID" ]; then kill "$STANDIN_PID" 2>/dev/null; wait "$STANDIN_PID" 2>/dev/null; STANDIN_PID=''; fi
for ei in main team; do
  eval "ei_u=\$UNIT_$ei ei_c=\$CTR_$ei"
  cmd "systemctl --user stop $ei_u"
  systemctl --user stop "$ei_u" || bad "systemctl --user stop $ei_u"
  eval "STARTED_$ei=done"
  cmd "rm $UNITS/$ei_c.container"
  rm "$UNITS/$ei_c.container" && eval "MADE_UNIT_$ei=no"
done
cmd "systemctl --user daemon-reload"
systemctl --user daemon-reload || bad "systemctl --user daemon-reload"
for ei in main team; do
  eval "ei_s=\$SVC_$ei"
  cmd "rmdir $SERVICES/$ei_s"
  rmdir "$SERVICES/$ei_s" || bad "rmdir $SERVICES/$ei_s"
done
if [ "$WAY" = standin ]; then
  note "And the made-up keys."
  for ei in main team; do
    eval "ei_s=\$SVC_$ei"
    cmd "rm $SECRETS/$ei_s/key; rmdir $SECRETS/$ei_s"
    rm "$SECRETS/$ei_s/key" && rmdir "$SECRETS/$ei_s" && eval "MADE_SECRET_$ei=no"
  done
  if [ "$MADE_SECRETS" = yes ]; then
    cmd "rmdir $SECRETS"
    rmdir "$SECRETS" && MADE_SECRETS=no
  fi
fi
pause
note "The host, as the demo found it:"
cmd "systemctl --user list-units --all 'sealab-svc-demo.*'   (no output: no unit is loaded)"
our_units | indent
cmd "sealab service list"
"$S" service list 2>&1 | indent
eq "no unit sealab-svc-demo.* is loaded" "$(our_units | wc -l | tr -d ' ')" 0
eq "the host lists neither $SVC_main nor $SVC_team" "$("$S" service list --json | jq -r --arg a "$SVC_main" --arg b "$SVC_team" '[.services[] | select(.service == "/" + $a or .service == "/" + $b)] | length')" 0
eq "the directory of the host's services is as before (its names, types and modes)" "$(services_state)" "$SERVICES_BEFORE"
eq "the user's Quadlet files are as before" "$(units_state)" "$UNITS_BEFORE"
eq "the secrets are as before (their names, types and modes)" "$(secrets_state)" "$SECRETS_BEFORE"
no_service_container() { ! podman ps -a --format '{{.Names}}' | grep -q -x -F -e "$CTR_main" -e "$CTR_team"; }
wait_for 15 no_service_container
check "no container sealab-svc-demo.* is left" no_service_container
if [ "$WAY" = standin ]; then check "the stand-in is gone: its address no longer answers" not standin_up; fi
pause

# ---- what the demo does not prove ------------------------------------------------------

head_ "What this demo does not prove."
if [ "$WAY" = standin ]; then
  note "- A real provider: the program sent each call to a stand-in on this host, which checked the made-up key and played a script."
  note "- A real model: the agent of act 8 was the harness, but its model was a script. No model read the task."
else
  note "- That the credential reached the provider in the right form: there is no stand-in's record. The calls that answered show that the provider took it."
fi
note "- A reboot: the Linker keeps its records on the disk, and a realm comes back after a reboot with no task, but act 10 restarted the Linker alone. demo/ectoslavia.sh simulates a reboot."
note "- A wait across a restart: no task run or task wait was held while the Linker restarted."
note "- Volumes: no realm of this demo holds one. demo/ectoslavia.sh shows them."
note "- That a program speaks the protocol that it states: the Linker passes on the word of the operator's program, and checks nothing of it."
note "- That a service of the host keeps its own name out of what it answers: the Linker replaces the member service alone."

TOTAL=$((PASS + FAILED + SKIPPED))
printf "\n${cEND}━━ End.${cOFF} %s checks: %s ok, %s FAIL, %s skip, in %s seconds.\n" "$TOTAL" "$PASS" "$FAILED" "$SKIPPED" "$(($(date +%s) - START_TIME))"
if [ "$FAILED" -ne 0 ]; then exit 1; fi
