import { readFileSync } from "node:fs";
import { act, fireEvent, render, screen } from "@testing-library/react";
import axe from "axe-core";
import { describe, expect, it } from "vitest";
import {
  LifecycleDial,
  type DialControls,
  type DialLayout,
  type DialModel,
  type DialState,
} from "./LifecycleDial";

// Two stations, one with a model, and one inner pack. The model has a happy
// path of three steps and one counterexample that leaves at step 2.
const steps = (...names: string[]) => [
  { a: "Init" },
  ...names.map((a) => ({ a })),
];
const MODELS: DialModel[] = [
  {
    id: "queue",
    k: 0,
    g: "con",
    W: [{ steps: steps("Enqueue", "Check", "Merge") }],
    T: [{ div: 2, dr: 1, steps: steps("Enqueue", "Push", "Merge") }],
  },
  { id: "Pack", k: 1, g: "pack", W: [{ steps: steps("Lock") }], T: [] },
];
const LAYOUT: DialLayout = {
  stations: ["intake?", "queue"],
  infra: [],
  packs: ["Pack"],
  standsOn: { queue: ["Pack"] },
  place: { Pack: [0, 0.4] },
  labelSide: { Pack: [0, 1] },
  shortName: { Pack: "Pack" },
  ringName: {},
  mediumName: {},
};

function mount() {
  const controls: { current: DialControls | null } = { current: null };
  const seen: DialState[] = [];
  const view = render(
    <LifecycleDial
      models={MODELS}
      layout={LAYOUT}
      label="Test dial"
      controls={controls}
      onChange={(state) => seen.push(state)}
      foot={<button type="button">next</button>}
    />,
  );
  return { controls, seen, view, last: () => seen[seen.length - 1]! };
}

describe("LifecycleDial", () => {
  it("draws on one canvas and scrubs with a named slider", () => {
    const { last } = mount();
    expect(screen.getByRole("application").tagName).toBe("CANVAS");
    const slider = screen.getByRole("slider", { name: "Whole lifecycle" });
    expect(slider.getAttribute("aria-valuemax")).toBe("2");
    expect(last().selected).toBeNull();
  });

  it("moves the selection with the arrow keys and leaves with Escape", () => {
    const { last } = mount();
    const ring = screen.getByRole("application");
    fireEvent.keyDown(ring, { key: "ArrowRight" });
    expect(last()).toMatchObject({ selected: "intake", modelled: false });
    fireEvent.keyDown(ring, { key: "ArrowRight" });
    expect(last()).toMatchObject({
      selected: "queue",
      mode: "happy",
      steps: 3,
      // The arrow keys show a run at rest; Enter plays it.
      playing: false,
      atEnd: true,
    });
    fireEvent.keyDown(ring, { key: "ArrowRight" });
    expect(last().selected).toBe("Pack");
    fireEvent.keyDown(ring, { key: "Escape" });
    expect(last().selected).toBeNull();
  });

  it("names each step on the slider and steps with the keyboard", () => {
    const { controls, last } = mount();
    act(() => controls.current!.select("queue", "bug", 0, true));
    const slider = screen.getByRole("slider", {
      name: "Counterexample of queue",
    });
    expect(last()).toMatchObject({ mode: "bug", step: 3, steps: 3 });
    fireEvent.keyDown(slider, { key: "Home" });
    expect(slider.getAttribute("aria-valuetext")).toBe("step 0 of 3: Init");
    fireEvent.keyDown(slider, { key: "ArrowRight" });
    fireEvent.keyDown(slider, { key: "ArrowRight" });
    expect(slider.getAttribute("aria-valuetext")).toBe("step 2 of 3: Push");
    expect(last().step).toBe(2);
    fireEvent.keyDown(slider, { key: "End" });
    expect(last()).toMatchObject({ step: 3, atEnd: true });
  });

  it("keeps a station with no bug config on its happy path", () => {
    const { controls, last } = mount();
    act(() => controls.current!.select("Pack", "bug", 0, true));
    expect(last()).toMatchObject({ selected: "Pack", mode: "happy" });
    act(() => controls.current!.setCompare(true));
    expect(last().compare).toBe(false);
  });

  it("has no run to scrub while two runs are compared", () => {
    const { controls, last } = mount();
    act(() => controls.current!.select("queue", "bug", 0, true));
    act(() => controls.current!.setCompare(true));
    expect(last()).toMatchObject({ compare: true, hasRun: false });
    expect(screen.getByRole("slider").getAttribute("aria-disabled")).toBe(
      "true",
    );
  });

  it("sets only custom properties on its box, which the CSP allows", () => {
    const { view } = mount();
    const styled = [...view.container.querySelectorAll("[style]")].map(
      (element) => element.getAttribute("style")!,
    );
    for (const value of styled)
      expect(value.replace(/--lifecycle-dial-[a-z]+:\s*\d+px;?\s*/g, "")).toBe(
        "",
      );
  });

  it("has no axe violations", async () => {
    const { view } = mount();
    const results = await axe.run(view.container, {
      rules: { "color-contrast": { enabled: false } },
    });
    expect(results.violations.map((violation) => violation.id)).toEqual([]);
  });

  it("uses no page name in its class names", () => {
    const css = readFileSync("src/components/lifecycle-dial.css", "utf8");
    const classes = [...css.matchAll(/\.([a-z][a-z0-9-]*)/g)].map(
      (match) => match[1]!,
    );
    expect(
      classes.filter(
        (name) => !name.startsWith("lifecycle-dial") && name !== "is-hot",
      ),
    ).toEqual([]);
  });
});
