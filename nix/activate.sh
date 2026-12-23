# The functions of the activation of `nix/home-manager.nix`. The activation of
# home-manager sources this file in bash with `set -eu` and `pipefail`, and
# gives `run`, `verboseEcho`, `warnEcho` and `errorEcho`. It sets `sealab`,
# `sealabPodman`, `sealabSystemctl` and `sealabJq` to the programs.
#
# Each function makes a thing that the host lacks. A thing that is there
# stays as it is: a function that finds another value says so and goes on.
# A realm that is there and that this module did not make ends the switch.
#
# In a dry run each function prints the call that it would make. It still
# reads the host, and it treats a Linker that does not answer as an empty one.

sealabMarks="${XDG_STATE_HOME:-$HOME/.local/state}/sealab-nix"

# sealab_mark KEY: the path of the file that holds what the module knows of KEY.
sealab_mark() {
  printf '%s/%s' "$sealabMarks" "$(printf %s "$1" | tr '/:' '__')"
}

sealab_note() {
  [[ -v DRY_RUN ]] && return
  mkdir -p "$sealabMarks"
  printf %s "$2" > "$(sealab_mark "$1")"
}

# sealab_read CALL...: the JSON of a call that reads, or nothing when the
# Linker answers not_found. Another refusal ends the switch, so that a Linker
# that does not answer is not taken for an empty one.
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
  errorEcho "sealab: $out"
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
    errorEcho "sealab: the image $name did not load"
    return 1
  fi
  rm -f "$errors"
  id=$("$sealabPodman" image inspect --format '{{.Id}}' "$name")
  sealab_note "image-$name" "$program $id"
}

# sealab_units IMAGE FILE...: the Linker and the Runner run IMAGE from the
# unit files FILE. systemd makes the two units from the files of Quadlet at a
# reload. The mark is written after the restart, so a switch that failed
# before it restarts at the next one. A restart of the Runner ends each task
# that a caller is attached to.
sealab_units() {
  local image=$1 want
  shift
  run "$sealabSystemctl" --user daemon-reload
  if [[ -v DRY_RUN ]]; then
    echo "$sealabSystemctl --user start or restart sealab-runner.service sealab-linker.service"
    return
  fi
  want="$("$sealabPodman" image inspect --format '{{.Id}}' "$image") $*"
  if [ "$(cat "$(sealab_mark units)" 2>/dev/null)" = "$want" ]; then
    "$sealabSystemctl" --user start sealab-runner.service sealab-linker.service
  else
    "$sealabSystemctl" --user restart sealab-runner.service sealab-linker.service
    sealab_note units "$want"
  fi
  # A Linker that does not answer ends the switch here, with its own message.
  "$sealab" realm show >/dev/null
}

# sealab_word KIND WORD SOURCE: a word of the root for an image, a network or
# a device.
sealab_word() {
  local kind=$1 word=$2 source=$3 held
  held=$(sealab_read realm show | "$sealabJq" -r --arg k "$kind" --arg w "$word" \
    '.[$k + "s"][]? | select(.[$k] == $w) | .source')
  if [ -z "$held" ]; then
    run --quiet "$sealab" realm bind "--$kind=$word=$source"
  elif [ "$held" != "$source" ]; then
    warnEcho "sealab: the root holds the $kind $word from $held, and the description states $source; it stays"
  fi
}

# sealab_directory NAME DIR [REALM]: a volume of a directory, which the host
# offers, or which REALM owns.
sealab_directory() {
  local name=$1 dir=$2 owner=() held
  if [ -n "${3:-}" ]; then owner=(--realm "$3"); fi
  held=$(sealab_read volume show "${owner[@]}" "$name" | "$sealabJq" -r '.directory // "-"')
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
sealab_realm() {
  local path=$1 json id flag kind word name
  shift
  json=$(sealab_read realm show "$path")
  if [ -z "$json" ]; then
    run --quiet "$sealab" realm new "$@" "$path"
    [[ -v DRY_RUN ]] && return
    sealab_note "realm-$path" "$("$sealab" realm show "$path" --json | "$sealabJq" -r .id)"
    return
  fi
  id=$("$sealabJq" -r .id <<<"$json")
  if [ "$(cat "$(sealab_mark "realm-$path")" 2>/dev/null)" != "$id" ]; then
    errorEcho "sealab: the realm $path is there, and this module did not make it; remove it, or state another name"
    return 1
  fi
  for flag in "$@"; do
    case "$flag" in
      --image=* | --network=* | --device=*)
        kind=${flag%%=*}
        kind=${kind#--}
        word=${flag#*=}
        word=${word%%=*}
        if ! "$sealabJq" -e --arg k "$kind" --arg w "$word" \
          'any(.[$k + "s"][]?; .[$k] == $w)' <<<"$json" >/dev/null; then
          run --quiet "$sealab" realm bind "$flag" "$path"
        fi
        ;;
      --volume=*)
        name=${flag#*:}
        name=${name%%:*}
        if ! "$sealabJq" -e --arg n "$name" 'any(.volumes[]?; .name == $n)' <<<"$json" >/dev/null; then
          warnEcho "sealab: the realm $path lacks the volume $name, and a switch gives a realm that is there no volume"
        fi
        ;;
    esac
  done
}

# sealab_daemon PATH NAME FLAG... IMAGE [-- ARG...]: a daemon of the realm PATH.
sealab_daemon() {
  local path=$1 name=$2
  shift 2
  if [ -z "$(sealab_read daemon show --realm "$path" "$name")" ]; then
    run --quiet "$sealab" daemon new --realm "$path" "$name" "$@"
  fi
}

# sealab_service NAME TARGET [REALM]: the root, or REALM, takes the service
# NAME from TARGET, a path below it. A path leads nowhere until the daemon at
# its end is made, so that refusal alone has ten tries, a second apart.
sealab_service() {
  local name=$1 target=$2 realm=() held refusal tries=0
  if [ -n "${3:-}" ]; then realm=("$3"); fi
  held=$(sealab_read realm show "${realm[@]}" | "$sealabJq" -r --arg n "$name" \
    '.services[]? | select(.name == $n) | .source // "-"')
  if [ -n "$held" ]; then
    if [ "${held#/}" != "$target" ]; then
      warnEcho "sealab: ${3:-the root} holds the service $name from $held, and the description states $target; it stays"
    fi
    return
  fi
  if [[ -v DRY_RUN ]]; then
    run "$sealab" realm bind "--bind=$name=$target" "${realm[@]}"
    return
  fi
  while ! refusal=$("$sealab" realm bind "--bind=$name=$target" "${realm[@]}" 2>&1 >/dev/null); do
    tries=$((tries + 1))
    case "$refusal" in
      *not_found* | *unavailable*) [ "$tries" -lt 10 ] || { errorEcho "$refusal"; return 1; } ;;
      *) errorEcho "$refusal"; return 1 ;;
    esac
    sleep 1
  done
}

# sealab_bind PATH NAME[=SOURCE]...: the realm PATH takes each service from
# its maker, when it holds no service of that name.
sealab_bind() {
  local path=$1 json entry
  shift
  json=$(sealab_read realm show "$path")
  for entry in "$@"; do
    if ! "$sealabJq" -e --arg n "${entry%%=*}" 'any(.services[]?; .name == $n)' <<<"$json" >/dev/null 2>&1; then
      run --quiet "$sealab" realm bind "--bind=$entry" "$path"
    fi
  done
}
