# Install and uninstall

## What the host needs

- Linux 6.12 or later with systemd, a user manager of systemd for your user, and rootless podman with Quadlet.
  `uname -r` shows the version of the kernel.
  The Runner does not start on an older kernel.
- A range of sub-ids for your user in `/etc/subuid` and `/etc/subgid`, which rootless podman needs.
- `/usr/bin/podman`, `/usr/bin/systemd-cat`, `/usr/bin/mkdir` and `/bin/sh`, at those paths but for NixOS, and `ip` for a service or a task with a network.
  Each of the first two is the default of a flag of `sealab runner` (`--podman`, `--systemd-cat`).
  NixOS has the first three in `/run/current-system/sw/bin`, and needs `virtualisation.podman.enable = true`.
  `sealab host install` takes that directory when `/usr/bin` holds no `podman` and it does, and the install then gives the Runner the two flags.
  The unit files of `units/`, which "Install" copies, name `/usr/bin/mkdir`, and the Runner's names neither flag, so on NixOS take the module or the profile ("Install with Nix").
- Go 1.27, the version that `go.mod` names, or a later one, and `git` for the repository.
- Without Nix, Rust 1.87 or later with Cargo and a linker (`cc`) for the build of `sealab-tether`, which writes the log of each task.
- The network at each build: Go fetches the modules of `go.mod`, Cargo fetches the crates that `tether/Cargo.lock` names, and podman fetches a Debian image and Debian's packages.
- A file system for `$XDG_STATE_HOME`, by default `~/.local/state`, that can free a range of a file (`FALLOC_FL_PUNCH_HOLE`), as ext4, XFS, Btrfs and tmpfs can.
  The Runner does not start where the file system of its output directory cannot free such a range, or does not show it as a hole to `SEEK_DATA`.
- For the service of a model: its key, and the host's certificate authorities, by default `/etc/ssl/certs/ca-certificates.crt`.
- For the image for the work alone: a static `jj` ("The images").
- For tethers alone, which give a task its network, and without Nix: `nft` and `ip` ("Tethers").

sealab runs on a host with systemd 259 and podman 5.7, and older versions are not tested.

## Install

A release is a tag `vMAJOR.MINOR.PATCH` of the repository.
`git tag` lists the tags, and `git checkout TAG` takes one.
A repository with no such tag has no release: stay on the commit that you cloned.
A tag with the suffix `-rc.N`, such as `v0.1.0-rc.1`, is a prerelease, which comes before the release `v0.1.0`.

Run every command from the repository root.
`loginctl enable-linger` needs no root on a host with systemd's own policy.
Without it, the user manager ends at the last logout, with every task, and no unit starts at a boot before a login.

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

The three units are the units of the system: the Linker, the Runner and telemetry.
Install them together, and update them together.
Every other service is a daemon or a task in a realm.
The build of telemetry needs a C compiler and the static C library of the host (`docs/reference/telemetry.md`, "The build").
On a host with neither, leave out its two builds and its unit: the Linker then drops its spans and counts them in its log.
To run no telemetry and get no such line, also take ` --telemetry %t/sealab/telemetry/telemetry.sock` out of the line `Exec` of the Linker's unit file, before the `daemon-reload`.

`cargo install` puts `sealab-tether` at `~/.cargo/bin/sealab-tether`, where the unit of the Runner names it.
Where your Cargo puts the program elsewhere, change the path after `--sealab-tether` in `~/.config/containers/systemd/sealab-runner.container` to the absolute path of the program before the `daemon-reload`.
The first build fetches the crates that `tether/Cargo.lock` names.

`systemctl start` returns when the three programs are ready to serve, because each unit has `Notify=true`.

The directory `~/.config/containers/systemd` is Quadlet's directory for a user whose `XDG_CONFIG_HOME` is not set.

This is the whole core.
These commands run a first task on it, which prints `hello`:

```
bin/sealab realm bind --image base=localhost/sealab-base:dev
bin/sealab realm new first --image base
bin/sealab task run --realm first base -- echo hello
bin/sealab realm remove first
```

The first command gives the root the word `base` for the image, and a realm directly below the root takes an image by a word of the root (see `docs/reference/realms.md`, "The words of the root").
`realm new` with no `--memory` and no `--processes` gives a realm directly below the root 2 GiB and 512 processes (see `docs/reference/realms.md`, "Names, labels, limits and depth").
No daemon serves a name yet, so the root holds the names of the system alone: those below `/sys`, and `/telemetry/read` and `/telemetry/write`.
The Linker's log then has lines `connection` with `status=404` and an empty `service` at a task's start, where the proxy of the task looks for `/sys/service`, a model and telemetry: that is no fault.

The commands of the documents are written as `bin/sealab` or as `sealab`: for the second form, link the binary into a directory of your `PATH`, as `ln -s "$PWD/bin/sealab" ~/.local/bin/sealab` does.

Check that the components run:

```
bin/sealab service list
bin/sealab realm list
```

The first command prints a table of the root's services, each with its protocol and its endpoints: those below `/sys`, the two below `/telemetry`, and each name that the root binds.
The second prints only the header `REALM  ID  HOLDS  RUNNING  ENDED` when the host has made no realm.
`bin/sealab service describe /sys/task` lists the endpoints of one service, each with the first sentence of its description, and `bin/sealab service describe /sys/task/Spawn` shows how to call one endpoint: its input, its output and examples.
When a unit does not start, `journalctl --user -u sealab-linker`, `-u sealab-runner` or `-u sealab-telemetry` holds the cause.

`docs/reference/host.md` says what sealab keeps on a host, where, and with what bounds.

### Tethers

A task gets a network from the *tethers* of its realm: the network reaches only what they lead to (`docs/reference/realms.md`, "A realm's tethers").
The program `sealab-tether` makes that network.
`sealab-tether` calls a rule of a tether an allowance, and the network that it makes an island.
A task has tethers when its start names no network and its realm holds them.
A host that lacks `nft` or `ip` has logs and makes no tether: a task that has tethers does not start there.
Such a host runs each task of a realm with no tether.
A host that lacks `nft` alone also runs each task that names a network.

Without Nix, the host needs `nft` and `ip` for tethers.
"Install" builds `sealab-tether` and gives the Runner its path, so tethers need no further step.

With Nix, the option `services.sealab.tetherPackage` has the package of this flake by default, which holds `nft` and `ip`.

#### The first tether

