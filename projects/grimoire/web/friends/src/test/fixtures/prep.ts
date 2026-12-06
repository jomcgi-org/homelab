/** A campaign's linked book adventure, as the DM's prep view reads it. */
import type { CampaignAdventureView } from "../../api/schema";
import type { Routes } from "../backend";
import { corpusAdventure, corpusIds } from "./corpus";
import { entityIds, keeperGrant } from "./knowledge";

export const prepView: CampaignAdventureView = {
  adventure: {
    id: corpusIds.adventure,
    book_id: corpusAdventure.book_id,
    book_display_name: corpusAdventure.book_display_name,
    name: corpusAdventure.name,
    summary: corpusAdventure.summary,
    level_range: corpusAdventure.level_range,
  },
  entities: [
    {
      id: entityIds.keeper,
      name: "Orla Fenn",
      entity_type: "npc",
      category: "lore",
      grants: [
        {
          id: keeperGrant.id,
          player_character_id: keeperGrant.player_character_id,
          grant_scope: keeperGrant.grant_scope,
        },
      ],
    },
    {
      id: entityIds.road,
      name: "The Old Marsh Road",
      entity_type: "location",
      category: "lore",
      grants: [],
    },
  ],
};

export const prepRoutes: Routes = {
  "GET /campaigns/{campaign_id}/adventure": prepView,
  "PUT /campaigns/{campaign_id}/adventure": (call) =>
    (call.body as { adventure_id: string | null }).adventure_id
      ? prepView
      : { adventure: null, entities: [] },
};
