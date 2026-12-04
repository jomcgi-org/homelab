import { fireEvent, render } from "@testing-library/react";
import { useRef } from "react";
import { afterEach, expect, it, vi } from "vitest";
import { moveOf, useMoves } from "./moves";

function Page({ pager = true }: { pager?: boolean }) {
  const root = useRef<HTMLDivElement>(null);
  useMoves(root);
  return (
    <div className="factory" ref={root}>
      <div className="trail">
        <a href="/factory">Factory</a>
        <a href="/factory/goals/home">Homelab</a>
        <span>HOME-2</span>
      </div>
      <input aria-label="Search" />
      <div className="factory-bar">
        <a href="/factory/work" data-testid="tab">
          Work
        </a>
      </div>
      <pre data-testid="wide" style={{ overflowX: "auto" }} />
      {pager && (
        <nav className="context pager">
          <a href="/factory/issues/HOME-1" rel="prev">
            Previous
          </a>
          <a href="/factory/issues/HOME-3" rel="next">
            Next
          </a>
        </nav>
      )}
    </div>
  );
}

/** The addresses the page followed, in order. */
function followed(container: HTMLElement) {
  const hrefs: string[] = [];
  container.addEventListener("click", (event) => {
    event.preventDefault();
    hrefs.push((event.target as HTMLAnchorElement).getAttribute("href")!);
  });
  return hrefs;
}

afterEach(() => vi.restoreAllMocks());

it("follows the pager with the arrow keys and the trail with Escape", () => {
  const { container } = render(<Page />);
  const hrefs = followed(container);
  fireEvent.keyDown(window, { key: "ArrowRight" });
  fireEvent.keyDown(window, { key: "ArrowLeft" });
  fireEvent.keyDown(window, { key: "Escape" });
  expect(hrefs).toEqual([
    "/factory/issues/HOME-3",
    "/factory/issues/HOME-1",
    "/factory/goals/home",
  ]);
});

it("leaves keys to fields, layers, shortcuts and pages without the link", () => {
  const { container, getByLabelText, getByTestId, rerender } = render(<Page />);
  const hrefs = followed(container);
  fireEvent.keyDown(getByLabelText("Search"), { key: "ArrowRight" });
  // The factory's tab strip moves between its own tabs with the arrows.
  fireEvent.keyDown(getByTestId("tab"), { key: "ArrowRight" });
  fireEvent.keyDown(window, { key: "ArrowRight", altKey: true });
  fireEvent.keyDown(window, { key: "ArrowRight", repeat: true });
  // A hover card or a menu closes on Escape and marks the event.
  const escape = new KeyboardEvent("keydown", {
    key: "Escape",
    cancelable: true,
  });
  escape.preventDefault();
  window.dispatchEvent(escape);
  rerender(<Page pager={false} />);
  fireEvent.keyDown(window, { key: "ArrowRight" });
  expect(hrefs).toEqual([]);
});

it("leaves sideways keys to a box that scrolls sideways", () => {
  const { container, getByTestId } = render(<Page />);
  const hrefs = followed(container);
  const wide = getByTestId("wide");
  vi.spyOn(wide, "scrollWidth", "get").mockReturnValue(900);
  vi.spyOn(wide, "clientWidth", "get").mockReturnValue(300);
  fireEvent.keyDown(wide, { key: "ArrowRight" });
  fireEvent.keyDown(wide, { key: "Escape" });
  expect(hrefs).toEqual(["/factory/goals/home"]);
});

it("turns a quick sideways swipe into the next or previous page", () => {
  const { container } = render(<Page />);
  const hrefs = followed(container);
  const root = container.querySelector(".factory")!;
  let now = 0;
  vi.spyOn(performance, "now").mockImplementation(() => now);
  const stroke = (from: [number, number], to: [number, number], ms = 200) => {
    fireEvent.touchStart(root, {
      touches: [{ clientX: from[0], clientY: from[1] }],
    });
    now += ms;
    fireEvent.touchEnd(root, {
      changedTouches: [{ clientX: to[0], clientY: to[1] }],
    });
  };
  stroke([300, 200], [150, 210]); // left: next
  stroke([150, 200], [300, 190]); // right: previous
  stroke([200, 100], [260, 400]); // mostly down: a scroll
  stroke([300, 200], [270, 200]); // too short
  stroke([300, 200], [100, 200], 2000); // too slow
  stroke([5, 200], [200, 200]); // from the edge: the browser's gesture
  // On a zoomed page a sideways stroke pans the view.
  vi.stubGlobal("visualViewport", { scale: 2 });
  stroke([300, 200], [150, 210]);
  vi.unstubAllGlobals();
  expect(hrefs).toEqual(["/factory/issues/HOME-3", "/factory/issues/HOME-1"]);
});

it("names the move a link makes", () => {
  const { container } = render(<Page />);
  const [factory, project] = container.querySelectorAll(".trail a");
  expect(moveOf(container.querySelector('[rel="next"]')!)).toBe("next");
  expect(moveOf(container.querySelector('[rel="prev"]')!)).toBe("prev");
  expect(moveOf(project!)).toBe("up");
  expect(moveOf(factory!)).toBe("up");
  const elsewhere = document.createElement("a");
  elsewhere.rel = "next";
  expect(moveOf(elsewhere)).toBeUndefined();
});