These commands give a task a network that reaches `example.com` on port 80 and nothing else, and then take the tether away:

```
bin/sealab realm bind --image base=localhost/sealab-base:dev --tether /web='out tcp to example.com:80'
bin/sealab realm new web --image base --tether /web
bin/sealab task run --realm web base -- curl -sSI http://example.com/
bin/sealab realm remove web
bin/sealab realm unbind --tether /web
```

For HTTPS, the rule of the tether is `out tls to example.com:443`, and the task needs an image that holds certificate authorities, as the base image of `images/base/Containerfile` does.

On a host that makes no tether, such as one that lacks `nft`, `docs/reference/realms.md`, "Networks of the host", gives the network that a task can name.

### An agent with a model

An agent needs an inference service and an image that holds its harness, the program that runs a model as an agent, such as Claude Code.
These commands stand on the core's, and the build of the agent image fetches the harnesses from the network.
The build needs the sha256 of the Codex package, whichever harness you run.
It is in the asset list of the release `rust-v0.172.0` of `openai/codex` on GitHub, for the asset `codex-package-x86_64-unknown-linux-musl.tar.zst`: put it in place of `SHA256` below (see "The images" for arm64).
The build warns that the sha256 argument of the other architecture, `CODEX_SHA256_ARM64` on amd64, has no value: the warning is expected.

```
CGO_ENABLED=0 go build -o bin/sealab-svc-anthropic ./cmd/sealab-svc-anthropic
cp /etc/ssl/certs/ca-certificates.crt bin/
podman build -t localhost/sealab-svc-anthropic:dev -f images/svc-anthropic/Containerfile bin
podman build -t localhost/sealab-agent:dev \
  --build-arg CODEX_SHA256_AMD64=SHA256 -f images/agent/Containerfile bin
```

If you placed the key already, leave out the next two commands.
Else run them alone: the second waits for the key. Paste the key, then press Enter.

```
install -d -m 700 ~/.config/sealab/secrets/anthropic
(umask 077; systemd-ask-password -n "API key:" > ~/.config/sealab/secrets/anthropic/key)
```

```
bin/sealab realm bind --image anthropic=localhost/sealab-svc-anthropic:dev --tether /net/anthropic='out tls to api.anthropic.com:443'
bin/sealab volume new anthropic.key --dir ~/.config/sealab/secrets/anthropic
bin/sealab realm new anthropic --image svc=anthropic --tether /net/anthropic --volume anthropic.key:key:ro --bind /telemetry/write
bin/sealab daemon new anthropic --realm anthropic --serve anthropic svc -- --name anthropic --key /vol/key/key
bin/sealab realm bind --bind /anthropic=./anthropic/anthropic

bin/sealab realm bind --image agent=localhost/sealab-agent:dev
bin/sealab realm new reef --bind /model/anthropic=/anthropic --bind /sys/service --image agent
bin/sealab task run --realm reef agent -- claude 'What can you reach from here?'
```

The first five commands start the service as a daemon in the realm `anthropic`, which holds the key and a tether to the provider, and give the root its name.
On a host with no telemetry, leave out `--bind /telemetry/write`.
`agent` is the realm's word for the image, and `claude` is the program that the task runs.

The agent's steps come on standard error and its answer on standard output, so a terminal shows the start of the answer twice.
Add `2>/dev/null` to see the answer alone.

The key is an API key of Anthropic or a token of `claude setup-token` (see `docs/reference/inference.md`, "The key file").
The two commands give the key's directory the mode 0700 and a new file the mode 0600.
The second command also replaces a key: `docs/reference/inference.md`, "The key file" says what a call meets meanwhile.
The name of the service is your choice: where another document writes `main.anthropic`, write `anthropic` on this host.
The name of the secret's directory need not be the name of the service.
`docs/reference/inference.md`, "Install a service" says what each command does, and how to remove the service.

### An agent that works on your files

This example gives an agent a copy of the directory `~/notes`, and takes one file of its work back.
It stands on "An agent with a model".

```
bin/sealab volume new notes
bin/sealab realm new desk --bind /model/anthropic=/anthropic --image base --image agent \
  --volume notes:work --workdir /vol/work
tar -C ~/notes -c . | bin/sealab task run -i --realm desk base -- tar -C /vol/work -x
bin/sealab task run --realm desk agent -- claude 'Read the files here. Write what is still to do in todo.md.'
bin/sealab task run --realm desk base -- cat /vol/work/todo.md > ~/notes/agent-todo.md
bin/sealab realm remove desk
bin/sealab volume remove notes
```

The third command copies your files into the volume, and the fifth writes the result into `~/notes`.
The last two remove the realm, and then the volume with the copy.
The agent can change and delete every file in `/vol/work`, and it can send what it reads there to its model.
It cannot reach `~/notes`.
`sealab volume new NAME --dir DIR` lends a directory itself in place of a copy.
The user of the images here is not your user: a task reads and writes there only what the modes of the files allow any other user (`docs/reference/volumes.md`, "A volume of a directory of the host").
A copy is safer than the one original that you have.

### The other services

Each one is a binary and an image, and its own document says how to start it; the steps that start `sealab-svc-antigravity` and renew its login are in `docs/reference/inference.md`, "The Antigravity service", those that start `sealab-svc-jev` are in "The Jev service", and those that start `sealab-svc-tinker` are in "The Tinker service".
Those that start `sealab-svc-items` are in `docs/reference/services.md`, "A list of open items".

```
cp /etc/ssl/certs/ca-certificates.crt bin/
s=openai    # or antigravity, jev, tinker, llama, git, items
CGO_ENABLED=0 go build -o bin/sealab-svc-$s ./cmd/sealab-svc-$s
podman build -t localhost/sealab-svc-$s:dev -f images/svc-$s/Containerfile bin
```

Set `s` to the service that you want, and run the commands once for each.

### The images

An image can stand on another, or hold the binary of another, so build in this order:

1. `localhost/sealab:dev`, the image `sealab` of the Linker and the Runner, and `localhost/sealab-svc-telemetry:dev`, that of telemetry: "Install".
2. `localhost/sealab-base-lower:dev`, the stage `lower` of the base image, and then `localhost/sealab-base:dev`, the base image: "Install".
3. `localhost/sealab-svc-NAME:dev`, the services: "An agent with a model" and "The other services".
4. `localhost/sealab-agent:dev`, the agent image: "An agent with a model".
5. `localhost/sealab-work-lower:dev` and then `localhost/sealab-work:dev`, the image for the work: below.
6. `localhost/sealab-work-agent:dev`, the agent image on the image for the work: below.

