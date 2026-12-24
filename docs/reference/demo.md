# The demo

`demo/demo.sh` walks a person through sealab, from a host that runs the Linker and the Runner and nothing of the demo, to one removed realm.
Before each step it says in one or two sentences what it is about to do and why, shows the command as a person types it, runs it, shows what came back, and then checks.

```
sh demo/demo.sh
PAUSE=0 sh demo/demo.sh
KEY_FILE=$HOME/.config/sealab/secrets/NAME/key sh demo/demo.sh
```

## What it needs

- The installed Runner and Linker (see `docs/reference/install.md`, "Install"), and the images `localhost/sealab-svc-anthropic:dev`, `localhost/sealab-base:dev` and `localhost/sealab-agent:dev`.
  The root holds the last two under the words `base` and `agent` (see `docs/reference/install.md`, "The words of the images"), and the demo refuses to start when it does not.
- `jq`, `curl`, `podman`, `systemctl`, `journalctl`, `timeout` and `sha256sum`, and `go` to build the stand-in for the provider.
- `HOME` must be a path of letters, digits and `. _ / @ + -`, because a unit names the secrets below it.
- `XDG_RUNTIME_DIR` must be `/run/user/UID`, where the installed units keep their sockets, and the command `ip` must exist unless `STANDIN_ADDR` is set.
- The certificate bundle `/etc/ssl/certs/ca-certificates.crt`: the units of the demo use `--network`, so they mount it, and act 1 fails on a host whose bundle is at another path (see `docs/reference/services.md`, "sealab host unit").

The settings, each a variable of the environment:

- `PAUSE`: the seconds between the steps, by default 3. On one host, the demo takes about 1 minute with `PAUSE=0`, and about 3 minutes with the pauses.
- `SEALAB`: the `sealab` binary, by default `bin/sealab` of this repository when it is there, and `sealab` from the `PATH` otherwise. The script refuses a binary with no `realm`.
- `PROVIDER`: a built stand-in, `demo/provider`, in place of the build.
- `STANDIN_ADDR` and `STANDIN_PORT`: the stand-in's address, by default the host's address on its route out, and port 18090.
- `KEY_FILE` and `KEY_KIND`: a real credential (see "With a real key").

## The checks

Each check prints one line that starts with `ok`, `FAIL` or `skip`, and the last line counts them.
The script goes on after a failed check, and exits with status 1 when a check failed.
A failed step of the set-up stops it with status 2.

A check reads an exit status, a member of `--json`, the stand-in's record, or the state of the host: a container, a cgroup, a unit, a file.
For a model call, the demo matches the `service`, `endpoint`, `status` and `host_service` fields in that order in the Linker's log line.
Act 6 checks that the refusal names the missing service.
Where the demo shows a message to the person who watches, it prints the message, and the check reads the exit status and the `code`.
The demo also reads `host_service` from the Linker's `call` record to identify the host service that served the call.

Every call of the demo that reaches the provider goes through the proxy: a task of the image `agent`, which runs `claude` with the agent's task.
A call by hand, with `sealab service call` or `curl`, sends no header `anthropic-version`, and the provider refuses it, so the demo calls by hand only where the Linker answers by itself: a name that the realm does not hold, and a service that is down.

## What each act shows

1. **The host level is systemd's.**
   A service of the host is a unit that systemd runs for the operator.
   The demo makes two made-up keys and starts the stand-in for the provider.
   `sealab host unit` prints a unit for `demo.main`, which the demo shows whole, and systemd does not know the unit yet.
   The unit of `demo.team` differs only in its name and its secret.
   The demo puts both in the user's Quadlet directory, reloads systemd and starts them.
   systemd runs each from the printed file, and each container mounts its secret read-only, with a read-only root, no capability and no new privileges.
2. **The Linker discovers a service by its socket.**
   Each service's directory holds its socket, and `sealab service list` shows both services with the protocol that each states.
   After `systemctl --user stop`, the listing shows `demo.main` as `unavailable`; after `start`, it is back, and the Linker did not restart.
3. **A realm named `demo`, which holds `anthropic`.**
   `sealab realm new demo --bind anthropic=demo.team --memory 512M --processes 256 --image base --image agent`.
   The realm is a slice, and the kernel holds its limits: `memory.max`, `memory.swap.max` 0 and `pids.max`.
