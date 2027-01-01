import post from "virtual:blog/perf-loop";
import { render, screen, within } from "@testing-library/react";
import axe from "axe-core";
import { describe, expect, it } from "vitest";
import { PostPerfLoopPage } from "./blog-perf-loop-page";
import { render as prerender } from "./prerender";
import { Root } from "./root";

const PR = "https://github.com/jomcgi-org/homelab/pull/11294";

function page() {
  return render(
    <Root>
      <PostPerfLoopPage />
    </Root>,
  ).container;
}

/** The figure with this claim. The test library takes no name from a caption. */
const framed = (claim: RegExp) =>
  screen
    .getByText(claim, { selector: "figcaption" })
    .closest<HTMLElement>("figure")!;
const figure = (claim: RegExp) => within(framed(claim));

/** The wide and the narrow drawing of a figure, in that order. */
const drawings = (claim: RegExp) => [
  ...framed(claim).querySelectorAll<SVGSVGElement>("svg.opt-art"),
];

describe("the performance loop", () => {
  it("keeps the Markdown in order, beside or above its four visuals", () => {
    const body = page().querySelector("#post-body")!;
    const source = document.createElement("div");
    source.innerHTML = post.html;
    const blocks = (root: Element, selector: string) =>
      [...root.querySelectorAll(selector)].map((block) => block.textContent);
    expect(blocks(body, ".blog-passage > *")).toEqual(
      blocks(source, ":scope > *"),
    );
    // A drawing of the full sheet follows its passage. A spread has one
    // passage and one visual. The last passage is a child of the body.
    const parts = [...body.children].map((part) =>
      part.matches(".post-spread")
        ? [...part.children].map((child) => child.tagName).join(" + ")
        : part.tagName,
    );
    expect(parts).toEqual([
      "DIV",
      "FIGURE",
      "DIV",
      "FIGURE",
      "DIV + TABLE",
      "DIV + FIGURE",
      "DIV",
    ]);
    expect(
      screen
        .getAllByRole("figure")
        .map((each) => each.querySelector("figcaption")!.textContent),
    ).toEqual([
      "Five of nine patches ratcheted the fast path from 71,475 to 30,443 cycles: −57.4%",
      "Explorers never grade their own patches: two locked gates decide what ratchets",
      "Loopback flipped −18.6% to +9.0%; Cachegrind repeated 152,189.1 six times",
    ]);
    expect(
      screen
        .getByRole("link", { name: "Performance Prompts" })
        .getAttribute("href"),
    ).toContain("/2026-12-29/performance-prompts.html");
    expect(
      screen.getByRole("link", { name: "slides" }).getAttribute("href"),
    ).toContain("SREcon2026EU_PerformancePrompts.pdf");
    // The post leads to the runs of the loop on this site.
    expect(
      screen
        .getByRole("link", { name: "experiment explorer" })
        .getAttribute("href"),
    ).toBe("/factory/experiments");
    expect(body.querySelectorAll(".perf-next > ul > li")).toHaveLength(3);
  });

  it("is static: no control, no inline style and no drawing that waits for a measure", () => {
    const body = page().querySelector("#post-body")!;
    expect(within(body as HTMLElement).queryAllByRole("button")).toEqual([]);
    expect(within(body as HTMLElement).queryAllByRole("tab")).toEqual([]);
    const html = prerender("blog/perf-loop.html");
    expect(html).not.toContain(" style=");
    // The page of the server has each drawing at both widths, with each mark
    // at its final place.
    for (const box of ["0 0 1104 470", "0 0 340 384", "0 0 1104 440"])
      expect(html).toContain(`viewBox="${box}"`);
    expect(html).toContain(
      'd="M112.8 56.9H210.4V194H405.6V207.1H600.8V230.6H796V244H893.6V253.9H1040"',
    );
    expect(html).toContain('width="42.6%"');
  });

  it("steps the ratchet down from 71,475 to 30,443 at the five kept trials", () => {
    page();
    const card = figure(/^Five of nine patches/);
    expect(
      card.getByRole("link", { name: "PR #11294" }).getAttribute("href"),
    ).toBe(PR);
    const [wide, narrow] = drawings(/^Five of nine patches/);
    expect(wide!.getAttribute("aria-label")).toMatch(
      /^Estimated cycles of the fast path after each of nine trials/,
    );
    // A scale from zero: 0 at 400, 75,000 at 40.
    expect(wide!.querySelector(".opt-axis")!.getAttribute("d")).toBe(
      "M64 400H1040",
    );
    expect(wide!.textContent).toContain("75,000");
    // The kept trials 1, 3, 5, 7 and 8, each at its value.
    const kept = [...wide!.querySelectorAll('.opt-dot[data-role="focal"]')];
    expect(kept.map((dot) => dot.getAttribute("cy"))).toEqual([
      "194",
      "207.1",
      "230.6",
      "244",
      "253.9",
    ]);
    for (const words of [
      "71,475 baseline",
      "42,913T1 bearer SipHash cache",
      "40,189T3 cookie cache",
      "35,293T5 borrow principal",
      "32,502T7 Arc<Identity>",
      "30,443T8 zero-alloc JSON + poly hash",
      "−57.4%",
    ])
      expect(wide!.textContent, words).toContain(words);
    // The marker stands under the number of the claim only.
    const marked = framed(/^Five of nine patches/).querySelectorAll("em");
    expect([...marked].map((mark) => mark.textContent)).toEqual(["−57.4%"]);
    for (const drawing of [wide!, narrow!])
      expect(
        drawing.querySelectorAll('.opt-dot[data-role="focal"]'),
      ).toHaveLength(5);
  });

  it("shows trial 4 under the step of trial 3, and why each dropped patch stopped", () => {
    page();
    const [wide] = drawings(/^Five of nine patches/);
    // 37,344 is lower on the sheet than the step of 40,189 at 207.1.
    const dropped = wide!.querySelector('.opt-dot[data-role="hollow"]')!;
    expect(dropped.getAttribute("cx")).toBe("503.2");
    expect(dropped.getAttribute("cy")).toBe("220.7");
    expect(wide!.textContent).toContain("37,344 −7.1% cycles");
    expect(wide!.textContent).toContain("T4 rejected by wall-time guard");
    for (const words of [
      "T2 · e2× conflict",
      "T4 · e2× wall-timeguard",
      "T6 · e2× conflict",
      "T9 · e1× Gate 1:conformance",
    ])
      expect(wide!.textContent, words).toContain(words);
    // The narrow drawing has a key with each trial.
    const key = figure(/^Five of nine patches/).getByRole("list");
    const rows = within(key).getAllByRole("listitem");
    expect(rows.map((row) => row.textContent)).toEqual([
      "T142,913 bearer token SipHash cache",
      "T2rebase conflict: trial 1 landed first",
      "T340,189 session cookie cache",
      "T437,344 −7.1% cycles, rejected by wall-time guard",
      "T535,293 borrow cached principal; write traceparent without format!",
      "T6rebase conflict: trial 5 landed before grading",
      "T732,502 rebuilt on trial 5: share one Arc<Identity>",
      "T830,443 zero-alloc JSON iss visitor + keyed polynomial hash",
      "T9Gate 1: conformance check failed (custom map hash)",
    ]);
    expect(rows.map((row) => row.getAttribute("data-state"))).toEqual([
      "kept",
      "dropped",
      "kept",
      "dropped",
      "kept",
      "dropped",
      "kept",
      "kept",
      "dropped",
    ]);
    expect(
      figure(/^Five of nine patches/).getByText(
        /30 Dec 2026.*stopped on budget/,
      ),
    ).toBeTruthy();
  });

  it("scores the three metrics of the pull request on the scale of their baselines", () => {
    page();
    const card = figure(/^Five of nine patches/);
    const rows = [
      [
        "fast_path_est_cycles",
        "primary",
        "71,475 to 30,443",
        "−57.4%",
        "42.6%",
        "focal",
      ],
      [
        "fast_path_ns",
        "guard, 5% limit",
        "3.58 to 2.62 µs",
        "−26.9%",
        "73.1%",
        "context",
      ],
      [
        "fast_path_allocs",
        "guard, 0% limit",
        "49.8 to 27.2",
        "−45.5%",
        "54.5%",
        "context",
      ],
    ];
    for (const [metric, role, values, delta, share, hue] of rows) {
      const row = card
        .getByText(metric!, { selector: "code" })
        .closest(".opt-metric")!;
      expect(row.textContent).toContain(role);
      expect(row.querySelector(".opt-metric-values")!.textContent).toBe(values);
      expect(row.querySelector(".opt-metric-delta")!.textContent).toBe(delta);
      const bar = row.querySelector(".opt-bar-now")!;
      expect(bar.getAttribute("width")).toBe(share);
      expect(bar.getAttribute("data-role")).toBe(hue);
    }
    expect(card.getByText(/Cachegrind has no SHA extensions/)).toBeTruthy();
  });

  it("draws the loop: explorers, the boundary, two gates, the ratchet and one PR", () => {
    page();
    const loop = figure(/^Explorers never grade/);
    expect(
      loop.getByRole("link", { name: "RFC 4" }).getAttribute("href"),
    ).toContain("rfc-004-verification-guided-optimization.md");
    const both = drawings(/^Explorers never grade/);
    expect(both.map((svg) => svg.getAttribute("viewBox"))).toEqual([
      "0 0 1104 440",
      "0 0 340 664",
    ]);
    for (const svg of both) {
      expect(svg.getAttribute("aria-label")).toMatch(
        /share dead ends over ate-mesh.*trust boundary.*Gate 1.*Gate 2.*ratchet.*1 PR/s,
      );
      expect(svg.querySelectorAll(".opt-box")).toHaveLength(6);
      for (const words of [
        "Explorer e1",
        "Explorer e2",
        "trust boundary",
        "Correctness",
        "Benchmark",
        "Ratchet",
        "1 stacked PR",
      ])
        expect(svg.textContent!.toLowerCase(), words).toContain(
          words.toLowerCase(),
        );
    }
  });

  it("names the gates and the guards of four targets in a plain table", () => {
    page();
    const table = screen.getByRole("table");
    expect(
      within(table)
        .getAllByRole("columnheader")
        .map((head) => head.textContent),
    ).toEqual(["Target", "Gate 1", "Gate 2 metric", "Guards"]);
    expect(
      within(table)
        .getAllByRole("rowheader")
        .map((head) => head.textContent),
    ).toEqual([
      "discord/render",
      "egress-scan",
      "v2/worker/review",
      "reviewer/eval",
    ]);
    expect(table.textContent).toContain("render_est_cycles");
    expect(table.textContent).toContain("microdollars_per_pr");
    // The one target with a live model, and its holdout is not on yet.
    expect(table.textContent).toContain(
      "unit, live replay of 14 PRs via the broker (holdout staged)",
    );
    for (const cell of within(table).getAllByRole("cell"))
      expect(cell.getAttribute("data-label")).toMatch(/^G/);
  });

  it("plots the noise of loopback and of Cachegrind on one scale", async () => {
    const container = page();
    const noise = figure(/^Loopback flipped/);
    const [wide, narrow] = drawings(/^Loopback flipped/);
    expect(wide!.getAttribute("aria-label")).toMatch(
      /spread of 14\.3 points.*reversal of 27\.6 points.*identical at 152,189\.1.*\+0\.09%.*−6\.3%.*−8\.2%/s,
    );
    // −22 to +18: zero is at 55% of the track of each drawing.
    expect(wide!.querySelector(".opt-zero")!.getAttribute("d")).toMatch(
      /^M475\.8 /,
    );
    expect(narrow!.querySelector(".opt-zero")!.getAttribute("d")).toMatch(
      /^M186\.4 /,
    );
    for (const drawing of [wide!, narrow!])
      for (const words of [
        "Loopback p99, whole proxy request",
        "baseline jitter, 14.3 pp",
        "−7.2%",
        "+7.1%",
        "−18.6%",
        "27.6 pp reversal",
        "−7.6%",
        "median +9.0%",
        "+12.8%",
        "Cachegrind estimated cycles, Rust fast path",
        "152,189.1 ×6 identical",
        "+0.09%",
        "Batch getrandom",
        "−6.3%",
        "hex() without format!",
        "−8.2%",
      ])
        expect(drawing.textContent, words).toContain(words);
    // The swing runs from the first run at −18.6 to the median at +9.0.
    expect(
      wide!.querySelector('.opt-flow[data-role="focal"]')!.getAttribute("d"),
    ).toMatch(/^M254\.5 [\d.]+H582\.9V/);
    // The two probes that cut cycles stand left of zero, as stems.
    expect(
      [...wide!.querySelectorAll(".opt-stem")].map(
        (stem) => stem.getAttribute("d")!.split("H")[1],
      ),
    ).toEqual(["400.8", "378.2"]);
    expect(noise.getByText(/29 Dec 2026/).textContent).toMatch(
      /30 Dec 2026.*Cachegrind rows use probe patches, not explorer trials/s,
    );
    expect(
      noise.getByRole("link", { name: "RFC 4" }).getAttribute("href"),
    ).toContain("rfc-004-verification-guided-optimization.md");
    const results = await axe.run(container, {
      rules: { "color-contrast": { enabled: false } },
    });
    expect(results.violations.map((v) => v.id)).toEqual([]);
  });
});
