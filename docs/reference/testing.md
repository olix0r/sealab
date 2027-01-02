# Which tests a change needs

This table says which tests a change to each component needs.
People read it, and the gate reads it from the commit that it tests (see `docs/reference/building.md`, "The gate").

| Component | Paths | What runs | By hand, on the host |
|---|---|---|---|
| Documents | `docs/` `*.md` | `.` `./internal/cli` `./release/pack` `./ci/gate:^TestTheImageOf` `./ci/gate:^TestTheTableOfTheRepository$` | |
| The brief of a team's driver | `docs/team/driver.md` | `nix:work-env` | |
| The list of changes | `CHANGES.md` | `./ci/merge:^TestTheEntriesOfABranchGoAboveThoseOfMain$` | |
| Site | `site/` | `./site` | |
| Go code | `*.go` | `direct` `./internal/runner:^TestCore` `./ci/gate:^TestTheTableOfTheRepository$` | |
| What holds a realm together | `internal/linker/` `internal/paths/` `internal/host/` | `users` | |
| The gate | `ci/gate/` | `./ci/gate` `./ci/merge` | |
| Runner | `internal/runner/` | `users` | |
| Go that the command line reads | `internal/front/harness.go` `internal/runner/linker_test.go` | `./internal/cli` | |
| Go that the top package reads | `internal/cli/install.go` | `.` | |
| The program that other tests build | `cmd/sealab/` | `./internal/cli` `./release` `nix:sealab` | |
| Services whose tests the build with Nix runs | `cmd/sealab-svc-anthropic/` `cmd/sealab-svc-antigravity/` `cmd/sealab-svc-git/` `cmd/sealab-svc-items/` `cmd/sealab-svc-openai/` `cmd/sealab-svc-telemetry/` `internal/gitservice/` `internal/itemservice/` `internal/telemetry/` | `nix:svc-anthropic-image` `nix:svc-antigravity-image` `nix:svc-git-image` `nix:svc-items-image` `nix:svc-openai-image` `nix:svc-telemetry-image` | |
| The version of a build | `internal/version/` | `./release` | |
| Tether | `tether/` | `./internal/linker:^TestAnAskedRun` `./internal/runner` `./internal/host/install:^TestTheReferenceOfTheTether` `./service:^TestTheReferenceOfTheTether` `cargo:tether` `nix:sealab-tether` `nix:tethers` `nix:sealab-tether-two-machines` `nix:sealab-tether-host` `nix:sealab-tether-debug` | |
| Bridge | `bridge/` | `./internal/linker:^TestACallCrossesABridge` `cargo:bridge` `nix:sealab-bridge` `nix:nixos` | `bridge/try.sh` |
| Versions of the Rust programs | `tether/Cargo.*` `bridge/Cargo.*` | `.` `cargo:tether` `cargo:bridge` | |
| Units | `units/` | `.` `./internal/cli` `./internal/host/install` | |
| Nix | `nix/` `flake.*` | `.` `./internal/cli` `./images/agent` `./ci/gate:^TestTheImageOf` `./ci/gate:^TestTheTableOfTheRepository$` `nix:switch` `nix:attrs-refused` `nix:fragments` `nix:runsc` `nix:work-env` `nix:dev-image` `nix:tethers` `nix:sealab-tether-two-machines` `nix:sealab-tether-host` `nix:nixos` `nix:profile` | |
| Modules | `go.mod` `go.sum` | `everything` | |
| All else | `images/` `docs/reference/testing.md`, and each path that no row names | `everything` | |

## Two levels

The gate tests at two levels.
The container level is the suite in containers and the machine that runs what the suite skips, for each change.
The machine level is the build with Nix in a sandbox, in a machine of its own, and the checks of the flake, for the changes whose rows name them.
Each run that the gate starts of `main` has both levels, with the checks `switch`, `attrs-refused`, `fragments`, `runsc`, `work-env`, `dev-image`, `sealab-tether-debug`, `tethers`, `sealab-tether-two-machines`, `sealab-tether-host`, `nixos` and `profile`.

## Before and after the merge

Before the merge, a change runs the tests of its rows.
For most Go code these are the tests of the changed package, those of the packages that import it, and the core set.
The core set is the tests of `internal/runner` whose names start with `TestCore`.
It holds what sealab promises, over a real Linker, Runner and podman: a task is closed, it reaches what its realm holds and no more, it lives once through, a tether keeps the rest out, a service keeps its secret, a restart of the Runner loses no output, and the sandbox works.
Keep it short: it runs for each change of Go code.

