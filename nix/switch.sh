# The functions of the unit `sealab-apply.service`, which `nix/units.nix`
# states. Its script sources this file in bash with `set -eu` and
# `pipefail`. It sets `sealab`, `sealabPodman`, `sealabSystemctl` and
# `sealabJq` to the programs, and `sealabMarks` to the directory of the
# marks. A message goes to standard error, and so to the journal of the unit.
#
# Each function makes a thing that the host lacks. A realm, a daemon, a
# volume, a word and a service that is there stays as it is. A function
# compares the source of a word of the root or of a realm directly below it,
# of a volume of a directory and of a service from below, the rules of a
# tether of the root, the value of an attribute, and the network of a daemon,
# and says when it differs; it compares nothing else. A realm that
# is there and that this module did not make ends the unit with an error. An
# image of a stated name is replaced by the stated build, and an image of
# this module that it replaces is removed when no container uses it.
#
# A bind, a daemon and a service can each need another of them first: a
# service leads to a daemon, a realm takes a service that the realm above has
# from below, and a daemon reads the names of its realm once, at its start.
# So these three go to a queue with `sealab_later`, and `sealab_settle` runs
# the queue until it is empty. A function answers 75 when what it needs is
# not there yet, and a daemon waits while a bind or a service of its realm
# waits. Two realms can each serve a name that the other takes, and then no
# daemon can be first with all its names: `sealab_settle` lets one waiting
# daemon start, and that daemon has the name from its next task on. When the
# Linker refuses that daemon, the next waiting daemon gets the turn.
# A function of the queue runs with `set -e` off, so each step in it that
# can fail ends with `|| return`.

sealabQueue=()
sealabItem=
sealabForce=
sealabFailed=
declare -A sealabWaits=() sealabRefusals=()

# sealab_mark KEY: the path of the file that holds what the module knows of KEY.
sealab_mark() {
  printf '%s/%s' "$sealabMarks" "$(printf %s "$1" | tr '/:' '__')"
}

sealab_note() {
  mkdir -p "$sealabMarks" && printf %s "$2" > "$(sealab_mark "$1")"
}

# sealab_read CALL...: the JSON of a call that reads, or nothing when the
# Linker answers not_found. It tries a Linker that answers unavailable ten
# times, a second apart. Another refusal is an error, so that a Linker that
# does not answer is not taken for an empty one. Call it as
# `json=$(sealab_read ...) || return 1`: a status is lost in a pipe and in an
# argument.
sealab_read() {
  local out tries=0
  while ! out=$("$sealab" "$@" --json 2>&1); do
    case "$out" in
      *'"code":"not_found"'*) return ;;
      *'"code":"unavailable"'*)
        tries=$((tries + 1))
        if [ "$tries" -lt 10 ]; then
          sleep 1
          continue
        fi
        ;;
    esac
    echo "sealab: $out" >&2
    return 1
  done
  printf %s "$out"
}

# sealab_load NAME PROGRAM: PROGRAM writes the image NAME to standard output.
# The mark holds the program and the id of the image that it gave, so a
# start with no new image loads nothing, and an image that another build
# put under the name is replaced. An image of an earlier load that is to
# lose the name goes on the list of `sealab_old_images`, before the load:
# a run that ends between the load and the mark must not lose it. An image
# that another build put under the name does not go on the list: it is not
# this module's to remove.
sealab_load() {
  local name=$1 program=$2 id errors mark
  id=$("$sealabPodman" image inspect --format '{{.Id}}' "$name" 2>/dev/null || true)
  mark=$(cat "$(sealab_mark "image-$name")" 2>/dev/null || true)
  if [ -n "$id" ] && [ "$mark" = "$program $id" ]; then
    return
  fi
  if [ -n "$id" ] && [ "${mark##* }" = "$id" ]; then
    mkdir -p "$sealabMarks" && printf '%s\n' "$id" >> "$(sealab_mark old-images)"
  fi
  echo "sealab: loading $name" >&2
  errors=$(mktemp)
  if ! "$program" 2>"$errors" | "$sealabPodman" load --quiet >/dev/null; then
    cat "$errors" >&2
    rm -f "$errors"
    echo "sealab: the image $name did not load" >&2
    return 1
  fi
  rm -f "$errors"
  id=$("$sealabPodman" image inspect --format '{{.Id}}' "$name")
  sealab_note "image-$name" "$program $id"
}

