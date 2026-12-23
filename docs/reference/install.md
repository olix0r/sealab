# Install and uninstall

## Install

The host needs rootless podman with Quadlet, a systemd user manager, and Go of the version that `go.mod` names, or a later one.
Run every command from the repository root.
Run `loginctl enable-linger` once, before the first `systemctl --user start`.
It needs no root on a host with systemd's own policy.
Without it, the user manager ends at the last logout, with every task, and no unit starts at a boot before a login.

The build needs the network: Go fetches the modules of `go.mod`, and podman fetches a Debian image and Debian's packages.

```
CGO_ENABLED=0 go build -o bin/sealab ./cmd/sealab
cp images/base/sealab.py bin/sealab.py
podman build -t localhost/sealab:dev -f images/sealab/Containerfile bin
podman build --target lower -t localhost/sealab-base-lower:dev -f images/base/Containerfile bin
podman build -t localhost/sealab-base:dev -f images/base/Containerfile bin
mkdir -p ~/.config/containers/systemd
cp units/sealab-runner.container units/sealab-linker.container ~/.config/containers/systemd/
systemctl --user daemon-reload
systemctl --user start sealab-runner sealab-linker
```

The start of each of the two units comes back when that program serves, because both units have `Notify=true`.
The units and the image `localhost/sealab:dev` go together: a unit of this form over an older image fails after systemd's limit for a start, 90 seconds.
A Linker that has realms to bring back waits up to 30 seconds for the Runner (`restoreWait` in `internal/linker/record.go`), so start the two units in one command.

The directory `~/.config/containers/systemd` is Quadlet's directory for a user whose `XDG_CONFIG_HOME` is not set.

This is the whole core, and it runs a task:

```
bin/sealab realm bind --image base=localhost/sealab-base:dev
bin/sealab realm new first --image base
bin/sealab task run --realm first base -- echo hello
bin/sealab realm remove first
```

The first command gives the root the word `base` for the image, and a realm directly below the root takes an image by a word of the root (see `docs/reference/realms.md`, "The words of the root").
The directory of the host's services is empty, so the root holds the services `sealab.realm`, `sealab.task`, `sealab.volume` and `sealab.telemetry.facts` alone.

This document writes `bin/sealab`, and others write `sealab`: for that form, link the binary into a directory of your `PATH`, as `ln -s "$PWD/bin/sealab" ~/.local/bin/sealab` does.

### An agent with a model

An agent needs an inference service on the host and an image that holds its harness, the program that runs a model as an agent, such as Claude Code.
These commands stand on the core's, and the build of the agent image fetches the harnesses from the network.
The build needs the sha256 of the Codex package, whichever harness you run.
It is in the asset list of the release `rust-v0.172.0` of `openai/codex` on GitHub, for the asset `codex-package-x86_64-unknown-linux-musl.tar.zst`: put it in place of `SHA256` below (see "The images" for arm64).

```
CGO_ENABLED=0 go build -o bin/sealab-svc-anthropic ./cmd/sealab-svc-anthropic
cp /etc/ssl/certs/ca-certificates.crt bin/
podman build -t localhost/sealab-svc-anthropic:dev -f images/svc-anthropic/Containerfile bin
podman build --target claude -t localhost/sealab-claude:dev \
  --build-arg CODEX_SHA256_AMD64=SHA256 -f images/agent/Containerfile images/agent
```

Run the next command alone: it waits for the key. Paste the key, then press Enter.

```
sh demo/place-key.sh ~/.config/sealab/secrets/anthropic/key
```

```
bin/sealab host unit anthropic --image localhost/sealab-svc-anthropic:dev \
  --secret ~/.config/sealab/secrets/anthropic --network \
  > ~/.config/containers/systemd/sealab-svc-anthropic.container
systemctl --user daemon-reload
systemctl --user start sealab-svc-anthropic.service

bin/sealab realm bind --image claude=localhost/sealab-claude:dev
bin/sealab realm new reef --bind anthropic --image claude
bin/sealab task run --realm reef claude -- 'What can you reach from here?'
```

