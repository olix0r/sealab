# Layout, build and test

## Layout

The module is `tangled.org/olix0r.net/sealab`.
Another module can import `service` and `service/servicetest` alone (see `docs/reference/services.md`, "A service in Go").

- `cmd/sealab`: the binary `sealab`. It is the Runner, the Linker and the command line. Under the name `git-remote-sealab` it is git's helper (see `docs/reference/git.md`, "The git service"), under the name `sealab-proxy` it is the entry wrapper of a task's container (see `docs/reference/agents.md`, "The proxy"), and under `claude`, `codex`, `agy` and `sealab-claude-inbox` it is the front of a harness or the command of its hooks (see `docs/reference/agents.md`, "The fronts").
- `cmd/sealab-svc-anthropic`: the binary of the inference service for one provider, Anthropic (see `docs/reference/inference.md`, "The inference service").
- `cmd/sealab-svc-openai`: the binary of the inference service for another provider, OpenAI (see `docs/reference/inference.md`, "The OpenAI service").
- `cmd/sealab-svc-antigravity`: the binary of the inference service for the Antigravity CLI, which holds the login of an account (see `docs/reference/inference.md`, "The Antigravity service").
- `cmd/sealab-svc-jev`: the binary of the inference service for TypeSafe's Jev (see `docs/reference/inference.md`, "The Jev service").
- `cmd/sealab-svc-tinker`: the binary of the inference service for Thinking Machines' Tinker, a training API (see `docs/reference/inference.md`, "The Tinker service").
- `cmd/sealab-svc-llama`: the binary of the inference service for a llama.cpp server, which it runs as its child or finds on a unix socket of the host, and which holds no key (see `docs/reference/inference.md`, "The llama service").
- `cmd/sealab-svc-git`: the binary of the git service (see `docs/reference/git.md`, "The git service").
- `cmd/sealab-svc-telemetry`: the binary of the telemetry service (see `docs/reference/telemetry.md`, "The telemetry service").
- `internal/cli`: the command line, the commands that run the Runner and the Linker, and the entry of the proxy.
  `help.go` holds the verb texts and builds the top help, `nounHelp` in `nouns.go` builds noun help, and `skillHelp` in `skill.go` gives the skill help.
  `skill.go` holds the guide of an agent and the harness's skill.
  `TestTheGuideKeepsItsSizes` holds the budgets of the guide, and `TestTheCoreKeepsItsRequestsItsTrapsAndItsPointers` holds the core's nine requests.
  `TestNoGuideTextRepeatsTenWordsOfAHelp` checks the core and each topic against the help texts.
  The verbs of `realm`, `task`, `daemon` and `volume` call `/sys/realm`, `/sys/task` (the verbs of `task` and of `daemon`) and `/sys/volume`; the verbs of `service` know no service, and render what a realm's socket describes; the verbs of `view` find a task by `/sys/task`, a realm by `/sys/realm`, or a trace or a span by the read service, and start the view of `internal/top`, or with `--open` run `rex`.
- `internal/linker`: serves a realm's socket and forwards a request only to a service that one of the realm's names reaches.
  `daemon.go` holds the daemon: its six endpoints of `/sys/task` and the loop that starts the next task when the last has ended (see `docs/reference/tasks.md`, "A daemon").
- `internal/paths`: the rule that resolves a path in a tree of realms, as a function of plain data. `internal/linker` resolves each service name of a realm with it.
- `internal/cron`: the cron expression of a daemon, which `internal/linker` reads.
- `internal/host`: what sealab knows of the host's services: the rule of a service's name, the directory where the Linker finds each service by its socket, and the Quadlet unit that `sealab host unit` prints.
- `internal/find`: finds a service of the system for the command line, `sealab top` and the proxy: by its path when the path describes the client's protocol, and else by its name.
- `internal/find/findtest`: a stand-in for the Linker for tests, which serves the paths, the names, or the names with another protocol at each path.
- `internal/runner`: starts and lists tasks as transient user units, over D-Bus, and learns of their ends from systemd's signals.
  It makes the slice of a realm with no task, a slice with no unit.
  It keeps the first bytes of each task's standard output in a file, and starts a logger for each task, a second unit that copies the task's standard error to the journal, where `Output` reads the end of the log.
  It asks podman for the volumes that the label `sealab.volume` marks, makes and removes a volume that a realm owns in that realm's scope, mounts each volume of a task at its path (see `docs/reference/volumes.md`, "Volumes"), and checks that a working directory in a volume is a directory there (see `docs/reference/realms.md`, "A realm's working directory").
  Each task is in a slice of its own, below the slice of the realm that it runs in, and every call acts on the caller's realm and the realms below it.
