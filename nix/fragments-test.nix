# Each fragment binds `/s/telemetry` in the realm of its server and in `svc`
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

  # The volumes of the service and of the renewal of `agy`, and the variables of
  # the renewal. With `access`, the service has no volume of the login.
  agy =
    args:
    let
      machine = lib.nixosSystem {
        modules = [
          self.nixosModules.default
          (self.lib.fragments.antigravity ({ secret = "/var/lib/antigravity"; } // args))
          {
            nixpkgs.hostPlatform = "x86_64-linux";
            system.stateVersion = lib.trivial.release;
            services.sealab.enable = true;
          }
        ];
      };
      realms = machine.config.services.sealab.realms.svc.realms;
    in
    {
      service = realms.antigravity.volumes;
      renewal = realms.antigravity-login.volumes;
      variables = lib.attrNames realms.antigravity-login.daemons.renew.env;
    };

  write = [ "/s/telemetry" ];
  with_ = binds true;
  without = binds false;
in
assert lib.assertMsg (
  with_ == {
    svc = [ "/s/telemetry=/sys/telemetry/write" ];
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
assert lib.assertMsg (
  agy { } == {
    service = [ "antigravity.key:key:ro" ];
    renewal = [ "antigravity.key:key" ];
    variables = [ "SEALAB_AGY_LOGIN_DIR" ];
  }
) "with one directory, agy has ${builtins.toJSON (agy { })}";
assert lib.assertMsg (
  agy { access = "/var/lib/antigravity-access"; } == {
    service = [ "antigravity.access:key:ro" ];
    renewal = [
      "antigravity.key:key"
      "antigravity.access:access"
    ];
    variables = [
      "SEALAB_AGY_ACCESS_DIR"
      "SEALAB_AGY_LOGIN_DIR"
    ];
  }
) "with an access directory, agy has ${builtins.toJSON (agy { access = "/var/lib/antigravity-access"; })}";
pkgs.runCommand "sealab-fragments-test" { } "touch $out"