The agent's steps come on standard error and its answer on standard output, so a terminal shows the start of the answer twice.
Add `2>/dev/null` to see the answer alone.

The key is an API key of Anthropic or a token of `claude setup-token` (see `docs/reference/inference.md`, "The key file").
The key's directory has the mode 0700 and its file 0600, as `demo/place-key.sh` makes them.
The name of the service is your choice: this document says `anthropic`, and other documents say `main.anthropic`.
On this host, write `--bind anthropic` where another document writes `--bind anthropic=main.anthropic`.
The name of the secret's directory need not be the name of the service.
`docs/reference/services.md`, "A service of the host, from start to end" says what each command does, and how to remove the service.

### The other services

Build only the services that you want.
Each one is a binary and an image, and its own document says how to start it; the steps that start `sealab-svc-antigravity` and renew its login are in `docs/reference/inference.md`, "The Antigravity service", those that start `sealab-svc-jev` are in "The Jev service", and those that start `sealab-svc-tinker` are in "The Tinker service".

```
CGO_ENABLED=0 go build -o bin/sealab-svc-openai ./cmd/sealab-svc-openai
CGO_ENABLED=0 go build -o bin/sealab-svc-antigravity ./cmd/sealab-svc-antigravity
CGO_ENABLED=0 go build -o bin/sealab-svc-jev ./cmd/sealab-svc-jev
CGO_ENABLED=0 go build -o bin/sealab-svc-tinker ./cmd/sealab-svc-tinker
CGO_ENABLED=0 go build -o bin/sealab-svc-llama ./cmd/sealab-svc-llama
CGO_ENABLED=0 go build -o bin/sealab-svc-git ./cmd/sealab-svc-git
cp /etc/ssl/certs/ca-certificates.crt bin/
podman build -t localhost/sealab-svc-openai:dev -f images/svc-openai/Containerfile bin
podman build -t localhost/sealab-svc-antigravity:dev -f images/svc-antigravity/Containerfile bin
podman build -t localhost/sealab-svc-jev:dev -f images/svc-jev/Containerfile bin
podman build -t localhost/sealab-svc-tinker:dev -f images/svc-tinker/Containerfile bin
podman build -t localhost/sealab-svc-llama:dev -f images/svc-llama/Containerfile bin
podman build -t localhost/sealab-svc-git:dev -f images/svc-git/Containerfile bin
```

The telemetry service builds in another way, with cgo and a static C library: `docs/reference/telemetry.md`, "The build" and "The image and the unit" give its commands.

### The images

The base image is a build from the same binary (see `docs/reference/agents.md`, "The images").
Its stage `lower` is the base image without the binary, and the agent image, the image for the work and the Tinker image stand on it, as `localhost/sealab-base-lower:dev`.

Each task image copies `sealab` above its packages and tools.
Only the agent image adds a layer above it, for the skill.
`localhost/sealab:dev` and the base image take `sealab` from `bin`, and each other task image copies it from the base image.
The layers below the binary change seldom.
A build after a change of sealab's code alone makes one new layer of the binary's size in each image, and one of the skill, about 5 kB, in the agent image.
It keeps the packages, Go and the harnesses (Claude Code, the Codex CLI and the Antigravity CLI).
On one host, a build of the earlier images, one for each of two harnesses, made about 90 MB of new layers for six images.
Nobody has measured the agent image.
The module `sealab` for Python is in the stage `lower`, so a change of `images/base/sealab.py` makes anew each layer of each image that stands on that stage.
A change of a layer makes anew each layer that stands on it, so an image built on `localhost/sealab-base:dev` or on `localhost/sealab-work:dev` makes all of its own layers anew at each change of the code.

