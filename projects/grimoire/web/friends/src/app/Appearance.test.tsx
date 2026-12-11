import { act, render } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { chooseOption } from "../test/app";
import { AppearanceProvider } from "./Appearance";
import { Page } from "./Page";

function mount() {
  return render(
    <AppearanceProvider>
      <Page title="Grimoire" showFeedback={false}>
        {null}
      </Page>
    </AppearanceProvider>,
  );
}

const choose = (value: string) =>
  chooseOption(document.body, "Appearance", value);
const theme = () => document.documentElement.dataset.theme;

afterEach(() => {
  vi.restoreAllMocks();
  window.localStorage.clear();
});

it("follows system changes, persists overrides and resumes System", async () => {
  const media = Object.assign(new EventTarget(), { matches: true });
  const original = window.matchMedia.bind(window);
  vi.spyOn(window, "matchMedia").mockImplementation((query) =>
    query === "(prefers-color-scheme: dark)"
      ? (media as MediaQueryList)
      : original(query),
  );
  function system(dark: boolean) {
    act(() => {
      media.matches = dark;
      media.dispatchEvent(new Event("change"));
    });
  }
  const view = mount();
  expect(theme()).toBe("dark");
  system(false);
  expect(theme()).toBe("light");
  await choose("Dark");
  system(true);
  system(false);
  expect(theme()).toBe("dark");
  view.unmount();
  mount();
  expect(theme()).toBe("dark");
  await choose("Light");
  system(true);
  expect(theme()).toBe("light");
  await choose("System");
  expect(theme()).toBe("dark");
});

it("keeps the control usable when storage access throws", async () => {
  vi.spyOn(window, "localStorage", "get").mockImplementation(() => {
    throw new Error("Storage disabled");
  });
  mount();
  await choose("Dark");
  expect(theme()).toBe("dark");
  await choose("Light");
  expect(theme()).toBe("light");
});
