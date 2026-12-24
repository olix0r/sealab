# RFC 0003: allowances

This RFC gives the language in which a person, an agent or a supervisor says what a task's network may do.
It is the interface of rasta.
RFC 0002 gives the mechanism that enforces it.

## Summary

A network is a set of allowances.
The empty set is no network.
Each allowance adds, and none removes.

```
out https to api.example.com
out https to *.example.org
out https to public
out tcp to 192.0.2.7:22
out tcp to host:3000
out udp to 203.0.113.7:4433
in tcp 8080 from 192.168.1.0/24
in udp 4433 from public
```

- There are three forms, and no part of a form is optional.
- Each form reads as a sentence: the direction, the protocol, and the other end.
- A wide allowance looks wide. No short text means "everything".
- One meaning has one text. `rasta` prints that text in facts and in errors, so each can be pasted back as a request.

## The forms

```
set    = [ allow *( newline allow ) ]
allow  = "out" "https" "to" ( name / "public" )
       / "out" ( "tcp" / "udp" ) "to" ( name / place ) ":" ports
       / "in"  ( "tcp" / "udp" ) port "from" place
name   = [ "*." ] label 1*( "." label )
place  = "public" / "host" / prefix
prefix = ipv4 [ "/" bits ] / "[" ipv6 "]" [ "/" bits ]
ports  = port [ "-" port ]
```

- A `label` is `a` to `z`, `0` to `9` and `-`, in lower case. A name holds at least one dot and no final dot, and it is not an address. So each word without a dot belongs to the language, and a later word changes no old text.
- A `port` is 1 to 65535. A range states the low port first, and holds both ends.
- A prefix has no bit below its length. An IPv6 address always stands in brackets. An IPv6 form that holds an IPv4 address is refused.
- `rasta` refuses a set that holds a text outside these forms. It skips nothing.

## What each part means

**`out`: the task opens.** The answers return. **`in`: a peer opens**, and the task answers that peer for as long as the flow lives. The direction says who opens, not which way data flows.

**`https`** is TCP to port 443 whose first bytes are a TLS ClientHello.
With a name, the ClientHello must state that name.
Nothing checks HTTP, and nothing checks the server's certificate: the program in the task does that.

**`tcp` and `udp`** are the protocols, with the ports that the task may reach.

**A name** is that name alone, and `*.example.org` is each name below `example.org` at any depth, and not `example.org` itself.
- An allowance to a name holds this: the connection ends at an address that the host's nameserver gave for that name. For `https`, the ClientHello also states the name.
- It does not hold which site behind a shared address answers. RFC 0002, "Names", says why.
- An allowance by name trusts the owner of the name's zone, who can point the name at any public address.
- The stated name counts. A name on its chain of CNAMEs needs no allowance and gets none. A redirect to another name needs an allowance of its own.

**`public`** is a kind of address, and no place: each address outside the list of ranges below.
A machine on the same LAN with a global IPv6 address is public.

**`host`** is the host itself.
After `to`, it is the host's loopback, and the task reaches it at one fixed address that `rasta` states.
After `from`, it is a peer that runs on the host.
No other text reaches the host: a prefix and `public` never match an address that the host's kernel holds (R7).
An address outside the host that a router forwards to the host is not the host's; the host's own firewall must close that.

**A prefix** is each address in it, less the host's own and less the unspecified address.
A private address is reached by its prefix and by no other text.

**The port of `in`** is a port of the host, on each of its addresses, and the task listens on the same number.
The set claims it for this task alone: a second task that claims it does not start.
Two `in` allowances for one port are one claim, and their sources add up.
For UDP, `from` matches what the packet says, and a source can be forged; the task's own protocol must authenticate.
A datagram that the task sends from a claimed port leaves from that port of the host.

## Lookups

An allowance to a name permits the lookup of that name.
An allowance to a `*.` name permits the lookup of each name below it.
An allowance to `public` permits each lookup.
A prefix and `host` permit none.

- A task with no such allowance resolves nothing.
- A lookup carries data to the nameserver of the name's zone. So `public` lets a task send data to any zone, and a `*.` name to that zone.
- Port 53 is the gate's. A packet to port 53 of any address is a lookup under this rule, whatever an allowance says.
- An answer keeps each address that the set can reach: a public one by the name, and another one when a prefix of the set holds it. So a private host is reached by name with two allowances: one for the name, one for its prefix.

## The list of ranges

