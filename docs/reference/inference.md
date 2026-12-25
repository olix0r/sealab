# The inference service

The inference service passes a call to the provider's API, and sets its own key on it.
This chapter describes the Anthropic service, `sealab-svc-anthropic`, whose call is `POST https://api.anthropic.com/v1/messages`.
"The OpenAI service", "The Antigravity service", "The Jev service" and "The Tinker service" give where the others differ, and "The llama service" gives the service that holds no key.
The program reaches the provider's API unless `--insecure-upstream` names another origin; the demo (`docs/reference/demo.md`) uses it for its stand-in for the provider.
`--insecure-upstream` sends the credential of the service to the origin that it names, and the service logs a warning at its start.
Without `--socket`, each service of this document that has a flag `--key` serves as a task that serves the name (see "The Jev service", which gives the commands).
The image of each holds the certificate authorities that such a task needs.
The command is `sealab-svc-anthropic --name SERVICE [--socket PATH] --key FILE [--kind auto|key|token] [--insecure-upstream URL] [--max-calls 64] [--max-calls-per-realm 16]`.
It is the entry point of the image `localhost/sealab-svc-anthropic:dev`, which holds that binary and the certificate authorities, and the binary `sealab` holds no inference service.
In this document, "the provider" is the company whose API the service calls.
Each inference service is a service of the host, or the server of a name that the root binds (see `docs/reference/services.md`, "The host's services"), such as `main.anthropic`, which states the protocol `anthropic.com/messages/v1` in its description and has one endpoint, `Messages`, in another format than sealab's own; a service has one endpoint or more.
Two inference services are two units, so two processes, with two names, two sockets and two secrets, so that realms can draw on two accounts, of one provider or of two.
A maker binds one or the other into a realm, as it binds any service of the host, under a name of its choice that `docs/reference/realms.md`, "A realm's services" allows: a service name that does not start with `sealab`.
The proxy, `sealab-proxy` (see `docs/reference/agents.md`, "The proxy"), calls the name `anthropic` for the kind `anthropic`, the name `openai` for the kind `openai`, the name `antigravity` for the kind `antigravity` and the name `tinker` for the kind `tinker`, unless `SEALAB_PROXY_ANTHROPIC_SERVICE`, `SEALAB_PROXY_OPENAI_SERVICE`, `SEALAB_PROXY_ANTIGRAVITY_SERVICE` or `SEALAB_PROXY_TINKER_SERVICE` names another, so a realm for an agent holds a service of its harness's provider under that name.

`POST /main.anthropic/Messages?<query>` becomes `POST https://api.anthropic.com/v1/messages?<query>`; a realm that holds the service as `anthropic` calls `/anthropic/Messages`, and the Linker passes the call on as `/main.anthropic/Messages`.
The body and the answer are those of the provider's format, and they pass as they arrive, in parts of at most 32 KiB, each part flushed at once.
An answer that is a stream of server-sent events reaches the client event by event.
The provider's status passes, and so do its headers and its body, so a harness retries by them.
The relay makes these changes to the answer: it removes the headers of one hop, the headers that `Connection` names and `Sealab-Realm`, and it drops the provider's trailers.
It keeps `Content-Length` for a status outside 200 to 299, and it sends none for a 2xx, because a trailer needs an answer with no length.
It drops informational answers (1xx).
For a 2xx answer that it can read, it adds the trailer `Sealab-Facts` (see "The count of tokens").
It answers 502 for a 101 and for every redirect (3xx).
A client uses the endpoint through tooling of that format, behind a proxy that maps the harness's path to the endpoint's path, and not by hand.

What the service changes in a call:

- It removes every header that can carry a credential. The name is compared without case, and `_` counts as `-`. A header is a credential when its name holds `auth`, `api-key`, `apikey`, `secret`, `password`, `credential`, `cookie` or `signature`, or when its last word is `token`. Among them are `Authorization`, `X-Api-Key`, `X-Api_Key`, `Proxy-Authorization`, `Cookie` and `X-Session-Token`. A header such as `X-Token-Count` or `X-Max-Tokens` names a count of tokens, and passes.
- It sets the credential of the key file, without the white space around it, in the header of its kind.
  The flag `--kind` gives the kind, which the unit passes after `--` of `sealab host unit`:
  - `auto`, the default: the service reads the kind from the prefix of the credential that the call has just read from the file.
    `sk-ant-api` is an API key, and `sk-ant-oat` a token; the comparison is exact, with case.
    The service knows no other prefix.
    For a credential of another prefix, it calls no provider, and answers 500 `api_error` with `x-should-retry: false`, as for a key file that cannot serve.
    The message names the two prefixes and the flag `--kind`, and holds no part of the credential, not even its prefix.
  - `key`: an API key of the provider. The service sets `x-api-key`, and changes no other header.
  - `token`: a long-lived OAuth token of Claude Code, such as `claude setup-token` makes. The service sets `Authorization: Bearer <token>` and no `x-api-key`. It adds `oauth-2025-04-20` and `extended-cache-ttl-2025-04-11` to `anthropic-beta`, after every value that the caller sent, in the caller's order, and it adds no value that the caller sent already. The header then holds one line, with the values separated by commas.
  - `key` and `token` say the kind outright, for a credential of a prefix that `auto` does not know. With them, the service does not read the prefix.
  - The service refuses to start with another setting.
- It removes `Sealab-Realm`, the hop-by-hop headers and every header that `Connection` names, in both directions, and it drops the provider's trailers.
- It sets `Accept-Encoding: identity` on the call to the provider, in place of the caller's header, and also when the caller sent none.
  Without it a provider may compress the answer, because a call with no `Accept-Encoding` accepts any encoding.
  An answer with no compression is valid for every caller.
- It states the count of tokens of a 2xx answer in the trailer `Sealab-Facts` (see "The count of tokens").
- It removes `traceparent`, `tracestate` and `baggage` from the call to the provider, so the provider gets no trace context in those headers.
  It reads no body of the call: a trace context that a caller writes into a body passes.

A realm can send any header of the provider that is not a credential, such as `anthropic-version` and `anthropic-beta`: a realm chooses its model and its betas.
The caller's side is the same for both kinds: the harness sends the placeholder `sealab-placeholder-not-a-key` as an API key, and a realm does not learn the kind.
The kind is not in the service's description, and the line of a call in the record is the same for both kinds and for each setting.

The two values of `anthropic-beta` are those that Claude Code 2.1.330 sends in its own token mode, and in its API-key mode it sends neither: the harness's binary holds `oauth-2025-04-20`, and a recorded run of Claude Code 2.1.330 in each mode showed what each mode sends.
The harness sends `oauth-2025-04-20` with every OAuth token, and the service sends it for that reason.
A demo called the provider through the service with a long-lived OAuth token on 2026-11-21, and the provider answered 200 to the calls of every act of it (`docs/epochs/2026-11-20-cornelius.md`, "Built").
`extended-cache-ttl-2025-04-11` goes with the field `ttl` of `cache_control` in the body.
The harness in its token mode also changes its body: it adds `"ttl": "1h"` to each `cache_control`, its system prompt names more tools and skills, and the description of one tool differs.
The service does not change a body, so a call with a token carries the body of the API-key mode.
The provider's `Content-Encoding` passes as it is, and the service decodes nothing.
A provider that compresses the answer all the same gets no count, and its bytes pass unchanged.

The service follows no redirect, uses no proxy of the environment, and speaks HTTP/1.1 to the provider.
It keeps no connection to the provider: each call dials one, and it closes at the end of the call, so that Go's transport never logs bytes of the provider that arrive on an idle connection.
The cost is one TCP connection and one TLS handshake for each call, which adds a round trip or two to the start of each answer.
It dials the host of its origin, `api.anthropic.com` unless `--insecure-upstream` names another, and no other host, whatever a request or an answer says.
When the client goes away, the service ends the call to the provider.

A failure inside the relay answers in the provider's error format, `{"type":"error","error":{"type":...,"message":...}}`:

| Failure | Status | `x-should-retry` |
| --- | --- | --- |
| The service has `--max-calls` calls in progress, or the caller's realm path has `--max-calls-per-realm` | 429 `rate_limit_error`, with `retry-after: 1` | `true` |
| The key file cannot be read, or its mode is wrong | 500 `api_error` | `false` |
| The provider cannot be reached, answers 101 or a redirect, or sends more than 5 informational answers or a head above 256 KiB | 502 `api_error` | `true` |
| The answer does not begin within 11 minutes | 504 `api_error` | `true` |
| The body of the call breaks off | 400 `invalid_request_error` | |
| The answer breaks off after its status, or no byte of it arrives for 11 minutes | the connection is cut, and the answer has no end on the wire | |

