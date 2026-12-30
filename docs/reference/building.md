# Layout, build and test

## Layout

The module is `tangled.org/olix0r.net/sealab`.
The packages for another module to import are `service` and `service/servicetest` (see `docs/reference/services.md`, "A service in Go").

- `cmd/sealab`: the binary `sealab`: the Runner, the Linker and the command line. Under other names it is git's helper (`docs/reference/git.md`, "The git service"), the proxy and the fronts of the harnesses (`docs/reference/agents.md`, "The proxy" and "The fronts").
- `cmd/sealab-svc-NAME`: the binary of one service: `git`, `items` and `telemetry`, and an inference service for each other NAME (`docs/reference/inference.md`).
- `changes.go` and `CHANGES.md`, at the top: what an operator must know at an update, which "sealab skill changes" prints, and "sealab skill upgrade" in part.
- `units.go`, at the top: puts the unit files of the Linker and the Runner into the binary.
- `internal/cli`: the command line, its help and the guide of an agent.
- `internal/linker`: the Linker, with the daemons.
- `internal/runner`: the Runner, which starts tasks as units of systemd.
- `internal/paths`: the rule that resolves a path in a tree of realms.
- `internal/cron`: the cron expression of a daemon.
- `internal/host`: what the programs of sealab know of the host: the names and the places of its units and programs, and the dial of the socket of a task.
  `install` below it holds the steps of `sealab host install`.
- `internal/find`: names the services of the system for a client, and says whether a path serves one. `findtest` below it is a stand-in for the Linker.
- `internal/connectclient`: the Go client of `connect/v1`. `connecttest` below it is a stand-in for the Linker.
- `internal/inference`: what the inference services share. A package below it holds what is of one provider.
- `internal/gitservice`: the git service and git's helper.
- `internal/itemservice`: the service of a list of open items (`docs/reference/services.md`, "A list of open items").
- `internal/hop`: the headers of one hop of HTTP/1.1, and the headers of sealab's own, which start with `Sealab-`.
- `internal/printable`: takes from a text what would command a terminal.
- `internal/proxy`, `internal/inbox` and `internal/front`: the proxy of a task, its inbox and the fronts (`docs/reference/agents.md`).
- `internal/telemetry`: the telemetry service, which needs cgo. `otlp` and `readapi` below it hold the names for a package that holds no store.
- `internal/top`: `sealab top` and the views (`docs/reference/views.md`).
- `internal/version`: says which build a binary is.
- `internal/rex`: the calls of the program `rex`. `rextest` below it is a stand-in for `rex`.
- `service`: what every service shares (`docs/reference/services.md`, "A service in Go"). `servicetest` below it checks a service.
- `bridge/`: the program `sealab-bridge`, a Rust package that the Go commands do not see (see "The bridge").
- `tether/`: the program `sealab-tether`, which carries the streams of a task in the place of podman's monitor and makes the network of a task with tethers, a Rust package that the Go commands do not see (see "sealab-tether").
- `images/`: one directory for each image, with its Containerfile. `images/sealab` also holds the module `sealab` for Python and the program that renews the login of `agy`.
- `site/`: `install.sh`, which installs a release, with its page `install.md`, and their tests. The public site serves copies of the two.
- `brand/`: the mark and its generator (`brand/README.md`).
- `demo/`: the demos (`docs/reference/demo.md`), and `demo/provider`, a stand-in for a provider.
- `release/`: the commands `release/build` and `release/check`, and their Go programs (`docs/reference/releasing.md`).
- `gomod/`: fills a Go module proxy for a realm (`docs/reference/agents.md`, "Go modules for a realm").
- `units/`: the Quadlet units of the Runner, the Linker and the telemetry service, and examples of a volume.
- `flake.nix`, `flake.lock`, `default.nix` and `nix/`: the packages, the modules and the test for Nix (see "A build with Nix").
- `docs/`: the documents. `docs/README.md` lists them.

## Build and test

```
go build ./...
go test -race ./...
```

`go test -race` needs cgo, so it needs a C compiler: with `CGO_ENABLED=0`, which is the default on a host with no C compiler, it fails with "-race requires cgo".

