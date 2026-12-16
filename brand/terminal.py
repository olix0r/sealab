#!/usr/bin/env python3
"""Play a film in a terminal. The terminal takes samples of the image, so any film works.

    terminal.py                          play the realm, in half blocks
    terminal.py --mode braille           eight dots for each character
    terminal.py --mode ascii             a ramp of plain characters
    terminal.py --film clip.gif          play another film, which ffmpeg reads
    terminal.py --frame 56 --plain       print one frame with no color
"""

import argparse
import shutil
import subprocess
import sys
import time

from model import System, _read
from motion import CODES, Realm

RAMP = " .:-=+*#%@"
# The bit of each dot of a Braille character, by row and then by column.
DOTS = ((1, 8), (2, 16), (4, 32), (64, 128))
SAMPLES = {"half": (1, 2), "braille": (2, 4), "ascii": (1, 2)}


def rgb(color):
    return tuple(int(color[i:i + 2], 16) for i in (1, 3, 5))


def light(pixel):
    return (0.2126 * pixel[0] + 0.7152 * pixel[1] + 0.0722 * pixel[2]) / 255


def resample(image, width, height):
    """Return the mean color of each area of an image, which is rows of pixels."""
    across, down = len(image[0]), len(image)
    if (across, down) == (width, height):
        return image
    out = []
    for j in range(height):
        top, bottom = j * down // height, max(j * down // height + 1, (j + 1) * down // height)
        row = []
        for i in range(width):
            left, right = i * across // width, max(i * across // width + 1, (i + 1) * across // width)
            area = [p for line in image[top:bottom] for p in line[left:right]]
            row.append(tuple(sum(p[c] for p in area) // len(area) for c in range(3)))
        out.append(row)
    return out


def characters(image, mode, columns, rows, ground):
    """Return rows of (character, color, color behind). A color that is None is the terminal's own."""
    wide, high = SAMPLES[mode]
    dots = resample(image, columns * wide, rows * high)
    base = light(ground)
    out = []
    for j in range(rows):
        row = []
        for i in range(columns):
            block = [[dots[j * high + y][i * wide + x] for x in range(wide)] for y in range(high)]
            pixels = [p for line in block for p in line]
            if mode == "half":
                upper, lower = (None if p == ground else p for p in pixels)
                row.append((" ", None, None) if upper is lower is None
                           else ("▄", lower, None) if upper is None else ("▀", upper, lower))
                continue
            # Ink is the distance from the ground, so a light ground works as a dark one does.
            ink = [max(abs(light(p) - base), max(abs(a - b) for a, b in zip(p, ground)) / 510) for p in pixels]
            if mode == "braille":
                bits = sum(DOTS[n // 2][n % 2] for n, v in enumerate(ink) if v > 0.2)
                lit = [p for p, v in zip(pixels, ink) if v > 0.2]
                char = chr(0x2800 + bits) if bits else " "
            else:
                lit = [p for p, v in zip(pixels, ink) if v > 0.05]
                char = RAMP[min(len(RAMP) - 1, round(sum(ink) / len(ink) * (len(RAMP) - 1)))]
            color = tuple(sum(p[c] for p in lit) // len(lit) for c in range(3)) if lit else None
            row.append((char, color, None))
        out.append(row)
    return out


def ansi(grid):
    lines = []
    for row in grid:
        line, state = "", (None, None)
        for char, front, behind in row:
            if (front, behind) != state:
                line += "\x1b[0m"
                line += "\x1b[38;2;%d;%d;%dm" % front if front else ""
                line += "\x1b[48;2;%d;%d;%dm" % behind if behind else ""
                state = (front, behind)
            line += char
        lines.append(line + "\x1b[0m\x1b[K")
    return "\n".join(lines)


def plain(grid):
    return "\n".join("".join(cell[0] for cell in row).rstrip() for row in grid)


def realm_film(theme):
    realm = Realm()
    palette = [rgb(c) for c in realm.palette(System().themes[theme])]
    return [[[palette[CODES.index(c)] for c in row] for row in image] for image in realm.images()], palette[0]


def read_film(path, width, height, fps):
    """Read a film with ffmpeg, fitted in the size with the color of its first corner around it."""
    fit = f"fps={fps},scale={width}:{height}:force_original_aspect_ratio=decrease:flags=area"
    probe = ["ffmpeg", "-v", "error", "-i", path, "-f", "rawvideo", "-pix_fmt", "rgb24"]
    corner = subprocess.run(probe + ["-vf", "crop=1:1:0:0", "-frames:v", "1", "-"], capture_output=True, check=True).stdout
    pad = f",pad={width}:{height}:-1:-1:color=0x{corner[:3].hex()}"
    data = subprocess.run(probe + ["-vf", fit + pad, "-"], capture_output=True, check=True).stdout
    size = width * height * 3
    return [
        [[tuple(data[k:k + 3]) for k in range(at + j * width * 3, at + (j + 1) * width * 3, 3)] for j in range(height)]
        for at in range(0, len(data) - size + 1, size)
    ], tuple(corner[:3])


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--mode", choices=SAMPLES, default="half")
    parser.add_argument("--columns", type=int, default=48)
    parser.add_argument("--theme", choices=System().themes, default="dark")
    parser.add_argument("--film", help="a film that ffmpeg reads")
    parser.add_argument("--fps", type=int, default=_read("realm.json")["fps"])
    parser.add_argument("--loops", type=int, default=3, help="0 plays until Ctrl-C")
    parser.add_argument("--frame", type=int, help="print one frame and stop")
    parser.add_argument("--plain", action="store_true", help="print no color")
    args = parser.parse_args()
    if args.columns < 2 or args.fps < 1:
        parser.error("--columns is 2 or more, and --fps is 1 or more")

    columns, rows = args.columns, args.columns // 2
    wide, high = SAMPLES[args.mode]
    if args.film:
        if not shutil.which("ffmpeg"):
            sys.exit("terminal.py: --film needs ffmpeg")
        try:
            film, ground = read_film(args.film, columns * wide, rows * high, args.fps)
        except subprocess.CalledProcessError as error:
            sys.exit(f"terminal.py: {error.stderr.decode().strip()}")
    else:
        film, ground = realm_film(args.theme)
    show = plain if args.plain else ansi
    if args.frame is not None:
        print(show(characters(film[args.frame % len(film)], args.mode, columns, rows, ground)))
        return
    frames = [show(characters(image, args.mode, columns, rows, ground)) for image in film]
    if not sys.stdout.isatty():
        sys.exit("terminal.py: the output is no terminal, use --frame")
    lap = 0
    sys.stdout.write("\x1b[?25l" + "\n" * (rows - 1))
    try:
        while not args.loops or lap < args.loops:
            for frame in frames:
                sys.stdout.write(f"\r\x1b[{rows - 1}A{frame}")
                sys.stdout.flush()
                time.sleep(1 / args.fps)
            lap += 1
    except KeyboardInterrupt:
        pass
    finally:
        sys.stdout.write("\x1b[0m\x1b[?25h\n")


if __name__ == "__main__":
    main()
