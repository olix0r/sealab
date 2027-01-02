# Changes

What an operator of sealab, or an agent in a realm, must know or can use.
The newest entry is first.
A heading `## vMAJOR.MINOR.PATCH, DATE` names a version: the entries below it, down to the next such heading, came with that version.
A prerelease has the suffix `-rc.N`, with N from 1 and no zero in front, as in `v0.1.0-rc.1`, and comes before the version without it.
An entry has at most four parts: New, Do, Stop using and Going back.
An entry that is on `main` does not change: a later change has an entry of its own.
No heading on `main` changes: `sealab skill upgrade -` compares two lists by their headings.

The binary carries this file, and `sealab skill upgrade` gives the steps of an update, and of a step back.

## 2027-01-02: a change of the bridge leaves no check for the host

### New

The check `tethers` of the flake runs `bridge/try.sh` in its machine: a bridge between two realms through two tethers, and an outage of the far end.
The gate runs this check for each change of `bridge/`, so no change leaves a check to do by hand.

## 2027-01-02: the gate names the slow parts of a run

### New

A result of the gate has `slowest`, the 5 parts of the run that took longest.
The gate files the item `slow-runs` while a run of a part of the last 7 days took over 5 minutes.
The item groups these runs by the part that took longest.

### Do

Build the gate anew, and start it again.

## 2027-01-02: the gate tests a merge before the checks of teams

### New

`Check` of the gate takes `first=true`, which puts a commit ahead of the calls that wait without it.
The merge queue gives it with each call, so a merge waits for at most the one run that is under way.

### Do

Build the gate anew and start it again, and only then do the same with the merge queue: an older gate refuses `first`.

## 2027-01-02: `sealab realm unbind NAME` takes an inward name that still serves

### New

`sealab realm unbind NAME --bind /PATH` takes an inward name of the realm NAME, also when its path leads to a served name or to a realm.
Before, only a task of that realm took such a name.
The name goes by the rules of a bind of the maker: for example, a running task that reaches the path refuses the call.
`sealab realm bind NAME --exact` still keeps such a name.

## 2027-01-02: a `Bind` checks the volume service with one step at each realm

### New

A `Bind` no longer follows each path from the root to check the volume service.
In a deep tree with many names of one set, that held the Linker's lock for many seconds.
The `Bind` refuses the same calls with the same messages, but for a realm below one with more than 256 paths to one service of the system.
Such a realm keeps the first 256.
When a longer bind of a realm below leads a path beyond those, and a shorter bind of that realm gives the same name, the path no longer counts; without the shorter bind, it did not count before either.

### Do

Install.

## 2027-01-02: a `Bind` checks the lock of all locked realms in one walk

### New

A `Bind` no longer walks the realms above once for each locked realm.
In a tree with many locked realms, those walks held the Linker's lock for many seconds.
The `Bind` refuses the same calls.
A call that meets both a running task and the lock can now answer 403 for the lock, where it answered 400 for the task.

### Do

Install.

## 2027-01-02: a `Bind` finds the running tasks that it waits for with less work

### New

A `Bind` that adds or removes a bind no longer lists each path to it to find the running tasks that it must wait for.
In some large trees of realms, that list held the Linker's lock for many seconds and used gigabytes of memory.
The `Bind` now also takes a change that it refused before, when a longer bind two or more realms above a task takes the task's path first, so the path does not reach the changed bind.
It refuses the other calls.
The message of such a refusal can name another task or daemon than before.

### Do

Install.

## 2027-01-02: Ctrl-Z stops a job below a front again

### New

podman's init starts the program of a task with SIGTSTP, SIGTTIN and SIGTTOU blocked.
The fronts `claude`, `codex` and `agy`, `sealab-proxy` and `sealab proxy` unblock them for what they run, so Ctrl-Z stops a job on a terminal there.
A program of a task with none of these above it still has them blocked.

### Do

Build the images again, and the image `sealab` among them.

## 2027-01-02: a task runs with no proxy in front of it

### New

The Runner puts no `sealab-proxy` in front of a task.
A task runs the entry point and the command of its image, with podman's `--init` as its process 1 and with the `STOPSIGNAL` of its image.
A stop reaches the program of a task at once.
An entry point whose first word has the base name `sealab-proxy` still runs the proxy, so an image that you built before works.
The images `base` and `agent` have no entry point, and `tinker` starts its program with `sealab proxy /s/tinker -- COMMAND`.
So a task of `tinker` needs the service at `/s/tinker`, and `SEALAB_PROXY_TINKER_SERVICE` does not choose another path for it.
A task whose program is not found or cannot start ends with the status 1 and a line of `catatonit`, and not with 127 or 126.
Where the entry point is `sealab-proxy` or `sealab proxy`, as in `tinker`, the status is still 127 or 126, with a line of the proxy.
When the caller of an attached task leaves, the program gets SIGTERM, also where its image has another `STOPSIGNAL`.
The Runner sets `SSL_CERT_FILE` and `GIT_SSL_CAINFO` to its file of certificates when the task has that file, each only where neither the task, the realm nor the image sets it.
A command that Claude Code runs has no address for OTLP, since Claude Code removes the `OTEL_` variables: `sealab.span` needs none, and another exporter uses `sealab proxy /s/telemetry -- COMMAND`.
An inner `claude` or `agy` loses its model when the outer front ends first.
`sealab proxy PATH claude` does not choose the service of the model: `SEALAB_PROXY_ANTHROPIC_SERVICE=PATH claude` does.

### Do

A program with no front that called `127.0.0.1:4318`, `11811` to `11813` or `anthropic.sock` now needs `sealab proxy PATH -- COMMAND` to run it.
Install, and build the images again.
The host needs `catatonit`, which podman's `--init` runs.

## 2027-01-02: the gate runs each check of the flake

### New

The gate also runs the checks `attrs-refused`, `fragments`, `runsc`, `work-env`, `dev-image`, `sealab-tether-host` and `sealab-tether-debug` of the flake.
A change of `nix/`, `flake.*`, `go.mod` or `go.sum` leaves no check for the host.
A change of `tether/` leaves none either.
A change of `docs/team/driver.md` runs `work-env`, which reads it.

### Do

Build the gate anew, and start it again, before a commit with this table goes to it: an older gate refuses the new names (see `docs/reference/building.md`, "The gate").

## 2027-01-02: a team calls the gate itself

### New

The realm `sealab/team` and each track of work hold `/s/gate`, the gate.
The driver of a team calls `/s/gate/Check` on the commit that it pushed, when the change needs a test that its realm cannot run.
A team does not call `/merge`.

### Do

On the host, while `sealab/merge` serves the gate, bind it in `sealab`:

    sealab realm bind sealab --bind /s/gate=./merge/gate/gate

Then run `nix run .#work-env -- TRACK` for each track.
Without that bind, also on a host that serves no gate, the command ends with status 1, and makes or changes no track.

### Going back

Run `sealab realm unbind sealab/team/TRACK --bind /s/gate` for each track, and then `sealab realm unbind sealab/team --bind /s/gate`.

## 2027-01-02: a `Bind` can break a bind of a realm below

### New

A `Bind`, a `Bind` with `unbind` or `exact`, and each such call of `sealab realm apply` no longer check, in the realms below the realm that they name, that each right side leads somewhere, that no bind is below a server or below a service of the system, or that a realm with the volume service has the realm service.
The Linker can thus take a change that breaks a bind of a realm below.
These checks refuse nothing for it, and the answer names no such realm.
A change that puts a bind below a server still waits for a task whose path takes that bind, and is still refused for a locked realm whose path takes it.
A broken bind leads to no server and no set, or is below a server.
`/sys/service/List` and `sealab service list --realm NAME` give no entry for it, and a call to its path answers `unavailable`, and never reaches a shorter bind.
`sealab proxy` says that such a name is unavailable now, and gives no bind command for it.
`sealab view service` opens such a name, also on the host.
The path works again when something is there again.
A bind to a stopped daemon is not broken.
A realm below can now hold `/sys/volume` without `/sys/realm`: it can make volumes for itself, and can lend them to no realm.
A `Bind` with no `realm` waits for no task, so it can now break a path that a running task of a realm below uses.

### Do

To find a broken bind of a realm, run `sealab realm show NAME`, which marks the name.
To see why, run `sealab realm explain PATH --realm NAME`.

## 2027-01-02: a held realm with a secret stays locked, and the store of secrets opens on NixOS

### New

A realm that the Linker holds, at a restore or at a later check, and that has a secret in it or below it, stays locked.
A task cannot get a loan of a volume that the held realm owns or has, cannot call `Bind` of a realm above it, whatever the call changes, and cannot make a realm with its name beside it.
The host can do all three.
A realm also stays locked while a task with its secret can still run: until the Runner says that the task ended, or that its stop or removal landed.
The store of secrets opens on a NixOS host after a start of the Linker.

### Do

Install.
On NixOS, rebuild the host with the module.

## 2027-01-02: the gate's machine serves the names that two tests of the Runner need

### New

The machine of the gate serves `example.com`, `example.org` and `example.net`, so a change of the Runner leaves nothing for a check on the host.

### Do

Build the machine again and fill its volume, as `docs/reference/building.md`, "Build the machine", says.
In an older machine the two tests skip, and the result of the gate says so in `not_run` alone.

## 2027-01-02: each track of work runs below one realm, `sealab/team`

### New

`nix run .#work-env -- TRACK` makes or changes the realm `sealab/team/TRACK`, and not `sealab/TRACK`.
It first makes or changes the realm `sealab/team`, which lends each track what it needs.
No work runs in `sealab/team`: the command runs one short task of `sealab realm apply` there.
`sealab realm list` and `sealab top` then show the project's services apart from its work.
The volume `src.TRACK` of such a track belongs to `sealab/team`, so its clone and its caches start new.
Its records are in `trace/team/TRACK`.

### Do

If you keep a track with the name `team`, remove it first, as below: its realm is now the one above all tracks.
Run `nix run .#work-env -- TRACK` for each track that you keep, and start its next team in `sealab/team/TRACK`.
The command leaves an old `sealab/TRACK` and its volume as they are: it neither moves nor removes them.
When you need an old track no more, run `sealab realm remove sealab/TRACK`, and then `sealab volume remove --realm sealab src.TRACK`.

### Going back

Run `nix run .#work-env -- TRACK` in a checkout of the older version: it makes or changes `sealab/TRACK`.
The realm `sealab/team` and its tracks stay until you remove them.

## 2027-01-02: a change runs the tests near it before the merge

### New

A change of Go code runs the tests of its package, those of the packages that import it, and the core set: the tests of `internal/runner` whose names start with `TestCore` (`docs/reference/testing.md`, "Before and after the merge").
A change of the Linker, its paths, the Runner or the host still runs each package that uses it.
A change of the gate runs the tests of the gate and of the merge queue.
The gate runs everything after the merge, so `main` can hold a fault until that run ends.

### Do

Install, release and publish the commit that `tested` of the gate's `List` names, and not the tip of `main`.

## 2027-01-02: each harness has a private address

### New

`claude`, `codex` and `agy` each serve an address of their own, and share none with another proxy.
A harness keeps its address while its front runs, also when another harness of the task ends.
`claude` serves a unix socket in `/tmp/sealab-proxy`.
`codex` and `agy` serve a port of `127.0.0.1` that the system picks, and not `127.0.0.1:11811` or `127.0.0.1:11812`.
When the realm holds `/s/telemetry`, each front serves such a port for telemetry, and not `127.0.0.1:4318`, and names it in `OTEL_EXPORTER_OTLP_ENDPOINT`.
`claude` gives that variable to none of the commands that it runs.
With arguments that are no task, `codex` gets the provider `sealab` in its arguments: `model_provider = "sealab"` in `config.toml` chooses it.
A harness that a harness starts inherits the outer addresses that its environment names, and has them only while the outer front runs.
`codex` takes the address of its model from its arguments, so it keeps its own.
`sealab proxy PATH [--] COMMAND [ARG]...` keeps its fixed address.

### Do

Install, and build the images again.
The address that your `config.toml` names for the provider `sealab` has no effect under the front.

## 2027-01-01: the gate tests `main` whole after each merge

### New

The gate has two lanes: one for the calls of `Check`, and one for its own whole runs of `main`, with at most one run in each.
When `main` has moved and its tip has no whole result, the gate runs the whole suite on the tip, without `-race`; `--after-merge=false` turns these runs off.
`List` of the gate has `tested`, the newest commit of `main` that passed a whole run, and `main_failed`, the newest whole run of `main` when it failed.
While `main_failed` is there, the merge queue lands nothing, and `trouble` of its `List` says why.
`Merge` with `repairs_main=true` goes first in the line and lands, for the change that repairs or undoes the fault.
The lanes take turns at a realm that they share, and at the Nix part; a part also waits when the memory limit does not hold both lanes.
The documents name the realms `sealab/merge`, `sealab/merge/gate`, `sealab/merge/queue` and `sealab/merge/run`.

### Do

Build the gate and the merge queue again and start them again, as `docs/reference/building.md`, "The gate" and "The merge queue", say.
For the lanes to run their suites and machines at one time, make the realms `suite-main` and `machine-main` as `suite` and `machine`, and give `sealab/merge` the memory and the processes (`docs/reference/building.md`, "Setup" and "Add the machine").

## 2027-01-01: a harness, and a command that you name, get the proxy without the Runner

### New

`claude`, `codex` and `agy` serve the local address of their own model's service, and `127.0.0.1:4318` when the realm holds `/s/telemetry`.
They use an address that another proxy already serves for the same kind and path.
A front that serves an address stays the parent of its harness.
`sealab proxy PATH [--] COMMAND [ARG]...` serves the address of one service while COMMAND runs, and ends with its status.
`sealab.span` in Python sends its span to `/s/telemetry` over the realm's socket, and needs no proxy.

### Do

Install, and build the images again.
The Runner still starts `sealab-proxy` in each task.

### Going back

A version before has no `sealab proxy`: take it out of your scripts before the step back.

## 2027-01-01: the prefix or the spelling of a service name gives it no meaning

### New

The Linker, `sealab service call`, `sealab service describe` and the module for Python no longer read `sealab.realm`, `sealab.task`, `sealab.volume`, `sealab.telemetry.write` and `sealab.telemetry.read` as paths: each is a name like any other, and a daemon or a task can serve it.
The proxy of the agents takes the value of `SEALAB_PROXY_ANTHROPIC_SERVICE`, `SEALAB_PROXY_OPENAI_SERVICE`, `SEALAB_PROXY_ANTIGRAVITY_SERVICE` and `SEALAB_PROXY_TINKER_SERVICE` as a path, also a value with no `/`.
A volume name can start with `sealab`.
At its first start, the new Linker rewrites each record from before that holds one of the five names to hold its path, and a name that a caller gives after that stays as it is.

### Do

Before you install, write the path in each script, unit, Nix description and text of `sealab realm apply` that gives one of the five names: `/sys/realm`, `/sys/task`, `/sys/volume`, `/telemetry/write` and `/telemetry/read`.
Write the value of a variable of the proxy as a path, such as `/s/NAME` for `NAME`.
Then install, and build the images again.

### Going back

A version before reads each of the five names as a path again: before the step back, take away each service that you gave one of them.
A version before offers no volume whose name starts with `sealab`: copy what you need out of such a volume before the step back.

## 2027-01-01: the gate skips the Nix checks for a change that they cannot see

### New

A change that needs the whole suite, such as one of `ci/gate/` or of most files below `images/`, had the five Nix checks each time.
It now has them only when it touches a file that they build or read (`docs/reference/testing.md`, "How the gate reads it").
`covers.no_nix` of a result says when a whole run left them out.
A call of `Check` with `full=true`, and a commit on `main`, still has the five.

The list can miss a file that a check needs.
Such a fault reaches `main`, and the daily run of `main` finds it and files the item `main-fails`.

### Do

Build the gate again and start it again, as `docs/reference/building.md`, "The gate", says.

## 2027-01-01: the Nix part of the gate runs beside the suite

### New

The gate runs two test drivers of the Nix checks at one time.
Its documented limits of memory let the Nix part run beside the suite and the machine: 38G for `sealab/ci` and 12G for `sealab/ci/gate/nix`.
Before, the Nix part waited for the end of the suite.

### Do

Set the limits while the gate runs nothing, when the realm above `sealab/ci` and the host have the memory:
```
sealab daemon stop --realm sealab/ci/gate gate
sealab realm bind sealab/ci --memory 38G
sealab realm bind sealab/ci/gate/nix --memory 12G
```
Then build the gate again and start it again, as `docs/reference/building.md`, "The gate", says.

## 2027-01-01: Follow of a narrow path reads less of a large telemetry store

### New

`Follow` of a path with few exports, such as one task, or with none, no longer reads the whole export table of the telemetry store.
On a large store, `sealab view span` and the other views that call `Follow` answer sooner.
`Follow` with `last`, and `Follow` of a wide path such as `/`, also answer sooner.

## 2027-01-01: the gate uses the race detector once a day

### New

A run of the gate for a commit has no `-race`, so its answer comes sooner.
The daily run of `main` has `-race` on the whole suite, and `covers.race` of its result is true.
A data race can reach `main`: the daily run then files the item `main-fails`, and only a daily run that passes closes it.

### Do

Build the gate again and start it again, as `docs/reference/building.md`, "The gate", says.
Before a release, look for the item `main-fails`.

