# The agent

An agent runs in a realm as a task of a tag of the agent image, here `localhost/sealab-claude:dev`, with its task as the one argument (see "The agent image"):

```
bin/sealab realm new agents --bind anthropic=main.anthropic --bind sealab.task \
    --image claude --image base
bin/sealab task run --realm agents claude -- \
  'List what this realm holds, and say what you found.'
```

The root holds the words `claude` and `base` (see `docs/reference/install.md`, "The words of the images").

For Claude Code, standard output holds the final message, which comes from the result event of the harness, and nothing else on success.
Standard error, the task's log, holds one line for each step, and its last line is the start of the final message.
A terminal shows both streams, so it shows the answer twice: `2>/dev/null` leaves the answer alone.
The log keeps the line so that `sealab task list` and the journal show how the agent ended.
The exit status is the harness's when the harness runs: 0 when the agent answered, 1 when it failed.
When the harness reports an error in its result event, the filter writes the error to standard output, so a script reads the text and the status together.
A line of the harness that is not JSON goes to standard error.
When the proxy ends before the harness starts, its own status comes first (see "The proxy"): 1 when the realm lacks the name `anthropic`, 128 and the signal's number after a stop.
`sealab-claude` gives 2 for a wrong number of arguments, for an empty task, or for a `CLAUDE_CODE_MAX_RETRIES` that is no whole number from 0 to 99 with no leading zero.
It gives 2 also for a `SEALAB_INBOX_IDLE` that is no whole number from 0 to 3600 with no leading zero (see "Claude Code").

An agent of Codex starts the same way, in the tag `localhost/sealab-codex:dev`, in a realm that holds the name `openai` (see "The Codex CLI").
An agent of the Antigravity CLI starts the same way, in the tag `localhost/sealab-agy:dev`, in a realm that holds the name `antigravity` (see "The Antigravity CLI").
Codex writes its final message to standard output.
It writes its transcript to standard error: the prompt, each command with its output, its errors and the final message again.
The Runner returns the kept prefix of the final message and the last lines of the transcript that fit in the limit.
The transcript holds the banner, the prompt, each command with its output, the final message and the line `tokens used` with its count.
`sealab task output "$id" 2>/dev/null` discards the transcript.

A parent's value of `ANTHROPIC_BASE_URL` for a task takes the place of the image's, and the proxy does not look at it.
The harness then calls the parent's address.
In a task with no network, that address answers nothing.
In a task with a network, a call to that address goes past the realm's service, with the credential that the task's environment holds.
The inference service puts its own credential in the place of any other, so no credential of the task reaches the provider through it.

A command runs in the base image, with what follows `--` of `task run` as the command, always:

```
bin/sealab task run --detach --realm agents base -- sleep 600
bin/sealab task run --realm agents base -- sh -c 'echo hello'
bin/sealab task run --realm agents base -- hostname
```

## The images

Four Containerfiles build the task images and two lower images.
In this file, the operator runs the host and the maker makes a realm (see `docs/reference/tasks.md`, "Realms and tasks"), and a person is either.
The agent image, the image for the work and the Tinker image each stand on the stage `lower` of the base image, the base image without the binary (see `docs/reference/install.md`, "Install").
Each task image copies `sealab` above its packages and tools.
Only the agent image adds a layer above it, for the skill.

`images/base/Containerfile` builds `localhost/sealab-base:dev` from the static binary and the module `sealab` for Python in `bin` (see `docs/reference/install.md`, "Install").
The build fetches Debian 13 slim by its digest.
The image holds `sealab` at `/usr/local/bin/sealab`, its names `/usr/local/bin/sealab-proxy` and `/usr/local/bin/git-remote-sealab`, `bash`, `sh`, `curl`, `jq`, `python3`, `sleep` and the module `sealab` for Python at `/usr/local/lib/python3.13/dist-packages/sealab.py` (see "The module `sealab` for Python").
The name `git-remote-sealab` is git's helper for a remote `sealab::NAME`, in the image for the work, which holds git (see `docs/reference/git.md`, "The git service").
Its user is `sealab`, uid 1000, with the home `/home/sealab`; the temporary directory is `/tmp`, and the working directory is `/work`, where a task starts when neither its realm nor the task gives another (see `docs/reference/realms.md`, "A realm's working directory").
A task's root file system is read-only, so in a task the home and `/work` are read-only too.
A task can write only below `/tmp`, `/var/tmp` and `/dev/shm`, each a tmpfs, where every byte counts against the memory limit of its realm (see `docs/reference/realms.md`, "Names, labels, limits and depth"), and in each volume of its realm that is not read-only (see `docs/reference/volumes.md`, "Volumes").
A task whose image runs as root also writes in `/run` and `/dev`, which are tmpfs too.
A task holds no capability and gains none, so a setuid file such as `su` or `passwd` gives it nothing.
The image holds no credential and no setting of the host.
Its entry point is `["/usr/local/bin/sealab-proxy", "--"]`, so what follows `--` in `sealab task run IMAGE -- ...` is a command, always.

`images/agent/Containerfile` builds `localhost/sealab-agent:dev` on `ARG BASE=localhost/sealab-base-lower:dev`, with the binary of `ARG SEALAB=localhost/sealab-base:dev` (see "The agent image").
It holds three harnesses, Claude Code, the Codex CLI and the Antigravity CLI `agy`, the programs that start them, and the harness's skill `sealab` at `/home/sealab/.claude/skills/sealab/SKILL.md`, which `sealab skill setup` writes at the build, as the image's user (see "The guide and the skill").
Its entry point is `["/usr/local/bin/sealab-agent"]`, so what follows `--` in `sealab task run IMAGE -- ...` is two arguments, the harness and the task, always.

`images/work/Containerfile` builds `localhost/sealab-work:dev`, the image of a task that works on sealab's code in a realm, on `ARG BASE=localhost/sealab-base-lower:dev`, with the binary of `ARG SEALAB=localhost/sealab-base:dev` and with no harness (see "The image for the work").
Its stage `lower`, the image without the binary, is `localhost/sealab-work-lower:dev`.
The image of an agent that works on sealab is `images/agent` built with `--build-arg BASE=localhost/sealab-work-lower:dev`, named `localhost/sealab-work-agent:dev`, with the tags `localhost/sealab-work-claude:dev`, `localhost/sealab-work-codex:dev` and `localhost/sealab-work-agy:dev` (see `docs/reference/install.md`, "Install").

A try on a host, with a realm that holds `anthropic`:

```
bin/sealab realm new try --bind anthropic=main.anthropic --image claude
bin/sealab task run --realm try claude -- 'List what this realm holds.'
```

## The module `sealab` for Python

`images/base/sealab.py` is one file that imports the standard library alone.
The base image holds it where Debian's `python3` finds it, so `import sealab` works in a task.
`sealab.call(NAME, ENDPOINT, BODY)` sends `POST /NAME/ENDPOINT` with `json.dumps(BODY)` as the body, and gives the decoded answer of a status 200.
`NAME` is a name, or a path such as `/model/anthropic`.
For a service of the system, by its name such as `sealab.task` or by its path such as `/sys/task`, `call` and `stream` use the form that the module finds (see `command-line.md`).
The module finds it at the first such call of a process, for each socket.
`sealab.names()` sends `GET /` and gives the whole object: `about`, `realm`, `services`, `images`, `networks`, `devices` and `volumes`.
Each call opens one connection, reads the whole answer and closes it.
The module takes the socket from a nonempty `SEALAB_SOCKET`, which it reads at each call, and else `/run/sealab/sealab.sock`, which it does not check.
It does not take the host's socket below `XDG_RUNTIME_DIR`, as the command line does.
A failed call raises `sealab.Error`, with the members `code`, `message` and `status`, and `str()` gives `CODE: MESSAGE`.
An answer other than 200 that is an object with a nonempty string `code` and a string `message`, as in "Errors" in `docs/realm-contract.md`, gives its code, its message and the HTTP status.
A code that the six codes of "Errors" do not hold becomes `internal`, with the message `MESSAGE (code "X")`.
An answer in a service's own form, such as an error of the Anthropic service, has the code `internal`, the whole answer as the message and the HTTP status.
A status 200 answer that is not JSON has the code `internal` and the status 200.
A socket that does not take a connection has the code `unavailable`, the status `None` and the message `cannot reach the socket SOCKET: REASON`.
A call that breaks after the connection stands has the code `internal`, the status `None` and the message `the call of PATH broke: REASON`, where PATH is the path of the request, such as `/a/B`.
`sealab.stream(NAME, ENDPOINT, BODY)` is the call for an endpoint whose answer is NDJSON, as `sealab.telemetry.read/Follow` gives.
It is a generator that gives each line as a decoded object, as the line arrives:

```python
for line in sealab.stream("sealab.telemetry.read", "Follow", {"cursor": cursor}):
    ...
```

- The call starts at the first step of the loop, and not at the call of `stream`, so an error before the first line is raised there.
  It sends the same request as `call`, with the same trace context, and the answer must have status 200 and the content type `application/x-ndjson`.
- A line is given as soon as it is whole, and the module reads at most 64 KiB from the socket in one step, so it holds at most 64 KiB of the answer beyond the line that it gives.
  A line has at most 2 MiB, without its newline.
- An empty object is a line like any other, and the module knows no `error` line: what a line means is the service's.
- A `sealab.Error` ends the loop for each of these: an answer other than 200, with the code and the status of `call`; another content type; a line that is not one JSON object; a line above 2 MiB; and an answer that is cut, in a line or between two lines.
  The code of the last four is `internal`, and the status is 200.
  So a loop that ends with no exception has seen the whole answer.
- The connection closes when the generator ends, when `close()` closes it, and when the caller leaves the loop by an exception or by `break`: the generator is then dropped, and CPython closes it at once.
- The module makes no retry and sets no timeout: a program that wants to go on after an error calls again with the cursor of its last line.

The module has no function for each endpoint, no retry, no timeout and no bound on an answer of `call`.
It does not quote NAME or ENDPOINT, and `json.dumps` raises its own error for a body that it cannot write, and sends `NaN` and `Infinity` as they are, though they are not JSON.

A call sends the trace context of the enclosing span as `traceparent`, and else the `TRACEPARENT` of the environment, which the module drops when it is no trace context of version 00 in lower case (see `docs/reference/realms.md`, "A realm's environment").
`with sealab.span(NAME) as s:` is a span of the program's own work, as `docs/notes/spans-of-long-work.md`, "The recommendation", says a program that loops states one.
- The outermost span is a child of the span of `TRACEPARENT`, but for the span of a call that `serve` answers ("Serving a name"): it has that trace id, that span as its parent, and no link.
  So a program's work is in its task's trace.
  With no valid `TRACEPARENT` the outermost span is the root of a trace of its own.
- The module sends the export of a span with the span's own trace context as `traceparent`, so the telemetry service finds the span in its trace and moves none (`telemetry.md`, "The intake").
- A span inside a span is a child of it, in the same trace, with no link.
- The outermost span has the flags of the environment's trace context, and `01` with none.
- `s.traceparent` is the span's trace context.
  A program that the span starts has the environment's `TRACEPARENT`, and is in the span's trace only when the caller passes `s.traceparent` as `TRACEPARENT` in that program's environment.
- NAME is a `str`, and `span` raises `TypeError` for another type.
  The span keeps at most 256 bytes of it as UTF-8, cut at a whole character, and a lone surrogate, which UTF-8 cannot hold, becomes U+FFFD.
  The telemetry service keeps the name with the export, so a name holds no secret.
