import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { paths } from "../../app/paths";
import { chooseSearchableOption, openApp } from "../../test/app";
import { ids } from "../../test/fixtures";
import { corpusIds } from "../../test/fixtures/corpus";
import { world } from "../../test/world";

describe("Adventure prep", () => {
  it("is linked from the DM's campaign card only", async () => {
    openApp(world, paths.lobby);
    const owned = await screen.findByRole("article", {
      name: "The Sunless Citadel",
    });
    expect(
      within(owned)
        .getByRole("link", { name: "Adventure prep" })
        .getAttribute("href"),
    ).toMatch(new RegExp(`/campaigns/${ids.owned}/prep$`));
    const joined = screen.getByRole("article", { name: "Salt Marsh Nights" });
    expect(
      within(joined).queryByRole("link", { name: "Adventure prep" }),
    ).toBeNull();
  });

  it("lists the adventure's NPCs first, with who knows each", async () => {
    openApp(world, paths.prep(ids.owned));
    expect(
      await screen.findByRole("heading", {
        level: 2,
        name: "Beneath the Reeds",
      }),
    ).toBeTruthy();
    const headings = screen
      .getAllByRole("heading", { level: 3 })
      .map((heading) => heading.textContent);
    expect(headings.slice(0, 2)).toEqual(["NPC (1)", "Location (1)"]);
    expect(screen.getByText("No player knows this yet.")).toBeTruthy();
    expect(screen.getByText(/^Known to /)).toBeTruthy();
  });

  it("opens the reveal editor for one entity", async () => {
    const { user } = openApp(world, paths.prep(ids.owned));
    expect(
      (await screen.findByRole("link", { name: "Open session" })).getAttribute(
        "href",
      ),
    ).toMatch(new RegExp(`/campaigns/${ids.owned}/session$`));
    await user.click(
      await screen.findByRole("button", { name: "Reveal The Old Marsh Road" }),
    );
    const drawer = await screen.findByRole("dialog");
    expect(
      await within(drawer).findByRole("group", { name: "Share with" }),
    ).toBeTruthy();
    expect(
      within(drawer).getByRole("checkbox", { name: /Brannoch Stone/ }),
    ).toBeTruthy();
    // Entity title is shown once in the drawer header, not duplicated inside.
    expect(
      within(drawer).getAllByRole("heading", { name: "The Old Marsh Road" }),
    ).toHaveLength(1);
  });

  it("links an adventure to a campaign without one", async () => {
    const { backend } = openApp(
      {
        ...world,
        "GET /campaigns/{campaign_id}/adventure": {
          adventure: null,
          entities: [],
        },
      },
      paths.prep(ids.owned),
    );
    await screen.findByText(/has no book adventure/);
    await chooseSearchableOption("Book adventure", "Beneath the Reeds");
    await waitFor(() =>
      expect(
        backend.callsTo("PUT /campaigns/{campaign_id}/adventure")[0]?.body,
      ).toEqual({ adventure_id: corpusIds.adventure }),
    );
  });

  it("is closed to players", async () => {
    openApp(world, paths.prep(ids.joined));
    expect(
      await screen.findByText("Adventure prep is for the DM."),
    ).toBeTruthy();
  });
});

describe("Start a campaign from an adventure", () => {
  it("sends the chosen adventure", async () => {
    const { user, backend } = openApp(
      {
        ...world,
        "POST /campaigns": (call) => ({
          id: ids.spare,
          name: (call.body as { name: string }).name,
          dm_name: null,
          created_at: "2026-12-06T00:00:00Z",
        }),
      },
      paths.lobby,
    );
    await user.type(
      await screen.findByRole("textbox", { name: /Campaign name/ }),
      "Reeds",
    );
    await chooseSearchableOption("Book adventure", "Beneath the Reeds");
    await user.click(screen.getByRole("button", { name: "Create campaign" }));
    await waitFor(() =>
      expect(backend.callsTo("POST /campaigns")[0]?.body).toEqual({
        name: "Reeds",
        adventure_id: corpusIds.adventure,
      }),
    );
  });
});