## 2027-01-01: sealab's tools look at new names of services

### New

A convention names services: `/s/...` is a job that a client depends on, `/sys/...` is sealab, and any other path is the project's own (`docs/realm-contract.md`, "The names of services").
The tools look at `/s/agy`, `/s/telemetry` and `/sys/telemetry/read`, and no longer at `/s/antigravity`, `/telemetry/write` and `/telemetry/read`, and a server of package `service` pauses after a `not_found` for `/s/telemetry`.
The gate and the queue take `sealab::s/git` with no `--remote`, and the gate files at `/s/items` when its realm holds a list there, else in one that it finds by protocol, as before.

### Do

The pairs of `OLD` and `NEW` are `/git` and `/s/git`, `/items/NAME` and `/s/items`, `/s/antigravity` and `/s/agy`, `/telemetry/write` and `/s/telemetry`, and `/telemetry/read` and `/sys/telemetry/read`.
Bind before you install, and before a gate or a queue builds this version: a realm directly below the root that holds `OLD=SOURCE` gets `NEW=SOURCE` beside it with `sealab realm bind REALM --bind NEW=SOURCE`, where SOURCE is the member `given` of `sealab realm show REALM --json`, and not the column `SOURCE`; then each realm below it that holds `OLD` gets `NEW`, from the top down, with `--bind NEW`, or with `--bind NEW=PATH` where the realm above holds the service at another PATH.
Keep each old bind, also in a text of `sealab realm apply`, which removes a bind that the text omits.
Where `OLD` is a set, `NEW` takes one server in it, such as `/s/git=/git/sealab`; on a host with telemetry, a realm with the set `/sys` binds `/s/telemetry=/sys/telemetry/write`, and one with the set `/telemetry` binds `/s/telemetry=/telemetry/write` and `/sys/telemetry/read=/telemetry/read`.
At the root, bind each name below `/s` that the host offers and `sealab realm show` does not list yet, as you bind `/s/messages`: no install and no Linker makes one (`docs/reference/install.md`, "The names below /s"). For the spans of sealab's servers:
```
sealab realm bind --bind /s/telemetry=./sys/telemetry/write
```
`sealab realm show` then lists `/s/telemetry`, and a realm takes it with `--bind /s/telemetry`; without it, no realm directly below the root takes that short form, and a server whose realm lacks the name sends no span: one of package `service` writes one line in its log.
Then install, build the images again, and make each daemon again whose arguments name an old path.
In a Nix description, state the new names: its fragments bind only their servers' realms, and give the root `/svc/NAME`.

### Going back

Before the step back, bind the old names in each realm that was made with the new names alone; then install the version before, and build its images: the old binds serve it, and the new ones can stay.

## 2027-01-01: an open span in a trace shows how long it has run

### New

In the spans of `sealab top`, `sealab view trace`, `sealab view task` and `sealab view realm`, an open span shows `open` and then its age, such as `open 2h14m`, and the age counts up while the view is open.
A line of repeats with no ended span shows the age of its earliest open span.
An open span of a task that ended, or that the lists no longer hold, shows `open` alone.

## 2027-01-01: the merge queue asks the gate what stays for the host

### New

The merge queue no longer has a list of paths of its own that need a check on a host.
After the gate passes the joined commit, the queue reads `covers.host` of the result.
When it names something and the call did not give `host_checked=true`, the answer of `Merge` is `needs_host`, and `main` stays.
The new member `host_checks` of that answer holds the entries of the gate, word for word.
The member `files` is now for `conflict` alone.
A result with no `covers`, as from an older gate, also gives `needs_host`, and the answer says why in `why`.
When the gate cannot tell what stays for the host, as with a table that does not parse, `covers.host` now has an entry that says so, and no longer is empty.
A change below `tether/`, `bridge/`, `nix/` or `internal/runner/`, or of a file `flake.*`, now lands with no check on a host when the gate names nothing for it.
A second call with `host_checked=true` gets no second run of the gate while `main` stays, and `message` and `author` are the same.
When `main` has moved, the gate runs the new joined commit.

### Do

Build the gate and the merge queue again and start each again, as `docs/reference/building.md`, "The gate" and "The merge queue", says.

## 2027-01-01: a server with no `/telemetry/write` asks for it less often

### New

A server in Go of package `service`, in a realm that does not hold `/telemetry/write`, no longer asks the Linker for it for each batch of spans.
Each such ask was a span of the Linker and a row in the store.
After an ask is answered `not_found`, the server drops its spans with no ask for 10 minutes, and then asks again.
It says once that the realm holds no `/telemetry/write`, and writes no line for the spans that it drops in that time.
A bind of `/telemetry/write` that comes later takes effect at the next ask, so the spans of up to 10 minutes after the bind are lost.
Any other failure is tried again as before.

### Do

Build each program that uses package `service` again, and start it again.

## 2027-01-01: the gate runs the Nix checks

### New

A run of `ci/gate` runs the Nix checks that its change needs, and a whole run runs all five: `nix:switch`, `nix:tethers`, `nix:sealab-tether-two-machines`, `nix:nixos` and `nix:profile`.
A change below `tether/` also builds `nix:sealab-tether`, and one below `bridge/` builds `nix:sealab-bridge`.
A task of the realm `nix`, below the realm of the gate, boots a machine with Nix and builds them.
Each test driver then runs as a task of the realm `check`, with the image word `gate-nix`, with KVM, and with no network and no service.
A build or a check that fails runs once more, alone, and then fails the commit or counts as a flake, as a test does.
A build with no end after 40 minutes fails the commit with no second try.
A build whose last try the 75 minutes of all builds cut does not fail the commit, and the run then gives no result, unless another check or test failed and did not pass when it ran alone.
A machine that does not boot gives no result, and so does a download that does not answer in 3 builds.
`host` of a result no longer names these checks.
It still names `attrs-refused`, `fragments`, `runsc`, `work-env`, `dev-image` and `sealab-tether-host` for a change of the Nix files, and `dev-image` for one of `go.mod` or `go.sum`.
A test of a commit can no longer leave a tree that the gate cannot remove and that breaks each later run.

### Do

With no run under way, make the tether `/deps/nix`, the disk, the volume `tools`, the image `gate-nix`, and the realms `nix` and `check`, then build the gate again and start it again, as `docs/reference/building.md`, "The gate", says.

## 2027-01-01: the tethers of dependencies are `/deps/go` and `/deps/crates`

### New

Two tethers take the place of `/net/deps`, and lead to the same hosts.
`/deps/go` leads to the Go module proxy and to Go's checksum database, and `/deps/crates` to the registry of Rust crates.
A task of a realm with both reaches the hosts of both, and the work environment of a track holds both.

### Do

On the host, run these commands. The old tether can stay beside the new ones, and a running task does not block the commands:

```
sealab realm bind --tether /deps/go='out tls to proxy.golang.org:443; out tls to sum.golang.org:443' \
    --tether /deps/crates='out tls to index.crates.io:443; out tls to static.crates.io:443'
for r in sealab sealab/ci sealab/ci/gate sealab/ci/gate/fetch; do sealab realm bind $r --tether /deps/go --tether /deps/crates; done
```

Leave out the last three realms on a host with no gate, and run `nix run .#work-env -- TRACK` in the checkout for each track.

### Stop using

Remove `/net/deps` and `/net/crates` from each realm when no task runs in it or below it, and from the root when you no longer go back to an older checkout.

## 2027-01-01: a flood of peers takes no place of a task at the bound of openings

### New

The tether reserves half of its bound of openings for the task.
Peers of `in` allowances could take up to 32 places of that half while the tether ended their old flows to make room for new ones.
The tether then refused a new flow of the task with `full`, or reset a new connection of the task.
A busy host made this more likely.
The openings of the peers above their half now take no place of the half of the task.
When the half of the task is full, those openings still count against the 32 places above the bound, so a further connection of the task can be reset, and a further flow can be refused with `full`.

## 2027-01-01: a secret that the host stores encrypted can go to a task and to a daemon

### New

The host can keep a store of secrets, which is encrypted on disk, and its commands work on the host alone.
`sealab secret set NAME` reads a value from standard input and stores it, `list` prints the names, and `remove` removes a secret.
At a terminal, `sealab secret set` reads one line of at most 4094 bytes, and refuses a longer one with `invalid_argument`.
Give a longer value on standard input from a file.
A name is a path, such as `sealab/git/main`, and is a secret or a directory, and never both.
`sealab task run` and `sealab daemon new` take `--secret NAME[=SOURCE]`, from the host alone.
The task has the secret, or the directory SOURCE, at `/secrets/NAME`, read-only and in memory, and a task without the option has no `/secrets`.
A realm with a daemon or a task that has a secret is locked, and so is each realm below it.
A task can look at a locked realm, read output, stop and remove, and nothing else there.
No task can lend a volume that a locked realm has.
A call that the lock refuses gets the new code `permission_denied`.
Above a locked realm, a task gets it too for a change that reaches that realm, such as a bind below a name that the realm holds, or a change of `sandbox`.
`sealab host uninstall` removes the decrypted key of the store from the runtime directory.
`sealab secret recovery` makes a recovery key and shows it once, at a terminal.
`sealab secret recover` opens the store with that key after the TPM is cleared, or on another host that has a copy of the store.
`docs/reference/volumes.md`, "A secret that the host stores", has the steps and the limits.

### Do

Nothing, when you use no secret.
To use secrets, run `sealab host install` again, or switch the Nix module, because the unit of the Linker changes.
The host needs a TPM.
Then run `sealab secret set NAME`, and `sealab secret recovery`, and keep the recovery key away from the host.

### Going back

An older sealab gives no task a `/secrets`, and locks no realm.
Before you go back, remove each daemon that has a secret.

## 2027-01-01: the gate runs the Rust tests of the tether and the bridge

### New

A run of `ci/gate` runs `cargo test --release --locked` for `tether/` and `cargo test --locked` for `bridge/` when its change needs them, and a whole run runs both.
A Rust test that failed runs once more, alone, after the first tries.
When it then passes and `main` has it, `flaky` names it, the commit can pass, and the gate keeps and files the flake as it does that of a Go test.
When `main` lacks it, the commit fails with `new_flaky`.
Each `cargo test` of a crate has a limit of 10 minutes.
At the limit, a test that libtest named as running for over 60 seconds and that has no result counts as failed, and its second try has a limit of 3 minutes.
The other tests with no result run then too, or the commit does not pass.
A test binary that ends before its last line, code that does not compile and a limit with no test named fail the commit.
`passed`, `failed` and `not_run` count the Rust tests, and an `ignored` Rust test counts as not run.
A release build of `tether/` leaves out the tests that need a debug build, so run those by hand (`docs/reference/testing.md`).

### Do

With no run under way, build the gate again and start it again, as `docs/reference/building.md`, "The gate", says.

## 2027-01-01: a server under gVisor no longer loses its refusals

### New

A server that runs under `--sandbox` now gets its refusal of a connection to the client.
Before, the client got an empty reply, and `sealab` printed `unavailable: cannot reach the socket`.
A server now keeps the client's connection after it refuses it, until the Linker ends the delivery or 2 seconds pass.

The change is in each server: the Go package `service`, the Python module `sealab.serve`, `sealab-bridge` and `sealab-tether`.
A server has it when it runs with the new version of its part.

### Do

Build each image of a server that uses one of these parts again, bind its word again on the host, and restart each daemon that runs it.
A task takes the new `sealab-tether` when it starts after the update.

## 2027-01-01: one command of `sealab` asks `/sys/service` once

### New

In a realm that does not hold `/sys/service`, one command of `sealab`, and one start of its proxy, asks for `/sys/service` at most once.
A trace of a task in such a realm shows fewer asks that are refused with `not_found`.
A view that stays on the screen, such as `sealab top`, does not keep the answer, so it sees a later bind.

## 2027-01-01: a server keeps a connection that the Linker delivers

### New

Sometimes a server closed a good connection at its delivery, and the caller saw it break with no answer.
The server logged `the delivery ended with no SWITCHED: EOF`.
Rarely, a caller also got `unavailable: the server does not answer` in place of the server's refusal.
Both are repaired.
A server of your own that reads a delivery with a non-blocking read needs the same repair: `docs/reference/connect.md`, "The server's side".

## 2026-12-31: the root checks an image once, and a task runs it by digest

### New

When the host binds an image word of the root, the Runner resolves the full image name to the id of the image, the digest of its config, and reads the config once.
Each task of the word runs the image of that id, and a start asks podman nothing about the config of the image.
A bind of a word whose image the host does not hold, whose image has no layer or whose config is larger than 256 KiB is refused, and the word keeps its old image.
The Runner gives each bound image a name of its own, `localhost/sealab-bound:ID`, so that `podman image prune` and `podman untag` of your tags leave the image in place.
The Runner removes that name when no word leads to the image; for a full image name that the record of a realm held, it does so at the next start of the Linker after no realm holds that name.
`podman image prune --all` and `podman rmi --force` can still remove a bound image.
A start of a task of such a word is then refused, or the task fails, until you bind the word again.
A bind of the same name waits for no running task, because it changes no realm.

At its first start after the update, the Linker reads the image of each word of the root, so each word keeps the image that its name has then.

With the Nix module, a switch binds each image word of the description again, and removes an image that it replaced only when no word leads to it.

### Do

After you build or pull an image, bind its word again on the host with `sealab realm bind --image WORD=FULL_NAME`, for example `sealab realm bind --image dev=localhost/sealab-dev:dev`.
Until you do, each task of the word runs the image of the last bind.

A realm directly below the root whose record holds a full image name, from before the root held words, keeps the image that the name had at the first start after the update.
To give it new builds, bind a word of the root to that name, and then give the realm that word once with `sealab realm bind REALM --image WORD=ROOT_WORD`.

### Going back

The older Linker runs the image that a name has at each start, and it needs no bind.
It leaves the names `localhost/sealab-bound:ID`, which then keep images that you no longer use.
After the step back, this removes each such name and no other:

```
podman images --format '{{.Repository}}:{{.Tag}}' | grep '^localhost/sealab-bound:' | xargs -r -I{} podman untag {} {}
```

The command of "The daemons" in `sealab skill upgrade` needs the names that the newer Runner gives.
After the step back, restart each daemon whose task started before it.

## 2026-12-31: the span of a connection says what was asked and what it reached

### New

The Linker records on the span of each ask of a connection the path that the client asked for, and on a refusal its reason.
It cuts and cleans both.
For a start object of `/sys/task/Run` that is refused with `invalid_argument`, the reason is `the start object is refused`, with no text of the object; a refusal with another code keeps its message, which can quote a word of the object, such as the name of an image.
`Trace` of the telemetry service gives for such a span the path asked for, the caller's name of the service, the root's name of it, the status and the reason.
It gives the server's path only when that path is at or below the reader's realm, and then relative to it.
`sealab top` shows the names on the line of such a span, and the status and the reason of a refusal.
For a span that an older Linker wrote, `Trace` gives the names and the status of a refusal, and no path asked for and no reason.
`error` of `Trace` is now true for each refused ask, also with a status below 500 and also for a span that the store already holds.
The rows of `sealab view trace --json`, `view task --json`, `view realm --json` and `view span --json` have that text in `connect`.

## 2026-12-31: the renewal of the login of `agy` can write an access file beside the login

### New

When `SEALAB_AGY_ACCESS_DIR` names a directory, each run of `sealab-agy-login` keeps an access file there, at the name `antigravity-oauth-token`.
The access file holds `auth_method`, `token.access_token` and `token.expiry` of the login, and nothing else.
`sealab-svc-antigravity` serves from it, so the service needs no view of the token that renews the login.
A run writes the login first and the access file second, and the next run repairs an access file that is missing or differs from the login.
Without the variable, the program does what it did before.
With Nix, give the `antigravity` fragment a second directory, `access`, to turn this on.

### Do

Nothing, when you keep one directory.
To use two, build the image of the renewal again, give the renewal the second directory, and give the service that directory in place of the directory of the login.
A realm gets its volumes when it is made, so remove the realms of the service and of the renewal and make them again.
With the Nix fragment, set `access`, switch, remove `svc/antigravity` and `svc/antigravity-login`, and restart `sealab-apply` (`docs/reference/install.md`, "A fragment").

### Going back

An older `sealab-agy-login` writes no access file.
Before you go back, give the service the directory of the login again.

## 2026-12-31: the git service can refuse a rewind of the refs that `--forward-only` names

### New

`sealab-svc-git` takes `--forward-only PATTERN`, which may repeat and takes the patterns that `--allow` takes.
A push of a ref that such a pattern matches lands only when it is a fast-forward from a commit to a commit, or when the ref does not exist at the remote.
The service refuses any other push of the ref, also a forced one, and the remote does not change.
The option lets no caller push a ref: `--allow` does that.
Without the option, the service pushes as before.

### Do

To keep `main` from a rewind, give the service that may push it `--forward-only refs/heads/main`.

## 2026-12-31: the tests leave no podman volume behind

### New

A test that makes a podman volume removes it, also when the test fails.
At its start, a test package removes the volumes that an earlier killed run of its tests left.
It removes a volume only when the volume's name shows that the run that made it no longer lives.
A volume that the tests made before this change stays: the operator removes it.

## 2026-12-31: a write to a telemetry store at its bound no longer reads every export

### New

