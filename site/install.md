# Install sealab

sealab runs agents in realms: each has the services, images, networks and limits that you give it, and no others.
This page installs a release for one user, with no `sudo`.

## Quickstart

```
curl -fsSL https://sealab.olix0r.net/install.sh | sh
loginctl enable-linger
sealab host install
sealab realm new first --image sealab
sealab task run --realm first sealab -- service list
```

If the script says that `~/.local/bin` is not in `PATH`, run the `export` line that it prints, and then go on.
`loginctl enable-linger` keeps your units running after you log out.
The last command runs a task in the realm `first`, which lists the services of that realm.

## What the host needs

- Linux 6.12 or later on x86-64, with systemd and a user manager of systemd for your user.
- Rootless podman with Quadlet, and a range of sub-ids for your user in `/etc/subuid` and `/etc/subgid`.
- `/usr/bin/podman`, `/usr/bin/systemd-cat`, `/usr/bin/mkdir` and `/bin/sh`, at those paths, but for NixOS with the Nix module.
- `ip` for a service or a task with a network, and `nft` and `ip` for a tether.
- A file system for `$XDG_STATE_HOME`, by default `~/.local/state`, such as ext4, XFS, Btrfs or tmpfs.
- For the script: `curl`, `tar`, `gzip`, `sha256sum` and coreutils.

sealab runs on a host with systemd 259 and podman 5.7, and older versions are not tested.

## The script

The script downloads a release, checks each download against `SHA256SUMS`, and puts the files below a prefix, by default `~/.local`.
It starts nothing, asks no question, sends no telemetry and changes no file of your shell.
To read it first, run `curl -fsSL https://sealab.olix0r.net/install.sh -o install.sh`, and then `sh install.sh`.

| Option | What it does |
|---|---|
| `--version VERSION` | Takes this version, such as `v0.1.0`. With no `--version`, the script takes the newest version that is no prerelease. A prerelease, such as `v0.1.0-rc.1`, needs it |
| `--prefix DIR` | Puts the files below DIR |
| `--image NAME` | Gets the archive of an image too, and prints its `podman load` line. Give it once for each image: `sealab-svc-anthropic`, `sealab-svc-openai`, `sealab-svc-antigravity`, `sealab-svc-items` or `sealab-bridge` |
| `--dry-run` | Downloads and checks, prints each file that it would write, and writes nothing below the prefix |

Through a pipe, give the options after `sh -s --`, as in `curl -fsSL https://sealab.olix0r.net/install.sh | sh -s -- --dry-run`.

Below the prefix, it writes `bin/sealab`, `bin/sealab-tether`, `bin/sealab-bridge`, the licenses in `share/doc/sealab/`, and in `share/sealab/VERSION/` the files `sealab.oci.tar`, `telemetry.oci.tar` and each archive of `--image`.
It makes the directories that hold them.
It downloads into a temporary directory of `TMPDIR`, by default `/tmp`, and removes it.
It first copies a new file beside its place, as `NAME.sealab-new.NUMBER`, and then renames it.

A run that fails leaves the prefix as it was, and says what is wrong.
A run that you stop leaves the old version whole, or the new one.
A `kill -9` or a power cut during the renames can leave files of two versions, and temporary files: run the script again.
A second run with the same version changes nothing.
The variable `SEALAB_RELEASES` names another place for the releases, for a mirror.

`sealab host install` loads the two images, writes the units of the Linker, the Runner and the telemetry service, and starts them.
Its `--dry-run` shows what it would do, `--no-telemetry` leaves the telemetry service out, and `--images DIR` takes the images from DIR.
A task can then run any image, and the root has the word `sealab` for the image of sealab.

## With a Nix profile

On a host with Nix and its features `nix-command` and `flakes`, a profile takes the place of the script, and `sealab host install` takes the images from it.
A host of NixOS takes the module below.
```
nix profile add github:olix0r/sealab/stable
loginctl enable-linger
sealab host install
```

`stable` is the branch of the newest release, and an upgrade follows it.
A tag in its place, as in `github:olix0r/sealab/v0.1.0`, keeps the profile at that version.

## With the Nix module

The module of home-manager states sealab in your configuration, and a switch installs it: do not run `sealab host install`.
Set linger once, with `loginctl enable-linger`.
Add the input and the module to the flake of your home-manager configuration:
```
inputs.sealab.url = "github:olix0r/sealab/stable";

modules = [ sealab.homeModules.default { services.sealab.enable = true; services.sealab.sealabImage = true; } ];
```

With `sealabImage`, a task runs any image, as the sections below need.
On NixOS, set `services.sealab.hostPrograms` to `/run/current-system/sw/bin`.
After the switch, the root has the word `base` in place of `sealab`, so the first task is `sealab task run --realm first base -- echo hello`, in a realm from `sealab realm new first --image base`.
A switch ends with the status 0 also when the unit `sealab-apply` failed: `journalctl --user -u sealab-apply` holds the cause.
For an account of NixOS with no home-manager, the flake has `nixosModules.default`.

## The first tether

A task has no network, unless you give its realm a *tether*, which leads to what it names and no more.
These commands reach `example.com` on port 80, and then take the tether away:
```
podman pull docker.io/curlimages/curl
sealab realm bind --image curl=docker.io/curlimages/curl:latest --tether /web='out tcp to example.com:80'
sealab realm new web --image curl --tether /web
sealab task run --realm web curl -- curl -sSI http://example.com/
sealab realm remove web
sealab realm unbind --tether /web
```

## An agent with a model

