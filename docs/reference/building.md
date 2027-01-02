# Layout, build and test

## Layout

The Go module is `tangled.org/olix0r.net/sealab`.
The packages for external modules to import are `service` and `service/servicetest` (see `docs/reference/services.md`, "A service in Go").

- `cmd/sealab`: the `sealab` binary, which runs the Runner, the Linker, and the command line.
  Under other names, it also acts as git's helper (`docs/reference/git.md`, "The git service"), the proxy, and the harness fronts (`docs/reference/agents.md`, "The proxy" and "The fronts").
- `cmd/sealab-svc-NAME`: one service binary per NAME: `git`, `items`, `telemetry`, and an inference service for every other NAME (`docs/reference/inference.md`).
- `changes.go` and `CHANGES.md` (at the top level): what an operator needs to know during an update, printed in full by "sealab skill changes" and in part by "sealab skill upgrade".
- `units.go` (at the top level): includes the unit files for the Linker and the Runner in the binary.
- `internal/cli`: the command line, its help text, and the agent guide.
- `internal/linker`: the Linker and daemons.
- `internal/runner`: the Runner, which starts tasks as systemd units.
- `internal/paths`: the rule that resolves a path in a realm tree.
- `internal/cron`: cron expressions for daemons.
- `internal/secrets`: the store of the secrets of the host.
- `internal/host`: host details used by sealab programs: unit and program names and locations, and how to dial a task socket.
  Its `install` subpackage contains the steps for `sealab host install`.
- `internal/find`: names the system services for a client, and says whether a path serves one.
  Its `findtest` subpackage is a stand-in for the Linker.
- `internal/connectclient`: the Go client for `connect/v1`.
  Its `connecttest` subpackage is a stand-in for the Linker.
- `internal/inference`: code shared by inference services.
  A subpackage contains code for one provider.
- `internal/gitservice`: the git service and git's helper.
- `internal/itemservice`: the service for a list of open items (`docs/reference/services.md`, "A list of open items").
- `internal/hop`: HTTP/1.1 hop-by-hop headers and sealab's own headers, which start with `Sealab-`.
- `internal/printable`: removes characters from text that would control a terminal.
- `internal/proxy`, `internal/inbox`, and `internal/front`: the task proxy, its inbox, and the fronts (`docs/reference/agents.md`).
- `internal/telemetry`: the telemetry service, which requires cgo.
  Its `otlp` and `readapi` subpackages define the names for packages that do not include a store.
- `internal/top`: `sealab top` and the views (`docs/reference/views.md`).
- `internal/version`: reports which build a binary comes from.
- `internal/rex`: calls to the `rex` program.
  Its `rextest` subpackage is a stand-in for `rex`.
- `service`: code shared by every service (`docs/reference/services.md`, "A service in Go").
  Its `servicetest` subpackage checks a service.
- `bridge/`: the `sealab-bridge` program, a Rust package that Go commands do not see (see "The bridge").
- `tether/`: the `sealab-tether` program, a Rust package that Go commands do not see (see "sealab-tether").
  It carries task streams in place of podman's monitor and creates the network for a task with tethers.
- `images/`: one directory per image, each with its Containerfile.
  `images/sealab` also contains the `sealab` Python module and the program that renews `agy` logins.
- `site/`: `install.sh`, which installs a release, along with its page `install.md` and their tests.
  The public site serves copies of both files.
- `brand/`: the mark and its generator (`brand/README.md`).
- `bench/`: the benchmark of what each way of running costs (see "The benchmark").
- `demo/`: the demos (`docs/reference/demo.md`) and `demo/provider`, a stand-in for a provider.
- `ci/gate`: the gate program, which runs on a commit the tests that its change needs (see "The gate").
- `ci/merge`: the merge queue, which moves `main` after the gate passes (see "The merge queue").
- `release/`: the `release/build` and `release/check` commands and their Go programs (`docs/reference/releasing.md`).
- `units/`: Quadlet unit files for the Runner, the Linker, and the telemetry service, plus volume examples.
- `flake.nix`, `flake.lock`, `default.nix`, and `nix/`: the packages, modules, and test for Nix (see "A build with Nix").
- `docs/`: the documentation.
  `docs/README.md` lists all documents.

## Build and test

```
go build ./...
go test -race ./...
```

`docs/reference/testing.md` says which tests a change needs.

`go test -race` requires cgo and therefore a C compiler.
With `CGO_ENABLED=0` (the default on a host without a C compiler), it fails with "-race requires cgo".

The Runner tests start real systemd units and real containers.
Each test uses unique names that neither an installed Runner nor another test run uses: `sealabtest`, the process of the run, and 12 random hex digits.
Each test stops and removes what it created by its exact name, even when it fails, so the tests can run alongside an installed system and in parallel with each other.
A run that is killed, as by `-timeout`, removes nothing.
The next run of `internal/runner` removes the volumes that it left: it reads from each name the process that made it, and removes the volume only when that process has ended.
A volume stays while a container that is not stopped names it.
These tests require the systemd user manager on the D-Bus session bus, rootless podman with the `docker.io/library/ubuntu:24.04` image, and `localhost/sealab-nonroot:dev` for a task whose user is not root; any test whose prerequisite is missing skips.
The `localhost/sealab-nonroot:dev` image is `quay.io/podman/stable` with `USER 1000`.
Build it with `podman build -t localhost/sealab-nonroot:dev -`, passing the two lines `FROM quay.io/podman/stable` and `USER 1000` on standard input.

Some `internal/linker` tests run the real `sealab-tether` binary with a Linker and real services, and skip if the binary is missing.
They use the binary named by `SEALAB_TETHER_BIN`, or `tether/target/debug/sealab-tether` by default.
Build it with `cargo build --locked --manifest-path tether/Cargo.toml`.

Three property tests in `internal/linker` generate sequences from a seed and compare the Linker against a model.
The header comment in each file describes what it generates: `tree_test.go`, `propnames_test.go`, and `propserve_test.go`.
When a test fails, it prints its seed.
`SEALAB_TREE_SEQUENCES`, `SEALAB_TREE_FROM`, and `SEALAB_TREE_SEED` set the sequence count, the starting seed, and a single seed for the tree test.
`SEALAB_TREE_NOSHRINK=1` prints a failure without shrinking it.
`SEALAB_PROP_CASES` and `SEALAB_PROP_SEED` set the case count and a single seed for the other two property tests.
Give a long run its own timeout, because `go test` stops a test binary after 10 minutes: `SEALAB_TREE_SEQUENCES=20000 go test -timeout 60m -run TestTheLinkerAgreesWithTheModelOfTheTree -count=1 ./internal/linker/`.

The tests for the `sealab` Python module in `images/sealab` require `python3` and skip without it.

Tests that inspect a built image require the images from the current build, and skip when podman or an image is missing.
These tests check the structure of an image rather than verifying that its binary comes from the current build, so rebuild the images after changing the code they contain (see `docs/reference/install.md`, "Install").
The `images/sealab` and `images/agent` tests that inspect a built image test only the image named by a variable, and skip if it is unset:

```
SEALAB_TEST_SEALAB_IMAGE=localhost/sealab:dev go test ./images/sealab/
SEALAB_TEST_AGENT_IMAGE=localhost/sealab-agent:dev go test ./images/agent/
```

The `internal/runner` test that runs a task with the `sealab` image mounted uses this variable:

```
SEALAB_TEST_SEALAB_IMAGE=localhost/sealab:dev go test -run Mount ./internal/runner/
```

`TestAHarnessSendsTelemetryThroughTheProxyAndTheLinker` in `internal/runner` runs a real Claude Code session, and runs only when the caller sets the three variables named in `telemetry_path_test.go`.

## The benchmark

`bench/` measures the same workloads in each way that sealab can run them and in the bare host.
It prints one table with each measure in each way, its ratio to the bare host, and the spread of its runs.
Run it on a host, in a checkout:

```
go run ./bench
```

The host needs Go, `git`, `tar`, podman with `crun`, systemd, and a running sealab.
The `+tether` columns need `sealab-tether`, and the `sandbox` columns need `runsc` (`docs/reference/install.md`, "Tethers" and "The sandbox").
A way that the host cannot run is a column that says why.

| Option | What it sets |
|---|---|
| `--realm NAME` | The realm that the run makes, uses and removes (default `bench`) |
| `--cpus N` | The processors of each way (default 4); fewer than the host has |
| `--quick` | One run of each row, and `go build` with a warm cache only, for a try in a few minutes |
| `--out DIR` | The folder for the JSON file of every run, with the processor, kernel, podman, `runsc` and sealab of the host (default `bin/bench`). The version of `runsc` is that of the `runsc` in `PATH`, which can differ from the Runner's, and is `not known` when `PATH` has none. |
| `--image NAME` | An image with Go, `git` and `tar`, in place of one that the run builds from `golang` |
| `--src DIR` | The checkout of sealab that the program is built from, and whose tree the files rows and the build rows use (default `.`) |

The run makes these things and removes them at its end, also after an interrupt:

- the realm `NAME` and the realms below it;
- the volume `NAME.work`, the image word `NAME` of the root, and the tether `/NAME/host` of the root, with `_` for each `-` in the volume and the path;
- the image `localhost/sealab-bench:NAME`, unless `--image` names one, and the podman volume `sealab-bench-NAME`;
- transient scopes of systemd, a folder below the user's cache directory, and a folder below `/dev/shm`.

It does not start when the realm, the volume, the word, the tether or the image is there already.
The `podman` column cannot run when the podman volume is there already.
An interrupted run prints no table and writes no file.
The first build of the image pulls `golang` of the version of the host's Go, and that image stays.

### The columns

| Column | The workload is |
|---|---|
| `bare` | a process of the host, in a scope of systemd |
| `podman` | in a container of the image under rootless `podman run` with `crun`, a read-only root and the network of `pasta`, in a scope of systemd; the start and idle memory rows have no network, as a task has none, and the start row has no scope |
| `task` | in a task of a realm, with no network |
| `task+tether` | in a task of a realm with a tether |
| `sandbox` | in a task of a realm under `sandbox`, with no network |
| `sandbox+tether` | in a task of a realm under `sandbox` with a tether |

