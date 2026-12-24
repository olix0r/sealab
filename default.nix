# sealab without flakes: the packages, the two modules, the fragments and
# `shellImage`, from the same files as `flake.nix`.
#
#   let sealab = import PATH { inherit pkgs; }; in
#   { imports = [ sealab.nixosModules.default ]; services.sealab.enable = true; }
#
# `pkgs` is a nixpkgs with the Go that `go.mod` names. Today the unstable
# channel alone holds it, and `flake.lock` names a revision that builds.
{
  pkgs ? import <nixpkgs> { },
}:
let
  lib = pkgs.lib;
  systems = [
    "x86_64-linux"
    "aarch64-linux"
  ];
  build = import ./nix/packages.nix {
    inherit pkgs lib systems;
    # A flake knows the date of its tree, and a plain path does not.
    version = "0-unstable";
  };
  # What the modules read of a flake: its packages for the system.
  self.packages.${pkgs.stdenv.hostPlatform.system} = build.packages;
in
{
  inherit (build) packages;
  nixosModules.default = import ./nix/nixos.nix self;
  homeModules.default = import ./nix/home-manager.nix self;
  lib.fragments = import ./nix/fragments.nix self;
  # The image of the agents with the tools of one shell. The shell and the
  # base both come from `pkgs`.
  lib.shellImage = build.images.shellImage;
}