A *service* on the host holds your API key, and the agent reaches the model through it.
The agent never sees the key.
Set `V` to your version, which `sealab version` prints, and get the image of the service:
```
V=v0.1.0
curl -fsSL https://sealab.olix0r.net/install.sh | sh -s -- --version $V --image sealab-svc-anthropic
podman load -i ~/.local/share/sealab/$V/sealab-svc-anthropic-$V-linux-amd64.oci.tar
```
With Nix, set `V` to the tag of a release, because `sealab version` can print a version that is no release.
Give the script `--prefix ~/sealab-images` too, so that it puts no second `sealab` in `~/.local/bin`, and load the archive from `~/sealab-images/share/sealab/$V/`.
On NixOS, the unit of `sealab host unit` does not start, because it names `/usr/bin/mkdir`: place the key as below, add `(sealab.lib.fragments.anthropic { secret = "/home/me/.config/sealab/secrets/anthropic"; })` with your own path to `modules`, and switch.
The root then has the service `/anthropic` and the word `agent`, so run only the last two commands of this section.

Place the key: the second command waits for it, so paste it and press Enter.
```
install -d -m 700 ~/.config/sealab/secrets/anthropic
(umask 077; systemd-ask-password -n "API key:" > ~/.config/sealab/secrets/anthropic/key)
```

Then start the service, which needs the host's certificate authorities, by default in `/etc/ssl/certs/ca-certificates.crt`:
```
sealab host unit anthropic --image localhost/sealab-svc-anthropic:$V \
  --secret ~/.config/sealab/secrets/anthropic --network \
  > ~/.config/containers/systemd/sealab-svc-anthropic.container
systemctl --user daemon-reload
systemctl --user start sealab-svc-anthropic.service
```

The agent needs an image that holds its program: write these lines to the file `Containerfile` in an empty directory.
```
FROM docker.io/library/node:22-slim
RUN apt-get update && apt-get install -y --no-install-recommends git && npm install -g @anthropic-ai/claude-code && useradd --create-home agent
USER agent
```

In that directory, build the image and start an agent:
```
podman build -t localhost/agent:latest .
sealab realm bind --image agent=localhost/agent:latest
sealab realm new reef --bind /model/anthropic=/anthropic --image agent
sealab task run --realm reef agent -- claude 'What can you reach from here?'
```

## Upgrade

An agent of the host can do it: give it the task "Upgrade sealab, as `sealab skill upgrade` says."

By hand, keep your version, OLD, and the list of its changes, before you get the new one.
With a Nix profile, run `nix profile upgrade --refresh sealab` in place of the script.
```
sealab version
sealab skill changes > ~/sealab-changes
curl -fsSL https://sealab.olix0r.net/install.sh | sh
sealab skill upgrade - < ~/sealab-changes
```

Give the script `--version` for a prerelease, and `--image` for each service that you run.
Then:

1. Do what a Do part of the last command asks for before the restart.
2. Run `sealab linker --check`. At an error, do not go on, and take the way out that it gives.
3. Run `sealab host install`.
4. For each service of yours, load its new image, run its `sealab host unit` command with the new tag, and restart it after a `systemctl --user daemon-reload`.
5. Restart the daemons as "The daemons" of `sealab skill upgrade` says, and do the rest of the Do parts.

With the Nix module, run `nix flake update sealab`, take the steps of `sealab skill upgrade`, and switch.

## The way back

The older version needs its own steps, and only the newer one knows them.
So before you replace it, run `sealab skill upgrade - < ~/sealab-changes` with the list that you kept, and do its Going back parts.
```
curl -fsSL https://sealab.olix0r.net/install.sh | sh -s -- --version OLD
sealab linker --check
sealab host install
```

Then give each service of yours its image of OLD, as in step 4 of "Upgrade".
The script keeps the image archives of each version below `share/sealab/`.
With a Nix profile, `nix profile rollback` takes the place of the script, and with the Nix module, put back the old `flake.lock` and switch.

## Uninstall

Remove each realm first: `sealab realm list` lists them, and `sealab realm remove NAME` stops its tasks and removes it.
Then stop and remove each service of yours, remove sealab's units, and remove the files:
```
systemctl --user stop sealab-svc-anthropic.service
rm ~/.config/containers/systemd/sealab-svc-anthropic.container
sealab host uninstall
systemctl --user daemon-reload
systemctl --user stop sealab.slice
rm ~/.local/bin/sealab ~/.local/bin/sealab-tether ~/.local/bin/sealab-bridge
rm -r ~/.local/share/sealab ~/.local/share/doc/sealab  # below DIR, after --prefix DIR
rm -rf $XDG_RUNTIME_DIR/sealab ${XDG_STATE_HOME:-$HOME/.local/state}/sealab/output ${XDG_STATE_HOME:-$HOME/.local/state}/sealab/state
```

Your secrets, your images in podman, your volumes and the state of each service, such as the telemetry store, stay: the state is in `${XDG_STATE_HOME:-$HOME/.local/state}/sealab/services`.
Remove by hand what you no longer need.
With a Nix profile, `nix profile remove sealab` takes the place of the two `rm` lines of `~/.local`.
With the Nix module, remove each realm, and then switch to a configuration without the module, in place of `sealab host uninstall` and those two lines.
What runs keeps running after that switch: boot again, or run `systemctl restart user@UID.service` as root with your user id, which ends all else that your user runs too.
Do not stop the units before the switch, and at the end run the last `rm` line, and remove `${XDG_STATE_HOME:-$HOME/.local/state}/sealab-nix` too.
