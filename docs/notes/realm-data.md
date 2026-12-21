# A realm and its data: the design

This note says how a realm gets data that outlasts a task: a volume that one scope owns, made and ended by acts of the service `sealab.volume`.
It is built, at the root and below it. "The model" and "The service" say what is so, and "Open" holds what is not settled.
Who owns a volume and who holds it is a decision of the epoch (`docs/epochs/2026-11-29-guavid.md`, "Decisions").

## The problem

Work in a realm needs data that outlasts a task: source, an agent's home, results.
A volume is the one place for it.
The contract says how a realm holds a volume (`docs/realm-contract.md`, "A realm's volumes").
It does not say what the life of that data is: who makes it, who reaches it, and what ends it.

One thing works today, and stays.
A realm lends a volume that it holds to a realm that it makes.
A team runs this way: the agent that drives the team (the driver) lends its source to the worker and to the reviewer.

The design answers three faults of the first form of volumes.
What is built closes the first and the third: an act makes a volume and an act ends it, at the root and below it, and a volume has one set of rules.
Of the second, a person and a realm above reach a volume through a task of a realm below, whose streams are the caller's; "Open" holds what is left.

1. **No act of sealab makes a volume, and none ends one.**
   A volume comes to be as a side effect of `realm new` with the reserved source `sealab.volume`, or by a podman command that a person runs at the host.
   It ends the same way: with its realm, or by podman.
   The reserved source stands where an act of making should be.
2. **Whoever gives data cannot reach it in sealab's terms.**
   A person at the host reaches a volume by podman, with facts that sealab does not state.
   A realm reaches the data of a realm below only where that data is its own, lent down.
   Nothing but git carries a result out of a realm.
3. **There are two sorts of volume, with two sets of rules.**
   A volume that the host offers has a name, lasts until a person removes it, and is lent to any realm.
   A realm's own volume has no name that a person knows, goes with its realm, and is given by the host alone, one to a realm.
   Nothing says that the first sort is the root's own, which is all that sets the two apart.

## Desired outcomes

1. **A realm is given data.**
   Whoever makes a realm, a person at the host or a realm above, gives it data that its tasks share and that outlasts each task.
2. **The giver reaches that data.**
   The person or the realm above reads it and changes it: before the work, while it runs, and when it is done.
   For a person at the host, to reach includes to carry a file between the data and the person's own disk.
3. **The data has a whole life in sealab.**
   Each piece of data comes to be by an act, has someone who answers for it at every moment, and ends by an act.
   A person and an agent do all of it in sealab's terms.

The outcomes do not say whether a realm's data is its own or borrowed from above.
Both are solutions, and "The model" chooses.

## Constraints

- **Closed.** A realm reaches only what its maker gave, and a grant only narrows on the way down.
- **Coherent.** No new primitive where the existing ones suffice.
  A new one must show first that the realm, the task, the volume and the service do not suffice.
- **No new reserved name,** and no reserved source: `sealab.volume` is the name of a service only, as `sealab.realm` and `sealab.task` are.
- **A person and an agent act in the same way,** and a realm tells an agent how.
- **The host level stays systemd and podman:** no controller and no resource model.
- **Outside this work:** a wall between two realms that write one volume. They trust each other.

## Done

- Each outcome is shown on a real host, once by a person and once by an agent that has the guide alone.
- The contract says how a volume is made, given, reached and ended, each as an act, and needs no reserved source.
- `docs/reference/volumes.md`, "Volumes", has no podman command for an operator.

## The model

The root is a scope as a realm is: the scope `/`, which the operator acts in.
It differs in three ways: it never ends, no task runs in it, and nobody above gives it anything.

1. **A volume is a thing that one scope owns, under a name.**
   Ownership means life, and nothing else.
2. **An act makes a volume, in a scope, at any time.**
   The new volume is empty.
   The act is a call of a service of the system, and a scope makes a volume only if it holds that service.
   The root holds it, and a realm holds it when its maker gives it.
3. **The owner lends the volume to a realm that it makes,** for writing or for reading alone.
   Lending goes down only: a realm lends on what it was lent, at the same reach or narrower.
   A task holds the volumes that its realm was lent, and none that its realm owns.
   So what the tasks of a realm hold is given by the realm's maker, and no act of the realm changes it.
4. **A volume ends with its owner, or earlier by an act.**
   The act is refused while a realm below holds the volume.
   The root never ends, so a volume of the root lasts until the operator ends it.
5. **Data enters and leaves a volume by a task that holds it.**
   Between two volumes, a task that holds both copies.
   Between a volume and the caller, the task's input or output is the caller's stream.
   To another machine, the task calls a service.