A call that the service refuses before the relay, for its scope, its method or its path, gets sealab's own error form, as at any other service.

No error that the service makes names the key, the content of the key file, or its path.
The provider's body and headers pass as they came, but for the changes that "The inference service" lists for the relay, so the service cannot hold the provider to this.
An error that leaves the body of the call unread says `Connection: close`, so the answer does not wait for the rest of the body.

The bounds on calls at once are 64 for the service and 16 for one caller's realm path, by default.
The service counts a call by the exact realm path of its caller: a realm below it has a count of its own.
It refuses a call above a bound at once, before it opens the key file and before it dials the provider.
Each call in progress holds a connection to the provider and buffers of some tens of KiB, for as long as its answer lasts.

The bounds of time: 10 seconds to read the head of a request, 10 seconds to connect to the provider, 10 seconds for TLS, 11 minutes for the head of the answer to arrive after the body has gone, and 11 minutes of stillness within an answer.
An answer that is not a stream can take ten minutes to begin, and the Linker cuts a call after 15 minutes of stillness, so the 11 minutes lie between the two.
A body and an answer that still move have no bound.

## The key file

The key comes from one file, whose path is the flag `--key`.
The file holds an API key or a token on one line; the same rules hold for both kinds.
With the setting `auto`, the prefix of the line gives the kind at each call, so a file that is replaced with a credential of the other kind serves from the next call in the header of its kind.
The key is never in the environment, the argument list or a unit file.
The service keeps the key out of its own log lines, its own errors and its description.
It passes the provider's body and its headers, with the changes that the relay makes, and so trusts the configured provider not to send a credential back in an answer.
The service leaves a request id that holds a run of 8 bytes or more of a credential that it sent upstream for the call out of its log line.
Those credentials are the key, and each token that the service got with the key, such as the JWT that the `auth/token` of Tinker answers.
A credential of fewer than 8 bytes is one run: an id that holds the whole of it stays out too.

The file must be a regular file of mode 0600 or 0400 exactly.
The key file holds at most 4096 bytes, and after the white space at its ends is cut, each byte is visible ASCII or a space; the service refuses another file with a message that names the fault and holds no part of the key.
Its directory must be a directory of mode 0700 or 0500 exactly, and must not be a link.
The service opens the directory and then the file in it, without following a link and without waiting on a FIFO.
With another file or another directory, the service refuses to start, and the message of a mode that is wrong names the mode, and no message holds the content.
The service reads the file at each call, and checks it each time.

To change a key, write the new key to a new file of mode 0600 in the same directory, and rename it onto the key file: `sh demo/place-key.sh --replace ~/.config/sealab/secrets/main.anthropic/key` does both.
The service sends the new key from its next call, with no restart, and a call in flight finishes with the key that it read.
This works because the unit mounts the key's directory: a mount of the file alone pins the old file until a restart.
Do not write a new key into the same file: a call can then read a part of the key.
Nothing protects the key at rest: whoever can read the file as the host user has the key.

## The count of tokens

The service reads the count of tokens from each 2xx answer whose `Content-Encoding` is absent or `identity`.
The service gives the reader the bytes of each part after it wrote them to the caller, so the reader sees what the caller got and changes none of it.
The reader does no I/O, holds no body and no event, and keeps only the values at its paths, each up to 4 KiB.
A larger value gives no count, and so does a panic of the reader.
The answer is a stream when its `Content-Type` has the media type `text/event-stream`.
The form of the count is a member of each endpoint of `Provider`: Messages for the Anthropic and the Jev service and for `Messages` of the llama service, none for `Decide` of the llama service and for the Tinker service, Responses for the OpenAI service, Gemini for `StreamGenerateContent` of the Antigravity service.
The reader takes `usage` and `model` at these places, and nothing else:

- Messages, a plain answer: the top of the answer. A stream: `message.usage` and `message.model` of `message_start`, then `usage` of each `message_delta`.
  For each kind of token the last value that is not null replaces the one before it, and nothing is added up.
  The output of `message_start` is no fact.
- Responses, a plain answer: the top of the answer. A stream: `response.usage` and `response.model` of `response.completed` alone.
- Gemini, a stream: `response.usageMetadata` and `response.modelVersion` of each event.
  Each event can state the usage so far: the last value of a member holds, and nothing is added up over events.
  Google leaves out a member that is 0, so a sum is stated when one of its members is.
  The input is `promptTokenCount` plus `toolUsePromptTokenCount`, the cache read is `cachedContentTokenCount`, which `promptTokenCount` holds already, and the output is `candidatesTokenCount` plus `thoughtsTokenCount`.

The service states the count as facts in the trailer `Sealab-Facts`, for the Linker, and writes the same facts on the line `call` under their keys:

| Key | Value |
| --- | --- |
| `gen_ai.response.model` | The model that the answer names. |
| `gen_ai.usage.input_tokens` | The whole input. For Messages, `input_tokens` plus the two cache counts; it is stated only when `input_tokens` is. For Gemini, the sum that "The count of tokens" gives. |
| `gen_ai.usage.cache_read.input_tokens` | The part of the input that came from a cache. |
| `gen_ai.usage.cache_write.input_tokens` | The part of the input that was written to a cache. |
| `gen_ai.usage.output_tokens` | The output. |

A count is a whole number from 0 that fits in an `int64`, and each kind is stated or not apart from the others.
A model name that the facts of a service refuse is left out, and the counts stand.
An answer that the provider or the caller cuts has no trailer.
The Linker reads the trailer and puts its facts on its span of the call, and passes no trailer to the caller.
When a daemon or a task serves the service, the Linker reads the trailer only when its realm holds the attribute `sealab.telemetry/facts` (see `docs/reference/telemetry.md`, "The Linker's spans").
Nobody checked that Anthropic and OpenAI state the model as `model` at these places: only llama.cpp's form was read.

A call that states no count has `no_count` on its line, with one fixed text for the cause:
no answer of the provider passed, a status that is not 2xx, a compressed answer, an unknown form or no count in the answer, a value above its bound, a failure of the reader, or an answer that did not end whole.
The text of `no_count` quotes no byte of the provider.

## The record

The service writes one line for each call, at its end, to its journal: `journalctl --user -u sealab-svc-main.anthropic.service`.
The line `call` holds the realm path of the caller, the status, the time it took, the bytes up and down, the provider's request id, and the error of a call that failed.
It holds each fact of the count of tokens under its key, such as `gen_ai.usage.output_tokens`, or `no_count` with the cause when the call states no count (see "The count of tokens").
It holds `trace_id` and `parent_span_id` when the call arrived with exactly one valid `traceparent`, as every call through the Linker does: the trace of the call, and the Linker's span of it.
The Linker's line of the same call has the same `trace_id`, and that span as its `span_id`.
`bytes_up` counts the bytes of the body that the service read from the caller, and `bytes_down` the bytes of the body that it wrote to the caller, its own error answers among them.
When the relay passes the provider's answer, the record holds one of three values for the request id.
It holds the provider's request id header, when the id is at most 128 bytes of visible ASCII and holds no run of 8 bytes or more of a credential that the call sent upstream: the key, or a token that the service got with the key.
A credential of fewer than 8 bytes is one run: an id that holds the whole of it, also an id that is the whole of it, is left out.
It holds `?` when the service leaves the id out for what it holds.
It holds nothing when the provider gave no id, also when the provider's `Connection` header names the id's header: the relay removes the headers of one hop before it reads the id.
A call that the relay answers with 502 for a redirect has no id in the record.
The error of a call names the failure in a fixed text, and never quotes the provider's bytes.
A call above a bound has status 429, and its error names the bound.
A call that the client left has the status that was sent, or 0, and its error is `the client went away`.
Such a call can be one that served whole, with the status 200: a call of Codex closes when Codex has the end of the response.
A credential that the provider refuses gives status 401, with the provider's request id when the rule of "The record" keeps it, `?` when the rule leaves it out for what it holds, and no request id when the provider gave none or its `Connection` header names the id's header: check the setting `--kind` of the service first, and then whether the token or the key has expired.
A credential of a prefix that the setting `auto` does not know gives status 500, no request id, and an error that says that the prefix is neither `sk-ant-api` nor `sk-ant-oat`: set the kind, `key` or `token`.
The service's line at its start, `the inference service serves`, names the setting: `kind=auto`, `kind=key` or `kind=token`.
With `auto`, the kind of a credential is known only at a call, and the record does not say it.
This holds for the Anthropic service: the OpenAI service names the kind of each call on its call line (see "The OpenAI service").
The service uses the caller's scope for this line and for the bound on calls of one realm path, and for nothing else.

## What the service does not do