- The module holds the span in a context variable.
  In the base image, whose Python is 3.13, a thread that `threading` starts does not carry the span.
  On Python 3.14 it carries the span when `sys.flags.thread_inherit_context` is set.
  `asyncio.to_thread` and a task of asyncio that the span makes carry it, until the span ends; after its end no call carries it.
  A span holds the nearest span outside it that is still open, so spans that overlap without end hold no chain of ended spans: the spans that a span holds are at most the spans that are open.
  A span that is entered while another is open in the same context is below it, in its trace, so spans that overlap in one context, as two generators with a span around a `yield`, are all in one trace, each below the one before.
- A span object is entered once, and a second entry raises `RuntimeError`.
  Spans that end out of their order, or in another thread, as a generator that another thread closes, leave the calls in the nearest span that is still open, or in none.
- `s.set(KEY, VALUE)` states an attribute of the span, and a second `set` of a key replaces the value.
  KEY is a `str` that is not empty, and VALUE is a `str`, a `bool`, an `int` or a `float`: a wrong type raises `TypeError`, and `set` before the entry or after the end raises `RuntimeError`.
  A key keeps 256 bytes and a value 4 KiB, cut at a whole character, and a span takes 64 keys and drops those above.
  An `int` outside 64 bits and a `float` that is not finite go out as text.
  `error.type` of an exception wins over a `set` of that key, and the module sends the other keys as they are, with `sealab.` too.
  A value is for the operator to read, so a program puts no secret there.
- A span around a `yield` of a generator holds the generator's caller too: the caller's calls between two `yield`s carry the span.
- At its end the module sends a span to `127.0.0.1:4318` as OTLP over HTTP in JSON: the kind `INTERNAL`, the time of the start, the end from a monotonic clock, and the resource's `service.name` from `OTEL_SERVICE_NAME`, else `unknown_service:` and the name of the interpreter.
  In a task the proxy serves that address (see "The proxy"); on a host the span goes to whatever listens there.
  The module reads no `OTEL_EXPORTER_OTLP_ENDPOINT`.
- A span that ends with an `Exception` has the status of an error and `error.type` with the class of the exception, with its module when its `__module__` is text that is not empty, `builtins` or `__main__`, cut to 256 bytes as a name is, and not its message; the exception goes on.
  `GeneratorExit` and the cancel of a task of asyncio end the span with no error.
  `SystemExit` and `KeyboardInterrupt` end the process, and the span that they end sends nothing, so that its end waits for no receiver.
  Under `asyncio.run` an interrupt reaches a span in a task as the cancel of the task, so that span sends itself, and waits up to 10 seconds for a receiver that does not answer.
- The whole send, from the connect to the status line of the answer, has one deadline of 10 seconds, and the module reads at most 1024 bytes of the answer.
  The send blocks the thread, and in asyncio the loop, for that time.
  No error of the span's end reaches the caller, whatever the send meets: a span that cannot go is lost, a realm with no telemetry service gets no span, and the span's calls still share its trace.
A task that runs for days keeps one trace for its life: its spans are in the trace of `TRACEPARENT`, below the span of the task.
A daemon whose work comes in tasks, each with its own `TRACEPARENT`, has a trace for each task, and each task of a daemon starts a trace of its own.
The module sends no span of its own for a call, and no span outside a `span`, but for the span of each call that `serve` answers.

### Serving a name

`sealab.serve(NAME, DESCRIPTION, ENDPOINTS)` serves the name NAME from a task that `sealab task run --serve NAME` starts, or a daemon that `sealab daemon new --serve NAME` makes (`docs/realm-contract.md`, "A task that serves", "A daemon" and "A call into a served name").
It blocks until the process ends, and returns nothing.

```python
import sealab

def cluster(body):            # body: the JSON object of the call, as a dict
    return {"cluster": "..."}  # a dict, answered as JSON with status 200

sealab.serve("graph", "Answers questions about the follow graph.", {
    "Cluster": sealab.Endpoint(cluster, "Gives the cluster of a DID."),
})
```

- `sealab.Endpoint(fn, description, input_schema=None, output_schema=None, examples=None)` is one endpoint.
  It has both schemas or neither, and `ValueError` refuses one schema alone.
  `examples` is a list of objects with `input` and `output`, and is `[]` on an endpoint with schemas when it is not given.
  `input_schema` is a `dict` with `"type": "object"`, `output_schema` is a `dict`, and an endpoint with no schemas has no examples: `ValueError` refuses each other case.
- `serve` binds `directory/NAME.sock` with mode 0666.
  `directory` is a keyword and is `/run/sealab/serve` by default.
  The socket has its mode from its first sight at its name: the module binds under another name, sets the mode, listens, and renames.
- `serve` raises `ValueError` before it binds for a name that is not a service name, a name of more than 84 bytes, a name that starts with `sealab` in any case, an endpoint name that is not one part, and a `protocol` that is not a reference ("Requests" in the contract).
- `GET /NAME` answers the description: `service`, `description` and `endpoints`, each with `name`, `description`, and `inputSchema`, `outputSchema` and `examples` on an endpoint with schemas.
  It has `protocol` only when `serve` has the keyword `protocol`.
- `POST /NAME/ENDPOINT` calls the function with the body as a `dict`.
  An empty body is `{}`.
  The function gives a `dict`, which the module sends as JSON with status 200.
- The module checks that the body is a JSON object of at most 1 MiB, and checks no schema.
  A body that is no object, or is above 1 MiB, gets `invalid_argument`.
- A path below the name goes to the endpoint of its first part, and `sealab.rest()` gives the function what follows that part: `a/b` for `/NAME/ENDPOINT/a/b`, `""` for `/NAME/ENDPOINT`, and `None` outside a call and in a thread that the function starts.
  A query is no part of it.
- An endpoint that the service lacks, a path with an empty part, `.` or `..` after the endpoint, and any other path get `not_found`.
  A method other than `POST` on an endpoint, other than `GET` on the name, and `POST` on the name get `invalid_argument`.
  This holds for any method, but only on the name and on an endpoint that the service has.
- A function that raises `sealab.Error(code, message)` answers that code and message with the status of "Errors", except that `unknown` answers `internal`, because the contract gives `unknown` only to an endpoint that states it.
  Any other exception, and an answer that is not a `dict`, gets `internal` with the message `the endpoint failed`.
  The traceback goes to standard error, and not to the caller.
- Each call runs in its own thread, so calls run at once.
  A connection that waits 30 seconds for a read is closed, so a sender that stalls holds a thread for no longer.
  The socket listens with a backlog of 256, the most open calls that the Linker allows into one name.
  A call runs in a `span` named for the endpoint, a child of the trace context in the header `traceparent` of the call, else of `TRACEPARENT`.
- `sealab.caller()` in the function gives the realm path of the caller as a string, the value of `Sealab-Realm` ("A call into a served name" in the contract).
  It gives `None` outside a call and in a thread that the function starts.
- The module refuses with `invalid_argument` a request with no header `Sealab-Realm`, with more than one, or with a value that is no realm path, as "What a service does" in the contract asks.

## The agent image

`images/agent/Containerfile` builds one image for three harnesses: Claude Code, the Codex CLI and the Antigravity CLI `agy`.
The image is `localhost/sealab-agent:dev` on the base image, and `localhost/sealab-work-agent:dev` on the base for the work (see "The image for the work").
Each harness is in a stage that fetches it and in a `COPY` of its own, so a new release of one harness makes one layer anew.
The programs of the directory come after the harnesses: `sealab-agent`, `sealab-claude`, `sealab-claude-inbox`, `sealab-codex`, `sealab-agy` and `sealab-agy-login`.
The binary `sealab` comes above them, and the skill above that, as the base image's Containerfile says.
The `ENV` lines of the image hold the settings of the three harnesses, and each harness's section lists its own.

The entry point is `sealab-agent`.
It takes exactly two arguments, the harness and the task: `sealab task run agent -- agy 'TASK'`.
For any other count it prints `usage: sealab-agent HARNESS TASK` and ends with 2.
For a harness that is none of `claude`, `codex` and `agy`, it prints one line and ends with 2.
Otherwise it replaces itself with `sealab-proxy --require KIND -- sealab-HARNESS TASK`, and for `claude` alone it gives the proxy `--inbox` before the `--` (see "The inbox"):

| Harness | Program | Kind of the proxy | Service of the realm |
|---|---|---|---|
| `claude` | `sealab-claude` | `anthropic` | `anthropic` |
| `codex` | `sealab-codex` | `openai` | `openai` |
| `agy` | `sealab-agy` | `antigravity` | `antigravity` |

So a realm needs the service of the harness that runs, and no other.
The table is one `case` in `sealab-agent`: it has no option and no default harness.

The last three targets of the Containerfile are tags: `claude`, `codex` and `agy`.
Each stands on the image and sets the entry point alone, `["/usr/local/bin/sealab-agent", "HARNESS"]`, and adds no file.
They make `localhost/sealab-claude:dev`, `localhost/sealab-codex:dev` and `localhost/sealab-agy:dev`, and on the base for the work `localhost/sealab-work-claude:dev`, `localhost/sealab-work-codex:dev` and `localhost/sealab-work-agy:dev`.
A task of a tag takes one argument, the task: `sealab task run claude -- 'TASK'`.
A wrong count ends with 2 and the usage line of `sealab-agent`.
The last stage of the file is the image again, so a build with no `--target` makes `agent`.

`docs/reference/install.md`, "Install", gives the build commands.
The sha256 of the Codex package is a build argument with no default.
The release of `agy` is 1.6.1, by the sha512 of each archive in the Containerfile.
The same image serves the renewal of the login of `agy` (see `docs/reference/inference.md`, "The Antigravity service").
The image holds no certificate authority, because a task has no network by default and the base installs no bundle.
A container that speaks to a server by TLS itself, as the login does, mounts the host's bundle read-only.
A task with a network gets no such mount, so a program of it that checks a certificate needs a bundle in a volume, or an image that holds one.

`TestTheLauncherRunsTheProxyWithTheKindOfTheHarness`, `TestTheLauncherRefusesAHarnessThatItDoesNotKnow` and `TestTheLauncherTakesExactlyTwoArguments` run `sealab-agent` with a stand-in `sealab-proxy`.
`TestTheTagsStandOnTheImageAndChangeTheEntryPointAlone`, `TestEachHarnessIsInAStageAndALayerOfItsOwn`, `TestTheImagePinsTheReleaseOfAgyAndGivesCodexNoSum` and `TestTheImageSetsTheHarnessesByNameAndValue` read the Containerfile.
`TestTheBinaryIsAboveThePackagesAndToolsOfEachTaskImage` holds the binary's place.
A host built the image and its three tags for amd64, and the four have the same layers.
Claude Code ran a task in a realm with a real model, by the tag `claude` and by `agent -- claude`.
On a host, a task of each harness ran a whole turn with two tool calls against its provider in this image, and ended with status 0.
`agy` ran offline, and then as a task against the real provider (see "The Antigravity CLI").
Nobody has built the image for arm64.

## The fronts

The binary `sealab` has the names `claude`, `codex` and `agy`, under which it is the front of that harness, and the name `sealab-claude-inbox`, under which it is the command of a hook.
No image links the four names yet: the images start the harnesses by the scripts.
A front starts the vendor's program `/usr/local/libexec/sealab/NAME`, and ends with 126 when that program cannot start.
`NAME TASK`, where TASK does not start with `-`, and `NAME -- TASK` give it a task.
With any other arguments the front replaces itself with the vendor's program, and adds nothing.

With a task, a front does what the script of its harness does, as the harness's section says.
Its own errors and the lines about its inbox start with its name, and the lines of the log for the steps of the harness do not.
It reads the events of the harness itself, with no FIFO and no `jq`.
Before it starts the harness, it connects to the local address of the harness's kind, and ends with 1 when nothing answers.
The command of a hook calls `Take` itself, with no `curl` and no `jq`.

