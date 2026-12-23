# The label service

The label service is a service of the host that runs the labels of one Bluesky labeler.
A labeler is an account of Bluesky that puts labels on other accounts.
The program is `sealab-svc-label`, the entry point of the image `localhost/sealab-svc-label:dev`.
The service holds the signing key, signs each label, keeps the log of labels, and serves the labels to Bluesky on a second socket.
A task asks it to apply or to remove a label, and the task never holds the key.
With `--appeals`, an account that has a label can have it removed itself (see "Appeals").
Its description states the protocol `sealab.olix0r.net/bluesky/label/v1`, the constant `label.Protocol` in `internal/label`.

The command is `sealab-svc-label --name SERVICE [--socket PATH] --state DIR --key FILE --did DID --value VALUE [--value VALUE]... [--max-changes-per-hour 4000] [--max-changes-per-second 4] [--max-streams 64] [--first-seq 1] [--appeals NAME]`.

- `--value` is required and repeats. A value matches `^[a-z]([a-z-]{0,62}[a-z])?$`.
- The key file holds 32 bytes as 64 hexadecimal digits, and the program reads it with the rules of the other key files (see `docs/reference/inference.md`, "The key file").
  A key that is zero, or not below the order of the curve, stops the program.
- `--did` is a DID in the form that `docs/reference/bluesky.md` gives for an account.
- A bound of 0 refuses each change.
- `--max-streams` is at least 1.
- `--first-seq` is the sequence number of the first entry of an empty log: a whole number from 1 to 2^53 - 2^32, and 1 when absent.
  Another value stops the program.
  A log with entries goes on from its newest entry, and the flag changes nothing in it, so the unit may keep the flag over each restart.
  An empty log with `--first-seq N` has the newest number N - 1 wherever the service names the newest number: the line `the label service serves`, and the check of a cursor.
- `--appeals NAME` takes the appeal of an account on the public socket (see "Appeals").
  `NAME` is another service of the host, which gives the key of an account with the endpoint `SigningKey`: the Bluesky service in its mode `read`, such as `bsky.read` (see `docs/reference/bluesky.md`, "The endpoint `SigningKey`").
  Its socket is beside the service's own: `NAME/service.sock` in the directory above the directory of `--socket`.
  Without `--socket`, `NAME` is a name of the realm of the daemon, and the labeler calls it on the realm's socket.
  A `NAME` that is no name of a service of the host, or that is the service's own, stops the program.
  The other service may be down at the start, and may stop and come back: the labeler looks for the socket at each appeal.
  Without `--appeals`, the two paths of an appeal give 404 and the service makes no connection.

## The calls

| Endpoint | Body | What it does |
| --- | --- | --- |
| `Apply` | `subject`, `value` | The account has the label after the call. |
| `Remove` | `subject`, `value` | The account does not have the label after the call. |
| `List` | `value`, `cursor`, `limit`, each optional | Gives the labels that hold now, in parts. |
| `Exclude` | `subject`, `value`, `undo` optional | Removes the label, and refuses each later `Apply` of the pair. |

`subject` is a DID.
`value` is one of the values of `--value`: any other is `invalid_argument`, and its message names the allowed values.
`Apply` and `Remove` answer `{"changed": true}` when the call wrote an entry in the log, and `{"changed": false}` when the account was as the call wished.
A call that changes nothing writes nothing to the log and counts against no bound.
So a caller that repeats its last work after a crash is safe.

`List` gives `{"labels": [{"subject", "value", "cts"}], "cursor"}`, by the order in which the labels were applied.
`limit` is from 1 to 1,000, and 100 when absent.
An answer with more to give has a `cursor`.
A label that changes between two parts does not make the list skip or repeat another.

`Exclude` is for the operator.
A caller whose scope is not the root gets `invalid_argument` and changes nothing.
It removes the label when it holds, and from then on `Apply` of the pair is `invalid_argument`, with a message that says that the operator excluded it or that the account appealed.
With `undo` true it ends the exclusion, also one that an appeal made, and applies nothing.
The answer is `changed`: true when the call removed a label.
The bounds do not hold it back, and its removal counts in the log.

## The log and the labels

