# rasta

rasta runs a rootless podman container that reaches only what you name.
The container starts with no network at all: no route, no DNS, no way to the host.
Each allowance that you give adds one thing, such as "TLS to `example.com` on port 443", and rasta records each connection that it opens or refuses.

It is written in Rust, and it takes the place that `pasta` or `slirp4netns` has for a rootless container.

## Experimental

rasta is a few days old.

- Claude models wrote it and reviewed it. No person outside the project has reviewed its security.
- Do not rely on it yet to hold code that you do not trust.
- The language of allowances, the commands and the form of the facts may change.
- It has run on one machine: x86_64, Linux 7.0, podman 5.7.0. It builds a profile for aarch64, and nobody has run it there.

## What the host needs

- Linux 6.12 or later: rasta confines its own processes with Landlock, and needs its ABI 6.
- Rootless podman. rasta runs as a plain user and refuses to run as root.
- `ip` (iproute2) and `nft` (nftables) on your `PATH`. The build by Nix brings its own.
- x86_64. For aarch64, see "Experimental".
- Rust with cargo, or Nix, for the build. It has built with Rust 1.98 and 1.99.
- `XDG_RUNTIME_DIR`, as rootless podman needs it.

Get the source, and build with cargo:

```
git clone https://tangled.org/olix0r.net/rasta && cd rasta
cargo build --release && export PATH=$PWD/target/release:$PATH
```

Or build with Nix, which brings its own `ip` and `nft`:

```
nix build && export PATH=$PWD/result/bin:$PATH
```

`cargo test --release` runs the tests that need no container.
`tests/host/` holds the tests that need podman, and `demo/walk.sh` shows eight claims of the design one by one on your machine: see `docs/reference.md`, "Tests" and "The walk".

## A first run

Write the `podman run` command that you know after `--`, and give the allowances before it.
rasta gives the container its network, so the command names none: no `--network` and no `-p`.

One allowed request:

```
$ rasta run --allow "out tls to example.com:443" --facts facts.jsonl -- \
    podman run --rm docker.io/curlimages/curl -sS -o /dev/null -w '%{http_code}\n' https://example.com/
200
```

The same allowance, and three requests that it does not cover: another name, plain HTTP, and no allowance at all.

```
$ rasta run --allow "out tls to example.com:443" --facts facts.jsonl -- \
    podman run --rm docker.io/curlimages/curl -sS https://example.org/
curl: (6) Could not resolve host: example.org

$ rasta run --allow "out tls to example.com:443" --facts facts.jsonl -- \
    podman run --rm docker.io/curlimages/curl -sS http://example.com/
curl: (7) Failed to connect to example.com:80 after 0 ms: Could not connect to server

$ rasta run -- podman run --rm docker.io/curlimages/curl -sS https://example.com/
curl: (6) Could not resolve host: example.com
```

The file of facts holds one line of JSON for each lookup, each opening and each refusal.
Lookups, refusals and UDP flows have a rate: above it, a line holds the count of those that are left out.
Each run adds to the file. A run with no `--facts` writes no fact.
These are five of its lines, each without its time:

```
{"ev":"resolve","name":"example.com","type":"A","addrs":["104.20.23.154","172.66.147.243"],"allowance":"out tls to example.com:443"}
{"ev":"open","dir":"out","proto":"tls","addr":"2606:4700:10::6814:179a","port":443,"name":"example.com","allowance":"out tls to example.com:443"}
{"ev":"close","dir":"out","proto":"tls","addr":"2606:4700:10::6814:179a","port":443,"name":"example.com","up":1903,"down":6489,"ms":40}
{"ev":"refuse-name","name":"example.org","why":"no-allowance"}
{"ev":"refuse","dir":"out","proto":"tcp","addr":"104.20.23.154","port":80,"why":"no-allowance","by":"table"}
```

`rasta run` exits with the status of the container.
It ends the container when you end `rasta`.
Messages and facts call the container "the task".

A server on your machine, which the container reaches by the name `host.rasta.internal`:

```
$ python3 -m http.server 8000 --bind 127.0.0.1 &
$ rasta run --allow "out tcp to host:8000" -- \
    podman run --rm docker.io/curlimages/curl -sS -o /dev/null -w '%{http_code}\n' http://host.rasta.internal:8000/
200
```

A server in the container, which your machine reaches. The command has no `-p`: the allowance is the port.

```
$ rasta run --allow "in tcp 8080 from host" -- \
    podman run --rm --entrypoint sh docker.io/curlimages/curl -c \
    "printf 'HTTP/1.0 200 OK\r\n\r\nhello from the container\n' | nc -l -p 8080" &
$ curl -sS http://127.0.0.1:8080/
hello from the container
```

