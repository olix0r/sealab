# Open points

This note holds the points of the design that are not settled, each as a question or a proposal.
`docs/reference` says what sealab does.

## The views of a terminal

- **The lines above in a long list.** When a list scrolls, the parents of its first line could stay at the top of the pane.
  The table of `tview` keeps only the first rows of a table in place, so the view would draw those lines itself.
  Is that worth its code?
- **The height of the views.** Each new view takes half of the newest one, and in a window of 50 rows the third view has about 6 rows.
  Do the views share the height, or does a later one open in a tab?
- **An agent in a realm that asks for a view.** A program outside any realm could take a view's name and an id, and never a command.
  Does an agent in a realm need to show a person something?
- **A restart of Rex.** The panes come back without their programs.
  Rex has an escape sequence by which a program says how to start it again.
  Does a view send it?
- **More links from the view of a realm,** such as to the realms below it.
- **Many views at once.** Ten views are ten streams of `Follow`.
  No test measures them.
- **A Rex server that does not answer.** A call of `rex` has 5 seconds.
  Nobody tried such a server on a host, or Rex's fall to the focused pane.
- **A table for a pipe.** `sealab top` fails without a terminal.
  Does a script need a table of the tree as an option?
- **A realm that holds `/sys/task` and no `/sys/realm`.** Each read of `sealab top` fails there, and the tree is empty.
  Does the view show the tasks with no realms?
- **ZWJ and ZWNJ.** Does the view keep them inside a word or an emoji, and replace them elsewhere?
- **A real terminal.** The tests run on a simulation screen, and none holds what a terminal draws for U+034F.

## The rows of `sealab task list`

- **A Codex task's last line.** Its log is a transcript.
  What does the row show?
- **A watch that learns of a change at once.** `--follow` lists again at an interval.
  The Runner keeps a log of each task's start and end, which `Wait` reads, and a watch that reads it needs a new endpoint, of `/sys/task` or of a service of its own.
  Is the interval too slow?

## The call of a task

- **A caller that detaches in the middle of a call,** as `disown` does.
- **A caller that chooses its channels.** The call takes all of them.
  A member of the object that starts the task can name them.
- **A cut follow of the log,** asked again, gives the end of the log again.
  Does a follow resume at a count of bytes of the log?

## Telemetry

- **What one sender makes the service keep.** The exports have one bound for the host, the rows have one, and the Linker's queue of spans is one for all callers.
  So a loud realm pushes out what other paths sent.
  Does each path get a bound of its own?
- **What an answer says of other realms.** A cursor of `Usage` and of `Follow` counts the exports of the whole host, and `rows_after` is the time of an export of any path.
  Does a reader below the root get a cursor and a time of its own paths?
- **A wider read for a task.** A task reads its own telemetry alone, and not what its team sent.
  The Linker knows which realms a task made, and the telemetry service does not.
- **Usage as metrics of OTLP.** The usage of a slice is in `List` and `Show` alone.
  The id of a task on each metric makes a series for each task, with no bound in a store.
- **The spans of a view.** A view in a realm adds a span at each ask for the read service, and none at a poll on a connection that it keeps.
  Does a service say in its description that an ask for it makes no span?
- **A parent that is a claim.** A task can put a span below any span of its own trace, and the span does not say so.
  Does a member of the span say it?
- **Spans that link to a trace.** Does `Trace` give them?
- **A task that ended just before a removal.** Its span says `removed` when the Linker had not seen the end.
  A question to the Runner states the true end, and costs a call for each task.
- **A model call that is cut or refused** is in no row of `Usage`, because it states no facts.
- **A client that closes at the end of the stream,** as Codex does.
  The inference service states the count only when it has read the end of the answer, so a close before that end loses the count.
  Should the service read the rest of the answer after its client has gone?
- **An export that a client sends twice.** The service keeps both, and `Usage` counts a span that comes twice as one call.
- **The wait for the next receiver.** A call of a task waits for it, up to 5 seconds.
  A queue in memory ends the wait, and is one more thing that can lose.