The log is the SQLite database `label.db` below `--state`.
An entry has a sequence number, the label and its signature.
One transaction reads what holds for the subject and the value, counts the bounds, takes the next number, signs and stores.
Two calls at once for one subject and value make one entry.
Numbers grow by one, and no number is used twice, also after a restart.
The first number is 1, or the value of `--first-seq`.
A label that is removed stays in the log, and a signed negation follows it.
The database syncs at each commit, so a label that a caller saw as applied survives a stop without a warning.

A label is the map `ver` 1, `src` (the DID of the labeler), `uri` (the subject), `val`, `cts` and, for a removal, `neg` true.
`cts` is the time in UTC as `2006-01-02T15:04:05.000Z`, and it is later than that of every entry before it, also when the clock goes back.
The service keeps this by taking the time of the newest entry plus a millisecond when the clock is not later.

The database remembers the DID and the public key of its first start.
A start with another DID or another key stops with an error that says so, because it would break the log for each subscriber.

## The bounds

The service takes at most `--max-changes-per-hour` changes in an hour and `--max-changes-per-second` in a second.
Above one, `Apply` and `Remove` answer `unavailable`, the message names the bound, and nothing changes.
The call states the fact `error.type` with the word `bound` in the trailer `Sealab-Facts`, as `docs/reference/bluesky.md` describes for its services.
When a daemon serves the service, the span has the fact only when the daemon's realm holds `sealab.telemetry.facts`.
The counts come from the log, so a restart does not clear them.
Each entry counts, also one of `Exclude` or of an appeal, but the bounds never refuse those two.

## The log of the service

Each change writes one line `label` to the log of the service, with `realm`, `trace_id` and `parent_span_id` as the line `act` of the Bluesky service has them, `value`, `neg` and `seq`.
It names no subject.
A removal by an appeal has an empty `realm` and no trace.
A refusal for a bound writes a line `label refused` with the same members and `bound` (`hour` or `second`), at most one in a minute.
A refused appeal writes a line `appeal refused` with `reason`, the name of its error, and no other member, at most one in a minute.
The key is in no line, no error and no answer.
At its start the line `the label service serves` names the DID, the values, the bounds, the newest sequence number, and the public key as an `#atproto_label` entry of a DID document has it.
With `--appeals` it also names the `key_service`.
A stream writes one line when it opens and one when it ends, with the count of open streams, and names no address.

## The public side

A second unix socket, `public/label.sock` below `--state`, serves HTTP for Bluesky.
The program makes the directory `public`, and the database is not in it, so the unit of a tunnel can mount `DIR/public` alone.
It serves two paths with `GET`, and neither can change the log.
With `--appeals` it also serves the two paths of an appeal, with `POST`, and no other path.
An appeal can exclude the one account that signs it, and nothing else: no path can apply a label, end an exclusion or change another account.
No path of the first socket is on it, and no path of it is on the first.

`GET /xrpc/com.atproto.label.queryLabels` takes `uriPatterns` (repeats, at most 100; each a whole text, or a prefix with `*` at its end), `sources` (repeats), `limit` (1 to 250, 50 when absent) and `cursor`.
It gives `{"cursor", "labels"}` with the labels that hold now, and `cursor` only when more follow.
An error is status 400 with `{"error": "InvalidRequest", "message": …}`.
Absent `uriPatterns` match each subject.
The service is the one source, so `sources` that lack its DID give no label.

`GET /xrpc/com.atproto.label.subscribeLabels` is a WebSocket and takes `cursor`.
With a cursor it sends each entry after that number, oldest first, and then each new one.
With 0 it sends the whole log, and with none it sends only what comes from now on.
Each entry goes once and in order, also when an entry is written while the old ones are sent.
An empty log with `--first-seq N` has the newest number N - 1, so a cursor of at most N - 1 waits for the entry N.
A cursor below the first entry of a log gets the log from its first entry.
A cursor above the newest number gets one frame `{"op": -1}` with `{"error": "FutureCursor", "message": …}`, and the stream ends.
The stream sends a ping every 20 seconds.
A stream that does not answer a ping in 10 seconds, or does not take a write in 10 seconds, is closed.
It holds back no other stream and no call of `Apply`.

The bounds: at most `--max-streams` streams at once, and one above gets status 503; a head of at most 16 KiB; and 10 seconds for the head.
"Appeals" gives the bounds of an appeal.

