# The inference service

The inference service forwards calls to the provider's API and attaches its own key.
This chapter describes the Anthropic service, `sealab-svc-anthropic`, which calls `POST https://api.anthropic.com/v1/messages`.
"The OpenAI service", "The Antigravity service", "The Jev service", and "The Tinker service" explain how the other services differ, and "The llama service" describes the service that does not have a key.
The program connects to the provider's API unless `--insecure-upstream` specifies another origin; the demo (`docs/reference/demo.md`) uses this flag for its stand-in provider.
`--insecure-upstream` sends the service's credential to the specified origin, and the service logs a warning at startup.
Each service in this document runs as a daemon in a realm ("Install a service").
The image for each service with a `--key` flag includes the certificate authorities (CAs) that the task needs.
The command is `sealab-svc-anthropic --name SERVICE --key FILE [--kind auto|key|token] [--insecure-upstream URL] [--max-calls 64] [--max-calls-per-realm 16]`.
This command is the entry point of `localhost/sealab-svc-anthropic:dev`, which contains that binary and the certificate authorities; the `sealab` binary itself does not include an inference service.
In this document, "the provider" refers to the company whose API the service calls.
Each inference service is the server of a daemon, and the root binds its name (see `docs/reference/services.md`, "A name that the root binds"), such as `main.anthropic`.
This service declares the protocol `anthropic.com/messages/v1` in its description and provides one endpoint, `Messages`, in the provider's format.
Two inference services run as two daemons (two tasks with two names), and every service except the llama service has its own secret, so realms can draw on two accounts from one provider or from two providers.
A maker binds a service into a realm just like any other service it has, under a path of its choice (`docs/reference/realms.md`, "A realm's services").
The proxy, `sealab-proxy`, looks for a service of a given kind at `/s/NAME`, such as `/s/messages` (see `docs/reference/agents.md`, "The proxy").

`POST /Messages?<query>` on the service becomes `POST https://api.anthropic.com/v1/messages?<query>`.
A realm that has the service bound as `/s/messages` asks for `/s/messages` and sends `POST /Messages` on that connection.
Request and response bodies use the provider's format and pass through as they arrive, in parts of at most 32 KiB, with each part flushed immediately.
A Server-Sent Events (SSE) response stream reaches the client event by event.
The service forwards the provider's status, headers, and body so a harness can retry based on them.
The relay makes these changes to the response: it removes hop-by-hop headers, any headers listed in `Connection`, and `Sealab-Realm`, and it drops the provider's trailers.
The relay keeps `Content-Length` for status codes outside 200 to 299, and removes it for 2xx responses so the client does not see the end of a 2xx response until the service has counted its tokens.
The relay drops informational responses (1xx).
For any 2xx response it can read, the service records the token count as facts of the call (see "The count of tokens").
The relay returns 502 for a 101 response and for every redirect (3xx).
A client uses the endpoint through tooling for that format, behind a proxy that maps the harness's path to the endpoint's path, rather than calling it by hand.

What the service changes in a call:

- It removes every header that can carry a credential.

  Header names are compared case-insensitively, with `_` treated as `-`.
  A header counts as a credential if its name contains `auth`, `api-key`, `apikey`, `secret`, `password`, `credential`, `cookie`, or `signature`, or if its last word is `token`.
  Examples include `Authorization`, `X-Api-Key`, `X-Api_Key`, `Proxy-Authorization`, `Cookie`, and `X-Session-Token`.
  Headers that name a token count, such as `X-Token-Count` or `X-Max-Tokens`, pass through.
- It strips surrounding whitespace from the credential in the key file and sets it in the header for its kind.
  The `--kind` flag selects the kind and is passed as an argument to the daemon after `--`:
  - `auto` (the default): the service determines the kind from the prefix of the credential just read from the file.
    `sk-ant-api` selects an API key, and `sk-ant-oat` selects a token; this comparison is exact and case-sensitive.
    The service does not recognize any other prefix.
    If a credential has another prefix, the service does not call the provider and returns 500 `api_error` with `x-should-retry: false`, just as it does when the key file cannot serve.
    The error message names the two prefixes and the `--kind` flag, and does not include any part of the credential, not even its prefix.
  - `key`: an API key for the provider.
    The service sets `x-api-key` and does not change any other header.
  - `token`: a long-lived OAuth token from Claude Code, such as one created by `claude setup-token`.
    The service sets `Authorization: Bearer <token>` and does not set `x-api-key`.
    It appends `oauth-2025-04-20` and `extended-cache-ttl-2025-04-11` to `anthropic-beta`, after the values the caller sent, which stay in the caller's order, without duplicating values the caller already included.
    The resulting header is a single comma-separated line.
  - `key` and `token` specify the kind explicitly for credentials whose prefix `auto` does not recognize.
    With either setting, the service does not inspect the prefix.
  - The service refuses to start with any other setting.
- It removes hop-by-hop headers and every header listed in `Connection` in both directions, and drops the provider's trailers.
- It removes every header starting with `Sealab-` (case-insensitively) from the call, and removes `Sealab-Realm` from the response.
- It sets `Accept-Encoding: identity` on the upstream call, replacing the caller's header or adding it if the caller did not send one.
  Without this header, a provider might compress the response, because a request without `Accept-Encoding` accepts any encoding.
  An uncompressed response is valid for every caller.
- It records the token count of a 2xx response as facts of the call (see "The count of tokens").
- It removes `traceparent`, `tracestate`, and `baggage` from the upstream call so the provider does not receive trace context in those headers.
  The service does not read the request body, so any trace context the caller puts in the body passes through.

A realm can send any non-credential provider header, such as `anthropic-version` and `anthropic-beta`, so the realm chooses its own model and betas.
The caller's side works the same way for both credential kinds: the harness sends the placeholder `sealab-placeholder-not-a-key` as an API key, and the realm does not learn which kind is configured.
The credential kind does not appear in the service's description, and the call line in the record is identical for both kinds and for every setting.

The two `anthropic-beta` values match what Claude Code 2.1.330 sends in its own token mode, whereas in API-key mode it sends neither.
The harness binary contains `oauth-2025-04-20`, and a recorded run of Claude Code 2.1.330 in each mode showed what each mode sends.
The harness sends `oauth-2025-04-20` with every OAuth token, so the service adds it for that reason.
`extended-cache-ttl-2025-04-11` pairs with the `ttl` field of `cache_control` in the request body.
In token mode, the harness also changes its request body: it adds `"ttl": "1h"` to each `cache_control`, its system prompt lists more tools and skills, and one tool description differs.
Because the service does not modify request bodies, a call using a token carries the API-key mode body.
The provider's `Content-Encoding` passes through unchanged, and the service does not decode the response.
If a provider compresses the response anyway, the service does not count tokens and forwards the bytes unchanged.

The service does not follow redirects, ignores environment proxies, and uses HTTP/1.1 to talk to the provider.
It does not keep persistent connections to the provider: each call opens a new connection and closes it when the call ends, so Go's HTTP transport never logs provider bytes that arrive on an idle connection.
Each call therefore incurs one TCP connection and one TLS handshake, adding one or two round trips before the response begins.
Regardless of what a request or response says, the service dials only its configured origin host (`api.anthropic.com` unless `--insecure-upstream` names another host).
When the client disconnects, the service ends the call to the provider.

When a failure occurs inside the relay, the service responds in the provider's error format, `{"type":"error","error":{"type":...,"message":...}}`:

| Failure | Status | `x-should-retry` |
| --- | --- | --- |
| The service has `--max-calls` calls in progress, or the caller's realm path has `--max-calls-per-realm` calls in progress | 429 `rate_limit_error`, with `retry-after: 1` | `true` |
| The key file cannot be read, or its mode is wrong | 500 `api_error` | `false` |
| The provider cannot be reached, returns 101 or a redirect, or sends more than 5 informational responses or a response status line and headers larger than 256 KiB | 502 `api_error` | `true` |
| The response does not begin within 11 minutes | 504 `timeout_error` | `true` |
| The request body is cut off | 400 `invalid_request_error` | |
| The response is cut off after its status line, or no bytes arrive for 11 minutes | The service closes the connection (or resets the stream on HTTP/2), leaving the response incomplete on the wire | |

If the service refuses a call before the relay because of its scope, method, or path, the service returns sealab's own error format, just like any other service.

Errors generated by the service never include the key, the contents of the key file, or the key file's path.
Because the service forwards the provider's body and headers unchanged (aside from the relay changes listed in "The inference service"), it cannot prevent the provider from including those details.
An error returned before the request body is fully read includes `Connection: close`, so the response does not wait for the rest of the body.
On HTTP/2, the response omits that header, and the server closes the connection once all calls in progress end.

