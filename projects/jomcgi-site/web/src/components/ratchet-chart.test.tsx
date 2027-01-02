import { act, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { RatchetChart, nearest, type RatchetTrial } from "./RatchetChart";

const trials: RatchetTrial[] = [
  { value: 600, kept: true, label: "a cache", detail: "a cache" },
  { label: "conflict", detail: "rebase conflict" },
  { value: 500.4, label: "guard", detail: "wall-time guard" },
  { value: 400, kept: true, label: "a borrow", detail: "a `&str`" },
];
const show = () =>
  render(
    <RatchetChart
      metric="cycles per request"
      unit="cycles"
      baseline={1000}
      trials={trials}
      total="−60.0%"
      label="The path of the ratchet"
      run="/runs/one"
    />,
  ).container;
const drawings = (container: HTMLElement) => [
  ...container.querySelectorAll<SVGSVGElement>("svg.opt-art"),
];
const slider = () => screen.getByRole("slider", { name: "Trial" });
const key = (name: string, more = {}) =>
  fireEvent.keyDown(document.activeElement!, { key: name, ...more });
/** The box of the readout that the page shows. */
const readout = (container: HTMLElement) => {
  const shown = container.querySelectorAll(".opt-panel[data-shown]");
  expect(shown).toHaveLength(1);
  return shown[0]!.textContent;
};
/** The link of the readout, which stands beside the two buttons. */
const way = (container: HTMLElement) =>
  container.querySelector<HTMLAnchorElement>(".opt-evidence");

afterEach(() => window.history.replaceState(null, "", "/"));

describe("the drawing of a ratchet", () => {
  it("steps down only at a kept patch, on a scale from zero", () => {
    const [wide, narrow] = drawings(show());
    for (const svg of [wide!, narrow!]) {
      expect(svg.getAttribute("role")).toBe("img");
      expect(svg.getAttribute("aria-label")).toBe("The path of the ratchet");
      expect(svg.querySelectorAll('.opt-dot[data-role="focal"]')).toHaveLength(
        2,
      );
    }
    // Zero is at 310 and 1,000 is at 10. Five slots of 200 start at 40.
    expect(wide!.querySelector(".opt-axis")!.getAttribute("d")).toBe(
      "M40 310H1040",
    );
    expect(wide!.querySelector(".opt-step")!.getAttribute("d")).toBe(
      "M140 10H340V130H940V190H1040",
    );
  });

  it("keeps a measured value apart from the best value that stays", () => {
    const container = show();
    const [wide] = drawings(container);
    const hollow = wide!.querySelector('.opt-dot[data-role="hollow"]')!;
    // Trial 3 measured 500.4, and the line stays at 600 (130).
    expect(hollow.getAttribute("cx")).toBe("740");
    expect(hollow.getAttribute("cy")).toBe("159.9");
    // Its label has two lines in the middle of its own column of 200.
    const label = wide!.querySelector(".opt-t:has(> .opt-plain)")!;
    expect(label.textContent).toBe("500guard");
    for (const line of [label, label.firstElementChild!])
      expect(line.getAttribute("x")).toBe("740");
    expect(label.getAttribute("text-anchor")).toBe("middle");
    expect(label.hasAttribute("data-halo")).toBe(true);
    fireEvent.click(slider(), { clientX: 0 });
    act(() => slider().focus());
    key("End");
    key("ArrowLeft");
    expect(wide!.querySelector(".opt-held")!.getAttribute("d")).toBe(
      "M728 130h24",
    );
    expect(wide!.querySelector(".opt-ring")!.getAttribute("cy")).toBe("159.9");
    // The line of the trial leaves the room of its label free.
    expect(wide!.querySelector(".opt-cursor")!.getAttribute("d")).toBe(
      "M740 10V205.9M740 245.9V310",
    );
  });

  it("names each mark, and why each patch stopped", () => {
    const container = show();
    for (const words of [
      "best retained",
      "kept",
      "measured, rejected",
      "not measured",
    ])
      expect(container.querySelector(".opt-legend")!.textContent).toContain(
        words,
      );
    const [wide, narrow] = drawings(container);
    for (const words of ["a cache", "conflict", "a borrow", "1,000", "400"])
      expect(wide!.textContent, words).toContain(words);
    expect(narrow!.textContent).toContain("500 rejected");
  });

  it("finds the nearest trial, and never the baseline", () => {
    const frame = { width: 340, height: 1, left: 40, right: 340, top: 0 };
    const at = (x: number) => nearest({ ...frame, bottom: 1 }, 4, x);
    // Five slots of 60: trial 1 has its centre at 130 and trial 2 at 190.
    expect([0, 70, 159, 161, 190, 500].map(at)).toEqual([1, 1, 1, 2, 2, 4]);
  });
});

describe("the selection of a trial", () => {
  it("starts with the result of the run and no trial", () => {
    const container = show();
    expect(readout(container)).toMatch(/4 trials, 2 kept.*1,000.*400/s);
    expect(way(container)).toBeNull();
    expect(slider().getAttribute("aria-valuetext")).toBe("No trial selected");
    expect(
      screen
        .getByRole("button", { name: "Previous trial" })
        .getAttribute("aria-disabled"),
    ).toBe("true");
  });

  it("explains what a rejected trial measured and what stays", () => {
    window.history.replaceState(null, "", "/post#trial-3");
    const container = show();
    expect(readout(container)).toBe(
      "Trial 3 rejected: wall-time guard" +
        "Measured500 cycles (500.4)" +
        "Change16.6% below the previous best of 600" +
        "Best retained600, unchanged",
    );
    expect(way(container)!.getAttribute("href")).toBe("/runs/one#trial-3");
    expect(slider().getAttribute("aria-valuenow")).toBe("3");
    expect(slider().getAttribute("aria-valuetext")).toBe(
      "Trial 3, rejected: wall-time guard. Measured 500 cycles, 16.6% below the best before it, 600. Best retained: 600, unchanged.",
    );
  });

  it("steps with the keys, in one step of the history", () => {
    const container = show();
    const steps = window.history.length;
    act(() => slider().focus());
    key("ArrowRight");
    expect(readout(container)).toMatch(/^Trial 1 kept: a cache/);
    key("ArrowRight");
    expect(readout(container)).toMatch(/Measurednothing: no benchmark ran/);
    expect(window.location.hash).toBe("#trial-2");
    key("End");
    expect(readout(container)).toMatch(/^Trial 4 kept: a &str/);
    key("ArrowRight");
    expect(window.location.hash).toBe("#trial-4");
    key("Home");
    expect(window.location.hash).toBe("#trial-1");
    key("ArrowLeft");
    expect(window.location.hash).toBe("#trial-1");
    key("Escape");
    expect(window.location.hash).toBe("");
    expect(readout(container)).toMatch(/^4 trials/);
    expect(window.history.length).toBe(steps);
  });

  it("leaves each other key and each pair to the browser", () => {
    show();
    act(() => slider().focus());
    // A handler that takes a key cancels it, and then fireEvent gives false.
    for (const name of ["ArrowDown", "ArrowUp", "PageDown", " ", "Tab"])
      expect(key(name), name).toBe(true);
    expect(key("ArrowLeft", { altKey: true })).toBe(true);
    expect(key("ArrowRight", { metaKey: true })).toBe(true);
    expect(key("Enter")).toBe(true);
    expect(key("Escape")).toBe(true);
    expect(window.location.hash).toBe("");
    expect(key("ArrowRight")).toBe(false);
  });

  it("opens the trial in the run with Enter", () => {
    const container = show();
    act(() => slider().focus());
    key("End");
    const opened = vi.fn((event: Event) => event.preventDefault());
    way(container)!.addEventListener("click", opened);
    key("Enter");
    expect(opened).toHaveBeenCalledTimes(1);
    expect(way(container)!.getAttribute("href")).toBe("/runs/one#trial-4");
  });

  it("previews under a mouse, and a press keeps the trial", () => {
    const container = show();
    slider().getBoundingClientRect = () => new DOMRect(0, 0, 340, 254);
    // The narrow drawing shows, because no drawing has a box here. Its five
    // slots of 58.8 start at 40.
    fireEvent.pointerMove(slider(), { clientX: 245, pointerType: "mouse" });
    expect(readout(container)).toMatch(/^Trial 3/);
    expect(window.location.hash).toBe("");
    fireEvent.pointerLeave(slider());
    expect(readout(container)).toMatch(/^4 trials/);
    // A finger that moves scrolls the page, and selects nothing.
    fireEvent.pointerMove(slider(), { clientX: 245, pointerType: "touch" });
    expect(readout(container)).toMatch(/^4 trials/);
    fireEvent.click(slider(), { clientX: 245 });
    expect(readout(container)).toMatch(/^Trial 3/);
    expect(window.location.hash).toBe("#trial-3");
  });

  it("keeps the buttons, the list and the chart on one trial", () => {
    const container = show();
    fireEvent.click(screen.getByRole("button", { name: "Next trial" }));
    fireEvent.click(screen.getByRole("button", { name: "Next trial" }));
    const list = container.querySelector<HTMLElement>(".opt-key")!;
    const rows = within(list).getAllByRole("button", { hidden: true });
    const pressed = () => rows.map((row) => row.getAttribute("aria-pressed"));
    expect(pressed()).toEqual(["false", "true", "false", "false"]);
    expect(
      container.querySelector(".opt-side > [role=status]")!.textContent,
    ).toMatch(/^Trial 2, reject/);
    fireEvent.click(rows[2]!);
    expect(readout(container)).toMatch(/^Trial 3/);
    expect(slider().getAttribute("aria-valuenow")).toBe("3");
    fireEvent.click(screen.getByRole("button", { name: "Previous trial" }));
    expect(pressed()).toEqual(["false", "true", "false", "false"]);
    expect(
      [...list.querySelectorAll("a")].map((link) => link.getAttribute("href")),
    ).toEqual([1, 2, 3, 4].map((number) => `/runs/one#trial-${number}`));
  });

  it("gives the focus to the chart when Escape takes the link away", () => {
    const container = show();
    act(() => slider().focus());
    key("End");
    act(() => way(container)!.focus());
    key("Escape");
    expect(way(container)).toBeNull();
    expect(document.activeElement).toBe(slider());
  });

  it("keeps the place of the reader in the state of the page", async () => {
    window.history.replaceState({ other: 1 }, "", "/post");
    const container = show();
    act(() => slider().focus());
    key("End");
    const link = way(container)!;
    link.addEventListener("click", (event) => event.preventDefault());
    vi.spyOn(window, "scrollY", "get").mockReturnValue(491.4);
    fireEvent.click(link);
    expect(window.history.state).toEqual({
      other: 1,
      ratchetPlace: { y: 491, open: false },
    });
    expect(window.location.hash).toBe("#trial-4");
    vi.restoreAllMocks();
  });

  it("returns to that place again when the page has its last height", async () => {
    const scrollTo = vi.spyOn(window, "scrollTo").mockReturnValue();
    window.history.replaceState(
      { ratchetPlace: { y: 491, open: false } },
      "",
      "/post#trial-4",
    );
    show();
    const there = [{ top: 491, behavior: "instant" }];
    expect(scrollTo.mock.calls).toEqual([there]);
    await vi.waitFor(() => expect(scrollTo.mock.calls).toEqual([there, there]));
    vi.restoreAllMocks();
  });

  it("does not take the page back from a reader who moves it", async () => {
    const scrollTo = vi.spyOn(window, "scrollTo").mockReturnValue();
    window.history.replaceState(
      { ratchetPlace: { y: 491, open: false } },
      "",
      "/post#trial-4",
    );
    show();
    fireEvent.wheel(window);
    await new Promise((done) => setTimeout(done, 20));
    expect(scrollTo).toHaveBeenCalledTimes(1);
    vi.restoreAllMocks();
  });

  it("finds the open list and the trial again after Back", () => {
    window.history.replaceState(
      { ratchetPlace: { y: 640, open: true } },
      "",
      "/post#trial-4",
    );
    const container = show();
    expect(readout(container)).toMatch(/^Trial 4/);
    expect(container.querySelector("details")!.open).toBe(true);
    // An address of a trial that the run does not have selects nothing.
    window.history.replaceState(null, "", "/post#trial-9");
    act(() => void window.dispatchEvent(new HashChangeEvent("hashchange")));
    expect(readout(container)).toMatch(/^Trial 4/);
  });

  it("has one box for each trial in the HTML, so no script is needed", () => {
    const container = show();
    expect(container.querySelectorAll(".opt-panel")).toHaveLength(5);
    expect(container.querySelectorAll("[style]")).toHaveLength(0);
  });
});
