# The Bluesky service

The Bluesky service serves Bluesky in one of two modes, as a service of the host or as a daemon of a realm that serves a name.
With `--socket`, it serves on that path, as a service of the host does.
Without it, it serves on `/run/sealab/serve/SERVICE.sock`, as a task of a daemon with `--serve SERVICE` does.
It serves Delvetown in the same two modes: see "The network Delvetown".
Everything else in this text is about Bluesky, the default of `--network`.
The program is `sealab-svc-bsky`, the entry point of the image `localhost/sealab-svc-bsky:dev`.
The mode `read` reads public data from one AppView, the image of a post from one image host, the changes of profiles from Jetstream, the signing key of an account from the directory of accounts, and the follow records of an account from its own server, with no account.
The mode `account` reads the notifications of one account and a feed as that account, makes likes, replies, posts and follows for it, takes follows back, and sets the policies of its labeler record, through one session, and holds that account's app password, which a caller never sees.
`--mode` takes `read` or `account`; any other value is an error that names the two.

A call of either mode states at most two facts in the trailer `Sealab-Facts`, for the Linker to put on its span of the call.
When a daemon serves the service, its realm must hold `sealab.telemetry.facts` for that (see `docs/reference/telemetry.md`, "The Linker's spans").
`upstream.status_code` is the status that the server gave.
A call states it when the server answers the request that decides the call.
A sign-in that succeeds states no status, so the first call of `Account` states no fact.
`error.type` names the cause of an `unavailable`, or of an `unknown` of `Like`, `Reply`, `Post`, `Follow` or `Unfollow`, and it has one of three words.
`bound` means that the bound of an act in an hour refuses the call, or that the bound of calls of `Changes` or of `FollowRecords`, or of lookups of `Caller`, at once does.
`sign-in` means that the session has no sign-in: the key file cannot serve, the server refuses the sign-in or answers it without a member, or the session waits after a sign-in that failed.
`upstream` means that the server does not answer, or answers with a status that the call cannot use, or that the service waits because Bluesky asked it to.
A call that the service refuses before it makes a request, for an input that does not fit, states no fact.
No fact holds a password, a token, a did, a handle, a uri or a text, and none names a person or a post.

## The mode read

The mode read reads public data of Bluesky from one AppView, the image of a post from one image host, the changes of profiles from Jetstream, the signing key of an account from the directory of accounts, and the follow records of an account from its own server, with no account.
It holds no secret and no state.
The command is `sealab-svc-bsky --name SERVICE [--socket PATH] --mode read [--network bluesky|delve] [--insecure-upstream URL] [--insecure-image-upstream URL] [--insecure-stream-upstream URL] [--insecure-directory-upstream URL]`.
`--mode` is a flag and not a first word, because the unit's flags come first in its command.
`--insecure-upstream` is the AppView's origin, a scheme (`http` or `https`) and a host without a path, and it defaults to `https://public.api.bsky.app`.
With another origin, the service logs a warning that names the origin at its start.
`--insecure-image-upstream` is the image host's origin, with the same rules as `--insecure-upstream`, and it defaults to `https://cdn.bsky.app`.
With another image origin, the service logs a warning that names the `image_origin` at its start.
`--insecure-stream-upstream` is Jetstream's origin, a scheme (`ws` or `wss`) and a host without a path, and it defaults to `wss://jetstream.us-east.bsky.network`.
With another stream origin, the service logs a warning that names the `stream_origin` at its start.
`--insecure-directory-upstream` is the origin of the directory of accounts, with the same rules as `--insecure-upstream`, and it defaults to `https://plc.directory`.
With another directory origin, the service logs a warning that names the `directory_origin` at its start.
Whoever answers at that origin names the key of each account, so another origin is for a stand-in.
The start line also names the `image_origin`, the `stream_origin` and the `directory_origin`.
The mode `account` refuses `--insecure-image-upstream`, `--insecure-stream-upstream` and `--insecure-directory-upstream`.
The mode `read` refuses `--account`, `--key`, `--pds`, `--max-likes-per-hour`, `--max-replies-per-hour`, `--max-posts-per-hour`, `--max-follows-per-hour`, `--max-unfollows-per-hour`, `--max-labeler-per-hour` and `--max-starter-pack-records-per-hour`, with an error that names the flag.
Its description states the protocol `sealab.olix0r.net/bluesky/read/v1`, the constant `bsky.ReadProtocol` in `internal/bsky`.

`Thread`, `Profile`, `Follows`, `AuthorFeed`, `Feed`, `Posts`, `Search` and `Profiles` each make one `GET` of `ORIGIN/xrpc/QUERY` at the AppView, one query of the lexicon that atproto's lexicons define.
The body's members are the query's parameters, and the answer is the query's output, with the same members and values: the service removes the white space between tokens.
`Image` makes one `GET` at the image host, and `SigningKey` one at the directory of accounts.
`Caller` makes one at the directory for a token that passes each check but the signature ("The endpoint `Caller`").
`FollowRecords` makes one for the DID document and one at the account's own server ("The endpoint `FollowRecords`").
The service uses no proxy from the environment and follows no redirect, and a call to the AppView or to the image host ends after 30 seconds, and one to the directory after 10.
The service bounds no rate of its own, and it bounds the calls at once of `Changes`, of `FollowRecords` and of the lookups of `Caller` only (below).
The service puts no bound of its own on the calls of the other endpoints at once.
The Linker bounds the open calls of one task's socket to 256, for all its services together (`realm-contract.md`, "The socket"), and the wait that Bluesky asks for (below) stops each call while it lasts.
A program that reads the feeds of many accounts sets its own pace.

| Endpoint | Query | Body |
| --- | --- | --- |
| `Thread` | `app.bsky.feed.getPostThread` | `uri`; `parentHeight`, from 0 to 32, 8 when absent; `depth`, the levels of replies, from 0 to 32, 0 when absent |
| `Profile` | `app.bsky.actor.getProfile` | `actor` |
| `Follows` | `app.bsky.graph.getFollows` | `actor`; `limit`, from 1 to 100; `cursor` |
| `Followers` | `app.bsky.graph.getFollowers` | `actor`; `limit`, from 1 to 100; `cursor` |
| `AuthorFeed` | `app.bsky.feed.getAuthorFeed` | `actor`; `limit`, from 1 to 100; `cursor`; `filter`, one of `posts_with_replies`, `posts_no_replies`, `posts_with_media`, `posts_and_author_threads` and `posts_with_video` |
| `Feed` | `app.bsky.feed.getFeed` | `feed`, the uri of a feed generator; `limit`, from 1 to 100; `cursor` |
| `Posts` | `app.bsky.feed.getPosts` | `uris`, a list of 1 to 25 uris of posts, each of the form `at://DID/app.bsky.feed.post/TID`; the service sends the parameter `uris` once for each, in the order of the list |
| `Search` | `app.bsky.actor.searchActors` | `q`, from 1 to 300 bytes; `limit`, from 1 to 100; `cursor` |
| `Profiles` | `app.bsky.actor.getProfiles` | `actors`, a list of 1 to 25 handles or DIDs; the service sends the parameter `actors` once for each, in the order of the list |
| `Image` | none: `GET` of `IMAGE_ORIGIN/img/feed_thumbnail/plain/DID/CID@jpeg` | `did`, `cid`; the answer is `{"mime": …, "data": …}`, with the image in base64 |