By default, the service allows at most 64 concurrent calls overall and 16 concurrent calls per caller realm path.
The service counts calls by the caller's exact realm path, so a realm below it has its own count.
It rejects calls above either limit immediately, before opening the key file or dialing the provider.
Each call in progress keeps a connection to the provider and buffers of a few tens of KiB for as long as its response lasts.

The service enforces these timeouts: 10 seconds to read the request line and headers, 10 seconds to connect to the provider, 10 seconds for the TLS handshake, 11 minutes for the response status line and headers to arrive after sending the request body, and 11 minutes of inactivity within a response.
A non-streaming response can take ten minutes to begin, which is why the timeout is 11 minutes.
Request bodies and responses that keep moving have no overall time limit.
The server also closes any connection that has had no active call for 2 minutes.
On HTTP/2, the server closes the connection and ends all of its calls if the client does not read any written bytes for 30 seconds.

## The key file

The service reads the key from a single file whose path you pass to `--key`.
The file contains an API key or a token on one line; the same rules apply to both kinds.
With the `auto` setting, the service determines the kind from the line's prefix on each call, so replacing the file with a credential of the other kind takes effect on the next call using the header for that kind.
The key never appears in the environment or the argument list.
The service keeps the key out of its own log lines, error messages, and description.
Because the service forwards the provider's body and headers (aside from the relay changes), it trusts the configured provider not to send a credential back in a response.
The record omits any request ID that contains part of the credential (see "The record").

The key file must be a regular file with mode 0600 or 0400 exactly.
It can be at most 4096 bytes, and after trimming surrounding whitespace, every byte must be visible ASCII or a space; the service rejects any other file with a message that names the fault and does not include any part of the key.
Its directory must be a directory with mode 0700 or 0500 exactly, and must not be a symbolic link (symlink).
The service opens the directory and then the file inside it without following symlinks and without blocking on a FIFO.
If the file or directory does not meet these requirements, the service refuses to start; an error for a wrong mode names the mode, and no error includes the file's contents.
The service reads and checks the file on every call.
A daemon's key directory is a volume backed by a host directory, and `--key` names the file inside it, such as `/vol/key/key` ("Install a service").

To place a key, create the directory and write the file:

```
install -d -m 700 ~/.config/sealab/secrets/anthropic
(umask 077; systemd-ask-password -n "API key:" > ~/.config/sealab/secrets/anthropic/key)
```

The second command also replaces an existing key.
However, the shell empties the file before the command prompts for input, so calls fail until you finish entering the line.
If you interrupt the command or it times out, the file stays empty and the old key is lost.
To keep the old key until the new one is ready, write a new file in the same directory and rename it over the key file:

```
(umask 077; systemd-ask-password -n "API key:" > ~/.config/sealab/secrets/anthropic/new) && mv ~/.config/sealab/secrets/anthropic/new ~/.config/sealab/secrets/anthropic/key
```

After you rename the new file into place, the service sends the new key starting with the next call without a restart, and any call in flight finishes with the key it read.
This works because the volume is the key's directory: mounting only the file pins the old file until a restart.
Writing a new key directly into the same file, as in the second command above, creates a window during which calls fail; renaming leaves no such window.
Nothing protects the key at rest: anyone who can read the file as the host user has the key.
`docs/reference/volumes.md`, "A secret for a daemon", says which realms can reach it.

## The count of tokens

The service reads the token count from every 2xx response whose `Content-Encoding` is absent or `identity`.
The service passes the bytes of each part to the reader only after writing them to the caller, so the reader sees what the caller received and changes none of it.
The reader does not perform I/O, does not keep the body or events in memory, and retains only the values at its target paths, up to 4 KiB each.
A larger value does not produce a count, and a panic in the reader does not produce a count either.
A response is a stream when its `Content-Type` has the media type `text/event-stream`.
Each endpoint of `Provider` specifies its count format: Messages for the Anthropic and Jev services and for `Messages` on the llama service, none for `Decide` on the llama service and for the Tinker service, Responses for the OpenAI service, and Gemini for `StreamGenerateContent` and `GenerateContent` on the Antigravity service.
The reader extracts `usage` and `model` from these locations only:

- Messages: in a plain response, the top level of the response; in a stream, `message.usage` and `message.model` from `message_start`, followed by `usage` from each `message_delta`.
  For each token kind, the latest non-null value replaces the previous one, and values are not added up.
  The output token count from `message_start` is not recorded as a fact.
- Responses: in a plain response, the top level of the response; in a stream, `response.usage` and `response.model` from `response.completed` only.
- Gemini: in a plain response, `response.usageMetadata` and `response.modelVersion`; in a stream, the same fields from each event.
  Each event can report the usage so far, so the latest value of each field wins and values are not added up across events.
  Because Google omits fields whose value is 0, the service records a sum whenever at least one of its fields is present.
  Input tokens are `promptTokenCount` plus `toolUsePromptTokenCount`, cache read tokens are `cachedContentTokenCount` (which `promptTokenCount` already includes), and output tokens are `candidatesTokenCount` plus `thoughtsTokenCount`.

The service records the token count as facts of the call and writes the same facts on the `call` line under their keys.
The facts appear in the span that the server sends for the call, and never in any header or trailer of the response (see `docs/reference/connect.md`, "Records").
If a daemon runs in a realm that does not have `/s/telemetry`, its server does not send spans, so its facts appear only on the `call` line.

| Key | Value |
| --- | --- |
| `gen_ai.response.model` | The model named in the response. |
| `gen_ai.usage.input_tokens` | The total input tokens. For Messages, `input_tokens` plus the two cache counts (recorded only when `input_tokens` is present). For Gemini, the sum given in "The count of tokens". |
| `gen_ai.usage.cache_read.input_tokens` | The part of the input read from a cache. |
| `gen_ai.usage.cache_write.input_tokens` | The part of the input written to a cache. |
| `gen_ai.usage.output_tokens` | The output tokens. |

Each count is a whole number from 0 that fits in an `int64`, and each kind is recorded independently of the others.
If the service's fact rules reject a model name, the service omits the model name and keeps the counts.
A response cut off by either the provider or the caller has no count.

When a call does not record a count, its log line includes `no_count` with one fixed reason text: no provider response passed through, a non-2xx status, a compressed response, an unknown format or no count in the response, a value above its limit, a reader failure, or an incomplete response.
The `no_count` text never quotes any bytes from the provider.

## The record

The service writes one line to standard error at the end of each call.
Run `sealab task output --realm REALM TASK` to print the latest lines from the daemon's task, and `sealab task list --realm REALM` to find the task.
The `call` line includes the caller's realm path, the status code, the elapsed time, the bytes up and down, the provider's request ID, and the error if the call failed.
It includes each token-count fact under its key, such as `gen_ai.usage.output_tokens`, or `no_count` with the reason when the call does not record a count (see "The count of tokens").
It includes `trace_id` and `parent_span_id`, taken from the call's own `traceparent` when it has exactly one valid value, or otherwise from the `CONNECT` trace and the Linker's span for the connection.
`bytes_up` counts the body bytes read from the caller, and `bytes_down` counts the body bytes written to the caller, including errors returned by the service itself.
When the relay forwards the provider's response, the record includes one of three values for the request ID.
It includes the provider's request ID header when the ID is at most 128 bytes of visible ASCII and does not contain any run of 8 or more bytes from a credential sent upstream (either the key or a token obtained with the key).
If a credential is shorter than 8 bytes, the entire credential counts as one run, so any request ID containing or equal to that credential is omitted.
The record includes `?` when the service omits the request ID because of its contents.
The record includes nothing when the provider gave no request ID, including when the provider's `Connection` header lists the ID's header (the relay removes hop-by-hop headers before reading the ID).
A call that the relay answers with 502 because of a redirect has no request ID in the record.
The call error names the failure using fixed text and never quotes bytes from the provider.
A call that exceeds a limit gets status 429, and its error names the limit.
A call abandoned by the client logs whatever status was sent (or 0) and the error `the client went away`.
Even a call that served completely with status 200 can log this error: Codex closes its call as soon as it receives the end of the response.
A credential rejected by the provider returns status 401, with the provider's request ID when the rule in "The record" keeps it, `?` when the rule omits it for its contents, and no request ID when the provider gave none or listed the ID's header in `Connection`: check the service's `--kind` setting first, and then check whether the token or key has expired.
A credential whose prefix `auto` does not recognize returns status 500, no request ID, and an error stating that the prefix is neither `sk-ant-api` nor `sk-ant-oat`: set the kind to `key` or `token`.
At startup, the service logs `the inference service serves` with the setting: `kind=auto`, `kind=key`, or `kind=token`.
With `auto`, the credential kind is known only when a call arrives, and the record does not log it.
That applies to the Anthropic service; the OpenAI service logs the kind of each call on its call line (see "The OpenAI service").
The service uses the caller's scope only for this log line and for the per-realm-path concurrency limit.