The `+tether` columns measure the network rows only.

### The rows and their sources

The program builds itself as a static binary, and that binary is the workload in every way.

| Row | Workload |
|---|---|
| start | The time of one `true` from its start to its exit: the host's `true`, `podman run`, or `sealab task run` |
| idle memory | The anonymous and mapped memory of the scope or the task's unit while it runs `sleep`, as `sealab task show` counts it |
| SHA-256 | The program hashes 1 GiB of zeros |
| read and write pairs | The program reads 1 byte of `/dev/zero` and writes it to `/dev/null`, one million times |
| forks and execs | The program runs itself as `true`, 200 times |
| files | `tar` unpacks the tree of the checkout with its `.git`, `git status` reads it, and the program removes it, on a volume and on `/tmp` |
| `go build` | `go build ./...` of the tree with vendored modules and `CGO_ENABLED=0`, with an empty cache and then with the cache that it left |
| stream | 512 MiB from a server that the benchmark runs on the host's loopback |
| short connection | 2,000 connections to that server, each with 1 byte there and back; the row is the mean of one |
| round trip | The mean of 1,000 calls on one connection to a service that a task serves |
| calls in 10 s | The calls to that service on one connection, one after another |
| open a connection | From no connection to the answer of the first call, the mean of 100 |

For the calls rows, `task` and `sandbox` call the service from a task of another realm through the Linker.
`bare` calls the same server on a plain socket of its task.
The calls speak HTTP/1.1, through the Linker and on the plain socket: [the cost of a call](../notes/call-cost.md).
`podman` has no Linker.

### The method

Each row runs 5 times, after one run that warms the caches and is not counted.
The JSON file holds that run too.
A row runs in each way before the next row runs.
All runs of a row in one way run before the next way starts, so a load that comes or goes between two ways changes their ratio, and the spread does not show it.
Run the benchmark on a quiet host, and compare only runs of a quiet host.
The files rows and the build rows measure the tree of `--src`, with its untracked files.
To compare two versions of sealab, give both runs the same checkout with `--src`.
The JSON file holds the id of that tree.
The realm of each way has `--cpus N` and `--memory 4G`.
The scope of `bare` and of `podman` has `CPUQuota`, `AllowedCPUs` and `MemoryMax` to match.
The program also sets its own affinity to the first N processors that it has, and `GOMAXPROCS` to N.
A realm has a quota of processors and no set of them, so the affinity is what holds a task to the same processors.
Under `sandbox` the affinity is that of gVisor's kernel, and only the quota binds.
The start rows run with no affinity and no bound of their own: the realm bounds a task, and nothing bounds `true` or `podman run`.
`/tmp` of `bare` is below `/dev/shm`, because `/tmp` of a task is memory.
The volume of `bare` is a folder below the user's cache directory, so the volume rows compare only when that folder and podman's storage are on one disk.
`bare` runs the host's Go and `git`, and a note below the table says when a version differs from the image's.

### What it does not measure

- The processor time and memory of the Linker, the Runner, and the server of the network rows.
- A pull or a build of an image, and the first start after a reboot.
- Many tasks at once, a realm near its limits, and writes that reach the disk.
- UDP, a connection that a tether refuses, a device, and a call to a model.

### In a realm

In a task, the program measures `task` and `sandbox` alone, and the table has no ratios.
A task starts no process of the host, and it cannot make a tether to the server of the benchmark, because only the host gives the root the text of a tether.
The realm needs `/sys/realm` and `/sys/task`, and `--volume` names an empty directory of one of its volumes, which the run empties at its end:

```
mkdir -p bin/bench-work
go run ./bench --quick --volume src/sealab/bin/bench-work
```

Here the volume `src` has the checkout at `sealab`.
There, `--image` is a word of the realm's images with Go, `git` and `tar` (default `dev`).

## The bridge

`bridge/` requires Rust 1.91 or later with Cargo, plus a C compiler for the `ring` and `blake3` crate build scripts.
The Go build and Go tests do not require either.

```
cargo test --locked --manifest-path bridge/Cargo.toml
RUSTFLAGS="-C target-feature=+crt-static" cargo build --release --locked \
  --target x86_64-unknown-linux-gnu --manifest-path bridge/Cargo.toml
```

The first build fetches the crates listed in `bridge/Cargo.lock`; once those crates are in `CARGO_HOME`, later builds do not need network access.
The tests run both ends in one process over loopback, using Unix sockets in the temporary directory, and do not use any other network.
The second command links the C library statically so the binary can run in an image with no library, such as the one built by `images/bridge/Containerfile`.
`bridge/try.sh` runs an end-to-end test in a realm with two tethers (see the comment at the top of the script).
The check `tethers` of the flake runs it in a machine, and so the gate runs it for each change of `bridge/`.
When `SEALAB_TEST_BRIDGE` is set to the absolute path of the built binary, the `internal/linker` test that joins two Linkers with a bridge runs two instances of that binary over loopback.
If the variable is unset, the test skips.

```
SEALAB_TEST_BRIDGE=$PWD/bridge/target/x86_64-unknown-linux-gnu/release/sealab-bridge go test -run Bridge ./internal/linker/
```

## sealab-tether

`tether/` requires Rust 1.87 or later with Cargo and a linker (`cc`).
The Go build and Go tests do not require either.

```
cargo test --release --locked --manifest-path tether/Cargo.toml
cargo build --release --locked --manifest-path tether/Cargo.toml
```

The first command runs the tests that do not require a container.
They require a kernel with seccomp and Landlock ABI 6, which Linux has included since 6.12.
The first build fetches the crates listed in `tether/Cargo.lock`.

Three sets of tests require more than that:

- The scripts in `tether/tests/host` require rootless podman and cannot run inside a realm.
- The two-machine test requires KVM.
  It is the `sealab-tether-two-machines` flake check; see "A build with Nix" for how to run its driver.
- The test that runs those scripts and the walk in a virtual machine requires KVM.
  It is the `sealab-tether-host` flake check, and the gate runs it.

See `tether/docs/reference.md`, "Tests", for how to run each test set.

`docs/reference/testing.md` says which tests a change needs.

Each task runs `sealab-tether` to carry its streams or write its logs, so the `internal/runner` tests that start real tasks require that binary.
These tests run when `SEALAB_TEST_TETHER` is set to the absolute path of the binary, and skip if the variable is unset.
Two of these tests connect to `example.com`, `example.org` and `example.net`, and skip on a host that cannot reach them.
The binary built by Cargo runs the host's `nft` and `ip` programs.

```
SEALAB_TEST_TETHER=$PWD/tether/target/release/sealab-tether go test ./internal/runner/
```

`tether/` is self-contained: its build and tests do not read any files outside that directory.
`nix build .#sealab-tether` verifies this by building and testing `sealab-tether` without any other repository files.
Without Nix, you can verify this by copying the directory to a new path `DIR` that does not exist:

```
cp -r tether DIR
cd DIR
cargo test --release --locked
```

## The gate

`ci/gate` is a service that runs on a commit the tests that its change needs. It is a tool for developing sealab itself.
It serves one name with four endpoints. Run `sealab service describe` on the name to see what each endpoint does.

| Endpoint | What it does |
|---|---|
| `Check` | Returns the result for the commit `commit`, a full or short ID. It joins the run for that commit, or starts one, and keeps the call open until the result is ready. `again=true` reruns a commit that already has a result. `full=true` asks for the whole suite. `first=true` is for the merge queue: it puts the commit ahead of the waiting calls without it |
| `List` | Returns the current run of `Check`, the waiting commits in order, and the latest results; also `main_run`, `tested` and `main_failed` (see "The two lanes") |
| `Log` | Returns the output of the last run of a commit: the builds, then the checks and the tests, then each skipped test and its reason, then what the machine said and each test that ran in neither place, with its reason, then what the Nix build and each test driver said. The middle is removed if the output exceeds 4 MiB |
| `Flakes` | Returns each flaky test: how often it flaked, the number of runs, when it last flaked, on which commits, and its output |

```
sealab service call /gate/Check commit=3f9c2a1b
sealab service call /gate/Check commit=3f9c2a1b full=true
sealab service call /gate/List
sealab service call /gate/Log commit=3f9c2a1b
sealab service call /gate/Flakes
```

A commit must be on a branch or a tag of the remote.
The gate runs the commits of `Check` one at a time, in the order requested, but a commit of the merge queue goes ahead of the others that wait. It ends no run that is under way. Callers that request the same commit share its run, also a run of `main` that the gate started itself.
Ending a call does not stop the run.
If the gate cannot fetch at the start of a run, it uses the commit and `main` from its own copy of the repository. If the copy lacks either one, the commit stays in the queue, and the gate retries after a delay that grows to at most 1 minute.

### A run of a part

A run has the tests that the table of `docs/reference/testing.md` gives for the files that the change has.
The gate reads the table from the commit, and it chooses before the first task.
A commit on `main` gets the whole suite, and so does each case of doubt that the document names.
The result says in `covers` what ran, and its counts are of those tests alone.
A kept result of a part answers a call without `full`, and not a call with it.
A kept whole result answers both.

### The two lanes

The gate has two lanes: one for the calls of `Check`, and one for its own whole runs of `main`.
At most one run is under way in each lane.
`running` and `waiting` of `List` are of the first, and `main_run` is the run of the second.

The gate looks at `main` each minute while the second lane has no run.
When the tip has no whole result, the gate runs the whole suite on the tip, without `-race`, and the merges that come meanwhile are tested together by the next such run.
A whole result is one with `covers.whole` and no `covers.no_nix`.
A whole run that a call of `Check` started on the tip counts too.
A run that gave no result runs again, at the earliest 10 minutes after the gate started it.
`--after-merge=false` turns these runs off.
Once a day, when `main` moved since the last such run, the gate runs the whole suite on `main` with `-race`, in the second lane.

