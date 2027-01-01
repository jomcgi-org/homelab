"""Run the fidelity suite and the theme checks against the renderer's image."""

from collections import namedtuple
from functools import cache
from http.client import HTTPConnection
from io import BytesIO
import json
import os
from pathlib import Path
import re
import struct
import subprocess
import tarfile
import tempfile
import unittest
from urllib.parse import urlsplit
from xml.etree import ElementTree

from PIL import Image, ImageChops

import fidelity
from fidelity import Renderer  # noqa: F401 (the cases of this test)

# The raster step gets the drawing as "svg2png --scale N -i FILE". The shim keeps
# a copy of that file, so the tests read the layout that the renderer drew.
SHIM = """#!/bin/sh
[ "$1" = svg2png ] && cp "$5" "{drawing}"
exec "{root}/lib/ld-linux-x86-64.so.2" --library-path "{root}/lib:{root}/usr/lib" \
    "{root}/usr/local/bin/{engine}" "$@"
"""
ROOT = None  # The unpacked image.
DRAWING = None  # The last drawing that became a PNG.

# The widest layout, the width of an image on a phone and the smallest text
# there, in px (README.md, "Sizes").
LAYOUT, PHONE, SMALLEST = 380, 340, 12
# The narrowest plot of a golden with a legend, and the space between two labels
# of an axis, in px.
PLOT, LABEL_GAP = 300, 6


def layout(route, spec):
    """Returns the width of the drawing of a spec, and its smallest text."""
    DRAWING.unlink(missing_ok=True)
    status, result = fidelity.draw(route, spec)
    if status != 200:
        raise AssertionError(f"HTTP {status} {result[:80]}")
    svg = DRAWING.read_text()
    # A scaled group would make the sizes below untrue.
    if "scale(" in svg:
        raise AssertionError("the drawing has a scaled group")
    width = float(ElementTree.fromstring(svg).get("viewBox").split()[2])
    return width, min(map(float, re.findall(r'font-size="([\d.]+)', svg)))


def png_size(png):
    return struct.unpack(">II", png[16:24])


Box = namedtuple("Box", "left top right bottom text")


@cache
def advances(face):
    """Returns the width of each ASCII character of a font of the image, in em."""
    font = (ROOT / f"usr/share/fonts/truetype/source/{face}.ttf").read_bytes()

    def read(form, at):
        return struct.unpack_from(">" + form, font, at)

    tables = {}
    for n in range(read("H", 4)[0]):
        tag, _, at, _ = read("4sIII", 12 + 16 * n)
        tables[tag.decode()] = at
    em = read("H", tables["head"] + 18)[0]
    measured = read("H", tables["hhea"] + 34)[0]
    # The Macintosh table of the characters is a plain list (format 6).
    (at,) = (
        tables["cmap"] + offset
        for n in range(read("H", tables["cmap"] + 2)[0])
        for platform, _, offset in [read("HHI", tables["cmap"] + 4 + 8 * n)]
        if platform == 1
    )
    kind, _, _, first, count = read("5H", at)
    assert kind == 6, face
    glyphs = read(f"{count}H", at + 10)
    return {
        chr(first + n): read("H", tables["hmtx"] + 4 * min(glyph, measured - 1))[0] / em
        for n, glyph in enumerate(glyphs)
        if first + n < 128
    }


def text_width(node, text):
    weight = node.get("font-weight", "400")
    face = {"bold": "Semibold", "600": "Semibold", "500": "Medium"}.get(weight)
    face = f"SourceSans3-{face or 'Regular'}"
    if node.get("font-family").startswith("fantasy"):
        face = "SourceSerif4-Semibold"
    size = float(node.get("font-size").removesuffix("px"))
    return size * sum(advances(face).get(c, 1) for c in text)


def drawn(role):
    """Returns the box of each text that a role shows in the last chart."""
    boxes = []

    def walk(node, x, y, inside):
        move = node.get("transform", "")
        at = re.match(r"translate\(([-\d.]+),([-\d.]+)\)", move)
        if at:
            x, y = x + float(at[1]), y + float(at[2])
        inside = inside or role in node.get("class", "").split()
        # Vega keeps a label that it hides, with no opacity.
        if inside and node.tag.endswith("}text") and node.get("opacity") != "0":
            lines = [line.text or "" for line in node] or [node.text or ""]
            size = float(node.get("font-size").removesuffix("px"))
            width = max(text_width(node, line) for line in lines)
            before = {"start": 0, "middle": width / 2, "end": width}
            left = -before[node.get("text-anchor")]
            box = (left, -0.8 * size, left + width, 0.2 * size)
            box = (*box[:3], box[3] + (size + 2) * (len(lines) - 1))
            if re.search(r"rotate\((-90|270)\)", move):  # Upright, from the bottom.
                box = (box[1], -box[2], box[3], -box[0])
            left, top, right, bottom = box
            boxes.append(Box(x + left, y + top, x + right, y + bottom, " ".join(lines)))
        for child in node:
            walk(child, x, y, inside)

    walk(ElementTree.parse(DRAWING).getroot(), 0, 0, False)
    return boxes


def plot_width():
    """Returns the width of the plot of the last chart."""
    root = DRAWING.read_text().split("role-frame root")[1]
    return float(re.search(r'class="background"[^>]* d="M[^h]*h([\d.]+)', root)[1])


