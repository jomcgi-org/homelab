import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import type { Routes } from "../../test/backend";
import { findToast, openApp } from "../../test/app";
import { lobby } from "../../test/fixtures";
import { feedbackIds, feedbackItems } from "../../test/fixtures/feedback";
import { world } from "../../test/world";
import { paths } from "../../app/paths";

/** An inbox that forgets an item once it is filed or dismissed. */
function inbox(): Routes {
  let items = [...feedbackItems];
  const resolve = (id: string) => {
    items = items.filter((item) => item.id !== id);
  };
  return {
    ...world,
    "GET /feedback": () => items,
    "POST /feedback/{feedback_id}/file": (call) => {
      resolve(call.params.feedback_id!);
      return {
        issue_number: 4321,
        issue_key: "HOME-4321",
        issue_url: "https://plan.example.test/issue/HOME-4321",
      };
    },
    "POST /feedback/{feedback_id}/dismiss": (call) => {
      resolve(call.params.feedback_id!);
      return { status: 204 };
    },
  };
}

const rowan = { name: "Feedback from rowan@example.test" };
const wren = { name: "Feedback from wren@example.test" };

describe("Feedback inbox", () => {
  it("returns keyboard focus to the filing opener after cancelling", async () => {
    const { user } = openApp(inbox(), paths.feedback);
    const item = await screen.findByRole("article", wren);
    const opener = within(item).getByRole("button", { name: "File issue" });
    await user.click(opener);
    const dialog = await screen.findByRole("dialog", { name: "File issue" });
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(document.activeElement).toBe(opener));
  });

  it("lists what was said, by whom, where and when", async () => {
    const { backend } = openApp(inbox(), paths.feedback);
    const item = await screen.findByRole("article", rowan);
    expect(within(item).getByText(/which one counted/)).toBeTruthy();
    expect(within(item).getByText(/Salt Marsh Nights/)).toBeTruthy();
    expect(within(item).getByText(/\/session/)).toBeTruthy();
    expect(within(item).getByText(/2026/)).toBeTruthy();
    expect(screen.getByRole("article", wren)).toBeTruthy();
    expect(backend.callsTo("GET /feedback")[0]?.query.get("status")).toBe(
      "new",
    );
  });

  it("files the edited title and body, then removes the item", async () => {
    const { user, backend } = openApp(inbox(), paths.feedback);
    const item = await screen.findByRole("article", wren);
    await user.click(within(item).getByRole("button", { name: "File issue" }));
    const dialog = await screen.findByRole("dialog", { name: "File issue" });
    expect(
      within(dialog).getByText(/can appear on the\s+public factory storyboard/),
    ).toBeTruthy();
    const submit = within(dialog).getByRole("button", { name: "File issue" });
    const body = within(dialog).getByRole<HTMLTextAreaElement>("textbox", {
      name: /^Body/,
    });
    // The sender's words are shown for reference, never as the default body.
    expect(
      within(dialog).getByText("The spell list is hard to scan on a phone."),
    ).toBeTruthy();
    expect(body.value).toBe("");

    // The title is required: nothing is sent without one.
    await user.click(submit);
    expect(backend.callsTo("POST /feedback/{feedback_id}/file")).toEqual([]);

    await user.type(
      within(dialog).getByRole("textbox", { name: /^Title/ }),
      " Spell list on small screens ",
    );
    await user.type(body, "Group spells by level at 390px.");
    await user.click(submit);

    expect(await findToast("Filed as HOME-4321.")).toBeTruthy();
    const [call] = backend.callsTo("POST /feedback/{feedback_id}/file");
    expect(call?.params).toEqual({ feedback_id: feedbackIds.sheets });
    expect(call?.body).toEqual({
      title: "Spell list on small screens",
      body: "Group spells by level at 390px.",
    });
    await waitFor(() => expect(screen.queryByRole("article", wren)).toBeNull());
    expect(screen.queryByRole("dialog", { name: "File issue" })).toBeNull();
    expect(screen.getByRole("article", rowan)).toBeTruthy();
  });

  it("keeps the item and the dialog when itsaplan refuses", async () => {
    const refusal =
      "itsaplan did not confirm the issue. Check the HOME board before filing again.";
    const { user } = openApp(
      {
        ...inbox(),
        "POST /feedback/{feedback_id}/file": { status: 502, detail: refusal },
      },
      paths.feedback,
    );
    const item = await screen.findByRole("article", wren);
    await user.click(within(item).getByRole("button", { name: "File issue" }));
    const dialog = await screen.findByRole("dialog", { name: "File issue" });
    await user.type(
      within(dialog).getByRole("textbox", { name: /^Title/ }),
      "Spell list",
    );
    await user.type(
      within(dialog).getByRole("textbox", { name: /^Body/ }),
      "Group spells by level.",
    );
    await user.click(
      within(dialog).getByRole("button", { name: "File issue" }),
    );
    expect(await findToast(refusal)).toBeTruthy();
    expect(screen.getByRole("dialog", { name: "File issue" })).toBeTruthy();
    expect(screen.getByRole("article", wren)).toBeTruthy();
  });

  it.each([
    [
      "timeout",
      () => Promise.reject(new DOMException("Timed out", "TimeoutError")),
    ],
    ["network failure", () => Promise.reject(new TypeError("Failed to fetch"))],
    ["abort", () => Promise.reject(new DOMException("Aborted", "AbortError"))],
    [
      "gateway page",
      () => Promise.resolve(new Response("Bad gateway", { status: 502 })),
    ],
    [
      "static fallback",
      () => Promise.resolve(new Response("<html>Fallback</html>")),
    ],
    [
      "invalid JSON",
      () =>
        Promise.resolve(
          new Response("{", {
            headers: { "content-type": "application/json" },
          }),
        ),
    ],
  ])(
    "warns to reconcile itsaplan after a %s without retrying",
    async (_name, reply) => {
      const { user } = openApp(inbox(), paths.feedback);
      const item = await screen.findByRole("article", wren);
      await user.click(
        within(item).getByRole("button", { name: "File issue" }),
      );
      const dialog = await screen.findByRole("dialog", { name: "File issue" });
      const title = within(dialog).getByRole<HTMLInputElement>("textbox", {
        name: /^Title/,
      });
      const body = within(dialog).getByRole<HTMLTextAreaElement>("textbox", {
        name: /^Body/,
      });
      await user.type(title, "Spell list");
      await user.type(body, "Group spells by level.");
      const request = vi
        .spyOn(globalThis, "fetch")
        .mockImplementationOnce(reply);
      try {
        await user.click(
          within(dialog).getByRole("button", { name: "File issue" }),
        );
        expect(
          await findToast(
            "itsaplan did not confirm the issue. Check the HOME board before filing again.",
          ),
        ).toBeTruthy();
        expect(screen.queryByText(/Nothing was lost/)).toBeNull();
        expect(screen.getByRole("dialog", { name: "File issue" })).toBeTruthy();
        expect(screen.getByRole("article", wren)).toBeTruthy();
        expect(title.value).toBe("Spell list");
        expect(body.value).toBe("Group spells by level.");
        expect(request).toHaveBeenCalledTimes(1);
      } finally {
        request.mockRestore();
      }
    },
  );

  it("shows how many people voted for each item", async () => {
    openApp(inbox(), paths.feedback);
    expect(
      within(await screen.findByRole("article", rowan)).getByText(/2 votes/),
    ).toBeTruthy();
    expect(
      within(screen.getByRole("article", wren)).getByText(/0 votes/),
    ).toBeTruthy();
  });

  it("dismisses with the reason the roadmap will show", async () => {
    const { user, backend } = openApp(inbox(), paths.feedback);
    const item = await screen.findByRole("article", wren);
    await user.click(within(item).getByRole("button", { name: "Dismiss" }));
    const dialog = await screen.findByRole("dialog", { name: "Dismiss" });
    expect(
      within(dialog).getByText("The spell list is hard to scan on a phone."),
    ).toBeTruthy();
    const reason = within(dialog).getByRole<HTMLInputElement>("textbox", {
      name: /^Reason \(shown on the roadmap\)/,
    });
    await user.type(
      reason,
      `  Covered by the sheet rework.  ${"x".repeat(200)}`,
    );
    expect(reason.value).toHaveLength(200);
    await user.clear(reason);
    await user.type(reason, "  Covered by the sheet rework.  ");
    await user.click(within(dialog).getByRole("button", { name: "Dismiss" }));
    expect(await findToast("Dismissed.")).toBeTruthy();
    const [call] = backend.callsTo("POST /feedback/{feedback_id}/dismiss");
    expect(call?.params).toEqual({ feedback_id: feedbackIds.sheets });
    expect(call?.body).toEqual({ reason: "Covered by the sheet rework." });
    await waitFor(() => expect(screen.queryByRole("article", wren)).toBeNull());
    expect(screen.queryByRole("dialog", { name: "Dismiss" })).toBeNull();
  });

  it("returns keyboard focus to the dismiss opener after cancelling", async () => {
    const { user, backend } = openApp(inbox(), paths.feedback);
    const item = await screen.findByRole("article", wren);
    const opener = within(item).getByRole("button", { name: "Dismiss" });
    await user.click(opener);
    const dialog = await screen.findByRole("dialog", { name: "Dismiss" });
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(document.activeElement).toBe(opener));
    expect(backend.callsTo("POST /feedback/{feedback_id}/dismiss")).toEqual([]);
    expect(screen.getByRole("article", wren)).toBeTruthy();
  });

  it("dismisses without a reason and sends no body", async () => {
    const { user, backend } = openApp(inbox(), paths.feedback);
    const item = await screen.findByRole("article", rowan);
    await user.click(within(item).getByRole("button", { name: "Dismiss" }));
    const dialog = await screen.findByRole("dialog", { name: "Dismiss" });
    await user.click(within(dialog).getByRole("button", { name: "Dismiss" }));
    expect(await findToast("Dismissed.")).toBeTruthy();
    const [call] = backend.callsTo("POST /feedback/{feedback_id}/dismiss");
    expect(call?.params).toEqual({ feedback_id: feedbackIds.dice });
    expect(call?.body).toBeUndefined();
    await waitFor(() =>
      expect(screen.queryByRole("article", rowan)).toBeNull(),
    );
    expect(screen.getByRole("article", wren)).toBeTruthy();
  });

  it("says so when nothing is waiting", async () => {
    openApp({ ...world, "GET /feedback": [] }, paths.feedback);
    expect(await screen.findByText("No new feedback.")).toBeTruthy();
  });

  it("refuses anyone who is not an operator", async () => {
    openApp(
      {
        ...world,
        "GET /feedback": { status: 403, detail: "operator access required" },
      },
      paths.feedback,
    );
    expect(
      await screen.findByText("The feedback inbox is for operators."),
    ).toBeTruthy();
    expect(screen.queryByRole("article")).toBeNull();
  });
});

describe("Lobby link to the inbox", () => {
  it("shows operators the inbox with its count", async () => {
    openApp({
      ...world,
      "GET /lobby": lobby({
        can_administer_accounts: true,
        new_feedback_count: 3,
      }),
    });
    const link = await screen.findByRole("link", {
      name: "Feedback inbox (3)",
    });
    expect(link.getAttribute("href")).toBe("/feedback");
  });

  it("drops the count at zero", async () => {
    openApp({
      ...world,
      "GET /lobby": lobby({ can_administer_accounts: true }),
    });
    expect(
      await screen.findByRole("link", { name: "Feedback inbox" }),
    ).toBeTruthy();
  });

  it("hides the inbox from everyone else", async () => {
    openApp({ ...world, "GET /lobby": lobby({ new_feedback_count: 3 }) });
    await screen.findByRole("heading", { name: "The Sunless Citadel" });
    expect(screen.queryByRole("link", { name: /Feedback inbox/ })).toBeNull();
  });
});