`tested` of `List` is the newest commit of `main` that passed a whole run, and when the gate knew it.
A later failure of `main` does not take it away.
`main_failed` of `List` is there when the newest whole run of `main` failed: the commit and the failed tests.
"Newest" is the order of the commits on `main`.
A pass counts for each commit on `main`.
A failure counts only for a run of the second lane, or for a commit that was the tip of `main`.
A later pass of the same commit or of a newer one takes `main_failed` away, also a pass without `-race` after a failure with it.
Both stay across a restart of the gate.
With `--after-merge=false`, `main_failed` stays until a run passes that is the run of the day, or that a call of `Check` starts on the failed commit or a newer commit of `main`.
When the gate keeps a whole result for that commit, the call starts a run only with `again=true`.

Each lane has its own files in each volume that a run of it writes beside the other lane: the directory of the run, `gocache` and `target` in `work`, the directory of the machine in `vm`, and the crates in `crates`.
The files of the first lane are where they are in the volume, and those of the second are in the directory `main` of the volume.
The labels of the tasks of the second lane start with `gate-main-`.
The suite and the machine of the second lane run in the realms `suite-main` and `machine-main` when the gate has them, and else in `suite` and `machine`.
A realm bounds the memory and the processes of all its tasks, so the lanes take turns at a realm that they share.
They also take turns at the whole Nix part: the disk of its build is one, and the test drivers read the closure at a fixed path.
Until the run of a call has had its suite, the second lane does not take `suite`, and it starts no part while a run of a call waits for one.
A part starts beside a part of the other lane only when the memory limit that binds the gate holds the realms of both and 2 GiB more, and else it waits.
A realm with no memory limit of its own gives no figure, so a part of it never runs beside the other lane.
The fetch of the crates does not wait: the 2 GiB hold the gate and the fetches.
The limit does not count processes or CPUs: give the gate's realm enough of both for the two lanes.

A test of one lane can write the volumes that the other lane writes.
So a commit that sets out to deceive the gate can also forge the result of another commit, such as that of `main`.

When a whole run of `main` fails, the gate files the item `main-fails` for `sealab`.
The item names each failed test, and in how many of the runs since the last whole run of `main` the test was left out.
Only a run of the day that passes closes the item, because only that run has `-race`.

### What a run does

The next paragraphs say what a whole run does.
A run of a part does the same with its packages.

A run has up to three tasks, each in a realm directly under the gate's realm: a fetch in `fetch`, the suite in `suite`, and the machine in `machine`, or in the realms of the second lane (see "The two lanes").
The fetch and the suite have the `dev` image.
A run that needs a Nix check has more tasks, in `nix` and `check` (see "The Nix checks").
A run that neither builds nor tests `sealab-tether` or `sealab-bridge` needs no fetch, as for a commit with neither `tether/Cargo.toml` nor `bridge/Cargo.toml`.

The fetch runs `cargo fetch --locked` for those two manifests, and keeps the crates in the `crates` volume.
It brings each crate of each `Cargo.lock`, so also those that only the tests need.
When the crates of the two `Cargo.lock` are there already, `cargo fetch --offline` passes, and the fetch uses no network.
The fetch runs no code of the commit.
A `.cargo/config.toml` can name programs that cargo runs, and cargo reads it from the directory in which it starts and from those above, not from that of a manifest.
The fetch starts cargo at the root, outside the tree of the commit.
When the registry does not answer, the commit stays in the queue, and the gate retries after a delay that grows to at most 1 minute.
The registry does not answer when cargo's error is about crates.io and is one of curl, such as a host that does not resolve, or an HTTP status 429 or 5xx.
A `cargo fetch` ends after 10 minutes at the latest.
When cargo then names no such cause, in an error or a warning, the gate tries 3 times in all, and then `Check` returns an error, and the next commit goes on.
Each other error of the fetch is the commit's fault, such as a lock file that names a crate that does not exist, or a dependency from another registry, which the tether does not reach.

The suite first builds `sealab-tether` and `sealab-bridge` of the commit, when the run needs them, each with `cargo build --release --locked --offline` in its directory.
It gives each later command the path of each program that it built: `SEALAB_TEST_TETHER` and `SEALAB_TETHER_BIN` for `sealab-tether`, and `SEALAB_TEST_BRIDGE` and `SEALAB_BRIDGE_BIN` for `sealab-bridge`.
A build or a fetch that fails fails the commit: `failures` has an entry with no package, the program as its test, and the error of cargo.
The Go tests still run, and those that need that program skip.
The Rust tests of that crate do not run.

Beside the Go tests, the suite runs the Rust tests of the crates that the run needs, one crate after the other: `cargo test --release --locked` in `tether/`, and `cargo test --locked` in `bridge/`, each with `--offline` and `--no-fail-fast`.
A failed Rust test has `sealab-tether` or `sealab-bridge` as its package, its name, and its output.
It runs once more, alone (`--exact`), after the first tries.
Each `cargo test` has a limit of 10 minutes, because libtest has none, and at the limit its whole process group ends, also the test binary.
A test that libtest named as running for over 60 seconds and that has no result then counts as failed, and its second try has a limit of 3 minutes.
One more `cargo test` of the crate, with `--skip` for each test that has a result or that hangs, runs the other tests that had no result.
When that one meets the limit too, the commit fails.
Test code that does not compile, a test binary that ends before its last line, as at an abort or at an exit in a test, and a limit with no test named each fail the commit with no test.
A Rust test that starts a test binary must capture its output, because the gate takes the lines of that binary for those of the crate.
A test that is `ignored` counts in `not_run`, and `Log` names it with its reason.
The release build of `tether/` leaves out the tests under `cfg(debug_assertions)`, and `docs/reference/testing.md` leaves them for the host.
The suite has no interface but loopback, so some tests of `tether/` leave out their check of an address of another interface of the host, and count as passed.

Then the suite runs `gofmt -l .`, `go vet ./...`, and `go test -count=1 -v -timeout 25m` on every package, all in parallel.
Only the daily run of `main` adds `-race`, which makes some tests over 20 times dearer, so it has `-timeout 75m`, and `covers.race` of its result is true.
A data race can therefore reach `main`, and the daily run finds it: run `go test -race` on the packages that you change when they share memory between goroutines.
A run of a part runs the packages and the crates of its choice, and `gofmt` and `go vet` only when the change has a Go file.
`internal/linker`, `internal/cli`, `internal/top`, and `ci/gate` are split into shards, and each test runs exactly once (`ci/gate/suite.go`, `shards`).
It also runs `TestHeldByAgreesWithExplainOnRandomTrees` with `SEALAB_PROP_CASES=60`, without `-race` in each run.
The suite's realm has no services, network, podman, or systemd.
A Go test that requires any of these skips there, and the machine runs it (see "The machine"); the machine runs no Rust test.
`not_run` counts the Go tests that ran in neither place, and the `ignored` Rust tests.

A commit passes if `gofmt` and `go vet` report nothing, every test listed by `go test -list` has a result, no test fails, no build fails, and no `cargo test` fails outside a test.
A failed Go test runs once more on its own, unless its package's test binary ended before printing its last line, for example after a panic or a timeout.
If it then passes, and the remote's `main` at the start of the run has a test with the same package and name, the test is flaky: the commit passes, and `flaky` lists the test.
A Rust test is flaky in the same way, when a `.rs` file below the directory of its crate on that `main` holds `fn NAME(`, where `NAME` is the last part of the test's path.
A test that `main` does not have is new. It fails the commit, with `new_flaky` set to true and the output of its first try.
Faults outside a test get no second try: a `go.mod` that does not parse, a failed build of a package or of a program, a panic or timeout that ends a test binary, a race that no failed test reports, and for a crate, code that does not compile, a test binary that aborts and a limit with no test named.
The `passed`, `failed`, and `not_run` counts have the Go tests and the Rust tests.
They come from the first tries, so a test that flakes there is counted in `failed`.
The first try of a Go test is the one in the suite.
The 60-case run of `TestHeldByAgreesWithExplainOnRandomTrees` is not included in any count, and its failure appears in `failures` or `flaky`.
For a panic, a fatal error or a timeout, the text of a failure begins at the line that says so.
A result contains at most 50 failures, followed by one entry with no package and no test whose text says how many more there are.

A failed commit is a valid result.
`Check` returns an error if the gate could not determine a result, and no result is kept.
This happens if a task of the run was stopped, a signal ended a shard, or the go command could not start its own programs, for example at the process limit.
It also happens if a signal killed cargo or the compiler, if SIGKILL ended a Rust test binary, or cargo had no memory, process or disk left.
A test that cannot start a program for the same reason fails like any other test, so give the runs' realm enough processes.
"The machine" says when its part gives no result.

The gate keeps the results for the last 200 commits and the output of the last 20 runs. It removes the middle of any output larger than 4 MiB.
The Go build cache persists in the `work` volume, where Go trims it, and the modules come from the `dev` image.
A commit that needs another module requires a new image.

The build directory of cargo, `target` in the `work` volume, stays between runs.
A build that finds more than 4 GiB there removes the directory first.
On 6 CPUs, the two programs took 63 s to build from nothing, and 8 s with the crates and the last build there.
The build directory then held 580 MiB.
The Rust tests took 52 s for `tether/` and 49 s for `bridge/` with nothing built, and 35 s and 9 s with the last build of the tests there.
On 2 CPUs they took 119 s and 101 s, and then 71 s and 18 s.
With the builds and the tests of both crates, the build directory held 2.1 GiB.
The `crates` volume has no bound: it held 690 MiB for one version of each `Cargo.lock`, and it grows with each new version of a crate.
To empty it, remove its files while no run is under way: the next run fetches what it needs.

If the gate's realm has a name with the protocol `sealab.olix0r.net/items/v1` (`docs/reference/services.md`, "A list of open items"), the gate files the item `flaky-tests` for `sealab` after each run that has a result.
It files at `/s/items` when its realm holds a list there, and else in the first list that its realm holds by that protocol.
The item lists the tests that flaked in the last 7 days, worst first, and the gate closes it when there are none.
A run is not affected if the list does not respond.

