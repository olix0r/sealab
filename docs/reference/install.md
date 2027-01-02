# Install and uninstall

## What the host needs

- Linux 6.12 or later with systemd, a systemd user manager for your user, and rootless podman with Quadlet.
  `uname -r` shows the kernel version.
  The Runner does not start on an older kernel.
- A range of sub-ids for your user in `/etc/subuid` and `/etc/subgid`, which rootless podman needs.
- `/usr/bin/podman`, `/usr/bin/systemd-cat`, `/usr/bin/mkdir`, `/usr/bin/rm`, `/usr/bin/timeout`, and `/bin/sh` at those paths except on NixOS, plus `ip` for a service or a task with a network.
  The first two paths are the defaults for the `sealab runner` flags `--podman` and `--systemd-cat`.
  NixOS places those of `/usr/bin` in `/run/current-system/sw/bin` and requires `virtualisation.podman.enable = true`.
  When `/usr/bin` does not contain `podman` and `/run/current-system/sw/bin` does, `sealab host install` uses `/run/current-system/sw/bin` and passes both flags to the Runner.
  The unit files in `units/` that "Install" copies reference `/usr/bin/mkdir`, and the Runner unit file does not pass either flag, so on NixOS use the module or the profile ("Install with Nix").
- Go 1.27 (the version listed in `go.mod`) or later, and `git` for the repository.
- Without Nix, Rust 1.87 or later with Cargo and a linker (`cc`) to build `sealab-tether`, which writes each task's log.
- Network access during each build: Go fetches the modules in `go.mod`, Cargo fetches the crates listed in `tether/Cargo.lock`, and podman fetches a Debian image and Debian packages.
- A file system for `$XDG_STATE_HOME` (by default `~/.local/state`) that can free a range of a file (`FALLOC_FL_PUNCH_HOLE`), as ext4, XFS, Btrfs, and tmpfs do.
  The Runner does not start if the file system for its output directory cannot free a range or does not report that range as a hole to `SEEK_DATA`.
- For a model service: its key, and the host's certificate authorities (by default `/etc/ssl/certs/ca-certificates.crt`).
- Only for the work image: a static `jj` ("The images").
- Without Nix, and only for tethers (which give a task its network): `nft` and `ip` ("Tethers").

sealab runs on a host with systemd 259 and podman 5.7; older versions are not tested.
Each task runs with podman's `--init`, which needs `catatonit` on the host.

The store of secrets needs a TPM, and the `systemd-creds` of the host (`docs/reference/volumes.md`, "A secret that the host stores").
A host that stores no secret needs neither.

## Install

A release is a `vMAJOR.MINOR.PATCH` tag in the repository.
`git tag` lists the tags, and `git checkout TAG` checks one out.
If the repository does not have a release tag, stay on the commit that you cloned.
A tag with the suffix `-rc.N`, such as `v0.1.0-rc.1`, is a prerelease that precedes the `v0.1.0` release.

Run every command from the repository root.
`loginctl enable-linger` does not require root on a host with systemd's own policy.
Without linger, the user manager stops at the last logout, ending every task, and units do not start at boot before a login.

```
loginctl enable-linger
CGO_ENABLED=0 go build -o bin/sealab ./cmd/sealab
cp images/sealab/sealab.py images/sealab/sealab-agy-login bin/
podman build -t localhost/sealab:dev -f images/sealab/Containerfile bin
podman build --target lower -t localhost/sealab-base-lower:dev -f images/base/Containerfile bin
podman build -t localhost/sealab-base:dev -f images/base/Containerfile bin
CGO_ENABLED=1 go build -tags 'sqlite_omit_load_extension netgo osusergo' \
    -ldflags '-linkmode external -extldflags -static' \
    -o bin/sealab-svc-telemetry ./cmd/sealab-svc-telemetry
podman build -t localhost/sealab-svc-telemetry:dev -f images/svc-telemetry/Containerfile bin
cargo install --locked --path tether
mkdir -p ~/.config/containers/systemd
cp units/sealab-runner.container units/sealab-linker.container units/sealab-telemetry.container ~/.config/containers/systemd/
systemctl --user daemon-reload
systemctl --user start sealab-telemetry sealab-runner sealab-linker
```

These three units are the units of the system that you install: the Linker, the Runner, and telemetry.
The fourth unit of the system is `sealab-podman.service`, the service of `podman`, which the Runner starts at its own start and which needs no install (`docs/reference/host.md`, "podman's service").
Install and update them together.
Every other service is a daemon or a task in a realm.
Building telemetry requires a C compiler and the host's static C library (`docs/reference/telemetry.md`, "The build").
On a host without them, omit the two telemetry build commands and the telemetry unit: the Linker then drops its spans and counts the dropped spans in its log.
To run without telemetry and avoid those log lines, also remove ` --telemetry %t/sealab/telemetry/telemetry.sock` from the `Exec` line of the Linker unit file before running `daemon-reload`.

`cargo install` installs `sealab-tether` at `~/.cargo/bin/sealab-tether`, which is the path in the Runner unit file.
If your Cargo installs the program elsewhere, change the path after `--sealab-tether` in `~/.config/containers/systemd/sealab-runner.container` to its absolute path before running `daemon-reload`.
The first build fetches the crates listed in `tether/Cargo.lock`.

`systemctl start` returns once all three programs are ready to serve, because each unit sets `Notify=true`.

When `XDG_CONFIG_HOME` is not set, Quadlet reads user unit files from `~/.config/containers/systemd`.

This is the whole core.
These commands run a first task on it that prints `hello`:

```
bin/sealab realm bind --image base=localhost/sealab-base:dev
bin/sealab realm new first --image base
bin/sealab task run --realm first base -- echo hello
bin/sealab realm remove first
```

The first command gives the root the word `base` for the image; a realm directly below the root references an image by a word of the root (see `docs/reference/realms.md`, "The words of the root").
Without `--memory` or `--processes`, `realm new` gives a realm directly below the root 2 GiB of memory and 512 processes (see `docs/reference/realms.md`, "Names, labels, limits and depth").
Because no daemon serves a name yet, the root has only the system names: those below `/sys`, plus `/telemetry/read` and `/telemetry/write`.
No install makes a name below `/s`: see "The names below /s".
When a task then starts, the Linker's log shows `connection` lines with `status=404` and an empty `service` while a front or a proxy in the task checks for `/sys/service`, a model, and telemetry; this is not a fault.

Commands in these documents appear as `bin/sealab` or `sealab`: to use the second form, link the binary into a directory in your `PATH`, as `ln -s "$PWD/bin/sealab" ~/.local/bin/sealab` does.

Verify that the components are running:

```
bin/sealab service list
bin/sealab realm list
```

The first command prints a table of the root's services, each with its protocol and endpoints: the services below `/sys`, the two below `/telemetry`, and every name that the root binds.
The second command prints only the header `REALM  ID  HOLDS  RUNNING  ENDED` if the host has not created any realms.
`bin/sealab service describe /sys/task` lists the endpoints of that service with the first sentence of each description, and `bin/sealab service describe /sys/task/Spawn` shows how to call that endpoint: its input, output, and examples.
If a unit fails to start, check `journalctl --user -u sealab-linker`, `-u sealab-runner`, or `-u sealab-telemetry` for the cause.

`docs/reference/host.md` describes what sealab keeps on a host, where it keeps it, and with what bounds.

### Tethers

A task gets a network from its realm's *tethers*: the network reaches only the destinations those tethers allow (`docs/reference/realms.md`, "A realm's tethers").
`sealab-tether` creates that network.
`sealab-tether` calls a tether rule an allowance.
A task uses its realm's tethers when the realm has tethers and the task does not name a network when it starts.
A host without `nft` or `ip` still gets task logs, but it cannot create tethers, so a task with tethers does not start there.
That host can still run each task of a realm without tethers.
A host that lacks only `nft` can also run each task that names a network.

