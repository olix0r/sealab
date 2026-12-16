# The Bluesky service

The Bluesky service is a service of the host that serves Bluesky in one of two modes.
The program is `sealab-svc-bsky`, the entry point of the image `localhost/sealab-svc-bsky:dev`.
The mode `read` reads public data from one AppView, and the image of a post from one image host, with no account.
The mode `account` reads the notifications of one account and makes likes and replies for it, through one session, and holds that account's app password, which a caller never sees.
`--mode` takes `read` or `account`; any other value is an error that names the two.

A call of either mode states at most two facts in the trailer `Sealab-Facts`, for the Linker to put on its span of the call.
`upstream.status_code` is the status that the server gave.
A call states it when the server answers the request that decides the call.
A sign-in that succeeds states no status, so the first call of `Account` states no fact.
`error.type` names the cause of an `unavailable`, and it has one of three words.
`bound` means that the bound of an act in an hour refuses the call.
`sign-in` means that the session has no sign-in: the key file cannot serve, the server refuses the sign-in or answers it without a member, or the session waits after a sign-in that failed.
`upstream` means that the server does not answer, or answers with a status that the call cannot use.
A call that the service refuses before it makes a request, for an input that does not fit, states no fact.
No fact holds a password, a token, a did, a handle, a uri or a text, and none names a person or a post.

## The mode read

The mode read reads public data of Bluesky from one AppView, and the image of a post from one image host, with no account.
It holds no secret and no state.
The command is `sealab-svc-bsky --name SERVICE --socket PATH --mode read [--insecure-upstream URL] [--insecure-image-upstream URL]`.
`--mode` is a flag and not a first word, because the unit's flags come first in its command.
`--insecure-upstream` is the AppView's origin, a scheme (`http` or `https`) and a host without a path, and it defaults to `https://public.api.bsky.app`.
With another origin, the service logs a warning that names the origin at its start.
`--insecure-image-upstream` is the image host's origin, with the same rules as `--insecure-upstream`, and it defaults to `https://cdn.bsky.app`.
With another image origin, the service logs a warning that names the `image_origin` at its start.
The start line also names the `image_origin`.
The mode `account` refuses `--insecure-image-upstream`.
The mode `read` refuses `--account`, `--key`, `--pds`, `--max-likes-per-hour` and `--max-replies-per-hour`, with an error that names the flag.
Its description states the protocol `sealab.olix0r.net/bluesky/read/v1`, the constant `bsky.ReadProtocol` in `internal/bsky`.

`Thread`, `Profile` and `Follows` each make one `GET` of `ORIGIN/xrpc/QUERY` at the AppView, one query of the lexicon that atproto's lexicons define.
The body's members are the query's parameters, and the answer is the query's output, with the same members and values: the service removes the white space between tokens.
`Image` makes one `GET` at the image host.
The service uses no proxy from the environment and follows no redirect, and a call to the AppView or to the image host ends after 30 seconds.

| Endpoint | Query | Body |
| --- | --- | --- |
| `Thread` | `app.bsky.feed.getPostThread` | `uri`; `parentHeight`, from 0 to 32, 8 when absent; the service sets `depth` to 0 |
| `Profile` | `app.bsky.actor.getProfile` | `actor` |
| `Follows` | `app.bsky.graph.getFollows` | `actor`; `limit`, from 1 to 100; `cursor` |
| `Image` | none: `GET` of `IMAGE_ORIGIN/img/feed_thumbnail/plain/DID/CID@jpeg` | `did`, `cid`; the answer is `{"mime": …, "data": …}`, with the image in base64 |

The service reads at most 1 MiB of an answer of `Thread`, `Profile` and `Follows`.
The errors are these:

- `invalid_argument`: the body does not fit the endpoint's input, or `parentHeight` or `limit` is out of its range.
  The service makes no call to the AppView.
- `not_found`: the AppView answers with status 400, as it does for a post or an account that it does not have.
  Its status alone decides, because its `error` member does not tell a missing object from a malformed parameter.
  The message quotes the `error` and the `message` of its body.
- `unavailable`: a status other than 200 and 400, a refused connection, no answer within 30 seconds, or a body that the service cannot read in full.
- `internal`: status 200 with more than 1 MiB, or with anything that is not one JSON object.