The front of `claude` serves the inbox of its task when no proxy does, as the proxy does with `--inbox` (see "The inbox").
A proxy does when the local address `/tmp/sealab-proxy/inbox.sock` is a socket already.
The front ends its inbox after the harness, and gives the harness the two hooks when the task has an inbox either way.
The fronts of `codex` and `agy` serve no inbox.

The tests of `internal/front` run each front with a stand-in harness, and hold the command of a hook to the output of the script.

### The inbox

The inbox of a task is where a caller sends text to the task.
The front of `claude` serves it, and the command of the front's two hooks reads it (see "Claude Code").
The inbox is no kind of provider, and the proxy knows nothing of it.

The front serves the inbox when the task has the directory `/run/sealab/serve`, `ServeDir` in `service`, and the local address is not there yet.
When the directory is not there, there is no inbox, the front says nothing of it, and the harness runs.
The name is the value of `SEALAB_INBOX`, or `inbox` when the variable is not set or is empty.
A value that is no name that a daemon may serve ends the front with status 1 before the harness starts, with one line that names the variable, also when the directory is not there.
Such a name is a service name of at most 84 bytes that does not start with `sealab` in any case.
The front serves two sockets, and both are ready before the harness starts:

- The served name, `/run/sealab/serve/NAME.sock`, with the mode 0666, as `ServeNamed` serves a name.
- The local address, `/tmp/sealab-proxy/inbox.sock`, which the processes of the task reach.

The front replaces a socket that is at the path of the served name, also one that another program serves.
A socket at the local address says that the task has an inbox already, as when the harness of an agent starts another: the front then serves none and replaces no socket.
When the front cannot make one of the two sockets, as when a file that is no socket is at its path, it ends with status 1 before the harness starts, with one line.

The served name states the protocol `sealab.olix0r.net/inbox/v1`, and checks each request as each service does, the header `Sealab-Realm` included.
It has one endpoint, `Send`, which takes `{"text": "..."}` and answers `{}` when the message is in the queue.
It does not wait for a reader.
The text is a string that is not empty, of at most 65,536 bytes, and any other body gets `invalid_argument`.
The queue is in memory and holds at most 64 messages, and a `Send` into a full queue gets `unavailable`.
Each message holds the text, the caller's path, and the time of its arrival in UTC.

The local address has one call, `POST /Take`, with `{}` or `{"wait": SECONDS}`, where SECONDS is a whole number from 0 to 3600.
It answers `{"messages": [{"from": "/a/b", "text": "...", "at": "2026-01-02T03:04:05Z"}]}`, in the order of arrival, and removes those messages from the queue.
With no message and a wait, it answers when a message comes or when the wait ends, then with an empty list.
Each message goes to one `Take`, and a `Take` whose caller goes away during the wait takes no message.
An answer that cannot be written loses its messages, and the front says how many in one line on standard error.
Any other request gets an error in sealab's own form, `{"code", "message"}`.

A text is content of a task: the inbox writes no text of a message on standard error, in a log or in a span.
The front ends the inbox after the harness, and no open `Take` or `Send` holds it.
When messages wait then, it says in one line on standard error how many were not read.
The front takes the signals TERM, INT, HUP and QUIT before it makes the sockets, and stops after it removed them, so a signal at any time leaves no socket.
`TestASignalAtAnyTimeRemovesTheSocketsOfTheInboxOfTheClaudeFront` holds this, and the tests of `internal/inbox` hold the queue and its two addresses.

## Claude Code

The program `sealab-claude` takes exactly one argument, and prints one line of usage for any other count.
It cannot replace itself with the harness.
The proxy is PID 1 and returns when its child ends, and the container then ends with every process in it.
A filter that the program left behind would end with the program, and the end of the filter could cut the final message.
So the program stays the proxy's child.
It makes a directory with `mktemp -d` and a FIFO in it with `mkfifo`, and exits with status 1 if either fails.
It starts `claude -p` in the background, with standard input from `/dev/null`, standard output to the FIFO, the system prompt below, and these flags:

- The model: `--model`, the value of `ANTHROPIC_MODEL`, or `claude-sonnet-5-6` when that is not set or is empty.
- The permissions off, with `--dangerously-skip-permissions`, because the bound is the realm.
  The harness refuses this flag as root, and the image's user is not root.
- No question to a person and no web: `--disallowedTools AskUserQuestion,ScheduleWakeup,WebFetch,WebSearch`.
  No MCP server: `--strict-mcp-config`.
  One JSON event for each step: `--output-format stream-json --verbose`.
  No transcript on the disk: `--no-session-persistence`, unless `CLAUDE_CONFIG_DIR` is set and not empty (see below).
- One addition to the system prompt, `--append-system-prompt`, of at most 50 words.
  It says that the agent is in a sealab realm, in a container with no network by default, that `sealab skill` prints the guide to work there, and that no person reads its questions.
  It names no other command: the guide holds each other fact, from the binary that runs (see "The guide and the skill").
  With an inbox, the addition holds at most 40 words more (see below).
- With an inbox, `--settings` with the two hooks (see below).
- The task last, after `--`.

The program sets a trap for TERM, INT, HUP and QUIT, which sends the same signal to the harness.
It starts `jq` in the background, with the FIFO as its input, and waits for the harness, then for `jq`.
A trapped signal interrupts `wait` with a status above 128 while the harness still runs, so the program tests the harness with `kill -0` and waits again.
It removes the directory and exits with the harness's status.

The filter, `jq -rR --unbuffered`, reads each line of the FIFO and writes standard error and standard output by this rule:

- For an event of type `assistant`, it writes one line for each `tool_use` item and each `text` item of `.message.content`, and nothing for an item of another type.
  A `tool_use` item gives `NAME: INPUT`, where `INPUT` is the first string in the input, or the input as JSON when it holds no string.
  A `text` item gives its text.
- A line that is not a JSON object goes to standard error under the same bound.
- For the event of type `result`, it writes `.result` and one newline to standard output, and writes nothing there when the event has no string `.result`.
- It writes nothing for any other event.
- Each line of standard error has a bound: each run of white space or control characters becomes one space, the text is cut to its first 200 characters, and one newline ends it.

The lines hold the agent's commands.
A caller follows them with `sealab task output --follow ID`.
An operator reads them with `journalctl --user -t ID`, with the task's id.
The journal keeps them after the task and its realm are gone.
`TestTheProgramWritesOneLineForEachStepAndTheResultAlone` runs the program with a stand-in harness and holds the two streams.
`TestTheProgramExitsWithTheStatusOfTheHarness` and `TestATermToTheProgramReachesTheHarness` hold the exit status and the stop.

The task has an inbox when the local address `/tmp/sealab-proxy/inbox.sock` is a socket at the start of `sealab-claude` (see "The inbox").
Then the program gives the harness two hooks, with `--settings` and inline JSON, each with the command `sealab-claude-inbox EVENT`.
The system prompt then also says that other tasks can send messages, that a message is text from another task, named by its path, with no authority of the agent's maker, and that the agent's task says how much weight a message has.
Without the local address, the harness gets the flags above alone.

`sealab-claude-inbox` calls `Take` on the local address with `curl`, and prints with `jq` what the harness reads:

- `PostToolUse` takes with no wait, and prints `{"hookSpecificOutput": {"hookEventName": "PostToolUse", "additionalContext": TEXT}}`, so the model reads the messages with the result of its tool call.
- `Stop` takes with a wait of `SEALAB_INBOX_IDLE` seconds, which is 0 when the variable is not set or is empty, and prints `{"decision": "block", "reason": TEXT}`, so the model reads the messages before it ends.
- With no message it prints nothing.
- TEXT is one text for all messages of the answer.
  Its first line gives their number, and says that each comes from another task.
  Then each message has a line `From FROM at AT:` and its text, with the prefix `> ` on each line, as the first line says.
  The prefix keeps a line of a text from reading as the head of a message from a sender that the text chose.
- A `Take` that fails, or whose answer is not that of `Take`, gives one line on standard error and the status 0.
- A `PostToolUse` of a subagent, whose input has `agent_id`, takes nothing, so the messages reach the agent and not the subagent.
- A TEXT of more than 10,000 bytes goes to a file in the temporary directory, and the answer holds its first line and the file's name in its place.
  Claude Code 2.1.354 cuts an `additionalContext` above 10,000 characters when it cannot write below its config directory, as in a task.
  It removes the middle of a `reason` above 50,000 characters.

The variable `SEALAB_INBOX_IDLE` is the time that an agent waits for a message at each stop before it ends.
A maker sets it with `--env`.
It is a whole number from 0 to 3600 with no leading zero, and the program refuses any other value.
The settings give the hook of `Stop` a `timeout` of 60 seconds more than the wait.
The `timeout` of a hook is in seconds: Claude Code 2.1.354 cancelled a hook of 5 seconds under a `timeout` of 2, and waited for a hook of 660 seconds under a `timeout` of 3660.
The settings also set `CLAUDE_CODE_STOP_HOOK_BLOCK_CAP` to 1000000000.
Claude Code 2.1.354 honors 8 blocks of a `Stop` hook in a row, with tool calls between them or without, and then ends the turn and drops the reason.
So an agent with an inbox ends when a `Stop` takes no message, and senders that go on can hold it.
A test gives both programs a local address of its own with `SEALAB_INBOX_SOCKET`.
`TestTheClaudeProgramGivesTheHooksOfTheInbox`, `TestTheClaudeProgramGivesNoHookForAFileThatIsNoSocket` and `TestTheClaudeProgramRefusesAnIdleTimeThatIsNoWholeNumber` check the flags and the variable.
`TestAHookPrintsTheMessagesAsItsEventTakesThem`, `TestAHookWithNoMessagePrintsNothing`, `TestAHookWhoseTakeFailsSaysOneLineAndExitsWithZero`, `TestAHookOfASubagentTakesNothing`, `TestNoLineOfATextReadsAsTheHeadOfAMessage`, `TestAHookPrintsTextsOfManyLinesInsideItsTimeout` and `TestATextThatTheHarnessCutsGoesToAFile` run `sealab-claude-inbox` with a socket of the test.
`TestTheDefaultLocalAddressIsThatOfTheProxy` holds the default address of both programs to that of the proxy, and `TestTheTakeOfAHookHasALimitLongerThanItsWait` holds the time limit of `curl`.
`TestTheNixImageHoldsEachProgramOfClaudeCode` holds that the image `claude` of Nix has these programs and `sealab-agent`.

The `ENV` lines of the image give the harness its variables:

- The address: `ANTHROPIC_BASE_URL=http://localhost` and `ANTHROPIC_UNIX_SOCKET=/tmp/sealab-proxy/anthropic.sock`, which is the address of the kind `anthropic` (see "The proxy").
  The harness speaks to a unix socket by itself, so the proxy needs no port on the loopback.
- The credential: `ANTHROPIC_API_KEY=sealab-placeholder-not-a-key`, which is not a key.
  The inference service removes it and sets its own.
- Every other request off: `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1`, and nine other variables in the `ENV` of `images/agent/Containerfile`, among them `DISABLE_TELEMETRY`, `DISABLE_ERROR_REPORTING` and `DISABLE_AUTOUPDATER`.
- The retries: `CLAUDE_CODE_MAX_RETRIES=4`.
  Against the stand-in, a task whose every call failed at once ended in about 9 seconds.
  Against the provider, its latency, a `retry-after` and the call without a stream that follows a failed stream add to that.
  A `not_found` of the Linker is not retried, and that task ended in less than a second.

A maker changes `ANTHROPIC_MODEL` or `CLAUDE_CODE_MAX_RETRIES` with `--env` of `sealab task run` or of `sealab realm new`.
The program refuses a `CLAUDE_CODE_MAX_RETRIES` that is no whole number from 0 to 99 with no leading zero, and an empty task, each with one line and the status 2, and the harness does not start.
Against the stand-in, the harness's writes below its home fail with no message, and the harness still answers.
A tool's write there fails with `Read-only file system`, and the model reads that line.
The proxy sets no variable and removes none.
The harness refuses a Bash command that starts with a long `sleep`, such as `sleep 25; echo done`, and the model gets a tool error.
`TestTheProgramStartsTheHarnessWithTheFlagsOfAHeadlessRun` runs the program with a stand-in `claude` and no image.

