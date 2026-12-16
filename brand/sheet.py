"""Compose the marks, the lockups and the sheet as scenes of integers."""

from model import Grid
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


WIDTH, MARGIN = 1600, 80
HAIRLINE = "#D5D3CB"


def sheet(system, realm):
    s = Scene(WIDTH, 3400)
    c, themes = system.colors, system.themes
    ink, paper = c["ink"], c["paper"]
    palettes = {name: realm.palette(theme) for name, theme in themes.items()}
    stills, film = realm.stills(), realm.images()
    columns = [MARGIN, 584, 1088]

    def label(string, x, y, color, scale=2):
        cells, width = system.text(string)
        s.cells(cells, x, y, scale, color)
        return width * scale

    def band(y, h, color):
        s.rect(0, y, WIDTH, h, color)
        return y

    y = band(0, 500, paper)
    draw_lockup(s, system, stills["active"], palettes["light"], themes["light"], MARGIN + 60, y + 106, 6)

    for y, name, ground, color in ((500, "dark", ink, paper), (1120, "light", paper, ink)):
        band(y, 620, ground)
        for x, (state, image) in zip(columns, stills.items()):
            draw(s, image, palettes[name], x, y + 60, 9)
            label(state, x, y + 524, color, 4)

    y = band(1740, 270, ink)
    first = realm.spec["rest"]
    for i in range(8):
        at = first - 4 + i * 11
        draw(s, film[at], palettes["dark"], MARGIN + i * 185, y + 50, 3)
        label(f"{at}", MARGIN + i * 185, y + 210, paper)

    # The small mark, over the grid that it snaps to.
    y, unit, size = band(2010, 590, paper), 24, Grid.size
    for x, (state, grid) in zip(columns, system.states.items()):
        top = y + 80
        for i in range(size + 1):
            s.rect(x + i * unit, top, 1, size * unit + 1, HAIRLINE)
            s.rect(x, top + i * unit, size * unit + 1, 1, HAIRLINE)
        for i in range(size):
            w = system.text(str(i))[1] * 2
            label(str(i), x + i * unit + (unit - w) // 2, top - 24, ink)
            label(str(i), x - 12 - w, top + i * unit + 5, ink)
        draw_small(s, grid, themes["light"], x, top, unit)
        label(f"{state}, small", x, top + size * unit + 32, ink, 3)

    # One color, and the small sizes at their true pixels.
    y, half = 2600, WIDTH // 2
    for x0, color_theme, mono, ground, color in (
        (0, "light", "mono-ink", paper, ink), (half, "dark", "mono-paper", ink, paper),
    ):
        s.rect(x0, y, half, 460, ground)
        for i, (image, grid) in enumerate(zip(stills.values(), system.states.values())):
            draw(s, image, palettes[mono], x0 + MARGIN + i * 190, y + 60, 3)
            x = x0 + MARGIN + i * 190
            draw(s, image, palettes[color_theme], x, y + 300, 1)
            draw_small(s, grid, themes[color_theme], x + 64, y + 316, 2)
            draw_small(s, grid, themes[color_theme], x + 112, y + 332, 1)
        label(mono, x0 + MARGIN, y + 224, color)
        label("48px, 32px, 16px", x0 + MARGIN, y + 368, color)

    y, w = 3060, WIDTH // len(c)
    for i, (name, value) in enumerate(c.items()):
        s.rect(i * w, y, w, 340, value)
        color = paper if name in ("ink", "cobalt") else ink
        label(name, i * w + 40, y + 234, color, 4)
        label(value.lower(), i * w + 40, y + 280, color)
    return s
