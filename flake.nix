{
  description = "sealab: systemd environments for agents";

  # go.mod names a version of Go that only the unstable channel holds.
  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixpkgs-unstable";

  outputs =
    { self, nixpkgs }:
    let
      lib = nixpkgs.lib;
      # sealab needs systemd, so it has no package for another kernel.
      systems = [
        "x86_64-linux"
        "aarch64-linux"
      ];
      date = self.lastModifiedDate or "19700101";
      version = "0-unstable-${lib.substring 0 4 date}-${lib.substring 4 2 date}-${lib.substring 6 2 date}";
      build =
        pkgs:
        import ./nix/packages.nix {
          inherit
            pkgs
            lib
            version
            systems
            ;
        };
    in
    {
      # The binaries and the images (`nix/packages.nix`).
      packages = lib.genAttrs systems (system: (build nixpkgs.legacyPackages.${system}).packages);

      # The module `services.sealab` for home-manager.
      homeManagerModules.default = import ./nix/home-manager.nix self;

      # Values for the module that state one service each (`nix/fragments.nix`).
      lib.fragments = import ./nix/fragments.nix self;

      # The image of the agent with the tools of one shell of `mkShell`, for
      # the option `services.sealab.images`: `shellImage { pkgs, shell, name }`.
      lib.shellImage =
        {
          pkgs,
          shell,
          name ? "sealab-shell",
        }:
        (build pkgs).images.shellImage { inherit shell name; };
    };
}