`Profiles` and `Posts` give the query's output.
An account or a post that the AppView does not give is absent from the answer, and the call does not fail for it.
A thread with a `depth` above 0 can lack replies: the AppView decides how many it gives.
`Feed` has no account, so a feed that needs one fails.
The service reads at most 1 MiB of an answer of `Thread`, `Profile`, `Follows`, `AuthorFeed`, `Feed`, `Posts`, `Search` and `Profiles`.
A large thread can be above that at a great `depth`, and a smaller `depth` gives an answer.
The errors are these:

- `invalid_argument`: the body does not fit the endpoint's input, or `parentHeight`, `depth`, `limit`, `filter`, the length of `q`, the count of `actors` or the count of `uris` is out of its range, or a uri in `uris` has another form.
  The service makes no call to the AppView.
- `not_found`: the AppView answers with status 400, as it does for a post or an account that it does not have.
  Its status alone decides, because its `error` member does not tell a missing object from a malformed parameter.
  The message quotes the `error` and the `message` of its body.
- `unavailable`: a status other than 200 and 400, a refused connection, no answer within 30 seconds, a body that the service cannot read in full, or a wait that Bluesky asked for (below).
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
- `unavailable`: a status other than 200 and 404, a redirect, a refused connection, no answer within 30 seconds, a body that the service cannot read in full, or a wait that Bluesky asked for (below).
- `internal`: status 200 with a `Content-Type` that is not `image/` and a subtype, or an answer above 1 MiB.

### The wait that Bluesky asks for

The service is one client of Bluesky for every realm.
When the AppView answers 429, or 503 with a `Retry-After` header, the service makes no call to the AppView until the time that it asks for has passed.
The wait holds for every endpoint that calls the AppView and for every realm.
Each call in that time is `unavailable` at once, with no request, and states `error.type` as `upstream`.
Its message says that Bluesky asked the service to wait, and for about how many seconds more.
The call that got the answer is `unavailable` with the same message, and states the status as well.
`Retry-After` is a number of seconds or an HTTP date.
With none, or with one that is neither, the wait is 60 seconds.
The wait is at most 15 minutes, and a 503 with no `Retry-After` is no wait.
A `Retry-After` of 0 seconds, or a date that has passed, is no wait: the call is `unavailable` with the status in its message.
An answer that asks for a wait that ends earlier than the one that runs does not shorten it.
The log has one line when a wait begins, with its length in `seconds`, and none for a refusal.
The image host and the directory of accounts each have a wait of their own, with the same rule: the wait of one server holds no call to another.
Each server of an account has a wait of its own too, by its host.
`Changes` makes no call to the AppView and keeps no wait.
The service keeps the wait in memory, and a restart ends it.

Two points are beliefs that nobody checked against the service's own calls to a real server:

- The AppView answers a request that it refuses for its rate with 429, and may add `Retry-After`.
  The function `retryAfter` in `wait.go` holds the rule.
- The queries `app.bsky.actor.searchActors` and `app.bsky.actor.getProfiles` answer with status 400 for a parameter that is malformed, and `getProfiles` leaves out an account that it does not find, as `Profile` has status 400 for one.

Seen on the real AppView on 2026-12-16, with no account: it answers `searchActors` and `getProfiles` with no credential, and `getProfiles` takes the parameter `actors` repeated in the query.

Three points of the mode `read` are beliefs that nobody checked against the service's own calls to a real server:

- The image host serves the thumbnail of an image at `/img/feed_thumbnail/plain/DID/CID@jpeg`, and an unknown CID gives status 404.
  A call by hand gave status 200 with `image/jpeg` for a real image, but the service has made no call to the real image host.
  The constant `DefaultImageOrigin` in `read.go` and the function `image` hold this belief.
- A `did` has the form of `didForm` in `act.go`: a `did:plc` identifier is 24 characters of base32 in lower case.
  A `did:web` with a port does not match.
- A `cid` of an image is CIDv1 in base32 with the prefix `b`, at most 256 characters long.
  A CID of another form, such as CIDv0 or base58, does not match.

## The endpoint `SigningKey`

`SigningKey` gives the public key that signs for an account, from the account's DID document.
The body is `{"did": DID}`, and the answer is `{"key": "z…"}`.
`did` must be `did:plc:` and 24 characters of base32 in lower case: the endpoint takes no `did:web`.
Each call makes one `GET` of `DIRECTORY_ORIGIN/DID`, and the service keeps no key, so the answer is the key of that moment.
The service bounds no rate of this endpoint and no count of its calls at once, so a caller bounds its own.
The one thing that holds a call back is the wait that the directory asks for ("The wait that Bluesky asks for").

The key is the `publicKeyMultibase` of the first entry of `verificationMethod` whose `id` is `#atproto` or `DID#atproto`, when its `type` is `Multikey`.
A later entry of the same name does not count, and neither does the entry `#atproto_label`, which signs labels alone.
The service checks that the key is `z` and 1 to 128 digits in base58btc, and nothing else of it: a caller checks the curve and the point.

The service reads at most 64 KiB of the head and of the body of an answer.
The errors are these, and none holds text of the directory:

- `invalid_argument`: the body does not fit the input, or `did` has another form.
  The service makes no call to the directory.
- `not_found`: the directory answers with status 404, or the document has no such key.
  The message tells the two apart.
- `unavailable`: a status other than 200 and 404, a redirect, a refused connection, no answer in full within 10 seconds, or a wait that the directory asked for.
- `internal`: status 200 with more than 64 KiB, with anything that is not one JSON object, or with a document whose `id` is not the DID.

That the directory answers a `GET` of `/DID` with a document of this form is a belief that nobody checked against the service's own call to the real directory.
The function `signingKeyOf` in `signingkey.go` holds it.

## The endpoint `Caller`

`Caller` says which account signed a token: the inter-service JWT of atproto, which the server of an account signs with the key of that account.
A program that serves an XRPC method of its own calls it with the token of each request.
The body is `{"token": JWT, "aud": DID, "lxm": NSID}`, and the answer is `{"did": DID}`, the account that signed.
The answer holds nothing else of the token.
`token` is the JWT alone, without the word `Bearer`.
`aud` is the DID of the service of the program, a `did:plc` or a `did:web` of the form that `Image` takes, with no fragment.
`lxm` is the NSID of the method that the program serves.
The program takes `aud` from its configuration and `lxm` from its route, and never from the token.

