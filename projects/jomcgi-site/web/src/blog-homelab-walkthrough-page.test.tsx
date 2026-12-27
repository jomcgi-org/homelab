import { createHash } from "node:crypto";
import post from "virtual:blog/homelab-walkthrough";
import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { PostHomelabWalkthroughPage } from "./blog-homelab-walkthrough-page";
import { Root } from "./root";

describe("PostHomelabWalkthroughPage", () => {
  function page() {
    return render(
      <Root>
        <PostHomelabWalkthroughPage />
      </Root>,
    ).container.querySelector("#post-body")!;
  }

  it("shows the whole post and its four figures together", () => {
    const body = page();
    const source = document.createElement("div");
    source.innerHTML = post.html;
    const blocks = (root: Element, selector: string) =>
      [...root.querySelectorAll(selector)].map((block) =>
        block.textContent!.replace(/\s+/g, " ").trim(),
      );
    expect(blocks(body, ".blog-passage > :is(h2, p, ul)")).toEqual(
      blocks(source, "h2, p, ul"),
    );
    expect(body.querySelector("[hidden], [style]")).toBeNull();
    expect(
      screen
        .getAllByRole("figure")
        .map((figure) => figure.getAttribute("aria-labelledby")),
    ).toEqual([
      "cluster-service-map",
      "sandbox-boundaries",
      "failure-modes",
      "designed-solutions",
    ]);
    expect(screen.getByRole("note").textContent).toContain("December 9, 2026");

    // The original overview, captions, stories and link descriptions,
    // measured on the prerendered deck before changing the layout.
    const prose = blocks(
      body,
      ".wt-pillar-card, figcaption, .wt-story, .wt-link-card, .wt-live-block > p",
    ).sort();
    expect(createHash("sha256").update(prose.join("\n")).digest("hex")).toBe(
      "f933557f9b1a00ecdaba706157e0d1d4d9e56109ba2807617bd442853f2868a5",
    );
  });

  it("leaves page keys to the browser and steps only inside the map", () => {
    const body = page();
    for (const key of [
      "PageDown",
      "PageUp",
      "ArrowLeft",
      "ArrowRight",
      "ArrowDown",
      "ArrowUp",
      " ",
      "[",
      "]",
    ])
      expect(fireEvent.keyDown(body, { key })).toBe(true);
    expect(screen.getByText(/Step 1 \/ 8/)).toBeTruthy();
    const frame = screen.getByRole("group", { name: /Service map\./ });
    frame.focus();
    expect(fireEvent.keyDown(frame, { key: "ArrowRight" })).toBe(false);
    expect(screen.getByText(/Step 2 \/ 8/)).toBeTruthy();
    expect(fireEvent.keyDown(frame, { key: "ArrowLeft", altKey: true })).toBe(
      true,
    );
    expect(screen.getByText(/Step 2 \/ 8/)).toBeTruthy();
  });

  it("steps through service map journeys including DLP and Hindsight", () => {
    page();
    expect(screen.getByText(/Step 1 \/ 8/)).toBeTruthy();
    expect(screen.getByText(/1\. Ticket claimed from itsaplan/)).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "Next" }));
    expect(screen.getByText(/Step 2 \/ 8/)).toBeTruthy();
    expect(screen.getByText(/2\. gVisor coder writes the patch/)).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: /Memory & DLP/ }));
    expect(screen.getByText(/Step 1 \/ 5/)).toBeTruthy();

    fireEvent.click(
      screen.getByRole("button", { name: /egress-scan \(DLP\)/ }),
    );
    expect(screen.getByText(/Step 3 \/ 5/)).toBeTruthy();
    expect(
      screen.getByText(/3\. egress-scan runs Betterleaks fail-closed/),
    ).toBeTruthy();
  });

  it("navigates sandbox boundaries, 3-mode failure scenarios, and designed solutions", () => {
    page();
    expect(screen.getByText("Blocked by egress-scan (DLP)")).toBeTruthy();

    fireEvent.click(
      screen.getByRole("button", { name: /Edit REVIEW\.md and self-approve/ }),
    );
    expect(screen.getByText("Locked by exact-head human gate")).toBeTruthy();

    expect(screen.queryByText(/NVMe saturation/i)).toBeNull();

    fireEvent.click(
      screen.getByRole("button", { name: "Home internet or power outage" }),
    );
    expect(screen.getByText(/Online on Cloudflare Workers \+ R2/)).toBeTruthy();

    expect(
      screen.getByText("Review spend: reuse unchanged trees"),
    ).toBeTruthy();
    expect(
      screen
        .getByRole("link", { name: "Factory storyboard" })
        .getAttribute("href"),
    ).toBe("/factory");
  });
});
