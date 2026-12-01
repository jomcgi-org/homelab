import { render, screen, within } from "@testing-library/react";
import { expect, it } from "vitest";
import { LinkRow, LinkRows, PullRequestGlyph } from "./LinkRow";

it("makes each row one link that opens in a new tab", () => {
  render(
    <LinkRows label="Pull requests">
      <LinkRow
        href="https://example.test/pull/1"
        icon={PullRequestGlyph}
        label="Pull request #1"
        description="Merged 1 May"
      />
    </LinkRows>,
  );
  const list = screen.getByRole("list", { name: "Pull requests" });
  const links = within(list).getAllByRole("link");
  expect(links).toHaveLength(1);
  expect(links[0]!.getAttribute("href")).toBe("https://example.test/pull/1");
  expect(links[0]!.getAttribute("target")).toBe("_blank");
  expect(links[0]!.getAttribute("rel")).toContain("noopener");
  // The mark and the arrow are inside the link, and the link says where it
  // opens.
  expect(links[0]!.querySelectorAll("svg").length).toBe(2);
  expect(
    links[0]!.querySelector('[aria-label="Opens in a new tab"]'),
  ).not.toBeNull();
  expect(list.textContent).toContain("Pull request #1");
  expect(list.textContent).toContain("Merged 1 May");
});
