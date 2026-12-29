# The first hour with Nix

This page takes a host with Nix and home-manager from no sealab to an agent of yours that uses sealab.
It has four steps: place a credential, state sealab in your flake, switch, and prompt.
`docs/reference/install.md`, "Install with Nix" gives the rules behind each step.

## What you need

- A host with systemd, rootless podman, a range of sub-ids for your user, and linger (`docs/reference/install.md`, "What the host needs" and "Install").
- Linux 6.12 or later on that host (`uname -r` shows the version): on an older kernel, the Runner does not start.
- A configuration of home-manager in a flake. This page calls its directory `~/home` and its user `me`.
- Claude Code on the host, for the agent that you prompt.
- An API key of Anthropic, or a token of `claude setup-token`.

## 1. Place the credential

```
install -d -m 700 ~/.config/sealab/secrets/anthropic
(umask 077; systemd-ask-password -n "API key:" > ~/.config/sealab/secrets/anthropic/key)
```

Paste the key or the token, and press Enter.
The terminal does not show it.
The second command also replaces a key: `docs/reference/inference.md`, "The key file" says what a call meets meanwhile.
The file is a path of your home and no part of your flake: every user of the host reads the store of Nix.

## 2. State sealab in your flake

Add the input, and name `sealab` among the arguments of `outputs`, as you name `home-manager`:

```
inputs.sealab.url = "github:olix0r/sealab/stable";
```

Add three modules to your configuration of home-manager:

```
sealab.homeModules.default
(sealab.lib.fragments.anthropic { secret = "/home/me/.config/sealab/secrets/anthropic"; })
{
  services.sealab = {
    enable = true;
    skill = {
      description = "/home/me/home/flake.nix";
      switch = "home-manager switch --flake /home/me/home#me";
    };
    realms.work = {
      bind = [ "/model/anthropic=/anthropic" "/sys/service" ];
      images = [ "base" "agent" ];
    };
  };
}
```

- The first module installs sealab. On NixOS, add `services.sealab.hostPrograms = "/run/current-system/sw/bin";`.
- The fragment states the inference service, which alone reads the credential, and the image `agent`, which holds Claude Code.
- `skill` places the skill `sealab` for your agent, with the place of this file and the command of a switch.
- `realms.work` is a realm for the work. It holds the model, the service that says what the realm holds, a base image for commands, and the image of the agents, and it holds no network.

## 3. Switch

```
home-manager switch --flake ~/home#me
sealab realm show work
sealab task run --realm work base -- echo hello
sealab task run --realm work agent -- claude 'What can you reach from here?'
```

The first switch builds sealab and its images, and the unit `sealab-apply` loads them and makes the realm.
A switch ends with the status 0 also when that unit failed.
It then prints `sealab-apply.service failed`, and `journalctl --user -u sealab-apply` holds the cause.
The last command starts an agent in the realm, with the model and with no network.
`sealab top` shows the realm and its tasks, with the tokens of their model calls.

## 4. Prompt your agent

Start Claude Code on the host, in any directory, and say what you want done in sealab.
The agent reads the skill and the guide, and then acts.

- `Use sealab to start an agent in my realm work. It writes a haiku on the realm that it is in. Show me the haiku.`
- `A task in my sealab realm work needs ffmpeg. Set that up, and show me that ffmpeg runs there.`

The agent states a new image with `ffmpeg` in the flake, gives the realm its word, and switches.
The realm gets no network: a tool is a package of nixpkgs in an image.
Claude Code asks you before it changes the flake and before it runs `sealab` or the switch, unless your settings allow them.
The switch applies each change of your configuration of home-manager, not the agent's alone.

## What comes next

- The tools of a project: `sealab.lib.shellImage` makes an image from a shell of your project, and one image then runs `go test ./...` and an agent with the same tools (`docs/reference/install.md`, "The tools of a project"). Your agent can state it for you.
- The files of a project: a realm has them as a volume, from the options `directories` and `volumes`. The user of the images is not your user, so a task reads and writes there only what the modes of the files allow any other user. A switch gives a volume to a realm only when it makes the realm, so state the volume with a new realm (`docs/reference/install.md`, "A description of the root" and "An agent that works on your files").
- Another harness: the fragment `openai` states the inference service for OpenAI, and the image `agent` then holds Codex too, so `sealab task run --realm REALM agent -- codex 'its task'` starts one. The fragment `antigravity` does the same for `agy`, on a Google account's subscription (`docs/reference/install.md`, "A fragment").
- A repository: the fragment `git` states the git service for one remote, and a task then clones and pushes with no key of its own (`docs/reference/install.md`, "A fragment").
- Each rule of a switch: `docs/reference/install.md`, "What a switch does, and what it leaves".
