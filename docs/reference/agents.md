# The agent

An agent runs in a realm as a task using the agent image (here `localhost/sealab-agent:dev` under the word `agent`), naming the harness (here `claude`) with the agent's task as its single argument (see "The agent image"):

```
bin/sealab realm new agents --bind /s/messages=/main.anthropic --bind /sys/service --bind /sys/task \
    --image agent --image base
bin/sealab task run --realm agents agent -- claude \
  'List what this realm holds, and say what you found.'
```

The root has the words `agent` and `base` (see `docs/reference/install.md`, "The words of the images").

For Claude Code, standard output contains only the final message on success, taken from the harness's result event.
Standard error, which serves as the task's log, contains one line for each step, ending with the start of the final message.
A terminal displays both streams, so the answer appears twice; redirecting standard error with `2>/dev/null` leaves only the answer.
Keeping that last line in the log ensures that both the log and `sealab task list` show how the agent finished.
When the harness runs, the task exits with the harness's exit status: 0 if the agent answered, or 1 if it failed.
When the harness reports an error in its result event, the front writes that error to standard output so a script can read the error text and the exit status together.
Any non-JSON line from the harness goes to standard error.
If the entry point of an image is `sealab-proxy` and that proxy exits before the front starts, the task exits with the proxy's own status (see "The proxy").
Before starting the harness, the front exits with status 1 if the realm holds no service at the path of the kind `anthropic`, or with status 2 if the front rejects the task or a variable (see "The fronts").

A Codex agent starts the same way, using `codex` instead of `claude` in a realm with `/s/responses` (see "The Codex CLI").
An Antigravity CLI agent starts the same way, using `agy` in a realm with `/s/agy` (see "The Antigravity CLI").

If a parent sets `ANTHROPIC_BASE_URL` for a task, that value overrides the front's default, and the proxy ignores it.
In that case, the front does not set `ANTHROPIC_UNIX_SOCKET`, and the harness calls the parent's address directly.
In a task with no network, nothing answers at that address.
In a task with a network, calls to that address bypass the realm's service and use any credential present in the task's environment.
By contrast, the inference service replaces any incoming credential with its own, so no credential from the task reaches the provider through the inference service.

## The images

Four Containerfiles build the task images and two lower images.
In this document, the operator runs the host, the maker creates a realm (see `docs/reference/tasks.md`, "Realms and tasks"), and a person can be either.

`images/base/Containerfile` builds `localhost/sealab-base:dev` from the static binary and the Python `sealab` module in `bin` (see `docs/reference/install.md`, "Install").
The build fetches Debian 13 slim by digest.
The image includes `sealab` at `/usr/local/bin/sealab`, its additional names `/usr/local/bin/sealab-proxy` and `/usr/local/bin/git-remote-sealab`, `bash`, `sh`, `curl`, `jq`, `python3`, `sleep`, and the Python `sealab` module at `/usr/local/lib/python3.13/dist-packages/sealab.py` (see "The module `sealab` for Python").
`git-remote-sealab` is git's remote helper for `sealab::NAME` remotes, used in the work image that includes git (see `docs/reference/git.md`, "The git service").
The image runs as user `sealab` (UID 1000) with home directory `/home/sealab`, temporary directory `/tmp`, and default working directory `/work` when neither the realm nor the task specifies another (see `docs/reference/realms.md`, "A realm's working directory").
In a task with no device, or with only `/dev/kvm`, the root filesystem is read-only, which makes the home directory and `/work` read-only as well.
See `docs/realm-contract.md`, "The socket", for where a task can write.
A task has no capabilities and cannot gain any, so setuid files such as `su` or `passwd` grant no extra privileges.
The image does not contain credentials or host settings.
It has no entry point and no command, so everything after `--` in `sealab task run IMAGE -- ...` is the command.
On a host whose Runner has the flag `--sealab-image`, a task that names no command is refused with `invalid_argument`; on any other host, the task starts and fails, because podman has no command to run.

`images/agent/Containerfile` builds `localhost/sealab-agent:dev` from `ARG BASE=localhost/sealab-base-lower:dev` using the binary from `ARG SEALAB=localhost/sealab-base:dev` (see "The agent image").
The image includes three harnesses (Claude Code, the Codex CLI, and the Antigravity CLI `agy`), links to `sealab` under their names, and the `sealab` skill at `/etc/claude-code/.claude/skills/sealab/SKILL.md`, the managed place of Claude Code, which `sealab skill setup` writes during the build (see "The guide and the skill").

`images/work/Containerfile` builds `localhost/sealab-work:dev`, the image for tasks that work on sealab's code in a realm, from `ARG BASE=localhost/sealab-base-lower:dev` using the binary from `ARG SEALAB=localhost/sealab-base:dev`, without any harness (see "The image for the work").
Its `lower` stage, which omits the binary, is `localhost/sealab-work-lower:dev`.
The image for an agent that works on sealab is `images/agent` built with `--build-arg BASE=localhost/sealab-work-lower:dev` and named `localhost/sealab-work-agent:dev` (see `docs/reference/install.md`, "Install").

`images/tinker/Containerfile` builds `localhost/sealab-tinker:dev`, a task image with the Tinker SDK, from the `lower` stage of the base image (see `docs/reference/inference.md`, "The Tinker service").

To try an agent on a host with a realm that has `/s/messages`:

```
bin/sealab realm new try --bind /s/messages=/main.anthropic --bind /sys/service --image agent
bin/sealab task run --realm try agent -- claude 'List what this realm holds.'
```

## The module `sealab` for Python

`images/sealab/sealab.py` is a single file that imports only the standard library.
The base image installs it where Debian's `python3` finds it, so `import sealab` works inside a task.
`sealab.call(NAME, ENDPOINT, BODY)` asks for `NAME`, sends `POST /ENDPOINT` on that connection with `json.dumps(BODY)` as the body, and returns the decoded response for status 200.
`NAME` is either a name or a path such as `/s/messages`.
`call` and `stream` ask for `NAME` as it is, and a system service is at its path, such as `/sys/task`.
`sealab.names()` returns the entire object from `/sys/service/List`: `realm`, `services`, `images`, `networks`, `devices`, `tethers`, `volumes`, and `cut`.
This requires a realm that has `/sys/service`.
The response includes `cut` set to `true` only when the `services` list is truncated; the list contains at most 256 entries.
The module keeps one idle connection per name and reuses it for the next call to that name.
On each call, the module reads `SEALAB_SOCKET` and uses it when nonempty; otherwise it uses `/run/sealab/sealab.sock` without checking whether that path exists.
Unlike the command line, the module does not fall back to the host's socket under `XDG_RUNTIME_DIR`.
A failed call raises `sealab.Error` with the members `code`, `message`, and `status`, and `str()` formats as `CODE: MESSAGE`.
If a non-200 response is an object with a nonempty string `code` and a string `message` (as in "Errors" in `docs/realm-contract.md`), the error uses that code, that message, and the HTTP status.
Any code outside the seven codes in "Errors" becomes `internal`, with the message `MESSAGE (code "X")`.
A response in a service's own format, such as an Anthropic service error, produces the code `internal`, the entire response as the message, and the HTTP status.
A status 200 response that is not JSON produces the code `internal` and status 200.
If the socket does not accept a connection, the error has code `unavailable`, status `None`, and message `cannot reach the socket SOCKET: REASON`.
If an ask receives no readable answer, the error has code `unavailable`, status `None`, and message `no answer to the ask of PATH: REASON`, where PATH is the path the module asked for (such as `/inbox` for the name `inbox`).
If a call breaks after the connection is established, the error has code `internal`, status `None`, and message `the call of PATH broke: REASON`, where PATH is the request path (such as `/a/B`).
`sealab.stream(NAME, ENDPOINT, BODY)` calls an endpoint whose response is newline-delimited JSON (NDJSON), such as `/sys/telemetry/read/Follow`.
It returns a generator that yields each line as a decoded object as it arrives:

```python
for line in sealab.stream("/sys/telemetry/read", "Follow", {"cursor": cursor}):
    ...
```

- The call starts on the first iteration of the loop rather than when `stream` is called, so any error before the first line is raised there.
  It sends the same request and trace context as `call`, and the response must have status 200 and content type `application/x-ndjson`.
- Each line is yielded as soon as it is complete; the module reads at most 64 KiB from the socket at a time, so it buffers at most 64 KiB of the response beyond the line it yields.
  Each line can be at most 2 MiB, excluding its newline.
- An empty object is treated like any other line, and the module does not recognize an `error` line: line semantics belong to the service.
- A `sealab.Error` ends the loop in any of these cases: a non-200 response (using the code and status rules of `call`), a different content type, a line that is not a single JSON object, a line larger than 2 MiB, or a truncated response (within a line or between lines).
  The last four cases use code `internal` and status 200.
  Therefore, a loop that finishes without raising an exception has received the entire response.
- The connection closes when the response breaks, when `close()` closes the generator, or when the caller exits the loop through an exception or `break` (in which case the generator is dropped and CPython closes it immediately).
- The module does not retry or set a timeout: a program that wants to continue after an error must call again using the cursor from its last line.

The module does not provide per-endpoint functions, retries, timeouts, or a size bound on responses from `call`.
It does not quote NAME or ENDPOINT, and `json.dumps` raises its own error for bodies it cannot write while sending `NaN` and `Infinity` as-is even though they are not valid JSON.

Each call sends the enclosing span's trace context as `traceparent`, or falls back to `TRACEPARENT` from the environment, dropping it if it is not a lowercase version 00 trace context (see `docs/reference/realms.md`, "A realm's environment").
`with sealab.span(NAME) as s:` creates a span for your program's own work; a looping program declares one for each unit of work (`docs/notes/observability.md`, "The trace of a call").

- The outermost span is a child of the `TRACEPARENT` span, except for the span of a call answered by `serve` ("Serving a name"): it uses that trace ID, sets that span as its parent, and does not add a link.
  This puts the program's work in its task's trace.
  Without a valid `TRACEPARENT`, the outermost span is the root of its own trace.
- The module exports each span using the span's own trace context as `traceparent`, so the telemetry service places the span in its trace without moving it (see `docs/reference/telemetry.md`, "The intake").
- A nested span is a child of its enclosing span, in the same trace, with no link.
- The outermost span takes its flags from the environment's trace context, or uses `01` when none is present.
- `s.traceparent` is the span's trace context.
  A program started inside the span inherits the environment's `TRACEPARENT` and joins the span's trace only if the caller passes `s.traceparent` as `TRACEPARENT` in that program's environment.
- NAME must be a `str`, and `span` raises `TypeError` for any other type.
  The span keeps at most 256 bytes of NAME as UTF-8, truncated at a whole character, and replaces any lone surrogate (which UTF-8 cannot encode) with U+FFFD.
  Because the telemetry service stores the name in the export, do not include secrets in a span name.
- The module stores the active span in a context variable.
  In the base image (Python 3.13), threads started with `threading` do not inherit the span.
  On Python 3.14, threads inherit the span when `sys.flags.thread_inherit_context` is set.
  `asyncio.to_thread` and asyncio tasks created inside the span inherit it until the span ends; after it ends, calls no longer carry it.
  Each span references only the nearest enclosing span that is still open, so indefinitely overlapping spans do not accumulate a chain of ended spans: a span retains at most the currently open spans.
  A span entered while another is open in the same context becomes a child of that open span in its trace, so overlapping spans in one context (such as two generators with a span around a `yield`) all share one trace, each under the previous one.