# sealab_old_images: removes each image on the list that has no name, and
# nothing else: podman holds an image with no name for other causes, and
# those are not this module's. `--no-prune` keeps a parent of the image
# that has no name. An image that has a name leaves the list: it is the
# image of a load again, as after a step back or a load that failed, or a
# person gave it a name. podman refuses an image that a container uses,
# such as the task of a daemon that started before the load. That is no
# error: the image stays on the list, and a later run tries again. The
# unit calls this after the Linker and the Runner started again, so that a
# later call that fails does not keep the old images, and again after the
# description, for the image of the telemetry service.
sealab_old_images() {
  local list ids id names reason status kept=()
  list=$(sealab_mark old-images)
  [ -e "$list" ] || return 0
  ids=$(sort -u "$list")
  for id in $ids; do
    status=0
    "$sealabPodman" image exists "$id" 2>/dev/null || status=$?
    # 1 says that podman holds no such image. Another error says nothing
    # of the image, so it stays on the list.
    [ "$status" != 1 ] || continue
    if [ "$status" = 0 ] && names=$("$sealabPodman" image inspect --format '{{len .RepoTags}}' "$id" 2>/dev/null); then
      [ "$names" = 0 ] || continue
      if reason=$("$sealabPodman" image rm --no-prune "$id" 2>&1 >/dev/null); then
        continue
      fi
      echo "sealab: the old image ${id:0:12} stays, and a later run of this unit tries again: $reason" >&2
    fi
    kept+=("$id")
  done
  if [ "${#kept[@]}" -eq 0 ]; then
    rm -f "$list"
  else
    printf '%s\n' "${kept[@]}" > "$list.new" && mv -f "$list.new" "$list"
  fi
}

# sealab_place DIR NAME FILE...: links each FILE as NAME in DIR, the
# directory of the user where Quadlet reads unit files. The module of NixOS
# calls it, after the loads and before `sealab_units`. home-manager places
# its own links. A link that changes makes systemd reload here, and not by
# the key of `sealab_units` alone: after a run that was stopped between its
# reload and its restart, the key is that of the files before, while systemd
# holds the units of the files after.
sealab_place() {
  local dir=$1 changed=
  shift
  mkdir -p "$dir"
  while [ "$#" -ge 2 ]; do
    if [ "$(readlink "$dir/$1" 2>/dev/null || true)" != "$2" ]; then
      ln -sfn "$2" "$dir/$1"
      changed=1
    fi
    shift 2
  done
  [ -z "$changed" ] || "$sealabSystemctl" --user daemon-reload
}

# sealab_units IMAGE KEY: the Linker and the Runner run IMAGE from the unit
# files whose text has the hash KEY. Nothing else starts the two: their unit
# files, as the modules write them, are wanted by no target, so that the two
# never start before their image is loaded. A unit that does not run starts.
# The two restart when a container of theirs runs another image, or when
# KEY is not that of the last restart: the mark of the key goes before the
# restart and comes back after it. systemd makes the two units from the
# files of Quadlet at a reload. A restart of the Runner ends each task that
# a caller is attached to.
sealab_units() {
  local image=$1 key=$2 want unit runs fresh=1
  want=$("$sealabPodman" image inspect --format '{{.Id}}' "$image")
  if [ "$(cat "$(sealab_mark units)" 2>/dev/null)" != "$key" ]; then
    fresh=
    "$sealabSystemctl" --user daemon-reload
  fi
  for unit in sealab-runner sealab-linker; do
    runs=$("$sealabPodman" container inspect --format '{{.Image}}' "systemd-$unit" 2>/dev/null || true)
    [ -z "$runs" ] || [ "$runs" = "$want" ] || fresh=
  done
  # A unit that failed often refuses a start until its count is reset.
  "$sealabSystemctl" --user reset-failed sealab-runner.service sealab-linker.service 2>/dev/null || true
  if [ -n "$fresh" ]; then
    "$sealabSystemctl" --user start sealab-runner.service sealab-linker.service
  else
    rm -f "$(sealab_mark units)"
    "$sealabSystemctl" --user restart sealab-runner.service sealab-linker.service
    sealab_note units "$key"
  fi
  # A Linker that does not answer ends the unit here, with its own message.
  sealab_read realm show >/dev/null
}

