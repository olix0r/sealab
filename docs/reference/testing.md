# Which tests a change needs

This table says which tests a change to each component needs.
People read it, and the gate reads it from the commit that it tests (see `docs/reference/building.md`, "The gate").

| Component | Paths | What runs | By hand, on the host |
|---|---|---|---|
| Documents | `docs/` `*.md` | `.` `./internal/cli` `./release/pack` `./ci/gate:^TestTheImageOfTheMachineHasOneName$` `./ci/gate:^TestTheTableOfTheRepository$` | |
| The list of changes | `CHANGES.md` | `./ci/merge:^TestTheEntriesOfABranchGoAboveThoseOfMain$` | |
| Site | `site/` | `./site` | |
| Go code | `*.go` | `users` `./ci/gate:^TestTheTableOfTheRepository$` | |
| Runner | `internal/runner/` | `users` | the two tests of `internal/runner` that need `example.com` |
| Go that the command line reads | `internal/front/harness.go` `internal/runner/linker_test.go` | `./internal/cli` | |
| Go that the top package reads | `internal/cli/install.go` | `.` | |
| The program that other tests build | `cmd/sealab/` | `./internal/cli` `./release` | |
| The version of a build | `internal/version/` | `./release` | |
| Tether | `tether/` | `./internal/linker:^TestAnAskedRun` `./internal/runner` `./internal/host/install:^TestTheReferenceOfTheTether` `./service:^TestTheReferenceOfTheTether` `cargo:tether` | `cargo test --locked --manifest-path tether/Cargo.toml` for the tests of a debug build, `podman unshare cargo test --release --locked --manifest-path tether/Cargo.toml --test cli -- --ignored`, `cargo test --release --locked --manifest-path tether/Cargo.toml a_flow_ends_when_its_far_end -- --ignored` on a host with an IPv4 route, the scripts in `tether/tests/host`, `nix build .#sealab-tether` |
| Bridge | `bridge/` | `./internal/linker:^TestACallCrossesABridge` `cargo:bridge` | `bridge/try.sh`, `nix build .#sealab-bridge` |
| Versions of the Rust programs | `tether/Cargo.*` `bridge/Cargo.*` | `.` `cargo:tether` `cargo:bridge` | |
| Units | `units/` | `.` `./internal/cli` `./internal/host/install` | |
| Nix | `nix/` `flake.*` | `.` `./internal/cli` `./images/agent` `./ci/gate:^TestTheImageOfTheMachineHasOneName$` `./ci/gate:^TestTheTableOfTheRepository$` | the Nix checks (`docs/reference/building.md`, "A build with Nix") |
| Modules | `go.mod` `go.sum` | `everything` | `nix build .#sealab` and `.#dev-image`, for the hashes of the modules |
| All else | `images/` `ci/gate/` `docs/reference/testing.md`, and each path that no row names | `everything` | |

## How the gate reads it

The change is what differs between the commit and its merge base with the remote's `main`.
A changed file takes each row whose paths name it, and the run has what all these rows need.

- A path that ends in `/` names each file below that directory.
  A path with no `/` names a file by its last part, anywhere, such as `*.md`.
  Each other path names one file.
- A word of "What runs" is `everything`, `users`, a package by its directory, such as `./internal/cli`, or `cargo:tether` or `cargo:bridge`.
  A package can have a pattern of test names after a colon, and then the run has those tests alone.
  A pattern is a regular expression, and it has no `|`, which ends a cell.
  A pattern that names no test runs the whole package.
- `cargo:DIR` runs the Rust tests of the crate in `DIR`, and `everything` runs those of both crates.
- `users` is each package that uses the package of the changed file, in its code or in its tests, and that package itself.
  The gate asks `go list` at the commit, and also at the merge base when the change removes a file.
  For a `_test.go` file it is the package of the file alone, because no package can import a test file.
  When the change removes the file and its package, `users` adds no package for it.
- A run has `gofmt` and `go vet` when the change has a Go file.
  It builds `sealab-tether` or `sealab-bridge` when it has a package that the rows of the source of that program name.
  The machine boots only when a Go test of the run skipped.

The whole suite runs in each case of doubt:

- the commit is on `main`, or has no merge base with it;
- no row names a changed file;
- the change has `docs/reference/testing.md` or a file below `ci/gate/`;
- the table is not in the commit or does not parse;
- a row names a package that the commit lacks;
- `go list` cannot tell, or no package holds a changed Go file;
- the rows and the change leave no package to run.

A result says in `covers` whether the run was whole, the rows that chose, the packages and the crates that it left out, and the checks of the last column.

## Add a row

Add a line to the table with the name of the component, its paths, what runs, and what is left for the host.
A test that reads a file of another package, or builds a program of another package, needs a row: put the file or the directory of the program in the paths, and the package of the test in "What runs".
`TestTheTableOfTheRepository` in `ci/gate` fails when a row names a path, a package or a test that is not there, when a test reads a file of another package and no row of that file runs it, and when a test names the directory of a program of another package, as a path that starts with `./` or `../`, and no row of that program runs it.
