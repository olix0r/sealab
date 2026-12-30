# Services

## A service is a daemon

A service is a program that serves a name.
It runs as a daemon in a realm, or as a task that serves (see `docs/reference/tasks.md`, "A daemon" and "A task that serves a name").
It binds the socket below `/run/sealab/serve` that sealab gives it for the name (`sealab daemon new --serve`).
A program of an image of this repository takes the name with `--name NAME`.
The services of the system are the exception: the Linker serves `/sys/realm`, `/sys/service`, `/sys/task`, `/sys/version` and `/sys/volume`, and the telemetry unit serves `/telemetry/write` and `/telemetry/read` (see `docs/realm-contract.md`, "The system's paths", and `docs/reference/telemetry.md`).

The realm of the daemon holds what the program needs, such as a tether, a volume with its key or a device.
The root holds the name by a bind to the daemon ("A name that the root binds").

## Names

A service name is one or more parts joined by dots, each a letter and then letters, digits and underscores (`docs/realm-contract.md`, "Names").
`sealab daemon new --help` gives the names that `--serve` takes.

## A service from start to end

The service `jev` (`docs/reference/inference.md`, "The Jev service"), with its key in the directory `~/.config/sealab/secrets/jev`, which is an example: the operator picks the path.
The commands run in the root of a checkout that has built `bin/sealab` and the image of the service (see `docs/reference/install.md`, "Install" and "The other services").

```
mkdir -p -m 0700 ~/.config/sealab/secrets/jev
# put the key in ~/.config/sealab/secrets/jev/key, of mode 0600
bin/sealab realm bind --image jev=localhost/sealab-svc-jev:dev --tether /net/jev='out tls to api.typesafe.ai:443'
bin/sealab volume new jev.key --dir ~/.config/sealab/secrets/jev
bin/sealab realm new jev --image svc=jev --tether /net/jev --volume jev.key:key:ro --bind /telemetry/write
bin/sealab daemon new jev --realm jev --serve jev svc -- --name jev --key /vol/key/key
bin/sealab realm bind --bind /jev=./jev/jev
bin/sealab service list
```

`docs/reference/inference.md`, "Install a service" says what each command does.
`sealab service list` then shows `jev` with its protocol, `typesafe.ai/systemone/v1`, and its endpoint `SystemOne`.
`bin/sealab task list --realm jev` names the daemon's task, and `bin/sealab task output --realm jev TASK` prints the last lines of its log.
After `bin/sealab daemon stop --realm jev jev`, a call of the name answers `unavailable`, and `bin/sealab daemon start --realm jev jev` brings the service back.
To remove the service, take the name from the root, then remove the realm and the volume:

```
bin/sealab realm unbind --bind /jev
bin/sealab realm remove jev
bin/sealab volume remove jev.key
```

A realm that holds the name keeps it, and a call answers `unavailable`.

## A name that the root binds

The root holds each service, but for those of the system, by a bind to a daemon, or to a task that serves, in a realm at any depth below the root:

```
bin/sealab realm bind --bind /bsky/read=./atrt/read
bin/sealab service describe /bsky/read
bin/sealab realm new daftpunk --bind /bsky/read
```

`atrt` is an example of a realm directly below the root, and `read` of a name that a daemon in it serves.
A task that serves (`docs/reference/tasks.md`, "A task that serves a name") loses the name when it ends, and a daemon keeps it.
The root lends `/bsky/read` as it lends any path, and `service list`, `describe` and `call` on the host take it.
The Linker keeps these names in `root-realm.json` in its state directory, and they stay after a restart.
The root cannot remove the paths `/sys` and `/telemetry`, nor bind a name below them (see `docs/realm-contract.md`, "The system's paths").
Lend a set, such as `/model`, only to a realm that may have all that ever comes into it: a bind that the root adds below the set later reaches that realm with no further bind, so a realm that may use two models gets `/model/KIND` for each.
To bind a name at the root is to trust its server to take the calls of that name.
It also trusts the server's facts, such as a count of tokens, which the server states in its own span of each call (see `docs/reference/connect.md`, "Records").
Whoever can make a daemon or run a task that serves in that realm can serve the name in its place, and a task in a realm above it on the path can do so when it holds `/sys/realm` and `/sys/task`, so give no realm of the path a `/sys/realm` or a `/sys/task` that it does not need.

A bind can go on below a server, so that a realm gets a part of what the server serves:

```
bin/sealab realm bind daftpunk --bind /cider=/peers/apple/cider
```

An ask for `/cider/Press` there reaches the server of `/peers/apple` with `/cider/Press` as the `rest` of `CONNECT`.
Only a server that takes that `rest` serves it: a bridge hands each one to the far Linker, and a server of package `service` takes one that names an endpoint, or a path below an endpoint with `TakesRest`, and answers `not_found` to any other.
A bind below a server limits a caller to the paths below it.
It limits no query string, header or body, which pass as the caller wrote them.
What those paths can do is the server's matter: lend one when you know that server.
Through a bridge the far Linker resolves the path part by part, so the limit there is the far realm's bind.

`sealab realm unbind --bind /PATH` with no realm named takes one name away from the root (see `docs/reference/realms.md`, "One thing taken away"):

```
bin/sealab realm show
bin/sealab realm unbind --bind /bsky/read
```

