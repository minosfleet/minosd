"""Build the console's icon component from the Minos icon sources. Python 3.9+.

The sources are svg/ (one file per icon, a 24x24 canvas, straight segments
only, every path with its own paint) and manifest.json (the names). The
output is web/src/shell/icons.tsx; do not edit it by hand. After a change
to svg/ or manifest.json run, from any directory:

    python3 web/icons/build.py           # write icons.tsx
    python3 web/icons/build.py --check   # fail if icons.tsx is out of date

web/scripts/icons.test.ts also fails when icons.tsx and svg/ differ.
"""
import argparse
import json
import re
import sys
import xml.etree.ElementTree as ET
from pathlib import Path

ROOT = Path(__file__).resolve().parent
OUT = ROOT.parent / "src" / "shell" / "icons.tsx"
NS = "{http://www.w3.org/2000/svg}"
VIEW = "0 0 24 24"


def require(condition, note):
    if not condition:
        raise ValueError(note)


def read_paths(file):
    root = ET.parse(file).getroot()
    require(root.tag == NS + "svg" and root.attrib == {
        "width": "24", "height": "24", "viewBox": VIEW, "fill": "none"
    }, f"{file}: expected a 24x24 SVG")
    require(len(root) > 0, f"{file}: empty icon")
    lines = []
    for path in root:
        require(path.tag == NS + "path" and len(path) == 0, f"{file}: expected paths")
        attrs = dict(path.attrib)
        d = attrs.pop("d", "")
        require(re.fullmatch(r"[Mm][MmLlHhVvZz0-9., +\-]+", d), f"{file}: use straight segments")
        if attrs.get("fill") == "currentColor":
            require(attrs == {"fill": "currentColor", "stroke": "none", "fill-rule": "evenodd"},
                    f"{file}: invalid solid paint")
        else:
            require(attrs.pop("stroke-width", None) in {"2", "2.2", "2.4"} and attrs == {
                "stroke": "currentColor", "stroke-linecap": "square",
                "stroke-linejoin": "miter", "fill": "none"
            }, f"{file}: invalid outline")
        lines.append("<path " + " ".join(f'{k}="{v}"' for k, v in path.attrib.items()) + " />")
    return lines


def tsx(shapes):
    rows = []
    for name, paths in shapes.items():
        jsx = []
        for p in paths:
            for a, b in (("fill-rule", "fillRule"), ("stroke-width", "strokeWidth"),
                         ("stroke-linejoin", "strokeLinejoin"), ("stroke-linecap", "strokeLinecap")):
                p = p.replace(a, b)
            jsx.append(p)
        if len(jsx) == 1:
            rows.append(f'  "{name}": {jsx[0]},')
        else:
            rows.append(f'  "{name}": (\n    <>\n      ' + "\n      ".join(jsx) + "\n    </>\n  ),")
    return '''// The Minos icons, generated from web/icons/svg by web/icons/build.py: do
// not edit by hand. Each path sets its own fill and stroke, so the styles of
// the outer SVG (class "i") set only its size and colour.
import type { ReactElement } from "react";

const shapes = {
''' + "\n".join(rows) + '''
} satisfies Record<string, ReactElement>;

export type IconName = keyof typeof shapes;

/** An icon in the current text colour; decorative, so the control around it carries the name. */
export function Icon({ name, className = "i" }: { name: IconName; className?: string }) {
  return (
    <svg className={className} width="16" height="16" viewBox="0 0 24 24" fill="none" aria-hidden="true" focusable="false">
      {shapes[name]}
    </svg>
  );
}
'''


def build():
    meta = json.loads((ROOT / "manifest.json").read_text(encoding="utf-8"))
    require(meta["viewBox"] == VIEW, "Unexpected viewBox")
    entries = meta["icons"]
    files = {f.stem for f in (ROOT / "svg").glob("*.svg")}
    require(set(entries) == files, f"Manifest and svg/ differ: {files ^ set(entries)}")
    shapes = {}
    for key, entry in entries.items():
        require(re.fullmatch(r"[a-z0-9]+(?:-[a-z0-9]+)*", key), f"Invalid name {key}")
        require(entry["file"] == f"svg/{key}.svg", key)
        shapes[key] = read_paths(ROOT / entry["file"])
    require(len({tuple(v) for v in shapes.values()}) == len(shapes), "Duplicate paths")
    return tsx(shapes)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--check", action="store_true", help="compare output without writing")
    options = parser.parse_args()
    text = build()
    if options.check:
        if not OUT.is_file() or OUT.read_bytes() != text.encode("utf-8"):
            sys.exit(f"Rebuild required: {OUT}")
    else:
        OUT.write_bytes(text.encode("utf-8"))
    print(f"Minos: {len(list((ROOT / 'svg').glob('*.svg')))} icons OK")
