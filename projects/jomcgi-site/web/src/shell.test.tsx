import { fireEvent, render } from "@testing-library/react";
import { expect, it } from "vitest";
import { Shell } from "./Shell";

const menu = () => document.querySelector<HTMLDetailsElement>(".site-menu")!;

it("folds the long group into a menu that holds every link", () => {
  render(<Shell>page</Shell>);
  expect(menu().querySelector("summary")?.textContent).toBe("Apps");
  expect(menu().querySelectorAll("a").length).toBeGreaterThanOrEqual(3);
  // The other groups stay as plain links in the row.
  expect(
    [...document.querySelectorAll(".site-wide > a")].map((a) => a.textContent),
  ).toContain("Blog");
});

it("closes the open menu on Escape and on a press outside it", () => {
  render(<Shell>page</Shell>);
  menu().open = true;
  fireEvent.pointerDown(menu().querySelector("a")!);
  expect(menu().open).toBe(true);
  fireEvent.keyDown(document, { key: "Escape" });
  expect(menu().open).toBe(false);
  expect(document.activeElement).toBe(menu().querySelector("summary"));
  menu().open = true;
  fireEvent.pointerDown(document.body);
  expect(menu().open).toBe(false);
});

it("marks the link of the page you are on", () => {
  render(<Shell current="/cv">page</Shell>);
  const marked = document.querySelectorAll('[aria-current="page"]');
  // Once in the wide row and once in the phone's Menu.
  expect([...marked].map((link) => link.textContent)).toEqual(["CV", "CV"]);
  // No menu is marked when the page is not inside one.
  expect(menu().querySelector("summary")?.hasAttribute("data-current")).toBe(
    false,
  );
});

it("marks the menu that holds the current page", () => {
  render(<Shell current="/hikes">page</Shell>);
  expect(menu().querySelector("summary")?.hasAttribute("data-current")).toBe(
    true,
  );
  expect(menu().querySelector('[aria-current="page"]')?.textContent).toBe(
    "Hikes",
  );
});

it("gives a phone one Menu that holds every link", () => {
  render(<Shell current="/hikes">page</Shell>);
  const all = document.querySelector(".site-menu-all")!;
  expect(all.querySelector("summary")?.textContent).toBe("Menu");
  // The Menu holds every page, so it carries no mark of its own; the
  // current link inside it does.
  expect(all.querySelector("summary")?.hasAttribute("data-current")).toBe(
    false,
  );
  expect(all.querySelector('[aria-current="page"]')?.textContent).toBe("Hikes");
  const wide = [...document.querySelectorAll(".site-wide a")].map(
    (a) => a.textContent,
  );
  expect([...all.querySelectorAll("a")].map((a) => a.textContent)).toEqual(
    wide,
  );
});

it("leaves the header out of a page with a nav of its own", () => {
  const { container } = render(<Shell header={false}>page</Shell>);
  expect(container.querySelector("header, nav")).toBeNull();
  expect(container.querySelector(".site > main")?.textContent).toBe("page");
  // The marks that stop the style elements of Astryx stay.
  expect(container.querySelector("#astryx-layer-slide-rules")).not.toBeNull();
  expect(
    container.querySelector("[data-astryx-highlight-styles]"),
  ).not.toBeNull();
});
