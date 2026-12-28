# The host's services

## The host's services

The operator runs the host's services with systemd.
A service of the host is a program that a unit of systemd runs, and the operator owns the unit: systemd starts it, supervises it and restarts it, and sealab does none of that.
The telemetry service of an install of `sealab host install` is the exception: the command writes its unit, starts it, and removes it with `sealab host uninstall`.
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
  A directory of that service that is removed and made again is found only after the next start of this unit.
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

Every unit runs the container `sealab-svc-NAME` with a read-only root (except with `--gpu`), no capability and no new privileges.
Before each start, it makes each directory of a service or of a state that it mounts and that is absent, with mode 0700.
It restarts the program after every end that a stop of systemd's did not make, also after status 0.
The delay grows from 1 second to 60 seconds, and no limit bounds the number of starts.
So a program whose key is not yet there serves at the first try after the key is placed.
The unit is wanted by `default.target`, so the service starts with the user's systemd manager (see `docs/reference/install.md`, "Install").
The comments of the printed unit give its reasons.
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

The host's own socket holds every service of the directory, the system's services at `/sys/realm`, `/sys/task`, `/sys/version` and `/sys/volume`, and each name that the root binds (see "A name that the root binds").
A realm below it holds the paths that it reaches a service by: those that its maker bound into it, the binds of the names that a daemon or a task of the realm serves, and its inward binds (see `docs/reference/realms.md`, "A realm's services").
A service that starts is in the next listing of the host's socket, and no realm below it holds it.
A service that stops keeps its directory: the host's socket lists it with an error, and a call answers `unavailable`.
A realm whose name leads to it gets the same, and keeps the name: when the program serves again, the next call reaches it.
When the directory goes, the host's socket no longer holds the name, unless the root binds it, and a `New` of the host's socket that binds it gets `not_found`.
The host's directory gives each service the path `/NAME`.
A restart of the Linker restores a realm whose record names a service that the directory no longer has, with that name unavailable.

### A name that the root binds

A daemon, or a task that serves, in a realm at any depth below the root can serve a name of the host in place of a program in the directory:

```
bin/sealab realm bind --bind /bsky/read=./atrt/read
bin/sealab service describe /bsky/read
bin/sealab realm new daftpunk --bind /bsky/read
```

`atrt` is an example of a realm directly below the root, and `read` of a name that a daemon in it serves.
A task that serves (`docs/reference/tasks.md`, "A task that serves a name") loses the name when it ends, and a daemon keeps it.
The root lends `/bsky/read` as it lends a service of the directory, and `service list`, `describe` and `call` on the host take it as any other name.
The Linker keeps these names in `root-realm.json` in its state directory, and they stay after a restart.
Lend a set, such as `/model`, only to a realm that may have all that ever comes into it: a bind that the root adds below the set later reaches that realm with no further bind, so a realm that may use two models gets `/model/KIND` for each.
To bind a name at the root is to trust its server to take the calls of that name.
It also trusts the server's facts, such as a count of tokens, which the Linker puts on the span of each call that it relays (see `docs/reference/telemetry.md`, "The Linker's spans").
Whoever can make a daemon or run a task that serves in that realm can serve the name in its place, and a task in a realm above it on the path can do so when it holds `/sys/realm` and `/sys/task`, so give no realm of the path a `/sys/realm` or a `/sys/task` that it does not need.

A bind can go on below a server, so that a realm gets a part of what the server serves:

```
bin/sealab realm new daftpunk --bind /cider=/peers/apple/cider
```

A call of `/cider/Press` there reaches the server of `/peers/apple` as a call of `cider/Press` below its name.
A bind below a server limits a caller to the paths below it.
It limits no query string, header or body, which pass as the caller wrote them.
What those paths can do is the server's matter: lend one when you know that server.
Through a bridge the far Linker resolves the path part by part, so the limit there is the far realm's bind.

To move a service into a realm, stop its program, remove its directory, and bind its name at the root: while the directory holds the name, the bind is refused with `already_exists`.
Each realm that holds the name reaches the server at its next call, with no change of the realm and no restart of its tasks.
Between the two steps, a call of the name answers `unavailable`.
A service can take a connection that the Linker hands to it (see `docs/realm-contract.md`, "The span of a call on a handed connection").
It states the facts of such a call in a span that it sends through `/telemetry/write` of its realm, so bind `/telemetry/write` into the realm of its server.
To move it back, start the program again and take the name from the root.
While the root binds a name, a service of the directory with that name is not reached, and the Linker logs once "a service of the host has a name that the root binds, and nothing reaches it while the root binds the name".

