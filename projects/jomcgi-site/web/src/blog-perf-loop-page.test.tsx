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

describe("the performance loop", () => {
  it("keeps the Markdown in order, beside or above its six visuals", () => {
    const body = page().querySelector("#post-body")!;
    const source = document.createElement("div");
    source.innerHTML = post.html;
    const blocks = (root: Element, selector: string) =>
      [...root.querySelectorAll(selector)].map((block) => block.textContent);
    expect(blocks(body, ".blog-passage > *")).toEqual(
      blocks(source, ":scope > *"),
    );
    // A spread has one passage and one visual. A figure of the full sheet and
    // the last passage are children of the body.
    const parts = [...body.children].map((part) =>
      part.matches(".post-spread")
        ? [...part.children].map((child) => child.tagName).join(" + ")
        : part.tagName,
    );
    expect(parts).toEqual([
      "DIV + FIGURE",
      "DIV + FIGURE",
      "FIGURE",
      "DIV + TABLE",
      "FIGURE",
      "DIV + FIGURE",
      "DIV",
    ]);
    expect(
      screen
        .getAllByRole("figure")
        .map((each) => each.querySelector("figcaption")!.textContent),
    ).toEqual([
      "Cycles fell 57.4%; wall time fell only 26.9%",
      "One file points the loop at a target",
      "Nine patches, five kept: two conflicts, one slow patch, one failed check",
      "A patch goes in; only a score comes out",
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
    expect(html).not.toContain('viewBox="0 0 320');
    // The page of the server has each mark at its final place.
    expect(html).toContain('width="42.6%"');
    expect(html).toContain("37,344 not kept");
  });

  it("scores the three metrics of the pull request on the scale of their baselines", () => {
    page();
    const card = figure(/^Cycles fell 57\.4%/);
    expect(
      card.getByRole("link", { name: "PR #11294" }).getAttribute("href"),
    ).toBe(PR);
    const rows = [
      [
        "fast_path_est_cycles",
        "primary",
        "71,475  to  30,443",
        "−57.4%",
        "42.6%",
      ],
      [
        "fast_path_ns",
        "guard, 5% limit",
        "3.58  to  2.62 µs",
        "−26.9%",
        "73.1%",
      ],
      [
        "fast_path_allocs",
        "guard, 0% limit",
        "49.8  to  27.2",
        "−45.5%",
        "54.5%",
      ],
    ];
    for (const [metric, role, values, delta, share] of rows) {
      const row = card.getByText(metric!).closest(".experiment-score")!;
      expect(row.textContent).toContain(role);
      expect(row.querySelector(".experiment-score-values")!.textContent).toBe(
        values,
      );
      expect(row.querySelector(".experiment-delta")!.textContent).toBe(delta);
      expect(
        row.querySelector('[data-role="focal"]')!.getAttribute("width"),
      ).toBe(share);
    }
    // The marker stands under the number of the claim only.
    const marked = framed(/^Cycles fell/).querySelectorAll("em");
    expect([...marked].map((mark) => mark.textContent)).toEqual(["−57.4%"]);
    expect(card.getByText(/Cachegrind has no SHA extensions/)).toBeTruthy();
  });

  it("shows the contract of the renderer in six parts, each with a note", () => {
    page();
    const contract = framed(/^One file/);
    const blocks = [...contract.querySelectorAll("pre")];
    expect(
      blocks.map((block) => block.textContent!.trim().split(":")[0]),
    ).toEqual([
      "editable_paths",
      "immutable_paths",
      "correctness_gate",
      "benchmark_gate",
      "guard_metrics",
      "execution",
    ]);
    for (const block of blocks)
      expect(block.previousElementSibling!.className).toContain("commentary");
    expect(blocks[3]!.textContent).toContain("min_delta_pct: 2");
    expect(blocks[3]!.textContent).toContain("confirm_runs: 3");
    expect(
      within(contract)
        .getByRole("link", {
          name: "projects/factory/discord/render/experiment.yaml",
        })
        .getAttribute("href"),
    ).toBe(
      "https://github.com/jomcgi-org/homelab/blob/main/projects/factory/discord/render/experiment.yaml",
    );
    expect(contract.textContent).toContain("abridged");
  });

  it("lists all nine trials with the gate that stopped each dropped patch", () => {
    page();
    const ledger = figure(/^Nine patches, five kept/);
    expect(
      ledger.getByRole("link", { name: "PR #11294" }).getAttribute("href"),
    ).toBe(PR);
    const list = ledger.getByRole("list");
    expect(list.className).toContain("perf-trials");
    const rows = within(list).getAllByRole("listitem");
    expect(rows).toHaveLength(9);
    const stop = (row: Element) =>
      row.querySelector('[data-state="stop"]')?.textContent ?? "kept";
    expect(rows.map(stop)).toEqual([
      "kept",
      "Applies:  conflict",
      "kept",
      "Guards:  wall time",
      "kept",
      "Applies:  conflict",
      "kept",
      "kept",
      "Gate 1:  conformance",
    ]);
    expect(
      rows.map(
        (row) => row.querySelector(".experiment-ledger-value")!.textContent,
      ),
    ).toEqual([
      "42,913",
      "",
      "40,189",
      "37,344 not kept",
      "35,293",
      "",
      "32,502",
      "30,443",
      "",
    ]);
    // Trial 4 keeps the bar of trial 3, with a hollow point at its own value.
    expect(rows[3]!.querySelector("rect")!.getAttribute("width")).toBe("56.2%");
    expect(rows[3]!.querySelector("circle")!.getAttribute("cx")).toBe("52.2%");
    expect(rows[7]!.querySelector("rect")!.getAttribute("width")).toBe("42.6%");
    expect(ledger.getByText("71,475")).toBeTruthy();
    expect(
      ledger.getByText(/^9 submitted/).textContent!.replace(/\s+/g, " "),
    ).toBe(
      "9 submitted · 7 applied · 6 correct · 5 kept to 1 PR · stopped on budget",
    );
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
    for (const cell of within(table).getAllByRole("cell"))
      expect(cell.getAttribute("data-label")).toMatch(/^G/);
  });

  it("draws the offline and the live evaluator with the same three compartments", () => {
    page();
    const rows = figure(/^A patch goes in/).getAllByRole("list");
    expect(rows).toHaveLength(2);
    const parts = (row: HTMLElement) =>
      within(row)
        .getAllByRole("listitem")
        .map((part) => part.textContent);
    expect(parts(rows[0]!)).toEqual([
      "Explorer sandboxedits the listed files",
      "patch",
      "Evaluator, no networklocked tests, INVARIANTS.yaml, TLA+",
      "score",
      "Controllercompares paired runs",
    ]);
    expect(parts(rows[1]!)).toEqual([
      "Candidate, offlinecannot read the rubric or the answers",
      "prompts.json",
      "Image runner14 PRs, one sandbox each",
      "live model via broker",
      "Controllerrubric (0 misses) and cost per PR",
    ]);
  });

  it("plots the noise of loopback and of Cachegrind on one scale", async () => {
    const container = page();
    const noise = figure(/^Loopback flipped/);
    const plots = noise.getAllByRole("img");
    expect(plots.map((plot) => plot.getAttribute("aria-label"))).toEqual([
      "Loopback baseline, 3 runs: −7.2%, 0% and +7.1%",
      "Pilot trial 4, first run: −18.6%",
      "Pilot trial 4, 3 paired runs: −7.6%, +9.0% and +12.8%, median +9.0%",
      "Cachegrind baseline, 6 runs: 0% in each run",
      "Unused function added: +0.09%",
      "Batch getrandom: −6.3%",
      "hex() without format!: −8.2%",
    ]);
    // −22 to +18: zero is at 55% of each row.
    for (const plot of plots)
      expect(plot.querySelector(".experiment-zero")!.getAttribute("x1")).toBe(
        "55.00%",
      );
    expect(plots[1]!.querySelector("circle")!.getAttribute("cx")).toBe("8.50%");
    // A phone shows only the numbers of the claim.
    const kept = [...container.querySelectorAll(".experiment-value[data-key]")];
    expect(kept.map((label) => label.textContent)).toEqual([
      "−18.6%",
      "median +9.0%",
      "×6 identical",
    ]);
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
