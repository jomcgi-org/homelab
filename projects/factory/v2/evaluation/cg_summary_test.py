import json
import unittest

from cg_summary import profile_line, summarize

EVENTS = "events: Ir I1mr ILmr Dr D1mr DLmr Dw D1mw DLmw"


class SummaryTest(unittest.TestCase):
    def test_compressed_and_plain(self):
        rows = f"""{EVENTS}
fl=(1) /tmp/tree/src/main.rs
fn=(1) renderer::paint
7 30 1 1 0 2 2 0 3 3
fl=other
fn=plain name
0 9 0 0 0 0 0 0 0 0
fl=(1)
fn=(1)
7 6 0 0 0 0 0 0 0 0
8 4 0 0 0 0 0 0 0 0
summary: 49 1 1 0 2 2 0 3 3
"""
        p = summarize(rows.splitlines(), 3, "/tmp/tree/")
        self.assertEqual(p["total_est_cycles"], 236.3)
        self.assertEqual(p["total_ir"], 16.3)
        self.assertEqual(p["total_l1_misses"], 2)
        self.assertEqual(p["total_ll_misses"], 2)
        self.assertEqual(
            p["functions"][0],
            dict(
                name="renderer::paint",
                file="src/main.rs",
                est_cycles=233.3,
                ir=13.3,
                l1_misses=2,
                ll_misses=2,
                pct=98.7,
            ),
        )
        self.assertEqual(p["functions"][1]["name"], "plain name")
        self.assertEqual([line["line"] for line in p["lines"]], [7, 8])
        self.assertEqual(p["lines"][0]["est_cycles"], 232)
        self.assertEqual(p["lines"][0]["pct"], 98.2)

    def test_one_row_per_source_line(self):
        rows = [
            EVENTS,
            "fl=a",
            "fn=z",
            "5 1 0 0 0 0 0 0 0 0",
            "fn=b",
            "5 2 0 0 0 0 0 0 0 0",
        ]
        p = summarize(rows, 1)
        self.assertEqual(
            p["lines"], [dict(file="a", line=5, fn="b", est_cycles=3, pct=100)]
        )

    def test_order_and_limits(self):
        rows = ["events: I1mr ILmr D1mr DLmr D1mw DLmw Ir"]
        for i in reversed(range(35)):
            rows.extend([f"fl={i:02}", f"fn={34 - i:02}", f"{i + 1} 0 0 0 0 0 0 1"])
        p = summarize(rows, 1)
        self.assertEqual(
            [f["name"] for f in p["functions"]], [f"{i:02}" for i in range(30)]
        )
        self.assertEqual([line["line"] for line in p["lines"]], list(range(1, 31)))
        for line in p["lines"]:
            line["file"] = "é" * 500
        out = profile_line(p)
        self.assertLessEqual(len(out.encode()) + 1, 12 * 1024)
        self.assertEqual(len(out.splitlines()), 1)
        self.assertEqual(
            len(json.loads(out.removeprefix("PROFILE_JSON "))["functions"]), 30
        )
        for f in p["functions"]:
            f["name"] = "x" * 1000
        out = profile_line(p)
        self.assertLessEqual(len(out) + 1, 12 * 1024)
        self.assertEqual(p["lines"], [])
        self.assertLess(len(p["functions"]), 30)

    def test_invalid(self):
        for count in [0, 1]:
            with self.assertRaises(ValueError):
                summarize([EVENTS], count)