Without Nix, the host needs `nft` and `ip` for tethers.
"Install" builds `sealab-tether` and passes its path to the Runner, so tethers require no extra setup.

With Nix, `services.sealab.tetherPackage` defaults to this flake's package, which includes `nft` and `ip`.

#### The first tether

These commands give a task a network that reaches only `example.com` on port 80, and then remove the tether:

```
bin/sealab realm bind --image base=localhost/sealab-base:dev --tether /web='out tcp to example.com:80'
bin/sealab realm new web --image base --tether /web
bin/sealab task run --realm web base -- curl -sSI http://example.com/
bin/sealab realm remove web
bin/sealab realm unbind --tether /web
```

For HTTPS, the tether rule is `out tls to example.com:443`, and the task needs an image that includes certificate authorities, as the base image built from `images/base/Containerfile` does.

On a host that cannot create tethers (such as one without `nft`), see `docs/reference/realms.md`, "Networks of the host", for the network that a task can name.

### The sandbox

A realm or a task with `--sandbox` runs under `runsc`, the runtime of gVisor (`docs/reference/realms.md`, "A realm under sandbox").
The host needs `runsc` for it, and no other program of gVisor.
With the module of Nix (`services.sealab`), set `services.sealab.runscPackage` to a package with `bin/runsc`, and apply the configuration:

```
services.sealab.runscPackage = pkgs.gvisor;
```

The Runner's unit then names that `runsc`, so you install no other one and run no `sealab host install`.
The default is null, and a host with the module then refuses `--sandbox`.

On each other host, install `runsc` as the gVisor project says (`https://gvisor.dev/docs/user_guide/install/`), at a path of letters, digits and `.`, `_`, `+`, `-` on the `PATH` of your user, such as `/usr/local/bin/runsc`.
sealab runs `runsc` as your user, without root, and it sets each flag of `runsc` itself: you configure nothing for it in podman.
sealab ran with `runsc` release-20261226.0 on x86-64; other versions and aarch64 are not tested.

Then run `sealab host install` again.
It writes `--sealab-runsc PATH` into the Runner's unit when the `PATH` holds `runsc`, and says whether it did.
With the unit files of `units/`, add `--sealab-runsc PATH` to the line `Exec=` of `sealab-runner.container`, and start the Runner again.

On a host whose Runner has no such option, `realm new`, `realm bind` and `task run` refuse `--sandbox` with `unavailable`, and the message names this section.
A realm under `sandbox` stays when `runsc` goes from the host.
While the Runner's unit still names `runsc`, each start in such a realm fails as a task, with status 5 and one line in its log that names the path.
When `sealab host install` has written the unit without the option, each start in it is refused with `unavailable`, until `runsc` is back and `sealab host install` has run again.

### An agent with a model

An agent needs an inference service and an image that contains its harness (the program that runs a model as an agent, such as Claude Code).
These commands build on the core install, and building the agent image fetches the harnesses from the network.
The build requires the SHA-256 checksum of the Codex package, regardless of which harness you run.
Find it in the asset list for release `rust-v0.172.0` of `openai/codex` on GitHub under `codex-package-x86_64-unknown-linux-musl.tar.zst`, and substitute it for `SHA256` below (see "The images" for arm64).
The build warns that the SHA-256 argument for the other architecture (`CODEX_SHA256_ARM64` on amd64) is not set; this warning is expected.

```
CGO_ENABLED=0 go build -o bin/sealab-svc-anthropic ./cmd/sealab-svc-anthropic
cp /etc/ssl/certs/ca-certificates.crt bin/
podman build -t localhost/sealab-svc-anthropic:dev -f images/svc-anthropic/Containerfile bin
podman build -t localhost/sealab-agent:dev \
  --build-arg CODEX_SHA256_AMD64=SHA256 -f images/agent/Containerfile bin
```

If you already placed the key, skip the next two commands.
Otherwise, run them separately: the second command waits for the key.
Paste the key, then press Enter.

```
install -d -m 700 ~/.config/sealab/secrets/anthropic
(umask 077; systemd-ask-password -n "API key:" > ~/.config/sealab/secrets/anthropic/key)
```

```
bin/sealab realm bind --image anthropic=localhost/sealab-svc-anthropic:dev --tether /net/anthropic='out tls to api.anthropic.com:443'
bin/sealab volume new anthropic.key --dir ~/.config/sealab/secrets/anthropic
bin/sealab realm new anthropic --image svc=anthropic --tether /net/anthropic --volume anthropic.key:key:ro --bind /s/telemetry=/sys/telemetry/write
bin/sealab daemon new anthropic --realm anthropic --serve anthropic svc -- --name anthropic --key /vol/key/key
bin/sealab realm bind --bind /svc/anthropic=./anthropic/anthropic

bin/sealab realm bind --image agent=localhost/sealab-agent:dev
bin/sealab realm new reef --bind /s/messages=/svc/anthropic --bind /sys/service --image agent
bin/sealab task run --realm reef agent -- claude 'What can you reach from here?'
```

The first five commands start the service as a daemon in the `anthropic` realm, which has the key and a tether to the provider, and give the root its name.
On a host without telemetry, omit `--bind /s/telemetry=/sys/telemetry/write`.
`agent` is the realm's word for the image, and `claude` is the program the task runs.

The agent writes its steps to standard error and its answer to standard output, so a terminal displays the start of the answer twice.
Add `2>/dev/null` to see only the answer.

The key is an Anthropic API key or a token from `claude setup-token` (see `docs/reference/inference.md`, "The key file").
The two commands set mode 0700 on the key directory and mode 0600 on a new file.
You can also run the second command to replace a key; `docs/reference/inference.md`, "The key file", explains what calls encounter in the meantime.
You can choose any name for the service: where another document writes `main.anthropic`, write `anthropic` on this host.
The secret directory name does not need to match the service name.
`docs/reference/inference.md`, "Install a service", explains what each command does and how to remove the service.

### The names below /s

sealab's tools look for some services at `/s/JOB` (`docs/realm-contract.md`, "The names of services").
No install and no Linker makes such a name: you bind it on the host, as you bind any service.
Bind each one that this host offers and `sealab realm show` does not list: the root refuses a second bind of a name.
For the spans of sealab's servers, and for the service of "An agent with a model":

```
sealab realm bind --bind /s/telemetry=./sys/telemetry/write
sealab realm bind --bind /s/messages=./anthropic/anthropic
```

A bind with no realm takes a local path, so the source starts with `./`.
With a fragment of the Nix module, the source of a model is `./svc/NAME/NAME`, such as `/s/messages=./svc/anthropic/anthropic`.
A realm directly below the root that binds the intake itself states `/s/telemetry=/sys/telemetry/write`.

| Name | What it is for |
|---|---|
| `/s/telemetry` | sealab's servers send their spans there. Skip it on a host with no telemetry service. |
| `/s/messages`, `/s/responses`, `/s/agy`, `/s/tinker` | The model's service of Claude Code, Codex, agy and Tinker. The source is the realm and the served name of your own service. |
| `/s/git`, `/s/items` | Git for the gate and the merge queue, and the list of open items of the gate. Where `/git` or `/items` is a set, a realm takes one server in it, as with `--bind /s/git=/git/NAME`. With the `git` fragment of the Nix module, it takes `--bind /s/git=/svc/git`. |