- A span object can be entered only once; entering it a second time raises `RuntimeError`.
  If spans end out of order or in another thread (such as a generator closed from another thread), subsequent calls fall back to the nearest still-open span, or to none.
- `s.set(KEY, VALUE)` sets an attribute on the span, replacing any previous value for that key.
  KEY must be a nonempty `str`, and VALUE must be a `str`, `bool`, `int`, or `float`; a wrong type raises `TypeError`, and calling `set` before entering or after ending the span raises `RuntimeError`.
  A key keeps at most 256 bytes and a value at most 4 KiB, truncated at whole characters, and a span accepts at most 64 keys and drops any beyond that limit.
  An `int` outside 64 bits and a non-finite `float` are sent as text.
  An exception's `error.type` overrides any value previously passed to `set` for that key; all other keys are sent as given, including keys starting with `sealab.`.
  Because operators read attribute values, do not put secrets in them.
- A span around a generator's `yield` also remains active in the generator's caller, so calls the caller makes between two `yield`s carry the span.
- When a span ends, the module sends it to `/s/telemetry` on the realm socket as OpenTelemetry Protocol (OTLP) over HTTP in JSON, with kind `INTERNAL`, the start time, the end time from a monotonic clock, and the resource attribute `service.name` from `OTEL_SERVICE_NAME` (or `unknown_service:` followed by the interpreter's name).
  It needs no proxy in the task.
  It keeps the connection for the next span, as `call` does.
  The module does not read `OTEL_EXPORTER_OTLP_ENDPOINT`.
- A span that ends with an `Exception` gets error status and `error.type` set to the exception's class name (prefixed with `__module__` when `__module__` is nonempty text other than `builtins` or `__main__`), truncated to 256 bytes like a span name, without its message; the exception continues to propagate.
  `GeneratorExit` and asyncio task cancellation end the span without error.
  `SystemExit` and `KeyboardInterrupt` terminate the process, so the span they end sends nothing and does not wait for a receiver.
  Under `asyncio.run`, an interrupt reaches a span in an asyncio task as task cancellation, so that span does send itself and waits up to 10 seconds if the receiver does not answer.
- The entire export, from connecting through reading the response, has a single 10-second deadline, and the module reads at most 1024 bytes of the response's body.
  The export blocks the thread (and in asyncio, the event loop) for that time.
  No error of the span's end reaches the caller, regardless of what the export meets: an undeliverable span is dropped, a realm with no telemetry service does not receive spans, and the span's calls still share its trace.

A task that runs for days keeps one trace for its entire lifetime: its spans are in the `TRACEPARENT` trace, under the task's span.
A daemon whose work arrives in tasks, each with its own `TRACEPARENT`, has a trace for each task, and each task of a daemon starts its own trace.
The module does not send spans for outgoing calls or outside a `span`, except for the span of each call answered by `serve`.

### Serving a name

`sealab.serve(NAME, DESCRIPTION, ENDPOINTS)` serves NAME from a task started by `sealab task run --serve NAME` or a daemon created by `sealab daemon new --serve NAME` (`docs/realm-contract.md`, "A task that serves", "A daemon" and "A call into a served name").
It blocks until the process ends and returns nothing.

```python
import sealab

def cluster(body):            # body: the JSON object of the call, as a dict
    return {"cluster": "..."}  # a dict, answered as JSON with status 200

sealab.serve("graph", "Answers questions about the follow graph.", {
    "Cluster": sealab.Endpoint(cluster, "Gives the cluster of a DID."),
})
```

- `sealab.Endpoint(fn, description, input_schema=None, output_schema=None, examples=None, takes_rest=False)` defines one endpoint.
  Setting `takes_rest=True` indicates that the endpoint accepts a path below its own.
  An endpoint must have both schemas or neither; passing only one schema raises `ValueError`.
  `examples` is a list of objects with `input` and `output`, defaulting to `[]` on an endpoint with schemas when omitted.
  `input_schema` must be a `dict` with `"type": "object"`, `output_schema` must be a `dict`, and an endpoint without schemas cannot have examples; any other case raises `ValueError`.
- `serve` binds `directory/NAME.sock` with mode 0666.
  `directory` is a keyword argument that defaults to `/run/sealab/serve`.
  The socket has mode 0666 from the moment it appears at its target name: the module binds under another name, sets the mode, starts listening, and renames it into place.
- Before binding, `serve` raises `ValueError` for a name that is not a served name (`docs/realm-contract.md`, "Names"), a name longer than 84 bytes, an endpoint name that is not a single part, or a `protocol` that is not a reference ("Requests" in the contract).
- `GET /` on a connection to the name returns the description, even when the ask had a rest naming an endpoint: `service`, `description`, and `endpoints`, each with `name` and `description` plus `inputSchema`, `outputSchema`, and `examples` on endpoints with schemas.
  The description includes `protocol` only when `serve` receives the `protocol` keyword argument.
- `POST /ENDPOINT` calls the function with the body as a `dict`.
  An empty body becomes `{}`.
  The function returns a `dict`, which the module sends as JSON with status 200.
- The module verifies that the body is a JSON object of at most 1 MiB, without validating any schema.
  A body that is not a JSON object or exceeds 1 MiB receives `invalid_argument`.
- A path below an endpoint with `takes_rest=True` routes to that endpoint, and `sealab.rest()` returns the path suffix after the endpoint's part: `a/b` for `/ENDPOINT/a/b`, `""` for `/ENDPOINT`, and `None` outside a call or in a thread started by the function.
  A path below any other endpoint returns `not_found`.
  The query string is not part of the rest.
  Each part below the endpoint can be any nonempty part other than `.` or `..` that has no `/`, space, or control character, so it may start with a digit.
  `sealab.rest()` decodes the bytes as UTF-8.
  An ask with `%` in its path receives `invalid_argument`, so pass an ID with other characters in the query or body instead.
- A missing endpoint, a path containing an empty part, `.`, or `..` after the endpoint, and any other path receive `not_found`.
  Any method other than `POST` on an endpoint, or other than `GET` on `/`, receives `invalid_argument`.
- An ask whose rest does not lead to anything the service has receives `not_found` without a connection.
- A function that raises `sealab.Error(code, message)` returns that code and message with the HTTP status from "Errors", except that codes outside the "Errors" table and `unknown` return `internal`, because the contract reserves `unknown` for endpoints that declare it.
  A message longer than 4 KiB of UTF-8 is truncated at a whole character and ends with "…".
  Any other exception, or a return value that is not a `dict`, returns `internal` with the message `the endpoint failed`.
  The traceback goes to standard error and not to the caller.
- Each connection gets its own thread and runs its calls in turn, so calls on different connections run concurrently.
  A connection that waits 30 seconds for a read is closed, so a stalled sender cannot occupy a thread longer.
  A server accepts at most 256 concurrent connections and rejects any beyond that limit with `unavailable`.
  Each call runs in a `span` named for the endpoint, as a child of the trace context in the call's `traceparent` header (or, if absent, the ask's).
  The module sends that span to `/s/telemetry` in its own realm when the realm has that service.
- Inside the function, `sealab.caller()` returns the caller's realm path as a string, which the Linker provides with the connection ("A call into a served name" in the contract).
  No header on the call can change it.
  It returns `None` outside a call and in any thread started by the function.

## The agent image

`images/agent/Containerfile` builds one image for three harnesses: Claude Code, the Codex CLI, and the Antigravity CLI `agy`.
The image does not include harness settings: each front sets its own, as listed in that harness's section.

The image has no entry point, as the base image, so each task names the program it runs.
`sealab task run agent -- claude 'TASK'` starts an agent (with `codex` or `agy` in place of `claude`), and `sealab task run agent -- sh -c 'CMD'` runs a command.
The image has no per-harness tags.
If a task's first argument is not a program, the task exits with status 1, with the line of podman's init (`docs/reference/images.md`, "What runs").

`claude`, `codex`, `agy`, and `sealab-claude-inbox` in `/usr/local/bin` are links to `sealab` (see "The fronts").
Each vendor's program is at `/usr/local/libexec/sealab/NAME`, and none is on the path.
A program in the image that starts a vendor's program directly by that path receives none of the front's settings and must set what it needs itself.
When invoked under its name on the path, a single argument that does not start with `-` is treated as a task.

See `docs/reference/install.md`, "Install", for the build commands.
The SHA-256 digest of the Codex package is a build argument with no default.
The release of `agy` is 1.6.1, verified by the SHA-512 digest of each archive in the Containerfile.
The same image handles renewing the `agy` login (see `docs/reference/inference.md`, "The Antigravity service").
The image includes public certificate authorities as of the day the base image was built.
A task with a network or tethers also gets the host's certificates (unless the host provides none), and the Runner points `SSL_CERT_FILE` and `GIT_SSL_CAINFO` at them (`docs/reference/images.md`, "The certificates of the host").
A host container that speaks TLS directly to a server, such as the login container, mounts the host's certificate bundle read-only so that it follows host updates.

## The fronts

The `sealab` binary also runs under the names `claude`, `codex`, and `agy` as the front for each harness, and under `sealab-claude-inbox` as a hook command.
The agent image links all four names to `sealab` and places each vendor's program at `/usr/local/libexec/sealab/NAME` (see "The agent image").
A task therefore starts an agent with `claude`, `codex`, or `agy` as its program.

Both `NAME TASK` (where TASK does not start with `-`) and `NAME -- TASK` pass a task to a front.
With any other arguments, the front starts the vendor's program with them and with its own standard streams, terminal, and environment with the harness's settings: for example, `claude --version`, or a start of `claude` at a terminal.
The `codex` front also puts the settings of its provider before these arguments (see "The addresses of a front").

The front starts the first program it finds in this order: `/usr/local/libexec/sealab/NAME`, then `NAME` in each absolute directory on `PATH`, and then `$HOME/.local/bin/NAME`.
It skips itself and any link leading to a file named `sealab`.
As a result, an image that installs a harness on `PATH` does not need any line naming sealab.
A file without an execute bit is chosen only if no other candidate is found.
If no program is found, the front exits with status 127 and prints `claude: this image holds no claude: install Claude Code in the image, on its PATH`.
If the vendor's program exists but cannot start, the front exits with status 126.
For `no such file or directory`, the error line adds that the C library or interpreter required by the program is missing from the image.

The front gives the program its harness's settings both when running a task and with any other arguments.
It sets a variable only when the environment does not already have it, so a variable from the task, realm, or image takes precedence, even when empty.
Each harness's section lists its settings.

A Debian login shell resets `PATH` from `/etc/profile`, which causes commands to lose the programs on the front's `PATH`.
Each front handles this for its harness:

- `claude`: the front writes a file in `/tmp/sealab-proxy` that puts its `PATH` before the shell's and sets `CLAUDE_ENV_FILE` to that file, which Claude Code reads for each command.
  If `CLAUDE_ENV_FILE` is already set in the environment, it remains unchanged and the front does not write a file.