def golden(name):
    return json.loads((fidelity.GOLDENS / name).read_text())


class PhoneLayout(unittest.TestCase):
    def assert_text_is_inside(self):
        """Fails for a title or a name of the last chart that leaves the image."""
        root = ElementTree.parse(DRAWING).getroot()
        width, height = map(float, root.get("viewBox").split()[2:])
        titles = ("title", "axis-title", "legend-title")
        for role in (*titles, "axis-label", "legend-label"):
            for box in drawn(f"role-{role}"):
                self.assertGreaterEqual(min(box.left, box.top), 0, box)
                self.assertLessEqual(box.right, width, box)
                self.assertLessEqual(box.bottom, height, box)
                if role in titles:
                    self.assertNotIn("\N{HORIZONTAL ELLIPSIS}", box.text)

    def draw(self, chart):
        width, _ = layout("/vega-lite", json.dumps(chart).encode())
        self.assertEqual(width, LAYOUT)
        self.assert_text_is_inside()

    def test_goldens_fit_a_phone(self):
        readme = Path(__file__).with_name("README.md").read_text()
        section = readme.split("### Wider than a phone\n")[1].split("\n#")[0]
        rows = re.findall(r"^\| `(\S+)` \| (\d+) \| \w.* \|$", section, re.M)
        named = {name: int(width) for name, width in rows}
        wide = {}
        for path, route in fidelity.goldens():
            # A page has no drawing, and its width is fixed.
            if route in ("/html", "/figure"):
                self.assertEqual(
                    png_size(path.with_suffix(".png").read_bytes())[0], 1140
                )
                continue
            width, text = layout(route, path.read_bytes())
            print(f"{path.name}: {width:.0f} px wide, text of {text} px")
            if width > LAYOUT:
                wide[path.name] = round(width)
                continue
            with self.subTest(golden=path.name):
                self.assertGreaterEqual(text * PHONE / width, SMALLEST)
                if route == "/vega-lite":
                    self.assert_text_is_inside()
                    if drawn("role-legend"):
                        self.assertGreaterEqual(plot_width(), PLOT)
        # A new wide golden needs a reason in README.md, and one that fits
        # needs none.
        self.assertEqual(wide, named)

    def test_chart_widths(self):
        view = {
            "data": {"values": [{"a": "x", "b": 1}, {"a": "y", "b": 2}]},
            "mark": "bar",
            "encoding": {
                "x": {"field": "a", "type": "nominal"},
                "y": {"field": "b", "type": "quantitative"},
            },
        }

        def width(chart):
            return layout("/vega-lite", json.dumps(chart).encode())[0]

        self.assertEqual(width(view), LAYOUT)
        self.assertEqual(width(view | {"width": 600}), LAYOUT)
        self.assertEqual(width({"layer": [view | {"width": 600}]}), LAYOUT)
        # The renderer leaves the sizes of two views as they are.
        wide = view | {"width": 300}
        self.assertGreater(width({"hconcat": [wide, wide]}), 600)

    def test_legends(self):
        def draw(name, change=lambda chart: None):
            chart = golden(name)
            change(chart)
            self.draw(chart)
            return plot_width(), {box.text for box in drawn("role-legend-label")}

        def long_rows(chart):
            encoding = chart["encoding"]
            chart["mark"] = "bar"
            encoding["y"] = {"field": "job", "type": "nominal"}
            for row in chart["data"]["values"]:
                row["job"] = f"The weekly restore {row['h']}"

        def beside(chart):
            chart["encoding"]["color"]["legend"] = {"orient": "right", "columns": 2}

        text = "'The engine that draws the ' + datum.{} + ' of each request'"

        def made_by_legend(chart):
            legend = {"labelExpr": text.format("label")}
            chart["encoding"]["color"]["legend"] = legend

        def made_by_transform(chart):
            chart["transform"] = [{"calculate": text.format("s"), "as": "made"}]
            chart["encoding"]["color"]["field"] = "made"
            chart["encoding"]["y"]["axis"] = {"orient": "right"}

        plot, _ = draw("line.json")
        names = {"Mermaid drawing step", "Vega-Lite chart step"}
        # Long names take nothing from the plot, and none is cut.
        self.assertEqual(draw("long-names.json"), (plot, names))
        # A legend beside the plot stays there only with short names.
        self.assertEqual(draw("long-names.json", beside), (plot, names))
        self.assertLess(draw("line.json", beside)[0], plot)
        # Long names on the y axis leave a narrow plot, and the legend still fits.
        self.assertEqual(draw("long-names.json", long_rows)[1], names)
        # Names that the renderer cannot read end inside the image.
        for change in (made_by_legend, made_by_transform):
            self.assertEqual(len(draw("long-names.json", change)[1]), 2)

    def test_titles(self):
        def lines(role):
            texts = [node for node in ElementTree.parse(DRAWING).iter()]
            groups = [n for n in texts if role in n.get("class", "").split()]
            return [len(text) for group in groups for text in group if len(text)]

        chart = golden("long-rows.json")
        self.draw(chart)
        self.assertEqual(lines("role-axis-title"), [2])
        # The same for a title that Vega-Lite makes from the field, and for one
        # that two layers share.
        x = chart["encoding"]["x"]
        name = x.pop("title")
        x["field"] = name
        for row in chart["data"]["values"]:
            row[name] = row["m"]
        self.draw(chart)
        self.assertEqual(lines("role-axis-title"), [2])
        chart["layer"] = [{"mark": chart.pop("mark")}, {"mark": "tick"}]
        self.draw(chart)
        self.assertEqual(lines("role-axis-title"), [2])
        self.draw(golden("legend-title.json"))
        self.assertEqual(lines("role-legend-title"), [2])

    def test_a_title_from_a_time_unit_keeps_its_text(self):
        name = "The day on which the weekly restore of the archive ran"
        x = {"field": name, "timeUnit": "yearmonthdate", "type": "temporal"}
        rows = [{name: f"2026-0{n}-15", "n": n} for n in range(1, 7)]
        y = {"field": "n", "type": "quantitative"}
        self.draw(
            {"data": {"values": rows}, "mark": "point", "encoding": {"x": x, "y": y}}
        )
        titles = [box.text for box in drawn("role-axis-title")]
        self.assertIn(f"{name} (year-month-date)", titles)

    def test_a_line_break_in_a_title_is_a_line(self):
        broken = "Duration\n(minutes)"
        x = {"field": "n", "type": "quantitative"}
        y = {"field": "job", "type": "nominal"}
        rows = [{"job": "Build", "n": 3}, {"job": "Data", "n": 5}]
        view = {"data": {"values": rows}, "mark": "bar"}
        for title in (broken, [broken]):
            one = {"title": title}
            for role, encoding in (
                ("axis", {"x": x | one, "y": y}),
                ("axis", {"x": x, "y": y | one}),
                ("legend", {"x": x, "y": y, "color": y | one}),
            ):
                with self.subTest(title=title, encoding=encoding):
                    self.draw(view | {"encoding": encoding})
                    titles = [box.text for box in drawn(f"role-{role}-title")]
                    self.assertIn("Duration (minutes)", titles)
            field = title.replace("\n", "\r\n") if title == broken else title[0]
            rows_of_field = [row | {field: row["n"]} for row in rows]
            made = {"field": field, "type": "quantitative"}
            data = {"data": {"values": rows_of_field}}
            self.draw(view | data | {"encoding": {"x": made, "y": y}})
            titles = [box.text for box in drawn("role-axis-title")]
            self.assertIn("Duration (minutes)", titles)
            layers = {"layer": [{"mark": "bar"}, {"mark": "tick"}]}
            self.draw(view | layers | {"encoding": {"x": x | one, "y": y}})
            titles = [box.text for box in drawn("role-axis-title")]
            self.assertIn("Duration (minutes)", titles)

    def test_a_title_breaks_only_between_words(self):
        rows = [{"job": "Build", "n": 3}, {"job": "Data", "n": 5}]
        view = {"data": {"values": rows}, "mark": "bar"}
        x = {"field": "n", "type": "quantitative"}
        y = {"field": "job", "type": "nominal"}
        word = "average_time_to_restore_the_archive_minutes"
        for title in ("Department", word):
            for height in (60, 40, 30, {"step": 24}):
                with self.subTest(title=title, height=height):
                    encoding = {"x": x, "y": y | {"title": title}}
                    self.draw(view | {"height": height, "encoding": encoding})
                    self.assertIn(title, [b.text for b in drawn("role-axis-title")])
        # A word that is wider than the plot is whole beside long names too.
        rows[0]["job"] = "The weekly restore of the archive"
        color = y | {"title": word}
        encoding = {"x": x | {"title": f"Mean of {word}"}, "y": y, "color": color}
        self.draw(view | {"encoding": encoding})
        titles = [box.text for box in drawn("role-axis-title")]
        self.assertIn(f"Mean of {word}", titles)
        self.assertEqual([box.text for box in drawn("role-legend-title")], [word])

    def test_every_name_shows(self):
        def names():
            return [
                box.text for box in drawn("role-axis-label") if box.text[-1] in ")e"
            ]

        # The names come from a transform, so the renderer cannot count them.
        chart = golden("made-names.json")
        self.draw(chart)
        self.assertEqual(len(names()), len(chart["data"]["values"]))
        # Level names that do not fit beside each other stand upright.
        places = ["Edinburgh", "Stirling", "Urquhart", "Culzean", "Dunvegan"]
        view = golden("bar.json")
        view["data"] = {"values": [{"n": f"{one} Castle", "v": 2} for one in places]}
        x = {"field": "n", "type": "nominal", "axis": {"labelAngle": 0}}
        y = {"field": "v", "type": "quantitative"}
        self.draw(view | {"width": 600, "encoding": {"x": x, "y": y}})
        self.assertEqual(len(names()), len(places))

    def test_names_that_the_chart_makes_show(self):
        def bars(x, y, rows, **more):
            encoding = {"x": x, "y": y}
            return {
                "data": {"values": rows},
                "mark": "bar",
                "encoding": encoding,
            } | more

        months = ["January", "February", "March", "April", "May", "June", "July"]
        months = [
            {"m": month, "n": n} for n, month in enumerate([*months, "August"], 1)
        ]
        jobs = [{"job": f"j{n}", "n": n + 1} for n in range(20)]
        lists = [{"job": [row["job"] for row in jobs], "n": list(range(20))}]
        n = {"field": "n", "type": "quantitative"}
        job = {"field": "job", "type": "nominal"}
        level = {"labelAngle": 0}
        label = {"field": "label", "type": "nominal", "axis": level}
        year = {"calculate": "datum.m + ' 2026'", "as": "label"}
        short = level | {"labelExpr": "slice(datum.label, 0, 3)"}
        month = {"field": "m", "type": "ordinal", "sort": None, "axis": short}
        cases = {
            # These stand upright.
            "transform": (bars(label, n, months[:6], transform=[year]), 6),
            "labelExpr": (bars(month, n, months), 8),
            "short type": (bars(n | {"type": "Q"}, job | {"type": "N"}, jobs), 20),
            "flatten": (bars(n, job, lists, transform=[{"flatten": ["job", "n"]}]), 20),
        }
        for axis in ("axisLeft", "axisYBand", "axisDiscrete"):
            # A limit in config that is wider than the image.
            long = "The weekly restore of the archive of the whole cluster in the house"
            rows = [{"job": long, "n": 3}, {"job": "Backup", "n": 4}]
            limit = {axis: {"labelLimit": 400}}
            cases[axis] = (bars(n, job, rows, config=limit), 2)
        for name, (chart, count) in cases.items():
            with self.subTest(name):
                self.draw(chart)
                boxes = [
                    b for b in drawn("role-axis-label") if re.search("[a-z]", b.text)
                ]
                self.assertEqual(len(boxes), count)
                upright = boxes[0].bottom - boxes[0].top > 20
                self.assertEqual(upright, name == "transform")

    def test_config_of_the_other_axis_changes_nothing(self):
        places = ["Edinburgh", "Stirling", "Urquhart", "Culzean", "Dunvegan"]
        rows = [{"n": f"{one} Castle", "v": n} for n, one in enumerate(places)]
        x = {"field": "n", "type": "nominal", "axis": {"labelAngle": 0}}
        y = {"field": "v", "type": "quantitative"}
        chart = {"data": {"values": rows}, "mark": "bar", "encoding": {"x": x, "y": y}}
        own = {"labelExpr": "datum.label + '%'"}
        self.draw(chart | {"config": {"axisY": own}})
        names = [box for box in drawn("role-axis-label") if "Castle" in box.text]
        self.assertEqual(len(names), len(places))
        for box in names:
            self.assertGreater(box.bottom - box.top, 20)
        for config in ({}, {"axisX": own}):
            self.draw(golden("line.json") | {"config": config})
            one, two = drawn("role-legend-label")
            self.assertEqual(one.top, two.top, config)

    def test_a_legend_of_made_names_is_inside(self):
        chart = golden("line.json")
        made = (
            "'The engine that draws the ' + datum.s + ' of each request of the server'"
        )
        # The transform writes a field that the rows have too.
        chart["transform"] = [{"calculate": made, "as": "s"}]
        self.draw(chart)
        self.assertEqual(len(drawn("role-legend-label")), 2)

    def test_a_chart_of_more_views_keeps_its_names(self):
        chart = golden("long-names.json")
        for row in chart["data"]["values"]:
            row["s"] = row["s"].replace("step", "process")
        chart["encoding"]["row"] = {"field": "h"}
        layout("/vega-lite", json.dumps(chart).encode())
        self.assert_text_is_inside()
        names = {"Mermaid drawing process", "Vega-Lite chart process"}
        self.assertEqual({box.text for box in drawn("role-legend-label")}, names)

    def test_dates_break_between_them(self):
        layout("/table", (fidelity.GOLDENS / "dates.table.json").read_bytes())
        texts = re.findall(r"<text[^>]*>([^<]*)", DRAWING.read_text())
        # A table that drops to rows does not show the name of its first column.
        self.assertEqual(texts[:3], ["Route", "Sailings", "Oban"])
        dates = texts[3:]
        self.assertGreater(len(dates), 1)
        self.assertEqual([line[-1] for line in dates[:-1]], [","] * (len(dates) - 1))

    def test_axis_labels_do_not_touch(self):
        layout("/vega-lite", (fidelity.GOLDENS / "line.json").read_bytes())
        labels = [label for label in drawn("role-axis-label") if "." in label.text]
        self.assertGreater(len(labels), 3)
        labels.sort()
        for one, next_one in zip(labels, labels[1:]):
            gap = next_one.left - one.right
            self.assertGreaterEqual(gap, LABEL_GAP, f"{one.text} and {next_one.text}")


