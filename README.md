# rasta

A default-deny network for a rootless container, with allowances that add up.

`rfcs/0001-a-default-deny-network.md` states the problem and what an answer must hold.
`rfcs/0002-the-island.md` gives the mechanism.
`rfcs/0003-allowances.md` gives the language of allowances.

## What is built

Slice 1 of RFC 0002, "The order of building": the island, the gate, the opener and the resolver, with no confinement yet.
It enforces `out tcp` and `out tls`, to a name and to a place, and answers DNS.
It reads and compares the whole language.

```
rasta check [--allow A]...
rasta within [--set A]... [--of B]...
rasta ranges
rasta run [--allow A]... [--facts FILE] [--nameserver ADDR]... -- podman run ARG...
```

- One option holds one allowance. A text outside the two forms gives one line on standard error and exit 2. The line names the allowance, and the text that works when `rasta` knows it.
- `check` prints the normal text of each allowance, one on each line.
- `within` exits 0 when set A is within set B. It exits 1 when not, and names the first allowance of A that is within none of B.
- `ranges` prints the list of ranges that `public` leaves out.
- `run` runs one container in an island, and exits with podman's status. It exits 2 for a command or a set that it refuses, and 3 when the start fails or a piece ends.

A task reaches the host's loopback under `out tcp to host:PORT`. It dials `host.rasta.internal`, `10.255.255.1` or `[fd00:7261::1]`.

The host must hold `podman`, `ip` and `nft`.

## Tests

- `cargo test` runs everything that needs no island.
- `tests/host/slice1.sh RASTA IMAGE` runs on a host with podman. It holds steps 1, 2 and 3 of "Done" in RFC 0001.