## What the service does not do

The service does not keep a budget.
It reads and records token counts, and does not calculate prices.
It does not protect the key at rest.
The Anthropic service does not offer any endpoint other than `Messages`.
It does not limit any individual realm's use of the account: every realm that has the service draws on that service's account.
The concurrent-call limits are the only limits on that use.

## The OpenAI service

`sealab-svc-openai` is an inference service for OpenAI's Responses API, allowing the Codex CLI to run in a task.
It mirrors `sealab-svc-anthropic` and shares the code in `internal/inference`: the relay, limits, record, and key file work as described earlier in this chapter.
Only the provider-specific behavior differs:

- The command is `sealab-svc-openai --name SERVICE --key FILE [--kind auto|key|account] [--insecure-upstream URL] [--max-calls 64] [--max-calls-per-realm 16]`.
  For this service, "the key" and "the key file" refer to the credential and its file, of either kind.
- The service declares `openai.com/responses/v1` and provides one endpoint, `Responses`.

  Its request body is the JSON body for the Responses API, sent as provided by the caller.
  `POST /Responses` becomes `POST https://api.openai.com/v1/responses` for a key and `POST https://chatgpt.com/backend-api/codex/responses` for an account login, with no query.
  A call that includes a query gets 400 `invalid_request_error`, matching the provider's own proxy for Codex.
  The response, whether an SSE stream or JSON, passes through as it arrives.
  Its status and headers pass through with the relay changes listed above.
- The service supports one operation of the provider's API: creating a new response via `POST /v1/responses`, as the Codex CLI sends it when configured with a custom provider.
  It does not support operations on stored or background responses, the compaction path, or token counting.
  A stream can carry a failure after a 200 status.
  The service passes that failure through.
- The key file contains a credential of one of two kinds, selected by `--kind` (passed as an argument to the daemon after `--`):
  - `auto` (the default): the file's contents determine the kind on each call.
    A JSON object is treated as a login, and a single line is treated as a key.
    Replacing the file with a credential of the other kind takes effect in the new form on the next call.
  - `key`: an API key.
    The service sets `Authorization: Bearer <key>` and sends the call to `https://api.openai.com/v1/responses`.
    A file containing a JSON object gets 500 `server_error`, so a login is never sent as a key.
  - `account`: the `auth.json` file written by the Codex CLI after an account login (see "An account login").

    The service reads only three fields: `tokens.access_token` and `tokens.account_id` (both non-empty strings), and `auth_mode`.
    A file whose `auth_mode` is not `chatgpt` is not accepted as a login for this service, even if it contains both tokens, and the service sends nothing upstream.
    A file without `auth_mode` that contains both tokens is treated as a login from an older CLI and serves normally.
    If the file is not a JSON object of this form, lacks either token, or has another `auth_mode`, the service returns 500 `server_error` (just as for an unusable key file), and the record names the field without logging any value.
    The service serves one account: the account ID of the first login it reads successfully.
    A later login with a different account ID gets 500 `server_error` before any upstream call, and the record logs that the login's account changed and that a restart takes the new account.
    That log line does not name any ID.
    A key that follows, or a login for the first account again, serves normally.
    The file can be at most 64 KiB, about ten times the size of a login.
    The service sets `Authorization: Bearer <access_token>` and `chatgpt-account-id: <account_id>`, does not add any other header, and sends the call to `https://chatgpt.com/backend-api/codex/responses`.
  - Each kind has one origin, and the service dials only the origin for the call's kind.
  - `--insecure-upstream URL` redirects both kinds to the stand-in: key calls go to `URL/v1/responses`, and login calls go to `URL/backend-api/codex/responses`.
  - The service refuses to start with any other setting.
- The access token of a login is a JWT.

  Before making a call, the service reads its `exp` claim without verifying the signature.
  If `exp` is in the past (an `exp` before 1970 is also past) or within 60 seconds of now, the service does not call the account backend (`chatgpt.com/backend-api`) and returns 401 `invalid_request_error` with a message stating that the login is stale and that a successful refresh by the Codex CLI, or a new login, makes it fresh.
  If a token has no `exp` claim or is not a JWT, the service forwards it as is.
  A 401 from the backend passes through unchanged, and the record states only that the backend refused the account login: the service knows only that its own check let the call through.
  The service does not retry calls, because it does not buffer the request body to send twice.
  The service never refreshes a token and never writes to the login directory.
- The service removes every caller credential using the rule above, and also strips account- and route-selection headers for both kinds.

  It removes `OpenAI-Organization`, `OpenAI-Project`, `ChatGPT-Account-Id`, `X-OpenAI-Account-Routing-Override`, and `X-OpenAI-Fedramp` using the same name comparison, so a caller's account header never passes through and the service sets the login's own header.
  The key file directory may contain other entries, such as `auth.json.lock` and temporary `.auth-XXXX` files from the Codex CLI; the service ignores all of them.
  Codex headers that the provider needs, such as `x-codex-turn-metadata`, `session-id`, `thread-id`, and `originator`, pass through.
  The service sets `accept-encoding: identity` on the upstream call in place of Codex's header.
- A failure inside the relay uses the provider's error format, `{"error":{"message":...,"type":...,"param":null,"code":null}}`, with the same status codes as the table above.

  If the service refuses a call before the relay because of its scope, method, or path, it returns sealab's own error format.
  The error types are `rate_limit_error` for 429, `invalid_request_error` for 400 and for a stale-login 401, and `server_error` for the rest.
  These errors do not include `x-should-retry`, because Codex does not read it.
  Codex retries 500 responses according to its own retry count; in one run of Codex CLI 0.172.0 with default settings, a call answered with 500 cost Codex about thirty tries before it failed.
  A 429 response can come from two different sources.
  A backend 429 with `usage_limit_reached` passes through with its headers, and the Codex CLI then ends the turn without waiting.
  A 429 from the service's own limits has a different body and includes `Retry-After: 1`.
- The call line in the record names the credential kind, `credential=key` or `credential=account`, and never logs the token, the account ID, or any part of either.

  If the file cannot be read, the call line omits `credential=` because the service could not read the kind.
  For login calls, the service never records a request ID from the provider and leaves `request_id` empty, because it cannot tell which part of a login a provider might send back.
  The service still trusts the provider with the response: response headers (aside from the relay changes listed in "The inference service") and the response body pass through to the task unchanged, so a provider that sent a credential back there would pass it on.
  At startup, the log line `the inference service serves` names the setting: `kind=auto`, `kind=key`, or `kind=account`.
  At startup, the service also checks the fields of a login and logs a line such as `the login cannot serve at the start` if they cannot serve.
  It starts anyway, because a new file can be renamed into place later.
  The service description and protocol are the same for both kinds.
- The service reads token counts in the Responses format and does not set a budget.

On a Nix installation, the `openai` fragment declares the service as a daemon of a realm (`docs/reference/install.md`, "A fragment").
If you build the image from its Containerfile, install the service as `main.openai` with its own secret.
Build the binary and image first (see `docs/reference/install.md`, "The other services").

Run these two commands by themselves: the second waits for the key.
Paste the API key, then press Enter.

```
install -d -m 700 ~/.config/sealab/secrets/main.openai
(umask 077; systemd-ask-password -n "API key:" > ~/.config/sealab/secrets/main.openai/key)
```

Then start the daemon ("Install a service" explains what each command does):

```
bin/sealab realm bind --image openai=localhost/sealab-svc-openai:dev --tether /net/openai='out tls to api.openai.com:443'
bin/sealab volume new openai.key --dir ~/.config/sealab/secrets/main.openai
bin/sealab realm new openai --image svc=openai --tether /net/openai --volume openai.key:key:ro --bind /s/telemetry=/sys/telemetry/write
bin/sealab daemon new openai --realm openai --serve main.openai svc -- --name main.openai --key /vol/key/key --kind key
bin/sealab realm bind --bind /main.openai=./openai/main.openai
```

A maker binds the service into a realm with `bin/sealab realm new codex --bind /s/responses=/main.openai`, or with `--bind /s/responses` if the maker already has that path.
The service ran on a host with an account login, and no call has reached the provider with an API key.

### An account login

The service reads the login and never refreshes it.
It reads the file on each call and never writes to it.

##### Which place for the file