- `internal/inference`: the part of the inference service that does not depend on the provider: the pass-through of each endpoint of a provider to one origin for each kind of credential, the removal of the caller's credentials, the bounds on calls at once, the reader of the count of tokens, the record of a call and the use of the key file.
- `internal/inference/anthropic`: what is Anthropic's: the origin and the path of the Messages API, the header of an API key and of a token, the betas of a token, the prefixes of the setting `auto`, the error format and the texts of the description.
- `internal/inference/openai`: what is OpenAI's: the origin and the path of the Responses API, the bearer header of an API key, the origin, the path and the headers of an account login, the stale test of its token, the error format and the texts of the description.
- `internal/inference/jev`: what is TypeSafe's: the origin, the one path, the bearer header of the key and the form of the service's own errors.
- `internal/inference/tinker`: what is Thinking Machines': the origin, the base path and the twenty-one calls, the JWT that the service gets for its key and renews, the JWT that it gives a task, the stale test of a 401 and the form of the service's own errors.
- `internal/inference/antigravity`: what is the Antigravity CLI's backend's: the origin, the five paths and the rule of the query of each, the bearer header of the login's token, the stale test of its expiry, Google's error format and the texts of the description.
- `internal/inference/llama`: what is the llama.cpp server's: the origin that no call leaves the host for, the dial of its unix socket, no rule of a credential, the endpoint `Decide` and the texts of the description.
- `internal/gitservice`: the git service and git's helper for a remote `sealab::NAME`, and the bodies and the bundles that the two share.
- `internal/hop`: the headers of one hop of HTTP/1.1, which the Linker and the inference service remove, and the record of the head of an answer that finds the headers a `Connection` header names.
- `internal/proxy`: the proxy, `sealab-proxy`, which serves a local address for each kind of provider that the realm holds, passes its calls to the realm's name, and runs one command (see `docs/reference/agents.md`, "The proxy").
- `internal/inbox`: the inbox of a task, a queue of messages under a served name and a local address, which the front of `claude` serves (see `docs/reference/agents.md`, "The inbox").
- `internal/front`: the fronts of the harnesses, one entry of a table for each, and the command of the hooks of Claude Code (see `docs/reference/agents.md`, "The fronts").
- `internal/telemetry`: the telemetry service: the three endpoints that take OTLP as JSON and as protobuf, the stamp of where an export came from, the store that keeps the exports, the model calls and the spans, the pass to a next receiver, and the read service with `Usage`, `Trace` and `Follow`.
  It needs cgo, for SQLite.
- `internal/telemetry/otlp`: the name of the protocol of OTLP over HTTP and its three signals, for a package that names them and holds no store, as the proxy does.
- `internal/telemetry/readapi`: the name of the read service's protocol and the input and the answer of `Usage` and of `Trace`, for a reader that holds no store.
- `internal/top`: the tree `sealab top`, and the views of a task, of a realm, of a service, of the host, of a trace, of a span, of an output and of the usage, which draw the spans of a trace, of a task or of a realm as one tree and share the detail of a span, and which open each other through one place, `nav.go`, in a pane of Rex or in place of themselves.
- `internal/rex`: the calls of the program `rex` that open the view of a task, of a realm, of a service, of the host, of the usage, of a trace, of a span or of an output in a pane of Rex, give a pane the focus, and close a pane.
- `internal/rex/rextest`: a stand-in for `rex` for tests, a program that records its arguments.
- `service`: the HTTP handler, the error type and the caller's scope that every service shares, and the reading of a key file with the checks of its modes.
  `service.FactsOf(ctx).Add(key, value)` states a fact of a call, which `Handler` sends in the trailer `Sealab-Facts`.
  `service.ReadFacts` reads that trailer, for the Linker.
  `service.Scope` is the one place where a service learns its caller.
  `service.TraceHeader` names the trace context of a call, which the Linker sets on each request that it forwards, and `service.ParseTraceParent` reads it for a service's own line of the call.
  `service.Typed` makes an endpoint in the convention of sealab's own services, and `service.Stream` makes an endpoint in another format (see `docs/reference/services.md`, "A stream").
  `service.ServeUnix` serves the handler on a unix socket, and `service.Stopping` tells a stream that the service stops.
  `service.ServeNamed` serves an `http.Server` at `NAME.sock` in `/run/sealab/serve`, as a server task does, with mode 0666 and the same stop.
  `service.ListenNamed` gives the listener of such a socket alone, for a program that must know when the socket is ready.
