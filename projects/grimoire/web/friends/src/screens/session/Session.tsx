import { useEffect, useId, useRef, useState, type RefObject } from "react";
import { useLocation, useParams, useSearchParams } from "react-router";
import { AlertDialog } from "@astryxdesign/core/AlertDialog";
import { Banner } from "@astryxdesign/core/Banner";
import { Button } from "@astryxdesign/core/Button";
import { Card } from "@astryxdesign/core/Card";
import { Collapsible } from "@astryxdesign/core/Collapsible";
import { Dialog, DialogHeader } from "@astryxdesign/core/Dialog";
import { EmptyState } from "@astryxdesign/core/EmptyState";
import { Heading } from "@astryxdesign/core/Heading";
import {
  HStack,
  Layout,
  LayoutContent,
  VStack,
} from "@astryxdesign/core/Layout";
import { Link } from "@astryxdesign/core/Link";
import {
  MetadataList,
  MetadataListItem,
} from "@astryxdesign/core/MetadataList";
import {
  SegmentedControl,
  SegmentedControlItem,
} from "@astryxdesign/core/SegmentedControl";
import { Selector } from "@astryxdesign/core/Selector";
import { Skeleton } from "@astryxdesign/core/Skeleton";
import { StatusDot } from "@astryxdesign/core/StatusDot";
import { Tab, TabList } from "@astryxdesign/core/TabList";
import { Text } from "@astryxdesign/core/Text";
import { errorMessage } from "../../api/client";
import { pinEvent } from "../../api/notes";
import {
  afterCommand,
  sessionKeys,
  setSessionStatus,
  startSession,
  useJournal,
  type SessionEvent,
  type TurnOrder,
} from "../../api/session";
import { ABILITIES } from "../../api/sheets";
import { advanceInitiative } from "../../api/turns";
import { Loaded } from "../../app/Loaded";
import { Page } from "../../app/Page";
import { paths } from "../../app/paths";
import { useAction } from "../../app/useAction";
import { useSignIn } from "../../app/useSignIn";
import { HandoutComposer } from "../../handouts/HandoutComposer";
import {
  InventoryPanel,
  type InventoryPrefill,
} from "../../inventory/InventoryPanel";
import { JournalPanel, type JournalView } from "../../journal/JournalPanel";
import { KnowledgeDrawer } from "../../knowledge/KnowledgeDrawer";
import { KnowledgeSearch } from "../../knowledge/KnowledgeSearch";
import { RevealPanel } from "../../knowledge/RevealPanel";
import { SessionNotesPanel } from "../../notes/SessionNotesPanel";
import { InitiativeEditor } from "../../turns/InitiativeEditor";
import { TurnStrip } from "../../turns/TurnStrip";
import { YourTurnBanner } from "../../turns/YourTurnBanner";
import { ReadAloud } from "../../voices/ReadAloud";
import { VoicePresets } from "../../voices/VoicePresets";
import { Composer, type ComposerMemory, type ReplyTarget } from "./Composer";
import { DiceTray } from "./DiceTray";
import { Feed } from "./Feed";
import "./session.css";
import type { TableCharacter } from "./table";
import { useFollowFeed } from "./useFollowFeed";
import { useTable, type Table } from "./useTable";

type TabName = "story" | "notes" | "inventory" | "journal";

const signed = (value: number) => (value >= 0 ? `+${value}` : String(value));

const eventIdFromHash = (hash: string): string | null => {
  if (!hash.startsWith("#event-")) return null;
  try {
    return decodeURIComponent(hash.slice(7));
  } catch {
    return null;
  }
};

/** The live table for one campaign: the story feed and everything around it. */
export function Session() {
  const { campaignId = "" } = useParams();
  const [search, setSearch] = useSearchParams();
  const composerMemory = useRef<ComposerMemory | null>(null);
  const state = useTable(campaignId, search.get("session"));
  const back = { href: paths.lobby, label: "Your campaigns" };

  if (state.status === "ready")
    return (
      <TableView
        table={state.table}
        composerMemory={composerMemory}
        onSelectSession={(nextId) => setSearch({ session: nextId })}
      />
    );
  return (
    <Page title="Session" back={back} width={1100}>
      {state.status === "loading" ? (
        <VStack gap={2} aria-busy="true">
          <Skeleton width="40%" height={24} />
          <Skeleton width="100%" height={120} />
        </VStack>
      ) : state.status === "error" ? (
        <EmptyState
          title="Could not open the session"
          description={errorMessage(state.error)}
          actions={<Button label="Try again" onClick={state.retry} />}
        />
      ) : (
        <EmptyState
          title={
            state.status === "not-member"
              ? "You are not a member of this campaign"
              : "Session not found"
          }
          actions={<Button label="Your campaigns" href={paths.lobby} />}
        />
      )}
    </Page>
  );
}

