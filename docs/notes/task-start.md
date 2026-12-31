# Where the time of a task's start goes

Three proposals of this note are built: the Runner makes its independent asks at the same time, it asks a service of `podman` for the volumes and the image, and a task that ends by itself has one `podman rm`.
Each figure in this note is of the Runner before them.
No figure of the Runner with them exists: a task's start runs the Runner that the host has installed, so only the host can measure it.
"What only the host can measure" gives the commands.

A task that runs `true` takes about 480 ms from the start of `sealab task run` to its exit.
Two steps are the bulk: the Runner's checks before the unit (215 ms), and the wait for the end of the unit after the task's status (134 ms).
Together they are 350 ms.
The checks run `podman` several times, one after another.
By the differences between realms, each `podman` process costs about 45 to 50 ms.

## The steps

The figures are of a task in a realm with one volume, as the start row of `bench/` has one.
Each is the median of 6 rounds, and each round gives the median of 4 starts.

| Step | From, to | ms | Share |
|---|---|---|---|
| ask | the caller starts, to the Linker's realm directory: the connect, the ask and the Linker's checks | 5.8 | 1% |
| checks | to the socket of the task: the Linker's record and hand-over, the Runner's checks and the slice | 214.8 | 44% |
| create | to `/run/.containerenv`: the start of the unit by systemd, and `podman run` up to the container | 89.1 | 18% |
| run | to the program: the runtime, `sealab-tether` and the proxy | 42.6 | 9% |
| program | the program of the benchmark, `date` and `stat` | 1.8 | 0% |
| status | to the status of the task at the caller, after its output | 1.1 | 0% |
| settle | to the answer of `Wait`: the end of the unit, and the Linker's end of the task | 133.8 | 27% |
| total | | 488.5 | 100% |

The start and the end of the `sealab` program add about 3 ms, as `sealab version` measures them.
`sealab task run` of `true` takes 489 ms in the same realm, so the steps account for the whole time.
`sealab task run` removes nothing.
A `Remove` of the ended task takes 5 ms.

`create` and `run` together take 132 ms, which is the figure of `bench/` for a plain `podman run`.
That run also removes its container, so the match does not show that the two steps are `podman`'s alone.

## What changes the time

Each row is a realm that differs from the others in one property, in ms.

| Realm | checks | create | run | settle | total |
|---|---|---|---|---|---|
| no volume | 118 | 86 | 42 | 130 | 388 |
| one volume | 215 | 89 | 43 | 134 | 489 |
| one volume and a part of a second | 258 | 109 | 42 | 129 | 547 |
| one volume, a working directory in it | 262 | 84 | 41 | 132 | 527 |
| a part of a volume | 258 | 104 | 43 | 129 | 541 |
| no volume, a tether | 125 | 85 | 99 | 135 | 454 |
| no volume, sandbox | 123 | 126 | 84 | 205 | 560 |

In the measured Runner, each question of the checks is a transient unit (`runner.go`, `start()`), and it asks one question at a time.
These are the asks, and what the rows give for them.

- **Volumes**: `podman volume ls` two times, one for each label (`volume.go`, `volumes()`).
  A first volume adds 97 ms.
- **A directory in a volume**: `podman unshare stat`, for a working directory or a part (`volume.go`, `areDirectories()`).
  Each adds 43 to 47 ms.
  The second volume of the two adds 43 ms.
  The realm of the benchmark holds `trace` as a part of a volume, so a realm below it has a part too, and `areDirectories()` asks for it.
  A part also adds 15 to 20 ms to `create`: the unit then runs `podman run` in a script below `podman unshare` (`volume.go`, `partsScript`).
- **A shell alone**: the look for `sealab-tether` at each start (`seat.go`, `checkSeat()`), the certificates of a task with a tether, and `runsc` of a task under sandbox.
  Each of the last two adds 5 to 7 ms of `checks`.
  The first is in each row, so it has no figure of its own, and it probably costs the same.
- **The image**: `podman image inspect` in `podman unshare` (`image.go`, `readImage()`), at each start.
  The check for links is kept after the first start of a shape (`checkLinks()`).
  No row removes the inspection, so it has no figure of its own.
  It is probably most of the 118 ms of a realm with no volume: it starts two `podman` processes, one in the other, and each costs about 45 to 50 ms in the other asks.
  This is an inference, and not a measure.

A tether adds 56 ms to `run`: `sealab-tether` starts the network before it calls the runtime.