It keeps no budget.
It reads the count of tokens and states it, and it prices nothing.
It does not protect the key at rest.
The Anthropic service offers no endpoint other than `Messages`.
It limits no realm's use of the account: every realm that holds the service draws on that service's account. The bounds on calls at once are the one limit.

## The OpenAI service

`sealab-svc-openai` is an inference service for OpenAI's Responses API, so that the Codex CLI can run in a task.
It is the mirror of `sealab-svc-anthropic`, and it shares the program of `internal/inference`: the relay, the bounds, the record and the key file work as this chapter says.
Only the provider's part differs:

- The command is `sealab-svc-openai --name SERVICE [--socket PATH] --key FILE [--kind auto|key|account] [--insecure-upstream URL] [--max-calls 64] [--max-calls-per-realm 16]`.
  In this service, "the key" and "the key file" are the credential and its file, of either kind.
- The service states `openai.com/responses/v1`, and has one endpoint, `Responses`.
  Its body is the JSON body of a request of the Responses API, as the caller sent it.
  `POST /main.openai/Responses` becomes `POST https://api.openai.com/v1/responses` for a key, and `POST https://chatgpt.com/backend-api/codex/responses` for an account login, with no query.
  A call that has a query gets 400 `invalid_request_error`, as the provider's own proxy for Codex refuses it.
  The answer, a stream of server-sent events or JSON, passes as it arrives.
  Its status and its headers pass, with the changes that the relay makes (see above).
- The service serves one operation of the provider's API: a new response, by `POST /v1/responses`, as the Codex CLI makes it with a provider of its own in its configuration.
  It does not serve the operations on a stored or a background response, the compaction path, or a count of tokens.
  A stream can carry a failure after the status 200.
  The service passes it on.
- The key file holds a credential of one of two kinds, and `--kind` gives the kind, which the unit passes after `--` of `sealab host unit`:
  - `auto`, the default: the content of the file gives the kind at each call.
    A JSON object is a login, and one line is a key.
    So a file that is replaced with a credential of the other kind serves in the other form at the next call.
  - `key`: an API key.
    The service sets `Authorization: Bearer <key>` and sends the call to `https://api.openai.com/v1/responses`.
    A file that holds a JSON object gets 500 `server_error`, so a login is never sent as a key.
  - `account`: the `auth.json` of the Codex CLI after a login with an account (see "An account login").
    The service reads three members, `tokens.access_token` and `tokens.account_id`, which are strings that are not empty, and `auth_mode`, and no other.
    A file with an `auth_mode` that is not `chatgpt` is no login for this service, also when it holds both tokens: the service sends nothing.
    A file with no `auth_mode` and both tokens is a login of an older CLI, and serves.
    A file that is no such object, that lacks either token, or that has another `auth_mode`, gets 500 `server_error`, as a key file that cannot serve does, and the record names the member and never a value.
    The service serves one account: the account id of the first login that it reads with success.
    A later login with another account id gets 500 `server_error` before any call, and the record says that the login's account changed and that a restart takes the new one.
    The line names no id.
    A key that follows, or a login of the first account again, serves.
    The file is at most 64 KiB, which is about ten times a login.
    The service sets `Authorization: Bearer <access_token>` and `chatgpt-account-id: <account_id>`, adds no other header, and sends the call to `https://chatgpt.com/backend-api/codex/responses`.
  - Each kind has one origin, and the service dials the origin of the call's kind and no other.
  - `--insecure-upstream URL` moves both kinds to the stand-in: a key's call goes to `URL/v1/responses`, and a login's call to `URL/backend-api/codex/responses`.
  - The service refuses to start with another setting.
- The access token of a login is a JWT.
  Before the call, the service reads its `exp` claim, with no check of the signature.
  When `exp` is past, or within 60 seconds of now, the service makes no call to the account backend (`chatgpt.com/backend-api`), and answers 401 `invalid_request_error` with a message that says that the login is stale and that a refresh by the Codex CLI that succeeds, or a new login, makes it fresh.
  An `exp` before 1970 is past.
  A token with no `exp`, or one that is no JWT, goes as it is.
  A 401 of the backend passes as it is, and the record says that the backend refused the account login, and no more: the service knows only that its own check let the call out.
  The service does not try again: it holds no body to send twice.
  The service never refreshes a token and never writes to the login's directory.
- The service removes every credential of the caller by the rule above.
  It also removes the headers by which a caller selects an account or the route of one, `OpenAI-Organization`, `OpenAI-Project`, `ChatGPT-Account-Id`, `X-OpenAI-Account-Routing-Override` and `X-OpenAI-Fedramp`, with the same comparison of names, for each kind, so a caller's account header never passes, and the service sets the login's own.
  The directory of the key file may hold other entries, such as the `auth.json.lock` and the temporary `.auth-XXXX` of the Codex CLI.
  The service looks at none of them.
  The headers of Codex that the provider needs, such as `x-codex-turn-metadata`, `session-id`, `thread-id` and `originator`, pass.
  The service sets `accept-encoding: identity` on the call to the provider in place of the header of Codex.
- A failure inside the relay has the provider's error format, `{"error":{"message":...,"type":...,"param":null,"code":null}}`, with the same statuses as the table above.
  A call that the service refuses before the relay, for its scope, its method or its path, gets sealab's own error form.
  The types are `rate_limit_error` for 429, `invalid_request_error` for 400 and for the 401 of a stale login, and `server_error` for the rest.
  They carry no `x-should-retry`, because Codex does not read it.
  Codex retries a 500 by its own count, so a call that the service answers 500 cost Codex about thirty tries before it failed, in one run of Codex CLI 0.172.0 with its default settings.
  A 429 has two sources, and they differ.
  A 429 of the backend with `usage_limit_reached` passes with its headers, and the Codex CLI then ends the turn and does not wait.
  A 429 of the service's own bounds has another body, and `Retry-After: 1`.
- The line of a call in the record names the kind of its credential, `credential=key` or `credential=account`, and never the token, the account id, or a part of either.
  A call whose file cannot be read has no `credential=` in its line, because the service has not read the kind.
  The request id leaves the line when it holds a run of 8 bytes or more of a credential that the call sent upstream, or the whole of one of fewer than 8 bytes (see "The record").
  For a call with a login, the line takes no request id from the provider at all, and its `request_id` is empty: the service cannot tell which part of a login a provider may send back.
  The service still trusts the provider with the answer: its headers, but for the changes that "The inference service" lists for the relay, and its body pass to the task as they come, and a provider that sent a credential back there would pass it on.
  The line at the start, `the inference service serves`, names the setting, `kind=auto`, `kind=key` or `kind=account`.
  At its start the service reads the members of a login too, and writes one line when they cannot serve, such as `the login cannot serve at the start`.
  It starts all the same, because a new file can come by a rename.
  The description of the service and its protocol are the same for both kinds.
- It reads the count of tokens in the Responses form and sets no budget.

An install with Nix states the service as a daemon of a realm with the fragment `openai` (`docs/reference/install.md`, "A fragment").
The operator installs it as `main.openai`, with a secret of its own:

Run this command alone: it waits for the key.
Paste the API key, then press Enter.

```
sh demo/place-key.sh ~/.config/sealab/secrets/main.openai/key
```

```
bin/sealab host unit main.openai --image localhost/sealab-svc-openai:dev \
  --secret ~/.config/sealab/secrets/main.openai --network \
  > ~/.config/containers/systemd/sealab-svc-main.openai.container
systemctl --user daemon-reload
systemctl --user start sealab-svc-main.openai.service
```

A maker binds it into a realm as `openai`: `bin/sealab realm new codex --bind openai=main.openai`, or `--bind openai` for a maker that holds the name `openai`.
A host built the image `localhost/sealab-svc-openai:dev`, and ran it as a unit with an account login (see "An account login").
No call has reached the provider with an API key.

### An account login

The service reads the login and never refreshes it.
It reads the file at each call, and it never writes.
One run on a host with a login of its own is at the end of this section.

##### Which place for the file

Give the service a login of its own, in a directory of its own.
It is the one to choose, for this reason.
A logout of the CLI removes the entry at `$CODEX_HOME/auth.json`.
When that entry is a link, the logout removes the link, and the target stays with its tokens, and the service keeps serving the old login.
A login that follows writes a new regular file in `CODEX_HOME`, and leaves the service on the old one.
So the operator's one login, with `~/.codex/auth.json` made a link to a file in a directory that the unit mounts, works until a logout, and no longer.
The logout leaves the target.
To remove it, the operator acts a second time.
Do not mount the whole `~/.codex`: the service would see the CLI's transcripts and settings.

##### The steps of a login of the service's own

1. Make a directory of mode 0700 at an absolute path, such as `~/.config/sealab/secrets/main.openai`: `mkdir -m 0700 DIR`.
   The host needs the Codex CLI for step 3.
