# The git service

The git service is bound to one remote, such as the remote of sealab's own repository.
It runs as a daemon in a realm of its own below `svc` (see "Setup").
A task has no key, and no network by default, so a realm reaches the remote through the service, under the name `git`.
The program is `sealab-svc-git`, the entry point of the image `localhost/sealab-svc-git:dev`.
It keeps a bare copy of the remote in its directory on the disk, and runs real git for each call.
Its description states the protocol `sealab.olix0r.net/git/v1`, the constant `gitservice.Protocol` in `internal/gitservice`, and it has three endpoints:

- `Refs` fetches from the remote into the copy, and answers the remote's branches, its tags and the branch of its `HEAD`.
  It lists the remote with `git ls-remote --symref`, and fetches only when the copy lacks an id of the list.
  A remote whose ids are not of SHA-1 is an error of `Refs` that says so.
- `Fetch` answers a git bundle of the objects that the caller asks for, less what the commits that the caller holds reach, as a stream of any length.
  The body is text: a line `want ID REF` for each object, where `REF` is the name of a branch or a tag, and a line `have ID` for each commit that the caller holds.
- `Push` takes a line `OLD NEW REF` for each ref, a blank line, and a git bundle of what the remote lacks.
  `OLD` is the id that the caller expects at the remote, and 40 zeros for a ref that must not exist.
  The service refuses the whole push when one ref is outside its configuration, and the message names the ref and the patterns.
  It refuses it too when the body passes its bound, when a `NEW` is no head of the bundle, when the copy lacks a prerequisite of the bundle, when `git index-pack --strict` refuses the bundle's pack, and when bytes follow the pack.
  Else it pushes each ref to the remote with a lease on `OLD`: a ref lands only when the remote holds `OLD`, and then it may move in any way.
  The answer says for each ref that it landed, or why it did not.

A bundle is git's bundle of version 2, as `gitformat-bundle(5)` defines it.
The service and the helper write each bundle themselves: their own code writes the header, and `git pack-objects` the pack, because `git bundle create` refuses a head that is an id and not a ref, and refuses a bundle that holds no object.
A push that moves a ref back to a commit that the remote holds sends such a bundle.
Each `have` that is a commit of the sender is a prerequisite of the bundle, and `git bundle unbundle` refuses a bundle whose prerequisites the receiver lacks, and a bundle that is cut short.
An object id is of SHA-1, 40 hexadecimal digits in lower case: the hash of the copy and of a bundle of version 2.
The service and the helper refuse a longer id.

The service takes the pack of a push into a quarantine, as `git receive-pack` takes a push (see `git-receive-pack(1)`, "Quarantine environment").
The quarantine is a directory `quarantine-*` in the copy's `objects`.
git writes the pack there by `GIT_OBJECT_DIRECTORY`, and reads the copy's objects by `GIT_ALTERNATE_OBJECT_DIRECTORIES`.
`git index-pack --fix-thin --strict` takes the pack, and refuses an object that `git fsck` refuses and an object that names one that neither the pack nor the copy holds.
The push to the remote reads the quarantine and the copy.
It sends the refs that the call names and nothing else: `git push --no-follow-tags`, whatever the copy's settings say.
The rest of the body goes to a file in the quarantine before `git index-pack` reads it, because from a regular file `git index-pack` refuses bytes after the pack, and from a pipe it does not look past the pack's end.
The quarantine goes when the call ends, whether a ref landed or not, and the service removes any that is left at its start.
A removal that fails at the end of a call is a line of the record (see "The record"), and one that fails at the start stops the service.
Nothing of a push enters the copy: the next `Refs` fetches from the remote what landed.

Two calls at once keep the copy whole.
The service fetches into the copy under one lock; a push writes its pack in its own quarantine; and it pushes to the remote by its URL, which writes no ref of the copy.

## The helper

git runs the program `git-remote-NAME` for a remote whose URL is `NAME::REST`.
The binary `sealab` is that program under the name `git-remote-sealab`, a link beside `sealab` in the base image and in the images built on it.
For the URL `sealab::git`, it calls the realm's name `git` on the realm socket that the command line finds (see `docs/reference/command-line.md`, "What a command prints"): `list` by `Refs`, `fetch` by `Fetch` and `git bundle unbundle /dev/stdin`, because git 2.39 reads no bundle from `-`, and `push` by a bundle of what the remote lacks and `Push`.
For the URL `sealab::git/NAME`, it calls the path `/git/NAME` of the realm, and a `/` first, as in `sealab::/git/NAME`, changes nothing.
It checks the whole answer of `Refs` before it prints its first line to git: each id is one of SHA-1, each name is of a branch or a tag that `git check-ref-format` takes, no name comes twice, and `HEAD` names a branch of the list.
After a fetch, it checks that the repository holds each object that git asked for and all that the object reaches, as git checks a fetch: `git rev-list --objects --stdin --not --all --quiet`.
The old value of a ref is the lease that git gives, as jj gives with each push, or else the value of the last `list`.
git itself refuses a push that is no fast forward without `+`, and a lease that differs from the list, before it calls the helper; the service's own lease stops a ref that moved at the remote since the list.
In this example, `/vol/src/sealab` is a directory in a writable volume of the task, and `dev/` is a prefix of refs that the service allows (see "Setup"): the caller puts in its own.
A task of the image for the work, in a realm that holds `git`:

