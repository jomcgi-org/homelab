/**
 * A complete fixture backend: every route a screen calls, answered with
 * invented data. The fixture preview mounts the real app against `createWorld()`
 * (stateful in-memory routes), so every screen can be interactively playtested
 * with no backend and no sign-in. Unit tests share the deterministic `world`.
 */
import type {
  BulkGrantRequest,
  CampaignCreateRequest,
  GameSessionUpdateRequest,
  GameSessionView,
  GrantUpdateRequest,
  GrantView,
  InvitationView,
  IssueRequest,
  LinkView,
  RollRequest,
  SessionEventRequest,
  SessionEventView,
} from "../api/schema";
import type { TurnOrder } from "../api/session";
import type { OtherRoutes, Routes } from "./backend";
import { characters, ids, invitation, lobby, members } from "./fixtures";
import { corpusRoutes } from "./fixtures/corpus";
import { feedbackRoutes } from "./fixtures/feedback";
import { handoutsRoutes } from "./fixtures/handouts";
import { inventoryRoutes } from "./fixtures/inventory";
import { joinOther } from "./fixtures/join";
import { journalRoutes } from "./fixtures/journal";
import { dmEntities, keeperGrant, knowledgeRoutes } from "./fixtures/knowledge";
import { notesBackend, notesRoutes } from "./fixtures/notes";
import { platformOther } from "./fixtures/platform";
import { prepRoutes, prepView } from "./fixtures/prep";
import {
  activeSession,
  event as makeEvent,
  sessionId,
  sessionRoutes,
  story,
} from "./fixtures/session";
import { sheetsRoutes } from "./fixtures/sheets";
import {
  dmOrder,
  emptyOrder,
  playerOrder,
  turnsRoutes,
} from "./fixtures/turns";

const sampleLink: LinkView = {
  id: "f1111111-1111-4111-8111-111111111111",
  campaign_id: ids.owned,
  campaign_name: "The Sunless Citadel",
  invitee_email: "wren@example.test",
  status: "pending",
  enrollment_cleanup_pending: false,
  expires_at: "2026-11-18T12:00:00Z",
};

const pastSession: GameSessionView = {
  id: "55555555-5555-4555-8555-555555555550",
  campaign_id: ids.owned,
  status: "ended",
  started_at: "2026-11-03T19:00:00Z",
  ended_at: "2026-11-03T22:15:00Z",
};

/** Evaluates a simple dice expression for the in-memory fixture preview. */
function evalPreviewRoll(formula: string) {
  const clean = formula.trim().toLowerCase().replace(/\s+/g, "");
  const match =
    /^(\d*)d(\d+)(adv|dis|kh\d+|kl\d+|dl\d+|dh\d+)?([+-]\d+)?$/.exec(clean);
  if (!match) {
    return {
      formula: clean || "1d20",
      total: 14,
      rolls: [14],
      kept: [14],
      modifier: 0,
    };
  }
  const count = Math.min(20, Math.max(1, Number(match[1] || 1)));
  const sides = Math.min(1000, Math.max(2, Number(match[2])));
  const mode = match[3] ?? "";
  const mod = Number(match[4] || 0);
  const drawCount = mode === "adv" || mode === "dis" ? 2 : count;
  const rolls = Array.from(
    { length: drawCount },
    () => Math.floor(Math.random() * sides) + 1,
  );
  let kept = [...rolls];
  if (mode === "adv") kept = [Math.max(...rolls)];
  else if (mode === "dis") kept = [Math.min(...rolls)];
  else if (mode.startsWith("kh"))
    kept = [...rolls].sort((a, b) => b - a).slice(0, Number(mode.slice(2)));
  else if (mode.startsWith("kl"))
    kept = [...rolls].sort((a, b) => a - b).slice(0, Number(mode.slice(2)));
  else if (mode.startsWith("dl"))
    kept = [...rolls].sort((a, b) => a - b).slice(Number(mode.slice(2)));
  else if (mode.startsWith("dh"))
    kept = [...rolls].sort((a, b) => b - a).slice(Number(mode.slice(2)));
  const total = kept.reduce((sum, n) => sum + n, 0) + mod;
  return { formula: clean, total, rolls, kept, modifier: mod };
}

export const world: Routes = {
  "GET /lobby": lobby(),
  "GET /campaigns/{campaign_id}/members": members,
  "GET /campaigns/{campaign_id}/characters": characters,
  "GET /campaigns/{campaign_id}/invitations": [
    { ...invitation, invitee_email: "wren@example.test" },
  ],
  "GET /campaigns/{campaign_id}/join-links": [sampleLink],
  ...corpusRoutes,
  ...sessionRoutes,
  ...feedbackRoutes,
  ...handoutsRoutes,
  ...inventoryRoutes,
  ...journalRoutes,
  ...knowledgeRoutes,
  ...notesRoutes,
  ...prepRoutes,
  ...sheetsRoutes,
  ...turnsRoutes,
};