# A 380 px box must fit inside the padding. Its right border would otherwise
# fall outside the page. Only the colour inside the border changes.
EDGE_PAGE = """<style>
@keyframes pulse{50%{background-color:#4488cc}}
main{background:#123456;padding:6px}
div{width:380px;height:24px;border:4px solid #ffc000;animation:pulse 1s infinite}
</style><main><div></div></main>"""


def check_edges(test, image, scale):
    test.assertEqual(image.size, (LAYOUT * scale, 36 * scale))
    # Check every pixel of the outer background and all four borders.
    expected = Image.new("RGB", image.size, "#123456")
    for inset, colour in (
        (6, "#ffc000"),
        (10, image.getpixel((12 * scale, 12 * scale))),
    ):
        gap = inset * scale
        expected.paste(colour, (gap, gap, image.width - gap, image.height - gap))
    test.assertIsNone(ImageChops.difference(image, expected).getbbox())


class Html(unittest.TestCase):
    def draw(self, source):
        status, result = fidelity.draw("/html", source.encode())
        self.assertEqual(status, 200, result[:80])
        return result

    def test_a_page_fills_the_canvas_and_keeps_its_border(self):
        with Image.open(BytesIO(self.draw(EDGE_PAGE))) as image:
            check_edges(self, image.convert("RGB"), 3)

    def test_a_long_word_wraps_before_the_right_edge(self):
        word = "W" * 70 + '<span style="color:red">END</span>'
        with Image.open(
            BytesIO(self.draw(f'<main style="padding:8px">{word}</main>'))
        ) as image:
            pixels = image.convert("RGB")
            self.assertIn((255, 0, 0), pixels.get_flattened_data())
            self.assertLessEqual(
                ImageChops.invert(pixels).getbbox()[2], image.width - 8 * 3
            )

    def test_a_page_takes_the_house_style_and_its_own(self):
        text = "<p>Heron 1l0O</p>"
        plain = self.draw(text)
        sans = "font-family:'Source Sans 3';background:#fff"
        self.assertEqual(plain, self.draw(f'<body style="{sans}">{text}'))
        for style in ("background:#000", "color:red", "font-family:var(--font-mono)"):
            self.assertNotEqual(plain, self.draw(f'<body style="{style}">{text}'))
        self.assertEqual(png_size(plain)[0], 1140)
        self.assertLess(png_size(plain)[1], 300)

    def test_tailwind_reads_tw_and_its_own_sheet(self):
        plain = png_size(self.draw("<h1>x</h1>"))
        self.assertGreater(png_size(self.draw('<h1 tw="p-8">x</h1>')), plain)
        sheet = '<style>@import "tailwindcss";</style><h1>x</h1>'
        self.assertLess(png_size(self.draw(sheet)), plain)

    def test_a_page_ends_at_its_memory_limit(self):
        # Without the limit, these layers take 540 MB and give a picture. The
        # pod has 512 MB.
        layer = '<div style="opacity:.9;height:1300px;background:#eee">'
        self.draw(layer + "x")
        self.assertEqual(fidelity.draw("/html", (layer * 30).encode())[0], 422)
        self.draw("<p>The server still answers</p>")


