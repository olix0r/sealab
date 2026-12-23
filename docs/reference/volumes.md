# Volumes

A volume is a directory on the host's disk that a realm has under a name, and that each task of the realm has at `/vol/NAME`.
A volume is no service, and a volume name and a service name may be spelled alike.
An act makes a volume, an act lends it, and an act ends it:

- `sealab volume new NAME` makes it. With `--realm REALM`, the realm `REALM`, which the caller made, owns it (see "A volume that a realm owns"). Without `--realm`, on the host the host offers the volume, and in a realm the realm owns it. On the host, `--dir DIR` makes it of the directory `DIR` of the host (see "A volume of a directory of the host").
- `sealab realm new --volume SOURCE:NAME[:ro]` lends it to a realm.
- A task of the realm reaches it at `/vol/NAME`. Data goes into a volume and out of it by a task whose input or output is the caller's stream: `sealab task run --realm dev base -- sh -c 'cat > /vol/src/data' < data` writes the caller's standard input in the volume, and `sealab task run --realm dev base -- cat /vol/src/data > data` writes the volume's file to the caller's standard output.
- `sealab volume remove NAME` ends it, and so does the removal of its owner.

`bin/sealab` is the binary that `docs/reference/install.md`, "Install", builds.
The volumes `main.src` and `main.gocache` of the examples are the host's: "A volume of the root" and "A volume that the operator declares" make them.
`realm bind` takes the same options as `realm new`, and `docs/reference/realms.md`, "A change of a realm", says when it is refused.

A maker lends volumes in one form, `--volume SOURCE:NAME[:ro]`, at `realm new`, which calls `sealab.realm/New` with the member `volumes`:

```
bin/sealab realm new dev --bind anthropic=main.anthropic --bind sealab.realm \
    --image base \
    --volume main.src:src \
    --volume main.gocache:gocache:ro
```

Each task of the realm has each volume at `/vol/NAME`, read-write, or read-only with `:ro`, with the owners and the modes that its files have.
A file that podman put into a volume belongs to another user, and the image's user cannot replace it.
`SOURCE` is one of three:

- A volume that the host offers, by its name, for a realm that the host makes.
- A volume of the realm's source, by the name that the source has it under, for a realm below another. A task of `dev` makes `realm new build --volume src:src:ro`, and from the host it is `realm new dev/build --volume src:src:ro`. A realm below never gets more than the realm above has: a volume that is read-only above stays read-only. A source that the realm above does not have, such as `/vol/src`, is no volume, and `New` answers `not_found`.
- A volume that the realm's source owns, by its name, for a realm below another: the source lends it (see "A volume that a realm owns").

A task that makes a realm gives it a volume that the task's realm holds, by its name, in the second form above, or a volume that the task's realm owns, in the third.

`NAME` has the form of one part of a realm's name: a lower-case letter, then lower-case letters, digits or `-`, at most 63 bytes.
No two volumes of a realm have one name.
A realm has at most 16 volumes, and a `New` that gives more is refused before any other check of its volumes.
`realm bind --volume` sets a volume by its `NAME`: it replaces the volume of that name, or adds one.
Without `--exact`, nothing takes a volume away.
A volume under a name that the realm owns is refused with `already_exists`.
A tool that looks for its files at a fixed path finds no volume there: a variable of the realm's environment tells it `/vol/NAME`, such as `--env GOCACHE=/vol/gocache` for Go's build cache (see `docs/reference/realms.md`, "A realm's environment").
The Runner mounts each whole volume with podman's option `nocopy`: without it, podman copies an image's files at `/vol/NAME` into an empty volume at its first mount, also at a read-only one, and a task that has the volume read-only would fill it for the next task.
A part is a bind of a directory that the start opened, which copies nothing of the image and takes no `nocopy` (see "A part of a volume").
A path that a task's image declares a volume of, with `VOLUME`, gets no volume: the task reads the image's directory there, read-only, as the rest of its root.
The Runner runs each task with `--image-volume=ignore`; podman's default gives such a path a volume of its own on the disk, which no realm gave and no memory limit binds.

A task learns its realm's volumes from the member `volumes` of `GET /`, apart from the services: each with its name, its path `/vol/NAME` and its mode.
`sealab realm show` prints them in a table of their own, with the columns `VOLUME`, `PATH` and `MODE`, and for a realm that you made with the column `SOURCE`, the source as its maker gave it.
The realm's record holds each volume as its maker gave it, and a restart and a reboot resolve the sources again (see `docs/reference/tasks.md`, "A reboot").
A record of a volume by a path, of the form before names, holds no name: a start holds its realm, with what is below it, and the journal says why.

