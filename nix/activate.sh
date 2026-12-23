# The functions of the activation of `nix/home-manager.nix`. The activation of
# home-manager sources this file in bash with `set -eu` and `pipefail`, and
# gives `run`, `verboseEcho`, `warnEcho` and `errorEcho`, which write to
# standard output. It sets `sealab`, `sealabPodman`, `sealabSystemctl` and
# `sealabJq` to the programs, and `sealabMarks` to the directory of the marks.
#
# Each function makes a thing that the host lacks. A realm, a daemon, a
# volume, a word and a service that is there stays as it is. A function
# compares the source of a word of the root or of a realm directly below it,
# of a volume of a directory and of a service from below, and says when it
# differs; it compares nothing else. A realm
# that is there and that this module did not make ends the switch. An image
# of a stated name is replaced by the stated build.
#
# A bind, a daemon and a service can each need another of them first: a
# service leads to a daemon, a realm takes a service that the realm above has
# from below, and a daemon reads the names of its realm once, at its start.
# So these three go to a queue with `sealab_later`, and `sealab_settle` runs
# the queue until it is empty: a function answers 75 when what it needs is
# not there yet. A function of the queue runs with `set -e` off, so each step
# in it that can fail ends with `|| return`.
#
# In a dry run each function prints the call that it would make. It still
# reads the host, and it treats a Linker that does not answer as an empty one.

sealabQueue=()
sealabRefusal=
declare -A sealabWaits=()

# sealab_mark KEY: the path of the file that holds what the module knows of KEY.
sealab_mark() {
  printf '%s/%s' "$sealabMarks" "$(printf %s "$1" | tr '/:' '__')"
}

sealab_note() {
  [[ -v DRY_RUN ]] && return
  mkdir -p "$sealabMarks" && printf %s "$2" > "$(sealab_mark "$1")"
}

# sealab_read CALL...: the JSON of a call that reads, or nothing when the
# Linker answers not_found. Another refusal is an error, so that a Linker
# that does not answer is not taken for an empty one. Call it as
# `json=$(sealab_read ...) || return 1`: a status is lost in a pipe and in an
# argument.
sealab_read() {
  local out
  if out=$("$sealab" "$@" --json 2>&1); then
    printf %s "$out"
    return
  fi
  case "$out" in
    *'"not_found"'*) return ;;
  esac
  [[ -v DRY_RUN ]] && return
  errorEcho "sealab: $out" >&2
  return 1
}

# sealab_load NAME PROGRAM: PROGRAM writes the image NAME to standard output.
# The mark holds the program and the id of the image that it gave, so a
# switch with no new image loads nothing, and an image that another build
# put under the name is replaced.
sealab_load() {
  local name=$1 program=$2 id errors
  id=$("$sealabPodman" image inspect --format '{{.Id}}' "$name" 2>/dev/null || true)
  if [ -n "$id" ] && [ "$(cat "$(sealab_mark "image-$name")" 2>/dev/null)" = "$program $id" ]; then
    return
  fi
  if [[ -v DRY_RUN ]]; then
    echo "$program | $sealabPodman load"
    return
  fi
  verboseEcho "sealab: loading $name"
  errors=$(mktemp)
  if ! "$program" 2>"$errors" | "$sealabPodman" load --quiet >/dev/null; then
    cat "$errors" >&2
    rm -f "$errors"
    errorEcho "sealab: the image $name did not load" >&2
    return 1
  fi
  rm -f "$errors"
  id=$("$sealabPodman" image inspect --format '{{.Id}}' "$name")
  sealab_note "image-$name" "$program $id"
}

