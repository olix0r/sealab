# Services

## A service is a daemon

A service is a program that serves a name.
It runs in a realm as a daemon, or as a task that serves a name (see `docs/reference/tasks.md`, "A daemon" and "A task that serves a name").
The service binds the socket under `/run/sealab/serve` that sealab gives it for that name (`sealab daemon new --serve`).
Programs in this repository's images take the name with `--name NAME`.
System services are the exception: the Linker serves `/sys/realm`, `/sys/service`, `/sys/task`, `/sys/version`, and `/sys/volume`, and the telemetry unit serves `/sys/telemetry/write` and `/sys/telemetry/read` (see `docs/realm-contract.md`, "The system's paths", and `docs/reference/telemetry.md`).

The daemon's realm has what the program needs, such as a tether, a volume with its key, or a device.
The root has the name through a bind to the daemon ("A name that the root binds").

## Names

A service name consists of one or more parts joined by dots; each part starts with a letter followed by any number of letters, digits, or underscores (`docs/realm-contract.md`, "Names").
`sealab daemon new --help` describes the names that `--serve` accepts.

## A service from start to end

This example sets up the `jev` service (`docs/reference/inference.md`, "The Jev service") with its key in `~/.config/sealab/secrets/jev`.
That directory is an example; the operator chooses the path.
Run these commands from the root of a checkout where you have built `bin/sealab` and the service image (see `docs/reference/install.md`, "Install" and "The other services").

```
mkdir -p -m 0700 ~/.config/sealab/secrets/jev
# put the key in ~/.config/sealab/secrets/jev/key, of mode 0600
bin/sealab realm bind --image jev=localhost/sealab-svc-jev:dev --tether /net/jev='out tls to api.typesafe.ai:443'
bin/sealab volume new jev.key --dir ~/.config/sealab/secrets/jev
bin/sealab realm new jev --image svc=jev --tether /net/jev --volume jev.key:key:ro --bind /s/telemetry=/sys/telemetry/write
bin/sealab daemon new jev --realm jev --serve jev svc -- --name jev --key /vol/key/key
bin/sealab realm bind --bind /jev=./jev/jev
bin/sealab service list
```

`docs/reference/inference.md`, "Install a service", explains what each command does.
`docs/reference/volumes.md`, "A secret for a daemon", says how to hold the key when the service is below another realm.
`sealab service list` then shows `jev` with its protocol, `typesafe.ai/systemone/v1`, and its endpoint, `SystemOne`.
`bin/sealab task list --realm jev` lists the daemon's task, and `bin/sealab task output --realm jev TASK` prints the last lines of its log.
After you run `bin/sealab daemon stop --realm jev jev`, calls to that name return `unavailable`.
Running `bin/sealab daemon start --realm jev jev` brings the service back.
To remove the service, unbind the name from the root, then remove the realm and the volume:

```
bin/sealab realm unbind --bind /jev
bin/sealab realm remove jev
bin/sealab volume remove jev.key
```

A realm that has the name keeps it, and calls to that name return `unavailable`.

## A name that the root binds

Except for system services, the root has each service through a bind to a daemon, or to a task that serves a name, in a realm at any depth below the root:

```
bin/sealab realm bind --bind /bsky/read=./atrt/read
bin/sealab service describe /bsky/read
bin/sealab realm new daftpunk --bind /bsky/read
```

In this example, `atrt` is a realm directly below the root, and `read` is a name that a daemon in that realm serves.
A task that serves a name (`docs/reference/tasks.md`, "A task that serves a name") loses the name when the task ends, whereas a daemon keeps the name.
The root lends `/bsky/read` like any other path, and `service list`, `describe`, and `call` on the host accept it.
The Linker stores these names in `root-realm.json` in its state directory, so they persist across a restart.
The root cannot remove `/sys` or `/telemetry`, and cannot bind a name below them (see `docs/realm-contract.md`, "The system's paths").
Lend a set, such as `/s`, only to a realm that may have everything ever added below that set.
Any bind that the root adds below the set later reaches that realm without another bind, so give a realm that may use two models a `/s/NAME` bind for each.
Binding a name at the root means trusting its server to handle calls to that name.
You also trust the server's facts, such as a token count, which the server states in its own span for each call (see `docs/reference/connect.md`, "Records").
Anyone who can create a daemon or run a task that serves a name in the server's realm can serve that name in the server's place.
A task in a realm above the server's realm on the path can also do so if the task has `/sys/realm` and `/sys/task`.
Do not give `/sys/realm` or `/sys/task` to any realm on the path that does not need them.

A bind can extend below a server so that a realm gets a part of what the server serves:

```
bin/sealab realm bind daftpunk --bind /cider=/peers/apple/cider
```

