# A team for one change

A team makes one change to this repository in realms: a driver, a worker, and a reviewer.
`sealab skill team` says how a driver makes a team of realms, for any project.
It is sealab's part, a topic of the guide: the binary that runs prints it, so it is true for the build, and every harness reads it.
sealab has no noun, no service and no state for a team, and fixes no path in a project's repository: a team is tasks in realms.
The files here are this project's rules.

- `start.md`: the first lines of a driver's task. They say where the repository is and where the driver's rules are.
- `driver.md`: what a driver does, in order, and what it reports.
- `worker.md`: how a worker works, and what it reports. The driver gives it to the worker whole, with the change.
- `reviewer.md`: what a reviewer checks, and what makes a REPAIR. The driver gives it to the reviewer whole, with the two commits and the change.

## The change

The change is a text that begins with two lines, and then says what must be so:

    Its name is NAME.
    Its branch is dev/NAME.

NAME names the driver's task, the workspaces and the files of the team, and the git service takes a push to a branch below `dev/` alone.
A line "Its base is BRANCH." puts the change on a branch of the remote in place of `main`.
A line "Its start is BRANCH." makes the worker repair the work of that branch.

## The realm

A driver runs in a realm that holds:

- the services `git`, `anthropic`, `sealab.realm` and `sealab.task`;
- the images `claude`, `work` and `base`, where `claude` leads to `localhost/sealab-work-claude:dev`, the agent image on the base for the work, with jj, git and Go (`docs/reference/install.md`, "The images");
- the volumes `src`, for the repository, the workspaces and the Go cache, and `trace`, which is the realm's own directory of the records, and the variable `GOCACHE=/vol/src/gocache`;
- the volume `gomod`, read-only, which holds the Go modules that the operator filled, and the four variables that lead `go` to it (`docs/reference/agents.md`, "Go modules for a realm").

`localhost/sealab-claude:dev` holds neither jj nor git, and a team cannot work with it: `sealab realm show` of the realm above says where its word `claude` leads.

One realm serves one team at a time, because the driver names the two realms below it `work` and `review`.
It serves one team after another: see "The next team".
Teams that run side by side have a realm each.
The realm has the name of a line of work, and not of one change, so that the next change of that line uses it again.
From the host, below the realm `sealab`, with a volume that the realm `sealab` owns and a directory of its records:

    sealab volume new --realm sealab src.TRACK
    sealab task run --realm sealab base -- mkdir -p /vol/trace/TRACK
    sealab realm new sealab/TRACK --bind git --bind anthropic --bind sealab.realm --bind sealab.task \
      --image claude --image work --image base \
      --volume src.TRACK:src --volume trace/TRACK:trace --volume gomod:gomod:ro --env GOCACHE=/vol/src/gocache \
      --env GOPROXY=file:///vol/gomod --env GOSUMDB=sum.golang.org --env GOMODCACHE=/tmp/gomod --env GOPATH=/tmp/go \
      --workdir /vol/src --memory 8G --processes 1024 --cpus 8

`--cpus 8` holds the track, its driver and every realm of its team to eight cores together, so the tests of one team leave the rest of the host free.
The whole suite with the race detector takes about a fifth longer with four cores than with sixteen (`docs/reference/building.md`, "Build and test").
The realm `sealab` holds the volume of modules under the name `gomod`, and the realm `gomod-fill` is its one writer.
A realm without the volume and the four variables builds from the image's own modules, and gets no new one.

An agent in a realm that holds those services, images and volumes makes the driver's realm below itself, and lends its own volumes, with a directory of its records that it makes first:

    mkdir -p /vol/trace/track
    sealab realm new track --bind git --bind anthropic --bind sealab.realm --bind sealab.task \
      --image claude --image work --image base \
      --volume src:src --volume trace/track:trace --volume gomod:gomod:ro --env GOCACHE=/vol/src/gocache \
      --env GOPROXY=file:///vol/gomod --env GOSUMDB=sum.golang.org --env GOMODCACHE=/tmp/gomod --env GOPATH=/tmp/go \
      --workdir /vol/src

The driver then shares the agent's `/vol/src`.

The Go cache is a directory of the source volume, so it has the volume's life: the first build of a track fills it, in about 10 seconds, and it goes when the volume goes.
No cache is shared between two tracks.

A team shares the source and the cache whole, and that is a statement of trust: the reviewer runs the worker's code, with the cache for writing, so a wall there would close nothing.
The wall of a team is on the records and on the names that each realm holds.

The repository is a clone at `/vol/src/sealab`, a jj repository colocated with git.
A new volume holds none.
Make the clone once for a volume, with a task of the image `work`, which starts in `/vol/src`:

    sealab task run --realm sealab/TRACK work -- \
      sh -c 'git clone sealab::git sealab && cd sealab && jj git init --colocate'

An agent whose `/vol/src` holds no clone makes it there with the same three commands.

## The start

A team starts as one agent does.
The task's text is `start.md` and then the change:
The task names the rules and `AGENTS.md` does not, because a sentence in the task serves every harness, and a harness reads its own instruction file.

    sealab task run --detach --label driver --realm sealab/TRACK \
      --workdir /vol/src/sealab --env CLAUDE_CONFIG_DIR=/vol/trace/NAME-driver \
      claude -- "$(cat docs/team/start.md change.md)"

The label needs no name of the track: the realm has it.
The driver starts in the clone, so its harness reads `AGENTS.md` there before the driver's first step.
The realm's own working directory stays `/vol/src`: a task's `--workdir` is the task's alone.
A start while the volume holds no clone is refused, with a message that names the path, and starts no task.

Watch the team, and read the driver's report when it has ended:

    sealab task list --follow --realm sealab/TRACK
    sealab task output driver --realm sealab/TRACK

The report begins with PASS, OPEN FINDINGS or NO BRANCH.
The branch is a proposal: the owner fetches it, runs the tests on the host, reads it, and merges it.

## The next team

A realm is for use again: the next team of the same line of work gets a clone and a Go cache that are filled.
This is so also when a team was stopped early and its change starts again.
The labels and the two realms of the last team are in the way, so remove them first, when no task runs there and the report is read:

    sealab realm remove sealab/TRACK/work
    sealab realm remove sealab/TRACK/review
    sealab task remove driver --realm sealab/TRACK

The workspaces of the last team stay in `/vol/src/ws`, each with the name of its change.
They are in the way only when the same change starts again.
`jj st` in a workspace takes its files into a commit, and then the workspace can go:

    sealab task run --realm sealab/TRACK work -- sh -c \
      'for w in NAME NAME-review; do
         (cd /vol/src/ws/$w && jj st) && (cd /vol/src/sealab && jj workspace forget $w) && rm -r /vol/src/ws/$w
       done'

A team that ended before its review has no workspace `NAME-review`, and the command then says so and ends with a status other than 0.
The bookmark of the change stays, and the next driver moves it.

## The end

The realms and the tasks of a team stay until somebody removes them.
When the line of work is done, `sealab realm remove sealab/TRACK` removes all of it, and `sealab volume remove --realm sealab src.TRACK` its volume.
