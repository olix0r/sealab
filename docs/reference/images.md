# A task of an image of your own

With the Runner's `--sealab-image` flag, a task runs any Linux image for the host's processor unchanged, except those noted in "What runs", "The user", and "The mount and the variables".
The Runner mounts the `sealab` image read-only into each task, with its programs on the `PATH`.
The task's image does not need any part of sealab.
Without the flag, the image contains sealab itself, as `images/base` does.

## Turn it on

The flag takes the full name of the `sealab` image in host storage, which the "Install" section of `docs/reference/install.md` builds as `localhost/sealab:dev`.
`sealab host install` writes this flag into the Runner's unit, specifying the release image by its digest.
Skip this step on a host set up with `sealab host install`, because the next `sealab host install` refuses a unit file that you changed.
Add `--sealab-image localhost/sealab:dev` to the `Exec=` line in `~/.config/containers/systemd/sealab-runner.container`.
Then restart the Runner:

```
systemctl --user daemon-reload
systemctl --user restart sealab-runner
```

The Runner looks up the image ID when it starts and does not start if the host does not have the image.
Each task uses that image ID until the Runner restarts, so restart the Runner after you rebuild the image.
A running task keeps its copy even after a rebuild and prune.
With the Nix module, set `services.sealab.sealabImage = true;` instead (`docs/reference/install.md`, "Install with Nix").

## What an image must bring

| For this job | What the image must include |
|---|---|
| Its own static program | Nothing. It does not need a shell, `/tmp`, or a user entry. |
| Calling a model or another realm service | Nothing. Calls use the realm's socket without TLS. |
| Making an outbound TLS connection through a network or tether | Nothing for programs that read `SSL_CERT_FILE` or `GIT_SSL_CAINFO`, because the task has the host's certificates ("The certificates of the host"). Otherwise, its own certificates. |
| `git clone sealab::NAME` | git 2.39 or later. |
| An agent | The harness, its C library or a musl build, a shell, and the tools it uses, such as git. Claude Code asks for bash or zsh. |

To run an agent in a public image, write your own Containerfile, no line of which names sealab:

```
FROM docker.io/library/node:22-slim
RUN apt-get update && apt-get install -y --no-install-recommends git && npm install -g @anthropic-ai/claude-code && userdel --remove node && useradd --create-home --uid 1000 agent
USER agent
```

Installing a harness on `PATH` by any other method, such as a dev container Feature, works the same way.
Claude Code ran in an image built by `devcontainer build` with the `claude-code` Feature, and `agy` ran in `node:22-slim`.
No one ran Codex in this kind of image.

The `node` image includes a `node` user with UID 1000.
The example removes that user so `agent` gets UID 1000, matching the base image's user ("The user").

## What runs

The task runs the image's entry point followed by the arguments after `--`, or followed by the image's own command if you do not pass arguments.
No program of sealab stands in front of it.
podman's `--init` is process 1 (PID 1) of every task, with and without the mount.
It is `catatonit` of the host: it starts that command, passes each signal on to it, reaps every process that the task leaves, and ends with the command's status, or 128 plus the number of the signal that ended it.
If the program is not found or cannot start, the task exits with status 1, and its log has a line such as `ERROR (catatonit:363): failed to exec pid1: No such file or directory`.
Where the entry point is `sealab-proxy` or `sealab proxy`, the proxy looks for the program that it runs: the task then exits with status 127 if that program is not found, or 126 if it cannot start, and its log has a line of the proxy.
If an image defines neither an entry point nor a command and you do not pass arguments, starting the task fails with `invalid_argument`: `the image names no command: give one after --`.

`catatonit` starts that command with SIGTSTP, SIGTTIN, and SIGTTOU blocked, and a program inherits that from the one that starts it.
So a program that makes a terminal in a task and runs `bash` there, with no harness front and no proxy of sealab above it, has jobs that Ctrl-Z does not stop.
The fronts, `sealab-proxy`, and `sealab proxy` unblock the three for what they run (`docs/reference/agents.md`, "The addresses of a front").

A stop sends the program the image's `STOPSIGNAL`, or SIGTERM when the image names none.
A program with no handler for the signal ends at once.
When the caller of an attached task leaves, `sealab-tether` sends SIGTERM, whatever the image names.

If the first word of the entry point has the base name `sealab-proxy`, as in an image built for an earlier sealab, the task runs the mounted proxy in place of that word and keeps the entry point's other words (`docs/reference/agents.md`, "The proxy").

An image whose program must run as PID 1, such as one using s6, does not run.
Give it a different entry point.

A task has no address of a provider or of telemetry unless a program of it serves one: a harness front, `sealab-proxy`, or `sealab proxy` (`docs/reference/agents.md`, "The proxy").

## The user

The task runs as the first user specified in this order:

1. The image's `USER`, if it is not root.
   An omitted `USER`, `0`, or `root` (with or without a group) all mean root.
2. The last `remoteUser` in the image's `devcontainer.metadata` label, or the last `containerUser` if `remoteUser` is absent.
3. Root.

If an image's `USER` is root and its `devcontainer.metadata` label either is neither an object nor an array of objects or specifies a non-string user, starting the task fails with `invalid_argument`.
To run as root on a base image whose label names another user, set the label to `[]`.

sealab does not add entries to `/etc/passwd`.
If the image does not define the UID, `HOME` is empty, `whoami` reports `unknown uid`, and Node's `os.userInfo()` throws an error.
Create the user in the image, as shown in the Containerfile above: `RUN useradd --create-home NAME` and `USER NAME`.
A bare `USER 1000:1000` is right only if the image already defines that UID.
If the image does not define the named user, the task fails to start.

