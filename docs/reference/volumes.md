# Volumes

A volume is a directory on the host's disk that a realm has under a name, available to each task of the realm at `/vol/NAME`.
A realm that owns a volume does not have it under a name, so tasks in that realm do not receive it (see "A volume that a realm owns").
A volume is not a service, so a volume name and a service name can be identical.
You create, lend, and remove a volume as separate steps:

- `sealab volume new NAME` creates a volume.
  Without `--realm`, running this command on the host makes the host offer the volume, and running it in a realm makes that realm own it.
  With `--realm REALM`, the realm `REALM` (which the caller made) owns the volume (see "A volume that a realm owns").
  On the host, `--dir DIR` creates the volume from the host directory `DIR` (see "A volume of a directory of the host").
- `sealab realm new --volume SOURCE:NAME[:ro]` lends a volume to a realm.
- A task in that realm accesses the volume at `/vol/NAME`.
  You move data into and out of a volume by running a task whose input or output is the caller's stream.
  `sealab task run -i --realm dev base -- sh -c 'cat > /vol/src/data' < data` writes the caller's standard input to the volume, and `sealab task run --realm dev base -- cat /vol/src/data > data` writes the file in the volume to the caller's standard output.
- `sealab volume remove NAME` removes a volume, and removing its owner removes it as well.

`bin/sealab` is the binary built in `docs/reference/install.md`, "Install".
The volumes `main.src` and `main.gocache` in the examples are offered by the host.
Create each volume on the host before running the first example, either with `sealab volume new NAME` or with its unit ("A volume that the operator declares").
`realm bind` takes the same options as `realm new`; `docs/reference/realms.md`, "A change of a realm", explains when `realm bind` is refused.

A maker lends volumes by passing `--volume SOURCE[/PATH]:NAME[:ro]` to `realm new`, which calls `/sys/realm/New` with the `volumes` member.
Adding `/PATH` lends a part of the volume (see "A part of a volume"), and `:rw` (the default) can replace `:ro`:

```
bin/sealab realm new dev --bind /s/messages=/main.anthropic --bind /sys/realm \
    --image base \
    --volume main.src:src \
    --volume main.gocache:gocache:ro
```

Each task in the realm receives every volume at `/vol/NAME` with the existing file owners and modes, either read-write or (with `:ro`) read-only.
A file that podman put into a volume belongs to another user, and the image's user cannot replace it.
`SOURCE` takes one of three forms:

- For a realm that the host creates: the name of a volume that the host offers.
- For a realm below another realm: the name under which the realm's source has a volume.
  A task in `dev` runs `realm new build --volume src:src:ro`, and from the host you run `realm new dev/build --volume src:src:ro`.
  A realm below never gets more access than the realm above: a volume that is read-only above stays read-only.
  A source that the realm above does not have, such as `/vol/src`, is not a volume, and `New` returns `not_found`.
- For a realm below another realm: the name of a volume that the realm's source owns and lends (see "A volume that a realm owns").

A task that creates a realm gives it either a volume that the task's realm has (the second form above) or a volume that the task's realm owns (the third form above), using the volume's name.

`NAME` uses the format of a single part of a realm's name: a lowercase letter followed by lowercase letters, digits, or `-`, at most 63 bytes long.
The name that `volume new` takes uses a different format (see "A volume of the root"): `my-data` is valid as a realm's `NAME` and refused by `volume new`, while `main.src` is the reverse.
Each volume in a realm must have a unique name.
A realm can have at most 16 volumes; a `New` call that specifies more is refused before any other volume check runs.
`realm bind --volume` sets a volume by `NAME`, replacing an existing volume with that name or adding a new one.
Without `--exact`, `realm bind` does not remove any existing volumes.
Specifying a volume under a name that the realm owns is refused with `already_exists`.
A tool that looks for its files at a fixed path does not find a volume there.
Set an environment variable in the realm to point the tool to `/vol/NAME`, such as `--env GOCACHE=/vol/gocache` for Go's build cache (see `docs/reference/realms.md`, "A realm's environment").
The Runner mounts each whole volume with podman's `nocopy` option.
Without `nocopy`, podman copies any files from the image at `/vol/NAME` into an empty volume on its first mount, even when mounted read-only, so a task with read-only access would fill the volume for the next task.
A part is a bind mount of a directory opened at startup, which does not copy files from the image and does not take `nocopy` (see "A part of a volume").
A path declared with `VOLUME` in a task's image does not receive a volume: the task reads the image's directory at that path read-only, like the rest of its root filesystem.
The Runner runs each task with `--image-volume=ignore`, because podman's default creates a disk volume at that path that no realm granted and no memory limit restricts.

