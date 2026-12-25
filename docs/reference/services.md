# The host's services

## The host's services

The operator runs the host's services with systemd.
A service of the host is a program that a unit of systemd runs, and the operator owns the unit: systemd starts it, supervises it and restarts it, and sealab does none of that.
What makes a unit a service for sealab is one convention: the program serves on the socket `$XDG_RUNTIME_DIR/sealab/services/<name>/service.sock`.
Its name is the name of that directory, and nothing registers it but that directory.
The directory `$XDG_RUNTIME_DIR/sealab/services` has mode 0700 and belongs to the host user: the Linker's unit makes it, and the Linker sets the mode at its start.
Whatever can reach a service's socket can state any realm path in the header `Sealab-Realm` (see `docs/realm-contract.md`), so this mode alone keeps another user of the host from every service.

A name is a service name: one or more parts joined by dots, each a letter and then letters, digits and underscores.
It has at most 48 bytes, so that the path of its socket binds: a unix socket takes at most 107 bytes.
A name of the directory that starts with `sealab`, in any case, is the system's, and no directory gives it: not `sealab.runner.Write`, not `Sealab.runner.Write`, and not `sealabx`.
Two names of the system's are services of the directory: `sealab.telemetry.write`, the telemetry service, and `sealab.telemetry.read`, its read half, which a program of the host serves (see `docs/reference/telemetry.md`, "The Linker's spans").
The root holds those two at the paths `/telemetry/write` and `/telemetry/read`, and no other service of the directory has a path of two parts.
The names `sys` and `telemetry` are sets of the root, so a directory of either name is no service, and the Linker does not start while the directory holds one.
This rule is of the host's directory alone: in a realm, a name that starts with `sealab` is a name like any other (see `docs/realm-contract.md`, "The system's paths").

### sealab host unit

`sealab host unit` prints a Quadlet unit (a file that podman turns into a unit of systemd) for one service on standard output, and does nothing else: it writes no file, keeps no state and calls no `systemctl`.

```
sealab host unit NAME --image IMAGE [--also NAME] [--calls NAME] [--secret DIR] [--network | --host-network] [--state] [--gpu] [--data DIR] [-- ARG...]
```

- `NAME` is the service's name.
- `--image` is the program's image, by its full name, which the host already holds. Its entry point is the program.
- `--also NAME` is a second name that the program serves, for one process that hosts two services, as `sealab-svc-telemetry` does.
  The unit makes and mounts the directory of that name, as it does the service's own, and passes no flag for it.
  The program learns the second name from its own arguments, and binds the second socket at `service.sock` in that directory, where the Linker finds it.
  The unit, its container and its state have the first name alone.
  The command checks that the second name is a service name and is not the first. It cannot check that no other unit has the name: the operator keeps it apart (see `docs/reference/telemetry.md`, "The image and the unit").
  An empty `--also` is no second name, as an empty `--secret` is no secret.
- `--calls NAME` is another service of the host that the program calls.
  The unit makes the directory of that name and mounts it read-only, and passes no flag for it: the program learns the name from its own arguments.
  The unit gets no network for it and no order with the other unit, so each of the two starts and stops alone, and the program finds the socket while the other service is up.
  The program then holds all of that service: it can make each call, and state any scope.
  So `--calls` is only for a service that gives no scope any power, such as one that reads public data, and never for one that acts as an account or holds a key (see `docs/realm-contract.md`, "What a service does").
  The Linker does not see such a call, so it has no span and no line in the Linker's log.
  The command checks that the name is a service name, and neither `NAME` nor that of `--also`. It cannot check what the service does.
  An empty `--calls` is no service to call.
