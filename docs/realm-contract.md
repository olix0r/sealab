# The realm contract

**Status:** this contract holds for the code on `main`, and an epoch that changes the one changes the other. Each document of `docs/epochs` holds the decisions of its epoch, in "Decisions".

A realm is a closed set of resources for work.
It combines seven things:

| A realm has | A task gets | A realm below gets |
|---|---|---|
| **Services** | each one, by its path, through the task's socket | those that its maker lends |
| **Images** | the one that its start chooses | those that its maker lends |
| **Networks** | none, or the one that its start names | those that its maker lends |
| **Devices** | none, or those that its start names | those that its maker lends |
| **Tethers** | all that they lead to, when its start names no network | those that its maker lends |
| **Volumes** | each one, at `/vol/NAME` | those that its maker lends, whole or one directory, read-write or read-only |
| **Limits** on memory, processes and CPU | a share, with everything else in the realm | a share, and a lower limit if its maker sets one |

Services, images, networks, devices and volumes are *lent by name*.
A tether is lent by its path, or by a prefix of it ("A realm's tethers").
A maker lends only what the realm above has, and chooses the name that the new realm uses.
At the top, the host lends: its services, its volumes, the words of images, networks and devices that it gave the root, and the tethers of the root.

Limits are *shared*.
A realm's limit binds all its tasks and all the realms below it together.

Through the Linker, a realm reaches exactly the services that it holds, and nothing else ("A realm's services").
The traffic of a network does not pass through the Linker ("A realm's networks").

- A task takes no subset: it gets every service and every volume of its realm ("A task").
  Work that must hold less runs in a realm that holds less.
- A limit divides nothing: two realms of 4 GiB below a realm of 4 GiB share the same 4 GiB ("A realm's limits").
- A realm can also own a volume, which a task of it makes with `/sys/volume`, or its maker makes for it.
  It lends that volume to a realm below, and its own tasks do not get it ("A realm's volumes").
- The environment and the working directory are settings for the tasks of the realm.
  They are not lent: a realm below starts with none ("A realm's environment", "A realm's working directory").
- A realm has no process of its own.
  A task is a program that runs in a realm, in a container.
  It holds the realm's services under the same paths, and has the network that its start names, or else the realm's tethers ("A task").
- The root realm, the host's own socket, is the one exception: no maker lends to it.
  It holds what its own binds lead to, down to the realms directly below it, and the names of the system by its binds to the realm `sys` ("The realm `sys`").
- Four units of the system run outside the realms: the Linker, the Runner, telemetry, and the service of `podman` that the Runner starts.
  Each other server is a daemon or a task in a realm.
- The Linker serves each task that runs on a socket of its own.

A realm and a daemon survive a reboot of the host, and a task does not: see "A reboot".

A client asks the Linker for a path, and the Linker hands the connection to the server of that path.
The calls of the client then pass no Linker.
This is the protocol `sealab.olix0r.net/connect/v1`: `docs/reference/connect.md` states its bytes, and this contract states what it means.

The contract binds what the Linker needs to connect a client to a server and to record it, and what keeps one service from another.
The format of a body, the format of an answer and a service's errors are that service's own matter.
"The convention of sealab's own services" gives the format that sealab's own services share.

## The socket

- Each task that runs has one unix socket, and no other task can see it. A realm has no socket, because no process is in it; a task that ended has none either.
- Each realm and each task has its own directory on the host. A task's directory holds its socket, the directory `serve` when the task serves a name, the directory `secrets` when its start gave a secret ("A secret on a task"), and the socket `task.sock`, with mode 0600, when an ask of `/sys/task/Run` started the task, and nothing else. A realm's directory and a daemon's hold nothing, and each reserves its id.
- A task's container mounts its directory, read-only, at `/run/sealab`. The socket is then at `/run/sealab/sealab.sock`.
  A task that its caller starts with `serve` also has the directory `serve` of its own directory, read-write, at `/run/sealab/serve`, and no other task has it.
  The directory `serve` must be a directory, and no link, in the task's own directory; the Runner refuses a start otherwise.
- On a host whose Runner has the flag `--sealab-image`, a task also has the image `sealab` at `/run/sealab-bin`, read-only, with its programs on the `PATH` (`docs/reference/images.md`).
  There, a `Run` or a `Spawn` with no `args` of an image that names no command, and one of an image that runs as root with a malformed label `devcontainer.metadata`, get `invalid_argument`.
- A task with a network or with tethers also has the host's bundle of certificate authorities, one file, read-only, at `/run/sealab-certs/ca-certificates.crt`, unless the Runner turns this off or the host has no such file at the start.
  A task with neither has nothing there (`docs/reference/images.md`, "The certificates of the host").
- The Linker makes `serve`, with mode 0777, so that a task of any user binds there, in the directory of each task that serves names, its own or those of its daemon, before it asks the Runner for the task, and it asks with `serve`.
  The task binds `/run/sealab/serve/NAME.sock`, with mode 0666, for each name that it serves.
  A task that serves no name starts with no `serve`.
- The socket of a served name, and `task.sock`, are of the type `SOCK_SEQPACKET`: each takes deliveries, not HTTP requests (`docs/reference/connect.md`, "The server's side").
- The host's own socket is `$XDG_RUNTIME_DIR/sealab/linker/linker.sock` (`docs/reference/command-line.md`).
- The directory of a task goes when the task ends, when a stop of it is accepted, or when it is removed, with everything that the task left in `serve`, so that nothing stays from one run of a daemon to the next.
  A task that outlives a restart of the Linker keeps its directory and its socket.
- A daemon's own directory holds a directory `serve` when a Linker mounted that one directory in each task of the daemon.
  At a restore, the Linker stops each task of such a daemon, and then removes the directory.
  No task of the daemon starts until the stop has landed, and the next one has a directory of its own.
- A task's container mounts no directory of the Linker's sockets or of a service's sockets, other than its own directory and, with `serve`, the directory `serve` in it: not the parent of the directories, not another directory of a realm or a task, and not a service's socket directory.
  A read-only mount does not stop a connection, so every socket that a task can see is authority that it holds.
- A task's container has a read-only root file system, unless the task has a device other than `/dev/kvm` ("A realm's devices"). The task can write below `/tmp`, `/var/tmp` and `/dev/shm`, each a tmpfs, in each volume of its realm that is not read-only ("A realm's volumes"), and, when it started with `serve`, in `/run/sealab/serve`.
  `/run` and `/dev` are tmpfs that belong to the container's root: a task that runs as root writes there too.
  A task of another user writes in neither, but it can write in a directory below them that its mode opens, such as `/run/lock` and `/dev/mqueue`.
  `/run/sealab` is read-only for both, but for `/run/sealab/serve` of a task that started with `serve`.
  A path that the task's image declares a volume of is the image's directory there, as the rest of the root is: the image gives a task no volume.
  A start makes nothing in `/run/sealab` or in a read-only volume for what the image holds: a `Run` or a `Spawn` of an image with a link on the path of a mount of the task, such as `/tmp` or `/etc/hosts`, gets `invalid_argument` and starts no task (`docs/reference/volumes.md`, "An image makes nothing on the host").
  The start does not check a `WORKDIR` of the image that passes a link in a volume that the task writes.
  No health check of the image runs.
  A task whose program is an init, such as `/sbin/init`, gets no mounts for that name.
  A task whose user the `/etc/passwd` of its image does not hold has no entry there, and none in `/etc/group`: its `HOME` is empty when the image's `ENV` sets none, `whoami` finds no name, and `os.userInfo()` of node throws.
  A program that needs a home or a name gets `--env HOME=DIR`, or an image that holds the user in its `/etc/passwd`.
  Every byte in a tmpfs counts against a memory limit, and every task has one above it: the limit of each realm above it ("A realm's limits").
- A volume can hold a socket that a task put there. Every realm that has the volume reaches that socket, so two realms that share a volume can pass each other what they hold.
- A task's container holds no capability and gains none, also through a setuid file. A task whose user is root keeps only what the owner of a file may do, but for the groups that a task with `/dev/kvm` has ("A realm's devices").
- A task's container opens a socket of the families `AF_UNIX`, `AF_INET`, `AF_INET6` and `AF_NETLINK`, and of no other, so that no task reaches past its network through a family that no network namespace binds, such as `AF_VSOCK`.
  A socket or a socket pair of another family gets `EAFNOSUPPORT`, and a `NETLINK_AUDIT` socket gets `EINVAL`.
  For `AF_INET` and `AF_INET6`, a socket has the protocol 0, 1 (ICMP), 6 (TCP), 17 (UDP) or 58 (ICMPv6), and each other protocol, such as MPTCP or SCTP, gets `EPROTONOSUPPORT`.
  The protocol 0 is TCP for a stream socket and UDP for a datagram socket, and each other type gets `EPROTONOSUPPORT` with it.
  A task has no `io_uring`, which makes a socket past these rules.
- A task has no keyring of the kernel: `keyctl`, `add_key` and `request_key` get `EPERM`, because tasks of one user share the user keyring, and the name of a key in it carries bytes from one realm to another.
- Two tasks that work together can still signal through the kernel that they share, also with no service, network or volume in common.
  Record locks on a device node such as `/dev/null` carry bytes, because each container has the host's node.
  The walls hold what a task reaches, and not what two tasks that agree on it tell each other.
- A task makes no user namespace, in which a process would hold each capability: `unshare -U` gets `EPERM`.
  A sandbox that needs one does not start in a task.
- A task runs 64-bit programs of the host's architecture alone: the kernel ends a 32-bit program at its first system call.
  Each task has these walls, also one with a device, and whatever podman's own default on the host is.
- The Linker listens before the task starts.
- The socket takes one request on each connection: an ask of `sealab-connect/1`, in HTTP/1.1 without TLS.
  An ask names a path, and the connection then carries the calls of the service at that path ("Requests").
- No request carries a credential. Holding the socket is the identity of the task.
- Every process that can reach the socket holds the task. The directory has mode 0711 and the socket has mode 0666, so that a process that is not root in its container can connect.
  A user boundary inside a task's container therefore does not protect the socket: a process of any user in the container holds the whole task.
  A task that must give a tool less runs the tool in a realm that holds less.
- The directory that holds all of these directories has mode 0700. It alone keeps another user of the host from a task, because the modes of a task's directory stop nobody.
- The Linker bounds the number of open connections to one socket. A connection above the bound gets `unavailable` and is closed. It may wait for its answer while other refusals are in progress. The bound is 256 by default, and `sealab linker --max-connections` sets another; it is the same for every socket, and one socket's connections do not count against another's.
  A connection that the Linker handed to a server leaves this count, and a connection to a name that the Linker serves itself stays in it until it ends.
- The Linker bounds the open requests of one socket, on all its connections together, to 256: the asks with no answer yet, and the open calls of names that the Linker serves itself. A request above the bound gets `unavailable`.
  One HTTP/2 connection to a name that the Linker serves itself carries at most 100 calls at once.
  A request that waits for its turn under the bound on the rate of requests ("The caps") is an open request.

## Names

- A service name is one or more parts joined by dots, for example `main.anthropic`.
- An endpoint name is one part, for example `List`.
- A label is a lower-case letter, then lower-case letters, digits or `-`, with a letter or a digit last, of at most 63 bytes, for example `apple-press`.
  A task's label has another form ("A task's label").
- A served name is the name that a daemon or a task serves ("A daemon", "A task that serves").
  It is a label.
  The earlier form of a served name, a service name, is still read.
  The member `serve` of `NewDaemon`, `Run` and `Spawn` takes that form too, at most 84 bytes.
  A path writes a label as it writes any other part, such as `/apple-press`.
- A part of a service name matches `[A-Za-z][A-Za-z0-9_]*`. The letters are ASCII.
- A path is one or more parts, each after a `/`, such as `/s/messages`.
  A part of a path is an ASCII letter, then ASCII letters, digits, `.`, `_` or `-`.
  A dot in a part has no meaning.
  Each side of a bind has at most 32 parts, and `/` alone is no path.
- The path of an ask can go on below the name of a server, and the path of a call can go on below its endpoint.
  A part there is any part that is not empty, is not `.` or `..`, and has no `/`, no space and no control character.
  So it may start with a digit, such as a number or the id of a commit.
  The Linker hands the server the parts of an ask below its name, and changes no byte of them.
- An ask whose path has a `%` or a query gets `invalid_argument`.
  An id with other characters, such as a `/` or a space, goes in the query or in the body of a call.
- A local path starts with `./`, such as `./svc/bsky`: it leads down from a realm by the names of realms directly below, to a name that a daemon or a task serves, or to a realm, which is a set.
  It reads no bind of a realm ("A realm's services").
- A realm holds each service at a path.
  A daemon or a task serves a served name.
  In its own realm, the path of that one part, `/NAME`, leads to it, unless the name is served with `local`.
- Names and paths are compared byte for byte. `List` and `list` are two names.
- An id is 1 to 32 characters of `[a-z0-9]`. The Linker makes one for each realm and each task, and it is unique on the host. An id is no credential: to know an id gives no access.
- A realm path names a realm, a daemon or a task by the ids from the root down to it: `/` is the root realm, and `/k3v9x2ma/p07dq4ze` is a task in the realm `k3v9x2ma`.
  The path of a task that a daemon started has the daemon's id before the task's: `/k3v9x2ma/q4m8d2xk/w2c9s7ne`. A path has one spelling, with no escape and no empty element.

### A realm's name

- A realm has a name, which its maker gives at `/sys/realm/New` and which is required.
  A segment of a realm name is a lower-case letter, then lower-case letters, digits or `-`, at most 63 bytes.
- A realm name is unique among the realms directly below one realm, or directly below the root.
  A realm below another realm is named by a path of segments, from the caller's own realm down: `daftpunk/helper` for the host, and `helper` for a task in `daftpunk` (see "A realm's maker").
- The realm name is free again from the moment that a removal of its realm begins.
- A realm name is never the id of its parent realm, of a realm below its parent, or of a task in such a lower realm.
  `New` refuses such a realm name with `invalid_argument`.
  The check skips tasks in the parent realm because checking their ids would let a task learn whether a task beside it has a given id.
- `New` refuses a realm name that another realm directly below the same realm has with `already_exists`, a realm name of the wrong form with `invalid_argument`, and a realm name `PARENT/NAME` whose `PARENT` names no realm that the caller made with `not_found`.

### A task's label

- A task may have a label, which its maker gives at `/sys/task/Spawn`. It has the form of a segment of a realm's name.
- A label is unique among the tasks directly below one parent, ended ones included: the realm for a task run with a realm named, and the calling task for a task run with no realm named.
  It is free again when its task is removed.
- A task with no label has only its id.
- A label is never the id of its parent, the realm or the task that the new task is directly below, or of a realm or a task below that parent.
  `Spawn` refuses such a label with `invalid_argument`.
  `Spawn` refuses a label that is taken with `already_exists`, and a label of the wrong form with `invalid_argument`.
- A new id is never a realm's name or a task's label: the Linker draws again an id that is one.

### A daemon's name

- A daemon has a name, which its maker gives at `/sys/task/NewDaemon`. It has the form of one segment of a realm's name.
- A daemon's name is unique among the daemons of one realm.
  It does not clash with the label of a task, or with the name of a realm.
  It is free again from the moment that a removal of its daemon begins.
- A daemon's name is never the id of its realm, or of a realm, a daemon or a task below it.
  `NewDaemon` refuses such a name with `invalid_argument`.
  The check skips tasks in the realm, for the reason that a realm's name skips them.
- `NewDaemon` refuses a name that is taken with `already_exists`, and a name of the wrong form with `invalid_argument`.
- The member `daemon` takes a daemon's name or its id, and the member `realm` names the realm that the daemon is in.
  A realm is always named.

### Which call takes which

- The member `realm` takes a realm's name or its id. No name of a realm that the caller made is the id of another realm that the caller made, so the two never name two realms, and an id names one realm.
  Only a realm that the caller made, as "A realm's maker" gives it, is found, by either; every other realm answers `not_found`, the same answer as for a realm that does not exist.
- A `realm` that is neither a realm name nor an id of the right form, such as `"realm":"Foo"`, gets `invalid_argument`.
  A `task` of any form that names no task in the scope gets `not_found`.
- The member `task` takes a task's id or its label.
  With the member `realm`, a label names a task that was run with that realm named.
  Without it, a label names a task that the caller ran with no realm named.
  A label is read before an id, and an id names one task on the whole host.
  With an id and a realm, the task must have been run with that realm named, or a daemon of that realm must have started it.
  With a realm, the name or the id of a daemon of that realm is no task: `Show`, `Wait` and `Output` answer `not_found`, and the message says that it is a daemon and names its last task when it has one.
- A realm name or a task label decides nothing about authority: it is looked up among what the caller may name, and the id that it finds is acted on as the id would be.

## Lending by name

A realm holds services, images, networks, devices, volumes and tethers.
A maker lends them by a call of `/sys/realm/New` or `/sys/realm/Bind`, which binds them in the members `bind`, `images`, `networks`, `devices`, `tethers` and `volumes`.

- The source of a realm is the realm that it is directly below: the host for a realm that the host makes, the realm that the caller is in for a realm that a task makes, and the realm `PARENT` for a realm `PARENT/NAME`.
- A maker lends only what its source holds, or, for a volume, owns.
  What the source lacks gets `not_found`.
- The root holds words of images, networks and devices as any realm does, and a realm directly below it takes them.
  The host gives the root each word with a source of the host, by a `Bind` with no `realm` ("The words of the root").
- The root holds tethers too, each path with its text, and each realm takes a path of its source ("A realm's tethers").
- A `Bind` adds what it names, and binds what the realm holds under that name already to the new source.
  A bind that the realm made for itself is the exception: a maker does not replace a served name, and replaces an inward bind only by another one, with `exact` ("A change of a realm").
  Without `exact`, it takes nothing away. With `exact`, what the call does not name goes, but for some inward names ("A change of a realm"). With `unbind`, what the call names goes ("A removal from a realm").
  Among tethers, a longer bind can take a tether from a shorter one also without `exact` ("A realm's tethers").
- A realm below follows a change of its source, and gains nothing that a `Bind` adds above: its own maker lends ("A change of a realm").
  A prefix of the tethers is the exception: a realm below that takes a prefix gains each tether that a `Bind` adds below it ("A realm's tethers").
- A `Bind` that names no realm is the one bind that a realm's own task makes: it gives the caller's own realm an inward bind, a path of the realm that leads to a name that the realm or a realm below serves, or to a realm below, which is a set ("A change of a realm").
  The host makes it for the root, and gives the root its words with it.
- The realm's record holds each bind, image, network, device and volume as its maker gave it, and a restart of the Linker restores the realm from there.
  It holds each bind of the tethers in the same way.
  A record of an older Linker can hold the member `attrs`, and can bind the name `sealab.telemetry.facts` to itself, written bare and not as two paths: a restore ignores both, and writes nothing.
  For a realm whose source is a realm, a restore resolves each bind, image, network, device, tether and volume again against what the source restored, and a realm for which one fails is held.
  For a realm whose source is the root, a restore resolves each word of an image, a network and a device against the words of the root, and each bind of its tethers against the tethers of the root, and does not ask the host whether it holds a service, a network, a device or a volume ("A realm's services", "The words of the root", "A realm's volumes").
  It reads an image only for a word of the root, or for a full image name in the record of a realm directly below the root, that has no check yet ("The words of the root").
- A realm whose record names a task as its parent is held: no realm is below a task.
  A realm or a task whose record and the Runner differ on its parent, at a restore or at a later check of the Runner's list, is held.
- A realm or a task that is held is served no more; the Linker stops no task of it and removes nothing of it in the Runner, its directory and its socket go, its record stays, and it logs `held` with the reason.
  At a restore, what is below it by the records is held with it; at a later check, what is below it goes.
  Only a change to a record or to systemd outside sealab gives this, so the operator decides which is wrong; to end it, the operator removes its record and the records below it from the Linker's state directory, and the next start of the Linker removes in the Runner what no record names.
  When that leaves no record at all, of a realm or of the root, the next start removes nothing in the Runner.
  The next start removes nothing above a record: a realm that no record names stays in the Runner while a record is below it.

## A realm's services

A realm reaches a service only through a bind that it holds.
A bind maps a path of the realm, its left side, to a right side, with everything below it.
The right side is a path of the realm's source, or a local path.
So `/bsky=./svc/bsky` lends each name that a daemon or a task of `svc/bsky` or of a realm below it serves, now and later.

A bind of a realm is its maker's bind or the realm's own bind.
The maker gives its binds by `New`, and by a `Bind` that names the realm.
The realm's own binds are of two kinds:

- An inward bind has a local right side that is read from the realm itself.
  A `Bind` gives it: one with no `realm`, or one of the maker with a local right side ("A change of a realm").
- The bind `/NAME=./NAME` is the bind of a served name.
  The Linker makes it for each name `NAME` that a daemon or a task of the realm serves without `local` ("A daemon", "A task that serves").

The left side of a realm's own bind is no left side of another bind of the realm, and is neither below one nor above one.
A call that would give such a pair gets `already_exists`, and nothing changes.
So an own bind hides nothing, and its removal uncovers nothing.

The member `bind` of `/sys/realm/New` and of `/sys/realm/Bind` gives the binds:

- An object from each left side to its right side, such as `{"/s/messages":"/team.anthropic","/bsky":"./svc/bsky"}`.
- A list of paths, such as `["/sys/task"]`, which binds each path under itself.
- Any other JSON value is refused with `invalid_argument`, and so is a list that gives a path twice.
  An object cannot give a left side twice: a body that repeats a member is refused with `invalid_argument`, as every body of sealab's own services is, and so is an object that writes one left side in two forms.

A left side is a path.
A right side is a path of the source, such as `/team.anthropic`, or a local path, such as `./svc/bsky`.
A side that is a name, with no `/` or `./` first, is refused with `invalid_argument`, and the message gives the path to write: `/a` for `a`, and on the right `./r/s` for `r/s`.
A record can hold such a name, and it restores as that path.
`/` alone on either side gets `invalid_argument`.