A task discovers its realm's volumes from the `volumes` member of `/sys/service/List`, separate from services, with each entry listing its name, `/vol/NAME` path, and mode.
`sealab realm show` prints volumes in their own table with the columns `VOLUME`, `PATH`, and `MODE`, plus a `SOURCE` column (the source as its maker gave it) for a realm that you made.
The realm's record stores each volume as its maker gave it, and a restart or a reboot resolves the sources again (see `docs/reference/tasks.md`, "A reboot").
A record that stores a volume by path, from the format used before volumes had names, has no name: on startup, that realm and any realms below it are held, and the journal explains why.

## An image makes nothing on the host

podman creates any missing directory or file at a mount target, as well as a missing `WORKDIR`, even inside a read-only volume or the realm directory (which the task sees at `/run/sealab`).
podman follows symbolic links in the image to reach those targets.
Therefore, no component of the following paths can be a symbolic link in the image, regardless of where the link points:

- the task's mounts: `/run/sealab`, `/run/sealab/serve`, each `/vol/NAME`, `/run/sealab-bin` (when the Runner runs with `--sealab-image`), and `/run/sealab-certs/ca-certificates.crt` (in a task that has the host's certificates);
- podman's mounts: `/dev`, `/dev/shm`, `/dev/pts`, `/dev/mqueue`, `/proc`, `/sys`, `/tmp`, `/var/tmp`, `/run`, `/run/secrets`, `/run/.containerenv`, `/etc/hosts`, `/etc/hostname`, and `/etc/resolv.conf`;
- the working directory: the `--workdir` of the task or its realm, or otherwise the image's `WORKDIR`.

Starting a task from an image with a symbolic link on any of these paths returns `invalid_argument`, with a message naming the link and its target.
To fix the image, build it with a directory or nothing in place of the symbolic link.
If the symbolic link is on the working directory path, you can pass the link's target path instead.

An image's `WORKDIR` under `/run/sealab` or under a read-only volume must also already exist as a directory there.
For a `WORKDIR` in a volume, create the directory there first or pass `--workdir` to the task.
For a `WORKDIR` under `/run/sealab`, pass `--workdir` to the task, because a user cannot create a directory there.
A task without `--workdir` uses the image's `WORKDIR` only if it is an absolute, clean path of at most 1024 bytes containing no control characters; otherwise, starting the task returns `invalid_argument`.

A task receives only the mounts listed above because every task runs with `--systemd=false` and `--passwd=false`.
podman's systemd mode, which programs such as `/sbin/init` enable, adds extra mounts.
An image with no layers contains no files, and starting a task from it returns `invalid_argument`.

Checking the image and starting the task are two separate steps.
Without the Runner's `--sealab-image` flag, both steps look up the image by name, so an image assigned that name between the two steps is not checked.
With the flag, both steps refer to the image by the ID that the Runner read, so the image that runs is the one that was checked.
The check does not inspect device mounts, and it does not check an image's `WORKDIR` if it traverses a symbolic link inside a volume that the task can write to.
Because the check mounts the image while running, starting a task with a check takes longer.
With `--sealab-image`, the Runner caches the link check result for an image ID, mount set, and working directory until the Runner restarts.
When the cache reaches 1024 entries, the Runner clears all of them before storing another.
Each of the Runner's two queries to podman times out after one minute, or ends if the caller disconnects, causing the task start to fail.
A signal that interrupts the check unmounts the image, but a signal that interrupts the mount itself, or a `SIGKILL`, can leave the image mounted.

## A volume of the root

On the host, you manage volumes offered by the host using four commands that call `/sys/volume`.
A realm has `/sys/volume` only if its maker bound it alongside `/sys/realm`, and a task in a realm without `/sys/volume` receives `not_found` (for volumes owned by a realm, see "A volume that a realm owns").