class Figure(unittest.TestCase):
    def draw(self, spec):
        status, result = fidelity.draw("/figure", spec)
        self.assertEqual(status, 200, (result[:80], spec[:200]))
        self.assertEqual(png_size(result)[0], 1140)
        return Image.open(BytesIO(result)).convert("RGB")

    def test_the_widths_are_those_of_the_fonts(self):
        source = Path(__file__).with_name("src") / "figure.rs"
        for name, face in (("REGULAR", "Regular"), ("SEMIBOLD", "Semibold")):
            numbers = source.read_text().split(f"const {name}: [u16; 95] = [")[1]
            numbers = [int(n) for n in re.findall(r"\d+", numbers.split("]")[0])]
            font = advances(f"SourceSans3-{face}")
            real = [round(1000 * font[chr(32 + n)]) for n in range(95)]
            self.assertEqual(numbers, real, name)

    def test_every_form_has_a_golden(self):
        paths = fidelity.GOLDENS.glob("*.figure.json")
        forms = {json.loads(path.read_text())["form"] for path in paths}
        self.assertEqual(
            forms,
            set("line bars hbars paired multiples meter table flow".split()),
        )

    def test_every_form_draws_its_limits(self):
        def rows(count, values=None):
            if values:
                return [
                    {"label": f"W{n}", "values": [n] * values} for n in range(count)
                ]
            return [{"label": f"W{n}", "value": n} for n in range(count)]

        names = [f"#a-long-channel-{n}" for n in range(12)]
        cells = [[f"Player {n}", "1,204", "$4.10"] for n in range(30)]
        cases = [
            ("line", {"rows": rows(100)}),
            ("line", {"rows": rows(2, 2), "series": names[:2]}),
            ("bars", {"rows": rows(31)}),
            ("hbars", {"rows": rows(20), "unit": "messages"}),
            ("paired", {"rows": rows(14, 2), "series": names[:2]}),
            ("multiples", {"rows": rows(60, 12), "series": names}),
            ("meter", {"value": 40, "max": 40, "label": "All"}),
            ("meter", {"value": 0, "max": 0.5, "label": "None"}),
            (
                "table",
                {"columns": ["Name", "Runs", "Cost"], "rows": cells, "bars": [1, 2]},
            ),
            ("flow", {"items": fidelity.path(12), "source": None}),
        ]
        for form, fields in cases:
            with self.subTest(form=form):
                self.draw(fidelity.figure(form, **fields))

    def test_numbers_alone_are_a_figure(self):
        stats = [{"label": "Messages", "value": 1204, "lead": True}]
        self.draw(fidelity.figure(None, stats=stats))
        self.assertEqual(fidelity.post("/figure", fidelity.figure(None))[0], 422)
        source = fidelity.figure(None, stats=stats, source=None)
        self.assertEqual(fidelity.post("/figure", source)[0], 422)

    def test_text_is_only_text(self):
        # The engine would refuse each of these as an element.
        bad = "<script>x</script><img src=x> &amp; </svg>"
        fields = {
            "claim": f"*{bad}* {bad}",
            "comment": bad,
            "source": bad,
            "stats": [{"label": bad, "value": "<b>4</b>", "delta": bad}],
        }
        rows = [{"label": bad, "value": 4}, {"label": "b", "value": 2}]
        self.draw(fidelity.figure(rows=rows, **fields))
        self.draw(fidelity.figure("hbars", rows=rows, unit="<i>", **fields))

    def test_a_claim_has_the_house_marker(self):
        theme = [Path(p) for p in os.environ["HOUSE_THEME"].split()]
        (flat,) = (p for p in theme if p.name == "tokens.flat.json")
        found = re.search(r'"highlight"[^#]*(#[0-9a-fA-F]{6})', flat.read_text())
        colour = tuple(bytes.fromhex(found[1][1:]))
        for claim, marked in (("One *key* number", True), ("One key number", False)):
            image = self.draw(fidelity.figure(claim=claim))
            # The claim is over the frame.
            pixels = set(image.crop((0, 0, 1140, 130)).getdata())
            self.assertEqual(colour in pixels, marked, claim)


