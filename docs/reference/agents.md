# The agent

An agent runs in a realm as a task of the agent image, here `localhost/sealab-agent:dev` under the word `agent`, and the task names the harness, here `claude`, with the agent's task as its one argument (see "The agent image"):

```
bin/sealab realm new agents --bind /model/anthropic=/main.anthropic --bind /sys/task \
    --image agent --image base
bin/sealab task run --realm agents agent -- claude \
  'List what this realm holds, and say what you found.'
```

The root holds the words `agent` and `base` (see `docs/reference/install.md`, "The words of the images").

For Claude Code, standard output holds the final message, which comes from the result event of the harness, and nothing else on success.
Standard error, the task's log, holds one line for each step, and its last line is the start of the final message.
A terminal shows both streams, so it shows the answer twice: `2>/dev/null` leaves the answer alone.
The log keeps the line, so it and `sealab task list` show how the agent ended.
The exit status is the harness's when the harness runs: 0 when the agent answered, 1 when it failed.
When the harness reports an error in its result event, the front writes the error to standard output, so a script reads the text and the status together.
A line of the harness that is not JSON goes to standard error.
When the proxy ends before the front starts, its own status comes first (see "The proxy").
The front ends with 1 before the harness starts when the proxy finds no service of the kind `anthropic`, and with 2 for a task or a variable that it refuses (see "The fronts").

An agent of Codex starts the same way, with `codex` in the place of `claude`, in a realm that holds `/model/openai` (see "The Codex CLI").
An agent of the Antigravity CLI starts the same way, with `agy`, in a realm that holds `/model/antigravity` (see "The Antigravity CLI").

A parent's value of `ANTHROPIC_BASE_URL` for a task takes the place of the front's, and the proxy does not look at it.
The front then sets no `ANTHROPIC_UNIX_SOCKET`.
The harness then calls the parent's address.
In a task with no network, that address answers nothing.
In a task with a network, a call to that address goes past the realm's service, with the credential that the task's environment holds.
The inference service puts its own credential in the place of any other, so no credential of the task reaches the provider through it.

## The images

Four Containerfiles build the task images and two lower images.
In this file, the operator runs the host and the maker makes a realm (see `docs/reference/tasks.md`, "Realms and tasks"), and a person is either.

`images/base/Containerfile` builds `localhost/sealab-base:dev` from the static binary and the module `sealab` for Python in `bin` (see `docs/reference/install.md`, "Install").
The build fetches Debian 13 slim by its digest.
The image holds `sealab` at `/usr/local/bin/sealab`, its names `/usr/local/bin/sealab-proxy` and `/usr/local/bin/git-remote-sealab`, `bash`, `sh`, `curl`, `jq`, `python3`, `sleep` and the module `sealab` for Python at `/usr/local/lib/python3.13/dist-packages/sealab.py` (see "The module `sealab` for Python").
The name `git-remote-sealab` is git's helper for a remote `sealab::NAME`, in the image for the work, which holds git (see `docs/reference/git.md`, "The git service").
Its user is `sealab`, uid 1000, with the home `/home/sealab`; the temporary directory is `/tmp`, and the working directory is `/work`, where a task starts when neither its realm nor the task gives another (see `docs/reference/realms.md`, "A realm's working directory").
In a task with no device, or with `/dev/kvm` alone, the root file system is read-only, so the home and `/work` are read-only too.
`docs/realm-contract.md`, "The socket", says where a task writes.
A task holds no capability and gains none, so a setuid file such as `su` or `passwd` gives it nothing.
The image holds no credential and no setting of the host.
Its entry point is `["/usr/local/bin/sealab-proxy", "--"]`, so what follows `--` in `sealab task run IMAGE -- ...` is a command, always.

`images/agent/Containerfile` builds `localhost/sealab-agent:dev` on `ARG BASE=localhost/sealab-base-lower:dev`, with the binary of `ARG SEALAB=localhost/sealab-base:dev` (see "The agent image").
It holds three harnesses, Claude Code, the Codex CLI and the Antigravity CLI `agy`, their names as links to `sealab`, and the harness's skill `sealab` at `/home/sealab/.claude/skills/sealab/SKILL.md`, which `sealab skill setup` writes at the build, as the image's user (see "The guide and the skill").

`images/work/Containerfile` builds `localhost/sealab-work:dev`, the image of a task that works on sealab's code in a realm, on `ARG BASE=localhost/sealab-base-lower:dev`, with the binary of `ARG SEALAB=localhost/sealab-base:dev` and with no harness (see "The image for the work").
Its stage `lower`, the image without the binary, is `localhost/sealab-work-lower:dev`.
The image of an agent that works on sealab is `images/agent` built with `--build-arg BASE=localhost/sealab-work-lower:dev`, named `localhost/sealab-work-agent:dev` (see `docs/reference/install.md`, "Install").

A try on a host, with a realm that holds `anthropic`:

```
bin/sealab realm new try --bind /model/anthropic=/main.anthropic --image agent
bin/sealab task run --realm try agent -- claude 'List what this realm holds.'
```

## The module `sealab` for Python