Under sandbox, `settle` has one more command of `podman`: the release of the mounts (`sandbox.go`, `releaseCommand()`).

## What the caller waits for

The status reaches the caller 1 ms after the program ends.
`sealab task run` then asks `Wait` until the Linker holds the end (`task.go`, `settle()`).
The Linker learns the end from the Runner, which learns it when the unit is inactive.
Before the unit is inactive, systemd runs its `ExecStop` and its `ExecStopPost`.
In the measured Runner, each is `podman rm --force` (`systemd.go`, `serviceProps()`; `runner.go`, `podmanStopArgs()`).
`sealab-tether` runs no exit command of `podman`, so `ExecStop` is what removes the container.
`ExecStopPost` then finds no container, and still starts `podman`.

The code and the documentation of systemd say this.
The measure gives the 134 ms of `settle` as one figure, and does not split it.

## Proposals

Three are built, and each says so.
Each saving is an estimate from the figures above, and not a measure.

### Checks

1. **Ask at the same time.** Built (`runner.go`, `start()`; `volume.go`, `volumes()` and `volumeArgs()`).
   The two `volume ls`, the image inspection, the certificates, `sealab-tether` and `runsc` are asked together, and the directory asks together after the list.
   The check for links and the ask for the image's WORKDIR follow them.
   The checks of a realm with one volume go from 215 ms toward 118 ms at best, which is the figure of a realm with no volume: the start still waits for the image inspection.
   Cost: several `podman` processes at once for each start, which compete for processors and for `podman`'s locks.
2. **Ask before the start.** Keep the volume list and the image inspection, and refresh them on `podman`'s events.
   The two are asked at the same time, so keeping one of them saves only what it takes longer than the other asks.
   What keeping both saves is not known.
   Cost: the Runner keeps no list of volumes now, on purpose.
   A stale volume list lets `podman` make an empty volume in silence.
   A stale image answer runs the old image after a build or a pull.
3. **Ask a service of `podman`.** Built (`podman.go`, `StartPodman()` and `queryPodman()`).
   A long-lived `podman system service` answers without the start of a process.
   It takes the two lists of volumes, the list of the containers of a volume, and the inspection of an image.
   On the host, with the service running, the volumes of a label take about 1 ms in place of 44, and the config of an image of 99 layers takes about 13 to 23 ms in place of 84 to 98.
   Cost: one more daemon, and a socket that gives all of the account's `podman`.
4. **Ask the host for `sealab-tether` once.** Not built.
   The ask is made beside slower ones, so this saves little or no time.
   `podman` takes its own monitor for a missing path, and what a task's unit then does is not known (`service_podman_test.go`, `TestWhatAStartDoesWithoutItsMonitorOrRuntime()`).
   Cost: a host that loses the program is found at the task's start, and not at the call.

### Settle

1. **One `podman rm`.** Built for a task that ends by itself (`systemd.go`, `stopScript`).
   `ExecStop` runs no `podman` when the main process has exited, which systemd says in `$EXIT_CODE`, and leaves the removal to `ExecStopPost`.
   This saves about 45 ms.
   `ExecStopPost` is also what removes the container of a unit that never became active, which has no `ExecStop`.
   A stop of a running task still runs two: `ExecStop` removes the container with the grace of a stop, and `ExecStopPost` finds none.
2. **End the task when its monitor exits**, and remove the container after.
   The caller then waits for no `podman rm`.
   Cost: a `Remove` of the task or of a volume must still wait for the unit, and `realm-contract.md`, "A task's end", changes.
3. **Return at the status**, with no `settle`.
   This saves the whole of `settle` for `sealab task run` alone.
   Cost: the next command can find the task running, and a change of the realm can be refused.

### Create and run

These are mostly the work of `podman` and of the runtime.
A container made before the ask does not fit: its realm directory, its environment and its limits are the task's own.
With a tether, the network could start before the unit, at the price of a network that waits for a task.

## The method

The benchmark is `BenchmarkTaskStart` and `BenchmarkTaskStartCLI` in `bench/taskstart_test.go`.
It runs in a task, and starts each measured task with `Run`, as `sealab task run` does.
A task and its caller read one clock of the kernel.

| Mark | What makes it |
|---|---|
| the caller starts | the benchmark's clock |
| the birth of `/run/sealab` | the Linker makes the realm directory |
| the time of `/run/sealab/task.sock` | the Runner binds it after its checks and the slice, right before the unit |
| the birth of `/run/.containerenv` | `podman` creates the container |
| the first and the last `date` of the task | the program |
| the status frame, and the answer of `Wait` | the benchmark's clock |

