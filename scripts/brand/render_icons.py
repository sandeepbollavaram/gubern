"""Render the PNG app icons from docs/brand/ (run gen_logo.py first).

    python scripts/brand/render_icons.py

Each SVG is rendered once at 1024 px by headless Chrome, then downscaled with
Pillow (Lanczos) to every Android mipmap and iOS AppIcon size. iOS icons are
square and opaque (iOS applies its own mask); Android legacy icons are the
rounded icon. Icons of 60 px and below leave out the helm's spokes.
"""
import os
import subprocess
import sys
import tempfile
from pathlib import Path

from PIL import Image

ROOT = Path(__file__).resolve().parents[2]
CHROME = os.environ.get("CHROME", r"C:\Program Files\Google\Chrome\Application\chrome.exe")
BIG = 1024


def render(svg: Path, out: Path):
    html = out.with_suffix(".html")
    html.write_text(
        f'<!doctype html><html><body style="margin:0;background:transparent">'
        f'<img src="{svg.as_uri()}" width="{BIG}" height="{BIG}" style="display:block"></body></html>',
        encoding="utf-8")
    subprocess.run([CHROME, "--headless=new", "--disable-gpu", "--hide-scrollbars",
                    "--default-background-color=00000000", f"--window-size={BIG},{BIG}",
                    f"--screenshot={out}", html.as_uri()], check=True, capture_output=True, timeout=60)
    return Image.open(out).convert("RGBA").crop((0, 0, BIG, BIG))


def main():
    tmp = Path(tempfile.mkdtemp(prefix="gubern-icons-"))
    rounded = render(ROOT / "docs/brand/gubern-app-icon.svg", tmp / "rounded.png")
    square = render(ROOT / "docs/brand/gubern-app-icon-square.svg", tmp / "square.png").convert("RGB")
    # At 60 px and below the spokes blur together; those sizes drop them.
    small = render(ROOT / "docs/brand/gubern-app-icon-square-small.svg", tmp / "small.png").convert("RGB")

    res = ROOT / "mobile/android/app/src/main/res"
    for d, n in {"mdpi": 48, "hdpi": 72, "xhdpi": 96, "xxhdpi": 144, "xxxhdpi": 192}.items():
        rounded.resize((n, n), Image.LANCZOS).save(res / f"mipmap-{d}/ic_launcher.png", optimize=True)

    ios = ROOT / "mobile/ios/Runner/Assets.xcassets/AppIcon.appiconset"
    for f in sorted(ios.glob("Icon-App-*.png")):
        pts, scale = f.stem.removeprefix("Icon-App-").split("@")
        n = round(float(pts.split("x")[0]) * int(scale.rstrip("x")))
        (small if n <= 60 else square).resize((n, n), Image.LANCZOS).save(f, optimize=True)

    rounded.resize((512, 512), Image.LANCZOS).save(ROOT / "docs/brand/gubern-app-icon-512.png", optimize=True)
    print("rendered icons from", tmp)


if __name__ == "__main__":
    sys.exit(main())
