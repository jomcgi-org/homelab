import { useState } from "react";
import { useParams } from "react-router";
import { Button } from "@astryxdesign/core/Button";
import { Drawer, DrawerHeader } from "@astryxdesign/core/Drawer";
import { EmptyState } from "@astryxdesign/core/EmptyState";
import { Heading } from "@astryxdesign/core/Heading";
import {
  HStack,
  Layout,
  LayoutContent,
  VStack,
} from "@astryxdesign/core/Layout";
import { List, ListItem } from "@astryxdesign/core/List";
import { Selector } from "@astryxdesign/core/Selector";
import { Text } from "@astryxdesign/core/Text";
import {
  typeLabel,
  useCorpusAdventures,
  useScopeGraph,
} from "../../api/corpus";
import { useEntity } from "../../api/knowledge";
import { useCharacters, useLobby } from "../../api/lobby";
import {
  prepKey,
  setCampaignAdventure,
  useCampaignAdventure,
} from "../../api/prep";
import type { CampaignAdventureView, CharacterView } from "../../api/schema";
import { Loaded } from "../../app/Loaded";
import { Page } from "../../app/Page";
import { paths } from "../../app/paths";
import { useAction } from "../../app/useAction";
import { CorpusGraph } from "../../explore/CorpusGraph";
import { KnowledgeDetails } from "../../knowledge/KnowledgeDetails";
import { EntityReveal } from "../../knowledge/RevealEditor";

/** The types a DM preps first, in this order; the rest follow by name. */
const FIRST = ["npc", "location", "creature"];
const rank = (type: string) => {
  const index = FIRST.indexOf(type);
  return index === -1 ? FIRST.length : index;
};

/**
 * The DM's prep of a campaign's book adventure: its NPCs, places and
 * creatures, who already knows each one, and a reveal to player characters.
 */
export function Prep() {
  const { campaignId = "" } = useParams();
  const lobby = useLobby();
  const campaign = lobby.data?.campaigns.find((row) => row.id === campaignId);
  const isDm = campaign?.role === "dm";
  const back = { href: paths.lobby, label: "Back to Grimoire" };
  return (
    <Page
      title="Adventure prep"
      eyebrow={campaign?.name}
      back={back}
      width={1000}
    >
      <Loaded query={lobby} what="your campaigns">
        {() =>
          isDm ? (
            <PrepBody campaignId={campaignId} />
          ) : (
            <EmptyState
              title="Adventure prep is for the DM."
              actions={<Button label={back.label} href={back.href} />}
            />
          )
        }
      </Loaded>
    </Page>
  );
}

function PrepBody({ campaignId }: { campaignId: string }) {
  const prep = useCampaignAdventure(campaignId);
  const characters = useCharacters(campaignId);
  return (
    <Loaded query={prep} what="the adventure">
      {(view) =>
        view.adventure ? (
          <AdventurePrep
            campaignId={campaignId}
            view={view}
            characters={characters.data ?? []}
          />
        ) : (
          <ChooseAdventure campaignId={campaignId} />
        )
      }
    </Loaded>
  );
}

function ChooseAdventure({
  campaignId,
  current = null,
}: {
  campaignId: string;
  current?: string | null;
}) {
  const adventures = useCorpusAdventures();
  const link = useAction(setCampaignAdventure, {
    invalidate: [prepKey(campaignId)],
    success: (_result, input) =>
      input.adventureId ? "Adventure linked." : "Adventure unlinked.",
  });
  return (
    <VStack gap={3}>
      {current === null && (
        <Text type="body" color="secondary">
          This campaign has no book adventure. Link one to prep its NPCs, places
          and creatures here.
        </Text>
      )}
      <HStack gap={2} vAlign="end" wrap="wrap">
        <Selector
          label="Book adventure"
          options={(adventures.data ?? []).map((adventure) => ({
            value: adventure.id,
            label: adventure.name,
            description: adventure.book_display_name ?? undefined,
          }))}
          value={current ?? undefined}
          onChange={(value) =>
            value &&
            value !== current &&
            link.run({ campaignId, adventureId: value })
          }
          hasSearch
          searchPlaceholder="Find an adventure"
          isLoading={adventures.isLoading || link.isPending}
          presentation="adaptive"
          width={360}
        />
        {current !== null && (
          <Button
            label="Unlink"
            variant="ghost"
            isDisabled={link.isPending}
            onClick={() => link.run({ campaignId, adventureId: null })}
          />
        )}
      </HStack>
    </VStack>
  );
}

