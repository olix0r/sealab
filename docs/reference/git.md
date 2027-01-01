# The git service

The git service is bound to one remote, such as the remote for sealab's own repository.
It runs as a daemon in its own realm below `svc` (see "Setup").
A task has no key and has no network by default, so a realm reaches the remote through the service, by convention at `/s/git`.
The program is `sealab-svc-git`, the entry point of the image `localhost/sealab-svc-git:dev`.
The service keeps a bare copy of the remote in its directory on disk and runs real git for each call.
Its description states the protocol `sealab.olix0r.net/git/v1` (the constant `gitservice.Protocol` in `internal/gitservice`), and the service has three endpoints:

- `Refs` fetches from the remote into the copy and returns the remote's branches, its tags, and its `HEAD` branch.
  It lists the remote with `git ls-remote --symref` and fetches only when the copy is missing an ID from that list.
  If the remote does not use SHA-1 IDs, `Refs` returns an error saying so.
- `Fetch` returns a stream of any length containing a git bundle of the objects that the caller requests, excluding objects reachable from commits that the caller has.
  The request body is text: a `want ID REF` line for each object (where `REF` is a branch or tag name) and a `have ID` line for each commit that the caller has.
- `Push` takes an `OLD NEW REF` line for each ref, a blank line, and a git bundle of what the remote lacks.
  `OLD` is the ID that the caller expects at the remote, or 40 zeros for a ref that must not exist.
  The service refuses the entire push if any ref is outside its configuration, and the error message names the ref and the patterns.
  The service also refuses the entire push if the body exceeds its limit, if a `NEW` ID is not a head of the bundle, if the copy lacks a bundle prerequisite, if `git index-pack --strict` refuses the bundle's pack, or if bytes follow the pack.
  The service also refuses the entire push if a ref that `--forward-only` names would move by anything but a fast-forward (see "A ref that only goes forward").
  Otherwise, the service pushes each ref to the remote with a lease on `OLD`: a ref lands only when the remote has `OLD`, and then a ref that `--forward-only` does not name can move in any way.
  The response reports for each ref whether it landed or why it did not.

A bundle uses git's version 2 bundle format, as defined in `gitformat-bundle(5)`.
The service and the helper build each bundle themselves: their own code writes the header, and `git pack-objects` writes the pack.
They do not use `git bundle create` because it refuses a head given as an ID rather than a ref and refuses a bundle with no objects.
A push that moves a ref back to a commit that the remote has sends a bundle with no objects.
Each `have` that is a commit the sender has becomes a prerequisite of the bundle.
`git bundle unbundle` refuses a truncated bundle and any bundle whose prerequisites the receiver lacks.
An object ID is a SHA-1 hash of 40 lowercase hexadecimal digits, which is the hash used by the copy and by version 2 bundles.
The service and the helper refuse longer IDs.

The service receives the pack of a push into a quarantine directory, as `git receive-pack` does (see `git-receive-pack(1)`, "Quarantine environment").
The quarantine is a `quarantine-*` directory inside the copy's `objects` directory.
git writes the pack there using `GIT_OBJECT_DIRECTORY` and reads the copy's objects using `GIT_ALTERNATE_OBJECT_DIRECTORIES`.
`git index-pack --fix-thin --strict` processes the pack, refusing any object that `git fsck` refuses and any object that references an object neither the pack nor the copy contains.
The push to the remote reads from both the quarantine and the copy.
It runs `git push --no-follow-tags` to send only the refs named by the call, regardless of the copy's settings.
The service writes the rest of the body to a file in the quarantine before `git index-pack` reads it.
This is because, when reading from a regular file, `git index-pack` refuses bytes after the pack; when reading from a pipe, it does not look past the end of the pack.
The service deletes the quarantine when the call ends, whether or not any ref landed, and removes any leftover quarantine directories when it starts.
If removing a quarantine fails at the end of a call, the service writes a line to the record (see "The record"); if removing one fails at startup, the service stops.
Nothing from a push enters the copy; the next `Refs` call fetches what landed from the remote.

Concurrent calls keep the copy intact.
The service fetches into the copy under a single lock; each push writes its pack into its own quarantine and pushes to the remote by its URL, which does not write any ref in the copy.

### A ref that only goes forward

A ref that a pattern of `--forward-only` matches moves by a fast-forward alone: `OLD` and `NEW` are commits, and the history of `NEW` holds `OLD`.
So a tag object never moves, and neither does a tag of a tree or a blob.
With an `OLD` of 40 zeros, the push can make the ref, and moves no ref that exists.
The caller's force and lease change nothing in this.

