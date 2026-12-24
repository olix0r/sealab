# rasta

A default-deny network for a rootless container, with allowances that add up.

`rfcs/0001-a-default-deny-network.md` states the problem and what an answer must hold.
`rfcs/0002-the-island.md` gives the design.

## What is built

Slice 1 of RFC 0002, "The order of building": the island, the gate, the opener and the resolver, with no confinement yet.
It enforces `out tcp`, `out tls` and `out https`, and answers DNS.
It parses and compares the whole grammar.

```
rasta check [--allow A]...
rasta within --set A --of B
rasta run [--allow A]... [--facts FILE] [--nameserver ADDR]... -- podman run ARG...
```

- `check` prints the canonical text of a set, one allowance on each line. A text that does not parse gives one line on standard error and exit 2.
- `within` exits 0 when set A is within set B, and 1 when not.
- `run` runs one container in an island, and exits with podman's status. It exits 2 for a command or a set that it refuses, and 3 when the start fails or a piece ends.

The host must hold `podman`, `ip` and `nft`.

## Tests

- `cargo test` runs everything that needs no island.
- `tests/host/slice1.sh RASTA IMAGE` runs on a host with podman. It holds steps 1, 2 and 3 of "Done" in RFC 0001.