- `--secret DIR` is the directory of the program's secret on the host, for a program that takes a key. The unit mounts it read-only at `/run/sealab/secret`, and passes `--key /run/sealab/secret/key`.
- `--network` gives the program podman's default network, and mounts the host's certificate authorities read-only. The unit then waits for a default route of the host before each start, because podman makes the network at the start from the host's routes of that moment, and a start before the host has a route gives the program no route out until the next start. Without `--network`, the program has no network.
- `--host-network` gives the program the host's own network, where `localhost` is the host, and mounts the host's certificate authorities read-only. A unit has one network: the command refuses both flags.
- `--state` gives the program a directory of its own on the disk, `%S/sealab/services/NAME`, at the same path, and passes `--state %S/sealab/services/NAME`. `%S` is systemd's name for the user's state directory, by default `~/.local/state`.
- `--gpu` gives the program the host's GPUs: the unit has `AddDevice=nvidia.com/gpu=all`, which needs a CDI specification of the GPUs on the host (`nvidia-ctk cdi generate`), and a writable root, because the GPU's start hooks write into the root and a start fails on a read-only root.
- `--data DIR` is a directory of the host that the program reads, such as a model's. The unit mounts it read-only at `/run/sealab/data`. `DIR` is an absolute, clean path.
- Each argument after `--` goes to the program unchanged, after the unit's own flags.
  The exception is `--key` with the path of one file directly below `/run/sealab/secret`: the command takes it out, and the unit passes it as its own `--key`, before the other arguments.
  The flags may come before and after `NAME`.

The program takes `--name NAME` and `--socket PATH`, and `--key FILE` with a secret, as `sealab-svc-anthropic` does, and `--state DIR` with a state, as `sealab-svc-git` does.
The command refuses a value that could add a directive, a second argument or an expansion of systemd's to the unit: a name that is no service name, an image that is not a full name, a `DIR` that is not an absolute, clean path of letters, digits and `. _ / @ + -`, and an argument that is empty, longer than 1024 bytes, or holds a character other than letters, digits and `. _ / @ + = : , * -`.
A `*` passes because systemd expands no pattern of files in a unit's command, and the pattern of a ref of git has one.
It refuses `--name`, `--socket` and `--state` among the program's arguments too: the unit sets them, and a second value would move the socket from where the Linker finds it.
It takes `--key` among them only with a unit that has a `--secret`, once, and with the path of one file directly below `/run/sealab/secret/`, such as `--key /run/sealab/secret/auth.json`: that file is then the program's key file, in the place of `key`.
It refuses every other value of `--key` with a line that says why.
A refusal names the argument by its place and never shows its value, because an argument can be a key that was pasted in the wrong place.

The unit:

- runs the container `sealab-svc-NAME`, with a read-only root (except with `--gpu`), no capability and no new privileges;
- mounts the service's own directory, `%t/sealab/services/NAME`, at the same path, and makes it and its parent with mode 0700 before each start when either is absent; a directory that exists keeps its mode, and the Linker sets the mode of `services` to 0700 at its start;
- with `--also`, does the same for the directory of the second name;
- with `--calls`, makes the directory of that service with mode 0700 before each start when it is absent, and mounts it read-only at the same path; the mount is of the directory and not of the socket, so a service that starts again is found, and a directory that is removed and made again is found only after the next start of this unit;
- with `--data`, mounts `DIR` read-only at `/run/sealab/data`, and with `--gpu` has `AddDevice=nvidia.com/gpu=all`;
- mounts the secret's directory read-only, and with `--network` or `--host-network` the host's `/etc/ssl/certs/ca-certificates.crt` read-only; the mount is of the directory and not of the key file, so a key that is renamed onto the file serves from the next call;
- with `--state`, mounts `%S/sealab/services/NAME` read-write at the same path, and makes it and its parent with mode 0700 before each start when either is absent;
- has `Network=host` with `--host-network`, and `Network=none` with neither network;
- with `--network`, waits before each start, after the lines that make directories, until the host has a default route, IPv4 or IPv6; systemd's limit on the time of a start ends a wait that does not end, and `Restart=always` starts the unit again;
- restarts the program after every end that a stop of systemd's did not make, `Restart=always`, with a delay that starts at 1 second and grows over 5 restarts to 60 seconds: `RestartSec=1s`, `RestartSteps=5` and `RestartMaxDelaySec=60s`;
- has no limit on the rate of starts, `StartLimitIntervalSec=0`. With systemd's limit, a program that fails again and again ends in the state `failed`, and only a person clears that; the growing delay bounds the rate instead;
- is wanted by `default.target`, so the service starts with the user's systemd manager (see `docs/reference/install.md`, "Install", for when that manager runs).