A maker keeps each Claude Code session record in a volume by setting `--env CLAUDE_CONFIG_DIR=DIR` on `sealab realm new` or `sealab task run`, where `DIR` is a directory the agent can write in that volume.
When the variable is set and not empty, the program makes the directory with `mkdir -p`, and gives the harness every flag but `--no-session-persistence`.
If `mkdir` fails, that command writes its diagnostic to standard error and the program exits with status 1.
With a nonempty `CLAUDE_CONFIG_DIR`, Claude Code looks for the user skill `sealab` at `$CLAUDE_CONFIG_DIR/skills/sealab/SKILL.md`.
The program writes nothing in the config directory.
The maker runs `sealab skill setup` as a task in the realm with `CLAUDE_CONFIG_DIR` set to the same `DIR` as the agent's task (see "The guide and the skill").
If the maker sets the variable on the agent task alone, the setup task needs its own `--env CLAUDE_CONFIG_DIR=DIR`.
For a session in `/work`, Claude Code 2.1.330 writes `projects/-work/<session id>.jsonl` below its config directory.
A record holds the prompt, the whole system prompt and each tool result, including any file content the tool returns.
The inference service supplies its credential on the host, so the harness does not receive it.
Two Claude tasks with one config directory share `.claude.json` and the auto-memory directory, `projects/-work/memory/`.
Each task of the realm has the same volume and can read the records there that its user has permission to read.
`TestAConfigDirectoryOfTheCallerKeepsTheSessionAndStaysEmpty`, `TestAConfigDirectoryWithSkillsKeepsThem`, `TestAnEmptyConfigDirectoryChangesNothing` and `TestAConfigDirectoryThatCannotBeMadeEndsTheTask` check the arguments, the config directory, that the directory has no entry the program wrote, that a `skills` entry stays, and the refusal when the directory cannot be made.
`TestTheProgramLeavesAVariableNamedPersistenceAsTheCallerSetIt`, `TestAConfigDirectoryThatStartsWithADashIsMadeAndStaysEmpty` and `TestAConfigDirectoryThatTakesNoEntryStartsTheHarness` check that a variable of the caller passes, that a directory named with a leading dash is made and stays empty, and that a directory that takes no new entry still starts the harness with status 0.

## The Codex CLI

The program `sealab-codex` takes exactly one argument, and prints one line of usage and ends with 2 for any other count.
It refuses a task that is empty, and a task that is one dash, with one line and the status 2: `codex exec -- -` reads the prompt from standard input, which is `/dev/null`.
Unless `CODEX_HOME` is set and not empty (see below), it makes a new directory of mode 0700 below `/var/tmp` as `CODEX_HOME`.
It replaces itself with `codex exec`, with standard input from `/dev/null`, the system prompt below, and these flags:

- The model: `-m`, the value of `CODEX_MODEL`, or `gpt-6.2-astra` when that is not set or is empty.
- The reasoning effort: `-c model_reasoning_effort="WORD"`, where `WORD` is the value of `CODEX_REASONING_EFFORT`, when that is set and not empty.
  Otherwise the program gives no such setting, and the model's own default holds.
  The program refuses a value that is not empty and is no word of 1 to 16 small letters, with one line and the status 2, and the harness does not start.
  Which words serve is the provider's matter: Codex 0.172.0 passes any word on to the model's address, and prints no line for one that it does not know.
  With the real provider, `low` served in a task of the tag codex, and `high` in a Codex CLI on a host.
  In a run with a stand-in for the realm, it sent `low`, `medium`, `high`, `none`, `minimal`, `xhigh` and a word that is none, each as given; nobody has seen the provider's answer to each.
  With no `CODEX_REASONING_EFFORT`, Codex 0.172.0 sent `low` for the default model, and its banner says "reasoning effort: none".
  The image has no `ENV` line for it.
- The access program: `-c model_providers.sealab.capabilities.cyber_access_programs=true` and `--cyber-access-program WORD`, where `WORD` is the value of `CODEX_CYBER_ACCESS_PROGRAM`, when that is set and not empty.
  Codex 0.172.0 needs both: without the setting it drops the program and prints no line.
  When `CODEX_CYBER_ACCESS_PROGRAM` is unset or empty, `sealab-codex` passes neither the setting nor the option.
  The program refuses a value that is not empty and holds a character other than a small letter, a digit or `_`, with one line and the status 2, and the harness does not start.
  Which words serve is the harness's matter: today they are `standard`, `daybreak_blue` and `daybreak_red`.
  The variable asks for the program.
  It restricts no task, because any task that holds `openai` can send the same member in its body.
  The image has no `ENV` line for it.
- No sandbox and no approval of Codex's own, with `--dangerously-bypass-approvals-and-sandbox`, because the bound is the realm.
  No session on the disk: `--ephemeral`, unless `CODEX_HOME` is set and not empty.
  No check for a git repository: `--skip-git-repo-check`.
  No configuration of a user: `--ignore-user-config`.
- The settings, each as `-c KEY=VALUE` with the value in TOML.
  Four turn off every request but the model call: `check_for_update_on_startup=false`, `analytics.enabled=false`, `features.plugins=false` and `web_search="disabled"`.
  One takes out the block that Codex adds to the developer message when its own sandbox is off, which says that the network is on: `include_permissions_instructions=false`.
  The prompt says that the container has no network by default.
  In a run with the real Codex CLI and a stand-in for the realm, the developer message held no such block with this setting.
  Five give the provider: `model_provider="sealab"`, and below `model_providers.sealab` the keys `name="sealab"`, `base_url="http://127.0.0.1:11811/v1"`, `wire_api="responses"` and `env_key="SEALAB_KEY"`.
  The address is that of the kind `openai` (see "The proxy").
- The retries: `request_max_retries=0` and `stream_max_retries=N`, where `N` is the value of `CODEX_MAX_RETRIES`.
- One addition to the system prompt, `developer_instructions`.
  It is the prompt of `sealab-claude` without an inbox, word for word.
  The program builds the TOML value in the shell, with a quote on each side of the prompt: the prompt holds backticks, and no quote and no backslash.
  A change of the prompt that would break the TOML fails `TestThePromptIsATomlBasicStringAsItStands`.
- The task last, after `--`.

The `ENV` lines of the image hold what is fixed:

- The credential: `SEALAB_KEY=sealab-placeholder-not-a-key`, which is not a key.
  The inference service removes every credential of a call and sets its own.
- The retries: `CODEX_MAX_RETRIES=4`.
  The program refuses a value that is no whole number from 0 to 99 with no leading zero, and a variable that is not set, with one line and the status 2, and the harness does not start.
  Codex refuses the setting `04`, and a number of any length is no bound.

A maker changes `CODEX_MODEL`, `CODEX_REASONING_EFFORT`, `CODEX_CYBER_ACCESS_PROGRAM` or `CODEX_MAX_RETRIES` with `--env` of `sealab task run` or of `sealab realm new`.
`sealab-codex` sets `CODEX_HOME`, except when the caller set it and not empty, and passes every other variable of its environment on to Codex, as `sealab-claude` does.
`sealab-codex` reads those four variables and gives the model, the effort, the access program and the retries to Codex as `-m`, `-c` and `--cyber-access-program` arguments.
Without a `CODEX_HOME` of the caller, the home is the program's own.
Two variables of the parent act on the home.
With the program's own home, setting `TMPDIR=/var/tmp` puts the home below the temporary directory, where Codex refuses to make its helper programs.
`CODEX_SQLITE_HOME` moves the state database of Codex out of the home, to a directory that the program does not make.
The image sets `TMPDIR` to `/tmp` and leaves `CODEX_SQLITE_HOME` unset.
In a run of each with the real Codex CLI and a stand-in for the realm, the tool call still passed and Codex ended with 0; with `TMPDIR=/var/tmp` it printed a warning that it does not make its helper programs below the temporary directory.
The home stays when the harness ends, because the program replaced itself with the harness.
The program's own home goes with the task's container.
A caller's home in a writable volume stays there after the task ends.

A maker keeps each Codex session record in a volume by setting `--env CODEX_HOME=DIR` on `sealab realm new` or `sealab task run`, where `DIR` is a directory the agent can write in that volume.
When the variable is set and not empty, the program keeps its value, makes the directory with `mkdir -p`, and gives the harness every flag and setting but `--ephemeral`.
If `mkdir` fails, it writes its diagnostic to standard error and the program exits with status 1.
The record of a session is `sessions/YYYY/MM/DD/rollout-<time>-<session id>.jsonl` below the directory, for Codex 0.172.0.
A record holds the prompt, the whole system prompt, and each tool result.
The inference service supplies its credential on the host, so the harness does not receive it.
While the task runs, a file under `shell_snapshots` holds its exported environment, including its task variables and the image's `SEALAB_KEY` placeholder.
A normal end removes the snapshot, and a stop can leave it in the volume.
By default, tasks that use the same `CODEX_HOME` share its databases.
A task can set `CODEX_SQLITE_HOME` to put its state database elsewhere.
Each task of the realm has the same volume and can read the records there that its user has permission to read.
`TestAHomeOfTheCallerIsKeptAndMadeAndTheSessionStays`, `TestAHomeThatHoldsARecordIsReusedAndItsRecordStays`, `TestAnEmptyHomeIsTheHomeOfToday` and `TestAHomeThatCannotBeMadeEndsTheTask` check the arguments, the home passed to the harness and the refusal when the directory cannot be made.
`TestTheProgramLeavesAVariableNamedEphemeralAsTheCallerSetIt` checks that the caller's variables `ephemeral`, `task` and `private` pass.
`TestTheProgramStartsTheHarnessWithTheFlagsAndTheSettingsOfAHeadlessRun` runs the program with a stand-in `codex` and no image.
`TestTheBuiltTagRunsCodexWithItsHostProgram` checks the entry point of the built tag codex and its programs `sealab-proxy`, `sealab-agent` and `sealab-codex`, runs `codex --version` and `agy --version` in it, and skips when the image is not there.

What an operator must know:

- The default model needs two programs: `codex` and `codex-code-mode-host`, which `codex` finds beside itself.
  So the image holds the release package of the Codex CLI at `/opt/codex`, without `codex-resources/voice`, and `/usr/local/bin/codex` is a link into it.
  The package without `codex-resources/voice` is about 450 MB.
- The provider has the id `sealab` and never `openai`.
  The built-in provider `openai` first tries a WebSocket, with seven failed `GET` requests, and then falls back to `POST`.
  A custom provider sends `POST` alone.
  The kind `openai` serves `POST /v1/responses` alone, and answers a `GET` with a 404.
- Codex retries at two layers, and the two multiply.
  So `request_max_retries` is 0 and `stream_max_retries`, `N`, is the one bound.
  The real Codex CLI 0.172.0 with these two settings made this many calls for a failure that stays:

  | A failure that stays | Calls with N=1 | Calls with N=2 |
  |---|---|---|
  | A 429 with no `Retry-After` | 1 | 1 |
  | A 429 with `Retry-After: 1` | 2 | 3 |
  | A 503 of sealab's own | 2 | 3 |
  | A stream that ends before `response.completed` | 2 | 3 |

  With `N=4`, a 503 that stays cost 5 calls in 3 seconds.
  `N` bounds the new calls after one failed call.
  It bounds neither the calls of a task, because each turn with a tool is a call, nor its time.