```
git clone sealab::git /vol/src/sealab
cd /vol/src/sealab
git fetch origin
git push origin HEAD:refs/heads/dev/change
jj git fetch
jj git push --bookmark dev/change
```

jj runs git for a fetch and a push, and so reaches the remote through the helper, also from a workspace that `jj workspace add` made.
A task of a realm that holds no name `git` gets `this realm holds no name git, which the remote sealab::git calls`, and the line says what the maker binds.

## Setup

In the examples, `src@localhost:sealab.git` is a remote on the host itself, `sealab` the name of its daemon and of the daemon's realm, `src` a volume that the host offers, `top` a realm, and `dev/` a prefix of refs: the operator replaces each by its own.
`bin/sealab` is the binary that `docs/reference/install.md`, "Install", builds.
The setup needs the image `localhost/sealab-svc-git:dev`, which `docs/reference/install.md`, "The other services", builds.

The daemon `sealab`, in the realm `svc/git/sealab`, serves the name `git`.
The root has that name at the path `/git/sealab`, and a realm takes it as `/git`, which the helper calls for `sealab::git`.
First place the key and the remote's host key in `~/.config/sealab/secrets/git-sealab` (see "The key of SSH").
Then, on the host:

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
bin/sealab realm new top --bind /git=/git/sealab --volume src:src --workdir /vol/src \
  --image work