`Restart=always` restarts a program that exits with status 0 too: a service of the host has no end of its own, so any end is an outage.
A program that cannot start, such as one whose key is not yet placed, is tried again each minute, and serves at the first try after the key is there.
The operator owns the unit, and may edit it.
A host whose bundle of certificate authorities is at another path puts that path on the left of the first colon of the unit's line `Volume=/etc/ssl/certs/ca-certificates.crt:/etc/ssl/certs/ca-certificates.crt:ro`.

### What the Linker finds

The Linker's unit mounts `$XDG_RUNTIME_DIR/sealab/services` at the same path, and the Linker's flag `--services` names it.
The Linker reads the directory when it needs it: for a listing of the host's socket, for a `New` or a `Bind` that binds a name, and for each call.
It has no watch, no timer and no record of the directory, so what it finds is the directory as it is at that request.

- A directory of a service's name with a socket in it is a service.
- A directory with no socket is a service that is `unavailable`: its program is down. A socket that does not answer is the same.
- Anything else is no service: a name that is no service name, a name that starts with `sealab` and is neither `sealab.telemetry.write` nor `sealab.telemetry.read`, a link or a file in place of the directory, and a link, a regular file, a FIFO or a directory at the socket's path.
- The Linker follows no link below the directory. It opens the directory, the service's directory and the socket each without following a link, checks that the last is a socket, and connects to the socket that it opened, through `/proc/self/fd`. A program owns its own directory, and could put a link at its socket's path between a check and a connect by the path; the Linker reaches sockets that no service may, such as the Runner's.
- A listing reads at most 64 entries of the directory.
  Above that, `GET /` and `/sys/realm/Show` with no realm of the host's socket answer `unavailable`, with a message that names the directory and says to remove from it each entry that is not a service, and the Linker logs "the host's services cannot be listed" with the same reason.
  They do not give a part of the services: which entries a partial read gives depends on the file system, and a listing that lacks a service looks whole.
  A call by name, `GET /<service>` and a `New` or a `Bind` that binds a name into a realm read no listing, and still reach their service.
  A `realm bind` of the root reads the listing, and answers `unavailable` too.

The host's own socket holds every service of the directory, the system's services at `/sys/realm`, `/sys/task` and `/sys/volume`, and each name that the root binds (see "A name that the root binds").
A realm below it holds the paths that it reaches a service by: those that its maker bound into it, the binds of the names that a daemon or a task of the realm serves, and its inward binds (see `docs/reference/realms.md`, "A realm's services").
A service that starts is in the next listing of the host's socket, and no realm below it holds it.
A service that stops keeps its directory: the host's socket lists it with an error, and a call answers `unavailable`.
A realm whose name leads to it gets the same, and keeps the name: when the program serves again, the next call reaches it.
When the directory goes, the host's socket no longer holds the name, unless the root binds it, and a `New` of the host's socket that binds it gets `not_found`.
The host's directory gives each service the path `/NAME`.
A restart of the Linker restores a realm whose record names a service that the directory no longer has, with that name unavailable.

The Linker gets the Runner's socket with the flag `--runner`.
It calls `sealab.runner.Write` for its own work, and no realm reaches it: not the host's socket, not a realm below it, and no entry of the directory, whatever the directory holds.
A record that names it, which no Linker writes, is held at a restore.

### A name that the root binds

A daemon, or a task that serves, in a realm at any depth below the root can serve a name of the host in place of a program in the directory:

```
bin/sealab realm bind --bind /bsky.read=./atrt/read
bin/sealab service describe /bsky.read
bin/sealab realm new daftpunk --bind /bsky.read
```

`atrt` is an example of a realm directly below the root, and `read` of a name that a daemon in it serves.
A task that serves (`docs/reference/tasks.md`, "A task that serves a name") loses the name when it ends, and a daemon keeps it.
The root lends `bsky.read` as it lends a service of the directory, and `service list`, `describe` and `call` on the host take it as any other name.
The Linker keeps these names in `root-realm.json` in its state directory, and they stay after a restart.
To bind a name at the root is to trust its server to take the calls of that name.
It grants no facts: the Linker puts the facts that a server states, such as a count of tokens, on the span of a call only when the server's realm holds the attribute `sealab.telemetry/facts` (see `docs/reference/telemetry.md`, "The Linker's spans").
Whoever can make a daemon or run a task that serves in that realm can serve the name in its place, and a task in a realm above it on the path can do so when it holds `/sys/realm` and `/sys/task`, so give no realm of the path a `/sys/realm` or a `/sys/task` that it does not need.