After the merge, the gate runs everything on the tip of `main`.
So `main` can hold a fault until that run finds it, and the merge queue then lands only a repair.
Install, release and publish the commit that `tested` of the gate's `List` names, which passed everything.

## How the gate reads it

The change is what differs between the commit and its merge base with the remote's `main`.
A changed file takes each row whose paths name it, and the run has what all these rows need.

- A path that ends in `/` names each file below that directory.
  A path with no `/` names a file by its last part, anywhere, such as `*.md`.
  Each other path names one file.
- A word of "What runs" is `everything`, `users`, `direct`, a package by its directory, such as `./internal/cli`, `cargo:tether` or `cargo:bridge`, or `nix:NAME`.
  A package can have a pattern of test names after a colon, and then the run has those tests alone.
  A pattern is a regular expression, and it has no `|`, which ends a cell.
  A pattern that names no test runs the whole package.
- `cargo:DIR` runs the Rust tests of the crate in `DIR`, and `everything` runs those of both crates.
- `nix:NAME` builds with Nix the check `NAME` of the flake, and runs its test driver when it has one: `switch`, `attrs-refused`, `fragments`, `runsc`, `work-env`, `dev-image`, `sealab-tether-debug`, `tethers`, `sealab-tether-two-machines`, `sealab-tether-host`, `nixos` or `profile`.
  `nix:` with the name of a package of the flake builds that package: `sealab-tether`, `sealab-bridge`, `sealab`, or one of the images `svc-*-image`.
  The build of a Go program runs the tests of its command in the sandbox, which has no `/usr/bin`, no network and few programs, so a test can pass in the suite and fail there.
  `everything` has all these checks when the change has a file that they build or read, and else none:
  - a file below `nix/`, `tether/`, `bridge/` or `units/`, a `flake.*`, `go.mod` or `go.sum`;
  - `images/agent/Containerfile`, `images/sealab/sealab.py` or `images/sealab/sealab-agy-login`, which the recipes read;
  - a file below `cmd/`, because the build of a program runs its tests;
  - a file of another package that a program of `cmd/` or its tests hold, but not the tests of that package.

  A Markdown file of the Go code does not count.
  A run that `full` asks for, and a run of a commit on `main`, has all these checks in each case.
  A commit with no `flake.nix` has none.
  A run asks for no check that the `flake.nix` of its commit does not define.
  A fault that only a skipped check finds reaches `main`, and the next whole run of `main` files it as the item `main-fails`.
- `users` is each package that uses the package of the changed file, in its code or in its tests, and that package itself.
  The gate asks `go list` at the commit, and also at the merge base when the change removes a file.
  For a `_test.go` file it is the package of the file alone, because no package can import a test file.
  When the change removes the file and its package, `users` adds no package for it.
- `direct` is the package of the changed file and each package that imports it itself, in its code or in its tests.
  For a `_test.go` file it is the package of the file alone, as with `users`.
  When a row of the change also names some tests of a package that only `direct` adds, and the change has no file of that package, the package runs those tests alone.
- A run has `gofmt` and `go vet` when the change has a Go file.
  It builds `sealab-tether` or `sealab-bridge` when it has a package that the rows of the source of that program name.
  The machine boots only when a Go test of the run skipped.

The whole suite runs in each case of doubt:

- the commit is on `main`, or has no merge base with it;
- no row names a changed file;
- the change has `docs/reference/testing.md`, or a file of a row that says `everything`, such as one below `images/`;
- the table is not in the commit or does not parse;
- a row names a package that the commit lacks;
- `go list` cannot tell, or no package holds a changed Go file;
- the rows and the change leave no package to run.

A result says in `covers` whether the run was whole, the rows that chose, the Nix checks and builds that it had, the packages, the crates and the Nix checks and builds that it left out, and the checks of the last column.

## Add a row

Add a line to the table with the name of the component, its paths, what runs, and what is left for the host.
A test that reads a file of another package, or builds a program of another package, needs a row: put the file or the directory of the program in the paths, and the package of the test in "What runs".
`TestTheTableOfTheRepository` in `ci/gate` fails when a row names a path, a package or a test that is not there, when a test reads a file of another package and no row of that file runs it, and when a test names the directory of a program of another package, as a path that starts with `./` or `../`, and no row of that program runs it.