- `service/servicetest`: checks a service's description, and calls a service on a socket as the Linker does.
- `images/sealab/Containerfile`: the image of the Linker and the Runner.
- `images/svc-anthropic/Containerfile`: the image of the inference service, the binary `sealab-svc-anthropic` and the certificate authorities on `scratch`.
- `images/svc-openai/Containerfile`: the image of the OpenAI inference service, the binary `sealab-svc-openai` and the certificate authorities on `scratch`.
- `images/svc-antigravity/Containerfile`: the image of the Antigravity inference service, the binary `sealab-svc-antigravity` and the certificate authorities on `scratch`.
- `images/svc-jev/Containerfile`: the image of the Jev inference service, the binary `sealab-svc-jev` and the certificate authorities on `scratch`.
- `images/svc-tinker/Containerfile`: the image of the Tinker inference service, the binary `sealab-svc-tinker` and the certificate authorities on `scratch`.
- `images/tinker/Containerfile`: the image of a task that trains and samples with Thinking Machines' Python SDK: the stage `lower` of the base image, with a venv at `/opt/tinker` that holds the locked list `images/tinker/requirements.txt` (tinker, tml-renderers and torch for the CPU, with their hashes), and the binary of the base image above it; and `images/tinker/image_test.go`, which reads both (see `docs/reference/inference.md`, "The Tinker service").
- `images/svc-llama/Containerfile`: the image of the llama service: llama.cpp's server, built with CUDA in a first stage, and the binary `sealab-svc-llama`, on Ubuntu 26.04.
- `images/svc-git/Containerfile`: the image of the git service: the binary `sealab-svc-git`, git and the client of SSH.
- `images/svc-telemetry/Containerfile`: the image of the telemetry service, the binary `sealab-svc-telemetry` on `scratch`.
- `bridge/`: the program `sealab-bridge`, a Rust package with its own `Cargo.lock`, which `go build ./...` and `go test ./...` do not see (see "The bridge" and `docs/reference/bridge.md`, "A bridge"); `bridge/try.sh` runs both ends between two realms.
- `images/bridge/Containerfile`: the image of a bridge, the binary `sealab-bridge` on `scratch`.
- `images/base/Containerfile`: the base image: the `sealab` binary with its names `sealab-proxy` and `git-remote-sealab`, a shell, `curl`, `jq`, `python3` and the module `sealab` for it; and its stage `lower`, the base image without the binary.
- `images/base/sealab.py`: the module `sealab` for Python (see `docs/reference/agents.md`, "The module `sealab` for Python"), and `images/base/module_test.go`, `images/base/trace_test.go`, `images/base/stream_test.go` and `images/base/serve_test.go`, its tests, and `images/base/changes_test.go`, which reads the stream of a stand-in through the package `service` and the module.
- `images/agent/Containerfile`: layers on the stage `lower` of a base image with Claude Code, the Codex CLI and the Antigravity CLI, their names as links to the binary `sealab`, the binary and the skill (see `docs/reference/agents.md`, "The agent image").
- `images/agent/sealab-agy-login`: the program that makes and renews the login of `agy`; and the tests of the directory, which run it with a stand-in `agy`, read the Containerfile, read the two units of the renewal and run the built image (see `docs/reference/inference.md`, "The Antigravity service").
- `images/work/Containerfile`: the image for the work, the base image with git, patch, jj, Go, a C compiler and sealab's modules (see `docs/reference/agents.md`, "The image for the work"); and its stage `lower`, the image for the work without the binary.
- `brand`: the mark, its film and its lockups: the grids, the letters, the colors and the geometry as JSON, the generator, in Python, that writes `brand/out` from them, and a player for a terminal (see `brand/README.md`).
- `demo/provider`: a stand-in for the provider, a tool of the demo and not of the product.
- `demo/demo.sh`: the demo of the system as it is, from an empty host to one removed realm (see `docs/reference/demo.md`, "The demo").
- `demo/ectoslavia.sh`: the demo of a realm that persists across a simulated reboot of the host, with its volumes and its environment (see `docs/reference/volumes.md`, "Volumes" and `docs/reference/tasks.md`, "A reboot").
- `demo/place-key.sh`: places a key file for the inference service, and never shows the key.
- `gomod/fill.sh`: fills a Go module proxy for a realm, on the host, with the network (see `docs/reference/agents.md`, "Go modules for a realm"), and `gomod/fill_test.go`, its tests.
- `units/`: the Quadlet units of the Runner and the Linker, two examples of a volume (see `docs/reference/volumes.md`, "Volumes"), and the unit and the timer that renew the login of `agy` (see `docs/reference/inference.md`, "The Antigravity service"). `sealab host unit` prints the unit of each service of the host.
- `flake.nix` and `flake.lock`: the packages for Nix, which are the binary `sealab` with the link `git-remote-sealab`, the binary `sealab-bridge`, and eleven images (see "A build with Nix").
- `nix/packages.nix`: the packages of the flake.
- `nix/home-manager.nix`: the module of home-manager that installs sealab for one user, and places the skill of an agent of the host.
- `nix/nixos.nix`: the module of NixOS that installs sealab for one account of the system.
- `nix/options.nix`: the options of both modules, with the description of the root.
- `nix/units.nix`: the unit files and the script that both modules place.
- `nix/switch.sh`: the functions that the script runs.
- `nix/switch-test.sh`: a test of the queue of those functions, with no Linker.
- `nix/fragments.nix`: values for the two modules that state one service each.
- `nix/nixos-test.nix`: a test that boots NixOS with each module (see "A build with Nix").
- `default.nix`: the packages and the two modules for a configuration with no flake, from the same files.

