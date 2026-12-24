# sealab on NixOS, in the form that people who use Nix expect

The first stage of `nix.md` is built: a flake and a module of home-manager bring sealab up for a user of a host that is not NixOS.
A probe ran the same module on NixOS, and the fixed paths of the host's programs are the one gap that it found.
This note proposes the second stage: sealab on NixOS, for a user and for an account that the system states, in a form that a reviewer of nixpkgs accepts.
Nothing of it is built.

## Outcomes

- A user of NixOS has sealab from one input and one option, as a user of another distribution has it today.
- An administrator of NixOS states sealab in the configuration of the system, and one account runs it from the boot on, with no step in that account.
- A switch does no work of its own. It places files and units, and a unit does the work.
  A step back to an older generation is then a step back of files, and it gives the older sealab.
- A host with no Nix runs sealab as today, with no new step.
- A change of nixpkgs, of podman or of systemd that breaks sealab shows in a check before a user meets it.
- A person who knows nixpkgs reads the package and the modules and finds the practice of nixpkgs.
- A person who does not use flakes has the same package and the same modules.

## Constraints

- sealab stays rootless. An install by the system runs in the user manager of one account, and a task that leaves its container is that account's sub-id.
- The defaults of a host with no Nix do not change. A path of a host program is a default of the build and a flag at the start, as the path of podman is today.
- The modules need no module that is not of nixpkgs or of home-manager. The units stay plain Quadlet files.
- The flake stays a thin cover over plain Nix files, because flakes are an experimental feature of Nix with no date for a change.
- A secret is a path of the host and never a path of the store (`nix.md`, "The setup as one description").

## Done

1. A test boots a machine of NixOS with no link in `/usr/bin`. A user takes the module of home-manager, the README's first realm runs, and it runs again after a reboot.
2. The same test states sealab for an account in the configuration of the system, with no home-manager. A task runs in that account after the boot, and after a reboot.
3. In the test, a step back to the generation before gives the units and the images of that generation.
4. The test is a check of the flake. It runs before each publish and once a week against the newest nixpkgs.
5. A person who maintains a module of nixpkgs has read the package and the two modules.
6. A person installs sealab in a machine of NixOS from the public address, with the commands of `install.md` alone.

## The parts

**Paths.** The Runner takes the paths of `cat` and of `journalctl` as flags, as it takes those of podman and of `systemd-cat`.
Each default is the path of today.
The module writes the two unit files with the path of `mkdir` and with the four flags, from one option that holds the directory of the host's programs.

**Work in units.** The activation script of the prototype goes.
One unit loads the images in podman before the Runner and the Linker start, and it loads an image again only when its package changed.
One unit runs after the Linker: it gives the root its words and makes what the description states.
The description is a file of the generation, so a step back gives the older file to the same unit.
This part moves the calls of `nix/activate.sh` into a unit, and it does not change them.

**A module of NixOS.** The option `services.sealab` of the system has `enable` and `user`.
It makes the account if the system does not state it, with linger and a range of sub-ids, it turns podman on, and it places the units for that one account where Quadlet reads the units of a user.
It takes the same description as the module of home-manager, from one file of options that both modules read.

**The check.** A test of NixOS is a check of the flake, with the cases of "Done".
The test machine has no network, so it runs no task with a model.

**The practice of nixpkgs.** The package and the modules have a `meta` with a maintainer and a description of each option.
The package names its test.
A file `default.nix` gives the package and the modules without flakes.
The flake gives the module of home-manager as `homeModules` and as `homeManagerModules`, because both names are in use, and the module of NixOS as `nixosModules`.

## Not in this stage

- A sealab that runs as root. No need of today asks for it, and it gives up the wall of the sub-ids.
- A pull request to nixpkgs. It follows the read of "Done", point 5.
- Software as store paths, and a build as a lent service (`nix.md`, "The parts").
- A test on aarch64. The flake gives its packages for that platform, and sealab keeps it where that costs nothing, but no check runs there.

## Open questions

- **The root.** The unit that makes the description repeats the work of `sealab realm apply`, as the prototype does, and what a description drops stays on the host.
  With a text for the root, that unit is one call, and a step back is exact for realms and daemons too (`nix.md`, "Open questions").
- **Who starts a unit again after a switch?** A switch at boot needs no step, because the user manager starts the units.
  A switch on a running host must start again a unit whose file changed, and Quadlet's units are not units that home-manager wrote.
- **Where does the check run?** A test of NixOS needs KVM, and a build of the Nix daemon runs as a build user that has no right to it on this host.
  The probe ran the test's driver outside of a build.
- **Which NixOS?** The package takes the nixpkgs of sealab's flake, which holds the Go of `go.mod`. The system gives podman and systemd.
  Does the check hold the stable release, the unstable channel, or both?
- **The wait for the network.** A unit of Quadlet waits for the network of the system by podman's own unit: about 85 seconds on a machine with none.
  Is that right for the Linker and the Runner, which need no network?
- **An account of its own, or a named user?** The module of NixOS can make an account `sealab`, or it can take a user that a person logs in as.
- **Who reads it from outside?**