```
bin/sealab volume new main.scratch
bin/sealab volume list
bin/sealab volume show main.scratch
bin/sealab volume remove main.scratch
```

`volume new` creates a podman volume with the `sealab.volume` label set to the volume's name.
Its podman name is `sealab-vol-` followed by the volume name with every `.` replaced by `-`: `main.src` becomes `sealab-vol-main-src`, matching the name in `units/sealab-vol-main-src.volume`.
The name must be a service name of at most 48 bytes that does not start with `sealab` in any case.
A service name consists of one or more parts joined by `.`, where each part starts with an ASCII letter followed by ASCII letters, digits, or `_`.
`new` returns `already_exists` if the host already offers a volume with that name.
`volume list` shows each volume with its owner and the realms directly below the host that have it.
`volume show` lists each realm directly below the host that has the volume, along with that realm's volume name, mode, and part.
Both commands mark a held realm with `(held)` and omit any realm whose record fails to parse or is marked for removal.
A held realm is a realm that a restart or a check placed in the held state: the Linker does not serve it, and only the operator can retire it (see `docs/reference/tasks.md`, "A reboot").
`volume remove` fails with `invalid_argument` while any realm directly below the host has the volume (including a held realm, except one whose record fails to parse or is marked for removal).
The error message names those realms: remove them first.
A realm that has a part of a volume counts as having the volume.
`volume remove` also removes a volume created by an operator's unit or by a person: pass the value of its `sealab.volume` label, such as `main.src`.
A new volume belongs to the user of the first task that mounts it.
This does not apply to a volume of a host directory.

## A volume of a directory of the host

A server can read its key, state, or models from a host directory.
The operator offers that directory as a volume, and a realm takes it like any other host volume, whole or as a part, read-write or read-only:

```
bin/sealab volume new main.keys --dir /srv/keys
bin/sealab realm new signer --bind /sys/task --image base --volume main.keys:keys:ro
```

`--dir` sets the `directory` member of `/sys/volume/New`, and only the host can pass it.
With `--realm REALM`, the realm `REALM` owns the volume and lends it to a realm below like any other volume it owns:

```
bin/sealab volume new keys --realm svc/bsky --dir /srv/keys
bin/sealab realm new svc/bsky/read --bind /sys/task --image base --volume keys:keys:ro
```

A task calling `/sys/volume/New` with `directory` receives `invalid_argument`, because a task that could choose a host directory could read and write every file belonging to the host user.
The Linker refuses the call, and the Runner refuses it again outside the root's scope.

`DIR` must be an absolute path of at most 1024 bytes in canonical form, and it cannot be `/`.
Each path component must consist of one or more ASCII letters, digits, `.`, `_`, or `-`, and cannot be `.` or `..`.
Each component must be an existing directory and not a symbolic link, because podman follows symbolic links on every mount.
If `DIR` fails any of these checks, the error explains what is wrong with the path.

The volume is a podman volume, named and labeled like any other host or realm-owned volume, and created with `--opt=type=none --opt=o=bind --opt=device=DIR --uid=0 --gid=0`.
Without `--uid=0` and `--gid=0`, podman changes the owner of an empty `DIR` to the user of the first task that mounts it, even when mounted read-only; with those flags, podman does not change ownership.
podman's own `Mountpoint` directory for the volume is empty while no container mounts the volume, so the Runner reads `DIR` from the `Options` member of podman's volume list when resolving a part or a working directory.

On the host, `volume list` and `volume show` print `DIR`.
`volume remove` removes only the volume and leaves `DIR` and its files untouched; removing the realm that owns the volume behaves the same way.
If the Runner refuses `DIR` for a realm, the realm's record keeps the name without a volume: running `volume new` again with a valid `DIR` creates the volume, and `volume remove` clears the name.

The files keep their host ownership, and a task gets only the permissions its user has:

- A task running as root maps to the host user: it can read a mode 0600 key owned by the host user, and it can write there when the volume is read-write.
- A task running as another user does not map to the host user.
  It cannot read that key, and it cannot read anything inside a mode 0700 directory ("Permission denied").
  A task running as a non-root user needs either an image that runs as root or files whose mode or owner grants its user read access.