## Build and test

```
go build ./...
go test -race ./...
```

`go test -race` needs cgo, so it needs a C compiler: with `CGO_ENABLED=0`, which is the default on a host with no C compiler, it fails with "-race requires cgo".

The tests of the Runner start real units of systemd and real containers, each test under names of its own (`sealabtest` and 12 random hex digits) that no installed Runner and no other run of the tests uses, and each test stops and removes what it made, by its exact name, also when it fails: so they run while the installed system runs, and beside each other.
They need the systemd user manager on the session bus and rootless podman with the image `docker.io/library/ubuntu:24.04`, and `localhost/sealab-nonroot:dev` for a task whose user is not root; a test whose need is missing skips.
The image `localhost/sealab-nonroot:dev` is `quay.io/podman/stable` with `USER 1000`: build it with `podman build -t localhost/sealab-nonroot:dev -` from the two lines `FROM quay.io/podman/stable` and `USER 1000` on standard input.

The property test of the realm tree, `TestTheLinkerAgreesWithTheModelOfTheTree` in `internal/linker`, draws sequences of calls of the host from a seed and compares the Linker with the model of `tree_model_test.go` after each step.
`go test` runs 300 sequences, or 30 with `-race`.
`SEALAB_TREE_SEQUENCES=20000` sets the number of sequences for a long run, and `SEALAB_TREE_FROM` sets the first seed (1 by default).
A failure names its seed, cuts the sequence down to the steps that it needs, and prints them as Go source.
`SEALAB_TREE_SEED=N` runs the one seed N and logs its sequence, and `SEALAB_TREE_NOSHRINK=1` prints the failure with no cut-down.
Give the long run a timeout of its own, because `go test` stops a test binary after 10 minutes: for example `SEALAB_TREE_SEQUENCES=20000 go test -timeout 60m -run TestTheLinkerAgreesWithTheModelOfTheTree -count=1 ./internal/linker/`.

The property test of names, `TestTheLinkerAgreesWithTheModelOfNames` in `internal/linker`, draws sequences of 10 to 40 operations on realms, binds, daemons that serve and restarts, and compares the Linker with the model of `propnames_model_test.go` after each operation.
The model also says which path of the caller each server receives.
`go test` runs 50 cases, and `SEALAB_PROP_CASES` sets the number for a long run.
A failure prints its seed and the operations that ran, and `SEALAB_PROP_SEED=N` runs the one case of the seed N.

The property test of the open calls into servers, `TestTheCountOfOpenCallsIntoServersAgreesWithTheModel` in `internal/linker`, draws a sequence of calls, cancels, releases, daemon stops and realm removals from a seed.
It compares the Linker's count of open calls for each served name and each counted realm with a model after each step, and with zero at the end.
`go test` runs 50 cases.
`SEALAB_PROP_CASES` sets the number of cases, and `SEALAB_PROP_FROM` sets the first seed (1 by default).
A failure names its seed and the operations up to the failing step, and `SEALAB_PROP_SEED=N` runs the one seed N.

