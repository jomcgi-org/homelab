import { Banner } from "@astryxdesign/core/Banner";
import { Collapsible } from "@astryxdesign/core/Collapsible";
import { useAnnounce } from "@astryxdesign/core/hooks";
import { useEffect, useState } from "react";
import { Button } from "@astryxdesign/core/Button";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { HStack, VStack } from "@astryxdesign/core/Layout";
import { Text } from "@astryxdesign/core/Text";
import type { SessionEvent } from "../api/session";
import {
  createEventReader,
  createSpeaker,
  loadReadAloudSettings,
  saveReadAloudSettings,
} from "../lib/read-aloud.js";
import type { VoicePreset } from "./voices";

export interface ReadAloudProps {
  campaignId: string;
  role: "dm" | "player";
  /** The viewer's character, when they have one. */
  characterId: string | null;
  events: SessionEvent[];
  voices: VoicePreset[];
}

interface Settings {
  narration: boolean;
  reveals: boolean;
}

/** The speech queue, as the untyped read-aloud module builds it. */
interface Speaker {
  available: boolean;
  stop: () => void;
  unlock: () => void;
  keep: (allowed: (item: SpokenItem) => boolean) => void;
  deliver: (items: SpokenItem[], presets: VoicePreset[]) => void;
  dispose: () => void;
}
interface SpokenItem {
  event: SessionEvent;
  text: string;
}
const newSpeaker = createSpeaker as unknown as (options: {
  onSpeakingChange: (speaking: boolean) => void;
  onBlockedChange: (blocked: boolean) => void;
}) => Speaker;

/** The choices are kept on this device. Reading it throws where storage is disabled. */
function deviceStorage(): Storage | undefined {
  try {
    return window.localStorage;
  } catch {
    return undefined;
  }
}

/** Opt-in speech for new narration, using the browser's speech synthesis. */
export function ReadAloud({
  campaignId,
  role,
  characterId,
  events,
  voices,
}: ReadAloudProps) {
  const [settings, setSettings] = useState(
    () => loadReadAloudSettings(deviceStorage(), campaignId, role) as Settings,
  );
  const [reader] = useState(createEventReader);
  const [speaker, setSpeaker] = useState<Speaker | null>(null);
  const [speaking, setSpeaking] = useState(false);
  const [blocked, setBlocked] = useState(false);
  const wanted = settings.narration || settings.reveals;

  useEffect(() => {
    const created = newSpeaker({
      onSpeakingChange: setSpeaking,
      onBlockedChange: setBlocked,
    });
    setSpeaker(created);
    return () => created.dispose();
  }, []);

  const announce = useAnnounce();
  useEffect(() => {
    if (blocked) announce("Read aloud is waiting for you");
  }, [blocked, announce]);

  // Browsers refuse speech until the first click or key press on the page.
  // Escape does not count, so each refusal listens again.
  useEffect(() => {
    if (!speaker || !wanted) return;
    const first = { capture: true, once: true };
    document.addEventListener("click", speaker.unlock, first);
    document.addEventListener("keydown", speaker.unlock, first);
    return () => {
      document.removeEventListener("click", speaker.unlock, first);
      document.removeEventListener("keydown", speaker.unlock, first);
    };
  }, [speaker, wanted, blocked]);

  // The reader's first pass marks the history already on screen as handled,
  // so only events that arrive afterwards are spoken.
  useEffect(() => {
    if (!speaker) return;
    const viewer = { role, pcId: characterId, ...settings };
    speaker.keep((item) => reader.stillHas(events, viewer, item));
    speaker.deliver(reader.select(events, viewer), voices);
  }, [speaker, reader, events, role, characterId, settings, voices]);

  if (!speaker?.available) return null;

  const choose = (change: Partial<Settings>) => {
    const next = { ...settings, ...change };
    setSettings(next);
    speaker.unlock();
    saveReadAloudSettings(deviceStorage(), campaignId, next);
  };

  // A set-once preference, so it stays folded away above the story.
  return (
    <>
      {blocked && (
        <Banner
          status="info"
          title="Read aloud is waiting for you"
          description="This browser speaks only after a click on the page."
          endContent={
            <Button
              label="Turn on sound"
              size="sm"
              onClick={() => speaker.unlock()}
            />
          }
          collapsible={false}
        />
      )}
      <Collapsible
        defaultIsOpen={false}
        trigger={<Text type="label">Read aloud</Text>}
      >
        <VStack gap={2} as="section" aria-label="Read aloud">
          <HStack gap={4} wrap="wrap" vAlign="center">
            <CheckboxInput
              label="Read DM narration"
              value={settings.narration}
              onChange={(narration) => choose({ narration })}
            />
            {role !== "dm" && (
              <CheckboxInput
                label="Read my reveals and private narration"
                value={settings.reveals}
                onChange={(reveals) => choose({ reveals })}
              />
            )}
            <Button
              label="Stop read-aloud"
              isDisabled={!speaking}
              onClick={() => speaker.stop()}
            />
          </HStack>
          <Text type="supporting" as="p">
            Saved on this device for this campaign. For a table speaker, the DM
            turns narration off and one table member turns it on. Private
            messages and reveals never play on the DM room speaker.
          </Text>
        </VStack>
      </Collapsible>
    </>
  );
}