- Codex writes its final message to standard output, and its prompt, each command with its output, its errors and the final message again to standard error.
  The Runner returns the kept prefix of the final message and the last lines of the transcript that fit in the limit.
  On success, `task output` gives the kept start of the final message on standard output and the end of the transcript on standard error, as lines from the journal.
  A long task can pass the limit of the Runner (see `docs/reference/tasks.md`, "A task's end"), and the start of the transcript, on standard error, is then missing from `task output`, and not from the journal.
  The exit status is 0 when Codex answered, and 1 when the call to the model failed after its retries.
- Nobody has seen the provider take this model's form of a request with an API key.
  The earlier runs of Codex 0.172.0 were against a stand-in on the loopback of a host, not against the provider.
- The service of the protocol `openai.com/responses/v1` is `sealab-svc-openai` (see `docs/reference/inference.md`, "The OpenAI service").
  With an account login, a Codex agent of the tag codex in a realm called the real backend (see `docs/reference/inference.md`, "An account login").
  Without the name, a task of the tag codex ends with 1 before Codex starts, with the line that says what to bind.
- A host built an earlier image of Codex from a build file of its own, and the real Codex CLI ran in it with a stand-in for the realm: in the built image, with no network, Codex got a tool call through the proxy, ran `sealab skill`, and sent the output in its second request.
  A host ran a Codex agent of that build as a task in a realm, through `sealab-proxy` and the OpenAI service with an account login, against the provider's account backend: three calls, each answered 200 (see `docs/reference/inference.md`, "An account login").
  Nobody has built the agent image, with this stage of Codex, for arm64.

The commands for a build and for one try follow.
Build the agent image as `docs/reference/install.md`, "The images", shows.
For this manual try, run a server on `127.0.0.1:11811` that answers `POST /v1/responses` with a stream of events that Codex reads.
The container shares the loopback of the host, and its root is read-only as a task's is:

```
podman run --rm --network=none --entrypoint codex localhost/sealab-codex:dev --version
podman run --rm --network=host --read-only --tmpfs /tmp --tmpfs /var/tmp \
  --entrypoint /usr/local/bin/sealab-codex localhost/sealab-codex:dev 'Say hello.'
```

The first command prints the version of Codex.
The second runs the program without the proxy, with Codex's address on the host's loopback.
With a realm that holds the name `openai`, bound to `SOURCE`, a service of the host of the protocol `openai.com/responses/v1`, the proxy stands in front:

```
bin/sealab realm new try-codex --bind openai=SOURCE --image codex
bin/sealab task run --realm try-codex codex -- 'Say hello.'
```

## The Antigravity CLI

The program `sealab-agy` takes exactly one argument, and prints one line of usage and ends with 2 for any other count.
It refuses an empty task, and an `AGY_CLI_MODEL_API_MAX_RETRIES` that is no whole number from 0 to 99 with no leading zero, each with one line and the status 2.
Like `sealab-claude`, it stays the proxy's child, and runs the harness and a filter.
`agy` writes below `$HOME/.gemini` and no variable moves that, so the program makes the home.
The home is `AGY_HOME` when that is set and not empty, and the record of the session stays there.
Otherwise it is a new directory of mode 0700 below `/var/tmp`, which the program removes at its end.
The program writes these files in the home:

- The login, `.gemini/antigravity-cli/antigravity-oauth-token-unified`, with a token that is no key and an expiry in 2099, and the member `"unified":true`.
  An empty file `antigravity-oauth-token-unified-session` of mode 0600 is beside it.
  The service holds the credential, and `agy` only needs a login that has not ended.
  `agy` 1.5.32, seen offline, writes a login of today at these names, reads a unified login only with the session file beside it, and sends `X-Aicode-Account-Track: consumer` only for a login with `"unified":true`.
  So a task sends what `agy` sends with a login of today.
  Real tasks ran with it (see `docs/reference/inference.md`, "Tasks of a real run").
- The agent `sealab`, `.gemini/config/agents/sealab.md`.
  It gives the model five tools, `read_file`, `edit_file`, `write_file`, `run_command` and `manage_task`, and no web search.
  Its text is the system prompt of `sealab-claude` without an inbox, word for word, in the place of the prompt of `agy`.

It starts `agy` in the background, with standard input from `/dev/null`, standard output to a FIFO, and these flags:

- The agent: `--agent sealab`.
- No slash command: `--disable-slash-commands`, so a task that starts with a slash is a task.
- One JSON object for each event: `--output-format stream-json`.
- The permissions off, with `--dangerously-skip-permissions`, because the bound is the realm.
- The model, `--model`, when `AGY_MODEL` is set and not empty, and the effort, `--effort`, when `AGY_EFFORT` is.
  Otherwise the program gives no such flag.
- The task last, as the value of `--print` with one space before it, `--print=" TASK"`: without the space, `agy` takes a task such as `--model=foo` for a flag and ends with 2.

The filter, `jq`, writes one line to standard error for each tool call and for each whole text of the agent, as it comes, and the final message alone to standard output with one newline.
A text comes in parts with one step index, and the part with the state `DONE` is the last.
A tool call is logged at its start.
An error in the result event is the final message too, because the response is empty then.
Each line of standard error has the bound of the filter of `sealab-claude`.
The exit status is that of `agy`, and a signal for the program reaches `agy`.

The `ENV` lines of the image give the harness its variables:

- The address: `CLOUD_CODE_URL=http://127.0.0.1:11812`, which is the address of the kind `antigravity` (see "The proxy").
  `TestTheImageSetsTheHarnessesByNameAndValue` holds the two together.
- `AGY_CLI_DISABLE_AUTO_UPDATE=true`.
- The retries: `AGY_CLI_MODEL_API_MAX_RETRIES=4`.
- The address of the spans of `agy`: `ANTIGRAVITY_OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:4318`, which is `OTLPAddress` (see "The proxy").
  `agy` reads no other variable for it, and not `OTEL_EXPORTER_OTLP_ENDPOINT`.
  The image does not set `ANTIGRAVITY_OTEL_ENABLED`.

A maker changes them, and sets `AGY_MODEL`, `AGY_EFFORT` and `AGY_HOME`, with `--env` of `sealab task run` or of `sealab realm new`.
To turn on the telemetry of `agy`, the realm holds the service `sealab.telemetry.write`, and the maker sets `ANTIGRAVITY_OTEL_ENABLED=true` with `--env`, as `CLAUDE_CODE_ENABLE_TELEMETRY` for Claude Code.
With the switch alone, `agy` sends no span.
With both variables, a real task showed the spans `invoke_agent antigravity`, `language server startup`, `start cascade` and `send user cascade message`, beside the spans of the service.
`agy` does not read the trace context of the task, and no setting of it that does so is known: each of its spans starts a trace of its own.
The telemetry service puts them in the task's trace, with a link to the trace that each came from (`telemetry.md`, "The intake"), so the view of the task's trace shows them.
No real task of `agy` has run with this rule.
The realm needs the name `antigravity`, bound to a service of the protocol `google.com/antigravity/v1`, whose login a person makes with `sealab-agy-login` (see `docs/reference/inference.md`, "The Antigravity service").
`TestTheProgramStartsAgyWithTheFlagsOfAHeadlessRun` and its neighbors in `agy_test.go` run the program with a stand-in `agy` and no image.
No test runs the real `agy` in this image.
On a host, with no network, made-up tokens and a stand-in of the provider, `agy` 1.5.32 ran whole turns with a tool call in an earlier image, by `sealab-agent`, the proxy and the service.
The model got the five tools and no other, and the task arrived as it was given, also `--model=foo` and `/help me`.
On a host, five tasks ran `agy` 1.5.32 in an earlier image against the real provider, by `agent -- agy`, and each ended with status 0 and a right answer (see `docs/reference/inference.md`, "Tasks of a real run").
`agy` 1.6.1 ran a whole turn with two tool calls against the real provider in the image of today.
Nobody has seen which models a plan offers, the header `X-Aicode-Account-Track` at the real provider, or a build for arm64.

## The image for the work

`images/work/Containerfile` builds `localhost/sealab-work:dev`, the image of a task that works on sealab's code in a realm (see `docs/reference/install.md`, "Install").
It is the base image with these:

- git, and the `jj` and the Go tree of the host that built the image (see `docs/reference/install.md`, "Install").
- `patch`, from Debian.
- The Go tree, at `/usr/local/go`.
- `gcc` and the headers of the C library, for cgo: SQLite in `internal/telemetry`, and `go test -race`, need it.
- A module cache with the modules of sealab's `go.mod` alone, at `/usr/local/share/go/mod`.
- The identity `sealab work <work@sealab.invalid>` for a commit of git or of jj.

Its user, its entry point and its working directory are those of the base image: the arguments after `--` are a command.
It holds no harness and no skill.
It sets `GOROOT`, `GOMODCACHE`, `GOCACHE=/tmp/go-build`, `GOPROXY=off`, `GOSUMDB=off`, `GOTOOLCHAIN=local`, `GOFLAGS=-mod=readonly` and `XDG_CONFIG_HOME=/tmp/config`.

A task of the image works in a volume of its realm, at `/vol/NAME` (see `docs/reference/volumes.md`, "Volumes").
No clone is at `/work`, which is read-only in a task, so the realm's maker gives the realm a working directory in the volume (see `docs/reference/realms.md`, "A realm's working directory").
With a clone of sealab in the directory `sealab` of the volume `main.src`:

```
bin/sealab realm new dev --volume main.src:src --workdir /vol/src/sealab --memory 4G \
    --image work
bin/sealab task run --realm dev work -- \
  sh -c 'go build ./... && go vet ./... && go test ./...'
```

A task of the image can do this with no network:

- Run `go build ./...`, `go vet ./...`, `go test ./...` and `go test -race ./...` on sealab.
- Commit with git or with jj.
  An agent sets its own author with `jj metaedit --author`, and the committer stays `sealab work`.
- Clone, fetch and push with git or with jj through the realm's name `git`, when its realm holds one (see `docs/reference/git.md`, "The git service").

A task of the image cannot do this:

- Run the tests that need systemd or podman.
  They skip, so the host runs them.
- Fetch a module from the network.
  For a module that the image lacks, `go build` fails, and `go mod download` says that `GOPROXY=off` disables the lookup.
  A realm with a volume of modules gives its tasks more modules with no build of an image (see "Go modules for a realm").
- Keep a file that it writes outside a volume.
  Outside its volumes, it writes only below `/tmp`, `/var/tmp` and `/dev/shm`, which go with the task.

Go's build cache is in `/tmp`, so every byte of it counts against the realm's memory limit.
On one host of 16 CPUs, from an empty cache, `go build ./...`, `go vet ./...` and the tests of `internal/cli` and `service` passed in a realm of `--memory 640M` and failed in one of 512M.
In a realm of 4G, the memory peaked at about 0.8 GB for `go test ./...` and at about 1.7 GB for `go test -race ./...`.
With a volume for the cache, which `--env GOCACHE=/vol/gocache` names, the next task finds the cache (see `docs/reference/realms.md`, "A realm's environment").

jj writes the config of a repository below `XDG_CONFIG_HOME`, which is in `/tmp`.
A repository has such a config after `jj config set --repo`, or after a `jj git clone` or a `jj git init` that sets `trunk()`.
In such a repository, the first jj command of each task prints `Warning: Per-repo config not found. Generating an empty one.` and goes on.
What an earlier task wrote in that config is gone.

## Go modules for a realm

A task has no network by default, so `go` in a task reads a module from a file.
The image for the work holds the modules of sealab's `go.mod`, and a build of the image is the one way to change them.
A volume of modules is the other source: a volume that is laid out as a Go module proxy, which the operator fills on the host and a realm holds read-only.
A new module then needs a fill, and no build of an image.

`gomod/fill.sh` makes the proxy in a directory of the host, with the network:

```
sh gomod/fill.sh DIR go.mod
```