## A volume of the root

The host makes and removes a volume that it offers with four commands, which call `sealab.volume`.
A realm holds that service only when its maker bound it, with `sealab.realm`, and a task of a realm that lacks it gets `not_found`: for the volumes of a realm, see "A volume that a realm owns".

```
bin/sealab volume new main.src
bin/sealab volume list
bin/sealab volume show main.src
bin/sealab volume remove main.src
```

`volume new` makes a volume of podman with the label `sealab.volume`, whose value is the name.
Its name in podman is `sealab-vol-`, then the name with each `.` written as `-`: `main.src` is `sealab-vol-main-src`, the name that `units/sealab-vol-main-src.volume` gives.
A name has no `-`, so no two names give one podman name, and no such name starts with `sealab-rvol-`, the stem of a volume that a realm owns.
The name is a service name of at most 48 bytes that does not start with `sealab` in any case.
`new` answers `already_exists` when the host offers the name.
`volume list` gives each volume with its owner and the realms directly below the host that hold it.
`volume show` gives each such realm with its name for the volume, its mode and its part.
`volume remove` refuses with `invalid_argument` while such a realm holds the volume, and the message names the realms: remove the realms first.
A realm that holds a part of the volume holds the volume.
It also removes a volume that an operator's unit or a person made: give the value of its label `sealab.volume`, such as `main.src`.
`volume new` passes no owner to podman: podman gives a fresh volume to the user of the first task that mounts it, so that task owns the files.
This does not hold for a volume of a directory of the host.

## A volume of a directory of the host

A service of the host reads its key, its state or its models from directories of the host.
The operator offers such a directory as a volume, and a realm takes it as any volume that the host offers, whole or a part, read-write or read-only:

```
bin/sealab volume new main.keys --dir /srv/keys
bin/sealab realm new signer --bind sealab.task --image base --volume main.keys:keys:ro
```

`--dir` is the member `directory` of `sealab.volume/New`, and only the host gives it.
With `--realm REALM`, the realm `REALM` owns the volume, and lends it to a realm below as any volume that it owns:

```
bin/sealab volume new keys --realm svc/bsky --dir /srv/keys
bin/sealab realm new svc/bsky/read --bind sealab.task --image base --volume keys:keys:ro
```

A task gets `invalid_argument`: a task that chose a directory would read and write each file of the host's user.
The Linker refuses the call, and the Runner refuses it again outside the root's scope.

`DIR` is an absolute path of at most 1024 bytes in its one spelling, and is not `/`.
Each element is one or more ASCII letters, digits, `.`, `_` or `-`, and none is `.` or `..`.
Each element is a directory that is there, and no link: podman follows a link at each mount.
The refusal says what is wrong with the path.

The volume is a volume of podman with the name and the label of any other that the host offers or that a realm owns, made with `--opt=type=none --opt=o=bind --opt=device=DIR --uid=0 --gid=0`.
Without `--uid=0` and `--gid=0`, podman gives an empty `DIR` to the user of the first task that mounts it, also read-only; with them it changes no owner.
podman's own directory of the volume, its `Mountpoint`, is empty while no container has the volume, so the Runner takes `DIR` for a part and for a working directory, from the member `Options` of podman's list.

`volume list` and `volume show` on the host print `DIR`.
`volume remove` removes the volume, and neither `DIR` nor a file in it, and so does the removal of the realm that owns it.
When the Runner refuses `DIR` for a realm, the record of the realm keeps the name with no volume: a second `volume new` with a right `DIR` makes it, and `volume remove` clears the name.

The files belong to whom the host says, and a task gets no more than its user may do:

- A task whose image runs as root is the host's user: it reads a key of mode 0600 that the host's user owns, and it writes there when the volume is read-write.
- A task of another user is not the host's user. It does not read such a key, and it reads nothing of a directory of mode 0700: "Permission denied". Such a task needs an image that runs as root, or files whose mode or owner lets its user read them.

Each task of a realm reads the realm's volumes, so give a secret to a realm that holds only the daemon that uses it.

Before each start, the Runner asks podman once, in its user namespace, for the type of each element of the path of each such volume of the task.
When a directory is gone, or a link is on its path, `Spawn` answers `unavailable`, names `/vol/NAME`, and starts no task.
The check and the run are two steps, which is a known limit:

- When `DIR` goes between them, the task fails at its start with status 126, and podman's error in its log names `DIR`.
- When a link replaces an element of the path between them, podman follows it for a whole volume. A part is safe: the script of the start refuses it. So offer no directory that is below one that a task can write.

No answer, no error and no log line of sealab gives `DIR` to a task.
The kernel can: `/proc/self/mountinfo` in a task gives the path of each of its mounts within the host's file system that holds it.
For such a volume that is `DIR`, without the mount point of its file system when that is not `/`, as it is podman's directory for any other volume.

Two volumes may be of one directory, or of a directory and one below it, and sealab does not refuse it.
Each has its own holders and its own modes: `:ro` on one does not stop a write through the other, and the removal of one leaves the other.

A volume of a unit whose options in podman are `type=none`, `o=bind` and `device=DIR` is such a volume too: the same check comes before each start.

## A part of a volume

A maker lends one directory of a volume, and not the whole, with `--volume SOURCE/PATH:NAME[:ro]`.
`SOURCE` is any of the three sources above, and `PATH` is the part: a path below the volume.
Each task of the realm has the directory `PATH` of the volume alone at `/vol/NAME`, and no other file of the volume.
So a realm above, which holds the volume whole, reads what the realm below wrote where it is, with no copy.
A part has no owner and no life of its own: the volume has both.
Whoever holds the directory above for writing decides what a path names, inside what it holds: a running task keeps the directory that it started with, and the next task gets what the path names then.
So give the whole for writing only to a realm that may reach every part.
Two realms may hold parts that overlap, and a realm may hold a part beside the whole.
"What a volume shares" holds for a part as for a volume.
The Runner mounts it with `--mount=type=bind,src=/proc/PID/fd/N,dst=/vol/NAME,nosuid,nodev`, and adds `,ro` for `:ro`.
The unit's command is `podman unshare /bin/sh -c SCRIPT`, and the script opens the directory of the part on the descriptor `N` before it runs `podman run`.
The script refuses unless what it opened is the directory at `PATH` below the volume's directory, so podman gets no path to resolve, and a swap of a directory for a link after the open changes nothing.
On one host, the mount of a part adds about 20 ms to a start of 75 ms.
No step after the open turns the descriptor back into a name: a mount by the name behind `/proc/PID/fd/N` lets such a swap win, as in Kubernetes (CVE-2021-25741).
podman's own `subpath` does not serve: it resolves the path inside the volume, which is a wall between a container and the host, and not between two holders of one volume.
A hook that checks the mount after podman made it would hold too, and podman would then know the volume; but it needs a program and a file on the host, and a host that lacks them would start each task with no check and say nothing.
A bind copies no file of the image into a part: a task whose part is an empty directory sees it empty, also where its image holds files, and the volume holds nothing new.
A task has at most 7 parts, because the script holds each on a descriptor of `sh`, from 3 to 9.
A whole volume does not count.

The Linker cuts a source at its first `/`.
A source with nothing before that `/`, such as `/vol/work`, is no volume, and `New` answers `not_found`.
`PATH` is one or more elements joined by `/`.
Each element is one or more ASCII letters, digits, `.`, `_` or `-`, and no element is `.` or `..`.
So `PATH` has no leading `/`, no trailing `/`, no `//`, no comma and no colon.
A `PATH` of another form answers `invalid_argument` at `New`, and a record that holds one holds its realm at a restart.

A realm that holds a part lends it as it holds it, or lends `SOURCE/PATH` of it.
A realm below gets the same part, or the part with `PATH` below it, and `:ro` narrows its mode.
A realm that holds the part `ws` and lends `work/a` gives a realm below the part `ws/a`.
A `New` that makes a realm with more than 7 parts answers `invalid_argument`: a part that a realm lends on whole counts, and so does a part of a volume that the realm above owns.
A record with more than 7 parts holds its realm at a restart.

Nothing makes the directory of a part.
`New` does not look into the volume, so a realm whose part is missing is made.
Before each start, the Runner asks podman, in its user namespace, for the type of the volume's directory and of each element of `PATH` below it, as it does for a working directory.
A part that is missing, that names a file, or that has a link on its path answers `invalid_argument`, and no task starts.
A link names nothing: a holder of the directory above can swap a directory of the path for a link after that check, and the script then refuses the part.
Such a task fails at its start with status 3 and one line in its log that names `/vol/NAME`, and podman makes no container.
The message names `/vol/NAME`, and neither the part, the host's directory nor podman's name of the volume.
A volume whose directory podman does not give answers `internal`.
A working directory in a part is checked from the part's directory down.
A task of a realm that holds the volume whole makes the directory, and a `Spawn` in the realm below then passes.
The realm that owns a volume has no new way to make a directory in it.