The Tinker image, `localhost/sealab-tinker:dev`, needs step 2 (`docs/reference/inference.md`, "The Tinker service").
The bridge image, `localhost/sealab-bridge:dev`, stands on no other image, and the comment at the head of `images/bridge/Containerfile` gives its commands: the `cargo build`, the `cp` and the `podman build`.

The base image is a build from the same binary (see `docs/reference/agents.md`, "The images").
Its stage `lower` is the base image without the binary, and the agent image, the image for the work and the Tinker image stand on it, as `localhost/sealab-base-lower:dev`.

The agent image is layers on the stage `lower` of the base image, with the binary of the base image, so it needs both builds of the core (see `docs/reference/agents.md`, "The agent image").
Its build context is `bin`, which holds the program that makes and renews the login of `agy`, as the build of `localhost/sealab:dev` needs it too.
For an arm64 host, give `CODEX_SHA256_ARM64`, the sha256 of `codex-package-aarch64-unknown-linux-musl.tar.zst`.
Nobody has built this image for arm64.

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
The stage `lower` holds all of the image but the binary, and the image's top layer copies the `sealab` of the base image.
Build it again after each build of the base image, and after a change of `go.mod`.

The image of an agent that works on sealab is a build of `images/agent` on the stage `lower` of the image for the work, under the name `sealab-work-agent`:

```
podman build --build-arg BASE=localhost/sealab-work-lower:dev -t localhost/sealab-work-agent:dev \
  --build-arg CODEX_SHA256_AMD64=SHA256 -f images/agent/Containerfile bin
```

Build each image again after the build that it stands on, and after each build of the base image, whose binary it holds.

`localhost/sealab:dev` holds the static binary `sealab`, its links `sealab-proxy`, `git-remote-sealab`, `claude`, `codex`, `agy` and `sealab-claude-inbox`, the module `python/sealab.py` and the program `sealab-agy-login`.
The image of each service of a model but `llama` holds the static binary of the service and the certificate authorities of the host that built it.
On a host whose bundle of certificate authorities is at another path, copy that file to `bin/ca-certificates.crt`.
`localhost/sealab-svc-llama:dev` holds llama.cpp's server at `/opt/llama`, the CUDA run-time libraries that it loads, and the binary `sealab-svc-llama`.
It holds no model.
Its build fetches Debian's packages, with CUDA from Debian's section `non-free`, and llama.cpp's source at one commit, which a sum checks.
On one host with 16 cores, the first build took about 8 minutes.
The first stage is about 7 GB, and the image is about 1 GB.
The build compiles CUDA for one GPU architecture, `CUDA_ARCH`, which is 86 by default: for another GPU, give `--build-arg CUDA_ARCH=NUMBER`.
A later build that changes only the binary takes seconds.
`localhost/sealab-svc-git:dev` holds the static binary `sealab-svc-git` on Debian 13 slim, with git and the client of SSH, which the build fetches from Debian.
`localhost/sealab-svc-items:dev` holds the static binary `sealab-svc-items` and no other file.

### A task of an image of your own

The Runner can mount sealab into each task, so that an image needs no part of it (`docs/reference/images.md`).

### The words of the images

A realm directly below the root takes an image by a word of the root.
Give the root a word for each image that you built, once:

```
bin/sealab realm bind --image base=localhost/sealab-base:dev \
  --image agent=localhost/sealab-agent:dev --image work=localhost/sealab-work:dev
bin/sealab realm show
```

The second command prints the words of the root with their sources.
The examples of the other documents take these words, as in `sealab realm new dev --image base`.
The words stay after a restart and a reboot, and a build of an image under the same name needs no new command.
`docs/reference/realms.md`, "The words of the root", says how a word gets a new source and how it goes.

## Install with Nix

Nix installs sealab with the module `services.sealab`, or with a profile.
Take the module for a host whose configuration Nix states, and else the profile.
Do not take both: `sealab host install` refuses a host where the module runs sealab.

### With a profile

The host needs the first three lines of "What the host needs" and its line on `$XDG_STATE_HOME`, and Nix with the features `nix-command` and `flakes`.
It needs no Go and no clone of the repository.
On NixOS, state `virtualisation.podman.enable = true` in the configuration of the system.

```
nix profile add github:olix0r/sealab/stable
sealab host install
```

The first command builds the programs and the images, and puts them in your profile.
The second sets sealab up from them (`docs/reference/command-line.md`, "Setting a host up").
`stable` is the branch of the newest release, and an upgrade follows it.
A tag in its place, as in `github:olix0r/sealab/v0.1.0`, keeps the profile at that version.
`git+https://tangled.org/olix0r.net/sealab?ref=stable` gives the same.
The Runner's unit names `sealab-tether` by its path in the profile, which stays through an update.
`nix run` gives no such path, so `sealab host install` refuses it.

`nix profile upgrade --refresh sealab` and `sealab host install` update the install, and `sealab skill upgrade` gives the steps around them.
Without `--refresh`, Nix can go on for an hour with the commit that it last found at `stable`.
To remove it, run `sealab host uninstall`, and then `nix profile remove sealab`.

### With the module

On a host with Nix, the module `services.sealab` of this repository's flake installs sealab for one user, with no build by hand.
The flake has the module for home-manager, and for NixOS ("For an account of NixOS").
The host needs the first three lines of "What the host needs" and its line on `$XDG_STATE_HOME`, and linger as in "Install".
It needs no Go and no clone of the repository.

In the flake of your home-manager configuration, add the input and the module:

```
inputs.sealab.url = "github:olix0r/sealab/stable";

modules = [
  sealab.homeModules.default
  { services.sealab.enable = true; }
];
```

The flake gives the same module as `homeManagerModules.default`, the name that older flakes use.
The module names each program of the host in the directory `services.sealab.hostPrograms`, by default `/usr/bin`.
On NixOS, set it to `/run/current-system/sw/bin`.

A switch of home-manager places files and does no work of its own.
It puts the command `sealab` in your profile, and it places the Quadlet units of the Linker, the Runner and the telemetry service, and one unit of your user, `sealab-apply`, which does the work in this order:

- It loads the images `localhost/sealab:dev` and `localhost/sealab-base:dev` in your podman. A load that fails ends the unit, and a Linker and a Runner that run stay as they are.
- It loads the image `localhost/sealab-svc-telemetry:dev` and starts telemetry, or starts it again when its image or its unit file is new. The unit file is that of `units/`, without its target and with `mkdir` at the path of the host. A failure of this step does not stop the unit there: the unit goes on, and ends with an error after all else.
- It starts the Linker and the Runner by the same rule. Nothing else starts the three: the module writes their unit files with no target that wants them, so that none starts before its image is there.
- It gives the root the word `base`, and makes what the description states ("A description of the root").
- At its end it says that the Linker which runs has the build of the command, by `/sys/version`, or it fails.

Nix builds both images, and the base image holds the tools of nixpkgs, not of Debian (`docs/reference/building.md`, "A build with Nix").
home-manager starts the unit when a switch changed its script, and waits for it, and your user manager starts it at a boot.
A switch whose unit fails still ends with the status 0: it prints `sealab-apply.service failed`, and `journalctl --user -u sealab-apply` holds the cause.
After a repair of the cause, `systemctl --user restart sealab-apply` runs the unit again.

home-manager starts no unit in a user manager that is still starting, and a user manager reads the units that are in the home when it starts.
So with home-manager as a module of NixOS, a boot into a configuration that places units which the home did not hold can leave them unstarted for a user that lingers, until the user manager starts again.
The first boot of a machine that is built with the configuration is such a boot.
Order the user manager after the activation, with the user's id and name:

```
systemd.services."user@1000" = {
  overrideStrategy = "asDropin";
  after = [ "home-manager-alice.service" ];
};
```

`sealab realm new first --image base` and `sealab task run --realm first base -- echo hello` then work.
`sealab top` shows the realms and the tasks, and it reads the tokens of model calls from the telemetry service.
The service counts the tokens of a call to a server that the caller reaches by a bind, when the realm of that server holds `/telemetry/write` (`docs/reference/connect.md`, "Records").
`services.sealab.telemetry.enable = false` leaves the service out, and `services.sealab.telemetry.image` names another build of its image.
With the service left out, the root holds no `/telemetry`, so a realm that states `/telemetry/write` is refused: the unit ends with an error, and with the refusal of that bind.
Where you placed a telemetry unit by hand, `sealab-telemetry.container` or `sealab-svc-sealab.telemetry.write.container` of an earlier version, stop the unit and remove its file before the switch: two units must not write one store.
A realm sends telemetry of its own with the service `/telemetry/write` in its `bind`, and the variables of the harness in its `env` (`docs/reference/telemetry.md`).

With `services.sealab.sealabImage = true;`, the Runner has the flag `--sealab-image localhost/sealab:dev`, so a task runs any image (`docs/reference/images.md`).
The option is off by default.
A switch to another build of that image starts the Runner again.
`services.sealab.caFile` gives the Runner its flag `--ca-file`: the path of the host's certificate authorities, or `""` to give no task a bundle (`docs/reference/images.md`, "The certificates of the host").
With no value, the Runner takes its own default.

### For an account of NixOS

The module of NixOS states sealab for one account in the configuration of the system, with no home-manager:

```
imports = [ sealab.nixosModules.default ];
services.sealab.enable = true;
```

- It makes the account `sealab`, a regular user with its home in `/var/lib/sealab`. `services.sealab.user` names another regular user, which your configuration states. A system user does not serve: journald keeps a journal of its own for a regular user alone, and `journalctl --user` reads there what the units of sealab say.
- It gives the account linger and a range of sub-ids, and it turns podman on.
- It places the unit `sealab-apply` where every user manager reads it, with a condition that holds for the account alone. The unit links the unit files of the Linker, the Runner and telemetry in the home of the account. The account's own user manager runs all three, and no part of sealab runs as root.
- It takes the same description, in the same options, but for `skill` ("The skill of an agent of the host").

A command runs as the account, with the runtime directory of its user manager:

```
sudo -iu sealab
export XDG_RUNTIME_DIR=/run/user/$(id -u)
sealab realm show
```

After a switch of the system, the account's user manager starts `sealab-apply` again when its script changed, also while the unit runs.
The switch does not wait for the unit and does not report its failure: `journalctl --user -u sealab-apply`, as the account, holds it.

### Without flakes

`default.nix` gives the same packages and the same modules to a configuration that uses no flake:

```
let
  sealab = import /path/to/sealab { inherit pkgs; };
in
{
  imports = [ sealab.nixosModules.default ];
  services.sealab.enable = true;
}
```

`sealab.homeModules.default` is the module of home-manager, `sealab.packages` holds the packages, and `sealab.lib` holds `fragments` and `shellImage`.
`sealab.packages.sealab-tether` holds `sealab-tether`, with the `nft` and the `ip` that it runs: it is the default of `services.sealab.tetherPackage`.
`pkgs` is a nixpkgs with the Go that `go.mod` names: today the unstable channel alone holds it, and `flake.lock` names a revision that builds.

### A description of the root

The module names no service.
A service is a daemon in a realm, and the options state one with the members of `sealab realm new` and `sealab daemon new`:

| Option of `services.sealab` | What a switch makes |
|---|---|
| `images.WORD` | A word of the root for an image, from a package that writes an image to its standard output, as `dockerTools.streamLayeredImage` of nixpkgs makes one. The image has a name that begins with a host, such as `localhost/NAME`, and a stated `tag` |
| `networks.WORD`, `devices.WORD` | A word of the root for a network or a device, with its source of the host |
| `tethers."/PATH"` | A tether of the root, with its rules, with `;` between two. |
| `directories.NAME` | A volume of a directory of the host |
| `services."/PATH"` | A service of the root, with the local path `./REALM/NAME` that leads down to its daemon |
| `realms.NAME` | A realm below the root |

A realm has `bind`, `images`, `networks`, `devices`, `tethers`, `volumes`, `env`, `workdir`, `memory`, `processes` and `cpus`, the `directories` that it owns, the `services` that it takes from below itself, its `daemons`, and the `realms` below it.
A daemon has `image`, `network`, `devices`, `serve`, `args`, `env`, `workdir` and `cron`.

A service is written as a path, as the commands take it: `/NAME` and `/NAME/NAME` are paths that a realm is given, and `./REALM/NAME` is a local path, to a name below the realm.
A `bind` is `/PATH`, or `/PATH=/SOURCE` for a path of the maker under another path, such as `/telemetry/write` or `/model/anthropic=/anthropic`.
An entry of `tethers` of a realm has the same two forms, for a tether of the maker.
The module checks, when the description is built, that each part of a path is a letter and then letters, digits, `.`, `_` or `-`, and it refuses a local path of one part.
The Linker makes every other check when the unit runs, and a refusal there ends the unit with the Linker's message.

