# Fragments: values for the module `services.sealab` that state one service
# each. A fragment is a module of home-manager that sets only options of
# `services.sealab`. Two fragments may state one realm, such as `svc`: their
# words and the realms below it are joined. Each fragment names its own realm
# and daemon below it, so that two uses of one fragment do not meet. Another
# flake can hold fragments of its own in the same form.
self: {
  # The inference service for Anthropic, as a daemon in the realm `svc/REALM`.
  # The root has it as `/NAME`, and it has the words `claude`, for the image of
  # the agent, and `inet`, for a network. `secret` is the directory of the
  # host that holds the key in the file `key`.
  #
  # `--map-guest-addr,none` closes one address of the host to a task, and no
  # network is a wall against the host (`docs/realm-contract.md`, "A realm's
  # networks").
  anthropic =
    {
      secret,
      name ? "anthropic",
      realm ? name,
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
        services."/${name}" = "./svc/${realm}/${name}";
        realms.svc = {
          images = [ "ant" ];
          networks = [ "inet" ];
          directories."${name}.key" = secret;
          realms.${realm} = {
            images = [ "ant" ];
            networks = [ "inet" ];
            volumes = [ "${name}.key:key:ro" ];
            daemons.${realm} = {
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