2. Turn on device code login in the account's security settings.
3. Log in with the directory as the CLI's home: `CODEX_HOME=DIR codex login --device-auth`.
   The CLI prints an address to open and a code to enter, and the code is good for 15 minutes.
4. Leave `DIR/auth.json` of mode 0600 and writable by its owner, so that the CLI can replace it.
   A file that the service cannot read is a refusal to start, with an error that names the file's failure.
5. Print the unit with the directory mounted read-only, and with `--kind account`:
   ```
   bin/sealab host unit main.openai --image localhost/sealab-svc-openai:dev \
     --secret DIR --network -- --key /run/sealab/secret/auth.json --kind account \
     > ~/.config/containers/systemd/sealab-svc-main.openai.container
   ```
   `--kind account` is needed so that a file that is one line is never sent to `api.openai.com` as a key.
6. Make systemd read the unit, and start it:
   ```
   systemctl --user daemon-reload
   systemctl --user start sealab-svc-main.openai.service
   ```
   The line `the inference service serves` in the service's journal, `journalctl --user -u sealab-svc-main.openai.service`, says that the service started, and not that the login serves.
   It says `the login cannot serve at the start; the service reads the file again at each call`, with a reason, when the service can read the file and the login fails its checks.
   The service then starts all the same, and serves a call when the file has a login that serves.

The unit mounts the directory and not the file, because the CLI replaces the file by a rename.
The mount shows the service the whole login, with the refresh token, which the service does not read.

##### Staleness

A token's time is the difference of its claims `exp` and `iat`.
Nobody has read it from a real login.
The service answers 401 for a login whose token ends within 60 seconds.
It stays stale until a refresh that succeeds, or a new login, with the CLI and the same `CODEX_HOME`.
The CLI makes a token fresh at a use within 5 minutes of its end, and after a second 401 in a row.
`codex login status` does not.
So a login that nobody uses with the CLI goes stale.

A timer of the host that asks the CLI's app server, with `getAuthStatus` and `refreshToken: true` and `includeToken: false`, keeps a login fresh with no model call.
That is possible, and nobody built it.

##### One account, one route

The service serves the account of the first login that passes its checks, on the ordinary route, `chatgpt.com`.
It removes the headers by which a caller selects a route, and it refuses a login of another account than its first, or of another `auth_mode` than `chatgpt`.
A workspace with a route of its own, or a FedRAMP account, is not supported.
The operator who selects another workspace with the CLI changes the file's account: the service then refuses the login, and a restart takes the new account.

##### Many tasks on one login

All tasks and the operator draw on the one allowance of the account's plan.
The service's bounds of 64 calls at once, and 16 for a realm, bound the calls at one time and not the allowance.
One task can use the allowance up for all.
At its limit the backend answers 429 with `usage_limit_reached`, which passes.

The provider says:

- "API keys are still the recommended default for automation."
- "Use one `auth.json` per runner or per serialized workflow stream."
- "Do not share the same file across concurrent jobs or multiple machines."
- "Do not use this workflow for public or open-source repositories."

The pages are `https://learn.chatgpt.com/docs/auth` for the first and `https://learn.chatgpt.com/docs/auth/ci-cd-auth` for the others.
This design has one reader of the file, the service, for all calls, and the page gives no word on many calls at once.

One run on a host called the real backend: a Codex agent of an earlier image of Codex, as a task in a realm that held this service with a login of its own, made three model calls with the model `gpt-6.2-astra`, each answered 200, and ended with 0.
So the backend took the task's request with the two headers of the login and without the headers `Version` and `X-Codex-Routing-Hint` that the CLI sets with a login.
The service's record of each of those calls says that the client went away: Codex closes a call when it has the end of the response.

Nobody has seen:

- which other model names the backend takes;
- how long a token serves;
- the answer of the backend at the limit of a plan, or to many calls at once.

## The Antigravity service

`sealab-svc-antigravity` is an inference service for the Antigravity CLI, `agy`, which runs in a task on the operator's Google subscription with no credential in the task.
It is the like of the OpenAI service with an account login (see "An account login"), and it shares the program of `internal/inference`.
This section says only what differs.
A host has run `agy` 1.5.32 against the real provider, in the agent image, with a consumer plan of Google.
The steps of a login made a real login, the unit and the timer renewed it, and five tasks ran on it (see "The renewal" and "Tasks of a real run" below).
Nobody has seen which models a plan offers, or the header `X-Aicode-Account-Track` at the real provider.
The steps of a login, the unit that renews it and its timer are at the end of this section.
Offline, `agy` 1.5.31 ran a whole turn with a tool call through the proxy and the service, with made-up tokens, a stand-in of the realm socket and a stand-in of the provider.
With a stale login it ended at once with status 1, and its error held the service's message.
Offline, `sealab-agy-login --renew` renewed a made-up login with `agy` 1.5.32 and a stand-in of Google's token address, and kept the old login when that address gave no answer.
The facts of the two names, the session file and the header are those of `agy` 1.5.32 seen offline with a stand-in of Google.

- The command is `sealab-svc-antigravity --name SERVICE [--socket PATH] --key FILE [--insecure-upstream URL] [--max-calls 64] [--max-calls-per-realm 16]`.
  It has no `--kind`: the login is the one kind of credential, and the service holds no API key.
  `--key` names the login file that `agy` writes.
- The service states `google.com/antigravity/v1`, and has five endpoints, each to its own path of the provider, `https://daily-cloudcode-pa.googleapis.com`, the one origin of the service:

  | Endpoint | Path of the provider | Query |
  | --- | --- | --- |
  | `LoadCodeAssist` | `/v1internal:loadCodeAssist` | none |
  | `FetchAvailableModels` | `/v1internal:fetchAvailableModels` | none |
  | `FetchAdminControls` | `/v1internal:fetchAdminControls` | none |
  | `FetchUserInfo` | `/v1internal:fetchUserInfo` | none |
  | `StreamGenerateContent` | `/v1internal:streamGenerateContent` | exactly `alt=sse` |

  The body and the answer are the provider's, and the service reads no body.
  A call with any other query, or with none for `StreamGenerateContent`, gets 400 `INVALID_ARGUMENT` and goes to no provider, because Google reads a credential from a query too, such as `key` and `access_token`.
- The login is the file `agy` writes: `{"token":{"access_token","token_type","refresh_token","expiry"},"auth_method","id_token_email"}`.
  `agy` 1.5.32, seen offline, writes a login of today, a unified login, with two more members, `"unified":true` and `tier_display_name`.
  It writes it at `.gemini/antigravity-cli/antigravity-oauth-token-unified` and not at `antigravity-oauth-token`, with an empty file `antigravity-oauth-token-unified-session` of mode 0600 beside it.
  `agy models` renews a unified login only when that session file is there: without it `agy` says "Please sign in" and makes no call.
  `agy` sends `X-Aicode-Account-Track: consumer` only when its login has `"unified":true`.
  `sealab-agy-login` puts either kind at the one name `antigravity-oauth-token` in the secret's directory, and the service reads that name.
  The service reads three members at each call, `auth_method`, `token.access_token` and `token.expiry`, and no other, and it never writes and never renews.
  A renewal by `agy` puts a new file in its place, of mode 0600, which serves from the next call.
  The file is at most 64 KiB.
  A file that is no such object, that lacks one of the three, that has another `auth_method` than `consumer`, or whose `expiry` is no time of RFC 3339, gets 500 `INTERNAL`, and the record names the member and never a value.
  An `expiry` that is past, or within 60 seconds of now, gets 401 `UNAUTHENTICATED` with no call to the provider.
  The message says that the login is stale, and that a run of `agy` that renews it, or a new login, makes it fresh.
  At its start the service warns of a login that cannot serve, with `the login cannot serve at the start`, and starts.
- The service serves no one account.
  It does not read `id_token_email`, and a login of another account serves from the next call.
- The service removes every credential of the caller by the rule above, and `X-Goog-User-Project` in any spelling that the removal of the OpenAI account headers covers.
  It sets `Authorization: Bearer <access_token>` and adds no other header of its own.
  The other headers of `agy` pass, such as `Content-Type` and `User-Agent`, and `X-Aicode-Account-Track`, which `agy` sends when its own login file has the member `unified` set to true.
- A failure inside the relay has Google's error format, `{"error":{"code":429,"message":"...","status":"RESOURCE_EXHAUSTED"}}`, with the canonical status of each code:

  | Code | Status |
  | --- | --- |
  | 400 | `INVALID_ARGUMENT` |
  | 401 | `UNAUTHENTICATED` |
  | 429 | `RESOURCE_EXHAUSTED` |
  | 500 | `INTERNAL` |
  | 502 | `UNAVAILABLE` |
  | 504 | `DEADLINE_EXCEEDED` |

  The proxy's own errors have the same form, with `NOT_FOUND` for its 404.