function AdventurePrep({
  campaignId,
  view,
  characters,
}: {
  campaignId: string;
  view: CampaignAdventureView;
  characters: CharacterView[];
}) {
  const adventure = view.adventure!;
  const [open, setOpen] = useState<string | null>(null);
  const graph = useScopeGraph(`adventure:${adventure.id}`, "everything");
  const types = [...new Set(view.entities.map((e) => e.entity_type))].sort(
    (a, b) => rank(a) - rank(b) || a.localeCompare(b),
  );
  const nameOf = (id: string) =>
    characters.find((pc) => pc.id === id)?.character_name ?? "a character";
  return (
    <VStack gap={6}>
      <VStack gap={2}>
        <Heading level={2}>{adventure.name}</Heading>
        <Text type="label" color="secondary">
          {[
            adventure.book_display_name,
            adventure.level_range && `Levels ${adventure.level_range}`,
          ]
            .filter(Boolean)
            .join(" · ")}
        </Text>
        {adventure.summary && <Text type="body">{adventure.summary}</Text>}
        <HStack gap={2} wrap="wrap">
          <Button
            label="Open session"
            variant="primary"
            href={paths.session(campaignId)}
          />
          <Button
            label="Open in the explorer"
            href={paths.corpusAdventure(adventure.id)}
          />
        </HStack>
      </VStack>
      {graph.data && graph.data.nodes.length > 1 && (
        <CorpusGraph
          nodes={graph.data.nodes}
          edges={graph.data.edges}
          onSelect={setOpen}
          label={`Graph of ${graph.data.nodes.length} entities of this adventure`}
        />
      )}
      {types.map((type) => {
        const entities = view.entities.filter((e) => e.entity_type === type);
        return (
          <VStack gap={2} key={type}>
            <Heading level={3}>
              {typeLabel(type)} ({entities.length})
            </Heading>
            <List hasDividers density="compact">
              {entities.map((entity) => (
                <ListItem
                  key={entity.id}
                  label={entity.name}
                  description={
                    entity.grants.length === 0
                      ? "No player knows this yet."
                      : `Known to ${entity.grants
                          .map((grant) => nameOf(grant.player_character_id))
                          .join(", ")}`
                  }
                  endContent={
                    <Button
                      label={`Reveal ${entity.name}`}
                      size="sm"
                      onClick={() => setOpen(entity.id)}
                    >
                      Reveal
                    </Button>
                  }
                />
              ))}
            </List>
          </VStack>
        );
      })}
      <VStack gap={2}>
        <Heading level={3}>Change the adventure</Heading>
        <ChooseAdventure campaignId={campaignId} current={adventure.id} />
      </VStack>
      <Drawer
        isOpen={open !== null}
        onOpenChange={(isOpen) => !isOpen && setOpen(null)}
        label="Reveal to players"
      >
        {open !== null && (
          <RevealDrawer
            key={open}
            campaignId={campaignId}
            entityId={open}
            characters={characters}
            onClose={() => setOpen(null)}
          />
        )}
      </Drawer>
    </VStack>
  );
}

function RevealDrawer({
  campaignId,
  entityId,
  characters,
  onClose,
}: {
  campaignId: string;
  entityId: string;
  characters: CharacterView[];
  onClose: () => void;
}) {
  const entity = useEntity(campaignId, entityId);
  return (
    <Layout
      header={
        <DrawerHeader
          title={entity.data?.name ?? "Reveal"}
          subtitle={entity.data && typeLabel(entity.data.entity_type)}
          onOpenChange={(isOpen) => !isOpen && onClose()}
        />
      }
      content={
        <LayoutContent>
          <Loaded query={entity} what="this entity">
            {(loaded) => (
              <VStack gap={5}>
                <EntityReveal
                  campaignId={campaignId}
                  entity={loaded}
                  characters={characters}
                  showTitle={false}
                />
                <KnowledgeDetails entity={loaded} />
              </VStack>
            )}
          </Loaded>
        </LayoutContent>
      }
    />
  );
}
