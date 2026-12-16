# Sealab: Epoch Cornelius

Some notes that this document cites under `docs/notes/` were removed from the tree on 2026-11-23. They are in the repository's history at the commit `2f28584c`.

<!-- One paragraph. What idea does this epoch set out to prove? What does it leave out on purpose? -->

Proposed, for Ver to rewrite:
This epoch sets out to prove that an agent can work inside a realm.
The agent reaches its model through a host service, and it uses the services that its realm holds to start a realm of its own and to stop it.
The epoch keeps the central relay of Burial, and it leaves out volumes and version control.

This document is a plan. It assumes everything under "Decisions" in `2026-11-20-burial.md`.
Burial is built and on `main` since 2026-11-20. `2026-11-20-burial.md`, "Built", says what exists and who verified it.

## The Demo

Named by Ver on 2026-11-20:

- An agent runs in a realm.
- It reaches its model through inference, which is the first new host service.
- The agent uses the sealab tools to launch a realm and to stop it.

Ver added on 2026-11-20:

- The demo is headless. A run has no terminal, and this epoch adds none.
- The agent gets a task with a side effect that can be observed from outside its realm. Ver's candidates: a toy service that the agent calls to prove that the work is complete, and work that the agent hands to a child.
- Volumes and interactive sessions come shortly after Cornelius. Ver revised this later on the same day: see "Decisions", "After this epoch".

The task, accepted by Ver on 2026-11-20, and revised by Ver later that day when the toy service that kept notes was dropped:

1. The root runs the agent as a tool: `sealab run --wait` of the agent's image, with the task as the prompt. It grants one inference instance, `sealab.linker.Realm` and `sealab.runner.Read`.
2. The task says: start a realm that sleeps, see that it runs, stop it, and say which id the child had and how it ended, on one line in a fixed form.
3. The agent finds the calls with `sealab api list` and makes them.
4. A script takes the text that came back and compares the id and the end with what the Runner reported.

The first form of the task had the agent write a note to a toy service, and the script read the note. The result of a run replaced it: see "Decisions", "A run's output".
Known, and accepted: the script finds an id in text that a model wrote, so a check can fail on the model's wording.

A child that is itself an agent is a second run of the demo, after the first one passes.

Proposed checks, so that each line of the demo can fail. None is tested. "Review", finding 9, made them stricter.

- The script takes a cursor of `Wait` at the root before it starts the agent. In the events after it, a realm whose parent is the agent's realm starts, runs, and ends with the reason "stopped", and that end comes before the end of the agent's run.
- The agent's attempt to grant its child a service that it does not hold is made and is refused. The task asks for the attempt.
- The run without the grant of the inference service is paired with the same run with the grant. The script checks the `not_found` in the Linker's log apart from the harness's exit status.
- The script inspects the live container of the agent for its network and its environment.

- The id in the agent's answer is the id of a realm that the Runner saw start below the agent's realm and end by a stop.
- The agent's run ends with status 0.
- The agent's container has no network and holds a placeholder credential at most.
- A realm without the grant of the inference service gets `not_found` for a model call, and the agent in it fails.
- The realm that the agent starts shows below the agent's realm in the root's `List`, with the label that the agent gave it.
- After the agent's stop, that realm's run is gone.
- The agent cannot grant its child a service that it does not hold.

## What Burial leaves

<!-- The facts this epoch starts from. See `2026-11-20-burial.md`, "Decisions" and "Data plane and control". -->

- A realm's identity is its path of ids, and each realm is a systemd slice.
- A service takes the scope of a call from the connection, in one function. In Burial that function reads the header `Sealab-Realm`, which the Linker sets.
- No public endpoint takes the caller's realm as input.
- The Linker is one central relay. It is in the call path, it is the one layer that checks and logs a call, and it holds every authority.
- The Runner is the only host service.

Built in Burial after this plan was drafted. See `2026-11-20-burial.md`, "Built".

- `sealab.runner.Read/Wait` is a call that waits. It answers with the runs in the caller's scope that started or ended, each with its state and exit status.
- `sealab.linker.Realm/Start` takes `keep`. A kept run stays in `List` and `Get` after its end, until its parent stops it.
- The client has the verbs `sealab run` and `sealab wait` beside the generic `sealab api`. `sealab run --wait` exits with the run's status.
- Burial handed three questions to this plan. They are under "Open Questions": "The reason for an end", "A run's output as a service" and "The event log in the service framework".

## What the first version leaves

The bookmark `first-version` ran Claude Code 2.1.325 in a container with no network.
These are read from its documents, `docs/first-version.md` and `docs/socket-contract.md`, and were not run again.

- A wrapper in the container listens on a loopback port and pipes each connection to the socket, because the harness needs an HTTP address.
- The host serves `POST /v1/messages` at the root of the socket and forwards it to Anthropic. It removes the placeholder credential and sets the real one.
- The host forwards every header that is not hop-by-hop, in both directions, and relays the response as it arrives.
- The host serves the run's tools as MCP on the path `/mcp`.
- The container runs with `--userns keep-id`, and Claude Code's home is a writable mount.
- Not known there: whether API-key mode works against Anthropic, and whether `claude -p` waits on a standard input that stays open.

## Scope

Drafted in planning from "Decisions". The lines marked as proposed are not Ver's yet.

In:

- The inference service, as a pass-through of the provider's format, with two instances.
- The wrapper in the container, and the agent's image.
- The reason for an end, in the Runner's events and in `Get`.
- To run a tool: the kept output of a run in the Runner, the new endpoint of `sealab.runner.Read`, and the text in `sealab run --wait`.
- The revision of `realm-contract.md`: what binds every service, and a stream.
- The demo, as a script.
- A bound on the connections to a realm socket, for each realm. A stream and a large body make Autechre's known gap more urgent.

Out:

- A relay for each realm, and every question that it opens.
- A budget of tokens.
- A way that protects the token at rest.
- MCP.
- A terminal for a run, and an interactive session. Rex holds these. See `../notes/rex-study.md`.
- Volumes and version control.
- A stream of a run's output, and a call that waits for it.
- Registration of a service at run time.

## Open Questions

<!-- One heading for each question. Ver resolves them one at a time. -->

Ver answered these in planning on 2026-11-20. "Decisions" collects the answers.
Each heading keeps the reasons, the proposals that are not Ver's yet, and what is still open.

### How a model call fits the contract