The tests of the Runner start real units of systemd and real containers, each test under names of its own (`sealabtest` and 12 random hex digits) that no installed Runner and no other run of the tests uses, and each test stops and removes what it made, by its exact name, also when it fails: so they run while the installed system runs, and beside each other.
They need the systemd user manager on the session bus and rootless podman with the image `docker.io/library/ubuntu:24.04`, and `localhost/sealab-nonroot:dev` for a task whose user is not root; a test whose need is missing skips.
The image `localhost/sealab-nonroot:dev` is `quay.io/podman/stable` with `USER 1000`: build it with `podman build -t localhost/sealab-nonroot:dev -` from the two lines `FROM quay.io/podman/stable` and `USER 1000` on standard input.

Some tests of `internal/linker` run the real `sealab-tether` with a Linker and real services, and skip without it.
They take the binary that `SEALAB_TETHER_BIN` names, and else `tether/target/debug/sealab-tether`: build it with `cargo build --locked --manifest-path tether/Cargo.toml`.

Three property tests in `internal/linker` draw sequences from a seed and compare the Linker with a model.
The head of each file says what it draws: `tree_test.go`, `propnames_test.go` and `propserve_test.go`.
A failure prints its seed.
`SEALAB_TREE_SEQUENCES`, `SEALAB_TREE_FROM` and `SEALAB_TREE_SEED` set the count, the first seed and the one seed of the test of the tree.
`SEALAB_TREE_NOSHRINK=1` prints its failure with no cut-down.
`SEALAB_PROP_CASES` and `SEALAB_PROP_SEED` set the count and the one seed of the two others.
Give a long run a timeout of its own, because `go test` stops a test binary after 10 minutes:
`SEALAB_TREE_SEQUENCES=20000 go test -timeout 60m -run TestTheLinkerAgreesWithTheModelOfTheTree -count=1 ./internal/linker/`.

The tests of the module `sealab` for Python, in `images/sealab`, need `python3` and skip without it.

The tests of `gomod` run `gomod/fill.sh` against Go's module proxy and Go's checksum database, and skip where the proxy does not answer, as in a task.

The tests that read a built image need the images of this build, and skip when podman or an image is missing.
A test checks the form of an image, and not that its binary comes from this build, so build the images again after a change of the code that they hold (see `docs/reference/install.md`, "Install").
The tests of `images/sealab` and `images/agent` that read a built image judge only the image that a variable names, and skip without it:

```
SEALAB_TEST_SEALAB_IMAGE=localhost/sealab:dev go test ./images/sealab/
SEALAB_TEST_AGENT_IMAGE=localhost/sealab-agent:dev go test ./images/agent/
```

The test of `internal/runner` that runs a task with the image `sealab` mounted takes the same variable:

```
SEALAB_TEST_SEALAB_IMAGE=localhost/sealab:dev go test -run Mount ./internal/runner/
```

`TestAHarnessSendsTelemetryThroughTheProxyAndTheLinker` in `internal/runner` runs a real session of Claude Code, and runs only when its caller sets the three variables that `telemetry_path_test.go` names.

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
`bridge/try.sh` is the end-to-end run, in a realm with two tethers (see its head).
When `SEALAB_TEST_BRIDGE` names the built binary, by an absolute path, the test of `internal/linker` that joins two Linkers with a bridge runs two of it over the loopback.
Without it, the test skips.

```
SEALAB_TEST_BRIDGE=$PWD/bridge/target/x86_64-unknown-linux-gnu/release/sealab-bridge go test -run Bridge ./internal/linker/
```

## sealab-tether

`tether/` needs Rust 1.87 or later with Cargo, and a linker (`cc`).
The Go build and the Go tests need neither.

```
cargo test --release --locked --manifest-path tether/Cargo.toml
cargo build --release --locked --manifest-path tether/Cargo.toml
```

The first command runs the tests that need no container.
They need a kernel with seccomp and Landlock ABI 6, which Linux has from 6.12.
The first build fetches the crates that `tether/Cargo.lock` names.