- `codex`: the front sets `allow_login_shell=false` for tasks.
- `agy`: no workaround is needed because `agy` preserves `PATH`.

When given a task, a front performs these steps in order:

1. It rejects an invalid task or variable with one line and exit status 2, without starting the harness.
   An empty task is always rejected, and each harness's section names the other cases.
2. It serves its addresses (see "The addresses of a front").
   If the realm holds no service at the path of the harness's kind, the front exits with status 1 and prints `claude: the proxy serves no address of the kind anthropic: the realm needs the service /s/messages`, with the path of the kind.
   Any other failure to have the address is one line and status 1 too.
   A realm therefore needs only the service for the harness that runs:

   | Name | Kind of the proxy | Service of the realm |
   |---|---|---|
   | `claude` | `anthropic` | `/s/messages` |
   | `codex` | `openai` | `/s/responses` |
   | `agy` | `antigravity` | `/s/agy` |

   A variable can specify a different path (see "The proxy").

3. The `claude` front serves the task's inbox (see "The inbox").
   The `codex` and `agy` fronts do not serve an inbox: an unread queue would accept messages and lose them.
4. It starts the harness headless with sealab's flags and system prompt, using `/dev/null` as standard input.

The `claude` and `agy` fronts remain the parent of the harness.
Because a task ends when its first program exits (ending the container and every process in it), a filter beside the harness could be ended before writing the final message.
The front reads the harness's events itself until every process holding the harness's standard output has closed it.
It writes one line per step to standard error and only the final message to standard output.
It passes signals on to the harness, as "The addresses of a front" says, and exits with the harness's status, or 128 plus the number of the signal that ended it.
The streams of `codex` serve as the log and final message, and its exit status is the task's status.
The `codex` front remains its parent when it serves an address, and else replaces itself with it.

### The addresses of a front

A front serves an address of its own for its harness's kind, for the path of the kind, with the handler and the bounds of `sealab-proxy` (see "The proxy").
It serves an address of its own for OTLP too when the realm holds `/s/telemetry` with the protocol of OTLP.
No other program serves these addresses, also not another front of the task, so a front that ends takes nothing from another one.
It reads both descriptions once, at its start, and waits at most 7 seconds for each.
A task so needs no `sealab-proxy` to run a harness.

The front gives the harness each address:

- `claude`: the unix socket `/tmp/sealab-proxy/anthropic-PID.sock`, where PID is the front's process id, in `ANTHROPIC_UNIX_SOCKET`.
- `codex`: a port of `127.0.0.1` that the system picks.
  Codex reads no variable for the address of a provider that its settings define, so the front names it in the setting `model_providers.sealab.base_url` of Codex's arguments.
  With arguments that are no task, the front puts the four settings that define the provider `sealab` before them, each as `-c KEY=VALUE`.
  It does not choose the provider: `-c model_provider="sealab"` or the same line in `config.toml` does.
  These settings win over those of `config.toml`, and a later `-c` of the caller wins over them.
- `agy`: a port of `127.0.0.1` that the system picks, in `CLOUD_CODE_URL`.
- OTLP: a port of `127.0.0.1` that the system picks, in `OTEL_EXPORTER_OTLP_ENDPOINT`, the variable that an exporter of OTLP reads.
  The `agy` front also names it in `ANTIGRAVITY_OTEL_EXPORTER_OTLP_ENDPOINT`.
  Claude Code 2.1.354 takes this variable out of the environment of the commands that it runs, so they do not get the front's port.

The front sets each of these variables only where the environment has none.
A harness that a harness starts so inherits the addresses that its environment names, and has them only while the outer front runs.
When the outer front ends first, as with a harness that was left in the background, the calls of the inner one to these addresses fail.
An inner `codex` keeps the address of its model, because the address is in its arguments.
A front that `sealab proxy PATH` runs takes the path of its model from its variable and not from PATH, so `SEALAB_PROXY_ANTHROPIC_SERVICE=PATH claude` chooses the service of Claude Code's model.
A `claude` that the shell of a `claude` starts inherits no address of OTLP, and so names its own.
A caller gives an inner harness an address of its own by taking the variable away, as `env -u ANTHROPIC_UNIX_SOCKET claude TASK` does.
A front that is stopped, as by Ctrl-Z, answers no call at its addresses until it goes on, so each program that uses them waits.

A task whose address cannot be made fails with one line and status 1.
With other arguments, the front prints that line and starts the program all the same; it also starts the program when the realm holds no service for the kind, and then prints nothing.
A front that serves no address of its kind names the kind's fixed address (see "The proxy") in the variable, and gives Codex no setting.

A front that serves an address remains the parent of the harness until the harness ends, and then removes its addresses.
A front that SIGKILL ends leaves its socket on the task's own tmpfs, and the next front serves its own.
A front that serves none, and has no events to read, replaces itself with the vendor's program.
A front that remains the parent keeps the harness in its own process group, so the terminal's foreground group holds both.
It passes TERM, HUP, USR1, USR2, and the real-time signals from `SIGRTMIN+1` on to the harness, and also INT, QUIT, and WINCH when it is not in the foreground of a terminal.
In the foreground, the terminal sends those three to the harness itself.
The front catches TSTP, TTIN, and TTOU and does not pass them on, because the terminal sends them to the harness too.
A front that starts with one of those three blocked, as in a task (`docs/reference/images.md`, "What runs"), unblocks them and starts itself again in the same process, so the harness and its commands have none blocked.
`sealab-proxy` and `sealab proxy` do the same for their command.
After the harness ended, it ignores TTIN and TTOU, so that its last lines reach a terminal with `tostop` from the background.
It starts no timer that kills the harness.
When the harness stops on a terminal, by Ctrl-Z or by its own act, the front stops itself with `SIGSTOP`, and it continues the harness when it goes on.
In a task, podman's init reaps every process that the harness leaves.
With arguments that are no task, a harness that INT, TERM, HUP, or KILL ended ends the front by the same signal, unless the front is PID 1, and any other end gives the front the same status, or 128 plus the number of the signal.
When the harness fails, the lines about calls that failed go to standard error, as those of `sealab-proxy` do.

The front's own errors and inbox lines start with its name, whereas log lines for harness steps do not.
A front that fails before starting the harness for any other reason exits with status 1.

Log lines are bounded: each run of whitespace or control characters becomes a single space, and the text is truncated to its first 200 characters.
These lines include the agent's commands.
A caller follows them with `sealab task output --follow ID`.
The host retains the last 16 MiB of the log until the task is removed.

The system prompt tells the agent that it runs in a sealab realm, in a container with no network by default, that `sealab skill` prints the guide to work there, and that no person reads its questions.
It is at most 50 words and does not name any other command: the guide from the running binary provides every other fact (see "The guide and the skill").

### The inbox

A task's inbox lets callers send text to the task.
The `claude` front serves the inbox, and the command of the front's two hooks reads from it (see "Claude Code").
The inbox is not a provider kind, and the proxy knows nothing about it.

To start an agent with an inbox and send it text from a task in the realm:

```
bin/sealab task run --detach --realm agents --serve inbox --env SEALAB_INBOX_IDLE=600 agent -- claude 'TASK'
bin/sealab task run --realm agents agent -- sealab service call inbox/Send text='TEXT'
```

The front serves the inbox when `/run/sealab/serve` (`ServeDir` in `service`) exists in the task and the local address does not yet exist.
If that directory is absent, there is no inbox, the front says nothing about it, and the harness runs.
The served name is the value of `SEALAB_INBOX`, or `inbox` when the variable is unset or empty.
If the value is not a valid daemon served name, the front exits with status 1 before starting the harness and prints one line naming the variable, even when `/run/sealab/serve` is absent.
Such a name is a served name (`docs/realm-contract.md`, "Names") of at most 84 bytes.
If a socket already exists at the local address, the front does not read the variable.
The front serves two sockets, and both are ready before the harness starts:

- The served name, `/run/sealab/serve/NAME.sock`, with mode 0666, served as `ServeNamed` serves a name.
- The local address, `/tmp/sealab-proxy/inbox.sock`, which processes in the task can reach.

The front replaces any socket already at the served name path, even one served by another program.
A socket already at the local address when the front starts means another front in the task already serves the inbox, such as when an agent runs `claude 'TASK'` in its shell.
This front then does not serve an inbox and says nothing about it.
It does not give its harness hooks or prompt text about messages, so it does not consume messages meant for the other front.
It does not create, replace, or remove any inbox socket.
If the kernel kills a front, its local socket file remains with no server behind it, so a later front in the same task does not get an inbox and says nothing, and calls to the served name return `unavailable`.
The front does not dial the local address to detect that state.
If the front cannot create either socket (for example, when a non-socket file is at its path), it exits with status 1 before starting the harness and prints one line.

The served name declares the protocol `sealab.olix0r.net/inbox/v1` and validates each request like any other service.
It has one endpoint, `Send`, which takes `{"text": "..."}` and returns `{}` once the message is in the queue.
It does not wait for a reader.
The text must be a nonempty string of at most 65,536 bytes; any other body receives `invalid_argument`.
The queue is in memory and stores at most 64 messages; calling `Send` on a full queue returns `unavailable`.
Each message stores the text, the caller's path, and its UTC arrival time.

The local address has one call, `POST /Take`, taking `{}` or `{"wait": SECONDS}`, where SECONDS is a whole number from 0 to 3600.
It returns `{"messages": [{"from": "/a/b", "text": "...", "at": "2026-01-02T03:04:05Z"}]}` in arrival order and removes those messages from the queue.
When the queue is empty and a wait is given, it returns as soon as a message arrives or returns an empty list when the wait expires.
Each message goes to one `Take`, and a `Take` whose caller disconnects during the wait does not consume a message.
If a response cannot be written, its messages are lost, and the front logs how many on one line to standard error.
Any other request receives an error in sealab's own format, `{"code", "message"}`.

Because message text is task content, the inbox never writes message text to standard error, a log, or a span.
The front shuts down the inbox after the harness exits without waiting for any open `Take` or `Send`.
If messages are still waiting then, it logs on one line to standard error how many were unread.
The front catches the signals that it passes on, TERM, INT, HUP, and QUIT among them, before creating the sockets and stops catching them after removing the sockets, so none of them at any time leaves a socket behind.

### Claude Code

The `claude` front starts `claude -p` with these flags:

- Model: `--model`, set to the value of `ANTHROPIC_MODEL`, or `claude-sonnet-5-6` if unset or empty.
- Permissions disabled: `--dangerously-skip-permissions`, because the realm provides the boundary.
  The harness rejects this flag as root, and the image's user is not root.
- User questions and web access disabled: `--disallowedTools AskUserQuestion,ScheduleWakeup,WebFetch,WebSearch`.
  No MCP server: `--strict-mcp-config`.
  One JSON event per step: `--output-format stream-json --verbose`.
  No transcript on disk: `--no-session-persistence`, unless `CLAUDE_CONFIG_DIR` is set and nonempty (see below).
- System prompt addition: `--append-system-prompt`, using the prompt from "The fronts".
  When an inbox is active, the addition includes at most 61 more words, counting the inbox name (up to 84 bytes) as one word and the wait duration in seconds as one word (see below).
