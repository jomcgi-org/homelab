"""Draws a Mermaid block as an inline SVG in the house colours.

mmdr (@discord_render_mmdr) makes the drawing. It can put the label of an edge
behind a node or over another label, and the result depends on the direction and
on the spacing. So each diagram is drawn with every setting of LAYOUTS, and the
best drawing that shows each label stays. The build stops if no drawing does.
"""

from __future__ import annotations

import html
import itertools
import json
import math
import re
import subprocess
import tempfile
import xml.etree.ElementTree as ElementTree
from collections.abc import Iterator
from dataclasses import dataclass
from pathlib import Path

SVG = "http://www.w3.org/2000/svg"
ElementTree.register_namespace("", SVG)

# Direction, space between nodes, space between ranks.
LAYOUTS = tuple(itertools.product(("LR", "TB"), (28, 40, 60), (48, 80, 100)))
# The text column of a wide window. A wider drawing scrolls in its frame.
COLUMN = 860
# mmdr draws the text of a state diagram at 85% of the font size.
STATE_TEXT = 0.85
# An edge turns this far from the node that it enters.
LIFT = 14
CORNER = 6

Box = tuple[float, float, float, float]
Point = tuple[float, float]


class DiagramError(Exception):
    """A Mermaid block that the site cannot show."""


@dataclass(frozen=True)
class Renderer:
    """mmdr with the house theme and the house font, and nothing of the host."""

    mmdr: Path
    theme: dict
    roles: dict[str, str]
    fonts: Path

    def run(self, source: str, theme: dict) -> tuple[str, dict]:
        """Returns the SVG of a source and the layout that mmdr chose."""
        with tempfile.TemporaryDirectory() as scratch:
            work = Path(scratch)
            (work / "theme.json").write_text(json.dumps(theme))
            (work / "fonts.conf").write_text(
                '<?xml version="1.0"?><!DOCTYPE fontconfig SYSTEM "urn:fontconfig:fonts.dtd">'
                f"<fontconfig><dir>{html.escape(str(self.fonts.resolve()))}</dir></fontconfig>"
            )
            drawing, layout = work / "drawing.svg", work / "layout.json"
            result = subprocess.run(
                [self.mmdr, "-c", work / "theme.json", "-e", "svg"]
                + ["-o", drawing, "--dumpLayout", layout],
                input=source,
                text=True,
                capture_output=True,
                env={
                    "FONTCONFIG_FILE": str(work / "fonts.conf"),
                    "XDG_CACHE_HOME": str(work),
                },
            )
            if result.returncode or not drawing.exists():
                raise DiagramError(f"mmdr failed: {result.stderr.strip()}\n{source}")
            return drawing.read_text(), json.loads(layout.read_text())

    def draw(self, source: str, prefix: str) -> str:
        """Returns the inline SVG. `prefix` keeps its ids unique on a page."""
        best = min(
            (self.run(text, theme) for text, theme in self.candidates(source)),
            key=lambda drawing: _faults(drawing[1]),
        )
        drawing, layout = best
        if hidden := _faults(layout)[0]:
            raise DiagramError(f"each layout hides a label ({hidden})\n{source}")
        return _house_svg(drawing, layout, self.roles, prefix)

    def candidates(self, source: str) -> Iterator[tuple[str, dict]]:
        # mmdr prints the quotes of -->|"label"| as text.
        source = re.sub(r'\|"([^"|]*)"\|', r"|\1|", source)
        for direction, nodes, ranks in LAYOUTS:
            theme = json.loads(json.dumps(self.theme))
            theme.setdefault("flowchart", {}).update(
                nodeSpacing=nodes, rankSpacing=ranks
            )
            if re.match(r"\s*stateDiagram", source):
                theme["themeVariables"]["fontSize"] /= STATE_TEXT
                text = re.sub(
                    r"(stateDiagram\S*)",
                    rf"\1\n  direction {direction}",
                    source,
                    count=1,
                )
            else:
                text = re.sub(
                    r"^(\s*(?:flowchart|graph)) \w+", rf"\1 {direction}", source
                )
            yield text, theme