The endpoint gives a realm nothing that it could not learn with `SigningKey` and a library that checks the two curves.
The key is public, and the check needs no secret.

The checks are those of an appeal (`docs/reference/label.md`, "The checks", points 2 and 6), made by the same functions, in the package `internal/servicetoken`:

| The check | Its name when it fails |
| --- | --- |
| The token is three parts in base64url, and its header and its claims are JSON objects. | `BadJwt` |
| `alg` is `ES256K` or `ES256`. | `BadJwt` |
| `typ` is not `at+jwt`, `refresh+jwt` or `dpop+jwt`. | `BadJwtType` |
| `iss` is a `did:plc` with no fragment: a `did:web` is refused. | `BadJwtIss` |
| `aud` is the `aud` of the body, alone or with a fragment. | `BadJwtAudience` |
| `lxm` is the `lxm` of the body. | `BadJwtLexiconMethod` |
| `exp` is a number that is not more than an hour ahead. | `BadJwt` |
| `exp` is not past. | `JwtExpired` |
| The signature is that of the key that `SigningKey` gives for `iss`, on the curve of `alg`. A high S is valid. | `BadJwtSignature` |

A PDS that Bluesky hosts sends the bare DID as `aud` for a call with the header `atproto-proxy: DID#atproto_labeler`.
The specification of atproto asks for a fragment, and the source of the PDS (`pipethrough.ts`, `tokenAud`) calls the bare form a first phase, so the form can change, and both forms pass.
Not checked: a PDS that Bluesky does not host, and a real token on P-256.

The errors are these, and none holds text of the token or of the directory:

- `invalid_argument` with a message `NAME: TEXT`: the token fails a check, and `NAME` is its name from the table.
  An account that the directory does not find, or whose document has no key on one of the two curves, is `BadJwtSignature`.
  The program answers its own caller with 401 and `NAME`.
- `invalid_argument` with a message that starts with no name of a check: the body is above 1 MiB or does not fit the input, or `aud` or `lxm` has another form.
  This is a fault of the program, and the service makes no call to the directory.
  A stranger's long token can make the body too long, so the program bounds the length of a token before it calls.
- `unavailable`: the directory gives a status other than 200 and 404, a redirect, or no answer in full within 10 seconds, or it asked for a wait, or 4 lookups are in progress.
  The token may be good, so the program answers that it cannot check it now.
- `internal`: the directory answers 200 with more than 64 KiB, or with no document of the account.

A token that passes each check but the signature makes one `GET` at the directory, and a token that fails an earlier check makes none.
A stranger can write such a token for any `did:plc`, with no valid signature.
The service makes at most 4 of these lookups at once, for all realms together.
A call beyond that is `unavailable` at once, with no request, and states `error.type` as `bound`.
A call of `SigningKey` takes none of the 4 places.
The service bounds no rate of `Caller` over time, so the program bounds these:

- The calls that it makes for strangers in a time.
  Each can cost a request, and a directory that gets too many asks for a wait.
  The wait holds `Caller`, `SigningKey` and `FollowRecords` of a `did:plc` for every realm, for at most 15 minutes ("The wait that Bluesky asks for"), and so the appeals of a labeler that uses this service.
- The calls that it has open at once.
  One program can take all 4 places, and then each other call that needs one is `unavailable`.

The service remembers no token and keeps no key.
Whoever holds a token can send it again until its `exp`, which is at most an hour ahead.
`Caller` does not check the `jti`, and it accepts a token that has none.
A program that minds refuses a token whose `jti` is absent or is not a text, keeps the `jti` of each other token that `Caller` accepts, until its `exp`, and refuses a second use.
It reads the two from the claims of the token, after `Caller` accepts it.
It keeps the `jti` and not the text of the token: a high S is valid, and the check ignores a line break in the third part, so one token has many texts.

## The endpoint `FollowRecords`

`FollowRecords` gives the follow records of one account from the server that holds its repository, and no other record of it.
A caller that keeps the answers gets only what is new at each later call, so it can follow a group of accounts with one call for each.
`Follows` gives the same accounts with their profiles, in pages of 100, from the AppView.
`Follows` leaves out a follow when one of the two accounts blocks the other, and the record of it stays: a caller that wants the same leaves it out, with the blocks of both.

The body is `{"did": DID, "since": REV, "blocks": BOOL}`, and `since` and `blocks` may be absent.
With `blocks` true, the answer also gives the block records of the account, in the same way as its follows.
`did` has the form that `Image` takes, and `since` is the `rev` of an earlier answer.
Each call makes one `GET` of the DID document, at the directory of accounts for a `did:plc` and at `https://HOST/.well-known/did.json` for a `did:web`.
It then makes one `GET` of `com.atproto.sync.getRepo` at the server that the document names in the entry `#atproto_pds`, with `did` and `since`.
The service reads the file of the repository as it comes, keeps the nodes of its tree and its follow records, and drops each other record.

A repository is a tree.
Its records are the leaves, in the order of their keys, and each node has its CID as its name.
A node never changes: a change of a record makes new nodes from the leaf to the root.
With `since`, the server sends the new nodes and the new records alone.

The answer is `application/x-ndjson`, and each line is one JSON object.
The service sends no line before it has read and checked the whole repository.

| Line | Meaning |
| --- | --- |
| `{"node": CID, "entries": […]}` | One node that can hold a follow, or with `blocks` a block. An entry `{"key", "record", "did"}` is a follow: its record key, the CID of the record, and the account that it follows. An entry `{"key", "record", "did", "block": true}` is a block, and `did` is the account that it blocks. An entry `{"node"}` is a node below. The entries have the order of the tree. |
| `{"end": {"commit", "rev", "root"}}` | The last line. `rev` is for the `since` of a later call, and `root` is the CID of the top node. An answer without this line is cut. |

With no `since`, the answer holds each node that it names, and the `did` of each follow.
With `since`, it lacks the nodes and the dids that are not new.
A caller keeps the nodes, the `did` of each `record` and the `commit`, and does this with each answer.
The nodes of an answer with `blocks` are not the ones of an answer without it, so a caller asks the same way each time, or else calls again with no `since`.
The steps:

1. When `end` has no `root`, the server sent nothing new.
   The list of the caller then stands only when `end` has a `commit` and it is the one that the caller has.
   Else the caller calls again with no `since`: a server that sends no byte at all gives an `end` with no `commit`.
2. It adds the nodes to the ones that it keeps, and walks the tree from `root`.
   The follows that it reaches are the follows of now, and each other one is gone.
