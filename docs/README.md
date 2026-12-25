# The documents

## The reference

| Subject | File |
|---|---|
| The command line: the verbs, a first session, a call of an endpoint, what a command prints | [reference/command-line.md](reference/command-line.md) |
| The layout of this repository, the build and the tests | [reference/building.md](reference/building.md) |
| What the host needs, install, an agent on your files, install with Nix, update and uninstall | [reference/install.md](reference/install.md) |
| The first hour with Nix: from no sealab to an agent of yours that uses it | [reference/nix-first-hour.md](reference/nix-first-hour.md) |
| What sealab keeps on a host, where, and with what bounds | [reference/host.md](reference/host.md) |
| Realms: their names, images, networks, devices, attributes, environment, changes, limits and their inside as a text | [reference/realms.md](reference/realms.md) |
| Volumes | [reference/volumes.md](reference/volumes.md) |
| Tasks: how they run, how they end, daemons, and a reboot | [reference/tasks.md](reference/tasks.md) |
| The services of the host, and how to add one | [reference/services.md](reference/services.md) |
| The inference services: Anthropic, OpenAI, Antigravity, Jev, Tinker and llama.cpp | [reference/inference.md](reference/inference.md) |
| The git service | [reference/git.md](reference/git.md) |
| A bridge: how to join a realm of one host to a realm of another | [reference/bridge.md](reference/bridge.md) |
| The telemetry service | [reference/telemetry.md](reference/telemetry.md) |
| The views at a terminal: `sealab top` and `sealab view` | [reference/views.md](reference/views.md) |
| Agents: the images, the proxy, the guide and the skill | [reference/agents.md](reference/agents.md) |
| The demo | [reference/demo.md](reference/demo.md) |
| The contract between the Linker, a service and a client | [realm-contract.md](realm-contract.md) |

## Words

These words have a meaning of their own in the documents.

| Word | Meaning | More |
|---|---|---|
| root | The realm of the host itself. | [realm-contract.md](realm-contract.md) |
| operator | The person who runs sealab on the host. | [agents.md](reference/agents.md) |
| realm | A closed set of services, images, networks, devices, volumes, attributes and limits for work. | [realms.md](reference/realms.md) |
| task | A program that runs in a realm, in a container. | [tasks.md](reference/tasks.md) |
| daemon | A standing order to run a task, which the Linker starts again. | [tasks.md](reference/tasks.md) |
| service | An API that a realm calls by a name that it holds. | [services.md](reference/services.md) |
| server | A daemon or a task that serves names. | [realm-contract.md](realm-contract.md) |
| name | What a realm calls a service that it holds. | [realms.md](reference/realms.md) |
| bind | To give a realm a name, or a word, for a source. | [realms.md](reference/realms.md) |
| word | What a realm calls an image, a network or a device. | [realms.md](reference/realms.md) |
| volume | A directory on the host's disk that a realm has under a name. | [volumes.md](reference/volumes.md) |
| maker | The host, or a task of a realm above that holds `sealab.realm`: only it binds, removes and runs in a realm. | [tasks.md](reference/tasks.md) |
| harness | The program that runs a model as an agent, such as Claude Code. | [agents.md](reference/agents.md) |
| Linker | The part of sealab that decides who reaches what, and serves each task's socket. | [realm-contract.md](realm-contract.md) |
| Runner | The part of sealab that starts and stops the tasks. | [host.md](reference/host.md) |
| unit | What systemd starts and stops, such as the transient unit of a task. | [tasks.md](reference/tasks.md) |
| trace | The spans that have one trace id. | [telemetry.md](reference/telemetry.md) |
| span | The record of one piece of work, such as a call or a task's life, with its times. | [telemetry.md](reference/telemetry.md) |

## The notes

Three notes give reasons behind what is built, and hold points that are open:

- [notes/observability.md](notes/observability.md): the design of the telemetry, to read before a change of what sealab records or who reads it.
- [notes/spans-of-long-work.md](notes/spans-of-long-work.md): how work that runs long shows in a trace, to read before a change of the spans.
- [notes/task-transport.md](notes/task-transport.md): how one call carries a task to its caller, to read before a change of that call.

One note proposes what is built in part:

- [notes/nix.md](notes/nix.md): sealab for a person who uses Nix, to read before a change of `flake.nix` or `nix/`.
  It cites `image-build.md` and `service-paths.md`, two proposals that this tree does not hold.
  [notes/nix-nixos.md](notes/nix-nixos.md) proposes its second stage, sealab on NixOS, and says which parts of that stage are built.

One note proposes what is not built:

- [notes/harness-names.md](notes/harness-names.md): one form for a task in the image of the agents, where a task names the program that it runs and a harness is a name of the binary.

[notes/open.md](notes/open.md) holds the open points of the other subjects.

## The rules of work

- [team/README.md](team/README.md): how a team of agents makes one change to this repository in realms, with the rules of its driver, its worker and its reviewer beside it.

## The working record

sealab was built in epochs: each is a short period of work with its own aims, named after a musician or a band.

- [epochs/2026-11-19-autechre.md](epochs/2026-11-19-autechre.md): Autechre, which built the Linker, the Runner and the contract.
- [epochs/2026-11-20-burial.md](epochs/2026-11-20-burial.md): Burial, which made the tree of realms, with a systemd slice for each realm.
- [epochs/2026-11-20-cornelius.md](epochs/2026-11-20-cornelius.md): Cornelius, which runs an agent in a realm, with the inference service.
- [epochs/2026-11-21-daftpunk.md](epochs/2026-11-21-daftpunk.md): Daft Punk, which made each service of the host a unit of systemd, gave a realm names of its own, and gave the command line its nouns and verbs.
- [epochs/2026-11-23-ectoslavia.md](epochs/2026-11-23-ectoslavia.md): Ectoslavia, which made a realm persist across a restart, with its names, its limits, its volumes and its environment (see `docs/reference/tasks.md`, "A reboot").
- [epochs/2026-11-25-fasme.md](epochs/2026-11-25-fasme.md): Fasme, in which agents change sealab's code in a tree of realms: a driver in the top realm, a worker and reviewers of another model in realms below it, each in a workspace of its own on one shared volume, and one pushed branch for each change.
- [epochs/2026-11-29-guavid.md](epochs/2026-11-29-guavid.md): Guavid, which made one iteration of work something that a person can see: a realm holds its images and shows them, a task says each step, `sealab task list` shows a realm's work, a realm owns volumes and lends them down, one call carries a task's input and output, and a team starts from one `sealab task run`. It began with a study, and closed on 2026-12-13.

Each epoch document holds its plan, its findings and its decisions.

The epochs are the working record, and each one was true on its day.
They cite records, such as `docs/queue.md` and the notes of single tries, that this tree does not hold.
`README.md`, the files of `docs/reference` and the contract are the reference.
An epoch can cite a section of `README.md` that now stands in a file of `docs/reference`, under the same title.