The service checks `OLD` against `NEW`, and it reads no ref of the remote for the check.
The lease on `OLD` holds the check until the ref moves: git refuses the push when the remote no longer has `OLD`, and the remote replaces `OLD` by `NEW` in one step, which fails when the ref moved after git read it.

git takes a ref name that the remote lacks, such as `refs/heads/a`, for a ref whose name ends in it, such as `refs/tags/refs/heads/a`.
With `--forward-only`, the service gives git a lease of no value on each such name too, so a push moves no ref but those that it names.

The pattern matches the name that the push gives.
A symbolic ref at the remote is another name for its target: when one points to a forward-only ref and `--allow` matches it, name it with `--forward-only` too.

## The helper

git runs the program `git-remote-NAME` for a remote with the URL `NAME::REST`.
The `sealab` binary provides that program under the name `git-remote-sealab`, a link beside `sealab` in the base image and in images built on it.
For the URL `sealab::s/git`, the helper calls the path `/s/git` on the realm socket that the command line finds (see `docs/reference/command-line.md`, "What a command prints").
It handles `list` with `Refs`, `fetch` with `Fetch` and `git bundle unbundle /dev/stdin` (because git 2.39 does not read a bundle from `-`), and `push` with a bundle of what the remote lacks and `Push`.
The URL names the path: `sealab::git/NAME` calls `/git/NAME`; a leading `/`, as in `sealab::/git/NAME`, changes nothing.
The helper checks the entire `Refs` response before printing its first line to git: every ID must be a SHA-1 hash, every ref name must be a branch or tag that `git check-ref-format` accepts, no ref name may appear twice, and `HEAD` must name a branch in the list.
After a fetch, the helper runs `git rev-list --objects --stdin --not --all --quiet` to verify that the repository contains every object git requested and every object reachable from them, matching how git checks a fetch.
The old value of a ref is the lease that git provides (as jj provides with each push), or the value from the last `list` if git does not provide a lease.
Before calling the helper, git itself refuses a non-fast-forward push without `+` and refuses a lease that differs from the list.
The service's own lease stops a ref that moved at the remote since the list.
In this example, `/vol/src/sealab` is a directory in one of the task's writable volumes, and `dev/` is a ref prefix that the service allows (see "Setup"); the caller supplies its own values.
From a task running the work image in a realm that has `/s/git`:

```
git clone sealab::s/git /vol/src/sealab
cd /vol/src/sealab
git fetch origin
git push origin HEAD:refs/heads/dev/change
jj git fetch
jj git push --bookmark dev/change
```

jj runs git to fetch and push, so it reaches the remote through the helper, including from a workspace that `jj workspace add` created.
A task in a realm that does not have that path receives `this realm holds no name s/git, which the remote sealab::s/git calls`, and the line says what the maker binds.

## Setup

In these examples, `src@localhost:sealab.git` is a remote on the host itself, `sealab` is the name of the daemon and its realm, `src` is a volume that the host offers, `top` is a realm, and `dev/` is a ref prefix.
Replace each with your own values.
`bin/sealab` is the binary built in `docs/reference/install.md`, "Install".
This setup requires the image `localhost/sealab-svc-git:dev`, built in `docs/reference/install.md`, "The other services".

The daemon `sealab`, in the realm `svc/git/sealab`, serves the name `git`.
The root has that name at the path `/git/sealab`, and a realm receives it as `/s/git`, which the helper calls for `sealab::s/git`.
First, place the key and the remote's host key in `~/.config/sealab/secrets/git-sealab` (see "The key of SSH").
Then run these commands on the host:

```
mkdir -p -m 0700 ~/.local/state/sealab/git-sealab
bin/sealab realm bind --image git=localhost/sealab-svc-git:dev \
  --tether /net/git='out tcp to host:22'
bin/sealab realm new svc --image git --tether /net/git
bin/sealab realm new svc/git --image git --tether /net/git
bin/sealab volume new key --realm svc/git --dir ~/.config/sealab/secrets/git-sealab
bin/sealab volume new state --realm svc/git --dir ~/.local/state/sealab/git-sealab
bin/sealab realm new svc/git/sealab --image git --tether /net/git \
  --volume key:key:ro --volume state:state
bin/sealab daemon new sealab --realm svc/git/sealab --serve git git -- \
  --name git --key /vol/key/key --state /vol/state \
  --remote src@localhost:sealab.git --address host.sealab.internal --allow 'refs/heads/dev/*'
bin/sealab realm bind --bind /git/sealab=./svc/git/sealab/git
bin/sealab realm new top --bind /s/git=/git/sealab --volume src:src --workdir /vol/src \
  --image work
```

