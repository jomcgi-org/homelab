import { readFileSync } from "node:fs";
import { act } from "react";
import { hydrateRoot } from "react-dom/client";
import { describe, expect, it } from "vitest";
import { PAGES } from "./pages";
import { MARK, render } from "./prerender";
import { Root } from "./root";
import { HOME_KEYS, sectionHref } from "./home-data";
import { SECTIONS, hrefFor } from "./sections";

describe.each(Object.entries(PAGES))("%s", (entry, Page) => {
  it("has one marker for build.mjs to fill", () => {
    expect(readFileSync(entry, "utf8").split(MARK)).toHaveLength(2);
  });

  it("renders its heading and every nav link before any script runs", () => {
    const container = document.createElement("div");
    container.innerHTML = render(entry);
    expect(container.querySelectorAll("h1")).toHaveLength(1);
    const nav = container.querySelector('nav[aria-label="Site"]')!;
    const hrefs = (selector: string) =>
      [...nav.querySelectorAll(selector)].map((a) => a.getAttribute("href"));
    const expected = SECTIONS.filter(
      (section) => section.live && section.listed !== false,
    ).map(hrefFor);
    // The home page has no header. Its nav has a row for each section, and the
    // blog has its link beside the posts.
    if (entry === "index.html") {
      expect(container.querySelector(".site-header")).toBeNull();
      const rows = HOME_KEYS.map((key) => sectionHref(key.section));
      expect(hrefs("a")).toEqual(rows);
      expect([...rows, sectionHref("Blog")].sort()).toEqual(expected.sort());
      expect(container.querySelector('a[href="/blog"]')).not.toBeNull();
      return;
    }
    // The wide row and the phone's one Menu each hold every link.
    expect(hrefs(".site-wide a")).toEqual(expected);
    expect(hrefs(".site-menu-all a")).toEqual(expected);
  });

  it("hydrates the rendered HTML without a mismatch", async () => {
    const container = document.createElement("div");
    container.innerHTML = render(entry);
    document.body.append(container);
    const errors: unknown[] = [];
    let root: ReturnType<typeof hydrateRoot>;
    await act(async () => {
      root = hydrateRoot(
        container,
        <Root>
          <Page />
        </Root>,
        { onRecoverableError: (error) => errors.push(error) },
      );
    });
    try {
      expect(errors).toEqual([]);
    } finally {
      await act(async () => root.unmount());
      container.remove();
    }
  });
});

describe("prerendered", () => {
  it("accepts a filled root and rejects an empty one or a leftover marker", async () => {
    const { prerendered } = await import("../prerendered.mjs");
    expect(prerendered('<div id="root"><div class="site"></div></div>')).toBe(
      true,
    );
    expect(
      prerendered('<div id="root"><img src="/src/assets/portrait.png"></div>'),
    ).toBe(false);
    expect(
      prerendered(
        '<div id="root"><link rel="preload" href="/src/assets/portrait.png"></div>',
      ),
    ).toBe(false);
    expect(
      prerendered('<div id="root"><img src="/assets/portrait-hash.png"></div>'),
    ).toBe(true);
    expect(prerendered('<div id="root"></div>')).toBe(false);
    expect(prerendered('<div id="root"><!--ssr--></div>')).toBe(false);
  });
});
