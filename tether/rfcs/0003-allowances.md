# RFC 0003: allowances

The program that this RFC names `rasta` has the name `sealab-tether` now.

Status: `sealab-tether` is built to this language.
It reads each form, and `sealab-tether within` compares two sets as "Union and within" says.

This RFC gives the language in which a person, an agent or a supervisor says what a task's network may do.
It is the interface of rasta.
RFC 0002 gives the mechanism that enforces it.

## Summary

A network is a set of allowances.
The empty set is no network.
Each allowance adds, and none removes.
An allowance is a firewall rule that can only permit, so the order of two does not matter, and one more never takes anything away.
Each line here is one allowance:

```
out tls to api.example.com:443
out tls to *.example.org:443
out tls to public:443
out tcp to 192.0.2.7:22
out tcp to host:3000
out udp to 203.0.113.7:4433
in tcp 8080 from 192.168.1.0/24
in udp 4433 from public
```

- There are two forms, one for each direction, and no part of a form is optional.
- Each form reads as a sentence: the direction, the protocol, and the other end.
- A wide allowance looks wide. No short text means "everything".
- One meaning has one text. `rasta` prints that text in facts and in errors, so each can be pasted back as a request. It reads a longer spelling of the same thing, such as `/32` or `22-22`, and prints the shorter one.

## The forms

```
set    = [ allow *( ";" allow ) [ ";" ] ]
allow  = "out" ( "tcp" / "udp" / "tls" ) "to" ( name / place ) ":" ports
       / "in"  ( "tcp" / "udp" ) port "from" place
name   = [ "*." ] label 1*( "." label )
place  = "public" / "host" / prefix
prefix = ipv4 [ "/" bits ] / "[" ipv6 "]" [ "/" bits ]
ports  = port [ "-" port ]
```

- A `label` is `a` to `z`, `0` to `9` and `-`, in lower case. A name holds at least one dot and no final dot, and it is not an address. So each word without a dot belongs to the language, and a later word changes no old text.
- A `port` is 1 to 65535. A range states the low port first, and holds both ends.
- A prefix has no bit below its length. An IPv6 address always stands in brackets. A prefix within the loopback range is refused, and the error says `host`. A prefix within an IPv6 range that holds an IPv4 address is refused, and the IPv4 prefix states it.
- A semicolon separates two allowances, and one may end the last. White space, a line end among it, is free before and after each allowance, so a set is one line or many. `rasta` prints a set on one line with `; ` between its allowances.
- A set with another sign between two allowances, such as a comma or a line end alone, is refused, and the error gives the text with semicolons when `rasta` knows it.
- `rasta` refuses a set that holds a text outside these forms. It skips nothing.

## What each part means

**`out`: the task opens.** The answers return. **`in`: a peer opens**, and the task answers that peer for as long as the flow lives. The direction says who opens, not which way data flows.

**`tcp` and `udp`** are the protocols, with the ports that the task may reach.
Nothing looks at what they carry.

**`tls`** is TCP whose first bytes are a TLS ClientHello.
To a name, the plain server name of the ClientHello must be that name, with or without the extension `encrypted_client_hello`. To a place, any server name or none passes.
- A connection that starts with anything else is refused: plain HTTP, SSH, a protocol of the task's own.
- rasta checks the ClientHello and no more. It does not check the server's certificate; the program in the task does that. It does not check what follows the hello, so a program and a server that work together can pretend. `tls` stops a plain protocol and a wrong name; it does not stop a program that means to deceive.
- The language has no word for a protocol above TLS. "HTTPS" is `tls` to port 443.

**A name** is that name alone, and `*.example.org` is each name below `example.org` at any depth, and not `example.org` itself.
- An allowance to a name holds this: the connection ends at an address that the host's nameserver gave for that name. For `tls`, the connection also starts with a ClientHello whose plain server name is that name.
- It does not hold which site behind a shared address answers. RFC 0002, "Names", says why.
  An address that serves many names lets a client reach them by other means, such as the HTTP header `Host`, and no rule sees that.
- An allowance by name trusts the owner of the name's zone, who can point the name at any public address.
- The stated name counts. A name on its chain of CNAMEs needs no allowance and gets none. A redirect to another name needs an allowance of its own.

**`public`** is a kind of address, and no place: each address outside the list of ranges below.
A machine on the same LAN with a global IPv6 address is public.

**`host`** is the host itself.
After `to`, it is the host's loopback. The task reaches it at `10.255.255.1`, at `[fd00:7261::1]`, or by the name `host.sealab.internal`, and only a `host` allowance permits the lookup of that name.
The older name `host.rasta.internal` still works.
After `from`, it is a peer that runs on the host.
No other text reaches the host: a prefix and `public` never match an address that the host's kernel holds (R7).
An address outside the host that a router forwards to the host is not the host's; the host's own firewall must close that.

