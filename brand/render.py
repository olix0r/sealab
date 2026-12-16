"""Draw scenes of integer rectangles and cell regions as SVG and as PNG.

A scene holds integers only, so the SVG and the PNG of one scene agree to the pixel.
"""

import struct
import zlib


def outline(cells):
    """Return the boundary of a set of cells as SVG path data.

    One path for each region leaves no inner edge, so a renderer that smooths edges shows no seam between two cells.
    """
    edges = {}
    for x, y in sorted(cells):
        for inside, a, b in (
            ((x, y - 1), (x, y), (x + 1, y)),
            ((x + 1, y), (x + 1, y), (x + 1, y + 1)),
            ((x, y + 1), (x + 1, y + 1), (x, y + 1)),
            ((x - 1, y), (x, y + 1), (x, y)),
        ):
            if inside not in cells:
                edges.setdefault(a, []).append(b)
    data = []
    while edges:
        start = min(edges)
        points, at = [start], start
        while True:
            ends = edges[at]
            # Two cells that meet at a corner give that corner two ways out. Turn right, to stay on one cell.
            if len(ends) == 2:
                back = points[-2] if len(points) > 1 else None
                ends.sort(key=lambda end: _turn(back, at, end))
            at_next = ends.pop(0)
            if not ends:
                del edges[at]
            at = at_next
            if at == start:
                break
            points.append(at)
        corners = [
            p for i, p in enumerate(points)
            if not _straight(points[i - 1], p, points[(i + 1) % len(points)])
        ]
        path, (px, py) = f"M{corners[0][0]} {corners[0][1]}", corners[0]
        for x, y in corners[1:]:
            path += f"H{x}" if y == py else f"V{y}"
            px, py = x, y
        data.append(path + "Z")
    return "".join(data)


def _straight(a, b, c):
    return a[0] == b[0] == c[0] or a[1] == b[1] == c[1]


def _turn(back, at, end):
    if back is None:
        return 0
    into = (at[0] - back[0], at[1] - back[1])
    out = (end[0] - at[0], end[1] - at[1])
    return -(into[0] * out[1] - into[1] * out[0])


class Scene:
    """A list of cell regions, each with a colour, an integer origin and an integer cell size."""

    def __init__(self, width, height, ground=None):
        self.width, self.height = width, height
        self.items = []
        if ground:
            self.rect(0, 0, width, height, ground)

    def rect(self, x, y, w, h, color):
        self.items.append(("rect", (x, y, w, h), color))

    def cells(self, cells, x, y, unit, color):
        if cells:
            self.items.append(("cells", (frozenset(cells), x, y, unit), color))

    def svg(self, title=None, scale=1):
        # No shape-rendering="crispEdges": at a size that the grid does not divide, it rounds equal strokes to unequal widths.
        out = [
            f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 {self.width} {self.height}" '
            f'width="{self.width * scale}" height="{self.height * scale}"'
            + (f' role="img" aria-label="{title}"><title>{title}</title>' if title else ">")
        ]
        for kind, shape, color in self.items:
            if kind == "rect":
                x, y, w, h = shape
                out.append(f'<path fill="{color}" d="M{x} {y}h{w}v{h}h-{w}z"/>')
            else:
                cells, x, y, unit = shape
                d = outline(cells)
                at = "" if (x, y, unit) == (0, 0, 1) else (
                    f' transform="translate({x} {y})' + (f' scale({unit})"' if unit != 1 else '"'))
                out.append(f'<path fill="{color}" fill-rule="evenodd"{at} d="{d}"/>')
        return "\n".join(out) + "\n</svg>\n"

    def png(self, scale=1):
        """Return the scene as a PNG. A place that no item covers is transparent."""
        return film_png([self], 1, scale)

    def raster(self, scale=1):
        """Return the scene as rows of RGBA pixels."""
        width, height = self.width * scale, self.height * scale
        rows = [bytearray(width * 4) for _ in range(height)]

        def fill(x, y, w, h, color):
            pixel = bytes.fromhex(color[1:]) + b"\xff"
            x0, x1 = max(0, x * scale), min(width, (x + w) * scale)
            if x1 <= x0:
                return
            for j in range(max(0, y * scale), min(height, (y + h) * scale)):
                rows[j][x0 * 4:x1 * 4] = pixel * (x1 - x0)

        for kind, shape, color in self.items:
            if kind == "rect":
                fill(*shape, color)
            else:
                cells, x, y, unit = shape
                for cx, cy in cells:
                    fill(x + cx * unit, y + cy * unit, unit, unit, color)

        return rows


def film_png(scenes, fps, scale=1):
    """Return scenes of one size as a PNG. More than one scene makes an animated PNG, which loops.

    Each frame after the first holds only the rectangle that changed.
    """
    width, height = scenes[0].width * scale, scenes[0].height * scale

    def chunk(tag, body):
        return struct.pack(">I", len(body)) + tag + body + struct.pack(">I", zlib.crc32(tag + body))

    def pack(rows):
        return zlib.compress(b"".join(b"\0" + bytes(r) for r in rows), 9)

    out = [b"\x89PNG\r\n\x1a\n", chunk(b"IHDR", struct.pack(">IIBBBBB", width, height, 8, 6, 0, 0, 0))]
    if len(scenes) > 1:
        out.append(chunk(b"acTL", struct.pack(">II", len(scenes), 0)))
    before, serial = None, 0
    for scene in scenes:
        rows = scene.raster(scale)
        x0, y0, x1, y1 = (0, 0, width, height) if before is None else _changed(before, rows)
        if len(scenes) > 1:
            out.append(chunk(b"fcTL", struct.pack(">IIIIIHHBB", serial, x1 - x0, y1 - y0, x0, y0, 1, fps, 0, 0)))
            serial += 1
        data = pack([row[x0 * 4:x1 * 4] for row in rows[y0:y1]])
        if before is None:
            out.append(chunk(b"IDAT", data))
        else:
            out.append(chunk(b"fdAT", struct.pack(">I", serial) + data))
            serial += 1
        before = rows
    return b"".join(out) + chunk(b"IEND", b"")


def _changed(a, b):
    """Return the rectangle that holds each pixel that differs, or one pixel if none does."""
    ys = [y for y in range(len(a)) if a[y] != b[y]]
    if not ys:
        return 0, 0, 1, 1
    xs = [x for y in ys for x in range(len(a[y]) // 4) if a[y][x * 4:x * 4 + 4] != b[y][x * 4:x * 4 + 4]]
    return min(xs), ys[0], max(xs) + 1, ys[-1] + 1