def roles_of(css: str) -> dict[str, str]:
    """Maps each light value of the token file to its first role."""
    roles: dict[str, str] = {}
    for name, light in re.findall(r"--([\w-]+): light-dark\((#\w{6}),", css):
        roles.setdefault(light.lower(), name)
    return roles


def _node_box(node: dict) -> Box:
    x, y = node["x"], node["y"]
    return x, y, x + node["width"], y + node["height"]


def _overlap(a: Box, b: Box) -> bool:
    return a[0] < b[2] and b[0] < a[2] and a[1] < b[3] and b[1] < a[3]


def _distance(point: Point, line: list[Point]) -> float:
    """Returns how far a point is from a line of parts."""
    px, py = point
    nearest = math.inf
    for (x0, y0), (x1, y1) in zip(line, line[1:]):
        dx, dy = x1 - x0, y1 - y0
        part = ((px - x0) * dx + (py - y0) * dy) / (dx * dx + dy * dy or 1)
        part = min(1, max(0, part))
        nearest = min(nearest, math.hypot(x0 + part * dx - px, y0 + part * dy - py))
    return nearest


def _astray(layout: dict) -> int:
    """Counts the labels that stand on the line of another edge, not on theirs."""
    lines = [edge["points"] for edge in layout["edges"]]
    count = 0
    for own, edge in zip(lines, layout["edges"]):
        if edge.get("label_lines"):
            anchor = edge["label_anchor"]
            others = [_distance(anchor, line) for line in lines if line is not own]
            count += _distance(anchor, own) > min(others, default=math.inf) + 8
    return count


def _faults(layout: dict) -> tuple[int, bool, int, int, float]:
    """Ranks a layout: hidden labels, width, astray labels, edges along a node, area."""
    nodes = {n["id"]: _node_box(n) for n in layout["nodes"] if not n["hidden"]}
    labels: list[Box] = []
    for edge in layout["edges"]:
        if edge.get("label_lines"):
            (x, y), width = edge["label_anchor"], edge["label_width"] - 20
            height = edge["label_height"] - 8
            labels.append(
                (x - width / 2, y - height / 2, x + width / 2, y + height / 2)
            )
    hidden = sum(_overlap(a, b) for a in labels for b in nodes.values())
    hidden += sum(_overlap(a, b) for a, b in itertools.combinations(labels, 2))
    hidden += sum(
        x0 < 0 or y0 < 0 or x1 > layout["width"] or y1 > layout["height"]
        for x0, y0, x1, y1 in labels
    )
    along = 0
    for edge in layout["edges"]:
        points = edge["points"]
        along += _side(nodes.get(edge["to"]), points[-2], points[-1]) is not None
        along += _side(nodes.get(edge["from"]), points[1], points[0]) is not None
    return (
        hidden,
        layout["width"] > COLUMN,
        _astray(layout),
        along,
        layout["width"] * layout["height"],
    )


def _side(box: Box | None, turn: Point, end: Point) -> Point | None:
    """Returns the outward direction if the last part of an edge runs along a node."""
    if box is None:
        return None
    x0, y0, x1, y1 = box
    if abs(turn[1] - end[1]) < 1 and x0 + 4 < end[0] < x1 - 4:
        for side, y in ((-1, y0), (1, y1)):
            if abs(end[1] - y) < 4:
                return 0, side
    if abs(turn[0] - end[0]) < 1 and y0 + 4 < end[1] < y1 - 4:
        for side, x in ((-1, x0), (1, x1)):
            if abs(end[0] - x) < 4:
                return side, 0
    return None


