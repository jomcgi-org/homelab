/**
 * Test entry for screens: mounts the real app at a path against the fixture
 * backend. Query by role and name, as a player or a screen reader would.
 */
import { fireEvent, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";
import { afterEach } from "vitest";
import { App } from "../App";
import { createQueryClient, Providers } from "../app/Providers";
import {
  installBackend,
  type Backend,
  type OtherRoutes,
  type Routes,
} from "./backend";

let current: Backend | undefined;
afterEach(() => {
  current?.restore();
  current = undefined;
});

export function openApp(routes: Routes, path = "/", other: OtherRoutes = {}) {
  current = installBackend(routes, other);
  const client = createQueryClient();
  render(
    <MemoryRouter initialEntries={[path]}>
      <Providers client={client}>
        <App />
      </Providers>
    </MemoryRouter>,
  );
  return { user: userEvent.setup(), backend: current, client };
}

/** A toast renders its text twice: once visibly, once for screen readers. */
export async function findToast(text: string) {
  const [first] = await screen.findAllByText(text);
  return first!;
}

/**
 * Picks an option in a Selector or Typeahead. The listbox stays in the DOM
 * while closed, so the option is looked up inside the one this control owns.
 * Pointer events are sent directly: the menu commits on pointer-up, which the
 * test DOM does not synthesise from a click.
 */
export async function chooseOption(
  scope: HTMLElement,
  control: string,
  option: string,
) {
  const combobox = within(scope).getByRole("combobox", { name: control });
  fireEvent.click(combobox);
  const listbox = document.getElementById(
    combobox.getAttribute("aria-controls") ?? "",
  );
  const target = within(listbox ?? document.body).getByRole("option", {
    name: option,
  });
  fireEvent.pointerDown(target);
  fireEvent.mouseDown(target);
  fireEvent.pointerUp(target);
  fireEvent.mouseUp(target);
  fireEvent.click(target);
}

/**
 * Picks an option in a Selector with `hasSearch`. Its trigger is a button,
 * and the search box takes the combobox role, so the listbox is found by the
 * Selector's label instead.
 */
export async function chooseSearchableOption(control: string, option: string) {
  fireEvent.click(
    await screen.findByRole("button", { name: new RegExp(control) }),
  );
  const listbox = await screen.findByRole("listbox", { name: control });
  const target = await within(listbox).findByRole("option", {
    name: new RegExp(option),
  });
  fireEvent.pointerDown(target);
  fireEvent.mouseDown(target);
  fireEvent.pointerUp(target);
  fireEvent.mouseUp(target);
  fireEvent.click(target);
}