Two sets of tests need the host:

- The scripts of `tether/tests/host` need rootless podman, and no realm can run them.
- The test of two machines needs KVM. It is the check `sealab-tether-two-machines` of the flake, whose driver "A build with Nix" says how to run.

`tether/docs/reference.md`, "Tests", says how to run them.

A change says which tests it needs:

- A change of `tether/` alone runs the tests of `sealab-tether`.
  When it changes `tether/docs/reference.md`, it also runs `go test ./internal/runner ./service ./internal/host/install`, whose tests read that document.
- A change of Go alone does not run them.
- A change of the way that the Runner calls `sealab-tether`, or of the way that it starts a task or reads a log, runs the Go tests with `SEALAB_TEST_TETHER` set to the built binary.

Each task runs `sealab-tether`, which carries its streams or writes its logs, so the tests of `internal/runner` that start real tasks need the program.
When `SEALAB_TEST_TETHER` names it, by an absolute path, they run.
Without it, they skip.
One of them reaches `example.com` and `example.org`.
The binary that Cargo builds runs the `nft` and the `ip` of the host.

```
SEALAB_TEST_TETHER=$PWD/tether/target/release/sealab-tether go test ./internal/runner/
```

`tether/` stands alone: its build and its tests read no file outside it.
`nix build .#sealab-tether` checks this, because it builds and tests `sealab-tether` with no other file of the repository.
Without Nix, a copy of the directory does the same, where `DIR` is a path that does not exist:

```
cp -r tether DIR
cd DIR
cargo test --release --locked
```

## A version

A change that names a version has these steps:

1. Add the heading `## vMAJOR.MINOR.PATCH, DATE` to `CHANGES.md`, above the entries that came with the version.
   A prerelease has `-rc.N` after PATCH, as in `## v0.1.0-rc.1, DATE`.
2. Set that version in `tether/Cargo.toml` and `bridge/Cargo.toml`, and in the entry of the package in the `Cargo.lock` beside each.
3. Run `go test .`, which names each file that differs, and the version that it needs.

A tag of the same name makes the release, and an agent makes no tag.
`docs/reference/releasing.md`, "Publish", says how to make the tag.

## A build with Nix

`flake.nix` gives its packages for `x86_64-linux` and `aarch64-linux`.
Nobody has built the packages for `aarch64-linux`, and no test runs on that platform.
The flake needs Nix with the features `nix-command` and `flakes`.
On `x86_64-linux`, `sealab.tests.nixos` is the test of NixOS.

```
nix build .#sealab
nix run . -- help
```

`nix run git+https://tangled.org/olix0r.net/sealab -- help` builds and runs the command with no clone.
The package `sealab` holds the binary and the link `git-remote-sealab`.
The default package is a whole install, with all that `sealab host install` needs, for a profile (`docs/reference/install.md`, "With a profile"), so `nix run` of it builds all of that first.
It holds `bin/sealab`, `bin/sealab-tether`, `bin/sealab-bridge`, `bin/git-remote-sealab`, and `sealab.oci.tar` and `telemetry.oci.tar` in `share/sealab/VERSION`, where VERSION is what `sealab version` of that build prints.
The two files are OCI archives of the images of the packages `sealab-image` and `svc-telemetry-image`, with the names `localhost/sealab:VERSION` and `localhost/sealab-svc-telemetry:VERSION`.
The package `sealab-tether` holds the program that writes the log of each task and makes the network of a task with tethers, with the `nft` and the `ip` that it runs (`docs/reference/install.md`, "Tethers").
It is a dynamic binary from `tether/` alone, and its build runs the tests of `tether/` (see "sealab-tether").