Bluesky reads the stream of a labeler that runs this service and shows its labels on accounts.
That confirms three points of the format:

- The signature is ECDSA on secp256k1 with a low S, over SHA-256 of the deterministic DAG-CBOR of the label without `sig`, where the keys of a map stand by length and then by bytes, and `sig` is the 64 bytes of r and s.
  The functions `Label.cbor` and `Label.sign` in `cbor.go` hold it.
- A frame is one binary message of two CBOR values, the header `{"op": 1, "t": "#labels"}` and the body `{"seq", "labels": [label]}`, one entry in each frame.
  The function `labelsFrame` in `cbor.go` holds it.
- The public key as `z`, base58btc, over the bytes 0xe7 0x01 and the 33 bytes of the compressed key is what a DID document's `#atproto_label` entry holds.
  The function `publicKeyMultibase` in `cbor.go` holds it.

Three points are beliefs that nobody checked against Bluesky:

- In the JSON of `queryLabels`, `sig` is `{"$bytes": BASE64}` with no padding.
  The function `jsonOf` in `public.go` holds this belief.
- The frame of an error has the form that the function `errorFrame` in `cbor.go` gives it.
- Each value of the form above is inside what Bluesky takes for a value of a labeler.
  Bluesky takes the one value that the labeler uses.
  The variable `LabelValueForm` in `internal/bsky`, `labeler.go`, holds this belief.

The tests hold one label, encoded and signed, as a literal (`TestASignedLabelHasTheBytesOfALiteral`), and a client that shares no code with the encoder and reads the stream and `queryLabels` and checks each signature against the public key (`client_test.go`).
Both show that the service is consistent with itself and with this description of the format, and neither is a check against Bluesky.

## Appeals

With `--appeals`, an account that has a label of the labeler can appeal, and the service then excludes the account from each value of `--value`.
No person decides, and the reason that the account gives changes nothing: the service neither keeps it nor logs it.
In one transaction the service excludes each value and removes each label that holds, with a signed negation in the log, as `Exclude` does.
A label of a value that is no longer in `--value` goes the same way.
A value that the operator adds later is not excluded: the account can appeal again when it gets that label.
A second appeal succeeds, and writes nothing to the log.
The operator can end an exclusion with `Exclude` and `undo`.

Both paths take the same token and the same subject, and do the same.

| Path | Body |
| --- | --- |
| `/xrpc/tools.ozone.inbox.appealActionedSubject` | `subject`; `action`, `reason` and `modTool` are ignored |
| `/xrpc/com.atproto.moderation.createReport` | `subject`, `reasonType`; `reason` and `modTool` are ignored |

`subject` is `{"$type": "com.atproto.admin.defs#repoRef", "did": DID}`, the account that appeals.
`reasonType` is `com.atproto.moderation.defs#reasonAppeal` or `tools.ozone.report.defs#reasonAppeal`: the service takes no other report.
`action` does not decide what is excluded, so an appeal against one label removes each label.

The first path answers with a `tools.ozone.inbox.defs#subjectView` that says that the appeal is approved and that no label is left.
The second answers with `id`, `reasonType`, `subject`, `reportedBy` and `createdAt`.
The service keeps no reports, so `id` is the sequence number of the last negation that the call wrote, and 0 when it wrote none.
Each time in an answer is the time of the call.

### The checks

The service makes the checks in this order, and a failure changes nothing:

1. The body has at most 32 KiB, arrives in 10 seconds after the head, and is one JSON object.
2. The header `Authorization` is `Bearer` and a JWT of three parts.
   Its `alg` is `ES256K` or `ES256`, and its `typ` is not `at+jwt`, `refresh+jwt` or `dpop+jwt`.
   `iss` is a `did:plc` with no fragment, and the service refuses a `did:web`.
   `aud` is the DID of the labeler, alone or with `#atproto_labeler`.
   `lxm` is the method of the call.
   `exp` is a number that is not past and not more than an hour ahead.
3. The `reasonType` of a report is one of an appeal, and the subject is a `repoRef` whose `did` is `iss`.
4. The account has a label of the labeler now, or an exclusion.
   This comes before the next check, so that a stranger cannot make the service ask for the key of any DID.
