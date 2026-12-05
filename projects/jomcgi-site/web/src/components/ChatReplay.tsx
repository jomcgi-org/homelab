import { useCallback, useEffect, useState } from "react";
import { Button } from "@astryxdesign/core/Button";
import {
  ChatMessage,
  ChatMessageBubble,
  ChatMessageList,
} from "@astryxdesign/core/Chat";
import { EmptyState } from "@astryxdesign/core/EmptyState";
import {
  parseTranscript,
  type ReplayTranscript,
} from "./chat-replay-transcript";
import "./chat-replay.css";

/** Reads one transcript file. A test passes its own. */
export type TranscriptLoader = (src: string) => Promise<unknown>;

const fetchTranscript: TranscriptLoader = async (src) => {
  const response = await fetch(src);
  if (!response.ok) throw new Error(`${src} answered ${response.status}`);
  return response.json();
};

type Status = "idle" | "loading" | "playing" | "paused" | "done" | "error";

const lessMotion = () =>
  typeof window.matchMedia === "function" &&
  window.matchMedia("(prefers-reduced-motion: reduce)").matches;

/* A recorded chat, played back turn by turn. The page asks for the one
 * transcript file only when the reader presses Play, and needs nothing else
 * from the network: no API answers while it plays. With no `src` there is no
 * approved recording, and the player says so in place of its controls. */
export function ChatReplay({
  src,
  label,
  load = fetchTranscript,
}: {
  /** The address of the approved transcript file, or null when none is. */
  src: string | null;
  /** The name of the recording, for assistive technology. */
  label: string;
  load?: TranscriptLoader;
}) {
  const [status, setStatus] = useState<Status>("idle");
  const [transcript, setTranscript] = useState<ReplayTranscript | null>(null);
  const [shown, setShown] = useState(0);

  const start = useCallback((recording: ReplayTranscript) => {
    // A reader who asked for less motion gets every turn at once.
    if (lessMotion()) {
      setShown(recording.turns.length);
      setStatus("done");
    } else {
      setShown(0);
      setStatus("playing");
    }
  }, []);

  const play = useCallback(async () => {
    if (!src) return;
    if (transcript) {
      start(transcript);
      return;
    }
    setStatus("loading");
    try {
      const recording = parseTranscript(await load(src));
      setTranscript(recording);
      start(recording);
    } catch {
      setStatus("error");
    }
  }, [src, transcript, load, start]);

  // Each turn waits its own delay after the turn before it. A pause drops
  // the wait in progress; Resume starts that wait again.
  useEffect(() => {
    if (status !== "playing" || !transcript) return;
    const next = transcript.turns[shown];
    if (!next) {
      setStatus("done");
      return;
    }
    const timer = setTimeout(() => setShown(shown + 1), next.delayMs);
    return () => clearTimeout(timer);
  }, [status, transcript, shown]);

  if (!src)
    return (
      <EmptyState
        headingLevel={2}
        title="Replay coming soon"
        description="No recorded session is published yet."
      />
    );

  const first = transcript?.turns[0]?.speaker;
  return (
    <section className="chat-replay" aria-label={label}>
      <div className="chat-replay-controls">
        {status === "playing" ? (
          <Button
            label="Pause"
            variant="primary"
            onClick={() => setStatus("paused")}
          />
        ) : status === "paused" ? (
          <Button
            label="Resume"
            variant="primary"
            onClick={() => setStatus("playing")}
          />
        ) : (
          <Button
            label={
              status === "done"
                ? "Play again"
                : status === "error"
                  ? "Retry"
                  : "Play"
            }
            variant="primary"
            isLoading={status === "loading"}
            onClick={() => void play()}
          />
        )}
        {(status === "playing" || status === "paused") && transcript && (
          <Button label="Restart" onClick={() => start(transcript)} />
        )}
        {transcript && (
          <p className="chat-replay-progress">
            {shown} of {transcript.turns.length} turns
          </p>
        )}
      </div>
      {status === "error" && (
        <p role="alert">The recording could not load. Try again.</p>
      )}
      {transcript && (
        <ChatMessageList align="top" aria-label={`${label}: turns`}>
          {transcript.turns.slice(0, shown).map((turn, index) => (
            <ChatMessage
              key={index}
              // The first speaker sits on the reader's side of the chat.
              sender={turn.speaker === first ? "user" : "assistant"}
              name={turn.speaker}
            >
              <ChatMessageBubble>{turn.text}</ChatMessageBubble>
            </ChatMessage>
          ))}
        </ChatMessageList>
      )}
    </section>
  );
}
