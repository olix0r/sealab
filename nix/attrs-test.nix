# The option `attrs` of a realm is gone, and the module refuses a
# description that sets it, with a message that names each realm that does.
# The evaluation of the check makes the test, so it needs no machine and no
# build.
{
  self,
  nixpkgs,
}:
let
  inherit (nixpkgs) lib;
  pkgs = nixpkgs.legacyPackages.x86_64-linux;
  # The messages of the failed assertions of the module for these realms. A
  # machine with no more than sealab fails assertions of NixOS too, so the
  # list holds those of the realms alone.
  refusals =
    modules:
    let
      machine = lib.nixosSystem {
        modules = [
          self.nixosModules.default
          {
            nixpkgs.hostPlatform = "x86_64-linux";
            system.stateVersion = lib.trivial.release;
            services.sealab.enable = true;
          }
        ]
        ++ map (realms: { services.sealab = { inherit realms; }; }) modules;
      };
    in
    map (a: a.message) (
      lib.filter (
        a: !a.assertion && lib.hasPrefix "services.sealab.realms:" a.message
      ) machine.config.assertions
    );

  attrs."sealab.telemetry/facts" = "enabled";
  with_ = refusals [
    {
      old = {
        inherit attrs;
        realms.below = { inherit attrs; };
      };
    }
  ];
  without = refusals [ { old.realms.below = { }; } ];
  # Two modules that set it on one realm get the same assertion.
  twice = refusals [
    { old = { inherit attrs; }; }
    { old.attrs."sealab.telemetry/facts" = "disabled"; }
  ];
in
assert lib.assertMsg (
  lib.length with_ == 1
  && lib.hasInfix "`attrs`" (lib.head with_)
  && lib.hasSuffix "Remove it from: old, old/below." (lib.head with_)
) "attrs on two realms: the module says ${builtins.toJSON with_}";
assert lib.assertMsg (
  lib.length twice == 1 && lib.hasSuffix "Remove it from: old." (lib.head twice)
) "attrs from two modules: the module says ${builtins.toJSON twice}";
assert lib.assertMsg (without == [ ]) "no attrs: the module says ${builtins.toJSON without}";
pkgs.runCommand "sealab-attrs-refused-test" { } "touch $out"