**The path.**
Ver accepted this on 2026-11-20, on the condition that it works: the wrapper in the container maps the model's path to `POST /<service>/<endpoint>`, and rule 4 of `realm-contract.md`, "What the Linker does", stays.
A reading of the first version's code and of Claude Code's gateway documentation says that it works. No run has tested it.

- The harness sends a small fixed set to its model address: `POST /v1/messages?beta=true`, `POST /v1/messages/count_tokens`, which is optional, and `HEAD /api/hello`, a warm-up that may fail. `GET /v1/models` is sent only when a variable asks for it.
- The two `POST` paths map to two endpoints. The Linker keeps the query and the end-to-end headers.
- The wrapper answers `HEAD /api/hello` itself. Rule 2 refuses that method, and the answer may be 404.
- MCP uses any method on its path and an open event stream, so it cannot pass the Linker. The wrapper is then the place for the MCP adapter: it serves MCP to the harness and calls the realm socket by the contract.
- The wrapper turns off the harness's other traffic, as the first version's `harnessSettings` did. The WebFetch check goes to Anthropic directly and needs its own setting.

**The body, the answer and the errors.**
Ver on 2026-11-20: the contract binds only what routing and logging need. A stream is better than a large body.
Read in planning as: a service that holds a body in memory keeps the limit of 1 MiB, and whatever is larger passes as a stream that no part holds whole.
Ver also accepted: a description stays required for every service, and the schemas are optional for an endpoint in another format. The prose of such an endpoint says which format it carries and that a client uses it through the tooling.
The division of `realm-contract.md` that follows, proposed and not yet written:

- Binding on every service: the socket, the names, the form of a path, `GET` and `POST` only, no upgrade, the Linker's rules and its own errors, the log line, the scope, the description, and the rules that keep a path from reaching another service.
- A service's own matter: the format and the size of a body, the format of an answer, its errors, and its schemas. What the Runner does today becomes the convention for sealab's own services.
- A stream needs a mark of its end inside it, and the Linker's `readTimeout` must not cut a body that streams.

What led to this: the path is regular, and the rest is not. A pass-through of the provider's format cannot keep four rules of `realm-contract.md`, "What a service does".

In the code before the Burial build, the Linker limits no body. The limit is `maxBody` in `internal/service/service.go`, where a service reads a whole body into memory.
The Linker's `readTimeout` in `internal/linker/realm.go` bounds the reading of a whole request at one minute, and its comment says that it must grow when a body can stream.

- **The body.** A service reads at most 1 MiB. The documentation gives 128 MB as the provider's limit, and a long session can pass 1 MiB. The harness may also send a compressed body, which a variable turns off.
- **The answer.** A service answers with status 200 and one JSON value. A model call answers with a stream of events, and sometimes with plain JSON. The stream has its own end, the event `message_stop`, and an error event can follow a status of 200.
- **The errors.** A service uses five codes in one shape. The harness retries by the provider's statuses, its error bodies and the headers `retry-after` and `x-should-retry`, so these must pass unchanged.
- **The schema.** A service derives its schemas from its types and checks each body. The provider's body gains members with each release of the harness, and the documentation says to forward them as open lists.

Inferred and not tested: that the harness adds `/v1/messages` to a model address that has a path, which requests remain when every setting is off, and that the harness speaks plain HTTP/1.1 with no upgrade.

### The inference service on the host

Ver on 2026-11-20:

- The scope of the inference service is a record only: one line for each call, with the realm path. A budget of tokens for a realm and the realms below it is for a later epoch.
- The credential is a secret token.
- Two instances of the service must be able to run, each with its own token, so that realms can draw on different budgets of the provider.
- In this epoch an instance reads its token from a file of mode 0600 that its unit mounts read-only. The token is never in the environment, the argument list, the unit file, a log line or an error text. A way that protects the token at rest is for later.

Proposed, and not tested:

- An instance is a service with a name of its own, a unit of its own and a line of its own in the services file. A parent grants one instance or the other. This is Autechre, "Attenuation": a service that needs a narrower audience offers a second service.
- An instance learns its service name and its token when it starts.

Open:

- Answered by Ver on 2026-11-21: the token is an API key, and the component reaches `api.anthropic.com` only.
- How the wrapper in a container knows which instance to call, when a realm holds more than one.
- A realm grants only a service that it holds, so the root realm must hold each instance.

### What the sealab tools are for an agent

Ver on 2026-11-20: the agent calls sealab through its shell, with the `sealab` CLI. MCP can be looked at again in the distant future, if it is needed.

- The image holds the `sealab` binary, which the wrapper needs in any case.
- `sealab api list`, `sealab api describe` and `sealab api call` render what the socket returns. The epoch thus tests, with an agent as the reader, the claim that the API describes itself.
- One sentence must tell the agent that the CLI exists. Proposed: the wrapper adds it to the harness's system prompt.
- Checked on 2026-11-20: see "Findings", "The harness". Ver then ruled that the harness's own permissions are off in a realm: "Decisions", "The agent's tools".

### The agent's image and its run

Proposed in planning. Each line is an inference until a run tests it.

- **The image.** It holds the harness, the `sealab` binary and `curl`. A `Containerfile` under `images` builds it on the host, with the harness pinned by version and checksum, as the first version's `images/claude/Containerfile` did.
- **The wrapper.** It stands between the harness and the realm socket, as "How a model call fits the contract" says.
- **Where the harness writes.** In the container's own file system. The Runner's podman command has `--rm` and no read-only flag, in the code from before the Burial build, so that file system is writable and goes away with the run.
- **How the task gets in.** In the argument list. Other processes of the host user can read it, so a task is not a place for a secret.
- **The user.** A user that is not root, set by the image. Burial's modes let such a user connect.
- **What the build must add,** by "Review", finding 10: the task is one element of `args` to a wrapper that starts `claude -p`; the image holds a shell and the real `sealab` on the `PATH`; a home and a temporary directory that the user can write; an image for the child that can sleep, on the host before the demo, because a run pulls nothing and `localhost/sealab:dev` has no shell; the wrapper's socket is ready before the harness starts; and the settings for retries and for the second call without a stream.
- **How the result gets out.** The call that waits gives the exit status, and the side effect of the task shows the rest. The agent's text goes to the journal of the run's unit, which the operator reads and a parent does not.

Known gaps that this epoch accepts, by Ver:

- A run has no terminal and no standard input, so nobody can steer an agent. The first version passed the terminal through. An interactive session needs input and output streams at once, which reopens Autechre, "Wire protocol".
  Ver on 2026-11-20: an interactive session in a realm is not a goal. The harness in a run must therefore never wait for a person.
