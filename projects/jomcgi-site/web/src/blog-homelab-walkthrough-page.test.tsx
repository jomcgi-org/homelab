import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { PostHomelabWalkthroughPage } from "./blog-homelab-walkthrough-page";
import { Root } from "./root";

describe("PostHomelabWalkthroughPage", () => {
  it("flips through slides and steps through service map journeys including DLP + Hindsight", () => {
    render(
      <Root>
        <PostHomelabWalkthroughPage />
      </Root>,
    );

    expect(screen.getByText("1 / 5")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "Start walkthrough" }));
    expect(screen.getByText("2 / 5")).toBeTruthy();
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
    render(
      <Root>
        <PostHomelabWalkthroughPage />
      </Root>,
    );

    fireEvent.click(
      screen.getByRole("button", { name: /03 Sandbox boundaries/ }),
    );
    expect(screen.getByText("3 / 5")).toBeTruthy();
    expect(screen.getByText("Blocked by egress-scan (DLP)")).toBeTruthy();

    fireEvent.click(
      screen.getByRole("button", { name: /Edit REVIEW\.md and self-approve/ }),
    );
    expect(screen.getByText("Locked by exact-head human gate")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: /04 Failure modes/ }));
    expect(screen.getByText("4 / 5")).toBeTruthy();
    expect(screen.queryByText(/NVMe saturation/i)).toBeNull();

    fireEvent.click(
      screen.getByRole("button", { name: "Home internet or power outage" }),
    );
    expect(
      screen.getByText(/Online on Cloudflare Workers \+ R2/),
    ).toBeTruthy();

    fireEvent.click(
      screen.getByRole("button", { name: /05 Designed solutions/ }),
    );
    expect(screen.getByText("5 / 5")).toBeTruthy();
    expect(
      screen.getByText("Review spend: reuse unchanged trees"),
    ).toBeTruthy();
    expect(screen.getByText("Factory storyboard")).toBeTruthy();
  });
});