A run of a part should take under 5 minutes, so that most changes land in that time.
`slowest` of a result names the 5 parts that took longest.
While a run of a part of the last 7 days took longer than 5 minutes, the gate files the item `slow-runs`, which groups such runs by the part that took longest.
The time of a run includes its waits for the other lane.

### The machine

The machine is one virtual machine of NixOS with KVM (`nix/gate-machine.nix`).
It holds podman, systemd, gVisor's `runsc`, and the other programs that the tests call.
The third task of a run starts the NixOS test driver with the script of the gate (`ci/gate/machine.py`).
The script boots the machine when the suite gives it the first test.
It runs each Go test that the suite skipped, whatever its reason, so a new Go test that needs podman or systemd needs no change of the gate.
A test that skips there too is in `not_run`, and `Log` gives the reason of the machine.

The suite builds what the machine runs, from the commit: one test binary for each package with a skipped test, `sealab`, `sealab-tether`, and `sealab-bridge`.
The suite copies the source for the machine before it runs a test, so the machine does not get what a test of the suite writes in the source.
The test binaries are built with cgo and without `-race`, and `sealab` with `CGO_ENABLED=0`, so the machine runs no test with `-race`.
The suite gives the machine the skipped tests of each shard when the shard ends.
The machine gives the programs their variables, and builds two images that hold them: `localhost/sealab:dev`, which `SEALAB_TEST_SEALAB_IMAGE` names, and `localhost/sealab-base:dev`.
The second is the `COPY` lines of `images/base/Containerfile` on the image `localhost/sealab-base-lower:dev`, because the stage below needs the network.
The tests run as an ordinary user with linger, in a unit of that user's systemd with `Delegate=yes`.

The rule for flakes is that of the suite: a failed test runs once more, alone, in the same machine.
`Check` returns an error, and keeps no result, when the machine cannot say what each test did:

- the volume holds no machine, which is when it has no `driver/bin/nixos-test-driver`;
- the machine does not boot, or the driver ends before its script;
- a test of the list has no line in the output, or a signal ends a test binary;
- a program of the commit does not start in the machine, which is then too old: build it again;
- the machine has no end 40 minutes after the start of the suite, not counting its wait for the other lane.

The suite and the machine run at the same time when the memory limit that binds the gate holds the limits of `suite` and `machine` and 2 GiB more.
Else the machine runs after the suite, with what is left of the 40 minutes.
A machine that waits for the other lane gets that time on top.
The limit of each realm above `sealab/merge` binds too.

A whole run with KVM on a quiet host took 1007 s, and its machine was up with its images in 41 s.
The slowest shard of the suite, of `internal/linker`, took 790 s of its 25 minutes.
No one has measured the peak of memory of this machine: a trial machine of this form reached 5.2 GiB.

A test in the machine can write what it likes in the machine.
The task mounts the `work` volume read-only and shares none of it with the machine, so a test cannot write the programs or the results of the suite.
It can write the directory that the driver shares with the machine, which is on the `vm` volume and has no bound, so it can fill the disk of the host.
It can also forge what the machine says of the commit, as a test of the suite can.
The task has no service and no network.

These tests run in neither place:

- the tests of the images of the agents and of the work, which the machine does not build, such as those that `SEALAB_TEST_AGENT_IMAGE` enables;
- the tests of the images of the services, `localhost/sealab-svc-*`, which the machine does not build;
- the tests that need a model or a measure that a variable asks for;
- the tests that need a network beyond the machine.

The machine serves `example.com`, `example.org` and `example.net` itself, each at an address of a network namespace of its own, so the tests of `internal/runner` that connect to them run there.

#### Build the machine

The operator builds the machine on the host, in a checkout, and seldom: after a change of `nix/gate-machine.nix` or of `flake.lock`.
Build it and `dev-image` from one `flake.lock`, so that the machine has the C library that the test binaries, `sealab-tether` and `sealab-bridge` name.
To see the size of what the machine needs, run `nix path-info -S -h .#gate-machine`.

The image of the machine's task changes only with `nix/gate-machine.nix`:

```
nix build .#gate-machine-image && ./result | podman load
sealab realm bind --image gate-machine=localhost/sealab-gate-machine:dev --device kvm=/dev/kvm
sealab realm bind sealab --image gate-machine --device kvm
```

With no run under way, fill the volume `machine`.
The command empties it first.
It writes the driver last, so a fill that ends early leaves a volume that holds no machine.

```
nix run .#gate-machine-volume | sealab task run -i --realm sealab/merge/gate dev -- \
  sh -c 'cd /vol/machine && chmod -R u+w . && find . -mindepth 1 -delete && tar -x'
```

Then give it the images of the operator, which the machine loads at each boot.
A test whose image is missing skips.

```
podman pull docker.io/library/ubuntu:24.04
printf 'FROM quay.io/podman/stable\nUSER 1000\n' | podman build -t localhost/sealab-nonroot:dev -
mkdir -p bin && cp images/sealab/sealab.py bin/sealab.py
podman build --target lower -t localhost/sealab-base-lower:dev -f images/base/Containerfile bin
for image in docker.io/library/ubuntu:24.04 localhost/sealab-nonroot:dev localhost/sealab-base-lower:dev; do
  name=${image##*/}
  podman save "$image" | sealab task run -i --realm sealab/merge/gate dev -- sh -c "cat > /vol/machine/images/${name%:*}.tar"
done
```

### Setup

The `sealab/merge` realm owns the volumes, `sealab/merge/gate` contains the daemon, and the realms below `sealab/merge/gate` contain the tasks of the runs: `fetch`, `suite` and `suite-main`, and with the machine `machine` and `machine-main`.
`sealab/merge/queue` contains the merge queue (see "The merge queue"), and `sealab/merge/run` is for one-off calls.
Only the tasks of `machine`, `machine-main`, `nix` and `check` have the device `kvm`: the realms above hold the word to lend it.
A gate with no `machine` realm runs no machine, and its results say so.
`sealab/merge` has `/s/git` only so it can give it to `sealab/merge/gate`. `sealab/merge/gate/suite` does not have it, so a test cannot push.
The tethers `/deps/go` and `/deps/crates` go down to `sealab/merge/gate/fetch`, and the realms of the suites do not have them.
The suite reads the `crates` volume and cannot write it.
A test can write to the runs' volume, so a result proves nothing about a commit that sets out to deceive the gate.
The gate needs `/sys/realm` as well as `/sys/task` to run a task in the realms below it and to read their limits, and `/sys/service` to find an item list.
The `work` volume has the same path, `/vol/work`, in each realm of the gate that has it, and so have the `crates` volume, `/vol/crates`, the `machine` volume, `/vol/machine`, and the `vm` volume, `/vol/vm`.

The realm `sealab` has the word `dev`, the name `/s/git` and the tethers `/deps/go` and `/deps/crates` (see "The work environment").
`/deps/go` reaches Go's module proxy and checksum database, so a task of `sealab/merge/gate` or `sealab/merge/gate/fetch` can fetch a module too.
On the host, run these commands to serve `/gate` in `sealab/merge`.
Then add the machine, as "Add the machine" says.
The memory holds both suites and 2 GiB more.

```
sealab realm new sealab/merge --image dev --bind /s/git --bind /sys/realm --bind /sys/service --bind /sys/task \
  --tether /deps/go --tether /deps/crates --memory 34G --processes 8192
sealab volume new state --realm sealab/merge
sealab volume new work --realm sealab/merge
sealab volume new crates --realm sealab/merge
sealab realm new sealab/merge/gate --image dev --bind /s/git --bind /sys/realm --bind /sys/service --bind /sys/task \
  --tether /deps/go --tether /deps/crates --volume state:state --volume work:work --volume crates:crates
sealab realm new sealab/merge/gate/fetch --image dev --tether /deps/go --tether /deps/crates --volume work:work --volume crates:crates
for suite in suite suite-main; do
  sealab realm new sealab/merge/gate/$suite --image dev --volume work:work --volume crates:crates:ro \
    --cpus 6 --memory 16G --processes 1536
done
sealab task run --realm sealab/merge/gate dev -- sh -c \
  'git clone -q sealab::s/git /tmp/sealab && cd /tmp/sealab && CGO_ENABLED=0 go build -o /vol/state/gate ./ci/gate'
sealab daemon new gate --realm sealab/merge/gate --serve gate dev -- /vol/state/gate --name gate --state /vol/state
sealab realm bind sealab/merge --bind /gate=./gate/gate
sealab realm new sealab/merge/run --image dev --bind /gate --bind /sys/service
```

- To call the gate once, run `sealab task run --realm sealab/merge/run dev -- sealab service call /gate/List`.
- If `sealab` has the git service at a different path, give it to `sealab/merge` with an option such as `--bind /s/git=/git/sealab`.
- To file the item, give `sealab/merge` an item list, for example with `--bind /s/items=/items/atrt`, and then give it to `sealab/merge/gate` with `--bind /s/items`.
- To give a realm below `sealab` access to the gate, run `sealab realm bind sealab --bind /gate=./merge/gate/gate`, and then `sealab realm bind sealab/REALM --bind /gate`.
- The tracks of work take the gate as `/s/gate`: run `sealab realm bind sealab --bind /s/gate=./merge/gate/gate` (see "The work environment").

A gate with no `fetch` realm needs the realm, the `crates` volume and the tethers.
Wait until `List` shows no run, and run these commands:

```
sealab daemon stop --realm sealab/merge/gate gate
sealab realm bind sealab/merge --tether /deps/go --tether /deps/crates
sealab volume new crates --realm sealab/merge
sealab realm bind sealab/merge/gate --tether /deps/go --tether /deps/crates --volume crates:crates
sealab realm new sealab/merge/gate/fetch --image dev --tether /deps/go --tether /deps/crates --volume work:work --volume crates:crates
sealab realm bind sealab/merge/gate/suite --volume crates:crates:ro
sealab task run --realm sealab/merge/gate dev -- sh -c \
  'git clone -q sealab::s/git /tmp/sealab && cd /tmp/sealab && CGO_ENABLED=0 go build -o /vol/state/gate ./ci/gate'
sealab daemon start --realm sealab/merge/gate gate
```