# A bird that runs, as the model writes it: styles in the page and in the SVG.
PELICAN = """<style>
@keyframes run{from{transform:rotate(28deg)}to{transform:rotate(-28deg)}}
@keyframes ground{to{transform:translateX(-60px)}}
.leg{animation:run .4s ease-in-out infinite alternate;transform-origin:150px 170px}
.ground{animation:ground .8s linear infinite}
</style><div tw="p-4 bg-band"><h1>Run, pelican! \N{BIRD}</h1>
<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 340 260" width="100%">
<style>.leg2{animation-delay:-.4s}
@keyframes bob{50%{transform:translateY(-10px)}}
.body{animation:bob .4s ease-in-out infinite}</style>
<path class="ground" d="M0 235h460" stroke="green" stroke-width="6" stroke-dasharray="40 20"/>
<g class="leg"><path d="M150 170v55h14" fill="none" stroke="orange" stroke-width="7"/></g>
<g class="leg leg2"><path d="M150 170v55h14" fill="none" stroke="red" stroke-width="7"/></g>
<g class="body"><ellipse cx="145" cy="140" rx="62" ry="40" fill="white" stroke="black"/>
<path d="M190 120l20-60 90 10-80 14z" fill="orange"/></g></svg></div>"""


# A 1.6 s character loop. The hand turns about its wrist in viewBox pixels.
CHIBI = """<style>
@keyframes hop{50%{transform:translateY(-12px)}}
@keyframes wave{from{transform:rotate(-18deg)}to{transform:rotate(18deg)}}
@keyframes pulse{from{opacity:.2}to{opacity:1}}
.hop{animation:hop 1.6s ease-in-out infinite;will-change:transform}
.wave{animation:wave .8s ease-in-out infinite alternate;
      transform-box:view-box;transform-origin:267px 185px}
.blush,.stars{animation:pulse .8s ease-in-out infinite alternate}
</style>
<svg xmlns="http://www.w3.org/2000/svg" width="100%" viewBox="0 0 380 260">
<rect width="380" height="260" fill="#ebf2fc"/>
<g class="stars" fill="#8a4a12">
  <path d="M54 44l4 15 15 4-15 4-4 15-4-15-15-4 15-4z"/>
  <path d="M310 58l3 12 12 3-12 3-3 12-3-12-12-3 12-3z"/>
</g>
<ellipse cx="180" cy="238" rx="68" ry="6" fill="#dbe4ee"/>
<g class="hop" stroke="#14233a" stroke-width="4" stroke-linejoin="round">
  <path d="M145 211v23h27v-23m14 0v23h27v-23" fill="#14233a"/>
  <path d="M150 159q-30 7-38 38l18 6 9-11v29h82v-30l42 6 6-18-56-20z" fill="#2a6fd1"/>
  <g class="wave" fill="#f9eceb">
    <path d="M258 188l-12-24q-3-9 5-7l5 6v-21q4-9 9-1v12l5-17q7-6 8 3l-3 16 7-10q9-3 7 6l-8 23-7 14z"/>
  </g>
  <ellipse cx="180" cy="114" rx="74" ry="62" fill="#f9eceb"/>
  <path d="M106 102q-4-74 74-74t74 74z" fill="#d92e44"/>
  <path d="M104 90q58-17 150-5l-6 14q-71-10-142 5z" fill="#ffffff"/>
  <g class="blush" stroke="none" fill="#d92e44">
    <ellipse cx="137" cy="145" rx="13" ry="6"/>
    <ellipse cx="223" cy="145" rx="13" ry="6"/>
  </g>
  <g fill="none">
    <circle cx="151" cy="119" r="20"/><circle cx="209" cy="119" r="20"/>
    <path d="M171 119q9-7 18 0M171 150q9 10 18 0"/>
    <path d="M216 100l-6 10 9 4-7 10 8 6" stroke-width="2"/>
  </g>
  <circle cx="151" cy="120" r="4"/><circle cx="205" cy="120" r="4"/>
</g></svg>
<div style="background:#14233a;color:white;text-align:center;padding:8px">Ahoy!</div>"""