/** A player without the DM's order can still follow the latest turn event. */
function turnOrder(table: Table): TurnOrder {
  if (table.initiative?.entries?.length) return table.initiative;
  if (table.viewer.dm) return table.initiative;
  const last = table.events
    .filter((event) => event.kind === "turn" && !event.retracted_at)
    .at(-1);
  return (last?.body as TurnOrder | undefined) ?? null;
}

function TableView({
  table,
  composerMemory,
  onSelectSession,
}: {
  table: Table;
  composerMemory: RefObject<ComposerMemory | null>;
  onSelectSession: (sessionId: string) => void;
}) {
  const { viewer, session, sessions, characters } = table;
  const campaignId = viewer.campaign.id;
  const dm = viewer.dm;
  const seatless = !dm && !viewer.campaign.player_character_id;
  const playing = session !== null && session.status !== "ended";
  const { hash } = useLocation();
  const [tab, setTab] = useState<TabName>("story");
  const sectionId = useId();
  const [entity, setEntity] = useState<string | null>(null);
  const [journalView, setJournalView] = useState<JournalView>("mine");
  const [prefill, setPrefill] = useState<InventoryPrefill | null>(null);
  const [reply, setReply] = useState<ReplyTarget | null>(null);
  const [ending, setEnding] = useState(false);
  const [tool, setTool] = useState<"dice" | "handout" | null>(null);
  const [pendingEventId, setPendingEventId] = useState<string | null>(() =>
    eventIdFromHash(hash),
  );
  const { behind, toLatest } = useFollowFeed(
    table.events.length,
    tab === "story",
  );
  const journal = useJournal(
    campaignId,
    session,
    journalView,
    tab === "journal",
  );
  const signInState = useSignIn();
  const connection =
    signInState === "signed-out"
      ? "Signed out"
      : signInState === "reconnecting" || !table.feedLive
        ? "Reconnecting"
        : "Live";

  const invalidate = afterCommand(campaignId, session?.id);
  const start = useAction(startSession, { invalidate });
  const setStatus = useAction(setSessionStatus, {
    invalidate,
    onSuccess: () => setEnding(false),
  });
  const advance = useAction(advanceInitiative, {
    invalidate: session ? [sessionKeys.session(campaignId, session.id)] : [],
  });
  const pin = useAction(pinEvent, {
    invalidate: [["campaign", campaignId, "notes"]],
    success: "Pinned to your notes.",
    onSuccess: () => setTab("notes"),
  });

  useEffect(() => {
    const hashEvent = eventIdFromHash(hash);
    if (hashEvent) {
      setTab("story");
      setPendingEventId(hashEvent);
    }
  }, [hash]);

  useEffect(() => {
    if (!pendingEventId || tab !== "story") return;
    if (!table.events.some((item) => item.id === pendingEventId)) return;
    const target = pendingEventId;
    const frame = requestAnimationFrame(() => {
      const element = document.getElementById(`event-${target}`);
      if (element) {
        element.scrollIntoView?.({ block: "center" });
        setPendingEventId((current) => (current === target ? null : current));
      }
    });
    return () => cancelAnimationFrame(frame);
  }, [pendingEventId, tab, table.events]);

  const showEvent = (eventId: string, targetSessionId?: string) => {
    setTab("story");
    setPendingEventId(eventId);
    if (targetSessionId && targetSessionId !== session?.id)
      onSelectSession(targetSessionId);
  };
  const order = turnOrder(table);
  const ownCharacterIds = dm ? [] : characters.map((row) => row.id);
  const canQuickAdvance =
    dm && playing && session !== null && (order?.entries?.length ?? 0) > 0;

  return (
    <Page
      title={viewer.campaign.name}
      eyebrow={
        dm ? "Dungeon master" : (characters[0]?.character_name ?? "Player")
      }
      back={{ href: paths.lobby, label: "Your campaigns" }}
      width={1100}
      actions={
        <HStack gap={3} vAlign="center" wrap="wrap">
          {sessions.length > 1 && session && (
            <Selector
              label="Session"
              isLabelHidden
              options={sessions.map((row, index) => ({
                value: row.id,
                label: `Session ${sessions.length - index} · ${new Date(row.started_at).toLocaleDateString()} · ${row.status}`,
              }))}
              value={session.id}
              onChange={(value) => value && onSelectSession(value)}
              width={240}
            />
          )}
          <Text type="label" color="secondary">
            {session ? session.status : "Not started"}
          </Text>
          <StatusDot
            variant={connection === "Live" ? "success" : "warning"}
            label={`Session connection: ${connection}`}
          />
          <Text type="label">{connection}</Text>
        </HStack>
      }
    >
      {seatless && (
        <Banner
          status="info"
          title="You do not have a character in this campaign yet"
          description="Create a character in your campaign lobby to use sheet rolls, private actions, and character notes."
          endContent={
            <Button label="Create in lobby" size="sm" href={paths.lobby} />
          }
          collapsible={false}
        />
      )}
      <ReadAloud
        key={`${campaignId}:${session?.id}`}
        campaignId={campaignId}
        role={viewer.campaign.role}
        characterId={viewer.campaign.player_character_id}
        events={table.events}
        voices={table.voices}
      />
      <KnowledgeSearch
        campaignId={campaignId}
        dm={dm}
        onOpenKnowledge={setEntity}
        onShowEvent={showEvent}
      />
      <TabList
        role="tablist"
        aria-label="Session sections"
        value={tab}
        onChange={(value) => setTab(value as TabName)}
      >
        <Tab
          id={`${sectionId}-story-tab`}
          value="story"
          label="Story"
          panelId={`${sectionId}-story-panel`}
        />
        <Tab
          id={`${sectionId}-notes-tab`}
          value="notes"
          label="Notes"
          panelId={`${sectionId}-notes-panel`}
        />
        <Tab
          id={`${sectionId}-inventory-tab`}
          value="inventory"
          label="Inventory"
          panelId={`${sectionId}-inventory-panel`}
        />
        <Tab
          id={`${sectionId}-journal-tab`}
          value="journal"
          label="Journal"
          panelId={`${sectionId}-journal-panel`}
        />
      </TabList>

      <div
        id={`${sectionId}-inventory-panel`}
        role="tabpanel"
        aria-labelledby={`${sectionId}-inventory-tab`}
        tabIndex={tab === "inventory" ? 0 : -1}
        hidden={tab !== "inventory"}
      >
        {tab === "inventory" && (
          <InventoryPanel
            campaignId={campaignId}
            dm={dm}
            characters={characters}
            prefill={prefill}
            onOpenKnowledge={setEntity}
          />
        )}
      </div>
      {/* Notes stay mounted so an unsaved note survives a tab switch. */}
      <div
        id={`${sectionId}-notes-panel`}
        role="tabpanel"
        aria-labelledby={`${sectionId}-notes-tab`}
        tabIndex={tab === "notes" ? 0 : -1}
        hidden={tab !== "notes"}
      >
        <SessionNotesPanel
          campaignId={campaignId}
          dm={dm}
          onShowEvent={showEvent}
          onOpenKnowledge={setEntity}
        />
      </div>
      <div
        id={`${sectionId}-journal-panel`}
        role="tabpanel"
        aria-labelledby={`${sectionId}-journal-tab`}
        tabIndex={tab === "journal" ? 0 : -1}
        hidden={tab !== "journal"}
      >
        {tab === "journal" &&
          (session ? (
            <VStack gap={5} as="section" aria-label="Session journal">
              <HStack>
                <SegmentedControl
                  label="Journal audience"
                  value={journalView}
                  onChange={(value) => setJournalView(value as JournalView)}
                >
                  <SegmentedControlItem value="mine" label="Mine" />
                  <SegmentedControlItem value="party" label="Party" />
                </SegmentedControl>
              </HStack>
              <Loaded query={journal} what="the journal">
                {(data) => (
                  <JournalPanel
                    journal={data}
                    view={journalView}
                    showViewToggle={false}
                    regionLabel={null}
                    onShowEvent={showEvent}
                    onOpenKnowledge={setEntity}
                    characterNames={Object.fromEntries(
                      characters.map((row) => [row.id, row.character_name]),
                    )}
                  />
                )}
              </Loaded>
            </VStack>
          ) : (
            <Text type="body" color="secondary">
              Your journal starts when the session does.
            </Text>
          ))}
      </div>
      <div
        id={`${sectionId}-story-panel`}
        role="tabpanel"
        aria-labelledby={`${sectionId}-story-tab`}
        tabIndex={tab === "story" ? 0 : -1}
        className="table-layout"
        hidden={tab !== "story"}
      >
        <VStack gap={4}>
          {!dm && (
            <YourTurnBanner order={order} characterIds={ownCharacterIds} />
          )}
          <TurnStrip
            order={order}
            dm={dm}
            busy={advance.isPending}
            onPrevious={
              canQuickAdvance
                ? () =>
                    advance.run({
                      campaignId,
                      sessionId: session!.id,
                      direction: "previous",
                      from: table.initiative,
                    })
                : undefined
            }
            onNext={
              canQuickAdvance
                ? () =>
                    advance.run({
                      campaignId,
                      sessionId: session!.id,
                      direction: "next",
                      from: table.initiative,
                    })
                : undefined
            }
          />
          {dm && playing && session && (
            <Collapsible
              defaultIsOpen={false}
              trigger={<Text type="label">Initiative order</Text>}
            >
              <InitiativeEditor
                campaignId={campaignId}
                sessionId={session.id}
                initiative={table.initiative}
                characters={characters}
                events={table.events}
                members={table.members}
              />
            </Collapsible>
          )}
          <Feed
            table={table}
            playing={playing}
            onReply={setReply}
            pinPending={pin.isPending}
            onPin={(event: SessionEvent) =>
              pin.run({ campaignId, eventId: event.id })
            }
            onGiveItem={(next) => {
              setPrefill(next);
              setTab("inventory");
            }}
            onOpenKnowledge={setEntity}
          />
          {session && !playing && (
            <Text type="body" color="secondary">
              This session has ended. Your story is saved here.
            </Text>
          )}
          {playing && session && (
            <div className="table-dock">
              {behind > 0 && (
                <Button
                  label={`${behind} new below`}
                  size="sm"
                  onClick={toLatest}
                />
              )}
              <Composer
                memory={composerMemory}
                table={table}
                sessionId={session.id}
                reply={reply}
                onReplyDone={() => setReply(null)}
                tools={
                  <>
                    <Button
                      label="Roll dice"
                      size="sm"
                      onClick={() => setTool("dice")}
                    />
                    {dm && (
                      <Button
                        label="Send a handout"
                        size="sm"
                        onClick={() => setTool("handout")}
                      />
                    )}
                  </>
                }
              />
            </div>
          )}
        </VStack>

        <VStack
          gap={4}
          as="aside"
          aria-label={dm ? "At your table" : "Your character"}
        >
          {dm && playing && (
            <RevealPanel campaignId={campaignId} characters={characters} />
          )}
          <Heading level={2}>{dm ? "At your table" : "Your character"}</Heading>
          {!dm && characters.length === 0 ? (
            <VStack gap={2}>
              <Text type="body" color="secondary">
                No character assigned yet.
              </Text>
              <Link href={paths.lobby} isStandalone>
                Create your character in the lobby
              </Link>
            </VStack>
          ) : !dm && characters[0] ? (
            <PlayerCharacterReference
              character={characters[0]}
              canRoll={playing && session !== null}
              onOpenDice={() => setTool("dice")}
            />
          ) : (
            characters.map((character) => (
              <VStack gap={0} key={character.id}>
                <Text type="body" weight="semibold">
                  {character.character_name}
                </Text>
                <Text type="body" size="sm" color="secondary">
                  Level {character.level || 1}{" "}
                  {character.class_name || "adventurer"}
                  {character.approved &&
                    ` · HP ${character.approved.max_hit_points} · AC ${character.approved.unarmored_armor_class}`}
                </Text>
              </VStack>
            ))
          )}
          <Link
            href={paths.sheets(viewer.campaign.player_character_id)}
            isStandalone
          >
            Open character sheets
          </Link>
          {dm && (
            <>
              <Link href={paths.prep(campaignId)} isStandalone>
                Adventure prep
              </Link>
              <Link href={paths.grants(campaignId)} isStandalone>
                Manage knowledge grants
              </Link>
              <Link href={paths.explore()} isStandalone>
                Explore the books
              </Link>
            </>
          )}
          {dm && playing && (
            <VoicePresets campaignId={campaignId} presets={table.voices} />
          )}
          {dm && (
            <HStack gap={2} wrap="wrap">
              {!playing ? (
                <Button
                  label="Start session"
                  variant="primary"
                  isLoading={start.isPending}
                  onClick={() => start.run(campaignId)}
                />
              ) : (
                <>
                  <Button
                    label={
                      session!.status === "paused"
                        ? "Resume session"
                        : "Pause session"
                    }
                    isDisabled={setStatus.isPending}
                    onClick={() =>
                      setStatus.run({
                        campaignId,
                        sessionId: session!.id,
                        status:
                          session!.status === "paused" ? "active" : "paused",
                      })
                    }
                  />
                  <Button
                    label="End session"
                    variant="ghost"
                    onClick={() => setEnding(true)}
                  />
                </>
              )}
            </HStack>
          )}
        </VStack>
      </div>

      {session && (
        <Dialog
          isOpen={tool !== null}
          onOpenChange={(open) => !open && setTool(null)}
          width={560}
        >
          <Layout
            header={
              <DialogHeader
                title={tool === "handout" ? "Send a handout" : "Roll dice"}
                onOpenChange={() => setTool(null)}
              />
            }
            content={
              <LayoutContent>
                {tool === "handout" ? (
                  <HandoutComposer
                    campaignId={campaignId}
                    sessionId={session.id}
                    characters={characters}
                  />
                ) : (
                  <DiceTray table={table} sessionId={session.id} />
                )}
              </LayoutContent>
            }
          />
        </Dialog>
      )}
      <KnowledgeDrawer
        campaignId={campaignId}
        entityId={entity}
        onClose={() => setEntity(null)}
      />
      <AlertDialog
        isOpen={ending}
        onOpenChange={setEnding}
        title="End this session?"
        description="The story stays available to everyone at the table. Nobody can add to it afterwards."
        actionLabel="End session"
        isActionLoading={setStatus.isPending}
        onAction={() =>
          session &&
          setStatus.run({ campaignId, sessionId: session.id, status: "ended" })
        }
      />
    </Page>
  );
}