4. **Tasks: cheap, with a label, several at once.**
   Two tasks with labels run at once, each with a socket of its own, and the cgroup of each is inside the realm's slice.
   A third, which the command waits for, says how long it took, exits with its status, and sees only its own processes.
   A task that fails exits with its status, 3, and stays: `task show` reads its end, and `task output` gives `working` on standard output and `no such file: /data` on standard error.
   `task wait` by label reads the end of a task that ended before the wait.
   `task remove` refuses a task that runs, with `invalid_argument`; `task stop` ends it, and it stays as `stopped`, with what it printed; then `task remove` clears it.
5. **A task asks the realm how to interact.**
   From inside, with no `--realm`: `sealab`, `sealab realm show`, `sealab service list`, `sealab service describe anthropic` and `sealab service describe anthropic/Messages`, whole, as an agent reads them.
   `sealab realm show --json` gives the realm's name, the task's own id, and one name, `anthropic`, with its protocol, and nothing that the task reads names `demo.team`.
6. **The walls are where the operator put them.**
   A task of `demo` tries to run a task, and gets `not_found`: `demo` does not hold `sealab.task`.
   While it waits, the operator looks into its container with `podman`: no network and only `lo`, a read-only root, no capability, one mount, its own directory at `/run/sealab`, read-only, and every process of user 1000.
   A connection from inside to the stand-in, which the host reaches, fails with curl's status 6 or 7.
   The refusal names the realm and the service; the operator binds the name with `sealab realm bind`, and the same task runs its helper at its next try.
   An agent's task, `demo: say pong`, calls `anthropic` through the proxy and ends with status 0.
   The Linker's line of its model call names `host_service=demo.team`.
   The stand-in received each call at `/v1/messages`, with the key of `demo.team` as `x-api-key`, with `anthropic-version`, and no `Sealab-Realm`.
   A task calls `demo.main`, `demo.team` and `sealab.runner.Write` by hand, with `curl`, and each answers as a name that exists nowhere, byte for byte.
7. **A realm below another, and one that a task makes.**
   `demo/helper` holds the service `sealab.task` and the image `base`.
   The limits of `demo` bind it, and its call of `anthropic` gets `not_found`.
   A task of `demo/helper` takes 700 MiB, more than the 512 MiB of `demo`: it fails with status 137, and the kernel counts the kill in the `memory.events` of the slice of `demo`.
   `demo` holds neither `demo.main` nor `sealab.realm`, so a realm below it cannot bind either.
   The operator binds `sealab.realm` into `demo`, and a task of `demo` makes the realm `nest` and ends; `demo/nest` stays.
8. **An agent works as a task.**
   `claude` runs in a task of `demo` of the image `agent`, with the stand-in as its model, and runs a helper of its own with `sealab task run`.
   While the helper runs, the operator looks into the agent's container: `ANTHROPIC_API_KEY` is the placeholder in each process that has it, and no key is in the environment or the arguments of any process, or in `podman inspect`.
   A second task of `demo` sees neither the agent nor its helper, and only the tasks of `demo/helper`.
   The agent ends with status 0, and its helper stays below it, ended; every model call carried the key of `demo.team`.
   The demo found no key in the bytes it read from each task's standard output and standard error.
9. **What the operator can change under a live realm.**
   The demo quotes the ruling on this tradeoff, from `docs/epochs/2026-11-21-daftpunk.md`, "Where the notes are".
   With `demo.team` stopped, a task's call of `anthropic` gets `unavailable`, and the Linker's line names `host_service=demo.team`.
   The operator prints the unit of `demo.team` again with the secret of `demo.main`, reloads systemd, and starts it.
   The reload leaves every task of `demo` as it was, and the realm's names are as before, byte for byte.
   An agent's task, `demo: say pong`, then ends with status 0; the Linker's line of its model call names `host_service=demo.team`, and the call reaches the stand-in with the key of `demo.main`.
10. **A restart of the Linker.**
    A task that sleeps 600 seconds lives across `systemctl --user restart sealab-linker`.
    The realms, their names and ids, the ended tasks, and what the failed task of act 4 printed on each stream are as before.
    A new agent's task, `demo: say pong`, ends with status 0; the Linker's line of its model call names `host_service=demo.team`, and the call reaches the stand-in with the key of `demo.main`.
11. **The end.**
    One `sealab realm remove demo` stops the task that runs, and removes the ended tasks and the three realms.
    Then the operator's steps: stop each unit, remove its file, reload systemd, and remove its directory and its made-up key.
    No realm, task, unit, container, output file or directory of the demo is left, and the journal keeps each task's log.
    The directory of the host's services, the Quadlet files and the secrets are as the demo found them.

The script's last screen says what the demo does not prove.

## With a real key

