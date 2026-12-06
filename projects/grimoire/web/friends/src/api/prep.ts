/** The DM's prep view of a campaign's book adventure (HOME-1861). */
import { useQuery } from "@tanstack/react-query";
import { api } from "./client";
import { knowledgeKeys } from "./knowledge";

/** Under the knowledge key, so every grant change refreshes it. */
export const prepKey = (campaignId: string) =>
  [...knowledgeKeys.all(campaignId), "adventure"] as const;

export const useCampaignAdventure = (campaignId: string, enabled = true) =>
  useQuery({
    queryKey: prepKey(campaignId),
    queryFn: () =>
      api("GET /campaigns/{campaign_id}/adventure", {
        params: { campaign_id: campaignId },
      }),
    enabled,
  });

export const setCampaignAdventure = (input: {
  campaignId: string;
  adventureId: string | null;
}) =>
  api("PUT /campaigns/{campaign_id}/adventure", {
    params: { campaign_id: input.campaignId },
    body: { adventure_id: input.adventureId },
  });