A local path leads down by the names of realms, one realm at each part.
`./NAME` in a realm is a name that a daemon or a task of that realm serves, or the realm `NAME` directly below, and `./KID/REST` is `./REST` of the realm `KID`.
A local path reaches a served name whether the realm binds the name or not.
A local path goes down through the names of realms to a served name, and the parts after that name go to its server.
Before the last part that the local path writes, a realm comes before a served name of the same name; from that part on, the served name comes first.
Before that part, a served name is taken when no realm directly below has its name.
When the realm of a part is gone, a daemon or a task that serves that name takes the path, and the parts after it are the rest.
The server takes each path below its name.
A local path reads no bind: a bind of a realm, its own or its maker's, is never a step or an end of one.
A set that is a realm holds what its daemons and tasks serve and the realms below it, and no bind of that realm.
`New`, `Bind` and `realm apply` refuse, with `invalid_argument`, a right side that is a local path whose way lands on a bind where no server and no realm of that name is.
The message names the bind that it met.
The right side can be read through that bind, with the parts that follow the bind.
When it then leads to a server or a realm that a local path names from the realm that the right side is read from, the message names that local path too.
A right side with a leading `/` is a path of the source, and leads where the source's binds lead.

A right side can go on below a server.
The parts below the server are put before the rest of each ask: with `/cider=/peers/apple/cider`, an ask of `/cider` reaches the server of `/peers/apple` with the rest `/cider`.
Such a part has the form of a part of a path, and no other rule holds for it.
The Linker hands each part that an ask has below the name of a server to that server, whatever its form.
The Linker asks no server when a bind is made, so a bind of a server that is away is made, and an ask of it answers `unavailable`.
A right side below `/sys/realm`, `/sys/service`, `/sys/task`, `/sys/version`, `/sys/volume`, `/sys/telemetry/write` or `/sys/telemetry/read` gets `invalid_argument`, under whatever path leads there, because a bind names a whole service of the system.
The same spelling below a server, such as `/peers/apple/sys/task`, is a bind below that server.

A source lends a path that it holds by a bind of the path, by a bind of a path above it, whether that leads to a set or to a server, or by one bind or more below it.
A source lends a path below a set or a server that it holds whether something is there or not, because a set can gain a member and a server answers for its own paths.
So a bind with a wrong spelling is made, and a call answers `unavailable` below a set and the server's own answer below a server.
The realm `sys` is the exception: it gains no name while the Linker runs, so a right side that leads into it and to no server and no set, such as `/sys/nope`, gets `not_found` at the bind, in each realm that holds the set.
When the right side leads nowhere above the maker's own realm, `/sys/realm/Explain` of the path says that it leads to nothing or that the server gives no description of it, and `realm show` marks the name.
`realm show NAME` marks a broken bind that ends below the maker too: such a name has no `to`, and the command asks `Explain` of it.
When the right side leads above the maker, `Explain` ends at `above`, and `realm show` gives no reason: `--json` gives the right side in `given`.
A path that it holds in none of these ways gets `not_found` at the bind.
A local path on the right is read from the maker in `New`, and in a `Bind` that names a realm whose maker bound the left side to a local path.
Any other `Bind` reads it from the realm that takes the bind ("A change of a realm").

Of the binds of a realm, the longest left side that matches a path wins.
No two binds of a realm have one left side.
Only a set takes a longer bind below it: a bind below a bind that leads to a server, or that goes on below one, gets `invalid_argument`.
The message names the server of a bind that goes on below one.
A set is a path that has binds below it, or that leads to a realm.
A set can gain a server with no change of a bind, as when a daemon or a task that serves a name starts below its source.
A longer bind that is then below a server answers `unavailable`, and the Linker logs the reason: the longer bind does not hide the server, and the server does not take the path.

A realm holds at most 128 binds: those that its maker bound, its inward binds and the binds of its served names, together.
A name that a daemon or a task serves with `local` is no bind, and does not count.
A call that gives more, or that would give the realm more, gets `invalid_argument`.
A realm whose record holds more is held.

The Linker refuses a set of binds that breaks one of these rules.
The rules hold for the realm that a call names; of them, rule 1 alone holds for each realm below it too ("A change of a realm").

1. The source must hold each right side. One that it does not hold gets `not_found`, the same answer as a path that does not exist.
2. Each left side is a path, and each right side that has a `/` is a path.
   Only a record can hold a right side with no `/`: a client that gives one is refused.
3. A bind below a bind that leads to a server, or that goes on below one, is refused with `invalid_argument`.
4. A set of binds that leads to the volume service of the root and not to the realm service of the root is refused with `invalid_argument`, by whatever paths it leads there ("The system's paths").
   A change of a realm above can leave a realm below with the volume service and without the realm service: such a realm makes volumes for itself, and lends them to no realm.
   A realm that is so already, by such a change or as an earlier Linker could leave one, refuses no change of itself for that.

A change of a realm can break a bind of a realm below it.
A broken bind leads to no server and no set, or is below a server.
A bind to a stopped daemon is not broken: the daemon is there.
`/sys/service/List` gives a broken bind no entry, and neither does `/sys/service/Describe` of a set ("Requests").
A call to its path answers `unavailable`.
The bind keeps its path, so a call never goes to a shorter bind instead.
A path that no bind names, below a set that lacks it, answers `not_found`.
The path works again when something is there again, with no change of a bind.
`/sys/realm/Show` by the maker gives the bind, and `/sys/realm/Explain` of the path gives the steps and the reason.
A right side of a realm below that is then below a server is not broken: the ask reaches that server with the rest of the path.

A part that starts with `sealab` is a part like any other, on either side.

`/sys/realm/Bind` sets binds in a realm that the caller made, by the same checks, over the binds that the realm holds with the new ones, or, with `exact`, over the new ones alone.
Each task in the realm reaches a new service at its next ask, and so does each task that such a task ran: a task holds its realm's binds as the realm holds them now.
A bind of a realm below follows what its right side leads to now.

The realm's record holds each bind as two paths.
A record of names, such as `{"anthropic":"team.anthropic"}`, restores.
A restore checks the bound and rule 2 again, and a realm whose binds fail them is held.
For a realm whose source is the root, the restore does not check the right sides: a bind of the root can go while a realm holds it, so a bind to a path that the root lacks restores, and answers `unavailable` until the root binds that path again.

A bind leads to a server, to a set or to nothing.
A bind that leads to nothing answers `unavailable`: a daemon that is stopped, a daemon or a realm that the right side names and that is removed, a task that the right side names and that has ended, and a unit of telemetry that does not answer give this answer.
No other service takes the place of the one that is gone.
A path that no bind matches answers `not_found`, and so does a path below a set that the set does not hold.
So a daemon that is removed, or a task that has ended, below a set answers `not_found` under the set, and `unavailable` under a bind that names it.
A daemon that is stopped keeps its name in its set, and answers `unavailable` there too.
A daemon or a task that starts to serve below the source of a set is reached with no new bind.

An inward bind is a path of the realm bound to a local path that is read from the realm itself, `./NAME` or `./REALM/.../NAME`: the names of at most 15 realms, each directly below the one before and the first directly below the realm, and then a name that a daemon or a task of the last realm serves, or a realm directly below it, which is a set.
The path can go on below a served name.
With no `REALM`, the last realm is the realm itself.
A local path reads no bind, so a bind whose local path lands on a bind, where no daemon, task or realm of that name is, leads to nothing.
The bind stays as it is written, an ask of it answers `unavailable`, the listing has no entry for it, and each restore logs one line with the realm, the left side and the bind that the path met.
A record can hold an inward bind written `REALM/.../NAME`, and it restores as `./REALM/.../NAME`.
A record also holds an inward bind with the empty target: a served name that nothing serves now ("A daemon").
A restore checks the form of a target alone: it refuses one that is neither empty nor a path, and holds the realm.
The record of a daemon or a task holds the names that it serves and the member `local`, and each name belongs to the realm that the daemon or the task is in.
The Linker derives the bind of a served name from that record, so the bind goes when the daemon is removed or the task ends.
A maker lends an own bind to a realm below with `bind`, as it lends any path that it holds.
A name that is served with `local` is no path of the realm, so a maker lends it by a local path alone.
The bind of a served name leads to a server: the socket that a task binds ("What the Linker does", "A call into a served name").
In `Show` of a realm that the caller made, an own bind has no `to`, and it has the member `source`, which says what the path is: `daemon NAME` for a name that the daemon NAME of the realm serves, `task ID` for a name that the task ID of the realm serves, `./REALM/.../NAME` for an inward bind, and `nothing serves it now` for a name of the realm that no live daemon or task of the realm serves.
An inward bind gives its target whether or not a daemon or a task serves it now.
A realm below that holds the path from above has no `to`, and its source is an absolute path, `/REALM/.../NAME`: the realms from the root down to the realm that serves or takes the name, and then the name that this realm serves or the target of its inward bind.
For a task, `/` is the task's own realm, so the path names nothing above it.
In `Show` with no `realm`, only an inward bind has a `source`: its target, or `nothing serves it now` for one with the empty target that no live daemon or task of the realm serves.
When the caller's own realm holds the path from its maker, the entry has no `source` and no `to`, and the answer names nothing above the caller's realm.
An entry of `realms`, in `List` and in `Show`, has no `source`.
`Show` reads the description of such a path from its server, as `/sys/service/List` does, and gives the `protocol` that the description states, when it is a reference.
A server that does not answer, or whose description fails the check, gives no `protocol`.
`Show` can give no `protocol` for a server whose description it has not read yet, and reads again at most once each 30 seconds after a read that failed.
`/sys/service/List` lists it with the description that the server gives, and the entry has `"server": true`, which says that a task serves it.
A server can answer with a set in place of a description ("A set from a server").
For a path that goes on below a server, `Show` reads the description of that path, and never gives the protocol of the server above.
A server's description, its protocol included, is what its task states.
Neither grants anything: the right to call a path comes from the bind that the realm holds.
The entry has the `protocol` that the description states, when it is a reference, as for any service.
A server that gives no description and no set in time, or one that fails the check, gets an entry with an error, as any service does.
No answer, description, span or log line holds the Linker's own form of the path, which holds a realm's id.

The root holds inward binds too, beside its two binds to the realm `sys`, which no record holds ("The realm `sys`").
Its record is the file `root-realm.json` in the Linker's state directory, and holds these binds, the words of the root and its tethers ("The words of the root", "A realm's tethers").
A start reads it before it serves a task, so a path of the root answers `unavailable`, and never `not_found`, until the restore reaches its server.
A record of the root that does not parse, or that holds a path, a target, a word, a source or a tether that a restore refuses, or an empty target, is held: the root binds no path and holds no word and no tether, and the record stays.
A realm that takes a word or a tether of the root is then held too, with its record.
A `Bind` of the root, with `unbind` or without, starts from a held record that parses, and each rule of a `Bind` of the root holds for it: one that is taken, and after which the record passes each check, is written, and the root binds and holds what the record says; any other is refused, and the record stays.
A word or a tether that a held realm takes does not go: a `Bind` that gives it a source that passes the checks repairs the record.
A `Bind` of the root over a record that does not parse answers `internal`.

- The root lends each path that it binds in the same way, and the record of the realm that takes it holds the root's path alone.
- The Linker resolves a path of the root at each ask.
  So a service moves from one realm to another by a `Bind` of the root, while each realm that holds its path keeps its record and its tasks.
- For the host, `Show` gives a realm's path that leads to such a name both `to`, the root's path, and `source`, the root's local path as `/REALM/.../NAME`.
  For a task, the entry says neither `source` nor the realm of the server.
- The host does not call a path that leads to a server in a realm below the root, unless the root binds that server's name.
  With `realm` of `/sys/service/Describe` it reads the sets of that realm, the descriptions of its servers, and, for a server that answers with a set, that set and what the server says of a path below it, and nothing else ("Requests").

No realm reaches a service of the Runner: no realm holds one, so no maker can bind one.

The answers of `New`, `List`, `Show` and `Bind` of `/sys/realm` give the binds that a realm holds in the member `services`, sorted by left side.
`List` gives it for each realm of its member `realms`.
Each entry has the member `name`, the left side.
In each answer but `List`, an entry of a realm's own bind has the member `own`, which is `true`, and an entry of its maker's bind has none.
In an answer about a realm that the caller made, it has the member `to`, the caller's path that `name` leads to, when `name` leads to a path of the caller.
In each answer but `List`, it has the member `protocol` when the service states one that the Linker can read now.
A path that has more services below it has no `protocol`.

`/sys/realm/Explain` gives the way of one path, bind by bind.
It takes `path`, a path or a local path, and `realm`, a realm that the caller made.
Without `realm`, the path is one of the caller's own realm, or on the host of the root.
The answer has `steps`, each bind that the path takes from the realm of the path up, and `end`, what the path leads to.
A step has `from` and `to`, the two sides of the bind, `path`, the path after the step, and `realm`, the realm that holds the bind, when it is not the caller's own.
A local path takes no step.
A path with parts below the name of a server is explained as an ask of it goes, whatever their form, and `rest` holds them.
`end` is one of these:

- `server`: a daemon, a task or a unit of the system. The answer gives the `name` that it serves, the `rest` of the path, and the `realm`, `daemon` or `task` of a server in a realm.
  It has a `reason` when a call answers `unavailable` now.
  For a bind that goes on below a server, `rest` starts with the parts below the server, and a `reason` says when the server gives no description of the right side.
- `set`: the path holds more paths below it.
- `not_found`: a call of the path answers `not_found`.
- `unavailable`: a call of the path answers `unavailable`, and `reason` says why.
- `above`: the next bind is a bind of the caller's own maker, which leads above the caller.
  The step has `from` alone, and the answer says nothing more.

When a local path meets a bind and ends at `unavailable` or `not_found`, `reason` names that bind and says that a local path reads no bind.
When the right side of the first bind leads to nothing, `reason` names that right side.

## The words of the root

The root holds words of images, networks and devices, each with a source of the host: the full name of an image, a network of the host, or for a device a CDI name or the path `/dev/kvm`.
The host gives them in the members `images`, `networks` and `devices` of a `Bind` with no `realm`, and a realm directly below the root takes them by word, as any realm takes the words of the realm above.
The same `Bind` gives the root its tethers, in the member `tethers`, and the rules of a tether are in "A realm's tethers".

- The rules of a word and the bounds of 64 images, 16 networks and 16 devices hold for the root.
- `New` and `Bind` of a realm directly below the root refuse with `invalid_argument` a source that is no word, such as a full image name, and with `not_found` a word that the root does not hold.
  The message gives the command that the operator runs on the host first, or the word of the root that leads to the source already.
- A word of the root is added at any time.
- A `Bind` of the root that gives an image word has the Runner read the image of its full name, also when the word holds that name already.
  The record of the root holds the id of the image and its config: `User`, `Env`, `Entrypoint`, `Cmd`, `StopSignal`, the label `devcontainer.metadata`, `WORKDIR` and the count of its layers.
  Each task of the word runs that id with that config, until the next `Bind` of the word.
  A `Bind` whose image the host does not have, whose image has no layer or whose config is larger than 256 KiB gets `invalid_argument`, and nothing changes.
  A new image under the same name changes no realm, so no task hinders the `Bind` that reads it.
- The Runner gives each image of a word of the root the name `localhost/sealab-bound:ID` of its own, so that `podman image prune` and `podman untag` of another name leave the image.
  It takes the name away when no word leads to the image; for a full image name that the record of a realm held from before the root held words, it does so at the next start of the Linker after no realm holds that name.
- A record from before the root held checks names no image.
  The Linker has the Runner read the image of each such word at its start, and writes the record of the root.
  When the read fails, the next task of the word reads the image and records it.
  A realm directly below the root whose record names a full image name, from before the root held words, is read in the same way, under that name.
  A `Bind` of a word of the root does not change that image; a `Bind` of the realm that leads its word to a word of the root does.
- A `Bind` that gives a word another source changes what each realm that holds the word has, at any depth, and each task that starts after it has the new source.
  It is refused with `invalid_argument` when a task runs or starts in a realm that holds what the word leads to through this word.
  The message names one such task or daemon and its realm. A task of another realm does not hinder the call.
- With `exact`, each word of the root that the call does not give goes, of every kind, and so does each path of its tethers and each inward name that it does not give.
  A call that would take a word that a realm holds is refused with `invalid_argument`, the message names the realm, and nothing changes.
- A `Bind` of the root is taken whole or not at all.
- A record of a realm directly below the root from before the root held words names the sources of the host itself.
  It restores as it is, and a `Bind` that does not give such a word leaves its source.
  `sealab realm bind REALM --image WORD=WORD2` moves the word to the word WORD2 of the root. When both lead to the same source, the call is taken while tasks run ("A change of a realm").
- The realm's record holds a word of the root as `@root:WORD`, because the name of a podman network has the form of a word.
- A task learns the source that its realm's word leads to, as `Show` and `/sys/service/List` give it, and not the word of the root.
  The host reads the words of the root in `Show` with no `realm` and in `/sys/service/List`.

## A realm's images

A maker lends a realm's images in the member `images` of `/sys/realm/New` and of `/sys/realm/Bind`, an object from each word to its source, and no service name decides whether a thing is an image.
A word and a service name may be spelled alike.

- A word has the form of one segment of a realm's name ("A realm's name"): a lower-case letter, then lower-case letters, digits or `-`, at most 63 bytes.
  A word is therefore never a full image name, which holds `/`.
  A word that breaks the form gets `invalid_argument`.
- The root takes a full image name as its source, in the form `host[:port]/path[:tag][@sha256:digest]`, whose host and path are lower-case, and whose host is `localhost` or has a dot; a source that is no full name gets `invalid_argument` ("The words of the root").
  The Linker checks the form of the full image name at the `Bind`, and the Runner reads the image then ("The words of the root").
  A task of a word whose image the host lost after the `Bind` does not start: its `Run` gets `invalid_argument`, or the task fails and `Wait` reports its status.
- A realm takes a word held by its immediate parent, whether the host or a task makes it. The immediate parent of a realm directly below the root is the root.
  A full image name there gets `invalid_argument`, and below another realm the message says that a realm below takes an image by the word of the realm above.
  A word that the parent does not hold gets `not_found`, with the message "the source holds no image SOURCE", where SOURCE is the word of the realm above, or for the root with the command that gives it.
- A realm has at most 64 images, at `New` and over the merged set at a `Bind`.
  A call over the bound gets `invalid_argument`.
- The same word from the same source changes nothing. A word that leads through another source to the same full name is no change for a task ("A change of a realm").
  `Bind` gets `invalid_argument` if a member is malformed, if the call gives no member and no `exact`, or if the merged result exceeds the limits of `New`.
  A task already running in the realm can use a new word on its next Run or Spawn.
  The caller still chooses the image on every Run and Spawn.
- `/sys/task/Run` and `/sys/task/Spawn` take a word alone as the member `image`.
  The Linker looks the word up in the realm that the task runs in: the named realm, or, with no `realm`, the caller's realm.
  A nonempty string outside the word syntax gets `invalid_argument`, and the message lists the realm's images, or "none".
  An empty string gets `invalid_argument` with "a task needs an image".
  A missing or non-string member gets `invalid_argument`: the body does not fit `inputSchema`.
  A word that the realm lacks gets `not_found`, and the message lists the realm's images.
  A realm with no images cannot start a new task.
  A task that runs in a realm with no images runs on, and a restart of the Linker does not stop it.
  The Runner starts the id of the image that the root read, and asks podman nothing about its config ("The words of the root").
- The task's record and the answers of `Show`, `List` and `Wait` give the full name in `image`.
  `Show`, `List` and `Wait` include `word` when the task's record holds it and omit it otherwise.
- `/sys/service/List` gives the realm's images in its member `images` ("Requests").
  `/sys/realm/Show` of a realm that the caller made gives them in the same member, and `Show` with no realm gives a task its own realm's images, and the host those of the root.

## A realm's networks

A maker lends a realm's networks in the member `networks` of `/sys/realm/New` and of `/sys/realm/Bind`, an object from each word to its source.
A word has the form of an image's word, and the rules on a missing word, on the same word from another source and on the bound of 16 are those of "A realm's images".

- The root takes a source of the host: `pasta`, `pasta:` with options joined by commas, or the name of a podman network of the host.
  The options are `--map-guest-addr,none`, `--no-map-gw`, `-4`, `-T,PORT`, `-u,PORT` and `-U,PORT`, where PORT is a number.
  Each may stand more than once, with other options, in any order.
  Another source gets `invalid_argument`: `host`, `container:`, `ns:`, `none`, `private`, `slirp4netns`, `bridge` and each other mode of podman, and any other option of pasta.
  The Runner checks the source again at each start.
  The Linker does not ask whether the host has the podman network. If it is missing when podman starts the task, the task fails.
- A realm takes a word held by its immediate parent, and holds no network that its maker does not lend.
- `Run`, `Spawn` and `NewDaemon` take one word as the member `network`.
  A word that the realm lacks gets `not_found`, and the message lists the realm's networks.
  A task whose start gives no word has the realm's tethers, and has no network when the realm holds none ("A realm's tethers").
  A `Run` or a `Spawn` gets `unavailable`, and starts no task, when a `Bind` changes the image, a network or a device of the call before the task starts.
- The start of a task with a network waits until the host has a default route, IPv4 or IPv6, because podman makes the network from the host's routes of that moment.
  The task is `starting` until then, and fails when systemd's limit on the time of a start passes first.
- The word states what a task is for, and is no wall inside the realm.
  A task that holds `/sys/task` can run any image that its realm holds on any network that its realm holds.
  Work that must not reach a network runs in a realm that does not hold it.
- The traffic does not pass through the Linker: the Linker routes, bounds and logs none of it.
- No network is a wall against the host.
  With `pasta`, a task reaches the internet, and addresses of the host such as that of a VPN interface or of a podman bridge; no option closes them.
  It does not reach the host's main address or the host's loopback, except for the ports that `-T,PORT` and `-U,PORT` give it.
  `docs/reference/realms.md`, "Networks of the host", says what each option opens.
  `--map-guest-addr,none` closes 169.254.1.2, an address of the host, and no other. podman still writes the name `host.containers.internal` for one of the host's addresses in the task's `/etc/hosts`.
  With a podman bridge, a task reaches the internet, 169.254.1.2 and `host.containers.internal`. With a bridge that podman made with `--internal`, it reaches nothing outside the bridge.
  Whether a task reaches the other machines of the host's local network is not known.
- A podman bridge joins every task on it: two realms that hold the same bridge reach each other, outside the Linker.
  With `pasta`, each task has a network of its own.
- A task with a network has the host's bundle of certificate authorities at `/run/sealab-certs/ca-certificates.crt`, and so has a task with tethers, on a host that gives it ("The socket").
  The Runner points `SSL_CERT_FILE` and `GIT_SSL_CAINFO` at it, and keeps each of the two that the image, the realm or the task sets (`docs/reference/images.md`, "The certificates of the host").