- A parent cannot read a file that its child wrote. That needs volumes. What the child printed is in scope: see "A run's output as a service".
- Not tested, as the operator's side door until then: `podman exec -it` on the host starts a harness in a live run's container.

### The services file

- Autechre: the Linker learns its services from a static file. Does a second host service need more than a second line in it?
- Proposed: no. An inference instance is a line, and nothing needs registration at run time.

### The reason for an end

Handed by Burial, `2026-11-20-burial.md`, "Handed to Cornelius", item 1. Open.

- An event says `failed`, usually with status 137, for a stop, a crash and a kill for memory alike.
- The Linker knows which realm stopped a run, or that the run ended by itself. It says so only in its log.
- The Runner owns the event log, and the Linker owns the reason. The question is who adds the reason to an event.
- The demo meets this. The task asks the agent to write how its child ended, and a check says that the child ended by a stop.
  With Burial as built, the agent sees `failed` and 137 for the stop that it made itself, and the script cannot tell that end from a crash by the event alone.
- Not read in planning: whether a stop of a run that sleeps always gives 137, or 143 when the process handles the signal.
- Read on `main` on 2026-11-21: every stop goes through the Runner's `Stop`, also when a realm closes because its parent ended. The Runner therefore knows a stop, and it reads systemd, which records why a unit ended. Only the cause of a stop is the Linker's alone.
- Ver on 2026-11-21: the Runner adds the reason. "Decisions", "The reason for an end", records it.
- For the build to test: whether a stop and an end by itself can race.
- A parent cannot tell a crash from a kill at the memory limit. Both are an end by itself.

### A run's output as a service

Handed by Burial, item 2.
Ver on 2026-11-20: it comes into Cornelius, in the smallest form. One endpoint returns what a run in the caller's scope printed, with no stream and no call that waits.
The design is open: which service offers the endpoint, who reads the journal, how much of the output an answer holds, and whether the output of an ended run can be read without `keep`.

- What a run printed is in the host's journal, and no service offers it. A parent inside a run cannot read it.
- Burial: an agent that works in a realm makes this urgent, because its report is its result.
- This plan made the toy service that keeps notes carry the result of the demo, and put "a report that a parent reads" out of scope. "The agent's image and its run" says that a report needs volumes. Burial's item names another way: a service, with no volume.
- The two are not the same thing. A note is what the agent chose to write. The output is everything that the run printed, also when the agent failed before it wrote a note.
- Inferred: a service for the output would be a second service that answers for a scope, and it would want a call that waits or a stream. It then meets "The event log in the service framework" and the stream of "How a model call fits the contract".
- Ver on 2026-11-20: `sealab.runner.Read` offers the endpoint.
- Ver on 2026-11-20: the simpler need is the output of a tool. A Claude session is like a service that takes the prompt as its request and returns text as its answer. To spawn and to run a tool are two needs. "Decisions", "A run's output", records it.
- Ver on 2026-11-20: the toy service that keeps notes is dropped. The text that the agent's run prints is the side effect that the demo checks.
  What the epoch loses with it: no second service proves that the service framework serves a service other than the Runner in sealab's own body format. The inference service streams another format and does not prove that.
- Open, by Ver's caveat: a realm can print very much. `realm-contract.md` as this plan revises it wants a stream for whatever is above 1 MiB. Two bounds are needed: how much the Runner keeps for a run, and how much one answer returns.
- Ver on 2026-11-20: the Runner keeps the end and drops the start, with one fixed limit, and an answer says how much was dropped. Proposed for the limit: 64 MiB, the figure that Rex keeps for a pane. Not known: whether podman's file log driver can keep the end by itself.

How the Runner gets the output is open. Read in the code and the units on `main`:

- A run's output is in the user's journal, under `CONTAINER_NAME=sealab-run-<id>`, because podman's log driver puts it there. `demo/burial.sh` and `README.md` read it there.
- The Runner is a container with no network. It mounts its own socket directory, the realm directories and the user's D-Bus socket. The journal is not on D-Bus, so the Runner as built cannot read it.
- podman removes a run's container at its end, so `podman logs` has nothing to read after the end.

Two ways, neither tested:

- **The Runner reads the journal.** Its unit mounts the journal's directory read-only, and its image holds a reader. No run changes. The Runner can then read every line of the user's journal, the Linker's log included, and journald's own limits decide what is kept.
- **A file for each run.** The Runner starts a run with podman's file log driver, a path below a directory that only the Runner mounts, and a size limit. The Runner reads the file and removes it when the run is cleared. The Runner sees the output of runs and nothing else. The journal then no longer holds a run's output, so Burial's demo and `README.md` change.

### The event log in the service framework

Handed by Burial, item 3. Open.

- The log, the cursor and the scope filter are in `internal/runner` alone. A second service that offers a call that waits would write them again.
- No part of this plan's scope has a call that waits: not the inference service, and not the toy service. A service for a run's output would be the first.
- Inferred: this question follows from "A run's output as a service" and needs no answer before it.

A related fact, read in the code on `main`: `service.Scope()` in `internal/service/scope.go` is the one function, and only `Handler()` in `internal/service/service.go` puts the scope into a call.
`Handler()` reads a whole body of at most 1 MiB. A service that streams, as the inference service must, cannot use it as built, so the service framework changes in this epoch in any case.

## Findings

Two agents ran experiments on the first host on 2026-11-20, each in its own pane.
The reports are in `../notes/cornelius-experiments/`: `harness.md` and `logfile.md`.
The planning session read both in full and repeated none of the runs.
A line here is what an agent observed, unless it says inferred.

### The harness

Claude Code 2.1.330, headless, about 70 runs against a recording stand-in, with loopback as its only network.