Give the service its own login in its own directory.
Choose this setup for the following reason.
Logging out of the CLI removes `$CODEX_HOME/auth.json`.
If that entry is a symlink, logging out removes only the symlink while the target file and its tokens remain, so the service keeps serving the old login.
A later login writes a new regular file in `CODEX_HOME`, leaving the service on the old one.
Sharing the operator's single login by making `~/.codex/auth.json` a symlink to a file inside the volume directory therefore works only until you log out.
Logging out leaves the target file behind.
To remove the target file, the operator must act a second time.
Do not mount all of `~/.codex`, or the service would see the CLI's transcripts and settings.

##### The steps of a login of the service's own

1. Create a directory with mode 0700 at an absolute path, such as `~/.config/sealab/secrets/main.openai`: `mkdir -m 0700 DIR`.
   You need the Codex CLI on the host for step 3.
2. Turn on device code login in the account's security settings.
3. Log in with the directory as the CLI's home: `CODEX_HOME=DIR codex login --device-auth`.
   The CLI prints an address to open and a code to enter; the code is valid for 15 minutes.
4. Leave `DIR/auth.json` with mode 0600 and writable by its owner so the CLI can replace it.
   If the service cannot read the file, it refuses to start with an error that names the file's failure.
5. Start the daemon with the directory mounted as a read-only volume, `--kind account`, and a tether to `chatgpt.com`:
   ```
   bin/sealab realm bind --image openai=localhost/sealab-svc-openai:dev --tether /net/openai='out tls to chatgpt.com:443'
   bin/sealab volume new openai.key --dir DIR
   bin/sealab realm new openai --image svc=openai --tether /net/openai --volume openai.key:key:ro --bind /s/telemetry=/sys/telemetry/write
   bin/sealab daemon new openai --realm openai --serve main.openai svc -- --name main.openai --key /vol/key/auth.json --kind account
   bin/sealab realm bind --bind /main.openai=./openai/main.openai
   ```
   `--kind account` is needed so a single-line file is never sent to `api.openai.com` as a key.
   If the realm `openai` is already running the service with a key, remove it first ("Install a service").
6. Read the log of the daemon's task: `bin/sealab task list --realm openai` names the task, and `bin/sealab task output --realm openai TASK` prints its last lines.
   The line `the inference service serves` means the service started, not that the login can serve.
   If the service can read the file but the login fails its checks, it logs `the login cannot serve at the start; the service reads the file again at each call` along with a reason.
   The service still starts and serves calls once the file contains a valid login.

The volume mounts the directory rather than the file, because the CLI replaces the file by renaming a new file over it.
The volume exposes the entire login file to the service, including the refresh token, which the service does not read.

##### Staleness

A token's lifetime is the difference between its `exp` and `iat` claims.
Nobody has read this value from a real login.
The service returns 401 for a login whose token expires within 60 seconds.
The login stays stale until a successful refresh or a new login with the CLI using the same `CODEX_HOME`.
The CLI refreshes a token when used within 5 minutes of expiry, and after a second consecutive 401.
`codex login status` does not refresh the token.
As a result, a login that nobody uses through the CLI goes stale.

A host timer that queries the CLI's app server with `getAuthStatus`, `refreshToken: true`, and `includeToken: false` could keep a login fresh without making a model call.
That is possible, and nobody has built it.

##### One account, one route

The service serves the account from the first login that passes its checks, over the standard `chatgpt.com` route.
It removes headers that select a route, and refuses any login for a different account or with an `auth_mode` other than `chatgpt`.
Workspaces with custom routes and FedRAMP accounts are not supported.
If you select another workspace with the CLI, the file's account changes: the service then refuses the login, and a restart picks up the new account.

##### Many tasks on one login

All tasks and the operator share the single allowance of the account's plan.
The service's limits of 64 concurrent calls overall and 16 per realm bound concurrent calls, not the plan allowance.
One task can exhaust the allowance for all.
At its limit, the backend returns 429 with `usage_limit_reached`, which passes through.

The provider states:

- "API keys are still the recommended default for automation."
- "Use one `auth.json` per runner or per serialized workflow stream."
- "Do not share the same file across concurrent jobs or multiple machines."
- "Do not use this workflow for public or open-source repositories."

The first quote is from `https://learn.chatgpt.com/docs/auth`, and the others are from `https://learn.chatgpt.com/docs/auth/ci-cd-auth`.
This design has only one reader of the file (the service) for all calls, and the documentation page does not address concurrent calls.

## The Antigravity service

`sealab-svc-antigravity` is an inference service for the Antigravity CLI, `agy`, allowing it to run in a task on the operator's Google subscription without putting a credential in the task.
It works like the OpenAI service with an account login (see "An account login") and shares the code in `internal/inference`.
This section describes only what differs.
The steps for logging in and renewing the login appear at the end of this section.

- The command is `sealab-svc-antigravity --name SERVICE --key FILE [--insecure-upstream URL] [--max-calls 64] [--max-calls-per-realm 16]`.
  It has no `--kind` flag: the login is the only credential kind, and the service does not use an API key.
  `--key` names the login file written by `agy`, or the access file of that login ("The renewal").
- The service declares `google.com/antigravity/v1` and provides the six endpoints listed for the `antigravity` kind in the table of `docs/reference/agents.md`, "The proxy".

  Each endpoint goes to the corresponding path in that table at `https://daily-cloudcode-pa.googleapis.com`, the service's only origin.
  `StreamGenerateContent` requires the exact query `alt=sse`, and every other endpoint disallows queries.
  Request and response bodies use the provider's format, and the service does not read the request body.
  A call with any other query, or with no query for `StreamGenerateContent`, gets 400 `INVALID_ARGUMENT` without reaching the provider, because Google also accepts credentials in query parameters such as `key` and `access_token`.
- The login is the file `agy` writes: `{"token":{"access_token","token_type","refresh_token","expiry"},"auth_method","id_token_email"}`.

  `agy` 1.5.32, observed offline, writes a current unified login with two additional fields, `"unified":true` and `tier_display_name`.
  It writes that file to `.gemini/antigravity-cli/antigravity-oauth-token-unified` instead of `antigravity-oauth-token`, alongside an empty mode 0600 file named `antigravity-oauth-token-unified-session`.
  `agy models` renews a unified login only when that session file is present; without it, `agy` says "Please sign in" and does not make a call.
  `agy` sends `X-Aicode-Account-Track: consumer` only when its login has `"unified":true`.
  `sealab-agy-login` places either kind under the single name `antigravity-oauth-token` in the secret directory, and the service reads that name.
  With an access directory, the service reads the access file of the same name there instead ("The renewal").
  The service reads only three fields on each call (`auth_method`, `token.access_token`, and `token.expiry`), and never writes to the file or renews the login.
  When `agy` renews the login, it puts a new mode 0600 file in its place, which serves starting with the next call.
  The file can be at most 64 KiB.
  If the file is not a JSON object of this form, lacks any of the three fields, has an `auth_method` other than `consumer`, or has an `expiry` that is not a valid RFC 3339 time, the service returns 500 `INTERNAL` and logs the field name without any value.
  If `expiry` is in the past or within 60 seconds of now, the service returns 401 `UNAUTHENTICATED` without calling the provider.
  The error message states that the login is stale and that running `agy` to renew it, or a new login, makes it fresh.
  At startup, if the login cannot serve, the service logs `the login cannot serve at the start` and starts anyway.
- The service is not locked to one account.
  It does not read `id_token_email`, so a login for another account serves starting with the next call.
- The service removes every caller credential using the rule above, and also strips `X-Goog-User-Project` using the same name comparison used for OpenAI account headers.
  It sets `Authorization: Bearer <access_token>` and does not add any other header of its own.
  Other `agy` headers pass through, including `Content-Type`, `User-Agent`, and `X-Aicode-Account-Track` (which `agy` sends when its own login file has `unified` set to true).
- A failure inside the relay uses Google's error format, `{"error":{"code":429,"message":"...","status":"RESOURCE_EXHAUSTED"}}`, with the canonical status for each code:

  | Code | Status |
  | --- | --- |
  | 400 | `INVALID_ARGUMENT` |
  | 401 | `UNAUTHENTICATED` |
  | 429 | `RESOURCE_EXHAUSTED` |
  | 500 | `INTERNAL` |
  | 502 | `UNAVAILABLE` |
  | 504 | `DEADLINE_EXCEEDED` |

  The proxy's own errors use the same format, with `NOT_FOUND` for 404.
- The service reads token counts in the Gemini format for `StreamGenerateContent` and `GenerateContent` (see "The count of tokens").
  The other four calls do not record a count, and their log lines show the fixed text for an unknown format.