`images/sealab/sealab.py` is one file that imports the standard library alone.
The base image holds it where Debian's `python3` finds it, so `import sealab` works in a task.
`sealab.call(NAME, ENDPOINT, BODY)` sends `POST /NAME/ENDPOINT` with `json.dumps(BODY)` as the body, and gives the decoded answer of a status 200.
`NAME` is a name, or a path such as `/model/anthropic`.
For a service of the system, by its name such as `sealab.task` or by its path such as `/sys/task`, `call` and `stream` use the form that the module finds (see `docs/reference/command-line.md`, "A call of an endpoint").
The module finds it at the first such call of a process, for each socket.
`sealab.names()` sends `GET /` and gives the whole object: `about`, `realm`, `services`, `images`, `networks`, `devices`, `tethers` and `volumes`.
Each call opens one connection, reads the whole answer and closes it.
The module takes the socket from a nonempty `SEALAB_SOCKET`, which it reads at each call, and else `/run/sealab/sealab.sock`, which it does not check.
A call of `NAME` goes to `call/NAME.sock` beside that socket, with the path from the endpoint on, when a socket is there and its path is at most 107 bytes.
A task has such sockets, but not with a Linker that runs with `--calls=false` ([the sockets of a task's calls](host.md#the-sockets-of-a-tasks-calls)).
`GET` stays on the socket above.
It does not take the host's socket below `XDG_RUNTIME_DIR`, as the command line does.
A failed call raises `sealab.Error`, with the members `code`, `message` and `status`, and `str()` gives `CODE: MESSAGE`.
An answer other than 200 that is an object with a nonempty string `code` and a string `message`, as in "Errors" in `docs/realm-contract.md`, gives its code, its message and the HTTP status.
A code that the six codes of "Errors" do not hold becomes `internal`, with the message `MESSAGE (code "X")`.
An answer in a service's own form, such as an error of the Anthropic service, has the code `internal`, the whole answer as the message and the HTTP status.
A status 200 answer that is not JSON has the code `internal` and the status 200.
A socket that does not take a connection has the code `unavailable`, the status `None` and the message `cannot reach the socket SOCKET: REASON`.
A call that breaks after the connection stands has the code `internal`, the status `None` and the message `the call of PATH broke: REASON`, where PATH is the path of the request, such as `/a/B`.
`sealab.stream(NAME, ENDPOINT, BODY)` is the call for an endpoint whose answer is NDJSON, as `/telemetry/read/Follow` gives.
It is a generator that gives each line as a decoded object, as the line arrives:

```python
for line in sealab.stream("/telemetry/read", "Follow", {"cursor": cursor}):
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
`with sealab.span(NAME) as s:` is a span of the program's own work: a program that loops states one for each unit of its work (`docs/notes/observability.md`, "The trace of a call").
- The outermost span is a child of the span of `TRACEPARENT`, but for the span of a call that `serve` answers ("Serving a name"): it has that trace id, that span as its parent, and no link.
  So a program's work is in its task's trace.
  With no valid `TRACEPARENT` the outermost span is the root of a trace of its own.
- The module sends the export of a span with the span's own trace context as `traceparent`, so the telemetry service finds the span in its trace and moves none (see `docs/reference/telemetry.md`, "The intake").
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

- `sealab.Endpoint(fn, description, input_schema=None, output_schema=None, examples=None, takes_rest=False)` is one endpoint.
  `takes_rest=True` says that it takes a path below its own.
  It has both schemas or neither, and `ValueError` refuses one schema alone.
  `examples` is a list of objects with `input` and `output`, and is `[]` on an endpoint with schemas when it is not given.
  `input_schema` is a `dict` with `"type": "object"`, `output_schema` is a `dict`, and an endpoint with no schemas has no examples: `ValueError` refuses each other case.
- `serve` binds `directory/NAME.sock` with mode 0666.
  `directory` is a keyword and is `/run/sealab/serve` by default.
  The socket has its mode from its first sight at its name: the module binds under another name, sets the mode, listens, and renames.
- `serve` raises `ValueError` before it binds for a name that is not a served name (`docs/realm-contract.md`, "Names"), a name of more than 84 bytes, a name that is read as a path of the system, such as `sealab.task`, an endpoint name that is not one part, and a `protocol` that is not a reference ("Requests" in the contract).
- `GET /NAME` answers the description: `service`, `description`, `first_line`, which is 1, and `endpoints`, each with `name`, `description`, and `inputSchema`, `outputSchema` and `examples` on an endpoint with schemas.
  It has `protocol` only when `serve` has the keyword `protocol`.
- `POST /NAME/ENDPOINT` calls the function with the body as a `dict`.
  An empty body is `{}`.
  The function gives a `dict`, which the module sends as JSON with status 200.
- The module checks that the body is a JSON object of at most 1 MiB, and checks no schema.
  A body that is no object, or is above 1 MiB, gets `invalid_argument`.
- A path below an endpoint of `takes_rest=True` goes to that endpoint, and `sealab.rest()` gives the function what follows its part: `a/b` for `/NAME/ENDPOINT/a/b`, `""` for `/NAME/ENDPOINT`, and `None` outside a call and in a thread that the function starts.
  A path below any other endpoint answers `not_found`.
  A query is no part of it.
  A part below the endpoint is any part that is not empty, is not `.` or `..`, and has no `/`, no space and no control character, so it may start with a digit.
  The Linker changes no byte of it, and `sealab.rest()` reads the bytes as UTF-8.
  A path with a `%` gets `not_found`, so an id with other characters goes in the query or in the body.
- An endpoint that the service lacks, a path with an empty part, `.` or `..` after the endpoint, and any other path get `not_found`.
  A method other than `POST` on an endpoint, other than `GET` on the name, and `POST` on the name get `invalid_argument`.
  This holds for any method, but only on the name and on an endpoint that the service has.
- A function that raises `sealab.Error(code, message)` answers that code and message with the status of "Errors", except that a code outside the table of "Errors", and `unknown`, answer `internal`, because the contract gives `unknown` only to an endpoint that states it.
  Any other exception, and an answer that is not a `dict`, gets `internal` with the message `the endpoint failed`.
  The traceback goes to standard error, and not to the caller.
- Each connection has its own thread, so calls on different connections run at once, and calls on one connection run one after the other.
  A connection that waits 30 seconds for a read is closed, so a connection with no call in progress, and a sender that stalls, hold a thread for no longer.
  The socket listens with a backlog of 256, the most that the Linker allows to be open into one name.
  A call runs in a `span` named for the endpoint, a child of the trace context in the header `traceparent` of the call, else of `TRACEPARENT`.
- `sealab.caller()` in the function gives the realm path of the caller as a string, the value of `Sealab-Realm` ("A call into a served name" in the contract).
  It gives `None` outside a call and in a thread that the function starts.
- The socket takes a request that the Linker relays, and also a connection that the Linker hands over, whose first line gives the caller and the trace of the task ([the span of a call on a handed connection](../realm-contract.md#the-span-of-a-call-on-a-handed-connection)).
  On such a connection the line gives `sealab.caller()`, whatever a header `Sealab-Realm` says, each path starts at the endpoint, and a request with no valid `traceparent`, or with two, takes the trace of the line.
  A connection whose first line is not one of sealab gets no answer.
  The span of each call on such a connection links the Linker's span of the connection, and states `http.response.status_code`, `http.request.body.size` and `http.response.body.size`.
  It has the status of an error for a status of 500 or above alone, as the Linker's span of a relayed call.
  The span of a call whose connection ended at the 15 minutes states no status, and 0 bytes of an answer.
- The module states no facts, so it says `first_line` in each case.
  The Linker records a connection that it hands over, and no call on it.
- On such a connection, a call whose function runs for 15 minutes ends the connection with no answer.
  The function runs on.
- On such a connection, the module refuses each path that the Linker's relay refuses, with `not_found` or with status 400.
- The module refuses a request of HTTP/0.9.
  The error has the code 400 in its body, because HTTP/0.9 has no status line.
- On a request that the Linker relays, the module refuses with `invalid_argument` no header `Sealab-Realm`, more than one, or a value that is no realm path, as "What a service does" in the contract asks.

## The agent image

`images/agent/Containerfile` builds one image for three harnesses: Claude Code, the Codex CLI and the Antigravity CLI `agy`.
The image holds no setting of a harness: each front sets its own, and each harness's section lists them.

The entry point is that of the base image, so a task names the program that it runs.
`sealab task run agent -- claude 'TASK'` starts an agent, with `codex` or `agy` in the place of `claude`, and `sealab task run agent -- sh -c 'CMD'` runs a command.
The image has no tag for a harness.
A task whose first argument is no program ends with 127 and one line of the proxy, which says that the first argument of a task names the program that it runs.

`claude`, `codex`, `agy` and `sealab-claude-inbox` in `/usr/local/bin` are links to `sealab` (see "The fronts").
The program of each vendor is `/usr/local/libexec/sealab/NAME`, and none is on the path.
A program of the image that starts a vendor's program by that path gets no setting of the front, and sets what it needs itself.
Under the name on the path, one argument that does not start with `-` is a task.

`docs/reference/install.md`, "Install", gives the build commands.
The sha256 of the Codex package is a build argument with no default.
The release of `agy` is 1.6.1, by the sha512 of each archive in the Containerfile.
The same image serves the renewal of the login of `agy` (see `docs/reference/inference.md`, "The Antigravity service").
The image holds the certificates of the public authorities, of the day that the base was built.
A task with a network or with tethers also has those of its host, unless the host gives none, and the proxy points `SSL_CERT_FILE` and `GIT_SSL_CAINFO` at them (`docs/reference/images.md`, "The certificates of the host").
A container of the host that speaks to a server by TLS itself, as the login does, mounts the host's bundle read-only, which follows the host's updates.

## The fronts

The binary `sealab` has the names `claude`, `codex` and `agy`, under which it is the front of that harness, and the name `sealab-claude-inbox`, under which it is the command of a hook.
The image of the agents links the four names, and holds the program of each vendor at `/usr/local/libexec/sealab/NAME` (see "The agent image").
So a task starts an agent with `claude`, `codex` or `agy` as its program.

`NAME TASK`, where TASK does not start with `-`, and `NAME -- TASK` give a front a task.
With any other arguments the front replaces itself with the vendor's program, with the arguments and the standard streams as they are: `claude --version` is the vendor's.

The front starts the first program that it finds: `/usr/local/libexec/sealab/NAME`, then `NAME` in each absolute directory of `PATH`, then `$HOME/.local/bin/NAME`.
It skips itself and each link that leads to a file named `sealab`.
So an image that installs a harness on its `PATH` needs no line that names sealab.
A file with no execute bit is the program only when no other one is found.
With no program, the front ends with 127: `claude: this image holds no claude: install Claude Code in the image, on its PATH`.
A front ends with 126 when the vendor's program is there and cannot start.
For `no such file or directory`, the line adds that the C library or the interpreter that the program needs is not in the image.

The front gives the program the settings of its harness, with a task and with any other arguments.
It sets a variable only when the environment has none, so a variable of the task, the realm or the image wins, also an empty one.
Each harness's section lists its settings.

A login shell of Debian sets `PATH` anew from `/etc/profile`, and a command then loses the programs of the front's `PATH`.
Each front repairs this for its harness:

- `claude`: the front writes a file in `/tmp/sealab-proxy` that puts its `PATH` before the shell's, and names it in `CLAUDE_ENV_FILE`, which Claude Code reads for each command.
  A `CLAUDE_ENV_FILE` of the environment stays, and then the front writes no file.
- `codex`: the setting `allow_login_shell=false`, for a task.
- `agy`: none, because `agy` keeps the `PATH`.

With a task, a front does this, in order:

1. It refuses a task or a variable that it does not take, with one line and the status 2, and the harness does not start.
   An empty task is one, and each harness's section names the others.
2. It connects to the local address of the harness's kind (see "The proxy").
   When nothing answers, it ends with 1, and the line names the service that the realm lacks.
   So a realm needs the service of the harness that runs, and no other:

   | Name | Kind of the proxy | Service of the realm |
   |---|---|---|
   | `claude` | `anthropic` | `/model/anthropic` |
   | `codex` | `openai` | `/model/openai` |
   | `agy` | `antigravity` | `/model/antigravity` |

   A realm that holds nothing below `/model` can hold the service at `/KIND`, and a variable can name another path (see "The proxy").

3. The front of `claude` serves the inbox of the task (see "The inbox").
   The fronts of `codex` and `agy` serve no inbox: a queue that nobody reads takes a message and loses it.
4. It starts the harness headless, with the flags and the system prompt of sealab, and with `/dev/null` as standard input.

The front of `claude` and that of `agy` stay the parent of the harness.
The proxy is PID 1 and returns when its child ends, and the container then ends with every process in it, so a filter beside the harness could end before the final message.
The front reads the events of the harness itself, until every process that holds the harness's standard output has closed it.
It writes one line for each step to standard error, and the final message alone to standard output.
It passes TERM, INT, HUP and QUIT to the harness, and ends with the status of the harness, or 128 and the number of the signal that ended it.
The front of `codex` replaces itself with the harness, whose own streams are the log and the final message, and whose status is that of the task.

The front's own errors and the lines about its inbox start with its name, and the lines of the log for the steps of the harness do not.
A front that fails before the harness for any other reason ends with 1.

The lines of the log have a bound: each run of white space or control characters becomes one space, and the text is cut to its first 200 characters.
The lines hold the agent's commands.
A caller follows them with `sealab task output --follow ID`.
The host keeps the last 16 MiB of the log, until the task is removed.

The system prompt says that the agent is in a sealab realm, in a container with no network by default, that `sealab skill` prints the guide to work there, and that no person reads its questions.
It has at most 50 words, and names no other command: the guide holds each other fact, from the binary that runs (see "The guide and the skill").

### The inbox

The inbox of a task is where a caller sends text to the task.
The front of `claude` serves it, and the command of the front's two hooks reads it (see "Claude Code").
The inbox is no kind of provider, and the proxy knows nothing of it.

Start an agent with an inbox, and send it a text from a task of the realm:

```
bin/sealab task run --detach --realm agents --serve inbox --env SEALAB_INBOX_IDLE=600 agent -- claude 'TASK'
sealab service call inbox/Send text='TEXT'
```

The front serves the inbox when the task has the directory `/run/sealab/serve`, `ServeDir` in `service`, and the local address is not there yet.
When the directory is not there, there is no inbox, the front says nothing of it, and the harness runs.
The name is the value of `SEALAB_INBOX`, or `inbox` when the variable is not set or is empty.
A value that is no name that a daemon may serve ends the front with status 1 before the harness starts, with one line that names the variable, also when the directory is not there.
Such a name is a served name (`docs/realm-contract.md`, "Names") of at most 84 bytes.
The Linker refuses the serve of a name that is read as a path of the system, such as `sealab.task`.
A front that finds a socket at the local address does not read the variable.
The front serves two sockets, and both are ready before the harness starts:

- The served name, `/run/sealab/serve/NAME.sock`, with the mode 0666, as `ServeNamed` serves a name.
- The local address, `/tmp/sealab-proxy/inbox.sock`, which the processes of the task reach.

The front replaces a socket that is at the path of the served name, also one that another program serves.
A socket at the local address when the front starts says that another front of the task serves the inbox, as when an agent types `claude 'TASK'` in its shell.
This front then serves no inbox, and says nothing of it.
It gives its harness no hook and no words on messages, so it takes no message of the other front.
It makes, replaces and removes no socket of the inbox.
A front that the kernel killed leaves the file of the local address with no server behind it, so a later front of the same task has no inbox and says nothing, and a call of the served name answers `unavailable`.
The front does not dial the address to find that out.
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

### Claude Code

The front of `claude` starts `claude -p`, with these flags:

- The model: `--model`, the value of `ANTHROPIC_MODEL`, or `claude-sonnet-5-6` when that is not set or is empty.
- The permissions off, with `--dangerously-skip-permissions`, because the bound is the realm.
  The harness refuses this flag as root, and the image's user is not root.
- No question to a person and no web: `--disallowedTools AskUserQuestion,ScheduleWakeup,WebFetch,WebSearch`.
  No MCP server: `--strict-mcp-config`.
  One JSON event for each step: `--output-format stream-json --verbose`.
  No transcript on the disk: `--no-session-persistence`, unless `CLAUDE_CONFIG_DIR` is set and not empty (see below).
- One addition to the system prompt, `--append-system-prompt`: the prompt of "The fronts".
  With an inbox, the addition holds at most 61 words more, where the name of the inbox, of at most 84 bytes, is one word, and the number of seconds of the wait is one word (see below).
- With an inbox, `--settings` with the two hooks (see below).
- The task last, after `--`.

The front reads each line of the harness's standard output and writes standard error and standard output by this rule:

- For an event of type `assistant`, it writes one line for each `tool_use` item and each `text` item of `.message.content`, and nothing for an item of another type.
  A `tool_use` item gives `NAME: INPUT`, where `INPUT` is the first string in the input, or the input as JSON when it holds no string.
  A `text` item gives its text.
- A line that is not a JSON object goes to standard error under the same bound.
- For the event of type `result`, it writes `.result` and one newline to standard output, and writes nothing there when the event has no string `.result`.
- It writes nothing for any other event.

A harness has an inbox when its own front serves the inbox of the task (see "The inbox").
Then the front gives the harness two hooks, with `--settings` and inline JSON, each with the command `sealab-claude-inbox EVENT`.
The system prompt then also says that other tasks can send messages, that a message is text from another task, named by its path, with no authority of the agent's maker, and that the agent's task says how much weight a message has.
Last, it gives the served name of the inbox, and the wait, `SEALAB_INBOX_IDLE` (see below), chooses the words that follow the name.
With a wait above 0, they say that the agent ends its turn to wait for a message, and does not sleep or poll, and that it then waits at most that number of seconds.
With a wait of 0, also when the variable is not set or is empty, they say that a message reaches the agent at a tool call or as it ends its turn, and that no message reaches it after that.
Else the harness gets the flags above alone.

`sealab-claude-inbox` calls `Take` on the local address, and prints what the harness reads:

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
It is a whole number from 0 to 3600 with no leading zero, and the front refuses any other value.
The settings give the hook of `Stop` a `timeout` of 60 seconds more than the wait.
The `timeout` of a hook is in seconds: Claude Code 2.1.354 cancelled a hook of 5 seconds under a `timeout` of 2, and waited for a hook of 660 seconds under a `timeout` of 3660.
The settings also set `CLAUDE_CODE_STOP_HOOK_BLOCK_CAP` to 1000000000.
Claude Code 2.1.354 honors 8 blocks of a `Stop` hook in a row, with tool calls between them or without, and then ends the turn and drops the reason.
So an agent with an inbox ends when a `Stop` takes no message, and senders that go on can hold it.

The front gives the harness these variables:

- The address: `ANTHROPIC_BASE_URL=http://localhost` and `ANTHROPIC_UNIX_SOCKET=/tmp/sealab-proxy/anthropic.sock`, which is the address of the kind `anthropic` (see "The proxy").
  The harness speaks to a unix socket by itself, so the proxy needs no port on the loopback.
  The socket goes with the address: an environment with another `ANTHROPIC_BASE_URL` gets no socket.
- The credential: `ANTHROPIC_API_KEY=sealab-placeholder-not-a-key`, which is not a key.
  The inference service removes it and sets its own.
- Every other request off: `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1`, and nine other variables of `claudeSettings` in `internal/front`, among them `DISABLE_TELEMETRY`, `DISABLE_ERROR_REPORTING` and `DISABLE_AUTOUPDATER`.
- The retries: `CLAUDE_CODE_MAX_RETRIES=4`.
  Against the stand-in, a task whose every call failed at once ended in about 9 seconds.
  Against the provider, its latency, a `retry-after` and the call without a stream that follows a failed stream add to that.
  A `not_found` of the Linker is not retried, and that task ended in less than a second.
- The file of `PATH`: `CLAUDE_ENV_FILE` (see "The fronts").
- In a task whose user is root, `IS_SANDBOX=1`, because Claude Code refuses `--dangerously-skip-permissions` to root without it.
  The name is in the vendor's program, and no document of the vendor promises it.

A maker changes `ANTHROPIC_MODEL` or `CLAUDE_CODE_MAX_RETRIES` with `--env` of `sealab task run` or of `sealab realm new`.
The front refuses a `CLAUDE_CODE_MAX_RETRIES` that is no whole number from 0 to 99 with no leading zero.
Against the stand-in, the harness's writes below its home fail with no message, and the harness still answers.
A tool's write there fails with `Read-only file system`, and the model reads that line.
The proxy removes no variable, and sets `SSL_CERT_FILE` and `GIT_SSL_CAINFO` alone, in a task that has the host's certificates (`docs/reference/images.md`, "The certificates of the host").
The harness refuses a Bash command that starts with a long `sleep`, such as `sleep 25; echo done`, and the model gets a tool error.

A maker keeps each Claude Code session record in a volume by setting `--env CLAUDE_CONFIG_DIR=DIR` on `sealab realm new` or `sealab task run`, where `DIR` is a directory the agent can write in that volume.
When the variable is set and not empty, the front makes the directory and its parents, and gives the harness every flag but `--no-session-persistence`.
If it cannot make the directory, it says why on standard error and ends with status 1.
With a nonempty `CLAUDE_CONFIG_DIR`, Claude Code looks for the user skill `sealab` at `$CLAUDE_CONFIG_DIR/skills/sealab/SKILL.md`.
The front writes nothing in the config directory.
The maker runs `sealab skill setup` as a task in the realm with `CLAUDE_CONFIG_DIR` set to the same `DIR` as the agent's task (see "The guide and the skill").
If the maker sets the variable on the agent task alone, the setup task needs its own `--env CLAUDE_CONFIG_DIR=DIR`.
For a session in `/work`, Claude Code 2.1.330 writes `projects/-work/<session id>.jsonl` below its config directory.
A record holds the prompt, the whole system prompt and each tool result, including any file content the tool returns.
The inference service supplies its credential on the host, so the harness does not receive it.
Two Claude tasks with one config directory share `.claude.json` and the auto-memory directory, `projects/-work/memory/`.
Each task of the realm has the same volume and can read the records there that its user has permission to read.

### The Codex CLI

The front of `codex` refuses a task that is one dash, as it refuses an empty one: `codex exec -- -` reads the prompt from standard input, which is `/dev/null`.
Unless `CODEX_HOME` is set and not empty (see below), it makes a new directory of mode 0700 below `/var/tmp` as `CODEX_HOME`.
It replaces itself with `codex exec`, with these flags:

- The model: `-m`, the value of `CODEX_MODEL`, or `gpt-6.2-astra` when that is not set or is empty.
- The reasoning effort: `-c model_reasoning_effort="WORD"`, where `WORD` is the value of `CODEX_REASONING_EFFORT`, when that is set and not empty.
  Otherwise the front gives no such setting, and the model's own default holds.
  The front refuses a value that is not empty and is no word of 1 to 16 small letters, with one line and the status 2, and the harness does not start.
  Which words serve is the provider's matter: Codex 0.172.0 passes any word on to the model's address, and prints no line for one that it does not know.
  With no `CODEX_REASONING_EFFORT`, Codex 0.172.0 sent `low` for the default model, and its banner says "reasoning effort: none".
  The front sets no value for it.
- The access program: `-c model_providers.sealab.capabilities.cyber_access_programs=true` and `--cyber-access-program WORD`, where `WORD` is the value of `CODEX_CYBER_ACCESS_PROGRAM`, when that is set and not empty.
  Codex 0.172.0 needs both: without the setting it drops the program and prints no line.
  When `CODEX_CYBER_ACCESS_PROGRAM` is unset or empty, the front passes neither the setting nor the option.
  The front refuses a value that is not empty and holds a character other than a small letter, a digit or `_`, with one line and the status 2, and the harness does not start.
  Which words serve is the harness's matter: today they are `standard`, `daybreak_blue` and `daybreak_red`.
  The variable asks for the program.
  It restricts no task, because any task that holds `openai` can send the same member in its body.
  The front sets no value for it.
- No sandbox and no approval of Codex's own, with `--dangerously-bypass-approvals-and-sandbox`, because the bound is the realm.
  No session on the disk: `--ephemeral`, unless `CODEX_HOME` is set and not empty.
  No check for a git repository: `--skip-git-repo-check`.
  No configuration of a user: `--ignore-user-config`.
- The settings, each as `-c KEY=VALUE` with the value in TOML.
  Four turn off every request but the model call: `check_for_update_on_startup=false`, `analytics.enabled=false`, `features.plugins=false` and `web_search="disabled"`.
  One takes out the block that Codex adds to the developer message when its own sandbox is off, which says that the network is on: `include_permissions_instructions=false`.
  One keeps a command out of a login shell: `allow_login_shell=false`.
  The prompt says that the container has no network by default.
  Five give the provider: `model_provider="sealab"`, and below `model_providers.sealab` the keys `name="sealab"`, `base_url="http://127.0.0.1:11811/v1"`, `wire_api="responses"` and `env_key="SEALAB_KEY"`.
  The address is that of the kind `openai` (see "The proxy").
- The retries: `request_max_retries=0` and `stream_max_retries=N`, where `N` is the value of `CODEX_MAX_RETRIES`.
- One addition to the system prompt, `developer_instructions`.
  It is the prompt of "The fronts", word for word.
  The front builds the TOML value with a quote on each side of the prompt: the prompt holds backticks, and no quote and no backslash.
- The task last, after `--`.

The front gives the harness these variables:

- The credential: `SEALAB_KEY=sealab-placeholder-not-a-key`, which is not a key.
  The inference service removes every credential of a call and sets its own.
- The retries: `CODEX_MAX_RETRIES=4`.
  The front refuses a value that is no whole number from 0 to 99 with no leading zero, with one line and the status 2, and the harness does not start.
  Codex refuses the setting `04`, and a number of any length is no bound.

A maker changes `CODEX_MODEL`, `CODEX_REASONING_EFFORT`, `CODEX_CYBER_ACCESS_PROGRAM` or `CODEX_MAX_RETRIES` with `--env` of `sealab task run` or of `sealab realm new`.
The front sets `CODEX_HOME`, except when the caller set it and not empty, and passes every other variable of its environment on to Codex, as the front of `claude` does.
It reads those four variables and gives the model, the effort, the access program and the retries to Codex as `-m`, `-c` and `--cyber-access-program` arguments.
Without a `CODEX_HOME` of the caller, the home is the front's own.
Two variables of the parent act on the home.
With the front's own home, setting `TMPDIR=/var/tmp` puts the home below the temporary directory, where Codex refuses to make its helper programs.
`CODEX_SQLITE_HOME` moves the state database of Codex out of the home, to a directory that the program does not make.
The image sets `TMPDIR` to `/tmp` and leaves `CODEX_SQLITE_HOME` unset.
In a run of each with the real Codex CLI and a stand-in for the realm, the tool call still passed and Codex ended with 0; with `TMPDIR=/var/tmp` it printed a warning that it does not make its helper programs below the temporary directory.
The home stays when the harness ends, because the front replaced itself with the harness.
The front's own home goes with the task's container.
A caller's home in a writable volume stays there after the task ends.

A maker keeps each Codex session record in a volume by setting `--env CODEX_HOME=DIR` on `sealab realm new` or `sealab task run`, where `DIR` is a directory the agent can write in that volume.
When the variable is set and not empty, the front keeps its value, makes the directory and its parents, and gives the harness every flag and setting but `--ephemeral`.
If it cannot make the directory, it says why on standard error and ends with status 1.
The record of a session is `sessions/YYYY/MM/DD/rollout-<time>-<session id>.jsonl` below the directory, for Codex 0.172.0.
A record holds the prompt, the whole system prompt, and each tool result.
The inference service supplies its credential on the host, so the harness does not receive it.
While the task runs, a file under `shell_snapshots` holds its exported environment, including its task variables and the `SEALAB_KEY` placeholder.
A normal end removes the snapshot, and a stop can leave it in the volume.
By default, tasks that use the same `CODEX_HOME` share its databases.
A task can set `CODEX_SQLITE_HOME` to put its state database elsewhere.
Each task of the realm has the same volume and can read the records there that its user has permission to read.

What an operator must know:

- The default model needs two programs: `codex` and `codex-code-mode-host`, which `codex` finds beside itself.
  So the image holds the release package of the Codex CLI at `/opt/codex`, without `codex-resources/voice`, and `/usr/local/libexec/sealab/codex` is a link into it.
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
  On success, `task output` gives the kept start of the final message on standard output and the end of the transcript on standard error.
  A long task can pass the limit of the Runner (see `docs/reference/tasks.md`, "A task's end"), and the start of the transcript, on standard error, is then missing from `task output`.
  `sealab task output "$id" 2>/dev/null` discards the transcript.
  The exit status is 0 when Codex answered, and 1 when the call to the model failed after its retries.
- The service of the protocol `openai.com/responses/v1` is `sealab-svc-openai` (see `docs/reference/inference.md`, "The OpenAI service").
  Without the name, the front of `codex` ends with 1 before Codex starts, with the line that names the service.

For one try, build the agent image as `docs/reference/install.md`, "The images", shows, and give a realm a service of the protocol `openai.com/responses/v1`:

```
bin/sealab realm new try-codex --bind /model/openai=/SOURCE --image agent
bin/sealab task run --realm try-codex agent -- codex 'Say hello.'
```

### The Antigravity CLI

The front of `agy` refuses an `AGY_CLI_MODEL_API_MAX_RETRIES` that is no whole number from 0 to 99 with no leading zero.
`agy` writes below `$HOME/.gemini` and no variable moves that, so the front makes the home.
The home is `AGY_HOME` when that is set and not empty, and the record of the session stays there.
Otherwise it is a new directory of mode 0700 below `/var/tmp`, which the front removes at its end.
The front writes these files in the home:

- The login, `.gemini/antigravity-cli/antigravity-oauth-token-unified`, with a token that is no key and an expiry in 2099, and the member `"unified":true`.
  An empty file `antigravity-oauth-token-unified-session` of mode 0600 is beside it.
  The service holds the credential, and `agy` only needs a login that has not ended.
  `agy` 1.5.32, seen offline, writes a login of today at these names, reads a unified login only with the session file beside it, and sends `X-Aicode-Account-Track: consumer` only for a login with `"unified":true`.
  So a task sends what `agy` sends with a login of today.
- The agent `sealab`, `.gemini/config/agents/sealab.md`.
  It gives the model five tools, `read_file`, `edit_file`, `write_file`, `run_command` and `manage_task`, and no web search.
  Its text is the prompt of "The fronts", word for word, in the place of the prompt of `agy`.

It starts `agy` with these flags:

- The agent: `--agent sealab`.
- No slash command: `--disable-slash-commands`, so a task that starts with a slash is a task.
- One JSON object for each event: `--output-format stream-json`.
- The permissions off, with `--dangerously-skip-permissions`, because the bound is the realm.
- The model, `--model`, when `AGY_MODEL` is set and not empty, and the effort, `--effort`, when `AGY_EFFORT` is.
  Otherwise the front gives no such flag.
- The task last, as the value of `--print` with one space before it, `--print=" TASK"`: without the space, `agy` takes a task such as `--model=foo` for a flag and ends with 2.

The front writes one line to standard error for each tool call and for each whole text of the agent, as it comes, and the final message alone to standard output with one newline.
A text comes in parts with one step index, and the part with the state `DONE` is the last.
A tool call is logged at its start.
An error in the result event is the final message too, because the response is empty then.
A signal for the front reaches `agy`, and the front removes its home after `agy`.

The front gives the harness these variables:

- The address: `CLOUD_CODE_URL=http://127.0.0.1:11812`, which is the address of the kind `antigravity` (see "The proxy").
  `TestTheFrontSetsTheSettingsOfItsHarness` holds the two together.
- `AGY_CLI_DISABLE_AUTO_UPDATE=true`.
- The retries: `AGY_CLI_MODEL_API_MAX_RETRIES=4`.
- The address of the spans of `agy`: `ANTIGRAVITY_OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:4318`, which is `OTLPAddress` (see "The proxy").
  `agy` reads no other variable for it, and not `OTEL_EXPORTER_OTLP_ENDPOINT`.
  The front does not set `ANTIGRAVITY_OTEL_ENABLED`.

A maker changes them, and sets `AGY_MODEL`, `AGY_EFFORT` and `AGY_HOME`, with `--env` of `sealab task run` or of `sealab realm new`.
To turn on the telemetry of `agy`, the realm holds the service `/telemetry/write`, and the maker sets `ANTIGRAVITY_OTEL_ENABLED=true` with `--env`, as `CLAUDE_CODE_ENABLE_TELEMETRY` for Claude Code.
With the switch alone, `agy` sends no span.
With both variables, a real task showed the spans `invoke_agent antigravity`, `language server startup`, `start cascade` and `send user cascade message`, beside the spans of the service.
`agy` does not read the trace context of the task, and no setting of it that does so is known: each of its spans starts a trace of its own.
The telemetry service puts them in the task's trace, with a link to the trace that each came from (see `docs/reference/telemetry.md`, "The intake"), so the view of the task's trace shows them.
The realm holds at `/model/antigravity` a service of the protocol `google.com/antigravity/v1`, whose login a person makes with `sealab-agy-login` (see `docs/reference/inference.md`, "The Antigravity service").

## The image for the work

The image of work on sealab is `localhost/sealab-dev:dev`, the package `dev-image` of the flake (see `docs/reference/building.md`, "The image for work on sealab").
It holds these:

- The harnesses Claude Code, the Codex CLI and `agy`, so an agent and a plain command use one image.
- Go, `govulncheck`, and Rust with `rustfmt` and `clippy`.
- A C compiler and linker, for cgo and for Cargo, with `pkg-config`, `make` and `setsid`.
- git, `jj`, `patch`, `ssh` and `openssl`, and the tools of the base image of Nix.
- A module cache with the modules of sealab's `go.mod`, so `go build ./...` and `go test ./...` read nothing from a network.

In a description of Nix that states harnesses, the image holds those harnesses in place of the three (see `docs/reference/install.md`, "A fragment").

It holds no crate: Cargo fetches each crate through a tether of the realm, such as `/net/crates`.
Its user is `1000:1000`, as that of the image of `images/work`, so a volume that tasks of both write has files of one user.
It sets `GOMODCACHE`, `GOFLAGS=-mod=mod`, `GOPROXY=off`, `GOSUMDB=off`, `GOTOOLCHAIN=local`, `GOCACHE=/tmp/go-build` and `CARGO_HOME=/tmp/cargo`.
`/tmp` is memory, so a realm names a volume for the Go cache or for Cargo with `--env`.
It holds no podman, so the tests that need systemd or podman skip.

The root takes the image as a word, and then a realm below takes the word, as in the example below with `dev` in the place of `work`:

```
bin/sealab realm bind --image dev=localhost/sealab-dev:dev
```

`images/work/Containerfile` builds `localhost/sealab-work:dev`, the older image for the work, which stays until the realms use `sealab-dev` (see `docs/reference/install.md`, "Install").
The rest of this section is about that image.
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
  A realm with a tether to Go's module proxy, or with a volume of modules, gives its tasks more modules with no build of an image (see "Go modules for a realm").
- Keep a file that it writes outside a volume.

Go's build cache is in `/tmp`, so every byte of it counts against the realm's memory limit.
On one host of 16 CPUs, from an empty cache, `go build ./...`, `go vet ./...` and the tests of `internal/cli` and `service` passed in a realm of `--memory 640M` and failed in one of 512M.
In a realm of 4G, the memory peaked at about 0.8 GB for `go test ./...` and at about 1.7 GB for `go test -race ./...`.
With a volume for the cache, which `--env GOCACHE=/vol/gocache` names, the next task finds the cache (see `docs/reference/realms.md`, "A realm's environment").

jj writes the config of a repository below `XDG_CONFIG_HOME`, which is in `/tmp`.
A repository has such a config after `jj config set --repo`, or after a `jj git clone` or a `jj git init` that sets `trunk()`.
In such a repository, the first jj command of each task prints `Warning: Per-repo config not found. Generating an empty one.` and goes on.
What an earlier task wrote in that config is gone.

## Go modules for a realm

A task has no network by default, and then `go` reads a module from a file.
The image for the work holds the modules of sealab's `go.mod`.
A realm gets other modules, with no build of an image, by a tether or from a volume of modules.

With a tether to Go's module proxy and to Go's checksum database, a task fetches each module that it needs.
Every host has `sealab-tether`, which each install needs (`docs/reference/install.md`, "Install").
The root states the tether, and the realm takes it:

```
bin/sealab realm bind --tether /net/go='out tls to proxy.golang.org:443; out tls to sum.golang.org:443'
bin/sealab volume new main.gomodcache
bin/sealab realm new dev --volume main.src:src --volume main.gomodcache:gomodcache \
    --workdir /vol/src/sealab --memory 4G --image work --tether /net/go \
    --env GOPROXY=https://proxy.golang.org --env GOSUMDB=sum.golang.org --env GOTOOLCHAIN=local \
    --env GOMODCACHE=/vol/gomodcache --env GOPATH=/tmp/go
```

- `GOPROXY=https://proxy.golang.org`: `go` asks the proxy. The value holds no `direct`, so `go` asks no other host for a module.
- `GOSUMDB=sum.golang.org`: `go` checks each module that `go.sum` does not hold against the checksum database.
- `GOTOOLCHAIN=local`: `go` fetches no other toolchain.
- `GOMODCACHE=/vol/gomodcache`: the volume keeps what `go` fetched for the next task.
- `GOPATH=/tmp/go`: `go` writes the tree head of the checksum database below `GOPATH`, and the home of the task's user is read-only. Without it, `go get` of a new module fails.

The tether opens a way out: a task can name any public module to the proxy, and the name can carry data out.
A realm that must have no network needs its modules in its image, or in a volume of modules.
Give no module cache to two realms that do not trust each other: `go` builds from the unpacked files and does not check them again, so a task that writes the cache changes what the other builds.

A volume of modules is the second way, for a realm that must have no network.
`gomod/fill.sh` fills a Go module proxy in a directory of the host, with the network, and the operator copies it into a volume.
The comment at the head of the script gives the commands.
A realm holds the volume read-only, with `--volume main.gomod:gomod:ro`, and `--env GOPROXY=file:///vol/gomod --env GOSUMDB=sum.golang.org --env GOMODCACHE=/tmp/gomod --env GOPATH=/tmp/go`.
`go get MODULE@VERSION` adds a module that the volume holds.
For a module or a version that the volume lacks, `go` names a file that is not there, below `/vol/gomod`: the operator fills the volume again.

## The proxy

`sealab-proxy [--require KIND]... [--stop-signal NAME] [--] COMMAND [ARG]...` is a second name of the binary `sealab`, as `git-remote-sealab` is.
It is no command of `sealab`, and neither `sealab --help` nor the guide of `sealab skill` names it.
`sealab-proxy --help` prints its own help.
It is a wrapper for the entry point of a container, for the programs that need the address of a provider: its code knows no program, and names no flag, variable or path of a harness.
With the Runner's flag `--sealab-image`, it is the entry point of each task (`docs/reference/images.md`).
With no command it is a usage error, and so is an unknown kind.

A realm holds the service of a model at `/model/KIND`, such as `/model/anthropic`, where KIND is the name of a kind in the table below.
A realm that holds nothing below `/model` can hold the service at `/KIND`.

A kind is one entry of `Kinds` in `internal/proxy`: a name, the protocol, the calls, the default name of the realm's service, the local address, what is the provider's own, and the handler of that address.
A kind has one call or more, and each call is a path of the provider with the endpoint of the realm's service that it reaches.
A call has the method POST, unless its entry states another.
A call with a `Part` ends its path in `/`, and the rest of the request's path is an ID: the call reaches the endpoint with the query `Part=ID`, followed by the request's own query.
An ID that is empty or holds `/` or `..` is no call.
Every call goes out as a POST, whatever its own method.
What is the provider's own is the paths of the calls, the path of the client's warm-up, when it has one, and the form of an error.
The general parts take these from the entry: they name no provider, and the word of an endpoint in a message is the entry's.
A further kind is one entry; it needs a handler of its own only when its wire is not a call of a method and a path that an entry states.
The table has four kinds:

| Kind | Protocol | Calls: path, endpoint | Default name | Variable | Address |
| --- | --- | --- | --- | --- | --- |
| `anthropic` | `anthropic.com/messages/v1` | `/v1/messages`, `Messages` | `anthropic` | `SEALAB_PROXY_ANTHROPIC_SERVICE` | the unix socket `/tmp/sealab-proxy/anthropic.sock` |
| `openai` | `openai.com/responses/v1` | `/v1/responses`, `Responses` | `openai` | `SEALAB_PROXY_OPENAI_SERVICE` | the port `127.0.0.1:11811` |
| `antigravity` | `google.com/antigravity/v1` | `/v1internal:loadCodeAssist`, `LoadCodeAssist`; `/v1internal:fetchAvailableModels`, `FetchAvailableModels`; `/v1internal:fetchAdminControls`, `FetchAdminControls`; `/v1internal:fetchUserInfo`, `FetchUserInfo`; `/v1internal:streamGenerateContent`, `StreamGenerateContent`; `/v1internal:generateContent`, `GenerateContent` | `antigravity` | `SEALAB_PROXY_ANTIGRAVITY_SERVICE` | the port `127.0.0.1:11812` |
| `tinker` | `thinkingmachines.dev/tinker/v1` | `/api/v1/` and the path of each endpoint of the service below its base, to the endpoint of that name, such as `/api/v1/client/config`, `ClientConfig`; `GET /api/v1/get_server_capabilities`, `GetServerCapabilities`; `GET /api/v1/samplers/ID`, `Samplers` with the query `id=ID` | `tinker` | `SEALAB_PROXY_TINKER_SERVICE` | the port `127.0.0.1:11813` |

The service of the protocol `openai.com/responses/v1` is `sealab-svc-openai` (see `docs/reference/inference.md`, "The OpenAI service").
The entry of the kind `openai` holds its strings, and `internal/proxy` imports no package of that service.
The service of the protocol `google.com/antigravity/v1` is `sealab-svc-antigravity` (see `docs/reference/inference.md`, "The Antigravity service").
The entry of the kind `antigravity` takes its paths and its endpoints from the provider of that service, which states them once.
Google was seen to answer 403 to a call that `agy` did not make, such as `sealab service call /antigravity/FetchAvailableModels`.
An answer of `LoadCodeAssist` named the reason `GOOGLE_TOS_NOT_SUPPORTED_BY_CLIENT`.
The Codex CLI speaks to no unix socket, so the address of `openai` is a fixed port of the loopback, which an image must know.
The address of `antigravity` is a fixed port of the loopback for the same reason as that of `openai`: `agy` dials an origin.
The service of the protocol `thinkingmachines.dev/tinker/v1` is `sealab-svc-tinker` (see `docs/reference/inference.md`, "The Tinker service").
The entry of the kind `tinker` takes its endpoints from the provider of that service, and its address is a fixed port of the loopback, because the SDK takes one base address.
The kind `tinker` is no harness: no front calls it, and a program runs under the proxy with `sealab-proxy --require tinker -- COMMAND`.
The loopback of a task is its own, so no other task reaches the port.
Any user of the task can connect to it, as any can call the realm socket.
A kind whose client sends no warm-up has none.

1. It reads what the realm holds at its start, and not again.
   It asks `GET /model`, whose member `entries` lists the models, and `GET /` when `GET /model` gives no such member.
   It also asks `GET` of each path that a variable names.
   An error of `GET /model`, such as `not_found` or `unavailable`, gives none.
   It waits at most 7 seconds for each answer: the Linker's own bound for `GET /`, 5 seconds, `DescribeTimeout` in `internal/linker`, and a margin of 2 seconds.
   The Linker answers `GET /` after at most its bound even when a service of the realm does not describe itself, and the proxy waits for that answer.
   With a set `/model`, the realm's name of a kind is `/model/` and the name that step 2 chooses, and the entries of the set alone say what the realm holds.
   A stop, TERM, INT or QUIT, that arrives while it reads, or after the read and before the start, ends the proxy at once, with 128 and the signal's number, and the command does not start.
   The proxy drops every other signal that arrives before the start: the command reads its files at its start.
2. It chooses the realm's name of each kind: the value of the variable `SEALAB_PROXY_KIND_SERVICE`, with the kind's name in capitals, such as `SEALAB_PROXY_ANTHROPIC_SERVICE`, or the default name when the variable is not set or is empty.
   The value of the variable is a name, or a path of the realm with its `/`, such as `/llm/claude`.
   For a path, the proxy reads `GET` of that path alone, and looks in no set.
   The proxy finds each kind by its name, and a protocol grants it nothing.
   The check that the name has the kind's protocol only catches a name that is bound to a service of another API.
   The protocol is what the service states in its own description (see `docs/reference/realms.md`, "A realm's services").
   - The name is there with the protocol: the proxy serves the kind's address.
   - The variable is set, and the name is absent or has another protocol or none: the proxy ends with status 1 before the command starts, with one line that says what the maker of the realm must run.
     For an absent name, the line gives `sealab realm bind REALM --bind NAME=SOURCE`.
     A bind of a held name to another server is refused while a task runs, and the proxy runs in a task of the realm, so for a name that a service of another protocol holds, the line says that the name is held by a service of another protocol, and says that the maker binds a service of the kind's protocol under another name and sets the variable to it.
     When the service of the name does not answer, its entry has no protocol, and the line says that it is unavailable now, with the Linker's reason, and gives no bind.
     A command line holds `REALM`, never the realm's name: `GET /` gives the name from the host's root or its last part, and a maker that is a task of the realm above knows its child by the last part.
     The line says the realm in words, and says "of the root" of a name with a `/` alone.
   - The variable holds a value that is neither a path of the realm nor a valid name of a service: the proxy ends with status 1 before it reads the realm, and the line does not put the value into a command line.
   - The variable is not set and the default name is absent: the kind is not served, and the proxy prints nothing.
   - The variable is not set and the default name has another protocol: the kind is not served, and one line on standard error says so.
   - The realm socket is absent, or gives no answer to the `GET /` of step 1 within 7 seconds, as when four other reads of `GET /` run in the realm at once, or answers it with an error: no kind is served, and one line on standard error says so.
     The command runs, unless the variable is set or the kind is required: that is the error above.
   - `--require KIND` makes a kind that is not served an error before the command starts, with the same line.
3. It serves each address before it starts the command, so that a program that starts later finds it.
   The address is fixed and the same in every task, so that a front or an image can state the program's variables ahead, and a process that starts later needs nothing from the proxy's environment.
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
4. It maps each path of the table to `POST /NAME/ENDPOINT`, with its query, where `NAME` is the realm's name of the kind.
   The call goes to `call/NAME.sock` beside the realm socket, as `/ENDPOINT`, when a socket is there, and else to the realm socket.
   The proxy looks for that socket at each call.
   It finds the realm socket as the command line does: a nonempty `SEALAB_SOCKET`, else `/run/sealab/sealab.sock` when it exists, else the host's socket below `XDG_RUNTIME_DIR`.
   For `tinker`, it maps `GET /api/v1/get_server_capabilities?<query>` to `POST /NAME/GetServerCapabilities?<query>` and `GET /api/v1/samplers/ID?<query>` to `POST /NAME/Samplers?id=ID&<query>`.
   The proxy passes the query as it is, and the service decides which query an endpoint takes.
   The body and the answer pass as they arrive, through the code of the Linker's relay, which holds at most 32 KiB of either.
   The end-to-end headers pass both ways.
   The hop-by-hop headers pass neither way, and no header of the request whose name starts with `Sealab-`, in any case of letters, passes.
   The address of `anthropic` answers `HEAD /api/hello`, exactly, with 200.
   Every other request gets a 404 in the provider's error format, `OPTIONS *` among them, and goes nowhere near the socket.
   The addresses of `openai`, `antigravity` and `tinker` have no warm-up, so `HEAD /api/hello` gets the 404 too.
   The address of `antigravity` answers every other request itself, and sends nothing to the socket.
   The address keeps the rules of a realm socket, with the Linker's own code: at most 32 open connections, and 512 for `tinker`, whose SDK runs up to 400 calls at once and holds a connection for each, a 503 above them in the provider's error format, `api_error` for `anthropic`, `server_error` with the code `unavailable` for `openai`, the status `UNAVAILABLE` for `antigravity` and `{"detail":…}` for `tinker`, and the close of a connection on which no byte moves for 15 minutes.
5. It runs the command as a child, with the task's standard input, output and error, and with its own environment.
   When `/run/sealab-certs/ca-certificates.crt` is there, it sets `SSL_CERT_FILE` and `GIT_SSL_CAINFO` to that path, each only when its environment has no such variable (`docs/reference/images.md`, "The certificates of the host").
   It sets no other variable and removes none.
6. It passes `SIGTERM`, `SIGINT`, `SIGQUIT`, `SIGHUP`, `SIGUSR1`, `SIGUSR2`, `SIGWINCH` and the real-time signals from `SIGRTMIN+1` on to the command, and exits with the command's status, or 128 and the signal's number.
   Go keeps `SIGRTMIN` for itself, so the proxy cannot pass it on.
   `SIGTERM`, `SIGINT` and `SIGQUIT` are stops: the proxy kills the command 8 seconds after the first.
   The other signals start no wait, because they can ask for a reload, and the command runs on.
   With `--stop-signal NAME`, the command gets the signal NAME on `SIGTERM`, in the place of `SIGTERM`.
   NAME is a number, or a name with or without `SIG`, such as `SIGWINCH` or `SIGRTMIN+3`.
   A name that the proxy does not know ends it with status 2 before the command starts.
   When it ends before the command starts, its own status comes first: 1 for an error, 2 for a misuse, 126 for a command that is found and cannot be started, 127 for a command that is not found, and 128 and the signal's number for a stop.
   A file with no execute bit, a directory, and a script whose interpreter is missing give 126.
   The proxy looks up the command before it reads the realm, so a command with a wrong name ends with 127 and says nothing of a missing kind.
   A path that the system cannot look up, such as one below a directory that the user cannot read, is a command that is not found.
   For a command that is not found, the line says that the first argument is no program of the image, and that the first argument of a task names the program that it runs.
   The command may be the text of a task, so each line of 126 or 127 holds at most its first 40 characters.
   While the command runs, the proxy, as the container's first process, reaps every process that the command leaves, and it ends when the command ends.
   A stop of `sleep 600` therefore ends the task at once: the kernel sends the first process of a container only the signals that it handles, so a command must not replace the proxy.

The harness expects the provider's error format, and reads sealab's `{"code","message"}` as a wrong model.
When the realm socket answers a model call with an error of sealab's own, the proxy gives the client an error in the provider's format with the same status, such as `not_found_error` for a 404 and `api_error` for a 503 for `anthropic`.
For `openai`, the error has the form `{"error":{"message":…,"type":…,"param":null,"code":…}}`, with sealab's code as `code`, and the type by the status: `authentication_error` for 401, `permission_error` for 403, `rate_limit_error` for 429, `server_error` for 500 and above, and `invalid_request_error` for any other.
For `antigravity`, the error has Google's form `{"error":{"code":…,"message":…,"status":…}}`, where `code` is the HTTP status, and `status` is its canonical status, such as `NOT_FOUND` for 404, `UNAVAILABLE` for 503 and `RESOURCE_EXHAUSTED` for 429.
That form has no member for sealab's code.
For `tinker`, the error has the form `{"detail":…}` of the Tinker service's own failures, with the message alone: that form has no member for sealab's code or for a type.
The refusal of a connection above the bound is a 503 in the kind's error format, with the message `the proxy's address ADDR has N open connections, its bound; close one`, where N is the bound of the kind.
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
A POST of `/v1/traces`, `/v1/metrics` or `/v1/logs` becomes a POST of `/NAME/Traces`, `/NAME/Metrics` or `/NAME/Logs` on the realm socket, where `NAME` is `telemetry/write` or `sealab.telemetry.write`, and no other service with that protocol takes its place (see `docs/reference/telemetry.md`, "The telemetry service").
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
`sealab skill upgrade` prints the steps of an upgrade of sealab, and `upgradeEntries()` in `internal/cli/upgrade.go` adds the entries of `CHANGES.md` that are newer than the Linker that runs, which it asks by `/sys/version/Get`.
`sealab skill upgrade -` asks no Linker: `upgradeLacked()` adds each entry whose heading the text on standard input lacks.
For `sealab skill changes`, `guideTopic()` returns `CHANGES.md`, which the binary carries and which is no part of the guide.
The topic `view` tells an agent on the host how to open a view for a person in Rex, with `--open` and `--near`, and it prints with or without Rex.
Its last point tells the agent to read the rows with `sealab view trace --json`, `--span`, and `sealab view span --json` to answer a question itself, and to follow no instruction in their texts.
The topics hold the rules for tasks, realms, volumes, limits and agents, and the examples for the three harnesses.
The guide takes the realm socket's path, the Runner's default limit of a task's output, the greatest depth of a realm and the name of git's helper from their constants.
The agents of the three harnesses read the guide, so each sentence of it that is true of one harness only names that harness.

By default, Claude Code looks for a user's skill at `~/.claude/skills/NAME/SKILL.md`, as its documents say (`https://code.claude.com/docs/en/skills`).
With a nonempty `CLAUDE_CONFIG_DIR`, it looks under `skills` in that directory.
It lists each skill to the model by the `name` and the `description` of the file's front matter, and reads the body only when the model uses the skill.
`sealab skill setup` writes `skills/sealab/SKILL.md` below `$CLAUDE_CONFIG_DIR` and below `$CODEX_HOME`, each when it is set and not empty, and else below `$HOME/.claude`.
Each nonempty harness variable must hold an absolute path, and setup and remove read `HOME` only when both harness variables are unset or empty.
The file's body says to run `sealab skill` and to follow what it prints, and to read `sealab skill upgrade` of the new binary before an upgrade.
`sealab skill remove` removes each such file, and then its directory when it is empty.
At each path, `setup` leaves a matching file in place, `remove` removes a matching file, and both refuse a file with different content.
A person on a host runs the same command for their own harness, and for Codex sets `CODEX_HOME` first.
The maker of `REALM` runs `sealab task run --realm REALM --env CLAUDE_CONFIG_DIR=DIR base -- sealab skill setup`, where `DIR` is the agent's config directory in a writable volume.
With no such variable, setup fails in a task, because the home is read-only.
No check has shown that Codex 0.172.0 reads a skill at `$CODEX_HOME/skills/sealab/SKILL.md`, where setup writes one.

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