A realm takes a name of the root with `--bind /s/NAME`.
A realm that runs a server needs `/s/telemetry` too: `sealab realm bind REALM --bind /s/telemetry`.
Without the root's line, no realm directly below the root takes `/s/telemetry` by its short form.
A server whose realm lacks the name sends no span.
A server of package `service` then writes one line in its log, and a server of `sealab.serve` writes none.

To see that a name works, `sealab realm explain /s/telemetry` shows its path to the server `write` of `sys/telemetry`, and `sealab realm show REALM` lists the name in a realm that takes it.

### An agent that works on your files

This example gives an agent a copy of `~/notes` and retrieves one file from its work.
It builds on "An agent with a model".

```
bin/sealab volume new notes
bin/sealab realm new desk --bind /s/messages=/svc/anthropic --image base --image agent \
  --volume notes:work --workdir /vol/work
tar -C ~/notes -c . | bin/sealab task run -i --realm desk base -- tar -C /vol/work -x
bin/sealab task run --realm desk agent -- claude 'Read the files here. Write what is still to do in todo.md.'
bin/sealab task run --realm desk base -- cat /vol/work/todo.md > ~/notes/agent-todo.md
bin/sealab realm remove desk
bin/sealab volume remove notes
```

The third command copies your files into the volume, and the fifth writes the result into `~/notes`.
The last two commands remove the realm and then the volume containing the copy.
The agent can modify and delete any file in `/vol/work`, and it can send anything it reads there to its model.
It cannot reach `~/notes`.
`sealab volume new NAME --dir DIR` lends a directory itself instead of a copy.
The user inside these images is not your host user, so a task can read and write only what the file modes allow any other user (`docs/reference/volumes.md`, "A volume of a directory of the host").
Working on a copy is safer than exposing your only original.

### The other services

Each service consists of a binary and an image, and its own document explains how to start it.
In `docs/reference/inference.md`, "The Antigravity service" covers starting `sealab-svc-antigravity` and renewing its login, "The Jev service" covers `sealab-svc-jev`, and "The Tinker service" covers `sealab-svc-tinker`.
For `sealab-svc-items`, see `docs/reference/services.md`, "A list of open items".

```
cp /etc/ssl/certs/ca-certificates.crt bin/
s=openai    # or antigravity, jev, tinker, llama, git, items
CGO_ENABLED=0 go build -o bin/sealab-svc-$s ./cmd/sealab-svc-$s
podman build -t localhost/sealab-svc-$s:dev -f images/svc-$s/Containerfile bin
```

Set `s` to the service you want and run these commands once for each service.

### The images

Because an image can build on another image or copy a binary from another image, build images in this order:

1. `localhost/sealab:dev` (the `sealab` image for the Linker and the Runner) and `localhost/sealab-svc-telemetry:dev` (for telemetry): "Install".
2. `localhost/sealab-base-lower:dev` (the `lower` stage of the base image), followed by `localhost/sealab-base:dev` (the base image): "Install".
3. `localhost/sealab-svc-NAME:dev` (the services): "An agent with a model" and "The other services".
4. `localhost/sealab-agent:dev` (the agent image): "An agent with a model".
5. `localhost/sealab-work-lower:dev`, followed by `localhost/sealab-work:dev` (the work image): below.
6. `localhost/sealab-work-agent:dev` (the agent image on the work image): below.

The Tinker image (`localhost/sealab-tinker:dev`) requires step 2 (`docs/reference/inference.md`, "The Tinker service").
The bridge image (`localhost/sealab-bridge:dev`) does not depend on any other image; the header comment in `images/bridge/Containerfile` lists its `cargo build`, `cp`, and `podman build` commands.

The base image is built from the same sealab binary (see `docs/reference/agents.md`, "The images").
Its `lower` stage (`localhost/sealab-base-lower:dev`) is the base image without the binary; the agent image, the work image, and the Tinker image build on it.

The agent image layers on top of the `lower` stage of the base image and includes the binary from the base image, so it requires both base image builds from the core install (see `docs/reference/agents.md`, "The agent image").
Its build context is `bin`, which contains the program that creates and renews the `agy` login (also required when building `localhost/sealab:dev`).
For an arm64 host, pass `CODEX_SHA256_ARM64` with the SHA-256 of `codex-package-aarch64-unknown-linux-musl.tar.zst`.
Nobody has built this image for arm64.

The work image builds on the `lower` stage of the base image (see `docs/reference/agents.md`, "The image for the work").
`demo/ectoslavia.sh` requires both the work image and the base image.
Its build context is a directory outside the repository so that `go vet ./...` does not read the Go tree.
The context contains three items from the host:

- `jj`: the `jj` from the host's `PATH`, which must be a static binary.
- `go`: a copy of the host's Go tree (`go env GOROOT`).
  The host's Go version must match or exceed the version listed in `go.mod`.
- `mod`: a module cache containing only the modules in `go.mod`, which `go mod download` fetches from the host's Go module proxy (`go env GOPROXY`).

```
CTX=$(mktemp -d)
cp "$(command -v jj)" $CTX/jj
cp -a "$(go env GOROOT)" $CTX/go
GOFLAGS=-modcacherw GOMODCACHE=$CTX/mod go mod download
podman build --target lower -t localhost/sealab-work-lower:dev -f images/work/Containerfile $CTX
podman build -t localhost/sealab-work:dev -f images/work/Containerfile $CTX
rm -rf $CTX
```

The build also fetches git, patch, and the C compiler from Debian.
`-modcacherw` leaves the module cache writable so that `rm` can delete it.
The `lower` stage contains everything in the image except the binary, and the image's top layer copies `sealab` from the base image.
Rebuild the work image after each build of the base image and after any change to `go.mod`.

The image for an agent that works on sealab builds `images/agent` on top of the `lower` stage of the work image, under the name `sealab-work-agent`:

```
podman build --build-arg BASE=localhost/sealab-work-lower:dev -t localhost/sealab-work-agent:dev \
  --build-arg CODEX_SHA256_AMD64=SHA256 -f images/agent/Containerfile bin
```

Rebuild each image after rebuilding the image it builds on, and after each build of the base image, whose binary it contains.
After you build an image whose word the root holds, bind the word again (see "The words of the images").