`Image` takes `did` and `cid`, and the caller chooses nothing else of the call.
`did` must match `did:plc:` and 24 characters of base32 in lower case, or `did:web:` and a host of 1 to 253 characters from `a-z`, `0-9`, `.` and `-`.
`cid` must be the prefix `b` and 7 to 255 characters of base32 in lower case.
`mime` is the media type of the answer's `Content-Type`, without parameters.
The service reads at most 786433 bytes of the image, and the answer, as JSON, may hold at most 1 MiB.
The errors of `Image` are these:

- `invalid_argument`: the body does not fit the input, or `did` or `cid` has another form.
  The service makes no call to the image host.
- `not_found`: the image host answers with status 404.
- `unavailable`: a status other than 200 and 404, a redirect, a refused connection, no answer within 30 seconds, or a body that the service cannot read in full.
- `internal`: status 200 with a `Content-Type` that is not `image/` and a subtype, or an answer above 1 MiB.

Three points of the mode `read` are beliefs that nobody checked against the service's own calls to a real server:

- The image host serves the thumbnail of an image at `/img/feed_thumbnail/plain/DID/CID@jpeg`, and an unknown CID gives status 404.
  A call by hand gave status 200 with `image/jpeg` for a real image, but the service has made no call to the real image host.
  The constant `DefaultImageOrigin` in `read.go` and the function `image` hold this belief.
- A `did` has the form of `didForm` in `act.go`: a `did:plc` identifier is 24 characters of base32 in lower case.
  A `did:web` with a port does not match.
- A `cid` of an image is CIDv1 in base32 with the prefix `b`, at most 256 characters long.
  A CID of another form, such as CIDv0 or base58, does not match.

The unit, as `sealab host unit` prints it:

```
bin/sealab host unit bsky.read --image localhost/sealab-svc-bsky:dev --network -- --mode read
```

Build the image as `docs/reference/install.md`, "Install", shows, and install and start the unit as `docs/reference/services.md`, "A service of the host, from start to end", shows.

## The mode account

The mode `account` is the service `bsky.account`.
It is the one place where the system writes in public under a person's account.
It serves one account through one session, with the endpoints `Account`, `Notifications`, `Like` and `Reply`.
The command is `sealab-svc-bsky --name SERVICE --socket PATH --mode account --account HANDLE --key FILE [--pds URL] [--insecure-upstream URL] [--max-likes-per-hour N] [--max-replies-per-hour N]`.
`--account` and `--key` are required.
`--pds` is the account's server, an `https` origin without a path, and it defaults to `https://bsky.social`.
`--insecure-upstream` defaults to the empty string, and then the service calls the `--pds` origin.
With another origin, the service logs a warning that names the origin at its start.
It takes `http` or `https`, and the sign-in sends the app password to it.
`--max-likes-per-hour` and `--max-replies-per-hour` default to 20.
A bound is 0 or more, and a bound of 0 refuses each call of its act.
The start line names the account and the two bounds.
Its description states the protocol `sealab.olix0r.net/bluesky/account/v1`, the constant `bsky.AccountProtocol` in `internal/bsky`.

| Endpoint | Query | Body |
| --- | --- | --- |
| `Account` | none | `{}`; the answer is `{"did": …, "handle": …}` |
| `Notifications` | `app.bsky.notification.listNotifications` | `limit`, from 1 to 100; `cursor` |

`Notifications` makes one `GET` of `ORIGIN/xrpc/app.bsky.notification.listNotifications` and gives the query's output, unchanged.
It reads at most 1 MiB of an answer, as the mode `read` does.
The errors of `Notifications` are those of `Thread`, `Profile` and `Follows` in the mode `read`, and one more: `unavailable` also covers a session that has no sign-in.
`Account` gives `invalid_argument` for a body that is not the empty object, and `unavailable` when the session has no sign-in.
A `limit` out of its range is `invalid_argument`, and the service makes no call.

The service keeps its session in memory and writes no file.
At its start it reads the key file once with the rules of the inference service's key file (see `docs/reference/inference.md`, "The inference service"), and it stops when the file cannot serve.
It does not sign in at its start, so a wrong password does not end the service.
The first call signs in: the service reads the password from the key file, keeps it in no field, and POSTs `com.atproto.server.createSession` with the handle and the password.
It keeps the `accessJwt`, the `refreshJwt`, the `did` and the `handle` of the answer, and `Account` gives that `did` and `handle`.
Each request carries the access token as `Authorization: Bearer`.
When the server refuses the access token as expired, the service POSTs `com.atproto.server.refreshSession` once with the refresh token, and sends the request again with the new tokens.
When the refresh fails, it signs in again.
Calls at once make one refresh: a call whose token expired renews only when the session still holds that token.
After a failed sign-in, for any cause, the service makes no sign-in for 60 seconds, and a call in that time is `unavailable` and sends no request.
A refused sign-in is `unavailable`, and its message quotes the `error` and the `message` of the server.
No log line, error or answer holds the password or a token.
The log names the handle and the DID of a sign-in, and records each refresh.