`public` leaves out: `0.0.0.0/8`, `10.0.0.0/8`, `100.64.0.0/10`, `127.0.0.0/8`, `169.254.0.0/16`, `172.16.0.0/12`, `192.0.0.0/24`, `192.168.0.0/16`, `198.18.0.0/15`, `224.0.0.0/3`, `[::]/127`, `[fc00::]/7`, `[fe80::]/10`, `[ff00::]/8`, and each IPv6 range that holds an IPv4 address.
`rasta ranges` prints the list.
A change of the list is a change of the language, and comes with a new version of `rasta`.

## Union and within

- **Union** is the two sets, one after the other (R2).
- **A is within B** when each allowance of A is within one allowance of B (R3). The check reads the two texts alone.

One allowance is within another when each of these holds:

1. The direction is the same.
2. The protocol is the same. Or the first is `https` and the second is `tcp` with port 443 in its ports.
3. The ports of the first are within the ports of the second. For `in`, the port is the same.
4. The other end of the first is within the other end of the second:
   - a name within itself, within a `*.` name above it, and within `public`;
   - a `*.` name within itself, within a `*.` name above it, and within `public`;
   - a prefix within a prefix that holds it, and within `public` when it meets no range of the list;
   - `public` within `public`, and `host` within `host`.

- The check is sound: when it says yes, B permits each opening and each lookup that A permits.
- It is not complete: it says no to a range of ports that two allowances of B cover only together.
- `rasta within` exits 0 for yes, 1 for no, and 2 for a text that it cannot read.

## What the language does not say

| Wish | Why not |
|---|---|
| "except", an order, a priority | allowances only add; the lender states what it wants |
| a path, a method, a header | rasta opens no TLS (RFC 0001, R5) |
| a program, such as "iroh" | a supervisor names a set; the set says what the program needs |
| a symbolic place, such as "lan" | a prefix states it |
| a rate, a count, a time | the task's life is the time; counts do not add up |
| QUIC or HTTP/3 by name | `udp` to a name checks the address alone |
| TLS by name on another port | `tcp` to the name, with no check of the server name; a form for it can come |
| an address of the host other than its loopback | no case yet; a form for it can come |
| a port of the task that differs from the claimed port | two such allowances would need an order |

## Where the texts stand

- **A command:** `rasta run --allow 'out https to api.example.com' --allow 'in tcp 8080 from host' -- …`. One option holds one allowance.
- **JSON:** a set is an array of strings, one allowance in each.
- **A fact:** the member `allowance` holds the text of the allowance that permitted the opening.
- **An error** names the place of the fault, and the text that works when `rasta` knows it:

```
rasta: allowance 2: "out http to example.com:80": no protocol "http". Write: out tcp to example.com:80
rasta: allowance 1: "out tcp to localhost:5432": "localhost" is the task itself. For the host, write: out tcp to host:5432
rasta: "out tcp to 192.0.2.7:22" is not within the lent set: "out https to public"
```

- **A supervisor** gives a set a name, lends the name, and lends a narrower set of a name that it holds. A bundle such as "iroh behind its relay" is such a name. The language holds no names of sets.

## The other form

A second form writes each allowance as a URL, with no space:

| This RFC | As a URL |
|---|---|
| `out https to api.example.com` | `https://api.example.com` |
| `out https to public` | `https://*` |
| `out tcp to 192.168.1.20:22` | `tcp://192.168.1.20:22` |
| `out tcp to host:3000` | `tcp://localhost:3000` |
| `out udp to public:1-65535` | `udp://*:*` |
| `in tcp 8080 from 192.168.1.0/24` | `tcp://:8080?from=192.168.1.0/24` |

- For it: an agent knows the shape; a text has no space, so it stands unquoted in more places.
- Against it:
  - it reads as a URL and is none, and a path is refused;
  - a fact reads as the URL that a task fetched;
  - `*` reads as "all" and means "public";
  - `localhost` reads as the task and means the host;
  - ingress has no natural shape;
  - a prefix inside it needs a parser of our own in any case.
- This RFC takes the form of words. The meaning is the same in both, and the parser is one module.

## Open questions

- **Words, or URLs?** See "The other form".
- **`public` for all lookups.** Should a set be able to say "HTTPS to any public address, but lookups of these zones only"? Today `public` opens each lookup, and a lookup carries data out.
- **The first forms to add**, on a real case: `host` with an address; TLS by name on another port.
