# A task of an image of your own

With the Runner's flag `--sealab-image`, a task runs any Linux image for the processor of the host, unchanged, except those that "What runs", "The user" and "The mount and the variables" name.
The Runner mounts the image `sealab` into each task, read-only, and the proxy there starts the program of the task's image.
The task's image needs no part of sealab.
Without the flag, an image holds sealab itself, as `images/base` does.

## Turn it on

The flag takes the full name of the image `sealab` in the host's storage, which "Install" of `docs/reference/install.md` builds as `localhost/sealab:dev`.
`sealab host install` writes this flag into the Runner's unit, with the image of the release by its digest.
Skip this step on a host that it installed: the next `sealab host install` refuses a unit file that you changed.
Add `--sealab-image localhost/sealab:dev` to the line `Exec=` of `~/.config/containers/systemd/sealab-runner.container`.
Then start the Runner again:

```
systemctl --user daemon-reload
systemctl --user restart sealab-runner
```

The Runner finds the id of the image at its start, and does not start when the host lacks the image.
Each task gets that id until the Runner starts again, so restart the Runner after each new build of the image.
A task that runs keeps its copy, also after a new build and a prune.
With the module of Nix, set `services.sealab.sealabImage = true;` instead (`docs/reference/install.md`, "Install with Nix").

## What an image must bring

| For this job | The image brings |
|---|---|
| Its own static program | Nothing: no shell, no `/tmp`, no entry for its user. |
| A call to a model or to another service of the realm | Nothing. The call goes through the realm's socket, without TLS. |
| A TLS connection to the outside, through a network or a tether | Nothing, for a program that reads `SSL_CERT_FILE` or `GIT_SSL_CAINFO`: the task has the certificates of the host ("The certificates of the host"). Else certificates of its own. |
| `git clone sealab::NAME` | git 2.39 or later. |
| An agent | The harness, its C library or its build for musl, a shell, and the tools that it uses, such as git. Claude Code asks for bash or zsh. |

An agent in a public image takes a Containerfile of your own, and no line of it names sealab:

```
FROM docker.io/library/node:22-slim
RUN apt-get update && apt-get install -y --no-install-recommends git && npm install -g @anthropic-ai/claude-code && userdel --remove node && useradd --create-home --uid 1000 agent
USER agent
```

A harness that any other way puts on `PATH`, such as a Feature of a dev container, does the same.
Claude Code ran in an image of `devcontainer build` with the Feature `claude-code`, and `agy` in `node:22-slim`.
No one ran Codex in an image of this kind.

The image `node` has a user `node` with uid 1000.
The example removes that user, so `agent` has uid 1000, as the user of the base image does ("The user").

## What runs

The command is the image's entry point, then the arguments after `--`, or the image's own command when there are none.
The proxy of the mount runs it (`docs/reference/agents.md`, "The proxy"): it is process 1.
An entry point whose first word has the base name `sealab-proxy` keeps its other words and gets the proxy of the mount.
A start of an image that names no entry point and no command, with no arguments, gets `invalid_argument`: `the image names no command: give one after --`.

The Runner gives the proxy the image's `STOPSIGNAL`, and the proxy sends it to the program when the task stops.

An image whose program must be process 1, such as one with s6, does not run.
Give it another entry point.

The proxy holds `127.0.0.1:4318` in a realm with telemetry, and `127.0.0.1:11811`, `11812` and `11813` in a realm with the kinds `openai`, `antigravity` and `tinker`.
A program of the image cannot listen there.

## The user

The first of these that names a user is the user of the task:

1. The image's `USER`, when it is not root.
   Root is no `USER`, `0` or `root`, with or without a group.
2. The last `remoteUser` in the label `devcontainer.metadata` of the image, and with none, the last `containerUser`.
3. Root.

The start of an image whose `USER` is root and whose label is no array of objects and no object, or names a user that is no string, gets `invalid_argument`.
Set the label to `[]` to run as root on a base whose label names another user.

sealab adds no entry to `/etc/passwd`.
A uid that the image does not know has an empty `HOME`, `whoami` says `unknown uid`, and `os.userInfo()` of node throws.
So make the user in the image, as the Containerfile above does: `RUN useradd --create-home NAME` and `USER NAME`.
A bare `USER 1000:1000` is right only where the image has that uid.
A name that the image lacks fails the start.

Root in a task is the user of the host, with no capability.
It cannot write a file of uid 1000 of mode 0644, and uid 1000 cannot write a file of root of that mode.
So the images that write one volume need one uid.
Claude Code refuses root with the flag `--dangerously-skip-permissions` of its front.
The front sets `IS_SANDBOX=1` for uid 0, which lifts the refusal, but no document of the vendor promises that name.
Give Claude Code a user that is not root.