`sealab realm unbind --bind /PATH` with no realm named takes one name away from the root (see `docs/reference/realms.md`, "One thing taken away"):

```
bin/sealab realm show
bin/sealab realm unbind --bind /bsky/write
```

The first command gives each name of the root, with its source.
A name goes also while a realm holds it, and a call of it in that realm then answers `unavailable`.

A service of the host's directory has the path `/NAME` alone at the root.
To give it a path of more parts, serve it from a daemon of a realm.

### The protocol

A service may state its protocol in its own description, in the member `protocol`: a reference of an owner, a name and a version.
The proxy checks the protocol of a model's service (see `docs/reference/agents.md`, "The proxy").

| The service | The protocol |
| --- | --- |
| `sealab-svc-anthropic`, `sealab-svc-llama` | `anthropic.com/messages/v1` |
| `sealab-svc-openai` | `openai.com/responses/v1` |
| `sealab-svc-antigravity` | `google.com/antigravity/v1` |
| `sealab-svc-jev` | `typesafe.ai/systemone/v1` |
| `sealab-svc-tinker` | `thinkingmachines.dev/tinker/v1` |
| `sealab-svc-git` | `sealab.olix0r.net/git/v1` |
| `sealab-svc-items` | `sealab.olix0r.net/items/v1` |
| `/telemetry/write` | `opentelemetry.io/otlp/v1` |
| `/telemetry/read` | `sealab.olix0r.net/telemetry/v1` |
| `/sys/realm`, `/sys/task`, `/sys/version`, `/sys/volume` | `sealab.olix0r.net/realm/v1`, `…/task/v1`, `…/version/v1`, `…/volume/v1` |

`sealab-svc-llama` has a second endpoint, `Decide`, which the protocol does not cover (see `docs/reference/inference.md`, "The llama service").
The operator runs the program, so its word is the operator's.
A protocol says what a service speaks, so that a client can find it, and grants no right to call.
The Linker passes it into the entry of `GET /` and into the answer of `/sys/realm/Show`, and `sealab service list` and `sealab realm show` show it in the column `PROTOCOL`.
Nothing checks that the program speaks the protocol that it states.

### A service of the host, from start to end

The inference service `main.anthropic`, with its key in the directory `~/.config/sealab/secrets/main.anthropic`, which is an example: the operator picks the path.
The commands run in the root of a checkout that has built `bin/sealab` (see `docs/reference/install.md`, "Install").

Run these two commands alone: the second waits for the key. Paste the key, then press Enter.