The task reads the file times with `stat`.
The clock of a file time can be some milliseconds coarser than the benchmark's clock.

To run it in a realm that holds `/sys/task`, `/sys/realm`, `/net/deps` and the volumes `src` and `trace`, set `DIR` to a directory of `src`:

```sh
new() { sealab realm new "$@" --image dev --cpus 4 --memory 2G --processes 256; }
new ts-bare
new ts-vol --volume src:src
new ts-vol2 --volume src:src --volume trace:trace
new ts-wd --volume src:src --workdir /vol/src/$DIR
new ts-part --volume src/$DIR:work
new ts-tether --tether /net/deps
new ts-box --sandbox
go test -c -o /tmp/ts.test ./bench/
for i in 1 2 3 4 5 6; do
  TASK_START_REALMS=ts-bare,ts-vol,ts-vol2,ts-wd,ts-part,ts-tether,ts-box \
    /tmp/ts.test -test.run '^$' -test.bench 'TaskStart$' -test.benchtime 4x
done
for i in 1 2 3; do
  TASK_START_REALMS=ts-bare,ts-vol /tmp/ts.test -test.run '^$' -test.bench TaskStartCLI -test.benchtime 8x
done
```

The rounds take the realms in turn, so a change of the load falls on each of them.
`DIR` was two levels below the volume in the measure.
The realm of the benchmark held `trace` as a part of a volume.

## The conditions

The host has an AMD Ryzen 7 7700 and Linux 7.0.0.
The benchmark and each measured task have a bound of 4 processors.
The Runner's units and `podman` have no such bound, as in a use of sealab.
The load of the host was 0.9 to 2.7 over one minute, the benchmark's own work included.
The host ran a build of 5acb66b4, as `sealab version` in a task says.
No package of the Runner or of the Linker differs between it and 953ce1c3.
Each measured realm is one level below the realm of the benchmark, so it is deeper than a realm of `bench/`.

## What only the host can measure

A task cannot read the journal of the host.
These commands split `checks`, `create` and `settle` by their units.
The table after them is one run of them, on the Runner before the two proposals, the second start of a warm realm with one empty volume, at a load of about 1.

```sh
sealab realm new taskstart --image dev --volume VOLUME:work --cpus 4 --memory 4G
sealab task run --realm taskstart dev -- true
level=$(systemctl --user log-level)
systemctl --user log-level debug
since=$(date +%s)
sealab task run --realm taskstart dev -- true
sleep 2
systemctl --user log-level "$level"
journalctl --user --since "@$since" -o short-precise | grep sealab > task-start.journal
podman events --since "$since" --stream=false --format '{{.Time}} {{.Type}} {{.Status}} {{.Name}}'
sealab realm remove taskstart
```

`VOLUME` is a volume of `sealab volume list`.
In the journal of the measured Runner, each ask is a unit `sealab-volumes-*`, `sealab-directory-*`, `sealab-image-*` or `sealab-seat-*`.
A Runner with `podman`'s service has no unit `sealab-volumes-*`, and its `sealab-image-*` is the check for links alone.
The task is a unit `sealab-realm-*.service`, and its stop commands show between the end of its main process and the end of the unit.

These give the cost of one `podman` process of each kind:

```sh
for i in 1 2 3 4 5; do
  time podman volume ls --format=json --filter=label=sealab.volume >/dev/null
  time podman unshare stat / >/dev/null
  time podman unshare podman image inspect localhost/sealab-dev:dev >/dev/null
  time podman rm --force --ignore no-such-container
done
```

| Step, from the journal of the host | ms |
|---|---|
| ask `sealab-volumes-*`: `podman volume ls`, by label of volume | 44 |
| ask `sealab-volumes-*`: `podman volume ls`, by label of realm | 42 |
| ask `sealab-image-*`: `podman image inspect` in `podman unshare` | 84 |
| ask `sealab-seat-*`: the look for `sealab-tether` | 12 |
| from the first ask to the start of the task's unit | 198 |
| the task's unit, from its start to "Started" (`podman run` to the container) | 111 |
| the program, to the exit of the unit's main process | 13 |
| the first `podman rm` of the stop | 67 |
| the second `podman rm` of the stop | 45 |
| from the first ask to the end of the unit | 435 |

In this run, the four asks run one after another.
Alone, the first two `podman` commands take about 20 ms each, and the image inspection about 60 ms: a transient unit adds about 20 ms to each ask.