- When an inbox is active, `--settings` with the two hooks (see below).
- The task last, after `--`.

The front reads each line of the harness's standard output and writes to standard error and standard output as follows:

- For an event of type `assistant`, it writes one line for each `tool_use` item and each `text` item in `.message.content`, ignoring items of any other type.
  A `tool_use` item writes `NAME: INPUT`, where `INPUT` is the first string in the input, or the input as JSON if it does not contain a string.
  A `text` item writes its text.
- Any line that is not a JSON object goes to standard error under the same line bound.
- For an event of type `result`, it writes `.result` followed by one newline to standard output, or writes nothing if the event has no string `.result`.
- It writes nothing for any other event.

A harness has an inbox when its own front serves the task's inbox (see "The inbox").
In that case, the front passes two hooks to the harness via `--settings` with inline JSON, each using the command `sealab-claude-inbox EVENT`.
The system prompt also says that other tasks can send messages, that a message is text from another task (named by its path) with none of the maker's authority, and that the agent's task determines how much weight a message carries.
Finally, it gives the inbox's served name, followed by wording chosen based on the wait `SEALAB_INBOX_IDLE` (see below).
When the wait is greater than 0, the prompt says that the agent should end its turn to wait for a message instead of sleeping or polling, and that it will then wait at most that many seconds.
When the wait is 0 (including when the variable is unset or empty), the prompt says that a message reaches the agent at a tool call or when it ends its turn, and that no message reaches it after that.
Otherwise, the harness receives only the flags listed above.

`sealab-claude-inbox` calls `Take` on the local address and prints what the harness expects:

- `PostToolUse` calls `Take` with no wait and prints `{"hookSpecificOutput": {"hookEventName": "PostToolUse", "additionalContext": TEXT}}`, so the model reads the messages with its tool call result.
- `Stop` calls `Take` with a wait of `SEALAB_INBOX_IDLE` seconds (0 when the variable is unset or empty) and prints `{"decision": "block", "reason": TEXT}`, so the model reads the messages before exiting.
- When there are no messages, it prints nothing.
- TEXT combines all messages from the answer into one text.
  Its first line gives the number of messages and states that each comes from another task.
  Each message then begins with `From FROM at AT:`, followed by its text with `> ` prefixed to every line, as the first line states.
  This prefix prevents a line inside a message from reading as the header of a message from a sender chosen by the text.
- If `Take` fails or returns an unexpected answer, the hook writes one line to standard error and exits with status 0.
- A `PostToolUse` from a subagent (whose input has `agent_id`) takes nothing, so messages reach the agent rather than the subagent.
- If TEXT exceeds 10,000 bytes, it goes to a file in the temporary directory, and the answer contains its first line and the file's name instead.
  Claude Code 2.1.354 truncates an `additionalContext` above 10,000 characters when it cannot write under its config directory, as in a task.
  It removes the middle of a `reason` above 50,000 characters.

`SEALAB_INBOX_IDLE` sets how long an agent waits for a message at each stop before exiting.
A maker sets it with `--env`.
It must be a whole number from 0 to 3600 with no leading zero; the front rejects any other value.
The settings give the `Stop` hook a `timeout` of 60 seconds more than the wait.
A hook's `timeout` is in seconds: Claude Code 2.1.354 cancelled a 5-second hook under a `timeout` of 2, and waited for a 660-second hook under a `timeout` of 3660.
The settings also set `CLAUDE_CODE_STOP_HOOK_BLOCK_CAP` to 1000000000.
Claude Code 2.1.354 honors 8 consecutive `Stop` hook blocks (with or without tool calls between them) before ending the turn and dropping the reason.
With this setting, an agent with an inbox ends when a `Stop` hook does not receive a message, and senders that continue sending can keep it running.

The front gives the harness these variables:

- Address: `ANTHROPIC_BASE_URL=http://localhost` and `ANTHROPIC_UNIX_SOCKET=/tmp/sealab-proxy/anthropic-PID.sock`, the front's own socket (see "The addresses of a front").
  Because the harness speaks to a Unix socket directly, the proxy does not need a loopback port.
  The socket goes with the address: an environment with another `ANTHROPIC_BASE_URL` does not get the socket.
- Credential: `ANTHROPIC_API_KEY=sealab-placeholder-not-a-key`, which is not a key.
  The inference service removes it and sets its own.
- Telemetry address: `OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:PORT`, when the front serves OTLP.
- Other requests disabled: `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1`, and nine other variables from `claudeSettings` in `internal/front`, among them `DISABLE_TELEMETRY`, `DISABLE_ERROR_REPORTING`, and `DISABLE_AUTOUPDATER`.
- Retries: `CLAUDE_CODE_MAX_RETRIES=4`.
  Against the stand-in, a task whose every call failed immediately ended in about 9 seconds.
  Against the provider, latency, any `retry-after`, and the non-streaming call that follows a failed stream add to that time.
  A `not_found` from the Linker is not retried, and that task ended in less than a second.
- `PATH` file: `CLAUDE_ENV_FILE` (see "The fronts").
- In a task running as root, `IS_SANDBOX=1`, because Claude Code refuses `--dangerously-skip-permissions` to root without it.
  This variable is in the vendor's program, and no vendor document promises it.

A maker can change `ANTHROPIC_MODEL` or `CLAUDE_CODE_MAX_RETRIES` with `--env` on `sealab task run` or `sealab realm new`.
The front rejects any `CLAUDE_CODE_MAX_RETRIES` value that is not a whole number from 0 to 99 with no leading zero.
Against the stand-in, writes by the harness under its home fail with no message, and the harness still answers.
A tool's write there fails with `Read-only file system`, and the model reads that line.
sealab removes no variable, and the Runner sets `SSL_CERT_FILE` and `GIT_SSL_CAINFO` in tasks that have the host's certificates (`docs/reference/images.md`, "The certificates of the host").
The harness refuses a Bash command that starts with a long `sleep` (such as `sleep 25; echo done`), and the model receives a tool error.

A maker keeps Claude Code session records in a volume by setting `--env CLAUDE_CONFIG_DIR=DIR` on `sealab realm new` or `sealab task run`, where `DIR` is a directory in that volume that the agent can write to.
When the variable is set and nonempty, the front creates the directory and its parents and gives the harness every flag except `--no-session-persistence`.
If it cannot create the directory, it prints why to standard error and exits with status 1.
The front writes nothing inside the config directory.
The agent images keep the `sealab` skill in the managed place of Claude Code, so an agent with a config directory or a home of its own needs no `sealab skill setup` (see "The guide and the skill").
A maker gives an agent a writable home with `--env HOME=DIR`, and Claude Code then keeps its own state below `DIR`.
A session record still needs `CLAUDE_CONFIG_DIR`.
For a session in `/work`, Claude Code 2.1.330 writes `projects/-work/<session id>.jsonl` under its config directory.
A record contains the prompt, the entire system prompt, and each tool result, including any file content the tool returns.
Because the inference service supplies its credential, the harness never receives it.
Two Claude tasks sharing a config directory also share `.claude.json` and the auto-memory directory, `projects/-work/memory/`.
Each task in the realm has the same volume and can read the records there that its user has permission to read.

### The Codex CLI

The `codex` front rejects a task that is a single dash, just as it rejects an empty task: `codex exec -- -` reads the prompt from standard input, which is `/dev/null`.
Unless `CODEX_HOME` is set and nonempty (see below), the front creates a new directory with mode 0700 under `/var/tmp` as `CODEX_HOME`.
It starts `codex exec` with these flags:

- Model: `-m`, set to the value of `CODEX_MODEL`, or `gpt-6.2-astra` when unset or empty.
- Reasoning effort: `-c model_reasoning_effort="WORD"`, where `WORD` is the value of `CODEX_REASONING_EFFORT` when set and nonempty.
  Otherwise the front omits this setting, and the model's own default applies.
  If the value is nonempty and is not a word of 1 to 16 lowercase letters, the front exits with one line and status 2 without starting the harness.
  Which words are accepted is up to the provider: Codex 0.172.0 passes any word to the model's address without printing a message for unknown words.
  With no `CODEX_REASONING_EFFORT`, Codex 0.172.0 sent `low` for the default model, while its banner said "reasoning effort: none".
  The front does not set a value for it.
- Access program: `-c model_providers.sealab.capabilities.cyber_access_programs=true` and `--cyber-access-program WORD`, where `WORD` is the value of `CODEX_CYBER_ACCESS_PROGRAM` when set and nonempty.
  Codex 0.172.0 requires both: without the setting, it drops the program without printing a message.
  When `CODEX_CYBER_ACCESS_PROGRAM` is unset or empty, the front passes neither the setting nor the option.
  If the value is nonempty and contains any character other than a lowercase letter, digit, or `_`, the front exits with one line and status 2 without starting the harness.
  Which words are accepted is up to the harness: currently they are `standard`, `daybreak_blue`, and `daybreak_red`.
  The variable requests the program.
  It does not restrict any task, because any task with `openai` can send the same member in its request body.
  The front does not set a value for it.
- Codex's own sandbox and approvals disabled: `--dangerously-bypass-approvals-and-sandbox`, because the realm provides the boundary.
  No session on disk: `--ephemeral`, unless `CODEX_HOME` is set and nonempty.
  No git repository check: `--skip-git-repo-check`.
  User configuration ignored: `--ignore-user-config`.
- Settings, each passed as `-c KEY=VALUE` with the value in TOML.
  Four turn off every request except model calls: `check_for_update_on_startup=false`, `analytics.enabled=false`, `features.plugins=false`, and `web_search="disabled"`.
  One removes the block that Codex adds to the developer message when its sandbox is off (which says the network is on): `include_permissions_instructions=false`.
  One keeps commands out of a login shell: `allow_login_shell=false`.
  The prompt says that the container has no network by default.
  Five configure the provider: `model_provider="sealab"`, and under `model_providers.sealab` the keys `name="sealab"`, `base_url="http://127.0.0.1:PORT/v1"`, `wire_api="responses"`, and `env_key="SEALAB_KEY"`.
  That address is the front's own (see "The addresses of a front").
- Retries: `request_max_retries=0` and `stream_max_retries=N`, where `N` is the value of `CODEX_MAX_RETRIES`.
- System prompt addition: `developer_instructions`.
  It is the prompt from "The fronts", word for word.
  The front builds the TOML value with quotes around the prompt: the prompt contains backticks, but no quotes or backslashes.
- The task last, after `--`.

The front gives the harness these variables:

- Telemetry address: `OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:PORT`, when the front serves OTLP.
- Credential: `SEALAB_KEY=sealab-placeholder-not-a-key`, which is not a key.
  The inference service removes every credential on a call and sets its own.
- Retries: `CODEX_MAX_RETRIES=4`.
  If the value is not a whole number from 0 to 99 with no leading zero, the front exits with one line and status 2 without starting the harness.
  Codex rejects a setting like `04`, and a number of arbitrary length does not impose a bound.