- **The path map works.** With a model address that has a path, the harness keeps the path and adds `/v1/messages?beta=true`. The condition in "Decisions", "A model call", is met.
- **One kind of request remains.** With `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1`, the harness sends `POST .../v1/messages?beta=true` and nothing else. `count_tokens` and `GET /v1/models` appeared in no run. The inference service thus needs one endpoint.
- **The wire is plain.** HTTP/1.1, one kept connection for a run, a `Content-Length` on every body, no upgrade, no `Expect`, and no compressed body.
- **A body.** About 48 KB on the first turn with the default tools. The largest body in the experiment was 748 KB. That a long session passes 1 MiB is inferred, and no run showed it.
- **The harness can speak to a unix socket by itself,** with `ANTHROPIC_UNIX_SOCKET`. It then sends no `HEAD /api/hello`. Its path still has more than two segments, so it cannot call a realm socket directly while rule 4 stays. The wrapper keeps the path map and needs no loopback port.
- **A failed stream is asked again without a stream.** The harness repeats the call with `stream:false` and expects one JSON message. A pass-through serves both. A variable turns the second call off.
- **Retries are long by default.** A 401, a 429 and a cut connection are each tried 11 times over about 3 minutes. `CLAUDE_CODE_MAX_RETRIES` bounds this.
- **A realm without the grant fails fast.** sealab's `not_found` gives two requests, the text "There's an issue with the selected model", and exit status 1.
- **What a run prints.** Standard output is the final text and nothing else, with status 0. An error text also goes to standard output, with status 1. The result of a run is therefore the text and the status together.
- **Standard input.** A run returns at once when its input is closed or is `/dev/null`. An open pipe costs 3 seconds and a warning.
- **A command with nobody to ask.** `--allowedTools "Bash(sealab:*)"` with `--permission-mode dontAsk` runs `sealab api list` and refuses everything else, also a `sealab` command joined to another. A refusal goes to the model as a tool error, and no run waited. `--dangerously-skip-permissions` runs everything, and it refuses to start as root unless `IS_SANDBOX=1` is set.
- **The system prompt.** `--append-system-prompt` puts a sentence into every request.
- **The home.** A run works from an empty home and from a read-only home. Into a writable home it writes its transcript, of about 148 KB.

### A file for each run

podman 5.7.0, with flags as the Runner sets them and the file log driver.

- **The file stays,** complete, after podman removes the container, after a forced removal, and after a kill.
- **The size limit wipes the file.** When a write would pass the limit, the file is emptied and begun again. It then holds between almost nothing and the limit. podman cannot keep the end by itself, and a wipe cannot be seen afterward.
- **The format.** Each line carries a time, the stream, and a flag for a part of a line. A reader unwraps it and gets the exact bytes back. The order between the two streams is not reliable.
- **The Runner can read it.** The file has mode 0640 and belongs to the host user. A container started as the Runner's own reads it.
- **Output arrives as the program prints it.**
- **The journal drops lines.** For 200 MiB of output, journald kept about 150 thousand of 2.3 million lines, at 20 times the CPU cost of the file driver. The journal was never a sound record of a run.
- **Another way exists:** the log driver `passthrough` hands the output to the unit as plain bytes, with no limit.

Planning first proposed that the Runner follows each run's file and keeps the end itself. "Review", finding 5, withdrew that.
How the Runner keeps the end of a long output was open until the experiment under "A collector".

### A collector

The report is `../notes/cornelius-experiments/collector.md`. An Opus agent ran it on 2026-11-21, on podman 5.7.0, conmon 2.1.13 and systemd 259. All of it is observed unless marked.

- **`passthrough` works with the Runner's flags.** The unit becomes active and ends as before, with the same result and the same exit status. The program's own processes hold the unit's standard output.
- **A socket that a collector listens on does not meet the need.** The bytes are exact and the cost is low. But when the collector dies, the run is killed by `SIGPIPE` or loses its output in silence, and systemd never connects again. The Runner may restart at any time, and a run must survive that.
- **A file that systemd appends to meets the need.** The unit has `StandardOutput=append:FILE`, and a collector frees the start of the file with `FALLOC_FL_PUNCH_HOLE`. The size of the file is the count of all bytes, and the end is read from the file. A collector that was killed for 3 seconds and started again lost nothing, and the run was not touched.
- **When the unit is inactive, the file is final.** Inferred from the cgroup rule: every writer is dead. A socket needs more care, and a reader of one can miss the end.
- **The file must be on a disk.** On a tmpfs, the file is charged to the run's memory limit, and a run of 64 MiB was killed at 59 MB of output.
- **The disk use grows while no collector runs.** 6.9 MB in 3 seconds for a fast writer. With a collector every 50 ms, 200 MiB of output held at most 14 MB on disk.
- **What the unit's stop commands print lands in the same file.** A `systemctl stop` added a warning of podman's and the container's name to the output.
- **Nothing of the output reaches the journal,** and `podman logs` refuses.
- Not determined: whether the file system that the Runner will use can punch a hole. ext4 and tmpfs were tested.

The lead decided for the build, on 2026-11-21 and for Ver to confirm: part 2 uses the file that systemd appends to, in a directory on a disk that the Runner's unit mounts, with standard output and standard error in one file in the order of the writes.

### Review

A Codex session reviewed this plan, the draft of `realm-contract.md` and the code on `main`, read-only, on 2026-11-21.
Its report is `../notes/cornelius-experiments/review.md`. Planning read it in full and checked findings 3, 4 and 6 against the code and against Burial's reports. They hold.
Planning accepts all ten findings. What each changes:

1. **The bound on connections does not bound the Linker's load.** One `GET /` fetches from every held service at once and holds each description. The build budgets those fetches and the descriptors of the whole Linker, not two for each connection.
2. **"Headers unchanged" was wrong.** The draft of the contract now says: new framing on each hop, no hop-by-hop header, no trailer, no `1xx`, and a redirect from a service becomes `unavailable`. The `sealab` client must also follow no redirect, and today `doContext()` in `internal/cli/client.go` follows them.
3. **The Runner cannot say "killed at the memory limit" from systemd.** `../notes/burial-experiments/slices.md` observed it: the kernel kills one process, and the unit fails with `Result=exit-code` and status 137, or stays active when the process was not the container's first. Planning had that report and missed it. Ver on 2026-11-21: the reason has two values in this epoch, and "Decisions", "The reason for an end", says so.
   A stop can be told: the Runner marks every live run below a slice before it stops the slice, and a run that had ended before the stop keeps its own reason.
