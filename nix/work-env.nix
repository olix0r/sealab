# The program of `nix run .#work-env`: `work-env.sh` with its text and with the
# image of the package `dev-image`.
{
  pkgs,
  # The program that writes the image `sealab-dev`.
  image,
}:
pkgs.writeShellApplication {
  name = "work-env";
  # `sealab` and `podman` are those of the host.
  runtimeInputs = [
    pkgs.gnused
    pkgs.jq
  ];
  text = ''
    export WORK_ENV_TEXT=${./work-env.json}
    export WORK_ENV_IMAGE=${image}
    # The hash of the store path: it names the content of the image.
    export WORK_ENV_HASH=${builtins.substring 0 32 (baseNameOf "${image}")}
    exec bash ${./work-env.sh} "$@"
  '';
  meta.description = "Make or change the realm of a track of work on sealab";
}
