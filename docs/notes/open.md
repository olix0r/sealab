# Open points

This note holds the points of the design that are not settled, each as a question or a proposal.
`docs/reference` says what sealab does.
`observability.md`, `spans-of-long-work.md` and `task-transport.md` hold the open points of their own subjects.

## The views of a terminal

- **The lines above in a long list.** When a list scrolls, the parents of its first line could stay at the top of the pane.
  The table of `tview` keeps only the first rows of a table in place, so the view would draw those lines itself.
  Is that worth its code?
- **The height of the views.** Each new view takes half of the newest one, and in a window of 50 rows the third view has about 6 rows.
  Do the views share the height, or does a later one open in a tab?
- **An agent in a realm that asks for a view.** A service of the host could take a view's name and an id, and never a command.
  Does an agent in a realm need to show a person something?
- **A restart of Rex.** The panes come back without their programs.
  Rex has an escape sequence by which a program says how to start it again.
  Does a view send it?
- **More links from the view of a realm,** such as to the realms below it.
  Use can show which ones.
- **Many views at once.** Ten views are ten streams of `Follow`.
  No test measures them.
- **A Rex server that does not answer.** A call of `rex` has 5 seconds.
  Nobody tried such a server on a host, or Rex's fall to the focused pane.
- **A table for a pipe.** `sealab top` prints nothing without a terminal.
  Does a script need a table of the tree as an option?
- **A realm that holds `sealab.task` and no `sealab.realm`.** Each read of `sealab top` fails there, and the tree is empty.
  Does the view show the tasks with no realms?
- **ZWJ and ZWNJ.** Does the view keep them inside a word or an emoji, and replace them elsewhere?
- **A real terminal.** The tests run on a simulation screen, and none holds what a terminal draws for U+034F.

## The rows of `sealab task list`

- **A Codex task's last line.** Its log is a transcript.
  What does the row show?
- **An outcome that is no first line.** A review shows PASS in its row only when its answer starts with it.
  That is a rule of a brief, and sealab does not check it.
- **A line that the journal dropped.** The journal has one rate limit for all tasks of the host's user.
  A row then shows an older line, and nothing says so.
- **What the line shows to whom.** It holds an agent's command, and every caller above the task reads it, as it reads the log.
- **A watch that learns of a change at once.** `--follow` lists again at an interval.
  The Runner keeps a log of each task's start and end, which `Wait` reads, and a watch that reads it needs a new endpoint.
  It waits until the interval proves too slow.

## Volumes

- **How sealab tells a declared volume from one that it made.** Each carries the same label (`makeScopeVolume` in `internal/runner/volume.go`), so `sealab volume remove` takes either.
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
- **A realm above that must not trust a holder of the whole.** That holder can point a part at another directory of the volume.
  Proposed: the rule that stands, to give the whole for writing only to a realm that may reach every part.
- **A part of a volume that the realm owns.** No task of the owner holds the volume, so none makes the directory.
  Proposed: the owner lends the whole once to a realm below that makes the directories.
  The other ways are a Runner that makes a missing directory, which needs the user of the files before a task runs, and volumes that a realm above lends whole to the owner.

## The records and the volumes of a team

- **A rule of age for the records.** The records of a track are one directory, and nothing ends them.
  A cache ends only with its volume, and a Go cache can reach many gigabytes (17 GB on one host).
- **Old records.** The directories from before the layout of `docs/team/README.md` stay at the top of the records' volume, which no realm holds.
  The operator moves or removes them.
- **The source of a track as a directory of one volume.** It would end the volume for each track, and a team would still share it whole.
- **One act that ends each kind of data.** The operator removes each realm and each volume by hand.

## A bound on CPU

- **A weight, so that the mainline of work goes first.** Proposed: a weight on the realm's slice, beside the quota.
  A weight shares the cores when others want them, and does nothing without contention: on one host, two slices of 16 busy loops with the weights 100 and 20 took 12.1 and 3.9 cores.
- **The time of the tests under a bound.** Two runs say little about tests that wait for a time (`docs/reference/building.md`, "Build and test").
- **A default for a realm directly below the root.** Memory has one, 2 GiB.
  CPU has none, because a default would slow work that runs today.
- **What `nproc` says.** It gives every core under a quota.
  Does sealab set a variable such as `OMP_NUM_THREADS` for a task of a bounded realm?
- **A service of the host.** Its unit is in no realm.
  Does it get a bound?

## A change of a realm

- **One limit taken away.** `realm bind` without `--exact` sets a limit and cannot clear one.
  Does a caller need to clear one alone?
- **A task that is kept running.** A change that is refused while a task runs needs a stop first, and the refusal names the task or the daemon.
  Does `bind` also say which unit of the host to stop, when a unit keeps the task running?
- **A limit below what is in use.** No task runs at a change of a limit.
  A rule that takes a limit while tasks run would meet this case.

## A team's start

- **A second project.** A team on a second repository with rules of its own is not tried.
  It would copy `docs/team/driver.md` nearly whole, because the order of the work, the workspaces, the round of repair and the branch are in that file.
  Can sealab's part hold more of it?
- **The study.** `docs/team/start.md` asks each driver what it had to find out about sealab.
  Do those two sentences stay?
- **A planner.** A fourth agent would write the change's text from an item of work.
  Its rules would be a fourth file of the project.
- **The team's realm.** The operator makes it with one long command and one volume (`docs/team/README.md`, "The realm").
  Can it be shorter?
- **A reviewer of another harness.** This project's briefs name one harness.

## A bridge

`docs/reference/bridge.md` describes a bridge.

- **The name of a bridge in a list.** `GET` of the name gives the listing of a set, and the near Linker takes it for a description that breaks the contract, so `sealab service list` shows an error.
  A served name could state that it is a tree, and the Linker could hand its listing on.
- **The first part of a path.** The lending host binds each service under the name that the bridge has on the other host.
  Does the bridge cut that part instead?
- **The interface of iroh.** `bridge/src/udp.rs` uses an interface that iroh calls unstable, so `bridge/Cargo.toml` names one exact version.
  Does iroh get a setting that stops its own IP transport from telling addresses and from probing?
- **The memory that a sender with no key grows.** The limit of the realm is the one bound.
- **Two first starts at once on one key file** can give two keys, and the file holds the last one.
- **A network with rules for destinations.** The word of a bridge gives its task the internet too.
- **What a bridge shows in `sealab top`:** the state of the link, and whether its path is direct.
- **Two hosts on two networks.** Nobody has joined them.