The agent image is layers on the stage `lower` of the base image, with the binary of the base image, so it needs both builds of the core (see `docs/reference/agents.md`, "The agent image").
Its build context is `images/agent`, which holds the programs that start the harnesses.
The sha256 of the release package of the Codex CLI is a build argument with no default: the build stops without it, for every tag.
The sum is in the release's asset list on GitHub, under the tag `rust-v0.172.0`, for the asset `codex-package-x86_64-unknown-linux-musl.tar.zst`.
For an arm64 host, give `CODEX_SHA256_ARM64`, the sha256 of `codex-package-aarch64-unknown-linux-musl.tar.zst`.

```
podman build -t localhost/sealab-agent:dev \
  --build-arg CODEX_SHA256_AMD64=SHA256 -f images/agent/Containerfile images/agent
for h in claude codex agy; do
  podman build --target $h -t localhost/sealab-$h:dev \
    --build-arg CODEX_SHA256_AMD64=SHA256 -f images/agent/Containerfile images/agent
done
```

The tags `claude`, `codex` and `agy` change the entry point alone, so the three builds after the first make no layer.
`sealab task run claude -- 'TASK'` runs a tag, and `sealab task run agent -- agy 'TASK'` runs the image.
The release of `agy` is pinned in the Containerfile, by version and sha512.
A host built the image and its three tags for amd64, and the four have the same layers.
Nobody has built them for arm64.

The image for the work is a build, on the stage `lower` of the base image (see `docs/reference/agents.md`, "The image for the work").
`demo/ectoslavia.sh` needs it, with the base image.
Its build context is a directory outside the repository, so that `go vet ./...` does not read the Go tree.
The context holds three things from the host:

- `jj`: the `jj` of the host's `PATH`, which must be a static binary.
- `go`: a copy of the host's Go tree, `go env GOROOT`.
  The host's Go must have the version that `go.mod` names, or a later one.
- `mod`: a module cache with the modules of `go.mod` alone, which `go mod download` fetches from the host's Go module proxy, `go env GOPROXY`.

```
CTX=$(mktemp -d)
cp "$(command -v jj)" $CTX/jj
cp -a "$(go env GOROOT)" $CTX/go
GOFLAGS=-modcacherw GOMODCACHE=$CTX/mod go mod download
podman build --target lower -t localhost/sealab-work-lower:dev -f images/work/Containerfile $CTX
podman build -t localhost/sealab-work:dev -f images/work/Containerfile $CTX
rm -rf $CTX
```

The build also fetches git, patch and the C compiler from Debian.
`-modcacherw` leaves the module cache writable, so that `rm` can remove it.
With the same files at the same paths, a build with a context made anew kept the layers of jj, Go and the modules, at new file times.
The stage `lower` holds all of the image but the binary, and the image's top layer copies the `sealab` of the base image.
Build it again after each build of the base image, and after a change of `go.mod`.

The image of an agent that works on sealab is a build of `images/agent` on the stage `lower` of the image for the work, with the same tags under the name `sealab-work-`:

```
podman build --build-arg BASE=localhost/sealab-work-lower:dev -t localhost/sealab-work-agent:dev \
  --build-arg CODEX_SHA256_AMD64=SHA256 -f images/agent/Containerfile images/agent
for h in claude codex agy; do
  podman build --build-arg BASE=localhost/sealab-work-lower:dev --target $h -t localhost/sealab-work-$h:dev \
    --build-arg CODEX_SHA256_AMD64=SHA256 -f images/agent/Containerfile images/agent
done
```

A host built an earlier image of Codex from a build file of its own, and the real Codex CLI ran in it with a stand-in for the realm.
A host ran a Codex agent of that build as a task in a realm, through `sealab-proxy` and the OpenAI service with an account login, against the provider's account backend: three calls, each answered 200 (see `docs/reference/inference.md`, "An account login").

Build each image again after the build that it stands on, and after each build of the base image, whose binary it holds.