4. **`sealab run --wait` reads the output of a run that is already cleared.** A run without `keep` is cleared at its end. To run a tool, the verb sets `keep`, waits, reads the output, and then stops the run. The build defines what happens when the verb is interrupted between these steps.
5. **Following a file that podman wipes cannot keep the end.** A wipe and a regrowth between two reads hide the loss. The proposal under "A file for each run" is withdrawn. The review points to the log driver `passthrough` with a collector that counts bytes and keeps the end. No run has shown that arrangement, and it needs an experiment.
6. **The output endpoint has no form on the wire.** A run prints arbitrary bytes on two streams with no reliable order between them, and `doContext()` holds at most 16 MiB of an answer. Proposed: the endpoint answers with the bytes of one stream, standard output unless the call asks for standard error, as a stream in the sense of the contract; `Get` says for each stream how many bytes are kept and how many were dropped; and `sealab run --wait` copies the answer to its own standard output without holding it.
7. **The limit of 1 MiB must bind every service.** The draft had it in the convention only, which freed the one service that needs it. It is now in "What a service does". A stream may have a known length, as a harness body has.
8. **The description rules were inconsistent.** The draft now ties the schema check and the MCP members to an entry that has schemas, and says that the Linker does not vouch for a description's prose. The build updates `checkDescription()`, the `about` text and the client's renderer.
9. **Some demo checks can pass without the work.** A realm's end removes the realms below it, so a `List` after the run proves nothing. "The Demo" has stronger checks.
10. **The harness experiment did not run the image or the wrapper.** "The agent's image and its run" lists what the build must add.

## Decisions

Ver accepted these on 2026-11-20, in planning, for this epoch.
No experiment has tested them. The work begins after epoch Burial is merged.

### The goal

- An agent runs in a realm. It reaches its model through inference, which is the first new host service, and it launches a realm and stops it.
- Cornelius keeps the central relay of Burial. The Linker stays in the call path, and it stays the one layer that checks and logs a call.
- A relay for each realm is for a later epoch. "For a later epoch: a relay for each realm" holds the direction and what reopens it.

### The contract

- The contract binds only what routing and logging need. The format of a body, the format of an answer, and a service's errors are that service's own matter.
- A stream is better than a large body. A service that holds a body in memory keeps the limit of 1 MiB. Whatever is larger passes as a stream that no part holds whole.
- A description stays required for every service. The schemas are optional for an endpoint in another format, and the prose of such an endpoint says which format it carries and that a client uses it through the tooling.
- The scope stays as Burial decided it.
- Ver on 2026-11-21: the Linker bounds the connections to a realm socket, for each realm, and the bound is reasonably high. A connection above it gets `unavailable`.
  Proposed for the figure: 256. With Burial's cap of 128 live realms and two descriptors for a relayed call, the worst case is about 65 thousand descriptors, so the build checks the limit of the Linker's unit.

### A model call

- The wrapper in the container maps the model's path to `POST /<service>/<endpoint>`. Rule 4 of `realm-contract.md`, "What the Linker does", stays.
- This holds on the condition that it works. A run of the harness against a recording stand-in tests it before the build.

### The inference service

- The scope of the service is a record: one line for each call, with the realm path. A budget of tokens for a realm and the realms below it is for a later epoch.
- The credential is a secret token. An instance reads it from a file of mode 0600 that its unit mounts read-only.
- The token is never in the environment, the argument list, the unit file, a log line or an error text.
- Two instances can run, each with its own token, so that realms can draw on different budgets of the provider.
- Ver on 2026-11-21: the token is an API key, for every instance. The service removes the credential that the harness sent and sets `x-api-key`.
- Ver on 2026-11-21, after the first run with a real credential: the token is an API key or a long-lived OAuth token of Claude Code, and the instance alone knows which. The caller's side stays generic: the wrapper and the harness send the same call for both. The service carries every difference; for an OAuth token it sets `Authorization: Bearer`.
- Ver on 2026-11-21: the instance infers the kind from the prefix of the credential, `sk-ant-api` for an API key and `sk-ant-oat` for an OAuth token, and from no other prefix. A setting of the instance says the kind outright.
- The inference component reaches one host, `api.anthropic.com`, and no other.

### The agent's tools

- The agent calls sealab through its shell, with the `sealab` CLI.
- MCP can be looked at again in the distant future, if it is needed.
- Ver on 2026-11-21: an agent can run arbitrary code within the confines of its container. sealab binds only its access to the outside.
  The harness therefore starts with its own permissions off, as a user that is not root. The bound is the realm: no network, no real credential, and only the granted services.

### The demo

- The demo is headless.
- The task is as "The Demo" states it. The root runs the agent as a tool, and the script checks the text that comes back. No toy service is built.
- A child that is itself an agent is a second run, after the first one passes.

### A run's output

Revised by Ver on 2026-11-20, in three steps on that day.

- A caller has two needs. To spawn is to start a realm that lives, for a loop or for side effects; it is `sealab.linker.Realm/Start`, and the caller joins it with `Wait`. To run a tool is to get an answer: what the run printed, and its exit status.
- The result of a run is what it printed. A Claude session is then a tool: the prompt goes in with the start, and the text comes back at the end.
- To run a tool is a client verb, `sealab run --wait`, over `Start`, `Wait` and one new endpoint. It is not an endpoint of its own.
- `sealab.runner.Read` offers the new endpoint, which returns what a run in the caller's scope printed. A realm that may see a run's state may see its output.
- Some realms print very much. The Runner keeps the end of what a run printed, up to one fixed limit for every run, and drops the start. An answer says how much was dropped.
- An answer above 1 MiB passes as a stream, by "The contract".

### The reason for an end

Ver accepted this on 2026-11-21, and after the review took the value for the memory limit out.

- The Runner states the reason for an end, from what it sees itself. An event of an end, and `Get`, gain one member with two values: the run ended by itself, or it was stopped.
- A kill at the memory limit has no value in this epoch. systemd does not report it, by "Review", finding 3, and the value waits for evidence that names the killed process.
- The answer does not say why a stop was asked for. That stays in the Linker's log.

### After this epoch

Revised by Ver on 2026-11-20, after the study of Rex in `../notes/rex-study.md`.

- Volumes come soon after Cornelius.
- An interactive session in a realm is not a goal. A person works in an interactive session outside sealab, and that session starts runs in realms.
- An agent may need a tool to flag that it needs a person to resolve something. Such a tool comes as a service, when the work calls for it.

## Order of work

Drafted in planning, in the form of Burial's.

1. After the merge of Burial, the lead makes the five checks of "To check after the Burial merge".
   Planning made them by reading on 2026-11-20. That section says what is settled and what a run on the host must still show.
2. Two experiments on the host, when Ver asks for them. Neither needs a sealab component.
   Both ran on 2026-11-20. "Findings" holds the results.
   A third ran on 2026-11-21: `passthrough` with a collector. "Findings", "A collector", holds its result.
   The first: a container that is started as the Runner starts one, with podman's file log driver. It tests that the file stays after podman removes the container, which end a size limit cuts, and that the Runner's container can read the file.
   The second: the harness runs against a recording stand-in.
   It needs no sealab component and no credential.
   It tests that the harness adds `/v1/messages` to a model address that has a path, which requests remain when every setting is off, that the harness speaks plain HTTP/1.1, and how the harness grants its shell the `sealab` command in a run with no terminal.