A write that removes the oldest exports to keep the store at `--max-bytes` no longer reads the index entry of every export in the store.
Before this change, the time of each such write grew with the count of exports, and with millions of exports `sealab-svc-telemetry` could hold a full processor core.
`--max-bytes` and `--max-rows-bytes` keep their meaning.

## 2026-12-31: a task under `sandbox` with no tether and no network has a loopback

### New

A task under `sandbox` with no tether and no network word has a loopback interface, `lo`, and no other interface.
A program in the task can listen on `127.0.0.1` and `::1`, and connect to it.
Before this change, such a task had no interface, and a bind of these addresses failed.
A task with a tether or with a network word starts as before.

## 2026-12-31: `sealab skill team` holds nothing of one deployment

### New

`sealab skill team` says the realm shapes of a team and how to run them, and nothing of one deployment or of one project's rules.
In its examples, each agent has one directory of a volume as its home, with `HOME`, so Claude Code keeps its own state there.
A session record, and the state of Codex or agy, still need the variable that `sealab skill agent` names.
The rules of a review are in a project's own files.
The images of the agents keep the skill `sealab` in the managed place of Claude Code, `/etc/claude-code/.claude/skills`.
Claude Code 2.1.354 reads it there whatever `HOME` and `CLAUDE_CONFIG_DIR` are, and in place of a user's skill of the same name.

### Do

If your team relied on the guide for its rules of review, write them in your project's files.
Build the images of the agents again.

## 2026-12-31: the Runner asks podman's own service

### New

The Runner starts `podman system service` at its own start, as a unit of systemd that ends when the Runner ends.
It asks this service for the lists of volumes and containers and for the inspection of an image, so a task starts sooner.
While the service does not run, a start of a task, the list of the host's volumes, and the making and removal of a volume get `unavailable`, and the Runner's log says so once.
The removal of a realm then answers with `done` false, and goes on when the service runs again.
The service's socket has the mode 0600.
The unit is `sealab-podman.service`, and the socket is `podman.sock` in the Runner's output directory.
The path of the socket is at most 107 bytes.
The units need no new mount and no new flag, and an install needs no new step.

## 2026-12-31: a task starts and ends sooner

### New

Before it starts a task's unit, the Runner asks the host at the same time for what does not depend on another answer.
A task that ends by itself has its container removed with one `podman rm`, in place of two.
A stop of a running task still runs two.

## 2026-12-31: a client of connect/v1 speaks HTTP/1.1 unless its caller asks for HTTP/2

### New

On a connection whose `Sealab-Wire` is `h2c`, the Go client of sealab speaks HTTP/1.1, unless its caller asks for HTTP/2.
A call in flight then holds a connection of its own, where calls on HTTP/2 share one.
A server needs no change, since a server that answers `h2c` accepts both.

## 2026-12-31: a server of `service` sends the spans of its calls in batches

### New

A server of `service` sends the spans that wait in one export, with at most 64 spans in each, so it loses fewer spans under load.
A server whose queue of spans is full writes one line with the count of the dropped spans, at most one each minute and one at its stop, in place of one line for each span.

## 2026-12-31: a benchmark of what each way of running costs

### New

`go run ./bench` on a host measures the same workloads in the bare host, in plain `podman`, in a task, and in a task under `sandbox`.
The network workloads also run in a task and in a task under `sandbox` with a tether.
It prints one table with each measure in each way and its ratio to the bare host, and writes one JSON file of every run.
`docs/reference/building.md`, "The benchmark", says how to run it and what it does not measure.

## 2026-12-31: the machine of the gate holds gVisor's `runsc`

### New

The machine of the gate holds `runsc`, so a run of `ci/gate` runs in it the tests of a task under `sandbox`, which skipped before.

### Do

With no run under way, build the machine and fill the volume `machine` again, as `docs/reference/building.md`, "The gate", says.
Until then those tests skip.

## 2026-12-31: the tree of `top` shows what runs under `sandbox`

### New

The tree of `sealab top` has a column `BOX`, right after `IMAGE`.
It holds `▣` on the line of each realm under `sandbox`, and on the line of each task and daemon of such a realm, also in a realm below it, and is empty on the other lines.
A task that its own start put under `sandbox` in a plain realm has no `▣`, because no list says so.
The column `DEV` no longer holds `▣`.
The line of a realm shows the words of its devices in `DEV`: one word, or the first and `+N` when it holds more, as in `kvm+1`.
A realm that shares its line with its one task or daemon, as `lab#lead`, shows the devices of that task or daemon there, as before.

## 2026-12-31: a host from the Nix modules can run tasks under `sandbox`

### New

The option `services.sealab.runscPackage` of the NixOS module and of the home-manager module gives the Runner the `bin/runsc` of a package, such as `pkgs.gvisor`.
The default is null: the Runner then has no `runsc`, and sealab refuses `--sandbox`, as before.

### Do

To run tasks under `sandbox` on a host with a module, set `services.sealab.runscPackage = pkgs.gvisor;`, and apply the configuration.

### Going back

Remove `services.sealab.runscPackage` from the configuration before you go back to an earlier sealab, whose modules have no such option.

## 2026-12-31: a task under `sandbox` with a tether uses gVisor's own network stack

### New

A task under `sandbox` with a tether uses gVisor's own network stack, and no longer makes socket calls to the host's kernel.
The kinds of socket that it can open are those of gVisor's stack.
Under `sandbox`, a UDP datagram that a tether refuses gets no answer and no error, and the tether writes its fact.
The tether bounds the rate of these facts (`tether/docs/reference.md`, "The facts").
Without `sandbox`, the send of such a datagram succeeds too, and a socket with a fixed peer reads the tether's ICMP error at a later call, when the tether sends one (`tether/docs/reference.md`, "UDP").

## 2026-12-30: the gate runs the podman and systemd tests in a virtual machine

### New

A run of `ci/gate` has a third task. It boots one virtual machine with KVM, and runs in it the tests that the suite skipped for want of podman, systemd or a program.
`Check` gives one result for both places. `not_run` counts the tests that ran in neither, and `Log` gives the reason for each.
A machine that does not boot, or a test with no line in the output, breaks the run: it is never a pass.
A gate with no realm `machine` works as before, and its result says that the machine part did not run.
A fetch of the crates that meets its time limit is tried a bounded number of times. Then the run is broken, and the next commit goes on.

### Do

Build the machine and put it in its volume, make the realm `machine`, give `sealab/ci` the memory, and build the gate again, as `docs/reference/building.md`, "The gate", says.

## 2026-12-30: the task of a tether has a network namespace of its own

### New

A task with a tether has a network namespace of its own, which a veth pair joins to the namespace of the tether.
The tether answers a UDP datagram to a port that no `out udp` allowance names with an ICMP error, administratively prohibited.
A datagram to port 53, or from a port that an `in udp` allowance claims, gets no such error.
A datagram to a port that an allowance names, at an address that none permits, is dropped with no error, as before.
The send of a refused datagram no longer fails with "operation not permitted".
A connected socket reads the error at a later call, as "no route to host" over IPv4 and "permission denied" over IPv6, and an unconnected one does not read it.
The kernel bounds the rate of these errors, so of a burst of refused datagrams the first get one.
A `ping` of a process in group 0, and a packet of each protocol but TCP and UDP, leaves the task and is dropped, and its send no longer fails.
A process with no group 0, as in the images of sealab, gets no ping socket: its `ping` fails with "permission denied", as before, and has no fact.

### Do

Install `sealab-tether` with `sealab`, as at each update, and do nothing more.

## 2026-12-30: a realm or a task under `sandbox` runs under gVisor's `runsc`

### New

`sealab realm new`, `sealab realm bind` and `sealab task run` take `--sandbox`.
The tasks of a realm with `--sandbox`, and of each realm below it, run under gVisor's `runsc`, so they do not call the host's kernel directly.
`sealab task run --sandbox` runs one task in this way in a realm that is not under `sandbox`.
`sealab realm apply` takes the member `sandbox`, and `sealab realm show` says that a realm is under `sandbox`.
`sealab realm show NAME --json` of a realm directly below your own gives `sandbox_given` when the realm has the member of its own.
The way a task runs without `sandbox` does not change.
Under `sandbox`, a file lock does not cross between two tasks, `/dev/kvm` does not open, a start that names a device is refused, a task cannot send a descriptor over a socket, and a task with a tether uses the network stack of the host's kernel.
On a host with no `runsc`, sealab refuses `sandbox` with `unavailable`.
The threads of gVisor count in the process limit of a realm, so sealab refuses a process limit below 128 for a realm or a start under `sandbox`, with `invalid_argument`.
A child process of a task under `sandbox` costs about two of the process limit, and a task that reaches its limit can end whole, with status 2 and no line in its log.

### Do

Install `runsc`, run `sealab host install` again, and then give `--sandbox`.
`docs/reference/install.md` says what to install.

### Going back

Before the step back, remove each realm that has `sandbox`, with `sealab realm remove`.
A Linker of an earlier version does not read the member, and it runs the tasks of such a realm directly on the host's kernel.

## 2026-12-30: one tether, `/net/deps`, fetches Go modules and Rust crates

### New

A task whose realm holds the tether `/net/deps` fetches Go modules and Rust crates from their public registries.
`go` checks each new module against Go's checksum database.
The image `localhost/sealab-dev:dev` sets `GOSUMDB=sum.golang.org`, `GOPATH=/tmp/go` and `GOPROXY=https://proxy.golang.org|file://DIR`, where DIR holds the modules of the image.
It no longer sets `GOMODCACHE`: the module cache is `/tmp/go/pkg/mod`, in the memory of the task.
Without the tether, a fetch fails, and a build needs no network when the image holds its modules and `go.sum` lists them.
The work environment of a track holds `/net/deps` in place of `/net/crates`, and sets `GOMODCACHE=/vol/src/gomodcache`.

### Do

On the host, give the root the tether, and give it to the realm `sealab`:

```
sealab realm bind --tether /net/deps='out tls to proxy.golang.org:443; out tls to sum.golang.org:443; out tls to index.crates.io:443; out tls to static.crates.io:443'
sealab realm bind sealab --tether /net/deps
```

For each track, run `nix run .#work-env -- TRACK` in the checkout, when no task runs in the track and the realms of its last team are removed.
For a gate that runs, give its three realms the tether:

```
sealab realm bind sealab/ci --tether /net/deps
sealab realm bind sealab/ci/gate --tether /net/deps
sealab realm bind sealab/ci/gate/fetch --tether /net/deps
```

### Stop using

The volume `gomod`, `gomod/fill.sh` and the tether `/net/crates`.
Remove the volume and the tether when no realm uses them.

### Going back

Keep the tether `/net/crates` while you can go back: the work environment of an older checkout uses it.

## 2026-12-30: the gate builds sealab-tether and sealab-bridge of the commit under test

### New

A run of `ci/gate` builds `tether/` and `bridge/` of its commit, and gives the two programs to the tests that need them.
A build that fails is a failed commit, and `failures` names the program and gives the error of the compiler.
Before a run, the gate fetches the crates of the two `Cargo.lock` when they are not there, in a realm that holds the tether `/net/crates`.
The realm of the tests reads the crates, and has no network.
The text of a failure for a panic, a fatal error or a timeout begins at the line that says so.

### Do

Change the realms of a gate that runs, and build the gate again, as `docs/reference/building.md`, "The gate", "Setup", says.

## v0.1.0-rc.5, 2026-12-30

## 2026-12-30: the steps from the install page of v0.1.0-rc.3 or v0.1.0-rc.4

### New

The section "Run an agent" of the install page of those versions made the unit `sealab-svc-anthropic.service`, or a realm with `bind = [ "/anthropic" ]` in Nix.
After the update, that unit serves nothing, and an agent finds its model only at `/s/messages`.

### Do

With the script or the Nix profile, run these commands after `sealab host install`, with your realm in the place of `reef`:

```
systemctl --user stop sealab-svc-anthropic.service
rm ~/.config/containers/systemd/sealab-svc-anthropic.container
systemctl --user daemon-reload
```

Then run the step "Start the model's service" of the new install page, and `sealab realm bind reef --bind /s/messages=/anthropic --bind /sys/service`.
With home-manager, write `bind = [ "/s/messages=/anthropic" "/sys/service" ]` in the realm of the agent, and switch.
Then start the daemon of the model again, because a switch starts no daemon again: `sealab daemon stop --realm svc/anthropic anthropic`, and the same with `start`.
Where a bridge joins two hosts, update both hosts: a host of v0.1.0-rc.4 or older cannot join a host of this version.

### Going back

Before the step back, run `sealab realm bind reef --bind /model/anthropic=/anthropic`.
After it, bind the word `anthropic` to the image of the earlier version while the daemon is stopped, and start the daemon.

## 2026-12-30: the Linker and the Runner keep their socket, their state and their power to stop

### New

A second Linker or Runner refuses to start while the first serves its socket, before it changes anything, and says that another program serves the socket; a socket that no program serves is replaced as before.
Fixed: while an entry that fails a check holds the record of the root, `sealab realm bind` of the root takes a change that gives a word or a tether a source that passes, and `sealab realm unbind` and `sealab realm bind --exact` take away such an entry that no realm takes; the root then holds its names, words and tethers again; before, each change of the root answered `internal`.
A change that leaves the entry is refused, and a record of the root that does not parse takes no change, as before; `sealab realm unbind` refuses an entry whose key is malformed, and `sealab realm bind --exact` takes it away.
Fixed: `sealab task stop`, `sealab realm remove` and `sealab daemon stop` stop the tasks also when the Linker cannot write the record, as on a full disk: the Runner stops them, and the command answers `internal` with a message that says that the tasks are stopped, or that the stop has not landed, and that the Linker cannot record it; before, the command did nothing.
The realm of such a `realm remove` stays, with its volumes: a daemon in that realm or below it is not stopped, and starts a task again when the Linker can write; the daemon of such a `daemon stop` starts no task until the Linker restarts.
Fixed: a task that the Runner no longer holds ends as `lost`, and is stopped, also when its end cannot be recorded.
Fixed: when the Linker itself removes a realm or a task and cannot record that, it removes the records below it too; before, a Linker that restarted then held those records, with their tasks running.
Fixed: a task whose start ended between its slice and its unit, as when the Runner ends there, is `failed` with the reason `tether` and no exit status; before, it read as `exited` with status 0.
Fixed: when a write of a task's result fails, as on a full disk, `sealab-tether` fails at the task's end, and the task is `failed` with the reason `tether`; before, the task kept its own state and status, such as `exited` with status 0, over a result that was cut.
Fixed: a task that a stop ended is `stopped` also when the Runner cannot write the mark of the stop, as on a full disk, until the Runner restarts; before, it read as ended by itself.
A Linker that finds no record at all, of a realm or of the root, removes nothing that the Runner holds, and logs "the state directory holds no record, and the Runner holds realms or tasks: the start removes none of them" with their paths of ids; before, it removed each of them, with the volumes that the realms own.
Fixed: when `sealab task run` returns with the status of its task, the Linker holds the end, so a `sealab realm bind` right after it is not refused for a task that runs; the command asks `Wait` of the task service after the status, for at most 10 seconds, and a `Wait` that answers an end says that the Linker holds it.
Fixed: `sealab service call` of an endpoint without schemas gives an answer of 400, 404, 409, 429 or 503 that is not in sealab's shape the code `invalid_argument`, `not_found`, `already_exists` or `unavailable` in its line on standard error; before, each such answer read as `internal`, as the 400 of a model server for an empty text did.
Fixed: `sealab service call` of a path below a name that a server holds, as below a peer, says that the path leads to the server of that name, which refuses it, when that server answers `not_found`; before, it said that the host holds no such service, and listed each name of the caller's realm.
`sealab host install`, and its `--dry-run`, names each file `sealab-svc-*.container` of yours in the directory of Quadlet before it changes anything, says that the names that such units serve answer no more, and names the entry "the Linker owns the realm `sys`" of this file for the steps; it changes none of those files.
The unit of telemetry sets `MemoryMax=2G`: the flags of the service bound its store on the disk and not its memory, so above that bound the kernel ends the service, and systemd starts it again.

### Do

Update with `sealab host install`, or the switch of the module of Nix.
Where you copied `units/sealab-telemetry.container` by hand, copy it again for the bound of memory, or write your own `MemoryMax=`.
After the repair of a held record of the root, restart the Linker: a realm that takes a word or a tether of the root restores only at a start.
After a `realm remove` or a `daemon stop` that says that the Linker cannot record it, free the disk and run the command again.
Where the journal of the Linker has the line "the state directory holds no record", stop the Linker, put the records back or name their directory with `--state`, and start it (`docs/reference/tasks.md`, "A reboot").

### Going back

Install the version before this one.

## 2026-12-30: a client finds a system service by its path alone

### New

`sealab`, `sealab top`, the views, the proxy of a task and the module `sealab` for Python find a system service by its path alone.
In `sealab service call` without `--realm`, and in `sealab.call` and `sealab.stream` of the module for Python, a name such as `sealab.task` goes to the Linker as you write it, and the Linker reads it as the path.
A client of this version does not work with a Linker of v0.1.0-rc.4 or older, because it speaks `connect/v1` alone.

### Do

Nothing, when your Linker and your images already speak `connect/v1`: a client in such an image works with this Linker.
From v0.1.0-rc.4 or older, do the steps of the entry "each call goes on a connection of `connect/v1`, and the Linker relays none" below, which build each image again.

