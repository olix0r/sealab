# The work environment of one track of work on sealab, made on the host
# (`docs/reference/building.md`, "The work environment"). `flake.nix` runs it
# with bash, with `sealab` and `podman` of the host in PATH, and with these:
#
#   WORK_ENV_TEXT   the texts, each under the realm that it goes to, with
#                   @TRACK@ for the track
#   WORK_ENV_IMAGE  the program that writes the image `sealab-dev`
#   WORK_ENV_HASH   the store hash of that program, the tag of its content
#
# Each step leaves what is there, but the word dev of the root is bound again at
# each run, so that the root reads the tag again. It ends with 3 when the host keeps something
# that differs, and with 2 for a misuse.
set -euo pipefail

usage() {
  echo "usage: work-env [--text] TRACK" >&2
  exit 2
}

textOnly=
if [ "${1-}" = --text ]; then
  textOnly=1
  shift
fi
[ $# = 1 ] || usage
track=$1
# `src.TRACK` is the name of a volume, which holds no "-".
[[ $track =~ ^[a-z][a-z0-9]{0,43}$ ]] || {
  echo "work-env: TRACK is a lower-case letter, then lower-case letters or digits, at most 44 bytes" >&2
  exit 2
}

text() { sed "s/@TRACK@/$track/g" "$WORK_ENV_TEXT"; }
if [ -n "$textOnly" ]; then
  text
  exit 0
fi

status=0
realm=sealab/team/$track
latest=localhost/sealab-dev:dev
image=localhost/sealab-dev:$WORK_ENV_HASH

if ! podman image exists "$image"; then
  "$WORK_ENV_IMAGE" | podman load
  podman tag "$latest" "$image"
fi
podman tag "$image" "$latest"

# A realm below the root takes an image by a word of the root alone. The word
# names the tag dev, which moves to each new image, and not the tag of a
# content: each commit changes the image, and the Linker refuses a new source
# for a word while a task runs in a realm that holds it. A task that runs keeps
# the image it started with; the bind below reads the tag again, and the next
# task takes the new one. The tag of the content stays, so that an older image
# can take the tag dev again.
keep() {
  echo "work-env: the realm sealab lacks the word dev; run this again when no task runs in it" >&2
  status=3
}
sealab realm bind --image "dev=$latest" || {
  echo "work-env: the root did not bind the word dev to $latest; run this again" >&2
  status=3
}
if [ "$(sealab realm show sealab --json | jq -r '.images[]? | select(.image == "dev") | .given')" != dev ]; then
  sealab realm bind sealab --image dev || keep
fi

# The part `trace/team` and the part `trace/team/TRACK` need their directory
# before a task of `sealab/team` and of the track starts. A realm below `sealab`
# that holds the volume whole makes it. No track has a "-", so the name of that
# realm is no track's.
if ! sealab realm show "$realm" >/dev/null 2>&1; then
  setup=sealab/$track-setup
  sealab realm remove "$setup" >/dev/null 2>&1 || true
  sealab realm new "$setup" --volume trace:trace --image dev
  sealab task run --realm "$setup" dev -- mkdir -p "/vol/trace/team/$track"
  sealab realm remove "$setup"
fi

# `put REALM NAME VOLUME` applies the text of REALM in a task of REALM, which is
# where `apply` acts, and writes what is of the realm NAME below it and of the
# volume VOLUME. `apply` ends with 3 when a difference is left, and it always
# leaves those of what the text does not state: the other tracks, and in
# `sealab` all else. So the output drops them. A daemon that the text does not
# state is the realm's own work.
put() {
  local applied=0 answer ours
  answer=$(text | jq --arg realm "$1" '.[$realm]' |
    sealab task run -i --realm "$1" dev -- sealab realm apply --json -) || applied=$?
  [ "$applied" = 0 ] || [ "$applied" = 3 ] || exit "$applied"
  ours='def ours: .realm == $name or (.kind == "realm" and .name == $name) or (.kind == "volume" and .name == $volume);
    def left: .differences[] | select(ours and (.kind != "daemon" or .status != "not stated"));'
  jq -r --arg name "$2" --arg volume "$3" "$ours"'
    (.changes[]?, left) | "\([.kind, .realm, .daemon, .name] | map(select(. != null)) | join(" ")): \(.status)"' <<<"$answer"
  if [ "$(jq --arg name "$2" --arg volume "$3" "$ours"' [left] | length' <<<"$answer")" != 0 ]; then
    status=3
  fi
}

put sealab team ""
sealab volume show --realm sealab/team "src.$track" >/dev/null 2>&1 ||
  sealab volume new --realm sealab/team "src.$track"
put sealab/team "$track" "src.$track"

# shellcheck disable=SC2016 # The task's shell reads the script.
sealab task run --realm "$realm" dev -- bash -c 'set -e
  cd /vol/src
  [ -d sealab/.git ] || git clone sealab::s/git sealab
  cd sealab
  [ -d .jj ] || jj git init --colocate' || {
  echo "work-env: the clone in $realm is not checked: no task ran it to its end" >&2
  status=3
}
exit "$status"