`localhost/sealab:dev` holds only the static binary `sealab`.
`localhost/sealab-svc-anthropic:dev` holds the static binary `sealab-svc-anthropic` and the certificate authorities of the host that built it, for a daemon of a realm; the unit of a service of the host mounts the host's own over them.
On a host whose bundle of certificate authorities is at another path, copy that file to `bin/ca-certificates.crt`.
`localhost/sealab-svc-openai:dev` holds the static binary `sealab-svc-openai` and the certificate authorities, as `localhost/sealab-svc-anthropic:dev` does.
`localhost/sealab-svc-antigravity:dev` holds the static binary `sealab-svc-antigravity` and the certificate authorities, as `localhost/sealab-svc-anthropic:dev` does.
`localhost/sealab-svc-jev:dev` holds the static binary `sealab-svc-jev` and the certificate authorities of the host that built it, as `localhost/sealab-svc-anthropic:dev` does.
`localhost/sealab-svc-tinker:dev` holds the static binary `sealab-svc-tinker` and the certificate authorities, as `localhost/sealab-svc-anthropic:dev` does.
`localhost/sealab-svc-llama:dev` holds llama.cpp's server at `/opt/llama`, the CUDA run-time libraries that it loads, and the binary `sealab-svc-llama`.
It holds no model.
Its build fetches Ubuntu's packages and llama.cpp's source at one commit, which a sum checks.
On one host with 16 cores, the first build took about 8 minutes.
The first stage is about 7 GB, and the image is about 1 GB.
The build compiles CUDA for one GPU architecture, `CUDA_ARCH`, which is 86 by default: for another GPU, give `--build-arg CUDA_ARCH=NUMBER`.
A later build that changes only the binary takes seconds.
`localhost/sealab-svc-git:dev` holds the static binary `sealab-svc-git` on Debian 13 slim, with git and the client of SSH, which the build fetches from Debian.
The Runner's and the Linker's units use paths under `$XDG_RUNTIME_DIR/sealab` that are the same inside the container and on the host.