## 2026-12-30: a harness finds its model at `/s/NAME`, where the name says the API and not the provider

### New

Changed: `sealab-proxy` reads the set `/s` of a realm in place of `/model`, and looks for no model at `/model`.
The default names are `/s/messages` for the kind `anthropic`, `/s/responses` for `openai`, `/s/antigravity` for `antigravity` and `/s/tinker` for `tinker`.
The name says what the client needs, and the bind says who serves it: a provider's API, a local model or a model of another host.
The names of the kinds, the variables `SEALAB_PROXY_KIND_SERVICE` and the names of the providers' services do not change.
A bare name in such a variable is now a name of the set `/s`, and a path in it is read as before.

### Do

Before the update, bind the new name beside the old one in each realm that holds an old name, the outer realm first: `sealab realm bind REALM --bind /s/messages=SOURCE`, where SOURCE is the source of the old name, such as `/anthropic`, and the same for `responses`, `antigravity` and `tinker`.
Where a realm takes the old name from the old name of the realm above it, bind the new name to the new name there: `sealab realm bind REALM/BELOW --bind /s/messages`.
A bind that adds a name is taken while tasks run.
After the update, unbind the old names, the deepest realm first: the Linker refuses it while a task that reaches the name runs.
A description of Nix changes the names in its `bind` lists.
A task that started before the update keeps its proxy and the old name until it ends.

### Stop using

The names `/model/anthropic`, `/model/openai`, `/model/antigravity` and `/model/tinker` as the names of a harness's model.

### Going back

Before the step back, bind the old names again in each realm that runs a harness, and keep the new ones until the tasks of this version end.

## 2026-12-30: the Linker owns the realm `sys`, telemetry is a unit of the system, and a unit of the host serves no name

### New

The Linker makes and owns the realm `sys`, which holds the names of the system, and refuses each bind into it, each realm and task made in it, and each change of it, also from the root.
The root's `/sys` and `/telemetry` are binds to `sys` that the Linker holds for the root, so a realm that holds `/telemetry/write` keeps it.
A realm that holds the whole set `/sys` now also holds `/sys/telemetry/write` and `/sys/telemetry/read`, so its tasks can send telemetry, and read that of their own path and below; bind single paths, such as `/sys/task`, to give less.
Telemetry is the third unit of the system, `sealab-telemetry`, on the same store as before.
The Linker reaches it at the socket that its flag `--telemetry SOCKET` names; without the flag, the root holds no `/telemetry`.
Fixed: `Usage`, `Calls` and `sealab top` count the model calls that a daemon serves; before, the Linker's record of a connection named the realm of the server, and no call of a daemon counted.

### Do

Before the update, remove a realm of your own named `sys` directly below the root, and make it again under another name.
Take each bind of the root below `/sys` or `/telemetry` away with `sealab realm unbind --bind /sys/NAME`: the new Linker does not start over such a bind, and `sealab linker --check` names it.
Install the Linker, the Runner and telemetry together: `sealab host install` does it with a profile, and the switch does it with the module of Nix.
Where you turned `services.sealab.telemetry.enable` off for a telemetry unit of your own, stop that unit, remove its file, and turn the option on before the switch: with the option off, the root holds no `/telemetry`.
By hand, build the images `localhost/sealab:dev` and `localhost/sealab-svc-telemetry:dev` again, copy the three files `units/sealab-*.container` to `~/.config/containers/systemd/`, and stop and remove the unit `sealab-svc-sealab.telemetry.write`.
Then run `systemctl --user daemon-reload` and `systemctl --user restart sealab-telemetry sealab-runner sealab-linker`.
Where you have the timer `sealab-agy-login.timer`, stop it with `systemctl --user disable --now sealab-agy-login.timer`, remove its file and `sealab-agy-login.container`, and make the daemon of `docs/reference/inference.md`, "The renewal".
Make each other unit of the host that serves a name a daemon: stop the unit, remove its file, and run the commands of `docs/reference/services.md`, "A service from start to end", with the image, the hosts and the flags of your service.
A realm that holds the root's name of the service keeps it, and reaches the daemon with no change.

### Stop using

`sealab host unit`, the flag `--services` of the Linker, the flag `--socket` of each service but telemetry, and the flags `--name` and `--read-name` of `sealab-svc-telemetry`.
`CheckSocketFlag` of package `service`, and the form `ServeAt(ctx, socket, name, srv)`: a daemon or a task serves with `ServeNamed(ctx, name, srv)`, and `ServeAt(ctx, socket, srv, names...)` is for a program that is no task.
The units `sealab-agy-login.container` and `sealab-agy-login.timer`, and the attribute `sealab.host_service` where only the directory of the services of the host gave it.

### Going back

Stop `sealab-telemetry` and remove its unit, then install the version before this one: `sealab host install` and the module of Nix make telemetry a service of the host again, on the same store.
By hand, make its unit with that version: `bin/sealab host unit sealab.telemetry.write --also sealab.telemetry.read --image localhost/sealab-svc-telemetry:dev --state -- --read-name sealab.telemetry.read > ~/.config/containers/systemd/sealab-svc-sealab.telemetry.write.container`.
Then run `systemctl --user daemon-reload` and `systemctl --user restart sealab-svc-sealab.telemetry.write sealab-runner sealab-linker`.

## 2026-12-30: each call goes on a connection of `connect/v1`, and the Linker relays none

### New

Changed: a client asks the Linker for a name on `/run/sealab/sealab.sock`, and the Linker hands the connection to the server of the name (`docs/reference/connect.md`).
The bytes of each call to a server pass no Linker, so a restart of the Linker ends no such connection; the Linker logs a line `connection` for each ask, and the server records each call, with its tokens, in a span of its own.
A server sends its spans to the `/telemetry/write` that its own realm holds, so the views and `Usage` count no tokens of a model that a unit of the host serves, or that a daemon serves in a realm without that bind.
The telemetry service keeps the records of 65,536 connections, and a call on a connection whose record has gone counts for no caller.
The server bounds its connections, the Linker bounds no calls into one served name, and a client asks again after a server of package `service` ends a connection on which no call runs for 2 minutes.
The telemetry service holds at most 8 exports of one path and 64 of all paths at once, and 32 reads of one path and 128 of all paths, with 64 more for the root, and refuses one more with `unavailable`.
A server of package `service` also gives the connections of the root places of their own.
A call of `Follow` counts until it ends; a body and an answer of a read have 30 seconds, and a write of `Follow` waits at most 1 minute for its reader, as `IOTimeout` of an `Endpoint` of package `service` lets a server bound its own typed calls.
An answer that a server of package `service` states itself, which is a description, a refusal or an error, has 30 seconds to reach its caller, or the endpoint's `IOTimeout`.
A server of package `service` ends an HTTP/2 connection, with each of its calls, when its client takes no byte of a write for 30 seconds.
A task that lists what its realm holds needs `/sys/service`, which a realm holds only when its maker binds it, and the first task that `sealab host install` prints binds it: `sealab realm new first --bind /sys/service --image sealab`.

### Do

1. Install the Linker, the Runner, `sealab-tether` and the telemetry service of this version together, with `sealab host install`, and restart them; the command refuses while a task of `sealab task run` of an earlier version runs.
2. Build again, against this version, each image that holds `sealab` or the module `sealab` for Python, and each server that sealab does not ship.
3. Bind `/sys/service` in the realm `sealab` of the work environment, and in each realm whose tasks list what they hold, such as with `sealab service list`, `sealab realm show` or `sealab realm apply`: `sealab realm bind REALM --bind /sys/service`; and bind `/telemetry/write` in the same way in each realm whose daemon serves a model, after each realm above it.
4. Stop each task and daemon, and start it again.
5. Where a bridge joins two hosts, update both: put `--serve` in the place of `--listen`, and bind each service in the lending realm without the name of the peer in front: `--bind /cider=/system/cider`, where it was `--bind /apple/cider=/system/cider` for a peer that calls it `apple`.

Until then, an earlier client gets `invalid_argument` for each request on `sealab.sock`, the callers of an earlier server get `unavailable`, and a bridge does not work while one of its two hosts has an earlier version.

### Stop using

`GET /` and the paths `/NAME/ENDPOINT` on `sealab.sock`, `GET /@REALM:PATH` of the host, the headers `Sealab-Realm`, `Sealab-Attach` and `Sealab-Duplex`, the trailer `Sealab-Facts`, the variables `SEALAB_TETHER_CALLER` and `SEALAB_TETHER_LINKER`, and the flag `--listen` of `sealab-bridge`; in package `service`, `Switching`, `Switch`, `Service.Attach`, `FactsTrailer`, `ReadFacts`, `SendFacts`, `SpanSender` and `NewSpanSender`.

### Going back

Install the earlier version of the Linker, the Runner, `sealab-tether` and the telemetry service, and restart them.
Build again the images and the servers of that version, and stop and start each task and daemon.
Take back both hosts that a bridge joins, with the flags and the binds of that version.

## 2026-12-30: the image of the llama service stands on Debian

### New

Changed: `images/svc-llama/Containerfile` stands on the Debian 13 of the other images, and not on Ubuntu 26.04.
Its glibc is `2.41-12+deb13u6`, which has the fix of CVE-2026-136270; the pinned Ubuntu had none.
The version of llama.cpp, the release 12.4 of CUDA and the entry point are the same.

### Do

Build `localhost/sealab-svc-llama:dev` again (`docs/reference/install.md`, "Install"), and start its unit or daemon again.
The build argument for the base is now `DEBIAN`, in the place of `UBUNTU`.
If an image of your own stands on this one and holds a program that you built on Ubuntu 26.04, check that the program starts: Debian 13 has an older glibc, 2.41.

## 2026-12-30: sealab-svc-llama names the flag that gives its server the socket

### New

Added: `sealab-svc-llama --server-socket-flag FLAG` names the flag that the service puts before the upstream path in the command of its server.
The default is `--host`, so a unit without the option does not change.
For a server of the same API that takes its socket by another flag, give that flag, as in `--server-socket-flag=--unix-socket`.
The service refuses the option without `--server`, or with an empty value.

## 2026-12-30: the images stand on a Debian with the fix of CVE-2026-136270

### New

Changed: each Containerfile that names Debian by its digest now names the image of 2026-12-18, which holds glibc `2.41-12+deb13u6`.
The digest before it held `2.41-12+deb13u4`, in which a local user can become root through a setuid program and the variable `OUTPUT_CHARSET` (CVE-2026-136270).
A task gains no privilege through a setuid file, so the fault gives a task nothing.

### Do

Build the images again from this version, and start each daemon again that runs one of them.
To see the version in an image, run `podman run --rm --entrypoint dpkg-query localhost/sealab-base:dev -W libc6`.
Update glibc on the host too: `no-new-privileges` protects a task, and not the host's own users.

## 2026-12-29: a bind is written as paths, and a model is at /model/KIND

### New

Changed: the command line and the Linker take only a path on each side of a bind, and only a path in `sealab realm unbind --bind PATH`.
A task's proxy finds a model only at `/model/KIND`.

### Do

v0.1.0-rc.1 to rc.4 accepted two forms of a side of a bind, a path (`/a=/b`, `/a=./r/s`) and a name (`a=b`, `a=r/s`), and a proxy found a model at `/model/KIND` or at `/KIND`.
Now a bind with a name on either side is refused, and the error gives the path to write.
In each script, unit, Nix option and text for `sealab realm apply`, write `/a` for `a`, `/a=/b` for `a=b`, and `/a=./r/s` for `a=r/s`.
A proxy now finds no model in a realm that holds `/anthropic` alone, so bind `/model/anthropic` in its place, as in `--bind /model/anthropic=/team.anthropic`, or `bind = [ "/model/anthropic=/anthropic" ]` in Nix, and so for each other kind.
If a variable `SEALAB_PROXY_KIND_SERVICE` holds a name that only the list of the realm holds, write its path, with the `/`.
A record that holds the name form still reads, so no realm needs to be made again for its form.
If you work on sealab's code in a track, the next `nix run .#work-env -- TRACK` takes `/anthropic` and `/antigravity` from the realm of the track.
Run it while no task runs in that realm or below it, and first take the two from each realm below the track that holds them.

## 2026-12-29: a `tls` rule to a name takes a hello with ECH

### New

Changed: a `tls` rule to a name, such as `out tls to example.com:443`, takes a TLS hello with the extension `encrypted_client_hello` (ECH), and judges it by its plain server name.
No refusal has the reason `encrypted-hello`.
A client that sends the extension, such as `agy`, now passes such a rule.
Such a rule checks that the connection goes to an address that `sealab-tether` returned for the name, that it starts with a TLS hello, and that the plain server name of the hello is that name.
An address that serves many names lets a client reach them by other means, such as the HTTP `Host` header, and no rule of `sealab-tether` sees that.

The realm `svc/NAME-login` of the Nix fragment `antigravity` has the rule `out tls to oauth2.googleapis.com:443` again, in place of the `tcp` rule of the entry before.

### Do

Install the `sealab-tether` of this version.
A task that starts after that has the new rule, and a task that runs keeps the old one.
A switch keeps a tether of the root that is there, so a host that switched to a version with the `tcp` rule keeps it, and one from v0.1.0-rc.1 to v0.1.0-rc.4 keeps `tls`: with this `sealab-tether`, both rules let the login renew.
To hold the narrower rule, stop the daemon `renew` with `sealab daemon stop --realm svc/NAME-login renew`, run `sealab realm bind "--tether=/net/NAME-login=out tls to oauth2.googleapis.com:443"`, and start it again with `sealab daemon start --realm svc/NAME-login renew`.

### Going back

An older `sealab-tether` refuses a hello with ECH at a `tls` rule to a name.

## 2026-12-29: the login of the Nix fragment `antigravity` renews again

### New

The realm `svc/NAME-login` of the fragment `antigravity` has the tether rule `out tcp to oauth2.googleapis.com:443`, in place of `out tls to oauth2.googleapis.com:443`.
agy sends the TLS extension `encrypted_client_hello`, and a `tls` rule that states a name refuses a hello with it.
So from v0.1.0-rc.1 to v0.1.0-rc.4 each renewal failed, and the service `antigravity` answered 401 about an hour after the last login.
The `tcp` rule checks the address of the name alone.

### Do

Switch to this version.
The next renewal, within two minutes, renews a login that Google still takes.
If `sealab task list --realm svc/NAME-login` still shows each run failed, make a new login with `sealab-agy-login`, as `docs/reference/install.md`, "A fragment", says.

## 2026-12-29: `host unit --calls` and other leftovers are gone

### New

`sealab host unit` has no flag `--calls`: a program that calls a service holds its name in its realm.
The Runner has no flag `--rasta`, and `sealab-svc-telemetry` has no flag `--read-socket`.
Package `service` has no `Duplex`, `WithFacts` or `Facts.AddAll`. `Switching` stays.

### Do

No unit of v0.1.0-rc.1 to v0.1.0-rc.4 passes one of these flags. A unit or a script that you wrote can.
Look for them before the update.
In the Runner's unit, put `--sealab-tether PATH` in place of `--rasta PATH`: with `--rasta`, the Runner does not start.
In the telemetry service's unit, remove `--read-socket PATH`: with it, the service does not start.
The read socket is then in the directory of the read name: the unit must mount that directory, as a unit with `--also` does.
In a script that runs `sealab host unit`, remove `--calls NAME`: the command refuses it.
A unit that you printed with it holds no flag, only a mount of the other service's directory, and goes on calling.
To end that way of calling, move the program to a daemon that holds the name.

## 2026-12-29: one writer of sealab's errors

### New

Changed: the message of an error `{"code","message"}` that the Linker or a server of `sealab.serve` answers with is at most 4 KiB of UTF-8 and then "…", as that of package `service` is: a longer message is cut at a whole character.
Changed: a provider's error that sealab makes has one type for each status, from an inference service and from the proxy of a task.
An inference service of `anthropic` or `llama` answers 504 with the type `timeout_error`, not `api_error`.

### Do

Install the Linker of this version, and restart it.
Build each inference service of `anthropic` and `llama` again with this version, and start it.
A server of `sealab.serve` takes the change from an image of this version.

## 2026-12-29: the Linker routes each request of a task again

### New

Changed: a task has one socket, `/run/sealab/sealab.sock`, and the Linker resolves each request on it and sends it on, as in v0.1.0-rc.3: there is no directory `call` and no socket `call/NAME.sock`.
A server that a daemon or a task serves reads its caller from the header `Sealab-Realm` again.
The Linker writes its line "call" for each request to such a server, bounds the requests into each name, and states each request to the views, `sealab top` and `Usage`.
A restart of the Linker ends each connection that it relays, but not a `sealab task run` without `--detach`, unless a server passes its request on, such as a bridge.
The member `first_line` of a description is gone, and the Linker refuses a description that has it.
The Linker takes the flag `--calls`, does nothing with it, and logs a warning, so a unit that holds the flag still starts the Linker.

### Do

