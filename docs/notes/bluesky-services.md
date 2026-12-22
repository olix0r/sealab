# The Bluesky services: two services, two protocols

Sealab hosts two Bluesky services, `bsky.read` and `bsky.account`, split at the credential.
The bot is simbot, a bot that answers on Bluesky and the second project that sealab hosts.
The Linker is the sealab service that relays each call of a task.
All of this design is built, and one question under "Open questions" stays open.

## The two services

| Service | Protocol | Secret | Endpoints |
|---|---|---|---|
| `bsky.read` | `sealab.olix0r.net/bluesky/read/v1` | none | `Thread`, `Profile`, `Follows`, `Followers`, `AuthorFeed`, `Feed`, `Posts`, `Image`, `Search`, `Profiles`, `Changes`, `SigningKey`, `Caller` |
| `bsky.account` | `sealab.olix0r.net/bluesky/account/v1` | one app password | `Account`, `Notifications`, `Feed`, `Like`, `Reply`, `Post`, `Follow`, `Unfollow`, `Labeler`, `StarterPack` |

- The line between the two is the credential.
  A service that holds no secret can be lent to any realm, and one that holds an account is lent to the realm that acts as that account.
- No endpoint is in both.
  A public read goes out with no account, so it shows the public view and not the account's, and it spends none of the account's rate.
- The bodies, the answers and the errors of the eight endpoints stay as they are.
- A second account is a second unit with a name of its own, and the same protocol.

## What the merge gives and what it takes

- One sign-in, one session and one refresh for an account, in place of two that do not know of each other.
- One key file, one unit and one mode fewer.
- A realm that can read the notifications can also like and reply.
  Nothing in the realm divides the two any more, and the operator still can: `--max-likes-per-hour 0 --max-replies-per-hour 0 --max-labeler-per-hour 0` makes an account service that only reads, because `--max-posts-per-hour`, `--max-follows-per-hour`, `--max-unfollows-per-hour` and `--max-starter-pack-records-per-hour` are 0 by default.
- The bounds on the acts stay, with the same defaults.

## The protocols

- Each description states its protocol, and the Linker passes it on, so `Show` of a realm names it and the Linker checks nothing more.
- The owner part is `sealab.olix0r.net`, as for the project's other protocols: the endpoints are the project's own, and the bodies only borrow the lexicon's names.
- A client can find its service by the protocol and not by a name that both sides must know.
  The names `bsky.read` and `bsky.account` are then the operator's choice and no convention.

## Tracing

### What holds

- The Linker writes one span for each call of a service by a task: the service, the endpoint, the status, the duration, the bytes and the realm's path.
  So `bsky.account/Reply` is in the trace already, and the merge loses no detail: the endpoint names the act.
- The service builds each request to Bluesky itself, so no `traceparent` and no other header of the caller leaves the host.
- The service's own line of an act holds the caller's realm and the new record.
  It holds `trace_id` and `parent_span_id` from the `traceparent` that the Linker sets, as the inference service's lines do.
  So a reader can go from a span to the record that it made.
  The lines of the sign-in and of the refresh of the session hold neither id, though a call can start either.

### What this design adds

1. **The line of an act holds the trace ids,** as above; the other endpoints write no line of a call.
   This needs nothing of the Linker.
2. **The service states facts of a call** (`observability.md`, "The facts of a call").
   The errors alone hide one thing that an operator needs: `unavailable` is the answer for a reached bound, for a failed sign-in and for a Bluesky that does not answer.
   The facts are two: `upstream.status_code`, the status that Bluesky gave, and `error.type`, which is `bound`, `sign-in` or `upstream` for an `unavailable`.
   Bluesky is the second user of that contract, and shows that the Linker's part knows nothing of inference.
3. **No fact names a person or a post.**
   A URI, a DID, a handle and a text stay out of the telemetry store.
   The service's log holds the URI of an act, and the trace id leads to it.

The service sends no span of its own for its call to Bluesky: the Linker is the one sender, and the span's duration holds that call.

### What the caller decides

A bot that runs for weeks is one task, and a call with no `traceparent` is in the trace of its task.
So every call that it ever makes is in one trace.
One span for each mention, with `Like`, `Thread`, the model's call and `Reply` below it, needs the bot to start a span for each mention and to send its `traceparent` on those calls.
`sealab.span` of the module `sealab` does both: the span is a child of the task's span, in the task's trace.
`Notifications` stays outside: one call of it gives many mentions.
The bot's realm holds `sealab.telemetry.write`, which takes the span of the mention itself.
The intake keeps it in the task's trace, as it is.
This is the caller's work, and no service can do it.

## The steps

All four are built.

1. The program: the mode `account`, the two protocols, and the trace ids in its lines.
   The modes `inbox` and `act` are gone: the program refuses them.
2. The host: a unit `bsky.account` with the one key file.
3. The bot: one name, `bsky.account`, and a trace for each mention.
4. The facts of this service.

## Open questions

- Whether a reached bound stays `unavailable`.
  The Linker marks each answer of 500 or above as an error, so a bound that works as it should shows as a fault in a trace.
