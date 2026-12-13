"""Rebuild loghorn.ico and the wizard images from internal/web/static/favicon.svg.

Usage: python packaging/windows/make-icon.py

Needs Pillow and a Chromium browser (Edge or Chrome; set BROWSER to its
path if it isn't in the usual place). The browser draws the SVG centred on a
transparent square, and Pillow writes the sizes Windows asks for.

loghorn.ico holds the sizes Microsoft names as the minimum: 16, 24, 32, 48
and 256. Windows scales the next larger one down for a size in between
(20 px at 125%), and 256 means it never scales up. Every entry is PNG.

wizard-<n>.png are the setup wizard's corner image (WizardSmallImageFile;
PNG needs Inno Setup 6.5), transparent, for its area at 100%, 150% and 200%
scale with the modern style (58 px at 100%, plus 20%). Setup picks the
closest and scales it for the steps between.

loghorn-setup.ico is setup.exe's icon: loghorn.ico's sizes with an install
badge (a white down arrow on a blue disc) in the bottom-right corner, so the
installer isn't mistaken for the app. The badge is drawn at each size, not
shrunk from the largest, so it stays sharp at 16 px.
"""

import os
import pathlib
import subprocess
import sys
import tempfile

from PIL import Image, ImageDraw

HERE = pathlib.Path(__file__).resolve().parent
SVG = HERE.parent.parent / "internal" / "web" / "static" / "favicon.svg"
ICO = HERE / "loghorn.ico"
SETUP_ICO = HERE / "loghorn-setup.ico"
BADGE = (0, 103, 192, 255)  # Windows accent blue
SIDE = 1024
SIZES = [16, 24, 32, 48, 256]
WIZARD = [70, 105, 140]

BROWSERS = [
    r"C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe",
    r"C:\Program Files\Microsoft\Edge\Application\msedge.exe",
    r"C:\Program Files\Google\Chrome\Application\chrome.exe",
    "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
    "/usr/bin/google-chrome",
    "/usr/bin/chromium",
]


def browser():
    if os.environ.get("BROWSER"):
        return os.environ["BROWSER"]
    for b in BROWSERS:
        if os.path.exists(b):
            return b
    sys.exit("no Edge or Chrome found; set BROWSER to one")


def badged(img, size):
    """img scaled to size, with the install badge in its bottom-right corner."""
    out = img.resize((size, size), Image.LANCZOS)
    k = 8  # drawn k times larger, then shrunk, for smooth edges
    big = size * k
    d = round(size * (0.6 if size <= 32 else 0.5)) * k  # the disc's diameter; bigger when small
    ring = max(k, round(size * 0.06) * k)  # white edge parting it from the logo
    x0 = y0 = big - d
    layer = Image.new("RGBA", (big, big), (0, 0, 0, 0))
    draw = ImageDraw.Draw(layer)
    draw.ellipse([x0, y0, big - 1, big - 1], fill=(255, 255, 255, 255))
    draw.ellipse([x0 + ring, y0 + ring, big - 1 - ring, big - 1 - ring], fill=BADGE)
    # The arrow: a shaft and a head, centred on the disc.
    cx = x0 + d / 2
    top = y0 + d * 0.2
    tip = y0 + d * 0.8
    neck = y0 + d * 0.5
    shaft = d * 0.09
    head = d * 0.27
    draw.polygon([
        (cx - shaft, top), (cx + shaft, top), (cx + shaft, neck),
        (cx + head, neck), (cx, tip), (cx - head, neck), (cx - shaft, neck),
    ], fill=(255, 255, 255, 255))
    return Image.alpha_composite(out, layer.resize((size, size), Image.LANCZOS))


def main():
    with tempfile.TemporaryDirectory() as tmp:
        tmp = pathlib.Path(tmp)
        page = tmp / "icon.html"
        page.write_text(
            "<!DOCTYPE html><html><body style='margin:0;background:transparent'>"
            f"<img src='{SVG.as_uri()}' style='display:block;width:{SIDE}px;"
            f"height:{SIDE}px;object-fit:contain'></body></html>",
            encoding="utf-8",
        )
        png = tmp / "icon.png"
        subprocess.run(
            [browser(), "--headless", "--disable-gpu", "--hide-scrollbars",
             "--allow-file-access-from-files",
             f"--user-data-dir={tmp / 'profile'}",
             "--default-background-color=00000000",
             f"--window-size={SIDE},{SIDE}", f"--screenshot={png}", page.as_uri()],
            check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
        )
        img = Image.open(png).convert("RGBA")
        if img.getbbox() is None:
            sys.exit("the browser drew nothing")
        img.save(ICO, sizes=[(s, s) for s in SIZES])
        print(f"wrote {ICO}")
        setup = [badged(img, n) for n in SIZES]
        setup[-1].save(SETUP_ICO, sizes=[(n, n) for n in SIZES],
                       append_images=setup[:-1])
        print(f"wrote {SETUP_ICO}")
        for old in HERE.glob("wizard-*.*"):
            old.unlink()
        for n in WIZARD:
            out = HERE / f"wizard-{n}.png"
            img.resize((n, n), Image.LANCZOS).save(out, optimize=True)
            print(f"wrote {out}")


if __name__ == "__main__":
    main()