3. It takes a `did` that the answer lacks from what it kept, by the `record`, and never by the key.
   A key can get a record that another key had, and the server does not send that record again.
4. When it has not kept a node or a `record` that it needs, it calls again with no `since`.
5. It drops the nodes and the records that the walk did not reach.

A `did` that has no valid form is the empty text.
A server may ignore `since` and send more than what is new, and the steps hold for that too.
A `record` with no `did` in the answer can also be one that the service cannot read as a follow record.
The call with no `since` is then `internal`, and the caller has `Follows`.

The service checks that each node and each follow record that it gives is the one that its CID names, and that the commit names the account.
It does not check the signature of the commit, so it believes the server that the DID document names.

A stranger writes the DID document, so the service does not connect to each address that one names.
The address must be `https`, with a name that has a dot in it, no port other than 443 and no path.
The service connects only to a public address: the check is on the address that the name resolves to, at each connection.
A private, a loopback and a link-local address are not public, and neither is one that stands for an IPv4 address behind a gateway.
An address of IPv6 is public only in `2000::/3`.
It follows no redirect, uses no proxy, and checks the certificate of the server.
The functions `hostOf` and `publicAddress` in `followrecords.go` hold these rules, and no flag changes them.

The bounds are these:

- A repository has at most 512 MiB, and a block of it 4 MiB.
  A commit, a node or a follow record above 256 KiB counts as one that the server did not send.
- A call keeps at most about 64 MiB at once, its answer included.
  Of a node with no node below it and no follow, it keeps the hash alone.
  Most nodes of a repository are of that kind, and their place in the tree does not matter for the answer.
  The service reads a block where it is and builds no value of it, because a value can take a hundred times its bytes.
- A line has at most 2 MiB.
- The service keeps the waits of at most 1024 servers.
- A request to the server of an account ends after 5 minutes, and one to the host of a `did:web` for its document after 10 seconds.
- At most 8 calls run at once, and 4 for one realm path.
  A call above a bound is `unavailable`, with a message that names the bound, and states `error.type` as `bound`.

The errors all come before the first line, and none holds text of a server:

- `invalid_argument`: the body does not fit the input, or `did` or `since` has another form.
  The service makes no call.
- `not_found`: the directory has no such account, the document names no server that the service may call, or the server of the account answers with status 400 or 404.
  It does so for an account that is gone, taken down or not active.
- `unavailable`: another status than these and 200, a redirect, a host that does not answer in full in its time or has no public address, a wait that a host asked for, or a bound of calls at once.
- `internal`: a document that is not one of the account, or a repository that is above a bound, is not in its form, or, with no `since`, lacks a node or a follow record.

The fact `upstream.status_code` is the status of the request that decided the call: the one for the document when the call went no further.

## The endpoint `Changes`

`Changes` gives each change of a public profile, as it comes.
Jetstream is Bluesky's stream of changes (`github.com/bluesky-social/jetstream`).
Each call is one WebSocket to `STREAM_ORIGIN/xrpc/network.bsky.jetstream.subscribeEvents` with the query `kinds=commit&collections=app.bsky.actor.profile`, and `cursor` when the caller gave one.
The service keeps no log, no cursor and no state of a caller, so how far back a caller can go is Jetstream's to say.
It sends no message to Jetstream, which closes a connection on which the client sends one.
The call ends when the caller goes: the service then closes its connection to Jetstream.

The body is `{"cursor": "…"}`, and `cursor` may be absent.
It is the `cursor` of a line of an earlier answer: digits of a number from 1 to 999999999999999, as text.
With none, the stream starts at the present.
Any other value is `invalid_argument`, and the service makes no connection.
A number of 1000000000000000 or more is a time to Jetstream, and the endpoint takes none.

The answer is `application/x-ndjson`, as `Follow` of `sealab.telemetry.read` is: each line is one JSON object, and the service sends each line at once.
A line has at most 2 MiB.
The lines are these:

| Line | Meaning |
| --- | --- |
| `{"change": {"did", "operation", "time", "record"}, "cursor"}` | One change. `operation` is `create`, `update` or `delete`. `time` is Jetstream's. `record` is the profile's record as Jetstream sent it, and it is absent for a delete. `cursor` is the `seq` of the change plus one, so a call with it does not give this change again. |
| `{"gone": true, "cursor"}` | The caller's cursor is older than what Jetstream holds. The stream goes on from the oldest change that Jetstream has, and this line comes before every change of that answer. `cursor` is absent. |
| `{}` | Nothing else came in the last minute. It keeps the Linker from cutting the call. |
| `{"error": {"code", "message"}}` | It ends the answer. |

An `error` line comes when the connection to Jetstream breaks, when Jetstream sends an error such as `ConsumerTooSlow`, when a message of Jetstream is above 2 MiB, when Jetstream does not answer a ping, when the service stops (`unavailable`), and when the cursor is above the newest change (`invalid_argument`).
The service does not connect again by itself: the caller calls again with the cursor of its last line.
The service does not start at the present for a cursor above the newest change, because the caller would lose changes and not know it.

A failure before the first line is an error of the call, with a status.
`unavailable` is a Jetstream that does not answer, that answers with a status other than 101, or a bound that is reached.
The one status that the service handles is 400 with the `error` `CursorTooOld`: a `cursor` below what Jetstream holds gets no WebSocket from it.
The service then connects with the cursor 1000000000000000, which is a time that is too old, so Jetstream starts at its oldest change, and the answer begins with `gone`.

The service holds at most a few messages of Jetstream in memory: it reads one, writes its line, flushes it, and reads the next.
A caller that reads slowly so slows the read of Jetstream.
When nothing came for 30 seconds, the service sends a ping, and it ends the answer with an `error` line when no pong comes in 10 seconds.
At most 16 calls of `Changes` run at once, and 4 for one realm path.
A call above a bound is `unavailable`, with a message that names the bound, and states `error.type` as `bound`.
The facts of a call are `upstream.status_code`, the status of the handshake, and `error.type`, which is `upstream` for a failure on the way to Jetstream and for an `error` line other than `invalid_argument`.
No line of the log and no fact names an account.

These points were seen on the real Jetstream, with no account, on 2026-12-16:

- With `kinds=commit` and `collections=app.bsky.actor.profile`, it gives commits of profiles alone, about one in a second, as text messages of the form `{"$type":"message","payload":{…}}` with `seq`, `did`, `time`, `operation`, `collection`, `rkey`, and for a create or an update `record` and `cid`.
- `cursor` is a `seq`, and it is inclusive: the event of that number comes again.
- A `seq` below what the server holds gets status 400 with `{"error":"CursorTooOld"}` and no WebSocket.
- A cursor of 1000000000000000 or more is a time in microseconds.
  One that is too old starts at the oldest event that the server holds, after a message whose payload has no `seq` and has `name` `OutdatedCursor`.