- `Show` and `List` of `/sys/realm` and `/sys/service/List` give a realm's networks in the member `networks`, sorted by word, each with `network`, the word, and `source`, the host's source.
  `Show`, `List` and `Wait` of `/sys/task`, and `ShowDaemon` and `ListDaemons`, give the word in `network`, absent for none.

## A realm's devices

A maker lends a realm's devices in the member `devices` of `/sys/realm/New` and of `/sys/realm/Bind`, an object from each word to its source.
The rules of a word, of a missing word, of a realm below and of the bound of 16 are those of "A realm's networks".

- The root takes as the source of a device the CDI name of a device of the host, `VENDOR/CLASS=NAME`, such as `nvidia.com/gpu=0`, or the path `/dev/kvm`.
  Another source gets `invalid_argument`, and so does every other path, such as `/dev/sda`.
  The Runner checks the source again at each start.
  The Linker does not ask whether the host has the device. If a CDI specification is missing when podman starts the task, the task fails.
- `Run`, `Spawn` and `NewDaemon` take a list of words as the member `devices`.
  A word given twice gets `invalid_argument`. Two words that lead to one device give it once.
  A task whose start gives no word has no device, whatever its realm holds.
- As for a network, the word is no wall inside the realm: a task that holds `/sys/task` can run any image that its realm holds with any device that its realm holds.
- A task with `/dev/kvm` can run virtual machines, so it reaches the part of the host's kernel that runs them.
  Its start needs the runtime `crun`, and an account in the group of the device.
  podman gets `--group-add=keep-groups` for it, so the task has each further group of the account, not `kvm` alone, and the account's own group, which is group 0 in the task.
  It has the rights of those groups on each file that is mounted in it: give such a realm volumes of its own.
  The state of the Linker and of the Runner is out of its reach, because no task mounts it.
- Before podman runs, the host checks `/dev/kvm` in the user manager of the account.
  The task fails with status 4 and one line in its log when the host has no such device, or when the manager cannot read and write it.
  A manager that started before the account got the group of the device gets it at its next start, such as after a reboot.
- The root of a task with a device other than `/dev/kvm` is not read-only, because the start hooks of a CDI device write into it and a start fails on a read-only root.
  `/dev/kvm` has no start hooks, so a task with no other device has a read-only root.
  A task with a writable root writes in what each task writes in, and also wherever its user may on its root: a user's own home, and the whole root when the user is root.
  The root is on the host's disk. No limit of the realm counts what the task writes there, and it goes with the container.
  `/tmp`, `/var/tmp`, `/run` and `/dev/shm` are a tmpfs each, as for any task, and the task holds no capability and gains none.
- No limit bounds the memory of a device or its time, and sealab offers none: two tasks on one GPU, of one realm or of two, can take it all from each other.
- sealab clears nothing of a device between two tasks.
- `Show` and `List` of `/sys/realm` and `/sys/service/List` give a realm's devices in the member `devices`, sorted by word, each with `device`, the word, and `source`, the CDI name or `/dev/kvm`.
  `Show`, `List` and `Wait` of `/sys/task`, and `ShowDaemon` and `ListDaemons`, give the words in `devices`, absent for none.

## A realm's tethers

A realm holds *tethers* for the network.
A tether is a path with a text of one or more *rules*.
A rule is one line of sealab-tether's language, such as `out tls to api.example.com:443`.
`tether/README.md`, "Allowances", describes the language.
An operator splits a tether when a part of it is lent alone.
A task of the realm whose start names no network has the realm's tethers, and reaches what they lead to and nothing else.
`sealab-tether` calls a rule an allowance.

| The realm's tethers | The start names a network | The task has |
|---|---|---|
| none | no | no network |
| none | yes | that network |
| one or more | no | the realm's tethers |
| one or more | yes | that network, and not the tethers |

- The table holds for `Run`, `Spawn`, a task of a daemon and a start of a task in its own realm.
- No call of a start takes a tether, a path of a tether or a switch for one: the rules come from what the realm holds.
  A start gives the Runner the rules of the tethers, sorted, each one once, and one in each text.
- The tethers of a task are those of its start.
  A changed or a removed tether is refused while a task runs.
  An added tether reaches the next task, and not one that runs.
- On a host with no `sealab-tether`, the start of a task that has tethers gets the Runner's `unavailable`, and starts nothing.
  A daemon waits and tries again, as after any start that fails.
- A realm that holds a prefix only to lend it on gives each tether below it to its own tasks too.
- A realm that holds a network word too has a way beside its tethers: each start in it can name the word.
  An operator who wants the tethers as the only way out lends the realm no network word.
- An `in` rule claims a port of the host for one task.
  A second task of the realm that starts while the first runs fails, and its log names the port.
  Such a tether belongs in a realm of one daemon.
- The text of an `in` rule ends in its source, after `from`:
  - `from host` is a peer that runs on the host itself.
  - `from PREFIX` is each address in the prefix but the host's own.
    A private address is admitted by its prefix and by nothing else.
  - `from public` is each globally reachable address.
    It holds no address of a private network.
- An `in` rule claims its port on each address of the host.
  The host's firewall still decides which packets arrive.
- The source of a UDP datagram can be forged, so the program in the task must authenticate its peer.

A maker lends a realm's tethers in the member `tethers` of `/sys/realm/New` and of `/sys/realm/Bind`, an object from each path of the realm to a path of its source.

- A path is a `/` and one part or more, joined by `/`, as a path of a service is.
- The root takes the text of one tether as the source of a path, such as `out tls to api.example.com:443`, in a `Bind` with no `realm`.
  The text holds one rule or more, with `;` between two.
  A space, a tab, a carriage return and a line end are free before and after each rule.
  A line end is white space alone, and separates nothing.
  One `;` can stand after the last rule.
- The Linker keeps a text in its *stored form*: the rules in the order given, each once, with `; ` between two and none at the end.
  It puts a text in this form before it compares it with what the root holds.
  So the same rules with other white space are no change, and ask the Runner nothing.
  Another order of the rules is a change, and so is a rule that is added to a tether.
- Each of these gets `invalid_argument`: a name that is no path, a source that starts with `/`, a text with no rule, an empty rule between two, a line end inside a rule, a path with another path of the root below it, and more than 64 rules in the tethers of the root.
  So does a rule that does not start with `in ` or `out `, that has a byte outside printable ASCII or a comma, or that has more than 1024 bytes.
  A comma has no use in a rule yet, and the refusal of one names the `;`.
  The text of a tether has no bound of its own: 64 rules of 1024 bytes, with `; ` between two, bound it.
- The Linker does not judge the language of a rule.
  A `Bind` of the root that adds a tether, or changes a text, has the Runner check the rules of each such path, in one call for each path, before it writes a record.
  A rule that `sealab-tether` refuses gets `invalid_argument`, with the path of the tether, the rule and the reason of `sealab-tether`.
  On a host with no `sealab-tether`, such a `Bind` gets the Runner's `unavailable`.
  A `Bind` that only removes tethers, or that touches none, asks nothing, so an operator can clear the tethers on such a host.
  A restore asks nothing, so the Linker starts on such a host, and holds what it held.
- A realm below the root takes a path of the realm above as the source.
  A bind `LEFT=SOURCE` gives each path above that is `SOURCE` or is below it, with `LEFT` in place of `SOURCE`.
  So a prefix takes each tether below it, also one that is added later, and a realm can rename a path or a prefix.
- When two left sides are at or above one path of the realm, the longest one alone takes that path, also when it has nothing there.
  A bind below another bind of the realm is taken also when the shorter one gives a single tether.
  A prefix then gives both.
- A side of a bind that is no path gets `invalid_argument`.
  A bind that gives no path gets `not_found`: the realm above holds no tether at the source or below it, or a longer bind takes each one.
- A realm takes and lends a tether whole, by its path or by a prefix.
  No bind takes one rule of a tether.
- A realm holds at most 64 rules in its tethers, counted after the prefixes are read.
  A rule that two tethers of the realm hold counts twice, and so does a text that two paths hold.
  A task gets each rule once.
  A call that gives more gets `invalid_argument`.

A change of a realm's tethers takes the rule of a word of the root, so a realm below never holds what its maker does not hold.

- An added tether is taken at any time, and each realm below that takes a prefix above it gains it.
  One case differs: while a task still runs in a realm whose removal has not landed, and the realm's tethers do not resolve, each change of the root's tethers is refused.
- Without `unbind`, a changed text, such as one with an added rule, and a path that goes, is refused with `invalid_argument` while a task runs or starts in a realm, at any depth, that holds the path.
  A `Bind` that names a realm follows "A change of a realm": without `unbind`, it changes the tethers of that realm only while no task runs or starts in the realm or below it, unless it only adds.
  With `unbind`, a path goes by the rules of "A removal from a realm".
- A change after which a bind of a realm below gives no path, or a realm below holds more than 64 rules, is refused, and the message names that realm.
  A removal below a prefix that keeps another tether is taken, and each realm below then holds less.
- A restore resolves the tethers of each realm again, and holds a realm with a bind that gives no path.
  A restore puts each text of the root in its stored form.
  A record of the root with a text that fails a check of its form is held, and so is each realm that takes a word or a tether of the root.

`Show` of `/sys/realm` and `/sys/service/List` give a realm's tethers in the member `tethers`, a list sorted by `name` and absent when it is empty.
Each entry has `name`, the path in the realm, and `text`, the stored form of the text.
`Show` of a realm directly below the caller's realm gives in `given` the bind that gives the path, whole, as `/llm=/providers` ("What the maker gave").
`List` does not give the tethers.
It gives the member `tethered`, which is `true` for a realm that holds a tether now, and absent for each other.

`Show` of `/sys/task` gives in `tethers` each tether that the task started with, sorted by `name`, each with `name` and `text`, and absent for a task with no tether.
`List` and `Wait` do not give it.
`List` of `/sys/task` gives the member `tethered`, which is `true` or absent: for a task that started with a tether, by its record, and for a daemon whose start names no network while its realm holds a tether.
`ListDaemons` gives it for a daemon in the same way.
`Show` and `Wait` do not give `tethered`.
The record of the task holds it, as each path with its text, before the Runner gets the start, and a restore reads it from the record alone.

## A realm's volumes

A volume is a directory on the host's disk (`docs/reference/volumes.md`, "Volumes").
A maker lends a realm's volumes in the member `volumes` of `/sys/realm/New`, each `SOURCE:NAME`, `SOURCE:NAME:rw` or `SOURCE:NAME:ro`, and no service name decides whether a thing is a volume.
`NAME` is the volume name that the realm uses.
`/sys/realm/Bind` takes the member `volumes` too: a volume of the call replaces the volume of the same `NAME`, its mode included, and any other is added.
A `Bind` that gives a volume under a volume name that the realm owns gets `already_exists`.

- `SOURCE` is, for a realm that the host makes, a volume that the host offers; for a realm below another, the volume name of a volume of the realm above, or the volume name of a volume that the realm above owns. A source that the source realm does not give answers `not_found` with a message that names the source and the volume name.
- A task gives a realm below a volume that its realm holds, by the name that its realm has it under, and a volume that its realm owns, by its name.
- Each task of the realm has each volume at `/vol/NAME`, read-write, or read-only with `:ro`. A volume that is read-only in the realm above is read-only below.
- A source may be `SOURCE/PATH`, for the directory `PATH` of the volume alone: each task of the realm has that directory at `/vol/NAME`, and no other file of the volume.
  That directory is a *part* of the volume.
  `PATH` is one or more elements joined by `/`, each of one or more ASCII letters, digits, `.`, `_` or `-`, and no element is `.` or `..`.
  A `PATH` of another form gets `invalid_argument`.
  A realm that holds a part lends it as it holds it, or lends `SOURCE/PATH` of it, and the realm below then holds the part with `PATH` below it.
  A realm has at most 7 parts, and a call that gives more gets `invalid_argument`: a part that a realm lends on whole counts, a part of a volume that the realm above owns counts, and a volume that a realm holds whole does not.
  A source with nothing before its first `/` is no volume and gets `not_found`.
- `NAME` has the form of one segment of a realm's name ("A realm's name"). No two volumes of a realm have one name. A realm has at most 16 volumes, and a call that gives more gets `invalid_argument`.
  A `Bind` whose merged volumes exceed 16 gets `invalid_argument`. A call that breaks a rule gets `invalid_argument`.
- A task's mount never fills a volume: a volume holds what tasks wrote in it, and nothing of a task's image.
  A volume of a directory of the host also holds what the host has there.
- `/sys/service/List` gives the realm's volumes in its member `volumes`, each with its name and its path; `/sys/realm/Show` of a realm that the caller made gives them in its member `volumes`, with the source of each as its maker gave it, with its path for a part; `Show` with no realm gives a task its own realm's volumes in the same member, as `/sys/service/List` does, with no source.
- A record of a volume with no name does not restore: its realm is held ("A reboot").
- `/sys/volume/New` makes a volume that the host offers, and `/sys/volume/Remove` removes one ("The system's services").
  A volume that a realm below the root holds, whole or a part of it, is not removed.
  The host's volume is a volume of podman with the label `sealab.volume`, whose value is the volume name.
- The host makes a volume of a directory of its own with the member `directory` of `/sys/volume/New`. The files of the volume are those of the directory.
  Such a volume is lent, whole or a part of it, as any volume that the host offers.
  With `realm`, that realm owns the volume, and lends it as any volume that it owns.
  Only the host gives a directory: `New` with `directory` from a task at any depth gets `invalid_argument` and makes nothing. The Linker refuses it, and the Runner refuses it again in every scope but the root's.
  `directory` is an absolute path of at most 1024 bytes and is not `/`. Each element is one or more ASCII letters, digits, `.`, `_` or `-`, and none is `.` or `..`, so the path has one spelling.
  Each element of it is a directory that is there, and no link. A path that breaks a rule gets `invalid_argument`, with a message that says what is wrong with it.
  The files belong to whom the host says: neither the making nor a mount changes an owner, and a task gets no more than its user may do.
  A removal of the volume, or of the realm that owns it, removes no file of the directory, and does not remove the directory.
  The host's `List` and `Show` give the directory of such a volume. No answer, no error and no line that sealab writes in a task's log gives it to a task.
  The kernel shows a task, in `/proc/self/mountinfo`, the path of each of its mounts within the host's file system that holds it, and so all or the last part of the directory of such a volume, as it shows podman's directory of any other.
  Two volumes may be of one directory, or of a directory and one below it. Nothing joins them: each has its own holders and its own modes, so a realm that holds one read-only sees what a realm that holds the other read-write writes, and a removal of one leaves the other.
- A realm owns the volumes that its tasks make with `/sys/volume/New`, when it holds `/sys/volume`, and the volumes that its maker makes with `New` and `realm`, whether or not it holds `/sys/volume`: at most 64, and the realms of the host own at most 512 in all.
  The realm that the task is in, or the realm that `realm` names, owns the volume, and no task of that realm holds it.
  The volume name of an owned volume is a service name of at most 48 bytes, as `/sys/volume/New` takes it ("The system's services").
  The realm lends it to a realm that it makes, as the `SOURCE` of a volume of `/sys/realm/New`: the realm below then has the volume at `/vol/NAME` as for any volume, with the mode that its maker gave.
  A realm that holds a volume under a volume name does not own one of that volume name.
  An owned volume is a volume of podman with the label `sealab.realm`, whose value is the owner's path, and no label `sealab.volume`, so the host does not offer it.
  Its name in podman is the Runner's base name for podman objects, `-rvol-`, the owner's id, `-`, and the volume name with each `.` written as `-`.
  The owner's record holds the volume names that it owns.
  A volume goes with its owner, and a restart and a reboot keep it.
- A removal of a realm leaves each volume that the realm holds: the operator's, and each that the realm got from above.
- A `Spawn` in a realm whose volume the host no longer has answers `unavailable`, with a message that names its path, and starts no task.
  So does a `Spawn` in a realm whose volume is of a directory of the host that is gone, that has a link on its path, or that the user of the Runner does not reach. The message names `/vol/NAME`, and not the directory.
  The check and the mount are two steps: when the directory goes between them, the task fails at its start. podman's error, which names the directory, is in the task's log. When a link replaces an element of its path between them, podman follows the link for a volume that the task has whole.
- A `Spawn` in a realm whose part of a volume is missing, names a file, or has a link on its path answers `invalid_argument`, with a message that names the path `/vol/NAME`, and starts no task. Nothing makes the directory of a part, and `New` does not look into the volume.
- A link in the path of a part names nothing. A part that stops being a directory of its volume between that check and the mount fails the task at its start with status 3 and one line in its log that names `/vol/NAME`, and no container is made.
- podman does not know that a task uses the volume of a part. An operator who removes a volume with podman removes it under a running task.
  A removal by the operator is not guarded against a call that is in flight.

## A realm's limits

- `New` and `Bind` take `memory_max` and `processes_max`, which bind every task in the realm and below it together. A limit above a limit of a realm above has no effect: the lower one binds.
  `memory_max` is at most 1 PiB (1125899906842624 bytes). `New` and `Bind` refuse a larger `memory_max` or `cpu_max` with `invalid_argument`.
  A `memory_max` of 0 is as if it were absent.
- If the kernel cannot reclaim enough memory to keep a realm within its limit, it may kill a process in the realm or below it.
- A realm directly below the root that names no `memory_max` gets 2 GiB, and one that names no `processes_max` gets 512 processes and threads.
  A realm below another realm, which every realm that a task makes is, and also a realm `PARENT/NAME` that the host makes, gets no limit of its own unless its maker names one: the limit of the realm above binds it.
- `processes_max` is at least 64, and 0 is as if it were absent.
  Under `sandbox` it is at least 128 ("A realm under `sandbox`").
- `New` and `Bind` also take `cpu_max`, a bound on CPU in thousandths of one core: 1000 is one core.
  It binds every task in the realm and below it together.
  No realm gets a default, at any level: a realm that names none has no bound of its own, and a task in a realm with no bound anywhere above it has no bound on CPU.
  `cpu_max` is at least 10, a hundredth of one core, and at most 1000000, 1000 cores; 0 is as if it were absent.
  A value above the host's count of cores is taken.
  The least bound on a path binds.
  Each task's container gets the least `cpu_max` of its realm and of each realm above it, so a program in the task reads that bound in its own `cpu.max`, but for a task under `sandbox`, which has no cgroup of its own: the bound of the realm binds it, and it does not read the bound there. A task with no bound on its path reads `max`.
- `New` and `Bind` also take `live_max`, a bound on the live realms and tasks in the realm and below it.
  It counts what the cap of the host counts ("The caps"): each realm below, each daemon, each task that is starting or running, each start in flight, and what a removal or a stop holds until it lands.
  The realm itself does not count toward its own bound, and an ended task that stays does not count.
  No realm gets a default, at any level: a realm that names none has no bound of its own.
  0 is as if it were absent.
  The least bound on a path binds, and a start passes no bound of any realm above it.
  A `New`, a `NewDaemon`, a `Run` or a `Spawn` that would pass one gets `unavailable`, and so does a start of a daemon's task, which the daemon tries again after a wait.
  The message says that a bound on live realms and tasks is reached.
  It names the realm that has the bound only to the host, and to a task in that realm or in a realm above it.
  A `Bind` that sets a bound below what lives now is taken and stops nothing: each start is refused until the count is below the bound.
  The Runner does not get the bound.
- A `Bind` without `exact` sets each limit that is above 0 and leaves the others: it cannot clear a limit. With `exact`, the limits are those of `New` with the same members, with its defaults.
  The Runner sets a changed `memory_max`, `processes_max` or `cpu_max` on the realm's slice, which exists: the realm's own tasks, and each task below, are bound by it from then on.
- `Spawn` takes no limit, and a task has none of its own: the limits of its realm and of each realm above it bind it. A task in a realm of 4 GiB has 4 GiB.
  Every task has a memory limit above it, because every realm directly below the root has one.

## A realm under `sandbox`

- `New` and `Bind` of `/sys/realm` take the member `sandbox`, a boolean. A realm with it is under `sandbox`, and so is each realm below it, whatever its own member says: the member binds as a limit does.
  No call is refused because a realm below has the member, or lacks it.
- Each task in a realm under `sandbox` runs under `runsc`, the runtime of gVisor. Each system call of the task goes to gVisor's kernel, a program of the host, and the task does not call the host's kernel directly.
  A task that is not under `sandbox` is a container on the host's kernel. That is the default, and it has no name.
- `Run` and `Spawn` of `/sys/task` take `sandbox` too: the one task then runs under `sandbox`, in a realm that is not under it.
  A task that this task starts is under `sandbox` only when its own start says so, so code that nobody trusts and that holds `/sys/task` needs a realm under `sandbox`.
  In a realm under `sandbox` each task runs under it, whatever the start says.
  `NewDaemon` takes no such member: the tasks of a daemon follow its realm.
- sealab chooses each flag of `runsc`. No operator and no caller sets one, and no call names another runtime.
- gVisor's own threads count in the limit on processes of the realm, with the processes and threads of the task.
  A task with too few ends at its start, with no line of sealab.
  On a host of 16 processors with `runsc` release-20261226.0, a task that runs `true` fails at a limit of 72 and starts at 80.
  No flag of `runsc` lowers this need.
  `--cpu-num-from-quota` is on by default, and does not read the quota of the realm's slice, which is above the unit of the task.
  The need is believed to grow with the processors of the host.
  A child process of the task costs about two of the limit.
  A task that reaches its limit under `sandbox` can end whole, with status 2 and no line in its log.
  In a task that is not under `sandbox`, the fork alone fails, with `EAGAIN`.
  So the limit that binds a start under `sandbox`, the least nonzero `processes_max` of its realm and of each realm above it, is at least 128.
  `New`, a `Bind` that changes `sandbox` or `processes_max`, `Run`, `Spawn` and each start of a daemon's task get `invalid_argument` for less under `sandbox`, with a message that names 128.
  128 is no promise that a task starts: the threads of every task in the realm count together, and a host with many more processors can need more for each task.
- A `Bind` that changes `sandbox` waits for the tasks, as a change that is no addition does ("A change of a realm"): it is refused while a task runs or starts in the realm or below it.
  A `Bind` without `exact` leaves the member when the call does not name it, sets it with `true` and takes it away with `false`. With `exact`, a call that does not name it takes it away.
  A `Bind` with no `realm` takes no `sandbox`.
