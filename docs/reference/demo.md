# The demo

`demo/demo.sh` walks you through sealab, starting from a host running the Linker, the Runner, and telemetry without anything from the demo, and ending with one removed realm.
Before each step, the script explains in one or two sentences what it is about to do and why.
It then displays the command as you would type it, runs the command, shows the output, and runs checks.

```
sh demo/demo.sh
PAUSE=0 sh demo/demo.sh
KEY_FILE=$HOME/.config/sealab/secrets/NAME/key sh demo/demo.sh
```

## What it needs

- The installed Linker, Runner, and telemetry (see `docs/reference/install.md`, "Install"), along with the images `localhost/sealab-svc-anthropic:dev`, `localhost/sealab-base:dev`, and `localhost/sealab-agent:dev`.

  The root must have the last two images bound under the words `base` and `agent` (see `docs/reference/install.md`, "The words of the images"), or the demo refuses to start.
  `sealab host install` does not load these three images or bind these two words in the root.
  Follow "Install" and "An agent with a model" in `docs/reference/install.md` to build the images in a checkout and bind the words.
- `jq`, `curl`, `podman`, `systemctl`, `journalctl`, and `timeout`, plus `go` to build the stand-in for the provider.
- `HOME` must be a path containing only letters, digits, and `. _ / -`, because the demo creates a volume from a secret under that path.
- `XDG_RUNTIME_DIR` must be `/run/user/UID`, where the installed units keep their sockets.
- `sealab-tether`, because each demo daemon reaches its provider through a tether (see `docs/reference/install.md`, "Tethers").

You can configure the demo with these environment variables:

- `PAUSE`: seconds to wait between steps (default: 3).
  On one host, the demo takes about 1 minute with `PAUSE=0`, and about 3 minutes with the pauses.
- `SEALAB`: the `sealab` binary to run (default: `bin/sealab` in this repository if present, or `sealab` from `PATH` otherwise).
  The script rejects a binary that does not support `realm`.
- `PROVIDER`: a built stand-in, `demo/provider`, used instead of building one.
- `STANDIN_PORT`: the stand-in port on the host's loopback (default: 18090).
- `KEY_FILE` and `KEY_KIND`: a real credential (see "With a real key").

## The checks

Each check prints one line starting with `ok`, `FAIL`, or `skip`, and the last line prints the counts.
The script continues after a failed check and exits with status 1 if any check fails.
If a setup step fails, the script stops with status 2.

## What each act shows

1. A service is a daemon in a realm, and the root binds its name.
2. A name in the root points to a daemon.
3. A realm has two services, two images, and two limits.
4. Tasks run concurrently, fail, wait, stop, and are removed.
5. A task asks its realm what the realm has.
6. A task cannot reach anything its realm does not have, and a bind changes that while the task runs.
7. A realm below another is bound by that realm's limits, and a task creates a realm.
8. An agent works as a task, runs a helper, and does not have a key.
9. The operator points a name in the root to another daemon with another key while the realm is live.
10. Realms and tasks survive when the Linker restarts.
11. One command removes the realm and everything in it.

The script's last screen states what the demo does not prove.

## With a real key

`KEY_FILE` specifies the `key` file in a secret, `~/.config/sealab/secrets/NAME/key`.
The file must have mode 0600 or 0400 inside a directory with mode 0700 or 0500.
`NAME` must contain only letters, digits, and `. _ -`, and must not be `demo.main` or `demo.team`.
With a real key, both daemons use that secret and call the provider without the stand-in, and the demo does not create any secrets.
`KEY_KIND` sets `--kind` for `sealab-svc-anthropic`, the program that each daemon runs.
The values are `auto` (the default, which detects the kind from the `sk-ant-api` or `sk-ant-oat` prefix), `key` (an API key), and `token` (a token from `claude setup-token`).
Each agent uses Claude Code's default model in the agent image, `claude-sonnet-5-6`.
Checks that read the stand-in's record print `skip`.
Act 6 tries `https://api.anthropic.com/` from inside a container, without checking whether the host itself can reach that address.
A check that depends on what the model does includes `[depends on the model]`, because a real model can fail it.
The script never prints a key, copies a key file, or puts a key into an argument or a variable.
To search for a key, it passes the key file to `grep -F -f` and prints a count.
This mode has run with a token, not with an API key.

## To place a key

The path below is an example; you choose the path.

Run these two commands by themselves, because the second waits for the key:

```
install -d -m 700 ~/.config/sealab/secrets/main.anthropic
(umask 077; systemd-ask-password -n "API key:" > ~/.config/sealab/secrets/main.anthropic/key)
```

```
KEY_FILE=$HOME/.config/sealab/secrets/main.anthropic/key sh demo/demo.sh
```

`systemd-ask-password` does not show the key on the screen.
The second command also replaces an existing key (see `docs/reference/inference.md`, "The key file").
The key remains in the secret after the demo finishes; remove the secret when you no longer need it.

## What it changes, and how it leaves the host

The demo creates only things with `demo` in their name: the realm `demo` (with everything in it and below it); the realms `demo-main` and `demo-team` (each with one daemon); the root's names `/demo-main` and `/demo-team`, image word `demo-svc`, and tether `/demo/provider`; the volumes `demo.main` and `demo.team`; and, when using the stand-in, their secrets under `~/.config/sealab/secrets`.
The demo refuses to start if any of these already exist, or if something already answers on the stand-in's address.
It restarts `sealab-linker` in act 10 and does not change anything else in the installed system.
Other realms can exist; the demo touches only its own.
Act 11 removes what the demo created, by running the operator's steps, and then checks the host.
After a failed step or an interrupt, a trap removes each created thing by its exact name: the realms; the stand-in; the root's names, image word, and tether; the volumes; and the made-up keys.
The trap reads only values that the script sets before installing the trap.

View the Linker's log with `journalctl --user -u sealab-linker` and the Runner's log with `journalctl --user -u sealab-runner`.
See "What the Linker does" in `docs/realm-contract.md` for what each log line contains.
`journalctl --user -g TRACE_ID` shows each log line for a single call: the Linker's line and the service's line.