Install the Linker, the Runner, `sealab-tether` and the telemetry service of this version together, and restart them, as `sealab host install` of a release does.
It refuses a `sealab-tether` that cannot carry a `sealab task run` without `--detach` for this Linker, such as that of v0.1.0-rc.3 or v0.1.0-rc.4.
It refuses a unit file that changed since it wrote the file: if you added `--calls=false` to the unit of the Linker by hand, remove the file first.
Stop each task and daemon that v0.1.0-rc.4 started, and start it again.
Until then, such a task has sockets below `call` that get no answer, so each `POST` of a `sealab` command other than `sealab top`, `sealab view realm`, `sealab view task` and `sealab view usage`, each model call through its proxy, and each `sealab.call` and `sealab.stream` fails when its name has such a socket; a `GET`, such as that of `sealab service describe`, still works.
Build each program that says `first_line` again, with this version, and start it: each server of `sealab.serve` from an image of v0.1.0-rc.4, each inference service of v0.1.0-rc.4 that runs in a realm with `/telemetry/write`, the Tinker service of v0.1.0-rc.4 wherever it runs, also as a unit of the host, and each program of package `service` that sets `FirstLine`.
Until then, the Linker refuses its description: `sealab service list` shows none of its endpoints and no protocol.
`sealab service describe`, `sealab service call` and the proxy of a task refuse its name, so an agent cannot reach such an inference service through its proxy.
A request that reads no description, such as one of `sealab.call`, still reaches it with the caller in the header.
A client in an image of v0.1.0-rc.4 needs no new image: it uses `sealab.sock` in a task with no directory `call`.
Where a bridge joins two hosts, update the lending host and its servers first: a Linker of this version refuses a description with `first_line` from the other side.

### Stop using

`--calls`, the member `first_line`, and `Service.FirstLine`, `ReadFirstLine`, `ServeNamedWith`, `Connection`, `ConnectionOf` and `StillBound` of package `service`.

### Going back

Install v0.1.0-rc.4 with its `sealab-tether`: the install of v0.1.0-rc.4 refuses the `sealab-tether` of this version.
Restart the Linker and the Runner, and stop and start each task and daemon.

## 2026-12-29: the view of what a realm holds shows no empty section

### New

Changed: in `sealab top`, the view of a realm and of the root shows no section that has no member.
A view in which no section has a member says that the realm holds nothing.

## v0.1.0-rc.4, 2026-12-29

## 2026-12-29: an older telemetry service counts no call that goes by the tether

### New

The Linker with calls on logs a warning when the read service at `/telemetry/read` has no endpoint `Calls`.
It reads that once, at its start or when the service first answers.

### Do

`sealab host install` of a release loads the telemetry image of the version and restarts the telemetry service itself, so an install from the files of a release needs no step.
A telemetry service that you built from the source, that runs from a unit of your own, or that an install with `--no-telemetry` left alone, must be of this version: build its image and restart `sealab-svc-sealab.telemetry.write` (`docs/reference/telemetry.md`, "The image and the unit").
With an older one and calls on, no `Usage` counts a call that goes by the tether to a server, and no view lists it among the calls of its service; a call that the Linker relays is counted as before.

## 2026-12-28: the bytes of `task run` pass no Linker

### New

A `sealab task run` without `--detach` asks `/sys/task/Run` for its connection, and `Run` answers `101` to a caller that asks, when the Linker runs with calls.
The bytes of such a task pass its `sealab-tether` and no Linker, so a restart of the Linker ends no such task, also when the next Linker runs with `--calls=false`.
The bytes of a call that a server passes on, such as a bridge, still pass each Linker on the way, and a restart of one of them ends the task.
A caller that leaves ends such a task as `exited` or `failed`, not `stopped`.
`task run` can return before `task show` holds the end of the task.

### Do

Install the `sealab-tether` of this version with the Linker: with an older one, each `sealab task run` without `--detach` fails, unless the Linker runs with `--calls=false`.
`sealab host install` refuses a `sealab-tether` whose `--version` lacks the line `calls: 1`, such as that of v0.1.0-rc.3.
A script that reads the end of a task after `sealab task run`, or removes that task, runs `sealab task wait` of it first.

## 2026-12-28: a task's calls go by its tether to the service

### New

Changed: a task's call of a name that a daemon or a task serves, and that reads the first line, goes by the task's `sealab-tether` to the server, and the Linker reads no byte of it.
The five inference engines and the llama.cpp service, when a daemon or a task serves them, each server of `sealab.serve` and each server that sets `FirstLine` read the first line, and a service of the host stays on the relay.
Calls are on by default, the flag `--calls=false` of the Linker turns them off, and such a call goes on through a restart of the Linker.
An engine that counts tokens reads the first line only when its realm holds `/telemetry/write` at its start, and else stays on the relay.
The server states each call that reaches an endpoint through `/telemetry/write` of its realm, so the views, `sealab top` and `Usage` show it, and a call of a `sealab.serve` server in a realm with no such name shows in no view.
The status and the bytes of such a call are the server's word, and a call that the server refuses before an endpoint runs shows in no view.
The Linker writes no line "call" for such a call, and promises the server no bound on calls: a server that must share itself bounds its callers, which the first line names.

### Do

Install the `sealab-tether` of this version, restart the Linker and the Runner, and start each server again with an image of this version: an older tether or image keeps the calls on the relay, and nothing says so, but with an older tether each `sealab task run` without `--detach` fails.
A task that started before the install has the older tether, so its own calls stay on the relay until it starts again.
Give `/telemetry/write` to the realm of each server whose calls you want in the views, and start its task again.
Where a bridge joins two hosts, update the borrowing host first: an older Linker refuses a description with `first_line`.

### Going back

First turn the calls off: add `--calls=false` to the line `Exec=linker` of `sealab-linker.container`, run `systemctl --user daemon-reload` and restart `sealab-linker`, and each running task then calls by `sealab.sock`.
The module of Nix has no option for the flag: put a copy of the file in place of its link, and remove the copy before the switch.
While the calls are off, a connection that a server holds goes on, also after an unbind, until the server's library ends it: after 30 seconds with no call, or 15 minutes with a call that stands still.
A task that runs then has no socket of a name until it starts again, and a task that starts while this Linker restarts can fail after 10 seconds.
Then remove the flag, or the whole unit file before `sealab host install`, which refuses a changed one, because the older Linker does not start with the flag.
Install the older version with its `sealab-tether`, and restart the Linker and the Runner.
Build or pull the images of the older version, also your own, and start each server and service of the host again: until then, the older Linker refuses the description of a server that reads the first line.
Where a bridge joins two hosts, take the lending host back first, for the same reason.
Without the first step, a call of a running task on the socket of a name ends after 10 seconds, until the task starts again.
Without the first step, a `sealab task run` without `--detach` also fails from the moment the older `sealab-tether` is in place until the older Linker runs.
The older telemetry service opens the store of this version, and `Usage` keeps the calls that the servers stated.

## 2026-12-28: a Nix profile works on NixOS

### New

`sealab host install` and `sealab host unit` work on NixOS with no option.
When `/usr/bin` holds no `podman` and `/run/current-system/sw/bin` does, the unit files that they write and print take the programs of the host from that directory.
NixOS needs `virtualisation.podman.enable = true`.

## 2026-12-28: a bind to a server is the grant to count its facts

### New

A bind to a server is the grant to count its facts: the Linker counts what each server that a caller reaches states in `Sealab-Facts`, with no second grant.
rc.3 counted no facts of a server whose realm lacked the attribute `sealab.telemetry/facts`, and this version counts them.
The Linker still counts the calls itself.
A realm can no longer refuse a server's numbers, and a server can overstate the cost of its own callers alone.
A realm has no attributes: `--attr`, the member `attrs` of `New`, `Bind`, `Show` and `GET /` of `/sys/realm`, the name `sealab.telemetry.facts` in `bind` and the NixOS option `attrs` are gone.
`sealab realm new` and `bind` with `--attr`, and `sealab realm apply`, also with `--check`, of a file with the member `attrs`, refuse the call, and the message says why.
The records of rc.3 restore, the facts of their servers are counted as before, and a realm that rc.3 holds only for an attribute restores too.
With both ends of a bridge on one host, each realm that holds both the borrowing task and the task of the lending bridge, in it or below it, counts each call twice, and so does the root.

### Do

Remove each `attrs` from `services.sealab.realms`: a NixOS configuration that sets it fails the evaluation, and the message names each realm that does.
Remove `--attr` from each script and `attrs` from each file of `sealab realm apply`, and restart the Linker after the install.
No setting keeps a server's facts out of the counts: to keep them out of the counts of a realm, let no task in the realm or below it reach the server.
On one host, bind a borrowed model to the borrowing realm and use no bridge, or put the lending bridge in a realm directly below the root that holds no borrower, so that only the sums of the whole host hold each call twice (`docs/reference/bridge.md`, "The tokens of a borrowed model").

### Stop using

`--attr`, the member `attrs` and the name `sealab.telemetry.facts`.

### Going back

Install the older version, and restart the Linker.
rc.3 counts no facts of the servers of a realm that this version made, or whose record it wrote again, as at a `sealab realm bind`: such a realm has no attribute.
rc.3 also holds a realm whose record kept the attribute below a realm whose record lost it, and serves neither it nor what is below it.
Run `sealab realm bind REALM --attr sealab.telemetry/facts=enabled` on each realm of a server, each realm that rc.3 holds for the attribute, and each realm above these, from the top down.
rc.3 refuses the bind of a nested realm before the realm above it holds the attribute, and, with `not_found`, the bind of a realm that it holds.
While rc.3 holds a realm for the attribute, restart the Linker and run the binds again.
With a module of Nix, first run `sealab realm bind REALM --live N` of this version on each realm below another one, with an N that REALM does not have and that is far above its count of live realms, daemons and tasks, such as 1000: its record then loses the attribute, rc.3 does not hold it, and the limit N stays.
Then set `attrs` again on each realm of a server and on each realm above it, and the switch of rc.3 gives the attribute: without the first step, the switch makes a second, empty realm of the name of each realm that rc.3 holds, and a restart can keep that one.

## v0.1.0-rc.3, 2026-12-28

## 2026-12-28: `sealab-tether` ends its threads when their peer is gone

### New

Changed: the opener and the gate of `sealab-tether` end the threads that wait for the task or a peer when the process that they serve is gone, and the mover ends its UDP flows.
Each process ends at that moment as before, so what a task sees is the same.

## 2026-12-28: a held task keeps the tethers that it started with

### New

While the Linker holds a task that has not ended, it refuses to remove a tether that the task started with, as it refuses to remove a word that the task names, while the task's realm gives the path with the text that the task started with.

A held realm, daemon or task whose record does not parse, or holds the intent to remove, keeps nothing, and `/sys/volume/List` and `Show` name it as no holder.

### Do

Restart the Linker after the install.

### Going back

Install the older version, and restart the Linker.

## 2026-12-28: the Runner uses less of the processor at rest

### New

Changed: a listing of the Runner costs fewer calls to systemd, so the Runner uses less of the processor at rest, also while `sealab top` is open.
What the Runner answers is the same, but for a Runner that does not see the cgroup tree of your user manager: it gives no processor time, as it gives no memory.
The unit that `sealab host install` writes mounts that tree.

## 2026-12-28: a held realm, daemon and task keep more of what they hold

### New

While the Linker holds a realm, it refuses an exact `Bind` of the realm above it that takes away a bind or an attribute that the held realm holds, as it refuses to remove a volume or a word; a name of the root goes all the same.
While the Linker holds a daemon, or a task that has not ended, it refuses to remove a word of an image, a network or a device that the daemon or the task names.
`/sys/volume/List` and `Show` name each held holder of a volume, and mark it as held.
The refusal of too many variables for a task says "a task has at most", where it said "a realm has at most".

### Do

Restart the Linker after the install.

### Going back

Install the older version, and restart the Linker.

## 2026-12-28: the Runner knows one form of a task

### New

Changed: the Runner reads and follows one form of a task, the one unit of systemd that each start makes.
It has no rule of its own for a task of an earlier form, so what it answers about one that still runs can be incomplete.
A removal of a realm still stops and removes each unit below the realm.
No task that this version starts differs from before.

### Do

From `v0.1.0-rc.1` or `v0.1.0-rc.2`: nothing more.
Each task that those versions start is of this form, so a daemon that runs goes on through the install.

From a version older than `v0.1.0-rc.1`: install when no task other than a daemon's runs.
`sealab host install` does not see to this: it refuses only while a `sealab task run` without `--detach` runs.
Each daemon must start again after the install.

### Going back

Install the older version, and restart the Runner.
A task that this version started is the one unit that it was before, so the older Runner reads, follows, stops and removes it.

## 2026-12-28: a track of work may use 16 GiB of memory

### New

The realm that `nix run .#work-env -- TRACK` makes may use 16 GiB of memory, where it could use 8 GiB.
A team of a driver, a worker and a reviewer that each build the Rust of `sealab-tether` reached 8 GiB, and the kernel ended its agents.

### Do

Nothing, unless you work on sealab's code in a track.
Then run `nix run .#work-env -- TRACK` again for each track, while no task runs in it.

### Going back

Run `nix run .#work-env -- TRACK` in a checkout of the older version, while no task runs in the realm of the track.

## 2026-12-28: the Linker keeps what a held realm holds, and bounds the variables of a task

### New

While the Linker holds a realm, at a restore or at a later check, it refuses to remove a volume, a word of an image, a network or a device, or a tether that the held realm holds, as it does for a live realm.
A held realm whose record does not parse keeps nothing: the Linker cannot read what it takes, and takes the removal.
The Linker refuses a `Spawn` or a `Run` whose variables are over the bound of a daemon's, with the same message: at most 64 variables, of at most 32768 bytes in their names and values.
The refusal of `NewDaemon` for a long word that is no image of the realm stays whole, also for a word of characters that are quoted with escapes.

### Do

Restart the Linker after the install.

### Going back

Install the older version, and restart the Linker.

## 2026-12-28: `realm list --realm` keeps `tethered`, and a closed pipe ends `view` and `top` with 141

### New

`sealab realm list --realm NAME --json` gives `tethered`, as `sealab realm list --json` does.
`sealab top` sends the trace context of its caller with the call that finds its REALM, as other commands do.
`sealab top` with `--open` exits 141 when standard output is a closed pipe, where the signal SIGPIPE could end it.
A command of `view` exits 141 and prints no error when standard output closes before it writes the id of a pane or its rows, where it gave `internal` and status 1.

### Going back

Install the older version.

## 2026-12-28: `Run` waits longer for the end of a task whose connection was cut

### New

When the connection between the Linker and the `sealab-tether` of a task of `Run` is cut, the Linker waits for the Runner to give the end of the task.
The wait is now longer than the two stop steps of the Runner that can come before that end.
Before, the wait was as long as the two steps, so a slow stop could end the answer with an error frame in place of the status.

### Do

Restart the Linker after the install.

### Going back

Install the older version, and restart the Linker.

## 2026-12-28: the refusal of a word that is no image of the realm stays whole

### New

The refusal of a word that the realm's images lack names the images that the realm holds.
When the names do not fit in the message of an error, the message names as many as fit, and says how many it leaves out.
Before, the message of `NewDaemon` was cut.

### Do

Restart the Linker after the install.

### Going back

Install the older version, and restart the Linker.

## 2026-12-28: a realm keeps the names that a held realm below holds, also without a restart

### New

The Linker can hold a realm while it runs, as when the Runner lists the realm below another parent than its record names.
The realm above then counts the names that the held realm holds, as it does after a restart.
A removal of the daemon or the task that serves such a name leaves the name, which nothing serves.
A `Bind` with `unbind` that would take such a name away is refused, and so is a `Bind` with `exact` and no `realm` from a task of the realm above.
A `Bind` with `realm` and `exact` can still take away a name that the maker bound.
Before, such a removal or such a `Bind` dropped the name, and a restart did not bring it back.

### Do

Restart the Linker after the install.

### Going back

Install the older version, and restart the Linker.

## 2026-12-28: a process list names `sealab-tether` and a task once

### New

In a process list that shows the name of a program, such as that of `htop`, the row of each process of `sealab-tether` that serves a task now starts with `sealab-tether`.
The first argument of the process is `sealab-tether` alone, and the rest of the row is its second argument, so `ps` shows the same text.
The short name of each such process, in `/proc/PID/comm`, is `sealab-tether`.
When the label of a task is the last name of its realm's full name, its rows show the full name alone: `sealab-tether svc/ant` in place of `sealab-tether svc/ant ant`.
A task that started before the update keeps its old rows until it ends.

### Do

Restart the Linker and the Runner after the install.

### Going back

Install the older version, and restart the Linker and the Runner.

## 2026-12-28: `agy` runs in the realm of a track of work

### New

The realm that `nix run .#work-env -- TRACK` makes holds `/antigravity` and `/model/antigravity`, so a task of it can run `agy` as it runs `claude`.
It does not hold `/model/openai`, so `codex` finds no service there.

### Do

Nothing, unless you work on sealab's code in a track.
See that the realm `sealab` holds `/antigravity` and `/model/antigravity`, with `sealab realm show sealab`.
Then run `nix run .#work-env -- TRACK` again for each track.

### Going back

Run `nix run .#work-env -- TRACK` in a checkout of the older version, while no task runs in the realm of the track or below it.
A realm below the track that holds `/antigravity` or `/model/antigravity` must go first, because the Linker refuses to take a name from a realm while a realm below it holds that name.

## v0.1.0-rc.2, 2026-12-28

## 2026-12-27: a stop and a follow of a task wait for systemd's signals

### New

The Runner lists the units of a stop when systemd signals a change of one of them, where it listed them every 50 ms until the stop ended.
A follow of a task's output or log, as `sealab task output --follow` makes, learns of the task's end from the same signals, where the Runner listed the units every 100 ms for each task that a caller followed.
A follow still looks at its file every 100 ms, so new output shows as soon as before.
While the Runner cannot subscribe to systemd's signals, it tries again after 1 s, then after twice as long, up to 30 s; a follow can then learn of a task's end up to 30 s late.