- If the realm `svc` or `svc/git` already exists, use `realm bind` instead of `realm new` to give it the word and the tether, such as `bin/sealab realm bind svc --image git --tether /net/git`.
- The realm `svc/git` owns the two volumes and lends them to `svc/git/sealab`, because tasks in a realm do not receive volumes that the realm owns.
- The realm `svc/git/sealab` has the key, so do not give it any other name or run any other task in it.
  `docs/reference/volumes.md`, "A secret for a daemon", gives the rules for such a realm.
- The tether reaches only port 22 on the host.
  The task finds the host at `host.sealab.internal`, so `--address` passes that name to SSH while the remote stays as written.
- For a remote on another host, point the tether at that host, such as `out tcp to example.org:22`, and omit `--address`.
- On a host that does not create tethers, give the realm a network instead of a tether (`docs/reference/realms.md`, "Networks of the host").
- A second remote has its own realm below `svc/git`, its own directories, and volumes with different names.
- A Nix installation configures the service with the `git` fragment (`docs/reference/install.md`, "A fragment"), which places the daemon in the realm `svc/git` and gives the root the paths `/svc/git` and `/git`.
  Do not use this setup alongside that fragment: the root cannot have both `/git` and `/git/sealab`, and a second remote is a second use of the fragment.

### The volumes and the flags

The program's flags follow `--` in `daemon new`.
The daemon's task serves the name given to `--serve`, and `--name` specifies the same name.
The program requires `--name`, `--state`, and `--remote`.

- `--state` specifies the service's directory (here, the volume `state`), which contains the copy `copy.git`.
  The copy is a cache: if the directory is empty, the service fetches the remote's history on the first `Refs` call.
  The service creates the copy as a SHA-1 repository only when `copy.git` is absent or empty, and records the remote in the copy's `sealab.remote` setting.
  At startup, the service refuses any other `copy.git`: a copy for another remote, a copy that does not name a remote, a repository that is not bare or uses another hash, or a directory that is not a repository.
  The error message names the directory; move or remove the directory, and the service creates a new copy the next time it starts.
  Two services do not share a state directory.
- `--remote URL` specifies the remote in the format git accepts, such as `src@localhost:sealab.git`.
- `--key` specifies the SSH key, stored here in the volume `key`, which also contains the remote's host key (see "The key of SSH").
  A remote that does not need a key does not need the `key` volume or `--key`.
  For a remote that is a bare repository at a host path, create a volume for that directory as well, lend it to the daemon's realm, and pass its path in the task (`/vol/NAME`) to `--remote`.
- `--address ADDRESS` specifies the DNS name or IP address that SSH connects to instead of the host in `--remote`, for a task that reaches that host under another name.
  SSH uses the remote's port, and `known_hosts` stores the host key under the remote's host.
  The service refuses this flag at startup if `--key` is not set, if the remote does not use SSH, or if either the address or the remote's host is neither a DNS name nor an IP address.
- `--allow PATTERN` can be repeated.
  A pattern is a full ref name, such as `refs/heads/main`, or a name with a single `*` that matches any sequence of characters (including `/`), as in a git refspec pattern.
  Each pattern starts with `refs/`.
  Without any pattern, the service does not push any refs.
  To let the service update `main` in a repository, pass `--allow refs/heads/main`, and keep `main` from a rewind with `--forward-only refs/heads/main`.
- `--forward-only PATTERN` can be repeated, and takes the patterns that `--allow` takes.
  A ref that such a pattern matches moves by a fast-forward alone (see "A ref that only goes forward").
  The flag lets no caller push a ref: `--allow` does that.
- `--max-push BYTES` sets the maximum number of bytes the service reads for a push, with a default of 67108864 (64 MiB).
  The service refuses any larger push, and the error message names the limit.
- `--timeout DURATION` ends a call after the given duration, even while its body is still transferring, with a default of 10m.
  A push that ends this way may have landed, and the next `Refs` call shows whether it did.
- `--max-calls N` sets the maximum number of concurrent calls, with a default of 8.
  Any additional call returns `unavailable` before the service reads its body.
- The daemon stores the configuration.
  No call or task in a realm using the service can change it, and every realm that has the service can push the same refs.
  To change a flag, remove the daemon with `bin/sealab daemon remove --realm svc/git/sealab sealab` and create it again.

