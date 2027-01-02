# A team for one change

A team makes one change to this repository in realms: a driver, a worker, and one reviewer or more.
`sealab skill team` says how a driver makes a team of realms, for any project.
It is sealab's part, a topic of the guide: the binary that runs prints it, so it is true for the build, and every harness reads it.
sealab has no noun, no service and no state for a team, and fixes no path in a project's repository: a team is tasks in realms.
The files here are this project's rules.

- `start.md`: the first lines of a driver's task. They say where the repository is and where the driver's rules are.
- `driver.md`: what a driver does, in order, and what it reports.
- `worker.md`: how a worker works, and what it reports. The driver gives it to the worker whole, with the change.
- `reviewer.md`: what a reviewer checks, and what makes a REPAIR. The driver gives it to each reviewer whole, with the two commits and the change.

## The change

The change is a text that begins with two lines, and then says what must be so:

    Its name is NAME.
    Its branch is dev/NAME.

NAME names the workspaces, the briefs and the directory of the driver's records, and the git service takes a push to a branch below `dev/` alone.
The driver's task has the label `driver`.
A line "Its base is BRANCH." puts the change on a branch of the remote in place of `main`.
A line "Its start is BRANCH." makes the worker repair the work of that branch.

## The realm

A driver runs in a realm that holds:

- the services `/s/git`, `/s/messages`, `/sys/realm`, `/sys/service` and `/sys/task`, and, when the team is to send telemetry, `/s/telemetry`;
- the gate, `/s/gate`, when the host serves it, with which the driver runs the tests that no realm of the team can run (`docs/reference/building.md`, "The work environment");
- the images `agent`, `work` and `base`, where `agent` leads to `localhost/sealab-work-agent:dev`, the agent image on the base for the work, with jj, git and Go (`docs/reference/install.md`, "The images");
  The realm of a track has the one image `dev` in their place;
- the volumes `src`, for the repository, the workspaces and the Go cache, and `trace`, which is the realm's own directory of the records, and the variable `GOCACHE=/vol/src/gocache`;
- the tethers `/deps/go` and `/deps/crates`, with which `go` and Cargo fetch from the public registries, and the variable `GOMODCACHE=/vol/src/gomodcache`, which keeps the Go modules (`docs/reference/agents.md`, "Go modules for a realm").

`localhost/sealab-agent:dev` holds neither jj nor git, and a team cannot work with it: `sealab realm show` of the realm above says where its word `agent` leads.

One realm serves one team at a time, because the driver names the two realms below it `work` and `review`.
It serves one team after another: see "The next team".
Teams that run side by side have a realm each.
The realm has the name of a line of work, and not of one change, so that the next change of that line uses it again.
From the host, in the checkout, this makes the realm of a track, `sealab/team/TRACK`, with its volume, its directory of the records and its clone (`docs/reference/building.md`, "The work environment"):

    nix run .#work-env -- TRACK

That realm has the one image `dev`, which takes the place of the words `agent`, `work` and `base`.
It holds the tethers `/deps/go` and `/deps/crates`, and the variable `GOMODCACHE`.

The bound of eight cores holds the track, its driver and every realm of its team to eight cores together, so the tests of one team leave the rest of the host free.
A realm without the tether builds from what its image and its volumes hold; with the images `agent` and `work`, leave out `GOMODCACHE` when its directory does not hold the modules.

An agent in a realm that holds those services, images and volumes makes the driver's realm below itself, and lends its own volumes, with a directory of its records that it makes first:

    mkdir -p /vol/trace/track
    sealab realm new track --bind /s/git --bind /s/messages --bind /sys/realm --bind /sys/service --bind /sys/task \
      --image agent --image work --image base \
      --volume src:src --volume trace/track:trace --env GOCACHE=/vol/src/gocache \
      --tether /deps/go --tether /deps/crates --env GOMODCACHE=/vol/src/gomodcache \
      --env GOPROXY=https://proxy.golang.org --env GOSUMDB=sum.golang.org --env GOPATH=/tmp/go \
      --workdir /vol/src