### Do

Restart the Runner after the install.

### Going back

Install the older version, and restart the Runner.

## 2026-12-27: a process list shows a short row for each process of a task's `sealab-tether`

### New

Each process of `sealab-tether` that serves a task shows what it serves in a process list, such as that of `ps`.
For the task `driver` of the realm `sealab/arb`, the main process of the task's unit shows `sealab-tether sealab/arb driver`, also when the task has no tether.
The process of its network shows `sealab-tether sealab/arb driver: network: ` and then the rules, and the four processes below it show `sealab-tether sealab/arb driver: gate`, and `opener`, `resolver` and `mover` in place of `gate`.
The rules stand in one row alone.
A row is for a reader, and `/proc/PID/exe` still names the program.
A task that started before the update keeps its old rows until it ends.
When the caller of an attached task leaves, the task's log has the line `sealab: the call ended; the task is stopped`, unless a stop of the task reached `sealab-tether` first.

## 2026-12-27: the images of a release are on `ghcr.io`, and its list of parts is CycloneDX

### New

A release has its images on `ghcr.io`, as `ghcr.io/olix0r/NAME:VERSION`: `sealab`, `sealab-bridge`, and the telemetry, Anthropic, OpenAI, Antigravity and items services.
The file `images.txt` of a release names the digest of each image, and `SHA256SUMS` holds the sum of `images.txt`.
The archive `sealab-VERSION-linux-amd64.tar.gz` still holds the images of sealab and the telemetry service, so `sealab host install` needs no registry.
The file `sealab-VERSION.cdx.json` of a release lists each program with its modules or crates, in the format CycloneDX 1.6, which scanners read.
`docs/reference/releasing.md` says how to check a file and an image of a release.

### Do

In place of `install.sh --image NAME` and `podman load`, run `podman pull ghcr.io/olix0r/NAME:VERSION`, where VERSION is the version that `sealab version` prints.
Then write the unit of the service again with that name, as in `sealab host unit anthropic --image ghcr.io/olix0r/sealab-svc-anthropic:VERSION`, with the other options as before.
A program that read `modules.txt` reads `sealab-VERSION.cdx.json`.

### Stop using

The option `--image` of `install.sh`, which now ends with an error, and the files `NAME-VERSION-linux-amd64.oci.tar` and `modules.txt`, which a release no longer has.

### Going back

`v0.1.0-rc.1` has no image on `ghcr.io`: for each service but the telemetry service, whose image `sealab host install` loads, get `NAME-v0.1.0-rc.1-linux-amd64.oci.tar` from the files of that release, compare its sum with `SHA256SUMS`, and run `podman load -i` with it.
The unit of each such service then names `localhost/NAME:v0.1.0-rc.1`.

## 2026-12-27: the flake builds `sealab-dev`, the image for work on sealab

### New

The package `dev-image` of the flake is the image `localhost/sealab-dev:dev`, for a task that works on sealab's code.
It holds Go, Rust with `rustfmt` and `clippy`, a C compiler, git, `jj`, and the harnesses Claude Code, Codex and `agy`, so an agent and a plain command use one image.
It holds the modules of sealab's `go.mod`, so `go build ./...` and `go test ./...` need no network.
It holds no crate: `cargo` fetches each crate through a tether of the realm.
The tools from nixpkgs have the versions of `flake.lock`, and the harnesses have the versions that `images/agent/Containerfile` names.

### Do

Nothing, unless you work on sealab's code in a realm.
On a host with Nix, run `nix build .#dev-image && ./result | podman load` in the checkout.
Give the root the image with `sealab realm bind --image dev=localhost/sealab-dev:dev`, and then give a realm the word with `--image dev`.
The image of `images/work` stays as it is.

### Going back

An older version has no package `dev-image`: use the image of `images/work`.

## v0.1.0-rc.1, 2026-12-27

## 2026-12-27: an attached task is one unit too, and the Runner carries no byte of a task

### New

Each task that starts has one form: one unit of systemd, `sealab-realm-...-ID.service`, whose main process is `sealab-tether`.
An attached task, which is `sealab task run` with no `--detach`, sends its output to the Linker over a socket and takes its input from there, and the Runner carries no byte of any task.
A restart of the Runner ends no attached task, and a restart of the Linker ends the call and sends the task SIGTERM.
A task whose caller left gets SIGTERM, its writes do not fail, and when it still runs 10 seconds later its `sealab-tether` sends it SIGKILL, also when its Linker stopped or died.
A stop can cut the bytes that a slow caller has not taken, and a task whose processes have ended shows `running` while its caller takes the last bytes.
A task that closes both its streams and runs on keeps its call until it ends.
An attached task whose network ends is `failed` with the reason `tether` and no exit status of its own, and `sealab task output`, not its caller, shows the line that says why.
A task that cannot start, as for a command that is not there or a network that does not start, shows its reason on the standard error of `sealab task run`, but for a start whose log stream ended with no byte: `sealab task output` then shows the reason.
A detached task of an older form that still runs when this Runner starts runs on, and is read, followed, stopped and removed as before.
The Runner no longer bounds the file of standard output of such a task with a logger unit, `sealab-log-ID.service`: the file can grow until the task ends or is stopped, and can fill the disk.
The Runner no longer runs `sealab-tether log --check` at its start, so a host where `sealab-tether` cannot confine itself is no longer found then.
`sealab host install` checks that the `sealab-tether` it names is one that the Runner can use as podman's monitor, and no longer runs `sealab-tether log --check`.

### Do

Install when no task other than a daemon's runs, and start each daemon again after the install: nothing then bounds the output file of a task of an older form.
Install the `sealab-tether` of this version before the Runner restarts: with an older one, no attached task connects to its caller.
By hand, run `cargo install --locked --path tether` in the checkout, and with Nix, the switch brings both programs.
When the entries below are new to you too, leave out their two checks, `sealab-tether log --check` and `sealab-tether run`: this version has neither command, so both fail on a good host.
`sealab host install` of this version does not see an attached task that an older Runner started: wait until no `sealab task run` without `--detach` runs, and then install.
`uname -r` must show 6.12 or later, and the Runner checks its output directory itself at its start.
Restart the Linker and the Runner together, which ends the call of each attached task that runs, and the next write of such a task fails.
Stop each detached task with a logger unit that prints without end: `systemctl --user list-units 'sealab-log-*'` lists the logger units.

### Going back

Install the older version of both programs, and restart the Linker and the Runner: each attached task gets SIGTERM, and each detached task that this version started runs on, for the older Runner to read, stop and remove.
An older `sealab host install` does not see an attached task that this version started: wait for such a task before you run it.

## 2026-12-27: the flake's default package is a whole install

### New

The default package holds what `sealab host install` needs: `sealab`, `sealab-tether`, `sealab-bridge` and the images of sealab and the telemetry service.
It also holds the link `git-remote-sealab`, as before.
After `nix profile add github:olix0r/sealab/stable`, `sealab host install` sets sealab up.
The Runner's unit then names `sealab-tether` by its path in the profile, which stays through an update.
Before, the default package was the program alone, so `nix run` of it now builds the other programs and the two images first.
The package `sealab` of the flake is the program alone.

### Do

Nothing, for an install by hand or with the module.
Before an update with the module, ask the new version in your flake's directory with `sealab skill changes | nix run --inputs-from . sealab#sealab -- skill upgrade -`, which builds the program alone.
With a profile, take the steps of `sealab skill upgrade`, "From a Nix profile".
For the program alone in a profile, take the package `sealab`, as in `nix profile add github:olix0r/sealab/stable#sealab`.

### Going back

In an older version the default package is the program alone, and it has no `sealab host install`.

## 2026-12-27: `sealab host install` sets sealab up on a host, from the files of a release

### New

`sealab host install` sets sealab up for the user who runs it, from files that are already on the host.
It checks the host, turns linger on, loads the images, writes the units of the Runner, the Linker and the telemetry service, starts them, and waits until the Linker answers with the version of the command.
It gives the image of that version the tag `localhost/sealab:installed`, and each install moves that tag.
It gives the root the word `sealab` for that tag when the root lacks the word.
A word `sealab` that leads elsewhere stays as it is, and the command says where it leads.
A task that runs keeps its image, and a task that starts later takes the image of the new version.
It reports all checks that fail at once, before it changes anything.
`--dry-run` makes the same checks, prints each step and changes nothing, and `--no-telemetry` leaves the telemetry service out.
`--images DIR` names the directory of the image archives, by default `../share/sealab/VERSION` from the real path of the binary.
The same command of another version updates the install, or takes it back.
When the new version does not answer in time, the command puts the old units and the tag back, starts the old units and ends with an error.
It refuses to restart the Linker or the Runner while a `sealab task run` without `--detach` runs, and names the task.
It refuses a unit file of one of its names that it did not write or that changed since, and a host where the Nix module runs sealab.
`sealab host uninstall` stops and removes the units that `sealab host install` wrote, and prints what it leaves.
It refuses while a task of a realm runs, and names the realm.
Wait for the task, or stop it with `sealab task stop`, and stop the daemon of a daemon's task with `sealab daemon stop`.
`sealab skill upgrade` gives the steps of an update for such an install.

### Do

Nothing, for an install by hand or with Nix.
`sealab host install` does not take over the units of an install by hand: it refuses them, and changes nothing.

### Going back

An older version has neither command.
Run `sealab host uninstall` before you install such a version by hand.

## 2026-12-27: a daemon that waits blocks no change of its realm, and `sealab daemon start` keeps the schedule

### New

A daemon in the state `waiting` has no task and blocks no change of its realm or of a realm above it.
A bind to another server, an unbind, or a change that takes a word away needs no stop of such a daemon, and its next task starts with the realm as it is then.
`sealab realm unbind` still refuses a word that a daemon names, in any state, until the daemon is removed.
A daemon in the state `starting` or `running` blocks such a change as before.
`sealab daemon start` of a stopped daemon with a schedule (`--cron`) starts no task: the daemon waits for its next time, and the command prints that time.
`sealab daemon start --now` starts a task at once, and the daemon then waits for its next time.
A stopped daemon with no schedule starts a task at once, with `--now` and without it.
`sealab realm apply` makes a daemon with `cron` also in a realm where a name is still to change.
`sealab realm apply --replace` leaves a daemon that waits and agrees with the text, also when the Linker refuses the change of its realm.

### Do

Add `--now` to each `sealab daemon start` that must run a daemon with a schedule at once.
A program that calls the endpoint `StartDaemon` itself gives `"now": true` for that.

### Going back

Remove `--now` from each `sealab daemon start` and `now` from each call of `StartDaemon`, install the older version, and restart the Linker.
A start of a stopped daemon with a schedule then starts a task at once again, and a daemon that waits blocks those changes until it is stopped.

## 2026-12-27: a bind moves to another path of the same server while tasks run

### New

`sealab realm bind REALM --bind PATH=SOURCE` is taken while a task runs or a daemon is not stopped, at or below the realm, when PATH then leads to the same server as before by another SOURCE.
A daemon that waits for its time does not hinder it, and keeps its time.
The realm's record holds the new SOURCE.
A change that leads PATH to another server is refused while a task runs or a daemon is not stopped, as before.

### Going back

Install the older version, and restart the Linker.
A bind that moved stays as it is, and the older Linker refuses the next move while a task runs or a daemon is not stopped.

## 2026-12-27: a task that prints often costs the Runner less

### New

The Runner looks at the files of its output directory at most about 50 times a second while tasks print, where it looked up to about 1,000 times.
On a host with 593 files there, a task that prints often costs the Runner a few hundredths of a processor, where it cost up to 0.4.
An attached task, or a task that an older Runner started, can hold about 40 MB of its result on the disk past the limit for a moment, when it prints 1.4 GB a second.
What the Runner keeps of a result is as before.

### Do

Restart the Runner after the install.

### Going back

Install the older version, and restart the Runner.

## 2026-12-27: a detached task is one unit, with `sealab-tether` as podman's monitor

### New

No `conmon` runs beside a detached task: podman starts `sealab-tether` in its place, and `sealab-tether` is the main process of the task's unit.
A detached task with tethers has one unit of systemd, `sealab-realm-...-ID.service`, as a task with none has.
It has no unit for its network and no logger, neither for its log nor for the facts of its tethers.
`sealab task output --tether` reads the facts as before.
A detached task whose network ends while it runs is `failed` with the reason `tether`, and has no exit status of its own.
Before, it was `failed` with the status 137 and the reason `self`.
Its log then holds the line `sealab: the network of this task ended, so the task ends`.
A detached task whose network does not start is `failed` at its start, and its log says why.
The task's log, which is its standard error, also holds what podman says when it cannot start a detached task, as for an image that is not there, and what `sealab-tether` itself says.
The journal holds neither.
The Runner starts no detached task when its `sealab-tether` is not a file that it can run, and the error says so.
An attached task, which is `sealab task run` with no `--detach`, has the units that it had, and `conmon` runs beside it.
A task that runs through the restart of the Runner keeps its units, and is read, stopped and removed as before.

### Do

Install the `sealab-tether` of this version before the Runner restarts: with an older one, each detached task fails at its start.
By hand, run `cargo install --locked --path tether` in the checkout.
With Nix, the switch brings both programs.

### Going back

Install the older version of both programs, and restart the Runner.
A task that this version started runs on, and the older Runner reads, stops and removes it.
A Runner from before the entry below does not know the reason `tether`, and leaves the files `ID.pid` and `ID.run` of such a task in the output directory.

## 2026-12-27: a detached task with no tethers is one unit, which `sealab-tether run` holds

### New

A task that starts detached and has no tethers has one unit of systemd, and no unit `sealab-log-ID`.
The main process of that unit is `sealab-tether run`: it starts podman, writes the task's result and its log into the files of the output directory, and ends with the task's status after the last byte.
A read at the task's end gets every byte that the Runner keeps of both streams.
What the task prints, and what podman says when it cannot start the task, is in the task's files, and `sealab task output` shows it.
What `sealab-tether` itself says goes to the journal: `journalctl --user -u UNIT` shows it, where UNIT is the task's unit, `sealab-realm-...-ID.service`.
A task whose `sealab-tether` is killed or fails is `failed` with the new reason `tether`, and has no exit status of its own.
A task keeps at most 1 GiB of its result, also where `--output-limit` of the Runner is higher.
A task with tethers and an attached task, which is `sealab task run` with no `--detach`, have the units that they had.
A task that runs through the restart of the Runner keeps its units, and is read, stopped and removed as before.

### Do

Install the `sealab-tether` of this version before the Runner restarts: with an older one, no detached task without tethers starts.
By hand, run `cargo install --locked --path tether` in the checkout, and then `~/.cargo/bin/sealab-tether run 2>&1 | wc -l`.
Go on when it prints `1`: a program that has `run` refuses the empty line in one line, and an older one prints its usage, which has more.
With Nix, the switch brings both programs.

### Going back

Install the older version, and restart the Runner.
A task that this version started runs on, and the older Runner reads, stops and removes it, but does not know the reason `tether`.
The older Runner does not remove the files `ID.pid` and `ID.run` of those tasks, which stay in the output directory.

## 2026-12-27: a task's log is in a file that `sealab-tether log` writes, and not in the journal

### New

A task's log and the facts of its tethers are files in the Runner's output directory, and `sealab task output` reads them there.
A task that prints fast no longer makes a task of another realm lose log lines.
The logger of a task runs in the slice of the task's realm, so its work counts toward the limits of the realm, and it ends when the task ends.
Each log keeps its last 16 MiB byte for byte, so blank lines and each `\r` come back.
Every install needs `sealab-tether` and Linux 6.12 or later (`uname -r` shows the version).
The Runner does not start with no `sealab-tether`, on an older kernel, or where `sealab-tether log --check` fails on its output directory, and says why.

### Do

By hand, the host needs Rust 1.87 or later with Cargo and a linker (`cc`).
By hand, before the restart, run `cargo install --locked --path tether` in the checkout, and then `~/.cargo/bin/sealab-tether log --check "${XDG_STATE_HOME:-$HOME/.local/state}/sealab/output"`.
With Nix, after `nix flake update sealab` and before the switch, run `nix run --inputs-from . sealab#sealab-tether -- log --check "${XDG_STATE_HOME:-$HOME/.local/state}/sealab/output"` in your flake's directory.
Go on only when this check exits 0: else the new Runner does not start, so do not restart or switch.
By hand, then copy `units/sealab-runner.container` to `~/.config/containers/systemd/` with your own changes, and where your program or your `--output` differs, name yours there and in the check.
With Nix, remove a line that sets `services.sealab.tetherPackage` to null: the option has the package as its default.
With Nix, each fragment of an inference service now gives its service a tether to its provider, also where you set no `services.sealab.tetherPackage`.
A daemon that is there keeps its network: `journalctl --user -u sealab-apply` names each one, with the command that replaces it.
A realm of your own that takes `inet` needs `services.sealab.networks.inet = "pasta:--map-guest-addr,none";`, because these fragments no longer give the root that word.
`sealab task output` shows no log of a task that started before the restart: read it with `journalctl --user -t ID`, or before the restart.

### Stop using