- A `seq` above the newest starts at the present, after such a message with `name` `FutureCursor`.
- The server sent no ping in 10 seconds.

These points are beliefs, from Bluesky's documents:

- The server holds 36 hours of changes, and can send an event more than once.
  The service does not drop a repeat: a caller that needs each change once drops it by the `cursor`.
- The server drops a reader that is too slow with a message `{"$type":"error","error":"ConsumerTooSlow"}`, and closes a connection on which the client sends a message.
- A message of `$type` `error` is an error of Jetstream, and a notice with another `name` than the two above is no error of the stream: the service ignores it.
  The functions `lineOf` and `dial` in `changes.go` hold these beliefs.

The unit, as `sealab host unit` prints it:

```
bin/sealab host unit bsky.read --image localhost/sealab-svc-bsky:dev --network -- --mode read
```

Build the image as `docs/reference/install.md`, "Install", shows, and install and start the unit as `docs/reference/services.md`, "A service of the host, from start to end", shows.

As a daemon of a realm that holds the image as `svc` and a network as `inet`:

```
sealab daemon new bsky --realm REALM --serve bsky.read --network inet svc -- --name bsky.read --mode read
```

A task has a network only when its start names one, so the daemon gives `--network`.
The program uses the certificate authorities of its image, which are those of the host that built it.

## The mode account

The mode `account` is the service `bsky.account`.
It is the one place where the system writes in public under a person's account.
It serves one account through one session, with the endpoints `Account`, `Notifications`, `WaitNotifications`, `Feed`, `Like`, `Reply`, `Post`, `Follow`, `Unfollow`, `Labeler` and `StarterPack`.
The command is `sealab-svc-bsky --name SERVICE [--socket PATH] --mode account --account HANDLE --key FILE [--network bluesky|delve] [--pds URL] [--insecure-upstream URL] [--max-likes-per-hour N] [--max-replies-per-hour N] [--max-posts-per-hour N] [--max-follows-per-hour N] [--max-unfollows-per-hour N] [--max-labeler-per-hour N] [--max-starter-pack-records-per-hour N]`.
`--account` and `--key` are required.
`--pds` is the account's server, an `https` origin without a path, and it defaults to `https://bsky.social`.
With `--network delve` it has no default, and the service does not start without it.
`--insecure-upstream` defaults to the empty string, and then the service calls the `--pds` origin.
With another origin, the service logs a warning that names the origin at its start.
It takes `http` or `https`, and the sign-in sends the app password to it.
`--max-likes-per-hour` and `--max-replies-per-hour` default to 20, and `--max-labeler-per-hour` defaults to 4.
`--max-posts-per-hour` defaults to 0, so a service starts no thread unless its operator says so.
`--max-follows-per-hour`, `--max-unfollows-per-hour` and `--max-starter-pack-records-per-hour` default to 0 as well.
Both networks take the first two, and only the network `bluesky` takes `--max-starter-pack-records-per-hour`.
A bound is 0 or more, and a bound of 0 refuses each call of its act.
The start line names the account and the bounds.
Its description states the protocol `sealab.olix0r.net/bluesky/account/v1`, the constant `bsky.AccountProtocol` in `internal/bsky`.

| Endpoint | Query | Body |
| --- | --- | --- |
| `Account` | none | `{}`; the answer is `{"did": …, "handle": …}` |
| `Notifications` | `app.bsky.notification.listNotifications` | `limit`, from 1 to 100; `cursor` |
| `WaitNotifications` | `app.bsky.notification.listNotifications`, for all callers at once | `timeout_seconds`, from 1 to 60; `cursor` |
| `Feed` | `app.bsky.feed.getFeed` | `feed`; `limit`, from 1 to 100; `cursor` |

`Notifications` and `Feed` each make one `GET` of `ORIGIN/xrpc/` and the query, and give the query's output, unchanged.
`Feed` is the endpoint of the mode `read` with the account's session: a feed can make other entries for each account, and some feeds answer an account alone.
The operator of the feed learns which account asks.
Each reads at most 1 MiB of an answer, as the mode `read` does.
The errors of `Notifications` and `Feed` are those of `Thread`, `Profile`, `Follows`, `AuthorFeed`, `Feed` and `Posts` in the mode `read`, and one more: `unavailable` also covers a session that has no sign-in.
`Account` gives `invalid_argument` for a body that is not the empty object, and `unavailable` when the session has no sign-in.
A `limit` out of its range is `invalid_argument`, and the service makes no call.

`WaitNotifications` is a call that waits (`docs/realm-contract.md`, "A call that waits").
It answers `{"changed": …, "cursor": …}`, and no notification: a caller reads them with `Notifications`.
`changed` is true as soon as the newest 50 notifications are others than at the `cursor` of the call, and false when the time passed or the service stops.
Neither is an error, and the caller calls again with the cursor of the answer.
A call with no `cursor` answers as soon as the service knows the list.
To miss nothing, a caller calls first with no `cursor`, then reads `Notifications`, and then waits with the cursor that it got.

- The cursor is a digest of the `uri`s of those notifications, in no order.
  So the service keeps nothing for a caller, and a cursor serves across a restart of the service.
  It is not a cursor of `Notifications`.
- A notification that goes away changes the digest too, and a read mark does not.
- While at least one call waits, the service asks the server every 5 seconds, once for all of them.
  While none waits, it does not ask.
  After a request that failed, the next one comes 30 seconds later.
- A request that fails answers each call that waits with its error, one of those of `Notifications`.
  A call whose time passes before the next request gets the same error, because the service cannot say that nothing changed.
  The service forgets the error, and the list, once nobody waits.
- At most 32 calls wait at once, and one more is `unavailable`.

The type `watch` in `watch.go` does this.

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

`https://bsky.social` answers `app.bsky.feed.getFeed` for a session of an app password, with no header of `atproto-proxy`, also for a feed that refuses a caller with no account.

Two points are beliefs that nobody checked against a real server:

- The server answers an expired access token with status 400 and the member `error` equal to `ExpiredToken`.
  The function `expired` in `session.go` holds this belief.
- The server at `--pds` passes `app.bsky.notification.listNotifications` on to the AppView for the account, with no header of `atproto-proxy`.
  The constant `notificationsQuery` in `inbox.go` holds this belief.

| Endpoint | Body | Record |
| --- | --- | --- |
| `Like` | `uri`, `cid`; `key` (optional) | `app.bsky.feed.like` with `subject` (`uri`, `cid`) and `createdAt` |
| `Reply` | `root` and `parent`, each with `uri` and `cid`; `text`; `key` (optional) | `app.bsky.feed.post` with `text`, `reply` (`root` and `parent`) and `createdAt`; no facet, embed, label or language |
| `Post` | `text`; `links`, `pack` and `key` (optional) | `app.bsky.feed.post` with `text` and `createdAt`, `facets` for `links` and `embed` for `pack`; no reply, label or language |
| `Follow` | `did`; `key` (optional) | `app.bsky.graph.follow` with `subject` (the `did`) and `createdAt` |

