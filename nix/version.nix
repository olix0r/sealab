# The version of a Go binary of a build of Nix, from the text of CHANGES.md:
# `version` is that of the package, and `stamp` is what `sealab version`
# prints. `day` is the day of the tree, or null. `clean` says that the tree is
# known to have no changes.
#
# A commit after a tag that adds no entry has the version of the release: the
# text cannot tell the two apart, and the commit that `sealab version` prints
# does.
{
  text,
  day ? null,
  clean ? false,
}:
let
  # Line by line: `builtins.match` over the whole text can overflow the stack.
  lines = builtins.filter builtins.isString (builtins.split "\n" text);
  # The headings `## ` outside the fences.
  inherit
    (builtins.foldl'
      (
        seen: line:
        if builtins.substring 0 3 line == "```" then
          seen // { fenced = !seen.fenced; }
        else if !seen.fenced && builtins.substring 0 3 line == "## " then
          seen // { headings = seen.headings ++ [ line ]; }
        else
          seen
      )
      {
        fenced = false;
        headings = [ ];
      }
      lines
    )
    headings
    ;
  # The number in each heading, or null for the heading of an entry.
  numbers = map (builtins.match "## v([0-9]+[.][0-9]+[.][0-9]+(-rc[.][1-9][0-9]*)?), .*") headings;
  versions = builtins.filter (number: number != null) numbers;
  newest = builtins.head (builtins.head versions);
  unstable = base: "${base}-unstable${if day == null then "" else "-${day}"}";
  # The tree is that of the release when no entry stands above its heading.
  released = clean && builtins.head numbers != null;
  version = if released then newest else unstable newest;
in
if versions == [ ] then
  {
    version = unstable "0";
    stamp = unstable "0";
  }
else
  {
    inherit version;
    stamp = "v${version}";
  }