To move a service into a realm, stop its program, remove its directory, and bind its name at the root: while the directory holds the name, the bind is refused with `already_exists`.
Each realm that holds the name reaches the server at its next call, with no change of the realm and no restart of its tasks.
Between the two steps, a call of the name answers `unavailable`.
To keep the facts of the service, lend the realm of its server `sealab.telemetry/facts`, and each realm above it first: `sealab realm bind REALM --attr sealab.telemetry/facts=enabled`.
To move it back, start the program again and take the name from the root.
While the root binds a name, a service of the directory with that name is not reached, and the Linker logs once "a service of the host has a name that the root binds, and nothing reaches it while the root binds the name".

`sealab realm bind --exact` with no realm named gives the root the names and the words of its options alone, so to take one name away, give the other names and each word of an image, a network and a device (see `docs/reference/realms.md`, "The words of the root"):

```
bin/sealab realm show
bin/sealab realm bind --exact --bind /other.name=./atrt/other --image base=localhost/sealab-base:dev
bin/sealab realm bind --exact --image base=localhost/sealab-base:dev
```

The first command gives each name and each word of the root, with its source, and the last takes all of the names away.
Each command is refused when a realm holds a word that it does not give.

### The protocol

A service may state its protocol in its own description, in the member `protocol`: a reference of an owner, a name and a version.
`sealab-svc-anthropic` states `anthropic.com/messages/v1`, the constant `anthropic.Protocol` in `internal/inference/anthropic`, which the proxy checks (see `docs/reference/agents.md`, "The proxy").
`sealab-svc-openai` states `openai.com/responses/v1`, the constant `openai.Protocol` in `internal/inference/openai`.
`sealab-svc-antigravity` states `google.com/antigravity/v1`, the constant `antigravity.Protocol` in `internal/inference/antigravity`.
`sealab-svc-jev` states `typesafe.ai/systemone/v1`, the constant `jev.Protocol` in `internal/inference/jev`.
`sealab-svc-tinker` states `thinkingmachines.dev/tinker/v1`, the constant `tinker.Protocol` in `internal/inference/tinker`.
`sealab-svc-llama` states `anthropic.com/messages/v1`, the protocol of the Anthropic service, because its endpoint `Messages` passes the same call.
It has a second endpoint, `Decide`, which the protocol does not cover (see `docs/reference/inference.md`, "The llama service").
The operator runs the program, so its word is the operator's.
A protocol says what a service speaks, so that a client can find it, and grants no right to call.
The Linker passes it into the entry of `GET /` and into the answer of `/sys/realm/Show`, and `sealab service list` and `sealab realm show` show it in the column `PROTOCOL`.
The Linker passes on the protocol of any service when it is a reference, and refuses a description whose protocol is not one.
It holds no service to a value.
The services `/sys/realm`, `/sys/task` and `/sys/volume` state `sealab.olix0r.net/realm/v1`, `sealab.olix0r.net/task/v1` and `sealab.olix0r.net/volume/v1`, the constants `RealmProtocol`, `TaskProtocol` and `VolumeProtocol` in `internal/linker`.
Their names stay fixed.
A task serves a description for a served name, and its protocol is what the task states, as a host service's protocol is what its operator states: the entry of `GET /` has the `protocol` that the description states, when it is a reference, and has `"server": true` (`docs/realm-contract.md`, "A realm's services").
No other name that a realm holds reaches a program in a realm, so a server is the only program in a realm that can state a protocol.
An entry whose description cannot be read has no protocol.
Nothing checks that the program speaks the protocol that it states.

### A service of the host, from start to end

The inference service `main.anthropic`, with its key in the directory `~/.config/sealab/secrets/main.anthropic`, which is an example: the operator picks the path.
The commands run in the root of a checkout that has built `bin/sealab` (see `docs/reference/install.md`, "Install").

Run this command alone: it waits for the key. Paste the key, then press Enter.

```
sh demo/place-key.sh ~/.config/sealab/secrets/main.anthropic/key
```