- The service reads the count of tokens in the Gemini form, for `StreamGenerateContent` alone (see "The count of tokens").
  The other four calls state no count, and their line says so with the fixed text of an unknown form.
- The record is as for an account login: the line names `credential=account`, takes no request id from the provider, and holds no token, no part of one, no address of a person and no member of the login.
- `FetchUserInfo` is the call that `agy` makes for a check of the account, with the body `{"project":"NAME"}`.
  The service serves it, because a refusal of it ended the turn of `agy` with "Eligibility check failed".
  Offline, with `agy` 1.5.31 and 1.5.32 through the proxy and the service, 14 of 48 runs failed when the proxy answered the call with a 404, and 0 of 48 failed when a trial proxy answered it with the status 200 and `{}`.
  The call passes to the provider, as the other calls do, so that the provider sees what `agy` sends by itself.
  A task can read the answer of the provider, which may hold facts of the account.
  In a real run, about four of the seven calls of `FetchUserInfo` in each task show an error and the status 503 in the view of the task.
  The service's record says that the client went away for each: `agy` ends those calls itself, and the task does not suffer.
  Nobody has read the answer, which is about 47 bytes.
- The service reads no body, so it does not stop a tool of the provider's own that a body asks for, such as a search of the web.

The kind `antigravity` of the proxy serves the five paths at `127.0.0.1:11812` (see `docs/reference/agents.md`, "The proxy").

##### The steps of a login of the service's own

An install with Nix states the service, and a daemon that renews the login, with the fragment `antigravity`, and makes the login with an image of its own (`docs/reference/install.md`, "A fragment").
The steps below are those of a host that builds its images from the Containerfiles.

The program `sealab-agy-login` of the agent image (see `docs/reference/agents.md`, "The agent image") makes the login and renews it.
It runs `agy` with a private home, and writes the login into the directory of the secret as a new file of mode 0600 and a rename, so that the service never reads a part.
The directory holds the login and nothing else.

1. Make a directory of mode 0700 at an absolute path, `~/.config/sealab/secrets/antigravity`: `mkdir -p -m 0700 DIR`.
2. Build the agent image (see `docs/reference/install.md`, "Install").
3. Log in with the image, with the directory writable at `/run/sealab/secret`.
   The root of the container is the owner of the directory, so the container runs as user 0:
   ```
   podman run --rm -it --pull=never --user 0:0 --read-only --tmpfs /tmp --tmpfs /var/tmp \
     --entrypoint /usr/local/bin/sealab-agy-login \
     -v ~/.config/sealab/secrets/antigravity:/run/sealab/secret \
     -v /etc/ssl/certs/ca-certificates.crt:/etc/ssl/certs/ca-certificates.crt:ro localhost/sealab-agent:dev
   ```
   The second mount is the host's bundle of certificate authorities.
   The image holds none, so without the mount no certificate of Google verifies, and the login fails with "x509: certificate signed by unknown authority".
   The program runs `agy login --no-browser` on your terminal, and then puts the login at `DIR/antigravity-oauth-token`.
   It takes the file `antigravity-oauth-token-unified` when `agy` wrote it, and otherwise `antigravity-oauth-token`.
4. Print the unit with the directory mounted read-only:
   ```
   bin/sealab host unit antigravity --image localhost/sealab-svc-antigravity:dev \
     --secret ~/.config/sealab/secrets/antigravity --network \
     -- --key /run/sealab/secret/antigravity-oauth-token \
     > ~/.config/containers/systemd/sealab-svc-antigravity.container
   ```
5. Make systemd read the unit, and start it:
   ```
   systemctl --user daemon-reload
   systemctl --user start sealab-svc-antigravity.service
   ```

##### The renewal

`agy models` renews a login whose token ends within 4 minutes, and makes no model call.
`sealab-agy-login --renew` does nothing for a login that ends in more than 230 seconds, and otherwise runs `agy models` with a copy of the login in a private home.
The program ends `agy` after 60 seconds, and kills it 5 seconds later if it still runs.
The copy of a login whose member `unified` is true goes to `antigravity-oauth-token-unified` in the private home, with an empty `antigravity-oauth-token-unified-session` of mode 0600 beside it.
Any other login goes to `antigravity-oauth-token`.
After `agy models` the program reads the renewed login from the same name.
When the copy has a later expiry, the program puts it in place of the login.
Under `--renew` nothing of `agy` reaches the output, because it holds a token or the address of a person.
A login that a person made while the renewal ran stays.
A login that does not renew ends with one line, which says that the next run tries again, and that a login that keeps failing needs a new one, by step 3 above.

The unit `units/sealab-agy-login.container` runs `sealab-agy-login --renew` once and exits, in the image `localhost/sealab-agent:dev`, with the secret's directory writable at `/run/sealab/secret`, and the host's bundle of certificate authorities mounted read-only at `/etc/ssl/certs/ca-certificates.crt`.
Its root is read-only, it has a tmpfs at `/tmp` and `/var/tmp`, no capability and no new privilege, it pulls no image, and its network is podman's default, because the program speaks to Google itself.
The image sets `CLOUD_CODE_URL` for a task, and `sealab-agy-login` unsets it before it runs `agy`, so that `agy` speaks to Google and not to the address of the proxy.
The timer `units/sealab-agy-login.timer` starts it 2 minutes after the boot and every 2 minutes after each start, with `AccuracySec=1s`, so that the margin of 230 seconds in the program holds.
The unit's example of the secret's directory is that of `antigravity`: change the `Volume=` line for another name.
To install them:

```
mkdir -p ~/.config/systemd/user
cp units/sealab-agy-login.container ~/.config/containers/systemd/
cp units/sealab-agy-login.timer ~/.config/systemd/user/
systemctl --user daemon-reload
systemctl --user enable --now sealab-agy-login.timer
```

On a host, with a real login, the unit and the timer ran every 2 minutes.
While the login had more than 230 seconds left, each run ended at once.
The first run within the margin renewed the login: it took about 3 seconds, ended with success, and replaced the file.
A task after it ran on the renewed login.

`TestARenewalRenewsALoginThatEndsWithinTheMargin`, `TestARenewalThatFailsSaysWhatToDoAndKeepsTheOldLogin` and their neighbors in `agy_login_test.go` run the program with a stand-in `agy`.
`TestTheLoginUnitRunsTheRenewalOnceInAClosedContainer` and `TestTheLoginTimerStartsTheUnitEveryTwoMinutes` read the two unit files.

##### Tasks of a real run

On a host, five tasks ran in a realm with `antigravity` bound to the service, by `sealab task run ... agent -- agy 'TASK'`.
Each ended with status 0 and a right answer, and two of them ran a command with `run_command`.
The login was a unified login that `sealab-agy-login` put in the secret's directory as `antigravity-oauth-token`, mode 0600, the one file there.
The model of each task was `gemini-4-neon-control`, the default of `agy` for that plan: no task named a model.
A small task made 3 calls of `StreamGenerateContent`, with about 8,900 tokens of input, about 3,600 of them from a cache, and about 300 of output.
`sealab view usage` counted the calls by that model, and the view of each task showed a span for each call of the service.

## The Jev service

`sealab-svc-jev` is an inference service for Jev, TypeSafe's model of judgments, which a task asks questions about a text with no key in the task.
It shares the program of `internal/inference` and the rules of the Anthropic service, and this section says only what differs.
Its tests run against a stand-in of the provider, built from the provider's published documents (docs.typesafe.ai, read on 2026-12-18).
On a host, the service with a real key passed two calls to the provider.
A call with three questions, one of each of the kinds choice, noul and score, got 200, an answer by `jev-1.16.0` with all three, and its count of tokens in `Sealab-Facts`.
A call with no question got 422 with the provider's body `{"detail":[...]}`, and a bearer that the call carried did not reach the provider.
Each answer had the header `X-Typesafe-Request-Id`.
Nobody has seen a 429 or 529 of the provider, a header `Retry-After`, or the limits that the two headers `TypeSafe-Danger-Zone-Images` and `TypeSafe-Danger-Zone-Long-Context` change.

- The command is `sealab-svc-jev --name SERVICE [--socket PATH] --key FILE [--insecure-upstream URL] [--max-calls 64] [--max-calls-per-realm 16]`.
  It has no `--kind`: the key is the one kind of credential.
  The key file follows "The key file".
- The service states `typesafe.ai/systemone/v1`, the constant `jev.Protocol` in `internal/inference/jev`, and has one endpoint, `SystemOne`, to `POST /v1/systemone` of `https://api.typesafe.ai`.
  The endpoint takes any query, and the service reads no body.
  The body is JSON or multipart, as the provider defines it, and passes as it arrives: the service does not apply the limit of 32 MiB, and the provider answers 413 for a larger body.
