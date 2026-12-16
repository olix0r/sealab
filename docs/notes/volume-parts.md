# A part of a volume: the design

A realm lends one directory of a volume, a part, to a realm below it: `SOURCE/PATH`.
The design is built.
A realm lends a part of a part, and the Runner mounts a part as a directory that the start opened.
A team's rules give each realm below the driver's realm (the driver is the agent that makes the team's realms and gives the other agents their tasks) its own directory of `trace`.
"The model" says what is built, and "Open" holds what it does not settle.

## The problem

A realm lends a volume whole, or not at all.
A realm below that holds a volume reaches every file of it, and with the volume for writing it changes every file of it.

A team shows the cost.
The driver's realm and each realm below it hold the volume `trace`, for writing, and each agent keeps the record of its session in a directory of its own there.
A worker can read and change the record of the driver and of the reviewer.
One sentence of a brief is the wall: "Read nothing below `/vol/trace`, and write nothing there."

The way around it costs a copy.
With a volume for each realm below, the realm above does not hold what the realm below wrote: its own tasks hold no volume that it owns.
It reads the result through another realm below, or a task copies the result up.

## Desired outcomes

1. **A realm gives a realm below a place in its data.**
   The realm below reads and writes that place, and reaches nothing else of the data.
2. **The realm above reads what the realm below wrote, where it is.**
   It needs no copy, and no task in the realm below.
3. **The wall is the system's.**
   No brief and no instruction to an agent holds it.

## Constraints

- **Closed.** A realm reaches only what its maker gave, and a grant only narrows on the way down.
- **Coherent.** No new primitive where the existing ones suffice: the volume, and the act that lends it.
- **No new reserved name,** and no new service.
- **A person and an agent act in the same way,** and a realm tells an agent what it holds.
- **Outside this work:** a bound on a volume's size, and a wall between realms on source.

## Done

- Each outcome is shown on a real host, once by a person and once by an agent that has the guide alone.
- A team's realms below the driver each hold their own directory of `trace` and no other, and the sentence of the brief is gone.
- The contract says what a part is, who lends one, and what a realm below can do with it.

## The model

1. **A part of a volume is a directory of it.**
   A path below the volume names it, such as `worker` or `runs/worker`.
2. **A realm lends a part as it lends a volume.**
   The source of a grant is `SOURCE/PATH` in place of `SOURCE`: `sealab realm new worker --volume trace/worker:trace`.
   The realm below has the part at `/vol/NAME`, read-write or read-only with `:ro`, as for any volume.
   Its tasks see nothing above the part.
3. **The part exists before the grant.**
   A task that holds the volume makes the directory.
   A task of a realm whose part is not a directory does not start, as with a volume that the host no longer has.
4. **A grant of a part narrows, as a mode does.**
   A realm that holds a volume read-only lends its parts read-only.
5. **A realm lends a part of a volume that it holds or owns.**
   A realm that holds the part `P` lends it on as it is, or lends `SOURCE/PATH`, and the realm below then holds `P/PATH`.
   So each level of a tree of realms can narrow.
6. **A part is no new thing with a life.**
   The volume has the owner and the life.
   `sealab volume remove` refuses while a realm holds the volume or a part of it.
   A realm's record holds the source as its maker gave it, with the path.
7. **Whoever holds the directory above decides what a path names, inside what it holds.**
   A holder of the whole, or of a part above, for writing can move or replace the directory of a part.
   A running task keeps the directory that it started with, and the next task gets what the path names then.
   A link in the path names nothing: a task whose part is reached through a link does not start. So no holder points a part at a directory that it does not hold.
8. **A task has at most seven parts.**
   A realm that would hold more is refused when it is made. A volume that a realm holds whole does not count.

What follows:

- The team's case needs one `mkdir` by the driver and one changed source for each realm below. The driver holds `trace` whole and reads each record in place.
- Two realms may hold parts that overlap, and a realm may hold a part beside the whole.
- A realm that holds parts of two volumes is as a realm that holds the two volumes: "What a volume shares" in `docs/reference/volumes.md` holds for a part as it does for a volume.
- No verb, no service and no record of its own is added. The grammar of a source grows by a path.

## What changes in sealab

- **The Linker** reads `SOURCE/PATH`, resolves `SOURCE` as it does today, and gives the Runner the path.
  It refuses a path that is not plain: each element is a name of letters, digits, `.`, `_` and `-`, and none is `.` or `..`.
  No character of a path can change the meaning of a mount.
- **The Linker** composes the path of a part of a part, and refuses a realm with more than seven parts.
- **The Runner** mounts a whole volume as it does today, and a part as a directory that the start opened.
  The start of a task opens each part's directory, refuses unless what it opened is the directory at the part's path below the volume's directory, and gives podman what it opened as the source of the mount.
  A part that is a file is refused, so `/vol/NAME` is always a directory.
  A part's mount copies nothing of the image into the volume: `TestAMountOfAPartLeavesTheVolumeAsItIs` holds it.
  podman gets no path of a part to resolve, so a swap of a directory for a link after the open changes nothing.
  The open is a short script of `sh` in the command of the task's unit: the host needs no file for it.
  A start that it refuses has a status and a line of its own, and makes no container.
  Before the start the Runner still checks that the path is a directory in the volume and that no element of it is a symlink: that check gives the plain refusal of a part that is missing, a file or a link.
- **podman does not know that a task uses a part's volume.** The Linker's refusal to remove a volume that a realm holds is the guard. An operator who removes a volume with podman removes it under a running task.
- **`sealab realm show`** gives the source with its path, and `sealab volume show` gives each realm's part.
- **The guide and the contract** say what a part is.

## Open

- **A step that turns the opened directory back into a name.** The mount is safe only while podman and its runtime use the descriptor as it is given. They do on one host, with podman 5.7.0 and crun 1.21. A test of the host holds it, with a swap that runs through a number of starts.
- **More than seven parts.** The script is `sh`, which numbers a descriptor with one digit. A program in its place has no such limit, and is a file on the host.
- **A realm above that must not trust a holder of the whole.** A second realm that holds the whole for writing can point a part at another directory of the volume.
  Recommended: the rule that stands, in the words of a part. Give the whole for writing only to a realm that may reach every part.
- **A part of a volume that the realm owns.** No task of the owner holds the volume, so no task of the owner makes the directory.
  Three ways: the owner lends the whole once to a realm below that makes the directories; the Runner makes a missing directory; or the outcome is served by volumes that a realm above lends whole to the owner.
  The second needs the user of the files, which the Runner does not know before a task runs.
  Recommended: the first, and no change.
- **Other versions of podman.** Tried on 5.7.0 alone.
