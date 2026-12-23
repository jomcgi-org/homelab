import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { MAYBE_SAVED, TRY_AGAIN } from "../../api/client";
import { loseAnswer, type Routes } from "../../test/backend";
import { findToast, openApp } from "../../test/app";
import {
  campaigns,
  characters,
  ids,
  lobby,
  members,
} from "../../test/fixtures";
import {
  activeSession,
  event,
  sessionId,
  sessionRoutes,
  story,
} from "../../test/fixtures/session";
import { dmOrder, turnsRoutes } from "../../test/fixtures/turns";

const path = `/campaigns/${ids.owned}/session`;
const dm: Routes = {
  "GET /lobby": lobby(),
  "GET /campaigns/{campaign_id}/characters": characters,
  ...sessionRoutes,
};
const player: Routes = {
  ...dm,
  "GET /lobby": lobby({
    campaigns: [
      {
        ...campaigns.owned,
        role: "player",
        is_owner: false,
        player_character_id: ids.spare,
        character_name: "Brannoch Stone",
      },
    ],
  }),
};

describe("Session", () => {
  it("shows the story with who can see each entry", async () => {
    openApp(dm, path);
    // The identity read now precedes the cold session chunk import.
    const feed = await screen.findByRole(
      "list",
      { name: "Session feed" },
      { timeout: 2_000 },
    );
    expect(
      within(feed).getByText("Rain hammers the shutters of the Gilded Eel."),
    ).toBeTruthy();
    expect(within(feed).getByText("17")).toBeTruthy();
    expect(within(feed).getByText("Perception · 1d20+3")).toBeTruthy();
    expect(
      within(feed).getByText("Turn order set. Round 1: Brannoch Stone's turn."),
    ).toBeTruthy();
    expect(within(feed).getByText("Waiting for DM")).toBeTruthy();
    expect(screen.getByText("Live")).toBeTruthy();
    // Each entry is a real list item, so a screen reader announces the count.
    expect(within(feed).getAllByRole("listitem")).toHaveLength(story.length);
  });

  it("asks only for events after the last one it holds", async () => {
    const { backend } = openApp(dm, path);
    await screen.findByRole("list", { name: "Session feed" });
    const calls = () =>
      backend.callsTo(
        "GET /campaigns/{campaign_id}/sessions/{session_id}/events",
      );
    await waitFor(() => expect(calls().length).toBeGreaterThan(1), {
      timeout: 4000,
    });
    expect(calls()[0]!.query.get("after")).toBe("0");
    expect(calls().at(-1)!.query.get("after")).toBe(String(story.at(-1)!.seq));
  });

  it("re-reads the whole feed as soon as a reveal arrives", async () => {
    // A reveal can retract knowledge already shown, which edits old events.
    const reveal = event({ kind: "reveal", body: { retracted: true } });
    let delivered = false;
    const { backend } = openApp(
      {
        ...dm,
        "GET /campaigns/{campaign_id}/sessions/{session_id}/events": (call) => {
          if (call.query.get("after") === "0")
            return delivered ? [...story, reveal] : story;
          if (delivered) return [];
          delivered = true;
          return [reveal];
        },
      },
      path,
    );
    await screen.findByRole("list", { name: "Session feed" });
    const fullReads = () =>
      backend
        .callsTo("GET /campaigns/{campaign_id}/sessions/{session_id}/events")
        .filter((call) => call.query.get("after") === "0");
    // Well inside the periodic full read's fifteen seconds.
    await waitFor(() => expect(fullReads()).toHaveLength(2), { timeout: 4000 });
  });

  it("sends narration to everyone with a request id", async () => {
    const { user, backend } = openApp(
      {
        ...dm,
        "POST /campaigns/{campaign_id}/sessions/{session_id}/events": (call) =>
          event({
            kind: "narration",
            body: (call.body as { body: object }).body as never,
          }),
      },
      path,
    );
    await user.type(
      await screen.findByLabelText("Set the scene"),
      "A hooded figure waves you over.",
    );
    await user.click(screen.getByRole("button", { name: "Send" }));
    const [call] = backend.callsTo(
      "POST /campaigns/{campaign_id}/sessions/{session_id}/events",
    );
    expect(call?.params.session_id).toBe(sessionId);
    const sent = call?.body as Record<string, unknown>;
    expect(sent).toMatchObject({
      kind: "narration",
      audience: "table",
      audience_pc_ids: [],
      body: {
        text: "A hooded figure waves you over.",
        speaker_key: "narrator",
      },
    });
    expect(sent.request_id).toMatch(/^[0-9a-f-]{36}$/);
    await waitFor(() =>
      expect(
        (screen.getByLabelText("Set the scene") as HTMLTextAreaElement).value,
      ).toBe(""),
    );
  });

  it("clears the box when the sent text had surrounding whitespace", async () => {
    const { user } = openApp(
      {
        ...dm,
        "POST /campaigns/{campaign_id}/sessions/{session_id}/events": (call) =>
          event({
            kind: "narration",
            body: (call.body as { body: object }).body as never,
          }),
      },
      path,
    );
    const box = await screen.findByLabelText("Set the scene");
    await user.type(box, "The door creaks. ");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect((box as HTMLTextAreaElement).value).toBe(""));
  });

  it("keeps the draft and reuses the request id when a send fails", async () => {
    const { user, backend } = openApp(
      {
        ...dm,
        "POST /campaigns/{campaign_id}/sessions/{session_id}/events": {
          status: 503,
          detail: "The table is busy.",
        },
      },
      path,
    );
    const box = await screen.findByLabelText("Set the scene");
    await user.type(box, "The door creaks.");
    await user.click(screen.getByRole("button", { name: "Send" }));
    expect(await findToast("The table is busy.")).toBeTruthy();
    expect((box as HTMLTextAreaElement).value).toBe("The door creaks.");
    await user.click(screen.getByRole("button", { name: "Send" }));
    const ids = backend
      .callsTo("POST /campaigns/{campaign_id}/sessions/{session_id}/events")
      .map((call) => (call.body as { request_id: string }).request_id);
    expect(ids).toHaveLength(2);
    expect(ids[0]).toBe(ids[1]);
  });

  it("offers to send a message again when its answer is lost", async () => {
    const { user } = openApp(
      {
        ...dm,
        "POST /campaigns/{campaign_id}/sessions/{session_id}/events":
          loseAnswer,
      },
      path,
    );
    const box = await screen.findByLabelText("Set the scene");
    await user.type(box, "The door creaks.");
    await user.click(screen.getByRole("button", { name: "Send" }));
    expect(await findToast(TRY_AGAIN)).toBeTruthy();
    expect((box as HTMLTextAreaElement).value).toBe("The door creaks.");
  });

  it("lets the DM reply privately to a waiting action", async () => {
    const { user, backend } = openApp(
      {
        ...dm,
        "POST /campaigns/{campaign_id}/sessions/{session_id}/events": (call) =>
          event({
            kind: "narration",
            body: (call.body as { body: object }).body as never,
          }),
      },
      path,
    );
    await user.click(
      await screen.findByRole("button", {
        name: "Reply privately to Brannoch Stone",
      }),
    );
    expect(
      screen.getByText("Replying privately to Brannoch Stone"),
    ).toBeTruthy();
    await user.type(screen.getByLabelText("Set the scene"), "A cold draught.");
    await user.click(screen.getByRole("button", { name: "Send" }));
    const sent = backend.callsTo(
      "POST /campaigns/{campaign_id}/sessions/{session_id}/events",
    )[0]?.body as Record<string, unknown>;
    expect(sent).toMatchObject({
      audience: "pcs",
      audience_pc_ids: [ids.spare],
      body: { reply_to: story[1]!.id, resolved: true },
    });
  });

  it("posts a player action and offers no DM controls", async () => {
    const { user, backend } = openApp(
      {
        ...player,
        "POST /campaigns/{campaign_id}/sessions/{session_id}/events": (call) =>
          event({
            kind: "action",
            body: (call.body as { body: object }).body as never,
          }),
      },
      path,
    );
    await user.type(
      await screen.findByLabelText("What do you do?"),
      "I listen.",
    );
    await user.click(screen.getByRole("button", { name: "Send" }));
    const sent = backend.callsTo(
      "POST /campaigns/{campaign_id}/sessions/{session_id}/events",
    )[0]?.body as Record<string, unknown>;
    expect(sent).toMatchObject({ kind: "action", audience: "table" });
    expect(sent.body as object).not.toHaveProperty("speaker_key");
    expect(screen.queryByRole("button", { name: "Pause session" })).toBeNull();
    expect(
      screen.queryByRole("button", { name: /Reply privately/ }),
    ).toBeNull();
  });

  it("rolls a quick die on the server with the chosen mode", async () => {
    const { user, backend } = openApp(
      {
        ...dm,
        "POST /campaigns/{campaign_id}/sessions/{session_id}/rolls": event({
          kind: "roll",
          body: { total: 9, formula: "1d20adv", rolls: [9, 4], kept: [9] },
        }),
      },
      path,
    );
    await user.click(await screen.findByRole("button", { name: "Roll dice" }));
    await user.click(await screen.findByRole("radio", { name: "Advantage" }));
    await user.click(screen.getByRole("button", { name: "d20" }));
    expect(
      backend.callsTo(
        "POST /campaigns/{campaign_id}/sessions/{session_id}/rolls",
      )[0]?.body,
    ).toEqual({
      formula: "1d20adv",
      label: "",
      visibility: "dm",
      request_id: expect.any(String),
    });
  });

  const ADVANCE =
    "POST /campaigns/{campaign_id}/sessions/{session_id}/initiative/advance";
  const turnControls = async () =>
    within(await screen.findByRole("group", { name: "Quick turn controls" }));

  it("moves the turn on from the turn the DM sees", async () => {
    let turn = 0;
    const order = () => ({ ...dmOrder, active_index: turn });
    const { user, backend } = openApp(
      {
        ...dm,
        ...turnsRoutes,
        "GET /campaigns/{campaign_id}/sessions/{session_id}/initiative": order,
        [ADVANCE]: (call) => {
          const { direction } = call.body as { direction: string };
          turn += direction === "next" ? 1 : -1;
          return order();
        },
      },
      path,
    );
    const controls = await turnControls();
    const presses = ["Next turn", "Next turn", "Previous turn"];
    for (const [index, name] of presses.entries()) {
      const button = controls.getByRole("button", { name });
      await waitFor(() =>
        expect(
          button.hasAttribute("disabled") ||
            button.getAttribute("aria-disabled") === "true",
        ).toBe(false),
      );
      await user.click(button);
      await waitFor(() =>
        expect(backend.callsTo(ADVANCE)).toHaveLength(index + 1),
      );
    }
    expect(backend.callsTo(ADVANCE).map((call) => call.body)).toEqual([
      { direction: "next", from_round: 2, from_index: 0 },
      { direction: "next", from_round: 2, from_index: 1 },
      { direction: "previous", from_round: 2, from_index: 2 },
    ]);
  });

  it("asks the DM to check the turn when its answer is lost", async () => {
    const { user } = openApp(
      { ...dm, ...turnsRoutes, [ADVANCE]: loseAnswer },
      path,
    );
    const controls = await turnControls();
    await user.click(controls.getByRole("button", { name: "Next turn" }));
    expect(await findToast(MAYBE_SAVED)).toBeTruthy();
  });

  it("sends with Ctrl+Enter and leaves a plain Enter as a new line", async () => {
    const { user, backend } = openApp(
      {
        ...dm,
        "POST /campaigns/{campaign_id}/sessions/{session_id}/events": (call) =>
          event({
            kind: "narration",
            body: (call.body as { body: object }).body as never,
          }),
      },
      path,
    );
    const box = await screen.findByLabelText("Set the scene");
    await user.type(box, "First line{Enter}second");
    const posts = () =>
      backend.callsTo(
        "POST /campaigns/{campaign_id}/sessions/{session_id}/events",
      );
    expect(posts()).toHaveLength(0);
    await user.type(box, "{Control>}{Enter}{/Control}");
    await waitFor(() => expect(posts()).toHaveLength(1));
    expect((posts()[0]!.body as { body: { text: string } }).body.text).toBe(
      "First line\nsecond",
    );
  });

  it("confirms before the DM ends the session", async () => {
    const { user, backend } = openApp(
      {
        ...dm,
        "PATCH /campaigns/{campaign_id}/sessions/{session_id}": {
          ...activeSession,
          status: "ended",
        },
      },
      path,
    );
    await user.click(
      await screen.findByRole("button", { name: "End session" }),
    );
    const patch =
      "PATCH /campaigns/{campaign_id}/sessions/{session_id}" as const;
    expect(backend.callsTo(patch)).toHaveLength(0);
    await user.click(
      within(await screen.findByRole("alertdialog")).getByRole("button", {
        name: "End session",
      }),
    );
    expect(backend.callsTo(patch)[0]?.body).toEqual({ status: "ended" });
  });

  it("starts the first session", async () => {
    const { user, backend } = openApp(
      {
        ...dm,
        "GET /campaigns/{campaign_id}/sessions": [],
        "POST /campaigns/{campaign_id}/sessions": activeSession,
      },
      path,
    );
    await user.click(
      await screen.findByRole("button", { name: "Start session" }),
    );
    expect(
      backend.callsTo("POST /campaigns/{campaign_id}/sessions"),
    ).toHaveLength(1);
  });

  it("refuses a campaign the viewer does not belong to", async () => {
    openApp({ ...dm, "GET /lobby": lobby({ campaigns: [] }) }, path);
    expect(
      await screen.findByText("You are not a member of this campaign"),
    ).toBeTruthy();
    void members;
  });

  it("shows inline roll feedback in the dice modal and normalizes spaced multi-dice formulas", async () => {
    const { user, backend } = openApp(
      {
        ...dm,
        "POST /campaigns/{campaign_id}/sessions/{session_id}/rolls": (call) => {
          const body = call.body as { formula: string; label: string };
          return event({
            kind: "roll",
            body: {
              total: 15,
              label: body.label,
              formula: body.formula,
              rolls: [6, 5],
              kept: [6, 5],
            },
          });
        },
      },
      path,
    );
    await user.click(await screen.findByRole("button", { name: "Roll dice" }));
    const dialog = await screen.findByRole("dialog");
    const formulaInput = within(dialog).getByLabelText("Dice formula");
    await user.clear(formulaInput);
    await user.type(formulaInput, " d8 + d6 + 4 ");
    await user.type(within(dialog).getByLabelText("Roll label"), "Smite");
    await user.click(within(dialog).getByRole("button", { name: "Roll" }));
    expect(
      backend.callsTo(
        "POST /campaigns/{campaign_id}/sessions/{session_id}/rolls",
      )[0]?.body,
    ).toEqual({
      formula: "1d8+1d6+4",
      label: "Smite",
      visibility: "dm",
      request_id: expect.any(String),
    });
    const outcome = await within(dialog).findByRole("status", {
      name: "Latest roll",
    });
    expect(within(outcome).getByText("15")).toBeTruthy();
    expect(within(outcome).getByText("Smite · 1d8+1d6+4")).toBeTruthy();
  });

  it("shows DM prep/explore links, voice speaker labels, actor names, and campaign search", async () => {
    openApp(
      {
        ...dm,
        "GET /campaigns/{campaign_id}/sessions/{session_id}/events": [
          ...story,
          event({
            kind: "narration",
            body: { text: "Step inside, traveller.", speaker_key: "Innkeeper" },
          }),
        ],
      },
      path,
    );
    const feed = await screen.findByRole("list", { name: "Session feed" });
    expect(within(feed).getByText("The DM · Innkeeper")).toBeTruthy();
    expect(
      within(feed).getByText("Brannoch Stone · Player action"),
    ).toBeTruthy();
    expect(
      screen.getByRole("link", { name: "Adventure prep" }).getAttribute("href"),
    ).toBe(`/campaigns/${ids.owned}/prep`);
    expect(
      screen
        .getByRole("link", { name: "Explore the books" })
        .getAttribute("href"),
    ).toBe("/explore");
    expect(
      screen.getByRole("region", { name: "Campaign knowledge search" }),
    ).toBeTruthy();
  });

  it("shows a seatless player banner and hides Pin to notes without a character", async () => {
    openApp(
      {
        ...dm,
        "GET /lobby": lobby({
          campaigns: [
            {
              ...campaigns.owned,
              role: "player",
              is_owner: false,
              player_character_id: null,
              character_name: null,
            },
          ],
        }),
        "GET /campaigns/{campaign_id}/characters": [],
      },
      path,
    );
    expect(
      await screen.findByText(
        "You do not have a character in this campaign yet",
      ),
    ).toBeTruthy();
    expect(
      screen.queryByRole("button", { name: /Pin .* to notes/ }),
    ).toBeNull();
  });

  it("renders typed author_label and recipient_labels even without member lookup", async () => {
    openApp(
      {
        ...player,
        "GET /campaigns/{campaign_id}/members": [],
        "GET /campaigns/{campaign_id}/characters": [],
        "GET /campaigns/{campaign_id}/sessions/{session_id}/events": [
          event({
            kind: "narration",
            audience: "pcs",
            audience_pc_ids: ["00000000-0000-4000-8000-000000000099"],
            author_label: "Maren",
            recipient_labels: ["Aria Fenn", "Brannoch Stone"],
            body: { text: "A faint chime rings from the archway." },
          }),
          event({
            kind: "action",
            audience: "table",
            author_member_id: null,
            author_label: "Aria Fenn",
            body: { text: "I draw my lantern closer to the runes." },
          }),
          event({
            kind: "roll",
            audience: "table",
            author_member_id: null,
            author_label: "Aria Fenn",
            body: {
              total: 19,
              label: "Arcana",
              formula: "1d20+5",
              rolls: [14],
              kept: [14],
            },
          }),
        ],
      },
      path,
    );
    const feed = await screen.findByRole("list", { name: "Session feed" });
    expect(within(feed).getByText("Maren")).toBeTruthy();
    expect(
      within(feed).getByText("Aria Fenn, Brannoch Stone and DM"),
    ).toBeTruthy();
    expect(within(feed).getByText("Aria Fenn · Player action")).toBeTruthy();
    expect(within(feed).getByText("Aria Fenn · Dice roll")).toBeTruthy();
  });

  it("hides opaque speaker refs and unresolved NPC UUIDs while keeping voice names and free-text labels", async () => {
    const npcId = "f1000000-0000-4000-8000-000000000099";
    const missingNpcId = "f1000000-0000-4000-8000-000000000088";
    openApp(
      {
        ...dm,
        "GET /campaigns/{campaign_id}/voices": [
          {
            speaker_key: npcId,
            speaker_name: "Old Tolliver",
            updated_at: "2026-11-10T19:00:00Z",
          },
        ],
        "GET /campaigns/{campaign_id}/sessions/{session_id}/events": [
          event({
            kind: "narration",
            body: {
              text: "Opaque player voice ref.",
              speaker_key: "ref:0123456789abcdef0123",
            },
          }),
          event({
            kind: "narration",
            body: {
              text: "Deleted NPC preset.",
              speaker_key: missingNpcId,
            },
          }),
          event({
            kind: "narration",
            body: {
              text: "Named NPC preset.",
              speaker_key: npcId,
            },
          }),
          event({
            kind: "narration",
            body: {
              text: "Free-text label.",
              speaker_key: "Innkeeper",
            },
          }),
        ],
      },
      `${path}#event-%E0%A4%A`,
    );
    const feed = await screen.findByRole("list", { name: "Session feed" });
    expect(within(feed).getByText("The DM · Old Tolliver")).toBeTruthy();
    expect(within(feed).getByText("The DM · Innkeeper")).toBeTruthy();
    expect(feed.textContent).not.toContain("ref:0123456789abcdef0123");
    expect(feed.textContent).not.toContain(missingNpcId);
  });
});