- **A standard collector as the next receiver.** Nobody ran one.
- **The bodies of model calls.** The inference service could keep them, the same for every harness.
  One place would then hold every prompt of every realm.
- **The memory limit of the service's unit.** The unit sets `MemoryMax=2G`, and nobody measured what the service needs.
  No flag of the service bounds its memory.
- **Names that are not settled:** `open`, `sealab.parent_span_id`, `rows_after` and `--max-rows-bytes`.

## Volumes

- **A declared volume and one that sealab made** carry the same label, so `sealab volume remove` takes either.
  Does the root go on lending a declared volume?
- **A volume that tasks of two users write.** The images of sealab name one user, uid 1000.
  An image of another maker can name another, such as root, and a file that one task wrote can then refuse the other.
  Nobody tried it.
- **What an operator can ask of a volume:** its size and its content.
  `sealab volume show` gives the realms directly below the root that hold it, and none below those.
- **A bound on a volume's size.** Nothing bounds one, and a realm below can fill what the root lent.

## A part of a volume

- **Other versions of podman.** The mount of a part is safe only while podman and its runtime use the descriptor as it is given.
  They do with podman 5.7.0 and crun 1.21 on one host, where a test with a swap holds it.
  Other versions are not tried.
- **More than seven parts.** The script of a start is `sh`, which numbers a descriptor with one digit.
  A program in its place has no such limit, and is a file on the host.
- **A part of a volume that the realm owns.** No task of the owner holds the volume, so none makes the directory.
  Proposed: the owner lends the whole once to a realm below that makes the directories.

## The records and the volumes of a team

- **A rule of age for the records.** The records of a track are one directory, and nothing ends them.
  A cache ends only with its volume, and a Go cache can reach many gigabytes (17 GB on one host).
- **The wall in a volume of records.** Each task of a realm reads every other task's session record there.
- **The source of a track as a directory of one volume.** It would end the volume for each track, and a team would still share it whole.

## The kernel that tasks share

- **Record locks on the device nodes.** Two tasks of two realms pass bytes by locks on `/dev/null`, `/dev/zero`, `/dev/full`, `/dev/random` and `/dev/urandom`.
  A filter of system calls does not see which file a descriptor names, a refusal of every lock breaks programs such as SQLite, and a rootless container cannot make a device node of its own.
  Is there a wall that costs normal programs nothing?
- **`flock` on a volume that two realms hold for reading alone** can probably signal in the same way. Nobody tried it.

## A realm under sandbox

`docs/realm-contract.md`, "A realm under `sandbox`", holds the rule.
Nobody tried these points.

- **A device.** A GPU, or any CDI device, is not tried under `runsc`.
  A start under `sandbox` that names a device is refused with `invalid_argument` until one is tried.
- **A task that serves a name, and a daemon, through the Linker.**
  The start gives `runsc` the flag `host-uds=all` for a task that serves.
- **An attached task.** Its input is not tried.
  Its start has `host-uds=all` too.
  Is `host-uds=open` enough, since the socket that the host makes is `sealab-tether`'s and not the task's?
- **A socket that a task binds in a volume.** Does a task with `host-uds=open` make one that a second task connects to?
- **A named network of podman**, in place of a tether.
- **The error codes of a refused system call** that the contract states in "The socket".
  The contract says nothing of them for a task under `sandbox`.
- **The threads of gVisor.** The floor of 128 on the limit on processes comes from one host of 16 processors.
  Does a flag of `runsc` bound the threads by the processors of the realm?
  `--cpu-num-from-quota` is one to try, and `ignore-cgroups` may leave it no quota to read.
- **The Nix module** gives the Runner no `--sealab-runsc`.
- **The programs at `/run/sealab-bin`.** The unit of the task mounts the image, binds it, and unmounts it after `podman run` returns.
  Does the sandbox keep the bind for the life of the task, and does `podman run` with `runsc` work in `podman unshare`?
