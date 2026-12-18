"""Compose the marks and the lockups as scenes of integers."""

from motion import draw
from render import Scene

NAME = "SEALAB"
TAGLINE = "systemd environments for agents"
# The lockup's unit is one cell of the large mark.
LEFT, WIDE, HIGH = 56, 220, 50


def draw_small(scene, grid, theme, x, y, unit):
    # Roles of one color make one region, so no seam shows where they meet.
    regions = {}
    for role, color in (*theme.items(), ("inner-wall", theme["wall"])):
        if color and role != "ground":
            regions.setdefault(color, set()).update(grid.cells[role])
    for color, cells in regions.items():
        scene.cells(cells, x, y, unit, color)


def small(grid, theme, unit=1):
    scene = Scene(grid.size * unit, grid.size * unit)
    draw_small(scene, grid, theme, 0, 0, unit)
    return scene


def large(image, palette, unit=1):
    scene = Scene(len(image) * unit, len(image) * unit)
    draw(scene, image, palette, 0, 0, unit)
    return scene


def draw_name(scene, system, theme, x, y, unit, tagline=True):
    """Draw the name, and the tagline with its baseline on the last row of the mark."""
    name, _ = system.wordmark(NAME)
    scene.cells(name, x, y + (0 if tagline else 10 * unit), unit, theme["wall"])
    if tagline:
        scene.cells(system.text(TAGLINE)[0], x, y + 41 * unit, unit, theme["wall"])


def draw_lockup(scene, system, image, palette, theme, x, y, unit, tagline=True):
    draw(scene, image, palette, x, y, unit)
    draw_name(scene, system, theme, x + LEFT * unit, y, unit, tagline)


def lockup(system, image, palette, theme, tagline=True):
    scene = Scene(WIDE, HIGH if tagline else 48)
    draw_lockup(scene, system, image, palette, theme, 0, 0, 1, tagline)
    return scene

