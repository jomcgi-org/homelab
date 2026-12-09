import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { PostHomelabWalkthroughPage } from "./blog-homelab-walkthrough-page";
import { Root } from "./root";

describe("PostHomelabWalkthroughPage", () => {
  it("steps through journeys and jumps when clicking service nodes", () => {
    render(
      <Root>
        <PostHomelabWalkthroughPage />
      </Root>,
    );

    expect(screen.getByText(/Step 1 \/ 7/)).toBeTruthy();
    expect(screen.getByText(/1\. Ticket claimed from itsaplan/)).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "Next" }));
    expect(screen.getByText(/Step 2 \/ 7/)).toBeTruthy();
    expect(screen.getByText(/2\. gVisor coder writes the patch/)).toBeTruthy();

    fireEvent.click(
      screen.getByRole("button", { name: /Friends app \(grimoire\)/ }),
    );
    expect(screen.getByText(/Step 1 \/ 5/)).toBeTruthy();
    expect(
      screen.getByText(/1\. Friend opens grimoire\.jomcgi\.dev/),
    ).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: /Envoy Gateway/ }));
    expect(screen.getByText(/Step 3 \/ 5/)).toBeTruthy();
    expect(
      screen.getByText(/3\. Envoy Gateway enforces Authentik OIDC/),
    ).toBeTruthy();
  });

  it("updates security walls and outage states on click", () => {
    render(
      <Root>
        <PostHomelabWalkthroughPage />
      </Root>,
    );

    fireEvent.click(
      screen.getByRole("button", { name: "Edit REVIEW.md and self-approve" }),
    );
    expect(screen.getByText("Locked by exact-head human gate")).toBeTruthy();

    fireEvent.click(
      screen.getByRole("button", { name: "Cut home internet / power" }),
    );
    expect(
      screen.getByText(/100% up on Cloudflare Workers \+ R2/),
    ).toBeTruthy();
  });
});