- The realm's record holds the member, and a restore keeps it.
- `Show` and `List` of `/sys/realm`, and the member `realm` of `/sys/service/List`, give `sandbox`, which is `true` for a realm that is under `sandbox` by its own member or by that of a realm above, and absent for each other.
  It is not what the maker gave: a realm below a realm under `sandbox` has it with no member of its own.
  `sandbox_given` says the member of a realm directly below the caller's ("What the maker gave").
- On a host whose Runner has no path of `runsc`, `New` and `Bind` with `sandbox` true get `unavailable`, and so do `Run` and `Spawn` with it, and each `Run` and `Spawn` in a realm under `sandbox`.
  The message says that the Runner was started without the path of `runsc`, and names `docs/reference/install.md`, "The sandbox".
  A Runner that does not answer counts as one with no path.
  A realm under `sandbox` that a record restores on such a host stays under it, and each start in it is refused in this way, also the start of a daemon's task.
  No start under `sandbox` runs with another runtime.
- When the Runner has a path and the host cannot run `runsc` there, a start under `sandbox` fails as a task, with status 5 and one line in its log that names the path.
  A start for which podman does not mount the image `sealab` fails as a task with status 5 too, and its log holds what podman said and then one line of sealab that says so.
  A start that cannot mark its mount of the image `sealab` fails as a task with status 5 too, and one line in its log says so.
  A start that cannot bind a part of a volume fails as a task with status 5, and one line in its log names `/vol/NAME`.

A realm that needs one of these does not take `sandbox`:

- A file lock does not cross between two tasks on one volume, and not between a task under `sandbox` and one that is not. The wall of gVisor is around each task, and not around the realm.
  A database that two such tasks share, such as SQLite, is not safe.
- A task has no device. A `Run` or a `Spawn` under `sandbox` that names a device gets `invalid_argument`, and `/dev/kvm` does not open.
  `NewDaemon` takes a device in a realm under `sandbox`, and each start of the daemon's task is refused: the daemon waits and tries again, as after any start that fails.
- A task receives a descriptor over a unix socket, and cannot send one: the send gets `EINVAL`.
- A task uses gVisor's own network stack, with a tether, with a network word, and with neither.
  With neither, it has a loopback interface, `lo`, and no other interface.
  Under `sandbox`, a UDP datagram that a tether refuses gets no answer and no error, and the tether writes its fact.
  The tether bounds the rate of these facts (`tether/docs/reference.md`, "The facts").
  Without `sandbox`, the send of such a datagram succeeds too, and a socket with a fixed peer reads the tether's ICMP error at a later call, when the tether sends one (`tether/docs/reference.md`, "UDP").
- A task reads the kernel release `4.19.0-gvisor`, and not the release of the host.
- `memory_bytes` and `cpu_usec` of a task under `sandbox` count the processes of the sandbox with those of the task: gVisor's kernel and its file server run in the task's unit, and no cgroup of the task alone exists.
  The limits of the realm bind these processes too.
- A task does not read the realm's bound on CPU in its own `cpu.max`: it has no cgroup of its own. The bound still binds it.

## A realm's environment

- A maker gives a realm's environment in the member `env` of `/sys/realm/New` and of `/sys/realm/Bind`: an object from each name of a variable to its value. Each task of the realm has each variable, also a task that a task of the realm runs with no realm named. A task's own `env` wins for a variable that both give.
  On a host that mounts the image `sealab`, `/run/sealab-bin` stands before the value of `PATH`, and `/run/sealab-bin/python` before that of `PYTHONPATH`.
- A name of a variable is ASCII letters, digits and `_`, with no digit first, and a value holds no NUL byte. A realm has at most 64 variables, of at most 32768 bytes in their names and values.
  A call over either bound gets `invalid_argument`.
  The same rules and bounds hold for the own `env` of a `Spawn`, a `Run` or a `NewDaemon`.
  `Bind` checks the merged set.
  A call that breaks a rule gets `invalid_argument`.
- A realm below gets none of the variables of the realm above: its maker gives its own.
- Whoever runs a task in a realm trusts the realm's maker. A variable such as `LD_PRELOAD` or `PATH` changes what the task's program does, and a maker gives one also when it holds `/sys/realm` and not `/sys/task`.
- A `Bind` sets each variable of its `env` and leaves the others. With `exact`, the realm holds the variables of the call alone.
- `/sys/realm/Show` of a realm that the caller made gives it in its member `env`; `Show` with no realm does not. `/sys/service/List` does not give it.
- The realm's record holds it, and a restore gives it to each task again. A value is not a secret: other processes of the host user can read it.

## A realm's working directory

- A maker gives a realm's working directory in the member `workdir` of `/sys/realm/New` and of `/sys/realm/Bind`: a path in a task's container, such as `/vol/src/ws`.
  A task of the realm starts in it when it gives no `workdir`, also a task that a task of the realm runs with no realm named.
- A task's own `workdir`, a member of `/sys/task/Spawn`, wins, and it is the task's alone: a task that it runs with no realm named does not get it.
- A path is absolute and clean, of at most 1024 bytes, and not below `/tmp`, `/var/tmp`, `/run` or `/dev`, where podman would make a missing directory: these four are tmpfs or mounts of the Runner.
  It need not be in a volume. A call that breaks the rule gets `invalid_argument`.
- A realm below gets none of the realm above: its maker gives its own.
  In a realm with no working directory, a task that gives no `workdir` starts in its image's own working directory.
- A `Bind` without `exact` that gives a `workdir` replaces the old one, and one that gives none leaves it. With `exact`, the realm has the working directory of the call, or none.
- No one makes a working directory that a maker or a task names.
  A `Run` or a `Spawn` whose working directory is in a volume, and is no directory there, gets `invalid_argument`, with a message that names its path, and starts no task.
  In a volume, podman's runtime would make a missing one, owned by root of the container, and the task would start in an empty directory that it may not write.
  A missing working directory on the image's root fails the task at its start, and the task's standard error names the path (`docs/reference/realms.md`, "A realm's working directory").
  A `Run` or a `Spawn` whose working directory, its own or the image's, passes a link of the image gets `invalid_argument`.
  podman makes a missing working directory of an image's own, but for one below `/run/sealab` or below a read-only volume: that one gets `invalid_argument`.
  On a host that mounts the image `sealab`, an image's own working directory below `/run/sealab-bin` gets `invalid_argument` too.
  In a task that has the host's certificates, an image's own working directory below `/run/sealab-certs` gets `invalid_argument` too.
  An image's `WORKDIR` that is no absolute, clean path of at most 1024 bytes without a control character gets `invalid_argument`, unless the task or its realm gives a `workdir`.
- `/sys/realm/Show` of a realm that the caller made gives it in its member `workdir`; `Show` with no realm does not. `/sys/service/List` does not give it.
- The realm's record holds it, and after a restore a task that starts in the realm and gives no `workdir` starts in it.
- It is no wall: a task can change to any directory that it can reach.

## What the maker gave

`Show` of a realm directly below the caller's realm gives, in the member `given` of each entry of `services`, `images`, `networks`, `devices`, `tethers` and `volumes`, what the maker of the realm gave for it, in a form that `New` and `Bind` take again.
For the host, the caller's realm is the root.
`New` and `Bind` of such a realm answer as `Show` does.

- For a service, an image, a network and a device, `given` is the maker's word for the source.
  A realm's record holds a word of the root as `@root:WORD`, and its `given` is `WORD`.
- For an entry of `tethers`, it is the maker's bind `LEFT=SOURCE` that gives the path, whole. Each entry that one bind gives has the same `given`.
- For a volume, it is `SOURCE:NAME:MODE`, with the mode that the maker gave, and `SOURCE/PATH` for a part.
  `mode` is the mode in effect, which is `ro` when the realm above holds the volume read-only.

These have no `given`:

- a served name and an inward bind of the realm;
- each entry of `Show` with no `realm`, so that no task learns a word above its realm;
- an image, a network or a device whose record holds no word that `New` takes, as a record from before the root held words;
- each entry of a realm more than one level below the caller's realm: what its maker gave can say what no other member of `Show` or `List` says to this caller, because two words of the realm between can lead to one source, and `mode` is the mode in effect.
  A task of the realm between reads them in its own `Show`.

`Show` of a realm directly below the caller's realm also gives `sandbox_given`, which is `true` when the realm has the member `sandbox` of its own, and absent otherwise.
`sandbox` of the same answer is `true` also for a realm that a realm above puts under `sandbox` ("A realm under `sandbox`").

`List` and `/sys/service/List` give no `given` and no `sandbox_given`.
`given` grants nothing.

## A change of a realm

`/sys/realm/Bind` changes a realm in place.
It takes the members of `New` that say what a realm holds and how its tasks run: `bind`, `images`, `networks`, `devices`, `tethers`, `volumes`, `env`, `workdir`, `memory_max`, `processes_max`, `cpu_max`, `live_max` and `sandbox`, and the member `exact`.
It takes the member `unbind` too, alone or with `realm`, and "A removal from a realm" gives the rules of such a call.
The realm keeps its id, its name, its place, the volumes that it owns, the realms below it and the records of its tasks.
A change does not end a connection that the Linker handed to a server: the client keeps that server ("What the Linker does").

- The lock of a realm with a secret comes before these rules: a call of a task that it refuses gets `permission_denied` ("A secret on a task").
- A call whose result differs from the realm only in added binds, added words of images, networks and devices and added tethers is taken at any time, and reaches a running task as before, but for a bind that the next point names.
  A path is added when each path that the realm held keeps its text.
  A longer bind of a tether that takes a path from a shorter one adds no path, unless the text is the same.
  So is a call that gives a bind another source by which its path ends at the same server, or the same set, of the same realm: each path below the bind then leads where it led.
  A path that a longer bind of a realm above divides, below the old source or the new one, does not count as the same.
  So is a call that gives a word another source that leads to the same full name of an image, or to the same network or device of the host: a task that runs is not changed, and the next task of an image word runs the image that the root read for the new source.
  So is a call that gives a path of a tether another source with the same text.
  A change of `live_max` is taken at any time too, alone or with such changes: it stops nothing.
  A call that changes nothing is no error.
- A bind whose left side is above or below another left side of the realm changes where a path leads.
  A call that adds one is refused while a task runs or starts in the realm, or in a realm below that reaches the path.
  A realm below reaches the path by a bind of a path at, above or below it, through the binds of each realm between.
  In each of these realms a longer bind takes its paths from a shorter one, so a realm behind such a longer bind does not reach them.
  A realm whose path takes a longer bind that the call puts below a server reaches the path too.
  The refusal and its message are those of the next point.
- Any other call without `unbind` is refused with `invalid_argument` when a task runs or starts in the realm or in a realm below it.
  A task runs when it has not ended, or when it has ended in the Linker and the Runner's stop has not landed. A task starts while its `Run` or `Spawn` is in flight.
  The message names one such task by its id, by its label when it has one, and its realm as the caller writes it, or the daemon that it is a task of by its name. Nothing changes.
  A daemon with no task, as one that waits, does not hold the call, and a call that is taken reaches the next task of a daemon that starts after it.
- A realm below follows. The Linker resolves the binds, the images, the networks, the devices, the tethers and the volumes of the realm, and then of each realm below it, parents first, against the set of its source after the change.
  A realm below whose source would no longer hold the right side of a bind, or that would hold an image, a network, a device or a volume that leads nowhere, a bind of tethers that gives no path or more than 64 rules of tethers, or more parts than a realm holds, refuses the call with `invalid_argument`. The message names the realm below, as the caller writes it, and the reason. Nothing changes.
  The record of a realm below holds its binds, the words of images, networks and devices, the paths of the tethers and the volume names of its source, and is not written.
  The check of a bind reads the binds alone, as a restore needs: a change can break a bind of a realm below ("A realm's services").
  This check refuses nothing for that, and the answer names no such realm.
  The wait for tasks and the lock of a realm with a secret read such a bind when the change puts it below a server.
  A realm below that a `New` is making follows too.
  A realm directly below that is held does not follow. A change that takes away a volume, a word, a tether or a bind that it takes is refused with `invalid_argument`, but for a held realm whose record does not parse or holds the intent to remove, which refuses no change.
  A daemon or a task that is held keeps each word of an image, a network and a device that it names, but for one whose record says that the task ended, or holds the intent to remove, or does not parse, and for a task below a daemon or a task whose record is missing or does not parse.
  A held task keeps each tether that it started with too, with the same exceptions, while its realm gives the path with the text that the task started with.
  A call that changes the text of such a tether, and takes no tether away, is taken, and the held task keeps that path no more.
  A change that takes away such a word or tether is refused with `invalid_argument`, and the message names the daemon or the task and its realm.
  A New is refused with `unavailable`, and makes nothing, when a realm above it, at any depth, or the root changed after New read it, and before the new realm began.
- A `Bind` with no `realm` acts on the caller's own realm, or on the host on the root, and takes only `bind` and `exact`, and on the host `images`, `networks`, `devices` and `tethers` too ("The words of the root", "A realm's tethers").
  A call with `unbind` takes no other member ("A removal from a realm").
  A call from a task that does not hold `/sys/realm` answers `not_found`.
  Such a call waits for no task, so it can break a path that a running task of a realm below uses.
  A call that gives another member answers `invalid_argument`, and the message names the member.
- Each bind of such a `Bind` has the form `/PATH=./REALM/.../NAME2`.
  With no `REALM`, as in `./NAME2`, the last realm is the caller's own.
  The first `REALM` is the name of a realm directly below the caller's realm, and each next one is the name of a realm directly below the one before.
  The path has at most 15 realms, no `..` and no empty part, and it can go on below `NAME2`.
  `NAME2` is a name that a task of the last realm serves now or that a daemon of it serves, also a daemon that is stopped, or the name of a realm directly below it, which is a set.
  A bind of a realm, its own or its maker's, is no source: a path whose way lands on one answers `invalid_argument` ("A realm's services").
  A realm of the path that is not there, or a last realm that serves no `NAME2` and has no realm `NAME2`, answers `not_found`, and the message says which.
  A right side that is not of the form `./REALM/.../NAME2`, or a left side that is no path for a realm to own, answers `invalid_argument`.
- Such a `Bind` without `exact` and without `unbind` only adds.
  A `NAME` that the realm holds in any kind answers `already_exists`: a name that its maker bound, a name that its daemon or task serves, and an inward name, also one with the empty target.
  So does a path that is above or below the left side of any bind of the realm, or of another path of the same call.
  For the root, a path that is `/sys` or `/telemetry`, or that is below one of them, answers `already_exists` too.
  The binds count toward the 128 of the realm, and a call that passes them answers `invalid_argument`.
  The root's two binds to the realm `sys` do not count toward them.
- With `exact`, such a `Bind` gives the realm the inward names of the call alone, and takes away no name of another kind.
  On the host it gives the root the words and the tethers of the call alone too, so a call that gives only `bind` and `exact` takes each word and each tether away, and is refused while a realm holds a word or a bind of tethers would give nothing.
  A name that the call gives as the realm holds it stays, whether or not a daemon or a task serves its target now, and one that it gives with another target is bound to that target, which is checked as for a new name.
  An inward name of a realm with the empty target stays; one in a held record of the root goes.
  In a realm, a call that would take away a name that a realm directly below holds, or the last bind below a path that such a realm holds, answers `invalid_argument`, and nothing changes.
  A call that moves a bind is taken also when a path of a realm below then leads nowhere.
  A name of the root moves or goes also when a realm holds it: that realm keeps the name, which then answers `unavailable` until the root binds it again.
- Such a `Bind` checks each source and writes `own` of the realm's record under one lock, as a maker's `Bind` writes its record, so a removal of the realm below or of its daemon, or the end of its task, comes wholly before or wholly after it.
  Each task of the realm holds the name at once, and a realm below holds it only when its maker lends it.
  The name stays when a realm of its path or the daemon is removed, or the task ends: the path holds by its names.
  The name answers `unavailable` until realms of those names are there again and a daemon or a task of the last one serves `NAME2`.
  A restore keeps it.
- A `Bind` that names a realm takes a bind with a local right side too, with the path read in the realm that it names.
  It gives that realm the inward name that a task of the realm would give it with no `realm`, under the same checks, and in the same step as the rest of the call.
  The realm needs no `/sys/realm` for it.
  The one exception is a left side that the maker bound to a local path: its local right side is read from the maker.
  `New` reads a local right side from the maker, because a new realm has no realm below it.
- A `Bind` that names a realm never replaces a name that a daemon or a task of the realm serves, with `exact` or without, and replaces an inward name only with `exact` and another `REALM/.../NAME2`.
  Any other name on its left that is one of them gets `already_exists`, and nothing changes.
  A left side that is above or below a realm's own bind gets `already_exists` too.
  A call with `exact` may give an inward name as the realm holds it, whether or not its target is there now.
- A `Bind` that names a realm, with `exact`, drops an inward name that it does not give only when its path leads to no name that its last realm serves now and to no realm, and no realm directly below holds the name.
  An inward name with the empty target is dropped only when no daemon or task of the realm serves the name and no realm directly below holds it.
  Otherwise the inward name stays, so an `exact` that changes only a limit keeps each inward name that a realm below holds.
- A call that changes `memory_max`, `processes_max` or `cpu_max` sets it on the realm's slice, through the Runner's `Limit`, before the Linker writes the record. The Linker then checks the change again, from the record as it is then.
  When the Runner refuses, when the second check refuses or finds other limits, or when the record cannot be written, the Linker sets the limits of the record on the slice again, and answers the Runner's error, the refusal, `unavailable` when the second check finds other limits, or `internal`.
  When it cannot set them again, the slice holds the new limits and the record the old ones, and the log says so.
  A Linker that ends before the record is written leaves them so too.
  A restore calls `Limit` with the limits of the record for each realm that the Runner lists.
  A `Limit` that fails there is logged, and the realm is restored.
  While one such call is at work, from the Runner's `Limit` to its answer, another call that changes one of these three limits of the same realm answers `unavailable`, and nothing changes.
  A call that changes none of the three is taken meanwhile.
- A `Bind` is recorded before it answers. One that cannot be recorded answers `internal`, and nothing changes.
  Once a `Bind` is recorded, it answers with no error, and a protocol or a task that cannot be read then is not in the answer; for a `Bind` with no `realm`, neither are the names and the volumes that cannot be listed then.

## A removal from a realm

The member `unbind` of `/sys/realm/Bind` takes away what it names, and nothing else.
It is an object with the members `bind`, `images`, `networks`, `devices` and `tethers`, each a list of keys.
It stands alone in its call, with `realm` or without: another member, `exact` included, gets `invalid_argument`, and so does an `unbind` that names nothing.
A removal does not end a connection that the Linker handed to a server: the client keeps that server ("What the Linker does").

- A key of `bind` is the left side of a bind of the realm's maker or of an inward name, as `Show` gives it.
  A key of `tethers` is the left side of a bind of tethers, or with no `realm` on the host the path of a tether of the root.
  A key of the other members is a word.
- A name or a path that the realm has only through a shorter bind is no key of its own.
- A key that the realm does not hold gets `not_found`.
  The message names each such key, and the left side of a shorter bind: for a bind, the one that is above it, and for a tether, the one that gives the realm a tether at the path or below it.
- The call takes all that it names or nothing.
  What it does not name stays in the record as it was.
- A tether goes whole.
  No call takes one rule out of it: a `Bind` with the new text does that.
- A name that a daemon or a task of the realm serves is no bind, and gets `invalid_argument`.
- With `realm`, an inward name goes by the rules of a bind of the maker, also when its path leads to a served name or to a realm.
  An inward name with the empty target stays while a daemon or a task of the realm serves the name, and its key gets `invalid_argument`.
- With no `realm`, the call follows the rules of a `Bind` with `exact`.
  An inward name of a realm with the empty target stays, and its key gets `invalid_argument`; one in a held record of the root goes.
  In a realm it takes only inward names of the realm, and on the host also the words, the tethers and the inward names of the root.
  It gives no right that a `Bind` with `exact` does not give.
- A realm directly below that would lose what it holds refuses the call with `invalid_argument`, but a name of the root goes also while a realm holds it.
  The message names each such realm and each left side or word to take away there first.
  A bind that a held realm needs refuses the call, and the message names the path and not the realm.
  A word or a tether that such a realm needs refuses the call too, and the message names the realm, by its id when the name in its record does not have the form of a name.
  A held realm whose record does not parse refuses no call.
  A held realm whose record holds the intent to remove refuses no call either: the operator asked for its removal.
  A held daemon or task keeps the words that it names, and a held task the tethers that it started with, as "A change of a realm" says.
- The other rules of a change of a realm hold too: a realm at any depth below whose source would no longer hold the right side of a bind, and more than 64 rules of tethers in a realm, refuse the call.
  A realm below whose source still holds a path above that right side refuses nothing: its bind can then lead nowhere ("A change of a realm").
  The volume service without the realm service refuses it for the realm that the call names.

The call is refused with `invalid_argument` while something uses what it takes away, and the message names one user.

- A word is used by a daemon, in any state, and by a task that runs or starts, in the realm or below it, whose word leads through it.
  A task that runs and gives the word at a later `Run` or `Spawn` gets `not_found`.
- A tether is used by a task that runs or starts when a path of the task's record is gone from the task's realm after the call, or leads to another text.
  The comparison is of paths and texts, and not of rules.
  A start with no network that has not read its tethers has each tether of its realm.
  A daemon hinders the call only through a task.
  The answer names each daemon, running or not, whose start names no network and whose next task has fewer tethers, or a tether with another text.
- With `realm`, a bind is used while a task runs or starts in the realm or in a realm below that reaches the path.
  With no `realm`, a name does not wait, as for `exact`.

A removal can add to a realm: a longer bind that goes uncovers a shorter one, which can give a path another text, or more rules.
The answer has the member `unbound` when the removal does what the record does not show.
`uncovered` gives each path of a bind that went and that a shorter bind gives now, with `name` and `to`.
`daemons` gives each daemon whose start names no network and whose next task has fewer tethers, or a tether with another text, with `daemon` and `realm`.
A removal asks the Runner nothing.

## The caps

- The Linker caps the live realms and tasks: the realms, the daemons, the tasks that are starting or running, the starts in flight, and what a removal or a stop holds until it lands, an ended task's removal included.
  A `New`, a `NewDaemon`, a `Run` or a `Spawn` that would pass the cap gets `unavailable`, and so does one that would pass the cap on starts in flight.
- The caps are the host's, and the cap on live realms and tasks is the bound of the root.
  A realm can have a bound of its own on the live realms and tasks below it: `live_max` ("A realm's limits").
  By default the caps are 128 live realms and tasks and 8 starts in flight, and `sealab linker` takes `--max-realms` and `--max-starts` for other values.
  A realm with no bound on its path can use them all, so a refusal tells a caller about load outside its scope.