3. The contract. `realm-contract.md` is revised first, and Ver sees it before any code: what binds every service, a stream, and a description with no schema.
4. The build, one agent for each part, each in its own pane and its own jj workspace:
   1. The Linker: a body and an answer that stream, the check of a description with no schema, and the bound on connections.
   2. To run a tool: the Runner keeps the end of what a run printed, `sealab.runner.Read` gains the endpoint that returns it, and `sealab run --wait` prints it. The Runner also adds the reason for an end.
   3. The inference service: the pass-through, the token file, the record, and its units.
   4. The wrapper and the agent's image.
   5. The demo with its checks, as a script.
5. The lead verifies each part on the host before the next begins.

Ver answered on 2026-11-21 what part 3 of the build waited for: the token is an API key, and the component reaches one host. "Decisions", "The inference service", records it.
Not checked: how a rootless podman unit limits a container to one host. If it cannot do so simply, the service itself dials one fixed host and follows no redirect, which is a rule in code and not a wall.

Inferred: no part needs a new Go module. The first version built its pass-through and its wrapper from the standard library.

## Built

Each part has a prompt, a report and a review under `docs/notes/cornelius-experiments/`, by the names `build1-linker` to `build5-demo`.
An agent built each part in its own workspace, a second model reviewed it, and an agent repaired what the review found.
No real model drove an agent in the checks of parts 1 to 6. Ver's run with a real model is recorded after part 6.

- **Part 1, 2026-11-21: the Linker and the service framework carry a stream.** The Linker dials a service itself and passes the body and the answer as they arrive. `service.Stream` serves an endpoint in another format. A realm socket takes 256 connections. Every 3xx and 101 becomes `unavailable`.
  Verified by the build agents only:
  - An answer of events arrives event by event, and a body of 8 MiB passes unchanged in both directions.
  - A body that arrives in parts passes unchanged. The first build corrupted it; the review found that.
  - Every way out of a call ends it and frees its connection.
- **Part 2, 2026-11-21: to run a tool.** The Runner keeps what a run printed, in a file for each run, and keeps the last 1 MiB. `sealab.runner.Read/Output` gives the kept bytes. `Get`, `List` and the event of the end carry the reason, `self` or `stopped`. `sealab run --wait` prints what the run printed and exits with its status.
  Verified on the host by the build agents and again by the lead:
  - The output is the exact bytes that the run printed.
  - A run that prints 50 MiB gives back its last 1 MiB, and the count of dropped bytes.
  - A stop gives the reason `stopped`.
  - A run lives through a reload of systemd and a restart of the Runner, and its output is whole.
  - A run whose user is not root ends `exited`. The first build ended it `failed`; part 4 found that.
- Verified by the build agents only: the reason is decided once, for `Get`, `List` and the event; a stop admits no start below it; `run --wait` keeps the run when the copy of its output fails.
- **Part 3, 2026-11-21: the inference service.** `sealab inference` serves `sealab.inference.<instance>` with the one endpoint `Messages`. It reads the key from a file at each call, makes one connection for each call, and answers 429 itself above 64 calls, or 16 for one realm. A drop-in of systemd sets the key's path for an instance.
  Verified on the host by the lead:
  - One call with a made-up key went through the Linker and the instance to the real provider, and the provider's own 401 came back with its request id. The first try failed: the image held no certificate authorities. The unit now mounts the host's.
- Verified by the build agents only, against a stand-in: the key replaces the caller's credential; `Sealab-Realm` does not leave the host; a key file of a wider mode, a link or a file that is not regular is refused; the record line holds no key.
- **Part 4, 2026-11-21: the agent.** `sealab agent` starts the harness, serves its model address on a unix socket, and maps a model call to the inference instance that the realm holds. The image `localhost/sealab-agent:dev` holds the harness, pinned by checksum, and runs as user 1000. `demo/provider` is a stand-in for the provider that plays a script.
  Verified on the host by the build agents and again by the lead:
  - A stop of an agent's realm whose command sleeps takes 0.16 seconds. It took 15 seconds before the repair.
- Verified by the build agents only: the harness runs headless against the stand-in and makes the calls of a script; an error of sealab reaches the harness in the provider's form; a realm with no instance fails at once with a line that says so.
- **Part 5, 2026-11-21: the demo.** `demo/cornelius.sh`, in the acts 0 to 10, with the stand-in by default and with `KEY_FILE=` against the real provider.
  Verified on the host by the build agent and again by the lead:
  - With the stand-in: 123 checks, 123 ok, in 76 seconds without pauses. The host is clean after it.
  - `demo/burial.sh` still passes, 30 of 30.
- Verified by the build agents only:
  - A break of the checked thing fails 17 checks across the acts.
  - An interrupt in act 2, in act 6 and in act 8 leaves the host as it was, and a realm of another shell lives.
  - The real-key way runs to its end against the stand-in, with made-up keys.
  - A drop-in that overrides only the upstream stops the script before any model call. The first build went on and sent 23 calls to the other address; the review found that.
  - A made-up key in an agent's environment or answer shows on no line of the terminal.
  - `demo/place-key.sh` places a key with the terminal's echo off, and refuses a file that exists.
- **Part 6, 2026-11-21: an instance that holds an OAuth token.** The instance has a kind of credential, `auto`, `key` or `token`. With `auto`, the default, it reads the kind from the prefix at each call. For a token it sets `Authorization: Bearer` and adds the two beta values that the harness sends in its own token mode. The caller's side did not change.
  Verified on the host by the build agents and again by the lead: with the stand-in, 129 checks, 129 ok, with `main` as a key and `second` as a token.
- **The first run with a real model, by Ver on 2026-11-21:** `KEY_FILE=` with a long-lived OAuth token and the model `claude-sonnet-5-5`. 91 checks: 81 ok, 2 FAIL, 8 skip.
  - The provider answered 200 to the calls of every act. So the instance's headers are enough for a token; it does not change the body.
  - An agent started a realm, was refused a grant, and stopped the realm. An agent ran an agent and gave back its answer.
  - A restart of the Linker broke a model call, the harness asked again, and the answer was whole.
  - The search for the credential found it in no log, unit, process or output.
  - The 2 FAIL were faults of the demo: the model stopped its child 6 ms after the start, before it ran. The task now says to wait for the state `running`, and one check no longer needs a `running` event. That repair then ran with the stand-in.
  - Ver's second run, after that repair: 91 checks, 83 ok, 0 FAIL, 8 skip. Each skip needs the stand-in's record or a second credential.
