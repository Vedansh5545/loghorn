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
"""

import os
import pathlib
import subprocess
import sys
import tempfile

from PIL import Image

HERE = pathlib.Path(__file__).resolve().parent
SVG = HERE.parent.parent / "internal" / "web" / "static" / "favicon.svg"
ICO = HERE / "loghorn.ico"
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
        for old in HERE.glob("wizard-*.*"):
            old.unlink()
        for n in WIZARD:
            out = HERE / f"wizard-{n}.png"
            img.resize((n, n), Image.LANCZOS).save(out, optimize=True)
            print(f"wrote {out}")


if __name__ == "__main__":
    main()