## The key of SSH

The key is an SSH private key that the remote accepts, stored in the `key` file of the secret directory with mode 0600 or 0400.
The remote's host key goes in the `known_hosts` file in the same directory, in SSH's `known_hosts` format.
The service refuses to start if either file is missing or if the key has any other mode.
An SSH private key has multiple lines, whereas the command that stores a model key reads only one line, so place both files by copying them:

```
install -d -m 0700 ~/.config/sealab/secrets/git-sealab
install -m 0600 DEPLOY_KEY ~/.config/sealab/secrets/git-sealab/key
ssh-keygen -F localhost > ~/.config/sealab/secrets/git-sealab/known_hosts
```

`ssh-keygen -F localhost` copies the lines for `localhost` (or `ssh-keygen -F '[localhost]:PORT'` for a remote with a port) from your `~/.ssh/known_hosts`, so the host key is one you have already checked.
git runs SSH using only that key and that file: `ssh -F /dev/null -i KEY -o IdentitiesOnly=yes -o UserKnownHostsFile=FILE -o GlobalKnownHostsFile=/dev/null -o StrictHostKeyChecking=yes -o BatchMode=yes -o ConnectTimeout=30`.
With `--address`, the command also includes `-o HostName=ADDRESS -o HostKeyAlias=NAME`, where `NAME` is the remote's host, or `[HOST]:PORT` for a port other than 22 (see `ssh_config(5)`).
SSH does not read any configuration file, never prompts, gives up on a connection after 30 seconds, and refuses any host whose key is not in the file.
The key never appears in the environment, the argument list, or a unit file, and the service never reads it; SSH does.

## The record

The service writes one line to its task's standard error when each call ends.
`bin/sealab task list --realm svc/git/sealab` shows the daemon's task, and `bin/sealab task output --realm svc/git/sealab TASK` prints the last lines.
The `call` line includes the endpoint, the caller's realm path, the result, and the duration.
The result is `ok`, `failed`, or `refused`.
For `Push`, `ok` means the service attempted the push to the remote, even when no ref landed.
The `Refs` line includes the remote's ref count, and the `Fetch` line includes the want count, the have count, and the bundle size in bytes.
The `Push` line includes each ref with `landed` or the reason it did not land.
When `--max-calls` refuses a call, the line includes `result=refused` and omits the duration.
A push that exceeds `--max-push` or `--timeout` before pushing to the remote records the limit in `error`.
When `--timeout` ends the push to the remote, the reason for each ref that git did not report includes the limit.
A failed call includes `error`, containing the end of what git wrote.
When git refuses a push's pack, the caller also sees git's output, and the reason for a ref that did not land is git's own summary.
The service's startup line, `the git service serves`, names the remote, the address when one is set, the patterns, and the three limits.
The service uses the caller's scope only for the record.

## When the remote is down

`Refs` returns `unavailable`, so cloning, fetching, and pushing in a task fail at their first step, and git prints the message.
`Push` returns the reason `the remote cannot be reached, or refused the push; the service's record says why` for each ref, and the record logs what git wrote.
`Fetch` reads only the copy and continues serving while the remote is down.
Because a git client calls `Refs` first, `git fetch` still fails.
The service itself keeps serving, and its next call reaches the remote again.

## What the service does not do

- It does not delete refs.
- It does not keep anything for a realm: no directory, no clone, no ref, and no list of realms.
  A volume gives a realm its directory (see `docs/reference/volumes.md`, "Volumes").
- It does not limit any realm: every realm that has the service can push the same refs and fetch any object in the copy by its ID.
- It does not limit the size of the copy over time: it never runs garbage collection (gc) in the copy, so the copy grows with each fetch from the remote.
  At most `--max-calls` quarantines exist at once, each using about `--max-push` bytes; `--fix-thin` can add the bases of a pack's deltas to the pack.
- It does not limit child processes of git that outlive a call.
  When a call ends before its git process finishes, the service sends git `SIGTERM` and, 10 seconds later, `SIGKILL`, after which it stops waiting on pipes kept open by git's child processes, such as `ssh`.
  The service does not signal git's child processes.
- It does not limit the size of a `Fetch` response; only `--timeout` ends it.
- It creates the copy using SHA-1, so a SHA-256 remote fails.
- When configured with a network instead of a tether, the service can reach every host that the network reaches.
  In that case, connecting only to its remote is a rule in its code rather than a boundary, as with the inference service (see `docs/reference/inference.md`, "The network").