The program requires `--name`, the name it serves, and `--state`, its state directory.
`--work` is the runs' volume, `/vol/work` by default.
`--realm` is the runs' realm (`suite` by default), `--fetch` is the fetches' realm (`fetch` by default), `--crates` is the volume of the crates (`/vol/crates` by default), `--image` is the word for their image (`dev` by default), and `--remote` is the git remote that has the commits (`sealab::s/git` by default).
`--after-merge` runs the whole suite on a `main` that moved, after each merge (on by default).
`--daily` is how often the gate runs the whole suite on a `main` that moved (`24h` by default), and 0 means never.
`--machine` is the machines' realm (`machine` by default), `--machine-image` the word for their image (`gate-machine` by default), `--vm` the volume that they write (`/vol/vm` by default), and `--machine-files` the volume that holds the machine (`/vol/machine` by default).
The realms of the second lane have the names of `--realm` and `--machine` with `-main` after them.
For the Nix checks, `--nix` is the realm of the build (`nix` by default), `--check` that of the test drivers (`check` by default), `--nix-image` the word for their image (`nix` by default), `--job`, `--closure`, `--nix-out` and `--disk` the volumes (`/vol/job`, `/vol/closure`, `/vol/nixout` and `/vol/disk` by default), of which the gate's realm has the first three at these paths, `--check-closure` the path of the volume of `--closure` in the realm of the test drivers (`/vol/nix` by default), and `--tools` the store that holds qemu in the realm of the build (`/vol/nix` by default).

The state directory contains the two queues, the results, the flakes, and what `tested` and `main_failed` say.
When the gate restarts, it reloads its queues and rejoins the tasks that were running, of both lanes, those of the machines too.
To deploy a new build of the gate, stop the daemon, run the build command again, and start the daemon:

```
sealab daemon stop --realm sealab/merge/gate gate
sealab daemon start --realm sealab/merge/gate gate
```

#### Add the machine

The machine needs `/dev/kvm` on the host.
Build the image of its task and give the words to the root and to `sealab`, as "Build the machine" says.
Then wait until `List` shows no run, and run these commands.

```
sealab daemon stop --realm sealab/merge/gate gate
sealab realm bind sealab/merge --image gate-machine --device kvm --memory 50G
sealab volume new machine --realm sealab/merge
sealab volume new vm --realm sealab/merge
sealab realm bind sealab/merge/gate --image gate-machine --device kvm --volume machine:machine --volume vm:vm
```

Fill the volume `machine`, as "Build the machine" says.
Then make the realm, build the gate, and start it:

```
for machine in machine machine-main; do
  sealab realm new sealab/merge/gate/$machine --image gate-machine --device kvm \
    --volume work:work:ro --volume machine:machine:ro --volume vm:vm --cpus 4 --memory 8G --processes 1024
done
sealab task run --realm sealab/merge/gate dev -- sh -c \
  'git clone -q sealab::s/git /tmp/sealab && cd /tmp/sealab && CGO_ENABLED=0 go build -o /vol/state/gate ./ci/gate'
sealab daemon start --realm sealab/merge/gate gate
```

### The Nix checks

The Nix part of a run builds with Nix, in a sandbox, what the checks of the flake need, and runs their test drivers.
`docs/reference/testing.md` says which change needs which check, and names the checks of a whole run.
A whole run leaves them out when the change has no file that they build or read, and `covers.no_nix` of its result says so.
A run that needs none starts nothing of this part.

The part has one task of the realm `nix`, and one task of the realm `check` for each test driver.
The task of `nix` runs `gate build`, which boots a machine with Nix and KVM from a disk of the volume `disk`, and gives it the source of the commit.
The machine builds each check, and each package that a row names, and writes the closure of each test driver to the volume `closure`.
The task writes its report there too.
The build is the whole of a package, and of a check with no machine, such as `switch`.
Each test driver then runs in a task of `check`, with KVM, and with no tether, so with no network and no service.
The realms are two because a task of a realm that holds a tether has its network, unless it names another.

A build or a check that fails fails the commit: `failures` has the package `nix:NAME`, no test, and the end of the output.
It runs once more, alone, but for a build that met its limit, and the rule for flakes is that of the suite: `main` has a check or a package when its `flake.nix` or `nix/packages.nix` defines it.
The counts `passed`, `failed` and `not_run` do not count the Nix checks and builds.
A test driver with no end 25 minutes after its start fails its check.
Each try of a build has a limit of 40 minutes, and a build that meets it has failed.
A build that ignores SIGTERM at a limit gets SIGKILL 30 seconds later.
All builds of one boot of the machine have 75 minutes together, and each new boot after a download that did not answer has 75 minutes again.
A build whose last try this limit cuts, or that has no time to start, does not fail.
`Check` then returns an error and keeps no result, unless another check or test failed and did not pass when it ran alone.
A check with no build does not run.
`Check` returns an error, and keeps no result, when the machine does not boot within 5 minutes, when its job does not come to its end, when the task of the build has no end within 90 minutes, and when a download does not answer in 3 builds.
A download does not answer when the log of a build has a line of Nix or of Go with an error of the network or an HTTP status 429 or 5xx, or has such a line of curl and the line `cannot download NAME from any mirror` of `fetchurl`.

The build runs beside the suite and the machine when the memory limit that binds the gate holds the limits of `suite`, `nix` and, when the gate has one, `machine`, and 2 GiB more.
Else it runs after the suite, beside the machine when that fits, and else after the machine.
It also waits while the other lane has its Nix part.
The limit of `check` counts in place of that of `nix` when it is larger.
At most two test drivers run at one time, and a second try runs alone.

The machine keeps its store between runs, on the disk `kept.qcow2`, over the disk `clean.qcow2` of the operator.
At the start of a build, the machine removes the out-links of the build before it.
At the end of a build, a store of more than 32 GiB loses garbage down to that size, and the disk returns its free blocks.
The collection can thus remove what an earlier commit built and the last build did not, and a later build makes or downloads it again.
Below 32 GiB nothing goes, and a warm build loses nothing.
The next build starts from the clean disk when the file of the kept disk takes more than 48 GiB of the host, when the store was still over 32 GiB or had less than a tenth of its inodes free after the last build, or when the last machine that wrote it had no end.

#### What a build of a commit can reach

The gate alone writes the volume `job`, which holds the program of the part and the source of the commit, and the realms `nix` and `check` mount it read-only.
The script that drives the machine is in the program of the gate, and each boot gets it again, so the commit does not choose it.
A test of the suite writes the volume `work`, and no task of the Nix part mounts that.

The machine evaluates the flake of the commit as root, in pure mode, and fetches the inputs that `flake.lock` pins through the tether of `nix`.
A build of the commit runs in the sandbox of the machine, with no network.
A derivation with a fixed output has a network, and reaches what the tether of `nix` leads to.
On the disk, a build can leave store paths that it built.
A store path is named by its derivation or by the hash of its content, so a build cannot change the path that another commit's build makes, and the daemon accepts no setting of the commit's flake.
A build that breaks out of the sandbox, by a flaw of Nix or of the kernel of the machine, controls the whole disk, and through it each later run.
After such a doubt, remove `kept.qcow2` from the volume `disk` while no run is under way.
A test driver of the commit can write the volume `nixout`, which has no bound, and it can forge what the run of its own commit says.
The next Nix part, of either lane, empties that volume and the volume `closure`.
The gate reads the report of the build from the volume `closure`, which `check` mounts read-only, so a driver cannot write it.

#### Set up the Nix checks

The part needs `/dev/kvm` on the host, and Nix for the recipes, in a checkout.
Make the disk, the volume `tools` and the image after a change of `nix/gate-nix.nix` or of `flake.lock`.
A gate with no realm `nix` or no realm `check` runs no Nix check, and `host` of a result names each one that the run needed.

A build downloads through the tethers `/deps/go` and `/deps/crates`, which the realm of the gate holds, and through `/deps/nix`, which leads to the other hosts.
On the host, make it, build the image, and give the words to the root and to `sealab`:

```
nix build .#gate-nix-image && ./result | podman load
sealab realm bind --image gate-nix=localhost/sealab-gate-nix:dev --device kvm=/dev/kvm
sealab realm bind --tether /deps/nix='out tls to cache.nixos.org:443; out tls to tarballs.nixos.org:443; out tls to github.com:443; out tls to api.github.com:443; out tls to codeload.github.com:443; out tls to objects.githubusercontent.com:443; out tls to release-assets.githubusercontent.com:443; out tls to downloads.claude.ai:443; out tls to storage.googleapis.com:443; out tls to crates.io:443'
sealab realm bind sealab --image gate-nix --device kvm --tether /deps/nix
```

Wait until `List` shows no run, and run these commands:

```
sealab daemon stop --realm sealab/merge/gate gate
sealab realm bind sealab/merge --image gate-nix --device kvm --tether /deps/nix --memory 62G
sealab volume new job --realm sealab/merge
sealab volume new closure --realm sealab/merge
sealab volume new nixout --realm sealab/merge
sealab volume new disk --realm sealab/merge
sealab volume new tools --realm sealab/merge
sealab realm bind sealab/merge/gate --image gate-nix --device kvm --tether /deps/nix \
  --volume job:job --volume closure:closure --volume nixout:nixout --volume disk:disk --volume tools:tools
```

Fill the volume `tools`, and put the clean disk in the volume `disk`.
Each command empties its volume first:

```
nix run .#gate-nix-volume | sealab task run -i --realm sealab/merge/gate dev -- \
  sh -c 'cd /vol/tools && chmod -R u+w . && find . -mindepth 1 -delete && tar -x'
nix build .#gate-nix-disk
sealab task run -i --realm sealab/merge/gate dev -- \
  sh -c 'cd /vol/disk && find . -mindepth 1 -delete && cat > clean.qcow2' < result/nixos.qcow2
```