The property test of serve, `TestServeAndItsSocketsHoldAcrossTheLifeOfADaemon` in `internal/linker`, draws a sequence of daemon starts, stops, removals, task ends, restarts and calls to the names that daemons serve.
It compares the Linker, its calls and the sockets in the directories of their tasks with a model after each step.
`go test` runs 50 cases, and `SEALAB_PROP_CASES` sets the number of cases.
A failure names its seed and the operations up to the failing step, and `SEALAB_PROP_SEED=N` runs the one seed N.

The tests of the module `sealab` for Python, in `images/base`, need `python3` and skip without it.

The tests of `gomod` run `gomod/fill.sh` against Go's module proxy and Go's checksum database, and skip where the proxy does not answer, as in a task.

The tests that read a built image need the images of this build, and skip when podman or an image is missing.
A test checks the form of an image, and not that its binary comes from this build, so build the images again after a change of the code that they hold (see `docs/reference/install.md`, "Install").

With the race detector, on one host, in a realm, the whole suite from an empty cache took about 130 seconds with no bound on CPU and about 160 seconds with four cores, for about 940 and 380 seconds of CPU.
These are one run each: the bounded run passed, and the other had one failed test.

## The bridge

`bridge/` needs Rust 1.91 or later with Cargo, and a C compiler, which the build scripts of the crates `ring` and `blake3` run.
The Go build and the Go tests need neither.

```
cargo test --locked --manifest-path bridge/Cargo.toml
RUSTFLAGS="-C target-feature=+crt-static" cargo build --release --locked \
  --target x86_64-unknown-linux-gnu --manifest-path bridge/Cargo.toml
```

The first build fetches the crates that `bridge/Cargo.lock` names, and a build with those crates in `CARGO_HOME` runs with no network.
The tests run two ends in one process over the loopback, with unix sockets in the directory of temporary files, and use no other network.
The second command links the C library statically, so the binary runs in an image with no library, such as `images/bridge/Containerfile` builds.
`bridge/try.sh` is the end-to-end run, in a realm with two network words (see its head).

## A build with Nix

`flake.nix` gives its packages for `x86_64-linux` and `aarch64-linux`, and `sealab` is the default package.
On `x86_64-linux` the package names its test, as a package of nixpkgs does: `sealab.tests.nixos` is the test of NixOS.
Nobody has built them for `aarch64-linux`, and no test runs on that platform.
It needs Nix with the features `nix-command` and `flakes`.

```
nix build .#sealab
nix run . -- help
```

`nix run git+https://tangled.org/olix0r.net/sealab -- help` builds and runs the command with no clone.
The package holds the binary and the link `git-remote-sealab`.

The packages `sealab-image`, `base-image`, `agent-image`, `svc-anthropic-image` and `svc-telemetry-image` are the images `localhost/sealab:dev`, `localhost/sealab-base:dev`, `localhost/sealab-agent:dev`, `localhost/sealab-svc-anthropic:dev` and `localhost/sealab-svc-telemetry:dev`.
The packages `svc-openai-image` and `svc-antigravity-image` are `localhost/sealab-svc-openai:dev` and `localhost/sealab-svc-antigravity:dev`.
The package `agy-login-image` is `localhost/sealab-agy-login:dev`, with `agy`, the program `sealab-agy-login` of `images/agent`, and what that program runs; it has no user and no entry point.
The package `sealab-bridge` is the program of a bridge from `bridge/Cargo.lock`, and its build runs the tests of `bridge/`.
It is a static binary that links musl, where the build of "The bridge" links the GNU C library.
The package `bridge-image` is `localhost/sealab-bridge:dev`, as `images/bridge/Containerfile` builds it.
The package `agent-image` holds one harness, Claude Code; the function behind it takes a list `harnesses`, of `claude`, `codex` and `agy`, and a description gives it the harnesses that it states (`docs/reference/install.md`, "A fragment").
The Codex CLI is the release whose version `images/agent/Containerfile` names, and `nix/packages.nix` holds the two sums of its package, because that file holds none.
`agy` is the release that the Containerfile names with its sums.
The package `svc-git-image` is the image `localhost/sealab-svc-git:dev`, with the binary, git and the client of SSH from nixpkgs, and `work-image` is `localhost/sealab-git-agent:dev`, the image of the agents with `git`, `jj` and `patch`; it holds no Go and no module cache, unlike the image of `images/work`.
Each image of the agents of Nix has the identity `sealab work <work@sealab.invalid>` for git and jj, and `XDG_CONFIG_HOME=/tmp/config`, as the image of `images/work` has.
Each is a program that writes its image to standard output, so no copy of the image is in the store:

```
$(nix build --no-link --print-out-paths .#base-image) | podman load
```

