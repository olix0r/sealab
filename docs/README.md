# The documents

## The reference

| Subject | File |
|---|---|
| The command line: the verbs, a first session, a call of an endpoint, what a command prints | [reference/command-line.md](reference/command-line.md) |
| The layout of this repository, the build and the tests | [reference/building.md](reference/building.md) |
| What the host needs, install, an agent on your files, update and uninstall | [reference/install.md](reference/install.md) |
| What sealab keeps on a host, where, and with what bounds | [reference/host.md](reference/host.md) |
| Realms: their names, images, networks, devices, environment, changes, limits and their inside as a text | [reference/realms.md](reference/realms.md) |
| Volumes | [reference/volumes.md](reference/volumes.md) |
| Tasks: how they run, how they end, daemons, and a reboot | [reference/tasks.md](reference/tasks.md) |
| The services of the host, and how to add one | [reference/services.md](reference/services.md) |
| The inference services: Anthropic, OpenAI, Antigravity, Jev, Tinker and llama.cpp | [reference/inference.md](reference/inference.md) |
| The git service | [reference/git.md](reference/git.md) |
| The telemetry service | [reference/telemetry.md](reference/telemetry.md) |
| The views at a terminal: `sealab top` and `sealab view` | [reference/views.md](reference/views.md) |
| Agents: the images, the proxy, the guide and the skill | [reference/agents.md](reference/agents.md) |
| The demo | [reference/demo.md](reference/demo.md) |
| The contract between the Linker, a service and a client | [realm-contract.md](realm-contract.md) |

## The working record

sealab was built in epochs: each is a short period of work with its own aims, named after a musician or a band.

- [epochs/2026-11-19-autechre.md](epochs/2026-11-19-autechre.md): Autechre, which built the Linker, the Runner and the contract.
- [epochs/2026-11-20-burial.md](epochs/2026-11-20-burial.md): Burial, which made the tree of realms, with a systemd slice for each realm.
- [epochs/2026-11-20-cornelius.md](epochs/2026-11-20-cornelius.md): Cornelius, which runs an agent in a realm, with the inference service.
- [epochs/2026-11-21-daftpunk.md](epochs/2026-11-21-daftpunk.md): Daft Punk, which made each service of the host a unit of systemd, gave a realm names of its own, and gave the command line its nouns and verbs.
- [epochs/2026-11-23-ectoslavia.md](epochs/2026-11-23-ectoslavia.md): Ectoslavia, which made a realm persist across a restart, with its names, its limits, its volumes and its environment (see `docs/reference/tasks.md`, "A reboot").
- [epochs/2026-11-25-fasme.md](epochs/2026-11-25-fasme.md): Fasme, in which agents change sealab's code in a tree of realms: a driver in the top realm, a worker and reviewers of another model in realms below it, each in a workspace of its own on one shared volume, and one pushed branch for each change.
- [epochs/2026-11-29-guavid.md](epochs/2026-11-29-guavid.md): Guavid, which made one iteration of work something that a person can see: a realm holds its images and shows them, a task says each step, `sealab task list` shows a realm's work, a realm owns volumes and lends them down, one call carries a task's input and output, and a team starts from one `sealab task run`. It began with a study, and closed on 2026-12-13.
- [team/README.md](team/README.md): how a team of agents makes one change to this repository in realms, with the rules of its driver, its worker and its reviewer beside it.

Each epoch document holds its plan, its findings and its decisions.

The epochs and the notes in `docs/notes` are the working record, and each one was true on its day.
They cite records, such as `docs/queue.md` and the notes of single tries, that this tree does not hold.
`README.md`, the files of `docs/reference` and the contract are the reference.
An epoch can cite a section of `README.md` that now stands in a file of `docs/reference`, under the same title.