`nc` also prints the request of `curl` on the terminal of the container.

## Allowances

An allowance has one of two forms: `out PROTOCOL to WHERE:PORTS`, or `in PROTOCOL PORT from WHERE`.
Allowances add up. Put a comma between them in one `--allow`, or give `--allow` more than once.

| Allowance | What it permits |
|---|---|
| `out tls to example.com:443` | TLS to that name on port 443, and the lookup of the name. The connection must start with a TLS hello that names `example.com`. |
| `out tls to *.example.com:443` | The same for each name below `example.com`. |
| `out tls to public:443` | TLS to any public address on port 443, and the lookup of any name. Plain HTTP on that port is refused. |
| `out tcp to 10.0.0.0/8:5432` | TCP to each address of the prefix, on that port. rasta does not look at the bytes. |
| `out tcp to host:8080` | TCP to a server on the loopback of your machine. The container calls it `host.rasta.internal`, at the address `10.255.255.1`. |
| `out udp to time.cloudflare.com:123` | UDP to that name on that port. |
| `in tcp 8080 from host` | The container listens on port 8080, and programs on your machine reach it at `127.0.0.1:8080`. |
| `in udp 4433 from public` | Any public address sends UDP to port 4433 of your machine, and the container gets it. |

- **Where** is a name, `public`, `host`, or a prefix such as `192.168.0.0/16` or `[fd00::]/8`.
- `public` is every address except the private, loopback and other special ranges, which `rasta ranges` prints. Only a prefix reaches a private address, and only `host` reaches your own machine.
- **Ports** are one port or a range, such as `8000-8999`. The port is always written.
- An `in` allowance claims its port of your machine for one container. A second container that claims the same port does not start.
- rasta binds a claimed port on every address of your machine, so another machine on your network sees that the port is open. Only a peer that the allowance names reaches the container; rasta resets each other peer before it reads a byte. A firewall of your machine applies as it does to any program.
- A claimed port below 1024 needs a setting by root (`net.ipv4.ip_unprivileged_port_start`). `rasta check` does not test this; `rasta run` says so and stops.
- DNS needs no allowance of its own. rasta answers the lookup of a name that an allowance covers, and of every name under `public`.

`rasta check --allow "…"` reads a set and prints it, or says what is wrong and what to write.
It reads the text alone, and tries nothing on your machine.

```
$ rasta check --allow "out tls to public:443, in tcp 8080 from host"
out tls to public:443, in tcp 8080 from host
$ rasta check --allow "out https to example.com"
rasta: allowance 1: "out https to example.com": no protocol "https". Write: out tls to example.com:443
```

`rasta within --set A --of B` exits 0 when each allowance of A is within B, and 1 when not.

## What it does not do

- It runs one `podman run` in the foreground. It refuses `-d`, `--restart`, `--pod` and `--privileged`.
- It carries TCP and UDP of IPv4 and IPv6. `ping` and every other protocol fail.
- It has no DNS over TCP. A DNS answer that does not fit in one datagram is a failure.
- It does not look into TLS. Under an allowance by name, what the provider serves behind that name is outside the wall.
- One process of rasta, the opener, decides and opens each connection on the network of your machine. If an attacker took over that process, it could send UDP anywhere and TCP to any address on the ports of your allowances. `rfcs/0002-the-island.md`, "The wall behind", says what holds then and what does not.
- It does not stop two containers that work together. rasta holds the network, and its seccomp profile closes the other socket families and the kernel's keyring. Two containers on one kernel can still pass bytes to each other in other ways, for example by locks on a device file that both hold. So a container with no allowance and a container with one are not walled from each other when both run hostile code.
- Containers of one user of your machine share one limit of the kernel. A container that fills its limit of open files can stop the start of your next container. Rootless podman has this with any network.

## Read more

- `docs/reference.md`: what `rasta run` adds to the command and what it refuses, the seccomp profile of the container, UDP, inbound connections, the facts, the processes and their confinement, and the tests.
- `rfcs/0001-a-default-deny-network.md`: the problem, the prior art, and what an answer must hold.
- `rfcs/0002-the-island.md`: the mechanism.
- `rfcs/0003-allowances.md`: the language of allowances.

## Authorship and license

Claude models wrote the code and the texts of this repository.
Ver directed the work and made its decisions.
The software is in the public domain, by the [Unlicense](UNLICENSE).
`examples/podman/seccomp.json` keeps the Apache License 2.0 of its origin: see `NOTICE`.
The crates that `Cargo.toml` names keep their own licenses.