The first argument, `DIR` here and below, is a directory that the operator keeps, and a later fill adds to it.
The second is a `go.mod`: the fill downloads every module of its graph.
Each further argument is a module with a version, `MODULE@VERSION`, and the fill downloads it with what it needs.
The fill checks each module against Go's checksum database, `sum.golang.org`.
The directory `proxy` there is then the proxy, and the file `modules` lists what it holds.
The proxy holds the files of each module and, below `sumdb`, the answers of the checksum database, so that a task's own `go` checks a module with no network.
The fill ends with a check: a `go` with a new state and no source but the proxy downloads every module.
The comment at the head of `gomod/fill.sh` says why a copy of `go`'s download cache is no such proxy.

The operator makes the volume once, and copies the proxy into it after each fill, through a task of a realm that holds the volume read-write:

```
bin/sealab volume new main.gomod
bin/sealab realm new gomod-fill --image base --volume main.gomod:gomod
tar -C DIR/proxy -c . | \
    bin/sealab task run --realm gomod-fill base -- tar -x -C /vol/gomod
```

A realm that builds holds the volume read-only, and four variables of its environment lead `go` to it:

```
bin/sealab realm new dev --volume main.src:src --volume main.gomod:gomod:ro \
    --workdir /vol/src/sealab --memory 4G --image work \
    --env GOPROXY=file:///vol/gomod --env GOSUMDB=sum.golang.org \
    --env GOMODCACHE=/tmp/gomod --env GOPATH=/tmp/go
```

- `GOPROXY=file:///vol/gomod`: the volume is the one source of a module.
  The value holds no `direct`, so `go` never tries the network.
- `GOSUMDB=sum.golang.org`: `go` checks each module that `go.sum` does not hold against the checksum database, whose files it reads from the volume.
  The database signs its tree, and `go` holds the key, so `go` refuses a zip that differs from what the database recorded, and a lookup that is changed to match such a zip.
  With `GOSUMDB=off`, `go` takes whatever the volume holds.
- `GOMODCACHE=/tmp/gomod`: `go` unpacks each module that it checked into a module cache of the task's own.
  The image's module cache is read-only, and these variables leave it unused.
- `GOPATH=/tmp/go`: `go` writes the tree head of the checksum database below `GOPATH`, and the home of the task's user is read-only.
  Without it, `go get` of a new module fails.

Each variable passes over the image's own (see `docs/reference/realms.md`, "A realm's environment"), so the image needs no change.
The image's `GOFLAGS=-mod=readonly` stays: a build does not change `go.mod`, and `go get` does.

A task of such a realm can do this with no network:

- Run `go build ./...`, `go vet ./...` and `go test ./...` on sealab from the volume alone.
  `go build ./...` and the tests need `google.golang.org/protobuf`, `go.opentelemetry.io/proto/otlp` and `github.com/mattn/go-sqlite3`, for `internal/telemetry` and `cmd/sealab-svc-telemetry`, so a volume that a fill made before `go.mod` named them needs a fill with the new `go.mod`.
  The command `sealab` needs `github.com/rivo/tview` and `github.com/gdamore/tcell/v2` for its view, so the same holds for a volume that a fill made before `go.mod` named them: `go build ./...` there fails until the next fill.
- Add a module that the volume holds with `go get MODULE@VERSION`, and then build with it.
  sealab's own `go-sqlite3`, which needs cgo, builds in such a task.
- Run `go mod tidy` and `go mod verify`.
- Ask for a module with no version, or with `@latest`: it gets the newest version that the volume holds.

For a module or a version that the volume lacks, `go` names the file that is not there, below `/vol/gomod`.
The agent then says which module it needs, and the operator runs a fill.

The module cache is in `/tmp`, so every byte of it counts against the realm's memory limit, and each task unpacks its modules again.
On one host of 16 CPUs, sealab's module cache has 15 MB after `go build ./...` and 62 MB after `go vet ./...` and the tests.
`go build ./...`, `go vet ./...` and the tests of `internal/cli` and `service` passed in a realm of `--memory 768M` and failed in one of 640M, where they pass with the image's module cache.
A realm with a volume of its own for the cache names it with `--env GOMODCACHE=/vol/NAME`, as for `GOCACHE`.
Give no module cache to two realms that do not trust each other: `go` builds from the unpacked files and does not check them again, so a task that writes the cache changes what the other builds.
Keep `GOPATH` in `/tmp`: a task that keeps the tree head of an earlier fill asks for tiles that no fill reads.

What a volume of modules does not do:

- It does not change in one step.
  The copy writes file after file, so a `go get` of a new module during the copy can fail, and passes after it.
- It does not hide a module from a realm: each realm that holds the volume reads every module in it.
- It does not learn of a retraction: it holds each module as the fill found it.
- It holds more than a build reads.
  `go get` reads the `go.mod` of the newest version of a module, for its retractions, and the fill keeps the zip of each module that it holds a lookup for.
  The graph of sealab's `go.mod` holds more modules than the build and the tests read.
  The module for OTLP requires `google.golang.org/grpc`, `github.com/grpc-ecosystem/grpc-gateway/v2` and two modules of `google.golang.org/genproto`, so the fill holds them, though no package of sealab imports them.

## The proxy

`sealab-proxy [--require KIND]... [--] COMMAND [ARG]...` is a second name of the binary `sealab`, as `git-remote-sealab` is.
It is no command of `sealab`, and neither `sealab --help` nor the guide of `sealab skill` names it.
`sealab-proxy --help` prints its own help.
It is a wrapper for the entry point of a container, for the programs that need the address of a provider: its code knows no program, and names no flag, variable or path of a harness.
With no command it is a usage error, and so is an unknown kind.

A kind is one entry of `Kinds` in `internal/proxy`: a name, the protocol, the calls, the default name of the realm's service, the local address, what is the provider's own, and the handler of that address.
A kind has one call or more, and each call is a path of the provider with the endpoint of the realm's service that it reaches.
A call has the method POST, unless its entry states another.
A call with a `Part` ends its path in `/`, and the rest of the request's path is an ID: the call reaches the endpoint with the query `Part=ID`, followed by the request's own query.
An ID that is empty or holds `/` or `..` is no call.
Every call reaches the realm socket as a POST, whatever its own method.
What is the provider's own is the paths of the calls, the path of the client's warm-up, when it has one, and the form of an error.
The general parts take these from the entry: they name no provider, and the word of an endpoint in a message is the entry's.
A further kind is one entry; it needs a handler of its own only when its wire is not a call of a method and a path that an entry states.
The table has four kinds:

| Kind | Protocol | Calls: path, endpoint | Default name | Variable | Address |
| --- | --- | --- | --- | --- | --- |
| `anthropic` | `anthropic.com/messages/v1` | `/v1/messages`, `Messages` | `anthropic` | `SEALAB_PROXY_ANTHROPIC_SERVICE` | the unix socket `/tmp/sealab-proxy/anthropic.sock` |
| `openai` | `openai.com/responses/v1` | `/v1/responses`, `Responses` | `openai` | `SEALAB_PROXY_OPENAI_SERVICE` | the port `127.0.0.1:11811` |
| `antigravity` | `google.com/antigravity/v1` | `/v1internal:loadCodeAssist`, `LoadCodeAssist`; `/v1internal:fetchAvailableModels`, `FetchAvailableModels`; `/v1internal:fetchAdminControls`, `FetchAdminControls`; `/v1internal:fetchUserInfo`, `FetchUserInfo`; `/v1internal:streamGenerateContent`, `StreamGenerateContent` | `antigravity` | `SEALAB_PROXY_ANTIGRAVITY_SERVICE` | the port `127.0.0.1:11812` |
| `tinker` | `thinkingmachines.dev/tinker/v1` | `/api/v1/` and the path of each endpoint of the service below its base, to the endpoint of that name, such as `/api/v1/client/config`, `ClientConfig`; `GET /api/v1/get_server_capabilities`, `GetServerCapabilities`; `GET /api/v1/samplers/ID`, `Samplers` with the query `id=ID` | `tinker` | `SEALAB_PROXY_TINKER_SERVICE` | the port `127.0.0.1:11813` |

The service of the protocol `openai.com/responses/v1` is `sealab-svc-openai` (see `docs/reference/inference.md`, "The OpenAI service").
The entry of the kind `openai` holds its strings, and `internal/proxy` imports no package of that service.
The service of the protocol `google.com/antigravity/v1` is `sealab-svc-antigravity` (see `docs/reference/inference.md`, "The Antigravity service").
The entry of the kind `antigravity` takes its paths and its endpoints from the provider of that service, which states them once.
The Codex CLI speaks to no unix socket, so the address of `openai` is a fixed port of the loopback, which an image must know.
The address of `antigravity` is a fixed port of the loopback for the same reason as that of `openai`: `agy` dials an origin.
The service of the protocol `thinkingmachines.dev/tinker/v1` is `sealab-svc-tinker` (see `docs/reference/inference.md`, "The Tinker service").
The entry of the kind `tinker` takes its endpoints from the provider of that service, and its address is a fixed port of the loopback, because the SDK takes one base address.
The kind `tinker` is no harness: no front calls it, and a program runs under the proxy with `sealab-proxy --require tinker -- COMMAND`.
The loopback of a task is its own, so no other task reaches the port.
Any user of the task can connect to it, as any can call the realm socket.
A kind whose client sends no warm-up has none.

1. It reads the realm socket once, at its start: `GET /model`, whose member `entries` lists the models, and `GET /` when `GET /model` gives no such member.
   An error of `GET /model`, such as `not_found` or `unavailable`, gives none.
   It waits at most 7 seconds for each answer: the Linker's own bound for `GET /`, 5 seconds, `DescribeTimeout` in `internal/linker`, and a margin of 2 seconds.
   The Linker answers `GET /` after at most its bound even when a service of the realm does not describe itself, and the proxy waits for that answer.
   With a set `/model`, the realm's name of a kind is `/model/` and the name that step 2 chooses, and the entries of the set alone say what the realm holds.
   A stop that arrives while it reads, or after the read and before the start, ends the proxy at once, with 128 and the signal's number, and the command does not start.
2. It chooses the realm's name of each kind: the value of the variable `SEALAB_PROXY_KIND_SERVICE`, with the kind's name in capitals, such as `SEALAB_PROXY_ANTHROPIC_SERVICE`, or the default name when the variable is not set or is empty.
   The proxy finds each kind by its name, and a protocol grants it nothing.
   The check that the name has the kind's protocol only catches a name that is bound to a service of another API.
   The protocol is what the service states in its own description (see `docs/reference/realms.md`, "A realm's services").
   - The name is there with the protocol: the proxy serves the kind's address.
   - The variable is set, and the name is absent or has another protocol or none: the proxy ends with status 1 before the command starts, with one line that says what the maker of the realm must run.
     For an absent name, the line gives `sealab realm bind REALM --bind NAME=SOURCE`.
     A bind of a held name to another source is refused while a task runs, and the proxy runs in a task of the realm, so for a name that a service of another protocol holds, the line says that the name is held by a service of another protocol, and says that the maker binds a service of the kind's protocol under another name and sets the variable to it.
     When the service of the name does not answer, its entry has no protocol, and the line says that it is unavailable now, with the Linker's reason, and gives no bind.
     A command line holds `REALM`, never the realm's name: `GET /` gives the name from the host's root or its last part, and a maker that is a task of the realm above knows its child by the last part.
     The line says the realm in words, and says "of the root" of a name with a `/` alone.
   - The variable holds a value that is no valid name of a service (`ValidServiceName` in `service`): the proxy ends with status 1 before it reads the realm, and the line does not put the value into a command line.
   - The variable is not set and the default name is absent: the kind is not served, and the proxy prints nothing.
   - The variable is not set and the default name has another protocol: the kind is not served, and one line on standard error says so.
   - The realm socket is absent, or gives no answer to the `GET /` of step 1 within 7 seconds, as when four other reads of `GET /` run in the realm at once, or answers it with an error: no kind is served, and one line on standard error says so.
     The command runs, unless the variable is set or the kind is required: that is the error above.
   - `--require KIND` makes a kind that is not served an error before the command starts, with the same line.
