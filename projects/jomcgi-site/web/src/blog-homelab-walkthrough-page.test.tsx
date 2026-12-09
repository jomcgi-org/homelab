import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { PostHomelabWalkthroughPage } from "./blog-homelab-walkthrough-page";
import { Root } from "./root";

describe("PostHomelabWalkthroughPage", () => {
  it("steps through journeys including DLP + Hindsight and jumps on node click", () => {
    render(
      <Root>
        <PostHomelabWalkthroughPage />
      </Root>,
    );

    expect(screen.getByText(/Step 1 \/ 8/)).toBeTruthy();
    expect(screen.getByText(/1\. Ticket claimed from itsaplan/)).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "Next" }));
    expect(screen.getByText(/Step 2 \/ 8/)).toBeTruthy();
    expect(screen.getByText(/2\. gVisor coder writes the patch/)).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: /Memory & DLP scan/ }));
    expect(screen.getByText(/Step 1 \/ 5/)).toBeTruthy();

    fireEvent.click(
      screen.getByRole("button", { name: /egress-scan \(DLP\)/ }),
    );
    expect(screen.getByText(/Step 3 \/ 5/)).toBeTruthy();
    expect(
      screen.getByText(/3\. egress-scan runs Betterleaks fail-closed/),
    ).toBeTruthy();
  });

  it("updates sandbox boundaries and failure modes on click", () => {
    render(
      <Root>
        <PostHomelabWalkthroughPage />
      </Root>,
    );

    expect(screen.getByText("Blocked by egress-scan (DLP)")).toBeTruthy();

    fireEvent.click(
      screen.getByRole("button", { name: "Edit REVIEW.md and self-approve" }),
    );
    expect(screen.getByText("Locked by exact-head human gate")).toBeTruthy();

    fireEvent.click(
      screen.getByRole("button", { name: "Home internet or power outage" }),
    );
    expect(screen.getByText(/Online on Cloudflare Workers \+ R2/)).toBeTruthy();
  });
});