/** Compact table reference of the player's approved sheet, beside the story feed. */
function PlayerCharacterReference({
  character,
  canRoll,
  onOpenDice,
}: {
  character: TableCharacter;
  canRoll: boolean;
  onOpenDice: () => void;
}) {
  const { approved, approvedSheet } = character;
  const ancestry = approvedSheet?.ancestry;
  return (
    <Card>
      <VStack gap={3}>
        <VStack gap={0}>
          <Text type="body" weight="semibold">
            {character.character_name}
          </Text>
          <Text type="body" size="sm" color="secondary">
            {[
              ancestry,
              `Level ${approvedSheet?.level ?? (character.level || 1)} ${approvedSheet?.class_name ?? (character.class_name || "adventurer")}`,
            ]
              .filter(Boolean)
              .join(" · ")}
          </Text>
        </VStack>
        {approved ? (
          <>
            <MetadataList columns={2}>
              <MetadataListItem label="Max HP">
                {approved.max_hit_points}
              </MetadataListItem>
              <MetadataListItem label="AC">
                {approved.unarmored_armor_class}
              </MetadataListItem>
              <MetadataListItem label="Proficiency">
                {signed(approved.proficiency_bonus)}
              </MetadataListItem>
              <MetadataListItem label="Hit die">
                {approved.hit_die}
              </MetadataListItem>
              {approved.attack_bonuses && (
                <>
                  <MetadataListItem label="Melee">
                    {signed(approved.attack_bonuses.melee)}
                  </MetadataListItem>
                  <MetadataListItem label="Ranged">
                    {signed(approved.attack_bonuses.ranged)}
                  </MetadataListItem>
                </>
              )}
            </MetadataList>
            <div className="character-abilities">
              {ABILITIES.map(({ name, label }) => {
                const score = approvedSheet?.ability_scores?.[name];
                const mod = approved.ability_modifiers[name];
                const save = approved.saving_throw_bonuses[name];
                return (
                  <div className="character-ability" key={name}>
                    <Text type="label" color="secondary">
                      {label}
                    </Text>
                    <Text type="body" weight="semibold" hasTabularNumbers>
                      {signed(mod)}
                    </Text>
                    <Text type="supporting" hasTabularNumbers>
                      {score !== undefined ? `${score} · ` : ""}save{" "}
                      {signed(save)}
                    </Text>
                  </div>
                );
              })}
            </div>
            {canRoll && (
              <HStack>
                <Button
                  label="Roll from sheet"
                  size="sm"
                  onClick={onOpenDice}
                />
              </HStack>
            )}
          </>
        ) : (
          <Text type="body" size="sm" color="secondary">
            Submit your sheet for DM approval to unlock stats and sheet rolls
            here.
          </Text>
        )}
      </VStack>
    </Card>
  );
}
