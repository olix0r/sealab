# sealab for a person who uses Nix

A person who uses Nix has a closed set of software: a flake names each tool of a project, and the store holds them.
sealab is a closed set of authority: a realm names each thing that a task reaches.
This note proposes how the two meet, so that sealab comes to such a person from its repository alone, and so that software enters a realm without the operator's hand.
A prototype of the first part, the channel, exists: a flake with the binary and four images, and a module of home-manager that makes what a description of the root states.
The other parts are not built.
"What a probe found" holds what was tried by hand, and "Open questions" holds what is not settled.

## The problem

- sealab comes to a host by hand. The README has twelve commands, `podman build` makes each image, and an update repeats them.
- Software enters a realm by the operator alone. A task has a read-only root and no network, so it cannot add a tool that its image lacks, and a script of the operator fills the volume `gomod`.
- A realm cannot build an image. The note `image-build.md` is parked on three problems of that.
- A project that Nix builds says exactly which tools it needs, and sealab cannot use that statement.
- The sandboxes for agents that people who use Nix build today put a wall around files. By their own descriptions, the agent then has the network and the credential, because it must reach its model.

## Outcomes

- A person who uses Nix names sealab's repository and has sealab: the command, the units and the images, with no build by hand.
- An update is a change of one pinned revision, and a step back is the same change.
- An agent works with the tools that a project names, and with no other software.
- An agent that works on a project that Nix builds can build and test that project.
- Software enters a realm, is built there and runs there with no step by the operator. Each step uses something that a maker lent.
- A realm's software stays a closed set unless its maker opens it.
- The operator reads exactly which software a realm holds.
- One description holds a user's whole setup: the services of the host, the images, the realms and their daemons.
  A second host that applies it has the same setup, without the secrets and the data.

## Constraints

- A host with no Nix runs sealab as today. Nix is one way in, and the core does not need it.
- No new primitive where one exists: a build is lent as a service is lent, and software is lent as an image is lent.
- The contract takes a word of Nix only where it cannot do without one.
- A wall is on the service's side. Nix's own rule of trust is no wall of sealab: an account that the Nix daemon trusts is root.
- The realm text stays JSON, and a file stays an input. Nix prints the text, and `sealab realm apply` reads it.
- The description names no service. Its form is the members of a realm and of a daemon, and a service is a value in that form, which any flake can hold.

## Done

1. In an account of a host that has Nix and is not NixOS, one input and one option bring sealab up, and the README's first realm runs.
2. The same holds on NixOS, in a test that boots a machine, and after a reboot of it.
3. A task runs with the tools of a project's flake as its image.
4. A team in a realm builds sealab's own images, and the operator takes no step.

## The parts

**The channel.** A flake at the top of the tree gives the binaries as packages.
A module of home-manager gives a user the Linker and the Runner as user units, with their images.
A module of NixOS adds what only root sets: linger, the id ranges and podman.
The note `nix-nixos.md` proposes that second stage.

**Software as store paths.** The source of an image is a path of the store.
In the first form, Nix builds an image and podman loads it, and the contract does not change.
In the second form, the Runner gives podman the store path as the root of the task, with the paths that it needs, and nothing is copied.
The second form changes "A realm's images" of the contract, where a source of the root is a full image name.

**A build as a lent service.** A realm that holds the name `nix` gives a derivation and gets a store path.
A fetch is a right of its own, and each fetch states the hash of what it fetches.
With both, an agent changes source in a volume, builds it, gives the result a word, and runs it in a realm below.

**The setup as one description.** The module holds the services of the host, the words of the root and the realms below it.
It writes the inside of each realm as the text that `sealab realm apply` reads.
An image in the description is a package, so one lock file pins the realms and the software that they run.
A description holds no secret and no data: a key is a path of the host, and the content of a volume stays where it is.
A description writes a service as the note `service-paths.md` does: `/NAME` for a name that a realm is given, and `./REALM/NAME` for a local name.
The prototype turns both into the forms of today, and it refuses a given name of more than one part and a local name of one part.
When the model of that note is built, a description of today changes in three places: `/anthropic` becomes a path such as `/model/anthropic`, the system's services move below `/sys`, and a realm whose tasks call its own daemon states that service.

The first three parts are in the order of their cost, and the fourth grows with each of them.
The channel changes no rule of sealab, and each later part rests on it.

## What a probe found

- A task of the image `base` makes a user namespace and a bind mount inside it. Nix uses this to show a store of any directory at `/nix/store`.
- The host's AppArmor rule restricts user namespaces for a program with no profile, so a Nix with no daemon is a poor fit on Ubuntu.
- Ubuntu 26.04 packages Nix 2.34.3. The group `nix-users` guards the daemon's socket, and the daemon does not trust a member of it.
- A build of the daemon has the loopback interface alone, a build user, and a root of seven entries.
- nixpkgs holds Go 1.27.4, and `go.mod` wants 1.27.
- sealab names programs of the host at fixed paths (`docs/reference/install.md`, "What the host needs"), and the units call `/usr/bin/mkdir`. Of them, NixOS holds only `/bin/sh` at its path.
  The paths of podman and of `systemd-cat` are flags of the Runner, and those of `cat` and of `journalctl` are constants.
