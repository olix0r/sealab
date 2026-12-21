# `sealab realm bind` changes a realm

This note says how `sealab realm bind` changes a realm's names, images, volumes, variables, working directory and limits in place, and why the command takes `--exact` (form A of "The form of the command").
It is built.
What is not built stands under "Open".

## The problem

A bind that gives names and images alone leaves these faults:

- It changes nothing else of a realm.
- Every other change is a removal and a new making: a name taken away, a volume lent or lent from another place, a variable, a limit.
- A removal takes the volumes that the realm owns, and every realm below it. So a realm with data of its own cannot change at all.
- A removal of a realm is the one act of the daily work that needs a person's word each time.

## Desired outcomes

1. Every property that a maker gives a realm at its making can be given again later, by one command, and the realm stays: its id, its name, the volumes that it owns, the realms below it, and the records of its tasks.
2. The command can be run again with the same result. A script that states a realm brings the realm to that state, whether the realm changed since or not.
3. No task ever meets a realm that changes under it in a way that it cannot have expected.
4. A realm below never holds what the realm above it does not hold, after a change as before it.
5. What works today works as before: a name and an image can be added at any time.

## The form of the command

`sealab realm bind NAME` takes every option of `sealab realm new`. Each option sets what it names.
A thing is taken away by form A of these three:

| | The command | For it | Against it |
| --- | --- | --- | --- |
| A | `--exact`: the realm becomes what the options say, and what they do not name goes | one new word; the same line as `realm new`; a script runs it again and again (outcome 2) | to drop one name by hand, the caller states the whole realm |
| B | a flag for each kind: `--unbind NAME`, `--no-image WORD`, `--no-volume NAME`, `--no-env KEY` | one small change is one short command | four new words; a script cannot say "and nothing else" |
| C | an empty source: `--bind NAME=`, `--volume :NAME` | no new word | hard to read; `--env KEY=` already means an empty value |

Without `--exact`, the options add and set, and take nothing away.

    sealab realm bind sealab --cpus 12                      # sets one limit; the rest stays
    sealab realm bind simbot --volume work.trace/simbot:trace
    sealab realm bind sealab --exact --bind git=git.sealab --bind anthropic ... --cpus 12

The third line is the line that made the realm, with `bind` and `--exact` in place of `new`.

## The model

1. **A change of a realm is a change of its record.** A task reads its names, its volumes, its variables and its bound on CPU when it starts. So a change holds for each task that starts after it.
2. **An option sets what it names.** `--bind NAME=SOURCE` binds NAME to SOURCE, whether NAME was bound or not. The same holds for an image's word, a volume's name, a variable, the working directory and each limit.
   The command line refuses a limit of 0. In the service, a limit of 0 keeps the realm's own limit, and with `exact` it clears it: a realm directly below the root then gets the default of 2 GiB and 512 processes.
3. **A realm below follows.** It holds a name through the realm above, so after the change it reaches what the name leads to now. The record of a realm holds the source's name already, and a restart of the Linker resolves it again, so no other rule would survive a restart.
4. **A change that leaves a realm below with a name that leads nowhere is refused,** and nothing changes. The answer names the realm below and the name. So what goes is taken from the realms below first. `sealab volume remove` has this rule today.
5. **When a change is taken.** A change that only adds names, images, networks and devices, or that leads a word to the same thing of the host, is taken at any time, and a running task that inherits gets the names.
   Every other change is taken only when no task runs in the realm or in a realm below it. With a task running it is refused, and the answer names the task.
6. **A limit is changed on the realm's slice.** systemd changes a property of a slice that exists. The Runner sets a slice's limits at the making, and again at a change with no task running.
7. **Who can change a realm** is who can bind to it today: the realm above it, and the host for a realm below the root. A source is looked up in the realm directly above, as today.
8. **What does not change:** the realm's name, the realm that it is below, and the volumes that it owns, which `sealab volume new` and `sealab volume remove` change.

## What the code has for it

- The Linker's record holds, for each name, image and volume, the name of its source in the realm above, and not what the name leads to. A restore resolves each again and checks the chain (`internal/linker`, `record`, the comment of `Services`). A change is that same pass for one realm and those below it.
- `Bind` of `sealab.realm` plans the new record and the held set of the realm and of each realm below it, and stores them together (`internal/linker`, `planBind`, `followBelow`).
- The Runner's call `Limit` sets the limits of a realm's slice (`internal/runner`, `SetSliceLimits`).

## What the host showed

- systemd takes "no limit" for memory, processes and CPU on a slice that has them, and the cgroup then reads `max`.
- systemd takes properties for a slice that it does not know, loads the name, and leaves a directory of drop-in files for it. So `SetSliceLimits` looks the slice up first. The stop of a slice that had its limits set leaves no such directory.
- A realm whose task's unit was stopped took `--cpus 4 --volume work.trace/simbot:trace` in one call. Its id, its volumes and every file in them were the same after it. A task of the realm and a task two realms below read `400000 100000` in `cpu.max`. The task was away for 23 seconds on one host and came back with its state.
- With the task running, the same call was refused, and the message named the task and its realm.
- `--exact` on a realm with a realm below: a call that drops an image that the realm below holds is refused, and the message names the realm below. A call that keeps the image takes: the names and the variable go, the file in the owned volume stays, and a task below reads the new bound.

## What a change costs a task that is kept running

The operator stops the unit of the task, changes the realm and starts the unit: three commands. The names below are an example.

    systemctl --user stop simbot-bot
    sealab realm bind simbot --cpus 4
    systemctl --user start simbot-bot

## Open

- **A limit is not taken away without `--exact`.** A call without it sets a limit and cannot clear one. Whether one limit should be cleared alone is not proposed.
- **A task that is kept running.** Whether `bind` should say which unit to stop is not proposed.
- **Two Binds at once.** While one Bind changes a limit of a realm, a second that changes a limit of it gets `unavailable` and calls again.
- **A realm below that holds a volume's part.** When the realm above gets the volume from another place, the part below is composed again. That the directory exists is checked at a task's start, and not at the change, as today.
- **A limit below what is in use** cannot happen with no task running. With the rule of point 5 relaxed for limits, it could: not proposed.