`localhost/sealab:dev` contains the static binary `sealab`, its links `sealab-proxy`, `git-remote-sealab`, `claude`, `codex`, `agy`, and `sealab-claude-inbox`, the module `python/sealab.py`, and the program `sealab-agy-login`.
Every model service image except `llama` contains the service's static binary and the certificate authorities from the host that built it.
On a host where the certificate authority bundle is at another path, copy that file to `bin/ca-certificates.crt`.
`localhost/sealab-svc-llama:dev` contains llama.cpp's server at `/opt/llama`, the CUDA runtime libraries it loads, and the `sealab-svc-llama` binary.
It does not include a model.
Its build fetches Debian packages (including CUDA from Debian's `non-free` section) and llama.cpp's source at one commit, verified by a checksum.
On one host with 16 cores, the first build took about 8 minutes.
The first stage is about 7 GB, and the image is about 1 GB.
The build compiles CUDA for one GPU architecture (`CUDA_ARCH`, default 86): for another GPU, pass `--build-arg CUDA_ARCH=NUMBER`.
A later build that changes only the binary takes seconds.
`localhost/sealab-svc-git:dev` contains the static binary `sealab-svc-git` on Debian 13 slim, along with git and the SSH client fetched from Debian.
`localhost/sealab-svc-items:dev` contains only the static binary `sealab-svc-items` and no other files.

### A task of an image of your own

The Runner can mount sealab into each task, so your image does not need to include any part of sealab (`docs/reference/images.md`).

### The words of the images

A realm directly below the root references an image by a word of the root.
Give the root a word once for each image that you built:

```
bin/sealab realm bind --image base=localhost/sealab-base:dev \
  --image agent=localhost/sealab-agent:dev --image work=localhost/sealab-work:dev
bin/sealab realm show
```

The second command prints the root's words and their sources.
Examples in the other documents use these words, as in `sealab realm new dev --image base`.
These words persist across restarts and reboots.
A task runs the build that the word had at its last bind, so after you rebuild an image, run the command for its word again.
`docs/reference/realms.md`, "The words of the root", explains how to change a word's source and how to remove a word.

## Install with Nix

You can install sealab with Nix using either the `services.sealab` module or a profile.
Use the module on a host whose configuration Nix manages, and use the profile otherwise.
Do not use both: `sealab host install` refuses a host where the module runs sealab.

### With a profile

The host needs the first three items under "What the host needs", the requirement for `$XDG_STATE_HOME`, and Nix with the `nix-command` and `flakes` features.
It does not need Go or a clone of the repository.
On NixOS, set `virtualisation.podman.enable = true` in the system configuration.

```
nix profile add github:olix0r/sealab/stable
sealab host install
```

The first command builds the programs and images and adds them to your profile.
The second command sets up sealab from them (`docs/reference/command-line.md`, "Setting a host up").
`stable` is the branch for the newest release, and upgrades follow it.
Using a tag instead, as in `github:olix0r/sealab/v0.1.0`, keeps the profile at that version.
`git+https://tangled.org/olix0r.net/sealab?ref=stable` gives the same result.
The Runner unit references `sealab-tether` by its path in your profile, which stays valid across updates.
`nix run` does not provide a profile path, so `sealab host install` refuses it.

To update the install, run `nix profile upgrade --refresh sealab` and `sealab host install`; `sealab skill upgrade` gives the steps around them.
Without `--refresh`, Nix can keep using the commit it last found at `stable` for an hour.
To remove the install, run `sealab host uninstall`, and then `nix profile remove sealab`.

### With the module

On a host with Nix, the `services.sealab` module from this repository's flake installs sealab for one user without manual builds.
The flake provides the module for home-manager and for NixOS ("For an account of NixOS").
The host needs the first three items under "What the host needs", the requirement for `$XDG_STATE_HOME`, and linger as in "Install".
It does not need Go or a clone of the repository.

In your home-manager configuration flake, add the input and the module:

```
inputs.sealab.url = "github:olix0r/sealab/stable";

modules = [
  sealab.homeModules.default
  { services.sealab.enable = true; }
];
```

The flake also provides the same module as `homeManagerModules.default`, the name used by older flakes.
The module references each host program in `services.sealab.hostPrograms` (by default `/usr/bin`).
On NixOS, set this option to `/run/current-system/sw/bin`.

A home-manager switch places files and does not run setup work itself.
It adds the `sealab` command to your profile, places the Quadlet units for the Linker, the Runner, and the telemetry service, and installs one user unit, `sealab-apply`, which runs these steps in order:

- Loads `localhost/sealab:dev` and `localhost/sealab-base:dev` into podman.
  If loading fails, `sealab-apply` stops and any running Linker and Runner stay as they are.
- Loads `localhost/sealab-svc-telemetry:dev` and starts telemetry, or restarts it when its image or unit file is new.
  The unit file matches the one in `units/`, without its target and with `mkdir` set to the host path.
  If this step fails, `sealab-apply` continues with the remaining steps and exits with an error at the end.
- Starts or restarts the Linker and the Runner using the same rule.
  Nothing else starts these three units: the module writes their unit files without a target that wants them, so none starts before its image is loaded.
- Gives the root the word `base` and creates what the description states ("A description of the root").
- Verifies at the end through `/sys/version` that the running Linker matches the build of the command, or fails.

Nix builds both images, and the base image contains tools from nixpkgs rather than Debian (`docs/reference/building.md`, "A build with Nix").
home-manager starts `sealab-apply` when a switch changed its script and waits for it, and your user manager starts it at boot.
Even when `sealab-apply` fails, the switch still exits with status 0: it prints `sealab-apply.service failed`, and `journalctl --user -u sealab-apply` shows the cause.
After you fix the cause, run `systemctl --user restart sealab-apply` to run the unit again.

home-manager does not start units in a user manager that is still starting, and a user manager reads the units present in the home directory when it starts.
With home-manager as a NixOS module, booting into a configuration that places units not previously in the home directory can leave them unstarted for a lingering user until the user manager restarts.
The first boot of a machine built with that configuration is one such boot.
Order the user manager after home-manager activation using the user's ID and name:

```
systemd.services."user@1000" = {
  overrideStrategy = "asDropin";
  after = [ "home-manager-alice.service" ];
};
```

`sealab realm new first --image base` and `sealab task run --realm first base -- echo hello` then work.
`sealab top` shows realms and tasks and reads token counts for model calls from the telemetry service.
The telemetry service counts the tokens of a call to a server that the caller reaches through a bind, when that server's realm has `/s/telemetry` (`docs/reference/connect.md`, "Records").
`services.sealab.telemetry.enable = false` omits the telemetry service, and `services.sealab.telemetry.image` specifies a different build of its image.
When the telemetry service is omitted, the root does not have `/sys/telemetry`, so any realm that states `/s/telemetry=/sys/telemetry/write` is refused: `sealab-apply` fails with that refusal.
If you previously placed a telemetry unit by hand (`sealab-telemetry.container`, or `sealab-svc-sealab.telemetry.write.container` from an earlier version), stop that unit and remove its file before switching: two units must not write to the same store.
A realm sends its own telemetry when you include `/s/telemetry=/sys/telemetry/write` in its `bind` and the harness variables in its `env` (`docs/reference/telemetry.md`).

With `services.sealab.sealabImage = true;`, the Runner gets `--sealab-image localhost/sealab:dev`, allowing a task to run any image (`docs/reference/images.md`).
This option is off by default.
Switching to a different build of that image restarts the Runner.
`services.sealab.caFile` sets the Runner's `--ca-file` flag to the path of the host's certificate authorities, or to `""` so that tasks do not receive a certificate bundle (`docs/reference/images.md`, "The certificates of the host").
When unset, the Runner uses its default.

### For an account of NixOS

The NixOS module configures sealab for one account in the system configuration without home-manager:

```
imports = [ sealab.nixosModules.default ];
services.sealab.enable = true;
```

- Creates the `sealab` account as a regular user with `/var/lib/sealab` as its home directory.
  Set `services.sealab.user` to use another regular user defined in your configuration.
  A system user does not work because journald keeps a separate journal only for regular users, and `journalctl --user` reads sealab unit logs from that journal.
- Enables linger, assigns a range of sub-ids to the account, and enables podman.
- Places the `sealab-apply` unit where every user manager reads it, with a condition that applies only to that account.
  The unit links the unit files for the Linker, the Runner, and telemetry into the account's home directory.
  The account's own user manager runs all three units, and no part of sealab runs as root.
- Accepts the same description and options, except `skill` ("The skill of an agent of the host").

Run commands as that account with its user manager's runtime directory set:

```
sudo -iu sealab
export XDG_RUNTIME_DIR=/run/user/$(id -u)
sealab realm show
```

After a system switch, the account's user manager restarts `sealab-apply` if its script changed, even while the unit is running.
The switch does not wait for `sealab-apply` and does not report if it fails: run `journalctl --user -u sealab-apply` as that account to inspect failures.

### Without flakes

`default.nix` provides the same packages and modules for a configuration that does not use flakes:

```
let
  sealab = import /path/to/sealab { inherit pkgs; };
in
{
  imports = [ sealab.nixosModules.default ];
  services.sealab.enable = true;
}
```

`sealab.homeModules.default` is the home-manager module, `sealab.packages` contains the packages, and `sealab.lib` contains `fragments` and `shellImage`.
`sealab.packages.sealab-tether` contains `sealab-tether` along with the `nft` and `ip` binaries it runs, and is the default of `services.sealab.tetherPackage`.
`pkgs` must be a nixpkgs containing the Go version listed in `go.mod`: currently only the unstable channel includes it, and `flake.lock` names a revision that builds.

### A description of the root

The module does not name any service.
A service is a daemon in a realm, and the options declare one using the members of `sealab realm new` and `sealab daemon new`:

| Option of `services.sealab` | What a switch makes |
|---|---|
| `images.WORD` | A word of the root for an image, from a package that writes an image to its standard output, as `dockerTools.streamLayeredImage` of nixpkgs makes one. The image has a name that begins with a host, such as `localhost/NAME`, and a stated `tag` |
| `networks.WORD`, `devices.WORD` | A word of the root for a network or a device, with its source of the host |
| `tethers."/PATH"` | A tether of the root, with its rules, with `;` between two. |
| `directories.NAME` | A volume of a directory of the host |
| `services."/PATH"` | A service of the root, with the local path `./REALM/NAME` that leads down to its daemon |
| `realms.NAME` | A realm below the root |

A realm has `bind`, `images`, `networks`, `devices`, `tethers`, `volumes`, `env`, `workdir`, `memory`, `processes`, and `cpus`, along with the `directories` it owns, the `services` it takes from below itself, its `daemons`, and the `realms` below it.
A daemon has `image`, `network`, `devices`, `serve`, `args`, `env`, `workdir`, and `cron`.

Write a service as a path, just as the commands expect: `/NAME` and `/NAME/NAME` are paths given to a realm, and `./REALM/NAME` is a local path to a name below the realm.
A `bind` is `/PATH`, or `/PATH=/SOURCE` to bind a path of the maker under another path (such as `/sys/task` or `/s/messages=/svc/anthropic`).
An entry in a realm's `tethers` uses the same two forms for a tether of the maker.
When the description is built, the module checks that each part of a path starts with a letter followed by letters, digits, `.`, `_`, or `-`, and refuses a local path with only one part.
The Linker makes all other checks when the unit runs, and a refusal ends the unit with the Linker's message.

Every value in the description is placed in the Nix store, which every user on the host can read.
Put secrets in a host directory as a volume, never in an argument or variable.
The module refuses any directory that is a path in the store.

### A fragment

A *fragment* is a value that defines one service using those options, and `nix/fragments.nix` contains this repository's fragments.
For an agent with a model, place the key as in "An agent with a model", in a directory readable by the sealab account, and add a fragment to your modules:

```
(sealab.lib.fragments.anthropic { secret = "/home/me/.config/sealab/secrets/anthropic"; })
```

A switch creates the `svc/anthropic` realm with a daemon that serves `anthropic`, gives the root the service `/svc/anthropic`, and gives the root the words `agent` and `ant`.
Each fragment gives the root its service at `/svc/NAME`, and also at `/NAME`, which an earlier description binds.
On a host whose module runs the telemetry service, each fragment binds `/s/telemetry=/sys/telemetry/write` in `svc`, and `/s/telemetry` in the service's realm, so that its server sends the span for each call.
`sealab realm new reef --bind /s/messages=/svc/anthropic --bind /sys/service --image agent` and `sealab task run --realm reef agent -- claude 'What can you reach from here?'` then work.
The `agent` image then includes the Claude Code harness, using the build named in `images/agent/Containerfile`.
It has no entry point, and `claude` inside it is the front (see `docs/reference/agents.md`, "The fronts").

The service reaches only its provider's host, through a tether.
Because the Runner does not start on a kernel older than Linux 6.12, no fragment daemon starts on an older kernel.

- The same applies to each fragment service, and to `git` when you configure its tether rules (below).
  The tether for service `NAME` is `/net/NAME` in the root, and the tether for login renewal is `/net/NAME-login`; `sealab realm show` prints their rules.
- **An existing daemon keeps its network** if the host created it before the module included `sealab-tether` or before the fragments declared a tether.
  A switch adds the tether to the realm and leaves the daemon unchanged.
  The `sealab-apply` journal names each such daemon along with the command to replace it.
  `antigravity` has two: its service daemon, and `renew` in `svc/antigravity-login`.
- The inference fragments do not give the root a word for any network.
  Declare any network that your own realms use in `services.sealab.networks` (`docs/reference/realms.md`, "Networks of the host").

The `openai` fragment defines the OpenAI inference service in the same form, for the Codex harness (`docs/reference/inference.md`, "The OpenAI service"):

```
(sealab.lib.fragments.openai { secret = "/home/me/.config/sealab/secrets/openai"; })
```

- `secret` is a host directory containing an API key in the file `key` with mode 0600.
- With `login = true`, the directory contains `auth.json` from a Codex CLI account login instead of a key.
  Create it on the host with `CODEX_HOME=DIR codex login --device-auth`.
  The service reads `auth.json` and never refreshes it: if nobody uses that directory with the host CLI, the login goes stale and each call then returns 401 (`docs/reference/inference.md`, "An account login").
- The directory must have mode 0700 and belong to the sealab account, just like a key directory.
  On NixOS, that account is the one configured by the module, so run the login as that account.
- Changing `login` does not update an existing daemon: remove the daemon and restart `sealab-apply`, as described for the `git` fragment below.

A switch creates the `svc/openai` realm with a daemon that serves `openai`, gives the root the service `/svc/openai`, and gives the root the words `agent` and `oai`.
`sealab realm new pair --bind /s/responses=/svc/openai --bind /sys/service --image agent` and `sealab task run --realm pair agent -- codex 'What can you reach from here?'` then work.

The `antigravity` fragment defines the inference service for the `agy` harness on a Google account subscription (`docs/reference/inference.md`, "The Antigravity service"):

```
(sealab.lib.fragments.antigravity { secret = "/home/me/.config/sealab/secrets/antigravity"; })
```

`secret` is a host directory with mode 0700, owned by the sealab account, that contains the login and nothing else.
Create it with `install -d -m 700` and switch.
If the directory does not exist, `sealab-apply` stops with an error before creating any daemon, including daemons from other fragments: create the directory and restart the unit with `systemctl --user restart sealab-apply`.
A switch creates the `svc/antigravity` realm with a daemon that serves `antigravity`, gives the root the service `/svc/antigravity`, and gives the root the words `agent`, `antigravity`, and `agy-login`.
Until a login exists, the service refuses to start and its daemon starts it again, at most a minute apart.
As a result, `sealab service list` reports that `antigravity` does not answer, and the service begins serving within a minute after you create the login.
Once `systemctl --user is-active sealab-apply` prints `active` (meaning the image is loaded), create the login once in a terminal as the sealab account.
Use the value of `secret` as the mount source:

```
podman run --rm -it --pull=never --read-only --tmpfs /tmp --tmpfs /var/tmp \
  -v /home/me/.config/sealab/secrets/antigravity:/run/sealab/secret \
  localhost/sealab-agy-login:dev sealab-agy-login
```

This command runs `agy login --no-browser`, which prints an address to open, takes a code, and writes the login to the directory as `antigravity-oauth-token`.
On NixOS, the sealab account is the module's account ("For an account of NixOS" explains how to run commands as it), and its directory is below its home directory, such as `/var/lib/sealab/secrets/antigravity`.
`sealab realm new trio --bind /s/agy=/svc/antigravity --bind /sys/service --image agent` and `sealab task run --realm trio agent -- agy 'What can you reach from here?'` then work.

A login expires within an hour, and the service never renews it.
The switch therefore also creates the `svc/antigravity-login` realm with writable access to the directory and a daemon named `renew`.
The `renew` daemon starts a task every two minutes that runs `sealab-agy-login --renew` (`docs/reference/inference.md`, "The renewal").
The task does nothing if the login lasts more than 230 seconds, and runs as root in its container, which is the directory's owner on the host.
Until a login exists, each task logs that there is none to renew; `sealab task list --realm svc/antigravity-login` lists the tasks, and `sealab task output` shows a task's output.
If renewal keeps failing on a working network, create a new login with the same command.

The optional `access` of the fragment is a second directory like `secret`, for the access file, which holds no token that renews the login (`docs/reference/inference.md`, "The renewal"):

```
(sealab.lib.fragments.antigravity {
  secret = "/home/me/.config/sealab/secrets/antigravity";
  access = "/home/me/.config/sealab/secrets/antigravity-access";
})
```

With it, the `renew` daemon writes the access file, and the service mounts that directory alone, so it serves once `renew` has run after the first login.
If `svc/antigravity` and `svc/antigravity-login` exist when you add `access`, switch, remove both with `sealab realm remove`, and restart the unit with `systemctl --user restart sealab-apply`, because a switch adds no mount to a realm that exists.

A fragment of an inference service brings its harness.
Each agent image in the description includes the harnesses listed in `harnesses`: `anthropic` adds `claude`, `openai` adds `codex`, and `antigravity` adds `agy`.
With one fragment, the images include one harness; with all three fragments, they include all three.
This rule applies to the `agent` image, the `work` image from the `git` fragment, the `dev-image` package, and images created with `sealab.lib.shellImage`.
Nix does not fetch any harness that the description does not include.
When no harness is stated, an agent image includes the harnesses its package builds and Nix fetches those: all three for `dev-image`, and Claude Code for every other image unless its `sealab.lib.shellImage` call specifies others.
Stated harnesses replace that default.
Therefore, if your description runs a harness without using its fragment, declare that harness alongside the fragments: for example, a description that serves Anthropic with its own daemon and adds the `openai` fragment sets `services.sealab.harnesses = [ "claude" ];`.
Dropping a fragment also drops its harness: the old service's realm stays because a switch does not remove realms, while the images lose the program, so any task that runs it exits with status 1, or with status 127 when `services.sealab.sealabImage` is true, because the front of the mount then finds no program.
An image that a caller changed with `override` stays as it is.

The `git` fragment defines the git service for one remote so that a task without a key or network can clone, fetch, and push (`docs/reference/git.md`):

```
(sealab.lib.fragments.git {
  remote = "git@example.org:me/project.git";
  secret = "/home/me/.config/sealab/secrets/git";
  state = "/home/me/.local/state/sealab-git";
  allow = [ "refs/heads/dev/*" ];
})
```

- `remote` is the remote URL as git expects it.
- `secret` is a host directory containing the SSH private key in `key` (mode 0600) and the remote's host key in `known_hosts` (`docs/reference/git.md`, "The key of SSH").
  Omit `secret` for a remote that does not need a key, such as a public HTTPS remote.
  The service does not accept any other credential: never put a password or token in the URL, because every value in the description is in the Nix store.
  The fragment refuses a URL with a password and an HTTP URL with a user part.
- `state` is a host directory for the service's copy of the remote.
  Create it before switching with `install -d -m 700`, because a switch does not create host directories.
  If `state` or `secret` does not exist, `sealab-apply` stops with an error before creating any daemon, including daemons from other fragments.
  Each use of the fragment needs its own `state` directory.
- `allow` lists the ref patterns that a task may push.
  When omitted, the service does not push any ref.
- `tether` sets the tether rules that reach the remote, separated by `;`, such as `tether = "out tls to example.org:443"`, or `"out tcp to example.org:22"` for an SSH remote.
  If a remote redirects git to another host (as `https://tangled.org` does), both hosts need a rule.
  Run `sealab task output --tether` on the daemon's task to see each host that was refused.
- `network` is the word of the root for a network that reaches the remote (default `inet`).
  The service uses `network` when you do not set `tether`.
  For a remote on the host itself, use a word for a network configured with `-T,22` (`docs/reference/realms.md`, "Networks of the host").
- `name` is the service name (default `git`), and `realm` is its realm name below `svc` (defaulting to the same value).
  Because a service name with a dot or an uppercase letter is not a valid realm name, set `realm` alongside it.
  `anthropic` takes both options in the same way.

A switch creates the `svc/git` realm with a daemon that serves `git`, gives the root the service `/svc/git`, and gives the root the words `git` (for the service image) and `work` (for the agent image with `git`, `jj`, and `patch`).
Without `tether` and `network`, the root also gets that default network word.
A realm with `bind = [ "/s/git=/svc/git" ]` and `images = [ "work" ]` can then run `git clone sealab::s/git DIR` and `git push origin HEAD:refs/heads/dev/change`, or `jj git clone sealab::s/git DIR` and `jj git push --bookmark dev/change`.
A task commits as `sealab work <work@sealab.invalid>`, the identity used by every Nix agent image.
Because the guide starts an agent with the word `agent`, a team realm whose agents work on the repository sets `images = [ "work" "agent=work" ]` so that `agent` resolves to the image with git.
After the switch, `sealab task run --realm REALM work -- sealab service call /s/git/Refs` returns the remote's refs when the service reaches it.
A wrong key mode or missing `known_hosts` passes the switch, and the daemon's task then exits repeatedly; `sealab daemon list --realm svc` counts its starts.

The daemon keeps the flags it was created with ("What a switch does, and what it leaves").
Changing `allow`, `remote`, `tether`, or `network` therefore does not affect a running service, and a narrower `allow` still pushes the old refs.
Remove the daemon with `sealab daemon remove --realm svc/git git` and restart the unit with `systemctl --user restart sealab-apply`.
For a changed `tether`, update the root's rules between those two commands with `sealab realm bind --tether /net/git='RULES'`, because a switch leaves existing root tethers unchanged and the Linker refuses new rules while the daemon runs.
A new `remote` also needs an empty `state` directory because the service refuses a copy of another remote, and a `secret` added later needs a new realm (remove `svc/git` first).
Configure a second remote by adding a second use of the fragment with another `name`; a realm binds it with `bind = [ "/s/git=/svc/NAME" ]`.
Because the daemon's realm has the key, do not declare any other daemon or name in that realm.

Another flake can provide fragments of its own.
Two fragments can declare the same realm (such as `svc`), and their words and the realms below it are merged.
A second use of the same fragment takes another `name`, creating another realm and daemon.

### The tools of a project

An agent can include a project's tools alongside the tools of the base image.
`sealab.lib.shellImage` builds an agent image with the description's harnesses from a `mkShell` shell:

```
services.sealab.images.dev = sealab.lib.shellImage {
  name = "myproject-dev";
  shell = myproject.devShells.x86_64-linux.default;
};
```

A switch gives the root the word `dev`, so a task in `sealab realm new work --bind /s/messages=/svc/anthropic --image dev` has that shell's programs.
`sealab task run --realm work dev -- go test ./...` runs a program from the shell, and `sealab task run --realm work dev -- claude 'the task'` starts an agent with the same programs.

- The image includes the programs from the packages listed in the shell.
  A program from the shell takes precedence over a base image program with the same name.
- Give the image a name not used by any sealab package (`localhost/sealab-dev:dev` is the `dev-image` package).
- The image does not include the shell's variables or hook, packages requested by other packages, or the C compiler that `mkShell` adds by itself.
  A tool that finds its parts through a hook, such as `pkg-config`, does not find them.
- The shell's packages come from the shell's nixpkgs.
  sealab and the base image tools come from sealab's flake nixpkgs.

### The skill of an agent of the host

An agent that you prompt on the host reads the `sealab` skill, which tells it to run `sealab skill` (`docs/reference/agents.md`, "The guide and the skill").
The guide is the same for every install and does not state that Nix manages this one.
The home-manager module places the skill with an extra paragraph explaining the Nix setup when you set two options:

```
services.sealab.skill = {
  description = "/home/me/home/flake.nix";
  switch = "home-manager switch --flake /home/me/home#me";
};
```

- `description` is the absolute path to the file that defines your sealab setup as the agent opens it, and cannot be a path in the Nix store.
  `switch` is the command the agent runs after changing that file.
  Set both options or neither.
  Neither value can contain a backtick or a newline.
- A switch writes `~/.claude/skills/sealab/SKILL.md`, where Claude Code looks when `CLAUDE_CONFIG_DIR` is not set.
  The module does not place it anywhere else.
- The file contains every line written by the package's `sealab skill setup` except the comment naming that command, followed by the Nix paragraph.
  The paragraph tells the agent where the description file is, which command switches, how to tell if a switch failed, what a switch leaves unchanged, that a tool is a package in an image under a new word, the form of `sealab.lib.shellImage`, and which host commands specify a realm.
- By default, home-manager stops a switch if it encounters a file it did not place.
  If your home directory has a skill from `sealab skill setup`, run `sealab skill remove` first, or move the file aside if that command refuses to remove it.
- With neither `CLAUDE_CONFIG_DIR` nor `CODEX_HOME` set, `sealab skill setup` and `sealab skill remove` refuse the module's file because its content is not theirs.
  Do not follow their message telling you to move the file away, because the two options place and remove it.
- The NixOS module does not have this option and does not place a skill.

On NixOS, when using the module's `sealab` account, an agent that works with that sealab runs as that account ("For an account of NixOS").
That account installs the package's skill itself, which does not include the Nix paragraph:

```
sudo -iu sealab
export XDG_RUNTIME_DIR=/run/user/$(id -u)
sealab skill setup
```

The module does not install an agent: the agent program and its login are the account's own.
That agent cannot edit the system configuration and cannot run a system switch.
Give it these lines in its prompt or in the instructions file of the directory where it starts:

```
Nix states this sealab in the configuration of the system, which you cannot change.
Make by a `sealab` command what need not stay.
Do not make a realm that must stay: name it to me with its options, and I state it and switch.
A stated realm that a command made ends the unit `sealab-apply` with an error.
A tool is a package in an image. Do not give a realm a network to fetch one: name the package to me.
```

With your own account in `services.sealab.user`, the agent runs as you, and the same lines apply except for what your account can do as root.
A NixOS user who has home-manager can use the home-manager module instead of the NixOS module and set the two options.

`docs/reference/nix-first-hour.md` walks you from no sealab to your first prompt.

### What a switch does, and what it leaves

To update sealab, follow the steps in `sealab skill upgrade`.
An update runs `nix flake update sealab` and then a switch, and you can read the new binary's steps before switching with `sealab skill changes | nix run --inputs-from . sealab#sealab -- skill upgrade -`.
Rolling back has its own steps in the same topic: run `sealab skill upgrade -` from the version you are leaving, with the list from the older version, to get the Going back parts.

Before a switch changes anything, it runs `sealab linker --check` with the new binary to verify that the new Linker can start with the host's records (`docs/reference/host.md`, "The records of the Linker").
home-manager runs this check in `home.activation`, and the NixOS module runs it in `system.preSwitchChecks` (which runs as root and reads the account's state).
A nixpkgs without `system.preSwitchChecks` skips this check for the NixOS module.
If the Linker refuses, the switch stops with the Linker's message (which gives the way out) before home-manager or NixOS changes anything.
When home-manager runs as a NixOS module, a refusal stops only the home-manager activation while the rest of the system switch continues.
A first install passes, and if the check cannot run, it reports that and does not stop the switch.

The `sealab-apply` unit creates everything declared in the description that the host lacks.
It runs at each boot and after each switch that changed the description or an image.
Below, "a switch" means one run of `sealab-apply`.
It creates each realm along with the volumes that realm owns before creating the realms below it.
It then creates the services that a realm takes from below, the binds for services that a maker lends, and the daemons.
If the Linker reports that a name does not exist yet, `sealab-apply` retries the call, so the description does not require a specific order.
On a machine without a network, each start of the Linker and the Runner waits about 85 seconds because a Quadlet unit waits for the system network.

- A new daemon waits until its realm has every declared service, because its first task reads the realm's names when it starts.
  A declared realm can therefore bind a service created in the same description, and a new daemon in that realm receives it.
- Two realms can each serve a name that the other takes.
  In that case, one daemon starts with a name missing and has the name starting with its next task.
- An existing daemon stays as it is.
  When a switch adds a service to its realm, the daemon's running task lacks the new name: run `sealab daemon stop` and `sealab daemon start` to start a new task, adding `--now` at the start for a daemon with `--cron`.
- If a call is still waiting after ten seconds with no other call completing, `sealab-apply` ends with an error and its journal records the Linker's refusal for each remaining call.
  A service whose path leads nowhere fails in this way.

- Existing realms, daemons, and volumes stay as they are.
  A narrower description narrows nothing: changing a mount to `ro`, lowering a limit, or removing a bind leaves the existing configuration as it is.
- A realm that the module created receives any declared word, tether, or service that it lacks.
  A switch therefore restores any word or service that you removed manually from a realm created by the module.
  It does not add a new mount or apply a new limit, and the journal names any declared mount that the realm lacks.
- The unit's journal names a difference in six places while leaving the existing resource unchanged: a daemon's network, the rules of a root tether, the source of a root word, the source of a word in a realm directly below the root, the source of a directory volume, and the source of a service that a realm takes from below.
  It does not compare anything else.
- If a declared realm name already exists and the module did not create it, `sealab-apply` ends with an error.
  The module keeps the ID of each realm it created in the `sealab-nix` directory inside your state directory (by default `~/.local/state`).
- An image with a declared name is replaced, and the unit binds its word of the root again, so the next task of the word runs the new image.
- A switch never removes a realm, a daemon, or a volume.
  A realm removed from the description stays, along with its daemons.
- If the Linker refuses a call for another reason, `sealab-apply` ends with an error and does not run the remaining calls.

`sealab realm apply` does the same work for the inside of one realm from a text, and it also compares and narrows (`docs/reference/realms.md`, "A realm's inside as a text").
The module cannot use it because the host does not have a text for its root.

- A switch that changed the image for the Linker and the Runner, or changed a unit file, restarts both units after loading the new image, as in "Update an install".
  A switch that changed neither restarts neither.
- The telemetry service restarts when its image or unit file changed.
  Its store stays on disk in the state directory.
- Turning `telemetry.enable` off stops the telemetry service that the module started and removes its unit file, while keeping its store.
  This is the only thing that a switch stops.
  The Linker restarts without `--telemetry`, and the root no longer has `/telemetry`.
- Rolling back to an older generation works the same way: it restores that generation's image for both units, reloading it from the store if it was removed.
  It does not remove any realm that a newer description created.
- The switch does not stop or start daemons, so a running daemon's task keeps the image it started with unless the Linker replaces the task when restarting ("Update an install").
- A new image takes over the old image's name, and `sealab-apply` removes the old image after telemetry, the Linker, and the Runner have restarted and the image words of the root are bound again.
  It removes only an image replaced by its own load that has no name, and no other image.
- podman refuses to remove an image used by a container, such as a daemon task that started before the load.
  In that case, the image stays, the unit's journal notes it, and each later run of `sealab-apply` tries again.
- If an old image still has a name other than the Runner's `localhost/sealab-bound:ID` when `sealab-apply` checks, the unit forgets it even if that name is removed later, and removing it becomes your responsibility.
  An image with the Runner's name alone stays on the unit's list, and a later run removes it once no word leads to it.
  The unit never removes an old build of a declared image whose name changes with each build: that build keeps its name, and removing it is your responsibility.
- If the flake sets `inputs.sealab.inputs.nixpkgs.follows`, that nixpkgs must contain the version of Go that `go.mod` names.
- The module never removes a named image.

### Remove the module

Below, "the switch" means switching home-manager or NixOS to a description without the module or with `services.sealab.enable` set to false, not a run of `sealab-apply`.
The following comes from the machines in `nix/nixos-test.nix`, for the NixOS module and for home-manager as a NixOS module: switching while sealab is running, and switching after stopping its units.

What the switch does:

- Removes the `sealab` binary from the profile, so sealab commands cannot run after the switch.
- Leaves everything already running active: the Linker, the Runner, the telemetry service, and every task.
  With home-manager, the unit files and the skill are removed, so nothing from the module starts with the next user manager.
- Keeps all realms, their records in the state directory, images, volumes, and secrets.
  A later switch back to the module restores the same realms and daemons with their original IDs, and each daemon starts a new task.
- On NixOS, removes the `sealab` account and its group even while its user manager is running, so you can no longer run commands as that account.
  The `/var/lib/sealab` home directory stays, with podman's images, volumes, and links to Quadlet unit files, even when `services.sealab.user` gets another name.
  A later switch back to the module restores the account's previous user ID and group ID.
- The NixOS module turns podman on.
  When nothing else in your configuration enables podman, the switch removes the `podman` command.

Before the switch, while sealab is running:

- Remove any realm you do not want with `sealab realm remove`.
- Run `sealab skill remove` if `sealab skill setup` placed a skill, because neither module removes that file.

With the NixOS module and the `sealab` account, stop sealab as that account and then switch:

```
systemctl --user stop sealab-apply sealab-telemetry sealab-linker sealab-runner
systemctl --user stop sealab.slice
```

After these two commands, no sealab unit is active, podman lists no containers, and the switch does not start `sealab-apply` again.
Remove podman images and volumes before the switch, or remove the account's home directory as root after the switch.
If you switched first, run `systemctl stop user@UID.service` as root, using the user ID that the account had, to stop its user manager.

With home-manager, switch first and then stop what is running: reboot, or restart the account's user manager as root with `systemctl restart user@UID.service`, which stops every other unit for that account too.
Do not stop the units before switching.
When home-manager runs as a NixOS module, the switch then runs `sealab-apply` once more before removing the unit, so the Linker, the Runner, the telemetry service, and every daemon start again.
After the switch, the first of the two stop commands above fails as a whole and stops nothing because it names a unit that is gone.

Remove what remains manually as in "Stop and uninstall": podman images and volumes, secrets, and the `sealab` and `sealab-nix` directories in the state directory.
Remove those two directories together: a realm without the module's record in `sealab-nix` causes a later `sealab-apply` to end with an error.

Not tried: home-manager on a non-NixOS system; stopping units by name after the switch; another name in `services.sealab.user`; rebooting instead of restarting the user manager.

## Update an install

`sealab skill upgrade` gives the steps for updating and rolling back, both with Nix and manually.
Ask the new binary so you get the newest steps.
You can give an agent on the host this task: "Upgrade sealab, as `sealab skill upgrade` says."

For a manual update, run these commands in the checkout to build the new binary and ask it:

```
sealab skill changes > FILE
git rev-parse HEAD
git fetch --tags
git checkout VERSION
CGO_ENABLED=0 go build -o bin/sealab ./cmd/sealab
bin/sealab skill upgrade - < FILE
```

The second command prints the commit before the update, OLD: write it down.
VERSION is a tag such as `v0.1.0`, a commit, or `origin/main` for the newest code.
The last command prints the steps, followed by every `CHANGES.md` entry missing from FILE.
Continue with the "By hand" steps it prints, after their build step.
Those steps have you complete what any Do part asks for before restarting, and then ask the new binary whether its Linker can start:

```
bin/sealab linker --check
```

If this command returns an error, do not restart; take the way out that its output gives while the current Linker is still running.
Keep FILE and OLD: "A step back" in the upgrade topic starts with them, before any build.

- Restarting the Linker does not end any realm or task, except a task that an earlier version started with `task run` without `--detach`, which can end with its call.
- Restarting the Runner does not stop any task or end any `task run` call, but it cuts every active output follow (`docs/reference/tasks.md`, "A task's end").
- A running task keeps the image it started with.
  A task started later uses the new image of a word once you bind the word of the root again ("The words of the images").
- A running daemon task behaves the same way.
  "The daemons" in the upgrade topic explains which daemons to restart and how.
  It leaves a waiting daemon with `--cron` unchanged: its next task uses the new image.

After restarting both units, the Linker can log the warning `the Runner did not list the tasks`.
When a Linker with realms starts, it asks the Runner for its tasks, and the Runner may not be serving yet.
The Linker retries for up to 30 seconds.
If the Linker then starts, that warning is not a fault.
It is a fault if `journalctl --user -u sealab-linker` then logs the error `the Runner did not list the tasks within 30s`: the Linker does not start, keeps every record, and systemd starts it again.
Check `journalctl --user -u sealab-runner` to see why the Runner does not answer.

## Stop and uninstall

Stopping the Linker does not end any realm or task, except a task that an earlier version started with `task run` without `--detach`, which can end with its call.
Remove every realm first while the Linker is running: `bin/sealab realm list` lists them, and `bin/sealab realm remove NAME` stops every task in a realm and in every realm below it, and removes them.

```
systemctl --user stop sealab-linker sealab-runner sealab-telemetry
rm ~/.config/containers/systemd/sealab-runner.container ~/.config/containers/systemd/sealab-linker.container ~/.config/containers/systemd/sealab-telemetry.container
systemctl --user daemon-reload
cargo uninstall sealab-tether
rm -rf $XDG_RUNTIME_DIR/sealab ${XDG_STATE_HOME:-$HOME/.local/state}/sealab/output ${XDG_STATE_HOME:-$HOME/.local/state}/sealab/state
```

Because the units belong to the operator, sealab does not remove them or any of the operator's volumes.
Volumes owned by a realm are removed by running `sealab realm remove` on that realm; after uninstalling, `podman volume ls --filter label=sealab.realm` lists any remaining volumes, which you can remove with `podman volume rm`.
The command `rm -rf` above also removes the store of secrets, which is in the state directory.
The files of `~/.config/sealab/secrets`, the images, and the telemetry store (in `${XDG_STATE_HOME:-$HOME/.local/state}/sealab/services/sealab.telemetry.write`) remain on disk.
Remove manually anything that a later install will not need.

Any task still live is a unit named for its realm path, such as `sealab-realm-<id>-<id>.service`, in the slice `sealab-realm-<id>-<id>.slice`, and its container is `sealab-task-<id>`.
A realm is only a slice, and running `sealab realm remove` on its name stops it with every task in it.
Every realm slice is below `sealab-realm.slice`, which is below `sealab.slice`.
After uninstalling, these commands stop every remaining task and clear failed task units:

```
systemctl --user stop sealab.slice
systemctl --user reset-failed 'sealab-realm*'
```

Check that nothing remains:

```
systemctl --user list-units --all 'sealab-*' 'sealab.slice'
podman ps -a
```
