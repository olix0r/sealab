# The option `runscPackage` gives the Runner's unit `--sealab-runsc` with the
# `bin/runsc` of the package, and null gives no such flag. The evaluation of
# the check reads the text of the unit, so it needs no machine and no build.
{
  self,
  nixpkgs,
}:
let
  inherit (nixpkgs) lib;
  pkgs = nixpkgs.legacyPackages.x86_64-linux;
  # The line `Exec` of the Runner's unit that the module writes with these
  # settings.
  exec =
    settings:
    let
      machine = lib.nixosSystem {
        modules = [
          self.nixosModules.default
          {
            nixpkgs.hostPlatform = "x86_64-linux";
            system.stateVersion = lib.trivial.release;
            services.sealab = {
              enable = true;
            }
            // settings;
          }
        ];
      };
      units = import ./units.nix self {
        inherit lib pkgs;
        cfg = machine.config.services.sealab;
      };
    in
    # The text holds paths of the store, and no pattern of a match may.
    builtins.unsafeDiscardStringContext (
      lib.findFirst (lib.hasPrefix "Exec=") "" (lib.splitString "\n" units.runner.text)
    );

  with_ = exec { runscPackage = pkgs.gvisor; };
  without = exec { };
  flag = " --sealab-runsc ${builtins.unsafeDiscardStringContext "${pkgs.gvisor}"}/bin/runsc ";
in
assert lib.assertMsg (lib.hasInfix flag with_) "with runscPackage, the Runner's unit says ${with_}";
assert lib.assertMsg (
  lib.hasPrefix "Exec=runner " without && !lib.hasInfix "--sealab-runsc" without
) "with no runscPackage, the Runner's unit says ${without}";
pkgs.runCommand "sealab-runsc-test" { } "touch $out"
