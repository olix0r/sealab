# Fragments: values for the module `services.sealab` that state one service
# each. A fragment is a module of home-manager that sets only options of
# `services.sealab`, so two fragments that share a realm merge. Another flake
# can hold fragments of its own in the same form.
self: {
  # The inference service for Anthropic, as a daemon in the realm `svc/ant`.
  # The root has it under `name`, and it has the words `claude`, for the image
  # of the agent, and `inet`, for a network that reaches no address of the host.
  # `secret` is the directory of the host that holds the key in the file `key`.
  anthropic =
    {
      secret,
      name ? "anthropic",
    }:
    { pkgs, lib, ... }:
    let
      packages = self.packages.${pkgs.stdenv.hostPlatform.system};
    in
    {
      services.sealab = {
        images.ant = lib.mkDefault packages.svc-anthropic-image;
        images.claude = lib.mkDefault packages.claude-image;
        networks.inet = lib.mkDefault "pasta:--map-guest-addr,none";
        services."/${name}" = "./svc/ant/${name}";
        realms.svc = {
          images = [ "ant" ];
          networks = [ "inet" ];
          directories."${name}.key" = secret;
          realms.ant = {
            images = [ "ant" ];
            networks = [ "inet" ];
            volumes = [ "${name}.key:key:ro" ];
            daemons.ant = {
              image = "ant";
              network = "inet";
              serve = [ name ];
              args = [
                "--name"
                name
                "--key"
                "/vol/key/key"
              ];
            };
          };
        };
      };
    };
}