- The record matches that of an account login: the log line includes `credential=account`, does not record a request ID from the provider, and never logs a token, any part of one, a person's address, or any login field.
- `GenerateContent` is the call `agy` makes for its `generate_image` tool.
  `agy` 1.6.1, observed against a stand-in, sends it with no query and saves the image from a response that is a single JSON object.
- `FetchUserInfo` is the call `agy` makes to check the account, with the body `{"project":"NAME"}`.
  The service serves it because refusing it ended the `agy` turn with "Eligibility check failed".
  A task can read the provider's response, which may contain facts about the account.
- Because the service does not read request bodies, it does not block provider-side tools requested in a body, such as web search.

The `antigravity` kind of the proxy serves the six paths at `127.0.0.1:11812` (see `docs/reference/agents.md`, "The proxy").

##### The steps of a login of the service's own

On a Nix installation, the `antigravity` fragment declares both the service and a daemon that renews the login, and creates the login with its own image (`docs/reference/install.md`, "A fragment").
The steps below apply to a host that builds its images from the Containerfiles.

The `sealab-agy-login` program in the agent image (see `docs/reference/agents.md`, "The agent image") creates and renews the login.
It runs `agy` with a private home directory and writes the login into the secret directory as a new mode 0600 file before renaming it into place, so the service never reads a partial file.
The directory contains only the login file.
To keep the token that renews the login out of the service's view, use a second directory for an access file ("The renewal").
The login steps stay the same, because the next run of the renewal writes the access file.

1. Create a directory with mode 0700 at an absolute path: `mkdir -p -m 0700 ~/.config/sealab/secrets/antigravity`.
   The steps below call it `DIR`.
2. Build the agent image (see `docs/reference/install.md`, "Install").
3. Log in with the image, mounting the directory writable at `/run/sealab/secret`.
   The container runs as user 0 because container root maps to the directory's owner:
   ```
   podman run --rm -it --pull=never --user 0:0 --read-only --tmpfs /tmp --tmpfs /var/tmp \
     --entrypoint /usr/local/bin/sealab-agy-login \
     -v ~/.config/sealab/secrets/antigravity:/run/sealab/secret \
     -v /etc/ssl/certs/ca-certificates.crt:/etc/ssl/certs/ca-certificates.crt:ro localhost/sealab-agent:dev
   ```
   The second mount is the host's certificate authority bundle.
   It tracks host updates, whereas the image's own bundle does not.
   The program runs `agy login --no-browser` in your terminal and then places the login at `DIR/antigravity-oauth-token`.
   It uses `antigravity-oauth-token-unified` if `agy` wrote that file, and `antigravity-oauth-token` otherwise.
4. Build the service image (see `docs/reference/install.md`, "The other services").
5. Start the daemon with the directory mounted as a read-only volume ("Install a service" explains what each command does):
   ```
   bin/sealab realm bind --image antigravity=localhost/sealab-svc-antigravity:dev --tether /net/antigravity='out tls to daily-cloudcode-pa.googleapis.com:443'
   bin/sealab volume new antigravity.key --dir ~/.config/sealab/secrets/antigravity
   bin/sealab realm new antigravity --image svc=antigravity --tether /net/antigravity --volume antigravity.key:key:ro --bind /s/telemetry=/sys/telemetry/write
   bin/sealab daemon new antigravity --realm antigravity --serve antigravity svc -- --name antigravity --key /vol/key/antigravity-oauth-token
   bin/sealab realm bind --bind /svc/antigravity=./antigravity/antigravity
   ```
6. Start the renewal daemon ("The renewal").

##### The renewal

`agy models` renews a login whose token expires within 4 minutes without making a model call.
`sealab-agy-login --renew` does nothing if the login expires in more than 230 seconds; otherwise, it runs `agy models` with a copy of the login in a private home directory.
The program ends `agy` after 60 seconds and kills it 5 seconds later if it is still running.
If the login has `unified` set to true, the copy goes to `antigravity-oauth-token-unified` in the private home directory, alongside an empty mode 0600 `antigravity-oauth-token-unified-session` file.
Any other login goes to `antigravity-oauth-token`.
After `agy models` finishes, the program reads the renewed login from the same filename.
If the copy has a later expiry, the program puts it in place of the login file.
Under `--renew`, nothing from `agy` reaches the output, because it contains a token or a person's address.
A login created by a person while renewal ran is kept.
If renewal fails, the program exits with one line stating that the next run will try again and that repeated failures require a new login using step 3 above.

A second daemon renews the login.
Every second minute, it starts a task that runs `sealab-agy-login --renew` once and exits.
Its realm mounts the login directory writable and has a tether to `oauth2.googleapis.com`.
The `SEALAB_AGY_LOGIN_DIR` variable tells the program where the directory is.
The task must run as container root, which maps to the owner of the directory on the host.
Because the agent image runs as another user, build an image on top of it that runs as root and has no entry point:

```
printf 'FROM localhost/sealab-agent:dev\nUSER 0:0\nENTRYPOINT []\n' \
  | podman build -t localhost/sealab-agy-login:dev -f - bin
```

After the `antigravity.key` volume exists, start the daemon:

```
bin/sealab realm bind --image agy-login=localhost/sealab-agy-login:dev --tether /net/antigravity-login='out tls to oauth2.googleapis.com:443'
bin/sealab realm new antigravity-login --image login=agy-login --tether /net/antigravity-login --volume antigravity.key:key
bin/sealab daemon new renew --realm antigravity-login --cron '*/2 * * * *' --env SEALAB_AGY_LOGIN_DIR=/vol/key login -- sealab-agy-login --renew
```

Run `bin/sealab task list --realm antigravity-login` to list the tasks, and `bin/sealab task output --realm antigravity-login TASK` to view a task's output line.
Each start runs on a scheduled minute, so the program's 230-second margin holds.
On a host that makes no tether, give the realm a network instead ("The network").

When `SEALAB_AGY_ACCESS_DIR` names a second directory, each run of `sealab-agy-login` keeps an access file there, at the name `antigravity-oauth-token`.
The access file holds `auth_method`, `token.access_token` and `token.expiry` of the login, and nothing else.
The service serves from it, so it needs no view of the directory of the login, which holds the token that renews the login.
The program writes the login first and the access file second, as a new mode 0600 file that it renames into place.
Under `--renew`, it also writes the access file before it looks at the age of the login.
So the next run repairs an access file that is missing or differs from the login, and a login that a person made reaches the service.
A run writes no file that is already equal.
The program writes no access file from a login in which one of the three members is missing or is not a string.
It exits with one line when it cannot write the access file, and a failed write does not stop a renewal of the login.
It refuses to run when the two directories are the same.
Without the variable, the program writes the login alone.

To use two directories, create the second one with mode 0700: `mkdir -p -m 0700 ~/.config/sealab/secrets/antigravity-access`.
The renewal mounts both directories writable, and the service mounts the access directory alone.
If the two realms of the steps above exist, remove them first with `bin/sealab realm remove antigravity` and `bin/sealab realm remove antigravity-login`, because a realm gets its volumes when it is made.
Then build the image of the renewal again from a new agent image, bind its word again, and start the renewal:

```
bin/sealab realm bind --image agy-login=localhost/sealab-agy-login:dev
bin/sealab volume new antigravity.access --dir ~/.config/sealab/secrets/antigravity-access
bin/sealab realm new antigravity-login --image login=agy-login --tether /net/antigravity-login --volume antigravity.key:key --volume antigravity.access:access
bin/sealab daemon new renew --realm antigravity-login --cron '*/2 * * * *' --env SEALAB_AGY_LOGIN_DIR=/vol/key --env SEALAB_AGY_ACCESS_DIR=/vol/access login -- sealab-agy-login --renew
```

When a run of the renewal has written the access file, start the service:

```
bin/sealab realm new antigravity --image svc=antigravity --tether /net/antigravity --volume antigravity.access:key:ro --bind /s/telemetry=/sys/telemetry/write
bin/sealab daemon new antigravity --realm antigravity --serve antigravity svc -- --name antigravity --key /vol/key/antigravity-oauth-token
```

The root's bind of `/svc/antigravity` from the steps above stays.

`sealab-agy-login` unsets `CLOUD_CODE_URL` before running `agy`, so `agy` connects to Google instead of the proxy address.
It sets `AGY_CLI_DISABLE_AUTO_UPDATE=true`, so `agy` does not fetch releases of itself.

## The Jev service

`sealab-svc-jev` is an inference service for Jev, TypeSafe's model of judgments, allowing a task to ask questions about a text without putting a key in the task.
It shares the code in `internal/inference` and follows the rules of the Anthropic service; this section describes only what differs.

- The command is `sealab-svc-jev --name SERVICE --key FILE [--insecure-upstream URL] [--max-calls 64] [--max-calls-per-realm 16]`.
  It has no `--kind` flag: the key is the only credential kind.
  The key file follows "The key file".