- **What a task's usage counts.** The memory of a task under `sandbox` counts the sandbox too.
  Does `memory.stat` of the unit count the memory file of gVisor as `anon`, as `file_mapped`, or as neither?
- **A stop.** Does the end of the unit end each process of the sandbox?
- **A tether with gVisor's own network stack.** A task with a tether has the network stack of the host's kernel.
  The other way is work on `sealab-tether`.
- **A second host, a second version of `runsc`, and aarch64.**

## A bound on CPU

- **A weight, so that the mainline of work goes first.** Proposed: a weight on the realm's slice, beside the quota.
  A weight shares the cores when others want them, and does nothing without contention.
- **What `nproc` says.** It gives every core under a quota.
  Does sealab set a variable such as `OMP_NUM_THREADS` for a task of a bounded realm?
- **A unit of the system.** It is in no realm.
  Does it get a bound?

## A change of a realm

- **One limit taken away.** `realm bind` without `--exact` sets a limit and cannot clear one.
  Does a caller need to clear one alone?

## A team's start

- **A second project.** A team on a second repository with rules of its own is not tried.
  It would copy `docs/team/driver.md` nearly whole, because the order of the work, the workspaces, the round of repair and the branch are in that file.
  Can sealab's part hold more of it?
- **The study.** `docs/team/start.md` asks each driver what it had to find out about sealab.
  Do those two sentences stay?
- **A planner.** A fourth agent would write the change's text from an item of work.
  Its rules would be a fourth file of the project.
- **A reviewer of another harness.** This project's briefs name one harness.

## A bridge

`docs/reference/bridge.md` describes a bridge.

- **The interface of iroh.** `bridge/src/udp.rs` uses an interface that iroh calls unstable, so `bridge/Cargo.toml` names one exact version.
  Does iroh get a setting that stops its own IP transport from telling addresses and from probing?
- **Two first starts at once on one key file** can give two keys, and the file holds the last one.
- **What a bridge shows in `sealab top`:** the state of the link, and whether its path is direct.
- **Two hosts on two networks.** Nobody has joined them.

## Nix

- **Software as store paths.** The Runner could give podman a path of the store as the root of a task, and copy nothing.
  Does the task get the whole store, or one mount for each path that it needs?
  Is such an image a lent thing, or data?
- **A build as a lent service.** A realm that holds a name `nix` could give a derivation and get a store path.
  The protocol of the Nix daemon is wide, and the address of a fetch can carry data out.
  How narrow is the service, and is a fetch the network?
- **A text for the root.** What a description drops stays on the host, and `nix/switch.sh` repeats the work of `sealab realm apply`.
  With a text for the root, the unit `sealab-apply` is one call, and a step back is exact.
- **Which build runs.** The name of the image that each package `NAME-image` of the flake writes ends in `:dev` and holds no hash of its package.
- **The two units.** The Linker and the Runner are containers.
  Do they run from the store as plain units with systemd's own walls?
- **The wait for the network.** A unit of Quadlet waits for the network of the system (`docs/reference/install.md`, "What a switch does, and what it leaves").
  The Linker and the Runner need no network.
- **A binary cache.** With none, each user builds each image from source.
- **The hash of the Go modules** changes with `go.mod`.
  Only a host with Nix and the network finds the new value, and a team in a realm has neither.
- **The test of NixOS.** It needs KVM, and nothing runs it on a schedule.
  Does it hold the stable release of NixOS, the unstable channel, or both?
- **aarch64.** The flake gives its packages for it, and no check runs there.
- **nixpkgs.** A package there is a wider channel, and needs a review and a maintainer.
- **A bridge in a description.** A description cannot state a bridge (`docs/reference/bridge.md`): the module has no plain volume of the root for the key file, a daemon has no `local` for a name that it serves, and the module refuses a local path of one part, so not `/peers=./peers`.
  Each end also names the public key of the other, which exists after a first task there, so one switch cannot make both.