The base image has the same entry point, user and working directory as that of `images/base/Containerfile`, and its tools come from nixpkgs.
Its programs are in `/bin` alone, which is the whole `PATH`, and its `sh` is bash: a script that names `/usr/bin/python3` or `/usr/local/bin/sealab` does not run there.
The image `claude` stands on the same tools, with the scripts and the entry point of the stage `claude` of `images/agent/Containerfile`, the variables that Claude Code reads, and the same build of Claude Code.
The version of Claude Code and its two sums stand in `images/agent/Containerfile` alone, in the lines `ARG CLAUDE_VERSION`, `ARG CLAUDE_SHA256_AMD64` and `ARG CLAUDE_SHA256_ARM64`.
`nix/packages.nix` reads them from there, so a change of those lines changes both images.
The image of the service holds the certificate authorities of nixpkgs at the revision of `flake.lock`, and not those of the host.
The binary of the telemetry service is built with cgo, as in "The build" of `docs/reference/telemetry.md`, but not static: its image holds the C library of nixpkgs that it links, and no certificate authorities.
`nix/packages.nix` holds the packages, and the function behind `lib.shellImage` of the flake, which makes the image of the agent with the tools of one shell.
`nix/home-manager.nix` and `nix/nixos.nix` are the two modules `services.sealab` (see `docs/reference/install.md`, "Install with Nix").
Both read the options of `nix/options.nix` and place the files of `nix/units.nix`: the unit files of the Linker, the Runner and the telemetry service, and the script of the unit `sealab-apply`, which calls the functions of `nix/switch.sh`.

`nix/nixos-test.nix` is a test that boots two machines of NixOS, one for each module, with no program in `/usr/bin`: a boot makes a description, one more realm starts no unit again, another text of a unit file or another image starts the Linker and the Runner again, a step back gives them the first image, a switch removes the image that it replaced, and the realm and the daemon are the same after a reboot.
On the second machine, with a remote that the machine serves over SSH, a task of a realm clones through the git service with git and with jj, pushes a ref that the service allows with each, and is refused another with a message that names the patterns.
On the second machine, with a stand-in for the provider on the machine's loopback, a switch to the fragments `openai` and `antigravity` gives the image of the agents the harnesses Codex and `agy` and not Claude Code; the front of `codex` in a task sends its task to the stand-in with the key of the service, and the front of `agy` with the token of the login; the image of the login holds what its program runs; and a task of the daemon of the renewal runs the program on a login within its margin, which says that the login did not renew, because no address of Google answers there.
On each machine the telemetry service answers with a span of the Linker, one more realm does not start it again, another text of its unit file does, and after the reboot its oldest export is the one from before.
Last, the two machines join over a bridge, with the image of the bridge and commands of the form of `docs/reference/bridge.md`, "The image of a bridge": a task of the first machine calls a service that the second machine lends, the service sees the task of the daemon of the bridge as its caller, and a name that the second machine holds and does not lend answers `not_found`.
It is the check `nixos` of the flake, for `x86_64-linux` alone.

```
nix build .#checks.x86_64-linux.nixos.driver
result/bin/nixos-test-driver
```

The second command runs the machines with KVM, for a user that may open `/dev/kvm`, in about two minutes.
`nix flake check` runs the same test in a build of the Nix daemon.
On Ubuntu a build user may not open `/dev/kvm`, so the machines would run with no KVM, and nobody has run the test so: `nix flake check --no-build` evaluates each output and runs no test.

`nix/switch-test.sh` tests the queue of `nix/switch.sh` with a program in place of `sealab`, and with no machine: a queue whose calls the Linker refuses for ever ends with an error and with each refusal, and a daemon that a bind waits for starts first.
It is the check `switch` of the flake, and a build of the Nix daemon runs it in a second:

```
nix build .#checks.x86_64-linux.switch
```

- The source of a binary is `go.mod`, `go.sum`, `cmd`, `internal` and `service`, so a change of another file builds no binary again.
- `vendorHash` is the hash of the modules that `go.mod` names.
  After a change of `go.mod` or `go.sum`, `nix build` fails and names the new hash, and that hash goes in `nix/packages.nix`.
  Only a host with Nix and the network finds it: a task has neither.
- The build of a binary runs the tests of its own command alone. That of `sealab` skips two of them, which run `sleep` and `cat` from `/usr/bin` or `/bin`, where a build of Nix has only `sh`.
- `flake.lock` pins nixpkgs. `nix flake update` moves it, on a host with the network.