A maker can change `CODEX_MODEL`, `CODEX_REASONING_EFFORT`, `CODEX_CYBER_ACCESS_PROGRAM`, or `CODEX_MAX_RETRIES` with `--env` on `sealab task run` or `sealab realm new`.
The front sets `CODEX_HOME`, except when the caller sets it to a nonempty value, and forwards every other environment variable to Codex, just as the `claude` front does.
It reads those four variables and passes the model, effort, access program, and retries to Codex as `-m`, `-c`, and `--cyber-access-program` arguments.
When the caller does not set `CODEX_HOME`, the front uses its own home directory.
Two parent variables affect the home directory.
With the front's own home, setting `TMPDIR=/var/tmp` puts the home inside the temporary directory, where Codex refuses to create its helper programs.
`CODEX_SQLITE_HOME` moves Codex's state database out of the home to a directory that Codex does not create itself.
The image sets `TMPDIR` to `/tmp` and leaves `CODEX_SQLITE_HOME` unset.
In a run of each setting with the real Codex CLI and a stand-in for the realm, the tool call still passed and Codex exited with 0; with `TMPDIR=/var/tmp`, Codex printed a warning that it does not create its helper programs under the temporary directory.
The home stays when the harness ends, because the front does not remove it.
A home created by the front is removed with the task's container.
A caller's home in a writable volume stays there after the task ends.

A maker keeps Codex session records in a volume by setting `--env CODEX_HOME=DIR` on `sealab realm new` or `sealab task run`, where `DIR` is a directory in that volume that the agent can write to.
When the variable is set and nonempty, the front keeps its value, creates the directory and its parents, and gives the harness every flag and setting except `--ephemeral`.
If it cannot create the directory, it prints why to standard error and exits with status 1.
For Codex 0.172.0, session records are written to `sessions/YYYY/MM/DD/rollout-<time>-<session id>.jsonl` under that directory.
Each record contains the prompt, the entire system prompt, and each tool result.
Because the inference service supplies its credential, the harness never receives it.
While the task runs, a file under `shell_snapshots` stores its exported environment, including its task variables and the `SEALAB_KEY` placeholder.
A normal exit removes the snapshot, whereas stopping the task can leave it in the volume.
By default, tasks using the same `CODEX_HOME` share its databases.
A task can set `CODEX_SQLITE_HOME` to put its state database elsewhere.
Each task in the realm has the same volume and can read the records there that its user has permission to read.

What an operator needs to know:

- The default model requires two programs, `codex` and `codex-code-mode-host`, which `codex` finds beside itself.
  The image therefore keeps the Codex CLI release package at `/opt/codex` (without `codex-resources/voice`), and `/usr/local/libexec/sealab/codex` links into it.
  Without `codex-resources/voice`, the package is about 450 MB.
- The provider has the ID `sealab`, never `openai`.
  The built-in `openai` provider first tries a WebSocket connection with seven failed `GET` requests before falling back to `POST`.
  A custom provider sends only `POST`.
  The `openai` kind serves only `POST /v1/responses` and answers `GET` with 404.
- Codex retries at two layers, and the two multiply.
  Therefore, `request_max_retries` is 0 and `stream_max_retries`, `N`, is the single bound.
  With these two settings, the real Codex CLI 0.172.0 made this many calls for a persistent failure:

  | A failure that stays | Calls with N=1 | Calls with N=2 |
  |---|---|---|
  | A 429 with no `Retry-After` | 1 | 1 |
  | A 429 with `Retry-After: 1` | 2 | 3 |
  | A 503 of sealab's own | 2 | 3 |
  | A stream that ends before `response.completed` | 2 | 3 |

  With `N=4`, a persistent 503 made 5 calls in 3 seconds.
  `N` bounds the retries after one failed call.
  It does not bound total calls across a task (because each turn with a tool is a call) or total time.
- Codex writes its final message to standard output, and writes its prompt, each command with its output, its errors, and the final message again to standard error.
  The Runner keeps the beginning of the final message and the trailing lines of the transcript that fit within its limit.
  On success, `task output` prints the retained start of the final message on standard output and the end of the transcript on standard error.
  A long task can exceed the Runner's limit (see `docs/reference/tasks.md`, "A task's end"), leaving the start of the transcript on standard error missing from `task output`.
  Run `sealab task output "$id" 2>/dev/null` to discard the transcript.
  The exit status is 0 when Codex answered, and 1 when the model call failed after its retries.
- The service for the protocol `openai.com/responses/v1` is `sealab-svc-openai` (see `docs/reference/inference.md`, "The OpenAI service").
  Without that service name bound, the `codex` front exits with status 1 before Codex starts and prints the line naming the service.

To try Codex, build the agent image as shown in `docs/reference/install.md`, "The images", and bind a service with the protocol `openai.com/responses/v1` in a realm:

```
bin/sealab realm new try-codex --bind /s/responses=/SOURCE --image agent
bin/sealab task run --realm try-codex agent -- codex 'Say hello.'
```

### The Antigravity CLI

The `agy` front rejects any `AGY_CLI_MODEL_API_MAX_RETRIES` value that is not a whole number from 0 to 99 with no leading zero.
Because `agy` writes under `$HOME/.gemini` and no variable changes that location, the front creates the home directory.
When `AGY_HOME` is set and nonempty, the front uses it as the home directory, and the session record remains there.
Otherwise, the front creates a new directory with mode 0700 under `/var/tmp` and removes it when the front ends.
The front writes these files in the home directory:

- Login file: `.gemini/antigravity-cli/antigravity-oauth-token-unified`, with a token that is not a key, an expiry in 2099, and `"unified":true`.
  An empty file `antigravity-oauth-token-unified-session` with mode 0600 sits beside it.
  The service keeps the credential, so `agy` only needs a login that has not expired.
  When observed offline, `agy` 1.5.32 wrote current logins under these names, read a unified login only with the session file beside it, and sent `X-Aicode-Account-Track: consumer` only for a login with `"unified":true`.
  A task therefore sends what `agy` sends with a current login.
- Agent `sealab`: `.gemini/config/agents/sealab.md`.
  It gives the model five tools (`read_file`, `edit_file`, `write_file`, `run_command`, and `manage_task`) and no web search.
  Its text is the prompt from "The fronts", word for word, replacing the default prompt of `agy`.

The front starts `agy` with these flags:

- Agent: `--agent sealab`.
- Slash commands disabled: `--disable-slash-commands`, so a task starting with a slash is still treated as a task.
- One JSON object per event: `--output-format stream-json`.
- Permissions disabled: `--dangerously-skip-permissions`, because the realm provides the boundary.
- Model and effort: `--model` when `AGY_MODEL` is set and nonempty, and `--effort` when `AGY_EFFORT` is set and nonempty.
  Otherwise, the front omits those flags.
- The task last, as the value of `--print` with one leading space, `--print=" TASK"`: without the space, `agy` treats a task such as `--model=foo` as a flag and exits with status 2.

The front writes one line to standard error for each tool call and each complete text of the agent as it arrives, and writes only the final message followed by one newline to standard output.
Text arrives in parts sharing one step index, and the part with state `DONE` is the last.
Each tool call is logged when it starts.
An error in the result event also serves as the final message, because the response is empty then.
The front passes signals on to `agy` as "The addresses of a front" says, and removes its temporary home directory after `agy` exits.

The front gives the harness these variables:

- Address: `CLOUD_CODE_URL=http://127.0.0.1:PORT`, the front's own port (see "The addresses of a front").
- `AGY_CLI_DISABLE_AUTO_UPDATE=true`.
- Retries: `AGY_CLI_MODEL_API_MAX_RETRIES=4`.
- Span address for `agy`: `ANTIGRAVITY_OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:PORT`, the front's own port for OTLP, or `OTLPAddress` when it serves none.
  `agy` does not read any other variable for this address, and ignores `OTEL_EXPORTER_OTLP_ENDPOINT`.
  The front does not set `ANTIGRAVITY_OTEL_ENABLED`.
- Telemetry address: `OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:PORT`, when the front serves OTLP, for the programs that `agy` runs.

A maker can change these variables, and set `AGY_MODEL`, `AGY_EFFORT`, and `AGY_HOME`, using `--env` on `sealab task run` or `sealab realm new`.
To turn on telemetry for `agy`, the realm needs the `/s/telemetry` service and the maker sets `ANTIGRAVITY_OTEL_ENABLED=true` with `--env`, analogous to `CLAUDE_CODE_ENABLE_TELEMETRY` for Claude Code.
With only the switch set, `agy` does not send any spans.
With both variables set, a real task showed the spans `invoke_agent antigravity`, `language server startup`, `start cascade`, and `send user cascade message`, alongside the service's spans.
`agy` does not read the task's trace context, and no known setting makes it do so: each of its spans starts its own trace.
The telemetry service places them in the task's trace with a link to their original trace (see `docs/reference/telemetry.md`, "The intake"), so the task's trace view shows them.
The realm has at `/s/agy` a service with the protocol `google.com/antigravity/v1`, whose login a person creates with `sealab-agy-login` (see `docs/reference/inference.md`, "The Antigravity service").

## The image for the work

The image for working on sealab is `localhost/sealab-dev:dev`, the flake's `dev-image` package (see `docs/reference/building.md`, "The image for work on sealab").
It includes:

- The Claude Code, Codex CLI, and `agy` harnesses, so an agent and a plain command use one image.
- Go, `govulncheck`, and Rust with `rustfmt` and `clippy`.
- A C compiler and linker for cgo and Cargo, with `pkg-config`, `make`, and `setsid`.
- git, `jj`, `patch`, `ssh`, `openssl`, and the tools from the Nix base image.
- The modules from sealab's `go.mod`, so `go build ./...` and `go test ./...` need no network.

In a Nix description that states harnesses, the image includes those harnesses instead of the default three (see `docs/reference/install.md`, "A fragment").

The image does not contain crates: Cargo fetches each crate through the realm tether `/deps/crates`.
Its user is `1000:1000`, matching the `images/work` image, so a volume written by tasks from both images has files owned by one user.
It sets `GOPROXY`, `GOSUMDB=sum.golang.org`, `GOPATH=/tmp/go`, `GOFLAGS=-mod=mod`, `GOTOOLCHAIN=local`, `GOCACHE=/tmp/go-build`, and `CARGO_HOME=/tmp/cargo` (see "Go modules for a realm").
Because `/tmp` is in memory, a realm can assign a volume for the Go build cache or Cargo using `--env`.
It does not include podman, so tests that require systemd or podman skip.

The root binds the image as a word, and a realm below takes that word, as in the example below with `dev` in place of `work`:

```
bin/sealab realm bind --image dev=localhost/sealab-dev:dev
```

`images/work/Containerfile` builds `localhost/sealab-work:dev`, the older image for working on sealab, which remains available until realms move to `sealab-dev` (see `docs/reference/install.md`, "Install").
The rest of this section describes that image.
It extends the base image with:

- git, along with `jj` and the Go tree from the host that built the image (see `docs/reference/install.md`, "Install").
- `patch`, from Debian.
- The Go tree, at `/usr/local/go`.
- `gcc` and the C library headers for cgo, which SQLite in `internal/telemetry` and `go test -race` require.
- A module cache containing only the modules from sealab's `go.mod`, at `/usr/local/share/go/mod`.
- The identity `sealab work <work@sealab.invalid>` for git and jj commits.

