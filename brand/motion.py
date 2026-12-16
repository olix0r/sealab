"""Simulate the realm on a grid of 48 cells and draw each frame as an image.

A call comes in on the tether and disturbs a pulsar that is at rest. The pattern blooms, and settles to the same pulsar.
The last frame leads to the first, so the film is a loop with no cut. realm.json holds every number.
"""

from model import _read, around, life

CODES = "0123456789abcdefghijklmnopqrstuvwxyz"


def square(x, y, size):
    return {(i, j) for i in range(x, x + size) for j in range(y, y + size)}


def ring(x, y, size, wall):
    return square(x, y, size) - square(x + wall, y + wall, size - 2 * wall)


def stroke(points, width):
    """Return the cells of each step along a line of square pen marks."""
    steps, at = [], points[0]
    steps.append(square(*at, width))
    for to in points[1:]:
        while at != to:
            at = (at[0] + (to[0] > at[0]) - (to[0] < at[0]), at[1] + (to[1] > at[1]) - (to[1] < at[1]))
            steps.append(square(*at, width))
    return steps


class Realm:
    def __init__(self):
        self.spec = spec = _read("realm.json")
        self.size = spec["size"]
        box, pen, gap = spec["enclosure"], spec["tether"]["width"], spec["tether"]["gap"]
        x, y, side, wall = box["x"], box["y"], box["size"], box["wall"]
        self.floor = square(x + wall, y + wall, side - 2 * wall)
        self.center = (x + side // 2, y + side // 2)
        cx, cy = self.center
        self.pulsar = self.reflect(spec["pulsar"])
        self.seed = self.reflect(spec["seed"])

        right, last = x + side, self.size - pen

        def opening(left, top, thick):
            return {(i, j) for i in range(left, left + thick) for j in range(top - gap, top + pen + gap)}

        # The tether runs from its far end to the realm, the way that a call goes.
        top = cy - pen // 2
        self.wall = ring(x, y, side, wall) - opening(right - wall, top, wall)
        self.tether = stroke([(28, 0), (last, 0), (last, top), (right - wall, top)], pen)

        inner, thin = spec["inner"]["size"], spec["inner"]["wall"]
        ix, iy = cx - inner // 2, cy - inner // 2
        upper = top - 6
        self.nested_wall = ring(x, y, side, wall) - opening(right - wall, upper, wall)
        self.inner_wall = ring(ix, iy, inner, thin) - opening(ix + inner - thin, top, thin)
        between = ix + inner + 1
        self.nested_tether = stroke(
            [(28, 0), (last, 0), (last, upper), (between, upper), (between, top), (ix + inner - thin, top)], pen)

    def reflect(self, offsets):
        cx, cy = self.center
        return {
            (cx + i, cy + j) for a, b in offsets for p, q in ((a, b), (b, a)) for i in (p, -p) for j in (q, -q)
        }

    def step(self, live):
        return life(live) & self.floor

    def bloom(self):
        """Return each generation from the disturbed pulsar until the pulsar is whole again."""
        live, out = self.pulsar ^ self.seed, []
        while live != self.pulsar:
            out.append(live)
            live = self.step(live)
            if len(out) > 1000:
                raise ValueError("realm.json: the seed does not settle to the pulsar")
        return out

    def film(self):
        """Return the frames as (live cells, trail by cell, cells of the call)."""
        rest = self.spec["rest"]
        pulse = [self.pulsar]
        while len(pulse) < 3:
            pulse.append(self.step(pulse[-1]))
        quiet = [pulse[i % 3] for i in range(rest)]
        course = quiet + self.bloom() + quiet
        path = self.tether
        calls = []
        for i in range(len(course)):
            # The call comes in over the first rest, and the answer goes out over the last.
            back = i - (len(course) - rest)
            at = i / (rest - 1) if i < rest else 1 - back / (rest - 1) if back >= 0 else None
            head = None if at is None else round(at * (len(path) - 1))
            calls.append(set() if head is None else set().union(*path[max(0, head - 3):head + 4]))

        # One lap first, so that the trail at the start is the trail that the end leaves.
        trail, frames = {}, []
        for live, call in list(zip(course, calls)) * 2:
            trail = {c: v * self.spec["decay"] for c, v in trail.items() if v > 0.08 and c not in live}
            frames.append((live, dict(trail), call))
            trail.update({c: 1.0 for c in live})
        return frames[len(course):]

    def palette(self, theme):
        """Return the colors by code: ground, floor, wall, tether, call, live, then the levels of the trail."""
        levels, ground = self.spec["levels"], theme["ground"]
        return [theme[k] for k in ("ground", "ground", "wall", "tether", "call", "live")] + [
            mix(ground, theme["trail"] or ground, (i + 1) / levels) for i in range(levels)]

    def paint(self, frame, nested=False):
        """Return an image as rows of codes."""
        live, trail, call = frame
        levels = self.spec["levels"]
        image = [[0] * self.size for _ in range(self.size)]

        def fill(cells, code):
            for i, j in cells:
                image[j][i] = code

        fill(self.floor, 1)
        for (i, j), v in trail.items():
            image[j][i] = 6 + min(levels - 1, int(v * levels))
        fill(live, 5)
        fill(self.nested_wall | self.inner_wall if nested else self.wall, 2)
        tether = set().union(*(self.nested_tether if nested else self.tether))
        fill(tether, 3)
        fill(call, 4)
        return ["".join(CODES[c] for c in row) for row in image]

    def stills(self):
        """Return the three states as images. Each one is a frame of the film, or the pulsar in an inner realm."""
        frames = self.film()
        live, trail, _ = frames[self.spec["rest"] + self.spec["peak"]]
        # The pulsar has three phases, and the one with the most cells is the one that a small size shows best.
        rest = max((frame[0] for frame in frames[:3]), key=len)
        return {
            "idle": self.paint((rest, {}, set())),
            "active": self.paint((live, trail, set().union(*self.tether))),
            "nested": self.paint((rest, {}, set()), nested=True),
        }

    def images(self):
        return [self.paint(frame) for frame in self.film()]


def mix(a, b, t):
    return "#" + "".join(
        f"{round(int(a[i:i + 2], 16) * (1 - t) + int(b[i:i + 2], 16) * t):02X}" for i in (1, 3, 5))


def draw(scene, image, palette, x, y, unit, ground=False):
    # Cells of one color make one region, so no seam shows where they meet.
    regions = {}
    for j, row in enumerate(image):
        for i, code in enumerate(row):
            color = palette[CODES.index(code)]
            if ground or color != palette[0]:
                regions.setdefault(color, set()).add((i, j))
    for color, cells in sorted(regions.items()):
        scene.cells(cells, x, y, unit, color)
