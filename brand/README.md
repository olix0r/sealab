# The mark

<picture>
  <source media="(prefers-color-scheme: dark) and (prefers-reduced-motion: reduce)" srcset="out/lockup/lockup-dark.svg">
  <source media="(prefers-color-scheme: dark)" srcset="out/film/lockup-dark.png">
  <source media="(prefers-reduced-motion: reduce)" srcset="out/lockup/lockup-light.svg">
  <img alt="Sealab: systemd environments for agents" src="out/film/lockup-light.png" width="660">
</picture>

The mark shows a realm: a heavy wall, a chamber, what lives in it, and one tether that leaves through one opening.
The tether is the realm's one unix socket.

There are two drawings of it.
The large mark is 48 cells wide, and it moves.
The small mark is 16 cells wide, a third of the large one, for a size below 48px.

Every drawing is made of whole cells, so it is sharp at each multiple of its grid.

## Change it

| File | It holds |
|---|---|
| `realm.json` | the large mark: its geometry, the seed of the film and the speed |
| `grids.json` | the small mark: one matrix for each state |
| `glyphs.json` | the letters of the name and of the tagline |
| `palette.json` | the colors, and the color of each role in each theme |

Edit a file, then run:

```console
$ python3 brand/generate.py            # write out/
$ python3 brand/generate.py --check    # fail if out/ is stale
$ python3 -m unittest discover brand   # run the tests
```

The generator needs Python 3 and no package.
Do not edit a file in `out/`.

## The film

The chamber is 31 cells wide, and Conway's Game of Life runs in it.
A pulsar is at rest.
A call comes in on the tether and disturbs it, the pattern blooms for 73 generations, and it settles to the same pulsar.
Then the answer goes out.
The last frame leads to the first, so the film is a loop with no cut.
Each cell that dies leaves a trail that fades.

`motion.py` draws each frame as an image, and `terminal.py` takes samples of that image for a terminal, so it plays any film:

```console
$ python3 brand/terminal.py                       # half blocks: one character for two cells
$ python3 brand/terminal.py --mode braille
$ python3 brand/terminal.py --mode ascii
$ python3 brand/terminal.py --film clip.gif       # needs ffmpeg
```

`generate.py frames DIR` writes the frames as PNG files, for a video encoder.

## The states

- **idle**: the pulsar is at rest.
- **active**: the pattern is in bloom, and the tether carries a call.
- **nested**: the opening is higher, and the tether steps down to the opening of a second realm in the chamber.

## The small mark

| Code | Role |
|---|---|
| `.` | ground |
| `_` | floor of the chamber |
| `#` | wall |
| `%` | wall of an inner realm |
| `o` | live cell |
| `-` | trail |
| `=` | tether |
| `+` | tether that carries a call |

`Grid.check()` in `model.py` refuses a matrix that breaks one of these rules:

- The enclosure is square, and its wall is two cells thick.
- The wall has one opening, three rows high, in its right side, and the tether leaves through the middle row.
- The tether is one line with two ends and no branch, and it touches no wall.
- A live cell and an inner realm each have a clearance of one cell.

The clearances let one color show every part.

## The themes

`dark` and `light` name the ground that they are for.
`mono-paper` and `mono-ink` use one color on a dark and on a light ground.
Lime is for a dark ground, and never for paper.
Each drawing leaves its ground transparent.

## The files in `out/`

| Path | It holds |
|---|---|
| `preview.html` | the film in the lockup, as a mark and as a terminal shows it |
| `sheet.svg`, `sheet.png` | everything on one sheet |
| `lockup/lockup-*` | the mark, the name and the tagline, from 220px wide |
| `lockup/name-*` | the mark and the name |
| `film/` | the lockup and the mark as animated PNG files |
| `mark/`, `small/` | each state of the large and of the small mark |
| `icon/` | each state as a PNG: the small mark at 16px and 32px, the large mark at 48px and 192px |