class Gif(unittest.TestCase):
    def draw(self, source):
        """Returns the frames of a GIF and their delays in ms."""
        status, result = fidelity.draw("/gif", source.encode())
        self.assertEqual(status, 200)
        self.assertTrue(result.startswith(b"GIF89a") and result.endswith(b";"))
        # A loop without an end.
        self.assertIn(b"\x21\xff\x0bNETSCAPE2.0\x03\x01\0\0\0", result)
        self.assertLessEqual(len(result), 8 << 20)
        frames, delays = [], []
        with Image.open(BytesIO(result)) as gif:
            for n in range(gif.n_frames):
                gif.seek(n)
                delays.append(gif.info["duration"])
                frames.append(gif.convert("RGB"))
        self.assertGreaterEqual(len(frames), 2)
        self.assertLessEqual(max(frames[0].size), 1024)
        return frames, delays

    def test_character_hops_waves_and_twinkles(self):
        # /html uses the same strict first-moment check without GIF preparation.
        status, cause = fidelity.draw("/html", CHIBI.encode())
        self.assertEqual(status, 422)
        self.assertTrue(cause == b"unsupported_css")
        frames, delays = self.draw(CHIBI)
        self.assertEqual(sum(delays), 1600)
        self.assertEqual(frames[0].width, 760)
        # The alternative in render_image uses only the joint in viewBox px.
        plain = CHIBI.replace(";will-change:transform", "").replace(
            "transform-box:view-box;", ""
        )
        expected, timing = self.draw(plain)
        self.assertEqual(delays, timing)
        for frame, other in zip(frames, expected):
            self.assertIsNone(ImageChops.difference(frame, other).getbbox())
        middle = next(i for i in range(len(frames)) if sum(delays[: i + 1]) > 800)
        diff = ImageChops.difference(frames[0], frames[middle])
        for part, box in {
            "cap": (285, 20, 435, 100),
            # Only the rotation takes the fingertips past x=293 in the viewBox.
            "hand": (586, 225, 630, 370),
            "stars": (60, 70, 160, 175),
        }.items():
            self.assertIsNotNone(diff.crop(box).getbbox(), part)
        # Compare the same cheek at the bottom and the top of the hop.
        cheek = frames[0].getpixel((274, 290))
        flushed = frames[middle].getpixel((274, 266))
        self.assertGreater(cheek[1] - flushed[1], 50)
        self.assertIsNone(diff.crop((0, 530, 760, diff.height)).getbbox())

    def test_refusals_name_only_the_cause(self):
        fill_box = CHIBI.replace(
            "transform-box:view-box;transform-origin:267px 185px",
            "transform-box:fill-box;transform-origin:center",
        )
        high = '<div style="height:1100px">private</div>' + fidelity.MOVE.decode()
        cases = [
            ("<script>private</script>", b"blocked_input"),
            ('<a href="https://example.org/private">x</a>', b"blocked_input"),
            ("<scr<style></style>ipt>private</script>", b"blocked_input"),
            (fill_box, b"unsupported_css"),
            ('<p style="private-property:wrong">x</p>', b"unsupported_css"),
            ('<p style="font-family:private">x</p>', b"missing_font_or_glyph"),
            ("<p>private \u4f60</p>", b"missing_font_or_glyph"),
            (high, b"page_too_high"),
            ("<p>private</p>", b"no_motion"),
        ]
        for source, cause in cases:
            with self.subTest(cause=cause):
                status, body = fidelity.draw("/gif", source.encode())
                self.assertEqual(status, 422)
                self.assertTrue(body == cause, "wrong or non-public refusal body")

    def test_every_frame_fills_the_canvas_and_keeps_its_border(self):
        frames, _ = self.draw(EDGE_PAGE)
        for frame in frames:
            check_edges(self, frame, 2)

    def test_a_scene_moves_and_loops(self):
        frames, delays = self.draw(PELICAN)
        self.assertEqual(frames[0].width, 760)
        # The loops of 0.8 s and 0.4 s end together, and no frame is missing.
        self.assertEqual((sum(delays), len(frames)), (800, 16))
        for one, two in zip(frames, frames[1:] + frames[:1]):
            self.assertIsNotNone(ImageChops.difference(one, two).getbbox())
        # The body moves up and leaves nothing behind: a style in the SVG counts.
        body = (240, 280, 340, 480)
        moved = ImageChops.difference(frames[0].crop(body), frames[4].crop(body))
        self.assertIsNotNone(moved.getbbox())
        # The title stands still.
        title = (0, 0, 760, 120)
        still = ImageChops.difference(frames[0].crop(title), frames[8].crop(title))
        self.assertIsNone(still.getbbox())

    def test_the_type_of_the_answer(self):
        base = fidelity.BASE
        connection = HTTPConnection(base.hostname, base.port, timeout=30)
        self.addCleanup(connection.close)
        for route, kind in (("/gif", "image/gif"), ("/html", "image/png")):
            connection.request("POST", route, fidelity.MOVE)
            response = connection.getresponse()
            response.read()
            self.assertEqual(response.getheader("Content-Type"), kind)

    def test_a_transparent_page_leaves_no_trail(self):
        page = """<style>html{background:transparent}@keyframes m{to{margin-left:200px}}
        i{display:block;width:20px;height:20px;background:black;animation:m 1s infinite}
        </style><i></i>"""
        frames, _ = self.draw(page)
        inked = [ImageChops.invert(frame).getbbox() for frame in frames]
        self.assertLess(max(right - left for left, _, right, _ in inked), 60)

    def test_an_animation_that_runs_once_keeps_its_end(self):
        page = """<style>@keyframes g{from{width:0}}
        p{width:200px;height:20px;background:red;animation:g 1s both}</style><p></p>"""
        frames, delays = self.draw(page)
        self.assertAlmostEqual(sum(delays), 2000, delta=100)
        self.assertGreaterEqual(delays[-1], 800)

    def test_a_heavy_page_leaves_the_server(self):
        layer = (
            '<div style="opacity:.9;height:900px;background:#eee;animation:pulse 3s">'
        )
        status, _ = fidelity.post("/gif", (layer * 60).encode())
        self.assertIn(status, (422, 504))
        self.draw(fidelity.MOVE.decode())