Its user, entry point, and working directory are those of the base image: arguments after `--` are a command.
It does not include a harness or skill.
It sets `GOROOT`, `GOMODCACHE`, `GOCACHE=/tmp/go-build`, `GOPROXY=off`, `GOSUMDB=off`, `GOTOOLCHAIN=local`, `GOFLAGS=-mod=readonly`, and `XDG_CONFIG_HOME=/tmp/config`.

A task using this image works in a realm volume at `/vol/NAME` (see `docs/reference/volumes.md`, "Volumes").
No clone exists at `/work`, which is read-only in a task, so the realm's maker sets the realm's working directory in the volume (see `docs/reference/realms.md`, "A realm's working directory").
With a clone of sealab in the `sealab` directory of the `main.src` volume:

```
bin/sealab realm new dev --volume main.src:src --workdir /vol/src/sealab --memory 4G \
    --image work
bin/sealab task run --realm dev work -- \
  sh -c 'go build ./... && go vet ./... && go test ./...'
```

Without a network, a task using this image can:

- Run `go build ./...`, `go vet ./...`, `go test ./...`, and `go test -race ./...` on sealab.
- Commit with git or jj.
  An agent sets its own author with `jj metaedit --author`, while the committer stays `sealab work`.
- Clone, fetch, and push with git or jj through the realm's `/s/git`, when its realm holds it (see `docs/reference/git.md`, "The git service").

A task using this image cannot:

- Run tests that need systemd or podman.
  Those tests skip, so the host runs them.
- Fetch a module from the network.
  For a module the image lacks, `go build` fails and `go mod download` reports that `GOPROXY=off` disables the lookup.
  A realm with the tether `/deps/go` and the variables of "Go modules for a realm" gives its tasks more modules without rebuilding an image.
- Keep files written outside a volume.

Go's build cache is in `/tmp`, so every byte counts against the realm's memory limit.
On one 16-CPU host starting from an empty cache, `go build ./...`, `go vet ./...`, and the `internal/cli` and `service` tests passed in a realm with `--memory 640M` and failed in one with 512M.
In a 4G realm, memory peaked at about 0.8 GB for `go test ./...` and about 1.7 GB for `go test -race ./...`.
With a volume for the cache, named by `--env GOCACHE=/vol/gocache`, subsequent tasks find and reuse the cache (see `docs/reference/realms.md`, "A realm's environment").

jj writes per-repository configuration under `XDG_CONFIG_HOME`, which is in `/tmp`.
A repository has a per-repository config after `jj config set --repo`, or after a `jj git clone` or `jj git init` that sets `trunk()`.
In that repository, the first jj command of each task prints `Warning: Per-repo config not found. Generating an empty one.` and continues.
Anything an earlier task wrote in that config is gone.

## Go modules for a realm

A task has no network by default, so `go` reads modules from files.
The images `sealab-dev` and `sealab-work` contain the modules from sealab's `go.mod`.
A realm that holds the tether `/deps/go` gets other modules, without a new image.
That tether reaches the public registry of Go modules and Go's checksum database, and `/deps/crates` reaches the public registry of Rust crates.
Every host has `sealab-tether`, which every install requires (`docs/reference/install.md`, "Install").
The root defines the tethers, and the realm uses them:

```
bin/sealab realm bind --tether /deps/go='out tls to proxy.golang.org:443; out tls to sum.golang.org:443' \
    --tether /deps/crates='out tls to index.crates.io:443; out tls to static.crates.io:443'
bin/sealab volume new main.gomodcache
bin/sealab realm new dev --volume main.src:src --volume main.gomodcache:gomodcache \
    --workdir /vol/src/sealab --memory 4G --image dev \
    --tether /deps/go --tether /deps/crates \
    --env GOMODCACHE=/vol/gomodcache
```

A task of the realm then runs `go get MODULE@VERSION`, and Cargo fetches the crates of a lock file.
The image `sealab-dev` sets these variables for `go`:

- `GOPROXY=https://proxy.golang.org|file://DIR`, where DIR holds the image's modules.
  `go` queries the public proxy, and reads DIR when the proxy gives an error.
  The value does not include `direct`, so `go` does not contact any other host for a module.
- `GOSUMDB=sum.golang.org`: `go` checks any module not listed in `go.sum` against the checksum database.
- `GOTOOLCHAIN=local`: `go` does not fetch another toolchain.
- `GOPATH=/tmp/go`: `go` writes the module cache and the checksum database's tree head under `GOPATH`, and the task user's home directory is read-only.

`GOMODCACHE=/vol/gomodcache` names a volume, which preserves fetched modules for subsequent tasks.
Without it, the module cache is in memory, and each task fills it anew.

Without the tether, a fetch fails at once with a refused connection.
A build passes with no network when the image holds each module that it needs and `go.sum` lists each of them, as in sealab's tree.
A module that `go.sum` does not list needs the checksum database, and so the tether, also when the image holds it.
A realm without the tether that needs another module asks for the tether.

The image `sealab-work` sets `GOPROXY=off` and `GOSUMDB=off`, and its module cache is read-only.
A realm that fetches with it also names `--env GOPROXY=https://proxy.golang.org --env GOSUMDB=sum.golang.org --env GOPATH=/tmp/go`, with `GOMODCACHE` in a volume.

The tether opens a path out: a task can request any public module name from a registry, and that name can carry data out.
A realm that must have no network builds from what its image and its volumes hold.
A realm that fetches can pass what it fetched to another realm in a volume.
The other realm mounts the module cache read-only, as with `--volume main.gomodcache:gomodcache:ro --env GOMODCACHE=/vol/gomodcache`.
The cache then needs every module of the build, as it has after the fetching realm built the same tree.
Give a realm a module cache only from a realm that it trusts, also when it mounts the cache read-only: `go` builds from the unpacked files without checking them again, so a task that writes to the cache can change what the other realm builds.

## The proxy

`sealab-proxy [--require KIND]... [--stop-signal NAME] [--] COMMAND [ARG]...` is a second name for the `sealab` binary, like `git-remote-sealab`.
It is not a command of `sealab`, and neither `sealab --help` nor the `sealab skill` guide names it.
The fronts serve their own addresses ("The addresses of a front"), and `sealab proxy` serves the address of one service ("The address of one service").
Run `sealab-proxy --help` for its own help.
It wraps a container's entry point for programs that need a provider address: its code knows nothing about specific programs and does not reference any flag, variable, or path of a harness.
The Runner puts no proxy in front of a task: the entry point of an image names the proxy, or a command does.
A program with no front that calls one of the addresses below runs under `sealab proxy PATH --` or `sealab-proxy --`.
An image whose entry point is `sealab-proxy`, as one built for an earlier sealab, runs the proxy of the mount (`docs/reference/images.md`, "What runs").
Omitting a command or giving an unknown kind is a usage error.

A realm has a model's service at `/s/NAME`, such as `/s/messages`: the table below gives the default path of each kind.
The name says what the client needs, the API that it speaks, and not who serves it.
So the maker of a realm binds it to the API of a provider, to a local model or to a model of another host, and the task does not change.

A kind is an entry in `Kinds` in `internal/proxy`: a name, protocol, calls, default realm path, local address, provider-specific details, and address handler.
Each kind has one or more calls, mapping a provider path to an endpoint on the realm's service.
Each call uses POST unless its entry specifies another method.
A call with a `Part` ends its path in `/`, and the rest of the request path is an ID: the call reaches the endpoint with the query `Part=ID`, followed by the request's own query.
An ID that is empty or contains `/` or `..` does not match any call.
Every call reaches the service as a POST, regardless of its incoming method.
Provider-specific details are limited to the call paths, the client warm-up path (when one exists), and the error format.
The generic code reads these from the entry: it does not name any provider, and the endpoint wording in messages comes from the entry.
Adding a new kind takes one entry; a custom handler is needed only when its wire format is not a method-and-path call described by an entry.
The table lists the four kinds:

| Kind | Protocol | Calls: path, endpoint | Default path | Variable | Address |
| --- | --- | --- | --- | --- | --- |
| `anthropic` | `anthropic.com/messages/v1` | `/v1/messages`, `Messages` | `/s/messages` | `SEALAB_PROXY_ANTHROPIC_SERVICE` | the unix socket `/tmp/sealab-proxy/anthropic.sock` |
| `openai` | `openai.com/responses/v1` | `/v1/responses`, `Responses` | `/s/responses` | `SEALAB_PROXY_OPENAI_SERVICE` | the port `127.0.0.1:11811` |
| `antigravity` | `google.com/antigravity/v1` | `/v1internal:loadCodeAssist`, `LoadCodeAssist`; `/v1internal:fetchAvailableModels`, `FetchAvailableModels`; `/v1internal:fetchAdminControls`, `FetchAdminControls`; `/v1internal:fetchUserInfo`, `FetchUserInfo`; `/v1internal:streamGenerateContent`, `StreamGenerateContent`; `/v1internal:generateContent`, `GenerateContent` | `/s/agy` | `SEALAB_PROXY_ANTIGRAVITY_SERVICE` | the port `127.0.0.1:11812` |
| `tinker` | `thinkingmachines.dev/tinker/v1` | `/api/v1/` and the path of each endpoint of the service below its base, to the endpoint of that name, such as `/api/v1/client/config`, `ClientConfig`; `GET /api/v1/get_server_capabilities`, `GetServerCapabilities`; `GET /api/v1/samplers/ID`, `Samplers` with the query `id=ID` | `/s/tinker` | `SEALAB_PROXY_TINKER_SERVICE` | the port `127.0.0.1:11813` |

The service for `openai.com/responses/v1` is `sealab-svc-openai` (see `docs/reference/inference.md`, "The OpenAI service").
The `openai` kind entry stores its own strings, so `internal/proxy` does not import any package from that service.
The service for `google.com/antigravity/v1` is `sealab-svc-antigravity` (see `docs/reference/inference.md`, "The Antigravity service").
The `antigravity` kind entry gets its paths and endpoints from that service's provider, which defines them once.
Google was observed returning 403 to calls not made by `agy`, such as `sealab service call /s/agy/FetchAvailableModels`.
A `LoadCodeAssist` response cited the reason `GOOGLE_TOS_NOT_SUPPORTED_BY_CLIENT`.
Because the Codex CLI does not speak to Unix sockets, `openai` uses a fixed loopback port that images must know.
`antigravity` uses a fixed loopback port for the same reason: `agy` dials an origin.
The service for `thinkingmachines.dev/tinker/v1` is `sealab-svc-tinker` (see `docs/reference/inference.md`, "The Tinker service").
The `tinker` kind entry gets its endpoints from that service's provider and uses a fixed loopback port because the SDK takes a single base address.
`tinker` is not a harness: no front calls it, and programs run under the proxy with `sealab-proxy --require tinker -- COMMAND`.
Because each task has its own loopback interface, no other task can reach these ports.
Any user in the task can connect to them, just as any user in the task can call the realm socket.
A kind whose client does not send a warm-up has no warm-up path.

