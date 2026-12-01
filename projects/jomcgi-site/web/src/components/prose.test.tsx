import { render } from "@testing-library/react";
import { expect, it } from "vitest";
import { Prose, ProseLinksProvider, type ProseLinks } from "./Prose";

const site = "https://example.test/";
const links: ProseLinks = {
  allow: (address) => (address.startsWith(site) ? address : undefined),
  name: (href) => (href.startsWith(`${site}item/`) ? "item" : undefined),
  reference: {
    pattern: /\bREF-\d+\b/g,
    href: (word) => (word === "REF-1" ? "/ref/1" : undefined),
  },
};
const anchors = (container: HTMLElement) =>
  [...container.querySelectorAll("a")].map((a) => [
    a.textContent,
    a.getAttribute("href"),
  ]);

it("renders Markdown as elements and keeps HTML as text", () => {
  const { container } = render(
    <Prose
      text={[
        "# Heading",
        "**Problem.** Run `ci lint` on *each* change.",
        "1. First <script>alert(1)</script>",
        "2. Second",
        "",
        "```",
        "**not bold**",
        "```",
      ].join("\n")}
    />,
  );
  // A heading in the text sits one level below the section around it.
  expect(container.querySelector("h3")?.textContent).toBe("Heading");
  expect(container.querySelector("strong")?.textContent).toBe("Problem.");
  expect(container.querySelector("em")?.textContent).toBe("each");
  expect(container.querySelectorAll("ol > li")).toHaveLength(2);
  expect(container.querySelector("script")).toBeNull();
  expect(container.textContent).toContain("<script>alert(1)</script>");
  expect(container.querySelector("pre")?.textContent).toContain("**not bold**");
});

it("keeps a line ending as a line ending", () => {
  const { container } = render(<Prose text={"one\ntwo"} />);
  expect(container.querySelector("br")).not.toBeNull();
});

it("links only the addresses the page allows", () => {
  const { container } = render(
    <ProseLinksProvider value={links}>
      <Prose
        text={`[a](${site}a) [b](https://other.test/b) [c](javascript:alert(1)) ${site}item/9.`}
      />
    </ProseLinksProvider>,
  );
  expect(anchors(container)).toEqual([
    ["a", `${site}a`],
    // A bare address reads as its short name, without the full stop.
    ["item", `${site}item/9`],
  ]);
  expect(container.textContent).toContain("b [c](javascript:alert(1))");
});

it("links a reference word, but not inside a link or code", () => {
  const { container } = render(
    <ProseLinksProvider value={links}>
      <Prose
        text={`See REF-1 and REF-2. \`REF-1\` is code. [REF-1 note](${site}n)`}
      />
    </ProseLinksProvider>,
  );
  expect(anchors(container)).toEqual([
    ["REF-1", "/ref/1"],
    ["REF-1 note", `${site}n`],
  ]);
  expect(container.querySelectorAll("a a")).toHaveLength(0);
  expect(container.querySelector("code a")).toBeNull();
});

it("renders a table, tasks, a rule and a record line", () => {
  const { container } = render(
    <Prose
      text={[
        "| Done when | Evidence |",
        "|---|---|",
        "| A `job` runs | Passed \\| twice |",
        "",
        "- [ ] open task",
        "- [x] done task",
        "",
        "---",
        "",
        '{"lesson":"kept **as** text"}',
      ].join("\n")}
    />,
  );
  const text = (selector: string) =>
    [...container.querySelectorAll(selector)].map((node) => node.textContent);
  expect(text("thead th")).toEqual(["Done when", "Evidence"]);
  expect(text("tbody td")).toEqual(["A job runs", "Passed | twice"]);
  expect(
    [...container.querySelectorAll("input[type=checkbox]")].map(
      (box) => (box as HTMLInputElement).checked,
    ),
  ).toEqual([false, true]);
  expect(container.querySelectorAll("hr")).toHaveLength(1);
  // A record an agent wrote for a tool stays exactly as written.
  expect(container.querySelector("pre code")?.textContent).toBe(
    '{"lesson":"kept **as** text"}',
  );
});

it("reads long runs of brackets and table bars in linear time", () => {
  const started = performance.now();
  render(<Prose text={"[".repeat(100_000)} />);
  render(<Prose text={`| a |\n${" ".repeat(100_000)}x\n| b |`} />);
  expect(performance.now() - started).toBeLessThan(2_000);
});

it("shows the words of an image and loads nothing", () => {
  const { container } = render(
    <ProseLinksProvider value={links}>
      <Prose
        text={`![tracker](https://other.test/t.png) [![inner](${site}i.png)](${site}a)\n\n![block](/x.png)`}
      />
    </ProseLinksProvider>,
  );
  expect(container.querySelector("img")).toBeNull();
  expect(container.textContent).toContain("tracker");
  expect(container.textContent).toContain("block");
});

it("keeps a record line inside a tilde fence as written", () => {
  const { container } = render(<Prose text={'~~~\n{"a":1}\n~~~'} />);
  expect(container.querySelector("pre code")?.textContent).toBe('{"a":1}');
});