The Runner keeps what each task printed on standard output in `$XDG_STATE_HOME/sealab/output` (by default `~/.local/state/sealab/output`), which its unit makes with mode 0700 and mounts at the same path.
At its start, the Runner checks that the directory is a directory and not a link, that it belongs to the Runner's user and has mode 0700, and that its file system can free a range of a file with `FALLOC_FL_PUNCH_HOLE`.
When a check fails, the Runner does not start, and its log says why.
No task mounts it.
The directory must be on a disk.
On a tmpfs, such as `$XDG_RUNTIME_DIR`, the pages of a file count against the memory limit that binds the task that writes them, and every task has one, so a task that prints much is killed by its own output.
Each task has one file, `<id>` for its standard output, with mode 0600.
The Runner opens the file with `O_APPEND` and hands the descriptor to the task's unit, and systemd gives it to each command of the unit as its standard output.
podman's log driver `passthrough` hands it to the container, so the stream reaches its file in the order of its writes.
The task's standard error is a pipe, and the Runner starts the task's logger before the task: a second transient unit, `sealab-log-ID.service`, in the top slice.
The Runner runs `/usr/bin/journalctl` and the logger runs `/usr/bin/cat`, each at a fixed path; only `--podman` and `--systemd-cat` change a path of the Runner.
The logger runs `cat` with the pipe as its standard input and the journal as its standard output, with the task's id as its identifier and the priority `info`, and it takes no priority from a line.
It ends by itself when the pipe has no writer left, also when the task's unit failed to start.
An operator reads the log with `journalctl --user -t ID`, with the task's id.
For a task that `StartForeground` started, the Runner hands the unit three pipes: one for its standard input, one in place of `<id>` for its standard output, and one for its standard error.
The unit writes nothing to `<id>`: the Runner appends each part of the standard output to `<id>` itself, before it sends the part to the caller of `StartForeground` in an output frame, so `Output` gives it and the limit binds it as for any task.
The Runner writes each part of the standard error to the logger's pipe itself, before it sends the part in a log frame, so the journal holds the log and `Output` gives it as for any task.
The order between the two streams is lost: a parent that wants the lines of both in place does not get them.
With the runtime crun, podman gives the file to the container's user: the file of a task whose user is not root belongs to a sub-uid of the host user, and any task can change the mode of its own file.
systemd never opens the file by its path, so the owner and the mode of the file do not change how a task ends or stops.
The Runner reads and frees the file as root of podman's user namespace, in its container, where every sub-uid is mapped.
So nothing of a task's standard output reaches the journal.
The size of `<id>` is the count of every byte that the task printed on standard output.
One limit binds the file and the answer of the log, 1 MiB by default: `sealab runner --output-limit BYTES` changes the figure.
`<id>` is the task's result, and keeps its first bytes: the Runner frees whole blocks beyond the kept prefix with `FALLOC_FL_PUNCH_HOLE` and counts the bytes as dropped, so that a result is whole or known to be cut.
The log is the task's standard error in the journal, and `Output` of `stderr` gives its end: the last lines that fit in the limit.
With a `lines` above 0, it gives at most that many last lines, so that `task list` reads one line of each log and not the whole end; a `lines` of 0 sets no bound on lines.
The Runner reads them with `journalctl --user --output=json --all --quiet --reverse`, which it runs as a unit on the host, with the match `_SYSTEMD_USER_UNIT=` and the logger's unit name.
The match is exact: `journalctl -u` also matches a field that any process of the user can set.
A log is lines: a blank line and a `\r` at a line's end do not come back, and a line above the journal's bound comes in parts that the Runner joins.
The journal can drop lines when the tasks of the host print fast: its rate limit is one for all tasks of the host's user, and nothing tells a caller.
The journal outlives the task: after the task's removal `Output` answers `not_found`, and the operator can still read the entries.
A Runner with a larger limit than the one that freed a file keeps no byte of a hole: the kept prefix of `<id>` ends at its first hole.
A write to the directory wakes the Runner, which frees within about 1 ms, and it also looks every 50 ms.
While a task prints fast, its file holds at most the limit, 256 KiB of slack, one block, and what the task writes in about 1 ms; a task that printed 50 MiB at about 1 GB/s held at most 2 MiB on the disk.
A Runner that is down loses no byte and stops no task, and the file grows on the disk until it starts again.
A task that prints fast on standard output while the Runner is down can fill the disk: this is a known limit of the design.
It keeps nothing of this in memory: after a restart it goes on from the file.
A follow of `Output` of standard output reads the file as it grows, and ends when the task's unit has ended and the follow has read it to the limit.
It sends the bytes that the Runner keeps when the follow starts, from the byte that `from` names when the call has one, and each byte after, and no byte at or past the limit.
A follow of standard output past the limit moves no byte until the task ends.
A follow of standard error sends the end of the log, and then reads the journal with `journalctl --follow --synchronize-on-exit=yes` after the newest entry that it sent, and sends each entry as it comes.
When the task has ended, the Runner stops that unit, reads its output to the end, and ends the answer cleanly.
Any other end of the read cuts the answer.
A line that the logger has not yet written when that stop comes is missing from the follow, and not from the journal.
All the followers of one task, of both streams, share one check of the task's end.
The check belongs to the task's id and to the identity of its file `<id>`, so that an id that comes back gets a check of its own while a follower of the removed task holds on.
A follow of standard output holds back nothing: the Runner never frees a byte of it below the limit, and a task never waits for a reader.
A follow promises an exact output for a task that only appends to its output.
A task that truncates its file below a size that a follow knew cuts the follow, as the Runner counts a truncation as a cut elsewhere: a shrink that the follow sees is a cut.
A task that truncates and writes again between two looks of a follow is not seen.
A stop of the Runner cuts each follow at once: a follow checks for the stop between two parts that it sends, and before it ends cleanly, and the stop ends a write that is blocked by a deadline on it, so that a follower that reads nothing does not hold the stop.
A new follow after a start of the Runner serves the kept bytes, from the byte that its `from` names.
The name of the file goes when the task is removed; a follower that has the file open keeps its blocks until its follow ends.
After its start, the Runner removes each file whose task is gone, once it has a listing of the tasks that no reload of systemd overlapped: during a reload, a task that runs is missing from a listing for a while.
A file that the removal cannot remove is tried again at each pass, and until it is gone, `Start` refuses its id.
A task's stop commands (`podman rm`) run under `systemd-cat`, so that their warning and the container's name go to the journal, as `sealab-stop`, and not into the task's output.
`sealab runner --systemd-cat PATH` names it, and the default is `/usr/bin/systemd-cat`.
The Runner gives each task its directory, `$XDG_RUNTIME_DIR/sealab/realms/<id>`, and podman reads that path on the host.
The Runner's unit mounts the realms directory read-only, so that the Runner can check that a realm directory is a directory and not a link.
It mounts the cgroup tree of your user manager read-only too, at `/run/cgroup`, where the Runner reads the memory of a task and of a realm.
The realms directory has mode 0700, and the Linker sets that mode when it starts.
This mode alone keeps another host user from a realm.
Each task's directory has mode 0711 and its socket has mode 0666, so that a process that is not root in its container can connect.
Every process in a task therefore holds the task's socket.
The Linker keeps one record for each realm and each task in `$XDG_STATE_HOME/sealab/state` (by default `~/.local/state/sealab/state`), which its unit makes with mode 0700 and mounts at the same path, and which no task mounts.
The directory must be on a disk: a realm comes back from its record after a reboot (see `docs/reference/tasks.md`, "A reboot").
A record holds the parent, the realm's name or the task's label, the names and what each is bound to, the limits, and a realm's image words and their sources, and a realm's volumes, the names of the volumes that it owns, its environment and working directory; a new task record holds the full image name and the word its caller gave, and a record from an earlier Linker can lack the word; a task's record also holds whether it holds the names of what it runs in, and the time of its end.
The Linker syncs each record to the disk, the file and then the directory, before the call that wrote it answers, and syncs the directory after the removal of a record.
A record is written once its rename is in place, because the next Linker reads that record: a sync of the directory that fails after the rename fails no call, and the journal says that a crash of the host can bring back the record before it.
When it starts, it rebuilds its realms and tasks from these records, so a restart of the Linker ends no realm and no task, except that a task of `task run` without `--detach` ends with its call.
It serves each task as soon as it rebuilds it, and until the rebuild is whole, every call of `sealab.realm`, `sealab.task` and `sealab.volume` answers `unavailable`, "sealab is restarting".
During a rebuild, `task wait` retries Wait, a plain `task output` retries an Output request that answers `unavailable` for about ten seconds, and a follow asks again after a cut.
After it copies both streams, `task output` calls `Show` to learn whether the Runner cut the result, and asks again after `unavailable` in the same way; any other error of that call is the command's error.
`task run` does not send its call again: after a restart of the Linker, it ends with `unavailable`.