6. **No volume changes its owner.**
   Data that must outlast a realm is written to a volume lent from above, or is copied there before the realm ends.

What follows:

- sealab has one sort of volume. A volume that sealab makes at the root is a volume of the root.
- A volume that the operator declares in a unit of systemd is the host's, and not the root's. The host makes it and ends it, as it does a service of the host. The root lends it to a realm. `sealab volume remove` ends it, as it ends a volume that sealab made ("Open").
- Every holder of a volume is below its owner, so lives nest, nothing dangles and nothing is counted.
- A realm reaches a volume that it owns through a realm below, as the operator does.
- No volume ends with the realm that uses it. Its owner ends it by an act, or it ends with its owner.
  A tree of realms below one owner still ends as one: a realm that makes a volume for each realm below it takes them all when it goes.
  A realm directly below the root uses volumes of the root, and they stay until the operator removes them.
- The reserved source `sealab.volume` goes, because the act of making exists.
- A realm leaves the system's data path in two ways only: a place that someone else also holds, and a stream through the Linker.

## The outermost thread

What an operator does at the root, from an empty disk to a result on the operator's own disk.
Every step is a command of `sealab`.
The operator types no podman command, and never sees a label or the name of podman's volume.
The column "Beneath" says what sealab does for the step.

| Step | The operator | Beneath | Today |
|---|---|---|---|
| Make | Names a new volume of the root, as `sealab volume new NAME`. | The Runner has podman make a volume and sets the label that says whose it is and what its name is. The first task that mounts the volume owns its files. | Exists. |
| Hold | Makes a realm that takes the volume. | As the contract says (`docs/realm-contract.md`, "A realm's volumes"). | Exists. |
| In | Runs a task of that realm whose input is the operator's stream, such as `tar x`. With a remote, the task is a `git clone` through the realm's git service. | The task writes the files, so they belong to the task's user. | Exists, as `sealab task run`. |
| Out | Runs a task of that realm whose output is the operator's stream, such as `tar c`. | The same path, the other way. | Exists, as `sealab task run`. |
| End | Removes the volume, as `sealab volume remove NAME`. | The Linker refuses while a realm holds the volume. Else the Runner has podman remove it. | Exists. |

Data in and out of a volume passes the Runner and the Linker as a stream.
The Linker holds no part of a stream and holds a sender back for a slow reader.

What the thread costs:

- The operator makes a realm to touch a volume, because no task runs in the root.
- The operator needs an image that holds the tool, such as `tar`.
- The files belong to the user of the task that wrote them. The images of sealab run their tasks as one user, so their tasks share the files.

A command of a volume is a call through the socket, as every act of `sealab` is.
The command line is a thin client and runs no podman itself, so the same call serves a caller below the root.

What the thread spares the operator: the label, the name of podman's volume, the mount point, the user of a task, and podman's user namespace.

## A task whose streams are the caller's

"In" and "Out" of the thread stand on one change to a task: the streams of the task are streams of the call that starts it.
`docs/notes/task-transport.md` says how a call carries them, in "The call of a task".

- **It is a task as any other,** with its realm's volumes, limits and images. One object starts it, whether its caller takes its streams or not.
- **One call carries all of it:** the input in the body, and the output, the log and the status in the answer.
- **The task ends with its call.** A caller that goes away ends it.
- **A task that fails is a status in the answer,** and no error code stands for it.
- **A small record outlasts the call:** the task's status and the first part of its output, kept as for any task until the task or its realm is removed, and its log in the host's journal.

It exists: `sealab.task/Run`, which `sealab task run` calls (`docs/realm-contract.md`, "The call that carries a task").

On one host, `tar x` of 200 MiB into a volume and `tar c` out give the same checksums, and 200 MiB through `cat` takes 0.4 to 0.5 seconds (`docs/notes/task-transport.md`, "One kind of task").

## How it maps to the system

| sealab | systemd | podman |
|---|---|---|
| A realm | A slice. Realms nest as slices nest. | Nothing. |
| A task | A unit in the realm's slice. | A container. |
| A volume | Nothing. | A volume: a directory, and a label. A volume of the root carries its name in the label. A volume that a realm owns carries its owner's path in the label, and its name in podman holds the owner's id and the volume's name. |

- systemd holds what runs, and podman holds what is stored. sealab ties the two: when a realm is removed, each volume whose label lies inside the realm's path is removed.
- A volume with sealab's name label and no owner in its label is the root's.
- podman's list is the record of the root's volumes. The root's own record holds the names that it binds, and no volume.
- A task gets the volumes that its realm holds when it starts. A volume that a realm owns reaches a task only in a realm that it is lent to.