```

- When the realm `svc` or `svc/git` is there, give it the word and the tether with `realm bind` in place of `realm new`, such as `bin/sealab realm bind svc --image git --tether /net/git`.
- The realm `svc/git` owns the two volumes and lends them to `svc/git/sealab`, because no task of a realm has a volume that the realm owns.
- The realm `svc/git/sealab` holds the key, so give it no other name and no other task.
- The tether reaches port 22 of the host and nothing else.
  The task finds the host under `host.sealab.internal`, so `--address` gives SSH that name, and the remote stays as it is written.
- For a remote on another host, give the tether that host, as `out tcp to example.org:22`, and give no `--address`.
- A host that makes no tether gives the realm a network in place of the tether (`docs/reference/realms.md`, "Networks of the host").
- A second remote has its own realm below `svc/git`, its own directories, and volumes of other names.
- An install with Nix states the service with the fragment `git` (`docs/reference/install.md`, "A fragment"), which puts the daemon in the realm `svc/git` and gives the root the path `/git`.
  Do not add this setup beside that fragment: the root cannot hold both `/git` and `/git/sealab`, and a second remote is a second use of the fragment.

### The volumes and the flags

The program's flags follow `--` of `daemon new`.
The daemon's task serves the name of `--serve`, and `--name` states the same name.
The program needs `--name`, `--state` and `--remote`.

- `--state` gives the service its directory, here the volume `state`, which holds the copy, `copy.git`.
  The copy is a cache: a service whose directory is empty fetches the remote's history at the first `Refs`.
  The service makes the copy only where `copy.git` is absent or empty, of SHA-1, and records the remote in the copy's setting `sealab.remote`.
  At its start it refuses any other `copy.git`: a copy of another remote, one that names no remote, a repository that is not bare or is of another hash, and a directory that is no repository.
  The message names the directory; the operator moves it away or removes it, and the service makes a new copy at its next start.
  Two services do not share a state.
- `--remote URL` names the remote, as git takes it, such as `src@localhost:sealab.git`.
- `--key` names the key of SSH, here in the volume `key`, which also holds the remote's host key (see "The key of SSH").
  A remote that needs no key needs no volume `key` and no `--key`.
  For a remote that is a bare repository at a path of the host, make a volume of that directory too, lend it to the daemon's realm, and give its path in the task, `/vol/NAME`, as `--remote`.
- `--address ADDRESS` is the DNS name or the IP address that SSH dials in the place of the host of `--remote`, for a task that reaches that host under another name.
  The port is that of the remote, and `known_hosts` holds the host key under the host of the remote.
  The service refuses it at its start without `--key`, with a remote that is not over SSH, and when the address or the remote's host is no DNS name and no IP address.
- `--allow PATTERN` may repeat.
  A pattern is a ref's full name, such as `refs/heads/main`, or a name with one `*`, which matches any run of characters, `/` among them, as in the pattern of a refspec of git.
  Each pattern starts with `refs/`.
  Without a pattern, the service pushes no ref.
  To let it drive `main` of a repository, give `--allow refs/heads/main`.
- `--max-push BYTES` is the most bytes of a push that the service reads, 67108864 (64 MiB) by default.
  A push of more is refused, and the message names the bound.
- `--timeout DURATION` ends a call, also one whose body still moves, 10m by default.
  A push that ended so may have landed, and the next `Refs` says whether it did.
- `--max-calls N` is the most calls that run at once, 8 by default.
  One more answers `unavailable`, before the service reads its body.
- The daemon holds the configuration.
  No call and no task of a realm that takes the service changes it, and every realm that holds the service may push the same refs.
  To change a flag, remove the daemon with `bin/sealab daemon remove --realm svc/git/sealab sealab`, and make it again.

## The key of SSH

The key is a private key of SSH that the remote accepts, in the file `key` of the secret's directory, of mode 0600 or 0400.
The remote's host key is in the file `known_hosts` of the same directory, in the form of SSH's own `known_hosts`.
The service refuses to start without both, and with a key of another mode.
A private key of SSH has several lines, and the command that places the key of a model reads one, so the operator places both files with a copy:

```
install -d -m 0700 ~/.config/sealab/secrets/git-sealab
install -m 0600 DEPLOY_KEY ~/.config/sealab/secrets/git-sealab/key
ssh-keygen -F localhost > ~/.config/sealab/secrets/git-sealab/known_hosts
```

`ssh-keygen -F localhost` copies the lines of `localhost` (for a remote with a port, `ssh-keygen -F '[localhost]:PORT'`) from the operator's own `~/.ssh/known_hosts`, so the host key is one that the operator has already checked.
git runs SSH with that key and that file alone: `ssh -F /dev/null -i KEY -o IdentitiesOnly=yes -o UserKnownHostsFile=FILE -o GlobalKnownHostsFile=/dev/null -o StrictHostKeyChecking=yes -o BatchMode=yes -o ConnectTimeout=30`.
With `--address`, the command also has `-o HostName=ADDRESS -o HostKeyAlias=NAME`, where `NAME` is the host of the remote, or `[HOST]:PORT` for a port other than 22 (see `ssh_config(5)`).
SSH reads no config, asks nothing, gives up a connection after 30 seconds, and refuses a host whose key is not in the file.
The key is never in the environment, the argument list or a unit file, and the service never reads it: SSH does.

## The record

The service writes one line for each call, at its end, to the standard error of its task.
`bin/sealab task list --realm svc/git/sealab` names the daemon's task, and `bin/sealab task output --realm svc/git/sealab TASK` prints the last lines.
The line `call` holds the endpoint, the realm path of the caller, the result and the time it took.
The result is `ok`, `failed` or `refused`.
For `Push`, `ok` says that the service tried the push to the remote, also when no ref landed.
The line of `Refs` holds the count of the remote's refs; the line of `Fetch` the counts of wants and haves and the bytes of the bundle; and the line of `Push` each ref, with `landed` or the reason that it did not land.
A call that `--max-calls` refuses holds `result=refused`, and does not hold the time that it took.
A push that passes `--max-push` or `--timeout` before the push to the remote holds the bound in `error`.
When `--timeout` ends the push to the remote, the reason of each ref that git did not report holds the bound.
A call that failed holds `error`, the end of what git wrote.
When git refuses the pack of a push, the caller sees git's text too, and the reason of a ref that did not land is git's own summary.
The service's line at its start, `the git service serves`, names the remote, the address when there is one, the patterns and the three bounds.
The service uses the caller's scope for the record, and for nothing else.

## When the remote is down

`Refs` answers `unavailable`, so a clone, a fetch and a push in a task fail at their first step, and git prints the message.
`Push` answers each ref with the reason `the remote cannot be reached, or refused the push; the service's record says why`, and the record says what git wrote.
`Fetch` reads the copy alone, and serves while the remote is down.
A git client calls `Refs` first, so `git fetch` fails all the same.
The service itself keeps serving, and its next call reaches the remote again.

## What the service does not do

- It deletes no ref.
- It keeps nothing for a realm: no directory, no clone, no ref and no list of realms.
  A volume gives a realm its directory (see `docs/reference/volumes.md`, "Volumes").
- It limits no realm: every realm that holds the service may push the same refs, and may fetch any object of the copy by its id.
- It does not bound the size of the copy over time: it runs no gc in the copy, so the copy grows with each fetch from the remote.
  At most `--max-calls` quarantines exist at once, each of about `--max-push` bytes; `--fix-thin` can add to a pack the bases of its deltas.
- It does not bound a child of git that outlives a call.
  When a call ends before its git, the service sends git `SIGTERM`, and 10 seconds later `SIGKILL`; then it stops its wait for the pipes that a child of git, such as `ssh`, holds.
  It signals no child of git.
- It does not bound the size of an answer of `Fetch`, which `--timeout` alone ends.
- It makes the copy of SHA-1, so a remote of SHA-256 fails.
- With a network in place of a tether, it can reach every host that the network reaches.
  That it connects to its remote alone is then a rule of its code and not a wall, as for the inference service (see `docs/reference/inference.md`, "The network").
