import { readFileSync } from "node:fs";
import { act } from "react";
import {
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import axe from "axe-core";
import { describe, expect, it, vi } from "vitest";
import type { PostSummary } from "./blog-types";
const manifest: (PostSummary & { content: string })[] = JSON.parse(
  readFileSync("hub/src/lib/public/posts/posts-manifest.json", "utf8"),
);
import { atom } from "../machine-readable.mjs";
import { BlogIndex, BlogPage } from "./blog-page";
import { BlogPost } from "./blog-post";
import { RETIRED_PROJECTS, filterTags, formatDate } from "./blog-shared";
import { retiredTags } from "../site-inputs.mjs";
import { BlogEmbed, type EmbedKind } from "./blog-embed";
import { PAGES } from "./pages";
import { render as prerender } from "./prerender";
import { Root } from "./root";

const page = (element: React.ReactNode) => render(<Root>{element}</Root>);

describe("blog content contract", () => {
  it("registers every manifest slug and pre-renders its title and sections", () => {
    for (const post of manifest) {
      const entry = `blog/${post.slug}.html`;
      expect(PAGES[entry], post.slug).toBeDefined();
      const container = document.createElement("div");
      container.innerHTML = prerender(entry);
      expect(container.querySelector("h1")!.textContent).toBe(post.title);
      expect(container.textContent).toContain(post.summary);
      for (const tag of post.tags)
        expect(
          container.querySelector(`a[href="/blog?tag=${tag}"]`),
        ).toBeTruthy();
      const headings = [...container.querySelectorAll("h2, h3")].map(
        (h) => h.textContent,
      );
      for (const [, heading] of post.content.matchAll(/^#{2,3} (.+)$/gm))
        expect(headings).toContain(heading);
      expect(container.querySelector("[style]")).toBeNull();
      expect(
        container.querySelector(".blog-prose")!.textContent!.length,
      ).toBeGreaterThan(300);
      for (const link of container.querySelectorAll(
        'nav[aria-label="Sections"] a',
      ))
        expect(
          container.querySelector(
            `[id="${link.getAttribute("href")!.slice(1)}"]`,
          ),
        ).toBeTruthy();
    }
  });

  it("keeps the live preview tags on the index and every post", () => {
    for (const post of [
      { slug: "", title: "Blog", summary: "Technical posts by Joe McGinley." },
      ...manifest,
    ]) {
      const path = `blog${post.slug ? `/${post.slug}` : ""}`;
      const doc = new DOMParser().parseFromString(
        readFileSync(`${path}.html`, "utf8"),
        "text/html",
      );
      expect(
        doc.head
          .querySelector('link[rel="alternate"][type="application/atom+xml"]')
          ?.getAttribute("href"),
      ).toBe("/blog/atom.xml");
      const title = `${post.title} · jomcgi.dev`;
      expect(doc.title.replace(/\s+/g, " ").trim()).toBe(title);
      expect(
        doc.querySelector('link[rel="canonical"]')!.getAttribute("href"),
      ).toBe(`https://jomcgi.dev/${path}`);
      for (const [name, value] of Object.entries({
        description: post.summary,
        "og:type": post.slug ? "article" : "website",
        "og:site_name": "Joe McGinley",
        "og:title": title,
        "og:description": post.summary,
        "og:url": `https://jomcgi.dev/${path}`,
        "twitter:card": "summary",
        "twitter:title": title,
        "twitter:description": post.summary,
      }))
        expect(
          doc
            .querySelector(
              `meta[${name.startsWith("og:") ? "property" : "name"}="${name}"]`,
            )!
            .getAttribute("content"),
        ).toBe(value);
    }
  });

  it("includes every original static figure without JavaScript or inline styles", () => {
    const container = document.createElement("div");
    container.innerHTML = prerender("blog/125b-on-a-4090.html");
    expect(container.querySelectorAll("figure.ix")).toHaveLength(9);
    const normalizedText = container.textContent!.replace(/\s+/g, " ");
    for (const text of [
      "134.26 GB",
      "VRAM 24 GB",
      "1,969 records",
      "All at once",
      "92–95% kept",
      "KL 0.10–0.13",
      "0.64 s",
      "Total, 8 streams",
      "179.4–192.7 tok/s",
    ])
      expect(normalizedText).toContain(text);
    expect(container.querySelectorAll(".ix-slot")).toHaveLength(0);
    expect(container.querySelectorAll(".fig-art svg")).toHaveLength(1);
  });
});

const rows = () =>
  within(screen.getByRole("list", { name: "Blog posts" })).getAllByRole(
    "listitem",
  );
const filter = () =>
  screen.queryByRole("navigation", { name: "Filter by tag" });
const list = (count: number, tagsOf: (i: number) => string[]) =>
  Array.from({ length: count }, (_, i) => ({
    slug: `post-${i}`,
    title: `Post ${i}`,
    summary: `Summary ${i}`,
    date: `2026-01-${String(count - i).padStart(2, "0")}`,
    tags: tagsOf(i),
  }));
/** Each tag has four posts of the twelve. */
const twelve = list(12, (i) => ["all", ["alpha", "beta", "gamma"][i % 3]!]);

describe("the index", () => {
  it("is a list of rows, the newest first, and each row is a link", () => {
    window.history.replaceState(null, "", "/blog");
    page(<BlogPage />);
    expect(screen.getByRole("heading", { level: 1 }).textContent).toBe("Blog");
    const newest = [...manifest].sort((a, b) => b.date.localeCompare(a.date));
    expect(rows()).toHaveLength(manifest.length);
    rows().forEach((row, i) => {
      const post = newest[i]!;
      const links = within(row).getAllByRole("link");
      expect(links).toHaveLength(1);
      expect(links[0]!.getAttribute("href")).toBe(`/blog/${post.slug}`);
      expect(links[0]!.querySelector("time")!.dateTime).toBe(post.date);
      for (const words of [formatDate(post.date), post.title, post.summary])
        expect(links[0]!.textContent).toContain(words);
    });
  });

  it("says that nothing is published only for a blog with no post", () => {
    window.history.replaceState(null, "", "/blog?tag=tla");
    page(<BlogIndex posts={[]} />);
    expect(screen.getByText("Nothing published yet.")).toBeTruthy();
    expect(screen.queryByText("No post has this tag")).toBeNull();
    window.history.replaceState(null, "", "/blog");
  });
});

describe("tag filter", () => {
  it("shows when three tags each divide the list", () => {
    // The tag of each post divides nothing.
    expect(filterTags(twelve)).toEqual([
      ["all", 12],
      ["alpha", 4],
      ["beta", 4],
      ["gamma", 4],
    ]);
    expect(filterTags(manifest)).toEqual([]);
    // Two tags, and a third one with one post.
    expect(
      filterTags(list(12, (i) => [i === 0 ? "one" : i % 2 ? "alpha" : "beta"])),
    ).toEqual([]);
    // Three tags that each post has.
    expect(filterTags(list(12, () => ["alpha", "beta", "gamma"]))).toEqual([]);
    expect(filterTags([])).toEqual([]);
  });

  it("does not show for the posts of today", () => {
    window.history.replaceState(null, "", "/blog?tag=homelab");
    page(<BlogPage />);
    expect(filter()).toBeNull();
    window.history.replaceState(null, "", "/blog");
  });

  it("filters twelve posts, marks the tag and follows the history", () => {
    window.history.replaceState(null, "", "/blog");
    page(<BlogIndex posts={twelve} />);
    const chips = within(filter()!);
    expect(chips.getAllByRole("link").map((a) => a.textContent)).toEqual([
      "All (12)",
      "all (12)",
      "alpha (4)",
      "beta (4)",
      "gamma (4)",
    ]);
    const current = () =>
      chips
        .getAllByRole("link")
        .filter((a) => a.getAttribute("aria-current") === "page")
        .map((a) => a.textContent);
    expect(current()).toEqual(["All (12)"]);
    fireEvent.click(chips.getByRole("link", { name: "beta (4)" }));
    expect(window.location.search).toBe("?tag=beta");
    expect(current()).toEqual(["beta (4)"]);
    expect(rows().map((row) => row.querySelector("a")!.pathname)).toEqual([
      "/blog/post-1",
      "/blog/post-4",
      "/blog/post-7",
      "/blog/post-10",
    ]);
    window.history.replaceState(null, "", "/blog");
    fireEvent.popState(window);
    expect(rows()).toHaveLength(12);
    expect(current()).toEqual(["All (12)"]);
  });

  it("reads ?tag= after hydration, filters and follows browser history", () => {
    window.history.replaceState(null, "", "/blog?tag=tla");
    page(<BlogPage />);
    expect(rows()).toHaveLength(1);
    expect(rows()[0]!.textContent).toContain("Formal verification at home");
    expect(screen.getByText("Posts with the tag tla")).toBeTruthy();
    window.history.replaceState(null, "", "/blog?tag=inference");
    fireEvent.popState(window);
    expect(rows()).toHaveLength(1);
    expect(rows()[0]!.textContent).toContain("How to serve 134 GB");
    expect(screen.getByText("Posts with the tag inference")).toBeTruthy();
    const before = window.history.length;
    fireEvent.click(screen.getByRole("link", { name: "All posts" }));
    expect(window.location.pathname + window.location.search).toBe("/blog");
    expect(window.history.length).toBe(before + 1);
    expect(rows()).toHaveLength(manifest.length);
    expect(screen.queryByRole("link", { name: "All posts" })).toBeNull();
    window.history.replaceState(null, "", "/blog?tag=tla");
    fireEvent.popState(window);
    expect(rows()).toHaveLength(1);
    window.history.replaceState(null, "", "/blog");
  });

  it("ignores malformed tags and says that no post has an unknown one", () => {
    window.history.replaceState(null, "", "/blog?tag=%3Cbad%3E");
    page(<BlogPage />);
    expect(rows()).toHaveLength(manifest.length);
    expect(screen.queryByText(/^Posts with the tag/)).toBeNull();
    window.history.replaceState(null, "", "/blog?tag=unknown");
    fireEvent.popState(window);
    expect(screen.getByText("No post has this tag")).toBeTruthy();
    expect(screen.queryByRole("list", { name: "Blog posts" })).toBeNull();
    expect(screen.queryByText("Nothing published yet.")).toBeNull();
    fireEvent.click(screen.getByRole("link", { name: "All posts" }));
    expect(rows()).toHaveLength(manifest.length);
    window.history.replaceState(null, "", "/blog");
  });
});

describe("replay intent", () => {
  it("keeps landmarks distinct when both inference demos are loaded", async () => {
    const { container } = page(
      <>
        <BlogEmbed kind="research" label="Research" />
        <BlogEmbed kind="coding" label="Coding" />
      </>,
    );
    fireEvent.click(screen.getByRole("button", { name: "Load Research" }));
    fireEvent.click(screen.getByRole("button", { name: "Load Coding" }));
    await waitFor(() => expect(screen.getAllByRole("slider")).toHaveLength(2), {
      timeout: 10000,
    });
    const { tick } = await import("svelte");
    await act(async () => {
      for (const slider of screen.getAllByRole("slider") as HTMLInputElement[])
        fireEvent.input(slider, { target: { value: slider.max } });
      await tick();
    });
    const result = await axe.run(container, {
      rules: { "color-contrast": { enabled: false } },
    });
    expect(result.violations.map((v) => v.id)).toEqual([]);
  }, 20000);
  it("does not load until activation, disposes on unmount and offers retry", async () => {
    const dispose = vi.fn();
    const loader = vi
      .fn()
      .mockRejectedValueOnce(new Error("offline"))
      .mockResolvedValue(dispose);
    const view = page(
      <BlogEmbed kind="coding" label="Coding demo" loader={loader} />,
    );
    expect(loader).not.toHaveBeenCalled();
    fireEvent.focus(screen.getByRole("button"));
    fireEvent.mouseOver(screen.getByRole("button"));
    expect(loader).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button"));
    await screen.findByRole("alert");
    fireEvent.click(screen.getByRole("button", { name: "Retry Coding demo" }));
    await waitFor(() => expect(screen.queryByRole("button")).toBeNull());
    expect(loader).toHaveBeenCalledTimes(2);
    view.unmount();
    expect(dispose).toHaveBeenCalledOnce();
  });

  it.each(["conformance", "research", "coding"] as EmbedKind[])(
    "%s plays, scrubs and remains accessible",
    async (kind) => {
      const { container } = page(<BlogEmbed kind={kind} label={kind} />);
      fireEvent.click(screen.getByRole("button", { name: `Load ${kind}` }));
      const slider = (await screen.findByRole(
        "slider",
        {},
        { timeout: 10000 },
      )) as HTMLInputElement;
      const { tick } = await import("svelte");
      await act(async () => {
        fireEvent.click(screen.getByRole("button", { name: /^Play$/ }));
        await tick();
      });
      expect(screen.getByRole("button", { name: "Pause" })).toBeTruthy();
      await act(async () => {
        fireEvent.input(slider, { target: { value: slider.max } });
        await tick();
      });
      expect(screen.getByRole("button", { name: "Replay" })).toBeTruthy();
      if (kind === "conformance") {
        expect(
          container.querySelectorAll('.cell[data-verdict="pass"]'),
        ).toHaveLength(6);
        await act(async () => {
          fireEvent.click(
            screen.getByRole("button", { name: /No destroy before confirm/ }),
          );
          await tick();
        });
        expect(container.querySelector(".post-why")!.textContent).toContain(
          "after the node confirmed",
        );
      } else if (kind === "research") {
        const node = container.querySelector<HTMLButtonElement>(".graph-node")!;
        expect(node).toBeTruthy();
        await act(async () => {
          fireEvent.click(node);
          await tick();
        });
        expect(node.getAttribute("aria-pressed")).toBe("true");
      } else {
        expect(container.querySelector("figure.trace")).toBeTruthy();
      }
      expect(container.querySelector("[style]")).toBeNull();
      const result = await axe.run(container, {
        rules: { "color-contrast": { enabled: false } },
      });
      expect(
        result.violations.map((v) => ({
          id: v.id,
          nodes: v.nodes.map((n) => n.target),
        })),
      ).toEqual([]);
    },
    20000,
  );
});

describe("retired projects", () => {
  it("says on a post that its project was retired", () => {
    const { container } = page(
      <BlogPost
        post={{
          slug: "old",
          title: "Old",
          summary: "s",
          date: "2026-10-02",
          tags: ["embervm", "tla"],
          toc: [],
          html: "<p>body</p>",
        }}
      />,
    );
    expect(container.querySelector(".blog-note")?.textContent).toMatch(
      /^EmberVM was retired in November 2026/,
    );
  });

  it("keeps the home page and the post notice on the same retired tags", () => {
    expect(Object.keys(RETIRED_PROJECTS)).toEqual(retiredTags);
  });
});

it("publishes summaries in date order and excludes unpublished posts", () => {
  const extra = {
    ...manifest[0],
    slug: "xml",
    title: "A & B",
    summary: "<example>",
    date: "2030-01-01",
  };
  const published = [...manifest, extra];
  const feed = atom([
    ...published,
    { ...extra, slug: "draft", published: false },
  ]);
  const doc = new DOMParser().parseFromString(feed, "application/xml");
  expect(doc.querySelector("parsererror")).toBeNull();
  const entries = [...doc.querySelectorAll("entry")];
  expect(entries).toHaveLength(published.length);
  published
    .sort(
      (a, b) => b.date.localeCompare(a.date) || a.slug.localeCompare(b.slug),
    )
    .forEach((post, i) => {
      const entry = entries[i];
      if (!entry) throw new Error(`Missing feed entry for ${post.slug}`);
      const url = `https://jomcgi.dev/blog/${post.slug}`;
      expect(entry.querySelector("id")?.textContent).toBe(url);
      expect(entry.querySelector("link")?.getAttribute("href")).toBe(url);
      expect(entry.querySelector("updated")?.textContent).toBe(
        new Date(post.date).toISOString(),
      );
      expect(entry.querySelector("title")?.textContent).toBe(post.title);
      expect(entry.querySelector("summary")?.textContent).toBe(post.summary);
      expect(entry.querySelector("content")).toBeNull();
    });
});