- An ended task that stays counts toward its own bound ("A task's end").
- The Linker bounds the rate of the requests of the tasks of one realm together, with a token bucket that holds 10,000 turns, is full at first, and gains 1,000 turns a second.
  Each request on the socket of a task takes one turn: an ask, also one that the Linker then refuses, and a call on a connection to a name that the Linker serves itself.
  A call on a connection that the Linker handed to a server takes no turn, because no Linker sees it.
  A request above the bound waits until its turn, and is not refused.
  A request that waits is an open request of its socket ("The socket").
  A request above the bound of open requests of a socket is refused at once and waits for no turn, so the bound on the rate does not slow these refusals.
  Such a request takes a turn when one is there for it.
  A request whose client goes away while it waits ends with no answer and takes no turn, and the Linker writes no line for it.
  Go's server does not see that a client of HTTP/1.1 went away while the call's body is unread.
  Such a call behind other waiting requests ends only when it is next to take a turn.
  A realm below has a bucket of its own, and its requests take no turn of a realm above.
  A request on the host's socket takes no turn.

## What a realm can learn about names

A task whose realm holds `/sys/service` learns the paths that its realm reaches from `List`, and what a set holds from `Describe`.
A task whose realm lacks it learns from the answer to an ask alone whether the realm holds a path.
A task that holds `/sys/realm` also learns its binds from `/sys/realm/Show` with no realm.
A maker learns the binds of a realm that it made, from `/sys/realm/Show` and `List`, each with the maker's own path that it leads to as `to`.
What the Linker itself writes names no id above the caller's realm, and no name of the root that the caller does not hold under that name, except toward the service or the operator:

- The member `name` of `realm` in `/sys/service/List`, which gives a task the name of its realm from the host down: it learns the name of each realm above its own.
- The attribute `sealab.host_service` of the Linker's span of an ask or of a call of `Spawn`, which a reader of the caller's path gets from `Follow` of the telemetry service, and of the span of an ask also from `Trace`: the root's name of a server.
- The delivery. The Linker gives the server the server's own name, and never the path that the realm holds (see "What the Linker does").
- The member `service` of each description, and of each entry of a set, that `/sys/service` gives. The Linker sets it to the path that the task holds.
- The answers of `/sys/realm` and `/sys/task`, and the Linker's own errors.
  `/sys/realm/Explain` follows a path as far as the caller's own names go.
  It stops at a bind of the caller's maker with `above`, and gives the left side alone, which the caller holds.
  It names each realm from the caller's realm down.
- The Linker's log. Its lines `connection` and `call` have `host_service`, and no realm can read the log.

A set that a maker lends shows the realm each name below it, now and later: the name of each realm on the way down to a daemon or to a task that serves, and each name that a daemon or a task serves.

A server learns the ids of the caller's path below the lowest realm that holds both, and no name ("A call into a served name").
A server also gets the parts of a right side that goes on below it, and can say them in an answer.
The Linker itself gives them to a maker alone: a task's `Explain` stops at its maker's bind with `above`.

Everything else of a service reaches the task as the service wrote it: the prose and the schemas of its description pass the Linker unchanged, and the answers of its calls pass no Linker.
The member `service` of the description that a service gives to `GET /` on its own connection is the service's own name.
A server that names itself there tells the task that name, and the Linker cannot stop it.

## A realm's maker

- The maker of a realm that the host makes is the host.
- A realm that a task makes belongs to the realm that the task is in, and not to the task. A task in `outer` that makes `nest` makes `outer/nest`: it is directly below `outer`, its source is `outer`, and it stays when the task ends. It goes when it is removed, or when `outer` is removed.
- A realm below another has the makers of the realm above it: the maker of `outer` acts on `outer/nest`, and so does every caller that acts on `outer`.
- Inside a realm, every task of that realm that holds `/sys/realm` is a maker of each realm below that realm, whichever task made it. To such a task, the realms that it made are the realms below the realm that it is in, named from that realm down: `nest`, `nest/deeper`. The host names the same realms from the root: `outer/nest`.
- Through `/sys/realm`, a task changes its own realm only in its inward binds ("A change of a realm").
- A task that does not hold `/sys/realm` makes, sees and changes no realm, also through `/sys/task`. A `Bind` of `/sys/realm` into its realm gives it the realms below its realm at its next call.
- A task of `outer` reaches no service that `outer` does not hold, acts on no realm beside `outer`, and learns no id above `outer`.
  It changes `outer` itself only in its inward binds, and through `/sys/volume` in the volumes that `outer` owns. What an answer names below `outer` it names from `outer` down, and each `to` is a path that `outer` holds.
- No realm is below a task.
- The rule on depth reads the realm that a task is in: a realm that a task makes is one level below that realm, however deep the task is below it.

## A task

A task is a program in a container with a read-only root and `/tmp` to write in, and with no device but those that its start names ("A realm's devices").
It has the network that its start names ("A realm's networks").
A task whose start names none has the realm's tethers, and has no network when the realm holds none ("A realm's tethers").
The root of a task with a device other than `/dev/kvm` is not read-only.
It runs in a realm and holds the realm's services, under the same paths. A task cannot narrow or rename them: a task that must hold less runs in a realm that holds less.
Each task has a scope of its own on the Runner's tree, directly below the realm or the task that it runs under. The task's socket is the socket of that scope.

### Where a task runs

- `/sys/task/Spawn` with `realm` runs the task in a realm that the caller made. The task belongs to that realm, whoever ran it: it holds the realm's services, the realm's limits bind it, and it does not end when the caller ends.
  Every maker of the realm stops and removes it.
- With no `realm`, a caller that is a task runs the new task in the realm that the caller is in: the new task is directly below the caller, holds the caller's services as the caller holds them now, and ends when the caller ends.
  Only the caller names it in `Stop` and `Remove`.
  A stop or a removal of the caller, or of a realm above, also ends or removes it.
- The host names a realm always. A `Spawn` of the host with no `realm` gets `invalid_argument`.
- A task's image is a word of the realm's images, whose full name the host already holds ("A realm's images").
  The host never pulls the image.
  An image id and an image name with a transport prefix, such as `oci-archive:` or `dir:`, are refused as the source of an image.
- Every task in the caller's scope can be read: its own tasks, the tasks in the realms that it made, and every task below them.
  Two tasks directly in one realm see neither each other nor each other's tasks; when they hold `/sys/realm`, they share the realms below that realm and the tasks in those.
- The tasks that a task ran with no realm named end with it: see "A task's end".

### A task that serves

A task that starts with `serve` serves names, as a task of a daemon does.

- `Run` and `Spawn` take `serve`, a list of names, and `local`, with the rules of `serve` and `local` of `NewDaemon` ("A daemon").
- Only a call that names a realm takes `serve`, so the caller is the maker of that realm.
  A call with `serve` and no `realm` gets `invalid_argument`, so no task puts a server under a name that the tasks beside it call.
  A task that a daemon starts serves the daemon's names, and has none of its own.
- A start is refused with `already_exists`, and starts nothing, when a name of the list is taken: a name that its maker bound, a name that a bind of the realm is below, an inward name that has a target, a name that a daemon of the realm serves, or a name that another task of the realm serves.
  With `local`, only the last two refuse.
  `NewDaemon` is refused in the same way for a name that a task of the realm serves.
  Two live tasks never serve one name, also when two starts come at once.
- Without `local`, the names count toward the 128 binds of the realm ("A realm's services").
- Without `local`, the realm binds `/NAME=./NAME` for each name from the moment that the start is accepted until the task has ended or a stop of it is accepted.
  Every task of the realm can call it, and the realm lends it to a realm below.
  With `local`, the Linker makes no bind, as for a daemon: a call reaches the name by a bind of the local path `./NAME`.
  A call of it reaches the task's socket ("The socket", "A call into a served name"), and answers `unavailable` before the task binds it.
  A start that fails takes the name away.
  A name that a realm directly below holds stays: the Linker writes the empty target for it into the realm's record, as after the task has ended.
- When the task has ended, or when a stop of it is accepted, the name goes, but for a name that a realm directly below holds: the Linker writes the empty target for it into the realm's record, as for `RemoveDaemon`.
  A later task or daemon that serves the name serves it again.
  An ended task serves no name, though its record stays.
- A task that serves and outlives a restart of the Linker keeps its names.
  A task that is held keeps its names in its realm, as a held daemon does.

### A task's states

A task is in one of five states.

| State | Meaning |
| --- | --- |
| `starting` | The task's container is being made. A task is starting from the moment that `Run` or `Spawn` accepts it. |
| `running` | The container exists. |
| `exited` | The task ended with status 0. |
| `failed` | The task ended with another status, could not start, or lost the program that carried its streams. A part of a volume that is no directory of its volume when the start opens it fails the task with status 3, a `/dev/kvm` that is not there or that the account cannot open with status 4, and a `runsc` that the host cannot run, an image `sealab` that podman does not mount, a mount of that image that the start cannot mark, or a part of a volume that the start cannot bind, for a task under `sandbox` with status 5. |
| `stopped` | A stop ended the task while it was starting or running: a `Stop` of the task itself or of a task above it, or the removal of its realm. A task that the host lost, as at a reboot, is `stopped` too. |

The states name nothing of the backend that runs a task.

A task whose start fails between the making of its realm and the making of its container, when the Runner cannot undo the start or stops in that gap, reads `failed` with the reason `tether` and no exit status.
The Linker removes such a task when its `Spawn` fails, so a caller sees it only when the Linker stops before it records that removal.

### A task's end

- A task that ends stays, with its state, its exit status, the reason of its end and what it printed, until it is removed, until its realm is removed, or until a bound drops it.
- Its socket and its directory go at its end, and it can make and run nothing more.
- Each task that it ran with no realm named ends with it, as `stopped` when it still ran, and stays.
- A realm that it made, and a task that it ran in a named realm, stay: each belongs to its realm, and not to the task.
- The exit status is always shown when the task has one: 0 for `exited`; the task's own status for `failed`, such as 137 when the kernel killed it at the memory limit; and for `stopped` the status with which it ended. A stop sends SIGTERM, and SIGKILL 10 seconds later, so that status is 143 or another of the task's own when the task ended on SIGTERM, and 137 when SIGKILL ended it. An image that names a `STOPSIGNAL` gets that signal in place of SIGTERM (`docs/reference/images.md`, "What runs").
  A task that a stop ended before it ran, and a task that a signal ended with no status, have none.
- The reason of an end is `self` when the task ended by itself, `stopped` when a stop ended it, `tether` when the program that carried the task's streams failed or never ran, or when the network of the task ended while it ran, and `lost` when the host no longer holds the task ("A reboot"). The first of the Runner's event of the end and an answer about the task decides the state, the status and the reason, and none of them changes after, until the Runner loses the task: see "A reboot".
- A task is one unit, attached or detached, with tethers or with none, whose main process is `sealab-tether` in the place of podman's monitor: it carries both streams, holds the task's network when the task has tethers, and ends with the task's status after the last byte.
  So the task has ended only when both of its files hold all that the host keeps of them.
  An attached task whose caller has not taken the last bytes is `running` until it has, or until its call is cut.
  Its standard error, the task's log, also holds what podman says when it cannot start the task, and what `sealab-tether` says.
  When that program is killed or fails, the task is `failed` with the reason `tether`, has no exit status, and can lack the last bytes of each stream.
  It fails so at the task's end when a write of the result failed, as on a full disk: the result is cut, and the task's own status would say nothing of that.
  The same holds when the network of a task ends while the task runs, and the task's log then says so.
  A network that does not start fails the start of the task, with the reason `self`.
- A realm holds at most 64 ended tasks. When one more of its tasks ends, the ended task of that realm that ended first is removed. A task's own scope counts as a realm here: it holds the tasks that the task ran with no realm named.
- The host holds at most 512 ended tasks in all. When one more task ends, the ended task of the host that ended first is removed, in whatever realm it is. A `Spawn` is not refused for this bound.
- An ended task that stays does not count toward the cap on live realms and tasks. Its removal counts toward the cap from the moment that it begins until the Runner confirms it.
- A task prints into two pipes of its `sealab-tether`, which does not wait for the Runner and keeps each bound while the Runner is down.
- The Runner reads and follows that one form of a task, and has no rule of its own for a task of an earlier form.
  A removal of a realm stops and removes each unit below the realm.

### What a caller reads after a task's end

- `/sys/task/Show` and `Wait` give the state, the exit status, the reason, and the counts of the bytes that the Runner keeps and drops of `stdout`; `List` gives the first three and the counts for each task of a tree; `Output` gives what the task printed.
  `Output` of `stdout` gives the bytes exactly as the task printed them: they need not be text and need not end with a newline.
- `Show`, `Wait` and `List` give the same end, which is decided once.
- `Show`, `Wait` and `List` give `started_at` and `ended_at` as RFC 3339 text.
  `started_at` is when the Linker accepted the task, and a task that an earlier Linker recorded has none.
  `ended_at` is when the Linker learned that the task ended, or when a stop of it began, and it is absent while the task is starting or running.
  It can be absent for a moment after the state says the end.
  A task that the Linker finds ended when it restarts gets the time of that restart.
- `Show` gives `args`, `env` and `workdir` as the task's `Run` or `Spawn` gave them, without the realm's `env` and `workdir`.
  `List` and `Wait` do not give them.
  `Show` omits each one that the start did not give, and each one of a task that an earlier Linker recorded.
- `Show` gives in `serve` the names that the task's `Run` or `Spawn` gave, and `local` when they are local, also for a task that ended ("A task that serves").
- After removal, `Show`, `Wait` and `Output` answer `not_found` for the task, and `List` omits it.
- A task has two streams, and the Runner keeps each apart: no order between them is kept.
  `Output` takes the member `stream`, `stdout`, `stderr` or `tether`, and `stdout` when it is absent.
  Any other value is `invalid_argument`, an empty string and `null` too.
  The stream `tether` is not one that the task writes: it holds the facts of the task's tethers, one line for each opening and each refusal.
  `Output` of `tether` takes `lines` and `follow` as `stderr` does, takes no `from`, has no header `Output-Dropped`, and has the same readers.
  It is empty for a task that had no tether.
- `Show` gives in `tethers` what the task started with ("A realm's tethers").
- The Runner keeps at most 1 MiB of `stdout` by default, and an answer of `stderr` without `follow` holds at most as much; the host can set another limit with `sealab runner --output-limit BYTES`.
  `stdout` is the task's result: the Runner keeps its first bytes, and drops and counts the bytes after them, so that a result is whole or known to be cut.
  `stderr` is the task's log: the task's `sealab-tether` writes it to a file of the host, and the file keeps the last 16 MiB.
  It runs in the slice of the task's realm, so its work counts toward the limits of the realm.
  The host keeps at most 1 GiB of `stdout`, whatever limit it sets.
  `Output` of `stderr` gives the end of the log: its last bytes, as the task wrote them, at most the limit.
  When bytes of the log lie before them, the answer starts at the first line that begins among them, and a line longer than the limit shows its end.
  Nothing tells a caller how many bytes of a log the host no longer keeps.
  A removal of the task removes its log.
- The counts are two members, each a number of bytes: `output_kept` and `output_dropped` for `stdout`.
  For `stdout`, `output_dropped` above 0 says that the result is cut.
  A task with the reason `lost` gives 0 for both counts, and its result is gone.
- `List` and `Show` with `usage` true give two more members of each task that is running: `memory_bytes`, the resident memory of its processes now, in bytes, and `cpu_usec`, the processor time that it has used since it started, in microseconds.
  `memory_bytes` is the processes' own pages and the pages of files that they map.
  It leaves out the cache of files, which the kernel takes back when it needs the memory and which stays with a realm after its tasks end.
  A memory limit counts that cache too, and the files of a task's `/tmp` and the kernel's own memory, so a realm can reach its limit with a lower `memory_bytes`.
  The host reads them for that call, two files of the cgroup tree for each running task, so a caller that does not show them leaves `usage` out.
  `List` and `Show` of `/sys/task` without `usage`, and `Wait`, give neither.
  The kernel counts both for the task alone, without the tasks below it, and two reads of `cpu_usec` make a rate.
  For a task under `sandbox`, both count the processes of the sandbox too ("A realm under `sandbox`").
  `List` of `/sys/realm`, and `Show` of it with `realm`, take `usage` too, and give each realm that the caller made the same two members, read from the realm's slice: the realm with every task and realm below it, together, with `cpu_usec` counted from the time the realm was made.
  A realm's `cpu_usec` keeps the processor time of its tasks that ended, and its `memory_bytes` is that of the processes that run now, so it is near 0 for a realm with no running task.
  The program that makes the network of a task with tethers runs in the task's unit, so the task's two members count it.
  `Show` of `/sys/realm` gives its tasks neither, and without `realm` it ignores `usage`.
  Each is absent for a task that does not run, and when the host does not give it, with no error: a host whose user manager has no memory controller gives no `memory_bytes`.
  A running task can lack either in any one answer, as when a read is late or the task's unit failed between the list and the read, so a reader that makes a rate expects a gap.
- `Output` with `follow` true is a stream that ends after the task's end.
  It sends the bytes that the Runner keeps when it starts, from the byte that `from` names, and each byte that the task prints after, and not a byte that the Runner dropped.
  For `stdout`, that is no byte at or past the limit: a follow of `stdout` past the limit moves no byte until the task ends.
  For `stderr`, it sends the end of the log, and then each byte that the log gains until the task has ended.
  A follow of `stderr` that falls behind what the file keeps jumps to the first byte that is kept.
  A follow of `stdout` ends after the task ends and the caller receives the remaining kept bytes.
  The log is whole when the task has ended.
  It does not give the exit status: a client asks `Show` or `Wait` after the stream's end.
- `Output` of `stdout` takes `from`, a count of bytes from the start of the stream, counted as the header `Output-Dropped` counts, with `follow` and without it.
  The answer starts at that byte.
  A `from` from the limit to the size gives an empty answer.
  `Output-Dropped` is the position of the answer's first byte, which is `from`, and 0 when `from` is absent.
  A client that resumes asks with `from` at the `Output-Dropped` of its last answer plus the bytes of that answer that it has.
  A `from` beyond the size of the stream is an error `invalid_argument` that says that the output is shorter than the caller's count.
  A caller that had seen more bytes than the stream now holds knows that the task truncated it.
- `Output` of a task that the host lost gives the empty answer for every `from`, with no header `Output-Dropped`.
- `Output` of `stderr` takes no `from`: a `from` above 0 is an error `invalid_argument` that says that `from` counts the bytes of `stdout` alone.
  An answer of `stderr` has no header `Output-Dropped`.
  A client that resumes a cut follow of `stderr` asks again with no `from`, and the answer holds the end of the log again.
- `Output` of `stderr` takes `lines`, a count of lines, 0 when absent: a `lines` above 0 bounds the answer to the last `lines` lines of the log that fit in the limit, and a `lines` of 0 sets no bound on lines.
  A long line comes whole, unless the limit cuts it, and a last line with no newline counts as one.
  A `lines` below 0 is an error `invalid_argument`, and so is a `lines` above 0 for `stdout`, whose message says that `lines` counts the lines of `stderr` and of `tether` alone.
- An exact output is promised for a task that only appends to its output: a follow that sees the file shrink is cut, and a task that truncates and writes again between two looks of the follow is not seen.
- `Output` with `follow` true of a task that the host lost gives the empty answer of `Output`, with a length of 0, and ends at once.

### The call that carries a task

- `/sys/task/Run` runs the same task as `Spawn`: `List`, `Show` and the bounds on ended tasks treat it as they treat a task of `Spawn`.
  Its connection carries the whole life of the task: its input, its output, its log and its status.
- It is an ask alone: a client asks for the path of the task service with the rest `/Run`, and right after the head it sends the start object.
  `Run` is no endpoint of a connection to the task service: a call of it there gets `not_found`.
  `docs/reference/connect.md`, "A task's connection", states the bytes.
- The start object is the object that `Spawn` takes, on one line of JSON that a newline ends, of at most 1 MiB.
- An ask that cannot start the task gets the error that `Spawn` gives, as a refusal, with no header `Task-Id`.
- An ask that starts the task gets the `101` before the task writes a byte, with `Sealab-Wire: frames` and the header `Task-Id`, whose value is the task's id.
  The connection then carries frames both ways ("A stream"): the caller sends frames of kind 5, and receives frames of the kinds 1 to 4.
  The caller can send its frames before it reads the `101`.
- The task's `sealab-tether` holds the connection, and its bytes pass no Linker and no Runner.
  So a restart of the Linker or of the Runner ends no such task.
- The status of the task is the word of its `sealab-tether`: `state`, and `exit_code` when the command ran, and no other member.
  It can come before `Show` and `List` hold the end, and until the Linker holds the end, a `Bind` of the realm is refused as for a task that runs.
  A `Wait` that answers an end says that the Linker holds it.
  A client that wants the rest reads the task by its `Task-Id`.
- The state of a task never gives an error frame: a task that failed ends in a status frame, as a task that exited does.
  No error code stands for a task that failed, because the codes say what a service did, and not what a task did.
- A connection that ends with neither a status nor an error is cut, and says only that the connection broke.
  The task can then be in any state: a client reads the end with `Show` or `Wait` by its `Task-Id`.
- The `sealab-tether` writes each part of a stream to its file before it sends it, so `Show`, `Wait` and `Output` give the output as for a task of `Spawn`, and the limit binds what they give.
  The frames carry every byte that the task prints.
- When a task cannot start after the `101`, such as one whose command is not there or whose network does not start, its reason is in the task's log.
- A task that closes both its streams and runs on keeps its connection until it ends.
- The status frame comes when both streams have ended and the task has ended.
  Until then the task is `running`, also when its processes have ended and the caller has not taken the last bytes.
- The task ends with its connection.
  When the caller closes it, or its side of it, the `sealab-tether` sends the task SIGTERM, and SIGKILL 10 seconds later.
  The task then ends by itself, as `exited` or `failed`, and not as `stopped`.
  A stop can cut the bytes that a slow caller has not taken.
- The connection has no alive frame, and no stillness cuts it.
- A caller on another host reaches the `Run` of this one through a bridge as any other service (`docs/reference/connect.md`, "A bridge").

### Stop and Remove