- The service declares `typesafe.ai/systemone/v1` (the `jev.Protocol` constant in `internal/inference/jev`) and provides one endpoint, `SystemOne`, which calls `POST /v1/systemone` at `https://api.typesafe.ai`.
  The endpoint accepts any query, and the service does not read the request body.
  The body is JSON or multipart, as defined by the provider, and passes through as it arrives: the service does not apply the 32 MiB limit, and the provider returns 413 for a larger body.
- The service removes every caller credential using the rule above and sets `Authorization: Bearer KEY` with the contents of the key file.
  Other headers pass through, such as `Content-Type` and the non-credential headers `TypeSafe-Danger-Zone-Images` and `TypeSafe-Danger-Zone-Long-Context`.
  Because a task can set those headers, it can lift the limits they change.
- The provider's response status, headers, and body pass through, including errors: 400, 401, 413, 415, 422, 429, and 529.
  The service does not retry any of them.
  A task that gets 429 or 529 must wait before trying again, as the provider requests.
- A failure inside the relay uses the provider's error format, `{"detail":"..."}`, which its documentation gives for 400 and 422.
  Status codes match the failure table at the start of this chapter, and responses do not include an `x-should-retry` header.
- Token counts use the plain Messages response format: `model`, `usage.input_tokens`, and `usage.output_tokens` at the top level of the response.
  Responses are not streamed and have no cache fields, so total input tokens equal `input_tokens`.
- The record works as it does for a key.
  The provider does not document a request ID header, so the service takes the request ID from `X-Typesafe-Request-Id`, which appeared in real responses.
- The service does not keep a model list: `jev-1.16.0`, `jev-1.14.0`, `jev-1.13.0`, `jev-latest`, and `jev-preview` are values of the request's `model` field, and the provider decides.
  The service does not offer `GET /v1/models` or any regional address.
- The timeouts for the response status line and headers and between response bytes are 11 minutes, matching the other providers.
  Because the provider does not document a timeout, this limit is a guess.

To install the service, build the binary and image (see `docs/reference/install.md`, "The other services"), place the key, and start the daemon ("Install a service" explains what each command does):

```
mkdir -p -m 0700 ~/.config/sealab/secrets/jev
# put the key in ~/.config/sealab/secrets/jev/key, of mode 0600
bin/sealab realm bind --image jev=localhost/sealab-svc-jev:dev --tether /net/jev='out tls to api.typesafe.ai:443'
bin/sealab volume new jev.key --dir ~/.config/sealab/secrets/jev
bin/sealab realm new jev --image svc=jev --tether /net/jev --volume jev.key:key:ro --bind /s/telemetry=/sys/telemetry/write
bin/sealab daemon new jev --realm jev --serve jev svc -- --name jev --key /vol/key/key
bin/sealab realm bind --bind /jev=./jev/jev
```

A maker binds `jev` into a realm just like any other service it has.
Because the proxy has no kind for `jev`, a task calls the endpoint with its own client.

## The Tinker service

`sealab-svc-tinker` is an inference service for Tinker, Thinking Machines' training API, which the `tinker` Python SDK calls.
A task trains and samples with the SDK without having either the provider's key or a provider JWT.
It shares the code in `internal/inference`; this section describes only what differs.

- The command is `sealab-svc-tinker --name SERVICE --key FILE [--insecure-upstream URL] [--max-calls 64] [--max-calls-per-realm 16]`.
  It has no `--kind` flag: the key, which starts with `tml-`, is the only credential kind.
  The key file follows "The key file".
- The service declares `thinkingmachines.dev/tinker/v1` (the `tinker.Protocol` constant in `internal/inference/tinker`) and provides one endpoint for each training, sampling, and evaluation call under `https://tinker.thinkingmachines.dev/services/tinker-prod/api/v1/`.

  `ClientConfig`, `ClientDynamicConfig`, `CreateSession`, `SessionHeartbeat`, `Telemetry`, `CreateModel`, `GetInfo`, `LoadWeights`, `ForwardBackward`, `OptimStep`, `SaveWeights`, `SaveWeightsForSampler`, `CreateSamplingSession`, `JoinSamplingSession`, `Asample`, `RetrieveFuture`, `RetrieveFutures`, and `CancelFuture` send `POST` to the snake-case path of the same name, such as `POST .../create_model`.
  `ClientConfig` and `ClientDynamicConfig` differ: their paths are `client/config` and `client/dynamic_config`.
  `GetServerCapabilities` sends `GET .../get_server_capabilities`.
  `Samplers` sends `GET .../samplers/ID`, carrying the ID in the query as `Samplers?id=ID`, because each service endpoint takes a `POST` to its own path rather than a path below it.
  The service validates the ID: at most 256 bytes of letters, digits, `-`, `_`, `:`, and `.`, starting with a letter or digit.
  A call with an invalid ID, any other query, a repeated parameter, or no parameter gets 400 without reaching the provider.
- The service does not forward any other path of the provider.
  There is no endpoint for billing, administration, checkpoints, sessions of others, or weights to other hosts, and calling a name outside the list returns the service's error for an unknown endpoint.
  Because `tinker checkpoint download` has no endpoint, it does not work.
- Request and response bodies pass through as they arrive, whether JSON or protobuf, with or without `Content-Encoding: zstd`.
  The service does not read request bodies, asks the provider for an unencoded response, and does not decode responses.
  `RetrieveFuture` and `RetrieveFutures` are long polls that the provider holds for up to about 30 seconds, where 408 means to ask again; both the status and the body pass through.
  Response timeouts are 11 minutes, matching the other providers, and there are no streams or WebSockets.
- The service does not count tokens: no endpoint has a count format, so calls do not record facts and every call line includes `no_count`.
  It does not calculate prices.

The credential:

- The service removes every caller credential using the rule above, including `X-API-Key`.
  The task does not have the key.
  Because the SDK requires a key starting with `tml-`, the task sets `TINKER_API_KEY` to any value of that form, and the service strips it.
- The service answers `AuthToken` itself without calling the provider.
  The SDK calls `ClientConfig` and, when the response says `pjwt_auth_enabled`, calls `AuthToken` with the body `{}`.
  The service returns `{"jwt":"..."}`, a JWT with `alg` `none`, `iat` set to now, `exp` set to one hour later, and no valid signature.
  The SDK reads the payload without verifying the signature, accepts the JWT, renews it at half its lifetime, and sends it in `X-API-Key`.
  The provider would reject that JWT, and the service removes it from every call.
- The service sets its own credential.

  On the first call other than `ClientConfig`, it sends `POST .../auth/token` with the body `{}` and the key in `X-API-Key`, and keeps the returned JWT in memory only (never in a file).
  It sends that JWT in `X-API-Key` and renews it when half of its lifetime (`exp - iat` from its payload) has passed, when 60 seconds or less remain, or when the key file changes to another key.
  Concurrent calls wait for one renewal, which has a 30-second timeout; a JWT request that has no answer by then returns 502.
  A JWT whose payload lacks `iat` or `exp`, or whose `exp` is not after its `iat`, returns 502.
  `ClientConfig` gets the key itself in `X-API-Key` instead of a JWT, matching what the SDK sends.
  The SDK calls `client/config` before requesting a JWT, and the provider rejects a JWT there with 401 and `{"detail":"Unable to validate credential"}`.
  Every other call gets the JWT.
- If the provider returns 401 with `error="invalid_token"` in `WWW-Authenticate`, the service drops that JWT, gets a new one, and sends the call once more with the same body.
  It buffers a body of at most 8 MiB for this retry.
  For a larger body, or if the provider answered before the body ended, the service passes the 401 through, and the SDK then calls `AuthToken` again and retries the call itself.
  The service never sends a call a third time.
- If the provider's `auth/token` returns status 400 or above, the call receives the provider's status, body, and `Content-Type`, `Retry-After`, and `WWW-Authenticate` headers.
  A failure to reach the provider returns 502.

The SDK runs up to 400 concurrent calls, and the service rejects calls above its limits with 429.
A realm that trains needs `--max-calls` and `--max-calls-per-realm` set above the defaults of 64 and 16, such as `--max-calls 512 --max-calls-per-realm 400`.
Each active call keeps a connection to the provider and a few tens of KiB of buffers while it lasts, and a long poll lasts about 30 seconds.

A task reaches the service through the `tinker` kind of the proxy (see `docs/reference/agents.md`, "The proxy") at `http://127.0.0.1:11813`:

- The SDK reads `TINKER_BASE_URL`, drops any trailing `/`, and adds `/api/v1/NAME` for each call.
  With `TINKER_BASE_URL=http://127.0.0.1:11813`, its calls reach `/api/v1/client/config`, `/api/v1/auth/token`, and the rest.
  The proxy maps each path to the endpoint of that name, and maps `GET /api/v1/get_server_capabilities` and `GET /api/v1/samplers/ID` to `GetServerCapabilities` and `Samplers?id=ID`.
  Every other request gets 404 in the format `{"detail":"..."}` without reaching the realm socket.
- The task sets `TINKER_API_KEY=tml-sealab-placeholder` (a key in the format the SDK requires, which the service removes) and `TINKER_TELEMETRY=0` (because the SDK's own telemetry goes to the provider).
- Run a program under the proxy without a harness using `sealab-proxy --require tinker -- python train.py` in a realm that has the service at `/s/tinker`, or at the path given by `SEALAB_PROXY_TINKER_SERVICE`.
- Tests for this proxy kind run against stand-ins for the realm socket, the service, and the provider, using the calls the SDK is known to make.

Errors generated by the service use the format `{"detail":"..."}`; because the provider's documentation does not specify an error format, this format is a guess.
Status codes match the failure table at the start of this chapter.
The record takes the request ID from `X-Request-Id`, which is also a guess.

The SDK's HTTP client requires the system's CA certificates in the image, even for the proxy kind's loopback address.

The `localhost/sealab-tinker:dev` image contains the SDK (`images/tinker/Containerfile`).
It starts from the `lower` stage of the base image with the Debian packages `ca-certificates` and `python3-venv`, a venv at `/opt/tinker` containing the packages from `images/tinker/requirements.txt` (tinker 0.43.0, tml-renderers 0.5.2, torch 2.15.0+cpu for CPU, and their dependencies, each with its hashes), and the base image binary layered above them.
The build runs `pip install --require-hashes` and requires network access.
The image sets `PATH`, `TINKER_BASE_URL=http://127.0.0.1:11813`, `TINKER_API_KEY=tml-sealab-placeholder`, and `TINKER_TELEMETRY=0`, and runs as user `1000:1000`.
Because the base image's entry point is the proxy, the `tinker` kind serves the SDK when the realm has the service.
Build the base image and its `lower` stage first (see `docs/reference/install.md`, "Install"), then run from the repository root:

```
podman build -t localhost/sealab-tinker:dev -f images/tinker/Containerfile .
```

A realm that has the service at `/s/tinker` and the image runs a Python program in a task:

```
sealab realm bind --image tinker=localhost/sealab-tinker:dev
sealab realm new R --bind /s/tinker=/tinker --image tinker
sealab task run -i --realm R tinker -- python3 - < program.py
```

The entry point is `sealab-proxy --` without `--require tinker`.
In a realm without a service at `/s/tinker`, the SDK gets a refused connection at `127.0.0.1:11813` and no message naming the missing bind.
Running `sealab-proxy --require tinker -- python3 - < program.py` fails at startup instead, with a line naming `/s/tinker`.

The image is 1.2 GB, mostly torch.

To install the service, build the binary and image (see `docs/reference/install.md`, "The other services"), place the key, and start the daemon ("Install a service" explains what each command does):

```
mkdir -p -m 0700 ~/.config/sealab/secrets/tinker
# put the key in ~/.config/sealab/secrets/tinker/key, of mode 0600
bin/sealab realm bind --image svc-tinker=localhost/sealab-svc-tinker:dev --tether /net/tinker='out tls to tinker.thinkingmachines.dev:443'
bin/sealab volume new tinker.key --dir ~/.config/sealab/secrets/tinker
bin/sealab realm new svc-tinker --image svc=svc-tinker --tether /net/tinker --volume tinker.key:key:ro --bind /s/telemetry=/sys/telemetry/write
bin/sealab daemon new tinker --realm svc-tinker --serve tinker svc -- --name tinker --key /vol/key/key
bin/sealab realm bind --bind /tinker=./svc-tinker/tinker
```

Add `--max-calls` and `--max-calls-per-realm` after `--` of `daemon new` for a realm that trains.
A maker binds `tinker` into a realm just like any other service it has.
A task reaches the endpoints through the `tinker` kind of the proxy, as described above, or with its own client.

## The llama service

`sealab-svc-llama` forwards each `Messages` call to `POST /v1/messages` on a llama.cpp server over a Unix socket.
It forwards each `Decide` call to `POST /v1/decide` on the same server (see "Decide").
With `--server`, the service runs the server as its child; otherwise, it forwards calls to a server run by the host's operator.
The `localhost/sealab-svc-llama:dev` image contains the binary and llama.cpp's server at `/opt/llama/llama-server`, built with CUDA for one GPU architecture (see `docs/reference/install.md`, "Install").
Its entry point passes `--server /opt/llama/llama-server`, so daemon arguments do not include `--server`.
The mode without `--server` is for a server run by another program in the task.
Because daemon arguments follow the entry point, this image's service runs the image's server and removes any file at the upstream path first.
An argument that passes `--server` again overrides the entry point's value: the last one counts.
The service shares the code in `internal/inference`: the relay, limits, record, and removal of every caller credential work as described earlier in this chapter.
The command is `sealab-svc-llama --name SERVICE [--upstream PATH] [--server PROGRAM] [--server-socket-flag FLAG] [--max-calls 64] [--max-calls-per-realm 16] [-- ARG...]`.
`--upstream` is an absolute path and defaults to `upstream.sock` in the directory for temporary files.
The service does not check the upstream at startup: a call with no server listening returns 502.

With `--server PROGRAM` (an absolute path), the service runs the server:

- It removes the file at the upstream path first, and does not start the server if removing that file fails for any reason other than a missing file.
- It starts `PROGRAM ARG... --host UPSTREAM`, passing the arguments after `--` unchanged followed by `--host` and the upstream path.
  `--server-socket-flag FLAG` replaces `--host` with `FLAG` for a server of the same API that takes its socket through another flag.
  The service rejects this option without `--server` or with an empty value.
  The server inherits the service's environment and shares its standard output and standard error.
  Because llama.cpp's server treats a `--host` ending in `.sock` as a Unix socket, the upstream path must end in `.sock`.
- It serves immediately without waiting for the server: a call arriving before the server listens gets 502.
- It exits when the server exits.
  If the server exits before the service receives SIGTERM or SIGINT, the service exits with status 1 and the daemon starts a new task.
  On SIGTERM or SIGINT, the service sends SIGTERM to the server immediately.
  It waits at most 8 seconds for calls in progress, then at most 5 seconds for the server, and kills it if it is still running.
  The service exits with status 0, or with status 1 if a call outlasts the 8 seconds.
  After a socket error, the service also sends SIGTERM to the server.

Without `--server`, any argument after `--` is rejected.

The llama service differs from the Anthropic service in these ways:

- It does not have a key.
  It has no `--key` flag, does not read a file, and does not set a credential on calls.
- It has no network and no `--insecure-upstream` flag.
  It connects only to the Unix socket.
- It never returns 500 for a key error, because it has no key.
- It declares `anthropic.com/messages/v1`, matching the Anthropic service.
- It provides a second endpoint, `Decide`, which the protocol does not cover (see "Decide").

The service runs as a daemon in a realm that has the GPU and the models directory.
It has no key, no network, and no tether.
`/srv/models` and `m.gguf` are examples.

```
bin/sealab realm bind --image llama=localhost/sealab-svc-llama:dev --device gpu=nvidia.com/gpu=all
bin/sealab volume new llama.models --dir /srv/models
bin/sealab realm new llama --image svc=llama --device gpu --memory 16G \
  --volume llama.models:models:ro
bin/sealab daemon new llama --realm llama --serve llama --device gpu svc -- --name llama \
  -- --model /vol/models/m.gguf --device CUDA0
bin/sealab realm bind --bind /llama=./llama/llama
```

The first `--` starts the program's arguments, and the program's own `--` starts the server's arguments.
The `nvidia.com/gpu=all` device requires a CDI specification for the host's GPUs (`nvidia-ctk cdi generate`).
Without a usable GPU, the server computes on the CPU and only logs a warning.
With `--device CUDA0`, it exits at startup and the daemon starts a new task.
At startup, a call before the server listens gets 502 from the service.
While the server loads the model, a call gets the server's own 503 with the message "Loading model".
After the model loads, calls pass.
With the model file in the page cache, the server was ready within a few seconds.

On a host with the telemetry service, add `--bind /s/telemetry=/sys/telemetry/write` to `realm new` so `sealab top` shows call token counts.

To give Claude Code this model, bind the service at its kind's path: `--bind /s/messages=/llama`.

The realm's `--memory` limit bounds the server, whose own memory usage is large even when the GPU holds the model; pages of the model file count toward this limit too, and the kernel reclaims them.

### Decide

`Decide` answers questions about a text with a probability for each option, and does not write tokens.
Because the protocol names only `Messages`, a caller discovers `Decide` from the service description: `sealab service describe SERVICE/Decide`.
No proxy kind calls `Decide`, so a harness reaches only `Messages`.
The service does not read or check the request body, and does not ask whether the server has the route.

A call to `Decide` goes to `POST /v1/decide` with no query.
A call that has a query gets 400 `invalid_request_error` without reaching the server.
The body passes through as it arrives, and the server's status, headers, and body pass through with the same relay changes applied to `Messages` responses (see "The inference service").
Concurrency limits and timeouts match `Messages`: `Decide` calls and `Messages` calls count alike.
The record logs a `Decide` call just like any other call.

The body is a single JSON object:

```json
{"text": "The backup of Tuesday failed at 02:10. The backup of Wednesday ran clean.",
 "head": "yesno",
 "questions": [
   {"id": "tue", "question": "Did the backup of Tuesday fail?", "options": ["Yes", "No"]},
   {"id": "wed", "question": "Did the backup of Wednesday fail?", "options": ["Yes", "No"]}]}
```

- `text` is the text that the questions ask about.
  The server's context limits its length.
- `head` is the name of a decision head that the server loaded at startup.
- `questions` contains 1 to 64 objects, each with a non-empty string `id` unique within the call, a `question`, and `options` (2 to 8 strings).
  A question with its options and the server's markers can contain at most 512 tokens.
  A question can also include `readout`, the name of a value that a head was fitted to.

The server determines which heads and readouts exist.

The response is a single JSON object and is never a stream:

```json
{"answers": {"tue": {"probs": [0.931, 0.069], "selected": 0},
             "wed": {"probs": [0.106, 0.894], "selected": 1}},
 "usage": {"text_tokens": 21, "probes": 2, "probe_tokens": 74}}
```

- `answers` has one field for each `id`.
  `probs` has one number from 0 to 1 for each option, in the order of `options`, and `selected` is the index of the largest.
  For a question with a `readout`, the answer also includes a numeric `score`.
- If the server refuses an individual question, its entry contains `{"error": {"type": ..., "message": ...}}` instead of an answer, and the status remains 200.
  Examples include a question with too few options and a question that is too long.
- `usage` counts the tokens read by the server: `text_tokens` for the text, `probe_tokens` for the questions it answered, and `probes` for their count.

A call takes about 0.5 seconds for 1,000 tokens of text, plus about 0.12 to 0.4 seconds per question.
The server answers questions from all callers one after another.

The server's errors pass through in the Messages API error format, `{"type":"error","error":{"type":...,"message":...}}`:

| Status | When |
| --- | --- |
| 400 `invalid_request_error` | The body has an invalid shape: missing `text`, missing `head`, no questions, more than 64 questions, a repeated `id`, or an unknown field. |
| 404 `not_found_error` | The server has no head of that name. |
| 404, message `unknown route` | The server has no `/v1/decide` route because it lacks the route or started with no head. A caller reads this as "this model has no decisions". |
| 429 | The server's queue is full, it already has the maximum number of texts, or it lacks memory for this text. |
| 5xx | A fault of the server. |

Errors generated by the service itself match those of `Messages` (see "The inference service"), plus 400 for a call that has a query.

Because the service does not read token counts from `Decide` responses, it does not record facts for the call and its log line includes `no_count`.
`Usage` on the telemetry read service sums only calls that record facts, so it does not count `Decide` calls (see `docs/reference/telemetry.md`).

## The network

The Linker and the Runner have no network, and an inference service needs one.
The llama service has no network.
The daemon's task reaches the provider through a tether on its realm (see `docs/reference/realms.md`, "A realm's tethers").
The tether allows connections to the provider's host on port 443, and the task reaches nothing else.

| The service | The hosts |
| --- | --- |
| `sealab-svc-anthropic` | `api.anthropic.com` |
| `sealab-svc-openai` | `api.openai.com` for a key, and `chatgpt.com` for an account login |
| `sealab-svc-antigravity` | `daily-cloudcode-pa.googleapis.com`, and `oauth2.googleapis.com` for the daemon that renews the login |
| `sealab-svc-jev` | `api.typesafe.ai` |
| `sealab-svc-tinker` | `tinker.thinkingmachines.dev` |

A tether for two hosts has two rules, such as `'out tls to api.openai.com:443; out tls to chatgpt.com:443'`.

On a host that makes no tether, give the realm a network instead (`docs/reference/realms.md`, "Networks of the host").
That network lets the task connect to other hosts too.
Limiting traffic to the provider's host then depends on the service's code rather than a network boundary: the service connects only to the origin host for the call's kind, and only `--insecure-upstream` changes that origin.
A process that took over the service could connect anywhere the network reaches.

## Install a service

Each inference service runs as a daemon in its own realm.
This section installs `main.anthropic` with its secret at `~/.config/sealab/secrets/main.anthropic`, which is an example: the operator picks the path.
Run these commands in the root of a checkout where you have built `bin/sealab` and the service image (see `docs/reference/install.md`, "Install" and "An agent with a model").

Run these two commands by themselves: the second waits for the key.
Paste the key, then press Enter.

```
install -d -m 700 ~/.config/sealab/secrets/main.anthropic
(umask 077; systemd-ask-password -n "API key:" > ~/.config/sealab/secrets/main.anthropic/key)
```

```
bin/sealab realm bind --image anthropic=localhost/sealab-svc-anthropic:dev --tether /net/anthropic='out tls to api.anthropic.com:443'
bin/sealab volume new anthropic.key --dir ~/.config/sealab/secrets/main.anthropic
bin/sealab realm new anthropic --image svc=anthropic --tether /net/anthropic --volume anthropic.key:key:ro --bind /s/telemetry=/sys/telemetry/write
bin/sealab daemon new anthropic --realm anthropic --serve main.anthropic svc -- --name main.anthropic --key /vol/key/key
bin/sealab realm bind --bind /main.anthropic=./anthropic/main.anthropic
bin/sealab service list
```

1. `realm bind` gives the root a word for the image and the tether to the provider.
2. `volume new` creates a volume from the key directory (`docs/reference/volumes.md`, "A volume of a directory of the host").
3. `realm new` creates the daemon's realm with the image, the tether, and the read-only volume.
   `--bind /s/telemetry=/sys/telemetry/write` lets the server send the span of each call so `sealab top` shows the tokens.
   Omit this flag on a host without the telemetry service.
4. `daemon new` starts the service, passing its flags after `--`.
5. The final `realm bind` gives the root the name (`docs/reference/services.md`, "A name that the root binds").

`sealab service list` then shows `main.anthropic` with its protocol, `anthropic.com/messages/v1`, and its `Messages` endpoint.

The task runs as container root, which maps to the host user who owns the key file and its directory.
Because every task in the realm reads the key, the realm runs only this daemon.
The program uses the certificate authorities in its image, which come from the host that built it.
On a host where the Runner has `--sealab-image` set and provides a bundle, the program also uses the certificate authorities of the host running it (`docs/reference/images.md`, "The certificates of the host").

Because the daemon starts a new task whenever the task ends, a service whose key does not exist yet serves at a later start.
Run `sealab daemon stop --realm anthropic anthropic` to stop the service, and `sealab daemon start --realm anthropic anthropic` to start it.
A realm with a stopped service gets `unavailable` from the Linker for each ask, and `/sys/service/List` lists the service with an error.
A realm whose bind leads to no service at all gets `unavailable` too, and the list has no entry for it.

To change a flag, remove the daemon and create it again.
To point the service at a credential of another kind or at a stand-in provider on the host, pass the flags after `--`.
A stand-in listening on port 8080 of the host's loopback interface needs a network instead of a tether:

```
bin/sealab realm bind --network standin=pasta:-T,8080
bin/sealab realm bind anthropic --network standin
bin/sealab daemon remove --realm anthropic anthropic
bin/sealab daemon new anthropic --realm anthropic --serve main.anthropic --network standin svc -- --name main.anthropic --key /vol/key/key --kind token --insecure-upstream http://127.0.0.1:8080
```

Any flag omitted from the daemon leaves the program's default.
With an address other than the provider's, the service logs at startup that it does not talk to the provider.

To add a second inference service, `second.anthropic`, place its key in its own directory and run the commands in this section with a separate volume, realm, daemon, and name.
The two services share the image word and the tether.

To remove the service:

```
bin/sealab realm unbind --bind /main.anthropic
bin/sealab realm remove anthropic
bin/sealab volume remove anthropic.key
```
