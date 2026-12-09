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
        344,
        "One outbound tunnel and Envoy Gateway front cluster services; jomcgi.dev serves from R2",
    )

    # 1. Cloudflare Edge
    f.box(16, 72, 152, 144)
    f.hline(16, 168, 98)
    f.hline(16, 168, 156)
    f.text(92, 89, "CLOUDFLARE EDGE", anchor="middle", weight="bold")
    f.lines(
        92,
        115,
        ["Static Worker", "jomcgi.dev", "from R2 snapshots"],
        anchor="middle",
    )
    f.lines(
        92,
        173,
        ["Edge TLS & Tunnel", "outbound only", "no public home IP"],
        anchor="middle",
    )
    f.keyed(92, 38, "1", 92, 72)

    # Home network trust boundary (split around tunnel label and mirror bus)
    f.axis(198, 46, 164)
    f.axis(198, 198, 250)
    f.text(198, 266, "HOME EDGE", anchor="middle")

    # Tunnel arrow
    f.arrow(168, 186, 228, 186)
    f.text(198, 178, "tunnel", anchor="middle")

    # 2. Envoy Gateway
    f.box(228, 104, 144, 144)
    f.hline(228, 372, 130)
    f.hline(228, 372, 190)
    f.text(300, 121, "ENVOY GATEWAY", anchor="middle", weight="bold")
    f.lines(
        300,
        147,
        ["single choke point", "Authentik OIDC", "sentinel route"],
        anchor="middle",
    )
    f.lines(
        300,
        211,
        ["edge-admission", "policy rules"],
        anchor="middle",
    )
    f.keyed(300, 68, "2", 300, 104)

    # Envoy -> Workloads fanout (generous 56px gap for 'routes' label)
    f.line(372, 176, 400, 176)
    f.line(400, 122, 400, 224)
    f.arrow(400, 122, 428, 122)
    f.arrow(400, 176, 428, 176)
    f.arrow(400, 224, 428, 224)
    f.text(400, 108, "routes", anchor="middle")

    # 3. Workloads
    f.box(428, 72, 124, 176)
    f.hline(428, 552, 98)
    f.hline(428, 552, 148)
    f.hline(428, 552, 198)
    f.text(490, 89, "WORKLOADS", anchor="middle", weight="bold")
    f.lines(490, 118, ["Factory & ops", "OIDC + hooks"], anchor="middle")
    f.lines(490, 168, ["grimoire", "friends OIDC"], anchor="middle")
    f.lines(490, 218, ["scotland-mcp", "rate-limited"], anchor="middle")
    f.keyed(490, 38, "3", 490, 72)

    # Workloads -> Stateful
    f.arrow(552, 123, 586, 123)
    f.text(569, 115, "SQL", anchor="middle")
    f.arrow(552, 173, 586, 173)
    f.text(569, 165, "S3", anchor="middle")

    # 4. Stateful layer
    f.box(586, 72, 120, 176)
    f.hline(586, 706, 98)
    f.hline(586, 706, 148)
    f.hline(586, 706, 198)
    f.text(646, 89, "STATEFUL", anchor="middle", weight="bold")
    f.lines(646, 118, ["CloudNativePG", "4 clusters"], anchor="middle")
    f.lines(646, 168, ["Garage main", "RF=2 consistent"], anchor="middle")
    f.lines(646, 218, ["snapshots", "RF=1 agents"], anchor="middle")
    f.keyed(646, 38, "4", 646, 72)

    # 5. Async mirror path to R2
    f.path_arrow([(646, 248), (646, 292), (92, 292), (92, 216)], dashed=True)
    f.text(
        396,
        284,
        "factory-public mirrors JSON snapshots to R2",
        anchor="middle",
    )
    f.keyed(396, 322, "5", 396, 292)
    return f