```
bin/sealab host unit main.anthropic --image localhost/sealab-svc-anthropic:dev \
  --secret ~/.config/sealab/secrets/main.anthropic --network \
  > ~/.config/containers/systemd/sealab-svc-main.anthropic.container
systemctl --user daemon-reload
systemctl --user start sealab-svc-main.anthropic.service
bin/sealab service list
systemctl --user stop sealab-svc-main.anthropic.service
```

The first command places the key, in a directory of mode 0700 and a file of mode 0600 (see `docs/reference/demo.md`, "To place a key").
The second prints the unit into the user's Quadlet directory, and the next two make systemd read it and start it.
`sealab service list` then shows `main.anthropic` with its protocol, `anthropic.com/messages/v1`, and its endpoint `Messages`: the Linker found its socket, `$XDG_RUNTIME_DIR/sealab/services/main.anthropic/service.sock`.
After the stop, the listing marks `main.anthropic` as a service that does not answer, and a later `start` brings it back.
`journalctl --user -u sealab-svc-main.anthropic.service` is its journal.
To remove the service, stop it, remove its file, reload systemd, and remove its directory:

```
rm ~/.config/containers/systemd/sealab-svc-main.anthropic.container
systemctl --user daemon-reload
rmdir $XDG_RUNTIME_DIR/sealab/services/main.anthropic
```

A realm that holds the name keeps it, and a call answers `unavailable`.

## A move from a name to a path

A path of more than one part, such as `/bsky/read`, says what a service is for, and a realm lends a set of such paths with one bind.
The system's own services need no step.
The Linker serves them at `/sys/realm`, `/sys/task` and `/sys/volume`, and holds the telemetry service at `/telemetry/write` and `/telemetry/read`.
It reads each name of before, such as `sealab.task`, as its path, in a bind, a record, a flag and a request.
It writes the record of a realm in paths at the next change of that realm.
`bin/sealab realm bind REALM --bind /sys/task` is such a change, and it changes nothing else of a realm that holds the service.

A name that the root binds moves in three steps, in this order.
The example moves `/bsky.read`, which the daemon `read` of the realm `atrt` serves, to `/bsky/read`.

1. Bind the path beside the name.

   ```
   bin/sealab realm bind --bind /bsky/read=./atrt/read
   ```

   The root holds both, and each leads to the same server.
2. Move each realm that holds the name: bind the path, move the programs of the realm to the path, and then give the realm its binds without the name.

   ```
   bin/sealab realm bind daftpunk --bind /bsky/read
   bin/sealab realm bind daftpunk --exact --bind /bsky/read --bind /sys/task --image base
   ```

   `--exact` makes the realm what `realm new` with the same options makes, so give it everything that the realm keeps.
   `bin/sealab realm show daftpunk` lists what the realm holds now.
   Bind the path in a realm before you bind it in the realms below it.
   Take the name from the realms below a realm before you take it from that realm, or the change is refused.
3. Remove the name from the root, when `bin/sealab realm list` shows no realm that holds it.

   ```
   bin/sealab realm bind --exact --bind /bsky/read=./atrt/read --image base=localhost/sealab-base:dev
   ```

   `--exact` drops the rest of the root, so give it each name and each word that the root keeps.
   The change is not refused while a realm holds the name: a call of the name in that realm then answers `unavailable`, so do this step only when no realm holds it.

A service of the host's directory has the path `/NAME` alone, and the root binds no path to it.
To give it a path of more parts, serve it from a daemon of a realm ("A name that the root binds"), and then do the three steps.

The proxy of a harness finds its model at `/model/KIND` first, such as `/model/anthropic`, and then under the names of before (see `docs/reference/agents.md`).
No part of sealab binds `/model`: the operator does, in the three steps.

### A Linker from before the paths

A Linker from before this form restores a record that this Linker wrote, and reads `/sys/task` as a path to a service `sys` of the host, which the host does not have.
- A bind of a path of the system's answers `unavailable` there, and the realm does not hold `sealab.realm`, `sealab.task` or `sealab.volume`: its tasks run no task and make no realm.
- A realm whose record holds another name that starts with `sealab`, as a bind or as a name that a daemon or a task serves, is held at the restore.
  So is a realm whose record binds one of the five names to a path, such as `/sealab.task` to `/sys/task`: this Linker writes that bind only for a realm that holds the name as a path of its own.
  So is a realm whose record binds a path of the system's to one of the five names, such as `/sys/task` to `/sealab.task`: this Linker writes that bind for a realm that a `New` with `sealab.task` makes below a realm that holds the name as a path of its own.
