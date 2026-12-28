#!/bin/sh
# The runtime of the tests of the seat. It takes `create --bundle B --pid-file P
# ID` after the options. It keeps its line in `argv` and runs `before`. Then it
# starts `task` with its own standard streams, has the task's pid written into P,
# runs `after` and ends. All four files are in its working directory.
printf '%s\n' "$@" > argv
while [ "$1" != create ]; do shift; done
pidfile=$5
[ ! -e before ] || . ./before
# The task is never a child of this shell. A shell reaps a child that ends, and
# then the tether finds no process of the task. `setsid -f` forks and ends, so
# the task goes to the tether, which adopts orphans.
# An earlier start in this directory left its pid, which ends no wait here.
rm -f "$pidfile"
setsid -f sh -c 'echo $$ > "$1"; exec sh ./task' sh "$pidfile"
until [ -s "$pidfile" ] || [ ! -e task ]; do sleep 0.01; done
[ ! -e after ] || . ./after