# sealab_build: the Linker that runs has the build of `sealab`, the build of
# the images that the unit loads. /sys/version gives the build of the Linker
# as `sealab version` gives that of a program, with the Runner's beside it,
# which is not compared.
sealab_build() {
  local have want
  have=$(sealab_read service call /sys/version/Get) || return 1
  if [ -z "$have" ]; then
    echo "sealab: the Linker that runs has no /sys/version, so it is older than the build that this unit loaded" >&2
    return 1
  fi
  have=$("$sealabJq" -cS 'del(.runner, .tethers)' <<<"$have") || return 1
  want=$("$sealab" version --json | "$sealabJq" -cS .) || return 1
  if [ "$have" != "$want" ]; then
    echo "sealab: the Linker that runs has the build $have, and this unit loaded $want" >&2
    return 1
  fi
  echo "sealab: the Linker that runs has the build $have" >&2
}

# sealab_host_service UNIT IMAGE FILE NAME: a service of the host runs IMAGE
# from the unit file FILE, in the container UNIT of the unit UNIT.service,
# and answers under NAME. Nothing else starts it, as for the two units
# above. It starts when it does not run, and it restarts when its container
# runs another image or when FILE has another content than at the last
# restart. systemd reads a new file of Quadlet at a reload only, so a new
# content reloads first. systemd counts the unit as started when its
# container starts, so a program that ends at once is seen only by a call:
# the function ends with an error when NAME does not answer.
sealab_host_service() {
  local unit=$1 image=$2 file=$3 name=$4 want runs key tries=0
  want=$("$sealabPodman" image inspect --format '{{.Id}}' "$image")
  key=$(sha256sum < "$file")
  runs=$("$sealabPodman" container inspect --format '{{.Image}}' "$unit" 2>/dev/null || true)
  "$sealabSystemctl" --user reset-failed "$unit.service" 2>/dev/null || true
  if [ "$(cat "$(sealab_mark "service-$unit")" 2>/dev/null)" = "$key" ] && { [ -z "$runs" ] || [ "$runs" = "$want" ]; }; then
    "$sealabSystemctl" --user start "$unit.service"
  else
    rm -f "$(sealab_mark "service-$unit")"
    "$sealabSystemctl" --user daemon-reload
    "$sealabSystemctl" --user restart "$unit.service"
    sealab_note "service-$unit" "$key"
  fi
  until "$sealab" service describe "$name" >/dev/null 2>&1; do
    tries=$((tries + 1))
    if [ "$tries" -ge 30 ]; then
      echo "sealab: the service $name does not answer: journalctl --user -u $unit.service holds the cause" >&2
      return 1
    fi
    sleep 1
  done
}

# sealab_no_host_service UNIT [DIR]: the description states no such service.
# One that this module started stops, and with DIR, where `sealab_place`
# put its unit file, the link goes. A unit of this name that an operator
# placed has no mark here, and it stays as it is.
sealab_no_host_service() {
  local unit=$1 dir=${2:-}
  [ -e "$(sealab_mark "service-$unit")" ] || return 0
  "$sealabSystemctl" --user stop "$unit.service" 2>/dev/null || true
  if [ -n "$dir" ] && [ -L "$dir/$unit.container" ]; then
    rm -f "$dir/$unit.container"
  fi
  rm -f "$(sealab_mark "service-$unit")"
  "$sealabSystemctl" --user daemon-reload
}

# sealab_attempt CALL ARG...: runs sealab_CALL, and notes a failure of it
# for `sealab_attempted` in place of an end of the unit. The call runs in a
# subshell with `set -e` of its own, and its status is read after it: bash
# turns `set -e` off in a call whose status a `||` or an `if` tests, and the
# functions here rely on it. A variable that the call sets is lost with the
# subshell, so no call of the queue goes under it.
sealab_attempt() {
  local status
  set +e
  (
    set -e
    "sealab_$1" "${@:2}"
  )
  status=$?
  set -e
  if [ "$status" != 0 ]; then
    sealabFailed=1
  fi
}

# sealab_attempted: ends the unit with an error when a call of
# `sealab_attempt` failed. The unit calls it after all else.
sealab_attempted() {
  if [ -n "$sealabFailed" ]; then
    echo "sealab: the description is made, and another step of this unit failed: its message is above" >&2
    return 1
  fi
}

# sealab_word KIND WORD SOURCE: a word of the root for an image, a network or
# a device.
sealab_word() {
  local kind=$1 word=$2 source=$3 json held
  json=$(sealab_read realm show)
  held=$("$sealabJq" -r --arg k "$kind" --arg w "$word" \
    '.[$k + "s"][]? | select(.[$k] == $w) | .source' <<<"$json")
  if [ -z "$held" ]; then
    "$sealab" realm bind "--$kind=$word=$source" >/dev/null
  elif [ "$held" != "$source" ]; then
    echo "sealab: the root holds the $kind $word from $held, and the description states $source; it stays" >&2
  fi
}

