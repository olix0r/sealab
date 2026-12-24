# sealab on NixOS, in the form that people who use Nix expect

The first stage of `nix.md` is built: a flake and a module of home-manager bring sealab up for a user of a host that is not NixOS.
A probe ran the same module on NixOS, and the fixed paths of the host's programs are the one gap that it found.
This note proposes the second stage: sealab on NixOS, for a user and for an account that the system states, in a form that a reviewer of nixpkgs accepts.
"Paths", "Work in units", "A module of NixOS" and "The check" are built (`docs/reference/install.md`, "Install with Nix").
Of "The practice of nixpkgs", the names of the modules, the file `default.nix` and the test that the package names are built.
A maintainer in `meta` is not: no person is named yet.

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
One unit of the user, `sealab-apply`, does its work in the same order: it loads each image whose package changed, it starts the Runner and the Linker, or starts them again when their image or the text of a unit file is new, and it gives the root its words and makes what the description states.
A load that fails ends the unit before it touches what runs.
The description is a script of the generation, so a step back gives the older script to the same unit.
The functions of the calls are in `nix/switch.sh`, and this part does not change them.
The unit alone starts the Runner and the Linker, and no target wants the two: a unit that a boot starts before its image is loaded fails again and again, and a unit that is ordered after it waits without end.
The two do not require a unit of their own for the load: a restart of such a unit stops the two before the load, so a load that fails leaves them down.

**A module of NixOS.** The option `services.sealab` of the system has `enable` and `user`.
It makes the account `sealab`, or takes an account that the system states, with linger and a range of sub-ids, and it turns podman on.
The account is a regular user, because journald keeps a journal of its own for a regular user alone.
The unit `sealab-apply` stands where every user manager reads it, with a condition on the account, and it links the unit files of the Runner and the Linker in the account's home before it reloads systemd.
It takes the same description as the module of home-manager, from one file of options that both modules read.

**The check.** A test of NixOS is a check of the flake, with the cases of "Done".
The test machine has no network, so it runs no task with a model.

**The practice of nixpkgs.** The package and the modules have a `meta` with a maintainer and a description of each option.
The package names its test.
A file `default.nix` gives the package and the modules without flakes.
The flake gives the module of home-manager as `homeModules`, the name that `nix flake check` knows, and as `homeManagerModules`, which older flakes use, and the module of NixOS as `nixosModules`.

## Not in this stage

- A sealab that runs as root. No need of today asks for it, and it gives up the wall of the sub-ids.
- A pull request to nixpkgs. It follows the read of "Done", point 5.
- Software as store paths, and a build as a lent service (`nix.md`, "The parts").
- A test on aarch64. The flake gives its packages for that platform, and sealab keeps it where that costs nothing, but no check runs there.

## Open questions

- **The root.** The unit that makes the description repeats the work of `sealab realm apply`, as the prototype does, and what a description drops stays on the host.
  With a text for the root, that unit is one call, and a step back is exact for realms and daemons too (`nix.md`, "Open questions").
- **Is a user's activation script of NixOS the right hand for a restart?** home-manager starts again a unit of its own whose file changed, and the two work units are such units.
  A switch of NixOS starts no unit of a user again, so the module of NixOS does it in `system.userActivationScripts`, as home-manager does for its own unit. The unit writes the path of its script in the runtime directory when it starts, and the activation script compares it, so a switch while the unit runs starts it again.
- **Where does the check run each week?** A test of NixOS needs KVM, and a build user of the Nix daemon has no right to it on Ubuntu.
  A user with that right runs the test's driver outside of a build, in about two minutes. Nothing runs it on a schedule.
- **Which NixOS?** The package takes the nixpkgs of sealab's flake, which holds the Go of `go.mod`. The system gives podman and systemd.
  Does the check hold the stable release, the unstable channel, or both?
- **The wait for the network.** A unit of Quadlet waits for the network of the system by podman's own unit: about 85 seconds on a machine with none.
  Is that right for the Linker and the Runner, which need no network?
- **How does a person reach the account?** The module of NixOS makes an account `sealab`, or takes a named user.
  A person works in the account `sealab` through `sudo`, with the runtime directory set by hand.
- **Who reads it from outside?**