5. The service `NAME` of `--appeals` gives the key that signs for the account: one call `POST /NAME/SigningKey` with `{"did": DID}` and the scope `/`, on its unix socket, in 10 seconds, with an answer of at most 4 KiB, and at most 4 calls at once.
   The call follows no redirect and no link in place of the socket, uses no proxy, and goes to no other socket.
   The labeler does not trust the form of the answer: the key is a Multikey on secp256k1 or P-256, a point of its curve.
   An account that the other service does not find, or that has no key of this form, gets 401, and any other failure gives 502.
   The service keeps no key, so a key that the account changed or took back does not count.
6. The signature is the 64 bytes of r and s over SHA-256 of the first two parts of the token as they were sent, by that key, whose curve fits `alg`.
   A high S is valid, as the reference server of atproto takes it in a token.

An error is `{"error", "message"}`, and no part of it comes from the caller or from the other service:

| Status | `error` | When |
| --- | --- | --- |
| 400 | `InvalidRequest` | the body, or a report that is no appeal |
| 400 | `InvalidAppealSubject` | a record, or another account |
| 401 | `AuthenticationRequired`, `BadJwt`, `BadJwtType`, `BadJwtIss`, `BadJwtAudience`, `BadJwtLexiconMethod`, `JwtExpired`, `BadJwtSignature` | the token, or an account with no key that the service reads |
| 403 | `NotAppealable` | the account has no label and no exclusion |
| 405 | `MethodNotAllowed` | another method than `POST` |
| 500 | `InternalServerError` | the service cannot use its log |
| 502 | `UpstreamFailure` | the service `NAME` is down, or does not answer as it must |
| 503 | `ServiceUnavailable` | 4 lookups of a key are in progress |

The checks leave three things open:

- The labels are public, so a stranger can name a labeled account in a token with no valid signature, and each such call makes the service `NAME` send one request to the directory of accounts.
  Such calls can take the 4 places, and then an appeal gets 503.
  When the directory answers that it gets too many requests, `SigningKey` waits as long as the directory asks, at most 15 minutes, and until then each appeal that reaches the lookup gets 502.
- The answer to such a token tells whether the service has a label or an exclusion of the account: 403 for neither, and another error otherwise.
- The service does not remember a token, so whoever holds one can send it again until its `exp`.
  It can only repeat the appeal of the same account.

### What the app does

The app of Bluesky sends the appeal of a label to the account's server, which signs the token and passes the call on to the labeler.
The app calls `appealActionedSubject`, as its source says, and checks the answer against the lexicon.
An app from before that method calls `createReport` with `reasonAppeal`.

These points are beliefs, because nobody saw a real appeal reach the service:

- The account's server sends the call to the endpoint of the `#atproto_labeler` entry in the labeler's DID document, so the public socket must be behind that endpoint for `POST` too.
- It signs with the key of `#atproto` and with an `exp` a minute ahead, as the source of the reference server says.
- The app takes the two answers as they are.

A PDS that Bluesky hosts sends the bare DID of the labeler as `aud` in a call that it passes on (`docs/reference/bluesky.md`, "The endpoint `Caller`").

The tests use a stand-in for the service `NAME`, keys that they make, and the signatures of the fixtures of atproto (`TestTheSignaturesOfTheFixturesOfAtprotoVerify`).
One test runs the program beside the real read service of Bluesky, with a stand-in for the directory of accounts (`TestASignedAppealBecomesANegationThroughTheRealReadService`).

### What a broken-into labeler could do

The process that holds the signing key takes `POST` from the internet, so the unit gives it no network.
That makes a leak of the key harder and does not rule it out.
A stranger who controls the process can still send the key out in two ways:

- In an answer of its public side, which goes to whoever asks.
- In the input of a call of the service `NAME`.
  The labeler holds each endpoint of that service, and `Search`, for one, sends its text to Bluesky.

Such a process can also sign any label and write to its own log, with or without a network.
As a service of the host, the labeler calls `NAME` on its socket and not through the Linker, so these calls have no span and no line in the Linker's log; as a daemon, it calls through the Linker.

## What it does not do yet