- The service removes every credential of the caller by the rule above, and sets `Authorization: Bearer KEY` with the content of the key file.
  The other headers pass, such as `Content-Type` and the two headers `TypeSafe-Danger-Zone-Images` and `TypeSafe-Danger-Zone-Long-Context`, which are no credential.
  A task can set them, so a task can lift the limits that they change.
- The status, the headers and the body of the provider's answer pass, an error too: 400, 401, 413, 415, 422, 429 and 529.
  The service retries none of them.
  A task that gets 429 or 529 must wait before it tries again, as the provider asks.
- A failure inside the relay has the provider's form of an error, `{"detail":"..."}`, which its documents give for 400 and 422.
  The statuses are those of the table of failures at the start of this chapter, and no answer has a header `x-should-retry`.
- The count of tokens is in the form of a plain answer of Messages: `model` and `usage.input_tokens` and `usage.output_tokens` at the top of the answer.
  The answer has no stream, and no cache member, so the input is `input_tokens` alone.
- The record is as for a key.
  The provider documents no header that names a call; the line takes the request id from `X-Typesafe-Request-Id`, which real answers had.
- The service holds no list of the models: `jev-1.16.0`, `jev-1.14.0`, `jev-1.13.0`, `jev-latest` and `jev-preview` are the request's own member `model`, and the provider decides.
  The service offers no `GET /v1/models`, and no regional address.
- The time that the service waits for the head of an answer and between the bytes of an answer is 11 minutes, as for the other providers.
  The provider documents no time, so this bound is a guess.

To install it, build the binary and the image (see `docs/reference/install.md`, "The other services"), then print the unit and start it:

```
mkdir -p -m 0700 ~/.config/sealab/secrets/jev
# put the key in ~/.config/sealab/secrets/jev/key, of mode 0600
bin/sealab host unit jev --image localhost/sealab-svc-jev:dev \
  --secret ~/.config/sealab/secrets/jev --network \
  > ~/.config/containers/systemd/sealab-svc-jev.container
systemctl --user daemon-reload
systemctl --user start sealab-svc-jev.service
```

Or run it as a daemon in a realm of its own, where the operator offers the key's directory as a volume:

```
bin/sealab realm bind --image jev=localhost/sealab-svc-jev:dev --network inet=pasta:--map-guest-addr,none
bin/sealab volume new jev.key --dir ~/.config/sealab/secrets/jev
bin/sealab realm new jev --image svc=jev --attr sealab.telemetry/facts=enabled --network inet --volume jev.key:key:ro
bin/sealab daemon new jev --realm jev --serve jev --network inet svc -- --name jev --key /vol/key/key
bin/sealab realm bind --bind jev=jev/jev
```

Every task of that realm reads the key, so the realm holds this daemon alone.
Where a unit serves `jev` already, stop it and remove its service directory before the last command (see `docs/reference/services.md`, "A name that the root binds").
The program uses the certificate authorities of its image, which are those of the host that built it.
The attribute `sealab.telemetry/facts` is what makes the Linker read the count of tokens (see `docs/reference/telemetry.md`, "The Linker's spans").

A maker binds `jev` into a realm as it binds any service of the host.
The proxy has no kind for `jev`, so a task calls the endpoint through the Linker with a client of its own.

## The Tinker service

`sealab-svc-tinker` is an inference service for Tinker, the training API of Thinking Machines, which the Python SDK `tinker` calls.
A task trains and samples with the SDK and holds neither the key of the provider nor a JWT of the provider.
It shares the program of `internal/inference`, and this section says only what differs.
The tests run against a stand-in of the provider, built from the SDK `tinker` 0.43.0.

- The command is `sealab-svc-tinker --name SERVICE [--socket PATH] --key FILE [--insecure-upstream URL] [--max-calls 64] [--max-calls-per-realm 16]`.
  It has no `--kind`: the key, which starts with `tml-`, is the one kind of credential.
  The key file follows "The key file".
- The service states `thinkingmachines.dev/tinker/v1`, the constant `tinker.Protocol` in `internal/inference/tinker`.
  It has one endpoint for each call that a training, a sampling and an evaluation make, below `https://tinker.thinkingmachines.dev/services/tinker-prod/api/v1/`:
  `ClientConfig`, `ClientDynamicConfig`, `CreateSession`, `SessionHeartbeat`, `Telemetry`, `CreateModel`, `GetInfo`, `LoadWeights`, `ForwardBackward`, `OptimStep`, `SaveWeights`, `SaveWeightsForSampler`, `CreateSamplingSession`, `JoinSamplingSession`, `Asample`, `RetrieveFuture`, `RetrieveFutures` and `CancelFuture` are `POST` to the path of the same name in snake case, such as `POST .../create_model`.
  `GetServerCapabilities` is `GET .../get_server_capabilities`.
  `Samplers` is `GET .../samplers/ID`, and the call carries the ID in the query, `Samplers?id=ID`, because every call reaches the service as a `POST` with no part of the path after the endpoint's name.
  The service checks the ID: at most 256 bytes of letters, digits and `-`, `_`, `:` and `.`, the first a letter or a digit.
  A call with another ID, with another query, with the parameter twice or with none gets 400, and no call goes to the provider.
- The service passes no other path of the provider.
  There is no endpoint for billing, administration, checkpoints, sessions of others or weights to other hosts, and a call to a name that is not in the list gets the answer of the service for an unknown endpoint.
  The command `tinker checkpoint download` has no endpoint, and so does not work.
- The body of a call and the answer pass as they come, JSON or protobuf, with or without `Content-Encoding: zstd`.
  The service reads no body, asks the provider for no encoding of the answer, and decodes none.
  `RetrieveFuture` and `RetrieveFutures` are long polls that the provider holds up to about 30 seconds, and 408 means ask again: the status and the body pass.
  The bounds of time of an answer are 11 minutes, as for the other providers, and there is no stream and no websocket.
- The service counts no tokens: no endpoint has a form of the count, so no answer has the trailer `Sealab-Facts`, and the record of each call has `no_count`.
  It prices nothing.

The credential:

- The service removes every credential of a call by the rule above, `X-API-Key` among them.
  The task holds no key.
  The SDK needs a key that starts with `tml-`, so the task sets `TINKER_API_KEY` to any value of that form, which the service removes.
- `AuthToken` is answered by the service itself, with no call to the provider.
  The SDK calls `ClientConfig` and, when the answer says `pjwt_auth_enabled`, `AuthToken` with the body `{}`.
  The answer is `{"jwt":"..."}`, a JWT of `alg` `none` whose payload has `iat` now and `exp` one hour later and which has no valid signature.
  The SDK reads the payload and does not check the signature, takes the JWT, renews it at half of its life and sends it in `X-API-Key`.
  The provider would refuse that JWT, and the service removes it from every call.
- The service sets its own credential.
  At the first call other than `ClientConfig` it sends `POST .../auth/token` with the body `{}` and the key in `X-API-Key`, and keeps the JWT of the answer in memory, never in a file.
  It sends that JWT in `X-API-Key` and renews it when half of its life has passed (`exp - iat` of its payload) or when 60 seconds or less remain, and when the key file holds another key.
  Calls at once wait for one renewal, which ends within 30 seconds: a request for a JWT that has no answer by then is 502.
  A JWT whose payload has no `iat` and no `exp` is refused with 502.
  `ClientConfig` gets the key itself in `X-API-Key`, and no JWT, as the SDK sends it.
  The SDK calls `client/config` before it asks for a JWT, and the provider answers a JWT there with 401 and `{"detail":"Unable to validate credential"}`.
  Every other call gets the JWT.
- When the provider answers 401 with `error="invalid_token"` in `WWW-Authenticate`, the service drops that JWT, gets a new one and sends the call once more, with the same body.
  It keeps a body of at most 8 MiB for that.
  For a larger body, or a body that the provider answered before it ended, the service passes the 401, and the SDK then asks `AuthToken` again and sends the call once more itself.
  The service does not send a call a third time.
- When the provider's `auth/token` answers with a status of 400 or above, the call gets the provider's answer: its status and body, and its headers `Content-Type`, `Retry-After` and `WWW-Authenticate`.
  A failure to reach the provider is 502.

The SDK runs up to 400 calls at once, and the service refuses a call above its bounds with 429.
A realm that trains needs `--max-calls` and `--max-calls-per-realm` above the defaults of 64 and 16, such as `--max-calls 512 --max-calls-per-realm 400`.
Each call holds a connection to the provider and some tens of KiB while it lasts, and a long poll lasts about 30 seconds.

