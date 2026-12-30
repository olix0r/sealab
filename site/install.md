# Install Sealab
Sealab runs agents in realms: closed environments that hold only the services, images and networks you give them.
It runs as your user, on systemd and rootless podman.

## Quickstart

### Script

#### 1. Install the programs
```
curl -fsSL https://sealab.olix0r.net/install.sh | sh
```

#### 2. Start sealab
```
loginctl enable-linger      # keep it running after you log out
sealab host install
```

#### 3. Run a task in a realm
```
sealab realm new first --bind /sys/service --image sealab
sealab task run --realm first sealab -- service list
```
The task lists the services of its realm. Next, [run an agent](#run-an-agent).

### Nix profile

#### 1. Install the programs
```
nix profile add github:olix0r/sealab/stable
```

#### 2. Start sealab
```
loginctl enable-linger      # keep it running after you log out
sealab host install
```

#### 3. Run a task in a realm
```
sealab realm new first --bind /sys/service --image sealab
sealab task run --realm first sealab -- service list
```
The task lists the services of its realm. Next, [run an agent](#run-an-agent).

### home-manager

#### 1. Add the input to your flake
```nix
inputs.sealab.url = "github:olix0r/sealab/stable";
```
Name `sealab` among the arguments of `outputs`, as you name `home-manager`.

#### 2. Add the module to your configuration
Add these two members to the list `modules` of your configuration of home-manager.
```nix
sealab.homeModules.default
{
  services.sealab = {
    enable = true;
    # hostPrograms = "/run/current-system/sw/bin";   # on NixOS
    realms.first.images = [ "base" ];
  };
}
```

#### 3. Switch, and run a task in the realm
`~/home` stands for the directory of your flake, and `me` for your user.
```
loginctl enable-linger      # keep it running after you log out
home-manager switch --flake ~/home#me      # or switch your NixOS system
sealab task run --realm first base -- echo hello
```
The first switch compiles sealab, which takes some minutes. Next, [run an agent](#run-an-agent).

If the realm is missing, `journalctl --user -u sealab-apply` says why.
For NixOS without home-manager, see [For an account of NixOS](https://github.com/olix0r/sealab/blob/stable/docs/reference/install.md#for-an-account-of-nixos).

## Requirements

| Requirement | Supported |
|---|---|
| Kernel | Linux 6.12 or later |
| CPU | x86-64. Nix can also build for arm64, which is not tested |
| systemd | A user manager for your user. Tested with 259 |
| podman | Rootless, with Quadlet, at `/usr/bin/podman`, or on NixOS from `virtualisation.podman.enable = true`. Tested with 5.7 |
| Sub-ids | A range for your user in `/etc/subuid` and `/etc/subgid` |
| File system | ext4, XFS, Btrfs or tmpfs for `~/.local/state` |
| Networking | `ip` and `nft`, for tasks with a network or a tether, such as the model's service |
| Nix | `nix-command` and `flakes`, for the two Nix installs |

NixOS needs `virtualisation.podman.enable = true`.

## Run an agent
Your API key stays with a service, a daemon in a realm of its own.
The agent reaches the model through that service, and never sees the key.

### Script or Nix profile

#### 1. Save your API key
Paste an Anthropic API key, or a token of `claude setup-token`, at the prompt.
```
install -d -m 700 ~/.config/sealab/secrets/anthropic
(umask 077; systemd-ask-password -n "API key:" \
  > ~/.config/sealab/secrets/anthropic/key)
```

#### 2. Start the model's service
```
V=$(sealab version | sed -n 's/^version *//p')
podman pull ghcr.io/olix0r/sealab-svc-anthropic:$V
sealab realm bind --image anthropic=ghcr.io/olix0r/sealab-svc-anthropic:$V \
  --tether /net/anthropic='out tls to api.anthropic.com:443'
sealab volume new anthropic.key --dir ~/.config/sealab/secrets/anthropic
sealab realm new anthropic --image svc=anthropic --tether /net/anthropic \
  --volume anthropic.key:key:ro --bind /telemetry/write
sealab daemon new anthropic --realm anthropic --serve anthropic svc \
  -- --name anthropic --key /vol/key/key
sealab realm bind --bind /anthropic=./anthropic/anthropic
```

#### 3. Build an image with Claude Code
```
podman build -t localhost/agent:latest - <<'END'
FROM docker.io/library/node:22-slim
RUN apt-get update && apt-get install -y --no-install-recommends git \
 && npm install -g @anthropic-ai/claude-code && useradd --create-home agent
USER agent
END
sealab realm bind --image agent=localhost/agent:latest
```

#### 4. Start the agent in a realm
```
sealab realm new reef --bind /model/anthropic=/anthropic --bind /sys/service --image agent
sealab task run --realm reef agent -- claude 'What can you reach from here?'
```

### home-manager

#### 1. Save your API key
Paste an Anthropic API key, or a token of `claude setup-token`, at the prompt.
```
install -d -m 700 ~/.config/sealab/secrets/anthropic
(umask 077; systemd-ask-password -n "API key:" \
  > ~/.config/sealab/secrets/anthropic/key)
```

#### 2. Add the model's service and a realm
Add these two members to the same list `modules`.
`/home/me` stands for your home directory.
```nix
(sealab.lib.fragments.anthropic {
  secret = "/home/me/.config/sealab/secrets/anthropic";
})
{
  services.sealab.realms.reef = {
    bind = [ "/model/anthropic=/anthropic" "/sys/service" ];
    images = [ "agent" ];
  };
}
```

#### 3. Switch, and start the agent
```
home-manager switch --flake ~/home#me
sealab task run --realm reef agent -- claude 'What can you reach from here?'
```

## Script options
Give options after `sh -s --`:
```
curl -fsSL https://sealab.olix0r.net/install.sh | sh -s -- --dry-run
```

| Option | What it does |
|---|---|
| `--version VERSION` | Installs this version, such as `v0.1.0`. The default is the newest release. A prerelease needs this option |
| `--prefix DIR` | Installs below `DIR`. The default is `~/.local` |
| `--dry-run` | Prints the files that it would write, and installs nothing |

The script checks its downloads against `SHA256SUMS`.
It needs no root, starts nothing, and does not change your shell's files.

## Upgrade
The easy way is to ask an agent on your host: "Upgrade sealab, as `sealab skill upgrade` says."

By hand, run the commands below, and stop at `sealab skill upgrade` to read what it prints: what the new version asks of you, how to restart daemons, and how to go back.
The upgrade can end a `sealab task run` without `--detach` that v0.1.0-rc.4 or an earlier version started.
`sealab host install` refuses to restart sealab while such a task runs, and a switch of home-manager does not refuse.
Other tasks keep running.

### Script
```
sealab version                              # note it, for a step back
sealab skill changes > ~/sealab-changes
curl -fsSL https://sealab.olix0r.net/install.sh | sh
sealab skill upgrade - < ~/sealab-changes   # read this before you go on
sealab host install
```

### Nix profile
```
sealab version                              # note it, for a step back
sealab skill changes > ~/sealab-changes
nix profile upgrade --refresh sealab
sealab skill upgrade - < ~/sealab-changes   # read this before you go on
sealab host install
```

### home-manager
```
cd ~/home
cp flake.lock flake.lock.old                # for a step back
sealab skill changes > ~/sealab-changes
nix flake update sealab
# read what this prints before you go on:
nix run --inputs-from . sealab#sealab -- skill upgrade - < ~/sealab-changes
home-manager switch --flake .#me
```

## Uninstall
Remove your realms first, which stops their tasks: `sealab realm list`, then `sealab realm remove NAME` for each.
Your secrets, and podman's images and volumes, stay until you delete them.
The telemetry store in `~/.local/state/sealab/services` also stays.
Linger stays on, and `loginctl disable-linger` turns it off.

### Script
```
sealab host uninstall
systemctl --user daemon-reload
systemctl --user stop sealab.slice
rm ~/.local/bin/sealab ~/.local/bin/sealab-tether ~/.local/bin/sealab-bridge
rm -r ~/.local/share/sealab ~/.local/share/doc/sealab
rm -rf ~/.local/state/sealab/output ~/.local/state/sealab/state   # its records
rm -rf $XDG_RUNTIME_DIR/sealab
```

### Nix profile
```
sealab host uninstall
systemctl --user daemon-reload
systemctl --user stop sealab.slice
nix profile remove sealab
rm -rf ~/.local/state/sealab/output ~/.local/state/sealab/state   # its records
rm -rf $XDG_RUNTIME_DIR/sealab
```

### home-manager
Take the module out of your configuration and switch. Then restart your user manager, which **ends your login and everything else you run**:
```
sudo systemctl restart user@$(id -u).service
```
Log in again, and delete sealab's records:
```
rm -rf ~/.local/state/sealab/output ~/.local/state/sealab/state
rm -rf ~/.local/state/sealab-nix $XDG_RUNTIME_DIR/sealab
```

## Next steps
- [How sealab works](https://sealab.olix0r.net/how): realms, credentials, network rules and bridges on one page, with real sessions
- [Give an agent your files](https://github.com/olix0r/sealab/blob/stable/docs/reference/install.md#an-agent-that-works-on-your-files)
- [Give a task a network](https://github.com/olix0r/sealab/blob/stable/docs/reference/install.md#tethers) that reaches only the hosts you name
- [The first hour with Nix](https://github.com/olix0r/sealab/blob/stable/docs/reference/nix-first-hour.md)
- [All the documents](https://github.com/olix0r/sealab/blob/stable/docs/README.md)