`volume show` prints the part that each realm holds, or `-` for the whole, and a realm that holds two parts of a volume has two rows.
`volume remove` refuses while a realm holds a part.
podman does not know that a task uses the volume of a part, because the script gives it a descriptor and no volume.
An operator who removes a volume with `podman volume rm` removes it under a running task.

## A volume that the operator declares

The operator declares a volume as a named volume of podman, in a unit of systemd: a Quadlet `.volume` file in `~/.config/containers/systemd/`, as a service of the host is a `.container` file.
sealab offers only a volume whose label `sealab.volume` gives it a name, and offers it under that name, which follows the rule of a service's name (see `docs/reference/services.md`, "The host's services").
The operator writes the file by hand; `units/sealab-vol-main-src.volume` and `units/sealab-vol-main-gocache.volume` are examples:

```
[Volume]
VolumeName=sealab-vol-main-src
Label=sealab.volume=main.src
User=1000
Group=1000
```

```
cp units/sealab-vol-main-src.volume ~/.config/containers/systemd/
systemctl --user daemon-reload
systemctl --user start sealab-vol-main-src-volume.service
bin/sealab volume list
```

The start makes the volume `sealab-vol-main-src`.
`User=` and `Group=` make uid 1000 and gid 1000 of podman's user namespace the owner of its directory: the user of `localhost/sealab-base:dev` and of `localhost/sealab-work:dev`, so that a task of either writes there; for another image the operator sets the ids of its user.
The examples have no `[Install]`, so no login makes a volume again: a volume that the operator removed stays gone until the operator starts its unit.
A removal of a realm leaves the operator's volumes.
`sealab volume new main.src` makes a volume of the same name and the same label with no unit, and gives it no owner: the first task that mounts it owns it (see "A volume of the root").

The Runner keeps no list of volumes: it asks podman at each call, with `podman volume ls`, which it runs in a transient unit of systemd, because its own container holds no podman.
It asks once for the label `sealab.volume` and once for the label `sealab.realm`, so that the answer holds only the volumes of sealab, whatever other volumes the host holds.
A name that two volumes give is neither's.
The Linker asks the Runner, with `sealab.runner.Read/Volumes`, at a `New` that gives a volume of the host, and for the host's `GET /`, whose member `volumes` lists each source that the host offers.
`sealab service list --json` on the host prints that member as it came.
`sealab volume list` on the host prints them as a table, with `-` under `OWNER`:

```
VOLUME        OWNER  REALMS
main.gocache  -      -
main.src      -      dev
```

## A volume that a realm owns

A realm that holds `sealab.volume` and `sealab.realm` owns volumes that its tasks make.
A task of the realm makes one with `sealab volume new NAME`: the realm that the task is in owns it, and no task of that realm has it.
The maker of a realm that it made makes one for that realm with `sealab volume new NAME --realm REALM`.
The realm lends it to a realm that it makes, as the source of `realm new --volume SOURCE:NAME`: each task of the realm below then has it at `/vol/NAME`, read-write or read-only with `:ro`.
A realm below of that realm gets it by the name that its source has it under, as for any volume of a source.

A volume has one owner, the root or a realm, and ownership means life and nothing else.
No source of `realm new` makes a volume: an act makes it, so someone answers for each volume from its start to its end.
A realm lends down only, so each holder of a volume is below its owner: lives nest, nothing dangles and nothing is counted.
No volume changes its owner: data that must outlast a realm is written to a volume that a realm above lends, or is copied there before the realm ends.
No task of the owner holds an owned volume, so the realm's maker decides what the tasks of a realm hold, and no act of the realm changes it.
So a task of a realm below loads an owned volume: one such realm can hold it for writing, to load it, while the realms that work hold it read-only.
`sealab.volume` is bound only with `sealab.realm`, because without it a realm could lend nothing.

```
sealab volume new main.src
sealab realm new build --bind sealab.task --volume main.src:src:ro
sealab volume new notes --realm build
sealab volume list
sealab realm remove build
sealab volume remove main.src
```

