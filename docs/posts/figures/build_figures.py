"""Draw the keyed figures for docs/posts from figlib primitives.

Run from anywhere: `python3 docs/posts/figures/build_figures.py`. Each
function is one figure; the layout numbers are the drawing, so a change to a
figure is a change here, and the SVG is regenerated rather than edited.

Static figures and their numbered or lettered reference keys are monochrome.
Hardware, expert labels, and transfer arrows stay neutral. Red/yellow/blue
remain reserved for the replay's explicit hot/warm/cold routing display.

A part is one outline partitioned by lines that run edge to edge (a title
band, then columns), never a box drawn inside a box.
"""

from __future__ import annotations

from pathlib import Path

from figlib import Figure

HERE = Path(__file__).resolve().parent


def oom_expert_routing() -> Figure:
    f = Figure(720, 320, "One layer: 10 of 512 routed experts run for a token")

    f.text(18, 120, "token")
    f.arrow(58, 116, 90, 116)
    f.box(90, 86, 96, 60)
    f.text(138, 112, "ROUTER", anchor="middle", weight="bold")
    f.text(138, 130, "pick 10", anchor="middle")
    f.keyed(138, 58, "1", 138, 86)

    # The pool is 32 x 16 = 512 cells. Idle cells are one faint path; the ten
    # selected ones are drawn heavier on top (positions are illustrative).
    px, py, pitch, cell = 232, 62, 11, 8
    idle = "".join(
        f"M{px + c * pitch} {py + r * pitch}h{cell}v{cell}h-{cell}z"
        for r in range(16)
        for c in range(32)
    )
    f.parts.append(
        f'<path d="{idle}" fill="none" stroke="currentColor" stroke-width="1" '
        'stroke-opacity="0.3"/>'
    )
    picks = [
        (3, 1),
        (7, 2),
        (11, 3),
        (12, 5),
        (14, 6),
        (17, 8),
        (19, 10),
        (22, 11),
        (26, 13),
        (29, 14),
    ]
    for c, r in picks:
        f.box(px + c * pitch, py + r * pitch, cell, cell, weight=2)
    f.text(px, 48, "512 ROUTED EXPERTS IN THIS LAYER")
    f.path_arrow([(186, 116), (210, 116), (210, 134), (px - 4, 134)])
    f.keyed(640, 62, "2", px + 32 * pitch - 4, py + 4)

    f.arrow(px + 32 * pitch + 6, 134, 616, 134)
    f.box(616, 106, 90, 56)
    f.text(661, 130, "COMBINE", anchor="middle", weight="bold")
    f.text(661, 146, "outputs", anchor="middle")

    # The shared expert runs whatever the route and joins the combine.
    f.box(232, 272, 352, 34, dashed=False)
    f.text(244, 293, "shared expert: runs for every token")
    f.path_arrow([(584, 289), (661, 289), (661, 168)])
    f.keyed(206, 289, "3", 232, 289)

    f.text(18, 218, "heavy = routed", size=11)
    f.text(18, 234, "faint = idle", size=11)
    f.text(18, 250, "for this token", size=11)
    return f


def clinical_calc_verification() -> Figure:
    f = Figure(
        720, 520, "Nine proofs cover the Lean model, and two tests tie it to the code"
    )

    # Above the boundary: the model, the gate its proofs pass and the record.
    f.box(64, 44, 200, 80)
    f.text(76, 64, "LEAN 4 MODEL", weight="bold")
    f.hline(64, 264, 74)
    f.lines(76, 94, ["9 theorems", "no Mathlib"], step=18)
    f.keyed(164, 16, "1", 164, 44)

    f.arrow(264, 84, 336, 84)
    f.text(300, 78, "replay", anchor="middle")
    f.box(336, 44, 110, 80)
    f.text(348, 64, "PROOF GATE", weight="bold")
    f.hline(336, 446, 74)
    f.lines(348, 89, ["leanchecker", "Audit.lean", "types.json"], step=14)
    f.keyed(391, 16, "2", 391, 44)

    f.arrow(446, 84, 510, 84)
    f.text(478, 78, "writes", anchor="middle")
    f.box(510, 64, 186, 40)
    f.text(603, 88, "proof-certificate.json", anchor="middle")
    f.keyed(603, 16, "3", 603, 64)

    # The trust boundary, and the two tests that cross it.
    f.line(0, 190, 720, 190, dashed=True)
    f.text(390, 180, "PROVED: the model")
    f.text(390, 208, "TESTED: the code")
    f.path_arrow([(64, 84), (24, 84), (24, 476), (64, 476)], dashed=True)
    f.head(64, 84, 0)
    f.text(34, 164, "lean_wasm_differential_test")
    f.keyed(52, 220, "4", 24, 220)
    f.arrow(238, 124, 238, 250, dashed=True, both=True)
    f.text(248, 164, "spec_drift_test")
    f.keyed(266, 220, "5", 238, 220)

    # Below it: the engine, built twice, and the evidence for the page.
    f.box(64, 250, 200, 80)
    f.text(76, 270, "RUST ENGINE", weight="bold")
    f.hline(64, 264, 280)
    f.lines(76, 299, ["rational.rs", "local_anaesthetic.rs"], step=18)
    f.keyed(164, 222, "6", 164, 250)
    f.arrow(264, 314, 510, 314)
    f.text(387, 330, "native build", anchor="middle")

    f.box(308, 250, 128, 40)
    f.text(372, 274, "specs/*.feature", anchor="middle")
    f.keyed(372, 226, "7", 372, 250)
    f.arrow(436, 270, 510, 270)
    f.text(473, 264, "runs", anchor="middle")

    f.arrow(603, 104, 603, 250)
    f.text(611, 236, "re-checked")
    f.box(510, 250, 186, 80)
    f.text(603, 286, "generate_", anchor="middle")
    f.text(603, 302, "verification_bundle", anchor="middle")
    f.keyed(540, 222, "8", 540, 250)

    f.arrow(603, 330, 603, 376)
    f.text(611, 358, "all passed")
    f.box(510, 376, 186, 36)
    f.text(603, 398, "verification-bundle.json", anchor="middle")
    f.keyed(478, 394, "9", 510, 394)

    f.arrow(164, 330, 164, 456)
    f.text(172, 398, "wasm32 build")
    f.box(64, 456, 200, 40)
    f.text(164, 480, "clinical_calc.wasm", anchor="middle")
    f.keyed(232, 428, "10", 232, 456)

    f.arrow(603, 412, 603, 456)
    f.text(611, 438, "shown on")
    f.arrow(264, 476, 510, 476)
    f.text(387, 470, "calculates in", anchor="middle")
    f.box(510, 456, 186, 40)
    f.text(603, 480, "lacalc.jomcgi.app", anchor="middle")
    f.keyed(478, 448, "11", 510, 464)
    return f


def main() -> None:
    for name, build in {
        "oom-expert-routing": oom_expert_routing,
        "clinical-calc-verification": clinical_calc_verification,
    }.items():
        (HERE / f"{name}.svg").write_text(build().svg(), encoding="utf-8")


if __name__ == "__main__":
    main()