- `/sys/task/Stop` ends a task that runs, and the tasks that it ran with no realm named, and waits for the ends. Once the stop lands, the task stays as `stopped`; until then `Show`, `List` and `Wait` give the state that the Runner holds.
  A task that had ended keeps its own end.
  Its socket goes at once.
  When the ends do not land within 15 seconds, the answer is `{"done":false}`: the stop is accepted, it goes on, and `Wait` tells when the task has ended.
  When the Runner finds no starting or running task below an ended task, `Stop` answers at once with `done` true.
  Otherwise it stops the tasks below that are starting or running and waits for them to end.
  If the Linker cannot confirm that the task and every task below it have ended, `done` is `false`.
- `/sys/task/Remove` clears a task that ended, with what it printed and the tasks below it.
  A task that is starting or running gets `invalid_argument`: stop it first.
  After `Stop` answers `{"done":false}`, `Remove` answers `invalid_argument` only while the task itself is starting or running.
  A task that has ended while a task below it still runs is removed: the removal is recorded first.
  When the stop below does not land in time, `Remove` answers `unavailable`, and the removal goes on.
- `/sys/realm/Remove` stops every task in the realm and in every realm below it, waits, and removes the realms with every ended task. Its answer counts the tasks that it stopped, the ended tasks that it removed, and the realms. When the stops do not land in time, `done` is `false`: the removal goes on. No call reaches the removed realm or its tasks again, and its name is free at once.
- A stop and a removal are recorded before they act. One that cannot be recorded, as on a full disk, answers `internal`, and no record changes.
  A `Stop` of `/sys/task`, a `Remove` of `/sys/realm` and a `StopDaemon` then have the Runner stop the tasks all the same, and the message says that the tasks are stopped, or that the stop has not landed, and that the Linker cannot record it.
  Each task ends for the Linker when the Runner says so, as a task that ended by itself, with the state `stopped`.
  The realm of such a `Remove` stays, with its records and the volumes that it owns: remove it when the Linker can write.
  A daemon in that realm or below it is not stopped, and starts a task again when the Linker can write.
  The daemon of such a `StopDaemon` starts no task while this Linker runs, and a Linker that starts before a stop is recorded starts it again.
  A `Remove` of `/sys/task` and a `RemoveDaemon` that cannot be recorded change nothing.

## A daemon

A daemon is a standing order to run a task.
A task ends once and nothing starts it again.
A daemon starts a task, and when that task has ended, it starts the next.
It is in a realm that the caller made, and it holds what that realm holds, by the same names: the realm's services, volumes, images, networks, devices, environment, working directory and limits.
It has no names and no limits of its own.
A daemon differs from a task in one thing: the Linker starts it again, and so it keeps its names between its tasks.
A daemon that serves names is a server, and each task of it binds a socket for each name ("The socket").
The Linker binds `/NAME=./NAME` in the daemon's realm for each, and with `local` it makes no bind.

- A daemon has an id, a name ("A daemon's name"), an image word of its realm, a network word or none, the words of its devices, and the arguments, the environment and the working directory of its tasks.
  `NewDaemon` takes them, and no call changes them: a daemon with another command is removed and made again.
  A variable of the daemon wins over the realm's variable of the same name, and the daemon's working directory wins over the realm's, as for `Spawn`.
- The daemon is the parent of its tasks.
  Each start is a task as any other, with its own id, trace, output and end, and every endpoint of `/sys/task` that takes a task works on it by its id.
  `Show` of such a task names its daemon in `daemon`, and `List` gives its id in `below`.
  `/sys/task/List` also gives the daemons that the caller reads, in the member `daemons`.
  A task that such a task ran with no realm named ends with it.
- To the Runner, a daemon is a realm with no limit of its own, below the realm that it is in.
  So the use of memory and processor of all its runs is that of its slice, and `ShowDaemon` with `usage` gives it.
  A task that a daemon started is in the realm of the daemon for every rule of this contract.
  Its realm path has the daemon's id before its own.
  The daemon is no realm for a caller: no realm name leads to it, and a task of its realm that holds `/sys/realm` sees it in no list of realms.
- The next task starts when the last one has ended, and the first starts at once when the daemon is made.
  A daemon with `cron` follows its schedule instead (below).
  The Linker never starts a task while the Runner may hold a task of the daemon as running: a task that is starting, a task that has not ended, a task below another task of the daemon, a task whose stop has not landed and a task whose removal has not landed count as running.
- How the last task ended does not matter.
  Status 0, a failure, a `Stop` of the task, a stop from outside of sealab and `lost` are one case.
- The wait before the next start is 1 second after the first run.
  It doubles after each run, to at most 60 seconds, and is 1 second again after a run of 60 seconds or more.
  A start that fails, as for an image that is gone, counts as a run that failed.
  The first start after a start of the Linker has no wait.
  The wait holds no lock and no call.
- A daemon may have a schedule: the member `cron` of `NewDaemon`, an expression of five fields in UTC.
  The member is `invalid_argument` when it is no expression, and the message names the field.
  `ListDaemons` and `ShowDaemon` give it in `cron`.
  While the daemon waits, `next_at` is the next time that the expression matches, or the time of the next try after a start that failed, or the present time when a time was missed or a start is due now.
- The state of a daemon is `starting`, `running` while a task of it runs, `waiting` with `next_at`, the time of the next start, or `stopped`.
  A daemon that is not stopped is `starting` while its task is `starting`, from the moment that the Linker accepts that task.
  `ShowDaemon` and `ListDaemons` give beside it the number of starts, and the end of the last run: its state, its exit status and when the Linker learned it.
  They give in `task` the id of a task of the daemon that is starting or runs, or whose stop has not landed, also when the state is `stopped`.
- `StopDaemon` is final until `StartDaemon`.
  It records the stop first, then ends the daemon's task, and it also stops a daemon that waits.
  A task that runs below a stopped daemon, as after a crash between the record and the stop, is stopped by the Linker, which tries again until the stop has landed.
  A start that began before the record lands first, and the stop ends its task.
  `StartDaemon` ends the stop.
  A daemon with no `cron` then starts a task with no wait, and the answer has the state `starting`.
  A daemon with `cron` starts no task and waits for the first matching time after the call, unless the call gives `now`: it then starts a task with no wait.
  A stop of a daemon that is stopped, and a start of a daemon that is not, change nothing and are no error.
- A daemon serves the names of the member `serve` of `NewDaemon`.
  Each is a served name ("Names"), and a name that starts with `sealab` is a name like any other.
  `serve` with `cron` is refused with `invalid_argument`, as is a name twice in `serve`, a name that is no served name, and a name of more than 84 bytes.
  A name that another daemon or a task of the realm serves is refused with `already_exists`.
  So is a name that the maker bound in the daemon's realm, and an inward name of the realm that has a target.
  A name that a bind of the daemon's realm is below is refused with `already_exists` too, because a server takes each path below its name.
  The names that the maker bound, the inward binds and the binds of served names count together toward the 128 binds of a realm ("A realm's services").
  An inward name with the empty target and the served name of the same spelling are one name, and count once.
  The daemon's record holds the names, `ShowDaemon` and `ListDaemons` give them in `serve`, and the realm binds them from the end of `NewDaemon`.
  A record that holds names and no `local` binds them.
- The member `local` of `NewDaemon` goes with `serve`: without it, `local` is refused with `invalid_argument`.
  With `local`, the Linker makes no bind of the names; a name with the empty target that the realm still holds is a bind to `./NAME`, and reaches the daemon.
  A call reaches any other name by the local path `./NAME`, from a bind.
  Each name has the form that `serve` asks for.
  A name is then taken only when another daemon or a task of the realm serves it: a bind of the realm takes none, and none counts toward the 128.
  `ShowDaemon` and `ListDaemons` give `local`.
- A restore counts the names of every daemon record of a realm, also those of a daemon that is held, so a daemon that is held keeps its names in its realm.
- `RemoveDaemon` stops the daemon's task and removes the daemon with its ended tasks and what they printed, as `/sys/realm/Remove` removes a realm.
  For each name that the daemon served and that a realm directly below its realm holds, the Linker writes the empty target for the name into the realm's record before it removes the daemon's record.
  The name stays, and a call of it answers `unavailable` until a daemon or a task serves it again.
  The bind of any other name that the daemon served goes with it.
  The removal of a daemon with `local` writes nothing into the realm's record.
  A removal of the realm removes the daemons in it and in the realms below it.
- A realm holds at most 64 ended tasks of each daemon, apart from every other daemon and from the tasks that ran directly in the realm.
  A daemon counts toward the cap on live realms and tasks.
- The tasks of a daemon are one level below the tasks of its realm, so `NewDaemon` refuses with `invalid_argument` a daemon whose tasks would break the rule on depth ("The system's services").
- The caller of `NewDaemon`, `ListDaemons`, `ShowDaemon`, `StopDaemon`, `StartDaemon` and `RemoveDaemon` is the maker of the daemon's realm, as for a task that is run in a named realm ("A realm's maker").
  Every other caller gets `not_found`.
- A daemon is recorded before the Runner makes it.
  The record holds what a start needs, whether the daemon is stopped, the number of starts and the end of the last run.
- A daemon with `cron` has no wait: it starts one task at each minute that the expression matches, in UTC, and starts no task when it is made.
  `docs/reference/tasks.md`, "A daemon", gives the form of the expression.
  A time that comes while a task of the daemon runs starts no second task: one task starts at once when the last has ended, however many times passed.
  The end of a task, a failure included, moves no time.
  A start that fails serves no time: the daemon tries again after the wait of 1 to 60 seconds, until a start passes.
  `StartDaemon` ends a stop and starts no task: the daemon waits for the first matching time after the call, and with `now` it starts a task with no wait.
  The record holds the expression and the time from which the next matching time counts, and a daemon that is not stopped and missed a time after a restart of the Linker or a reboot starts one task at once.
- A daemon covers no program that hangs: a task that runs and does nothing is a running task.
  It sends no message to a person when its tasks fail.
  A caller that needs either reads `ShowDaemon`, and `Show` and `Wait` of its task.

## A secret on a task

The host keeps a store of secrets, encrypted on its disk (`docs/reference/volumes.md`, "A secret that the host stores").
A name of a secret is a path of one to 8 parts, at most 256 bytes, such as `sealab/git/main`.
Each part has ASCII letters, digits, `.`, `_` or `-`, does not start with `.`, and has at most 64 bytes.
A name is a secret or a directory of secrets, and never both.

`Run`, `Spawn` and `NewDaemon` take `secrets`, a list of `NAME[=SOURCE]`.
NAME is one part, SOURCE is a secret or a directory, and with no SOURCE it is NAME.
Only the host gives it: a call of a task that holds it gets `permission_denied`.
A start takes at most 16, with at most 64 files and 1 MiB together, and a value has at most 65536 bytes.

- The task has each at `/secrets/NAME`, read-only and in memory.
  A secret is a file of mode 0400, and a directory has mode 0500 with such files.
  The user of the image owns them.
  A task with no `secrets` has no `/secrets` from sealab.
  A working directory at or below `/secrets` gets `invalid_argument`.
- Each start of a daemon reads the values anew.
  A value does not change under a task that runs.
- A record and `Show` have each `NAME=SOURCE`, and never a value.
- The Linker removes the files when the task ends, and at its start those of each task that is gone.
- A start that names a secret gets `not_found` when the store does not hold it, `unavailable` when the host has no store or the store is not open, and `internal` when the secret is damaged.
  Every other start works.

A realm is **locked** while a daemon of it, in any state, has a secret, or a task of it that has one: until the host says that the task ended, or that a stop or a removal of it landed.
A task that has ended for its callers can still run, as when its stop has not landed or when the host's list does not give it, and it locks its realm until then.
The Linker asks the host again for the stop of such a task, but for a task that it holds ("A reboot").
Each realm below a locked realm is locked too.
The host passes the lock.
No task does, not even a task of the locked realm.

A task can look at a locked realm, read output, and stop and remove what is in it.
Each of these calls of a task gets `permission_denied`:

- `Bind` of a locked realm, with `unbind` or without, and with a realm or without;
- `New` of a realm below a locked realm;
- `Run`, `Spawn`, `NewDaemon` and `StartDaemon` in a locked realm;
- `New` of a volume that a locked realm would own;
- `New` or `Bind` of any realm that would lend it a volume that a locked realm has or owns, or a part of it, or a part around it;
- `Bind` of a realm above a locked realm that changes what the locked realm holds, such as an image word, or which image a task of one of its words runs, or that adds, changes or takes away a bind that one of its names, or a path below one, takes on the way up, or that puts such a bind below a server, or that takes it out of `sandbox` or puts it under it.

A held realm ("A reboot") can have a secret in it or below it: a daemon, or a task that the host does not say ended.
While such a realm is held, each of these calls of a task gets `permission_denied`:

- `New` or `Bind` of any realm that would lend it a volume that the held realm has or owns, or a part of it, or a part around it;
- `Bind` of a realm above the held realm, with `unbind` or without, and with a realm or without, whatever it changes;
- `New` of a realm with the name of the held realm, beside it.

A volume that the realms above no longer give to a held realm is not among those that it has.
A record that does not parse names no volume and no secret, so it locks nothing.
What is below such a record locks no realm above it.

A held daemon or task that has a secret, and that is in a realm that is not held, locks that realm.

The lock of what is held ends in these ways:

- the host says that the held task ended;
- the removal that a later check starts below the realm that it holds lands;
- the removal of a realm above it lands, unless the host places it, or a record between the two, elsewhere;
- the operator repairs the record or removes it, and starts the Linker again.

After the removal of a realm above a held realm that the host places elsewhere, and a start of the Linker, the record of the removed realm is gone: the held realm then locks no volume that it had through that realm, and no `Bind` of a realm that was above it.
Its daemon's record still holds the secret, and its container can still run with it.
The operator then stops that task in the Runner, or removes the record, before any other change.

A realm that held a volume before the secret came keeps it, and can be bound again with the same volume.
What a task made in the realm before the secret came stays: a daemon, a task, a realm below, a variable or an image word.
Give a secret to a daemon in a realm that the host made, or that the host examined.
A daemon that a task makes in another place has no secret.
A task above can put its own server in the place of a daemon, for a name that a bind of its own leads to, so the lock protects the value and not what a caller of the name reaches.

The calls of the store are on the host's socket alone, at `/sealab.secret`.
No set holds that path, and no bind leads to it, so no realm can be given them.

## A reboot

- A realm's record is on the disk, and it is what is true.
  After a reboot of the host, each realm whose record restores comes back with its id, its name, its services, its limits, its images, its networks, its devices, its tethers, its volumes, the volumes that it owns, its environment and its working directory.
  No task of it runs: each task comes back ended, as the last item says.
  A loss of power soon after the write of a record that did not sync can bring back the record before it, and the realm is then as that record says (`docs/reference/tasks.md`, "A reboot").
- A realm ends by `/sys/realm/Remove`, or with the realm above it.
  While the Linker runs, it also ends when the host says that it cannot exist, when the Runner lists its id as a task, or when a later check holds a realm above it. No other error of the host retires a realm; a `Spawn` in a realm whose slice is gone makes it again. A realm that the host says cannot exist is held at a restart, and goes while the Linker runs.
- A start removes a realm or a task that has a record only when its record, or a record above it, states the removal, or when a bound on ended tasks drops it.
  A start that finds a record, of a realm or of the root, and holds none also removes, in the Runner, what no record names; a start that finds no record at all removes nothing there.
  A record that the Linker cannot restore is held, with what is below it. An error of I/O fails the start.
  A start that fails so removes nothing that no record states the removal of, but a removal that a record states can land before the error.
- A removal that a restart or a reboot cut short is finished after it, with the volumes that the realm owns, and the realm does not come back.
- If a restart or a reboot cuts a `New` short before the Linker records that the realm is made, the `New` makes no realm: the next start removes what it made.
  If it cuts the `New` short after that record and before the answer, the realm stays, and `List` shows it by its name.
- A daemon persists with its realm, with its stop in force or not.
  After a restart of the Linker, a daemon whose task still runs keeps that task and starts no other, unless the daemon's own directory holds a directory `serve` ("The socket").
  After a reboot, or when its task ended while the Linker was away, the daemon starts the next task once, with no wait.
  A daemon with `cron` does so only when it missed a time.
- A task does not persist. A task that the host no longer holds, as after a reboot, ends and stays as an ended task stays ("A task's end"): `Show`, `Wait` and `List` give it `stopped`, with the reason `lost` and no exit status, and `Output` gives an empty answer. Nothing starts it again. A task that ended before the reboot is `lost` too: its state, its status and what it printed were the host's.

## The names of services

A convention says where sealab's tools look for a service by default, and where a person looks.
Nothing enforces it.
The Linker gives a name no right and no meaning for its prefix.
A maker binds any service at any path, but for the paths that the root holds for the system ("The system's paths").
A variable that names another path, such as `SEALAB_PROXY_ANTHROPIC_SERVICE`, still names it.
Discovery by protocol stays as it is.

| A path | What it names |
| --- | --- |
| `/s/JOB` | A job that a client depends on, which a bind leads to whoever does it: `/s/messages`, `/s/responses`, `/s/agy`, `/s/tinker`, `/s/git`, `/s/items`, `/s/telemetry`. |
| `/sys/...` | sealab itself: `/sys/task`, `/sys/realm`, `/sys/service`, `/sys/volume`, `/sys/version`, `/sys/telemetry/read`. `/sys/telemetry/write` is the source that `/s/telemetry` leads to. |
| Any other path | The project's own, such as `/bsky/read` or `/ci/gate`. |

The name of a vendor or of an engine belongs in the source, such as `/svc/ant/anthropic`, and not in the name that a client's realm holds.

### Parents and the realm of the work

- A parent realm arranges names to hand out, at any path that suits it, such as `/svc/ant/anthropic`.
- In the realm where the work runs, `/s/JOB` is what its clients use.
  The bind is the configuration, such as `--bind /s/messages=/svc/inkspren/inkspren` or `--bind /s/telemetry=/sys/telemetry/write`.
- A name below `/sys` or `/svc` does not say that a client uses the service.
  `/s/telemetry` does: sealab's servers send their spans there.
- All clients of one realm use the same names.
  No path is for agents alone or for services alone: each program of a task can ask for each name of its realm, so such a path would look like a wall and be none.
  Work that needs another target runs in another realm, or sets the variable of its client.
  Telemetry has no such variable.
- Of two services of one job in one realm, one is `/s/JOB`, and the other has a name that the project chooses.
  With `--bind /s/messages=/svc/ant/anthropic --bind /draft/messages=/svc/inkspren/inkspren`, a client uses the first, and one with `SEALAB_PROXY_ANTHROPIC_SERVICE=/draft/messages` the second.

## The system's paths

The realm `sys` holds the names of the system, and the root holds them at these paths:

| The path | The service |
| --- | --- |
| `/sys/realm` | The realm service of the Linker. |
| `/sys/service` | The service that lists and describes what a realm holds. |
| `/sys/task` | The task service of the Linker. |
| `/sys/version` | The version service of the Linker. |
| `/sys/volume` | The volume service of the Linker. |
| `/sys/telemetry/write` | The intake of telemetry, the third unit of the system. |
| `/sys/telemetry/read` | The read half of telemetry. |

The root also holds the two of telemetry at `/telemetry/write` and `/telemetry/read`.

### The realm `sys`

The Linker makes the realm `sys` directly below the root at each start, and owns it.
Each name in it is served by a unit of the system, outside any realm: the Linker serves `realm`, `service`, `task`, `version` and `volume` itself, and the unit of telemetry serves `telemetry/write` and `telemetry/read`.

- `sys` lends outward only.
  Nothing binds into it, makes a realm or a task in it, or changes it.
  Each call that gives `sys`, or a path below it, as the name of a realm gets `invalid_argument`, for the root too.
  A realm `sys` below another realm is a realm like any other.
- `sys` has no record and no slice, `List` of `/sys/realm` does not list it, and `Explain` names it as the realm of a server.
  A start holds a record of another realm with the name `sys` directly below the root, as it holds each record that it cannot restore.
- The root holds the binds `/sys=./sys` and `/telemetry=./sys/telemetry`, and its record holds neither.
  A `Bind` of the root whose left side is one of the two, or is below one, is refused with `already_exists`, and a `Bind` that takes one away with `invalid_argument`.
  The Linker does not start with a record of the root that holds such a bind.
  The root may bind another path to a name of `sys`, such as `/t=./sys/task`.
- The Linker reaches telemetry at the socket that its flag `--telemetry` names, by a delivery of `sealab.olix0r.net/connect/v1` as it reaches each server.
  One socket serves both names, and `CONNECT` says which.
  With no such flag, `sys` holds no name of telemetry, the root has no bind `/telemetry`, and the Linker sends no span.
  While nothing answers at the socket, an ask of the two names gets `unavailable`, and the Linker drops its spans and counts them in its log.

The rules of the paths:

- `/sys` and `/telemetry` are sets of the root.
  `Describe` of `/sys` from the host lists `realm`, `service`, `task`, `telemetry`, `version` and `volume`.
- A realm lends the paths as it lends any path.
  `--bind /sys` lends the set, `--bind /sys/task` lends one service, `--bind /t=/sys/task` lends it under another path, and a bind of a set that holds one of them lends it below that set.
  A realm that holds the set `/sys` holds `/sys/version`, `/sys/telemetry/write` and `/sys/telemetry/read` with it, also a realm that was made before the root held those paths.
  A realm that holds single paths holds what it binds.
- No right comes from the spelling of a path.
  A check for a service of the system's asks whether a path of the caller leads to that service of the root, through the binds of each realm above.
  A realm that holds `/t=/sys/realm` makes realms, and a realm whose `/sys/realm` leads to another server does not.
- A realm that holds `/sys/task` alone makes no realm.
- For each service, the Linker keeps at most 256 paths of one realm that lead to it.
  They are the first 256 in sorted order.
  A path beyond them still calls the service, and a check does not count it: a realm below that holds the service through such a path alone fails the check.
- A realm may serve the name `sys`.
  Its `/sys` is then what it serves.
  A maker's bind of `/sys` and the realm's own served name `sys` meet, and the later of the two is refused with `already_exists`.
- The prefix and the spelling of a name give it no meaning: `sealab.task` is a name like any other, in a bind, in a served name and in a volume name.

### A record from before

An earlier Linker read five names as paths of the system, and a record that it wrote can hold one:

| The name | The path |
| --- | --- |
| `sealab.realm` | `/sys/realm` |
| `sealab.task` | `/sys/task` |
| `sealab.volume` | `/sys/volume` |
| `sealab.telemetry.write` | `/telemetry/write` |
| `sealab.telemetry.read` | `/telemetry/read` |