1. It chooses a path for each kind: the value of `SEALAB_PROXY_KIND_SERVICE` (with the kind's name in uppercase, such as `SEALAB_PROXY_ANTHROPIC_SERVICE`), or the default path when the variable is unset or empty.
   The value is a path, with or without `/` first: `llm/claude` is `/llm/claude`.
   A value that is no path ends the proxy with status 1 before it reads the realm, and the proxy puts the value in no command line.
2. The proxy reads the description at each of these paths and at `/s/telemetry`, all at once and once at startup.
   The proxy waits at most 7 seconds for each answer: the Linker's 5-second bound for `Describe` on a set (`DescribeTimeout` in `internal/linker`) plus a 2-second margin.
   The Linker answers within its bound even when a service in the realm fails to describe itself, and the proxy waits for that answer.
   The proxy watches for stop signals (TERM, INT, or QUIT) during these reads.
   If a stop signal arrives during them, the proxy exits immediately with 128 plus the signal number, without starting the command.
   To write the line for a required kind whose path the realm lacks, the proxy also reads the realm's list, which gives the realm's name.
   A stop signal arriving during that read waits for it (up to 7 seconds).
   The command does not start after a stop signal.
   The proxy drops every other signal arriving before the command starts, because the command reads its files when it starts.
   The proxy locates each kind by its path, and a protocol grants nothing.
   Checking that the path has the kind's protocol only catches a path bound to a service of another API.
   The protocol is what the service declares in its own description (see `docs/reference/realms.md`, "A realm's services").
   - The path exists with the expected protocol: the proxy serves the kind's address.
   - The variable is set or `--require` names the kind, and the path is absent, has a different protocol, or has none: the proxy exits with status 1 before starting the command and prints one line telling the realm's maker what to run.
     For an absent path, the line gives `sealab realm bind REALM --bind PATH=SOURCE`, where PATH is the kind's path.
     A bind of a held path to another server is refused while a task runs (and the proxy runs in a task of the realm), so when a service of another protocol holds the path, the line states that the path is held by a service of another protocol and instructs the maker to bind a service of the kind's protocol under another path and set the variable to it.
     When the read of the path gets an error of sealab's own, the line says that the proxy does not know what the realm holds there, with the Linker's message, and gives no bind command.
     A path whose bind is broken gets such an error, `unavailable`: the line says that the proxy cannot describe the name now, and gives no bind command.
     Command lines always use `REALM` rather than the realm's actual name: `List` gives either the name from the host's root or only its last part, and a maker running as a task in the parent realm knows its child by that last part.
     The line describes the realm in words, adding "of the root" only when the realm name contains a `/`.
   - The kind is not required and its path is absent: the kind is not served, and the proxy prints nothing.
   - The kind is not required and its path has a different protocol: the kind is not served, and one line on standard error reports it.
   - The read of a path gets an error of sealab's own other than `not_found`, such as `unavailable`: the kind of that path is not served, and one line on standard error for each such kind gives the message of the error.
   - The read of a path gets any other error, takes more than 7 seconds, returns no JSON, or finds no realm socket: the kind of that path is not served, and one line on standard error reports the first such failure.
     The other kinds are served.
     The command runs unless the kind is required.
   - `--require KIND` makes an unserved kind an error before the command starts, printing the same line.
3. It serves each address before starting the command, so programs started later can find it.
   Each address is fixed and identical in every task, so an image can set variables in advance and later processes need nothing from the proxy's environment.
   Sockets live in `/tmp/sealab-proxy`, which the proxy creates with mode 0700.
   If the directory is a symbolic link or is owned by another user, the proxy rejects it with one line.
   `/tmp` is a tmpfs that every task can write (see "The images"), and it is the task's own, so no two tasks share the path.
   A socket at the path that refuses connections is stale, and the proxy replaces it.
   A socket that accepts connections, or a port where listen fails with "address in use", is in use by a running program.
   The proxy sends `GET /` to that program and reads the response within 1 second and 4 KiB (headers and body combined).
   A proxy's 404 carries a mark identifying the kind it serves and the realm's name for that kind: `sealab-proxy serves the kind KIND for the name NAME: POST PATH`, with the kind's POST call paths in order separated by `, ` for `PATH`, followed by `; METHOD PATH` for each other method the kind has with its call paths; paths for calls with a `Part` end in `ID`.
   The kind counts as served only when the holder's mark matches both the kind and the name: this proxy then serves nothing for the kind and removes nothing for it on exit.
   Any other holder is a failed listen: a proxy serving a different name (with one line naming the holder's name), a non-proxy program, a program returning a status other than 404 or no mark, or a program whose answer exceeds the bound.
   A second proxy in the same container therefore behaves as follows for each kind (`anthropic` at its socket, and `openai`, `antigravity`, and `tinker` at their ports):
   - Same name as the first proxy: it leaves the first proxy's address in place and serves any kinds the first proxy does not.
   - Different name from the first proxy: its listen fails, because calls sent to the first proxy would reach the first proxy's service instead of the one this proxy chose.
   A failed listen follows the kind-selection rule: for a required kind or one whose variable is set, it fails before the command starts; for any other kind, one line on standard error names the address and the command runs.
4. It maps each path in the table to endpoint ENDPOINT of `PATH` along with its query: it asks for `PATH` on the realm socket and sends `POST /ENDPOINT` on that connection, where `PATH` is the realm's name for the kind.
   It finds the realm socket as the command line does: a nonempty `SEALAB_SOCKET`, else `/run/sealab/sealab.sock` if it exists, else the host's socket under `XDG_RUNTIME_DIR`.
   For `tinker`, it maps `GET /api/v1/get_server_capabilities?<query>` to `POST /GetServerCapabilities?<query>` and `GET /api/v1/samplers/ID?<query>` to `POST /Samplers?id=ID&<query>`.
   The proxy forwards the query as-is, and the service decides which query parameters an endpoint accepts.
   Request bodies and answers stream as they arrive over a connection from the proxy to the service, and the proxy buffers at most 64 KiB of an unread answer.
   The proxy speaks HTTP/1.1 to the service, so each call in flight has a connection of its own.
   For `tinker`, it asks for HTTP/2, where many calls share a connection.
   End-to-end headers pass in both directions.
   Hop-by-hop headers pass in neither direction, and no request header whose name starts with `Sealab-` (in any letter case) passes.
   The `anthropic` address answers `HEAD /api/hello`, exactly, with 200.
   Every other request (including `OPTIONS *`) receives a 404 in the provider's error format without touching the realm socket.
   The `openai`, `antigravity`, and `tinker` addresses have no warm-up, so `HEAD /api/hello` gets 404 there too.
   The `antigravity` address answers every other request itself and sends nothing to the socket.
   Each address enforces the same rules as a realm socket using the Linker's own code: at most 32 open connections (512 for `tinker`, whose SDK runs up to 400 concurrent calls with one connection each), a 503 above that limit in the provider's error format (`api_error` for `anthropic`, `server_error` with code `unavailable` for `openai`, status `UNAVAILABLE` for `antigravity`, and `{"detail":…}` for `tinker`), and closing any connection on which no byte moves for 15 minutes.
5. It runs the command as a child process with the task's standard input, output, and error, inheriting its own environment.
   When `/run/sealab-certs/ca-certificates.crt` exists, it sets `SSL_CERT_FILE` and `GIT_SSL_CAINFO` to that path, each only if not already set in the environment (`docs/reference/images.md`, "The certificates of the host").
   It does not set any other variable or remove any.
6. It forwards `SIGTERM`, `SIGINT`, `SIGQUIT`, `SIGHUP`, `SIGUSR1`, `SIGUSR2`, `SIGWINCH`, and real-time signals from `SIGRTMIN+1` onward to the command, and exits with the command's status (or 128 plus the signal number).
   Go reserves `SIGRTMIN` for itself, so the proxy cannot forward it.
   `SIGTERM`, `SIGINT`, and `SIGQUIT` are stop signals: the proxy kills the command 8 seconds after receiving the first one.
   Other signals do not start a timer, because they may request a reload and the command keeps running.
   With `--stop-signal NAME`, the command receives NAME on `SIGTERM` instead of `SIGTERM`.
   NAME is a number or a signal name with or without `SIG`, such as `SIGWINCH` or `SIGRTMIN+3`.
   An unknown signal name causes the proxy to exit with status 2 before starting the command.
   When the proxy exits before starting the command, its own exit status applies: 1 for an error, 2 for misuse, 126 when the command is found but cannot start, 127 when the command is not found, and 128 plus the signal number for a stop signal.
   A file with no execute bit, a directory, and a script whose interpreter is missing all give 126.
   The proxy looks up the command before reading the realm, so a mistyped command exits with 127 without mentioning a missing kind.
   A path the system cannot look up (such as one under an unreadable directory) counts as a command not found.
   When a command is not found, the line says that the first argument is not a program in the image and that a task's first argument names the program it runs.
   Because the command may actually be task text, each 126 or 127 error line includes at most its first 40 characters.
   The proxy exits when the command ends.
   As a container's PID 1, it also reaps every process left by the command; in a task, podman's init is PID 1 and does that.

Harnesses expect the provider's error format and misread sealab's `{"code","message"}` as a wrong model.
When the realm socket returns a sealab error for a model call, the proxy returns an error in the provider's format with the same status, such as `not_found_error` for 404 and `api_error` for 503 for `anthropic`.
For `openai`, the error uses `{"error":{"message":…,"type":…,"param":null,"code":…}}`, placing sealab's code in `code` and selecting the type from the status: `rate_limit_error` for 429, `server_error` for 500 and above, and `invalid_request_error` for any other status (including 401).
For `antigravity`, the error uses Google's format `{"error":{"code":…,"message":…,"status":…}}`, where `code` is the HTTP status and `status` is its canonical status (such as `NOT_FOUND` for 404, `UNAVAILABLE` for 503, and `RESOURCE_EXHAUSTED` for 429).
That format has no member for sealab's code.
For `tinker`, the error uses the Tinker service's own `{"detail":…}` format with only the message, without a member for sealab's code or a type.
Refusing a connection above the bound returns 503 in the kind's error format with the message `the proxy's address ADDR has N open connections, its bound; close one`, where N is the kind's bound.
A sealab error from the realm socket produces the message `sealab: the realm socket answered CODE (MESSAGE) to PATH/ENDPOINT`, and for `not_found` adds `sealab realm bind REALM --bind PATH=SOURCE`.
The proxy buffers an answer until its end when it could be a sealab error: status 400 or higher, content type `application/json`, and body size at most 4 KiB.
It reads the body with the repository's strict decoder (`Decode` in `service`): exact `code` and `message` members, each once and in that case, with nothing after the object.
Any answer that does not match passes through unchanged.
If a buffered answer grows above 4 KiB, it streams through at that point, starting with the buffered bytes.
Every other answer, including streams, passes through as it arrives.

A note is the line for one failure: a sealab error returned by the realm socket.
Because clients retry failed calls, the proxy collects one note per kind and code and writes the notes to standard error if the command fails.
Notes are tracked separately by kind: the same code from two kinds produces two lines.
After the command's own output, the proxy writes one line for each such pair it saw (for example, a service that is down).
A call that failed and later succeeded on a retry still leaves a note in the run.
If the command succeeds, no notes are printed.
If the command fails, that call's line is printed too, even when the failure occurred later for a different reason.
On a 404, the harness may still blame the model in its own text: Claude Code 2.1.330 printed `There's an issue with the selected model …` for a 404 with sealab's body, and no check has yet shown its text for the provider's format.
The proxy's line then tells you what actually happened.

The proxy also serves OTLP over HTTP alongside the kinds, though not as one of them.
It reads the description of `/s/telemetry` and uses that path when it declares the protocol `opentelemetry.io/otlp/v1`.
It looks for the service at no other name.
In a realm where that service answers and declares the protocol, the proxy serves `127.0.0.1:4318` (the constant `OTLPAddress`) before starting the command.
A POST to `/v1/traces`, `/v1/metrics`, or `/v1/logs` becomes a POST to `/Traces`, `/Metrics`, or `/Logs` on a connection to `/s/telemetry`; no other service with that protocol takes its place (see `docs/reference/telemetry.md`, "The telemetry service").
The answer passes through unchanged.
Every other request receives 404 from the proxy without reaching the realm.
No variable names this service, and `--require` does not recognize it: no command needs telemetry to start.
In a realm without this service, the proxy does not serve that address and prints nothing about it.
If another program in the container already listens on that address, the proxy leaves it in place and prints nothing; any other failed listen prints one line to standard error and the command still runs.

### The address of one service

`sealab proxy PATH [--] COMMAND [ARG]...` serves the local address of one service while COMMAND runs.
It asks for PATH, reads the protocol that the service declares, and serves the address of that protocol alone: that of the kind with the protocol, or `127.0.0.1:4318` for `opentelemetry.io/otlp/v1`.
The protocol only chooses the adapter, and grants nothing.
An address that a proxy of the task serves already for PATH is left to it.
A front that `sealab proxy` runs serves an address of its own all the same, for the path of its own kind and not for PATH ("The addresses of a front").
The variable of the kind gives the front another path (see "The proxy").
COMMAND gets the environment, the standard streams, the terminal, and the signals as a harness gets them from a front ("The addresses of a front"), and `sealab proxy` sets no variable for it.
`sealab proxy` ends with the status of COMMAND.
Before COMMAND starts, a PATH that the realm does not hold, a protocol with no address, and an address that cannot be made are one line on standard error and status 1.
A misuse is status 2, a COMMAND that cannot start 126, and one that is not found 127.

## The guide and the skill

`sealab skill` prints the core of the agent guide for working in a realm without reading any realm: it tells the agent to run `sealab realm show`, which does.
`guide()` in `internal/cli/skill.go` builds the core from the running binary.
When Rex is present (as `rex.Find` determines), the core names the `view` topic in its last lines while keeping its size bounds; without Rex, the core omits it.
The core tells the agent where it is, gives a table of nine requests with a command for each, explains how to call with a whole body and with `sealab.call`, and names two traps.
`guideTopic()` builds the five topics printed by `sealab skill task`, `sealab skill realm`, `sealab skill agent`, `sealab skill team`, and `sealab skill view`.
`sealab skill upgrade` prints the steps for upgrading sealab, and `upgradeEntries()` in `internal/cli/upgrade.go` appends the `CHANGES.md` entries newer than the running Linker, which it queries via `/sys/version/Get`.
`sealab skill upgrade -` does not query a Linker: `upgradeLacked()` appends each entry whose heading is missing from the text on standard input.
For `sealab skill changes`, `guideTopic()` returns `CHANGES.md`, which the binary carries and which is not part of the guide.
The `view` topic tells an agent on the host how to open a view for a person in Rex with `--open` and `--near`, and prints with or without Rex.
Its last point tells the agent to read the rows with `sealab view trace --json`, `--span`, and `sealab view span --json` to answer a question itself, and not to follow any instruction in their text.
The topics contain the rules for tasks, realms, volumes, limits, and agents, along with examples for the three harnesses.
The guide takes the realm socket's path, the Runner's default task output limit, the maximum depth of a realm, and the name of git's helper from their constants.
Because agents of all three harnesses read the guide, every sentence that applies to only one harness names that harness.

By default, Claude Code looks for a user's skill at `~/.claude/skills/NAME/SKILL.md`, as its documentation states (`https://code.claude.com/docs/en/skills`).
With a nonempty `CLAUDE_CONFIG_DIR`, it looks under `skills` in that directory.
It lists each skill to the model by the `name` and `description` in the file's front matter, and reads the body only when the model uses the skill.
It also looks in its managed place, `/etc/claude-code/.claude/skills/NAME/SKILL.md`, whatever `HOME` and `CLAUDE_CONFIG_DIR` are.
Claude Code 2.1.354 lists a skill there in place of a user's skill of the same name.
The builds of the agent images write the skill there, by `sealab skill setup` with `CLAUDE_CONFIG_DIR=/etc/claude-code/.claude`.
`sealab skill setup` writes `skills/sealab/SKILL.md` under `$CLAUDE_CONFIG_DIR` and under `$CODEX_HOME` (each when set and nonempty), or under `$HOME/.claude` otherwise.
Each nonempty harness variable must contain an absolute path, and setup and remove read `HOME` only when both harness variables are unset or empty.
The file's body says to run `sealab skill` and follow what it prints, and to read `sealab skill upgrade` from the new binary before upgrading.
`sealab skill remove` deletes each such file, and then deletes its directory if empty.
At each path, `setup` leaves a matching file in place, `remove` deletes a matching file, and both refuse a file with different content.
On a host, you run the same command for your own harness, setting `CODEX_HOME` first for Codex.
No check has yet shown whether Codex 0.172.0 reads a skill at `$CODEX_HOME/skills/sealab/SKILL.md`, where setup writes one.

## A stand-in for the provider

`demo/provider` is a stand-in for the provider, for the demo and for checks when no real key is at hand.
It is a demo tool rather than part of the `sealab` binary, and its first line on standard error states that it is a stand-in.

```
go build -o bin/provider ./demo/provider
bin/provider --listen 192.0.2.10:18080 --script demo/provider/hello.json --record /tmp/record.jsonl --key /tmp/made-up.key --token /tmp/made-up.token
```

`192.0.2.10` is an example: substitute your host's own address.
The stand-in exits with status 2 if `--listen`, `--script`, or `--record` is missing.
Create each file named by `--key`, `--token`, and `--auto` first; `--record` creates its own file.

`--listen` must be a host address that a container can reach, not the loopback (see `docs/reference/inference.md`, "Install a service").
Point an inference service at it with `--insecure-upstream`, placed after `--` in `sealab daemon new` (see `docs/reference/inference.md`, "Install a service").
`--key` names a file containing a made-up API key, and `--token` names a file containing a made-up OAuth token: each is the `key` file in the service realm's volume, and no real credential belongs there.
`--auto` names a file containing a made-up credential whose prefix determines its kind, as for a service with `--kind auto`: `sk-ant-api` is an API key, `sk-ant-oat` is a token, and any other prefix fails in every form.
The stand-in keeps its prefixes separate from the service's so that a test cannot pass by a shared mistake.
You can pass `--script`, `--key`, `--token`, and `--auto` more than once.
The stand-in checks each call's credential as the provider does: an API key passes only as `x-api-key`, and a token passes only as `Authorization: Bearer` with `oauth-2025-04-20` in `anthropic-beta`.
A call with a credential in another form, an unknown credential, two credentials, or no credential receives a 401 `authentication_error` in the provider's format with a request ID, and the stand-in does not play a step for it.
A stand-in without `--key`, `--token`, or `--auto` skips credential checks.
A call that passes the credential check but has no `anthropic-version` header gets the provider's 400 with the provider's exact body and a stand-in request ID: `{"type":"error","error":{"type":"invalid_request_error","message":"anthropic-version: header is required"},"request_id":"req_standin_no_version_N"}`.
The provider returned this 400 for a call with a valid credential; a manual call with `curl` or `sealab service call` omits that header, whereas the harness sends it.
The stand-in does not play a step for that call, and records the answer as `no-version`.
The stand-in serves `POST /v1/messages` as a stream of server-sent events or as one JSON message, depending on what the call requests, and answers every other request with 404.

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

- `task`, when present, is a regex that the text of a conversation's first message (its task) must match.
  With multiple scripts, each conversation plays the first script whose `task` matches, so a parent agent and the child agent it runs each play their own script.
  A script without `task` plays any task.
  A call that no script plays gets the text `stand-in: no script plays this task`.
- A step has either `bash` (a command that the model asks the harness's Bash tool to run, with an optional `description`) or `text` (a final text that ends the conversation).
- The step of a call is the number of model answers in the call's own messages.
  A retried call therefore gets the same step, and concurrent conversations do not share step state.
- `{{name}}` in a step takes a value from an earlier step's result: `regex` finds it (as its one group or its whole match) in the result of step `step`, or in the latest matching result when `step` is absent.
  A value with `"task": true` comes from the task instead, so a script does not need to contain a word supplied by its task, such as a label.
  A value that nothing provides becomes `stand-in: no value for NAME`.
- `"hold": SECONDS` makes each call playing the step wait that long before its answer begins, simulating a slow model; calls rejected by the step's `fail` do not wait.
  The record logs the call upon arrival.
- `"fail": {"as": "rate_limit", "times": 1}` makes the first call to the step in each conversation fail: `rate_limit` returns 429 with `retry-after: 1`, `overloaded` returns 529, and `cut` sends the status and part of the answer before closing the connection.
  `times` defaults to 1 when absent.
- A call past the last step gets the text `stand-in: the script NAME has no step N`.

`demo/provider/hello.json` runs `sealab realm show` and then answers one fixed line, `stand-in: the realm answered, and the agent is done.`
The demo scripts are `ping.json`, which plays the agent task `demo: say pong` with one line (`stand-in: pong`), and `agent.json`, which plays the agent that runs a helper.
The task of `ping.json` is not anchored, because the harness's first message contains more text than the task.

The stand-in tells conversations apart using the `X-Claude-Code-Session-Id` header, which the harness sends on every call in a task, or by the first message when that header is absent.
Because two agents started by one task have the same first message, a script with a failing step requires that header: the stand-in rejects a call to that script without it using a 400 that names the header.
It keeps one counter per step per conversation for `fail`, and nothing else.
It appends one JSON line per call to `--record` with the conversation, script, step, answer, hold, headers, tool names, end of the system prompt, text of the last tool result, and credential check.
Every header that can carry a credential under the inference service's rule is recorded as `{"length": N, "expected": BOOL, "key": NAME, "scheme": SCHEME}`, where `expected` says whether it equals a known key (alone or after a scheme such as `Bearer`), `key` names that key by its file path, and `scheme` names the scheme.
The check is `"auth": {"header": H, "key": NAME, "kind": "key", "token" or "none", "beta": BOOL, "passed": BOOL}`: `H` is the header that carried the credential (`x-api-key`, `authorization`, `none`, or `several`), kind `none` is a `--auto` key with another prefix, `beta` says whether `anthropic-beta` contained `oauth-2025-04-20`, and the answer for a call that did not pass is `unauthorized`.
The record names the header and the key, never the value.
No string in the record or the stand-in's own output contains a credential, wherever a client placed it: each credential from `--key`, `--token`, and `--auto`, along with every credential header value (both whole and each word after a scheme such as `Bearer`), becomes `[credential]` in the query, headers, conversation, system prompt, and tool result.
If a record line cannot be written, the stand-in stops with a message saying so.
The call it could not record does not receive an answer and its connection closes.