A task reaches the service through the kind `tinker` of the proxy (see `docs/reference/agents.md`, "The proxy"), at `http://127.0.0.1:11813`:

- The SDK takes `TINKER_BASE_URL`, drops a trailing `/` and adds `/api/v1/NAME` for each call.
  With `TINKER_BASE_URL=http://127.0.0.1:11813` its calls reach `/api/v1/client/config`, `/api/v1/auth/token` and the rest.
  The proxy maps each path to the endpoint of that name, and `GET /api/v1/get_server_capabilities` and `GET /api/v1/samplers/ID` to `GetServerCapabilities` and `Samplers?id=ID`.
  Every other request gets 404 in the form `{"detail":"..."}`, and no call goes to the realm socket.
- The task sets `TINKER_API_KEY=tml-sealab-placeholder`, a key of the form that the SDK needs, which the service removes, and `TINKER_TELEMETRY=0`, because the SDK's own telemetry goes to the provider.
- A program runs under the proxy with no harness: `sealab-proxy --require tinker -- python train.py`, in a realm that binds the service under the name `tinker`, or under the name that `SEALAB_PROXY_TINKER_SERVICE` gives.
- The tests of the kind run against stand-ins of the realm socket, of the service and of the provider, with the calls that the SDK is known to make.

The form of the service's own errors is `{"detail":"..."}`: the provider's documents give no form of its own, so this one is a guess.
The statuses are those of the table of failures at the start of this chapter.
The record takes the request id from `X-Request-Id`, which is also a guess.

Seen with the real provider on 2026-12-18, with the SDK 0.43.0 in a task through the kind `tinker`: a sampling from a base model, a training of a LoRA of rank 8 for 12 steps, a save of its weights for a sampler and a sampling from them.
The run made 99 calls: 70 answered 200, 27 answered 202 and 2 answered 408, the long polls of `RetrieveFuture`.
`auth/token` takes the key and answers `{"jwt":"..."}`.
The SDK takes the service's own JWT, and the provider takes the service's JWT on every call but `client/config`.
The provider answers a refused credential with 401 and `{"detail":"Unable to validate credential"}`.
The SDK's HTTP client needs the system's CA certificates in the image, also for the loopback address of the kind.

The image `localhost/sealab-tinker:dev` holds the SDK (`images/tinker/Containerfile`).
It is the stage `lower` of the base image with the Debian packages `ca-certificates` and `python3-venv`, a venv at `/opt/tinker` that holds the packages of `images/tinker/requirements.txt`: tinker 0.43.0, tml-renderers 0.5.2, torch 2.15.0+cpu for the CPU, and their dependencies, each with its hashes, and the binary of the base image above them.
The build runs `pip install --require-hashes` and needs the network.
The image sets `PATH`, `TINKER_BASE_URL=http://127.0.0.1:11813`, `TINKER_API_KEY=tml-sealab-placeholder` and `TINKER_TELEMETRY=0`, and its user is `1000:1000`.
The base image's entry point is the proxy, so the kind `tinker` serves the SDK when the realm holds the service.
Build the base image and its stage `lower` first (see `docs/reference/install.md`, "Install"), then, from the repository root:

```
podman build -t localhost/sealab-tinker:dev -f images/tinker/Containerfile .
```

A realm that holds the service `tinker` and the image runs a Python program in a task:

```
sealab realm bind --image tinker=localhost/sealab-tinker:dev
sealab realm new R --bind tinker --image tinker
sealab task run --realm R tinker -- python3 - < program.py
```

The entry point is `sealab-proxy --` with no `--require tinker`.
In a realm without the service `tinker`, the SDK gets a refused connection at `127.0.0.1:11813` and no line that names the missing bind.
The command `sealab-proxy --require tinker -- python3 - < program.py` fails at its start instead, with that name.

The image is 1.2 GB, mostly torch.
A prototype of the image ran the program of the real run above.
Nobody has built the image from this Containerfile: only the host can, and nobody has run the SDK in it.

What nobody has seen: the life of the provider's JWT, its `WWW-Authenticate` for a JWT that has run out, its limits, and the headers of its answers.

To install it, build the binary and the image (see `docs/reference/install.md`, "The other services"), then print the unit and start it:

```
mkdir -p -m 0700 ~/.config/sealab/secrets/tinker
# put the key in ~/.config/sealab/secrets/tinker/key, of mode 0600
bin/sealab host unit tinker --image localhost/sealab-svc-tinker:dev \
  --secret ~/.config/sealab/secrets/tinker --network \
  > ~/.config/containers/systemd/sealab-svc-tinker.container
systemctl --user daemon-reload
systemctl --user start sealab-svc-tinker.service
```

Add `--max-calls` and `--max-calls-per-realm` to the unit's command for a realm that trains.
A maker binds `tinker` into a realm as it binds any service of the host.
A task reaches the endpoints through the kind `tinker` of the proxy, as this section says above, or through the Linker with a client of its own.

## The llama service

`sealab-svc-llama` passes each `Messages` call to `POST /v1/messages` of a llama.cpp server, on a unix socket.
It passes each `Decide` call to `POST /v1/decide` of the same server (see "Decide").
The service runs the server as its child with `--server`, or passes calls to a server that the host's operator runs.
The image `localhost/sealab-svc-llama:dev` holds llama.cpp's server, built with CUDA for one GPU architecture (see `docs/reference/install.md`, "Install"), at `/opt/llama/llama-server`, and the binary.
Its entry point gives `--server /opt/llama/llama-server`, so a unit gives no `--server`.
The mode without `--server` stays for a server that runs elsewhere on the host.
A unit of this image cannot use it: the unit's Exec follows the entry point, so the service always runs the server of the image, and first removes the file at the upstream path.
It shares the program of `internal/inference`: the relay, the bounds, the record and the removal of every credential of a call work as this chapter says.
The command is `sealab-svc-llama --name SERVICE [--socket PATH] [--upstream PATH] [--server PROGRAM] [--max-calls 64] [--max-calls-per-realm 16] [-- ARG...]`.
`--upstream` is an absolute path, and by default `upstream.sock` in the directory of `--socket`, or without `--socket` in the directory for temporary files.
The service does not check the upstream at its start: a call with no server there gets 502.

With `--server PROGRAM`, an absolute path, the service runs the server:

- It removes the file at the upstream path first, and starts no server when the removal fails for another reason than a missing file.
- It starts `PROGRAM ARG... --host UPSTREAM`: the arguments after `--` unchanged, then the `--host` that the service adds, with the upstream path.
  The server inherits the service's environment, and shares its standard output and standard error.
  llama.cpp's server reads a `--host` that ends in `.sock` as a unix socket, so the upstream path must end in `.sock`.
- It serves at once and does not wait for the server: a call that comes before the server listens gets 502.
- It ends with the server.
  When the server ends before the service gets SIGTERM or SIGINT, the service exits with status 1, and systemd restarts the unit.
  At SIGTERM or SIGINT the service sends the server SIGTERM at once.
  It waits at most 10 seconds for the calls in progress, then at most 5 seconds for the server, and then kills it.
  It exits with status 0, or with status 1 when a call outlasts the 10 seconds.
  After an error of the socket the service sends the server SIGTERM too.

Without `--server`, an argument after `--` is refused.

It differs from the Anthropic service as follows:

- It holds no key.
  It has no `--key`, reads no file and sets no credential on a call.
- It has no network, and no `--insecure-upstream`.
  It dials the unix socket and no other address.
- It answers no 500 for a key, because it has none.
- It states `anthropic.com/messages/v1`, as the Anthropic service does.
- It has a second endpoint, `Decide`, which the protocol does not cover (see "Decide").

The unit of this image with no GPU has no key and no network, and gives the server no model:

```
bin/sealab host unit llama --image localhost/sealab-svc-llama:dev
```

The unit of one container, with the GPU and the model's directory (`/srv/models` and `m.gguf` are examples):

```
bin/sealab host unit llama --image localhost/sealab-svc-llama:dev --gpu --data /srv/models \
  -- -- --model /run/sealab/data/m.gguf --device CUDA0
```