## The service

The system has the services `sealab.realm` and `sealab.task` (`docs/realm-contract.md`, "The system's services").
A volume's acts are a third, `sealab.volume`, and it follows the same rules:

- The Linker answers it, and has the Runner do what podman does. There is no new component.
- A realm holds it or does not, as it holds `sealab.realm`. A maker gives it with a bind, and a realm that does not hold it cannot give it.
- A call of it by a caller that does not hold it answers `not_found`, as for any name.
- The root holds it.

So whether a realm below the root makes volumes is a grant, and not a rule of the system.

Its endpoints are `New`, `List`, `Show` and `Remove`.
The word `sealab.volume` is a service only: it is no source of `realm new`.

Below the root, as built:

- **A call acts on the caller's realm.** With the member `realm`, each endpoint acts on a realm below that the caller made, as a call of `sealab.task` does. `New` with `realm` makes a volume that the named realm owns, whether that realm holds `sealab.volume` or not: a maker thus gives a realm a volume to lend, and no grant to make more.
- **`List` answers for the scope of the call** (`docs/realm-contract.md`, "The caller and its scope"): each volume that the caller's realm owns and each that a realm below it owns, with the owner named from the caller's realm down. The operator thus sees every volume.
- **`sealab realm show` gives the volumes that a realm owns** beside those that it holds, so that a person sees what a removal of the realm ends.
- **A realm has one set of sources:** the volumes that it holds, each under the realm's name for it, and the volumes that it owns. `New` of a name that the realm holds gets `already_exists`, and so does `New` of a volume that exists, so a source in `realm new` means one volume.
- **A volume's own name has the form of a service's name** at every level, so no volume of the root changed its name. A realm's name for a volume that it holds stays a part of a path.
- **A realm owns at most 16 volumes,** as it holds at most 16, **and the realms of a host own at most 512 in all.** The second bound is a constant, because it follows from the Runner's read of podman's list and not from the host's size: the read takes at most 1 MiB, and a volume takes about 500 bytes of it on the host where it was measured.
- **The record of a realm names each volume that it owns,** and podman holds the data. A restore reads the record and asks podman nothing. The root's record names no volume, and podman's list is the record of its volumes.
- **A realm that holds `sealab.volume` holds `sealab.realm`:** without it the realm could lend nothing. So the rule on depth covers `sealab.volume` too.
- **The record comes first at `New` and at `Remove`.** `New` writes the name, and then podman makes the volume. `Remove` writes the record without the name, and then podman removes the volume. A `New` that fails after its write, or a stop between the two acts, leaves a name in the record that podman lacks. A second `New` of the name makes the volume, and a `Remove` of the name clears it. A `Remove` that fails after its write leaves a volume in podman that no record names. The removal of the owner removes it.

## What changes in the contract

- A volume is made by an act, and not at `realm new` alone.
- A realm owns more than one volume, and its tasks hold none of them.
- The source `sealab.volume` goes, and with it the volume that a realm's own tasks hold and that goes with the realm.
- A caller that holds the service makes a fresh volume.
- A realm holds at most 67 names, and not 66: the system has three services.
- Rule 3 of "A realm's services" names `sealab.volume` beside `sealab.realm` and `sealab.task`, and the rule on depth covers it.
- The guide says all of it within its bounds of words (`internal/cli/skill_test.go`).

The contract says each of these now.

## Open

- **How sealab tells a declared volume from one that it made.** Each carries the same label, by `docs/reference/volumes.md`, "A volume that the operator declares", and by `makeScopeVolume` in `internal/runner/volume.go`. So `sealab volume remove` takes either today.
  Open also: whether the root goes on lending a declared volume.
- **A volume that tasks of two users write.** A task's program runs as the user that its image names, and each image of sealab names the same one, with the uid 1000. An image of another maker can name another, such as root. A file that one task wrote can then refuse the other. Not tried.
- **What an operator can ask of a volume:** its size and its content. `sealab volume show` gives the realms directly below the root that hold it, and no realm below those.
- **A volume lent to a realm that lives.** `sealab realm bind --volume` gives a live realm a volume (`docs/notes/realm-rebind.md`, "The model"). A change other than adding names is refused while a task runs in the realm or below it.
- **A directory of the operator's as a volume of the root.** It spares a copy in. A task reads such a directory and cannot write it, because a task is not the operator on the disk.
- **A bound on a volume's size.** Nothing bounds one, and a realm below can fill what the root lent.