/** Stateful fixture backend for the interactive preview (`preview/main.tsx`). */
export function createWorld(): Routes {
  let seq = 100;
  let lobbyState = lobby();
  const sessionsByCampaign = new Map<string, GameSessionView[]>([
    [ids.owned, [activeSession, pastSession]],
    [ids.joined, [{ ...activeSession, campaign_id: ids.joined }]],
    [ids.seatless, [{ ...activeSession, campaign_id: ids.seatless }]],
  ]);
  const eventsBySession = new Map<string, SessionEventView[]>([
    [sessionId, [...story]],
    [
      pastSession.id,
      [
        makeEvent({
          id: "e0000000-0000-4000-8000-000000000099",
          session_id: pastSession.id,
          seq: 1,
          kind: "narration",
          body: {
            text: "The party agreed to meet Orla Fenn at dusk.",
            speaker_key: "narrator",
          },
        }),
      ],
    ],
  ]);
  const orderByCampaign = new Map<string, TurnOrder>([
    [ids.owned, { ...dmOrder, entries: [...(dmOrder.entries ?? [])] }],
    [ids.joined, { ...playerOrder, entries: [...(playerOrder.entries ?? [])] }],
  ]);
  const grantsState: GrantView[] = [{ ...keeperGrant }];
  const invitationsState: InvitationView[] = [
    { ...invitation, invitee_email: "wren@example.test" },
  ];
  const linksState: LinkView[] = [{ ...sampleLink }];

  const getSessions = (campaignId: string) =>
    sessionsByCampaign.get(campaignId) ?? [];

  const getEvents = (sid: string) => eventsBySession.get(sid) ?? [];

  const withEntityGrants = () =>
    dmEntities.map((row) => ({
      ...row,
      grants: grantsState
        .filter((grant) => grant.entity_id === row.id)
        .map((grant) => ({
          id: grant.id,
          player_character_id: grant.player_character_id,
          grant_scope: grant.grant_scope,
          revealed_details: grant.revealed_details ?? null,
        })),
    }));

  const actorLabelFor = (campaignId: string): string => {
    const campaign = lobbyState.campaigns.find((row) => row.id === campaignId);
    if (!campaign || campaign.role === "dm") return campaign?.dm_name || "DM";
    return campaign.character_name || "Player";
  };

  const recipientLabelsFor = (
    audience: string | undefined,
    pcIds: string[] | undefined,
  ): string[] => {
    if (audience !== "pcs" || !pcIds?.length) return [];
    return pcIds
      .map((id) => characters.find((row) => row.id === id)?.character_name)
      .filter((name): name is string => Boolean(name));
  };

  return {
    ...world,
    ...notesBackend(),
    "GET /lobby": () => lobbyState,
    "POST /campaigns": (call) => {
      const body = call.body as CampaignCreateRequest;
      const id = `11111111-1111-4111-8111-${String(++seq).padStart(12, "0")}`;
      const created = {
        id,
        name: body.name,
        dm_name: lobbyState.user.display_name,
        created_at: new Date().toISOString(),
        role: "dm" as const,
        is_owner: true,
        player_character_id: null,
        character_name: null,
      };
      lobbyState = {
        ...lobbyState,
        campaigns: [...lobbyState.campaigns, created],
      };
      sessionsByCampaign.set(id, []);
      return {
        id,
        name: body.name,
        dm_name: created.dm_name,
        created_at: created.created_at,
      };
    },
    "POST /invitations/{invitation_id}/{decision}": (call) => {
      const invite = lobbyState.invitations.find(
        (row) => row.id === call.params.invitation_id,
      );
      lobbyState = {
        ...lobbyState,
        invitations: lobbyState.invitations.filter(
          (row) => row.id !== call.params.invitation_id,
        ),
        ...(call.params.decision === "accept" && invite
          ? {
              campaigns: [
                ...lobbyState.campaigns,
                {
                  id: invite.campaign_id,
                  name: invite.campaign_name,
                  dm_name: "DM",
                  created_at: new Date().toISOString(),
                  role: "player" as const,
                  is_owner: false,
                  player_character_id: null,
                  character_name: null,
                },
              ],
            }
          : {}),
      };
      return {
        ...(invite ?? invitation),
        status: call.params.decision === "accept" ? "accepted" : "declined",
      };
    },
    "GET /campaigns/{campaign_id}/invitations": () => invitationsState,
    "POST /campaigns/{campaign_id}/invitations": (call) => {
      const email = (call.body as { email: string }).email;
      const created: InvitationView = {
        id: `ee000000-0000-4000-8000-${String(++seq).padStart(12, "0")}`,
        campaign_id: call.params.campaign_id!,
        campaign_name: "The Sunless Citadel",
        invitee_email: email,
        status: "pending",
      };
      invitationsState.push(created);
      return created;
    },
    "DELETE /campaigns/{campaign_id}/invitations/{invitation_id}": (call) => {
      const idx = invitationsState.findIndex(
        (row) => row.id === call.params.invitation_id,
      );
      if (idx >= 0) invitationsState.splice(idx, 1);
      return undefined;
    },
    "GET /campaigns/{campaign_id}/join-links": () => linksState,
    "POST /campaigns/{campaign_id}/join-links": (call) => {
      const body = call.body as IssueRequest;
      const created: LinkView = {
        id: `f1000000-0000-4000-8000-${String(++seq).padStart(12, "0")}`,
        campaign_id: call.params.campaign_id!,
        campaign_name: "The Sunless Citadel",
        invitee_email: body.email,
        status: "pending",
        enrollment_cleanup_pending: false,
        expires_at: new Date(Date.now() + 7 * 86400_000).toISOString(),
      };
      linksState.unshift(created);
      return { ...created, token: `preview-token-${seq}` };
    },
    "DELETE /campaigns/{campaign_id}/join-links/{link_id}": (call) => {
      const idx = linksState.findIndex((row) => row.id === call.params.link_id);
      if (idx >= 0) linksState.splice(idx, 1);
      return undefined;
    },
    "GET /campaigns/{campaign_id}/sessions": (call) =>
      getSessions(call.params.campaign_id!),
    "POST /campaigns/{campaign_id}/sessions": (call) => {
      const cid = call.params.campaign_id!;
      const created: GameSessionView = {
        id: `55555555-5555-4555-8555-${String(++seq).padStart(12, "0")}`,
        campaign_id: cid,
        status: "active",
        started_at: new Date().toISOString(),
        ended_at: null,
      };
      sessionsByCampaign.set(cid, [created, ...getSessions(cid)]);
      eventsBySession.set(created.id, []);
      return created;
    },
    "PATCH /campaigns/{campaign_id}/sessions/{session_id}": (call) => {
      const cid = call.params.campaign_id!;
      const body = call.body as GameSessionUpdateRequest;
      const list = getSessions(cid).map((row) =>
        row.id === call.params.session_id
          ? {
              ...row,
              status: body.status,
              ended_at:
                body.status === "ended" ? new Date().toISOString() : null,
            }
          : row,
      );
      sessionsByCampaign.set(cid, list);
      return list.find((row) => row.id === call.params.session_id)!;
    },
    "GET /campaigns/{campaign_id}/sessions/{session_id}/events": (call) => {
      const after = Number(call.query.get("after") ?? 0);
      return getEvents(call.params.session_id!).filter(
        (row) => row.seq > after,
      );
    },
    "POST /campaigns/{campaign_id}/sessions/{session_id}/events": (call) => {
      const cid = call.params.campaign_id!;
      const sid = call.params.session_id!;
      const body = call.body as SessionEventRequest;
      const list = getEvents(sid);
      const audience = body.audience ?? "table";
      const audiencePcIds = body.audience_pc_ids ?? [];
      const next = makeEvent({
        campaign_id: cid,
        session_id: sid,
        seq: (list.at(-1)?.seq ?? 0) + 1,
        kind: body.kind,
        audience,
        audience_pc_ids: audiencePcIds,
        author_label: actorLabelFor(cid),
        recipient_labels: recipientLabelsFor(audience, audiencePcIds),
        created_at: new Date().toISOString(),
        body: body.body ?? {},
      });
      eventsBySession.set(sid, [...list, next]);
      return next;
    },
    "POST /campaigns/{campaign_id}/sessions/{session_id}/rolls": (call) => {
      const cid = call.params.campaign_id!;
      const sid = call.params.session_id!;
      const body = call.body as RollRequest;
      const list = getEvents(sid);
      const rolled = evalPreviewRoll(body.formula);
      const next = makeEvent({
        campaign_id: cid,
        session_id: sid,
        seq: (list.at(-1)?.seq ?? 0) + 1,
        kind: "roll",
        audience:
          body.visibility === "table"
            ? "table"
            : body.visibility === "dm"
              ? "dm"
              : "dm",
        author_label: actorLabelFor(cid),
        created_at: new Date().toISOString(),
        body: { ...rolled, label: body.label ?? "" },
      });
      eventsBySession.set(sid, [...list, next]);
      return next;
    },
    "GET /campaigns/{campaign_id}/sessions/{session_id}/initiative": (call) =>
      (orderByCampaign.get(call.params.campaign_id!) ?? emptyOrder) as Record<
        string,
        unknown
      >,
    "PUT /campaigns/{campaign_id}/sessions/{session_id}/initiative": (call) => {
      const next = call.body as TurnOrder;
      orderByCampaign.set(call.params.campaign_id!, next);
      return (next ?? emptyOrder) as Record<string, unknown>;
    },
    "POST /campaigns/{campaign_id}/sessions/{session_id}/initiative/advance": (
      call,
    ) => {
      const cid = call.params.campaign_id!;
      const current = orderByCampaign.get(cid);
      const entries = current?.entries ?? [];
      if (entries.length === 0) return emptyOrder as Record<string, unknown>;
      const direction = (call.body as { direction?: string })?.direction;
      const idx = current?.active_index ?? 0;
      let round = current?.round ?? 1;
      let nextIdx = idx;
      if (direction === "previous") {
        nextIdx = idx - 1;
        if (nextIdx < 0) {
          nextIdx = entries.length - 1;
          round = Math.max(1, round - 1);
        }
      } else {
        nextIdx = idx + 1;
        if (nextIdx >= entries.length) {
          nextIdx = 0;
          round += 1;
        }
      }
      const next = { ...current, active_index: nextIdx, round };
      orderByCampaign.set(cid, next);
      return next as Record<string, unknown>;
    },
    "DELETE /campaigns/{campaign_id}/sessions/{session_id}/initiative": (
      call,
    ) => {
      orderByCampaign.set(call.params.campaign_id!, emptyOrder);
      return emptyOrder as Record<string, unknown>;
    },
    "GET /campaigns/{campaign_id}/grants": () => [...grantsState],
    "GET /campaigns/{campaign_id}/entities/{entity_id}": (call) => {
      const found = withEntityGrants().find(
        (row) => row.id === call.params.entity_id,
      );
      if (found) return found;
      return (
        knowledgeRoutes[
          "GET /campaigns/{campaign_id}/entities/{entity_id}"
        ] as (c: typeof call) => unknown
      )(call) as Record<string, unknown>;
    },
    "GET /campaigns/{campaign_id}/adventure": () => ({
      ...prepView,
      entities: prepView.entities.map((item) => ({
        ...item,
        grants: grantsState
          .filter((grant) => grant.entity_id === item.id)
          .map((grant) => ({
            id: grant.id,
            player_character_id: grant.player_character_id,
            grant_scope: grant.grant_scope,
          })),
      })),
    }),
    "POST /campaigns/{campaign_id}/grants/bulk": (call) => {
      const body = call.body as BulkGrantRequest;
      const added = body.grants.map((item) => {
        const grant: GrantView = {
          id: `7a000000-0000-4000-8000-${String(++seq).padStart(12, "0")}`,
          campaign_id: call.params.campaign_id!,
          entity_id: item.entity_id,
          player_character_id: item.player_character_id,
          grant_scope: item.grant_scope,
          revealed_details: item.revealed_details ?? null,
          granted_in_session: sessionId,
          created_at: new Date().toISOString(),
        };
        grantsState.push(grant);
        return grant;
      });
      return added;
    },
    "PATCH /campaigns/{campaign_id}/grants/{grant_id}": (call) => {
      const body = call.body as GrantUpdateRequest;
      const idx = grantsState.findIndex(
        (row) => row.id === call.params.grant_id,
      );
      if (idx >= 0) {
        grantsState[idx] = {
          ...grantsState[idx]!,
          grant_scope: body.grant_scope ?? grantsState[idx]!.grant_scope,
          revealed_details:
            body.revealed_details !== undefined
              ? body.revealed_details
              : grantsState[idx]!.revealed_details,
        };
        return grantsState[idx]!;
      }
      return keeperGrant;
    },
    "DELETE /campaigns/{campaign_id}/grants/{grant_id}": (call) => {
      const idx = grantsState.findIndex(
        (row) => row.id === call.params.grant_id,
      );
      if (idx >= 0) grantsState.splice(idx, 1);
      return undefined;
    },
  };
}

/** The endpoints outside the Grimoire API: the join landing and accounts. */
export const worldOther: OtherRoutes = { ...joinOther, ...platformOther };