## The mount and the variables

A task has the image `sealab` at `/run/sealab-bin`, read-only, which hides what the image has there.
It holds `sealab`, its names `sealab-proxy`, `git-remote-sealab`, `claude`, `codex`, `agy` and `sealab-claude-inbox`, the module `sealab` for Python, and `sealab-agy-login`.
`/run/sealab-bin` comes first on the `PATH` of the task, and `/run/sealab-bin/python` first on its `PYTHONPATH`.
Each stands before the value of the task or the realm, else of the image, else of podman's default.

A login shell of Debian sets `PATH` anew, and then loses `sealab` and the image's own `ENV PATH`.
The fronts of `claude` and `codex` repair this for their harness, and `agy` keeps the `PATH` (`docs/reference/agents.md`, "The fronts").
`/run/sealab-bin/sealab` works in every shell.

For each variable the task wins, then the realm, then the image, then the front of a harness, which sets only what is absent.
So an image that sets `ANTHROPIC_BASE_URL` sends Claude Code there.

The root of the task is read-only, so nothing writes in the home.
`CLAUDE_CONFIG_DIR`, `CODEX_HOME` and `AGY_HOME` name a volume for a record that stays.

A realm or a task gives no `WORKDIR` below `/run`.
An image's `WORKDIR` below `/run/sealab-bin` gets `invalid_argument`, unless the task or its realm gives a `--workdir`.

## The certificates of the host

A task with a network or with tethers has the host's bundle of certificate authorities, one file, read-only, at `/run/sealab-certs/ca-certificates.crt`.
A task with neither has no such file and no variable.
This holds with and without `--sealab-image`.

`sealab-proxy` sets `SSL_CERT_FILE`, which Go and OpenSSL read, and `GIT_SSL_CAINFO`, which git reads, for the program that it starts, when the file is there.
A variable that the image or the task sets stays as it is, also an empty one.
A container that runs without the proxy has the file and no variable.

The task then trusts whom its host trusts, also a private authority of a company, and it can read that authority's name.
A program that reads one of the two variables takes the host's file in place of the file that it reads by default.
Go, OpenSSL and Debian's git also read a directory of certificates, by default `/etc/ssl/certs` on Debian, so they still trust an authority that `update-ca-certificates` added to the image.
`GIT_SSL_CAINFO` also wins over git's setting `http.sslCAInfo`.
An image that trusts an authority of its own from another place names its own bundle in both variables with `ENV`.
A program with a list of its own, such as Node, Python's `certifi` or Java, does not read these variables.

The Runner takes the file from the flag `--ca-file PATH`, by default `/etc/ssl/certs/ca-certificates.crt`.
On a host whose bundle is at another path, add `--ca-file PATH` to the line `Exec=` of `~/.config/containers/systemd/sealab-runner.container`, and start the Runner again.
`--ca-file=` turns all of this off.
On a host of `sealab host install`, the next run of that command refuses the unit file that you changed.
Remove the file before that run, and add the flag again after it.
With the module of Nix, set `services.sealab.caFile` instead (`docs/reference/install.md`, "Install with Nix").
With no file at the path, a task starts without it, and the Runner logs that once at its own start.
Each start takes the file as it is then.
A task that runs keeps the file that it started with when the host replaces the bundle by a rename, as `update-ca-certificates` does, and sees the new content when the host writes into the file.

## Dev containers

The images of `devcontainer build` run.
sealab takes the user from the label, `containerEnv`, which `devcontainer build` writes as `ENV`, and the Features as a way to install a harness.
It reads no `devcontainer.json`.
These members have no effect: `privileged`, `capAdd`, `securityOpt`, `mounts`, `remoteEnv`, and the lifecycle commands, such as `postCreateCommand`.
Put such a step in the image, or leave it to the agent.

## An image for the git service

A daemon of a realm that runs the git service is a task, so it needs no part of sealab either (`docs/reference/git.md`, "The git service").
The image needs git, the client of SSH and the static program `sealab-svc-git`.
Take the program from the files of the release, in `sealab-svc-git-VERSION-linux-amd64.tar.gz`, where VERSION is such as `v0.2.0`, or build it with `CGO_ENABLED=0 go build ./cmd/sealab-svc-git`.
Put it in an empty directory with this file, `Containerfile`:

```
FROM docker.io/library/debian:trixie-slim
RUN apt-get update && apt-get install -y --no-install-recommends git openssh-client
COPY sealab-svc-git /usr/local/bin/sealab-svc-git
ENV TMPDIR=/tmp
ENTRYPOINT ["/usr/local/bin/sealab-svc-git"]
```

Then run `podman build -t localhost/sealab-svc-git:dev .` in that directory.
The image names no user, so the service runs as root, which is the user of the host.