# sealab_tether PATH RULES: a tether of the root, with RULES in the form in
# which the Linker stores them. The Linker asks the Runner to check the rules,
# and a Runner that has just started may not answer yet.
sealab_tether() {
  local path=$1 rules=$2 json held refusal tries=0
  json=$(sealab_read realm show)
  held=$("$sealabJq" -r --arg p "$path" '.tethers[]? | select(.name == $p) | .text' <<<"$json")
  if [ "$held" = "$rules" ]; then
    return
  elif [ -n "$held" ]; then
    echo "sealab: the root holds the tether $path with the rules $held, and the description states $rules; it stays" >&2
    return
  fi
  until refusal=$("$sealab" realm bind "--tether=$path=$rules" 2>&1 >/dev/null); do
    tries=$((tries + 1))
    if [[ $refusal != "sealab: unavailable: "* ]] || [ "$tries" -ge 10 ]; then
      echo "$refusal" >&2
      return 1
    fi
    sleep 1
  done
}

# sealab_directory NAME DIR [REALM]: a volume of a directory, which the host
# offers, or which REALM owns.
sealab_directory() {
  local name=$1 dir=$2 owner=() json held
  if [ -n "${3:-}" ]; then owner=(--realm "$3"); fi
  json=$(sealab_read volume show "${owner[@]}" "$name")
  held=$("$sealabJq" -r '.directory // "-"' <<<"$json")
  if [ -z "$held" ]; then
    "$sealab" volume new "${owner[@]}" --dir "$dir" "$name" >/dev/null
  elif [ "$held" != "$dir" ]; then
    echo "sealab: the volume $name is of $held, and the description states $dir; it stays" >&2
  fi
}