Each value of the description is in the store, and every user of the host reads the store.
A secret goes in a directory of the host, as a volume, and never in an argument or a variable.
The module refuses a directory that is a path of the store.

### A fragment

A *fragment* is a value that states one service in those options, and `nix/fragments.nix` holds the fragments of this repository.
For an agent with a model, place the key as in "An agent with a model", in a directory that the account of sealab reads, and add one fragment to the modules:

```
(sealab.lib.fragments.anthropic { secret = "/home/me/.config/sealab/secrets/anthropic"; })
```

A switch then makes the realm `svc/anthropic` with a daemon that serves `anthropic`, gives the root the service `/anthropic`, and gives the root the words `agent` and `ant`.
On a host whose module runs the telemetry service, each fragment binds `/telemetry/write` in `svc` and in the realm of its service, so its server sends the span of each call.
`sealab realm new reef --bind /model/anthropic=/anthropic --bind /sys/service --image agent` and `sealab task run --realm reef agent -- claude 'What can you reach from here?'` then work.
The image `agent` then holds the harness Claude Code, the build that `images/agent/Containerfile` names.
Its entry point is the proxy, and `claude` in it is the front (see `docs/reference/agents.md`, "The fronts").

The service reaches the host of its provider and no other, through a tether.
The Runner does not start on a kernel before Linux 6.12, so no daemon of a fragment starts there.

- The same holds for each service of a fragment, and for `git` when you state its rules (below). The tether of the service `NAME` is `/net/NAME` of the root, that of the renewal of a login is `/net/NAME-login`, and `sealab realm show` prints their rules.
- **A daemon that is there keeps its network**, on a host that had it before the module had `sealab-tether`, or before the fragments stated a tether: a switch gives the realm the tether and leaves the daemon. The journal of `sealab-apply` names each such daemon, with the command that replaces it. `antigravity` has two: its service, and `renew` in `svc/antigravity-login`.
- The inference fragments give the root no word for a network. State each one that a realm of your own takes, in `services.sealab.networks` (`docs/reference/realms.md`, "Networks of the host").

The fragment `openai` states the inference service for OpenAI in the same form, for the harness Codex (`docs/reference/inference.md`, "The OpenAI service"):

```
(sealab.lib.fragments.openai { secret = "/home/me/.config/sealab/secrets/openai"; })
```

- `secret` is a directory of the host that holds an API key in the file `key`, of mode 0600.
- With `login = true`, the directory holds the file `auth.json` of a login of the Codex CLI with an account, in place of a key. `CODEX_HOME=DIR codex login --device-auth` on the host makes it. The service reads it and never makes it fresh: a login that nobody uses with the CLI of the host and that directory goes stale, and each call then gets 401 (`docs/reference/inference.md`, "An account login").
- The directory is of mode 0700 and belongs to the account of sealab, as the directory of a key does. On NixOS that account is the one of the module, so the login runs as that account.
- A change of `login` reaches no daemon that is there: remove the daemon and start the unit again, as the text on the fragment `git` below says.

A switch then makes the realm `svc/openai` with a daemon that serves `openai`, and gives the root the service `/openai` and the words `agent` and `oai`.
`sealab realm new pair --bind /model/openai=/openai --bind /sys/service --image agent` and `sealab task run --realm pair agent -- codex 'What can you reach from here?'` then work.

The fragment `antigravity` states the inference service for the harness `agy`, on a Google account's subscription (`docs/reference/inference.md`, "The Antigravity service"):

```
(sealab.lib.fragments.antigravity { secret = "/home/me/.config/sealab/secrets/antigravity"; })
```

`secret` is a directory of the host of mode 0700 that holds the login and nothing else, and that the account of sealab owns.
Make it, with `install -d -m 700`, and switch.
A directory that is not there ends the unit of the switch before it makes a daemon, also the daemons of the other fragments: make it, and start the unit again with `systemctl --user restart sealab-apply`.
A switch then makes the realm `svc/antigravity` with a daemon that serves `antigravity`, and gives the root the service `/antigravity` and the words `agent`, `antigravity` and `agy-login`.
Until a login is there, the service refuses to start, and its daemon starts it again, at most a minute apart.
So `sealab service list` says that `antigravity` does not answer, and the service serves within a minute of the login.
Then make the login, once, at a terminal, as the account of sealab, when `systemctl --user is-active sealab-apply` says `active`: the image is there from then.
The source of the mount is the value of `secret`:

```
podman run --rm -it --pull=never --read-only --tmpfs /tmp --tmpfs /var/tmp \
  -v /home/me/.config/sealab/secrets/antigravity:/run/sealab/secret \
  localhost/sealab-agy-login:dev sealab-agy-login
```

The program runs `agy login --no-browser`, which prints an address to open and takes a code, and puts the login in the directory as the file `antigravity-oauth-token`.
On NixOS the account of sealab is that of the module, and "For an account of NixOS" says how to act as it; its directory is below its own home, such as `/var/lib/sealab/secrets/antigravity`.
`sealab realm new trio --bind /model/antigravity=/antigravity --bind /sys/service --image agent` and `sealab task run --realm trio agent -- agy 'What can you reach from here?'` then work.

A login ends within the hour, and the service never renews one.
So the switch also makes the realm `svc/antigravity-login`, which holds the directory writable, with the daemon `renew`.
The daemon starts a task at each second minute, which runs `sealab-agy-login --renew` (`docs/reference/inference.md`, "The renewal").
The task does nothing for a login that lasts more than 230 seconds, and it is the root of its container, which is the owner of the directory on the host.
Until a login is there, each task says that there is none to renew; `sealab task list --realm svc/antigravity-login` names the tasks, and `sealab task output` shows the line of one.
When the renewal keeps failing on a network that works, make a new login by the same command.