The first `--` starts the program's arguments, and the program's own `--` starts the server's arguments: the unit passes them after `--name` and `--socket`, so the Exec line ends in `-- --model /run/sealab/data/m.gguf --device CUDA0`.
With no usable GPU, the server computes on the CPU and only warns.
With `--device CUDA0` it ends at its start, and systemd starts the unit again.
At a start, a call before the server listens gets 502 from the service.
Then, while the server loads the model, a call gets the server's own 503 with the message "Loading model".
Then calls pass.
With the model's file in the page cache, the server was ready within some seconds.
The unit with `--gpu` has a writable root, a weaker wall than the read-only root of the other units.
The unit runs the server because the image's entry point gives `--server`.
With an image whose entry point gives no `--server`, a unit without `--data` mounts only `%t/sealab/services/llama` (`%t` is systemd's name for the runtime directory), so a server of the host whose socket is elsewhere does not reach the container.
The server's socket must be `upstream.sock` in that directory, or another file of it that `--upstream` names.
`sealab host unit` refuses `%` in an argument, so write a literal path after `--upstream`.

As a daemon of a realm, the program takes no `--socket`, and the realm holds the GPU and the directory of the models:

```
bin/sealab realm bind --image llama=localhost/sealab-svc-llama:dev --device gpu=nvidia.com/gpu=all
bin/sealab volume new llama.models --dir /srv/models
bin/sealab realm new llama --image svc=llama --attr sealab.telemetry/facts=enabled --device gpu --memory 16G \
  --volume llama.models:models:ro
bin/sealab daemon new llama --realm llama --serve llama --device gpu svc -- --name llama \
  -- --model /vol/models/m.gguf --device CUDA0
bin/sealab realm bind --bind llama=llama/llama
```

The attribute `sealab.telemetry/facts` is what makes the Linker read the count of tokens (see `docs/reference/telemetry.md`, "The Linker's spans").
The realm's `--memory` bounds the server, whose own part is large even when the GPU holds the model; the pages of the model's file count in it too, and the kernel takes those back.

### Decide

`Decide` answers questions about one text with a probability for each option, and writes no token.
The protocol names `Messages` alone, so a caller learns of `Decide` from the description of the service: `sealab service describe SERVICE/Decide`.
No kind of the proxy calls `Decide`, so a harness reaches `Messages` alone.
The service does not read or check the body, and it does not ask whether the server has the route.

A call to `Decide` goes to `POST /v1/decide` with no query.
A call that has a query gets 400 `invalid_request_error` and goes to no server.
The body passes as it arrives, and the server's status, headers and body pass, with the changes that the relay makes to an answer of `Messages` (see "The inference service").
The bounds on calls at once and on time are those of `Messages`: a `Decide` call and a `Messages` call count alike.
The line of a `Decide` call in the record is that of any call.

The body is one JSON object:

```json
{"text": "The backup of Tuesday failed at 02:10. The backup of Wednesday ran clean.",
 "head": "yesno",
 "questions": [
   {"id": "tue", "question": "Did the backup of Tuesday fail?", "options": ["Yes", "No"]},
   {"id": "wed", "question": "Did the backup of Wednesday fail?", "options": ["Yes", "No"]}]}
```

- `text` is the text that the questions are about. The server's context bounds it.
- `head` is the name of a decision head that the server loaded at its start.
- `questions` holds 1 to 64 objects. Each has `id`, a string that is not empty and that no other question of the call has, `question`, and `options`, 2 to 8 strings.
  A question with its options and the server's markers holds at most 512 tokens.
  A question can hold `readout`, the name of one value that a head was fitted to.

The server says which heads and readouts there are.

The answer is one JSON object, and never a stream:

```json
{"answers": {"tue": {"probs": [0.931, 0.069], "selected": 0},
             "wed": {"probs": [0.106, 0.894], "selected": 1}},
 "usage": {"text_tokens": 21, "probes": 2, "probe_tokens": 74}}
```

- `answers` has one member for each `id`.
  `probs` has one number from 0 to 1 for each option, in the order of `options`, and `selected` is the index of the largest.
  The answer of a question with a `readout` holds `score`, a number, too.
- A question that the server refuses by itself has `{"error": {"type": ..., "message": ...}}` in the place of its answer, and the status is still 200.
  Examples are a question with too few options and a question that is too long.
- `usage` counts the tokens that the server read: `text_tokens` for the text, `probe_tokens` for the questions that it answered, and `probes` for their number.

A call takes about 0.5 seconds for 1,000 tokens of text, and about 0.12 to 0.4 seconds for each question.
The server answers the questions of all callers one after another.

The server's errors pass, each in the error format of the Messages API, `{"type":"error","error":{"type":...,"message":...}}`:

| Status | When |
| --- | --- |
| 400 `invalid_request_error` | The body has a wrong shape: no `text`, no `head`, no question, more than 64, a repeated `id`, an unknown member. |
| 404 `not_found_error` | The server has no head of that name. |
| 404, message `unknown route` | The server has no route `/v1/decide`: it lacks the route, or it started with no head. A caller reads this as "this model has no decisions". |
| 429 | The server's queue is full, it holds as many texts as it may, or it has no memory for this text. |
| 5xx | A fault of the server. |

The errors of the service itself are those of `Messages` (see "The inference service"), and the 400 for a call that has a query.

The service reads no count of tokens from the answer of `Decide`, so it states no fact of the call, and its line has `no_count`.
`Usage` of the telemetry read service sums only the calls that state a fact, so it does not count a `Decide` call (see `docs/reference/telemetry.md`).

## The network

The Linker and the Runner have no network, and the inference service needs one.
The llama service has none.
The service's unit uses podman's default network, and that network lets the container connect to any host.
Rootless podman offers no simple limit to one host: pasta has no list of allowed destinations, and a podman network is either open or internal, with no way out at all.
The limit to the provider's host (`api.anthropic.com`, `api.openai.com`, `chatgpt.com` for an account login of the OpenAI service, `daily-cloudcode-pa.googleapis.com` for the Antigravity service, `api.typesafe.ai` for the Jev service, or `tinker.thinkingmachines.dev` for the Tinker service) on port 443 is therefore a rule in the service's code, and not a wall: the service dials the host of the origin of the call's kind and no other, and `--insecure-upstream` alone changes that origin.
A process that took over the service could connect anywhere.

## Install a service

The service `main.anthropic` serves on `$XDG_RUNTIME_DIR/sealab/services/main.anthropic/service.sock`, with its secret `~/.config/sealab/secrets/main.anthropic`.
`docs/reference/services.md`, "A service of the host, from start to end" gives the commands that print its unit and start it.
The unit mounts the secret's directory read-only at `/run/sealab/secret`, and the service reads `/run/sealab/secret/key` at each call.
The service refuses a directory of another mode than 0700 or 0500, a directory that is a link, and a key file of another mode than 0600 or 0400.
Each service sees only its own secret.
The socket of each service is in a directory of its own, below `$XDG_RUNTIME_DIR/sealab/services`, which the Linker's unit also mounts.
No task mounts it, and the unit of another service mounts it only when the operator gives that unit `--calls` with the service's name (see `docs/reference/services.md`, "sealab host unit"), which is never for a service that holds a key.

To point the service at a credential of another kind or at a stand-in of the provider, print its unit again with the program's flags after `--`, put it in place of the old one, reload systemd and restart the service:

```
bin/sealab host unit main.anthropic --image localhost/sealab-svc-anthropic:dev \
  --secret ~/.config/sealab/secrets/main.anthropic --network \
  -- --kind token --insecure-upstream http://host.containers.internal:8080 \
  > ~/.config/containers/systemd/sealab-svc-main.anthropic.container
systemctl --user daemon-reload
systemctl --user restart sealab-svc-main.anthropic.service
```

The unit mounts the host's bundle of certificate authorities, `/etc/ssl/certs/ca-certificates.crt`, read-only over the image's own, so that they follow the host's updates.
The service runs as root of its container, which rootless podman maps to the host user, the owner of the key file and of the socket's directory; the unit drops every capability.
On a host that keeps the bundle at another path, put that path in the unit's line of the bundle.
A unit whose line of the bundle names a missing file does not start.
A unit without that line uses the certificate authorities of the image, which are those of the host that built it.

`--kind` is `auto`, the default, which reads the kind from the prefix `sk-ant-api` or `sk-ant-oat`; `key`, for an API key; or `token`, for a token of `claude setup-token`.
A credential of another prefix needs `key` or `token`.
The unit holds the secret's directory and the flags, and never the key.
A flag that the unit leaves out leaves the program's own default.

With an address other than the provider's, the service logs at its start that it does not talk to the provider.
A stand-in on the host must listen on an address that the container can reach, such as the host's address on its network.
Inside the container, `host.containers.internal` names the host, and the host's loopback cannot be reached.

To add a second inference service, `second.anthropic`, place its key in the secret `second.anthropic`, print its unit with the name `second.anthropic` and `--secret ~/.config/sealab/secrets/second.anthropic`, and start it.
The root lists the new service as soon as its program serves, with no restart of the Linker.

An inference service starts with the user's systemd manager, because its unit is wanted by `default.target` (see `docs/reference/install.md`, "Install", for when that manager runs).
To stop one: `systemctl --user stop sealab-svc-main.anthropic.service`.
A realm that holds a stopped service gets `unavailable` from the Linker for each call, and `GET /` lists the service with an error.