- With those paths, NixOS runs the prototype with no other change. A machine of NixOS with podman 6.2 and systemd 262, with a user that lingers and six links in `/usr/bin` (`podman`, `journalctl`, `systemd-cat`, `cat`, `mkdir`, `systemctl`), takes the same module by home-manager's own activation. Quadlet makes the two units, the README's first realm runs, and after a reboot of the machine the units are back and a new task runs.
  The module of home-manager for NixOS, which activates at boot as a unit of the system, is not tried, and nor is a task with a model, because the machine has no network.
- A unit of Quadlet waits for the network of the system, by podman's own unit. On a machine with no network, each start of the two units waits about 85 seconds and then goes on.
- On a host with linger and podman, the prototype brings sealab up in a clean account on Ubuntu from one input and one option, and the README's first realm runs. That is the first point of "Done".
- A service of the host is a daemon in a realm with no member that is special to it: an image, a network, a volume of the key's directory, its arguments and the name that it serves.
  The prototype states the Anthropic service so, and an agent in a realm that holds that name and the image `claude` alone answers from its model and finds no network.
- The prototype makes the root's words, a volume of a directory, three realms, two daemons and a service from nothing in about 20 seconds, by the commands of the host.
  It reads the host before each call, makes what is missing, and names some of what differs. It keeps the id of each realm that it made, and a realm of a stated name with another id ends the switch.
- No fixed order of calls serves every description: a service leads to a daemon, a bind needs a service that the realm above takes from below, and a daemon needs the binds of its realm at its start.
  The prototype puts these calls in a queue and tries a refused one again. A daemon waits while a call of its realm waits. Where two realms each serve a name that the other takes, one daemon starts with a name missing.
- The prototype does by hand, for the root, what `sealab realm apply` does for the inside of a realm from a text. Three reviews each found faults of order or of comparison in it, which `realm apply` holds tests against.
- A `Bind` of an inward name that the realm holds is refused with `already_exists`, also for the same path, as the contract says ("A change of a realm"). A program that runs again and again must read the realm first.
- `sealab realm show` of the root lacked the protocol of a new service for about two minutes after its daemon started, and had it later. The Linker keeps a failed read of a description for a time.
- An agent with the image of a shell of `mkShell` that names Go and ripgrep has both, no C compiler and no network.
  `mkShell` keeps the output `dev` of a package such as `openssl`, so an image takes the output `bin` of each package.
- Quadlet reads a unit file that is a link into the store.
- A new image takes the name of the old one, and the old one stays in podman with no name.
- A switch with no new image takes 2 seconds and restarts nothing. A switch after a change of the Go source restarts the two units and keeps the root's words.
- The binary's package is 15 MiB with all that it needs. The base image of nixpkgs was 270 MB before it gained the common tools of a Debian image, and that of Debian is 150 MB.
- Two tests of `cmd/sealab` give the proxy `PATH=/usr/bin:/bin` and cannot pass in a build of Nix.
- A review found that the first form of the prototype added a word to a realm of a stated name that it did not make. A tool that makes realms from a description must know which realms are its own.

## Open questions

- **The two units.** Do the Linker and the Runner stay containers of an image that Nix builds, or do they run from the store as plain units with systemd's own walls?
  The Linker's wall is `Network=none` of its container today.
  The prototype keeps them containers, and it changes no unit.
- **The whole store or the needed paths.** A task that has the whole store reads and runs every program of the host's store.
  A task that has only its paths needs one mount for each, and nobody measured podman with a thousand mounts.
- **Is an image a lent thing or data?** The note `image-build.md` asks the same.
  A store path is data, and a program with no name gives no authority.
- **How narrow is the service `nix`?** The daemon's protocol is wide: a caller of the raw socket reads each store path and adds paths.
- **Is a fetch the network?** The daemon fetches with the host's network, and the address of a fetch can carry data out.
- **The root.** The host has no text for its root.
  The prototype gives the root's words and makes the realms by commands, one at a time.
  It cannot be exact: a word, a realm or a daemon that the description drops stays, and one that differs stays as it is.
  Does the root get a text, or does the module keep a list of what it made? The prototype keeps the ids of its realms, and it repeats the work of `realm apply` with less care. With a text for the root, the module is a text and one call.
- **Which build runs?** Each image has a name that ends in `:dev`, and a text names an image by a word.
  Neither says which build a daemon runs. Does the name of an image hold the hash of its package?
- **Who builds for a user?** With no binary cache, each user builds each image from source.
- **Who keeps the hash of the Go modules?** The flake states it, and it changes with `go.mod`.
  Only a host with Nix and the network finds the new value, and a team in a realm has neither.
- **nixpkgs.** A package there is a wider channel than a flake of this repository, and it needs a review there.