Two points are beliefs that nobody checked against a real server:

- The server answers an expired access token with status 400 and the member `error` equal to `ExpiredToken`.
  The function `expired` in `session.go` holds this belief.
- The server at `--pds` passes `app.bsky.notification.listNotifications` on to the AppView for the account, with no header of `atproto-proxy`.
  The constant `notificationsQuery` in `inbox.go` holds this belief.

| Endpoint | Body | Record |
| --- | --- | --- |
| `Like` | `uri`, `cid` | `app.bsky.feed.like` with `subject` (`uri`, `cid`) and `createdAt` |
| `Reply` | `root` and `parent`, each with `uri` and `cid`; `text` | `app.bsky.feed.post` with `text`, `reply` (`root` and `parent`) and `createdAt`; no facet, embed, label or language |

The service builds each record from Go structs with fixed fields.
A body allows no member other than those above, at any depth, and an unknown member is `invalid_argument`.
A call sends one `POST` of `ORIGIN/xrpc/com.atproto.repo.createRecord` with the members `repo` (the `did` of the session), `collection` and `record`.
`createdAt` is the time of the call in UTC, as `2006-01-02T15:04:05.000Z`.

Each `uri` must match `postURI` as a whole: `at://`, a `did:plc` identifier or a `did:web` host, the collection `app.bsky.feed.post`, and a key of 13 characters.
Each `cid` is one or more ASCII letters and digits.
A `text` is valid UTF-8 without U+FFFD, from 1 to 3,000 bytes.
The service counts no graphemes.
Anything else is `invalid_argument` with a message that names the member, and the service sends nothing.

The answer of status 200 is `{"uri": …, "cid": …}` of the new record, and nothing else of the server's answer.
The errors:

- `invalid_argument` for a body or a value that does not fit, and when the server answers with status 400, with the `error` and the `message` of the server quoted;
- `unavailable` when the bound of the act is reached, when the session has no sign-in, when the server answers with another status than 200 and 400, or when it does not answer;
- `internal` when an answer of status 200 is above 1 MiB, is not one JSON object, or lacks a `uri` or a `cid`.

Each act has its own bound.
The service keeps, in memory, the times of the calls that passed the bound in the last hour, and it drops a time when it is an hour old.
A call comes to the bound after its input checks pass, and before the sign-in.
At the bound, the call is `unavailable` and sends nothing, not even a sign-in.
Otherwise the call counts, under one mutex, and then goes on.
So each call that may send a `createRecord` counts, whatever its end: a call that the server refuses counts, a call whose sign-in fails counts, and the one retry after an expired token is one count.
A restart sets the counts to zero.

Each call that reaches `Like` or `Reply` writes one line `act` to the log with `realm` (the caller's realm), `trace_id` and `parent_span_id` (from the `traceparent` that the Linker sets, and absent when the call has no valid one), `act` (`like` or `reply`), `on` (the `uri` of the liked post, or of the `parent` of a reply, when it passed the check), and `record` (the new `uri`) or `error` (the code).
The line holds no text.
A call whose body the service refuses before the body reaches `Like` or `Reply`, such as a body with an unknown member, writes no line.
No log line, error or answer holds the password or a token.

Two points are beliefs that nobody checked against a real server:

- A `did:plc` identifier is 24 characters of base32 in lower case, and a record of `app.bsky.feed.post` has a key of the form `tid`, 13 such characters.
  The variable `postURI` in `act.go` holds this belief.
- The server takes `createdAt` in the form `2006-01-02T15:04:05.000Z`.
  The constant `createdAtLayout` in `act.go` holds this belief.

The key file holds the app password, which the account's owner makes in the account's settings.
The one unit has one key file.
Place it with `sh demo/place-key.sh ~/.config/sealab/secrets/bsky.account/key`, which reads it from a terminal.

The unit, as `sealab host unit` prints it:

```
bin/sealab host unit bsky.account --image localhost/sealab-svc-bsky:dev \
  --secret ~/.config/sealab/secrets/bsky.account --network -- --mode account --account bot.example
```

The unit carries `--key /run/sealab/secret/key --mode account --account bot.example`.
Build and start this unit the same way.