Every task in a realm can read all of the realm's volumes, so put a secret in a realm that contains only the daemon that uses it (see "A secret for a daemon").

Before starting a task, the Runner queries podman once, in podman's user namespace, for the type of each path component of every host-directory volume the task mounts.
If a directory is missing or a symbolic link appears on its path, `Spawn` returns `unavailable`, names `/vol/NAME`, and does not start the task.
Checking and running the task are two separate steps, which is a known limitation:

- If `DIR` disappears between the check and the start, the task fails at startup with status 126.
  podman's error, which names `DIR`, appears in the task's log.
- If a symbolic link replaces a path component between the check and the start, podman follows the link for a whole volume.
  A part is safe because the start script refuses the link.
  Do not offer a directory that lies below a directory a task can write to.

No sealab response, error, or log line reveals `DIR` to a task.
The kernel can expose it: inside a task, `/proc/self/mountinfo` lists the path of each mount within the host filesystem that contains it.
For a host-directory volume, that path is `DIR` (without the filesystem's mount point if that mount point is not `/`), just as it is podman's volume directory for any other volume.

Two volumes can point to the same directory, or to a directory and one below it, and sealab allows this.
Each volume has its own realms and modes: `:ro` on one volume does not prevent writes through the other, and removing one leaves the other intact.

A volume created by a unit with podman options `type=none`, `o=bind`, and `device=DIR` is also a host-directory volume and undergoes the same check before each start.

## A part of a volume

A maker lends a single directory inside a volume, rather than the whole volume, with `--volume SOURCE/PATH:NAME[:ro]`.
`SOURCE` is any of the three source forms above, and `PATH` is the part: a path below the volume.
Each task in the realm receives only the `PATH` directory at `/vol/NAME`, with no access to any other file in the volume.
As a result, a realm above that has the whole volume can read what the realm below wrote in place, without copying.
A part has no owner and no lifecycle of its own; the volume has both.
Whoever has write access to the directory above decides what a path resolves to inside that directory: a running task keeps the directory it started with, and the next task gets whatever the path resolves to when it starts.
Therefore, grant write access to the whole volume only to a realm that is allowed to reach every part.
Two realms can have overlapping parts, and one realm can have a part alongside the whole volume.
"What a volume shares" applies to a part just as it applies to a whole volume.
During startup, sealab opens the part's directory and mounts the opened directory, so swapping a directory for a symbolic link after the open has no effect.
podman's own `subpath` option is not suitable: it resolves the path inside the volume on its own and does not protect one holder of a volume from another.
A hook that checks the mount afterward requires a program and a file on the host, and a host missing them would silently start tasks without checking.
A bind mount does not copy image files into a part: a task whose part is an empty directory sees an empty directory even when its image contains files at that path, and nothing is added to the volume.
A task can have at most 7 parts.
Whole volumes do not count toward that limit.

The Linker splits a source at its first `/`.
A source with nothing before the first `/`, such as `/vol/work`, is not a volume, and `New` returns `not_found`.
`docs/realm-contract.md`, "A realm's volumes", describes the syntax of `PATH`, the limit of 7 parts, and how a realm lends a part.

Nothing creates the directory for a part automatically.
`New` does not inspect the volume, so creating a realm succeeds even if its part does not exist yet.
Before starting a task, the Runner queries podman, in podman's user namespace, for the type of the volume's directory and each component of `PATH` below it, just as it does for a working directory.
If a part is missing, names a file, or has a symbolic link on its path, the call returns `invalid_argument` and no task starts.
A symbolic link names nothing: even if a holder of the directory above replaces a path component with a symbolic link after that check, the start script refuses the part.
In that case, the task fails at startup with status 3 and a single log line naming `/vol/NAME`, and podman does not create a container.
The message names `/vol/NAME` and does not reveal the part, the host directory, or podman's volume name.
If podman does not return the volume's directory, starting the task returns `internal`.
A working directory inside a part is checked starting from the part's directory downward.
A task in a realm that has the whole volume can create the directory, after which `Spawn` in the realm below succeeds.
Owning a volume does not give a realm any new way to create a directory inside it.

`volume show` prints the part each realm has, or `-` for the whole volume, with two rows if a realm has two parts of the same volume.
`volume remove` refuses to remove a volume while any realm has a part of it.
podman does not know that a task uses a part's volume, because the start script passes podman a file descriptor rather than a volume.
An operator who removes a volume with `podman volume rm` removes it out from under a running task.

## A volume that the operator declares

The operator declares a volume as a named podman volume in a systemd unit: a Quadlet `.volume` file in `~/.config/containers/systemd/`.
sealab offers only volumes that have a `sealab.volume` label naming them, using that label value as the volume name (which must follow the naming rules in "A volume of the root").
The operator writes the unit file by hand; `units/sealab-vol-main-src.volume` and `units/sealab-vol-main-gocache.volume` are examples:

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

Starting the unit creates the volume `sealab-vol-main-src`.
`User=` and `Group=` set the directory's owner to UID 1000 and GID 1000 in podman's user namespace, which matches the user in `localhost/sealab-base:dev` and `localhost/sealab-work:dev` so tasks in either image can write there.
For another image, the operator sets the IDs of its user.
The example units omit `[Install]`, so logging in does not recreate a volume: a volume that the operator removed stays gone until the operator starts its unit again.
Removing a realm does not remove the operator's volumes.
`sealab volume new main.src` creates a volume with the same name and label without a unit and without setting an owner: the first task that mounts it owns it (see "A volume of the root").

sealab does not offer a volume if another volume has the same name.
`sealab service list --json` on the host prints that member as it came.
`sealab volume list` on the host prints the host's volumes as a table, with `-` under `OWNER`:

```
VOLUME        OWNER  REALMS
main.gocache  -      -
main.src      -      dev
```

## A volume that a realm owns

A realm that has `/sys/volume` and `/sys/realm` owns the volumes its tasks create.
A realm does not need either service to own a volume that its maker creates for it with `--realm`.
A task creates a volume with `sealab volume new NAME`: the task's realm owns that volume, and tasks in that realm do not receive it.
A realm's maker can create a volume for a realm it made with `sealab volume new NAME --realm REALM`.
The owning realm lends the volume to a realm it creates by passing it as the source of `realm new --volume SOURCE:NAME`, so each task in the realm below receives the volume at `/vol/NAME` (read-write by default, or read-only with `:ro`).
A realm below that realm receives the volume by the name its source uses for it, like any other volume from a source.

A volume has one owner (the root or a realm), and ownership determines only its lifetime.
`realm new` never creates a volume from a source: creating a volume is always an explicit action, so someone is responsible for every volume from creation to removal.
A volume never changes owner: write data that must outlast a realm to a volume lent by a realm above, or copy it there before the realm ends.
Tasks in the owning realm never receive an owned volume, so the realm's maker controls what the realm's tasks have, and the realm itself cannot change that.
Instead, a task in a realm below loads an owned volume: one realm below can have the volume read-write to load it, while the realms that do the work have it read-only.
You can bind `/sys/volume` only together with `/sys/realm`, because without `/sys/realm` a realm could not lend anything.

```
bin/sealab volume new main.scratch
bin/sealab realm new build --bind /sys/task --image base --volume main.scratch:src:ro
bin/sealab volume new notes --realm build
bin/sealab volume list
bin/sealab realm remove build
bin/sealab volume remove main.scratch
```

The name of a realm-owned volume (the `NAME` in `sealab volume new NAME`) must be a service name of at most 48 bytes that does not start with `sealab` in any case.
A realm can own at most 64 volumes, and all realms on the host can own at most 512 volumes in total.
These limits are fixed in sealab, and the operator cannot change them.
A realm that already has a volume under a name cannot own a volume with the same name.
A volume's lifetime matches its owner's: removing a realm removes the volumes it owns, while a restart or reboot keeps them.
Before removing a volume, the Runner removes any stopped container matching its own naming pattern (`sealab-task-ID`) that references the volume, such as the container of a failed task.
podman otherwise refuses to remove a volume referenced by any container.
Running containers and containers with other names remain untouched, which causes volume removal to fail.
The realm's record stores the volume names it owns in sorted order.
`realm show NAME` prints them under `owns`, and `realm show` inside a task prints the volumes owned by the task's own realm under `owns`.

The Runner creates the volume as a podman volume named `sealab-rvol-ID-NAME`, where `ID` is the owner's ID and each `.` in the name is replaced by `-`.
Its only label is `sealab.realm`, set to the owner's path of IDs (such as `/ID1/ID2`), and it has no `sealab.volume` label: the host does not offer it, and `sealab.runner.Read/Volumes` never returns it.
If the Runner fails during `volume new`, the realm keeps the name without a volume, and tasks in a realm that has the volume do not start.
Run `volume new` again, or clear the name with `volume remove`.
If the Runner fails during `volume remove`, podman keeps the volume until the owner is removed.
To remove the volume before then, run `volume new` with the same name (which returns `already_exists` and records the name), and then run `volume remove`.
`volume remove` fails with `invalid_argument` while any realm directly below the owner has the volume, and the error message names those realms.
A held realm counts as well, except one whose record fails to parse or is marked for removal (see `docs/reference/tasks.md`, "A reboot").

`volume new`, `volume list`, `volume show`, and `volume remove` act on the caller's realm by default, or on a realm below it when you pass `--realm NAME`.
`volume list` lists the volumes of the target realm sorted by name, followed by the volumes of each realm below it that the caller made, sorted by realm name.
On the host without `--realm`, `volume list` lists the volumes offered by the host first, followed by those of every realm.
With `--realm`, or when run inside a task, `volume list` does not include volumes offered by the host.
Each volume shows its owner relative to the caller's realm, with no owner name for the caller's own realm or the host.

## A secret that the host stores

The host can keep a store of secrets, which is encrypted on its disk.
A task or a daemon that the host starts has a secret as a file in memory, and no volume holds it.
Use this store for a secret that no program writes, such as a key of SSH or an API key.

```
bin/sealab secret set sealab/git/main <DEPLOY_KEY
bin/sealab secret list
bin/sealab daemon new server --realm sealab/git --secret key=sealab/git/main base -- my-server
bin/sealab secret recovery
```

The daemon reads the key at `/secrets/key`.
`--secret key=sealab/git` gives it the directory `sealab/git` at `/secrets/key` instead.
`docs/realm-contract.md`, "A secret on a task", gives the names, the limits and the lock.

- **No command gives a value.**
  `sealab secret set` reads it from standard input, and `sealab secret list` gives names alone.
  At a terminal, `sealab secret set` reads one line of at most 4094 bytes: give a longer value on standard input from a file.
- **The key of the store is sealed by the TPM and the host.**
  The first `sealab secret set` makes it with `systemd-creds --user`.
  A step before each start of the Linker decrypts it into the runtime directory, and takes about a second.
  When the step fails, the Linker starts, and only a start that names a secret fails.
- **Make a recovery key, and keep it away from the host.**
  `sealab secret recovery` shows it once, and only at a terminal.
  On another host with a copy of the store, or after the TPM is cleared, run `sealab secret recover` and give it the key.
  Without a recovery key, a store that the host cannot unlock stays closed.
  To start a new one, stop the Linker, move the directory of the store away, start the Linker, and set each secret again.
- **A store with no file `check` is damaged**, and no key opens it.
  `sealab secret set` then changes nothing.
  Restore the file from a backup, or start a new store.
- **Close the gap before the real value.**
  The lock does not undo what a task made before the secret came: a daemon, a task, a realm below, a variable, an image word, or a volume that another realm has.
  So give a daemon its secret in this order:
  1. Set a stand-in value, which is not the real one, and make the daemon with `--secret`. This locks the realm.
  2. Look at the realm (`sealab realm show NAME`), its daemons (`sealab daemon list`), its tasks (`sealab task list`), and who else has its volumes.
     `sealab volume show VOLUME --realm OWNER` gives the realms directly below the owner alone, and for a volume that the host offers it takes no `--realm`.
     A realm can lend a volume on, so look also at each realm below those with `sealab realm show`.
  3. Set the real value with `sealab secret set`, and restart the daemon with `sealab daemon stop` and `sealab daemon start`.

  A volume that another realm holds read-write still needs the operator's eye: what that realm writes there reaches the daemon.
- **The store is in the state directory**, `${XDG_STATE_HOME:-$HOME/.local/state}/sealab/state/secrets`.

The store has these limits:

- Encryption protects a backup of the store, and a disk without the host.
  It does not protect from a person who takes the whole host, or from a program of the host user.
- The host needs a TPM.
- A task cannot name a secret, and no task can write one.

## A secret for a daemon

Use this section for a secret that a program writes, such as a login that a program renews.
For every other secret, use the store of the host ("A secret that the host stores").

A secret in a volume reaches a daemon as a file.
The realm directly above the daemon owns the volume, and the daemon runs alone in a realm that has only its part of it.
The volume is named `secrets` by convention.
In this example, the daemon `api` uses a token, and the daemon `renew` keeps the token fresh with a login that `api` never sees.
The realm `svc` exists already and has the image word `mail`:

```
install -d -m 0700 ~/mail-secrets ~/mail-secrets/token ~/mail-secrets/login
# put each secret in its directory as the file key, of mode 0600
bin/sealab realm new svc/mail --image mail
bin/sealab volume new secrets --realm svc/mail --dir ~/mail-secrets
bin/sealab realm new svc/mail/api --image mail --volume secrets/token:token:ro
bin/sealab realm new svc/mail/renew --image mail --volume secrets/token:token --volume secrets/login:login
```

These commands create the realms; start the daemon in each one with `sealab daemon new` (`docs/reference/tasks.md`, "A daemon").
`api` reads `/vol/token/key` and has no other part of the volume.
`renew` reads and writes both `/vol/token/key` and `/vol/login/key`.
A task in `svc/mail` has neither file, because tasks do not receive a volume that their realm owns.
Only the host can pass `--dir`, so the operator creates the volume.

Follow these rules:

- **Run nothing else in the daemon's realm.**
  Every task in a realm can read all of the realm's volumes.
- **Run the daemon as root in its image.**
  Only a task that runs as root can read a file of mode 0600 that belongs to the host user; a task that runs as another user gets "Permission denied".
- **Do not run a task that has `/sys/realm` in the owner or in any realm above it.**
  Such a task can create another realm below the owner and lend it the volume.
  If the task also has `/sys/task`, it can run a task there that reads the secret.
  Keep secrets in a tree where no agent runs, such as `svc`.
- **Replace the file, not the directory.**
  Write a new file in the same directory and rename it over the old one.
  A running task reads the new value the next time it opens the file, but a program that reads its secret only at startup needs a restart.
  A task keeps the directory that it started with, so a running task does not see a directory that replaces it.
- **Give a program that renews a secret its own parts, not the whole volume.**
  Whoever can write to the directory above a part decides what the part resolves to at the next start.

A realm directly below the root has no realm above it to own the volume.
There, the host offers the volume, as in `docs/reference/services.md`, "A service from start to end".
Below another realm, prefer an owned volume: the realms above the owner do not have it, and removing the owner removes it.

This arrangement has limits:

- You cannot change which volumes a realm has while a task runs in the realm or below it.
- Read-write access includes read access.
- `api` and `renew` share the token's directory, so "What a volume shares" applies to them.
- sealab does not record when a task reads the file.
- The secret is a plain file on the host's disk, and every program that runs as the host user can read it.
- Removing the owner removes the volume but leaves the directory and the secret on the host.

## A volume that is gone

podman silently creates an empty volume when a container run references a volume that does not exist.
To prevent this, the Runner checks with podman for each of a task's volumes before starting the task.
If a volume is missing, `Spawn` returns `unavailable` with a message naming `/vol/NAME` and does not start the task.
"A volume of a directory of the host" describes the same behavior for a missing host directory.
Checking and running are two separate steps, so if the operator removes a volume between them, podman recreates it empty; this is a known limitation.

## What a volume shares

Files in a podman-created volume belong to sub-UIDs of the host user, while files in a host-directory volume keep their host ownership.
The operator accesses those files by running a task whose input or output is the caller's stream (as in the opening example), and each task reads and writes them as its own user.
A task can leave any kind of file in a volume, including a Unix socket, and every realm with that volume can reach it.
Because of this, two realms that share a volume can pass each other what they have: give the same volume to two realms only when each is allowed to have the other's names.
