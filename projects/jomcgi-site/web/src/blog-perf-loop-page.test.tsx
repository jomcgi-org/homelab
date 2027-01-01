import post from "virtual:blog/perf-loop";
import { render, screen, within } from "@testing-library/react";
import axe from "axe-core";
import { describe, expect, it } from "vitest";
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

describe("the performance loop", () => {
  it("keeps the Markdown in order and puts each static figure under its heading", () => {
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
    expect(figures).toHaveLength(3);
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

  it("shows all nine Envoy Cachegrind trials at once with no stepper buttons", () => {
    page();
    const figure = within(screen.getAllByRole("figure")[0]!);
    expect(figure.queryAllByRole("button")).toHaveLength(0);
    expect(
      figure.getByRole("link", { name: "PR #11294" }).getAttribute("href"),
    ).toBe("https://github.com/jomcgi-org/homelab/pull/11294");
    const plot = figure.getByRole("img").getAttribute("aria-label");
    expect(plot).toContain("Baseline 71474.9.");
    expect(plot).toContain("Trial 1, e1. Kept at 42913.1 cycles.");
    expect(plot).toContain(
      "Trial 4, e2. Wall time regressed at 37344.2 cycles.",
    );
    expect(plot).toContain("Trial 7, e2. Kept at 32501.9 cycles.");
    expect(plot).toContain("Trial 9, e1. Failed Gate 1.");
    expect(plot).toContain("Final best 30443.3.");
    expect(figure.getAllByRole("listitem")).toHaveLength(9);
    expect(figure.getByText(/fast_path_ns/)).toBeTruthy();
    expect(figure.getByText(/conformance/)).toBeTruthy();
  });

  it("shows offline and live model replay evaluators side by side", () => {
    page();
    const evaluator = screen.getAllByRole("figure")[1]!;
    const images = within(evaluator).getAllByRole("img");
    expect(images).toHaveLength(2);
    expect(images[0]!.getAttribute("aria-label")).toMatch(
      /INVARIANTS\.yaml.*TLA\+/,
    );
    expect(images[1]!.getAttribute("aria-label")).toMatch(
      /\/var.*prompts\.json.*Image runner.*Broker settles/,
    );
    expect(evaluator.textContent).toContain("discord/render");
    expect(evaluator.textContent).toContain("reviewer/eval");
    expect(evaluator.textContent).toContain("14 PRs");
  });

  it("shows the loopback p99 pilot single-run dip alongside the three paired runs", async () => {
    const container = page();
    const loopback = screen.getAllByRole("figure")[2]!;
    const label = within(loopback).getByRole("img").getAttribute("aria-label");
    expect(label).toContain("Trial 4: baseline 4854, patch 3951");
    expect(label).toMatch(/5458.*5043.*4842.*5279.*5003.*5641/);
    expect(within(loopback).getByText("−18.6%")).toBeTruthy();
    expect(within(loopback).getByText("+9.0%")).toBeTruthy();
    const results = await axe.run(container, {
      rules: { "color-contrast": { enabled: false } },
    });
    expect(results.violations.map((v) => v.id)).toEqual([]);
  });
});
