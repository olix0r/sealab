"""Load the small mark, the letters and the palette, and check the rules of the small mark.

The JSON files are the source of truth. This module holds no coordinate of the mark.
"""

import json
from pathlib import Path

HERE = Path(__file__).resolve().parent
WALL = 2


class GridError(ValueError):
    """A matrix breaks a rule of the mark."""


def _read(name):
    return json.loads((HERE / name).read_text())


class Grid:
    """One matrix of the small mark: the set of cells of each role."""

    size = 16

    def __init__(self, name, rows, legend):
        self.name, self.rows = name, rows
        if len(rows) != self.size or any(len(row) != self.size for row in rows):
            raise GridError(f"{name}: a matrix is {self.size} rows of {self.size} cells")
        self.cells = {role: set() for role in legend.values()}
        for y, row in enumerate(rows):
            for x, code in enumerate(row):
                if code not in legend:
                    raise GridError(f"{name}: no code {code!r} in the legend, at x={x} y={y}")
                self.cells[legend[code]].add((x, y))

    def check(self):
        self._check_wall()
        self._check_tether()
        wall = self.cells["wall"]
        if any(around(c) & (wall | self.tether) for c in self.cells["live"]):
            self._fail("a live cell has a clearance of one cell on every side")
        if any(around(c) & wall for c in self.cells["inner-wall"]):
            self._fail("the inner realm has a clearance of one cell from the wall")

    @property
    def tether(self):
        return self.cells["tether"] | self.cells["call"]

    def _fail(self, text):
        raise GridError(f"{self.name}: {text}")

    def _check_wall(self):
        wall = self.cells["wall"]
        if not wall:
            self._fail("no wall")
        xs, ys = [x for x, _ in wall], [y for _, y in wall]
        x0, y0, x1, y1 = min(xs), min(ys), max(xs), max(ys)
        if x1 - x0 != y1 - y0:
            self._fail("the enclosure is not square")
        band = {
            (x, y) for x in range(x0, x1 + 1) for y in range(y0, y1 + 1)
            if min(x - x0, x1 - x, y - y0, y1 - y) < WALL
        }
        if wall - band:
            self._fail("the wall is more than two cells thick")
        gap = band - wall
        rows = sorted({y for _, y in gap})
        if len(rows) != 3 or rows[2] - rows[0] != 2 or gap != {(x, y) for x in (x1 - 1, x1) for y in rows}:
            self._fail("the wall has one opening, three rows high, in its right side")
        if {y for x, y in self.tether & gap if x == x1} != {rows[1]}:
            self._fail("the tether leaves through the middle row of the opening")

    def _check_tether(self):
        cells = self.tether
        if self.cells["tether"] and self.cells["call"]:
            self._fail("the whole tether carries a call or none of it does")
        ends = [c for c in cells if len(near(c) & cells) == 1]
        if len(ends) != 2 or any(len(near(c) & cells) > 2 for c in cells) or not connected(cells):
            self._fail("the tether is one line with two ends and no branch")
        if any(near(c) & (self.cells["wall"] | self.cells["inner-wall"]) for c in cells):
            self._fail("the tether touches a wall, so one color cannot show them apart")


def near(cell):
    x, y = cell
    return {(x + 1, y), (x - 1, y), (x, y + 1), (x, y - 1)}


def around(cell):
    x, y = cell
    return {(x + i, y + j) for i in (-1, 0, 1) for j in (-1, 0, 1)} - {cell}


def connected(cells):
    left = set(cells)
    edge = [left.pop()]
    while edge:
        found = near(edge.pop()) & left
        left -= found
        edge.extend(found)
    return not left


def life(cells):
    """Return the next generation of Conway's Game of Life."""
    places = set(cells).union(*(around(c) for c in cells))
    return {c for c in places if len(around(c) & cells) in ((2, 3) if c in cells else (3,))}


class System:
    """The identity less the film: the small mark, the themes and the letters."""

    def __init__(self):
        grids, palette, self.glyphs = _read("grids.json"), _read("palette.json"), _read("glyphs.json")
        self.states = {n: Grid(n, rows, grids["legend"]) for n, rows in grids["states"].items()}
        for grid in self.states.values():
            grid.check()
        self.colors = palette["colors"]
        self.themes = {
            name: {role: self.colors[color] if color else None for role, color in roles.items()}
            for name, roles in palette["themes"].items()
        }

    def text(self, string, gap=1):
        """Set a string in the small letters on one line. Return its cells and its width."""
        cells, x = set(), 0
        for letter in string:
            rows = self.glyphs["text"][letter]
            cells |= {(x + i, j) for j, row in enumerate(rows) for i, c in enumerate(row) if c == "#"}
            x += len(rows[0]) + gap
        return cells, x - gap

    def wordmark(self, string, gap=4):
        """Set a string in the large letters. Each column and each row of a letter has its own size."""
        font = self.glyphs["wordmark"]
        cells, x = set(), 0
        for letter in string:
            y = 0
            for row, high in zip(font["letters"][letter], font["rows"]):
                at = x
                for code, wide in zip(row, font["columns"]):
                    if code == "#":
                        cells |= {(i, j) for i in range(at, at + wide) for j in range(y, y + high)}
                    at += wide
                y += high
            x += sum(font["columns"]) + gap
        return cells, x - gap
