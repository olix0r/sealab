# sealab-tether

sealab-tether gives a container a network that reaches only what you name.

The network starts empty, with no routes, no DNS, and no way to reach your machine.
Each allowance adds one permission, such as "TLS to `example.com` on port 443".
sealab-tether records the connections it opens and refuses.
See "The facts" in `docs/reference.md` for which connections do not produce a fact.
An allowance is a permit-only firewall rule, so the order of allowances does not matter, and adding another never takes anything away.
A program in the container does not need changes or proxy settings.

In addition, sealab-tether replaces podman's monitor, `conmon`: it keeps both streams of a container in files of bounded size.
For networking, sealab-tether does not start containers: you, or a supervisor, create the network with `sealab-tether up` and give it to a rootless container.
sealab-tether lives in `tether/` in the [sealab](https://tangled.org/olix0r.net/sealab) repository.
sealab calls an allowance a rule, calls a named set of rules a tether, and calls an island a task's network.

## Experimental

sealab-tether is a few days old.

- Claude models wrote and reviewed it.
  No one outside the project has reviewed its security.
- Do not rely on it yet to contain untrusted code.
- The allowance language, the commands, and the format of the facts may change.
- It has run on one machine: x86_64, Linux 7.0, and podman 5.7.0.
  Its seccomp profile also supports aarch64, but nobody has run it there.

## What the host needs

- Linux 6.12 or later: sealab-tether confines its own processes with Landlock and requires Landlock ABI 6.
- Rootless podman.
  `podman unshare` starts sealab-tether for an unprivileged user, and sealab-tether refuses to run as root on the host.
- `ip` (iproute2) and `nft` (nftables) on your `PATH`.
  The Nix build includes its own.
- x86_64.
  For aarch64, see "Experimental".
- A nameserver in `/etc/resolv.conf` that a host route can reach.
  An address with a scope, such as `fe80::1%eth0`, does not count.
  `sealab-tether up` does not start without a reachable nameserver, even for a set of allowances that does not need name lookups.
- Rust 1.87 or later with Cargo, or Nix, to build sealab-tether.
  It has also built with Rust 1.98 and 1.99.
- `XDG_RUNTIME_DIR`, which rootless podman requires.

Get the source and build with Cargo:

```
git clone https://tangled.org/olix0r.net/sealab && cd sealab/tether
cargo build --release && export PATH=$PWD/target/release:$PATH
```

Or build with Nix, which includes its own `ip` and `nft`:

```
nix build ..#sealab-tether && export PATH=$PWD/result/bin:$PATH
```

The binary is then in `result/bin` in the directory where you ran the command.

`cargo test --release` runs the tests that do not need a container.
`tests/host/` contains the tests that need podman, and `demo/walk.sh` demonstrates eight design claims one by one on your machine.
See "Tests" and "The walk" in `docs/reference.md`.

## A first run

`sealab-tether up` creates the network and keeps it open, and `podman run` joins it.
The following command, for bash and from `tether/`, sets the podman options for joining that network.
`examples/podman/README.md` explains each option except `--add-host`, which gives the container a name for the host.
Set `ISLAND` in the second terminal below, where you run `podman run`.
Stay in `tether/` in that terminal because the path to the seccomp profile is relative.

```
ISLAND="--network=ns:$XDG_RUNTIME_DIR/island --dns=10.255.255.1 --dns-search=. --hosts-file=none --add-host=host.sealab.internal:10.255.255.1
  --userns=host --pid=private --ipc=private --cap-drop=NET_ADMIN,NET_RAW,SYS_ADMIN --security-opt=no-new-privileges
  --security-opt=seccomp=examples/podman/seccomp.json --ulimit=nofile=$(($(ulimit -Hn) / 4))"
```

In one terminal, start sealab-tether with one allowance.
It runs until you stop it with Ctrl-C:

```
$ podman unshare sealab-tether up --allow "out tls to example.com:443" --facts facts.jsonl --at $XDG_RUNTIME_DIR/island
ready
```

In the second terminal, run the allowed request and two requests that the allowance does not cover: a different name and plain HTTP.

```
$ podman run --rm $ISLAND docker.io/curlimages/curl -sS -o /dev/null -w '%{http_code}\n' https://example.com/
200

$ podman run --rm $ISLAND docker.io/curlimages/curl -sS https://example.org/
curl: (6) Could not resolve host: example.org

$ podman run --rm $ISLAND docker.io/curlimages/curl -sS http://example.com/
curl: (7) Failed to connect to example.com:80 after 0 ms: Could not connect to server
```

Without `--allow`, `https://example.com/` also fails with `Could not resolve host: example.com`.

The facts file contains the lookups, opened connections, and refusals, one line of JSON each.
Lookups, refusals, and UDP flows each have a rate limit: above that limit, a line records the count of facts left out.
Peer refusals and peer UDP flows have a separate rate limit from the task's.
Each run appends to the file.
Without `--facts`, sealab-tether does not write any facts.
Here are five of its lines, each without its time:

```
{"ev":"resolve","name":"example.com","type":"A","addrs":["104.20.23.154","172.66.147.243"],"allowance":"out tls to example.com:443"}
{"ev":"open","dir":"out","proto":"tls","addr":"2606:4700:10::6814:179a","port":443,"name":"example.com","allowance":"out tls to example.com:443"}
{"ev":"close","dir":"out","proto":"tls","addr":"2606:4700:10::6814:179a","port":443,"name":"example.com","up":1903,"down":6489,"ms":40}
{"ev":"refuse-name","name":"example.org","why":"no-allowance"}
{"ev":"refuse","dir":"out","proto":"tcp","addr":"104.20.23.154","port":80,"why":"no-allowance","by":"table"}
```

Stop the container when `sealab-tether up` exits, because the container loses its network.
Messages and facts refer to the container as "the task".

Stop `sealab-tether up` before you start it again with different allowances.

"Examples" in `docs/reference.md` shows two more examples: a server on your machine that the container can reach, and a server in the container that your machine can reach.

## Allowances

An allowance has one of two forms: `out PROTOCOL to WHERE:PORTS` or `in PROTOCOL PORT from WHERE`.
Allowances add up.
Separate multiple allowances with semicolons in one `--allow` flag, or pass `--allow` more than once.

| Allowance | What it permits |
|---|---|
| `out tls to example.com:443` | TLS to that name on port 443, plus DNS lookups for that name. The connection goes to an address from that lookup and must start with a TLS hello whose plain Server Name Indication (SNI) is `example.com`. |
| `out tls to *.example.com:443` | TLS on port 443 and DNS lookups for each name below `example.com`, with the same address and SNI checks. |
| `out tls to public:443` | TLS to any public address on port 443, plus DNS lookups for any name. Plain HTTP on port 443 is refused. |
| `out tcp to 10.0.0.0/8:5432` | TCP to any address in the prefix on port 5432. sealab-tether does not inspect the bytes. |
| `out tcp to host:8080` | TCP to a server on your machine's loopback interface. The container reaches it as `host.sealab.internal` at `10.255.255.1`. |
| `out udp to time.cloudflare.com:123` | UDP to that name on port 123. |
| `in tcp 8080 from host` | The container listens on port 8080, and programs on your machine reach it at `127.0.0.1:8080`. |
| `in udp 4433 from public` | Any public address can send UDP to port 4433 on your machine, and the container receives it. |

- **Where** is `public`, `host`, or a prefix such as `192.168.0.0/16` or `[fd00::]/8`.
  After `to`, it can also be a name, such as `example.com` or `*.example.com`.
  A peer after `from` cannot be a name.
- `public` matches every address except the private, loopback, and other special ranges that `sealab-tether ranges` prints.
  Only a prefix reaches a private address, and only `host` reaches your own machine.
- A `tls` allowance for a name verifies three things: the connection goes to an address from looking up that name, it starts with a TLS hello, and the hello's plain SNI matches that name.
  A hello with the `encrypted_client_hello` (ECH) extension passes by its plain SNI.
  An address that serves many names lets a client reach them by other means, such as the HTTP `Host` header, and sealab-tether does not see that.
- **Ports** can be a single port or a range, such as `8000-8999`.
  You must always specify the port.
- An `in` allowance claims the specified port on your machine for one container.
  A second container that claims the same port does not start.
- sealab-tether binds a claimed port to every address on your machine, so other machines on your network see the port as open.
  Only a peer that the allowance permits reaches the container; sealab-tether resets every other peer before reading a byte.
  Your machine's firewall applies as it does to any program.
- Claiming a port below 1024 requires root to configure `net.ipv4.ip_unprivileged_port_start`.
  `sealab-tether check` does not test this setting; `sealab-tether up` reports this and stops.
- DNS does not need its own allowance.
  sealab-tether answers lookups for any name that an allowance covers, and for every name when there is an allowance to `public`.

`sealab-tether check --allow "…"` reads a set of allowances and prints it, or reports what is wrong and what to write.
It reads only the text and does not try anything on your machine.

```
$ sealab-tether check --allow "out tls to public:443; in tcp 8080 from host"
out tls to public:443; in tcp 8080 from host
$ sealab-tether check --allow "out https to example.com"
sealab-tether: allowance 1: "out https to example.com": no protocol "https". Write: out tls to example.com:443
```

`sealab-tether within --set A --of B` exits 0 when every allowance in A is within B, and exits 1 when not.

## What you must hold

sealab-tether does not see your container, so it cannot refuse a container that has a way around it.
The wall holds only when the container has the options that `examples/podman/README.md` lists; that file explains the reason for each option.
In short: no second network, no network capabilities, its own namespaces except for podman's user namespace, the seccomp profile, and a limit on open files.
"What the container must be" in `rfcs/0002-the-island.md` states these requirements for any runtime.

## What it does not do

- sealab-tether carries only TCP and UDP over IPv4 and IPv6.
  `ping` and every other protocol fail.
- It does not support DNS over TCP.
  A DNS response that does not fit in one datagram fails.
- It does not look inside TLS.
  Because of this, an allowance by name cannot guarantee which site answers.
  Inside the connection, a client can still ask a server that serves several names for another name using the HTTP `Host` header.
- It reads only the first TLS hello of a connection.
  A server can request a second hello (`HelloRetryRequest`), and sealab-tether does not read the server name in that second hello.
- QUIC runs over UDP, so an allowance for QUIC uses `udp`.
  A `udp` allowance for a name checks only the address.
- One sealab-tether process, the opener, decides and opens each connection on your machine's network.
  If an attacker took over that process, it could send UDP anywhere and send TCP to any address on the ports in your allowances.
  "The wall behind" in `rfcs/0002-the-island.md` explains what still holds then and what does not.
- It does not stop two containers from cooperating.
  sealab-tether controls the network, and its seccomp profile blocks other socket families and the kernel keyring.
  Two containers on one kernel can still pass bytes to each other in other ways, such as through locks on a device file that both can access.
  As a result, a container with no allowances and a container with an allowance are not walled off from each other when both run hostile code.
- Containers belonging to one user on your machine share a single kernel limit.
  A container that reaches its open-file limit can prevent your next container from starting.
  Rootless podman has this behavior with any network.

## Read more

- `docs/reference.md`: what `sealab-tether up` does, what the tether does as podman's monitor, what the container must be, the container's seccomp profile, UDP, inbound connections, the facts, the processes and their confinement, and the tests.
- `rfcs/0001-a-default-deny-network.md`: the problem, the prior art, and what a solution must satisfy.
- `rfcs/0002-the-island.md`: the mechanism.
- `rfcs/0003-allowances.md`: the allowance language.
- `rfcs/0004-a-namespace-for-the-task-alone.md`: a proposal, not built, to give the task a network namespace of its own.

## Authorship and license

Claude models wrote sealab-tether's code and text.
Ver directed the work and made the decisions.
The software is in the public domain under the [Unlicense](UNLICENSE).
`examples/podman/seccomp.json` retains its original Apache License 2.0; see `NOTICE`.
The crates listed in `Cargo.toml` keep their own licenses.