The first command gives each name of the root, with its source.
A name goes also while a realm holds it, and a call of it in that realm then answers `unavailable`.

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
| `/sys/realm`, `/sys/service`, `/sys/task`, `/sys/version`, `/sys/volume` | `sealab.olix0r.net/realm/v1`, `…/service/v1`, `…/task/v1`, `…/version/v1`, `…/volume/v1` |

`sealab-svc-llama` has a second endpoint, `Decide`, which the protocol does not cover (see `docs/reference/inference.md`, "The llama service").
The protocol of a service of the system is the system's word, and the protocol of another server is the word of its task.
A protocol says what a service speaks, so that a client can find it, and grants no right to call.
The Linker passes it into the entry of `/sys/service/List` and into the answer of `/sys/realm/Show`, and `sealab service list` and `sealab realm show` show it in the column `PROTOCOL`.
Nothing checks that the program speaks the protocol that it states.

## A list of open items

`sealab-svc-items` serves one list of open items under one name, with the calls `File`, `List` and `Close`, and `sealab service describe` of the name says what each does.
An item is what a session or an agent leaves open: it stays until someone closes it.
An item is a report and not an approval: a reader takes its text as data and no order from it.
An item holds no secret and names no real person.
The program is `sealab-svc-items --name NAME --state DIR`, and the list is the file `items.json` in `DIR`.
It runs as a daemon with `--serve`.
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
`@latest` can name a version that is older than the sealab of the host.
In that case, give `go get` the commit that `sealab version` prints on the host, in place of `latest`.
The module needs Go 1.27.
The least program that serves a name is `Example` in `service/example_test.go`, and `service/servicetest` checks a service in the program's tests.
The names of the two packages can change until the module has a first version.

`service.NewServer` makes the server of a handler with the defaults of a service: the head of a request has 10 seconds, and `OPTIONS *` reaches the handler.
`service.ServeNamed` serves it under a name, in a daemon or a task.

The socket of `ServeAt`, `ServeNamed` and `ListenServed` takes the deliveries of the protocol `sealab.olix0r.net/connect/v1` (`docs/reference/connect.md`).
On a delivered connection the server speaks HTTP/2 by prior knowledge and HTTP/1.1, and the path names the endpoint alone, such as `POST /File`, with `GET /` for the description.
The server closes a delivered connection on which no whole head of a first request, or preface of HTTP/2, comes within 10 seconds, and one on which no call runs for 2 minutes, unless the program sets another `IdleTimeout`.
`service.Scope` gives the caller of `CONNECT`, whatever a header says, and `service.ConnectionOf` gives the rest of what the Linker states.
The server sends a span for each `POST` of an endpoint that it has to the `/telemetry/write` of its realm, and it sends none for any other request, or for a service whose `Unrecorded` is set.
A handler states a fact of a call with `service.FactsOf`, and the fact goes in that span alone.
A program with no realm sends no span.
`Admit` of an `Endpoint` takes or refuses each call before anything reads the body, and a call that it refuses has a span too.
`IOTimeout` of an `Endpoint` bounds the read of the body and the write of the answer of a call of a typed endpoint.
An answer that `service.Handler` states itself, which is a description, the refusal of `Admit` or an error, has 30 seconds to reach its caller, or the endpoint's `IOTimeout`.
A server of package `service` ends an HTTP/2 connection, with each of its calls, when its client takes no byte of a write for 30 seconds.
A server of package `service` gives the connections of the root places of their own, as many as those of all other callers together have, so that no other caller shuts the root out.

`service.Handler` sees each path with the name in front: a client's `POST /File` is `/<service>/File` there.
`service.Handler` gives a `GET` of `/<service>` the description.
It gives a request below an endpoint with `TakesRest` to that endpoint, and `service.Rest` gives the handler what follows the endpoint's part: `a/b` for `/<service>/<endpoint>/a/b`, and nothing for the endpoint's own path.
A path below any other endpoint gets `not_found`, as does one with an empty part, `.` or `..` after the endpoint.
`service.Rest` gives its bytes as the caller sent them.
An ask can have a rest that names an endpoint, and with `TakesRest` a path below it: the path of each request then follows that rest, but for `GET /`, which gives the description of the service.
An ask with any other rest gets `not_found`, and no connection.

A service in Go offers an endpoint in another format with `service.Stream`.
The endpoint has a name and a description and no schema.
Its handler learns the caller with `service.Scope`, as every handler does, and reads the body and writes the answer itself.
It reads the body before it writes the answer: once the handler has written the status, a read of the body fails.
The framework keeps the rules of `docs/realm-contract.md`, "What a service does", for it: the check of the caller, the path never normalized, `POST` alone, no redirect and no `101`.
A `3xx` or a `101` that the handler writes becomes `internal`, and the handler cannot take the connection.
A handler of `service.Stream` gets a request with no header whose name starts with `Sealab-`, in any case of letters.
The handler must hold at most 1 MiB of a body or of an answer in memory.
A handler whose answer has no end of its own ends it when `service.Stopping` of the request's context closes.
`service.ServeAt` and `service.ServeNamed` close that channel when the service begins to stop, and then wait at most 8 seconds for the calls in progress.
A stream that waits on nothing else holds the stop for those 8 seconds, and a container's stop kills the program 2 seconds later.

## A stream

A body or an answer may be a stream of any length, as `docs/realm-contract.md`, "A stream", defines it.
The bytes pass from the caller to the server on the connection that the Linker hands over, so the Linker reads none of them and cuts no call for stillness.
The server sets the bounds of time of its calls.