- **Not verified:**
  - An API key against the real provider. The real run used a token.
  - Act 6 with two real credentials.
  - What the harness does with the provider's real limits and errors other than a 401.
- **The lead decided for the build, for Ver to confirm:**
  - The output is one stream, standard output and standard error together, in the order that they arrived. "Review", finding 6, proposed one for each.
  - The Runner keeps 1 MiB (`--output-limit`). The count of dropped bytes travels in the header `Output-Dropped`.
  - A realm socket takes 256 connections (`--max-connections`).
  - The inference service does not search an answer for the key. It trusts the provider not to send a credential back. The first build searched; the review showed that the search leaked by its timing and was not complete.
  - The bounds of 64 calls and 16 for one realm, and one connection for each call.
  - The limit of an instance to one host is a rule in its code. The network of its unit is not limited to that host.
  - A drop-in of systemd names the key's path, the upstream and the file of certificate authorities.
  - Three sentences of `docs/realm-contract.md`, on a connection above the bound and on a body that is left unread.
- **Open after the build:**
  - `sealab run --wait` and `sealab wait` end with an error when the Linker restarts during their `Wait`, and leave a kept run. Part 5 found this. The demo works around it.
  - The Runner's tests with podman make units beside those of the installed Runner. They must not run while realms of the installed system live.
  - A stop of the Linker waits up to 10 seconds for the calls on the root's socket, then closes every realm socket at once. A model call under way breaks, and the harness asks again.
  - What a realm's own run can expect when a run below it meets the memory limit. The kernel may kill a second process of the slice.
  - Whether a stop gives a run the 10 seconds of grace when its first process ignores the signal.
  - `streamWriter` offers no deadline. The inference service has two waits that a deadline would bound.
  - A description may name no other service. So `Output` cannot say that only `keep` lets a parent read after the end.
  - A run that is stopped while it starts gets the end event `exited` with the reason `stopped` and no exit status, though it never ran. Seen in Ver's real run; not examined.
  - A sentence proposed for "Decisions", "The reason for an end": the first of the event of the end and an answer of `Get` or `List` decides the reason, and it does not change after.

## What Cornelius leaves

Ver closed the epoch on 2026-11-21.
The goal is met: a real model ran as an agent in a realm, reached its model through the inference service, and used `sealab` to start a realm and stop it.
`KEY_FILE=/path ./demo/cornelius.sh` passed with a real credential: 91 checks, 83 ok, 0 FAIL, 8 skip.
"Built" holds what was verified, the lead's decisions that Ver has not yet confirmed, and the open points.

### Known gaps

- **One output stream.** A run's standard output and standard error are kept together. Ver leans toward two channels, each with its own bound, and one `Output` endpoint that takes the channel. The order between the channels is then lost. It does not alter the demo, so it waits.
- **`sealab run --wait` and `sealab wait` do not survive a restart of the Linker.**
- **No eager check of a credential.** The lead proposed an endpoint `Check` on an inference instance. Ver has not ruled.
- **An instance does not limit the model that a caller names, nor a realm's spend.** A grant picks an instance, which is one credential and one upstream.
- **Not run:** an API key against the real provider, and act 6 with two real credentials.

### The debt of the CLI

Ver on 2026-11-21: the CLI is a very public API, and it must not grow a subcommand without intentional planning.
Cornelius added `sealab inference` and `sealab agent` by delegation, with no design of the surface.

- Of the eight commands, five are not for a user: `runner`, `linker`, `inference` and `agent` are parts of the system that share the binary and its help text.
- Ver expects one command for the server components, `sealab server` or `sealabd`, and no command for each kind of service.
- Ver is wary of configuration that is fixed in flags. Today the same facts are spread over flags, variables of a unit, drop-ins of systemd, the services file and constants in the code.
- The help text has drifted already: `sealab --help` does not list `--kind`.

### The next task: the interface, and first its data model

Ver on 2026-11-21: the next task is the cleanup of the interface between the system and the user, and it starts as a detour through the data model.
A dedicated inference command is not extensible.
Ver takes these findings to a new session.

What the lead found, as material for that session.
None of it is decided.

- **The facts that are configured today, and where each lives:**
  - Which host services exist and each one's socket: the services file, and again in each unit's `Exec` line.
  - What the root holds: the services file, `root`.
  - An inference instance's name: the instance name of its unit.
  - Its upstream, its credential's path and kind, and its certificate authorities: four variables of the unit, changed by a drop-in.
  - Its bounds on calls: flags with defaults.
  - Its path, endpoint name, headers and beta values: constants in the code.
  - The Runner's output directory and limit, and the Linker's directories and caps: flags in the units.
  - A realm's image, arguments, services, labels, limits and `keep`: the body of `Realm/Start`. This is the one fact with a schema and one home.
  - An agent's harness, model and retries: flags of `sealab agent` and constants in the wrapper.
- **Three kinds of thing hide in that list:** what exists once on a host, what an operator makes several of, and what a caller makes at run time. They have different owners and lifetimes.
- **Three kinds of user:** an agent in a realm, a person at the root, and an operator who installs the system and places credentials. Only the first two have an API. The operator edits files and restarts units.
- **A hypothesis:** most of the inference service is not about models. It is one upstream host, one credential, a rule for the header, one path, bounds, and a record line with the realm path. "Inference" may be one configuration of a general host service.
- **Codex confirms the general part and strains the rest.** `docs/notes/cornelius-experiments/codex.md` records an experiment with Codex 0.171.0. It speaks the Responses API only, at `<base>/responses`. It needs TCP and cannot use a unix socket. A custom provider sends no credential and tries no WebSocket. The model's name travels in a header too. By default it retries without end when its address does not answer. Ver: Codex uses an API key for now.
  - An endpoint named `Messages` is Anthropic's. With two providers, a harness must learn which instance speaks its protocol, and a description says nothing of that today.
  - `sealab agent` is an adapter for one harness: its flags, its socket variable, its paths and its error format.
- **A first question that the lead put, and Ver did not answer:** does the model describe a host service fully, so that the system can start it, or does a service only register its name, its socket and who may hold it? The lead recommends the second as the base.
- **A first rule that the lead proposed, and Ver did not rule on:** the public CLI is what a person or an agent types against a realm socket, and nothing else.