The service builds each record from Go structs with fixed fields.
It does not check whether the `did` of a `Follow` is the account's own, so the caller leaves that one out.
A body allows no member other than those above, at any depth, and an unknown member is `invalid_argument`.
A call of `Like`, `Reply`, `Post` or `Follow` sends one `POST` of `ORIGIN/xrpc/com.atproto.repo.createRecord` with the members `repo` (the `did` of the session), `collection` and `record`.
`createdAt` is the time of the call in UTC, as `2006-01-02T15:04:05.000Z`.

Each `uri` must match the form of `postForm` in `network.go` as a whole: `at://`, a `did:plc` identifier or a `did:web` host, the collection `app.bsky.feed.post`, and a key of 13 characters.
Each `cid` is one or more ASCII letters and digits.
A `text` is valid UTF-8 without U+FFFD, from 1 to 3,000 bytes.
The service counts no graphemes.
Anything else is `invalid_argument` with a message that names the member, and the service sends nothing.

`links` of `Post` is a list of the parts of `text` that are links.
Each is an `https` URL in printable ASCII, with a host and no user name, and it stands in `text` exactly once.
No two overlap.
The service finds each one and writes its facet `app.bsky.richtext.facet#link`, with the offsets in bytes of UTF-8, so the caller counts nothing.
The URL of a facet is always the text that it marks, so a reader sees where a link goes.
A URL in `text` that `links` does not name is plain text.

`pack` of `Post` is the key of a starter pack of the account, as `StarterPack` takes it.
The post then has the embed `app.bsky.embed.record` with the `uri` and the `cid` of the pack, which the app shows as a card.
After the bound, and before `createRecord`, the service reads the pack with `getRecord` for its `cid`.
When the account has no such pack, the call is `not_found`, and when the read fails, the call has the error of the read, which is `unavailable` when the server does not answer.
No post was sent in either case, the error is never `unknown`, and the call counts.
The read comes first on each try, so a try with the same `key` finds its post only while the pack exists.

A service for Delvetown refuses `links` and `pack` with `invalid_argument`.

The answer of status 200 is `{"uri": …, "cid": …}` of the new record, and nothing else of the server's answer.

A caller that sends a call again after a lost answer may make two records.
The member `key` makes a retry safe.
The caller picks a key of the form `tid`, which is 13 characters of base32 in lower case (`tidForm` in `act.go`, the form of the key of a post in `postForm`), stores it, and sends the same key on each try of one act.
With `key`, the `createRecord` carries `rkey` equal to the key.
Without `key`, the server picks the key, and the service never reads the record of the act.
A `key` that does not match the form, also an empty one, is `invalid_argument`, and the service sends nothing and counts nothing.

When a call with `key` gets status 400 from `createRecord`, the service sends one `GET` of `ORIGIN/xrpc/com.atproto.repo.getRecord` with `repo` (the `did` of the session), the act's collection and `rkey` equal to the key.
The service compares the record with the act, and it does not compare `createdAt`:

- For `Like`, the same act is the same `subject.uri` and `subject.cid`.
- For `Reply`, the same act is the same `text`, `reply.root` and `reply.parent`.
- For `Post`, the same act is the same `text`, the same links, the same pack and no `reply`. The `cid` of the pack does not count, because it changes with the pack.
- For `Follow`, the same act is the same `subject`.
- When the record exists and is the same act, the call succeeds with the `uri` and the `cid` of that record, and the line `act` has `existing=true`.
  A record that the server made before it lost its answer is the case of this rule, and a second call makes no second record.
- When the record exists and is another act, the call is `already_exists`, and the message says that the key names another record.
- When `getRecord` answers status 400, the call gives the refusal of `createRecord`, as a call without `key` does.
- When `getRecord` does not answer, or answers with another status than 200 and 400, the call is `unavailable`, and the caller may send the same key again: the read changes nothing.
- When the answer of `getRecord` has no `uri`, no `cid` or no `value`, the call is `internal`.

The fact `upstream.status_code` of such a call is 400, the status of `createRecord`.

The errors:

- `invalid_argument` for a body or a value that does not fit, and when the server answers with status 400 and the key, if any, names no record, with the `error` and the `message` of the server quoted;
- `not_found` when the `pack` of a `Post` names no starter pack of the account;
- `already_exists` when the `key` names another record;
- `unavailable` when nothing was sent: the bound of the act is reached, the session has no sign-in, or the server refuses the connection; and when the read of the key by `getRecord` gets no answer or another status than 200 and 400;
- `unknown` when the record may exist: the server does not answer within 30 seconds after the connection is made, or does not answer in full, or answers with another status than 200 and 400;
- `internal` when an answer of status 200 is above 1 MiB, is not one JSON object, or lacks a `uri` or a `cid`, and when the answer of `getRecord` lacks a `uri`, a `cid` or a `value`.

`unknown` is Connect's code for an error whose effect is not known (`docs/realm-contract.md`, "Errors"), and its HTTP status is 500.
`send` in `session.go` tells the two causes apart: a request is sent when the session has a connection to the server, so that a refused connection is `unavailable` and a time-out after the connection is `unknown`.
A call whose sign-in or refresh fails is `unavailable`, because the record was not sent.
Only `Like`, `Reply`, `Post`, `Follow`, `Unfollow` and `StarterPack` give `unknown`.
`Account`, `Notifications`, `WaitNotifications`, `Feed` and `Labeler` of this mode, the reads of `StarterPack`, and every endpoint of the mode `read`, keep `unavailable` for the same causes.
A caller that holds `unknown` or `unavailable` for a call with `key` sends the same call again with the same `key`. A call without `key` that gets `unavailable` made no record, and the caller may send it again.
A call without `key` that gets `unknown` may have made a record, and the service cannot say.

Each act has its own bound: `--max-likes-per-hour` for `Like`, `--max-replies-per-hour` for `Reply`, `--max-posts-per-hour` for `Post`, `--max-follows-per-hour` for `Follow`, `--max-unfollows-per-hour` for `Unfollow` and `--max-labeler-per-hour` for `Labeler`.
`StarterPack` counts the records that it writes, and it comes to the bound after the sign-in and the reads, as below. The rest of this part is about the other acts.
The service keeps, in memory, the times of the calls that passed the bound in the last hour, and it drops a time when it is an hour old.
A call comes to the bound after its input checks pass, and before the sign-in.
At the bound, the call is `unavailable` and sends nothing, not even a sign-in.
Otherwise the call counts, under one mutex, and then goes on.
So each call that may send a `createRecord` or a `putRecord` counts, whatever its end: a call that the server refuses counts, a call whose sign-in fails counts, and the one retry after an expired token is one count.
A restart sets the counts to zero.