A fragment of an inference service brings its harness.
Each image of the agents of the description holds the harnesses that the description states in the option `harnesses`: `anthropic` states `claude`, `openai` states `codex`, and `antigravity` states `agy`.
So with one of the fragments the images hold one harness, and with all three they hold all three.
The rule holds for the image `agent`, for the image `work` of the fragment `git`, for the package `dev-image`, and for an image of `sealab.lib.shellImage`.
Nix fetches no harness that the description does not state.
With no harness stated, an image of the agents holds the harnesses that its package builds, and Nix fetches those: all three for `dev-image`, and Claude Code for each other image unless its call of `sealab.lib.shellImage` names others.
The harnesses that are stated take the place of that default.
So a description that runs a harness whose fragment it does not use states that harness itself, beside the fragments: one that serves Anthropic by a daemon of its own and adds the fragment `openai` states `services.sealab.harnesses = [ "claude" ];`.
A description that drops a fragment drops its harness: the realm of the old service stays, as a switch removes no realm, and the images lose the program, so a task that runs it ends with 127.
An image that a caller changed with `override` stays as it is.

The fragment `git` states the git service for one remote, so that a task with no key and no network clones, fetches and pushes (`docs/reference/git.md`):

```
(sealab.lib.fragments.git {
  remote = "git@example.org:me/project.git";
  secret = "/home/me/.config/sealab/secrets/git";
  state = "/home/me/.local/state/sealab-git";
  allow = [ "refs/heads/dev/*" ];
})
```

- `remote` is the URL of the remote, as git takes it.
- `secret` is a directory of the host that holds the private key of SSH in the file `key`, of mode 0600, and the remote's host key in the file `known_hosts` (`docs/reference/git.md`, "The key of SSH"). A remote that needs no key, such as a public one over HTTPS, takes no `secret`. The service takes no other credential: put no password and no token in the URL, because each value of the description is in the store, and the fragment refuses a URL with a password, and a URL of HTTP with a user part.
- `state` is a directory of the host for the service's copy of the remote. Make it before the switch, with `install -d -m 700`: a switch makes no directory of the host. A `state` or a `secret` that is not there ends the unit before it makes a daemon, also the daemons of the other fragments. Each use of the fragment has a `state` of its own.
- `allow` holds the patterns of the refs that a task may push. With none, the service pushes no ref.
- `tether` holds the rules that reach the remote, with `;` between two, such as `tether = "out tls to example.org:443"`, or `"out tcp to example.org:22"` for a remote over SSH. A remote can redirect git to another host, and then both need a rule: `https://tangled.org` does. `sealab task output --tether` of the daemon's task names each host that it was refused.
- `network` is the word of the root for a network that reaches the remote, by default `inet`. The service has it when you state no `tether`. For a remote on the host itself, state a word of a network with the option `-T,22` (`docs/reference/realms.md`, "Networks of the host").
- `name` is the name of the service, by default `git`, and `realm` the name of its realm below `svc`, by default the same. A name of a service with a dot or an upper-case letter is no name of a realm, so give `realm` beside it. `anthropic` takes the two in the same way.

A switch then makes the realm `svc/git` with a daemon that serves `git`, gives the root the service `/git`, and gives the root the words `git`, for the image of the service, and `work`, for the image of the agents with `git`, `jj` and `patch`. Without `tether` and `network`, the root also gets that default word.
A realm with `bind = [ "/git" ]` and `images = [ "work" ]` then runs `git clone sealab::git DIR` and `git push origin HEAD:refs/heads/dev/change`, or `jj git clone sealab::git DIR` and `jj git push --bookmark dev/change`.
A task commits as `sealab work <work@sealab.invalid>`, the identity of each image of the agents of Nix.
The guide starts an agent with the word `agent`: a realm of a team whose agents work on the repository states `images = [ "work" "agent=work" ]`, so that the word leads to the image with git.
After the switch, `sealab task run --realm REALM work -- sealab service call git/Refs` answers with the refs of the remote when the service reaches it. A wrong mode of the key or no `known_hosts` passes the switch, and the daemon's task then ends again and again: `sealab daemon list --realm svc` counts its starts.

The daemon keeps the flags that it was made with ("What a switch does, and what it leaves").
So a change of `allow`, of `remote`, of `tether` or of `network` reaches no service that runs, and a narrower `allow` still pushes the old refs.
Remove the daemon with `sealab daemon remove --realm svc/git git`, and start the unit again with `systemctl --user restart sealab-apply`.
For a changed `tether`, give the root the new rules between the two, with `sealab realm bind --tether /net/git='RULES'`: a switch leaves a tether that the root holds, and the Linker refuses new rules while the daemon runs.
A new `remote` also needs an empty `state`, because the service refuses a copy of another remote, and a `secret` that comes later needs a new realm: remove `svc/git` first.
A second remote is a second use of the fragment with another `name`; a realm takes it as `git` with `bind = [ "/git=/NAME" ]`.
The realm of the daemon holds the key, so state no other daemon and no other name there.

Another flake can hold fragments of its own.
Two fragments may state one realm, such as `svc`: their words and the realms below it are joined.
A second use of one fragment takes another `name`, and so another realm and daemon.

### The tools of a project

An agent can have the tools of a project beside the tools of the base image.
`sealab.lib.shellImage` makes the image of the agents, with the harnesses of the description, from one shell of `mkShell`:

```
services.sealab.images.dev = sealab.lib.shellImage {
  name = "myproject-dev";
  shell = myproject.devShells.x86_64-linux.default;
};
```

A switch gives the root the word `dev`, and a task of `sealab realm new work --bind /model/anthropic=/anthropic --image dev` has the programs of that shell.
`sealab task run --realm work dev -- go test ./...` runs a program of the shell, and `sealab task run --realm work dev -- claude 'the task'` starts an agent that has the same programs.

- The image holds the programs of the packages that the shell names. A program of the shell stands before a program of the base image with the same name.
- Give the image a name that no package of sealab has: `localhost/sealab-dev:dev` is the package `dev-image`.
- It does not hold the shell's variables or its hook, a package that another package asks for, or the C compiler that `mkShell` adds to a shell by itself. A tool that finds its parts through a hook, such as `pkg-config`, does not find them.
- The packages come from the nixpkgs of the shell. sealab and the tools of the base image come from the nixpkgs of sealab's flake.

### The skill of an agent of the host

An agent that you prompt on the host reads the skill `sealab`, which tells it to run `sealab skill` (`docs/reference/agents.md`, "The guide and the skill").
The guide is the same for each install, and does not say that Nix states this one.
The module of home-manager places the skill with a paragraph that says it, from two options:

```
services.sealab.skill = {
  description = "/home/me/home/flake.nix";
  switch = "home-manager switch --flake /home/me/home#me";
};
```