What does not change, by everything that Cornelius built: the Linker, realms, scope, the grant and its attenuation, and "to run a tool".
None of them knows what inference is.

## For a later epoch: a relay for each realm

Planning on 2026-11-20 worked this direction out and then set it down.
Burial's central relay is far simpler, and nothing in the documents needs the split now.
No experiment tested any of it.

### The direction

- **The edge.**
  Each realm has one relay, and a relay is one process.
  It serves the realm socket, applies the rules of `realm-contract.md`, "What the Linker does", and writes the log line.
  Every call of a realm passes through that realm's relay, once.
- **The call.**
  From the relay, a call goes straight to the service, on an endpoint that the service bound to the realm's scope.
  No parent's process and no Linker carries a call.
- **The setup.**
  The Linker becomes a policy engine, as Fuchsia's component manager is, and leaves the call path.
  It decides what a realm holds, and it has each service bind the endpoints.
  `sealab.linker.Realm` is one more service, which the Linker serves on endpoints that are bound to a scope.
- **The client.**
  A client keeps one realm socket, and sees nothing new.
- **The records.**
  They stay in one process, the Linker.

### What it gains, and what Burial has

| Gain | What Burial has |
| --- | --- |
| A defect in the part that reads a client's bytes costs one realm | The Runner's `Start` takes no mount, so a defect in the Linker does not reach the host user. It can still pose as any realm. |
| Calls go on while the Linker is down | Autechre measured a restart: about four failed calls in 3 seconds. |
| One realm's flood does not slow the others | Nothing. A bound on connections for each realm, inside the Linker, gives most of it. |
| The scope is stated once, at setup | The Linker states it on each call. |
| One layer that checks and logs | The Linker is that layer. |

The cost: one process for each realm, a private contract between the Linker and each service, state in each service that a restart must restore, and a lifecycle for the relays.

Burial, "Data plane and control", says that the first service that streams and the first untrusted service will force the split.
Planning doubts both. A stream passes through the central relay, by Burial's own findings. An untrusted service listens where only the Linker reaches it, and it can state nothing; this is inferred and not tested.

### Reopen when

- A defect of the Linker crosses realms.
- One realm's load slows the others, and a bound in the Linker does not cure it.
- A service has calls that must not depend on the Linker.

### Set aside

Each line says why it lost.

- **A directory of sockets for the client, one for each service.**
  With one relay process behind them, several sockets enforce nothing that one socket does not.
- **A relay that is not needed for a call.**
  A client that reaches a service directly passes the log.
- **A call through each parent's process, up to the root.**
  It needs only the realm socket, and each parent adds its child's id to `Sealab-Realm`.
  A call at depth 16 then makes 16 hops and needs every parent's process.
  Ver: a call must be checked and logged once, at the edge.
- **A socket that the root makes for each relay.**
  The root is then a second proxy on every call.
- **The Linker accepts each connection and passes it to the service.**
  A service then holds no state for a realm, but the Linker is in every connection.
- **The relay inside the realm's slice.**
  The child's budget then pays for a platform concern, as a sidecar does, and the child's limit can kill its own relay.
  The leaning, not accepted: the platform pays, as it does for the Linker, with one relay unit for each realm outside the realm tree.

Not foreclosed: a realm that serves a service of its own to the realms below it.
Ver's words: a `sealabd` at every scope, with its own relays and local services.

### Questions that the split would open

- What a relay is on the host, and who starts it. It needs a second mount, the directory of endpoints.
- The private contract between the Linker and a service: bind an endpoint to a scope, and unbind it. How a service exports what it offers, and whether this is the service registry.
- Who makes the sockets. Proposed in Burial: the Linker makes each listening socket and passes the open listener to the service. The contract must then carry an open file.
- The layout on the host. Proposed: flat directories named by the id.
- The kernel as a witness. A service can learn its peer's cgroup from the socket.

## sealabd and host services

<!-- The process name. The Runner as one of several host services. Untrusted services. -->

## To check after the Burial merge

The plan depends on how Burial turns out in the build in these places.
Planning went through them on 2026-11-20, after the merge, against `2026-11-20-burial.md`, "Built", and the code on `main`.
Planning ran nothing on the host. "Read" means read in the code.

1. **The relay and a stream.**
   The timeouts of the built Linker, and what it does with a body above 1 MiB and with a response that streams for minutes.
   - Settled, read: Burial did not change this part. `internal/linker/realm.go` has `readTimeout` of one minute, `idleTimeout` of two minutes, no write timeout, and a relay that flushes at once. The Linker limits no body. `maxBody` in `internal/service/service.go` is the limit of 1 MiB, in the service framework.
   - Settled, verified by Burial's build agent only: a call held for 60 seconds through a realm socket answers cleanly.
   - Open: no run has sent a body above 1 MiB through the Linker, or held a response that streams for minutes. A request body that takes longer than one minute to arrive is cut by `readTimeout`.
2. **The one function.**
   Each service handler takes the scope from that function. The inference service will use the same one.
   - Settled, read: the function is `service.Scope()`, and every handler of the Runner calls it.
   - Open: only `Handler()` sets the scope, and it reads a whole body of at most 1 MiB. The inference service needs a second way into the framework that sets the scope and passes a body as a stream.
3. **The caps.**
   The cap on live realms and on starts in flight, as built. An agent that starts realms meets them first.
   - Settled, by "Built": 128 live realms and 8 starts in flight by default, and the caps refuse a start. A kept run counts toward the cap until its parent stops it.
   - Open, by "Built": a refusal at the cap tells a realm that the host holds realms outside its scope. The demo stays far below both caps.
   - Not read: which error an agent sees at a cap.
4. **The call that waits.**
   What a parent learns when an agent's run ends.
   - Settled, verified by Burial's lead: a parent inside a run learns from `sealab.runner.Read/Wait` that its child started and how it ended, with the state and the exit status. `sealab run --wait` exits with the run's status. A kept run is found by `sealab wait` after its end.
   - Open: the reason for an end, and what the run printed. See "The reason for an end" and "A run's output as a service".
   - Open, by "Built": for a clean exit of a kept run, `Get` shows no `exit_code`, and a `Stop` of a kept ended run makes no event.
5. **The modes.**
   Whether a run whose image sets a user connects to its realm socket on the host.
   - Settled, verified by Burial's lead: a run from an image that sets user 1000 lists its scope. The modes are 700, 711 and 666.