The name of a volume that a realm owns, the `NAME` of `sealab volume new NAME`, is a service name of at most 48 bytes that does not start with `sealab` in any case.
A realm owns at most 64 volumes, and the realms of the host own at most 512 in all, a bound that follows from the Runner's read of podman's list and that no operator changes.
A realm that holds a volume under a name cannot own one of that name.
A volume goes with its owner: a removal of the realm removes the volumes that it owns, and a restart and a reboot keep them.
Before the Runner removes a volume, it removes each stopped container of its own names, `sealab-task-ID`, that names the volume, such as the container of a task that failed: podman refuses to remove a volume that any container names.
A running container, and a container of another name, stay, and the removal of the volume then fails.
The record of the realm holds the names that it owns, sorted, and `realm show NAME` prints them as `owns`, and `realm show` in a task prints the ones of its own realm as `owns`.

The Runner makes the volume as a volume of podman named `sealab-rvol-ID-NAME`, with `ID` the owner's id and each `.` of the name written as `-`.
An id holds lower-case letters and digits alone, and a name holds no `-`, so no two volumes of one host have one podman name.
Its one label is `sealab.realm`, whose value is the owner's path of ids, such as `/ID1/ID2`, and it has no label `sealab.volume`: the host does not offer it, and `sealab.runner.Read/Volumes` never gives it.
The Linker writes the record with the name first, and then asks the Runner to make the volume.
It takes no name out of a record after an error: a `New` of a name whose volume the Runner lacks makes it, and a `New` of a volume that the Runner holds answers `already_exists`.
A start of a task in a realm that holds a name whose volume is missing answers `unavailable` until a `New` of the name makes the volume.
A `volume remove` clears a name that no realm holds, also when its volume is missing.
`volume remove` of a volume that a realm owns writes the record without the name first, in the step that checks the holders, and then asks the Runner, which counts a volume that is gone as removed.
So no realm takes a volume that podman is removing.
A Runner that fails leaves the volume in podman with no name in the record.
The removal of the owner removes it, and so does a `volume new` of the name, which gets `already_exists` from the Runner, and a `volume remove` after it.
It refuses with `invalid_argument` while a realm directly below the owner holds the volume, and the message names the realms.

`volume new`, `volume list`, `volume show` and `volume remove` act on the caller's realm, and on a realm below it with `--realm NAME`.
`volume list` gives the volumes of the realm that it acts on, sorted by name, and then those of each realm below it that the caller made, sorted by the realm's name.
On the host without `--realm`, it gives the volumes that the host offers first, and then those of every realm.
With `--realm`, and in a task, it gives no volume that the host offers.
Each volume has its owner, named from the caller's realm down: the caller's own realm and the host own with no name.

## A volume that is gone

podman makes an empty volume, in silence, when a run names a volume that it does not hold.
So the Runner asks podman for each volume of a task before the start, and a `Spawn` in a realm whose volume is gone answers `unavailable`, with a message that names the volume's path, `/vol/NAME`, and starts no task.
"A volume of a directory of the host" says the same of a directory that is gone.
The check and the run are two steps, and podman makes again, empty, a volume that the operator removes between them: this is a known limit.

## What a volume shares

The files of a volume that podman made belong to sub-uids of the host user, and those of a directory of the host to whom the host says.
The operator reaches them by a task whose input or output is the caller's stream, as in the example of the first paragraphs, and a task reads and writes them as its own user.
A task can leave in a volume anything that a file can be, a unix socket among them, and every realm that has the volume reaches it.
So two realms that share a volume can pass each other what they hold: give one volume to two realms only when each may hold the names of the other.

`demo/ectoslavia.sh` shows three uses in the realm `ecto` and in `ecto/low`, a realm below it that a task of `ecto` makes with each of the three volumes read-only.
A clone of sealab's repository is in the volume `src`: one task commits in it, and the next task reads the commit.
Go's build cache is in the volume `gocache`: `ecto` writes it and finds it by its `GOCACHE=/vol/gocache`, and a task of `ecto/low`, which names it with `--env`, builds with it read-only.
A note is in a volume that the realm holds, `memory`, which the host made with `sealab volume new`: it outlives a simulated reboot, and a task of `ecto/low` reads it and fails to write it.
The demo also removes a volume and shows the `unavailable` of a `Spawn` (see `docs/reference/tasks.md`, "A reboot" for the rest of it).
