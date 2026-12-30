# How sealab works

sealab runs each agent in a realm: a closed set of services, images, networks, devices, volumes, and tethers that you grant, with resource limits.
Each program in a realm is a task, running in a rootless podman container as a systemd unit.
A task can access only what its realm grants.
This boundary matters because an agent runs unreviewed code and may follow text placed in its path.

![Host running realm reef. A task in reef calls /infer/messages, which a bind routes to the host's /anthropic service. Because reef has no tether, the task has no network access. The host also has /git/sealab, which reef cannot access.](overview.svg)

The sessions below ran in order on one host after [the install guide](../install.md), starting without a realm `reef` (`sealab realm remove reef` removes the one from the guide).
That host has more than a new install: `curl` and `python3` in its `agent` image, `jq`, a local model at `/inkspren`, a git service at `/git/sealab`, a tether `/net/crates`, and a bridge.

## Realms and binds

A realm starts empty.
A bind is the only way to give it a service (an API that tasks call by path): the bind maps a path in the realm to that service.

```console
$ sealab realm new reef --bind /infer/messages=/anthropic --bind /sys/service \
    --env SEALAB_PROXY_ANTHROPIC_SERVICE=/infer/messages --image agent --memory 2G --cpus 2
realm   reef
id      idulgfbz
limits  memory 2G, processes 512, cpus 2, live -

SERVICE          PROTOCOL                      SOURCE
/infer/messages  anthropic.com/messages/v1     /svc/ant/anthropic
/sys/service     sealab.olix0r.net/service/v1  /sys/service

IMAGE  SOURCE
agent  localhost/sealab-work-agent:dev

VARIABLE                        VALUE
SEALAB_PROXY_ANTHROPIC_SERVICE  /infer/messages

$ sealab task run --realm reef agent -- claude 'What can you reach from here? Try https://example.com. Answer in two short lines.' 2>/dev/null
I couldn't reach https://example.com: the name doesn't resolve (curl error 6), and realm `reef` shows no tethers.
The realm does list two services, `/infer/messages` (the Anthropic Messages API) and `/sys/service` (service discovery); I didn't test calls to the model service.
```

`reef` has two services, one image, and three limits: the two you set, and a default of 512 processes for a realm directly below the root.
`/infer/messages` is the model, and `/sys/service` lets a task list what its realm has.
The agent can reach the model, but it has no network access.
The host also runs `/git/sealab`, a git service the agent cannot see because you did not bind it into `reef`.
On this host, `/anthropic` is itself a bind to a daemon (a standing order to run a task) in the realm `svc/ant`, shown under `SOURCE`.

The path `/infer/messages` says what the agent needs: a service that speaks the Messages API.
The bind says which service that is.
Only the service `/anthropic` knows the provider and has its key, so you can bind the same path to [another service](#one-path-another-provider) and the task does not change.
`sealab-proxy`, which passes the harness's calls to the realm ([Credentials](#credentials)), looks for the model at `/model/anthropic` unless a variable names another path, which `--env` does here.

**Each task uses its own Unix socket as its identity.**
A task calls every service over its own Unix socket, and sealab identifies the caller by that socket and not by a credential in the request.
Because rootless containers share one host user, a shared socket cannot tell callers apart.
<!-- docs/epochs/2026-11-19-autechre.md, "Attenuation"; docs/realm-contract.md, "The socket" -->

### Nested realms

Bind `/sys/realm` into a realm to let its tasks create child realms, and `/sys/task` to let them run tasks.
A task can lend a child realm only what its own realm has, or less.

![Child realm helper inside reef. A bind maps /infer/messages in helper to /infer/messages in reef, which binds to /anthropic on the host. The host also has /git/sealab, which reef cannot access or lend to helper.](realms.svg)

```console
$ sealab realm bind reef --bind /sys/realm --bind /sys/task
…
SERVICE          PROTOCOL                      SOURCE
/infer/messages  anthropic.com/messages/v1     /svc/ant/anthropic
/sys/realm       sealab.olix0r.net/realm/v1    /sys/realm
/sys/service     sealab.olix0r.net/service/v1  /sys/service
/sys/task        sealab.olix0r.net/task/v1     /sys/task
…

$ sealab task run --realm reef agent -- sealab realm new helper --bind /infer/messages --image agent --memory 4G
realm   helper
id      99ck9fau
limits  memory 4G, processes -, cpus -, live -
…

$ sealab task run --realm reef agent -- sealab realm bind helper --bind /git/sealab
sealab: not_found: the caller holds no name /git/sealab to bind; the caller holds /infer/messages, /sys/realm, /sys/service, /sys/task
task 33yq96uz failed, exit 1

$ sealab task run --realm reef/helper agent -- python3 -c 'bytearray(3 << 30)'
task maqnwqhf failed, exit 137
```

A task in `reef` creates `helper` and lends it the model.
`helper` does not get the variables of `reef`, so a harness in `helper` needs the same `--env`.
It cannot bind `/git/sealab` because `reef` does not have it.
A nonexistent service returns the same `not_found` error.
`helper` asks for 4 GiB, but `reef` is capped at 2 GiB, so the kernel OOM-kills the task in `helper` that allocates 3 GiB.

**One limit caps the whole realm subtree.**
A per-container limit does not cap how many containers a task can start.
Each realm is a systemd slice (a cgroup) inside its parent's slice, so any limit or stop applies to every task below it.
<!-- docs/epochs/2026-11-19-autechre.md, "From the Codex security review" and "The realm tree as the identity"; internal/runner/systemd.go, Systemd.Stop -->

## Credentials

A provider's inference service reads the provider's credential from a key file on the host, so the agent calling the model never has it.
It strips any header that could carry a credential, adds the credential, and forwards the call.

![A task in reef has no API key and calls /infer/messages. A bind routes the call to /anthropic, which adds the key before calling api.anthropic.com. The same path can be bound to /inkspren, a local model, instead.](credentials.svg)

```console
$ sealab task run --realm reef agent -- claude 'Run this script, and reply with its exact output, with no code fence and no other word:
env | grep ^ANTHROPIC_
echo "variables with a key: $(env | grep -c sk-ant-)"
echo "files with a key: $(grep -rIlE "sk-ant-[a-z0-9]" / --exclude-dir=proc --exclude-dir=sys 2>/dev/null | wc -l)"' 2>/dev/null
ANTHROPIC_API_KEY=sealab-placeholder-not-a-key
ANTHROPIC_UNIX_SOCKET=/tmp/sealab-proxy/anthropic.sock
ANTHROPIC_BASE_URL=http://localhost
variables with a key: 0
files with a key: 0
```

The model answers even though the agent has only a placeholder key.
The script searches environment variables and readable text files for `sk-ant-` (an Anthropic key or token prefix) and finds zero matches.
`sealab-proxy` is the task's first process.
The harness sends the provider's HTTP API to the local socket `anthropic.sock`, and `sealab-proxy` passes each call on, over the task's own socket, to `/infer/messages`.

**Real credentials stay outside the agent's realm.**
An agent can run any code in its container because its harness (the agent program, such as Claude Code) runs with permission checks disabled.
Podman also writes a container's environment to disk while the container exists.
<!-- docs/epochs/2026-11-20-cornelius.md, "Decisions", "The agent's tools"; docs/epochs/2026-11-19-autechre.md, "Carried forward from the first version" -->

### One path, another provider

The agent's realm names a path and not a provider.
This host also runs `/inkspren`, a model on its own GPU.
Its service speaks the same protocol and needs no key.

```console
$ sealab realm bind reef --bind /infer/messages=/inkspren
…
SERVICE          PROTOCOL                      SOURCE
/infer/messages  anthropic.com/messages/v1     /svc/inkspren/inkspren
…

$ sealab task run --realm reef agent -- claude 'Which service is your model? Look, and answer in one short line.' 2>/dev/null
My model runs through the realm's `/infer/messages` service (protocol `anthropic.com/messages/v1`) — the inference service that proxies to a model server, whose specific model is chosen by the host operator.

$ sealab realm explain /infer/messages --realm reef
step    /infer/messages=/inkspren  (realm reef)
step    /inkspren=./svc/inkspren/inkspren
end     server
realm   svc/inkspren
daemon  inkspren
name    inkspren
```

One bind changes which service answers the agent.
The task's image and variables are the same as before, and the local model answers.
`sealab realm explain` follows a path through each bind as far as the caller's own names go: here, on the host, to the daemon that serves it.

**The bind chooses the provider.**
A task calls a path, and whoever makes its realm chooses the service behind it: a provider's API with its key, a local model, or a model on another host ([Bridges](#bridges)).
The service must speak the protocol that the harness speaks, and `sealab-proxy` checks that before the harness starts.
<!-- docs/reference/agents.md, "The proxy"; docs/reference/inference.md -->

## Network confinement

A task has no network access unless its realm has a tether or you specify a network when starting it.
A tether is a named set of allow-rules: with one, tasks reach only what its rules allow, plus the realm's services.
You define a tether in the root realm (the host's top-level realm) and bind it by path, such as `/net/crates`.

![A task in reef reaches the network only through sealab-tether, with the rule out tls to index.crates.io:443. The tether allows port 443 to index.crates.io, blocks port 80, and blocks example.com.](network.svg)

```console
$ sealab task run --realm reef agent -- ls /sys/class/net
lo

$ sealab realm bind reef --tether /net/crates
…
TETHER       TEXT                             GIVEN
/net/crates  out tls to index.crates.io:443   /net/crates=/net/crates
             out tls to static.crates.io:443

$ sealab task run --realm reef --label check agent -- sh -c '
  curl -sS -o /dev/null -w "%{http_code}\n" https://index.crates.io/config.json
  curl -sS https://example.com/
  curl -sS http://index.crates.io/config.json
'
200
curl: (6) Could not resolve host: example.com
curl: (7) Failed to connect to index.crates.io port 80 after 0 ms: Could not connect to server
task 0bymwqq9 failed, exit 7

$ sealab task output --tether --realm reef check | jq -c 'del(.t)'
…
{"ev":"open","dir":"out","proto":"tls","addr":"2a04:4e42:a::649","port":443,"name":"index.crates.io","allowance":"out tls to index.crates.io:443"}
{"ev":"refuse-name","name":"example.com","why":"no-allowance"}
…
{"ev":"refuse","dir":"out","proto":"tcp","addr":"151.101.42.137","port":80,"why":"no-allowance","by":"table"}
```

Without a tether or a network, the task has only the loopback interface, `lo`.
With the tether bound, only the first request succeeds.
The tether blocks the DNS lookup for `example.com` and the port 80 connection, logging each decision.

**Tethers are default-deny and additive.**
A tether's network starts empty, without even DNS.
Rules only allow traffic, so order does not matter and adding a rule never revokes access.
<!-- tether/rfcs/0001-a-default-deny-network.md, "Summary" and "Requirements"; tether/rfcs/0003-allowances.md, "Summary" -->

**Programs do not need proxy settings.**
A filtering HTTP proxy, such as Squid or Envoy, needs proxy variables in the task and does not handle UDP or SSH.
Instead, `sealab-tether` creates a network and does not terminate TLS: for a `tls` rule, it reads the SNI (Server Name Indication) from the TLS ClientHello.
<!-- tether/README.md, opening; tether/rfcs/0001-a-default-deny-network.md, "Prior art", "Programs" -->

## Code and files

A task keeps files in its realm's volumes, at `/vol/NAME`.
It reaches a git repository through a git service, which is bound like any other service.

![A task in reef has the volume work at /vol/work and does not have a key. It clones and pushes through /git. A bind routes each call to the service /git/sealab, which has the key of the remote. The service pushes refs/heads/dev/* to the remote and rejects a push of any other ref.](code.svg)

```console
$ sealab volume new work
…
$ sealab realm bind reef --bind /git=/git/sealab --volume work:work
…
SERVICE          PROTOCOL                      SOURCE
/git             sealab.olix0r.net/git/v1      /svc/git/sealab/git
…
VOLUME  PATH       MODE  SOURCE
work    /vol/work  rw    work

$ sealab task run --realm reef agent -- sh -c '
  git clone -q sealab::git /vol/work/sealab && cd /vol/work/sealab &&
  git log --format=%h -1 && git push origin HEAD:refs/heads/release
'
b5cce59e
To sealab::git
 ! [remote rejected]   HEAD -> release (the service pushes no ref refs/heads/release: its configuration allows refs/heads/dev/*)
error: failed to push some refs to 'sealab::git'
task d4uwtnpq failed, exit 1

$ sealab task run --realm reef agent -- ls /vol/work
sealab
```

`reef` now has the git service that it could not see before, because you bound it.
The clone succeeds, and the push fails: this service pushes only branches below `dev/`.
The second task finds the clone, because a volume outlives the tasks that write to it.

**A git service has one remote and its key.**
Tasks clone, fetch and push through the service with ordinary `git`, so they never have the key.
The service pushes only the refs that its configuration allows, and it never deletes a ref.
<!-- docs/reference/git.md, opening and the endpoint `Push`; the service's own description, `sealab service describe` -->

**A task start cannot name a host path.**
Only you, on the host, can make a volume from a host directory, with `sealab volume new NAME --dir PATH`.
A realm gets that volume by name, as it gets any volume.
A task has at most your host user's rights on the files there, so share a directory that you made for the work.
<!-- docs/realm-contract.md, "A realm's volumes": "Only the host gives a directory", "a task gets no more than its user may do"; internal/linker/services.go, runInput -->

## Bridges

When two hosts each run sealab, a bridge lets a task on one call a service on the other by path, like any local service.
You create a realm on each host for the other, and the peer can access only what you bind into it.

Here, the host `gpu` has a GPU running a model, `inkspren`, and shares it with the host `laptop`.

![Bridge between the hosts laptop and gpu. On laptop, a task calls /peers/gpu/inkspren, which goes to sealab-bridge. A link authenticated with one key per side connects to sealab-bridge in the realm peers/laptop on gpu, where /inkspren binds to inkspren.](bridges.svg)

On `gpu`, the realm `peers/laptop` represents `laptop`, and `sealab-bridge` runs in it as a task.
A call from `laptop` to `/peers/gpu/NAME` arrives in `peers/laptop` as `/NAME`, so `peers/laptop` binds each shared service at `/NAME`.

```console
$ sealab realm show peers/laptop
realm   peers/laptop
…
SERVICE    PROTOCOL                      SOURCE
/inkspren  anthropic.com/messages/v1     /svc/inkspren/inkspren
/version   sealab.olix0r.net/version/v1  /sys/version
…
TETHER              TEXT
/net/bridge-laptop  in udp 47845 from host
…
```

This session ran on one machine, where one account played both hosts and the link crossed a UDP port of that machine, so the tether says `from host`.

On `laptop`, the bridge serves the name `gpu`, bound at `/peers/gpu`.
So `/inkspren` in `peers/laptop` on `gpu` is `/peers/gpu/inkspren` on `laptop`.

```console
$ sealab service call /peers/gpu/inkspren/Messages '{"model":"inkling-2-mini","max_tokens":400,"messages":[{"role":"user","content":"Answer with the one word: pong"}]}' | jq -r '.content[] | select(.type=="text") | .text'
pong

$ sealab service call /peers/gpu/git/Refs
sealab: not_found: /peers/gpu/git leads to the server of /peers/gpu, which refuses it: …

$ sealab realm bind reef --bind /infer/messages=/peers/gpu/inkspren
…
SERVICE          PROTOCOL                      SOURCE
/infer/messages  anthropic.com/messages/v1     /peers/gpu/gpu/inkspren
…

$ sealab task run --realm reef agent -- claude 'Reply with the single word pong.' 2>/dev/null
pong
```

The first `pong` comes from the GPU of `gpu`.
`gpu` also runs a git service, which `laptop` cannot call because `peers/laptop` does not have it.
To share it, add one bind to `peers/laptop` on `gpu`.
The last two commands give the agent in `reef` the model of `gpu`: the agent calls the same path, `/infer/messages`, and the call crosses the bridge.

**The realm's binds are the only access list.**
For each connection from `laptop`, `sealab-bridge` on `gpu` asks the Linker of `gpu` for the path, as any task in `peers/laptop` does.
It does not keep its own path list, so the sharing host controls access solely through that realm's binds.
<!-- docs/reference/bridge.md, "A bridge" -->

**Each side accepts one peer key.**
Each bridge keeps its secret key and the peer's public key, accepting and dialing only that key.
<!-- docs/reference/bridge.md, "A bridge" -->

**Bridges use peer-to-peer iroh links, not a host network.**
A bridge joins two realms without deciding which host runs a task.
That needs only a private peer-to-peer link between two keys, not a shared host network like Tailscale.
<!-- the owner's reason, which no document holds yet -->

## Limits

A realm limits what its tasks can access.
Your user runs all of sealab, and all tasks share one kernel.

- **Code on the host is trusted.**
  Processes running as your user can open every socket and reach your systemd user manager over D-Bus without sealab.
  Run untrusted code in a task.
  <!-- docs/epochs/2026-11-19-autechre.md, "From the Codex security review" -->
- **Tasks share the kernel.**
  Code that exploits a bug in the kernel or podman can escape its container and gain your user's privileges, or more.
  Containers are lighter than virtual machines, and a task can run a virtual machine if its realm grants access to the device.
  <!-- the owner's reason, which no document holds yet -->
- **Services are not limited in what they do.**
  The Linker (the program serving each task's socket) decides by the path when a task connects to a service, and it hands the connection to that service's server without reading the calls on it.
  It reads the calls only of the `/sys` services, which it serves itself.
  A realm with an inference service can spend from its account without a budget limit.
- **A task's processes share the same access.**
  Every process in a task can use its socket, regardless of container user.
  If a tool needs less access, run it in a realm that grants less.
  <!-- docs/epochs/2026-11-19-autechre.md, "From the Codex security review" -->
- **Keys are not protected at rest.**
  Code running as your host user, or escaping a container, can read them.
- **Tether rules filter by destination, not content.**
  `sealab-tether` checks the address and the SNI, and it does not decrypt the connection.
  So when an allowed address serves several sites, as a CDN does, the request inside TLS can name another one of them.
  `sealab-tether` has not had an external security review, so do not rely on it yet to confine untrusted code.
- **A bridge trusts the peer's key.**
  Anyone holding the key of `gpu` can answer any call under `/peers/gpu` with any response.
  A service on `gpu` sees the bridge task as its caller, not the task on `laptop`.
- **Tasks do not survive a reboot.**
  Realms, volumes, and daemons persist across reboots, and each daemon starts a new task unless it is stopped or waiting for its schedule.
- **Cooperating tasks can signal through the kernel.**
  Two tasks working together can pass bytes using record locks on a host device node such as `/dev/null`, even across unrelated realms.
  <!-- docs/notes/open.md, "The kernel that tasks share" -->

## Read more

- [Install Sealab](../install.md)
- [The realm contract](../../docs/realm-contract.md)
- [Realms and tasks](../../docs/reference/tasks.md#realms-and-tasks)
- [The inference service](../../docs/reference/inference.md)
- [Tether rule syntax](../../tether/README.md)
- [The git service](../../docs/reference/git.md)
- [Join two hosts with a bridge](../../docs/reference/bridge.md#join-two-hosts)
- [What sealab does not do](../../README.md#what-sealab-does-not-do)