- No record is lost, and the host acts on each realm.
  `sealab realm bind REALM --exact --bind sealab.task`, with everything else that the realm keeps, gives a realm the service again with that Linker.
  Without `--exact`, the bind of `/sys/task` stays, and the command line in the realm fails on it.
- A record that the Linker from before then writes can hold a name beside its path, such as `/sealab.task` beside `/sys/task`.
  This Linker restores it (`docs/realm-contract.md`, "The system's paths").

## A service in Go

A service can live in a repository of its own.
A Go program outside this repository writes a service with the package `tangled.org/olix0r.net/sealab/service`.
`go get tangled.org/olix0r.net/sealab/service@latest` adds the package and what it needs.
The module needs Go 1.27.
The least program that serves a name is `Example` in `service/example_test.go`, and `service/servicetest` checks a service in the program's tests.
The names of the two packages can change until the module has a first version.

## A stream

A body or an answer may be a stream of any length, as `docs/realm-contract.md`, "A stream", defines it.
The Linker passes both as they arrive and holds neither whole, and it sets no limit on their size.
It frames each hop anew: it removes the hop-by-hop headers, and every header that `Connection` names, in both directions, before it sets `Sealab-Realm` and `traceparent`.
It passes no trailer to either side, and it reads the trailer `Sealab-Facts` of a service's answer for its span, and of a server's answer only when the server's realm holds the attribute `sealab.telemetry/facts` (see `docs/reference/telemetry.md`, "The Linker's spans").
It relays no `1xx` answer, and a `101` or any `3xx` from a service becomes `unavailable`.
An answer that a service gives before the body has ended passes, and the Linker then reads no more of the body.
On HTTP/1.1, an answer that leaves the body unread, the service's or the Linker's own, closes the connection after it.
On HTTP/2 the answer ends the stream, and the connection goes on.
The Linker writes the line "call" of a call that streams once, at its end, with the final status.
The line has `aborted` true when the Linker ended the call before the end of the answer, because the service's answer broke off or because the client closed the call first.
A Codex agent closes each model call when it has the end of the response, so the line of such a call can have `aborted` true with the status 200.

The Linker bounds the time to read the head of a request, 10 seconds.
It bounds no body and no answer that still moves.
It cuts a call on which no byte of its body and none of its answer moves for 15 minutes, because an answer that is not streamed can take minutes to begin.
On HTTP/1.1 it closes the connection, and on HTTP/2 it resets the stream.
It also closes a connection on which no byte moves for 15 minutes.
The same 15 minutes close a kept connection that sends no request.

`service.Handler` gives a `GET` of `/<service>` the description.
It gives a request below an endpoint with `TakesRest` to that endpoint, and `service.Rest` gives the handler what follows the endpoint's part: `a/b` for `/<service>/<endpoint>/a/b`, and nothing for the endpoint's own path.
A path below any other endpoint gets `not_found`, as does one with an empty part, `.` or `..` after the endpoint.
A part below the endpoint of a call through the Linker is any part that is not empty, is not `.` or `..`, and has no `/`, no space and no control character, so it may start with a digit.
`service.Rest` gives its bytes as the caller sent them.
The Linker answers `not_found` for a path with a `%`, so an id with other characters goes in the query or in the body.

A service in Go offers an endpoint in another format with `service.Stream`.
The endpoint has a name and a description and no schema.
Its handler learns the caller with `service.Scope`, as every handler does, and reads the body and writes the answer itself.
It reads the body before it writes the answer: once the handler has written the status, a read of the body fails.
The framework keeps the rules of `docs/realm-contract.md`, "What a service does", for it: the `Sealab-Realm` check, the path never normalized, `POST` alone, no redirect and no `101`.
A `3xx` or a `101` that the handler writes becomes `internal`, and the handler cannot take the connection.
The handler must hold at most 1 MiB of a body or of an answer in memory.
A handler whose answer has no end of its own ends it when `service.Stopping` of the request's context closes.
`service.ServeUnix` closes that channel when the service begins to stop, and then waits at most 10 seconds for the calls in progress.
A stream that waits on nothing else holds the stop for those 10 seconds, and a container's stop kills the program at the same time.