# sealab_realm PATH FLAG...: the realm PATH, with no service of its maker,
# which sealab_bind adds. The mark holds the id of a realm that this function
# made. A realm that is there with another id is not this module's, and the
# unit ends with an error: to add a word or a volume to it would give its tasks more than
# its maker gave. A realm of this module gets each stated word, each
# stated tether and each stated attribute that it lacks, which the Linker
# takes while tasks run, and nothing else of it changes. A stated tether is
# there when the realm holds it, or one below its path, because a path can be
# a prefix.
# The Linker says which word of the maker a word is from only for a realm
# directly below the root, so the source of a word is compared there alone.
sealab_realm() {
  local path=$1 json id flag kind word source held refusal
  shift
  json=$(sealab_read realm show "$path")
  if [ -z "$json" ]; then
    # With `--json` a refusal is on standard output.
    json=$("$sealab" realm new "$@" "$path" --json) || {
      # The journal keeps this line, and a refusal can quote the value of
      # an attribute.
      case " $* " in
        *" --attr="*) echo "sealab: realm $path: the Linker refuses it with $("$sealabJq" -r .code <<<"$json"), and its message can quote the value of an attribute, so it is not printed: sealab realm new by hand prints it" >&2 ;;
        *) echo "sealab: realm $path: $json" >&2 ;;
      esac
      return 1
    }
    id=$("$sealabJq" -er .id <<<"$json")
    sealab_note "realm-$path" "$id"
    return
  fi
  id=$("$sealabJq" -r .id <<<"$json")
  if [ "$(cat "$(sealab_mark "realm-$path")" 2>/dev/null)" != "$id" ]; then
    echo "sealab: the realm $path is there, and this module did not make it: $(sealab_mark "realm-$path") does not hold its id, $id. Remove the realm, or state another name, and then run: systemctl --user restart sealab-apply" >&2
    return 1
  fi
  for flag in "$@"; do
    case "$flag" in
      --image=* | --network=* | --device=*)
        kind=${flag%%=*}
        kind=${kind#--}
        word=${flag#*=}
        source=${word#*=}
        word=${word%%=*}
        held=$("$sealabJq" -r --arg k "$kind" --arg w "$word" \
          '.[$k + "s"][]? | select(.[$k] == $w) | .given // "?"' <<<"$json")
        if [ -z "$held" ]; then
          "$sealab" realm bind "$flag" "$path" >/dev/null
        elif [ "$held" != "?" ] && [ "$held" != "$source" ]; then
          echo "sealab: the realm $path holds the $kind $word from $held, and the description states $source; it stays" >&2
        fi
        ;;
      --tether=*)
        word=${flag#--tether=}
        word=${word%%=*}
        if ! "$sealabJq" -e --arg p "$word" \
          'any(.tethers[]?; .name == $p or (.name | startswith($p + "/")))' <<<"$json" >/dev/null; then
          "$sealab" realm bind "$flag" "$path" >/dev/null
        fi
        ;;
      --attr=*)
        word=${flag#--attr=}
        source=${word#*=}
        word=${word%%=*}
        held=$("$sealabJq" -r --arg k "$word" '.attrs[$k] // empty' <<<"$json")
        if [ -z "$held" ]; then
          # A refusal can quote the value, so the line holds the code alone.
          refusal=$("$sealab" realm bind "$flag" "$path" 2>&1 >/dev/null) || {
            refusal=${refusal#sealab: }
            echo "sealab: realm $path: the Linker refuses the attribute $word with ${refusal%%:*}, and its message can quote the value, so it is not printed: sealab realm bind by hand prints it" >&2
            return 1
          }
        elif [ "$held" != "$source" ]; then
          # The journal keeps this line, so it holds no value.
          echo "sealab: the realm $path holds the attribute $word with another value than the description states; it stays" >&2
        fi
        ;;
      --volume=*)
        word=${flag#*:}
        word=${word%%:*}
        if ! "$sealabJq" -e --arg n "$word" 'any(.volumes[]?; .name == $n)' <<<"$json" >/dev/null; then
          echo "sealab: the realm $path lacks the volume $word, and the description gives a realm that is there no volume" >&2
        fi
        ;;
    esac
  done
}

# sealab_later CALL ARG...: puts a call of sealab_bind, sealab_daemon or
# sealab_service in the queue.
sealab_later() {
  sealabQueue+=("$(printf '%q ' "$@")")
}

# sealab_settle: runs the queue in its order, again and again, until it is
# empty. When a round does no call and a daemon waits for its realm, the next
# round lets the first waiting daemon of the queue start. A daemon that the
# Linker refuses then goes to the end of the queue, so that the next waiting
# daemon gets a turn: a later one can free what the first one waits for. The
# binds and the services stay before every daemon, because `nix/units.nix`
# puts them in the queue first, and only a daemon goes to the end.
#
# A round in which no call succeeds only sets the force when a daemon waits
# for its realm and the round starts without the force. Each other round in
# which no call succeeds waits a second, for a Linker that answers
# unavailable, and the tenth such round with no success between them ends the
# unit, with each refusal that the Linker gave of a call that is left. So a
# daemon behind ten waiting daemons that the Linker refuses gets no turn. A
# round that let a daemon start and in which no call succeeded is such a
# round: else the turns of refused daemons follow each other with no wait and
# no end.
sealab_settle() {
  local status idle=0 progress next last held forced force
  while [ "${#sealabQueue[@]}" -gt 0 ]; do
    progress=
    held=
    forced=$sealabForce
    next=()
    last=()
    for sealabItem in "${sealabQueue[@]}"; do
      status=0
      force=$sealabForce
      eval "sealab_$sealabItem" || status=$?
      case "$status" in
        0) progress=1 ;;
        75)
          # The item took the force when it was set before and is empty now.
          if [ -n "$force" ] && [ -z "$sealabForce" ]; then
            last+=("$sealabItem")
          else
            next+=("$sealabItem")
          fi
          ;;
        76)
          held=1
          next+=("$sealabItem")
          ;;
        *) return 1 ;;
      esac
    done
    sealabQueue=("${next[@]}" "${last[@]}")
    if [ -n "$progress" ]; then
      idle=0
    elif [ -n "$held" ] && [ -z "$forced" ]; then
      sealabForce=1
    else
      idle=$((idle + 1))
      if [ "$idle" -ge 10 ]; then
        echo "sealab: the description is not made in full. The Linker refuses:" >&2
        for sealabItem in "${sealabQueue[@]}"; do
          [[ -v "sealabRefusals[$sealabItem]" ]] && echo "  ${sealabRefusals[$sealabItem]}" >&2
        done
        return 1
      fi
      sleep 1
    fi
  done
}

# sealab_try CALL...: a call that writes. It answers 75 when the Linker says
# that a name is not there yet, or that it is busy, and keeps that refusal
# for the end of the unit.
sealab_try() {
  local refusal
  refusal=$("$@" 2>&1 >/dev/null) && return
  case "$refusal" in
    "sealab: not_found: "* | "sealab: unavailable: "*)
      sealabRefusals[$sealabItem]=$refusal
      return 75
      ;;
  esac
  echo "$refusal" >&2
  return 1
}