Then make the two realms, build the gate, and start it:

```
sealab realm new sealab/merge/gate/nix --image gate-nix --device kvm --tether /deps/go --tether /deps/crates --tether /deps/nix \
  --volume job:job:ro --volume tools:nix:ro --volume closure:closure --volume nixout:nixout --volume disk:disk \
  --cpus 6 --memory 12G --processes 1024
sealab realm new sealab/merge/gate/check --image gate-nix --device kvm \
  --volume job:job:ro --volume closure:nix:ro --volume nixout:nixout --cpus 4 --memory 12G --processes 1024
sealab task run --realm sealab/merge/gate dev -- sh -c \
  'git clone -q sealab::s/git /tmp/sealab && cd /tmp/sealab && CGO_ENABLED=0 go build -o /vol/state/gate ./ci/gate'
sealab daemon start --realm sealab/merge/gate gate
```

A download that the tether refuses counts as one that does not answer, and the error of `Check` has the line of Nix, of curl or of Go.
While the task of the build is there, `sealab task output --realm sealab/merge/gate/nix --tether TASK` names the host: add it to the tether.
The gate removes the task at the end of each try.

## The merge queue

`ci/merge` is a service that brings a finished branch to `main`. It is a tool for developing sealab itself.
It joins the branch with the latest `main`, asks the gate for the result of the joined commit, and pushes that commit to `main` when the gate passes and no check stays for a host.
It is a program and calls no model.
It serves one name with three endpoints. Run `sealab service describe` on the name to see what each endpoint does.

| Endpoint | What it does |
|---|---|
| `Merge` | Takes `branch`, `commit` (the full ID), `message`, `author` (`Name <address>`), `host_checked`, and `repairs_main`. It joins the line, and keeps the call open until there is an answer |
| `List` | Returns the try under way and its step, the branches that wait in order, and the latest answers |
| `Drop` | Takes the branch of `commit` out of the line, or ends its try. It cannot end the run of the gate, and says so |

```
sealab service call /merge/Merge branch=dev/x commit=3f9c2a1b7d4e5f60718293a4b5c6d7e8f9012345 message='x: what it does'
sealab service call /merge/List
sealab service call /merge/Drop commit=3f9c2a1b
```

An answer of `Merge` has the branch, its full commit, `result`, `main`, the seconds that the branch `waited` in the line, and the `seconds` of its try:

| `result` | Meaning | `main` |
|---|---|---|
| `merged` | The gate passed, and `main` is the ID of the commit that landed. When the gate passed with flaky tests, `flaky` names them. For a commit that `main` already held, no gate runs, and `main` is the tip of `main` | moved, or the same when it already held the commit |
| `failed` | The gate failed. `failures` has what the gate said | the same |
| `conflict` | git cannot join the branch. `files` names the files, and is absent when git names none | the same |
| `needs_host` | The gate passed the joined commit, and the call did not give `host_checked=true`. `host_checks` has each entry of `covers.host` of the gate's result, word for word. A result with no `covers.host`, as from an older gate, gives `why` instead. Do the checks on a host, and call again with `host_checked=true` | the same |
| `dropped` | A call of `Drop` took the branch out | the same |

### What a try does

The queue tries one branch at a time, in the order requested, with no batches, but for `repairs_main`. Callers that ask for the same commit share its try.
Ending a call does not stop the try.
To learn the answer after a call broke, call `Merge` again with the same commit.
You get the kept answer while `main` is where that answer left it, and else the queue tries the commit anew.

A `needs_host` answer is the one exception, for a call with `host_checked=true`.
While `main` is where that answer left it, the queue pushes the commit that the gate passed, and the gate runs nothing.
A merge commit keeps its `message` and `author`, so a call that gives another one makes a new merge commit, and the gate runs it.
When `main` has moved, the queue joins the branch with the new `main`, and the gate runs that commit.
`host_checked=true` then holds for the new commit too: the queue does not show you what its result leaves for the host.

While `main_failed` of `List` of the gate is there, the queue lands nothing: the first branch keeps its place, and `trouble` of `List` says why.
The queue asks before the run of a commit and again before its push.
A call with `repairs_main=true`, for the change that repairs or undoes the fault, goes first in the line and lands as before.
It goes behind a repair that came first, and behind a push that may have landed, and else the try under way ends and starts again at its turn.
A full line still takes a repair, up to 64 repairs.
When the gate cannot say, as a gate that is away or has no `main_failed`, the queue goes on.
A queue whose `--main` is not `main` does not ask.

The queue takes the commit that the caller names, also when the branch moved since. The commit must be on a branch of the remote.
`Merge` takes the full ID of the commit alone, and refuses a shorter one before it fetches.
A branch can come to hold another commit with the same first digits, which the caller never read.
`Drop` lands nothing, and also takes a short ID.
A commit that `main` already holds is `merged` at once.
A commit that holds the tip of `main` lands as it is.
Else the queue makes a merge commit, with the tip of `main` as the first parent and `message` as the message.
The author is `author`, or else the author of the branch's commit, and the committer is `merge queue <noreply@sealab.invalid>`.
`message` can be left out only when the queue needs no merge commit.
`main` is public, so write no host, path, or realm in `message`.

`CHANGES.md` has a rule of its own, for a conflict in that file alone.
The entries that the branch adds go above those of `main`.
The rule holds only when the head of the file is the same on both sides, and each side keeps the entries of the merge base, byte for byte, at the end of its list.
Each other conflict goes back to the caller.
The queue joins commits in a bare copy of the remote, so it runs no code of a branch.

The queue pushes the joined commit to the working branch, `queue/try`, and calls `Check` of the gate with its ID.
Each realm of a team may push `dev/*`.
The working branch is outside `dev/*`, so that no such realm can move it from under the gate and stall the queue.
The queue reads `covers.host` of a result that passed.
When the gate cannot tell what stays for the host, as with a table that does not parse, that list has one entry that says so, and the queue asks for the host.
When it names something, or the result has none, and no call gave `host_checked=true`, the try ends with `needs_host`.
Else the queue fetches again, and pushes that commit to `main` with no force and no lease.
`main` only goes forward: git refuses a push that is no fast-forward. When `main` moved in the meantime, the try starts again from the new `main`, and the branch keeps its place.
A push that fails tells nothing by itself, so the queue fetches. When the fetch fails, the remote does not answer, and the queue waits. When the tip of `main` is not the one that the queue joined with, `main` moved.
The queue does not see a move of `main` to a commit that the joined commit holds, when it comes after that last fetch and before git reads the remote for the push.
The push then lands, and takes no commit out of `main`.
When that move was a rewind, the push puts back what the rewind took out.
When `main` moves after git reads the remote for the push, git refuses the push.

While the gate or the remote is away, the try waits, and `trouble` of `List` says why.
The queue also waits while the git service refuses a push. `Drop` ends such a wait.
`Drop` answers `unavailable` while a push of `main` may have landed, and the queue has not yet seen whether it did.
When the gate cannot tell, or a git command of the queue fails, the queue tries 3 times in all.
Then `Merge` ends with `unavailable`, the branch leaves the line, and the next one goes on.

The line holds at most 64 branches, and the queue keeps the last 200 answers.

### Setup of the queue

The queue runs in the realm `sealab/merge/queue`, with `/gate` and a git service of its own.
That service is a second one for the same remote (`docs/reference/git.md`, "Setup").
It must allow the branch that `--main` names and the working branch, as with `--allow refs/heads/main --allow refs/heads/queue/try`.
Give it `--forward-only refs/heads/main` too, so that no push through it rewinds `main`.
The `/s/git` of the other realms needs no right to push `main`.

**A realm that holds the queue's name or its git service can move `main`, so lend both with care.**
The commands below give the git service to `sealab` and `sealab/merge`, which only pass it down, and the name to `sealab` as `/merge`.

After the gate is set up (see "Setup"), run these commands on the host.
`REMOTE` and `ADDRESS` are those of the first git service, and the volume `key` holds its key:

```
mkdir -p -m 0700 ~/.local/state/sealab/git-merge
sealab volume new state-merge --realm svc/git --dir ~/.local/state/sealab/git-merge
sealab realm new svc/git/merge --image git --tether /net/git --volume key:key:ro --volume state-merge:state
sealab daemon new merge --realm svc/git/merge --serve git git -- \
  --name git --key /vol/key/key --state /vol/state --remote REMOTE --address ADDRESS \
  --allow refs/heads/main --allow refs/heads/queue/try --forward-only refs/heads/main
sealab realm bind --bind /git/merge=./svc/git/merge/git
sealab realm bind sealab --bind /git/merge
sealab realm bind sealab/merge --bind /git/merge
sealab volume new merge --realm sealab/merge
sealab realm new sealab/merge/queue --image dev --bind /s/git=/git/merge --bind /gate --volume merge:state
sealab task run --realm sealab/merge/queue dev -- sh -c \
  'git clone -q sealab::s/git /tmp/sealab && cd /tmp/sealab && CGO_ENABLED=0 go build -o /vol/state/merge ./ci/merge'
sealab daemon new merge --realm sealab/merge/queue --serve merge dev -- /vol/state/merge --name merge --state /vol/state --gate /gate
sealab realm bind sealab --bind /merge=./merge/queue/merge
```

To try the queue on another branch, make the branch at the remote, and add `--main dev/merge-trial --try dev/merge-trial-try` to the arguments of the daemon.
A git service that allows `dev/*` alone is enough for that.

The program requires `--name`, the name it serves, and `--state`, its state directory.
`--remote` is the git remote (`sealab::s/git` by default), `--gate` the name of the gate (`/ci/gate` by default), `--main` the branch that the queue moves (`main` by default), and `--try` the working branch (`queue/try` by default).
Each try can rewind the working branch, so give it no other use, and give each queue its own.

The state directory contains the line, the step under way, and the answers.
When the queue restarts, it goes on where it was.
To deploy a new build of the queue, stop the daemon, run the build command again, and start the daemon:

```
sealab daemon stop --realm sealab/merge/queue merge
sealab daemon start --realm sealab/merge/queue merge
```

## A version

To set a version, follow these steps:

1. Add the heading `## vMAJOR.MINOR.PATCH, DATE` to `CHANGES.md` above the entries for that version.
   For a prerelease, add `-rc.N` after PATCH, as in `## v0.1.0-rc.1, DATE`.
2. Set that version in `tether/Cargo.toml` and `bridge/Cargo.toml`, and update the package entry in each adjacent `Cargo.lock`.
3. Run `go test .`, which reports any file with a mismatched version and the version it expects.

A tag with the same name creates the release; an agent never creates a tag.
See `docs/reference/releasing.md`, "Publish", for how to create the tag.

## A build with Nix

`flake.nix` defines packages for `x86_64-linux` and `aarch64-linux`.
No one has built the packages for `aarch64-linux`, and no tests run on that platform.
The flake requires Nix with the `nix-command` and `flakes` features enabled.
On `x86_64-linux`, `sealab.tests.nixos` is the NixOS test.

```
nix build .#sealab
nix run . -- help
```

`nix run git+https://tangled.org/olix0r.net/sealab -- help` builds and runs the command without cloning the repository.
The `sealab` package contains the binary and the `git-remote-sealab` link.
The default package is a complete installation for a profile (`docs/reference/install.md`, "With a profile"), containing everything `sealab host install` needs, so running it with `nix run` builds all of those components first.
It contains `bin/sealab`, `bin/sealab-tether`, `bin/sealab-bridge`, `bin/git-remote-sealab`, and the files `sealab.oci.tar` and `telemetry.oci.tar` under `share/sealab/VERSION`, where VERSION is the output of `sealab version` for that build.
Those two files are OCI archives of the images of the `sealab-image` and `svc-telemetry-image` packages, with the names `localhost/sealab:VERSION` and `localhost/sealab-svc-telemetry:VERSION`.
The `sealab-tether` package contains the program that writes each task's log and creates the network for a task with tethers, along with the `nft` and `ip` programs it runs (`docs/reference/install.md`, "Tethers").
It is a dynamically linked binary built only from `tether/`, and its build runs the `tether/` tests (see "sealab-tether").

The `sealab-image`, `base-image`, `agent-image`, `svc-anthropic-image`, and `svc-telemetry-image` packages build the images `localhost/sealab:dev`, `localhost/sealab-base:dev`, `localhost/sealab-agent:dev`, `localhost/sealab-svc-anthropic:dev`, and `localhost/sealab-svc-telemetry:dev`.
`sealab-image` contains the same files as the image from `images/sealab/Containerfile`, stored as copies rather than links into the store.
`svc-openai-image` and `svc-antigravity-image` build `localhost/sealab-svc-openai:dev` and `localhost/sealab-svc-antigravity:dev`.
`svc-items-image` builds `localhost/sealab-svc-items:dev`, matching `images/svc-items/Containerfile`.
`agy-login-image` builds `localhost/sealab-agy-login:dev`, containing `agy`, the `sealab-agy-login` program from `images/sealab`, and the programs it runs; it has no user and no entry point.
`sealab-bridge` builds the bridge program from `bridge/Cargo.lock`, and its build runs the `bridge/` tests.
It is a static binary linked against musl, whereas the build in "The bridge" links against the GNU C library.
`bridge-image` builds `localhost/sealab-bridge:dev`, matching `images/bridge/Containerfile`.
`agent-image` includes one harness, Claude Code; its underlying function takes a `harnesses` list of `claude`, `codex`, and `agy`, and a description passes the harnesses it states (`docs/reference/install.md`, "A fragment").
The Codex CLI uses the release version named in `images/agent/Containerfile`, and `nix/packages.nix` stores the two checksums for its package because the Containerfile does not include them.
`agy` uses the release and checksums named in the Containerfile.
`svc-git-image` builds `localhost/sealab-svc-git:dev` with the binary, git, and the SSH client from nixpkgs.
`work-image` builds `localhost/sealab-git-agent:dev`, the agent image with `git`, `jj`, and `patch`; unlike the `images/work` image, it does not include Go or a module cache.
Each Nix agent image sets the git and jj identity to `sealab work <work@sealab.invalid>` and `XDG_CONFIG_HOME=/tmp/config`, matching the `images/work` image.
Each image package is a program that writes its image to standard output, so no copy of the image is kept in the store:

```
$(nix build --no-link --print-out-paths .#base-image) | podman load
```

The `dev-image` package builds `localhost/sealab-dev:dev`, the image for working on sealab (see "The image for work on sealab").
The base image has the same entry point, user, and working directory as `images/base/Containerfile`, with tools from nixpkgs.
Its programs live only in `/bin`, which is the entire `PATH`, and its `sh` is bash, so a script that names `/usr/bin/python3` or `/usr/local/bin/sealab` does not run there.
`agent-image` uses the same tools together with the Claude Code build named in `images/agent/Containerfile`.
The image of the service holds the certificate authorities of nixpkgs at the revision of `flake.lock`, and not those of the host.
The telemetry service binary is built with cgo, as in "The build" of `docs/reference/telemetry.md`, but it is not statically linked: its image includes the nixpkgs C library it links against, and does not include certificate authorities.
`nix/packages.nix` defines the packages and the function behind the flake's `lib.shellImage`, which builds an agent image with the tools from one shell.
`nix/home-manager.nix` and `nix/nixos.nix` provide the two `services.sealab` modules (see `docs/reference/install.md`, "Install with Nix").
Both modules read the options from `nix/options.nix` and install the files from `nix/units.nix`: the unit files for the Linker, the Runner, and the telemetry service, plus the script for the `sealab-apply` unit, which calls functions from `nix/switch.sh`.
The `sealab-apply` script loads the images itself.
Do not add a separate image-loading unit required by the Linker and the Runner: restarting that unit stops the Linker and the Runner before loading the images, so a failed load leaves them down.

`nix/nixos-test.nix` boots two NixOS machines, one for each module; the header comment lists what it checks.
It is the flake's `nixos` check, available only on `x86_64-linux`.

```
nix build .#checks.x86_64-linux.nixos.driver
mkdir -p DIR && XDG_RUNTIME_DIR=DIR result/bin/nixos-test-driver
```

The driver stores its machine disks in `$XDG_RUNTIME_DIR`, and they grow beyond 4 GiB.
Choose an absolute path `DIR` on a disk with enough space: the login runtime directory, `/run/user/UID`, is a small tmpfs that podman and sealab require, and no container can start when it is full.

The second command runs the machines with KVM in about two minutes for any user who can open `/dev/kvm`.
On a slow machine, set `SEALAB_TEST_SLOW=4` for that command so `made()` and `until()` wait four times as long while other waits stay unchanged.
`nix flake check` runs the same test inside a Nix daemon build.
On Ubuntu, a Nix build user cannot open `/dev/kvm`, so the machines would run without KVM, which no one has tested; `nix flake check --no-build` evaluates every output without running any tests.

`nix/dev-image-test.nix` unpacks `dev-image`, reads the variables that lead `go` to the public proxy and the checksum database, runs its tools, builds a small package with Cargo, and runs `go vet ./...` and `go build ./cmd/...` on the flake's tree with no network, from the image's modules.
It is the flake's `dev-image` check, available only on `x86_64-linux`, and does not require a machine: `nix build .#checks.x86_64-linux.dev-image`.
It does not start a container.

`nix/work-env-test.sh` runs the `work-env` script with stand-in programs in place of `sealab` and `podman`, and checks the realm texts for a track (see "The work environment").
It is the flake's `work-env` check: `nix build .#checks.x86_64-linux.work-env`.

`nix/switch-test.sh` uses a stand-in program in place of `sealab`, without a machine, to test the `nix/switch.sh` queue, its tethers, when it starts and stops telemetry, and what it reports for a refused realm and for the Linker build.
It is the flake's `switch` check, and a Nix daemon build runs it in a second: `nix build .#checks.x86_64-linux.switch`.

`nix/attrs-test.nix` evaluates the NixOS module with the `attrs` option set on two realms, and expects the assertion that refuses it.
It is the flake's `attrs-refused` check, available only on `x86_64-linux`, and does not require a machine: `nix build .#checks.x86_64-linux.attrs-refused`.

`nix/fragments-test.nix` evaluates the NixOS module with the `git`, `anthropic`, `openai`, and `antigravity` fragments.
It checks the `/s/telemetry` binds in the `svc` realm and in each realm below it, both with and without the telemetry service.
It is the flake's `fragments` check, available only on `x86_64-linux`, and does not require a machine: `nix build .#checks.x86_64-linux.fragments`.

`nix/runsc-test.nix` evaluates the NixOS module with `services.sealab.runscPackage` set and unset, and reads the line `Exec=` of the Runner's unit.
It is the flake's `runsc` check, available only on `x86_64-linux`, and does not require a machine: `nix build .#checks.x86_64-linux.runsc`.

`nix/tether-test.nix` boots two machines and checks what an `in` rule admits to a daemon when the peer is another machine.
It requires KVM and runs in about a minute as the flake's `tethers` check: build `.#checks.x86_64-linux.tethers.driver` and run it as shown above.

`nix/gate-machine.nix` is the machine of the gate, its volume and the image of its task, as the packages `gate-machine`, `gate-machine-volume`, and `gate-machine-image` (see "The machine").
`nix/gate-nix.nix` is the disk, the volume and the image of the Nix checks of the gate, as the packages `gate-nix-disk`, `gate-nix-volume`, and `gate-nix-image` (see "The Nix checks").

`nix/profile-test.nix` boots one machine without a sealab module and checks that a user can install sealab with a profile even though `/usr/bin` does not contain any of the programs.
It requires KVM as the flake's `profile` check: build `.#checks.x86_64-linux.profile.driver` and run it as shown above.

`tether/tests/vm/two-machines.nix` is the flake's `sealab-tether-two-machines` check (see "sealab-tether").
`tether/tests/vm/host-scripts.nix` is the flake's `sealab-tether-host` check (see "sealab-tether").