def homelab_factory_loop() -> Figure:
    f = Figure(
        720,
        352,
        "Separate identities plan, code, review, build, and deploy each change",
    )

    # Top row: 1. itsaplan -> 2. gVisor coder -> 3. push-guard -> 4. GitHub PR
    f.box(14, 62, 144, 86)
    f.hline(14, 158, 88)
    f.text(86, 79, "ITSAPLAN", anchor="middle", weight="bold")
    f.lines(
        86,
        104,
        ["4 intake doors", "connector claims", "up to 30 issues"],
        anchor="middle",
    )
    f.keyed(86, 30, "1", 86, 62)

    f.arrow(158, 105, 194, 105)
    f.text(176, 97, "run", anchor="middle")

    f.box(194, 62, 154, 86)
    f.hatch(194, 62, 154)
    f.hline(194, 348, 88)
    f.text(271, 79, "GVISOR CODER", anchor="middle", weight="bold")
    f.lines(
        271,
        104,
        ["gpt-6.2-astra", "1-32 worker pods", "no real secrets"],
        anchor="middle",
    )
    f.keyed(271, 30, "2", 271, 55)

    f.arrow(348, 105, 386, 105)
    f.text(367, 97, "push", anchor="middle")

    f.box(386, 62, 128, 86)
    f.hline(386, 514, 88)
    f.text(450, 79, "PUSH-GUARD", anchor="middle", weight="bold")
    f.lines(
        450,
        104,
        ["factory/ prefix", "blob scan", "force-with-lease"],
        anchor="middle",
    )
    f.keyed(450, 30, "3", 450, 62)

    f.arrow(514, 105, 574, 105)
    f.text(544, 97, "forward", anchor="middle")

    f.box(574, 62, 132, 86)
    f.hline(574, 706, 88)
    f.text(640, 79, "GITHUB PR", anchor="middle", weight="bold")
    f.lines(
        640,
        104,
        ["factory bot PRs", "HMAC webhooks", "merge queue"],
        anchor="middle",
    )
    f.keyed(640, 30, "4", 640, 62)

    # Vertical transition down on right
    f.arrow(640, 148, 640, 206)
    f.text(648, 181, "NOTIFY")

    # Bottom row: 5. Review & CI -> 6. Merge & Deploy -> 7. Hindsight; 8. Arbiter
    f.box(574, 206, 132, 86)
    f.hline(574, 706, 232)
    f.text(640, 223, "REVIEW & CI", anchor="middle", weight="bold")
    f.lines(
        640,
        248,
        ["Codex gpt-6.2-sol", "read-only git", "BuildBuddy CI"],
        anchor="middle",
    )
    f.keyed(640, 324, "5", 640, 292)

    f.arrow(574, 249, 514, 249)
    f.text(544, 241, "merge", anchor="middle")

    f.box(386, 206, 128, 86)
    f.hline(386, 514, 232)
    f.text(450, 223, "DEPLOY & CHECK", anchor="middle", weight="bold")
    f.lines(
        450,
        248,
        ["ArgoCD rollout", "72h verdicts", "storyboard JSON"],
        anchor="middle",
    )
    f.keyed(450, 324, "6", 450, 292)

    f.arrow(386, 249, 348, 249)
    f.text(367, 241, "retain", anchor="middle")

    f.box(194, 206, 154, 86)
    f.hline(194, 348, 232)
    f.text(271, 223, "HINDSIGHT", anchor="middle", weight="bold")
    f.lines(
        271,
        248,
        ["code: merged only", "agent cap: 10/hr", "voyage-4-large"],
        anchor="middle",
    )
    f.keyed(271, 324, "7", 271, 292)

    f.arrow(271, 206, 271, 148, dashed=True, both=True)
    f.text(279, 181, "recall")

    f.box(14, 206, 144, 86)
    f.hline(14, 158, 232)
    f.text(86, 223, "ARBITER / DECIDE", anchor="middle", weight="bold")
    f.lines(
        86,
        248,
        ["0 write tokens", "clears scope holds", "human policy gate"],
        anchor="middle",
    )
    f.keyed(86, 324, "8", 86, 292)

    f.arrow(86, 148, 86, 206, dashed=True, both=True)
    f.text(94, 181, "holds")
    return f


def homelab_sandbox_walls() -> Figure:
    f = Figure(
        720,
        264,
        "Three walls keep untrusted agent code away from secrets and policy files",
    )

    # 1. gVisor Sandbox
    f.box(14, 62, 162, 148)
    f.hatch(14, 62, 162)
    f.hline(14, 176, 88)
    f.text(95, 79, "GVISOR SANDBOX", anchor="middle", weight="bold")
    f.lines(
        95,
        110,
        [
            "runsc kernel wall",
            "placeholder tokens",
            "capped agent retain",
            "read-only MCP",
            "default-deny net",
        ],
        step=18,
        anchor="middle",
    )
    f.keyed(95, 30, "1", 95, 55)

    # Trust boundary 1 (split around arrow labels; 74px gap)
    f.axis(213, 46, 94)
    f.axis(213, 126, 154)
    f.axis(213, 186, 228)
    f.text(213, 246, "SANDBOX EDGE", anchor="middle")
    f.arrow(176, 118, 250, 118)
    f.text(213, 110, "HTTPS", anchor="middle")
    f.arrow(176, 178, 250, 178)
    f.text(213, 170, "git push", anchor="middle")

    # 2. Egress and Push Gates
    f.box(250, 62, 198, 148)
    f.hline(250, 448, 88)
    f.hline(250, 448, 149)
    f.text(349, 79, "EGRESS & PUSH GATES", anchor="middle", weight="bold")
    f.lines(
        349,
        106,
        ["atenet-egress + scan", "injects real tokens", "Betterleaks fail-closed"],
        anchor="middle",
    )
    f.lines(
        349,
        167,
        ["push-guard", "factory/ + blob scan", "force-with-lease"],
        anchor="middle",
    )
    f.keyed(349, 30, "2", 349, 62)

    # Trust boundary 2 (split around arrow labels; 74px gap)
    f.axis(485, 46, 94)
    f.axis(485, 126, 154)
    f.axis(485, 186, 228)
    f.text(485, 246, "POLICY GATE", anchor="middle")
    f.arrow(448, 118, 522, 118)
    f.text(485, 110, "allowlist", anchor="middle")
    f.arrow(448, 178, 522, 178)
    f.text(485, 170, "PR diff", anchor="middle")

    # 3. Approval Firewall
    f.box(522, 62, 184, 148)
    f.hline(522, 706, 88)
    f.hline(522, 706, 149)
    f.text(614, 79, "APPROVAL FIREWALL", anchor="middle", weight="bold")
    f.lines(
        614,
        106,
        ["factory-review-broker", "isolated namespace", "separate GitHub App"],
        anchor="middle",
    )
    f.lines(
        614,
        167,
        ["DefaultHumanGatePaths", "exact-head jomcgi OK", "chart/gate locked"],
        anchor="middle",
    )
    f.keyed(614, 30, "3", 614, 62)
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
