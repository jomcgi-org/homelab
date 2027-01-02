import post from "virtual:blog/perf-loop";
import { fireEvent, render, screen, within } from "@testing-library/react";
import axe from "axe-core";
import { afterEach, describe, expect, it } from "vitest";
import { PostPerfLoopPage } from "./blog-perf-loop-page";
import { runsHref } from "./factory/experiments";
import { render as prerender } from "./prerender";
import { Root } from "./root";

const PR = "https://github.com/jomcgi-org/homelab/pull/11294";
const RUN = "/factory/experiments/HOME-2806-c0b94954e6d2";

afterEach(() => window.history.replaceState(null, "", "/"));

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
    // The plot of the result is the first thing in the body.
    expect(parts).toEqual([
      "FIGURE",
      "DIV",
      "FIGURE",
      "DIV + TABLE",
      "DIV + FIGURE",
      "DIV",
      "DIV",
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
    // Two gates, two pull requests and three directions.
    expect(
      [...body.querySelectorAll(".blog-passage > ul")].map(
        (list) => list.children.length,
      ),
    ).toEqual([2, 2, 3]);
  });

  it("ends with the featured run and all experiments", () => {
    const ways = page().querySelector<HTMLElement>(".perf-ways")!;
    expect(
      within(ways)
        .getAllByRole("link")
        .map((link) => [link.textContent, link.getAttribute("href")]),
    ).toEqual([
      ["View the featured run", RUN],
      ["Browse all experiments", "/factory/experiments"],
    ]);
  });

  it("has its tags in the foot, and not in the head", () => {
    const container = page();
    expect(container.querySelector(".post-hero .blog-tags")).toBeNull();
    expect(
      container.querySelectorAll('.post-foot a[href^="/blog?tag="]'),
    ).toHaveLength(4);
  });

  it("keeps the two runs and their baselines apart", () => {
    const shipped = page().querySelector("#what-shipped")!.parentElement!;
    const [merged, closed] = [...shipped.querySelectorAll("li")].map(
      (item) => item.textContent,
    );
    expect(merged).toMatch(
      /^Merged: −50\.1%.*#11266.*30 December 2026.*152,214.*40,103.*75,933/s,
    );
    expect(closed).toMatch(
      /^Closed: −57\.4%.*#11294.*71,475.*30,443.*1 January 2027.*ate-mesh.*not on main/s,
    );
    expect(shipped.textContent).toContain("do not add up");
  });

  it("is complete in the HTML of the server, with each trial and its link", () => {
    const html = prerender("blog/perf-loop.html");
    expect(html).not.toContain(" style=");
    // The page of the server has each drawing at both widths, with each mark
    // at its final place.
    for (const box of ["0 0 1104 342", "0 0 340 258", "0 0 1104 246"])
      expect(html).toContain(`viewBox="${box}"`);
    expect(html).toContain(
      'd="M90 42H190V149.1H390V159.3H590V177.7H790V188.1H890V195.8H1040"',
    );
    for (let trial = 1; trial <= 9; trial++)
      expect(html).toContain(`href="${RUN}#trial-${trial}"`);
    expect(html).toContain("7.1% below");
    expect(html).not.toContain("opt-bar");
  });

  it("links the first figure to its run, apart from the pull request", () => {
    page();
    const card = figure(/^Five of nine patches/);
    expect(
      card
        .getByRole("link", { name: "View this experiment" })
        .getAttribute("href"),
    ).toBe(RUN);
    expect(
      card.getByRole("link", { name: "PR #11294" }).getAttribute("href"),
    ).toBe(PR);
  });

  it("draws nine trials on a scale from zero, with five kept", () => {
    page();
    const both = drawings(/^Five of nine patches/);
    for (const svg of both) {
      expect(svg.getAttribute("aria-label")).toMatch(
        /^Estimated cycles of the fast path after each of nine trials.*Trial 4 measured 37,344.*wall-time guard rejected it, so the best value stayed at 40,189/s,
      );
      expect(svg.querySelectorAll('.opt-dot[data-role="focal"]')).toHaveLength(
        5,
      );
      expect(svg.querySelectorAll('.opt-dot[data-role="hollow"]')).toHaveLength(
        1,
      );
      for (const words of ["0", "80k", "base", "71,475", "30,443", "−57.4%"])
        expect(svg.textContent, words).toContain(words);
    }
    for (const words of [
      "bearer cache",
      "cookie cache",
      "borrow",
      "Arc<Identity>",
      "JSON + hash",
      "37,344wall-time guard",
      "conflict",
      "Gate 1",
    ])
      expect(both[0]!.textContent, words).toContain(words);
    // The marker stands under the number of the claim only.
    const marked = framed(/^Five of nine patches/).querySelectorAll("em");
    expect([...marked].map((mark) => mark.textContent)).toEqual(["−57.4%"]);
  });

  it("explains trial 4: what it measured, why it stopped and what stays", () => {
    window.history.replaceState(null, "", "/blog/perf-loop#trial-4");
    const container = page();
    expect(container.querySelector(".opt-panel[data-shown]")!.textContent).toBe(
      "Trial 4 rejected: wall-time guard" +
        "Measured37,344 cycles (37,344.2)" +
        "Change7.1% below the previous best of 40,189 (40,188.5)" +
        "Best retained40,189, unchanged",
    );
    expect(container.querySelector(".opt-evidence")!.getAttribute("href")).toBe(
      `${RUN}#trial-4`,
    );
  });

  it("lists the nine trials, each with its link, in step with the chart", () => {
    const container = page();
    const rows = [...container.querySelectorAll(".opt-key > li")];
    expect(rows.map((row) => row.querySelector("button")!.textContent)).toEqual(
      [
        "142,913 bearer token cache, kept",
        "2rebase conflict, rejected",
        "340,189 session cookie cache, kept",
        "437,344 wall-time guard, rejected",
        "535,293 borrow the principal, kept",
        "6rebase conflict, rejected",
        "732,502 share one Arc<Identity>, kept",
        "830,443 zero-alloc JSON + hash, kept",
        "9failed Gate 1 conformance, rejected",
      ],
    );
    fireEvent.click(rows[4]!.querySelector("button")!);
    expect(
      container.querySelector(".opt-panel[data-shown]")!.textContent,
    ).toMatch(/^Trial 5 kept/);
    expect(
      figure(/^Five of nine patches/).getByText(
        /30 Dec 2026.*stopped on budget/,
      ),
    ).toBeTruthy();
  });

  it("writes the three metrics of the run beside each other", () => {
    page();
    const card = figure(/^Five of nine patches/);
    expect(
      [...framed(/^Five of nine patches/).querySelectorAll(".opt-metric")].map(
        (metric) => metric.textContent,
      ),
    ).toEqual([
      "est. cycles 71,475 to 30,443 −57.4%",
      "wall time 3.58 to 2.62 µs −26.9%",
      "allocs 49.8 to 27.2 −45.5%",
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

  it("names the gates, the guards and the runs of five targets", () => {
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
        .map((head) => [
          head.querySelector("code")!.textContent,
          head.querySelector("a")?.getAttribute("href") ??
            head.querySelector(".perf-no-runs")!.textContent,
        ]),
    ).toEqual([
      ["envoy-module", runsHref({ target: "envoy-module" })],
      ["egress-scan", runsHref({ target: "egress-scan" })],
      ["v2/worker/review", "/factory/experiments?target=v2%2Fworker%2Freview"],
      ["discord/render", "No public runs yet"],
      ["reviewer/eval", "No public runs yet"],
    ]);
    expect(table.textContent).toContain("fast_path_est_cycles");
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
        "pilot trial 4",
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
    // The words before the figure say how to read it.
    const words = framed(/^Loopback flipped/).previousElementSibling!;
    expect(words.textContent).toMatch(
      /18\.6% faster.*9\.0% slower.*left of zero is faster.*pilot run, a different patch from trial 4 in the first chart.*separate probe patch/s,
    );
    const results = await axe.run(container, {
      rules: { "color-contrast": { enabled: false } },
    });
    expect(results.violations.map((v) => v.id)).toEqual([]);
  });
});