# sealab_units IMAGE FILE...: the Linker and the Runner run IMAGE from the
# unit files FILE. systemd makes the two units from the files of Quadlet at a
# reload. The two restart when a container of theirs runs another image, or
# none, or when the unit files are not those of the last restart: the mark
# of the files goes before the restart and comes back after it. A restart of
# the Runner ends each task that a caller is attached to.
sealab_units() {
  local image=$1 want unit fresh=1
  shift
  run "$sealabSystemctl" --user daemon-reload
  if [[ -v DRY_RUN ]]; then
    echo "$sealabSystemctl --user start or restart sealab-runner.service sealab-linker.service"
    return
  fi
  want=$("$sealabPodman" image inspect --format '{{.Id}}' "$image")
  [ "$(cat "$(sealab_mark units)" 2>/dev/null)" = "$*" ] || fresh=
  for unit in sealab-runner sealab-linker; do
    [ "$("$sealabPodman" container inspect --format '{{.Image}}' "systemd-$unit" 2>/dev/null || true)" = "$want" ] || fresh=
  done
  if [ -n "$fresh" ]; then
    "$sealabSystemctl" --user start sealab-runner.service sealab-linker.service
  else
    rm -f "$(sealab_mark units)"
    "$sealabSystemctl" --user restart sealab-runner.service sealab-linker.service
    sealab_note units "$*"
  fi
  # A Linker that does not answer ends the switch here, with its own message.
  "$sealab" realm show >/dev/null
}

# sealab_word KIND WORD SOURCE: a word of the root for an image, a network or
# a device.
sealab_word() {
  local kind=$1 word=$2 source=$3 json held
  json=$(sealab_read realm show)
  held=$("$sealabJq" -r --arg k "$kind" --arg w "$word" \
    '.[$k + "s"][]? | select(.[$k] == $w) | .source' <<<"$json")
  if [ -z "$held" ]; then
    run --quiet "$sealab" realm bind "--$kind=$word=$source"
  elif [ "$held" != "$source" ]; then
    warnEcho "sealab: the root holds the $kind $word from $held, and the description states $source; it stays"
  fi
}

# sealab_directory NAME DIR [REALM]: a volume of a directory, which the host
# offers, or which REALM owns.
sealab_directory() {
  local name=$1 dir=$2 owner=() json held
  if [ -n "${3:-}" ]; then owner=(--realm "$3"); fi
  json=$(sealab_read volume show "${owner[@]}" "$name")
  held=$("$sealabJq" -r '.directory // "-"' <<<"$json")
  if [ -z "$held" ]; then
    run --quiet "$sealab" volume new "${owner[@]}" --dir "$dir" "$name"
  elif [ "$held" != "$dir" ]; then
    warnEcho "sealab: the volume $name is of $held, and the description states $dir; it stays"
  fi
}

# sealab_realm PATH FLAG...: the realm PATH, with no service of its maker,
# which sealab_bind adds. The mark holds the id of a realm that this function
# made. A realm that is there with another id is not this module's, and the
# switch ends: to add a word or a volume to it would give its tasks more than
# its maker gave. A realm of this module gets each stated word that it lacks,
# which the Linker takes while tasks run, and nothing else of it changes.
# The Linker says which word of the maker a word is from only for a realm
# directly below the root, so the source of a word is compared there alone.
sealab_realm() {
  local path=$1 json id flag kind word source held
  shift
  json=$(sealab_read realm show "$path")
  if [ -z "$json" ]; then
    if [[ -v DRY_RUN ]]; then
      run "$sealab" realm new "$@" "$path"
      return
    fi
    json=$("$sealab" realm new "$@" "$path" --json)
    id=$("$sealabJq" -er .id <<<"$json")
    sealab_note "realm-$path" "$id"
    return
  fi
  id=$("$sealabJq" -r .id <<<"$json")
  if [ "$(cat "$(sealab_mark "realm-$path")" 2>/dev/null)" != "$id" ]; then
    errorEcho "sealab: the realm $path is there, and this module did not make it: $(sealab_mark "realm-$path") does not hold its id, $id. Remove the realm, or state another name." >&2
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
          run --quiet "$sealab" realm bind "$flag" "$path"
        elif [ "$held" != "?" ] && [ "$held" != "$source" ]; then
          warnEcho "sealab: the realm $path holds the $kind $word from $held, and the description states $source; it stays"
        fi
        ;;
      --volume=*)
        word=${flag#*:}
        word=${word%%:*}
        if ! "$sealabJq" -e --arg n "$word" 'any(.volumes[]?; .name == $n)' <<<"$json" >/dev/null; then
          warnEcho "sealab: the realm $path lacks the volume $word, and a switch gives a realm that is there no volume"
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
# empty. A round in which no call is done waits a second, because a new
# daemon takes a moment to serve, and ten such rounds in a row end the
# switch with the last refusal.
sealab_settle() {
  local item status idle=0 progress next
  while [ "${#sealabQueue[@]}" -gt 0 ]; do
    progress=
    next=()
    for item in "${sealabQueue[@]}"; do
      status=0
      eval "sealab_$item" || status=$?
      case "$status" in
        0) progress=1 ;;
        75) next+=("$item") ;;
        *) return 1 ;;
      esac
    done
    sealabQueue=("${next[@]}")
    if [ -n "$progress" ]; then
      idle=0
      continue
    fi
    idle=$((idle + 1))
    if [ "$idle" -ge 10 ]; then
      errorEcho "sealab: the switch cannot go on: $sealabRefusal" >&2
      return 1
    fi
    sleep 1
  done
}

