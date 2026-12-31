import { act } from "react";
import post from "virtual:blog/perf-loop";
import { fireEvent, render, screen, within } from "@testing-library/react";
import axe from "axe-core";
import { describe, expect, it, vi } from "vitest";
import { PostPerfLoopPage } from "./blog-perf-loop-page";
import { render as prerender } from "./prerender";
import { Root } from "./root";

function page() {
  return render(
    <Root>
      <PostPerfLoopPage />
    </Root>,
  ).container;
}

const button = (name: string | RegExp) => screen.getByRole("button", { name });
const mode = (name: string) => screen.getByRole("radio", { name });
const next = () => fireEvent.click(button("Next"));

describe("the performance loop", () => {
  it("keeps the Markdown in order and puts each figure under its heading", () => {
    const body = page().querySelector("#post-body")!;
    const source = document.createElement("div");
    source.innerHTML = post.html;
    const blocks = (root: Element, selector: string) =>
      [...root.querySelectorAll(selector)].map((block) => block.textContent);
    expect(blocks(body, ".blog-passage > *")).toEqual(
      blocks(source, ":scope > *"),
    );
    expect(prerender("blog/perf-loop.html")).not.toContain(" style=");
    const figures = screen.getAllByRole("figure");
    expect(figures).toHaveLength(2);
    for (const figure of figures) {
      expect(figure.getAttribute("aria-labelledby")).toBe(
        figure.previousElementSibling!.querySelector("h2")!.id,
      );
    }
    expect(
      screen
        .getByRole("link", { name: "Performance Prompts" })
        .getAttribute("href"),
    ).toContain("/2026-12-29/performance-prompts.html");
    expect(
      screen.getByRole("link", { name: "slides" }).getAttribute("href"),
    ).toContain("SREcon2026EU_PerformancePrompts.pdf");
  });

  it("replays both explorers in order and keeps only five of nine patches", () => {
    page();
    const figure = within(screen.getAllByRole("figure")[0]!);
    expect(mode("Cachegrind #11294").getAttribute("aria-checked")).toBe("true");
    expect(
      figure.getByRole("link", { name: "PR #11294" }).getAttribute("href"),
    ).toBe("https://github.com/jomcgi-org/homelab/pull/11294");
    const results = [
      ["e1", "Kept", 42913.1, 42913.1, "39.96"],
      ["e2", "Rebase conflict", null, 42913.1],
      ["e1", "Kept", 40188.5, 40188.5, "6.35"],
      ["e2", "Wall time regressed", 37344.2, 40188.5, "7.08"],
      ["e1", "Kept", 35292.8, 35292.8, "12.18"],
      ["e2", "Rebase conflict", null, 35292.8],
      ["e2", "Kept", 32501.9, 32501.9, "7.91"],
      ["e1", "Kept", 30443.3, 30443.3, "6.33"],
      ["e1", "Failed Gate 1", null, 30443.3],
    ] as const;
    results.forEach(([agent, result, measured, best, percent], i) => {
      if (i) next();
      const plot = figure.getByRole("img").getAttribute("aria-label");
      expect(plot).toContain("Baseline 71474.9.");
      expect(plot).toContain(
        `Trial ${i + 1}, ${agent}. ${result}${measured ? " at " + measured + " cycles" : ""}. Best so far ${best}.`,
      );
      if (percent)
        expect(figure.getByText(new RegExp("−" + percent + "%"))).toBeTruthy();
      if (i === 3) expect(figure.getByText("fast_path_ns")).toBeTruthy();
      if (i === 6)
        expect(figure.getByText(/built on top of trial 5/)).toBeTruthy();
    });
    expect(figure.getByText("conformance")).toBeTruthy();
    expect(button("Next").getAttribute("aria-disabled")).toBe("true");
    expect(figure.getByText("Trial 9 of 9")).toBeTruthy();
    fireEvent.click(mode("Loopback p99 pilot"));
    expect(figure.getByText("Step 1 of 5")).toBeTruthy();
  });

  it("confirms trial 4 against the original in each pair and stops at the plateau", () => {
    const body = page();
    fireEvent.click(mode("Loopback p99 pilot"));
    const figure = within(screen.getAllByRole("figure")[0]!);
    const readings = () => figure.getByRole("img").getAttribute("aria-label");
    expect(readings()).toMatch(/5198.*4854.*4505/);
    expect(button("Previous").getAttribute("aria-disabled")).toBe("true");
    expect(fireEvent.keyDown(body, { key: "ArrowRight" })).toBe(true);
    const play = button("Play");
    play.focus();
    expect(fireEvent.keyDown(play, { key: "ArrowRight", altKey: true })).toBe(
      true,
    );
    expect(fireEvent.keyDown(play, { key: "ArrowRight" })).toBe(false);
    expect(figure.getAllByRole("heading")[0]!.textContent).toMatch(
      /four patches passed Gate 1/,
    );
    for (const name of [
      "conformance",
      "loom",
      "envoy",
      "stream_cut",
      "everystate",
    ])
      expect(figure.getByText(name)).toBeTruthy();
    next();
    expect(readings()).toContain("baseline 4854, patch 3951");
    expect(figure.getByText("−18.6%")).toBeTruthy();
    next();
    expect(readings()).toMatch(/5458.*5043.*4842.*5279.*5003.*5641/);
    expect(figure.getByText(/9.0% slower at the median/)).toBeTruthy();
    next();
    expect(figure.getByText(/without opening a PR/)).toBeTruthy();
    expect(button("Next").getAttribute("aria-disabled")).toBe("true");
    fireEvent.keyDown(button("Replay"), { key: "ArrowLeft" });
    expect(figure.getByText("Step 4 of 5")).toBeTruthy();
  });

  it("pauses playback, resets on a mode change and replays only on request", () => {
    vi.useFakeTimers();
    try {
      page();
      const advance = () =>
        act(() => {
          vi.advanceTimersByTime(8500);
        });
      fireEvent.click(button("Play"));
      advance();
      fireEvent.click(button("Pause"));
      advance();
      expect(screen.getByText("Trial 2 of 9")).toBeTruthy();
      fireEvent.click(button("Play"));
      fireEvent.click(mode("Loopback p99 pilot"));
      advance();
      expect(screen.getByText("Step 1 of 5")).toBeTruthy();
      fireEvent.click(button("Play"));
      for (let i = 0; i < 5; i++) advance();
      expect(screen.getByText("Step 5 of 5")).toBeTruthy();
      fireEvent.click(button("Replay"));
      expect(screen.getByText("Step 1 of 5")).toBeTruthy();
      next();
      expect(button("Play")).toBeTruthy();
    } finally {
      vi.useRealTimers();
    }
  });

  it("keeps the individual Cachegrind measurements separate from the nine-trial run", () => {
    page();
    next();
    fireEvent.click(mode("Loopback p99 pilot"));
    const figure = within(screen.getAllByRole("figure")[0]!);
    expect(figure.getByText(/separate baseline/)).toBeTruthy();
    const measurements = figure.getByRole("group", {
      name: /Measured changes/,
    });
    const original = measurements.textContent;
    for (const [name, stats] of [
      [/Baseline.*152189.1.*6 runs/, "9126 to 9454 ns · 85.89 allocations"],
      [/Unused function.*152330.4.*\+0.09%/, "9146 ns · 85.89 allocations"],
      [/hex\(\).*139753.0.*−8.2%/, "8534 ns · 60.89 allocations"],
      [/Batched getrandom.*142552.1.*−6.3%/, "9252 ns · 85.89 allocations"],
    ] as const) {
      const bar = button(name);
      expect(bar.getAttribute("aria-label")).toBe(bar.textContent);
      fireEvent.click(bar);
      expect(bar.getAttribute("aria-pressed")).toBe("true");
      expect(figure.getByText(new RegExp(stats))).toBeTruthy();
      next();
      expect(measurements.textContent).toBe(original);
    }
    fireEvent.click(mode("Cachegrind #11294"));
    expect(screen.queryByText(/separate baseline/)).toBeNull();
    expect(figure.getByText("Trial 1 of 9")).toBeTruthy();
  });

  it("separates replay prompts from the answers and checks both alternate views with axe", async () => {
    const container = page();
    const evaluator = screen.getAllByRole("figure")[1]!;
    expect(evaluator.textContent).toMatch(
      /INVARIANTS.yaml.*TLA\+.*discord\/render.*egress-scan.*v2\/worker\/review.*same host/,
    );
    fireEvent.click(mode("Live model replay"));
    expect(
      within(evaluator).getByRole("img").getAttribute("aria-label"),
    ).toMatch(/\/var.*prompts.json.*Image runner.*Broker settles/);
    expect(evaluator.textContent).toContain("14 PRs");
    expect(evaluator.textContent).toMatch(
      /misses a known bug.*no decision.*separate turn.*blocks no extra good PRs/,
    );
    fireEvent.click(mode("Loopback p99 pilot"));
    next();
    const results = await axe.run(container, {
      rules: { "color-contrast": { enabled: false } },
    });
    expect(results.violations.map((v) => v.id)).toEqual([]);
    fireEvent.click(mode("Offline benchmarks"));
    expect(evaluator.textContent).not.toContain("prompts.json");
  });
});