`journalctl --user -t ID` shows no log of a task that starts after the restart: use `sealab task output ID`.
The flags `--cat` and `--journalctl` of the Runner are gone, and the Runner refuses them: remove them from your unit.

### Going back

Install the older version and its unit of the Runner.
The older Runner reads logs from the journal, so it shows no log of a task that ran under this version.
It does not remove the log files of those tasks, which stay in the output directory.

## 2026-12-27: the module of Nix has options for the image sealab and the certificates

### New

With the option `services.sealab.sealabImage`, the Runner of the module has the flag `--sealab-image`. The default is off.
The option `services.sealab.caFile` gives the Runner its flag `--ca-file`. The default is the Runner's own, and `""` turns the certificates off.

### Do

Nothing is necessary.

### Going back

Take the two options out of the configuration, and switch.

## 2026-12-27: a task with a network or with tethers has the certificates of its host

### New

From this install on, each task with a network or with tethers gets the host's bundle of certificate authorities and trusts whom the host trusts; `--ca-file=` on the Runner turns it off.
The bundle is at `/run/sealab-certs/ca-certificates.crt`, read-only.
`sealab-proxy` points `SSL_CERT_FILE` and `GIT_SSL_CAINFO` at that file for the program that it starts, and keeps each of the two that the image or the task sets, also when it is empty.
A container without the proxy has the file and no variable.
A task can read the name of each authority in the bundle, also of a private authority of a company.
The host's file takes the place of the file that a program reads by default, and of git's setting `http.sslCAInfo`.
Go, OpenSSL and Debian's git still trust an authority that `update-ca-certificates` added to a Debian image.
A program with a list of its own, such as Node, Python's `certifi` or Java, does not read these variables.
The Runner has a flag `--ca-file PATH`, by default `/etc/ssl/certs/ca-certificates.crt`.
With no such file on the host, a task starts without it, and the Runner logs that once at its start.
A task that runs keeps the file that it started with when the host replaces the bundle by a rename, as `update-ca-certificates` does, and sees the new content when the host writes into the file.
A task with no network and no tether is as before.

### Do

Build the images again, so that their proxy sets the two variables.
Start the Runner again.
For an image that trusts an authority of its own from another place, such as a file that `http.sslCAInfo` names, set `SSL_CERT_FILE` and `GIT_SSL_CAINFO` with `ENV` to the image's own bundle.

### Going back

To turn this off, add `--ca-file=` to the line `Exec` of `~/.config/containers/systemd/sealab-runner.container`, run `systemctl --user daemon-reload`, and restart `sealab-runner`.
Write it with `=`: Quadlet of podman 5.7.0 drops an empty word, so `--ca-file ''` becomes `--ca-file` with no value, and the Runner does not start.

## 2026-12-27: the Linker bounds the calls that a realm makes in a second

### New

The tasks of one realm together make 10,000 calls at once, and 1,000 a second after that.
A call above that waits until its turn, and is not refused.
The bound of 256 open calls of a socket, which counts the calls that wait, can still refuse a call.
The bound holds against a careless program, and not against one that tries: it does not slow those refusals, and a client that keeps 256 calls open draws them at any rate.

## 2026-12-27: a realm takes a bound on the live realms and tasks below it

### New

`sealab realm new` and `sealab realm bind` take `--live N`, a bound on the live realms and tasks in a realm and below it.
With it, one realm cannot take each place of the host from the others.
For example, `sealab realm bind team --live 32` bounds the realm `team`.
A new realm, daemon or task that would pass the bound is refused with `unavailable`.
A realm with no bound of its own is bound by the realms above it, and the cap of the host stays.
A bound below what lives now stops nothing: each start is refused until the count is below the bound.
The text form of a realm has the member `live_max`, and `sealab realm show` prints `live N` in the line `limits`.

### Going back

An older `sealab` does not know `--live`, and an older Linker holds no bound of a realm.

## 2026-12-27: a task runs any Linux image, with sealab mounted

### New

The Runner has a flag `--sealab-image NAME`.
With it, each task gets the image NAME, read-only, at `/run/sealab-bin`, and the proxy there starts the program of the task's image, so that image needs no part of sealab.
A task runs as the `USER` of its image when that is not root, else as the user that the label `devcontainer.metadata` names, else as root.
`/run/sealab-bin` comes first on the `PATH` of a task, and `/run/sealab-bin/python` first on its `PYTHONPATH`.
With the flag, an image whose program must be process 1, such as one with s6, does not run.
With the flag, a task does not start when its image names no command and the start gives none.
Without the flag each start is as before.
`docs/reference/images.md` says what an image must bring.

### Do

Nothing is necessary.
To turn the mount on, build `localhost/sealab:dev`, add `--sealab-image localhost/sealab:dev` to the line `Exec` of `~/.config/containers/systemd/sealab-runner.container`, run `systemctl --user daemon-reload`, and then `systemctl --user restart sealab-runner`.
After each new build of that image, restart the Runner: a task gets the image that the Runner found at its start.
Keep the old images of your tasks until the step is sure: an image without a binary of sealab has no proxy under a Runner without the flag.

### Going back

Take the flag out of the unit, run `systemctl --user daemon-reload`, and restart `sealab-runner`.

## 2026-12-27: git 2.39 can read what `git-remote-sealab` fetches

### New

A `git clone sealab::NAME` with git 2.39 no longer fails at `could not open '-'`.

### Do

Build each image that holds `git-remote-sealab` again.

## 2026-12-27: the proxy passes more signals, and only a stop starts its wait

### New

The proxy passes INT, QUIT, HUP, USR1, USR2, WINCH and the real-time signals from SIGRTMIN+1 on to the program of a task.
TERM, INT and QUIT start the wait of 8 seconds before the kill.
The others start no wait, so a program can reload on HUP and run on; until now a HUP started the wait.
Before the program starts, TERM, INT and QUIT end the task, and the proxy drops the other signals.
`sealab-proxy --stop-signal NAME` sends the signal NAME to the program on TERM.

### Do

Build the images of tasks again.

## 2026-12-27: a front finds its harness, brings its settings and keeps the PATH of a login shell

### New

The front of a harness starts the program in `/usr/local/libexec/sealab`, else the first one on PATH, else the one in `$HOME/.local/bin`.
With none, it ends with the status 127 and names the harness.
The front sets the settings of its harness itself, and only those that are absent: a variable of the task, the realm or the image wins.
An `ANTHROPIC_BASE_URL` of the task, the realm or the image that is not `http://localhost` now takes effect: Claude Code calls that address, and not the realm's service.
Until now the variable `ANTHROPIC_UNIX_SOCKET` of the agent image sent each call to the realm's service all the same.
A command that Claude Code runs, or that Codex runs in a task of its front, keeps the programs of the front's PATH, also where Claude Code would start a login shell.
The image of the agents has no `ENV` line of a harness: a program that starts a vendor's program by its path sets what it needs itself.

### Do

Build `localhost/sealab-base:dev` again, and then each agent image: an agent image takes the binary from the base image.

## 2026-12-27: the image `sealab` holds the names of sealab, the module and the login of agy

### New

The image `localhost/sealab:dev` holds, beside the binary, the links `sealab-proxy`, `git-remote-sealab`, `claude`, `codex`, `agy` and `sealab-claude-inbox`, the module `python/sealab.py` and the script `sealab-agy-login`.

### Do

Build the images with the commands of `docs/reference/install.md`, "Install", "An agent with a model" and "The images": the files that the build of each image needs have new places.

## 2026-12-27: `sealab skill upgrade` gives a step back by hand as steps of its own

### New

"A step back" of the steps "By hand" stands in the order in which you do it.
Its first step asks the newer binary for the Going back parts, before the build of the older one replaces that binary.
The steps by hand take a version with `git fetch --tags` and `git checkout VERSION`, in place of `git pull`, which fails in a checkout of a tag or a commit and cannot go to an older one.

## 2026-12-27: `sealab skill upgrade` says with Nix too which daemons to start again

### New

A switch leaves the task of each daemon that runs on its old image.
The topic now gives the step on the daemons once, for both ways: how to see which ones run an older image, the stop and the start, and when to leave a daemon with `--cron`.

## 2026-12-27: a tether to Go's module proxy gives a realm more modules

### New

`docs/reference/agents.md`, "Go modules for a realm" gives a tether to `proxy.golang.org` and `sum.golang.org`, with which a task fetches the modules that its image lacks.
It needs `sealab-tether`, and no script of the checkout.
The tether opens a way out: a task can name any public module to the proxy, and the name can carry data out.
A volume of modules stays as the way for a realm that must have no network, and a realm that holds one needs no change.
The commands that fill it are in the comment at the head of `gomod/fill.sh`.

## 2026-12-27: two commands of the host place a key, and no script of the checkout

### New

The reference places the key of a service with `install -d -m 700 DIR` and `(umask 077; systemd-ask-password -n "API key:" > DIR/key)`.
Both are commands of the host, so an install from files needs no checkout for them.
The second command also replaces a key, and a call fails from its start until you end the line.
`docs/reference/inference.md`, "The key file" gives the rename that leaves no such time.
`sealab skill agent` tells an agent of the host to give you the second command, never to ask for a key, and never to read its file.

### Stop using

`demo/place-key.sh` is gone.
A key that it placed stays as it is.

## 2026-12-27: `sealab skill upgrade -` compares the installed list of changes with the new one

### New

`sealab skill upgrade -` reads from standard input what `sealab skill changes` of the installed binary printed.
It prints the steps of the upgrade, how many entries that list lacks, and each of those entries, wherever it stands in this file.
It goes by the headings, and asks no Linker.
When that list holds an entry that the new binary lacks, it says so: that is a step back, or another branch.
A text that holds no heading of an entry is a misuse.
Without `-`, the topic still picks entries by their order, and says before them that `-` is the exact way.
The steps "By hand" say how to find the binary, the images, the units and the daemons that an upgrade changes.
`sealab linker --check` with an argument is a misuse, with status 2.

### Do

Before you build, keep the list of the installed binary: `sealab skill changes > FILE`.
Then ask the new binary: `bin/sealab skill upgrade - < FILE`.
With Nix, one line does both: `sealab skill changes | nix run --inputs-from . sealab -- skill upgrade -`.

### Going back

Give the newer binary the list of the older one, before you leave it: the entries that it prints are those whose Going back parts you do, from the newest to the oldest.
An older `sealab` does not know `-`.

## 2026-12-27: an agent drives an upgrade, and a switch refuses a version that cannot start

### New

`sealab skill upgrade` gives the steps of an upgrade, with Nix and by hand, and then the entries of this file that are newer than the version that runs.
Give an agent of the host this task: "Upgrade sealab, as `sealab skill upgrade` says."
Ask the new binary, before you install it: an installed binary does not know the changes of a newer one.
When the topic cannot know which entries are newer, it says so, and leaves none out.
Between two headings of a version it cannot know, unless the build that runs is its own.
`sealab skill changes` still prints the whole file.
`sealab linker --check` says whether the Linker of that binary can start with the records and the services of this host.
It changes nothing, asks neither the Linker that runs nor the Runner, and prints no value of a variable, an attribute or an argument.
On a refusal it prints the line of the Linker, with the way out, and its status is not 0.
A check that cannot run says so, and its status is 0.
It does not see what a start meets after its reads, such as a Runner that does not list its tasks.
With Nix, a switch runs this check before it changes anything, and a refusal stops the switch.
NixOS needs a nixpkgs with `system.preSwitchChecks` for that.
At its end, `sealab-apply` compares the build of the Linker that runs with the build that it loaded, and fails when the two differ.

### Do

`sealab skill setup` refuses to replace the skill that an older binary wrote.
If you ran it, remove that file, and run `sealab skill setup` of the new binary.
With `services.sealab.skill` stated, the module of home-manager places the skill at a switch, and you do neither.
Without Nix, run `bin/sealab linker --check` with the new binary before the restart.

### Going back

An older `sealab` has neither the topic nor the check: read the Going back parts with the newer binary before you leave it.

## 2026-12-27: `agy` can call for an image through sealab

### New

The service `sealab-svc-antigravity` and the kind `antigravity` of the proxy pass one more call, `/v1internal:generateContent`, at the endpoint `GenerateContent`.
`agy` makes that call for its tool `generate_image`, which got a 404 of the proxy until now.
A realm that holds the service can then make images on your account.
The agent `sealab` of the task image does not have the tool: a task that wants an image brings an agent definition that names `generate_image`.
Nobody has yet seen Google answer this call for a login that the service holds.

### Do

Build and install both images again, that of the service and that of the tasks: the proxy is in the task image.
With one of the two alone, the call still gets a 404.

## 2026-12-27: a task gets no account and no mount that its image did not ask for

### New

A task whose user the `/etc/passwd` of its image does not hold has no entry there.
Its `HOME` is empty when the image sets none, where it was `/`, `whoami` finds no name, and `os.userInfo()` of node throws.
Until now podman wrote an entry, and its name could be that of an account of the host.
A user that the image holds keeps its name and its `HOME`.
An image with a link at `/etc/passwd` or `/etc/group`, such as `docker.io/nixos/nix`, starts.
A task whose program is an init, such as `/sbin/init`, gets no mounts for that name.
A task does not start with the `WORKDIR` of its image when that is no absolute, clean path of at most 1024 bytes without a control character.
The start gets `invalid_argument`, and the message says to give `--workdir`.
An image of no layer does not start.

### Do

When a program of an image of yours needs a home or a name and its user is not in the image, give the task `--env HOME=DIR`, or build the image with the user in its `/etc/passwd`.

## 2026-12-27: a call whose caller left is not recorded as answered

### New

A caller can leave while the body of its call goes to the service, and the service can answer the cut body.
The line and the span of the call then held the status of that answer, and the span of an answer of 500 or above, or of one that was cut, was a failed call.
The call now has the status 0 and the error `the client went away`, as each call whose caller left before an answer began.

## 2026-12-27: a task that a stop reports ended holds nothing back

### New

A stop of a task or of a daemon could answer `done` true while the Linker still counted a task as not stopped.
That happened when a second stop of the same task was under way, such as the daemon's own.
The next call that waits for the task, such as `sealab realm unbind` of the image that the task names, was then refused.
It is taken now.

## 2026-12-27: A change of a realm holds its rules below it, and a restart holds the limits of the record

### New

A change of a realm that would give a realm below it the volume service without the realm service gets `invalid_argument`.
Before, `sealab realm unbind` or `sealab realm bind` of a realm above could do that.
A realm that is made while a realm above it, or the root, changes is held to the same rules as one that is made after the change.
A `sealab realm new` that such a change overtakes answers `unavailable`: run it again.
After a restart of the Linker, the Runner applies the limits that `sealab realm show REALM` prints, also when the Linker ended in the middle of a change of them.
A limit that the Runner does not take then does not stop the restart: the log of the Linker names the realm.
A `sealab realm bind` that gives two volumes with one name in one call gets `invalid_argument`: before, without `--exact`, the last one won.
`sealab realm unbind REALM --tether /PATH` says that a shorter bind gives a path only when that bind gives a tether there.
A task that started with no tether does not hinder the removal of a tether that its realm got later.
In a realm from an older record, a network of the host that is spelled like a word of the root no longer hinders `sealab realm unbind --network WORD` on the root.
There too, `sealab realm unbind --bind /sealab.task` with no NAME names the bind of the realm's maker, and takes no inward name at `/sys/task`.

## 2026-12-27: A `tls` rule that states a name refuses an encrypted hello

### New

A rule such as `out tls to example.com:443` or `out tls to *.example.com:443` refuses a connection whose TLS hello has the extension `encrypted_client_hello`.
That extension can hold a second name, which `sealab-tether` cannot read and the server can act on.
The fact of the refusal has the reason `encrypted-hello`, and `sealab task output --tether TASK` prints it.
A rule `out tls to public:443` does not look at the name, and does not change.

### Do

Look for a program in a task that sends the extension: a browser does, also when it does not use it, and nobody can tell the two apart.
Give the realm of such a program a rule that states no name, such as `out tls to public:443`, which permits each public address on that port, or turn the extension off in the program.

### Going back

An older `sealab-tether` takes such a hello, and checks only the name that stands in the open.

## 2026-12-27: an image changes nothing outside its container

### New

A start leaves nothing in a read-only volume or in the realm's socket directory for what the image holds.
Until now podman could make a directory there.
The start does not check a `WORKDIR` that passes a link in a volume that the task writes.
A task does not start when its image has a link on the path of a mount of the task, such as `/vol`, `/run`, `/tmp` or `/etc/hosts`, or on the path of its working directory.
The start gets `invalid_argument`, and the message names the link and where it leads.
A task does not start when the `WORKDIR` of its image is missing in a read-only volume or below `/run/sealab`.
The `HEALTHCHECK` of an image does not run.
A start takes longer, because the Runner first reads the image.

### Do

When a start names a link of an image of yours, build the image with a directory, or nothing, in place of the link.
When it names a link on the path of the working directory, give the `WORKDIR` or the `--workdir` that the link leads to.
When an image of yours names a `WORKDIR` in a volume that a task has read-only, make the directory in the volume first, or give the task a `--workdir`.

## 2026-12-26: `/sys/version` says which build the Linker is

### New