When the agent's realm holds `/s/gate`, add `--bind /s/gate`.

The driver then shares the agent's `/vol/src`.
The images `agent` and `work` set `GOPROXY=off`, and `GOMODCACHE` hides the modules that they hold, so a realm with these images and that `GOMODCACHE` needs the tether and the variables `GOPROXY`, `GOSUMDB` and `GOPATH` (`docs/reference/agents.md`, "Go modules for a realm").

The Go cache is a directory of the source volume, so it has the volume's life: the first build of a track fills it, in about 10 seconds, and it goes when the volume goes.
No cache is shared between two tracks.

A team shares the source and the cache whole, and that is a statement of trust: the reviewer runs the worker's code, with the cache for writing, so a wall there would close nothing.
The wall of a team is on the records and on the names that each realm holds.

The repository is a clone at `/vol/src/sealab`, a jj repository colocated with git.
A new volume holds none.
`nix run .#work-env -- TRACK` makes the clone of a track.
For another realm, make the clone once for a volume, with a task of the image `work`, which starts in `/vol/src`:

    sealab task run --realm REALM work -- \
      sh -c 'git clone sealab::s/git sealab && cd sealab && jj git init --colocate'

An agent whose `/vol/src` holds no clone makes it there with the same three commands.

## The start

A team starts as one agent does.
The task's text is `start.md` and then the change:

    sealab task run --detach --label driver --realm sealab/team/TRACK \
      --workdir /vol/src/sealab --env CLAUDE_CONFIG_DIR=/vol/trace/NAME-driver \
      dev -- claude "$(cat docs/team/start.md change.md)"

The task names the rules and `AGENTS.md` does not, because a sentence in the task serves every harness, and a harness reads its own instruction file.
The label needs no name of the track: the realm has it.
The driver starts in the clone, so its harness reads `AGENTS.md` there before the driver's first step.
The realm's own working directory stays `/vol/src`: a task's `--workdir` is the task's alone.
A start while the volume holds no clone is refused, with a message that names the path, and starts no task.

Watch the team, and read the driver's report when it has ended:

    sealab task list --follow --realm sealab/team/TRACK
    sealab task output driver --realm sealab/team/TRACK

The report begins with PASS, OPEN FINDINGS or NO BRANCH.
The branch is a proposal: the owner fetches it, runs the tests on the host, reads it, and merges it.

## The next team

A realm is for use again: the next team of the same line of work gets a clone and a Go cache that are filled.
This is so also when a team was stopped early and its change starts again.
The labels and the two realms of the last team are in the way, so remove them first, when no task runs there and the report is read:

    sealab realm remove sealab/team/TRACK/work
    sealab realm remove sealab/team/TRACK/review
    sealab task remove driver --realm sealab/team/TRACK

The workspaces of the last team stay in `/vol/src/ws`, each with the name of its change.
They are in the way only when the same change starts again.
`jj st` in a workspace takes its files into a commit, and then the workspace can go:

    sealab task run --realm sealab/team/TRACK dev -- sh -c \
      'for w in NAME NAME-review; do
         (cd /vol/src/ws/$w && jj st) && (cd /vol/src/sealab && jj workspace forget $w) && rm -r /vol/src/ws/$w
       done'

A team that reviewed with lenses has a workspace `NAME-review-LENS` for each lens in place of `NAME-review`: name each in the command.
A team that ended before its review has no workspace `NAME-review`, and the command then says so and ends with a status other than 0.
The bookmark of the change stays, and the next driver moves it.

## The end

The realms and the tasks of a team stay until somebody removes them.
When the line of work is done, `sealab realm remove sealab/team/TRACK` removes all of it, and `sealab volume remove --realm sealab/team src.TRACK` its volume.
