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


def homelab_edge_topology() -> Figure:
    f = Figure(
        720,
        244,
        "One outbound tunnel fronts the cluster; jomcgi.dev serves straight from R2",
    )

    # 1. Cloudflare
    f.box(16, 64, 136, 112)
    f.hline(16, 152, 90)
    f.hline(16, 152, 133)
    f.text(84, 81, "CLOUDFLARE", anchor="middle", weight="bold")
    f.text(84, 116, "jomcgi.dev (R2)", anchor="middle")
    f.text(84, 159, "tunnel edge", anchor="middle")
    f.keyed(84, 28, "1", 84, 64)

    # Home edge trust boundary
    f.text(184, 44, "HOME EDGE", anchor="middle")
    f.axis(184, 52, 132)
    f.axis(184, 166, 200)
    f.arrow(152, 155, 216, 155)
    f.text(184, 147, "tunnel", anchor="middle")

    # 2. Envoy Gateway
    f.box(216, 82, 136, 94)
    f.hline(216, 352, 108)
    f.text(284, 99, "ENVOY GATEWAY", anchor="middle", weight="bold")
    f.lines(
        284,
        134,
        ["Authentik OIDC", "route policy"],
        step=20,
        anchor="middle",
    )
    f.keyed(284, 28, "2", 284, 82)

    f.arrow(352, 130, 406, 130)
    f.text(379, 122, "routes", anchor="middle")

    # 3. 3 k3s nodes
    f.box(406, 64, 126, 112)
    f.hline(406, 532, 90)
    f.hline(406, 532, 133)
    f.text(469, 81, "3 K3S NODES", anchor="middle", weight="bold")
    f.text(469, 116, "factory + ops", anchor="middle")
    f.text(469, 159, "apps + MCP", anchor="middle")
    f.keyed(469, 28, "3", 469, 64)

    f.arrow(532, 130, 582, 130)
    f.text(557, 122, "SQL/S3", anchor="middle")

    # 4. Postgres + Garage
    f.box(582, 64, 122, 112)
    f.hline(582, 704, 90)
    f.hline(582, 704, 133)
    f.text(643, 81, "STATE", anchor="middle", weight="bold")
    f.text(643, 116, "Postgres (4)", anchor="middle")
    f.text(643, 159, "Garage (2)", anchor="middle")
    f.keyed(643, 28, "4", 643, 64)

    # Async snapshot mirror to R2
    f.path_arrow([(643, 176), (643, 222), (84, 222), (84, 176)], dashed=True)
    f.text(379, 214, "JSON snapshots to R2", anchor="middle")
    return f


def homelab_factory_loop() -> Figure:
    f = Figure(
        720,
        216,
        "Separate identities code, push, review, and deploy each change",
    )

    # 1. itsaplan
    f.box(12, 62, 104, 76)
    f.hline(12, 116, 88)
    f.text(64, 79, "ITSAPLAN", anchor="middle", weight="bold")
    f.text(64, 117, "backlog", anchor="middle")
    f.keyed(64, 28, "1", 64, 62)

    f.arrow(116, 100, 160, 100)
    f.text(138, 92, "claim", anchor="middle")

    # 2. Coder
    f.box(160, 62, 104, 76)
    f.hatch(160, 62, 104)
    f.hline(160, 264, 88)
    f.text(212, 79, "CODER", anchor="middle", weight="bold")
    f.lines(212, 108, ["gVisor", "no secrets"], step=18, anchor="middle")
    f.keyed(212, 28, "2", 212, 55)

    f.arrow(264, 100, 308, 100)
    f.text(286, 92, "push", anchor="middle")

    # 3. Push-guard
    f.box(308, 62, 104, 76)
    f.hline(308, 412, 88)
    f.text(360, 79, "PUSH-GUARD", anchor="middle", weight="bold")
    f.lines(360, 108, ["factory/", "blob scan"], step=18, anchor="middle")
    f.keyed(360, 28, "3", 360, 62)

    f.arrow(412, 100, 456, 100)
    f.text(434, 92, "PR", anchor="middle")

    # 4. Review + CI
    f.box(456, 62, 104, 76)
    f.hline(456, 560, 88)
    f.text(508, 79, "REVIEW + CI", anchor="middle", weight="bold")
    f.lines(508, 108, ["2nd bot", "Bazel"], step=18, anchor="middle")
    f.keyed(508, 28, "4", 508, 62)

    f.arrow(560, 100, 604, 100)
    f.text(582, 92, "merge", anchor="middle")

    # 5. ArgoCD
    f.box(604, 62, 104, 76)
    f.hline(604, 708, 88)
    f.text(656, 79, "ARGOCD", anchor="middle", weight="bold")
    f.text(656, 117, "deploy", anchor="middle")
    f.keyed(656, 28, "5", 656, 62)

    # Merged lessons return path
    f.path_arrow([(656, 138), (656, 192), (212, 192), (212, 138)], dashed=True)
    f.text(434, 184, "merged lessons (Hindsight)", anchor="middle")
    return f


def homelab_sandbox_walls() -> Figure:
    f = Figure(
        720,
        212,
        "Agents never hold real tokens and cannot approve their own policy files",
    )

    # 1. Sandbox
    f.box(16, 62, 180, 110)
    f.hatch(16, 62, 180)
    f.hline(16, 196, 88)
    f.text(106, 79, "SANDBOX", anchor="middle", weight="bold")
    f.lines(106, 118, ["gVisor kernel", "fake tokens"], step=24, anchor="middle")
    f.keyed(106, 28, "1", 106, 55)

    # Egress boundary
    f.text(233, 44, "EGRESS", anchor="middle")
    f.axis(233, 52, 86)
    f.axis(233, 118, 132)
    f.axis(233, 166, 192)
    f.arrow(196, 108, 270, 108)
    f.text(233, 100, "HTTPS", anchor="middle")
    f.arrow(196, 154, 270, 154)
    f.text(233, 146, "git", anchor="middle")

    # 2. Proxies
    f.box(270, 62, 180, 110)
    f.hline(270, 450, 88)
    f.hline(270, 450, 130)
    f.text(360, 79, "PROXIES", anchor="middle", weight="bold")
    f.text(360, 113, "atenet-egress + scan", anchor="middle")
    f.text(360, 155, "push-guard", anchor="middle")
    f.keyed(360, 28, "2", 360, 62)

    # Policy boundary
    f.text(487, 44, "POLICY", anchor="middle")
    f.axis(487, 52, 108)
    f.axis(487, 142, 192)
    f.arrow(450, 130, 524, 130)
    f.text(487, 122, "PR diff", anchor="middle")

    # 3. Review bot
    f.box(524, 62, 180, 110)
    f.hline(524, 704, 88)
    f.hline(524, 704, 130)
    f.text(614, 79, "REVIEW BOT", anchor="middle", weight="bold")
    f.text(614, 113, "own GitHub App", anchor="middle")
    f.text(614, 155, "human-gated paths", anchor="middle")
    f.keyed(614, 28, "3", 614, 62)
    return f


def main() -> None:
    for name, build in {
        "oom-expert-routing": oom_expert_routing,
        "homelab-edge-topology": homelab_edge_topology,
        "homelab-factory-loop": homelab_factory_loop,
        "homelab-sandbox-walls": homelab_sandbox_walls,
    }.items():
        (HERE / f"{name}.svg").write_text(build().svg(), encoding="utf-8")


if __name__ == "__main__":
    main()