The Linker serves `/sys/version`, with the one call `Get`: `sealab service call /sys/version/Get` prints the build of the Linker that runs, as `sealab version --json` prints that of the command.
Both have two new members: `platform`, such as `linux/amd64`, and `built_by`, which is `nix` for a build of Nix and `go` for each other build.
`sealab version` prints five lines now, with `platform` and `built by`, and its values start in a later column: a program reads `sealab version --json`.
The member `runner` says the same of the Runner, and `tethers` says whether the Runner has a path for `sealab-tether`.
Both are absent when the Runner is older, is away or does not answer in 2 seconds.
After an update, compare it with `sealab version`: at the host, an answer `not_found` means a Linker from before this change.
A realm has the path when its maker binds it, with `--bind /sys/version`, and a host can lend it over a bridge (`docs/reference/bridge.md`).
A realm that holds the set `/sys` gets `/sys/version` with it, also a realm from before the update; a realm that holds single paths gets nothing.

### Do

Before the restart, look at what `sealab realm show` prints for the root.
If it lists a bind at `/sys/version` or below it, run `sealab realm unbind --bind /sys/version` with the path that it lists: the new Linker does not start while the record of the root holds it.
If the new Linker does not start for that reason, take the step back that `sealab skill upgrade` of the new binary gives, run that unbind with the older sealab, and update again.
A realm that holds that name from the root, such as by `/v=/sys/version`, keeps its bind, which leads to the version service after the update: take it away with `sealab realm unbind REALM --bind /v` before the restart, from the deepest realm that holds it up, while no task runs in the realm.
With Nix, take such a bind out of the description too.
A realm below the root that binds something of its own there keeps it.
If a realm that holds `/sys` must not learn the build, bind the single paths in its place.

### Going back

An older Linker has no `/sys/version`.
It restores a realm that binds it, and a call of the path then answers `unavailable`.
Before you go back, take the bind from each such realm with `sealab realm unbind REALM --bind PATH`, while no task runs in the realm.

## 2026-12-26: `sealab top` marks the network of a task

### New

The column NET of `sealab top` holds a mark in place of a word: `⇢` for a task or a daemon with tethers, `⇄` for one with a network, and nothing for one with neither.
The key `i` gives the word of the network.

## 2026-12-26: `sealab task run` sends its input only with `-i`

### New

`sealab task run -i`, or `--stdin`, sends the standard input of the command to the task.
Without it the command reads nothing from its standard input, and the task finds its input at its end at once.
So a pasted block, a script in a pipe and a `while read` loop keep their next lines, and no call needs `< /dev/null`.
When the standard input is a file with bytes that nothing has read yet, the command says on standard error that it did not send them, and goes on.
For a pipe it says nothing.

### Do

A `task run` that gets a file or a pipe needs `-i` now: without it, `cat > FILE` in a task writes an empty file, and `python3 -` and `sh -s` run nothing, each with status 0.
1. Find the calls in your scripts: `grep -rnE -B1 -A3 'sealab[^|]* task run' DIR`.
   Look for a `|` before the call, also at the end of the line above it, and for a `<` after it, also on a line that `\` continues.
   The command does not find a call through a variable, such as `$S task run`, or one that a program makes from a list of words.
   Neither a `|` nor a `<` marks a call that reads the input of its script or function, as in `backup | ./restore.sh`: read what each script gives to its tasks.
2. Give each of them `-i` when you install the new `sealab`: an older one refuses it.
3. Build each image that holds `sealab` again: an older one refuses `-i`, and a task that calls `sealab task run -i` in it fails.
   Until then, a `sealab task run` in a task of the old image sends its input as before.

### Going back

An older `sealab` refuses `-i`: take it out of your scripts again.

## 2026-12-26: `rasta` is `sealab-tether`, and comes with sealab

### New

The program that makes the network of a task with tethers has the name `sealab-tether`, and its source is in this repository, in `tether/`.
A task finds its host as `host.sealab.internal`.
A line of a process list says which realm and which task a process of `sealab-tether` serves.

### Do

Only a host that has `--rasta` in its Runner's unit, or `services.sealab.rasta` in its description, does this, but for the last line.
Without Nix, run `cargo install --locked --path tether` in the checkout, with Rust 1.87 or later.
In the line `Exec=` of `sealab-runner.container`, put `--sealab-tether PATH` in place of `--rasta PATH`, with the path of the new program, then run `systemctl --user daemon-reload` and `systemctl --user restart sealab-runner`.
When a task with tethers has started with it, `cargo uninstall rasta` takes the old program away.
A task that runs keeps the network that the old program made, and needs that file no more: restart no daemon for this.
This takes the place of each `cargo install --git` of `rasta` in an older entry: the repository that they name gets no more changes.
With Nix, run `nix flake update sealab`, and write `services.sealab.tetherPackage = sealab.packages.${system}.sealab-tether;` in place of `services.sealab.rasta`.
With Nix and no flake, the package is `sealab.packages.sealab-tether`, which `default.nix` gives.
A package of your own needs `bin/sealab-tether`.
If your flake sets `sealab.inputs.rasta`, take that line out, also when you use no tether: the input is gone.

### Stop using

`--rasta`, `services.sealab.rasta`, `packages.rasta` and the name `host.rasta.internal` go on working.

### Going back

An older Runner knows `--rasta` alone: put that word back in the unit, with the path of the new program or of the old one.
With Nix, write `services.sealab.rasta` with `packages.rasta` again: an older module has no `tetherPackage`.

## 2026-12-26: `sealab version` says which build a binary is

### New

`sealab version` prints the version, the commit and the date of the commit that the binary was built from, and `sealab version --json` prints them as one object.
The command calls no service.
A value that is `unknown` is one that the build does not hold, such as each of the three for a `go build` in an unpacked archive (`docs/reference/command-line.md`, "Which build a binary is").
With Nix, an update to any new commit now restarts the Linker and the Runner, because the binary holds the commit: that ends each `sealab task run` without `--detach`, and no other task.

## 2026-12-26: A tether is the one documented way to a network

### New

`docs/reference/install.md`, "Tethers", walks the first tether; `--network` still works.

### Do

On a host with `rasta`, move each daemon that `sealab daemon list` shows with a network in NETWORK to a tether.
A daemon whose tasks reach other tasks on a podman network keeps it: no tether does that.
1. For each host that a daemon calls, give the root a tether (`docs/reference/inference.md`, "The network", has the hosts of the inference services): `sealab realm bind --tether /net/NAME='out tls to HOST:443'`.
2. Lend it down with `sealab realm bind REALM --tether /net/NAME`, from the top realm to the realm of the daemon.
3. For each daemon: keep `sealab daemon show DAEMON --realm REALM --json` in a file, and see that a call answers.
4. Run `sealab daemon remove DAEMON --realm REALM`, then `sealab daemon new` with no `--network`, and with the image, arguments, variables, names and other options of the file.
   The removal also removes the ended tasks of the daemon and what they printed.
5. Call again. If it fails, make the daemon again with `--network`, which is the way back.
6. `sealab task output --tether TASK` names each refusal: it shows the hosts that a tether lacks.
   For `pasta:-T,PORT`, use `out tcp to host:PORT` and dial `host.rasta.internal`; for `-u,PORT`, use `in udp PORT from SOURCE`.
7. Then `sealab realm unbind REALM --network WORD` from the deepest realm up, and `sealab realm unbind --network WORD` for the root last.
A tether that a running daemon has goes only after `sealab daemon stop`; `sealab daemon start` follows.

### Stop using

`--network` where a tether serves: a realm that holds both is not closed by default.

## 2026-12-26: The changes that an update asks for

### New

`sealab skill changes` prints this file from the binary that runs.

### Do

`sealab skill setup` writes a skill with one more line, and refuses to replace a skill with other text.
If you ran it before, run `sealab skill remove` with the installed binary before the build, and `sealab skill setup` with the new one after it.
If you built first, `sealab skill setup` refuses and names the file: remove that file, and run it again.
The module of home-manager places the skill at a switch, and needs neither.

## 2026-12-26: A list of open items

### New

`sealab-svc-items` serves one list of what sessions and agents leave open, with the calls `File`, `List` and `Close`.
It is a service of its own: build its image and start its daemon only if you want the list (`docs/reference/services.md`, "A list of open items").

## 2026-12-26: One thing taken away from a realm

### New

`sealab realm unbind REALM --image WORD` takes one thing away, and the rest stays.
It also takes `--bind`, `--network`, `--device` and `--tether`.
Take from the deepest realm first: `sealab realm unbind --image WORD`, with no REALM, takes it from the root.
A realm below that would lose an image, a network, a device or a tether refuses the call.
A name of the root is the exception: `sealab realm unbind --bind PATH` takes it while realms below hold it, and their calls then fail.
Look for a realm that holds the name before you take it; `sealab realm bind --bind PATH=SOURCE` gives it back, and each realm below has it again.

### Stop using

`sealab realm bind --exact` to take one thing away: a slip there takes a service from a realm that runs.

## 2026-12-26: The Nix module states tethers

### New

The options `services.sealab.tethers."/PATH"` and `realms.NAME.tethers` state tethers.
With `services.sealab.rasta`, each fragment of an inference service gives its service a tether to its provider alone.
The fragment `git` takes its rules as `tether`.

### Do

A daemon that is there keeps the network `inet`: `journalctl --user -u sealab-apply` names each one, with the command that replaces it.
A realm of your own that takes `inet` needs `services.sealab.networks.inet = "pasta:--map-guest-addr,none";` once `rasta` is set.

### Going back

Before you take `rasta` away, replace each daemon that was made with a tether: it starts no task without `rasta`.

## 2026-12-26: A task can have /dev/kvm

### New

`sealab realm bind --device kvm=/dev/kvm` gives the root the word, and `sealab task run --realm REALM --device kvm ...` gives a task the device.

### Do

The account of sealab must be in the group of `/dev/kvm`, which `ls -l /dev/kvm` shows.
After you add it to the group, boot again: a user manager that is older than the group fails the task with status 4.

### Going back

Before a step back to a Linker that takes no path as the source of a device, take the word of `/dev/kvm` out.
End the tasks and remove the daemons that name it.
Run `sealab realm unbind REALM --device WORD` for each realm that holds it, then `sealab realm unbind --device WORD` for the root.
With Nix, take it out of the description too.
A Linker that finds the path in the record of the root holds that record: the root binds no name and holds no word and no tether, and no realm that takes a word or a tether of it is served.

## 2026-12-26: Several rules in one tether

### New

One tether can hold several rules, with `;` between two: `sealab realm bind --tether /net/x='out tls to a.example:443; out tls to b.example:443'`.

### Stop using

Several tethers for one need: bind one tether with the rules, and unbind the others.

### Going back

Before a step back to a version of sealab in which a tether is one rule, give each tether of the root one rule.
Such a version does not split a text at `;`: it gives the whole text to `rasta` as one rule, at each start of a task.
It holds the whole root when such a text has more than 1024 bytes.

## 2026-12-26: Tethers, a network that reaches what you name

### New

`sealab realm bind --tether /llm='out tls to api.anthropic.com:443'`, then `sealab realm new REALM --tether /llm`: a task of REALM reaches that host and nothing else.
`in tcp 8080 from 192.168.1.0/24` serves a port to a prefix, and `from public` to each public address.
`sealab task output --tether TASK` lists what a task opened and what was refused.

### Do

Only a host that wants tethers does this: they need `rasta`, and Linux 6.12 or later; `uname -r` shows the version.
Without Nix, the host also needs `nft` and `ip`.
Without Nix, run `cargo install --locked --git https://tangled.org/olix0r.net/rasta`, add `--rasta PATH` to the line `Exec=` of `sealab-runner.container`, then run `systemctl --user daemon-reload` and `systemctl --user restart sealab-runner`.
A copy of the units at a later update drops `--rasta`: add it again.
With Nix, set `services.sealab.rasta`.
If a `realm bind` of the root refuses a rule that this page shows, update `rasta`: run `cargo install` again and restart the Runner, or run `nix flake update sealab`.

### Going back

A version with no tethers gives a task none, so first make again with `--network` each daemon that needs a network.
It drops the tethers from each record that it writes: bind them again after you return.

## 2026-12-25: A bridge joins two hosts

### New

A task of one host calls a service of another by a path, such as `/peers/NAME/SERVICE` (`docs/reference/bridge.md`).
The tokens of a borrowed model count on the borrowing host: `sealab realm bind peers --attr sealab.telemetry/facts=enabled`.

### Do

For the tokens, update both hosts, and give the realm of the bridge the attribute through each realm above it.
You need this when `sealab top` shows calls over the bridge and no tokens.
Do not give it when both ends are on one host.

## 2026-12-25: Names are paths

### New

`sealab realm new REALM --bind /model/anthropic=/anthropic` binds a path to a path, and lends all below it.
The services of the system are at `/sys/task`, `/sys/realm`, `/sys/volume`, `/telemetry/write` and `/telemetry/read`.

### Do

The Linker does not start when the host has a service named `sys` or `telemetry`.
Look for `sealab-svc-sys.container` and `sealab-svc-telemetry.container` in `~/.config/containers/systemd`, and give such a service another name.
If the installed Linker is of 2026-12-24 or earlier and you may want to go back to it, stop it before the update with `systemctl --user stop sealab-linker`, and copy `~/.local/state/sealab/state`.

### Stop using

The names `sealab.task`, `sealab.realm`, `sealab.volume` and `sealab.telemetry.write` in a bind: write the path.
A realm that holds one of these names goes on as it is, and needs no change.

### Going back

Before a step back to a Linker that takes no path below a server, take out each bind of a realm's own that goes below a served name, with `sealab realm unbind REALM --bind PATH`.
A Linker of 2026-12-25, from before `/sys`, reads `/sys/task` as a service that the host lacks: after a step back to it, run `sealab realm bind REALM --exact --bind sealab.task`, with all else that the realm keeps.
A Linker of 2026-12-24 or earlier can hold each realm whose record has a path, and then no command reaches the realm: put the copy back, with the Linker stopped, before you start the older one.
The older Linker then removes each realm that you made after the copy, with the volumes that the realm owns: save what you need from them first.

## 2026-12-25: A task is closed further

### Do

A program in a task that makes a user namespace, such as bubblewrap, no longer starts: turn its sandbox off.
A task opens sockets of the unix, IPv4, IPv6 and netlink families alone, and runs no 32-bit program.
A task has no keyring of the kernel.

## 2026-12-24: The harness is the program of the task

### New

One image, `agent`, holds Claude Code, Codex and agy: `sealab task run --realm REALM agent -- claude 'the task'`.

### Do

The images `sealab-claude` and `sealab-codex` have no build any more, and `agent` takes their place.
Build it, and give the root the word `agent` (`docs/reference/install.md`, "An agent with a model").
Name `claude`, `codex` or `agy` after `--` in each script and daemon that runs `agent` or ran one of the two; `sealab daemon show` gives the arguments.
A task without the name of a program fails, and its output says so.

## 2026-12-24: An install with Nix

### New

The module `services.sealab` installs sealab for one user, from the flake of this repository.
A fragment states one service: `sealab.lib.fragments.anthropic`, `openai`, `antigravity` or `git`.
The modules are `homeModules.default` and `nixosModules.default` (`docs/reference/install.md`, "Install with Nix").

### Do

On a host where you installed the telemetry service by hand, set `services.sealab.telemetry.enable = false`: the unit of the module has the same name.

## 2026-12-23: The Bluesky and label services left this repository

### Do

A host that runs `sealab-svc-bsky` or `sealab-svc-label` gets no new image from this repository: keep the image that you have, or build it from the repository that holds it now.
A Go program that imports `service` takes the module `tangled.org/olix0r.net/sealab`.

## 2026-12-23: Daemons serve names

### New

`sealab daemon new DAEMON --realm REALM IMAGE --serve NAME -- ARG...` runs a server, which starts again when it ends and after a boot.
The realm holds NAME, such as `apple-press`, and can lend it.
`sealab daemon new DAEMON --realm REALM --cron '0 3 * * *' IMAGE -- ARG...` runs a task at each matching minute.
`sealab realm apply FILE` brings the realms, daemons and volumes below a realm to a text.

## 2026-12-22: The telemetry names

### Do

The telemetry service is `sealab.telemetry.write`.
Before the restart of the Linker:
If `~/.config/containers/systemd` holds `sealab-svc-sealab.telemetry.container`, stop it and remove that file.
Then move `~/.local/state/sealab/services/sealab.telemetry` to `sealab.telemetry.write`, and install the new unit (`docs/reference/telemetry.md`, "The image and the unit").
After the restart, a realm that binds `sealab.telemetry` sends nothing: for each one, from the top realm down, run `sealab realm bind REALM --bind /telemetry/write`.
`sealab realm show REALM` lists the old name, which leads to nothing; `sealab realm unbind REALM --bind /sealab.telemetry` takes it away when nothing runs in the realm.
A server that a daemon or a task serves states the tokens of its calls only when its realm holds the attribute `sealab.telemetry/facts`: `sealab realm bind REALM --attr sealab.telemetry/facts=enabled`, from the top realm down.
You need this when `sealab top` shows calls and no tokens.

## 2026-12-21: The root holds the words of images, networks and devices

### New

A realm takes an image, a network or a device by a word of the realm above it, as `--image base`.

### Do

Give the root a word for each image, network and device, as `sealab realm bind --image base=localhost/sealab-base:dev`.
You need this when `sealab realm show` on the host lists no word, or when `sealab realm new` refuses a full name of an image.

### Going back

A Linker from before the words holds each realm that takes a word of the root, and runs no task of it.