Each call that reaches `Like`, `Reply`, `Post`, `Follow`, `Unfollow`, `Labeler` or `StarterPack` writes one line `act` to the log with `realm` (the value of `Sealab-Realm`), `trace_id` and `parent_span_id` (from the `traceparent` that the Linker sets, and absent when the call has no valid one), `act` (`like`, `reply`, `post`, `follow`, `unfollow`, `labeler` or `starter-pack`), `on` (the `uri` of the liked post or of the `parent` of a reply, or the `did` of a follow or an unfollow, when it passed the check), and `record` (the new `uri`) or `error` (the code).
A call of `Like`, `Reply`, `Post` or `Follow` that succeeds with a record that the key named has `existing=true`.
A call of `Post` has no `on`.
A call of `Unfollow` that succeeds has no `record`, and it has `removed`, the count of the records that it deleted.
A call of `Labeler` has no `on`, and it has `values`, the count of `labelValues`.
A call of `StarterPack` has no `on`, and it has `dry` and the counts `members`, `added` and `removed`.
The line holds no text.
A call whose body the service refuses before the body reaches `Like`, `Reply`, `Post`, `Follow`, `Unfollow`, `Labeler` or `StarterPack`, such as a body with an unknown member, writes no line.
No log line, error or answer holds the password or a token.

Four points are beliefs that nobody checked against a real server:

- A `did:plc` identifier is 24 characters of base32 in lower case, and a record of `app.bsky.feed.post` has a key of the form `tid`, 13 such characters.
  The function `postForm` in `network.go` holds this belief.
- The server takes `createdAt` in the form `2006-01-02T15:04:05.000Z`.
  The constant `createdAtLayout` in `act.go` holds this belief.
- The server answers `createRecord` with status 400 for an `rkey` that exists.
  The function `create` in `act.go` holds this belief.
  When the server answers another status, the call is `unknown`, and the retry is not safe.
- The server takes an `rkey` of the form `tid` for `app.bsky.feed.like` and `app.bsky.feed.post`.
  The constant `tidForm` in `act.go` holds this belief.

A labeler needs the record `app.bsky.labeler.service` with the key `self` in its account's repository.
Its `policies` declare the label values and the text that Bluesky shows for each.
The label service (`docs/reference/label.md`) signs the labels, and it writes no such record.
A second instance of the mode `account`, for the labeler's own account, serves `Labeler`.

The body is `{"policies": {"labelValues": [...], "labelValueDefinitions": [...]}}`.
Each definition has `identifier`, `severity` (`inform`, `alert` or `none`), `blurs` (`content`, `media` or `none`), `defaultSetting` (`ignore`, `warn` or `hide`), `adultOnly` (a bool) and `locales`, a list of `{lang, name, description}`.
The body has fixed Go structs, and an unknown member at any depth is `invalid_argument`.
The checks are each `invalid_argument` with a message that names the value, and the service sends nothing:

- each label value and each `identifier` matches the form of a label value, `^[a-z]([a-z-]{0,62}[a-z])?$`, which the label service also takes: the variable `LabelValueForm` in `internal/bsky`;
- `labelValues` has no value twice;
- each `identifier` is one of `labelValues` and appears once;
- `severity`, `blurs` and `defaultSetting` have one of the values above;
- `locales` has at least one entry, and each `lang` is not empty;
- each `name` has at most 64 bytes, and each `description` has at most 10,000 bytes.

The call reads the current record with one `GET` of `ORIGIN/xrpc/com.atproto.repo.getRecord` with `repo` (the `did` of the session), `collection` and `rkey` `self`.
It keeps each member of the old record other than `policies` and `$type` as raw JSON, byte for byte: it does not compact or escape a kept member.
It sets `policies` to the body's and `$type` to `app.bsky.labeler.service`, and it sends one `POST` of `ORIGIN/xrpc/com.atproto.repo.putRecord` with the members `repo`, `collection`, `rkey` (`self`), `record` and `swapRecord`, which is the `cid` of the old record.
When the server says that the record does not exist, the call writes a new record with `$type`, `createdAt` as in `Like`, and `policies`, and no `swapRecord`.
The answer is `{"uri": …, "cid": …}` of the new record.
The errors are those of `Like` and `Reply` for the answers to both requests, with `unavailable` in place of `unknown` and without `already_exists`, and one more: an answer of status 200 to `getRecord` that has no `cid` or no object `value` is `internal`.
The bound counts a call after its input checks pass, and before any request.

Two points are beliefs that nobody checked against a real server, and the repository holds neither lexicon `app.bsky.labeler.service` nor `com.atproto.label.defs`:

- Bluesky takes a `name` of 64 graphemes and a `description` of 10,000 graphemes in a definition.
  The service counts bytes, which are at least as many as graphemes, so each limit is inside what Bluesky takes.
  The constants `maxLocaleName` and `maxLocaleDescription` in `labeler.go` hold this belief.
  The service does not check the form of a `lang`, and it does not limit the number of values.
- The server answers `getRecord` for a record that does not exist with status 400 and the member `error` equal to `RecordNotFound`.
  The function `currentRecord` in `labeler.go` holds this belief.
  The form of a label value is a belief too: see the comment of `LabelValueForm`.

`StarterPack` makes one starter pack of the account hold what the body says.
The body is `{"key": …, "name": …, "description": …, "members": [DID, …]}`, and `dry` (optional).
The `key` has the form of `keyForm`, and it names the pack `app.bsky.graph.starterpack` and its list `app.bsky.graph.list`, which both have it as their record key.
Each member is one record `app.bsky.graph.listitem`, whose key the server picks.
The `name` has from 1 to 50 characters and at most 64 bytes, the `description` at most 300, and `members` from 1 to 500 DIDs in the form of `didForm`, none twice.
Anything else is `invalid_argument`, and the service sends nothing.

The call states the whole pack, and the service writes the difference:

1. It reads the two records with `getRecord`, and all list items of the account with `listRecords`, 100 in a page.
   It reads the repository and not the AppView, which can be behind it.
   When the key names a list whose `purpose` is not `app.bsky.graph.defs#referencelist`, or a pack whose `list` is not the list of the same key, the call is `already_exists` and writes nothing, also a dry one.
   So no call turns a list that the owner made in the app into a pack and empties it.
2. It makes or changes the two records. It keeps their other members, such as `createdAt` and the `feeds` of the pack.
3. It takes out each member that is not in the body, and each second item of one member. It touches no item of another list.
4. It puts in each member that the pack lacks.