The Linker caps the live realms and tasks and the starts in flight: `sealab linker --max-realms` (default 128) and `--max-starts` (default 8).
`--max-realms` is at most 511, because the Runner lists at most 1023 tasks in one answer, and the host holds 512 ended tasks; a Linker with a greater cap does not start.
`--max-starts` has no such bound.
A `New`, a `Run` or a `Spawn` past a cap gets `unavailable`, and the message names the cap and its value.
Each realm counts, and so does each task that is starting or running.
A task that ended and stays does not count: the host holds at most 512 ended tasks, and a realm or a task at most 64 of its own (see `docs/reference/tasks.md`, "A task's end").
The removal of a task, also of one that ended, counts until the Runner confirms it.

The Linker also bounds the open connections to each realm socket: `--max-connections` (default 256).
The bound is the same for every realm, the root's included, and each realm's connections count apart.
A connection above the bound gets `unavailable` and is closed, and another realm's socket still answers.
The Linker writes one line "connections refused" each time a socket reaches its bound.
The Linker also bounds the open calls of a socket, on all its connections, at 256, and one HTTP/2 connection carries at most 100 calls at once.
A call above the bound gets `unavailable`.
The Linker writes one line "calls refused" each time a socket reaches that bound.
The unit passes none of the three flags, so the defaults hold.

