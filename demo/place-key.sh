#!/bin/sh
# Places the key of a secret of the host's services, and never shows the key.
#
#   sh demo/place-key.sh DIR/key             makes the file DIR/key, and refuses one that exists
#   sh demo/place-key.sh --replace DIR/key   writes a new file in DIR, and renames it onto DIR/key
#
# A key rests in a directory of its own, which holds the one file key. The
# unit of an instance mounts that directory, and the instance reads the file
# at each call. A rename in the directory reaches the instance at its next
# call; a call in flight keeps the key that it read. A mount of the file alone
# would pin the old file until a restart.
#
# It reads one line from the terminal with the terminal's echo off, and it
# restores the terminal at its exit, also after an interrupt. It prints only
# the path and the count of bytes of the key.
#
# The key goes from the terminal to the file through head: it is in no
# argument, no variable and no environment. A new directory gets mode 0700,
# and the script refuses a directory of another mode: whoever can list the
# directory sees the new file before the rename. The
# file has mode 0600. The file is made with an exclusive create, by a link
# from a new file in the same directory, so it never follows a link and never
# writes into a file that exists. --replace renames the new file onto
# DIR/key, which replaces a link itself and not the file that it names.
#
# The key stays in the file until a person removes it.

usage() {
  echo "usage: sh demo/place-key.sh [--replace] DIR/key" >&2
  exit 2
}
refuse() {
  echo "place-key.sh: $*" >&2
  exit 2
}

REPLACE=no
if [ "$1" = --replace ]; then REPLACE=yes; shift; fi
[ $# = 1 ] || usage
KEY=$1
case $KEY in
  /*) ;;
  *) refuse "PATH must be an absolute path." ;;
esac
case $KEY in
  */key) ;;
  *) refuse "PATH must be DIR/key: the instance reads the file key in a directory of its own." ;;
esac
case $KEY in
  *[!A-Za-z0-9._/@+-]*) refuse "PATH must hold only letters, digits and . _ / @ + -, as a unit of systemd takes it." ;;
esac
DIR=${KEY%/*}
[ -n "$DIR" ] || refuse "PATH must be in a directory below /."
[ -t 0 ] || refuse "the key comes from a terminal, and standard input is no terminal."

if [ -L "$DIR" ]; then refuse "$DIR is a link: place the key in a directory that is not a link."; fi
if [ ! -d "$DIR" ]; then
  mkdir -p "${DIR%/*}" && mkdir -m 0700 "$DIR" || refuse "cannot make $DIR."
  echo "place-key.sh: made $DIR with mode 0700" >&2
fi
[ "$(stat -c %u "$DIR")" = "$(id -u)" ] || refuse "$DIR belongs to another user."
[ "$(stat -c %a "$DIR")" = 700 ] || refuse "$DIR has mode $(stat -c %a "$DIR"), and this script needs mode 0700, to make a new file in it (an instance also reads a directory of mode 0500): chmod 700 $DIR."
if [ -e "$KEY" ] || [ -L "$KEY" ]; then
  [ "$REPLACE" = yes ] || refuse "$KEY exists. Nothing is changed. To write a new key in its place, give --replace."
  [ -d "$KEY" ] && refuse "$KEY is a directory."
fi

# The state that the trap reads, set before the trap.
TMP=''
SAVED=''
restore() {
  [ -n "$SAVED" ] && stty "$SAVED" 2>/dev/null
  [ -n "$TMP" ] && rm -f "$TMP"
}
trap restore EXIT
trap 'echo >&2; exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

TMP=$(mktemp "$DIR/.place-key.XXXXXX") || refuse "cannot write in $DIR."
chmod 0600 "$TMP" || refuse "cannot set the mode of the new file."
SAVED=$(stty -g) || refuse "cannot read the terminal's settings."
printf 'Paste the key, then press Enter. The terminal does not show it.\n' >&2
stty -echo || refuse "cannot turn off the terminal's echo."
head -n 1 > "$TMP"
stty "$SAVED"
SAVED=''
printf '\n' >&2

grep -q '[^[:space:]]' "$TMP" || refuse "the line is empty. Nothing is changed."
BYTES=$(tr -d '\n' < "$TMP" | wc -c | tr -d ' ')
if [ "$REPLACE" = yes ]; then
  mv -f "$TMP" "$KEY" || refuse "cannot rename the new file onto $KEY."
else
  ln "$TMP" "$KEY" 2>/dev/null || refuse "$KEY appeared meanwhile. Nothing is changed."
fi
printf '%s: %s bytes, mode 0600\n' "$KEY" "$BYTES"