**A prefix** is each address in it, less the host's own, less the unspecified, multicast and broadcast addresses, and less each IPv6 address that holds an IPv4 address.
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
- An answer keeps each address that the set can reach: a public one by the name, and another one when a prefix after `to` in the set holds it. So a private host is reached by name with two allowances: one for the name, one for its prefix. The set reaches no loopback, unspecified, multicast or broadcast address, no address that the host holds, and no address in the form `::ffff:a.b.c.d`, so an answer keeps none of these. RFC 0002, "Names", says more.

## The list of ranges

`public` leaves out each range that is not globally reachable:

- IPv4: `0.0.0.0/8`, `10.0.0.0/8`, `100.64.0.0/10`, `127.0.0.0/8`, `169.254.0.0/16`, `172.16.0.0/12`, `192.0.0.0/24`, `192.0.2.0/24`, `192.168.0.0/16`, `198.18.0.0/15`, `198.51.100.0/24`, `203.0.113.0/24`, `224.0.0.0/3`.
- IPv6: `[::]/96`, `[100::]/64`, `[2001:db8::]/32`, `[fc00::]/7`, `[fe80::]/10`, `[fec0::]/10`, `[ff00::]/8`.
- IPv6 that holds an IPv4 address: `[::ffff:0:0]/96`, `[::ffff:0:0:0]/96`, `[64:ff9b::]/96`, `[64:ff9b:1::]/48`, `[2001::]/32`, `[2002::]/16`.

`sealab-tether ranges` prints the list.
A change of the list is a change of the language, and comes with a new version of `rasta`.

## Union and within

- **Union** is the two sets, one after the other (R2).
- **A is within B** when each allowance of A is within one allowance of B (R3). The check reads the two texts alone.

One allowance is within another when each of these holds:

1. The direction is the same.
2. The protocol is the same. Or the first is `tls` and the second is `tcp`.
3. The ports of the first are within the ports of the second. For `in`, the port is the same.
4. The other end of the first is within the other end of the second:
   - a name within itself, within a `*.` name above it, and within `public`;
   - a `*.` name within itself, within a `*.` name above it, and within `public`;
   - a prefix within a prefix that holds it, and within `public` when it meets no range of the list;
   - `public` within `public`, and `host` within `host`.

- The check is sound: when it says yes, B permits each opening and each lookup that A permits.
- It is not complete: it says no to a range of ports that two allowances of B cover only together.
- `sealab-tether within` exits 0 for yes, 1 for no, and 2 for a text that it cannot read.

## What the language does not say

| Wish | Why not |
|---|---|
| "except", an order, a priority | allowances only add; the lender states what it wants |
| a path, a method, a header | rasta opens no TLS (RFC 0001, R5) |
| a program, such as "iroh" | a supervisor names a set; the set says what the program needs |
| a symbolic place, such as "lan" | a prefix states it |
| a rate, a count, a time | the task's life is the time; counts do not add up |
| QUIC or HTTP/3 by name | `udp` to a name checks the address alone |
| an address of the host other than its loopback | no case yet; a form for it can come |
| a port of the task that differs from the claimed port | two such allowances would need an order |

## Where the texts stand

- **A command:** `sealab-tether up --allow 'out tls to relay.example.net:443; in udp 4433 from public' --at PATH`. One option holds a set, and several options add up.
- **A fact:** the member `allowance` holds the text of the allowance that permitted the opening.
- **An error** names the place of the fault, and the text that works when `rasta` knows it:

```
sealab-tether: allowance 2: "out https to example.com": no protocol "https". Write: out tls to example.com:443
sealab-tether: allowance 1: "out tcp to localhost:5432": "localhost" is the task itself. For the host, write: out tcp to host:5432
sealab-tether: "out tcp to 192.0.2.7:22" is not within the lent set: "out tls to public:443"
```

- **A supervisor** gives a set a name, and lends the name.
  `sealab-tether within` serves a supervisor that also lends a narrower set.
  sealab lends a tether whole, and does not narrow it. "Outbound HTTPS" and "iroh behind its relay" are such names. The language holds no names of sets.

## A form that is not taken

A form of URLs, such as `https://api.example.com` and `tcp://:8080?from=192.168.1.0/24`, has no space and a familiar shape.
It promises a protocol that nothing enforces, it has no natural shape for `in`, and a fact in it reads as the URL that a task fetched.

## Open questions

- **`public` for all lookups.** Should a set be able to say "TLS to any public address, but lookups of these zones only"? Today `public` opens each lookup, and a lookup carries data out.
- **The first form to add**, on a real case: `host` with an address.
