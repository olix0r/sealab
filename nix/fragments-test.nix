# Each fragment binds `/telemetry/write` in the realm of its server and in `svc`
# above it, on a host whose module runs the telemetry service, and nowhere else.
# The evaluation of the check makes the test, so it needs no machine and no
# build.
{
  self,
  nixpkgs,
}:
let
  inherit (nixpkgs) lib;
  pkgs = nixpkgs.legacyPackages.x86_64-linux;
  # The binds of `svc` and of each realm below it, with the four fragments.
  binds =
    telemetry:
    let
      machine = lib.nixosSystem {
        modules = [
          self.nixosModules.default
          (self.lib.fragments.git {
            remote = "https://example.com/repo.git";
            state = "/var/lib/repo";
          })
          (self.lib.fragments.anthropic { secret = "/var/lib/anthropic"; })
          (self.lib.fragments.openai { secret = "/var/lib/openai"; })
          (self.lib.fragments.antigravity { secret = "/var/lib/antigravity"; })
          {
            nixpkgs.hostPlatform = "x86_64-linux";
            system.stateVersion = lib.trivial.release;
            services.sealab.enable = true;
            services.sealab.telemetry.enable = telemetry;
          }
        ];
      };
      svc = machine.config.services.sealab.realms.svc;
    in
    # `svc` has the bind of each fragment, and the module binds it once.
    lib.mapAttrs (_: realm: realm.bind) svc.realms // { svc = lib.unique svc.bind; };

  write = [ "/telemetry/write" ];
  with_ = binds true;
  without = binds false;
in
assert lib.assertMsg (
  with_ == {
    svc = write;
    git = write;
    anthropic = write;
    openai = write;
    antigravity = write;
    # Its daemon serves no name.
    antigravity-login = [ ];
  }
) "with the telemetry service, the binds are ${builtins.toJSON with_}";
assert lib.assertMsg (lib.all (bind: bind == [ ]) (
  lib.attrValues without
)) "with no telemetry service, the binds are ${builtins.toJSON without}";
pkgs.runCommand "sealab-fragments-test" { } "touch $out"