Check that the components run:

```
bin/sealab service list
bin/sealab realm list
```

The first command prints a table of the root's services, each with its protocol and its endpoints: `sealab.realm`, `sealab.task`, `sealab.volume`, `sealab.telemetry.facts`, which has no endpoint, and each service of the host.
`sealab volume list` lists the volumes that the host offers, with `-` under `OWNER`, and it prints only its header on a new host.
When the host has made no realm, `sealab realm list` prints only the header `REALM  ID  HOLDS  RUNNING  ENDED`.
`bin/sealab service describe sealab.task` lists the endpoints of one service, each with the first sentence of its description, and `bin/sealab service describe sealab.task/Spawn` shows how to call one endpoint: its input, its output and examples.

In these examples, `daftpunk` stands for a realm that you made, and `example.Service` below for a service with an endpoint that has no schemas.
`service call` takes its input as `KEY=VALUE` pairs or as a whole JSON body:

```
bin/sealab service call sealab.realm/Show realm=daftpunk
bin/sealab service call sealab.realm/Show '{"realm":"daftpunk"}'
bin/sealab service call sealab.realm/Show @body.json
echo '{"realm":"daftpunk"}' | bin/sealab service call sealab.realm/Show -
```

`KEY=VALUE` pairs are typed by the endpoint's input schema: `KEY=a KEY=b` for a list, and `KEY.NAME=VALUE` for an object of strings, such as `bind.anthropic=main.anthropic`.
An argument that starts with `{` or `@`, or is a lone `-`, is a whole JSON body, and a body cannot be mixed with pairs.
`call` reads the service's description first, to learn the endpoint's input.
When `sealab service call` checks `KEY=VALUE` pairs, it names an unknown member, a missing required member, or a member whose value has the wrong type, and prints the command's usage in text mode.
`sealab service describe SERVICE/ENDPOINT` gives the endpoint's input.
`call` indents its answer with two spaces on a terminal and prints one line otherwise, and an answer ends with a newline.
It refuses a body or an answer above 16 MiB.
With `--json`, `list`, `describe` and `call` print the socket's answer as it came, for `jq`.
On the host, `--realm NAME` answers for a realm that the caller made: `service list --realm` lists the realm's names, `describe --realm` shows what a name leads to, and `call --realm` finds what the name leads to in that realm at the moment of the call, and calls that as the caller.
A name that a daemon serves or that is inward leads to no service of the host: `list --realm` and `describe --realm` read its description from the server, and `call --realm` refuses it, and says to run the command in a task of the realm.
A name that leads to a name that the root binds is called as one that leads to a service of the host.
A call with `--realm` of `sealab.realm`, `sealab.task` or `sealab.volume` is refused: each answers about its caller.
Call `sealab.realm`, `sealab.task` and `sealab.volume` without `--realm` and give the input that the endpoint describes, with the member `realm` where it has one.

An endpoint without schemas carries another format, which its description names.
`service describe SERVICE/ENDPOINT` shows it with its description.
`service call` sends its body as it is, whole as an argument, from a file or from standard input, or sends no body, and copies the answer to standard output as it arrives:

```
bin/sealab service call example.Service/Raw '{"text":"hi"}'
bin/sealab service call example.Service/Raw @request.json > answer
bin/sealab service call example.Service/Raw - < request.json
bin/sealab service call example.Service/Raw
```

