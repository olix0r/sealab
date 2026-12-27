#!/bin/sh
# The runtime of the tests of the seat. It takes `create --bundle B --pid-file P
# ID` after the options. It keeps its line in `argv` and runs `before`. Then it
# starts `task` with its own standard streams, writes the task's pid into P and
# ends. All three files are in its working directory.
printf '%s\n' "$@" > argv
while [ "$1" != create ]; do shift; done
pidfile=$5
[ ! -e before ] || . ./before
# `&` alone gives a command no standard input.
exec 3<&0
setsid sh ./task <&3 3<&- &
echo $! > "$pidfile"
