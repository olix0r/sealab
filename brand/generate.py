#!/usr/bin/env python3
"""Generate every file of the identity from the JSON files beside it.

    generate.py             write out/
    generate.py --check     fail if out/ differs from the sources
    generate.py frames DIR  write each frame of the film as a numbered PNG
"""

import argparse
import struct
import sys
import zlib
from pathlib import Path

import preview
from model import HERE, GridError, System
from motion import Realm, draw
from render import Scene, film_png
from sheet import large, lockup, sheet, small

OUT = HERE / "out"
ICON_SIZES = (16, 32, 48, 192)


def build(system, realm):
    """Return every generated file as a map from its path to its bytes."""
    files = {}
    stills, images, fps = realm.stills(), realm.images(), realm.spec["fps"]
    title = "Sealab: systemd environments for agents"
    for name, theme in system.themes.items():
        palette = realm.palette(theme)
        for state, image in stills.items():
            files[f"mark/{state}-{name}.svg"] = large(image, palette).svg(f"Sealab, {state}")
            files[f"small/{state}-{name}.svg"] = small(system.states[state], theme).svg(f"Sealab, {state}")
        files[f"lockup/lockup-{name}.svg"] = lockup(system, stills["active"], palette, theme).svg(title)
        files[f"lockup/name-{name}.svg"] = lockup(system, stills["active"], palette, theme, tagline=False).svg("Sealab")
    for name in ("dark", "light"):
        theme, palette = system.themes[name], realm.palette(system.themes[name])
        files[f"film/mark-{name}.png"] = film_png([large(i, palette) for i in images], fps, 8)
        files[f"film/lockup-{name}.png"] = film_png([lockup(system, i, palette, theme) for i in images], fps, 4)
        for state, grid in system.states.items():
            for size in ICON_SIZES:
                # The large mark needs one pixel for each of its cells.
                scene = small(grid, theme) if size < realm.size else large(stills[state], palette)
                files[f"icon/{state}-{name}-{size}.png"] = scene.png(size // scene.width)
    scene = sheet(system, realm)
    files["sheet.svg"] = scene.svg("Sealab: the mark, its states and the lockup")
    files["sheet.png"] = scene.png()
    files["preview.html"] = preview.page(system, realm)
    return {path: data.encode() if isinstance(data, str) else data for path, data in files.items()}


def pixels(png):
    """Return the chunks of a PNG with the pixels unpacked, which do not depend on the version of zlib."""
    at, out = 8, []
    while at < len(png):
        size, tag = struct.unpack(">I4s", png[at:at + 8])
        data = png[at + 8:at + 8 + size]
        if tag == b"IDAT":
            data = zlib.decompress(data)
        elif tag == b"fdAT":
            data = data[:4] + zlib.decompress(data[4:])
        out.append((tag, data))
        at += size + 12
    return out


def stale(files):
    """Return the paths in out/ that are missing, that differ or that no source makes."""
    found = {p.relative_to(OUT).as_posix() for p in OUT.rglob("*") if p.is_file()}
    bad = {path for path in found - set(files) if not path.endswith(".DS_Store")}
    for path, data in files.items():
        if path not in found:
            bad.add(path)
            continue
        have = (OUT / path).read_bytes()
        if have != data and not (path.endswith(".png") and pixels(have) == pixels(data)):
            bad.add(path)
    return sorted(bad)


def write(files):
    changed = stale(files)
    for path in changed:
        target = OUT / path
        if path in files:
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_bytes(files[path])
        else:
            target.unlink()
    print(f"{len(files)} files in {OUT.name}/, {len(changed)} changed")


def frames(theme, realm, directory, unit):
    """Write the frames on an opaque ground with a margin, for a video encoder."""
    directory.mkdir(parents=True, exist_ok=True)
    palette, side = realm.palette(theme), (realm.size + 8) * unit
    for i, image in enumerate(realm.images()):
        scene = Scene(side, side, palette[0])
        draw(scene, image, palette, 4 * unit, 4 * unit, unit)
        (directory / f"{i:03}.png").write_bytes(scene.png())


def main():
    try:
        system = System()
    except GridError as error:
        sys.exit(f"generate.py: {error}")
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--check", action="store_true")
    verbs = parser.add_subparsers(dest="verb")
    frames_ = verbs.add_parser("frames")
    frames_.add_argument("directory", type=Path)
    frames_.add_argument("--theme", choices=system.themes, default="dark")
    frames_.add_argument("--unit", type=int, default=8, help="pixels for each cell")
    args = parser.parse_args()
    if args.verb == "frames":
        if args.unit < 1:
            parser.error("--unit is 1 or more")
        frames(system.themes[args.theme], Realm(), args.directory, args.unit)
        return
    files = build(system, Realm())
    if not args.check:
        write(files)
    elif bad := stale(files):
        sys.exit("generate.py: out/ is stale, run generate.py:\n  " + "\n  ".join(bad))


if __name__ == "__main__":
    main()