- `description` is the file that states your sealab, as the agent opens it: an absolute path, and no path of the store. `switch` is the command that the agent runs after a change of it. State both, or neither. A value holds no backtick and no new line.
- A switch then places `~/.claude/skills/sealab/SKILL.md`, where Claude Code looks when `CLAUDE_CONFIG_DIR` is not set. The module places it nowhere else.
- The file holds each line that `sealab skill setup` of the package writes, but the comment that names that command, and then the paragraph. The paragraph tells the agent where the description is, which command switches, how to see that a switch failed, what a switch leaves as it is, that a tool is a package in an image under a new word, the form of `sealab.lib.shellImage`, and which commands on the host name a realm.
- By default, home-manager stops a switch at a file that it did not place. If the home holds a skill from `sealab skill setup`, run `sealab skill remove` first, or move the file away when that command refuses it.
- With neither `CLAUDE_CONFIG_DIR` nor `CODEX_HOME` set, `sealab skill setup` and `sealab skill remove` refuse the file of the module, because its content is not theirs. Their message says to move the file away: do not, because the two options place it and remove it.
- The module of NixOS has no such option and places no skill.

On NixOS, with the account `sealab` of the module, an agent that works with that sealab runs as that account ("For an account of NixOS").
The account places the skill of the package itself, which has no paragraph on Nix:

```
sudo -iu sealab
export XDG_RUNTIME_DIR=/run/user/$(id -u)
sealab skill setup
```

The module installs no agent: the program of the agent and its login are the account's own.
That agent cannot change the configuration of the system, and it cannot run the switch of the system.
So give it these lines, in its prompt or in the instructions file of the directory where it starts:

```
Nix states this sealab in the configuration of the system, which you cannot change.
Make by a `sealab` command what need not stay.
Do not make a realm that must stay: name it to me with its options, and I state it and switch.
A stated realm that a command made ends the unit `sealab-apply` with an error.
A tool is a package in an image. Do not give a realm a network to fetch one: name the package to me.
```

With your own account in `services.sealab.user`, the agent runs as you, and the same lines hold but for what your account may do as root.
A user of NixOS who has home-manager can take the module of home-manager in place of the module of NixOS, and state the two options.

`docs/reference/nix-first-hour.md` walks from no sealab to the first prompt.

### What a switch does, and what it leaves

To update sealab, take the steps of `sealab skill upgrade`.
An update is `nix flake update sealab` and a switch, and the new binary gives its steps before the switch: `sealab skill changes | nix run --inputs-from . sealab#sealab -- skill upgrade -`.
A step back has its own steps: the topic gives them, and `sealab skill upgrade -` of the version that you leave, with the list of the older one, gives the Going back parts.

Before a switch changes anything, it asks the new binary whether its Linker can start with the records of the host, with `sealab linker --check` (`docs/reference/host.md`, "The records of the Linker").
home-manager does so in `home.activation`, and a module of NixOS in `system.preSwitchChecks`, which runs as root and reads the state of the account.
A nixpkgs with no `system.preSwitchChecks` has no check for the module of NixOS.
At a refusal the switch ends with the line of the Linker, which gives the way out, before home-manager or NixOS changes anything.
With home-manager as a module of NixOS, the refusal stops the activation of home-manager alone, and the rest of the switch of the system goes on.
A first install passes, and a check that cannot run says so and does not stop the switch.

The unit `sealab-apply` makes what the description states and the host lacks.
It runs at each boot, and after each switch that changed the description or an image.
Below, "a switch" is one run of that unit.
It makes each realm before the realms below it, with the volumes that it owns.
It then makes the services that a realm takes from below, the binds of the services that a maker lends, and the daemons.
It tries a call again when the Linker says that a name is not there yet, so the description needs no order.
On a machine with no network, each start of the Linker and the Runner waits about 85 seconds, because a unit of Quadlet waits for the network of the system.

- A daemon that the switch makes waits until its realm has each stated service, because its first task reads the names of the realm at its start. So a stated realm can bind a service that the same description makes, and a new daemon of that realm has it.
- Two realms can each serve a name that the other takes. Then one daemon starts with a name missing, and it has the name from its next task on.
- A daemon that is there stays as it is. When a switch adds a service to its realm, its task that runs lacks the name: `sealab daemon stop` and `sealab daemon start` give it a new task, and a daemon with `--cron` needs `--now` at the start for that.
- A call that still waits after ten seconds with no other call done ends the unit with an error, and its journal holds the Linker's refusal of each call that is left. A service with a path that leads nowhere ends so.

- A realm, a daemon or a volume that is there stays as it is. A narrower description narrows nothing: a mount that goes to `ro`, a lower limit and a bind that is no longer stated all stay.
- A realm that the module made gets each stated word, each stated tether and each stated service that it lacks. So a switch gives back a word or a service that you took from such a realm by hand. It gets no new mount and no new limit, and the journal names a stated mount that it lacks.
- The journal of the unit names a difference in six places, and the thing stays: the network of a daemon, the rules of a tether of the root, the source of a word of the root, of a word of a realm directly below the root, of a volume of a directory, and of a service that a realm takes from below. It compares nothing else.
- A realm of a stated name that the module did not make ends the unit with an error. The module keeps the id of each realm that it made in the directory `sealab-nix` of your state directory, by default `~/.local/state`.
- An image of a stated name is replaced.
- A switch removes no realm, no daemon and no volume. A realm that the description no longer states stays, with its daemons.
- A call that the Linker refuses for another cause ends the unit with an error, and the calls after it do not run.

`sealab realm apply` does the same work for the inside of one realm from a text, and it also compares and narrows (`docs/reference/realms.md`, "A realm's inside as a text").
The module cannot use it, because the host has no text for its root.

- A switch that changed the image of the two units, or the text of a unit file, starts the Linker and the Runner again after the new image is loaded, as in "Update an install". A switch that changed neither starts neither again.
- The telemetry service starts again when its image or its unit file changed. Its store is on the disk, in the state directory, and stays.
- A switch that turns `telemetry.enable` off stops the service that the module started, and its unit file goes. The store stays. This is the one thing that a switch stops. The Linker starts again without the flag `--telemetry`, and the root then holds no `/telemetry`.
- A step back to an older generation is such a switch: it gives the two units the image of that generation, which the store loads again when it was removed. It removes no realm that a newer description made.
- The switch stops and starts no daemon, so the task of a daemon that runs keeps the image that it started with, unless the Linker replaces the task at its restart ("Update an install").
- A new image takes the name of the old one, and the unit then removes the old one: after telemetry, the Linker and the Runner started again. It removes an image that a load of its own replaced and that has no name, and no other image.
- podman refuses an image that a container uses, such as the task of a daemon that started before the load. Then the image stays, the journal of the unit says so, and each later run of the unit tries again.
- An old image that has a name when the unit looks is yours from then: the unit forgets it, also when the name goes later. A stated image whose name changes with each build is such an image.
- If the flake sets `inputs.sealab.inputs.nixpkgs.follows`, that nixpkgs must hold the version of Go that `go.mod` names.
- The module removes no image that has a name.