- It does not read the log of an older labeler: the operator applies its labels again (see "Taking over from an older labeler").
- It does not limit a realm to some of the values: one list holds for the whole service.
- It takes no appeal of a `did:web` account.
- It does not say which exclusions the operator made and which an appeal made.

## Taking over from an older labeler

A subscriber holds a cursor into the log of the older labeler, and skips each label whose number is not above that cursor.
To take its place:

1. Give the same DID and the same key.
2. Give `--first-seq` a number above the last number of the older log, with room to spare.
3. Apply again each label that the older log held, so that a later removal has a label to remove.

The service does not read the older log: the operator reads it and calls `Apply` for each label.

## The build

The binary needs cgo, for SQLite, as the telemetry service does (see `docs/reference/telemetry.md`, "The build").
Each file of `internal/label` that needs the log has the build line `//go:build cgo`, and so has the command.
With `CGO_ENABLED=0`, `go build ./...` passes, and `go vet` and `go test` of `./internal/label` pass and leave those files out.
It needs two modules beside `go.mod`'s others: `github.com/decred/dcrd/dcrec/secp256k1/v4` for the signature and `github.com/coder/websocket` for the stream.

```
CGO_ENABLED=1 go build -tags 'sqlite_omit_load_extension netgo osusergo' \
    -ldflags '-linkmode external -extldflags -static' \
    -o bin/sealab-svc-label ./cmd/sealab-svc-label
```

## The image and the unit

```
podman build -t localhost/sealab-svc-label:dev -f images/svc-label/Containerfile bin
```

The unit has a read-only root, no capability and no network, with `--appeals` too.
`--secret` and `--state` give `--key` and `--state`:

```
bin/sealab host unit bsky.label --image localhost/sealab-svc-label:dev \
  --secret ~/.config/sealab/secrets/bsky.label --state \
  -- --did did:plc:IDENTIFIER --value spam
```

With `--appeals` the labeler calls another service, so the unit needs `--calls` with the same name, which mounts the directory of that service read-only (see `docs/reference/services.md`, "sealab host unit"):

```
bin/sealab host unit bsky.label --image localhost/sealab-svc-label:dev \
  --secret ~/.config/sealab/secrets/bsky.label --state --calls bsky.read \
  -- --did did:plc:IDENTIFIER --value spam --appeals bsky.read
```

The unit of `bsky.read` is the one in `docs/reference/bluesky.md`, "The endpoint `Changes`", and it needs no flag for this.
The two units start in any order.
With `--appeals` and no `--calls`, each appeal that passes the checks before the lookup gives 502.
So does a `bsky.read` that lacks `SigningKey`: renew it first.

The key file is `~/.config/sealab/secrets/bsky.label/key`, in a directory of mode 0700, with 64 hexadecimal digits.
The state is `%S/sealab/services/bsky.label`, and the public socket is `%S/sealab/services/bsky.label/public/label.sock`.
The unit of a tunnel mounts the `public` directory and nothing else of the state.
`TestTheImageHoldsTheOneBinary` in `cmd/sealab-svc-label` reads the built image.

### As a daemon of a realm

Without `--socket`, the service serves as the task of a daemon, in a realm of its own, which holds the key's directory and the state's as volumes, and `bsky.read` for appeals:

```
mkdir -p -m 0700 ~/.local/state/sealab/services/bsky.label
bin/sealab realm bind --image label=localhost/sealab-svc-label:dev
bin/sealab volume new bsky.label.key --dir ~/.config/sealab/secrets/bsky.label
bin/sealab volume new bsky.label.state --dir ~/.local/state/sealab/services/bsky.label
bin/sealab realm new label --image svc=label --bind bsky.read --bind sealab.telemetry.facts \
  --volume bsky.label.key:key:ro --volume bsky.label.state:state
bin/sealab daemon new label --realm label --serve bsky.label svc -- --name bsky.label \
  --key /vol/key/key --state /vol/state --did did:plc:IDENTIFIER --value spam --appeals bsky.read
bin/sealab realm bind --bind bsky.label=label/bsky.label
```

One program at a time opens the state: stop the unit before the daemon starts.
When the realm lacks the name of `--appeals`, each such appeal gives 502.
A daemon of the tunnel holds the part `bsky.label.state/public` alone, in a realm of its own.
