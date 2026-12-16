# Volumes and a team's rules

This note sets one volume for each kind of data, lent in parts, and the rules that a team of agents follows for it.
The mount, the layout of the records and the rules marked "done" are built.
A rule of age for the records, an end for the old records, the source of a track as a directory of one volume, and a single act that ends each kind of data are not built: they stand as proposals and as open points.
`volume-parts.md` is the design of a part of a volume.
A track is one line of work of a team: a realm with its own source volume.
A planner is the agent that writes the change text, and a driver is the agent that starts and watches the workers.
Simbot is a bot that answers on Bluesky, and the second project that sealab hosts.

## The problem

Each realm gets more of the data than it needs, and nothing says how long data stays.

- The realm `sealab` holds the whole volume of the records, and so does each track below it. A second project that kept its records there would be read by the first.
- A realm that holds a part lends it on as it is. So only one level of a tree of realms can narrow, and a team's wall on the records holds only because each track holds the whole.
- A realm's own tasks hold no volume that the realm owns. So each use has a realm above that owns the volumes and runs nothing: `sealab` for the tracks, `simbot` for the bot of simbot. An agent can make a volume and cannot write to it.
- The records keep a directory for every run, and a Go cache of a track can reach many gigabytes (on one host, 17 GB). No rule ends either. The operator removes each track's realm and volume by hand.
- Each driver of a team works out the same commands from prose, and some drivers start a first agent wrong.

## Desired outcomes

1. **Each realm sees its own slice of the data, at every level.** A project does not see another project's records, a track not another track's, and an agent not another agent's.
2. **Each realm reads what the realms below it wrote, where it is.**
3. **A realm that holds data can use it and can lend a piece of it.** No realm exists only to own.
4. **Each kind of data has one life, and one act ends it.**
5. **A driver runs a team from commands that it copies,** and judges only what needs judgment.

## The layout

A volume is declared once, at the top, for one kind of data. Each realm below gets a directory of what the realm above holds, and narrows again.

```
work.trace                 the records: the host's volume
  sealab/                  the realm sealab
    TRACK/                 a track's realm, with its planner and its driver
      work/                a worker's realm
      review/              a reviewer's realm
  simbot/                  the realm simbot
    sup/                   the supervisor
```

| Kind | Volume | Who narrows it | Life | Who ends it |
|---|---|---|---|---|
| Records of agents | `work.trace`, of the host | every level, as above | kept for the operator | the realm above removes a directory; a rule of age is open |
| A cache | a directory of the track's source volume | no level: a team shares it whole | the track's | the operator, with the source |
| The source of a track | `src.TRACK`, which the realm `sealab` owns | no level: a team shares it whole | the track's | the operator, after the merge |
| A product's code and state | a directory of a volume that the product's realm holds | the supervisor, for the bot | the product's | the operator |

A team shares the source and the cache whole, and that is a statement of trust: the reviewer runs the worker's code, with the cache for writing, so a wall there would close nothing.
The wall of a team is on the records and on the names that each realm holds.

## What changes in sealab

- **A part of a part is lent.** This is built. A realm that holds the part `P` lends `SOURCE/PATH`, and the realm below gets `P/PATH`. The other rules of a part stand.
  This needs a mount that the lender cannot redirect. Of the ways that the host showed, the build takes the opened directory: the start opens each part, refuses a part that is not the directory that was asked for, and gives podman what it opened.
  The mount's source is the thing that was checked, so no setup of the host starts a task on a mount that nothing checked. The host needs no file for it, and a refusal has a status and a line of its own.
  On one host it adds about 20 ms to a start of 75 ms, and a task takes at most seven parts.
  podman no longer knows that a task uses the volume. The Linker's refusal to remove a volume that a realm holds stands, so only an operator who removes a volume with podman meets this.
- **Nothing else.** No verb, no service and no new kind of volume. A realm-owned volume stays for data whose life is a realm's.

## What others do for the same mount