class HouseTheme(unittest.TestCase):
    def setUp(self):
        files = map(Path, os.environ["HOUSE_THEME"].split())
        self.theme = {file.name: json.loads(file.read_text()) for file in files}

    def test_sources_hold_no_colour(self):
        sources = list(Path(__file__).with_name("src").glob("*.rs"))
        self.assertTrue(sources)
        for path in sources:
            code = path.read_text().split("#[cfg(test)]")[0]
            self.assertEqual(re.findall(r"#[0-9a-fA-F]{3,8}\b", code), [], path.name)

    def test_image_ships_the_theme_fonts(self):
        chart = self.theme["vega-lite.json"]
        lists = [self.theme["mermaid.json"]["themeVariables"]["fontFamily"]]
        for block in (chart, *chart.values()):
            if isinstance(block, dict):
                lists += [v for k, v in block.items() if k.lower().endswith("font")]
        named = {name.strip(' "') for names in lists for name in names.split(",")}
        fonts = (ROOT / "usr/share/fonts").rglob("*.ttf")
        shipped = {path.stem.split("-")[0] for path in fonts}
        self.assertLessEqual(
            {name.replace(" ", "") for name in named - {"sans-serif"}}, shipped
        )
        # The generic names of src/theme.rs mean the families of the theme.
        aliases = {
            alias.findtext("family"): alias.findtext("prefer/family")
            for alias in ElementTree.parse(ROOT / "etc/fonts/fonts.conf").iter("alias")
        }
        for generic, names in (
            ("cursive", chart["font"]),
            ("fantasy", chart["title"]["font"]),
        ):
            self.assertEqual(aliases[generic], names.split(",")[0].strip('"'))


