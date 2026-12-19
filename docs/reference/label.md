# The label service

The label service is a service of the host that runs the labels of one Bluesky labeler.
A labeler is an account of Bluesky that puts labels on other accounts.
The program is `sealab-svc-label`, the entry point of the image `localhost/sealab-svc-label:dev`.
The service holds the signing key, signs each label, keeps the log of labels, and serves the labels to Bluesky on a second socket.
A task asks it to apply or to remove a label, and the task never holds the key.
Its description states the protocol `sealab.olix0r.net/bluesky/label/v1`, the constant `label.Protocol` in `internal/label`.

The command is `sealab-svc-label --name SERVICE --socket PATH --state DIR --key FILE --did DID --value VALUE [--value VALUE]... [--max-changes-per-hour 4000] [--max-changes-per-second 4] [--max-streams 64] [--first-seq 1]`.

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
It removes the label when it holds, and from then on `Apply` of the pair is `invalid_argument`, with a message that says that the operator excluded it.
With `undo` true it ends the exclusion and applies nothing.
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
The counts come from the log, so a restart does not clear them.
Each entry counts, `Exclude`'s too, but `Exclude` is never refused.

## The log of the service

Each change writes one line `label` to the log of the service, with `realm`, `trace_id` and `parent_span_id` as the line `act` of the Bluesky service has them, `value`, `neg` and `seq`.
It names no subject.
A refusal for a bound writes a line `label refused` with the same members and `bound` (`hour` or `second`), at most one in a minute.
The key is in no line, no error and no answer.
At its start the line `the label service serves` names the DID, the values, the bounds, the newest sequence number, and the public key as an `#atproto_label` entry of a DID document has it.
A stream writes one line when it opens and one when it ends, with the count of open streams, and names no address.

## The public side

A second unix socket, `public/label.sock` below `--state`, serves HTTP for Bluesky.
The program makes the directory `public`, and the database is not in it, so the unit of a tunnel can mount `DIR/public` alone.
It serves two paths and no other, both with `GET`, and no path of it can change the log.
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

## What it does not do yet

- It does not read the log of an older labeler: the operator applies its labels again (see "Taking over from an older labeler").
- It does not limit a realm to some of the values: one list holds for the whole service.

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

The unit has no network, a read-only root and no capability.
`--secret` and `--state` give `--key` and `--state`:

```
bin/sealab host unit bsky.label --image localhost/sealab-svc-label:dev \
  --secret ~/.config/sealab/secrets/bsky.label --state \
  -- --did did:plc:IDENTIFIER --value spam
```

The key file is `~/.config/sealab/secrets/bsky.label/key`, in a directory of mode 0700, with 64 hexadecimal digits.
The state is `%S/sealab/services/bsky.label`, and the public socket is `%S/sealab/services/bsky.label/public/label.sock`.
The unit of a tunnel mounts the `public` directory and nothing else of the state.
`TestTheImageHoldsTheOneBinary` in `cmd/sealab-svc-label` reads the built image.