The race is a known one, and the tools that mount a directory of a volume for a party that does not hold the whole use the opened directory.
This is read from their public texts, and not from a trial.

- **Kubernetes, `subPath`.** A pod that shares a volume could plant a link and get a path of the host mounted (CVE-2017-1002101). The kubelet now opens the path element by element and mounts `/proc/PID/fd/N`.
  The same hole opened again in 2021 (CVE-2021-25741): the `mount` program read the name behind `/proc/PID/fd/N` and mounted by that name, so the swap won once more. The repair makes the program use the descriptor as it is.
- **Docker, a subpath of a volume.** The daemon opens each element beneath the volume's directory, with `openat2` where the kernel has it, mounts `/proc/PID/fd/N` at a place of its own, and gives that to the runtime.
- **runc.** After a swap of a mount's target (CVE-2021-30465) it checks a path by `readlink` of `/proc/self/fd/N`, which is the check of the wrapper here.
- **podman, `subpath`.** It resolves the path inside the volume and stops there. Its wall is between a container and the host, and not between two holders of one volume.

The lesson of 2021 bears on the design: no step after the open may turn the descriptor back into a name.
On one host podman keeps `/proc/PID/fd/N` as the source, and no start of 818 landed wrong. A test of sealab holds this for each version of podman.

## What changes in the rules of a team

- A driver copies each command that every driver repeats, and each command stands where it belongs.
  The guide's topic `team` shows the whole command for a worker's realm and for a reviewer's: with `--workdir`, with a variable that is given again, and with a directory of a volume for the records.
  `docs/team/driver.md` names the commands of jj, which the guide does not hold. This is done for the two workspaces.
  The driver's rules still say what must be so, and a driver's report still says what the guide lacked: a team stays a test of the guide.
- A change text asks for no count of commits. A repair is always one more commit, and the operator squashes when a history needs it.
- Each realm below a driver has its own directory of the records. This is done, with a part of the whole that the track holds.
- A track gets `trace/TRACK` and lends `trace/work` and `trace/review` below it, and the realm `sealab` gets `work.trace/sealab`. This is done.

## A file of the host goes into a volume by a task's input

No command is missing for it. `sealab task run` sends its standard input to the task, so a task of a realm that holds the volume writes the caller's stream there (`docs/reference/volumes.md`, where it says how data goes into a volume and out of it).
A tree goes in as an archive: `tar -C DIR -c . | sealab task run --realm R base -- tar -C /vol/NAME -x`.

- On one host, a tree with a file of 5 MB went in in 0.35 seconds with the same bytes, and 200 MB in 0.5 seconds.
- The files belong to the image's user, so every task of that image reads and writes them. A file that podman put there belongs to another user, and the image's user cannot replace it.
- A realm's own tasks hold no volume that the realm owns. So the operator makes one realm below the owner that holds the volume for writing, and the realms that work hold it read-only: for simbot's inputs that realm is `simbot/load`, which the supervisor cannot reach.

## Open

- **A hook in place of the opened directory.** A hook that checks the mount after podman made it holds as well, adds less time, and keeps podman's knowledge of the volume. It needs a program and a file on the host, and a host that lacks them starts each task with no check and says nothing, so the Runner would have to test its own guard. The build takes the opened directory, and the hook stays a rejected alternative for that reason.
- **The records of `simbot` made before the move** are in the volume `home`, which the realm owns, and they go with the realm. The realm now holds `work.trace/simbot`, the realm `simbot/sup` holds it too, and a new pass of the supervisor (simbot's agent that writes the bot's code) writes its records there. `sealab realm bind` gave both realms the volume in place.
- **A rule of age for the records.** None is proposed. The layout makes one possible: a track's records are one directory.
- **Old records.** The directories of before the layout stay at the top of the volume, which no realm then holds. The operator moves or removes them.
- **Whether the source of a track becomes a directory of one volume.** It would end the volume for each track. A team would still share it whole.
