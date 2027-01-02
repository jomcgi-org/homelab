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
    for (const box of ["0 0 1104 432", "0 0 340 310", "0 0 1104 246"])
      expect(html).toContain(`viewBox="${box}"`);
    expect(html).toContain(
      'd="M112.8 56.9H210.4V194H405.6V207.1H600.8V230.6H796V244H893.6V253.9H1040"',
    );
    // The result is a line of words: no bar stands in the figure.
    expect(html).not.toContain("opt-bar");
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
    expect(wide!.textContent).toContain("75k");
    // The kept trials 1, 3, 5, 7 and 8, each at its value.
    const kept = [...wide!.querySelectorAll('.opt-dot[data-role="focal"]')];
    expect(kept.map((dot) => dot.getAttribute("cy"))).toEqual([
      "194",
      "207.1",
      "230.6",
      "244",
      "253.9",
    ]);
    const labels = [...wide!.querySelectorAll("text")].map(
      (text) => text.textContent,
    );
    for (const words of [
      "71,475",
      "bearer cache",
      "cookie cache",
      "borrow",
      "Arc<Identity>",
      "JSON + hash",
      "30,443",
      "−57.4%",
    ])
      expect(labels, words).toContain(words);
    // The axis has a name for the baseline and a number for each trial.
    expect(
      labels.slice(labels.indexOf("base"), labels.indexOf("base") + 2),
    ).toEqual(["base", "1"]);
    for (const trial of ["2", "3", "4", "5", "6", "7", "8", "9"])
      expect(labels, trial).toContain(trial);
    // The marker stands under the number of the claim only.
    const marked = framed(/^Five of nine patches/).querySelectorAll("em");
    expect([...marked].map((mark) => mark.textContent)).toEqual(["−57.4%"]);
    for (const drawing of [wide!, narrow!])
      expect(
        drawing.querySelectorAll('.opt-dot[data-role="focal"]'),
      ).toHaveLength(5);
  });

  it("shows trial 4 under the step of trial 3, and a key of each trial", () => {
    page();
    const [wide] = drawings(/^Five of nine patches/);
    // 37,344 is lower on the sheet than the step of 40,189 at 207.1.
    const dropped = wide!.querySelector('.opt-dot[data-role="hollow"]')!;
    expect(dropped.getAttribute("cx")).toBe("503.2");
    expect(dropped.getAttribute("cy")).toBe("220.7");
    expect(wide!.textContent).toContain("37.3k · wall-time guard");
    // The axis has no words for a dropped patch: a cross marks each of four.
    for (const words of ["conflict", "Gate 1", "T2"])
      expect(wide!.textContent, words).not.toContain(words);
    expect(
      [...wide!.querySelectorAll(".opt-cross")].filter((cross) =>
        cross.getAttribute("d")!.includes(" 396.5l"),
      ),
    ).toHaveLength(4);
    // The narrow drawing has a key with each trial.
    const key = figure(/^Five of nine patches/).getByRole("list");
    const rows = within(key).getAllByRole("listitem");
    expect(rows.map((row) => row.textContent)).toEqual([
      "142,913 bearer token cache",
      "2rebase conflict",
      "340,189 session cookie cache",
      "437,344 wall-time guard",
      "535,293 borrow the principal",
      "6rebase conflict",
      "732,502 share one Arc<Identity>",
      "830,443 zero-alloc JSON + hash",
      "9failed Gate 1",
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

  it("writes the three metrics of the pull request in one line of words", () => {
    page();
    const card = figure(/^Five of nine patches/);
    expect(
      [...framed(/^Five of nine patches/).querySelectorAll(".opt-metric")].map(
        (metric) => metric.textContent,
      ),
    ).toEqual([
      "cycles 71,475 to 30,443 (−57.4%)",
      "wall time 3.58 to 2.62 µs (−26.9%)",
      "allocs 49.8 to 27.2 (−45.5%)",
    ]);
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
      "0 0 1104 246",
      "0 0 340 514",
    ]);
    for (const svg of both) {
      expect(svg.getAttribute("aria-label")).toMatch(
        /share dead ends over ate-mesh.*trust boundary.*Gate 1.*Gate 2.*ratchet.*1 PR/s,
      );
      expect(svg.querySelectorAll(".opt-box")).toHaveLength(6);
      for (const words of [
        "Explorers",
        "ate-mesh",
        "editable files only",
        "trust boundary",
        "Gate 1",
        "tests & TLA+",
        "Gate 2",
        "Cachegrind + guards",
        "Ratchet",
        "best_sha",
        "1 PR",
      ])
        expect(svg.textContent, words).toContain(words);
      // The way back has a base and a profile, and never a rebase.
      expect(svg.textContent).not.toMatch(/rebase/);
    }
    expect(both[0]!.textContent).toContain("next base + profile");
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
        "Loopback p99",
        "baseline jitter · 14.3 pp",
        "trial 4",
        "−18.6%",
        "27.6 pp flip",
        "+9.0%",
        "Cachegrind",
        "×6 identical",
        "unused fn",
        "+0.09%",
        "batch getrandom",
        "−6.3%",
        "hex() without format!",
        "−8.2%",
      ])
        expect(drawing.textContent, words).toContain(words);
    // A run between the ends of the flip has no number.
    for (const words of ["−7.2%", "+7.1%", "−7.6%", "+12.8%", "median"])
      expect(wide!.textContent, words).not.toContain(words);
    // The one arrow runs from the first run at −18.6 to the median at +9.0.
    expect(
      wide!.querySelector('.opt-flow[data-role="bold"]')!.getAttribute("d"),
    ).toMatch(/^M254\.5 [\d.]+H572\.9$/);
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
