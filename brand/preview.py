"""Write the page that plays the film: in the lockup, as a mark, and as a terminal shows it."""

import json

from render import Scene
from sheet import HIGH, LEFT, WIDE, draw_name, small
from terminal import characters, plain, realm_film

PAGE = """<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>Sealab mark</title>
<meta name="viewport" content="width=device-width">
<style>
*{box-sizing:border-box}
body{margin:0;background:INK;color:PAPER;font:16px/1.5 ui-monospace,Menlo,Consolas,monospace}
section{padding:48px max(16px,4vw)}
section.light{background:PAPER;color:INK}
h2{font-size:24px;line-height:1.2;margin:0 0 24px}
.row{display:flex;flex-wrap:wrap;gap:40px;align-items:flex-end}
.side{display:grid;grid-template-columns:repeat(auto-fit,144px);gap:40px;align-items:end;flex:1 1 300px}
figure{margin:0;min-width:0;max-width:100%}
figcaption{margin-top:12px}
.lockup{display:flex;margin-bottom:64px}
.lockup svg,.small svg{display:block}
.small{display:flex;gap:40px;align-items:flex-end}
canvas{display:block;image-rendering:pixelated}
pre{margin:0;overflow:hidden;color:LIME;font:13px/1 Menlo,Consolas,monospace}
.bar{position:sticky;top:0;display:flex;gap:16px;align-items:center;padding:12px max(16px,4vw);background:COBALT;color:PAPER}
button{font:inherit;color:INK;background:PAPER;border:0;padding:10px 18px;min-width:88px}
button:focus-visible,input:focus-visible{outline:3px solid LIME;outline-offset:2px}
input{flex:1;min-width:0;accent-color:LIME}
output{min-width:6ch;text-align:right}
</style>
</head>
<body>
<div class="bar"><button id="toggle" type="button">Pause</button><input id="at" type="range" min="0" value="0" aria-label="Frame"><output id="n"></output></div>
<section><div class="lockup" id="name-dark">NAMEDARK</div><div class="row" id="dark"></div></section>
<section class="light"><div class="lockup" id="name-light">NAMELIGHT</div><div class="row" id="light"></div></section>
<section class="light"><h2>The small mark, at 128, 32 and 16 pixels</h2><div class="row">SMALL</div></section>
<section><h2>The same film in a terminal</h2><div class="row">
<figure><pre id="ascii"></pre><figcaption>ascii, 48 columns</figcaption></figure>
<figure><pre id="braille"></pre><figcaption>braille, 48 columns</figcaption></figure>
<figure><pre id="small"></pre><figcaption>braille, 24 columns</figcaption></figure>
</div></section>
<script>
{
  const D = DATA;
  const bits = '0123456789abcdefghijklmnopqrstuvwxyz';
  const put = (canvas, image, palette) => {
    const ctx = canvas.getContext('2d');
    image.forEach((row, y) => [...row].forEach((c, x) => { ctx.fillStyle = palette[bits.indexOf(c)]; ctx.fillRect(x, y, 1, 1); }));
  };
  const films = [];
  const add = (into, theme, px, name, image) => {
    const figure = document.createElement('figure'), canvas = document.createElement('canvas');
    canvas.width = canvas.height = D.size;
    canvas.style.width = canvas.style.height = px + 'px';
    figure.append(canvas);
    if (name) { const c = document.createElement('figcaption'); c.textContent = name; figure.append(c); }
    into.append(figure);
    if (image) put(canvas, image, D.palettes[theme]); else films.push([canvas, D.palettes[theme]]);
  };
  const big = innerWidth < 600 ? 288 : 480;
  for (const theme of ['dark', 'light']) {
    const row = document.getElementById(theme), side = document.createElement('div');
    add(row, theme, big, 'film');
    // The unit is a whole number of pixels, so each cell of the lockup is sharp.
    const name = document.getElementById('name-' + theme), svg = name.querySelector('svg');
    const unit = Math.max(1, Math.min(5, Math.floor((document.documentElement.clientWidth - Math.max(32, innerWidth * .08)) / D.lockup[0])));
    add(name, theme, 48 * unit);
    name.prepend(name.lastChild);
    svg.style.width = (D.lockup[0] - 48) * unit + 'px';
    svg.style.height = D.lockup[1] * unit + 'px';
    svg.style.flex = 'none';
    side.className = 'side';
    row.append(side);
    for (const name in D.stills) add(side, theme, 144, name, D.stills[name]);
    for (const px of [144, 96, 48]) add(side, theme, px, px + 'px');
  }
  const at = document.getElementById('at'), toggle = document.getElementById('toggle'), n = document.getElementById('n');
  at.max = D.film.length - 1;
  let frame = 0, timer = 0;
  const show = () => {
    films.forEach(([canvas, palette]) => put(canvas, D.film[frame], palette));
    for (const id in D.text) document.getElementById(id).textContent = D.text[id][frame];
    at.value = frame;
    n.textContent = frame + '/' + (D.film.length - 1);
  };
  const run = on => {
    clearInterval(timer);
    timer = on ? setInterval(() => { frame = (frame + 1) % D.film.length; show(); }, 1000 / D.fps) : 0;
    toggle.textContent = on ? 'Pause' : 'Play';
  };
  toggle.addEventListener('click', () => run(!timer));
  at.addEventListener('input', () => { run(false); frame = +at.value; show(); });
  show();
  run(!matchMedia('(prefers-reduced-motion: reduce)').matches);
}
</script>
</body>
</html>
"""


def page(system, realm):
    colors, themes = system.colors, {t: system.themes[t] for t in ("dark", "light")}
    film, ground = realm_film("dark")

    def text(mode, columns):
        frames = [plain(characters(image, mode, columns, columns // 2, ground)) for image in film]
        # A browser can draw a space and a Braille character at two widths, so the blank is Braille also.
        return [f.replace(" ", "\u2800") for f in frames] if mode == "braille" else frames

    data = {
        "size": realm.size,
        "fps": realm.spec["fps"],
        "palettes": {t: realm.palette(theme) for t, theme in themes.items()},
        "lockup": [WIDE, HIGH],
        "stills": realm.stills(),
        "film": realm.images(),
        "text": {"ascii": text("ascii", 48), "braille": text("braille", 48), "small": text("braille", 24)},
    }
    html = PAGE
    for name, theme in themes.items():
        scene = Scene(WIDE - realm.size, HIGH)
        draw_name(scene, system, theme, LEFT - realm.size, 0, 1)
        html = html.replace("NAME" + name.upper(), scene.svg("Sealab: systemd environments for agents"))
    html = html.replace("SMALL", "".join(
        '<figure><div class="small">'
        + "".join(small(grid, themes["light"]).svg(name, scale) for scale in (8, 2, 1))
        + f"</div><figcaption>{name}</figcaption></figure>" for name, grid in system.states.items()))
    for name, value in colors.items():
        html = html.replace(name.upper(), value)
    return html.replace("DATA", json.dumps(data, ensure_ascii=False, separators=(",", ":")).replace("</", "<\\/"))
