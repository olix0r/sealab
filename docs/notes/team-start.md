# A team starts as one agent does: the design

A team of agents starts with one `sealab task run`: sealab's part is a topic of the guide, and the project's part is files below `docs/team/`.
Both are built.
Of "Done", the first, third and fourth points are met.
The second, a team on a second repository, is not built.
The fourth outcome is met in part: the guide's topic holds the shape of a team, and a second project would still copy `docs/team/driver.md` nearly whole, because the order of the work, the workspaces, the round of repair and the branch are in that file.

A team has a driver, a worker and a reviewer.
The driver is the agent that makes the team's realms and gives the other two their tasks.
A track is the name of one line of work, and the name of a realm.

## The problem

One agent starts with one command, whose last argument is the agent's task:
`sealab task run --detach --label helper claude -- 'Fix the test'`.

Each of the three is an agent in a realm.
To start a team for one change, the operator ran two scripts of their own.

1. **A script joins four texts into one argument of about 330 lines.**
   They are the driver's brief, 128 lines; the worker's, 71; the reviewer's, 92; and the change.
   The script cuts the three briefs out of a note of an earlier epoch by a pattern.
   No file of the repository is a brief that a person can read, change and have reviewed as code is.
2. **The driver's brief mixes what three parties know.**
   How a team is made of realms is sealab's: who gets a realm of its own, what each realm reaches, how a label names a task.
   Where the repository is and how a worker gets a workspace is the project's.
   What the operator wants to learn about the guide from each run is the study.
   A walk on a second repository changed 8 of the driver's 124 lines, 40 of the worker's 71 and 55 of the reviewer's 92.
3. **What sealab knows is in a text that sealab does not hold.**
   The guide changes with each build, and the driver's brief does not: it is a copy that the operator keeps true by hand.
4. **Nobody but the operator starts a team.**
   A second project copies each text and the script. An agent in a realm cannot start a team for a part of its own work.
5. **A second script waits and collects.**
   It asks for the driver's state in a loop, saves what each task printed, and fetches the branch.
   `sealab task list --follow` shows a team's work, so the loop has no use.

## Desired outcomes

1. **A team starts as one agent does:** by one `sealab task run`, whose last argument is the change.
   A person at the host and an agent in a realm start it the same way.
2. **The project's rules for a team are files of the project's repository.**
   A worker's and a reviewer's rules are read, changed and reviewed there as code is.
3. **What sealab knows about a team comes from sealab,** and is true for the build that runs it, as the guide is.
4. **A second project starts a team with rules of its own** and with no copy of sealab's part.

The outcomes do not say in what form sealab gives its part, or how a driver finds the project's rules.
Both are solutions, and "The proposal" chooses.

## Constraints

- **Coherent.** No new primitive: a team is tasks in realms. sealab gets no noun, no service and no state for a team.
- **No new reserved name.** sealab fixes no path and no file name in a project's repository.
- **Closed.** A team reaches what its realm holds. A worker's realm and a reviewer's realm are narrower than the driver's, as today.
- **A person and an agent act in the same way,** and the guide tells an agent how.
- **The guide keeps its bounds of words** (`internal/cli/skill_test.go`).
- **Outside this work:** who writes the change's text, how the operator folds and installs a change on the host, and how many realms a team uses for one change.

## Done

- A team makes a real change to sealab's repository from one `sealab task run`, with no script of the operator's between the change's text and the command.
- A team makes a change to a second repository by the same command, with that repository's own rules. (Not built.)
- An agent in a realm starts a team below itself, with the guide alone.
- The scripts that join the texts and that wait in a loop are removed from the notes.

A person walks "Done" by hand, or understands the automated walk well enough.

## The proposal

### sealab's part is a topic of the guide

`sealab skill team` says how a driver makes a team of realms.
A topic is printed by the binary that runs, and every harness (the program that runs the model, such as Claude Code) reads it.
A file in the agent's image, or a skill of one harness, would reach one harness only.
The topic holds what the driver's brief said and what is true of every project:

- the worker runs in a realm of its own below the driver's, with the model's service, tasks of its own, the driver's images and volumes, and a bound on its processes;
- the reviewer has a context of its own, and its realm reaches the model's service alone;
- a label names one task of a realm, also after its end, so a second worker has a label of its own;
- a review begins with PASS or REPAIR, a repair is reviewed, and how many rounds there are is the project's rule;
- `sealab task list --follow` shows the team, and a task's result is its report.

The topic is bound to 450 words, and the tests of the guide hold its commands against the command line.

### The project's part is files that the start names

A project keeps its rules for a team in its repository, at a path of its own choice.
For sealab they are files below `docs/team/`:

- `start.md`, the first lines of a driver's task: where the repository is, where the driver's rules are, and what the study asks of the report;
- `driver.md`, what a driver does in order: the repository, the worker's realm, the reviewer's realm, one round of repair, the branch, the report;
- `worker.md` and `reviewer.md`, the rules of each, which the driver gives to its task whole;
- `README.md`, for a person: the form of a change's text, what the driver's realm holds, and the commands.

The driver adds to a brief and fills nothing in.
A worker's brief is `worker.md` and then the change.
A reviewer's brief is `reviewer.md`, then two lines that name the two commits, and then the change.

The guide's topic says the shape of a team, and `driver.md` says this project's names for it: which images, which volumes, which variables, which directory and which model.
So `driver.md` stays about as long as the driver's brief was.

### The start is one command

```sh
sealab task run --detach --label driver-NAME --realm sealab/TRACK \
  claude -- "$(cat docs/team/start.md change.md)"
```

The task's text is the project's `start.md` and then the change.
The task names the rules and `AGENTS.md` does not, because a sentence in the task serves every harness, while a harness reads its own instruction file.
`start.md` says where the repository is and that the driver's rules are its file `docs/team/driver.md`.
sealab reads none of it: the text is for the driver.

### What goes

- The script that joins the texts, and the pattern over the note.
- The loop of the second script. `sealab task list --follow --realm sealab/TRACK` watches, and `sealab task output driver-NAME --realm sealab/TRACK` gives the report.

## Open

- **The study.** Each driver's report says what the driver had to find out about sealab. That is the study's question. It is two sentences of `start.md` while the study runs.
- **The planner.** A fourth agent, the planner, writes the change's text from an item of the queue, by a script of the operator's. Its rules would be a fourth file of the project.
- **The team's realm.** The operator makes it with one command of eleven options and one volume. This page leaves it.
- **A reviewer of another harness.** The briefs name one harness.