def unpack(layout, root):
    def blob(entry):
        return layout / "blobs" / entry["digest"].replace(":", "/")

    def files(member, path):  # Only root can make the devices in /dev.
        return None if member.isdev() else tarfile.tar_filter(member, path)

    (image,) = json.loads((layout / "index.json").read_text())["manifests"]
    for layer in json.loads(blob(image).read_text())["layers"]:
        with tarfile.open(blob(layer)) as tar:
            tar.extractall(root, filter=files)


def setUpModule():
    global DRAWING, ROOT
    scratch = tempfile.TemporaryDirectory()
    unittest.addModuleCleanup(scratch.cleanup)
    root, shims, tmp = (Path(scratch.name, name) for name in ("root", "bin", "tmp"))
    unpack(Path(os.environ["IMAGE_LAYOUT"]), root)
    ROOT = root
    DRAWING = Path(scratch.name, "drawing.svg")
    tmp.mkdir()
    shims.mkdir()
    # The engines run with the C library of the image: vl-convert needs a newer
    # one than an executor can have.
    for engine in ("mmdr", "vl-convert"):
        shim = shims / engine
        shim.write_text(SHIM.format(root=root, engine=engine, drawing=DRAWING))
        shim.chmod(0o755)
    # takumi has no C library, and page-gif takes that of the executor, as the
    # server does.
    for engine in ("takumi", "page-gif"):
        (shims / engine).symlink_to(root / "usr/local/bin" / engine)
    # This is the whole environment. Without HOME, the engines find no font or
    # font cache of the executor.
    server = subprocess.Popen(
        [root / "usr/local/bin/factory-discord-render", "127.0.0.1:0"],
        env={
            "FONTCONFIG_FILE": str(root / "etc/fonts/fonts.conf"),
            "PATH": f"{shims}:/usr/bin:/bin",
            "TMPDIR": str(tmp),
        },
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
        text=True,
    )

    def check_logs():
        # The refusal cases put this marker in the source and in diagnostics
        # such as an unknown property or font name. Do not print the log.
        if "private" in server.stdout.read():
            raise AssertionError("renderer logged part of a refused page")

    unittest.addModuleCleanup(server.stdout.close)
    unittest.addModuleCleanup(check_logs)
    unittest.addModuleCleanup(server.wait)
    unittest.addModuleCleanup(server.kill)
    address = server.stdout.readline().removeprefix("listening on ").strip()
    fidelity.BASE = urlsplit(f"http://{address}")
    # A busy executor can pass the deadlines of the renderer.
    fidelity.ATTEMPTS = 5


def tearDownModule():
    unittest.doModuleCleanups()  # pytest does not run them itself.
