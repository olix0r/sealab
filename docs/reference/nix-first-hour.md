# The first hour with Nix

This page walks you through setting up sealab on a host with Nix and home-manager, from no sealab to an agent of yours that uses it.
It has four steps: place a credential, declare sealab in your flake, switch, and prompt your agent.
See "Install with Nix" in `docs/reference/install.md` for the rules behind each step.

## What you need

- A host with systemd, rootless podman, a range of sub-ids for your user, and linger (see "What the host needs" and "Install" in `docs/reference/install.md`).
- Linux 6.12 or later on the host (`uname -r` shows the version).
  The Runner does not start on an older kernel.
- A home-manager configuration in a flake.
  This page uses `~/home` for the configuration directory and `me` for the user.
- Claude Code on the host, for the agent you prompt.
- An Anthropic API key, or a token from `claude setup-token`.

## 1. Place the credential

```
install -d -m 700 ~/.config/sealab/secrets/anthropic
(umask 077; systemd-ask-password -n "API key:" > ~/.config/sealab/secrets/anthropic/key)
```

Paste the key or token and press Enter.
The terminal does not display the credential.
You can also use the second command to replace a key.
See "The key file" in `docs/reference/inference.md` for how calls behave while you replace it.
The file stays in your home directory, not in your flake, because every user on the host can read the Nix store.

## 2. State sealab in your flake

Add the input and include `sealab` in the `outputs` arguments, as you do for `home-manager`:

```
inputs.sealab.url = "github:olix0r/sealab/stable";
```

Add these three modules to your home-manager configuration:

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
      bind = [ "/s/messages=/svc/anthropic" "/sys/service" ];
      images = [ "base" "agent" ];
    };
  };
}
```

- The first module installs sealab.
  On NixOS, add `services.sealab.hostPrograms = "/run/current-system/sw/bin";`.
- The fragment declares the inference service and the `agent` image, which contains Claude Code.
  Only the inference service reads the credential.
- `skill` installs the `sealab` skill for your agent with the location of this file and the command to switch.
- `realms.work` defines a realm for your work.
  It includes the model, the service that reports what the realm has, a base image for commands, and the agent image.
  This realm has no network.

## 3. Switch

```
home-manager switch --flake ~/home#me
sealab realm show work
sealab task run --realm work base -- echo hello
sealab task run --realm work agent -- claude 'What can you reach from here?'
```

The first switch builds sealab and its images, and the `sealab-apply` unit loads the images and creates the realm.
A switch exits with status 0 even when `sealab-apply` failed.
In that case, the switch prints `sealab-apply.service failed`, and `journalctl --user -u sealab-apply` shows the cause.
The last command starts an agent in the realm with the model and no network.
`sealab top` shows the realm and its tasks, along with the tokens for their model calls.

## 4. Prompt your agent

Start Claude Code on the host in any directory and describe what you want done in sealab.
The agent reads the skill and the guide, and then acts.

- `Use sealab to start an agent in my realm work. It writes a haiku on the realm that it is in. Show me the haiku.`
- `A task in my sealab realm work needs ffmpeg. Set that up, and show me that ffmpeg runs there.`

The agent declares a new image with `ffmpeg` in the flake, gives the realm the word for that image, and switches.
The realm does not get a network: a tool is a nixpkgs package in an image.
Claude Code asks you before changing the flake, running `sealab`, or switching, unless your settings allow those actions.
The switch applies every change in your home-manager configuration, not only the agent's changes.

## What comes next

- Project tools: `sealab.lib.shellImage` builds an image from a project shell so a single image can run both `go test ./...` and an agent with those tools (see "The tools of a project" in `docs/reference/install.md`).
  Your agent can declare that image for you.
- Project files: you can give a realm project files as a volume using the `directories` and `volumes` options.
  The user in the images is not your user, so a task can read and write in that volume only what the file modes allow for any other user.
  A switch adds a volume to a realm only when creating the realm, so declare the volume with a new realm (see "A description of the root" and "An agent that works on your files" in `docs/reference/install.md`).
- Another harness: the `openai` fragment declares the OpenAI inference service and adds Codex to the `agent` image, so `sealab task run --realm REALM agent -- codex 'its task'` starts a Codex agent.
  The `antigravity` fragment does the same for `agy`, using a Google account subscription (see "A fragment" in `docs/reference/install.md`).
- A repository: the `git` fragment declares the git service for one remote, so a task can clone and push without a key of its own (see "A fragment" in `docs/reference/install.md`).
- Switch rules: see "What a switch does, and what it leaves" in `docs/reference/install.md`.