# sealab_try CALL...: a call that writes. It answers 75 when the Linker says
# that a name is not there yet.
sealab_try() {
  local refusal
  if [[ -v DRY_RUN ]]; then
    run "$@"
    return
  fi
  refusal=$("$@" 2>&1 >/dev/null) && return
  case "$refusal" in
    *not_found* | *unavailable*)
      sealabRefusal=$refusal
      return 75
      ;;
  esac
  errorEcho "$refusal" >&2
  return 1
}

# sealab_bind PATH NAME[=SOURCE]...: the realm PATH takes each service that
# it lacks from its maker, in one call, because one name can need another. A
# daemon of the realm waits until the call is through.
sealab_bind() {
  local path=$1 json entry status=0 flags=()
  shift
  json=$(sealab_read realm show "$path") || return 1
  for entry in "$@"; do
    if ! "$sealabJq" -e --arg n "${entry%%=*}" 'any(.services[]?; .name == $n)' <<<"$json" >/dev/null 2>&1; then
      flags+=("--bind=$entry")
    fi
  done
  if [ "${#flags[@]}" -gt 0 ]; then
    sealab_try "$sealab" realm bind "${flags[@]}" "$path" || status=$?
  fi
  if [ "$status" = 75 ]; then
    sealabWaits[$path]=1
  else
    unset "sealabWaits[$path]"
  fi
  return "$status"
}

# sealab_daemon PATH NAME FLAG... IMAGE [-- ARG...]: a daemon of the realm
# PATH. It is made after the realm has the services of its maker, because
# its first task starts at once and reads the names of the realm then.
sealab_daemon() {
  local path=$1 name=$2 json
  shift 2
  [[ -v "sealabWaits[$path]" ]] && return 75
  json=$(sealab_read daemon show --realm "$path" "$name") || return 1
  if [ -z "$json" ]; then
    sealab_try "$sealab" daemon new --realm "$path" "$name" "$@" || return
  fi
}

# sealab_service NAME TARGET [REALM]: the root, or REALM, takes the service
# NAME from TARGET, a path below it. The path leads nowhere until the daemon
# at its end serves.
sealab_service() {
  local name=$1 target=$2 realm=() json held
  if [ -n "${3:-}" ]; then realm=("$3"); fi
  json=$(sealab_read realm show "${realm[@]}") || return 1
  held=$("$sealabJq" -r --arg n "$name" '.services[]? | select(.name == $n) | .source // "-"' <<<"$json") || return 1
  if [ -z "$held" ]; then
    sealab_try "$sealab" realm bind "--bind=$name=$target" "${realm[@]}" || return
  elif [ "$held" != "$target" ]; then
    warnEcho "sealab: ${3:-the root} holds the service $name from $held, and the description states $target; it stays"
  fi
}