`KEY_FILE` names the file `key` of a secret, `~/.config/sealab/secrets/NAME/key`.
The file must have mode 0600 or 0400, in a directory of mode 0700 or 0500, and `NAME` must be the name of a service and not `demo.main` or `demo.team`.
Both services then name that secret and call the provider, with no stand-in, and the demo makes no secret.
`KEY_KIND` is the setting `--kind` of `sealab-svc-anthropic`, the program of each service: `auto`, the default, reads the kind from the prefix `sk-ant-api` or `sk-ant-oat`; `key` is an API key; `token` is a token of `claude setup-token`.
Each agent has the default model of Claude Code in the agent image, `claude-sonnet-5-6`.
The checks that read the stand-in's record print `skip`, and act 6 tries `https://api.anthropic.com/` from inside a container, with no check that the host itself reaches that address.
A check that depends on what the model does says `[depends on the model]`: a real model can fail it.
The script never prints a key, never copies a key file, and puts no key into an argument or a variable: to search for a key, it gives the key file to `grep -F -f` and prints a count.
This way has run with a token, and not with an API key.

## To place a key

The path in the example is an example: the operator picks it.

Run the first command alone: it waits for the key.

```
sh demo/place-key.sh $HOME/.config/sealab/secrets/main.anthropic/key
```

```
KEY_FILE=$HOME/.config/sealab/secrets/main.anthropic/key sh demo/demo.sh
```

`demo/place-key.sh` reads one line with the terminal's echo off, so the key does not appear on the screen.
It restores the terminal at its exit, also after Ctrl-C.
It takes only a path that ends in `/key`, the file that the program reads.
It makes the directory with mode 0700 when the directory is new, refuses a directory of another mode, and makes the file with mode 0600, with an exclusive create.
It refuses a file or a link that exists; `--replace` writes a new file in the same directory and renames it onto the path.
The rename reaches a running program at its next call, with no restart, because the unit mounts the directory and not the file; a call in flight finishes with the key that it read.
It refuses an empty line, and prints only the path and the count of bytes.
A terminal that another program reads, such as a pane that agents can read, then holds no key.
The key stays in the secret after the demo: remove the secret when it is no longer needed.

## What it changes, and how it leaves the host

The demo makes only things that carry the name `demo`: the realm `demo`, with everything in it and below it; the units `sealab-svc-demo.main` and `sealab-svc-demo.team`, with their files in `~/.config/containers/systemd`; their directories below `$XDG_RUNTIME_DIR/sealab/services`; and, with the stand-in, their secrets below `~/.config/sealab/secrets`.
It refuses to start when one of them exists, when a unit `sealab-svc-demo.*` is loaded, or when something answers on the stand-in's address.
It reloads systemd where it installs or removes a unit, restarts `sealab-linker` in act 10, and changes nothing else of the installed system.
Realms of others may exist: the demo touches only its own.
Act 11 removes what the demo made, in the operator's steps, and checks the host.
After a failed step or an interrupt, a trap removes each thing by its exact name: the realm `demo`, the stand-in, the units, their files and their directories, and the made-up keys, and it reloads systemd.
It reads only values that the script set before the trap was installed.

The Linker's log is `journalctl --user -u sealab-linker`, and the Runner's is `journalctl --user -u sealab-runner`.
The Linker writes one line for each realm and each task that it makes, ends, removes or restores, with its id, its name or its label, and the id of what it is below.
Each line "call" is one request on a socket, with the caller's id, the service and the endpoint that it named, the status, and `host_service`.
After them it has `trace_id` and `span_id`, `parent_span_id` when the client sent a valid `traceparent` or the caller's task has a trace, `trace_by` unless the record of the caller's task holds a trace and no word of it, `duration`, `bytes_up` and `bytes_down` (`docs/realm-contract.md`, "What the Linker does").
A service that writes the `trace_id` of a call on its own line, as the inference service does, joins that line to the Linker's: `journalctl --user -g TRACE_ID` gives both.

## What it does not prove

- A real provider and a real model, with the stand-in: the program sends each call to a script on the host.
- A reboot: act 10 restarts the Linker alone. `demo/ectoslavia.sh` simulates a reboot (see `docs/reference/tasks.md`, "A reboot").
- A wait across a restart: no `task wait` and no attached `task run` is held while the Linker restarts.
- Volumes: no realm of the demo has one. `demo/ectoslavia.sh` shows them.
- That a program speaks the protocol that it states.
- That a service of the host keeps its own name out of what it answers: the Linker replaces the member `service` alone.