def _lifted(points: list[Point], side: Point) -> list[Point]:
    """Moves the last part of an edge away from the node, then goes into it."""
    dx, dy = side[0] * LIFT, side[1] * LIFT
    (x0, y0), (x1, y1) = points[-2:]
    return [*points[:-2], (x0 + dx, y0 + dy), (x1 + dx, y1 + dy), (x1, y1)]


def _path(points: list[Point]) -> str:
    """Draws a line through the points, with round corners."""

    def toward(a: Point, b: Point) -> Point:
        length = max(abs(b[0] - a[0]), abs(b[1] - a[1])) or 1
        part = min(CORNER / length, 0.5)
        return a[0] + (b[0] - a[0]) * part, a[1] + (b[1] - a[1]) * part

    out = "M {:.2f},{:.2f}".format(*points[0])
    for before, corner, after in zip(points, points[1:], points[2:]):
        start, end = toward(corner, before), toward(corner, after)
        out += " L {:.2f},{:.2f} Q {:.2f},{:.2f} {:.2f},{:.2f}".format(
            *start, *corner, *end
        )
    return out + " L {:.2f},{:.2f}".format(*points[-1])


def _straighten(root: ElementTree.Element, layout: dict) -> None:
    """Redraws each edge that runs along a node, where the node hides its arrow."""
    nodes = {n["id"]: _node_box(n) for n in layout["nodes"]}
    children = list(root)
    paths = {
        int(child.get("data-edge-id", "").removeprefix("edge-")): at
        for at, child in enumerate(children)
        if child.get("class") == "edgePath"
    }
    for number, edge in enumerate(layout["edges"]):
        points = [(x, y) for x, y in edge["points"]]
        enters = _side(nodes.get(edge["to"]), points[-2], points[-1])
        leaves = _side(nodes.get(edge["from"]), points[1], points[0])
        if enters:
            points = _lifted(points, enters)
        if leaves:
            points = _lifted(points[::-1], leaves)[::-1]
        if not (enters or leaves):
            continue
        path = children[paths[number]]
        path.set("d", _path(points))
        arrow = children[paths[number] + 1]
        if enters and arrow.get("transform", "").startswith("translate("):
            angle = {(0, -1): 90, (0, 1): -90, (-1, 0): 0, (1, 0): 180}[enters]
            x, y = points[-1]
            arrow.set("transform", f"translate({x:.2f} {y:.2f}) rotate({angle})")


def _house_svg(drawing: str, layout: dict, roles: dict[str, str], prefix: str) -> str:
    """Gives a drawing the roles of the token file, so it follows light and dark."""
    root = ElementTree.fromstring(drawing)
    _straighten(root, layout)
    # The frame of the page is the ground. An edge label stands on a halo in
    # place of its box, so a line never crosses its words.
    bands = [_node_box(group) for group in layout.get("subgraphs", [])]
    first = root[0]
    if first.get("width") == root.get("width"):
        root.remove(first)
    for child in list(root):
        if child.get("data-label-kind") and child.tag == f"{{{SVG}}}rect":
            root.remove(child)
        elif child.get("class") == "edgeLabel":
            x, y = (float(child[0].get(axis, "0")) for axis in "xy")
            on_band = any(a < x < c and b < y < d for a, b, c, d in bands)
            child.set("class", "on-band" if on_band else "on-surface")
    for element in root.iter():
        for name in ("fill", "stroke"):
            colour = element.get(name, "")
            if colour.startswith("#"):
                if colour.lower() not in roles:
                    raise DiagramError(f"no colour role has the value {colour}")
                element.set(name, f"var(--{roles[colour.lower()]})")
        for name in list(element.keys()):
            if name.startswith("data-") or name in ("font-family", "style"):
                del element.attrib[name]
        if identity := element.get("id"):
            element.set("id", f"{prefix}-{identity}")
        for name, value in list(element.items()):
            element.set(name, value.replace("url(#", f"url(#{prefix}-"))
        if element.get("class") == "edgePath":
            del element.attrib["class"]
    return ElementTree.tostring(root, encoding="unicode")