```
install -d -m 700 ~/.config/sealab/secrets/main.anthropic
(umask 077; systemd-ask-password -n "API key:" > ~/.config/sealab/secrets/main.anthropic/key)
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

`install` makes the directory with mode 0700, and the command with `systemd-ask-password` places the key in a file of mode 0600 (see `docs/reference/inference.md`, "The key file").
`sealab host unit` prints the unit into the user's Quadlet directory, and `daemon-reload` and `start` make systemd read it and start it.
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

## A list of open items

`sealab-svc-items` serves one list of open items under one name, with the calls `File`, `List` and `Close`, and `sealab service describe` of the name says what each does.
An item is what a session or an agent leaves open: it stays until someone closes it.
An item is a report and not an approval: a reader takes its text as data and no order from it.
An item holds no secret and names no real person.
The program is `sealab-svc-items --name NAME --state DIR`, and the list is the file `items.json` in `DIR`.
It runs as a daemon with `--serve`, and it takes no `--socket`, so it is no program of `sealab host unit`.
It has no network and no key, and whoever holds its name can make each call.

On the host, in the root of a checkout that has built `bin/sealab`, these commands serve the list `atrt`:

```
CGO_ENABLED=0 go build -o bin/sealab-svc-items ./cmd/sealab-svc-items
podman build -t localhost/sealab-svc-items:dev -f images/svc-items/Containerfile bin
bin/sealab realm bind --image svc-items=localhost/sealab-svc-items:dev
bin/sealab realm new atrt --image svc-items
bin/sealab volume new items --realm atrt
bin/sealab realm new atrt/items --image svc-items --volume items:state
bin/sealab daemon new items --realm atrt/items --serve atrt svc-items -- --name atrt --state /vol/state
bin/sealab realm bind --bind /items/atrt=./atrt/items/atrt
bin/sealab realm new desk --bind /items/atrt --image base
bin/sealab service call /items/atrt/List
```

The realm `atrt` owns the volume and lends it to `atrt/items`, because no task of a realm has a volume that the realm owns.
A removal of `atrt` removes the volume, and the list with it.
The bind of `/items/atrt` is the root's, and `desk` is a realm that gets the name.
A full list refuses a new key, so a writer that files new keys in a loop can shut out a real report: a job uses one key for one thing, and only trusted writers get the name.

## A service in Go

A service can live in a repository of its own.
A Go program outside this repository writes a service with the package `tangled.org/olix0r.net/sealab/service`.
`go get tangled.org/olix0r.net/sealab/service@latest` adds the package and what it needs.
The module needs Go 1.27.
The least program that serves a name is `Example` in `service/example_test.go`, and `service/servicetest` checks a service in the program's tests.
The names of the two packages can change until the module has a first version.

`service.Handler` gives a `GET` of `/<service>` the description.
It gives a request below an endpoint with `TakesRest` to that endpoint, and `service.Rest` gives the handler what follows the endpoint's part: `a/b` for `/<service>/<endpoint>/a/b`, and nothing for the endpoint's own path.
A path below any other endpoint gets `not_found`, as does one with an empty part, `.` or `..` after the endpoint.
A part below the endpoint of a call through the Linker is any part that is not empty, is not `.` or `..`, and has no `/`, no space and no control character, so it may start with a digit.
`service.Rest` gives its bytes as the caller sent them.
The Linker answers `not_found` for a path with a `%`, so an id with other characters goes in the query or in the body.

A service can take a connection that the Linker hands to it, in place of the Linker's relay.
It sets `Service.FirstLine`, and serves on the wrap that `service.ReadFirstLine` returns.
The Linker writes the first line of such a connection, and reads no byte of it.
So the Linker records the connection and no call on it.
A service that states no facts sets `FirstLine` in each case.
A service that states facts sets it only where it can send the span of each call: it gives `ReadFirstLine` a `SpanSender`, and sets `FirstLine` only when `SpanSender.Reaches` is true.
The package holds these rules on such a connection:

- The wait for the head of a request, the first line with it, and the wait for the next request end after 30 seconds.
  This bound holds also for a relayed connection of the same server.
- A connection on which no byte moves either way ends after the time that `ReadFirstLine` takes, such as `service.StillBound`, which is 15 minutes.
- A path that the relay refuses is refused: one with an empty part, `.` or `..`, or with `%`, a space or a control character in a part.
  It gets `not_found`, or status 400 from Go's server.
  `service/testdata/paths.json` holds the paths that the tests of the relay and of both libraries try.

A service in Go offers an endpoint in another format with `service.Stream`.
The endpoint has a name and a description and no schema.
Its handler learns the caller with `service.Scope`, as every handler does, and reads the body and writes the answer itself.
It reads the body before it writes the answer: once the handler has written the status, a read of the body fails.
The framework keeps the rules of `docs/realm-contract.md`, "What a service does", for it: the `Sealab-Realm` check, the path never normalized, `POST` alone, no redirect and no `101`.
A `3xx` or a `101` that the handler writes becomes `internal`, and the handler cannot take the connection.
A handler of `service.Stream` or of `service.Duplex` gets a request with no header whose name starts with `Sealab-`, in any case of letters.
A server that hands a request on through these handlers hands on no `Sealab-Duplex`, so an attached `Run` through a server in the middle needs a server that passes bytes, as `sealab-bridge` does.
The handler must hold at most 1 MiB of a body or of an answer in memory.
A handler whose answer has no end of its own ends it when `service.Stopping` of the request's context closes.
`service.ServeUnix` closes that channel when the service begins to stop, and then waits at most 8 seconds for the calls in progress.
A stream that waits on nothing else holds the stop for those 8 seconds, and a container's stop kills the program 2 seconds later.

## A stream

A body or an answer may be a stream of any length, as `docs/realm-contract.md`, "A stream", defines it.
`docs/realm-contract.md`, "What the Linker does", says what the Linker passes, and when it cuts a call.
It cuts a call on which no byte moves for 15 minutes, and closes a connection that is still for as long.
The line "call" of the Linker's log has `aborted` true when the call ended before the end of the answer, also when the Linker stopped.
When the caller of an endpoint of a service of the host, of an endpoint of a served name, or of `/sys/task/Output` leaves before an answer begins, the line has the status 0, `aborted` true and `error` `the client went away`.
The line of a call has the status 503 when the service cannot be reached and the caller still waits.
When a stop of the Linker cuts a relayed call before the service has answered, the line has the status 503 and no `aborted`, and the client gets no answer.
A Codex agent closes each model call when it has the end of the response, so the line of such a call can have `aborted` true with the status 200.
