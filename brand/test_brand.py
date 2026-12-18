"""Tests for the mark: the rules of the small mark, the loop of the film, the contrast of the themes and the agreement of the outputs."""

import re
import struct
import unittest

import generate
import terminal
from model import Grid, GridError, System, _read, around
from motion import Realm
from render import Scene, film_png, outline
from compose import lockup, small

LEGEND = _read("grids.json")["legend"]


def luminance(color):
    parts = [int(color[i:i + 2], 16) / 255 for i in (1, 3, 5)]
    r, g, b = [p / 12.92 if p <= 0.04045 else ((p + 0.055) / 1.055) ** 2.4 for p in parts]
    return 0.2126 * r + 0.7152 * g + 0.0722 * b


def contrast(a, b):
    high, low = sorted((luminance(a), luminance(b)), reverse=True)
    return (high + 0.05) / (low + 0.05)


def inside(path, x, y):
    """Say by the even-odd rule if the center of a cell is inside path data."""
    crossings = 0
    for contour in path.split("Z")[:-1]:
        points = []
        for op, args in re.findall(r"([MHV])([\d ]+)", contour):
            values = [int(v) for v in args.split()]
            px, py = points[-1] if points else (0, 0)
            points.append(tuple(values) if op == "M" else (values[0], py) if op == "H" else (px, values[0]))
        for (ax, ay), (bx, by) in zip(points, points[1:] + points[:1]):
            if ax == bx and ax > x and min(ay, by) <= y < max(ay, by):
                crossings += 1
    return crossings % 2 == 1


class TestGrids(unittest.TestCase):
    def setUp(self):
        self.system = System()

    def change(self, name, x, y, code):
        rows = list(self.system.states[name].rows)
        rows[y] = rows[y][:x] + code + rows[y][x + 1:]
        return Grid(name, rows, LEGEND)

    def test_a_broken_rule_is_refused(self):
        for text, grid in {
            "touches a wall": self.change("idle", 9, 1, "="),
            "one opening": self.change("idle", 0, 5, "."),
            "clearance": self.change("idle", 3, 4, "o"),
            "two ends": self.change("idle", 12, 0, "."),
            "two cells thick": self.change("idle", 2, 4, "#"),
        }.items():
            with self.subTest(text), self.assertRaisesRegex(GridError, text):
                grid.check()

    def test_a_matrix_is_16_by_16_of_known_codes(self):
        with self.assertRaises(GridError):
            Grid("short", ["." * 16] * 15, LEGEND)
        with self.assertRaises(GridError):
            self.change("idle", 0, 0, "?")

    def test_the_small_mark_is_a_third_of_the_large_one(self):
        spec = _read("realm.json")
        self.assertEqual(spec["size"], 3 * Grid.size)
        self.assertEqual(spec["enclosure"]["wall"], 3 * 2)
        self.assertEqual(spec["tether"]["width"], 3 * 1)


class TestThemes(unittest.TestCase):
    def test_contrast(self):
        for name, theme in System().themes.items():
            for role in ("wall", "live", "tether", "call"):
                with self.subTest(theme=name, role=role):
                    self.assertGreaterEqual(contrast(theme[role], theme["ground"]), 4.5)

    def test_lime_is_never_on_paper(self):
        system = System()
        for name, theme in system.themes.items():
            if theme["ground"] == system.colors["paper"]:
                self.assertNotIn(system.colors["lime"], theme.values(), name)


class TestRealm(unittest.TestCase):
    def setUp(self):
        self.realm = Realm()

    def test_the_film_is_a_loop(self):
        film = self.realm.film()
        self.assertEqual(self.realm.step(film[-1][0]), film[0][0])
        live, trail, _ = film[-1]
        decay = self.realm.spec["decay"]
        want = {c: v * decay for c, v in trail.items() if v > 0.08} | {c: decay for c in live}
        self.assertEqual({c: v for c, v in want.items() if c not in film[0][0]}, film[0][1])

    def test_the_tether_is_clear_of_the_wall(self):
        for wall, tether in (
            (self.realm.wall, self.realm.tether),
            (self.realm.nested_wall | self.realm.inner_wall, self.realm.nested_tether),
        ):
            cells = set().union(*tether)
            self.assertTrue(all(0 <= v < self.realm.size for c in cells for v in c))
            self.assertFalse(set().union(*(around(c) for c in cells)) & wall)

    def test_the_bloom_stays_in_the_chamber(self):
        for live in self.realm.bloom():
            self.assertLessEqual(live, self.realm.floor)

    def test_half_blocks_lose_nothing(self):
        film, ground = terminal.realm_film("dark")
        grid = terminal.characters(film[56], "half", 48, 24, ground)
        back = []
        for row in grid:
            back.append([(front if char == "▀" else None) or ground for char, front, _ in row])
            back.append([(front if char == "▄" else behind) or ground for char, front, behind in row])
        self.assertEqual(back, film[56])


class TestOutput(unittest.TestCase):
    def test_an_outline_covers_the_same_cells(self):
        regions = [cells for grid in System().states.values() for cells in grid.cells.values() if cells]
        regions += [live for live, _, _ in Realm().film()[::9]]
        for cells in regions:
            path = outline(cells)
            got = {(x, y) for x in range(48) for y in range(48) if inside(path, x, y)}
            self.assertEqual(got, cells)

    def test_a_drawing_holds_integers_only(self):
        system, realm = System(), Realm()
        theme = system.themes["light"]
        scenes = [small(grid, theme) for grid in system.states.values()]
        scenes += [lockup(system, image, realm.palette(theme), theme) for image in realm.stills().values()]
        for scene in scenes:
            self.assertNotIn(".", "".join(re.findall(r' d="([^"]*)"', scene.svg())))

    def test_an_animated_png_plays_back_the_frames(self):
        scenes = []
        for x in (0, 2, 2, 5):
            scene = Scene(8, 4)
            scene.rect(x, 1, 2, 2, "#88FF00")
            scenes.append(scene)
        canvas, at, played = [bytearray(8 * 4) for _ in range(4)], None, []
        for tag, data in generate.pixels(film_png(scenes, 12)):
            if tag == b"fcTL":
                wide, high, left, top = struct.unpack(">IIII", data[4:20])
                at = (left, top, wide, high)
            elif tag in (b"IDAT", b"fdAT"):
                data = data if tag == b"IDAT" else data[4:]
                left, top, wide, high = at
                for j in range(high):
                    row = data[j * (wide * 4 + 1) + 1:(j + 1) * (wide * 4 + 1)]
                    canvas[top + j][left * 4:(left + wide) * 4] = row
                played.append([bytes(r) for r in canvas])
        self.assertEqual(played, [[bytes(r) for r in scene.raster()] for scene in scenes])

    def test_out_is_current(self):
        self.assertEqual(generate.stale(generate.build(System(), Realm())), [])


if __name__ == "__main__":
    unittest.main()
