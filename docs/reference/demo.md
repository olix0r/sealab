# The demo

`demo/demo.sh` walks a person through sealab, from a host that runs the Linker, the Runner and telemetry and nothing of the demo, to one removed realm.
Before each step it says in one or two sentences what it is about to do and why, shows the command as a person types it, runs it, shows what came back, and then checks.

```
sh demo/demo.sh
PAUSE=0 sh demo/demo.sh
KEY_FILE=$HOME/.config/sealab/secrets/NAME/key sh demo/demo.sh
```

## What it needs

- The installed Linker, Runner and telemetry (see `docs/reference/install.md`, "Install"), and the images `localhost/sealab-svc-anthropic:dev`, `localhost/sealab-base:dev` and `localhost/sealab-agent:dev`.
  The root holds the last two under the words `base` and `agent` (see `docs/reference/install.md`, "The words of the images"), and the demo refuses to start when it does not.
  `sealab host install` does not load these three images, and does not give the root these two words.
  `docs/reference/install.md`, "Install" and "An agent with a model", build the images in a checkout and give the words.
- `jq`, `curl`, `podman`, `systemctl`, `journalctl` and `timeout`, and `go` to build the stand-in for the provider.
- `HOME` must be a path of letters, digits and `. _ / -`, because a volume is made of a secret below it.
- `XDG_RUNTIME_DIR` must be `/run/user/UID`, where the installed units keep their sockets.
- `sealab-tether`, because each daemon of the demo reaches its provider through a tether (see `docs/reference/install.md`, "Tethers").

The settings, each a variable of the environment:

- `PAUSE`: the seconds between the steps, by default 3. On one host, the demo takes about 1 minute with `PAUSE=0`, and about 3 minutes with the pauses.
- `SEALAB`: the `sealab` binary, by default `bin/sealab` of this repository when it is there, and `sealab` from the `PATH` otherwise. The script refuses a binary with no `realm`.
- `PROVIDER`: a built stand-in, `demo/provider`, in place of the build.
- `STANDIN_PORT`: the port of the stand-in on the host's loopback, by default 18090.
- `KEY_FILE` and `KEY_KIND`: a real credential (see "With a real key").

## The checks

Each check prints one line that starts with `ok`, `FAIL` or `skip`, and the last line counts them.
The script goes on after a failed check, and exits with status 1 when a check failed.
A failed step of the set-up stops it with status 2.

## What each act shows

1. A service is a daemon in a realm, and the root binds its name.
2. A name of the root leads to a daemon.
3. A realm holds two services, two images and two limits.
4. Tasks run at once, fail, wait, stop and go.
5. A task asks its realm what it holds.
6. A task reaches nothing that its realm does not hold, and a bind changes that while the task runs.
7. A realm below another is bound by its limits, and a task makes a realm.
8. An agent works as a task and runs a helper, and holds no key.
9. The operator leads a name of the root to another daemon, with another key, while the realm lives.
10. Realms and tasks live over a restart of the Linker.
11. One command removes the realm with everything in it.

The script's last screen says what the demo does not prove.

## With a real key

`KEY_FILE` names the file `key` of a secret, `~/.config/sealab/secrets/NAME/key`.
The file must have mode 0600 or 0400, in a directory of mode 0700 or 0500, and `NAME` must hold only letters, digits and `. _ -`, and must not be `demo.main` or `demo.team`.
Both daemons then name that secret and call the provider, with no stand-in, and the demo makes no secret.
`KEY_KIND` is the setting `--kind` of `sealab-svc-anthropic`, the program of each daemon: `auto`, the default, reads the kind from the prefix `sk-ant-api` or `sk-ant-oat`; `key` is an API key; `token` is a token of `claude setup-token`.
Each agent has the default model of Claude Code in the agent image, `claude-sonnet-5-6`.
The checks that read the stand-in's record print `skip`, and act 6 tries `https://api.anthropic.com/` from inside a container, with no check that the host itself reaches that address.
A check that depends on what the model does says `[depends on the model]`: a real model can fail it.
The script never prints a key, never copies a key file, and puts no key into an argument or a variable: to search for a key, it gives the key file to `grep -F -f` and prints a count.
This way has run with a token, and not with an API key.

## To place a key

The path in the example is an example: the operator picks it.

Run these two commands alone: the second waits for the key.

```
install -d -m 700 ~/.config/sealab/secrets/main.anthropic
(umask 077; systemd-ask-password -n "API key:" > ~/.config/sealab/secrets/main.anthropic/key)
```

```
KEY_FILE=$HOME/.config/sealab/secrets/main.anthropic/key sh demo/demo.sh
```

`systemd-ask-password` does not show the key on the screen.
The second command also replaces a key (see `docs/reference/inference.md`, "The key file").
The key stays in the secret after the demo: remove the secret when it is no longer needed.

## What it changes, and how it leaves the host

The demo makes only things that carry the name `demo`: the realm `demo`, with everything in it and below it; the realms `demo-main` and `demo-team`, each with one daemon; the names `/demo-main` and `/demo-team`, the image word `demo-svc` and the tether `/demo/provider` of the root; the volumes `demo.main` and `demo.team`; and, with the stand-in, their secrets below `~/.config/sealab/secrets`.
It refuses to start when one of them exists, or when something answers on the stand-in's address.
It restarts `sealab-linker` in act 10, and changes nothing else of the installed system.
Realms of others may exist: the demo touches only its own.
Act 11 removes what the demo made, in the operator's steps, and checks the host.
After a failed step or an interrupt, a trap removes each thing by its exact name: the realms, the stand-in, the names, the image word and the tether of the root, the volumes, and the made-up keys.
It reads only values that the script set before the trap was installed.

The Linker's log is `journalctl --user -u sealab-linker`, and the Runner's is `journalctl --user -u sealab-runner`.
`docs/realm-contract.md`, "What the Linker does", says what a line holds.
`journalctl --user -g TRACE_ID` gives each line of one call, that of the Linker and that of the service.