The packages `sealab-image`, `base-image`, `agent-image`, `svc-anthropic-image` and `svc-telemetry-image` are the images `localhost/sealab:dev`, `localhost/sealab-base:dev`, `localhost/sealab-agent:dev`, `localhost/sealab-svc-anthropic:dev` and `localhost/sealab-svc-telemetry:dev`.
The package `sealab-image` holds the files that the image of `images/sealab/Containerfile` holds, as copies and not as links into the store.
The packages `svc-openai-image` and `svc-antigravity-image` are `localhost/sealab-svc-openai:dev` and `localhost/sealab-svc-antigravity:dev`.
The package `svc-items-image` is `localhost/sealab-svc-items:dev`, as `images/svc-items/Containerfile` builds it.
The package `agy-login-image` is `localhost/sealab-agy-login:dev`, with `agy`, the program `sealab-agy-login` of `images/sealab`, and what that program runs; it has no user and no entry point.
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

The package `dev-image` is `localhost/sealab-dev:dev`, the image for work on sealab (see "The image for work on sealab").
The base image has the same entry point, user and working directory as that of `images/base/Containerfile`, and its tools come from nixpkgs.
Its programs are in `/bin` alone, which is the whole `PATH`, and its `sh` is bash: a script that names `/usr/bin/python3` or `/usr/local/bin/sealab` does not run there.
The package `agent-image` stands on the same tools, with the build of Claude Code that `images/agent/Containerfile` names.
The image of the service holds the certificate authorities of nixpkgs at the revision of `flake.lock`, and not those of the host.
The binary of the telemetry service is built with cgo, as in "The build" of `docs/reference/telemetry.md`, but not static: its image holds the C library of nixpkgs that it links, and no certificate authorities.
`nix/packages.nix` holds the packages, and the function behind `lib.shellImage` of the flake, which makes the image of the agent with the tools of one shell.
`nix/home-manager.nix` and `nix/nixos.nix` are the two modules `services.sealab` (see `docs/reference/install.md`, "Install with Nix").
Both read the options of `nix/options.nix` and place the files of `nix/units.nix`: the unit files of the Linker, the Runner and the telemetry service, and the script of the unit `sealab-apply`, which calls the functions of `nix/switch.sh`.
The script of `sealab-apply` loads the images itself.
Do not add a unit of its own for the load that the Linker and the Runner require: a restart of it stops the two before the load, so a load that fails leaves them down.

`nix/nixos-test.nix` boots two machines of NixOS, one for each module, and its head says what it checks.
It is the check `nixos` of the flake, for `x86_64-linux` alone.

```
nix build .#checks.x86_64-linux.nixos.driver
mkdir -p DIR && XDG_RUNTIME_DIR=DIR result/bin/nixos-test-driver
```

The driver keeps the disks of its machines in `$XDG_RUNTIME_DIR`, and they grow to more than 4 GiB.
So `DIR` is an absolute path on a disk with that room: the directory of a login, `/run/user/UID`, is a small tmpfs that podman and sealab need, and no container starts while it is full.

The second command runs the machines with KVM, for a user that may open `/dev/kvm`, in about two minutes.
On a slow machine, set `SEALAB_TEST_SLOW=4` for that command: `made()` and `until()` of the test then wait four times as long, and its other waits stay as they are.
`nix flake check` runs the same test in a build of the Nix daemon.
On Ubuntu a build user may not open `/dev/kvm`, so the machines would run with no KVM, and nobody has run the test so: `nix flake check --no-build` evaluates each output and runs no test.

`nix/dev-image-test.nix` unpacks the image of `dev-image`, runs its tools, builds a small package with Cargo, and runs `go vet ./...` and `go build ./cmd/...` of the flake's tree with the module cache of the image.
It is the check `dev-image` of the flake, for `x86_64-linux` alone, and it needs no machine: `nix build .#checks.x86_64-linux.dev-image`.
It starts no container.

`nix/work-env-test.sh` runs the script of `work-env` with programs in place of `sealab` and `podman`, and holds its text of a track's realm (see "The work environment").
It is the check `work-env` of the flake: `nix build .#checks.x86_64-linux.work-env`.

`nix/switch-test.sh` tests the queue of `nix/switch.sh`, its tethers, and when it starts and stops telemetry, what it says of a refused realm and of the build of the Linker, with a program in place of `sealab`, and with no machine.
It is the check `switch` of the flake, and a build of the Nix daemon runs it in a second: `nix build .#checks.x86_64-linux.switch`.