Root in a task is the host user with no capabilities.
Root cannot write to a mode 0644 file owned by UID 1000, and UID 1000 cannot write to a mode 0644 file owned by root.
Images that write to the same volume therefore need the same UID.
Claude Code refuses to run as root when its front passes `--dangerously-skip-permissions`.
The front sets `IS_SANDBOX=1` for UID 0 to lift that refusal, but no vendor documentation guarantees that variable.
Run Claude Code as a non-root user.

## The mount and the variables

A task has the `sealab` image mounted read-only at `/run/sealab-bin`, hiding anything the task's image has at that path.
That mount contains `sealab`, its alternate names (`sealab-proxy`, `git-remote-sealab`, `claude`, `codex`, `agy`, and `sealab-claude-inbox`), the `sealab` Python module, and `sealab-agy-login`.
`/run/sealab-bin` comes first in the task's `PATH`, and `/run/sealab-bin/python` comes first in its `PYTHONPATH`.
Each precedes the existing value from the task or realm, or if unset, from the image, or otherwise podman's default.

A Debian login shell resets `PATH`, which drops `sealab` and the image's own `ENV PATH`.
The `claude` and `codex` fronts repair this for their harnesses, while `agy` preserves `PATH` (`docs/reference/agents.md`, "The fronts").
`/run/sealab-bin/sealab` works in every shell.

For each environment variable, the task takes precedence, then the realm, then the image, and finally a harness front, which sets only unset variables.
As a result, an image that sets `ANTHROPIC_BASE_URL` directs Claude Code to that address.

The task's root filesystem is read-only, so nothing can write to the home directory.
Use `CLAUDE_CONFIG_DIR`, `CODEX_HOME`, and `AGY_HOME` to point to a volume for persistent records.

A realm or task cannot set a `WORKDIR` under `/run`.
An image whose `WORKDIR` is under `/run/sealab-bin` fails with `invalid_argument` unless the task or realm sets `--workdir`.

## The certificates of the host

A task with a network or tethers has the host's certificate authority (CA) bundle as a single read-only file at `/run/sealab-certs/ca-certificates.crt`.
A task with neither a network nor tethers does not receive that file or the certificate environment variables.
This applies with and without `--sealab-image`.

When a task has that file, the Runner sets `SSL_CERT_FILE` (read by Go and OpenSSL) and `GIT_SSL_CAINFO` (read by git) to its path.
It sets neither where the task, the realm, or the image sets it, also to an empty value.

The task then trusts the same CAs as its host, including a company's private CA, and can read that CA's name.
A program that reads either variable uses the host's bundle instead of its default certificate file.
Go, OpenSSL, and Debian's git also read a certificate directory (`/etc/ssl/certs` by default on Debian), so they still trust a CA that `update-ca-certificates` added to the image.
`GIT_SSL_CAINFO` also overrides git's `http.sslCAInfo` setting.
To trust its own CA from another location, an image sets both variables to its own bundle with `ENV`.
Programs with their own certificate list, such as Node, Python's `certifi`, or Java, do not read these variables.

The Runner reads the bundle path from `--ca-file PATH`, which defaults to `/etc/ssl/certs/ca-certificates.crt`.
If your host stores its bundle at a different path, add `--ca-file PATH` to the `Exec=` line in `~/.config/containers/systemd/sealab-runner.container` and restart the Runner.
Setting `--ca-file=` disables all of this.
On a host set up with `sealab host install`, the next `sealab host install` refuses a unit file that you changed.
Remove the unit file before running `sealab host install`, and add the flag again afterward.
With the Nix module, set `services.sealab.caFile` instead (`docs/reference/install.md`, "Install with Nix").
If no file exists at that path, tasks start without the bundle, and the Runner logs that once when it starts.
Each task gets the file as it exists when the task starts.
A running task keeps the file it started with when the host replaces the bundle with a rename (as `update-ca-certificates` does), and sees the new content when the host writes into the file in place.

## Dev containers

Images created by `devcontainer build` run in sealab.
sealab uses the user from the `devcontainer.metadata` label, `containerEnv` (which `devcontainer build` writes as `ENV`), and the Features as a way to install a harness.
sealab does not read `devcontainer.json`.
These properties have no effect: `privileged`, `capAdd`, `securityOpt`, `mounts`, `remoteEnv`, and lifecycle commands such as `postCreateCommand`.
Put those steps in the image, or leave them to the agent.

## An image for the git service

A realm's daemon running the git service is a task, so its image does not need any part of sealab either (`docs/reference/git.md`, "The git service").
The image needs git, the SSH client, and the static program `sealab-svc-git`.
Get `sealab-svc-git` from the release files in `sealab-svc-git-VERSION-linux-amd64.tar.gz` (where VERSION is a value such as `v0.2.0`), or build it with `CGO_ENABLED=0 go build ./cmd/sealab-svc-git`.
Put the program in an empty directory alongside this `Containerfile`:

```
FROM docker.io/library/debian:trixie-slim
RUN apt-get update && apt-get install -y --no-install-recommends git openssh-client
COPY sealab-svc-git /usr/local/bin/sealab-svc-git
ENV TMPDIR=/tmp
ENTRYPOINT ["/usr/local/bin/sealab-svc-git"]
```

Then run `podman build -t localhost/sealab-svc-git:dev .` in that directory.
The image does not specify a user, so the service runs as root, which is the host user.
