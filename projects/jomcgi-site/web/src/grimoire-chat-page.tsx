import { Heading } from "@astryxdesign/core/Heading";
import { VStack } from "@astryxdesign/core/Layout";
import { Link } from "@astryxdesign/core/Link";
import { Text } from "@astryxdesign/core/Text";
import { Shell } from "./Shell";
import { ChatReplay, type TranscriptLoader } from "./components/ChatReplay";
import { REPLAY_TRANSCRIPT } from "./grimoire-data";
import "./grimoire.css";

/** `transcript` and `load` are the page's own values outside a test. */
export function GrimoireChatPage({
  transcript = REPLAY_TRANSCRIPT,
  load,
}: {
  transcript?: string | null;
  load?: TranscriptLoader;
} = {}) {
  return (
    <Shell current="/grimoire">
      <VStack gap={8}>
        <header className="site-hero">
          <Heading level={1}>Ask the Grimoire</Heading>
          <Text type="body" className="commentary">
            A recorded session, played back as it happened. Nothing on this page
            calls a model: the live chat is for players at the table.
          </Text>
          <p>
            <Link href="/grimoire" type="inherit" color="inherit" hasUnderline>
              About Grimoire
            </Link>
          </p>
        </header>
        <ChatReplay src={transcript} label="Recorded chat" load={load} />
      </VStack>
    </Shell>
  );
}