### Remove the module

Below, "the switch" is that of home-manager or of NixOS to a description without the module, or with `services.sealab.enable` false, and not a run of `sealab-apply`.
What follows is from the machines of `nix/nixos-test.nix`, for the module of NixOS and for home-manager as a module of NixOS: a switch with sealab running, and a switch after a stop of its units.

What the switch does:

- The binary `sealab` goes from the profile, so no command of sealab runs after the switch.
- What runs keeps running: the Linker, the Runner, the telemetry service and each task.
  With home-manager the unit files and the skill go, so nothing of the module starts with the next user manager.
- The realms, their records in the state directory, the images, the volumes and the secrets stay.
  A later switch with the module gives the same realms and daemons back, with their ids, and each daemon starts a new task.
- On NixOS, the switch removes the account `sealab` and its group, also while its user manager runs, and no command runs as the account from then.
  The home `/var/lib/sealab` stays, with the images and the volumes of podman in it, and with the links to the unit files of Quadlet, also when `services.sealab.user` gets another name.
  A later switch with the module gives the account its old user id and group id back.
- The module of NixOS turns podman on. When nothing else of the configuration does, the command `podman` goes with the switch.

Before the switch, while sealab runs:

- Remove each realm that you do not want, with `sealab realm remove`.
- Run `sealab skill remove` if `sealab skill setup` placed a skill: no module removes that file.

With the module of NixOS and the account `sealab`, stop sealab as the account, and then switch:

```
systemctl --user stop sealab-apply sealab-telemetry sealab-linker sealab-runner
systemctl --user stop sealab.slice
```

After the two commands no unit of sealab is active and podman lists no container, and the switch does not start `sealab-apply` again.
Remove the images and the volumes with podman before the switch, or the home of the account as root after it.
If you switched first, `systemctl stop user@UID.service` as root, with the user id that the account had, stops its user manager.

With home-manager, switch first, and then end what runs: boot again, or restart the user manager of the account as root with `systemctl restart user@UID.service`, which ends every other unit of that account too.
Do not stop the units before the switch.
As a module of NixOS, the switch then starts `sealab-apply` once more before it removes the unit, so the Linker, the Runner, the telemetry service and each daemon run again.
After the switch, the first of the two commands above fails as a whole and stops nothing, because it names a unit that is gone.

What is left is yours to remove by hand, as in "Stop and uninstall": the images and the volumes in podman, the secrets, and the directories `sealab` and `sealab-nix` of the state directory.
Remove those two together: a realm without the mark of the module in `sealab-nix` ends a later `sealab-apply` with an error.

Not tried: home-manager on a system that is not NixOS; a stop of the units by their names after the switch; another name in `services.sealab.user`; a boot in place of a restart of the user manager.

## Update an install

`sealab skill upgrade` gives the steps of an update and of a step back, with Nix and by hand.
The new binary has the newest steps, so ask that one.
You can give an agent of the host this task: "Upgrade sealab, as `sealab skill upgrade` says."

By hand, these commands of the checkout get the new binary and ask it:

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
The last command prints the steps, and then each entry of `CHANGES.md` that FILE lacks.
Go on with the steps "By hand" that it prints, after their build.
They have you do what a Do part asks for before the restart, and then ask the new binary whether its Linker can start:

```
bin/sealab linker --check
```

At an error of this command, do not restart, and take the way out that its line gives, with the Linker that runs.
Keep FILE and OLD: "A step back" of the topic starts with them, before any build.

- A restart of the Linker ends no realm and no task, but for a task that an earlier version started with `task run` without `--detach`, which can end with its call.
- A restart of the Runner stops no task and ends no call of `task run`, but it cuts each follow of an output (`docs/reference/tasks.md`, "A task's end").
- A task that runs keeps the image that it started with, and a task that starts later runs the new image under the same word.
- A daemon's task that runs is such a task. "The daemons" of the topic says which daemons to start again, and how. It leaves a daemon with `--cron` that waits: its next task takes the new image.

After a restart of both units, the Linker can log the warning `the Runner did not list the tasks`.
A Linker that has realms asks the Runner for its tasks when it starts, and the Runner may not serve yet.
The Linker then asks again, for up to 30 seconds.
It is no fault when the Linker then starts.
It is a fault when `journalctl --user -u sealab-linker` then has the error `the Runner did not list the tasks within 30s`: the Linker does not start, keeps each record, and systemd starts it again.
`journalctl --user -u sealab-runner` then says why the Runner does not answer.

## Stop and uninstall

A stop of the Linker ends no realm and no task, but for a task that an earlier version started with `task run` without `--detach`, which can end with its call.
Remove each realm first, while the Linker runs: `bin/sealab realm list` lists them, and `bin/sealab realm remove NAME` stops every task in a realm and in every realm below it, and removes them.

```
systemctl --user stop sealab-linker sealab-runner sealab-telemetry
rm ~/.config/containers/systemd/sealab-runner.container ~/.config/containers/systemd/sealab-linker.container ~/.config/containers/systemd/sealab-telemetry.container
systemctl --user daemon-reload
cargo uninstall sealab-tether
rm -rf $XDG_RUNTIME_DIR/sealab ${XDG_STATE_HOME:-$HOME/.local/state}/sealab/output ${XDG_STATE_HOME:-$HOME/.local/state}/sealab/state
```

The units are the operator's, so sealab removes none of them, and none of the operator's volumes.
A volume that a realm owns goes with `sealab realm remove` of its realm; after the uninstall, `podman volume ls --filter label=sealab.realm` lists the ones that are left, which `podman volume rm` removes.
The secrets stay, and so do the images and the store of telemetry, in `${XDG_STATE_HOME:-$HOME/.local/state}/sealab/services/sealab.telemetry.write`.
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
