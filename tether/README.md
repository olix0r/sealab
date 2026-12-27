# sealab-tether

sealab-tether gives a container a network that reaches only what you name.

The network starts empty: no route, no DNS, no way to your machine.
Each allowance adds one thing, such as "TLS to `example.com` on port 443", and sealab-tether records each connection that it opens or refuses.
An allowance is a firewall rule that can only permit, so the order of two does not matter, and one more never takes anything away.
A program in the container needs no change and no proxy setting.

Beside that, its command `log` keeps the end of a stream, such as the log of a container, in a file of a bounded size.
Its command `run` is the one process of a task: it starts the command that you give, and keeps both streams of the task in two such files.
For the network, it starts no container: you, or a supervisor, make the network with `sealab-tether up` and give it to a rootless container.
sealab-tether lives in the repository of [sealab](https://tangled.org/olix0r.net/sealab), as `tether/`.
sealab calls an allowance a rule, a named set of rules a tether, and an island the network of a task.

## Experimental

sealab-tether is a few days old.

- Claude models wrote it and reviewed it. No person outside the project has reviewed its security.
- Do not rely on it yet to hold code that you do not trust.
- The language of allowances, the commands and the form of the facts may change.
- It has run on one machine: x86_64, Linux 7.0, podman 5.7.0. Its seccomp profile also serves aarch64, and nobody has run it there.

## What the host needs

- Linux 6.12 or later: sealab-tether confines its own processes with Landlock, `sealab-tether log` and `sealab-tether run` among them, and needs its ABI 6.
- Rootless podman. `podman unshare` starts sealab-tether for a plain user, and sealab-tether refuses to run as root of the host.
- `ip` (iproute2) and `nft` (nftables) on your `PATH`. The build by Nix brings its own.
- x86_64. For aarch64, see "Experimental".
- Rust 1.87 or later with Cargo, or Nix, for the build. It has built with Rust 1.98 and 1.99 too.
- `XDG_RUNTIME_DIR`, as rootless podman needs it.

Get the source, and build with cargo:

```
git clone https://tangled.org/olix0r.net/sealab && cd sealab/tether
cargo build --release && export PATH=$PWD/target/release:$PATH
```

Or build with Nix, which brings its own `ip` and `nft`:

```
nix build ..#sealab-tether && export PATH=$PWD/result/bin:$PATH
```

The binary is then in `result/bin` of the directory where the command ran.

`cargo test --release` runs the tests that need no container.
`tests/host/` holds the tests that need podman, and `demo/walk.sh` shows eight claims of the design one by one on your machine: see `docs/reference.md`, "Tests" and "The walk".

## A first run

`sealab-tether up` makes the network and holds it, and `podman run` joins it.
These are the options of podman for that, for bash and from `tether/`.
`examples/podman/README.md` gives the reason of each but `--add-host`, which names the host for the container.

```
ISLAND="--network=ns:$XDG_RUNTIME_DIR/island --dns=10.255.255.1 --dns-search=. --hosts-file=none --add-host=host.sealab.internal:10.255.255.1
  --userns=host --pid=private --ipc=private --cap-drop=NET_ADMIN,NET_RAW,SYS_ADMIN --security-opt=no-new-privileges
  --security-opt=seccomp=examples/podman/seccomp.json --ulimit=nofile=$(($(ulimit -Hn) / 4))"
```

In one terminal, start sealab-tether with one allowance.
It runs until you end it with Ctrl-C:

```
$ podman unshare sealab-tether up --allow "out tls to example.com:443" --facts facts.jsonl --at $XDG_RUNTIME_DIR/island
ready
```

In another terminal, the allowed request, and two that the allowance does not cover: another name, and plain HTTP.

```
$ podman run --rm $ISLAND docker.io/curlimages/curl -sS -o /dev/null -w '%{http_code}\n' https://example.com/
200

$ podman run --rm $ISLAND docker.io/curlimages/curl -sS https://example.org/
curl: (6) Could not resolve host: example.org

$ podman run --rm $ISLAND docker.io/curlimages/curl -sS http://example.com/
curl: (7) Failed to connect to example.com:80 after 0 ms: Could not connect to server
```

With no `--allow`, `https://example.com/` fails too: `Could not resolve host: example.com`.

The file of facts holds the lookups, the openings and the refusals, one line of JSON each.
Lookups, refusals and UDP flows each have a rate: above it, a line holds the count of those that are left out.
The refusals and the UDP flows of peers have a rate apart from the task's.
Each run adds to the file. A run with no `--facts` writes no fact.
These are five of its lines, each without its time:

```
{"ev":"resolve","name":"example.com","type":"A","addrs":["104.20.23.154","172.66.147.243"],"allowance":"out tls to example.com:443"}
{"ev":"open","dir":"out","proto":"tls","addr":"2606:4700:10::6814:179a","port":443,"name":"example.com","allowance":"out tls to example.com:443"}
{"ev":"close","dir":"out","proto":"tls","addr":"2606:4700:10::6814:179a","port":443,"name":"example.com","up":1903,"down":6489,"ms":40}
{"ev":"refuse-name","name":"example.org","why":"no-allowance"}
{"ev":"refuse","dir":"out","proto":"tcp","addr":"104.20.23.154","port":80,"why":"no-allowance","by":"table"}
```

End the container when `sealab-tether up` ends: it has no network then.
Messages and facts call the container "the task".

End `sealab-tether up` before you start it again with other allowances.

Two more examples stand in `docs/reference.md`, "Examples": a server on your machine that the container reaches, and a server in the container that your machine reaches.

## Allowances

An allowance has one of two forms: `out PROTOCOL to WHERE:PORTS`, or `in PROTOCOL PORT from WHERE`.
Allowances add up. Put a semicolon between them in one `--allow`, or give `--allow` more than once.

| Allowance | What it permits |
|---|---|
| `out tls to example.com:443` | TLS to that name on port 443, and the lookup of the name. The connection must start with a TLS hello that names `example.com` and has no `encrypted_client_hello`. |
| `out tls to *.example.com:443` | The same for each name below `example.com`. |
| `out tls to public:443` | TLS to any public address on port 443, and the lookup of any name. Plain HTTP on that port is refused. |
| `out tcp to 10.0.0.0/8:5432` | TCP to each address of the prefix, on that port. sealab-tether does not look at the bytes. |
| `out tcp to host:8080` | TCP to a server on the loopback of your machine. The container calls it `host.sealab.internal`, at the address `10.255.255.1`. |
| `out udp to time.cloudflare.com:123` | UDP to that name on that port. |
| `in tcp 8080 from host` | The container listens on port 8080, and programs on your machine reach it at `127.0.0.1:8080`. |
| `in udp 4433 from public` | Any public address sends UDP to port 4433 of your machine, and the container gets it. |

- **Where** is `public`, `host`, or a prefix such as `192.168.0.0/16` or `[fd00::]/8`. After `to`, it can also be a name, such as `example.com` or `*.example.com`. A peer after `from` has no name.
- `public` is every address except the private, loopback and other special ranges, which `sealab-tether ranges` prints. Only a prefix reaches a private address, and only `host` reaches your own machine.
- A `tls` allowance to a name refuses a TLS hello with the extension `encrypted_client_hello` (ECH): it can hold a second name, which sealab-tether cannot read and the server can act on. A browser sends the extension also when it does not use it, and nobody can tell the two apart. So such a browser needs the extension turned off, or an allowance that does not look at the name: `out tls to public:443`, or `out tcp to example.com:443`, which checks the address alone.
- **Ports** are one port or a range, such as `8000-8999`. The port is always written.
- An `in` allowance claims its port of your machine for one container. A second container that claims the same port does not start.
- sealab-tether binds a claimed port on every address of your machine, so another machine on your network sees that the port is open. Only a peer that the allowance names reaches the container; sealab-tether resets each other peer before it reads a byte. A firewall of your machine applies as it does to any program.
- A claimed port below 1024 needs a setting by root (`net.ipv4.ip_unprivileged_port_start`). `sealab-tether check` does not test this; `sealab-tether up` says so and stops.
- DNS needs no allowance of its own. sealab-tether answers the lookup of a name that an allowance covers, and of every name under `public`.

`sealab-tether check --allow "…"` reads a set and prints it, or says what is wrong and what to write.
It reads the text alone, and tries nothing on your machine.

```
$ sealab-tether check --allow "out tls to public:443; in tcp 8080 from host"
out tls to public:443; in tcp 8080 from host
$ sealab-tether check --allow "out https to example.com"
sealab-tether: allowance 1: "out https to example.com": no protocol "https". Write: out tls to example.com:443
```

`sealab-tether within --set A --of B` exits 0 when each allowance of A is within B, and 1 when not.

## The log of a container

```
sealab-tether log --keep BYTES FILE
sealab-tether log --check DIR
```

`log --keep` appends its standard input to FILE, which it makes with mode 0600, and keeps the last BYTES of it, from 4096 to 1073741824.
It reads the bytes for no meaning, and never truncates FILE: the size of FILE counts the bytes that it took, and the command frees the blocks before the kept ones.
After each write, the data takes at most BYTES, 64 KiB and one block, and `lseek` with `SEEK_DATA` from 0 finds the first byte that is kept.
The writer of the stream does not stop for the log: a write that fails drops its bytes, and the command says so once and reads on.
It opens FILE, and confines itself before it reads its input, so a FILE that does not open stays closed.
The command then says so once, reads its input to the end and drops it, so the writer of the stream does not stop.
When the file system frees no block, the command appends nothing once the file holds 2 times BYTES of data.
With a small BYTES the file can hold more than that by then, but less than BYTES, 128 KiB and one block.

`log --check DIR` exits 0 when the kernel can confine `log --keep` and the file system of DIR can do what it needs, and 1 with the step that failed when not.

`docs/reference.md`, "What `log` does", says it in full.

## The streams of a task

```
sealab-tether run --stdout FILE --stdout-keep BYTES --stderr FILE --stderr-keep BYTES --pidfile FILE -- COMMAND...
```

`run` is the main process of one task, such as that of a systemd unit with `Type=notify`.
COMMAND starts the task, returns, and leaves in the pidfile the pid of the process that watches the task, such as with `podman run --detach --log-driver=passthrough --conmon-pidfile FILE`.
`run` sends `READY=1`, and ends with the status of that process, after it has read both streams to their ends.
The two files exist and are empty before the start.
The file of standard output keeps its first `--stdout-keep` bytes, up to a whole block, and the file of standard error its last `--stderr-keep` bytes, as `log` does.
The size of each file counts the bytes of its stream.
After a failed write of standard output, the size of its file counts the written bytes alone.
A SIGTERM goes on to the process of the pidfile, and one that comes while COMMAND runs goes to COMMAND too.
`run` ends itself by SIGKILL, with one line on standard error, when it cannot give a status of the task.

`docs/reference.md`, "What `run` does", says it in full.

## What you must hold

sealab-tether does not see your container, so it cannot refuse one that has a way around it.
The wall holds only when the container has the options that `examples/podman/README.md` lists, with the reason of each.
In short: no second network, no capability over the network, namespaces of its own but podman's user namespace, the seccomp profile, and a limit on open files.
`rfcs/0002-the-island.md`, "What the container must be", states this for any runtime.

## What it does not do

- It carries TCP and UDP of IPv4 and IPv6. `ping` and every other protocol fail.
- It has no DNS over TCP. A DNS answer that does not fit in one datagram is a failure.
- It does not look into TLS. So an allowance by name can never promise which site answers: a server that answers for several names can still be asked for another one inside the connection, by the HTTP header `Host`.
- It reads the first TLS hello of a connection alone. A server can ask for a second one (`HelloRetryRequest`), and sealab-tether does not read the name in that one.
- QUIC runs over UDP, so an allowance for it is `udp`. `udp` to a name checks the address alone.
- One process of sealab-tether, the opener, decides and opens each connection on the network of your machine. If an attacker took over that process, it could send UDP anywhere and TCP to any address on the ports of your allowances. `rfcs/0002-the-island.md`, "The wall behind", says what holds then and what does not.
- It does not stop two containers that work together. sealab-tether holds the network, and its seccomp profile closes the other socket families and the kernel's keyring. Two containers on one kernel can still pass bytes to each other in other ways, for example by locks on a device file that both hold. So a container with no allowance and a container with one are not walled from each other when both run hostile code.
- Containers of one user of your machine share one limit of the kernel. A container that fills its limit of open files can stop the start of your next container. Rootless podman has this with any network.

## Read more

- `docs/reference.md`: what `sealab-tether up`, `sealab-tether log` and `sealab-tether run` do, what the tether does as the monitor of podman, what the container must be, the seccomp profile of the container, UDP, inbound connections, the facts, the processes and their confinement, and the tests.
- `rfcs/0001-a-default-deny-network.md`: the problem, the prior art, and what an answer must hold.
- `rfcs/0002-the-island.md`: the mechanism.
- `rfcs/0003-allowances.md`: the language of allowances.

## Authorship and license

Claude models wrote the code and the texts of sealab-tether.
Ver directed the work and made its decisions.
The software is in the public domain, by the [Unlicense](UNLICENSE).
`examples/podman/seccomp.json` keeps the Apache License 2.0 of its origin: see `NOTICE`.
The crates that `Cargo.toml` names keep their own licenses.