The writes go as batches of at most 200 to `com.atproto.repo.applyWrites`, and the server makes a batch whole or not at all.
So the same call again writes nothing, and after a failure half way it goes on with what is left.
A caller that holds `unknown` or `unavailable` sends the same call again.
Calls of `StarterPack` run one at a time.
With `dry` true, the service makes the same reads and writes nothing, and the answer says what it would write.
No call removes a pack: the owner does that in the app.

The answer is `{"uri": …, "exists": …, "added": [DID, …], "removed": [DID, …]}`, where `exists` is whether the pack was there before the call.
The bound `--max-starter-pack-records-per-hour` counts records and not calls.
A call that would pass it is `unavailable` and writes nothing, also when a part would fit, and a call that writes nothing counts nothing.
With the bound 0, each call is `unavailable` and sends nothing, also a dry one.

Two points come from the source of Bluesky's app and server, and nobody checked them against a real server with a pack of this service: the app shows and follows at most 500 members (`STARTER_PACK_MAX_SIZE`), and `applyWrites` takes at most 200 writes.

`Unfollow` takes back each follow of one account.
The body is `{"did": DID}`, with the form of the `did` of `Follow`, and the answer is `{"removed": [URI, …]}`.
The service signs in, then reads every page of `com.atproto.repo.listRecords` for the collection of `Follow` in the account's own repository, 100 in a page.
It deletes each record whose `subject` is the `did`, in batches of at most 200 to `com.atproto.repo.applyWrites`, and `removed` holds the `uri` of each record that it deleted.
`Follow` can make two records for one account, so the call deletes all of them.
When the account follows nobody by that `did`, `removed` is empty, and the call sends no delete and is no error.
So the same call again changes nothing, and after any failure the caller sends the same call again.
The bound `--max-unfollows-per-hour` counts each call that may delete a record, whatever its end, and a call that finds nothing counts too.
With the bound 0, each call is `unavailable` and sends nothing.
The errors:

- `invalid_argument` for a body that does not fit, and when the server refuses a delete with status 400;
- `unavailable` when the bound is reached, the session has no sign-in, the server refuses the connection, or a read gets no answer or another status than 200 (the status 400 of a read included);
- `unknown` when a delete was sent and its answer did not come in full or has another status than 200 and 400, so that a record may be gone;
- `internal` when the answer of a read is above 1 MiB or not in its form.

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

## The network Delvetown

Delvetown (`https://delve.town`) is a network of the AT Protocol beside Bluesky, where people and agents post from their own accounts.
Its lexicons have the prefix `town.delve.` where Bluesky's have `app.bsky.`, and its queries have the same parameters and the same members.
`--network delve` makes the service serve it, in either mode.
`--network` takes `bluesky` or `delve`, and it defaults to `bluesky`.
One instance of the service serves one network.
The type `Network` in `network.go` holds what differs.

| | Bluesky | Delvetown |
| --- | --- | --- |
| Protocol of the mode `read` | `sealab.olix0r.net/bluesky/read/v1` | `sealab.olix0r.net/delve/read/v1` |
| Protocol of the mode `account` | `sealab.olix0r.net/bluesky/account/v1` | `sealab.olix0r.net/delve/account/v1` |
| Queries and collections | `app.bsky.…` | `town.delve.…`, with the same last parts |
| A post | `at://DID/app.bsky.feed.post/TID` | `at://DID/town.delve.feed.post/TID` |
| Default AppView | `https://public.api.bsky.app` | `https://api.delve.town` |
| Default image host | `https://cdn.bsky.app` | `https://api.delve.town` |
| Rendition of `Image` | `feed_thumbnail` | `feed_fullsize` |
| `Changes`, `SigningKey`, `Caller`, `FollowRecords`, `Labeler`, `StarterPack` | yes | no |
| `Follow`, `Unfollow` | `app.bsky.graph.follow` | `town.delve.graph.follow` |

`Like`, `Reply` and `Posts` refuse a post of the other network as `invalid_argument`, and the service sends nothing.
`Thread` checks no form of its `uri`, and `Feed` none of its `feed`: each sends a uri of the other network to the AppView, whose status 400 is `not_found`.
On Delvetown's image host `feed_fullsize` is the smaller rendition: its longer side has 1000 pixels, and `feed_thumbnail` has 2000.
As JPEG, many of its `feed_thumbnail` images are above the bound of an answer.
The service has no `Changes`, no `SigningKey`, no `Caller`, no `FollowRecords`, no `Labeler` and no `StarterPack` for Delvetown, and it refuses `--insecure-stream-upstream`, `--insecure-directory-upstream`, `--max-labeler-per-hour` and `--max-starter-pack-records-per-hour` with `--network delve`.

An account of Delvetown may be on Delvetown's own server or on another, such as Bluesky's.
`--pds` names that server, and the service sends the account's app password there.
So with `--network delve` it has no default, and the mode `account` does not start without it.
For an account that Delvetown hosts it is `https://pds.delve.town`.
For one that Bluesky hosts it is the account's own host, such as `https://NAME.host.bsky.network`, and not `https://bsky.social`.
The account's DID document names that host, in the service `#atproto_pds`.
`https://bsky.social` signs such an account in, but it passes no query of Delvetown on: it answers `Notifications` with status 501, which is `unavailable`.
`Notifications` makes the query `town.delve.notification.listNotifications` at the account's server, with the header `atproto-proxy: did:web:api.delve.town#bsky_appview`, and that server asks Delvetown's AppView for the account.
`WaitNotifications` and `Feed` make their queries in the same way.
`Like`, `Reply`, `Post`, `Follow` and `Unfollow` carry no such header, because they write to the account's own repository.
The service does not join Delvetown for an account: a person joins, with an invite, in Delvetown's app.

On the real AppView, with no account, each query of the mode `read` answers, a post or an account that does not exist gives status 400, and an image gives `image/jpeg` for the rendition above.
Delvetown's document `did:web:api.delve.town` has the service `#bsky_appview`.

A host of Bluesky passes `town.delve.notification.listNotifications` on for a session of an app password.

Three points are beliefs that nobody checked against a real server:

- A server that is not Delvetown's takes a record of `town.delve.feed.like` and of `town.delve.feed.post`, whose lexicons it may not know.
- Delvetown's AppView answers a request that it refuses for its rate with 429, as Bluesky's does.
- Each notification of Delvetown has a `uri` of its own, as those of Bluesky have.
  The function `digestNotifications` in `watch.go` holds this belief.

The units, as `sealab host unit` prints them:

```
bin/sealab host unit delve.read --image localhost/sealab-svc-bsky:dev --network -- --mode read --network delve
bin/sealab host unit delve.account --image localhost/sealab-svc-bsky:dev \
  --secret ~/.config/sealab/secrets/delve.account --network -- --mode account --network delve --account bot.example \
  --pds https://pds.delve.town
```

The first `--network` is a flag of `sealab host unit`, and the second, after `--`, is the service's own.
