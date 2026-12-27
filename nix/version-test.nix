# The cases of `version.nix`. It needs no nixpkgs:
#
#   nix-instantiate --eval --strict nix/version-test.nix
#
# It gives `true`, or an error that names each case that fails.
let
  day = "2026-12-26";
  # A head may speak of the form of a heading and may have a fenced block,
  # and no line there is a heading of a version.
  head = ''
    # Changes

    A heading `## vMAJOR.MINOR.PATCH, DATE` names a version.

    ```
    ## v9.9.9, 2026-12-31
    ```
  '';
  entry = ''

    ## 2026-12-26: An entry
  '';
  release = ''

    ## v0.1.0, 2026-12-26
  '';
  older = ''

    ## v0.0.9, 2026-12-25
  '';
  # A prerelease of two digits, and a suffix that makes no version.
  candidate = ''

    ## v0.1.0-rc.10, 2026-12-26
  '';
  beta = ''

    ## v0.1.0-beta.1, 2026-12-26
  '';
  none = head + entry;
  tagged = head + release + entry + older;
  after = head + entry + release + entry + older;

  prerelease = head + candidate + entry + older;
  past = head + entry + candidate + entry + older;
  other = head + beta + entry;

  flake = clean: { inherit day clean; };
  # default.nix gives no argument.
  plain = { };

  is = version: stamp: { inherit version stamp; };
  cases = {
    "no version, a commit" = [ none (flake true) (is "0-unstable-${day}" "0-unstable-${day}") ];
    "no version, changes" = [ none (flake false) (is "0-unstable-${day}" "0-unstable-${day}") ];
    "no version, default.nix" = [ none plain (is "0-unstable" "0-unstable") ];
    "a prerelease, a commit" = [ prerelease (flake true) (is "0.1.0-rc.10" "v0.1.0-rc.10") ];
    "a prerelease, default.nix" = [ prerelease plain (is "0.1.0-rc.10-unstable" "v0.1.0-rc.10-unstable") ];
    "an entry above a prerelease" = [ past (flake true) (is "0.1.0-rc.10-unstable-${day}" "v0.1.0-rc.10-unstable-${day}") ];
    "another suffix" = [ other (flake true) (is "0-unstable-${day}" "0-unstable-${day}") ];
    "a release, a commit" = [ tagged (flake true) (is "0.1.0" "v0.1.0") ];
    "a release, changes" = [ tagged (flake false) (is "0.1.0-unstable-${day}" "v0.1.0-unstable-${day}") ];
    "a release, default.nix" = [ tagged plain (is "0.1.0-unstable" "v0.1.0-unstable") ];
    "an entry above, a commit" = [ after (flake true) (is "0.1.0-unstable-${day}" "v0.1.0-unstable-${day}") ];
    "an entry above, changes" = [ after (flake false) (is "0.1.0-unstable-${day}" "v0.1.0-unstable-${day}") ];
    "an entry above, default.nix" = [ after plain (is "0.1.0-unstable" "v0.1.0-unstable") ];
  };
  failed = builtins.filter (
    name:
    let
      case = builtins.elemAt cases.${name};
    in
    import ./version.nix (case 1 // { text = case 0; }) != case 2
  ) (builtins.attrNames cases);

  # The whole of CHANGES.md, which is long: the rule overflows no stack.
  real = import ./version.nix (flake true // { text = builtins.readFile ../CHANGES.md; });
in
if failed != [ ] then
  throw "version.nix fails: ${builtins.concatStringsSep "; " failed}"
else
  builtins.seq real.version true