`nix/attrs-test.nix` evaluates the module of NixOS with the option `attrs` on two realms, and wants the assertion that refuses it.
It is the check `attrs-refused` of the flake, for `x86_64-linux` alone, and it needs no machine: `nix build .#checks.x86_64-linux.attrs-refused`.

`nix/fragments-test.nix` evaluates the module of NixOS with the fragments `git`, `anthropic`, `openai` and `antigravity`.
It checks the binds of `/telemetry/write` in the realm `svc` and in each realm below it, with the telemetry service and without it.
It is the check `fragments` of the flake, for `x86_64-linux` alone, and it needs no machine: `nix build .#checks.x86_64-linux.fragments`.

`nix/tether-test.nix` boots two machines, and holds what an `in` rule admits to a daemon when the peer is another machine.
It needs KVM and runs in about a minute, as the check `tethers` of the flake: build `.#checks.x86_64-linux.tethers.driver` and run it as above.

`nix/profile-test.nix` boots one machine with no module of sealab, and holds that a user installs sealab there with a profile, although `/usr/bin` holds none of the programs.
It needs KVM, as the check `profile` of the flake: build `.#checks.x86_64-linux.profile.driver` and run it as above.

`tether/tests/vm/two-machines.nix` is the check `sealab-tether-two-machines` of the flake (see "sealab-tether").

- The version of the package of a Go binary comes from `CHANGES.md` (`nix/version.nix`).
  It is the version that `docs/reference/command-line.md`, "Which build a binary is", gives for a build of Nix, without the `v`: `0.1.0` where `sealab version` prints `v0.1.0`.
  A commit after the tag of a release that adds no entry has the version of the release, and the commit that `sealab version` prints tells the two apart.
  `sealab-bridge` and `sealab-tether` take the versions of their `Cargo.toml`.
  `nix-instantiate --eval --strict nix/version-test.nix`, on a host with Nix, gives `true` when the rule holds its cases.
- The source of a Go binary is `go.mod`, `go.sum`, `changes.go`, `CHANGES.md`, `cmd`, `internal` and `service`, and the version of its package holds no more of the flake's tree than its day and whether it has changes.
  So a new commit builds the binary of a service again when it changes one of these files, `flake.lock` or the build in `nix/packages.nix`, or when the version of the package changes.
  That version changes with the day, but the version of a release alone, such as `0.1.0`, holds no day.
  When no entry stands above the newest heading of a version, a tree with changes and its commit have two versions, so the commit builds each service again.
- The binary `sealab` also holds the commit and its date, which `flake.nix` gives to the linker for `sealab version`.
  `nix/packages.nix` gives it the word `nix` for the line `built by` too.
  So each new commit builds `sealab` again, with the images that hold it: `sealab-image` and each image of a task.
- `vendorHash` is the hash of the modules that `go.mod` names.
  After a change of `go.mod` or `go.sum`, `nix build` fails and names the new hash, and that hash goes in `nix/packages.nix`.
  Only a host with Nix and the network finds it: a task has neither.
- `devModules` in `nix/packages.nix` fetches the modules of `go.mod` for `dev-image`, with a hash of its own.
  After a change of `go.mod` or `go.sum`, set that hash to `lib.fakeHash`, run `nix build .#dev-image`, and take the hash that it names.
- The build of a Go binary runs the tests of its own command.
  That of `sealab-svc-git` runs those of `internal/gitservice` too, that of `sealab-svc-items` those of `internal/itemservice`, and that of `sealab-svc-telemetry` those of `internal/telemetry`.
  That of `sealab` skips two tests, which run `sleep` and `cat` from `/usr/bin` or `/bin`, where a build of Nix has only `sh`.
- `flake.lock` pins nixpkgs. `nix flake update` moves it, on a host with the network.

### The image for work on sealab

The package `dev-image` is the image `localhost/sealab-dev:dev` (see `docs/reference/agents.md`, "The image for the work").
On a host with Nix, in the checkout, this builds it and loads it:

```
nix build .#dev-image && ./result | podman load
```

The root then gives its realms the image under a word, such as `dev`:

```
sealab realm bind --image dev=localhost/sealab-dev:dev
```

### The work environment

Work on sealab runs in one realm below the realm `sealab` for each *track*, a line of work: `sealab/TRACK`.
On the host, in the checkout, this makes the realm of a track, or changes the one that is there:

```
nix run .#work-env -- TRACK
```

TRACK is a lower-case letter, then lower-case letters or digits, at most 44 bytes.
It holds no `-`, because `src.TRACK` is the name of a volume.

The root holds these already:

- The realm `sealab`, with `/git`, `/model/anthropic`, `/model/antigravity`, `/sys/realm`, `/sys/service`, `/sys/task` and `/telemetry/write`.
- In that realm, the tether `/net/crates`, and the volume `trace`.

The command does these, and each step leaves what is there:

1. It loads the image of `dev-image` into podman, when podman lacks it, as `localhost/sealab-dev:HASH`, where HASH is the hash of the store path of the program that writes the image.
   It also gives the image the tag `localhost/sealab-dev:dev`.
2. It gives the root the word `dev` for `localhost/sealab-dev:dev`, and the realm `sealab` the word `dev`.
   The word names the tag `dev` and not HASH: each commit changes the image, because the binary `sealab` in it holds the commit, and the Linker refuses a new source for a word while a task runs in a realm that holds it.
   A task that runs keeps its image, and the next task takes the new one.
3. It makes the volume `src.TRACK`, which `sealab` owns.
4. For a new realm, it makes the directory `TRACK` of the volume `trace`, through a realm `sealab/TRACK-setup` that it removes.
5. It applies the text of `nix/work-env.json` to the realm `sealab`, with `sealab realm apply` and no `--replace` (see `docs/reference/realms.md`, "A realm's inside as a text").
6. It clones `sealab::git` to `/vol/src/sealab` with git, when the clone is not there.
   It runs `jj git init --colocate` in the clone, when the clone has no `.jj`.

The realm has one image, `dev`, for every task: an agent of any harness, a plain command, Go and Rust.
The word `dev` stands for the words `agent`, `work` and `base` of other realms.
Go reads the modules of the image, so the realm has no volume `gomod`.
A module that `go.mod` does not name needs a new image.

The realm holds `/model/antigravity` for `agy`, as `/model/anthropic` for `claude`.
`codex` needs `/model/openai`, which a track does not have.
`images/agent/Containerfile` names the version of each harness, and the sums of `claude` and `agy`, by `ARG`, which the flake reads (`nix/packages.nix`, `containerArg`), while the two sums of `codex` are in `nix/packages.nix`.
A commit that changes them gives a new image, and `nix run .#work-env -- TRACK` in its checkout loads it.

`nix run .#work-env -- --text TRACK` prints the text and does nothing else.
The text is exact for the realm `sealab/TRACK`: a variable, a word or a volume that the realm has and the text lacks goes.
To see what a realm that is there holds, run `sealab task run --realm sealab IMAGE -- sealab realm apply --print`.

The command ends with 3 when something stays different, and names it:

- While a task runs in the realm `sealab/TRACK` or in a realm below it, the Linker takes no change of the realm that takes a thing away, so the realm stays as it is.
- While a realm below `sealab/TRACK` holds a thing that the text takes away, such as the word `agent` or the volume `gomod`, the Linker refuses the change, also when no task runs.
  The realms `work` and `review` of an earlier team are such realms: when their reports are read, remove each with `sealab realm remove sealab/TRACK/work` and `sealab realm remove sealab/TRACK/review`.

Run the command again when those tasks have ended and those realms are gone.

To go back to an older image, give the older tag the tag `:dev` again:

```
podman images localhost/sealab-dev
podman tag localhost/sealab-dev:OLD localhost/sealab-dev:dev
```

The next run of `work-env` moves both to the image of its checkout.

To remove a track, remove its realm, which stops its tasks, and then its volume:

```
sealab realm remove sealab/TRACK
sealab volume remove --realm sealab src.TRACK
```

The records of the track stay in the directory `TRACK` of the volume `trace`.
