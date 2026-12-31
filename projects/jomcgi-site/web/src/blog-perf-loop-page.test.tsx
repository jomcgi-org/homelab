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

  it("confirms trial 4 against the original in each pair and stops at the plateau", () => {
    const body = page();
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
    expect(figure.getByRole("heading").textContent).toMatch(
      /four patches pass Gate 1/,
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
    expect(figure.getByText(/median change was \+9.0%/)).toBeTruthy();
    next();
    expect(figure.getByRole("heading").textContent).toContain("0 PRs");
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
          vi.advanceTimersByTime(5500);
        });
      fireEvent.click(button("Play"));
      advance();
      fireEvent.click(button("Pause"));
      advance();
      expect(screen.getByText("Step 2 of 5")).toBeTruthy();
      fireEvent.click(button("Play"));
      fireEvent.click(mode("Cachegrind cycles"));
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

  it("keeps the individual Cachegrind measurements separate from the example branch", () => {
    page();
    next();
    fireEvent.click(mode("Cachegrind cycles"));
    const figure = within(screen.getAllByRole("figure")[0]!);
    expect(figure.getByText(/Example only/)).toBeTruthy();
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
    expect(figure.getByRole("img").getAttribute("aria-label")).toMatch(
      /branch.*ate-mesh.*wins.*rebases.*one PR/,
    );
    fireEvent.click(mode("Loopback p99"));
    expect(screen.queryByText(/Example only/)).toBeNull();
    expect(figure.getByText("Step 1 of 5")).toBeTruthy();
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
      /0 missed known bugs.*no decision.*separate turn.*0 added false blocks/,
    );
    fireEvent.click(mode("Cachegrind cycles"));
    next();
    const results = await axe.run(container, {
      rules: { "color-contrast": { enabled: false } },
    });
    expect(results.violations.map((v) => v.id)).toEqual([]);
    fireEvent.click(mode("Offline benchmarks"));
    expect(evaluator.textContent).not.toContain("prompts.json");
  });
});