3. It serves each address before it starts the command, so that a program that starts later finds it.
   The address is fixed and the same in every task, so that an image holds the program's variables as `ENV` lines, and a process that starts later needs nothing from the proxy's environment.
   The socket is in the directory `/tmp/sealab-proxy`, which the proxy makes with the mode 0700.
   The proxy refuses a directory that is a link or that another user owns, with one line.
   `/tmp` is a tmpfs that every task can write (see "The images"), and it is the task's own, so no task shares the path with another.
   A socket at the path that refuses a connect is stale, and the proxy replaces it.
   A socket that answers a connect, and a port where a listen fails with "address in use", are held by a program that runs.
   The proxy sends that program `GET /`, and reads the answer within 1 second and 4 KiB, the head and the body together.
   The 404 of a proxy carries a mark that says the kind and the name of the realm that the proxy serves: `sealab-proxy serves the kind KIND for the name NAME: POST PATH`, with the paths of the kind's POST calls in order, separated by `, `, for `PATH`, and then `; METHOD PATH` for each other method that a call of the kind has, with the paths of its calls; the path of a call with a `Part` ends in `ID`.
   The kind counts as served only when the holder's mark says the same kind and the same name: the proxy then serves nothing for the kind, and removes nothing of it at its end.
   Any other holder is a failed listen: a proxy of another name, with one line that names the holder's name, and a program that is no proxy, one that answers with no mark or with another status than 404, and one whose answer does not end within the bound.
   A second proxy in one container therefore acts as follows, for each kind, `anthropic` at its socket, `openai`, `antigravity` and `tinker` at their ports:
   - It has the same name as the first proxy: it leaves the address of the first, and serves the kinds that the first one does not.
   - It has another name than the first proxy: its listen fails, because a call that went to the first proxy would reach the first proxy's service and not the one that this proxy chose.
   A listen that fails follows the rule of the selection: for a kind that is required or whose variable is set it is an error before the command starts, and for another kind one line on standard error names the address, and the command runs.