- At its start, before it restores a realm, the Linker writes in paths each record that holds such a name as a side of a bind or as an inward name.
  It also writes the record of a realm that does not restore.
- Each record that the Linker writes holds `"paths": true`, and the Linker reads no name of such a record as a path.
- A realm whose record binds both such a name and its path to one right side holds one bind, of the path.
  A realm whose record binds such a name, and holds its path with another right side, or a path below or above it, keeps the two apart: the name stays a name, and it leads where it led.
- When a record cannot be written, the start fails with a message that names the record.
  The record of the root is not written: when it holds such an inward name, the start fails, because the name meets a path of the system.

## The system's services

| The command | The call |
| --- | --- |
| `sealab service list`, `describe` | `/sys/service/List`, `Describe` |
| `sealab realm new` | `/sys/realm/New` |
| `sealab realm list`, `show NAME`, `bind`, `remove` | `/sys/realm/List`, `Show`, `Bind`, `Remove` |
| `sealab realm show` with no NAME | `/sys/service/List`, and on the host also `/sys/realm/Show` |
| `sealab realm unbind` | `/sys/realm/Bind`, with `unbind` |
| `sealab realm explain` | `/sys/realm/Explain` |
| `sealab realm apply` | `/sys/service/List`, `/sys/service/Describe` of a path that the realm binds, `/sys/realm/List`, `Show`; with a `FILE`, also `New`, `Bind`, `/sys/task/NewDaemon`, `/sys/volume/New`; with `--replace`, also `/sys/task/RemoveDaemon` |
| `sealab task run` | an ask of `/sys/task/Run` |
| `sealab task run --detach` | `/sys/task/Spawn` |
| `sealab task list`, `show`, `wait`, `output`, `stop`, `remove` | `/sys/task/List`, `Show`, `Wait`, `Output`, `Stop`, `Remove` |
| `sealab daemon new` | `/sys/task/NewDaemon` |
| `sealab daemon list`, `show`, `stop`, `start`, `remove` | `/sys/task/ListDaemons`, `ShowDaemon`, `StopDaemon`, `StartDaemon`, `RemoveDaemon` |
| `sealab secret set`, `list`, `remove`, `recovery`, `recover` | calls of the store on the host's socket, which no realm holds ("A secret on a task") |
| `sealab volume new` | `/sys/volume/New` |
| `sealab volume list`, `show`, `remove` | `/sys/volume/List`, `Show`, `Remove` |

- `sealab task output` requests each stream separately.
  It asks again for a stream after `unavailable`, and with `--follow` after a cut.
  After both Output calls succeed, `sealab task output` calls `/sys/task/Show` with the same task reference.
- A realm that holds `/sys/realm` lets its tasks make realms below it, and see, bind and remove every realm below it, whichever of its tasks made it, but for what the lock of a realm with a secret refuses ("A secret on a task").
  A realm that holds `/sys/task` lets its tasks run tasks and see them.
- Every endpoint of the task service needs a path of the caller that leads to it, and so does every endpoint of the realm service ("The system's paths"). A call of a service that the caller does not hold answers `not_found`, as for any path that the caller does not hold.
- A task whose realm holds `/sys/service` asks about itself in `/sys/service/List`: the member `realm` of the answer gives the name of the realm that it is in, from the host down, its own id, the limits that bind it, and the names of the volumes that its realm owns.
  Show with no realm gives a task its realm name, task id, effective limits, service paths, volumes, the names of the volumes that its realm owns, images, networks, devices and tethers.
  On the host, Show with no realm gives the root: its service paths, its words of images, networks and devices with their sources, its tethers, and the volumes that the host offers. `sealab realm show` with no NAME prints it.
- `/sys/volume/New` makes a volume under the volume name, and answers as `Show` does.
  With `realm`, a realm that the caller made owns it.
  Without `realm`, on the host the volume is one that the host offers, and from a task the realm that the task is in owns it.
  It refuses a volume name that is not a service name of at most 48 bytes with `invalid_argument`, and a volume name that the host offers already, or that the realm holds or owns already, with `already_exists`.
  On the host, `directory` makes the volume of a directory of the host ("A realm's volumes").
  A realm that owns 64 volumes gets `invalid_argument`, and a host whose realms own 512 gets `unavailable`.
  The Linker writes the realm's record with the new name first, and then asks the Runner to make the volume. It takes no volume name out of a record: a volume name whose volume the Runner failed to make stays, and a second `New` makes the volume.
- `/sys/volume/List` and `Show` give a volume by its name, its owner, and the realms directly below the owner that hold it, sorted by the realm's name, each with `realm`, `name`, the realm's name for the volume, `mode`, `rw` or `ro`, and `part`, the directory that it holds, absent when it holds the whole.
  A realm that holds two parts has two entries.
  On the host, a volume that is made of a directory of the host has its `directory` too.
  A realm below another realm is not among them.
  `Show` of a volume name that the host does not offer, or that the realm does not own, gets `not_found`.
  The member `realm` of `New`, `List`, `Show` and `Remove` names a realm that the caller made, and the call acts on the volumes that it owns.
  Without it, a task acts on the volumes of its own realm, and the host on the volumes that it offers.
  `List` gives the volumes of that realm sorted by name, and then those of each realm below it in the caller's scope, sorted by the realm's name from the caller's realm and then by id.
  The host's `List` without `realm` gives the volumes that the host offers first, and then those of every realm. With `realm`, and from a task, it gives no volume that the host offers.
  While the Runner cannot list the volumes, the host's `List` and `Show` with `realm` answer without a `directory`, and without `realm` they answer `unavailable`.
  Each entry has its `owner`, the owner's name from the caller's realm down, and none when the owner is the caller's realm or the host. A holder is named so too.
  `List` and `Show` name a held holder with `held`, but none whose record does not parse or holds the intent to remove.
- `/sys/volume/Remove` removes a volume. It removes no file of a directory of the host that the volume is made of.
  It refuses with `invalid_argument` while a realm directly below the owner holds the volume, and the message names the realms.
  A held realm counts, and the message marks it `(held)`, but one whose record does not parse or holds the intent to remove does not count.
  It gets `not_found` for a volume name that the host does not offer, or that the realm does not own, before it looks at the realms.
  For a volume that a realm owns, the Linker writes the record without the name first, in the step that checks the holders, and then the Runner removes the volume; a volume that it no longer holds counts as removed. A Runner that fails leaves the volume in podman with no name in the record, and the removal of the owner removes it.
- The prose of `/sys/volume` names no service other than `/sys/realm`, which a `New` or a `Bind` gives a realm with it ("A realm's services"), and gives no size and no content of a volume.
- `/sys/version/Get` takes no input, and says which build runs.
  It changes nothing.
  It gives `version`, `commit`, `date`, `modified`, `platform` and `built_by` of the Linker, as `sealab version --json` gives those of a command: a version, commit or date that the build does not hold is absent.
  `platform` is the operating system and the architecture of the binary that the member speaks of, such as `linux/amd64`.
  `built_by` says what made that binary: `nix` for a build of Nix, `release` for a release of sealab, and `go` for each other build.
  A later sealab can have more words, so a reader treats a word that it does not know as unknown.
  `runner` gives the same six members of the Runner.
  `tethers` is `true` when the Runner has a path for `sealab-tether`, and `false` when it has none.
  It is the Runner's setting, and no test that a tether works.
  The Linker asks the Runner at each call, and waits at most 2 seconds.
  The two members `runner` and `tethers` are absent when the Runner is older, is away or does not answer in that time.
  No error of the Runner goes into the answer.
  The request to the Runner ends with the caller.
  The answer has no other member: no id of a host or of an installation, no name of the host or of a user, no path, no address, no version of the kernel, and no list of realms or images.
  It gives no id of a host because the path of a call says which host answered, and the bridge checks the key of its peer.
  An id that a host gives of itself proves nothing, and each realm that reads the version could tell the machine by it.
- A task is at most 16 levels below the root, and no realm is deeper than 15 levels.
  A task at depth 16 can run no task with no realm named, and a task in a realm at depth 15 can make no realm.
  A realm at any depth may hold any path.
  `New`, `NewDaemon`, `Spawn` and `Run` refuse with `invalid_argument` a call that would put a realm or a task deeper.
- `/sys/service/List` takes no input, and says what the realm holds.
- `/sys/service/Describe` takes `service`, a path of at most 1024 bytes, and gives the description of that service, or the entries of that set.
  The host can give `realm`, the id of a realm, and `service` is then a path of that realm.
  From a task, `realm` gets `invalid_argument`.
  "Requests" states the answers of both.
- The Linker answers the five services, and reads and stops tasks through the Runner in the caller's scope.
  The Runner's own services are the Linker's alone, and no realm holds one.
- After a restart, the Linker serves each task as soon as it restores it, before the realms and the tasks that it restores later. Until the restore is whole, every call of a service of the system answers `unavailable`, so that no call reads a part of the realms or acts on one that is not restored yet. An ask of telemetry is answered, and so is `GET /` on a connection to a name that the Linker serves itself.
- The description of each endpoint other than `Run` and `Output` gives its input schema with prose on every member, its output schema, and an example.
  `Run` is an ask, and the answer of `Output` is a stream: the prose of each gives its input.

## Requests

A client reaches a service in two steps.
It sends an ask for a path on a new connection to the socket, and then it calls the endpoints of the service on that connection.

| Request | Where | Meaning | Answered by |
| --- | --- | --- | --- |
| An ask of `/<path>` | The socket | A connection to the service | The Linker, after the server took the connection |
| An ask of the task service with the rest `/Run` | The socket | A task and its streams | The Linker, after the task's `sealab-tether` took the connection |
| Any other request | The socket | | The Linker, with `invalid_argument` |
| `GET /` | A connection to a service | The service's description | The service |
| `POST /<endpoint>`, and a rest | A connection to a service | A call | The service |

An ask is `GET` of the path with the header `Upgrade: sealab-connect/1`, and the answer to one that succeeds is a `101`.
The header `Sealab-Wire` of the `101` says what the connection carries: HTTP/2 and HTTP/1.1, HTTP/1.1 alone, or the frames of a task.
A client can keep a connection for many calls of its service, and it needs a connection for each service.
A path that is a set gets `not_found` for an ask.
`docs/reference/connect.md` states each byte.

A client sends `GET /` for a description and `POST` with a body for a call.
The description of an endpoint says which format the body and the answer have.

`/sys/service` says what the realm holds, and a realm holds it only when its maker lends it.
A realm without it reaches its services as any other does, and its tasks learn no list of them.

The answer of `/sys/service/List` explains the realm in one call. It is a JSON object with these members:

- `realm`: on the socket of a task, where the task is: `name`, the name of the realm that it is in, from the host down, such as `daftpunk/helper`, so that a task learns the name of each realm above its own and no id above its own realm; `task`, its own id; `memory_max`, `processes_max`, `cpu_max` and `live_max`, the limits that bind it, the least of every realm above it; `owned`, the names of the volumes that the realm that the task is in owns, sorted, absent when the realm owns none; `sandbox`, `true` when the realm is under `sandbox`, absent otherwise ("A realm under `sandbox`"). `processes_max`, `cpu_max` and `live_max` are absent when no realm above the task sets them. The host's socket has no `realm`.
- `services`: a list with one entry for each server that the realm reaches, under the path that reaches it, sorted by path, byte for byte.
  A server that takes each path below its name is one entry.
  A broken bind has no entry ("A realm's services"), and `Show` gives no `protocol` for its path.
  A stopped daemon, and a server that does not answer, keep their entry with an `error`.
  For a bind that goes on below a server, the Linker asks the server for the description of the path that the bind leads to.
  A description gives the entry, with its `protocol`.
  A set gives an entry with `set`, and its entries come from the server alone.
  Any other answer, and no answer, gives an entry with an `error`, which says that the name leads below a server that gives no description of that path.
  The list has at most 256 entries, and the answer then has the member `cut`, `true`: `Describe` of a set lists what is below it.
  An entry is the description of the service that the path reaches, as "Descriptions" defines it. The Linker gets it from the service: it opens a connection to it as for an ask of the caller, and sends `GET /`.
  The Linker checks the form of a description before it passes it on, by the rules of "Descriptions": the answer has status 200, the `service` member of a service of the system is the name by which the root holds it, and no member is present that "Descriptions" does not list, repeats, or spells in another case.
  A server's description can also hold the member `server`, and the Linker reads neither that member nor `service` from a server: it states both.
  Then it sets `service` to the path that reaches the server, with its `/`, so this member gives a realm its own path and not the name of the server.
  The rest of the description passes as the service wrote it ("What a realm can learn about names").
  A service therefore cannot put another service's service name, or content of its own choosing, at the top of a realm's answer.
  When the Linker cannot get a description, or the description fails this check, the entry has the `service` member and an `error` in the shape that "Errors" gives.
  An entry also has the member `protocol` when the description of a service states one: a reference of an owner, a name and a version, such as `anthropic.com/messages/v1` for Anthropic's Messages API.
  A reference is at most 128 bytes: a lower-case domain with a dot, then one or more segments that each start with a lower-case letter, then `/vN`, as in `^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+(/[a-z][a-z0-9-]*)+/v[0-9]+$`.
  A description of more than 256 KiB, and one that the Linker does not read within 5 seconds, gives an entry with an `error`.
  The Linker passes on the protocol of a service when it is a reference, and refuses a description whose protocol is not one: it holds no service to a value.
  A protocol says what a service speaks, so that a client can find it.
  The protocol of a service of the system is the system's word, and the protocol of another server is the word of its task.
  The right to call a path comes from a bind that the realm holds (a maker's binding, a name that a daemon or a task of the realm serves, or an inward bind), and no protocol grants it.
  The entry of a path that leads to a server of a daemon or a task has the member `server`, `true`: a task serves it ("A realm's services").
  The system's services state `sealab.olix0r.net/realm/v1` (`/sys/realm`), `sealab.olix0r.net/service/v1` (`/sys/service`), `sealab.olix0r.net/task/v1` (`/sys/task`), `sealab.olix0r.net/version/v1` (`/sys/version`) and `sealab.olix0r.net/volume/v1` (`/sys/volume`), and the root holds them at those paths always ("The system's paths").
  `docs/reference/agents.md`, "The proxy", says how `sealab-proxy` finds a model's service.
  The commands of `sealab` call a service of the system at its path alone.
  An entry with an `error` has no protocol.
- `images`: the realm's images, sorted by word, each with `image`, the realm's word, and `source`, the full name that it leads to; absent when it has none. On the host's socket, the images of the root ("The words of the root").
- `networks`: the realm's networks, sorted by word, each with `network`, the realm's word, and `source`, the host's source that it leads to; absent when it has none. On the host's socket, the networks of the root ("The words of the root").
- `devices`: the realm's devices, sorted by word, each with `device`, the realm's word, and `source`, the CDI name or `/dev/kvm` that it leads to; absent when it has none. On the host's socket, the devices of the root ("The words of the root").
- `tethers`: the realm's tethers, sorted by `name`, each with `name`, the realm's path, and `text`, the stored form of the text; absent when it has none. On the host's socket, the tethers of the root ("A realm's tethers"). A task of the realm whose start names no network has them.
- `volumes`: the realm's volumes, sorted by name, each with `name`, `path` (`/vol/NAME`), `mode` (`rw` or `ro`); absent when it has none. On the host's socket, each `source` that the host offers ("A realm's volumes").

`/sys/service/Describe` of a path that leads to a server gives the same entry that `List` gives that path, from the same check.
For a server that answers with a set, it gives the entries of the set, and the entry of `List` has `service`, `server` and `set`, `true`, alone ("A set from a server").

`Describe` of a set gives `{"entries":[...]}`, with one entry for each part directly below the path.
Each entry has `service`, the path, and either `protocol`, for a server that states one, or `set`, `true`, for a set.
A server that cannot be described has `error` instead.
A bind that goes on below a server has an entry in the set as it has in `List`.
A client tells the two answers apart by their members: a description has `endpoints`, and a set has `entries`.
With `realm`, which the host alone gives, `Describe` reads the path `service` of the realm with that id ("A realm's services").
For a path that is a set, the answer is the set's `entries`.
For a path that leads to a server, the answer is what `Describe` gives in that realm.
A path that leads to a service of the system, or that has parts below a name that leads to a server, gets `not_found`.
A path below a server that gives a set as its description is the exception: the host reads it, so that it can follow that set.
The answer is then what the server answers there ("A set from a server").
An ask takes no realm, so the host calls no endpoint that way.
Of the names that a daemon or a task serves, the host asks only for those that the root binds.
When the description cannot be read or fails the check, `Describe` gets `unavailable` with the reason that the entry of `List` gives.
One realm builds at most 4 answers that read descriptions at once.
  A fifth that finds no place within 5 seconds gets `unavailable`.
For the host, `List` also gets `unavailable` when the Runner cannot list the host's volumes.

The path of an ask alone names the service, and the path of a call alone names the endpoint.
The host, the query, the other headers and the body never select a service or an endpoint, in the Linker or in a service.

An example, from a task whose realm holds `/sys/service` and `/sys/task`:

```
$ sealab service call /sys/service/List
{"realm":{"name":"daftpunk","task":"k3v9x2ma","memory_max":2147483648,"processes_max":512},"images":[{"image":"tools","source":"localhost/tools:dev"}],"services":[{"service":"/sys/service","protocol":"sealab.olix0r.net/service/v1", ...}, {"service":"/sys/task","protocol":"sealab.olix0r.net/task/v1","description":"...","endpoints":[{"name":"Run", ...}, {"name":"List", ...}]}]}

$ sealab service call /sys/task/List
{"tasks":[{"id":"p07dq4ze","label":"build","image":"localhost/tools:dev","word":"tools","state":"running","trace_id":"4bf92f3577b34da6a3ce929d0e0e4736","started_at":"2026-12-12T09:14:05Z","output_kept":412,"output_dropped":0}]}
```

### A set from a server

A server can stand for another realm, such as one of another host.
`GET /` on a connection to such a server, or to a path below it, answers with a set, or with a description of a server there.
The Linker takes both forms from a server, and tells them apart by the members `entries` and `endpoints`.
An answer with both, or with neither, fails the check.
A description from a server passes the check of "Requests", and `service` is the caller's path to it.

A set from a server is a JSON object with the member `entries` alone, a list of at most 256 entries, in an answer of at most 256 KiB.
An entry has `service`, and can have `protocol`, `set`, `error` and `server`, with no other member.
`service` is a name, or a path with one part more than the path that the server was asked: the server's own name, and each part below it.
The name, or the last part of the path, has the form of a part of a path, and two entries never have one name.
The Linker hands on each entry with the caller's path to the set and the name, so no `service` of an entry is a path of the server's side.
The `message` of an `error` is the server's own text, and it can name a path of the server's side.
It does not read `server`, it takes a `protocol` only when it is a reference, and it puts `?` in the place of each control character, format character and separator of lines in the `error`.

`List` gives such a server one entry, and asks the server nothing below it.
A set that a server gives states nothing about trust: it is what that server says that it holds.
`Describe` of a path below a server asks the server under the bounds of a read of a description.
The Linker makes that request itself, on a connection of its own.
An error of the server, with a body of at most 256 KiB, is the error of `Describe`.
An answer with a larger body, or with another status that is not 200, gets `unavailable`.

## The caller and its scope

A call acts on a scope: the caller's own scope ("A task") and every realm below it.

- A service answers for the objects in the scope of the call and for no other. An object outside the scope gets `not_found`, the same answer as an object that does not exist.
- No endpoint takes the caller's realm as input. The scope comes with the connection and never from the path, the query, the body or a header of a request.
  A member that names a realm or a task, such as `realm` and `task` of the system's services, names an object in the scope, and never widens it.
- An answer names a realm by its id, or by the name that the caller gave it, and never by its path or by the name of a systemd unit. An answer shows the parent of a realm only when the parent is in the scope. A task thus learns no id above its own realm.
  It learns the name of each realm above its own, from the host down, in `/sys/service/List`, so that the task can know where it is.
- A counter or a cursor in an answer says nothing about a realm outside the scope.
- For a task, the scope of a call of `/sys/realm` and `/sys/task` is its own scope and every realm below it, and the realms below the realm that it is in, when it holds `/sys/realm` ("A realm's maker").
  Such a task's `/sys/realm/Bind` with no `realm` acts on the realm that it is in too, and only adds and takes away inward names ("A change of a realm", "A removal from a realm").
  The scope of a call of `/sys/volume` is the realm that the task is in, or with `realm`, a realm that the caller made: `New`, `Show` and `Remove` act on the volumes that that realm owns, and `List` also gives the volumes of each realm below it that the caller made. The Linker reads, stops and removes a task in the Runner in a part of that scope that holds the task: the caller's own path for a task below the caller, and else the path of the top realm below the caller's realm that holds the task.
- The description of a service says what a scope means for that service's objects.

When the Linker hands a connection to a server, it states the scope once, in the field `caller` of the message `CONNECT`: the realm path of the caller, or for a server of a realm a part of it ("A call into a served name").
The Linker knows the caller from the socket that the ask arrived on.
Each call on the connection has that caller, for as long as the connection lives.
A header of a call never states the caller, also a header `Sealab-Realm`.
On its own exports to `/sys/telemetry/write`, the Linker sets `caller` to the path that the export is about, and the field `speaker` says that the Linker sends it.

For a call to the Runner that the Linker makes for its own work, the Linker states the scope in the header `Sealab-Realm`, on a socket that no realm holds.

## What the Linker does

The bounds on the connections and on the open requests of one socket act before these rules, so they also refuse a request that is no ask ("The socket").

The Linker decides on each ask in this order, and the first rule that applies gives the answer:

1. A request that is no ask gets `invalid_argument`, and so does an ask that breaks a rule or a bound of `docs/reference/connect.md`, "The ask".
   The message to a request that is no ask says how to ask, and names `/sys/service`.
2. The Linker takes the longest bind of the caller's realm that matches the path, and puts its right side in place of its left side, until the path reaches a server, a set or nothing.
   A path that no bind matches, a path below a set that the set does not hold, and a set get `not_found`.
   A bind that leads to nothing gets `unavailable`: the realm keeps the bind, and what it named may come back.
3. The parts of the path that follow the server are the rest.
   Below a name that the Linker serves itself, a rest gets `not_found`, but for the rest `/Run` of the task service.
   For every other server the Linker reads no part of the rest: the server refuses what it does not serve.
4. For a name that the Linker serves itself, which is `realm`, `service`, `task`, `version` or `volume` of the realm `sys`, the Linker answers the `101` and serves the connection itself.
   For `/Run` of the task service, it starts the task and hands the connection to the task's `sealab-tether` ("The call that carries a task").
5. Otherwise the Linker hands the connection to the server, and answers what the server answers: the `101`, or the server's refusal.

No realm holds a service of the Runner, the host's socket included: the Linker alone calls them, for its own work.

Rule 1 does not depend on which services exist.
The Linker decides a path that no bind matches from the realm's own binds and does no other work, so a service that is not bound and a service that does not exist get the same status, the same headers and the same body.

The Linker checks a realm's binds when it makes the realm, when a `Bind` changes the realm or a realm above it, and when a start of the Linker restores the realm.
At each ask, the Linker resolves the path: a path of the source leads to the source's bind, and so on up to a bind of the root, and a local path leads down by the names of realms to a name that a realm serves, or to a set.
An ask of a name of the root then costs one step for each realm on the way up, and one for each realm on the way down.
A connection that switched keeps its server: a change of a bind, and a removal of one, act on the next ask.

When it hands a connection to a server:

- It connects to the server's socket once for each connection of a client, and sends the message `CONNECT` with the client's connection as a descriptor (`docs/reference/connect.md`, "The server's side").
- It gives the server the server's own name, and the rest. An ask of `/s/messages` in a realm that binds `/s/messages=/team.anthropic` reaches the service with the name `team.anthropic`.
  The parts of a right side below the server are at the start of the rest.
- It gives the server the caller's path, the trace, and the bytes that the client sent after the head.
- It passes no header of the ask, but for the trace of `Traceparent` and the label of `Sealab-Caller-Label`.
  The label is the word of the client, and it grants nothing.
- It waits at most 30 seconds for the answer of the server.
  A server that does not answer gives `unavailable`, and one that answers with a message that breaks the protocol gives `internal`.
- It reads nothing from the client's connection after it sends `CONNECT`, and closes its copy after the `101`.
  From then on it sees no byte of the connection, and cannot cut it.
  A server bounds the connections that it holds, and the time for which nothing moves on one.

On a connection to a name that the Linker serves itself, the Linker is the server, and the rules of "What a service does" bind it:

- A request that asks for an upgrade, and one with a method other than `GET` and `POST`, get `invalid_argument`.
- Each call resolves the path of the ask again, so a call of a name that the realm holds no more gets `not_found`.
- It bounds the time to read the head of a request to 10 seconds, also for the ask on a new connection.
  It does not bound the time of a body or of an answer that still moves.
- It passes an answer that comes before the body has ended, and it then stops reading the body.
  An answer that leaves the body unread closes the connection after it.
  This holds for HTTP/1.1: on HTTP/2 the answer ends the stream, and the connection goes on.
- It cuts a call on which no byte of its body and none of its answer moves for the stillness, which is 15 minutes. On HTTP/1.1 it closes the connection, and on HTTP/2 it resets the stream, so that the other calls of the connection go on. A `PING` and another call do not count as a move.
- Go's server refuses some requests itself, before these rules, in the protocol's own form, and the Linker writes no log line for them.
  On HTTP/2, a request with a header `Connection`, `Keep-Alive`, `Proxy-Connection`, `Transfer-Encoding` or `Upgrade`, or with a `TE` header other than `trailers`, gets Go's 400 in `text/plain`.
  A `CONNECT` with a path, an extended `CONNECT`, and a target that is not a path get a reset of the stream.
  On HTTP/1.1, a head above 64 KiB gets Go's 431, and a malformed request gets Go's 400, each in `text/plain`.
  The last two hold for an ask too.

The trace:

- Each ask has a trace context in the form of W3C Trace Context, version `00`, and so has each call on a connection to a name that the Linker serves itself.
  Its trace id is the client's, when the client sent exactly one valid `traceparent` of that version.
  Else, on a connection that an ask of `sealab-connect/1` switched, it is the trace id of the ask, and the call is below the Linker's span of the ask.
  Else it is the trace id of the caller's task, and the ask is below the span of the task's life.
  For a caller with no trace it is a new one: the root, a task that an earlier Linker started, and a task whose record holds a value that is no trace context.
  Its parent id is the id of the Linker's own span of the ask or of the call, which is new for each.
  Its flags are the client's, or the task's, and `01` for a new trace.
  A server gets the trace context of the ask in `CONNECT`, and a call on the connection can bring its own.
  A trace context states nothing of the caller: a client chooses the trace id.
  No rule of the Linker or of a service reads it to decide who a caller is or what a caller may do.
- It gives a task a trace context in the variable `TRACEPARENT`: the trace of the ask of `Run` or of the call of `Spawn` that started it, with the span of the task's life as the parent.
  A task whose own `env`, or whose realm's environment, names a trace context in `TRACEPARENT` gets the trace and the flags of that value, with the span of the task's life as the parent: the maker chose the trace, and the task's work is below its life.
  A value that is no trace context, the empty value included, passes as the maker wrote it.
  `Show` gives the task's `env` as its caller gave it, with the maker's value.
  The variable is beside the realm's environment and the task's own.
- It holds a trace context for each task, in the task's record, so it holds over a restart of the Linker.
  It is the trace context of the ask or the call that started the task, or the one that the task's own `env` or its realm's environment names in `TRACEPARENT`, when that value is a trace context.
  A realm's value is the choice of the realm's maker, for every task that any caller runs in that realm.
  A value that is no trace context, the empty value included, names no trace: the task's programs read it, and the Linker holds the trace context of the ask or the call that started the task.
  A call of the task with no valid `traceparent` is in that trace, and so is a task that such a call starts, but a call on a connection whose ask named another trace is in the trace of the ask.
  A task that runs for days is in one trace for all of its calls.
  `Show`, `Wait` and `List` give the trace id as `trace_id`, and never the span.
  A task that a task starts with no `traceparent` and no `TRACEPARENT` of a maker is in the trace of that task, so a caller that reads the task below learns the trace id of the task above, which it need not be able to read.
  A trace id gives no access: a reader of the telemetry service reads the spans of its own path and below, whatever trace id it names.
- It holds the span of the task's life for each task, in the task's record: a span in the task's trace, below the span that the task's trace context names.
  The span has the path of the task, and the Linker sends it to the telemetry service when the task ends (`docs/reference/telemetry.md`, "The Linker's spans").
  When the task starts, the Linker sends a log record with the event name `sealab.task.started` and the ids of that span, and it sends the span once.
  A call of the task with no valid `traceparent` is below that span, or below the span of the ask on a connection that an ask switched, and a program of the task that reads the `TRACEPARENT` that the Linker gave is below the span of the task's life.
  `sealab` and the module for Python send the `TRACEPARENT` of their environment, so their calls are below that span too, also in a task whose maker named the variable.
  A task whose record holds no such span has its calls below the span that its trace context names.
- It says who chose the trace, in `trace_by` on the line of a call of a name that the Linker serves itself and on the span of an ask and of a call: `linker`, `client` or `maker` (`docs/reference/telemetry.md`, "The Linker's spans").
  The trace of a task is the same for every call of the task that brings no `traceparent`, but for a call on a connection whose ask named another trace.

When the Linker has a socket of telemetry, it sends `/sys/telemetry/write` a span of each ask, in the caller's path: the path that the client asked for, the service, the status of the answer, the message of a refusal, the server, and the ids of the trace.
For a start object of `/sys/task/Run` that is refused with `invalid_argument`, the span holds `the start object is refused` in the place of that message, and no text of the object; the message of a refusal with another code can repeat a word of the object, such as its image, its realm or its label.
The span ends with the answer, and not with the connection.
The Linker sends a span of a call for `/sys/task/Spawn` alone.
It also sends the span of each task's life.
The server of a connection sends a span of each call, with its facts, when its realm holds `/s/telemetry` ("What a service does").
The caller's realm needs no name for this, and a reader of the telemetry service that can read the caller's path reads them.
An ask does not wait for the telemetry service, and a span that the service does not take is dropped (`docs/reference/telemetry.md`, "The Linker's spans").

When the Linker stops, it takes no new ask, and it ends each connection to a name that it serves itself.
It cuts a followed `Output` and a held `Wait` of the host's socket at once, and every other call of that socket has the grace of the stop.
A call of a task's socket is cut when the Linker ends.
A cut answer never reads as whole.
A connection that a server holds goes on, a task's connection of `Run` too.

The Linker writes one log line for each ask, `connection`, with `realm`, `service`, `status`, `trace_id` and `span_id`, and with no other member but `host_service`.
The service is the path by which the realm holds what the ask names, with no `/` first and without the rest.
It is empty for an ask that gets `invalid_argument` or `not_found` before the Linker finds such a path.
For a path that leads to a name that the root binds, the line also has `host_service`: that name of the root with no `/` first, such as `bot`, `sys/task` or `telemetry/write`.
It writes one line `call` for each call of a name that it serves itself: the same members, and `endpoint`, the endpoint that the client asked for.
That line has `parent_span_id` when the call has a parent: the client's span, when the client sent a valid `traceparent`; else the Linker's span of the ask.
It has `trace_by`, which says who chose the trace that the call is in: `client`, `maker` or `linker`.
It is absent from a call of a task whose record holds a trace and no word of it.
It has `duration`, the time from the request's head, or from the turn of a call that waited for one ("The caps"), to the end of the call, `bytes_up`, the bytes of the request's body that the Linker read, and `bytes_down`, the bytes of the answer's body that it wrote.
It has `aborted`, `true`, when the call ended before the end of the answer.
When the caller of `/sys/task/Output` leaves before an answer begins, the line has the status 0, `aborted`, `bytes_down` 0 and, after the others, `error`, `the client went away`.
The log is the operator's and no realm can read it.
The Linker writes no line of a call to any other server, because it sees none.

### A call into a served name

A realm's own bind has a local right side, so an ask of it goes down to a server.
The Linker resolves the path at each ask, by names alone, under its lock.
For `./NAME` of a realm, with `local` or without, it takes the daemon or the task of that realm whose record serves the name now: a daemon that is not stopped, or a task that has not ended and of which no stop is accepted.
For a local path `./REALM/.../NAME`, it takes each realm of the path by its name, one realm down at each step, and then the last realm's daemon or task that serves `NAME`.
It reads no bind of a realm on the way.
A step that finds no realm and no server answers `unavailable`.
A local path that ends at a realm, with no daemon and no task of that name, is a set.
Each step is taken at the ask, so a change below is followed by the next ask.
An inward name of the root is resolved the same way, for the host and for each realm that holds it.
It then connects to the socket `NAME.sock` in the directory `serve` of the task that serves the name, or of the daemon's live task.
A daemon's live task is, of the tasks that the daemon runs itself and that the Runner may hold as running, the one that the Linker accepted last.
The Linker opens each part of the path without following a link, and checks that the file is a socket of mode 0666 exactly.
No server, a daemon that is stopped or has no live task, no file, a file that is not a socket of mode 0666, a link and a failed connect each give `unavailable` at once.

The server gets the served name in place of the path that the realm holds, and then the rest.
The parts of a right side below the server are at the start of the rest.
The `caller` that it gets is the caller's path from the lowest realm that holds both the caller and the server: the ids below that realm, down to the calling task.
The value depends on where the two are, and not on the realms through which the name came, inward or down.
For a server in a realm directly below the root and a caller below another such realm, and for the unit of telemetry, it is the whole path.
A task in the server's own realm and a task in a realm above it each start at the first id below that realm: `/TASK` for a task of the realm, `/DAEMON/TASK` for a task of a daemon, and `/TASK/TASK2` for a task that a task ran; the path does not say which of the two realms the task is in.
The value `/` is the host, which reads a description or asks for a name that the root binds, and no task.
A server whose realm holds `/s/telemetry` records each call in a span, with its facts, and the telemetry service counts them for the caller of the connection (`docs/reference/connect.md`, "Records").
A server whose realm does not hold it does not send a span, and the views do not count the tokens of its calls.
The bind is the grant to count what the server states: there is no second grant.
Across a bridge, the server on the lending host records the call and its facts there, and the borrowing host records the connection to the bridge.
A name of the root, a lent name, an inward name and a path lead to the same facts of the same server.
A server can state facts, such as a count of tokens that no one spent.
They count as a cost of its own callers, and of no other caller.
The operator trusts a server by binding its name at the root, and with it whoever can make a daemon, or run a task that serves, in the server's realm: such a caller can serve the name in its place.
It trusts no `protocol` of a server's description.
The Linker's span of the ask has no `sealab.host_service`, but for a name that the root binds, where it is the root's name.
Nothing that the Linker holds in place of the name reaches the server or the caller.

The Linker counts no connection of a server, because it sees no end of one.
The server bounds the connections that it holds, and refuses one above its bound with `unavailable`.
No part bounds the connections of one calling realm into one server.

## What a service does

These rules bind every service, whatever its format.

- It listens on a unix socket of the type `SOCK_SEQPACKET`, takes each connection of a client there by a delivery, and answers it (`docs/reference/connect.md`, "The server's side").
  Whatever can reach that socket can state any scope, so only the Linker reaches it.
- It takes the scope of a call from the `CONNECT` of its connection alone, and never from a header.
  It closes a delivery whose `CONNECT` breaks a rule.
- It bounds the connections that it holds, and refuses one above the bound with `unavailable`.
- It refuses a call whose stated realm does not exist, when it can know which realms exist.
- It answers `GET /` with its description, as "Descriptions" defines it.
  A server can answer with a set in its place ("A set from a server").
- It answers `POST /<endpoint>`.
- It takes the rest of the ask as the start of the path of each call, or refuses a rest that it does not serve with `not_found`.
- It matches the endpoint of a path byte for byte and never normalizes the path. It may take a path below an endpoint, `/<endpoint>/<rest>`, as a call of that endpoint, which reads the rest. An endpoint of package `service` and of `sealab.py` says whether it takes a rest, and one that does not say so answers `not_found` below its path. It refuses every other path, and the wrong method on a path that it serves.
- It never lets the host, the query, a header or the body choose another service or endpoint, and it never redirects.
- It never answers a call with a `101`, and it never treats a connection as a tunnel.
- Its descriptions and its errors name no service other than its own. The system's services name each other, and no other service: this contract names all of them.
  Example names in their prose, such as `team.anthropic`, name no service.
  The member `service` of its description is its own service name, and its prose, its errors, its headers and its bodies should not repeat that service name: a realm can hold the service at any path, and the Linker replaces the member alone.
  The Linker does not check this ("What a realm can learn about names").
- It never holds more than 1 MiB of one body or of one answer in memory. Whatever is larger passes through it in parts, as "A stream" defines.
  Several realms share one service, and this bound keeps one realm's call from taking the service's memory.
- It sends a span of each call to the `/s/telemetry` that its own realm holds, when it holds one (`docs/reference/connect.md`, "Records").
  No other part records a call of it.
- The span may state facts of the call, such as its tokens.
  A key of a fact is at most 64 bytes of words of `[a-z0-9_]+` with one dot between two words.
  A key that starts with `sealab.`, and the key `http.response.status_code`, state no fact.
  A value is 1 to 128 bytes of `[A-Za-z0-9._:/@-]`, and a call has at most 16 facts, in at most 2048 bytes together.
  A value that is a whole number becomes an integer in the span.
  A fact names no person and holds no content of the call or of the answer: the telemetry service keeps it, and gives it to the caller's realm and to a realm above it.
  A service that passes on the answer of another service states no facts of that service, or the tokens count twice.
  The facts of a server count for each caller that reaches it by a bind ("A call into a served name").

## The convention of sealab's own services

sealab's own services, such as `/sys/realm` and `/sys/task`, share one format. A service that carries another format, such as a pass-through of a provider's API, says so in its description and follows that format in its place.

- The body of a call is one JSON object, of at most 1 MiB. An empty body means `{}`.
- A success has status 200 and one JSON value, sent as `application/json`.
- An error has the shape that "Errors" gives. The refusals of "What a service does" are `invalid_argument` for the wrong method, and `not_found` for a realm that does not exist and for every other path.
- Each endpoint of the convention has both schemas, and the service checks the body of each call against `inputSchema`.
  `/sys/task/Run` is an ask, and `/sys/task/Output` is an endpoint in another format: each has no schema, and its description gives its format.

## Descriptions

A description is a JSON object with three required members, and one more, `protocol`, that a service may state:

- `service`: the service name.
  The Linker reads it of a service of the system alone.
  A realm reads in `/sys/service` the path at which it holds the service, because the Linker sets the member there after its check (see "Requests").
  `GET /` on a connection to a server gives the server's own name.
- `description`: prose that says what the service is for.
- `endpoints`: a list, which is `[]` when the service has none.

The member `protocol` says what the service speaks to its clients, a reference of an owner, a name and a version (see "Requests").

Each entry of `endpoints` has these members:

- `name`: the name of the endpoint.
- `description`: prose that says what a call does.
- `inputSchema`: a JSON Schema for the body of a call. Its value is an object with `"type": "object"`.
- `outputSchema`: a JSON Schema for the answer to a successful call.
- `examples`: a list, which may be `[]`. Each example has an `input` and the `output` that it gives.

`name` and `description` are required.
An endpoint in the convention of sealab's own services has all five.
An endpoint in another format has neither schema and no examples. Its `description` then says which format the body and the answer carry, where that format is defined, and that a client uses the endpoint through tooling that speaks the format.
An endpoint has both schemas or neither.

For an endpoint with schemas, a service derives both from the types that it reads and writes, so that a description cannot differ from the behavior.
It checks the body of each call against `inputSchema` and answers `invalid_argument` when it does not fit. The Linker checks no body.
The prose of a description is the service's own statement. The Linker checks its form and does not vouch for its truth.

A description is written for a reader that has nothing else: an agent with `sealab` and this socket.
Each schema says in prose what each member means.

## Errors

An error is a JSON object with a `code` and a `message`, sent as `application/json`.
Every refusal of an ask has this shape, but for Go's refusals that "What the Linker does" names, and so has every error of a service in the convention of sealab's own services.
A service in another format answers a call with the errors of that format.
A client of such a service therefore sees errors in two formats: a refusal of the ask, in this shape, and the format's own.
In an error answer of the Linker, of package `service` and of `sealab.serve`, a `message` above 4 KiB of UTF-8 is cut at a whole character and ends with "…".

| Code | HTTP status | Meaning |
| --- | --- | --- |
| `invalid_argument` | 400 | The request is malformed. |
| `permission_denied` | 403 | The caller's place bars the call ("A secret on a task"). Only the Linker gives it. |
| `not_found` | 404 | The realm holds no such path, the path of an ask is a set, or the service has no such endpoint, or no such object in the scope of the call. |
| `already_exists` | 409 | The object that a call would make exists. |
| `internal` | 500 | The service failed. |
| `unavailable` | 503 | The call cannot be served now: the Linker cannot reach the service, or a bound or a restore holds the ask or the call. A later call can succeed. |
| `unknown` | 500 | The request may have reached the service's own server, and the call cannot tell whether the act happened: the server did not answer, did not answer in full, or answered with a status that does not say. Only a service gives it. A caller that sends the call again may do the act twice, unless the call has a key that makes the act happen once. |

A service uses `unknown` only for an endpoint that states it.

These seven codes and their statuses are borrowed from the Connect protocol.
A service in the convention uses no other code. A client treats a code that it does not know as `internal`.

## A call that waits

A service may hold a call open until something changes or a time passes, and then answer once, as any call does.

- The description of such an endpoint says so, and gives the longest time that the service holds a call. A client's own timeout must be longer.
- An answer that comes when the time passed is not an error. The client calls again.
- Each call that waits is one request and one answer.

These endpoints wait:

- `/sys/task/Wait` takes a task and `timeout_seconds`, at most 60, and answers as `Show` does, without `args`, `env`, `workdir`, `serve`, `local`, `tethers` and `secrets`: at once when the task has ended, and else when the time passes. A state of `starting` or `running` in the answer says that the time passed first.
- The Runner's `Wait`, which the Linker alone calls, takes a cursor, which the client copies from the last answer, and answers with the events after it and the next cursor. A cursor is opaque to the client. The answer counts the events that the Runner dropped since the cursor, when its log was too short; a client that sees a number above zero reads the full state again.

## A stream

A body or an answer may be a stream: bytes that each part passes on as they arrive. Its length may be known at the start or not.

- The description of such an endpoint says so.
- No part holds a stream whole: not the client's tooling, and not the service.
- The HTTP message says where a stream ends on the wire, by its length or, on HTTP/1.1, its last chunk.
  On HTTP/2 a stream ends with the flag `END_STREAM`, and a cut resets the stream. A format may also carry a mark of success inside the stream, and a client of that format treats a stream without the mark as failed.
- A stream goes one way at a time: a call is a body and then an answer.
- The connection of `/sys/task/Run` carries frames both ways, in a format of this contract:

  - A frame is one byte for the kind, four bytes for the length of the payload, high byte first, and the payload.
    A payload holds at most 1 MiB.

    | Kind | The payload |
    | --- | --- |
    | 0, alive | Not sent on a task's connection. A reader skips it. |
    | 1, output | Bytes of the task's standard output. |
    | 2, log | Bytes of the task's standard error. |
    | 3, status | A JSON object with `state` and, when the command ran, `exit_code`, and no other member. |
    | 4, error | An error of a service in the form of "Errors", as JSON. |

  - The caller sends frames of kind 5, input, with bytes of the task's standard input, and an empty one ends the input. The task's `sealab-tether` sends the kinds 1 to 4.
  - A frame of output or of log with no payload ends that stream.
  - All frames have one order.
    A caller that does not read the log holds the output back.
  - The last frame that the `sealab-tether` sends is the status or an error.
    A connection that ends without either is cut, and a cut says only that the connection broke.
- An error can arrive inside a stream, after a status of 200, when the format allows it. The Linker's log line then holds 200.
- The Linker logs one line for a call that streams, at its end.
- A followed call is bound by the stillness of a call as every call is: the Linker ends a call of `/sys/task/Output` with `follow` that moves no byte for the stillness.
  A client that wants the rest asks again with `from` for `stdout` and with none for `stderr`, as "What a caller reads after a task's end" says; `sealab task output --follow` does so by itself.
- When a service cuts a stream with no length, the stream ends without a last chunk.
  A follow never makes a task wait: the log is in a file, and the Runner holds no byte of it for a follow.
  A task of `Run` waits when its caller does not read the answer.
  A restart of sealab, a stop of the Runner or a file that the follow sees shrink can cut a follow of either stream.
  A stream with a length that ends short of it is cut too.
  A client does not take either for the end of the output.