- The package version for a Go binary comes from `CHANGES.md` (`nix/version.nix`).
  It matches the Nix build version described in `docs/reference/command-line.md`, "Which build a binary is", without the `v` prefix: `0.1.0` where `sealab version` prints `v0.1.0`.
  A commit after a release tag that does not add an entry keeps the release version, and the commit printed by `sealab version` distinguishes the two.
  `sealab-bridge` and `sealab-tether` use the versions from their `Cargo.toml` files.
  On a host with Nix, `nix-instantiate --eval --strict nix/version-test.nix` returns `true` when the rule passes all its cases.
- The source for a Go binary consists of `go.mod`, `go.sum`, `changes.go`, `CHANGES.md`, `cmd`, `internal`, and `service`, and its package version includes nothing else from the flake tree except the day and whether the tree has changes.
  As a result, a new commit rebuilds a service binary when it changes one of those files, `flake.lock`, or the build in `nix/packages.nix`, or when the package version changes.
  That version changes with the day, except for a release version such as `0.1.0`, which does not include a day.
  When no entry appears above the newest version heading, a tree with changes and its commit have different versions, so the commit rebuilds each service.
- The `sealab` binary also includes the commit and its date, which `flake.nix` passes to the linker for `sealab version`.
  `nix/packages.nix` also passes `nix` for the `built by` line.
  Therefore, each new commit rebuilds `sealab` and the images that contain it: `sealab-image` and every task image.
- `vendorHash` is the hash of the modules listed in `go.mod`.
  After changing `go.mod` or `go.sum`, `nix build` fails and prints the new hash, which goes into `nix/packages.nix`.
  Only a host with Nix and network access can find it; a task has neither.
- `devModules` in `nix/packages.nix` fetches the `go.mod` modules for `dev-image` using its own hash.
  After changing `go.mod` or `go.sum`, set that hash to `lib.fakeHash`, run `nix build .#dev-image`, and copy the hash it prints.
- Each Go binary build runs the tests for its own command.
  The `sealab-svc-git` build also runs the `internal/gitservice` tests, `sealab-svc-items` also runs `internal/itemservice`, and `sealab-svc-telemetry` also runs `internal/telemetry`.
  The `sealab` build skips two tests that run `sleep` and `cat` from `/usr/bin` or `/bin`, because a Nix build environment provides only `sh` there.
- `flake.lock` pins nixpkgs.
  Run `nix flake update` on a host with network access to update it.

### The image for work on sealab

The `dev-image` package builds the `localhost/sealab-dev:dev` image (see `docs/reference/agents.md`, "The image for the work").
On a host with Nix, run this command in the checkout to build and load the image:

```
nix build .#dev-image && ./result | podman load
```

Then bind the image in the root under a word such as `dev` so its realms can use it:

```
sealab realm bind --image dev=localhost/sealab-dev:dev
```

### The work environment

Work on sealab runs in one realm under `sealab/team` for each *track* (a line of work): `sealab/team/TRACK`.
So `sealab realm list` and `sealab top` show the services of the project in `sealab` apart from its work in `sealab/team`.
On the host, run this command in the checkout to create or update a track's realm:

```
nix run .#work-env -- TRACK
```

TRACK must start with a lowercase letter followed by lowercase letters or digits, with a maximum length of 44 bytes.
It cannot contain `-` because `src.TRACK` is a volume name.
The volume name also sets the maximum length: it has at most 48 bytes, and `src.` takes four of them.
The longer realm path does not change this, because each segment of a realm's name can have 63 bytes.

The root already has:

- The `sealab` realm, with `/s/agy`, `/s/gate`, `/s/git`, `/s/messages`, `/s/telemetry`, `/sys/realm`, `/sys/service`, and `/sys/task`.
- The names from before, `/git`, `/s/antigravity`, and `/telemetry/write`, in that realm too.
  The texts of `sealab/team` and of a track state them, because `realm apply` removes a bind that its text omits.
- The `/deps/go` and `/deps/crates` tethers and the `trace` volume in that realm.

`/s/gate` is the gate (see "The gate").
The host binds it in `sealab`, while `sealab/merge` serves the gate:

```
sealab realm bind sealab --bind /s/gate=./merge/gate/gate
```

Without that bind, also on a host that serves no gate, the command ends with status 1, and makes or changes no track.
Each task of a track can call `/s/gate/Check` and `/s/gate/List`, so the driver of a team runs the tests that its realm cannot run (`docs/team/driver.md`).

These commands on the host make the tethers, and give them to `sealab`:

```
sealab realm bind --tether /deps/go='out tls to proxy.golang.org:443; out tls to sum.golang.org:443' \
    --tether /deps/crates='out tls to index.crates.io:443; out tls to static.crates.io:443'
sealab realm bind sealab --tether /deps/go --tether /deps/crates
```

The command performs these steps, preserving anything that already exists:

1. If podman does not already have the `dev-image` image, the command loads it as `localhost/sealab-dev:HASH`, where HASH is the store-path hash of the program that writes the image.
   It also tags the image as `localhost/sealab-dev:dev`.
2. It binds the word `dev` to `localhost/sealab-dev:dev` in the root, and binds `dev` in the `sealab` realm.
   The word points to the `dev` tag rather than HASH: each commit produces a new image because its `sealab` binary includes the commit, and the Linker refuses to change a word's source while a task runs in a realm that has that word.
   The bind of this step reads the image again, so a running task keeps its current image and the next task uses the new one.
3. For a new track, it creates the `team/TRACK` directory in the `trace` volume using a temporary `sealab/TRACK-setup` realm, which it then removes.
4. It makes or changes the realm `sealab/team`, with the text `sealab` of `nix/work-env.json`.
5. It creates the `src.TRACK` volume, owned by `sealab/team`.
6. It makes or changes the realm of the track, with the text `sealab/team` of `nix/work-env.json`.
7. If the clone does not exist yet, it clones `sealab::s/git` to `/vol/src/sealab` with git.
   If the clone does not have `.jj`, it runs `jj git init --colocate` in the clone.

Each of steps 4 and 6 is `sealab realm apply` without `--replace` (see `docs/reference/realms.md`, "A realm's inside as a text").
`apply` acts in the realm of its task, so step 4 runs in a task of `sealab` and step 6 in a task of `sealab/team`.

The realm `sealab/team` holds what each track needs and lends it: the word `dev`, the names above, the two tethers, and the part `trace/team` of the `trace` volume as its volume `trace`.
It has no daemons, variables, or limits of its own, and no work runs in it: its one task is the short `apply` of step 6.
The limits of `sealab` and of each track apply.

The realm of a track has one image, `dev`, for every task: agents of any harness, plain commands, Go, and Rust.
The word `dev` replaces the `agent`, `work`, and `base` words used in other realms.
The image holds the modules of `go.mod`.
The realm holds `/deps/go`, so `go get MODULE@VERSION` fetches any other module (`docs/reference/agents.md`, "Go modules for a realm").
`GOMODCACHE=/vol/src/gomodcache` keeps the modules for the next task, and for a realm below that has the `src` volume and the same variable.

The realm has `/s/agy` for `agy` and `/s/messages` for `claude`.
`codex` requires `/s/responses`, which a track does not have.
`images/agent/Containerfile` defines each harness version and the checksums for `claude` and `agy` via `ARG`, which the flake reads (`nix/packages.nix`, `containerArg`), while the two checksums for `codex` are in `nix/packages.nix`.
A commit that changes those values produces a new image, and running `nix run .#work-env -- TRACK` in that checkout loads it.

`nix run .#work-env -- --text TRACK` prints the two texts, each under the realm that it applies to, and does nothing else.
The texts specify the exact state of `sealab/team` and of `sealab/team/TRACK`: any variable, word, or volume that a stated realm has but its text omits is removed.
To see what an existing realm has, run `sealab realm show sealab/team/TRACK` on the host.

The command exits with status 3 if any difference remains, and lists each remaining difference:

- While a task runs in `sealab/team/TRACK` or in a realm below it, the Linker refuses any change that removes something from the realm, leaving the realm unchanged.
- While a task runs in any track, the Linker likewise refuses such a change of `sealab/team`.
- While any track has something that the text of `sealab/team` removes, the Linker refuses the change of `sealab/team` even when no task is running.
  The command changes `sealab/team` before the track, so the first run after a change that only removes something ends with status 3.
  Run the command once for each track, and then once more for any one of them.
  When the new text also adds something to `sealab/team` that the track takes, the refusal leaves out the addition too, and each run ends with status 1 and leaves the realm of the track as it was.
  In that case, first add it on the host, for example with `sealab realm bind sealab/team --bind /NAME`, and then run the command once for each track and once more.
- While a realm below `sealab/team/TRACK` has something that the text removes, such as the `agent` word or the `gomod` volume of an earlier team, the Linker refuses the change even when no task is running.
  The `work` and `review` realms from an earlier team are examples of this: after reading their reports, remove them with `sealab realm remove sealab/team/TRACK/work` and `sealab realm remove sealab/team/TRACK/review`.

For the other cases, run the command again after those tasks have ended and those realms are removed.

To roll back to an older image, point the `:dev` tag to the older tag, and bind the word again:

```
podman images localhost/sealab-dev
podman tag localhost/sealab-dev:OLD localhost/sealab-dev:dev
sealab realm bind --image dev=localhost/sealab-dev:dev
```

The next run of `work-env` moves the tag and the word to the image of its checkout.

To remove a track, remove its realm (which stops its tasks), and then remove its volume:

```
sealab realm remove sealab/team/TRACK
sealab volume remove --realm sealab/team src.TRACK
```

The track's records remain in the `team/TRACK` directory of the `trace` volume.

A track that an older checkout made is the realm `sealab/TRACK`, with the volume `src.TRACK` of `sealab` and its records in `trace/TRACK`.
`work-env` neither moves nor removes them.
To remove such a track, run `sealab realm remove sealab/TRACK`, and then `sealab volume remove --realm sealab src.TRACK`.