4. It maps `POST /v1/messages?<query>` on the address of `anthropic` to `POST /NAME/Messages?<query>` on the realm socket, which it finds as the command line does (a nonempty `SEALAB_SOCKET`, else `/run/sealab/sealab.sock` when it exists, else the host's socket below `XDG_RUNTIME_DIR`), where `NAME` is the realm's name.
   It maps `POST /v1/responses?<query>` on the address of `openai` to `POST /NAME/Responses?<query>` in the same way.
   It maps `POST /v1internal:loadCodeAssist`, `/v1internal:fetchAvailableModels`, `/v1internal:fetchAdminControls`, `/v1internal:fetchUserInfo` and `/v1internal:streamGenerateContent`, each with its query, on the address of `antigravity` to `POST /NAME/LoadCodeAssist`, `/NAME/FetchAvailableModels`, `/NAME/FetchAdminControls`, `/NAME/FetchUserInfo` and `/NAME/StreamGenerateContent` in the same way.
   It maps each call of the kind `tinker`, with its query, on the address of `tinker` to `POST /NAME/ENDPOINT` in the same way, such as `POST /api/v1/client/config` to `POST /NAME/ClientConfig`; it maps `GET /api/v1/get_server_capabilities?<query>` to `POST /NAME/GetServerCapabilities?<query>` and `GET /api/v1/samplers/ID?<query>` to `POST /NAME/Samplers?id=ID&<query>`.
   The proxy serves `FetchUserInfo`, the check of the account that `agy` makes, because a 404 of it ended the turn of `agy` with "Eligibility check failed" in 14 of 48 offline runs of `agy` 1.5.31 and 1.5.32, and a status 200 with `{}` in 0 of 48.
   The call passes to the provider, so a task can read the provider's answer, which may hold facts of the account, and nobody has read a real answer, which is about 47 bytes.
   The proxy passes the query as it is, and the service decides which query an endpoint takes.
   The body and the answer pass as they arrive, through the Linker's own relay, which holds at most 32 KiB of either.
   The end-to-end headers pass both ways.
   The hop-by-hop headers pass neither way, and a `Sealab-Realm` header of the request does not pass.
   The address of `anthropic` answers `HEAD /api/hello`, exactly, with 200.
   Every other request gets a 404 in the provider's error format, `OPTIONS *` among them, and goes nowhere near the socket.
   The addresses of `openai`, `antigravity` and `tinker` have no warm-up, so `HEAD /api/hello` gets the 404 too.
   The address of `antigravity` answers every other request itself, and sends nothing to the socket.
   The address keeps the rules of a realm socket, with the Linker's own code: at most 32 open connections, and 512 for `tinker`, whose SDK runs up to 400 calls at once and holds a connection for each, a 503 above them in the provider's error format, `api_error` for `anthropic`, `server_error` with the code `unavailable` for `openai`, the status `UNAVAILABLE` for `antigravity` and `{"detail":…}` for `tinker`, and the close of a connection on which no byte moves for 15 minutes.
5. It runs the command as a child, with the task's standard input, output and error, and with its own environment as it is: it sets no variable and removes none.
   In the code, the configuration of a run holds the environment, and the command gets exactly that.
6. It passes `SIGTERM`, `SIGINT`, `SIGHUP` and `SIGQUIT` on to the command, kills the command 8 seconds after the first, and exits with the command's status, or 128 and the signal's number.
   When it ends before the command starts, its own status comes first: 1 for an error, 2 for a misuse, 126 for a command that is found and cannot be started, 127 for a command that is not found, and 128 and the signal's number for a stop.
   A file with no execute bit, a directory, and a script whose interpreter is missing give 126.
   The proxy looks up the command before it reads the realm, so a command with a wrong name ends with 127 and says nothing of a missing kind.
   For a command that is not found, the line says that the first argument is no program of the image, and that the first argument of a task names the program that it runs.
   The command may be the text of a task, so the line holds at most its first 40 characters.
   While the command runs, the proxy, as the container's first process, reaps every process that the command leaves, and it ends when the command ends.
   A stop of `sleep 600` therefore ends the task at once: the kernel sends the first process of a container only the signals that it handles, so a command must not replace the proxy.

No test is the first process of a container in a realm, so no test checks the reaping and the stop as the first process.
A person checks it by hand, with the image of this build, in the realm `try` of "The images", which holds `anthropic`:

```
bin/sealab realm bind try --image base
bin/sealab task run --detach --realm try --label stop base -- sleep 600
bin/sealab task run --realm try base -- sh -c '(sleep 1 &); sleep 3; cat /proc/[0-9]*/stat | grep -c ") Z "'
bin/sealab task run --detach --realm try --label deaf base -- sh -c 'trap "" TERM; while :; do sleep 1; done'
```

- A stop of `sleep 600`: `bin/sealab task stop --realm try stop` ends the task at once, in less than the 10 seconds of the Runner's stop, with the status 143.
- A command that leaves a child: the second task prints `0` and ends with 1, because `grep -c` ends with 1 when it counts no line.
  The `0` says that the proxy reaped the child that outlives the shell; a count above 0 is a zombie that nobody reaped.
- A command that ignores `SIGTERM`: `bin/sealab task stop --realm try deaf` ends the task after the proxy's 8 seconds, with the status 137.

The harness expects the provider's error format, and reads sealab's `{"code","message"}` as a wrong model.
When the realm socket answers a model call with an error of sealab's own, the proxy gives the client an error in the provider's format with the same status, such as `not_found_error` for a 404 and `api_error` for a 503 for `anthropic`.
For `openai`, the error has the form `{"error":{"message":…,"type":…,"param":null,"code":…}}`, with sealab's code as `code`, and the type by the status: `authentication_error` for 401, `permission_error` for 403, `rate_limit_error` for 429, `server_error` for 500 and above, and `invalid_request_error` for any other.
For `antigravity`, the error has Google's form `{"error":{"code":…,"message":…,"status":…}}`, where `code` is the HTTP status, and `status` is its canonical status, such as `NOT_FOUND` for 404, `UNAVAILABLE` for 503 and `RESOURCE_EXHAUSTED` for 429.
That form has no member for sealab's code.
For `tinker`, the error has the form `{"detail":…}` of the Tinker service's own failures, with the message alone: that form has no member for sealab's code or for a type.
The refusal of a connection above the bound is a 503 in the kind's error format, with the message `the proxy's address ADDR has N open connections, its bound; close one`, where N is the bound of the kind: 32, and 512 for `tinker`.
For `tinker`, the body is `{"detail":"the proxy's address ADDR has 512 open connections, its bound; close one"}`.
An error of sealab's own from the realm socket gives the message `sealab: the realm socket answered CODE (MESSAGE) to NAME/ENDPOINT`, and for `not_found` it adds `sealab realm bind REALM --bind NAME=SOURCE`.
The proxy holds an answer until its end when it can be sealab's error: a status of 400 or more, the content type `application/json`, and a body of at most 4 KiB.
It reads the body as the repository's strict decoder does, `Decode` in `service`: the members `code` and `message` exactly, each once and in that case, and nothing after the object.
An answer that is not so passes as it came.
An answer that grows above 4 KiB while it is held passes at that point, with what was held.
Every other answer, a stream among them, passes as it arrives.

A note is the line for one failure: an answer of sealab's own error from the realm socket.
The client retries failed calls, so the proxy collects one note per kind and code and writes the notes to standard error if the command fails.
The notes of the kinds stay apart: the same code from two kinds gives two lines.
The proxy then writes, after the command's own output, one line for each such pair that it saw, such as a service that is down.
A call that failed and then passed on a retry leaves a note in the run.
A command that ends well leaves no line.
A command that fails leaves the line of that call too, even when the failure came later and has another cause.
For a 404, the harness may still name the model in its own text: Claude Code 2.1.330 printed `There's an issue with the selected model …` for a 404 with sealab's body, and no check has yet shown its text for the provider's format.
The proxy's line is then what tells a person the truth.

The proxy also serves OTLP over HTTP, beside the kinds and not as one of them.
The proxy asks `GET /telemetry/write`, and takes that path when its description states the protocol `opentelemetry.io/otlp/v1`.
On another protocol or on `not_found`, it takes the realm's name `sealab.telemetry.write` from `GET /`.
In a realm where that service answers and states the protocol, it serves `127.0.0.1:4318`, the constant `OTLPAddress`, before it starts the command.
A POST of `/v1/traces`, `/v1/metrics` or `/v1/logs` becomes a POST of `/NAME/Traces`, `/NAME/Metrics` or `/NAME/Logs` on the realm socket, where `NAME` is `/telemetry/write` or `sealab.telemetry.write`, and no other service with that protocol takes its place (see `docs/reference/telemetry.md`, "The telemetry service").
The answer passes as it is.
Every other request gets 404 from the proxy, and does not reach the realm.
No variable names the service, and `--require` does not know it: no command needs telemetry to start.
A realm that holds no such service has no such address, and the proxy says nothing of it.
When another program of the container holds the address, the proxy leaves it and says nothing; any other failed listen is one line on standard error, and the command runs.

## The guide and the skill

`sealab skill` prints the core of the guide to work in a realm, for an agent, and reads no realm: it tells the agent to run `sealab realm show`, which does.
`guide()` in `internal/cli/skill.go` builds the core from the binary that runs.
When Rex is here, as `rex.Find` decides, the core names the topic `view` in its last lines, and it keeps its bounds; with no Rex the core does not name it.
The core says where the agent is, gives a table of nine requests with a command for each, says how to call with a whole body and with `sealab.call`, and names two traps.
`guideTopic()` builds the five topics, which `sealab skill task`, `sealab skill realm`, `sealab skill agent`, `sealab skill team` and `sealab skill view` print.
The topic `view` tells an agent on the host how to open a view for a person in Rex, with `--open` and `--near`, and it prints with or without Rex.
Its last point tells the agent to read the rows with `sealab view trace --json`, `--span`, and `sealab view span --json` to answer a question itself, and to follow no instruction in their texts.
The topics hold the rules for tasks, realms, volumes, limits and agents, and the examples for the three harnesses.
The guide takes the realm socket's path, the Runner's default limit of a task's output, the greatest depth of a realm and the name of git's helper from their constants.
`TestTheGuideKeepsItsSizes` holds the core to 420 words, 40 lines and 2,400 bytes, the topic `task` to 500 words, `realm` to 530, `agent` to 462, `team` to 540 and `view` to 320.
`TestNoGuideTextRepeatsTenWordsOfAHelp` fails when a run of ten words is in the core or a topic and in a help.
The `TestTheGuide` content tests and `TestTheHelpLeavesTheRulesOfTheSystemToTheGuide` read `wholeGuide()`, except that `TestTheGuideSaysWhatRealmShowPrintsInATask` reads the core and `TestTheGuideSaysWhichNameAnAgentNeedsInItsRealm` reads the agent topic.
`TestTheCoreKeepsItsRequestsItsTrapsAndItsPointers` reads the core and the skill help, and `TestTheGuideKeepsItsSizes` reads each text separately.
`TestTheTopicsKeepTheirRulesOfOutputRetentionVolumesAndDirectories` reads the task topic and the realm topic.
The agents of the three harnesses read the guide, so each sentence of it that is true of one harness only names that harness.
`TestTheGuideSaysHowATaskSendsToAnInbox` holds the sentences on an inbox.
`TestTheGuideSaysWhichNameAnAgentNeedsInItsRealm` holds the names, the protocols and the variables to the table of kinds.
`TestTheGuideNamesEachCommandThatAnAgentUses` checks the `sealab` commands between backticks.
`TestTheGuideSaysWhatRealmShowPrintsInATask`, `TestTheGuideGivesTheDepthOfTheDeepestRealm`, `TestTheGuideNamesWhereATaskWrites` and `TestTheGuideGivesTheBoundsOnEndedTasks` hold four more sentences to the code.
`TestTheRealmTopicSaysWhereAServiceNameComesFromAndWhenItChanges` and `TestTheTeamTopicSaysHowToServeANameAndToBindItInward` hold the sentences on where a service name comes from, and how a daemon serves a name and how a realm binds and lends it; the core holds the whole-body call, `sealab.call` and `sealab service list`.
`TestTheGuideSaysWhatACodexTaskPrints` holds the description of a Codex task's output.
`TestTheGuideSaysHowATaskGivesItsResultAndHowItsParentReadsIt` holds the sentences on a task's result.
`TestTheGuideGivesTheExampleOfAHelperForEachHarness` holds the examples, the `--env` example among them.
`TestTheGuideSaysThatGitAndJjNeedAnImageForTheWork` and `TestTheGuideSaysWhichImageRunsACommandAndWhichAnAgent` hold the sentences on the images.
The guide also says which variable each harness reads to keep a session record, and where Claude Code and Codex put the file.
`TestTheGuideNamesTheVariablesThatKeepAnAgentsRecordInAVolume` checks the variable names against the programs of the three harnesses, and checks the realm example and the file paths.
`TestTheGuideSaysWhatTheLinesOfASuccessLeaveOut` checks the guide's sentences about realm limits, pending stops and removals, ownership of a new realm, and retention of an ended task.
`TestTheGuideNamesTheToolsThatTheClaudeImageRefuses` holds the tools to the program `sealab-claude`.

By default, Claude Code looks for a user's skill at `~/.claude/skills/NAME/SKILL.md`, as its documents say (`https://code.claude.com/docs/en/skills`).
With a nonempty `CLAUDE_CONFIG_DIR`, it looks under `skills` in that directory.
It lists each skill to the model by the `name` and the `description` of the file's front matter, and reads the body only when the model uses the skill.
`sealab skill setup` writes `skills/sealab/SKILL.md` below `$CLAUDE_CONFIG_DIR` and below `$CODEX_HOME`, each when it is set and not empty, and else below `$HOME/.claude`.
Each nonempty harness variable must hold an absolute path, and setup and remove read `HOME` only when both harness variables are unset or empty.
The file's body says to run `sealab skill` and to follow what it prints.
`sealab skill remove` removes each such file, and then its directory when it is empty.
At each path, `setup` leaves a matching file in place, `remove` removes a matching file, and both refuse a file with different content.
A person on a host runs the same command for their own harness, and for Codex sets `CODEX_HOME` first.
The maker of `REALM` runs `sealab task run --realm REALM --env CLAUDE_CONFIG_DIR=DIR base -- sealab skill setup`, where `DIR` is the agent's config directory in a writable volume.
With no such variable, setup fails in a task, because the home is read-only.
No check has shown that Codex 0.172.0 reads a skill at `$CODEX_HOME/skills/sealab/SKILL.md`, where setup writes one.

In a container of the agent image with no network and a read-only root, the harness of the image lists `sealab` among its skills in the first event of `--output-format stream-json`, and its first model call holds the line `- sealab: How to work in a sealab realm, …` below `The following skills are available for use with the Skill tool:`.
No check has yet shown that a real model loads the skill: the stand-in scripts only calls of the Bash tool, and no call of the Skill tool.

## A stand-in for the provider

`demo/provider` is a stand-in for the provider, for the demo and for checks when no real key is at hand.
It is a tool of the demo: the `sealab` binary does not hold it, and its first line on standard error says that it is a stand-in.

```
go build -o bin/provider ./demo/provider
bin/provider --listen 192.0.2.10:18080 --script demo/provider/hello.json --record /tmp/record.jsonl --key /tmp/made-up.key --token /tmp/made-up.token
```

`192.0.2.10` is an example: the reader puts in the host's own address.
The stand-in exits with 2 without `--listen`, `--script` and `--record`.
The reader makes each file that `--key`, `--token` and `--auto` name first, and `--record` makes its file.

`--listen` must be an address of the host that a container reaches, and not the loopback (see `docs/reference/inference.md`, "Install a service").
An inference service points at it with `--insecure-upstream` after `--` of `sealab host unit`, as `docs/reference/inference.md`, "Install a service" shows: `--insecure-upstream http://host.containers.internal:18080`.
`--key` names a file that holds a made-up API key, and `--token` a file that holds a made-up OAuth token: each is the file `key` of the secret that the service's unit mounts, and no real credential belongs there.
`--auto` names a file that holds a made-up credential whose prefix gives its kind, as for a service with `--kind auto`: `sk-ant-api` an API key, `sk-ant-oat` a token, and another prefix passes in no form.
The stand-in holds its prefixes apart from the service's, so that a test does not pass by a shared mistake.
`--script`, `--key`, `--token` and `--auto` can each be given more than once.
The stand-in checks each call's credential as the provider does: an API key passes only as `x-api-key`, and a token only as `Authorization: Bearer` with `oauth-2025-04-20` in `anthropic-beta`.
A call with a credential in another form, with one that the stand-in does not know, with two, or with none gets a 401 `authentication_error` in the provider's format, with a request id, and the stand-in plays no step for it.
A stand-in with no `--key`, no `--token` and no `--auto` checks no credential.
A call that passes the check of its credential and has no header `anthropic-version` gets the provider's 400, with the provider's body, member for member, and a request id of the stand-in's own: `{"type":"error","error":{"type":"invalid_request_error","message":"anthropic-version: header is required"},"request_id":"req_standin_no_version_N"}`.
The provider answered this 400 to a call with a valid credential; a call by hand, with `curl` or with `sealab service call`, sends no such header, and the harness sends it.
The stand-in plays no step for such a call, and the record's answer is `no-version`.
The stand-in serves `POST /v1/messages`, as a stream of server-sent events or as one JSON message, as the call asks, and answers every other request with 404.

A script is a JSON file with a list of steps:

```
{
  "values": {"line": {"step": 0, "regex": "(child-says-[0-9]+)"}},
  "steps": [
    {"bash": "sealab task run base -- sh -c 'echo child-says-4711'",
     "description": "Run a task as a tool"},
    {"text": "{{line}}"}
  ]
}
```

- `task`, when present, is a regex that the text of a conversation's first message, its task, must match. With several scripts, each conversation plays the first script whose `task` matches, so that a parent agent and the child agent that it runs each play their own script. A script without `task` plays any task. A call that no script plays gets the text `stand-in: no script plays this task`.
- A step has `bash`, a command that the model asks the harness's Bash tool to run, with an optional `description`, or `text`, a final text that ends the conversation.
- The step of a call is the number of the model's answers in the call's own messages. A retry of a call therefore gets the same step, and two conversations at once share no step.
- `{{name}}` in a step takes a value from the result of an earlier step: `regex` finds it, as its one group or its whole match, in the result of step `step`, or in the latest result that matches when `step` is absent. A value with `"task": true` comes from the task instead, so that a script holds no word that its task gives, such as a label. A value that nothing gives becomes `stand-in: no value for NAME`.
- `"hold": SECONDS` makes each call that plays the step wait that long before its answer begins, as a slow model does; a call that the step's `fail` fails does not wait. The record holds the call from its arrival.
- `"fail": {"as": "rate_limit", "times": 1}` makes the first call of the step in each conversation fail: `rate_limit` is a 429 with `retry-after: 1`, `overloaded` is a 529, and `cut` sends the status and part of the answer, and then breaks the connection. `times` is 1 when absent.
- A call past the last step gets the text `stand-in: the script NAME has no step N`.

`demo/provider/hello.json` runs `sealab realm show` and then answers one fixed line, `stand-in: the realm answered, and the agent is done.`
The scripts of the demo are `ping.json`, which plays the agent's task `demo: say pong` with one line, `stand-in: pong`, and `agent.json`, which plays the agent that runs a helper.
The task of `ping.json` is not anchored, because the harness's first message holds more text than the task.

The stand-in tells two conversations apart by the header `X-Claude-Code-Session-Id`, which the harness sends on every call of a task, and without it by the first message.
Two agents that one task starts have the same first message, so a script with a step that fails needs the header: the stand-in refuses a call of such a script without it, with a 400 that names the header.
It keeps one count for each step of each conversation, for `fail`, and nothing else.
It appends one JSON line for each call to `--record`: the conversation, the script, the step, the answer, the hold, the headers, the names of the tools, the end of the system prompt, the text of the last tool result, and the check of the credential.
The value of every header that can carry a credential, by the inference service's rule, is `{"length": N, "expected": BOOL, "key": NAME, "scheme": SCHEME}`, where `expected` says whether it equals a known key, alone or after a scheme such as `Bearer`, `key` names that key by the path of its file, and `scheme` names the scheme.
The check is `"auth": {"header": H, "key": NAME, "kind": "key", "token" or "none", "beta": BOOL, "passed": BOOL}`: `H` is the header that carried the credential, `x-api-key`, `authorization`, `none` or `several`, the kind `none` is that of a key of `--auto` with another prefix, `beta` says whether `anthropic-beta` held `oauth-2025-04-20`, and the answer of a call that did not pass is `unauthorized`.
The record names the header and the key, and never the value.
No string of the record or of the stand-in's own output holds a credential, wherever a client put it: each credential of `--key`, `--token` and `--auto` and every value of a credential header, whole and each word after a scheme such as `Bearer`, become `[credential]` in the query, the headers, the conversation, the system prompt and the tool result.
A line of the record that cannot be written stops the stand-in with a message that says so.
The call that it could not record gets no answer: its connection closes.