# sealab_wait STATUS KEY: notes that the call KEY of a realm waits, when
# STATUS is 75, and that it is through, when not. KEY is `REALM|CALL`.
sealab_wait() {
  if [ "$1" = 75 ]; then
    sealabWaits[$2]=1
  else
    unset "sealabWaits[$2]"
  fi
  return "$1"
}

# sealab_bind PATH NAME[=SOURCE]...: the realm PATH takes each service that
# it lacks from its maker, in one call, because one name can need another.
sealab_bind() {
  local path=$1 json held entry name status=0 flags=()
  shift
  json=$(sealab_read realm show "$path") || return 1
  # Show gives each name as a path, and a description may state either form.
  held=$("$sealabJq" -r '.services[]?.name | ltrimstr("/")' <<<"$json") || return 1
  for entry in "$@"; do
    name=${entry%%=*}
    case $'\n'"$held"$'\n' in
      *$'\n'"${name#/}"$'\n'*) ;;
      *) flags+=("--bind=$entry") ;;
    esac
  done
  if [ "${#flags[@]}" -gt 0 ]; then
    sealab_try "$sealab" realm bind "${flags[@]}" "$path" || status=$?
  fi
  sealab_wait "$status" "$path|bind"
}

# sealab_daemon PATH NAME FLAG... IMAGE [-- ARG...]: a daemon of the realm
# PATH. Its first task starts at once and reads the names of the realm then,
# so it answers 76 while a bind or a service of the realm waits, unless
# `sealab_settle` lets it start. Only a daemon that waits takes that turn,
# which empties `sealabForce`: a daemon whose realm waits for nothing needs
# no turn. A daemon that takes the turn prints each call that waits, so that
# the journal says why its first task can lack a name. The line is no error:
# a good switch has it when two realms each serve a name that the other takes.
sealab_daemon() {
  local path=$1 name=$2 json key waits=
  shift 2
  json=$(sealab_read daemon show --realm "$path" "$name") || return 1
  if [ -n "$json" ]; then
    sealab_daemon_network "$path" "$name" "$json" "$@" || return
    return 0
  fi
  for key in "${!sealabWaits[@]}"; do
    if [[ $key == "$path|"* ]]; then
      waits+="${waits:+, }${key#"$path|"}"
    fi
  done
  if [ -n "$waits" ]; then
    [ -n "$sealabForce" ] || return 76
    sealabForce=
    echo "sealab: the daemon $name of the realm $path starts before these calls of the realm are made: $waits. It has their names from its next task on." >&2
  fi
  sealab_try "$sealab" daemon new --realm "$path" "$name" "$@" || return
}

# sealab_daemon_network PATH NAME JSON FLAG...: says when the daemon that is
# there, JSON, has another network than FLAG... state. With none, a task has
# the tethers of its realm, so a daemon from before a tether was stated still
# reaches all that its network does.
sealab_daemon_network() {
  local path=$1 name=$2 json=$3 held want= flag
  shift 3
  for flag in "$@"; do
    case "$flag" in
      --network=*) want=${flag#--network=} ;;
      --*) ;;
      *) break ;;
    esac
  done
  held=$("$sealabJq" -r '.network // empty' <<<"$json") || return 1
  if [ "$held" != "$want" ]; then
    echo "sealab: the daemon $name of the realm $path has the network \`${held:-none}\`, and the description states \`${want:-none}\`; it stays. To replace it, run: sealab daemon remove --realm $path $name && systemctl --user restart sealab-apply" >&2
  fi
}

# sealab_service NAME TARGET [REALM]: the root, or REALM, takes the service
# NAME from TARGET, a path below it. The path leads nowhere until the daemon
# at its end is made.
sealab_service() {
  local name=$1 target=$2 realm=() json held status=0
  if [ -n "${3:-}" ]; then realm=("$3"); fi
  json=$(sealab_read realm show "${realm[@]}") || return 1
  held=$("$sealabJq" -r --arg n "${name#/}" '.services[]? | select((.name | ltrimstr("/")) == $n) | .source // "-"' <<<"$json") || return 1
  if [ -z "$held" ]; then
    sealab_try "$sealab" realm bind "--bind=$name=$target" "${realm[@]}" || status=$?
  elif [ "${held#./}" != "${target#./}" ]; then
    echo "sealab: ${3:-the root} holds the service $name from $held, and the description states $target; it stays" >&2
  fi
  sealab_wait "$status" "${3:-}|service $name"
}