In that realm, an ask for `/cider/Press` reaches the `/peers/apple` server with `/cider/Press` as the `rest` of `CONNECT`.
Only a server that accepts that `rest` serves the ask.
A bridge forwards every rest to the far Linker.
A server using package `service` accepts a rest that names an endpoint, or a path below an endpoint with `TakesRest`, and returns `not_found` for any other rest.
A bind below a server limits a caller to the paths below that bind.
It does not limit query strings, headers, or bodies; they pass through as the caller wrote them.
What those paths can do depends on the server: lend a path when you know that server.
Through a bridge, the far Linker resolves the path part by part, so the limit is the far realm's bind.

Running `sealab realm unbind --bind /PATH` without naming a realm removes one name from the root (see `docs/reference/realms.md`, "One thing taken away"):

```
bin/sealab realm show
bin/sealab realm unbind --bind /bsky/read
```

The first command lists each name in the root along with its source.
You can unbind a name even while a realm has it; calls to that name in that realm then return `unavailable`.

### The protocol

A service can state its protocol in the `protocol` member of its description, as a reference combining an owner, a name, and a version.
The proxy checks the protocol of a model service (see `docs/reference/agents.md`, "The proxy").

| The service | The protocol |
| --- | --- |
| `sealab-svc-anthropic`, `sealab-svc-llama` | `anthropic.com/messages/v1` |
| `sealab-svc-openai` | `openai.com/responses/v1` |
| `sealab-svc-antigravity` | `google.com/antigravity/v1` |
| `sealab-svc-jev` | `typesafe.ai/systemone/v1` |
| `sealab-svc-tinker` | `thinkingmachines.dev/tinker/v1` |
| `sealab-svc-git` | `sealab.olix0r.net/git/v1` |
| `sealab-svc-items` | `sealab.olix0r.net/items/v1` |
| `/sys/telemetry/write` | `opentelemetry.io/otlp/v1` |
| `/sys/telemetry/read` | `sealab.olix0r.net/telemetry/v1` |
| `/sys/realm`, `/sys/service`, `/sys/task`, `/sys/version`, `/sys/volume` | `sealab.olix0r.net/realm/v1`, `…/service/v1`, `…/task/v1`, `…/version/v1`, `…/volume/v1` |

`sealab-svc-llama` has a second endpoint, `Decide`, which the protocol does not cover (see `docs/reference/inference.md`, "The llama service").
For a system service, the system states the protocol; for any other server, the server's task states it.
A protocol identifies what a service speaks so that a client can find it; it does not grant permission to call the service.
The Linker includes the protocol in the `/sys/service/List` entry and in the `/sys/realm/Show` response.
`sealab service list` and `sealab realm show` display the protocol in the `PROTOCOL` column.
Nothing checks that the program speaks the protocol it states.

## A list of open items

`sealab-svc-items` serves one list of open items under one name, with the `File`, `List`, and `Close` calls.
Run `sealab service describe` on the name to see what each call does.
An item is something a session or an agent leaves open; it stays until someone closes it.
An item is a report, not an approval: a reader treats its text as data and does not take orders from it.
An item does not contain secrets or name real people.
You run the program as `sealab-svc-items --name NAME --state DIR`, and it stores the list in `items.json` inside `DIR`.
It runs as a daemon with `--serve`.
The service has no network access and no key; anyone who has its name can make every call.

To serve the list `atrt`, run these commands on the host from the root of a checkout where you have built `bin/sealab`:

```
CGO_ENABLED=0 go build -o bin/sealab-svc-items ./cmd/sealab-svc-items
podman build -t localhost/sealab-svc-items:dev -f images/svc-items/Containerfile bin
bin/sealab realm bind --image svc-items=localhost/sealab-svc-items:dev
bin/sealab realm new atrt --image svc-items
bin/sealab volume new items --realm atrt
bin/sealab realm new atrt/items --image svc-items --volume items:state
bin/sealab daemon new items --realm atrt/items --serve atrt svc-items -- --name atrt --state /vol/state
bin/sealab realm bind --bind /items/atrt=./atrt/items/atrt
bin/sealab realm new desk --bind /s/items=/items/atrt --image base
bin/sealab task run --realm desk base -- sealab service call /s/items/List
```

The realm `atrt` owns the volume and lends it to `atrt/items`, because tasks in a realm do not get a volume that the realm itself owns.
Removing `atrt` removes the volume and the list with it.
The root binds `/items/atrt`, and `desk` receives it as `/s/items`, the list that its clients use (`docs/realm-contract.md`, "The names of services").
A full list rejects a new key, so a writer that files new keys in a loop can shut out a real report.
A job uses one key for one thing; give the name only to trusted writers.

