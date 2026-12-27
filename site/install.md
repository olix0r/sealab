# Install sealab
sealab runs agents in realms: each has the services, images, networks and limits that you give it, and no others.
The documents that this page names are in [`docs/reference/`](https://github.com/olix0r/sealab/tree/stable/docs/reference).

- home-manager or NixOS states your configuration: take "With home-manager".
- You have Nix alone: take "With a Nix profile".
- Else: take "With the script".

## What the host needs
Each way needs Linux 6.12 or later, systemd with a user manager for your user, rootless podman with Quadlet, sub-ids for your user in `/etc/subuid` and `/etc/subgid`, and a file system such as ext4, XFS, Btrfs or tmpfs for `$XDG_STATE_HOME`, by default `~/.local/state`.
sealab runs on a host with systemd 259 and podman 5.7, and older versions are not tested.
- With home-manager: Nix with flakes, a flake of home-manager, `ip` for a task with a network, and, but for NixOS, `/usr/bin/podman`, `/usr/bin/systemd-cat`, `/usr/bin/mkdir` and `/bin/sh`.
- With a Nix profile: Nix with `nix-command` and `flakes`, those four paths, and `ip` for a service or a task with a network. "An agent with a model" runs the script, so it also needs x86-64, `curl`, `tar`, `gzip`, `sha256sum` and coreutils. NixOS takes "With home-manager".
- With the script: x86-64, those four paths, `curl`, `tar`, `gzip`, `sha256sum` and coreutils, `ip` for a service or a task with a network, and `nft` and `ip` for a tether.

## With home-manager
This path ends with an agent that answers, and takes an API key of Anthropic or a token of `claude setup-token`.
Set linger, so that your units run after you log out, and place the key: the last command waits for it, so paste it and press Enter.
```
loginctl enable-linger
install -d -m 700 ~/.config/sealab/secrets/anthropic
(umask 077; systemd-ask-password -n "API key:" > ~/.config/sealab/secrets/anthropic/key)
```
In your flake, add the input `inputs.sealab.url = "github:olix0r/sealab/stable";`, name `sealab` among the arguments of `outputs`, and add three modules to your configuration, with your own home in the path:
```
sealab.homeModules.default
(sealab.lib.fragments.anthropic { secret = "/home/me/.config/sealab/secrets/anthropic"; })
{
  services.sealab = {
    enable = true;
    realms.work = {
      bind = [ "/anthropic" ];
      images = [ "base" "agent" ];
    };
  };
}
```
On NixOS, add `services.sealab.hostPrograms = "/run/current-system/sw/bin";`.
Then switch, here for a flake in `~/home` with the configuration `me`, and start an agent in the realm `work`:
```
home-manager switch --flake ~/home#me
sealab realm show work
sealab task run --realm work base -- echo hello
sealab task run --realm work agent -- claude 'What can you reach from here?'
```
The first switch compiles sealab, which takes some minutes.
A switch ends with the status 0 also when the unit `sealab-apply` failed: `journalctl --user -u sealab-apply` holds the cause.
With home-manager as a module of NixOS, switch the system instead.
`docs/reference/nix-first-hour.md` lets an agent of your host use sealab, and `docs/reference/install.md`, "For an account of NixOS" serves NixOS with no home-manager.

## With a Nix profile
```
nix profile add github:olix0r/sealab/stable
loginctl enable-linger
sealab host install
sealab realm new first --image sealab
sealab task run --realm first sealab -- service list
```
The last command runs a task in the realm `first`, which lists the services of that realm.
`stable` is the branch of the newest release, which an upgrade follows, and a tag such as `v0.1.0` in its place keeps that version.

## With the script
```
curl -fsSL https://sealab.olix0r.net/install.sh | sh
loginctl enable-linger      # keeps your units running after you log out
sealab host install
sealab realm new first --image sealab
sealab task run --realm first sealab -- service list
```
If the script says that `~/.local/bin` is not in `PATH`, run the `export` line that it prints, and then go on.
The script checks each download against `SHA256SUMS`, and writes `bin/sealab`, `bin/sealab-tether`, `bin/sealab-bridge`, `share/doc/sealab/` and `share/sealab/VERSION/` below a prefix, by default `~/.local`.
It starts nothing, asks no question, sends no telemetry and changes no file of your shell.
To read it first, run `curl -fsSL https://sealab.olix0r.net/install.sh -o install.sh`, and then `sh install.sh`.
Through a pipe, give the options after `sh -s --`, as in `curl -fsSL https://sealab.olix0r.net/install.sh | sh -s -- --dry-run`.

| Option | What it does |
|---|---|
| `--version VERSION` | Takes this version, such as `v0.1.0`, in place of the newest that is no prerelease. A prerelease, such as `v0.1.0-rc.1`, needs it |
| `--prefix DIR` | Puts the files below DIR |
| `--image NAME` | Gets the archive of an image too, and prints its `podman load` line. Give it once for each: `sealab-svc-anthropic`, `sealab-svc-openai`, `sealab-svc-antigravity`, `sealab-svc-items` or `sealab-bridge` |
| `--dry-run` | Downloads and checks, prints each file that it would write, and writes nothing below the prefix |

## An agent with a model
This section is for a Nix profile and for the script: "With home-manager" has its own agent.
A *service* on the host holds your API key, so the agent reaches the model and never sees the key.
Set `V` to the tag of your release, and `P` to `~/.local` with the script, or to `~/sealab-images` with a Nix profile.
```
V=v0.1.0 P=~/.local
curl -fsSL https://sealab.olix0r.net/install.sh | sh -s -- --version $V --prefix $P --image sealab-svc-anthropic
podman load -i $P/share/sealab/$V/sealab-svc-anthropic-$V-linux-amd64.oci.tar
```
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
By hand, first see with `sealab task list` that nobody waits for a `sealab task run`, because the restart ends it.
After the commands of your way, restart the daemons as "The daemons" of `sealab skill upgrade` says, and do the rest of its Do parts.

### With home-manager
```
cd ~/home                                   # the directory of your flake
sealab skill changes > ~/sealab-changes
cp flake.lock flake.lock.old
nix flake update sealab
sealab skill changes | nix run --inputs-from . sealab#sealab -- skill upgrade -    # do the Do parts, oldest first
home-manager switch --flake .#me           # or switch the system, as at the install
systemctl --user is-active sealab-apply     # must print "active"
```
### With a Nix profile
```
sealab version                              # write it down: it is OLD
sealab skill changes > ~/sealab-changes
nix profile upgrade --refresh sealab
sealab skill upgrade - < ~/sealab-changes   # do what a Do part asks before the restart
sealab host install --dry-run
sealab host install                         # --no-telemetry as at the install; if it puts the old units back: nix profile rollback
# each service: its new image and unit, as "An agent with a model" does with the new V, and restart in place of start
```
### With the script
```
sealab version                              # write it down: it is OLD
sealab skill changes > ~/sealab-changes
curl -fsSL https://sealab.olix0r.net/install.sh | sh    # with your --prefix, and --version for a prerelease
sealab skill upgrade - < ~/sealab-changes   # do what a Do part asks before the restart
sealab host install --dry-run
sealab host install                         # --no-telemetry as at the install; if it puts the old units back: "The way back"
# each service: its new image and unit, as "An agent with a model" does with the new V, and restart in place of start
```
## The way back
Only the newer version knows the steps back, so each way asks it first, with the list that "Upgrade" kept.
Do the Going back parts that it prints, from the newest to the oldest, and at the end restart the daemons as "The daemons" says.

### With home-manager
```
cd ~/home
sealab skill upgrade - < ~/sealab-changes
cp flake.lock.old flake.lock
home-manager switch --flake .#me           # or switch the system, as at the install
systemctl --user is-active sealab-apply     # must print "active"
```
### With a Nix profile
```
sealab skill upgrade - < ~/sealab-changes
nix profile history                         # a rollback takes back the last change of the whole profile
nix profile rollback
sealab host install
# each service: "An agent with a model" with V=OLD, and restart in place of start
```
### With the script
```
sealab skill upgrade - < ~/sealab-changes
curl -fsSL https://sealab.olix0r.net/install.sh | sh -s -- --version OLD    # with your --prefix
sealab host install
# each service: "An agent with a model" with V=OLD, and restart in place of start
```
## Uninstall
Remove each realm first: `sealab realm list` lists them, and `sealab realm remove NAME` removes one.
If `sealab skill setup` placed a skill, run `sealab skill remove`.
Your secrets, your images in podman, your volumes and the state of each service stay: remove by hand what you no longer need.

### With home-manager
Switch to a configuration without the input and the modules of sealab, and do not stop the units before.
What runs keeps running after that switch: end it with a reboot, or with the first command, which also ends all else that your user runs, your login too: log in again for the second.
```
sudo systemctl restart user@$(id -u).service
rm -rf $XDG_RUNTIME_DIR/sealab ${XDG_STATE_HOME:-$HOME/.local/state}/sealab/output ${XDG_STATE_HOME:-$HOME/.local/state}/sealab/state ${XDG_STATE_HOME:-$HOME/.local/state}/sealab-nix
```
### With a Nix profile
```
systemctl --user stop sealab-svc-anthropic.service && rm ~/.config/containers/systemd/sealab-svc-anthropic.container    # each service
sealab host uninstall
systemctl --user daemon-reload && systemctl --user stop sealab.slice
nix profile remove sealab
rm -rf ~/sealab-images $XDG_RUNTIME_DIR/sealab ${XDG_STATE_HOME:-$HOME/.local/state}/sealab/output ${XDG_STATE_HOME:-$HOME/.local/state}/sealab/state
```
### With the script
```
systemctl --user stop sealab-svc-anthropic.service && rm ~/.config/containers/systemd/sealab-svc-anthropic.container    # each service
sealab host uninstall
systemctl --user daemon-reload && systemctl --user stop sealab.slice
rm ~/.local/bin/sealab ~/.local/bin/sealab-tether ~/.local/bin/sealab-bridge    # below DIR, after --prefix DIR
rm -r ~/.local/share/sealab ~/.local/share/doc/sealab
rm -rf $XDG_RUNTIME_DIR/sealab ${XDG_STATE_HOME:-$HOME/.local/state}/sealab/output ${XDG_STATE_HOME:-$HOME/.local/state}/sealab/state
```