Neither the body nor the answer has a limit, and the command holds neither.
An answer other than 200 is copied too, and the command exits with status 1.
An answer other than 200 in the shape of an error (`docs/realm-contract.md`, "Errors") is not copied: the command prints it on standard error, whether the Linker or the service wrote it.

The Linker states the caller's realm path in the header `Sealab-Realm` of each request that it forwards, and the root realm's path is `/`.
A service refuses a request without exactly one such header, so a direct call to the Runner's socket must give one.
No realm reaches the Runner's services, the host's socket included: only the operator, on the Runner's own socket:

```
curl -s --unix-socket $XDG_RUNTIME_DIR/sealab/runner/runner.sock -H 'Sealab-Realm: /' -d '{}' http://sealab/sealab.runner.Read/List
```

Whatever can reach a service's socket can state any realm path.

### The words of the images

A realm directly below the root takes an image by a word of the root.
Give the root a word for each image that you built, once:

```
bin/sealab realm bind --image base=localhost/sealab-base:dev \
  --image agent=localhost/sealab-agent:dev --image claude=localhost/sealab-claude:dev \
  --image codex=localhost/sealab-codex:dev --image agy=localhost/sealab-agy:dev \
  --image work=localhost/sealab-work:dev
bin/sealab realm show
```

The second command prints the words of the root with their sources.
The examples of the other documents take these words, as in `sealab realm new dev --image base`.
The words stay after a restart and a reboot, and a build of an image under the same name needs no new command.
`docs/reference/realms.md`, "The words of the root", says how a word gets a new source and how it goes.

## Stop and uninstall

A stop of the Linker ends no realm and no task, but for a task of `task run` without `--detach`, which ends with its call.
Remove each realm first, while the Linker runs: `bin/sealab realm list` lists them, and `bin/sealab realm remove NAME` stops every task in a realm and in every realm below it, and removes them.
A removal is recorded before it acts: one that cannot be recorded answers `internal`, and nothing changes.
When the stops do not land in time, the removal goes on, and a later Linker finishes one that an earlier one left.

```
systemctl --user stop sealab-svc-anthropic.service
rm ~/.config/containers/systemd/sealab-svc-anthropic.container
systemctl --user stop sealab-linker sealab-runner
rm ~/.config/containers/systemd/sealab-runner.container ~/.config/containers/systemd/sealab-linker.container
systemctl --user daemon-reload
rm -rf $XDG_RUNTIME_DIR/sealab ${XDG_STATE_HOME:-$HOME/.local/state}/sealab/output ${XDG_STATE_HOME:-$HOME/.local/state}/sealab/state
```

The first two lines stop and remove one service of the host; do the same for each, with its own name.
The units are the operator's, so sealab removes none of them, and none of the operator's volumes.
A volume that a realm owns goes with `sealab realm remove` of its realm; after the uninstall, `podman volume ls --filter label=sealab.realm` lists the ones that are left, which `podman volume rm` removes.
The secrets stay, and so do the images and the state of each service with `--state`, in `${XDG_STATE_HOME:-$HOME/.local/state}/sealab/services/NAME`.
Remove by hand what no later install needs.

A task that is still live is a unit named for its realm path, such as `sealab-realm-<id>-<id>.service`, in the slice `sealab-realm-<id>-<id>.slice`, and its container is `sealab-task-<id>`.
A realm is a slice alone, and `sealab realm remove` of its name stops it with every task in it.
Every realm's slice is below `sealab-realm.slice`, which is below `sealab.slice`.
After the uninstall, these commands stop every task and forget the tasks that failed:

```
systemctl --user stop sealab.slice
systemctl --user reset-failed 'sealab-realm*'
```

Check that nothing remains:

```
systemctl --user list-units --all 'sealab-*' 'sealab.slice'
podman ps -a
```