## A service in Go

A service can live in its own repository.
A Go program outside this repository implements a service with the `tangled.org/olix0r.net/sealab/service` package.
Run `go get tangled.org/olix0r.net/sealab/service@latest` to add the package and its dependencies.
`@latest` can resolve to a version older than the host's sealab.
In that case, pass the commit that `sealab version` prints on the host to `go get` instead of `latest`.
The module requires Go 1.27.
The smallest program that serves a name is `Example` in `service/example_test.go`, and `service/servicetest` lets you test a service in your program's tests.
These two package names can change until the module has a first version.

`service.NewServer` creates a server for a handler with service defaults: reading request headers has a 10-second timeout, and `OPTIONS *` requests reach the handler.
`service.ServeNamed` runs that server under a name in a daemon or a task.

The socket used by `ServeAt`, `ServeNamed`, and `ListenServed` accepts deliveries for the `sealab.olix0r.net/connect/v1` protocol (`docs/reference/connect.md`).
On a delivered connection, the server speaks HTTP/2 with prior knowledge and HTTP/1.1.
The request path names only the endpoint, such as `POST /File`, with `GET /` for the description.
The server closes a delivered connection if the complete headers of the first request, or the HTTP/2 preface, do not arrive within 10 seconds.
It also closes a connection if no call runs on it for 2 minutes, unless the program sets a different `IdleTimeout`.
`service.Scope` returns the `CONNECT` caller regardless of any request header, and `service.ConnectionOf` returns everything else the Linker states.
The server sends a span to its realm's `/s/telemetry` for each `POST` request to one of its endpoints.
It does not send a span for any other request, or for a service with `Unrecorded` set.
After an ask for `/telemetry/write` is answered `not_found`, the server drops its spans with no ask for 10 minutes, and then asks again.
A handler states a fact about a call with `service.FactsOf`, and that fact goes only into the call's span.
A program without a realm does not send spans.
`Admit` on an `Endpoint` accepts or refuses each call before anything reads the request body, and refused calls also get a span.
For a typed endpoint call, `IOTimeout` on an `Endpoint` bounds reading the request body and writing the response.
Responses that `service.Handler` writes itself (a description, an `Admit` refusal, or an error) have 30 seconds to reach the caller, or the endpoint's `IOTimeout`.
A server using package `service` closes an HTTP/2 connection, along with all calls on it, if the client does not read any bytes from a write for 30 seconds.
A server using package `service` reserves separate connection slots for the root, as many as all other callers have combined, so other callers cannot shut the root out.

`service.Handler` sees each path prefixed with the service name: a client's `POST /File` arrives as `/<service>/File`.
`service.Handler` responds to `GET` on `/<service>` with the service description.
It routes requests below an endpoint with `TakesRest` to that endpoint.
`service.Rest` returns what follows the endpoint's part: `a/b` for `/<service>/<endpoint>/a/b`, and nothing for the endpoint's own path.
A path below any other endpoint returns `not_found`, as does a path with an empty part, `.`, or `..` after the endpoint.
`service.Rest` returns those bytes as the caller sent them.
An ask can have a rest that names an endpoint, or, with `TakesRest`, a path below it.
The server then appends each request path to that rest, except for `GET /`, which returns the service description.
An ask with any other rest receives `not_found` and does not establish a connection.

A Go service offers an endpoint in another format with `service.Stream`.
The endpoint has a name and a description, without a schema.
Its handler gets the caller from `service.Scope`, like every other handler, and reads the request body and writes the response itself.
The handler reads the body before writing the response: once the handler writes the status, reading the body fails.
The package enforces the rules in `docs/realm-contract.md`, "What a service does", for the handler: checking the caller, never normalizing the path, allowing only `POST`, and disallowing redirects and `101` responses.
If the handler writes a `3xx` or `101` status, the response becomes `internal`, and the handler cannot hijack the connection.
A `service.Stream` handler does not receive headers whose names start with `Sealab-`, regardless of case.
The handler must keep at most 1 MiB of a request body or response in memory.
A handler whose response does not end on its own ends the response when `service.Stopping` on the request's context closes.
`service.ServeAt` and `service.ServeNamed` close that channel when the service begins to stop, and then wait at most 8 seconds for in-progress calls.
A stream that does not wait on anything else delays stopping for those 8 seconds, and stopping the container kills the program 2 seconds later.

## A stream

A request body or response can be a stream of any length, as `docs/realm-contract.md`, "A stream", defines it.
Bytes pass from the caller to the server over the connection that the Linker hands over, so the Linker does not read them and does not end calls for being idle.
The server sets the time limits for its calls.
